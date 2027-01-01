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
	URL           string
	Source        string
	IPv6          bool
	healthy       bool
	fails         int
	disabled      bool
	lastUsed      time.Time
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
	mu         sync.Mutex
	proxies    map[string]*Proxy
	order      []string
	minHealthy int
	validate   string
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
	p.proxies[u] = &Proxy{URL: u, Source: source, IPv6: strings.HasPrefix(source, "localIPv6")}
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
	now := time.Now()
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
			Cooldown: formatCooldown(pr.cooldownUntil.Sub(now)),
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

func formatCooldown(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	d = d.Round(time.Second)
	h := int64(d / time.Hour)
	d -= time.Duration(h) * time.Hour
	m := int64(d / time.Minute)
	d -= time.Duration(m) * time.Minute
	s := int64(d / time.Second)
	if h > 0 {
		return fmt.Sprintf("%dh%dm%ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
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

type Refresher interface {
	Provider
	Size() int
}

func (p *Pool) Sync(ctx context.Context, r Refresher, onRemove func(url string)) {
	urls, err := r.Fetch(ctx)
	if err != nil {
		return
	}
	src := r.Name()
	size := r.Size()
	p.mu.Lock()
	now := time.Now()
	isUsable := func(pr *Proxy) bool {
		return pr != nil && pr.IPv6 && pr.healthy && !pr.disabled && pr.cooldownUntil.Before(now)
	}
	had := make(map[string]bool)
	var healthy, pending, disabled []string
	for _, u := range p.order {
		pr := p.proxies[u]
		if pr == nil || !pr.IPv6 {
			continue
		}
		had[u] = true
		switch {
		case pr.disabled:
			disabled = append(disabled, u)
		case isUsable(pr):
			healthy = append(healthy, u)
		default:
			pending = append(pending, u)
		}
	}
	target := size - len(healthy) - len(disabled)
	if target < 0 {
		target = 0
	}
	var add []string
	for _, raw := range urls {
		if len(add) >= target {
			break
		}
		u := NormalizeScheme(raw)
		if had[u] {
			continue
		}
		had[u] = true
		add = append(add, u)
	}
	keepPending := target - len(add)
	var drop []string
	if keepPending < 0 {
		keepPending = 0
	}
	if keepPending > len(pending) {
		keepPending = len(pending)
	}
	drop = append(drop, pending[keepPending:]...)
	pending = pending[:keepPending]
	for _, u := range add {
		p.proxies[u] = &Proxy{URL: u, Source: src, IPv6: true}
		p.order = append(p.order, u)
		pending = append(pending, u)
	}
	for _, u := range drop {
		p.removeLocked(u)
	}
	p.mu.Unlock()
	if onRemove != nil {
		for _, u := range drop {
			onRemove(u)
		}
	}
}

func (p *Pool) removeLocked(proxyURL string) {
	if _, ok := p.proxies[proxyURL]; !ok {
		return
	}
	delete(p.proxies, proxyURL)
	for i, u := range p.order {
		if u == proxyURL {
			p.order = append(p.order[:i], p.order[i+1:]...)
			if p.cursor > i {
				p.cursor--
			}
			break
		}
	}
}

func (p *Pool) Remove(proxyURL string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removeLocked(proxyURL)
}

func (p *Pool) Run(ctx context.Context, probe func(url string) bool) {
	p.RunWithLocal(ctx, probe, nil, nil)
}

func (p *Pool) RunWithLocal(ctx context.Context, probe func(url string) bool, refresher Refresher, onRemove func(url string)) {
	if p.checkEvery <= 0 {
		p.checkEvery = 60 * time.Second
	}
	if refresher != nil {
		p.Sync(ctx, refresher, onRemove)
	}
	t := time.NewTicker(p.checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.checkAll(probe)
			if refresher != nil {
				p.Sync(ctx, refresher, onRemove)
			}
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
	seen := make(map[string]bool, len(urls))
	for _, u := range urls {
		seen[u] = true
	}
	p.mu.Lock()
	for _, u := range p.order {
		pr := p.proxies[u]
		if pr != nil && pr.IPv6 && !pr.healthy && !pr.disabled && !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	p.mu.Unlock()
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
