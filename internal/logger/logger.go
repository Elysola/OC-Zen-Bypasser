package logger

import (
	"context"
	"log/slog"
	"os"
	"sync"
)

type Entry struct {
	Time   string         `json:"time"`
	Level  string         `json:"level"`
	Msg    string         `json:"msg"`
	Fields map[string]any `json:"fields"`
}

type ring struct {
	mu      sync.Mutex
	buf     []Entry
	next    int
	full    bool
}

func (r *ring) push(e Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) < cap(r.buf) {
		r.buf = append(r.buf, e)
		return
	}
	r.buf[r.next] = e
	r.next = (r.next + 1) % cap(r.buf)
	r.full = true
}

func (r *ring) recent() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Entry
	if r.full {
		out = append(out, r.buf[r.next:]...)
		out = append(out, r.buf[:r.next]...)
	} else {
		out = append(out, r.buf...)
	}
	return out
}

var rg = &ring{buf: make([]Entry, 0, 500)}

func Recent() []Entry { return rg.recent() }

type handler struct {
	inner slog.Handler
	attrs []any
}

func (h *handler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	fields := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		fields[a.Key] = a.Value.Any()
		return true
	})
	for i := 0; i+1 < len(h.attrs); i += 2 {
		fields[h.attrs[i].(string)] = h.attrs[i+1]
	}
	rg.push(Entry{
		Time:   r.Time.Format("2006-01-02T15:04:05Z07:00"),
		Level:  r.Level.String(),
		Msg:    r.Message,
		Fields: fields,
	})
	return h.inner.Handle(ctx, r)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &handler{inner: h.inner.WithAttrs(attrs), attrs: appendAttrs(h.attrs, attrs)}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return h
}

func appendAttrs(base []any, attrs []slog.Attr) []any {
	out := append([]any(nil), base...)
	for _, a := range attrs {
		out = append(out, a.Key, a.Value.Any())
	}
	return out
}

func setup() *slog.Logger {
	inner := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(&handler{inner: inner})
}

func Init() *slog.Logger { return setup() }