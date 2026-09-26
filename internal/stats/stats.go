package stats

import (
	"sync"
	"time"
)

type Kind string

const (
	Key     Kind = "key"
	Model   Kind = "model"
	Session Kind = "session"
	Proxy   Kind = "proxy"
)

type Counter struct {
	Requests int64 `json:"requests"`
	Success  int64 `json:"success"`
	Fail     int64 `json:"fail"`
	Retry    int64 `json:"retry"`
	Err      int64 `json:"errors"`
}

type series struct {
	mu      sync.Mutex
	minutes []minuteCount
}

type minuteCount struct {
	ts  int64
	ctr Counter
}

func (s *series) add(now int64, f func(*Counter)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.minutes); n > 0 && s.minutes[n-1].ts == now {
		f(&s.minutes[n-1].ctr)
		return
	}
	s.minutes = append(s.minutes, minuteCount{ts: now, ctr: Counter{}})
	f(&s.minutes[len(s.minutes)-1].ctr)
}

// sumSince sums counters for minutes in [now-window, now], then prunes old minute buckets beyond retention.
func (s *series) sumSince(now int64, window, retention time.Duration) Counter {
	cutoff := now - int64(window/time.Minute)
	keep := now - int64(retention/time.Minute)
	s.mu.Lock()
	defer s.mu.Unlock()
	var total Counter
	kept := 0
	for i, m := range s.minutes {
		if m.ts >= cutoff {
			total.Requests += m.ctr.Requests
			total.Success += m.ctr.Success
			total.Fail += m.ctr.Fail
			total.Retry += m.ctr.Retry
			total.Err += m.ctr.Err
		}
		if m.ts < keep {
			kept = i + 1
		}
	}
	if kept > 0 {
		s.minutes = s.minutes[kept:]
	}
	return total
}

type Registry struct {
	mu        sync.RWMutex
	retention time.Duration
	series    map[string]*series
}

func newRegistry(retention time.Duration) *Registry {
	return &Registry{retention: retention, series: map[string]*series{}}
}

func (r *Registry) get(name string) *series {
	r.mu.RLock()
	s, ok := r.series[name]
	r.mu.RUnlock()
	if ok {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok = r.series[name]; ok {
		return s
	}
	s = &series{}
	r.series[name] = s
	return s
}

func (r *Registry) add(name string, mutate func(*Counter)) {
	s := r.get(name)
	s.add(time.Now().Unix(), mutate)
}

func (r *Registry) Snapshot(window time.Duration) map[string]Counter {
	now := time.Now().Unix()
	r.mu.RLock()
	names := make([]string, 0, len(r.series))
	for n := range r.series {
		names = append(names, n)
	}
	r.mu.RUnlock()
	out := make(map[string]Counter, len(names))
	for _, n := range names {
		out[n] = r.get(n).sumSince(now, window, r.retention)
	}
	return out
}

type Runtime struct {
	Short     time.Duration
	Long      time.Duration
	retention time.Duration
	regs      map[Kind]*Registry
}

func New() *Runtime {
	r := &Runtime{
		Short:     time.Hour,
		Long:      24 * time.Hour,
		retention: 24*time.Hour + time.Minute,
		regs:      map[Kind]*Registry{},
	}
	for _, k := range []Kind{Key, Model, Session, Proxy} {
		r.regs[k] = newRegistry(r.retention)
	}
	return r
}

func (r *Runtime) Inc(kind Kind, name, event string) {
	r.regs[kind].add(name, func(c *Counter) {
		switch event {
		case "request":
			c.Requests++
		case "success":
			c.Success++
		case "fail":
			c.Fail++
		case "retry":
			c.Retry++
		case "error":
			c.Err++
		}
	})
}

func (r *Runtime) Snapshot() map[string]map[string]Counter {
	short, long := make(map[string]Counter), make(map[string]Counter)
	for _, k := range []Kind{Key, Model, Session, Proxy} {
		for name, c := range r.regs[k].Snapshot(r.Short) {
			short[string(k)+":"+name] = c
		}
		for name, c := range r.regs[k].Snapshot(r.Long) {
			long[string(k)+":"+name] = c
		}
	}
	return map[string]map[string]Counter{"short": short, "long": long}
}