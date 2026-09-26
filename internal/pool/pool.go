package pool

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Proxy struct {
	URL     string
	Source  string
	healthy bool
	fails   int
	disabled bool
	lastUsed time.Time
	cooldownUntil time.Time
}

func (p *Proxy) Scheme() string {
	s, _, _ := strings.Cut(p.URL, "://")
	return strings.ToLower(s)
}

type Provider interface {
	Name() string
	Fetch(ctx context.Context) ([]string, error)
}

type Pool struct {
	mu        sync.Mutex
	proxies   map[string]*Proxy
	order     []string
	minHealthy int
	validate  string
	checkEvery time.Duration

	httpClient *http.Client
	cursor     int
}

func NewPool(minHealthy int, validate string, checkEvery time.Duration) *Pool {
	p := &Pool{
		proxies:    make(map[string]*Proxy),
		minHealthy: minHealthy,
		validate:   validate,
		checkEvery: checkEvery,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 2,
			},
		},
	}
	return p
}

func (p *Pool) Add(proxyURL, source string) {
	u := proxyURL
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.proxies[u]; ok {
		return
	}
	p.proxies[u] = &Proxy{URL: u, Source: source}
	p.order = append(p.order, u)
}

func (p *Pool) AddAll(urls []string, source string) {
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			p.Add(u, source)
		}
	}
}

func (p *Pool) Refresh(ctx context.Context, providers []Provider) {
	for _, prov := range providers {
		urls, err := prov.Fetch(ctx)
		if err != nil {
			continue
		}
		p.AddAll(urls, prov.Name())
	}
}

func (p *Pool) Count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.proxies)
}

func (p *Pool) Healthy() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, u := range p.order {
		if pr := p.proxies[u]; pr != nil && pr.healthy && !pr.disabled && pr.cooldownUntil.Before(time.Now()) {
			out = append(out, u)
		}
	}
	return out
}

func (p *Pool) Status() []ProxyStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ProxyStatus, 0, len(p.order))
	for _, u := range p.order {
		pr := p.proxies[u]
		if pr == nil {
			continue
		}
		out = append(out, ProxyStatus{
			URL:      u,
			Source:   pr.Source,
			Healthy:  pr.healthy,
			Disabled: pr.disabled,
			Fails:    pr.fails,
			Cooldown: pr.cooldownUntil.Sub(time.Now()).String(),
		})
	}
	return out
}

type ProxyStatus struct {
	URL      string `json:"url"`
	Source   string `json:"source"`
	Healthy  bool   `json:"healthy"`
	Disabled bool   `json:"disabled"`
	Fails    int    `json:"fails"`
	Cooldown string `json:"cooldown,omitempty"`
}

func (p *Pool) Next() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := 0; i < len(p.order); i++ {
		p.cursor = (p.cursor + 1) % len(p.order)
		u := p.order[p.cursor]
		pr := p.proxies[u]
		if pr != nil && pr.healthy && !pr.disabled && pr.cooldownUntil.Before(time.Now()) {
			pr.lastUsed = time.Now()
			return u, nil
		}
	}
	return "", fmt.Errorf("no healthy proxy available")
}

// SetEnabled 手动禁用/启用代理（WebUI 操作），禁用态持久生效且不受健康检查影响。
func (p *Pool) SetEnabled(proxyURL string, enabled bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pr := p.proxies[proxyURL]; pr != nil {
		pr.disabled = !enabled
	}
}

func (p *Pool) MarkSuccess(proxyURL string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pr := p.proxies[proxyURL]; pr != nil {
		pr.fails = 0
	}
}

func (p *Pool) MarkFail(proxyURL string, cooldown time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pr := p.proxies[proxyURL]; pr != nil {
		pr.fails++
		pr.cooldownUntil = time.Now().Add(cooldown)
		if pr.fails >= 3 {
			pr.healthy = false
		}
	}
}

func (p *Pool) SetHealthy(proxyURL string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pr := p.proxies[proxyURL]; pr != nil {
		pr.healthy = ok
		if ok {
			pr.fails = 0
		}
	}
}

func (p *Pool) Run(ctx context.Context, probe func(url string) bool) {
	if p.checkEvery <= 0 {
		p.checkEvery = 60 * time.Second
	}
	t := time.NewTicker(p.checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.checkAll(probe)
		}
	}
}

func (p *Pool) checkAll(probe func(url string) bool) {
	urls := p.Healthy()
	if len(urls) < p.minHealthy {
		p.mu.Lock()
		all := append([]string(nil), p.order...)
		p.mu.Unlock()
		urls = append(urls, all...)
	}
	for _, u := range urls {
		p.mu.Lock()
		pr := p.proxies[u]
		skip := pr != nil && pr.disabled
		p.mu.Unlock()
		if skip {
			continue
		}
		p.SetHealthy(u, probe(u))
	}
}
