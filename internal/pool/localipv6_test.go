package pool

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestLocalIPv6Provider(t *testing.T) {
	p, err := NewLocalIPv6Provider("2001:db8:1234::/56", "", 8)
	if err != nil {
		t.Fatal(err)
	}
	urls, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 8 {
		t.Fatalf("want 8 urls, got %d", len(urls))
	}
	_, ipnet, _ := net.ParseCIDR("2001:db8:1234::/56")
	seen := map[string]bool{}
	for _, u := range urls {
		if seen[u] {
			t.Fatalf("duplicate %s", u)
		}
		seen[u] = true
		ip := net.ParseIP(u[len("ip6://"):])
		if ip == nil || !ipnet.Contains(ip) {
			t.Fatalf("bad url %s", u)
		}
	}
	if _, err := NewLocalIPv6Provider("1.2.3.0/24", "", 1); err == nil {
		t.Fatal("expected error for ipv4 prefix")
	}
}

func TestSyncKeepsHealthy(t *testing.T) {
	p := NewPool(1, "full", time.Hour)
	prov, _ := NewLocalIPv6Provider("2001:db8:1234::/56", "", 4)
	p.mu.Lock()
	p.proxies["ip6://2001:db8:1234::1"] = &Proxy{URL: "ip6://2001:db8:1234::1", Source: "localIPv6", IPv6: true, healthy: true}
	p.order = append(p.order, "ip6://2001:db8:1234::1")
	p.proxies["ip6://2001:db8:1234::2"] = &Proxy{URL: "ip6://2001:db8:1234::2", Source: "localIPv6", IPv6: true}
	p.order = append(p.order, "ip6://2001:db8:1234::2")
	p.mu.Unlock()
	removed := []string{}
	p.Sync(context.Background(), prov, func(u string) { removed = append(removed, u) })
	if len(removed) != 1 || removed[0] != "ip6://2001:db8:1234::2" {
		t.Fatalf("want only new unprobed one removed, got %v", removed)
	}
	if p.Count() != 5 {
		t.Fatalf("want 5, got %d", p.Count())
	}
	var unhealthy string
	p.mu.Lock()
	for _, u := range p.order {
		if pr := p.proxies[u]; pr != nil && !pr.healthy {
			pr.healthy = false
			pr.fails = 3
			unhealthy = u
			break
		}
	}
	p.mu.Unlock()
	removed = nil
	p.Sync(context.Background(), prov, func(u string) { removed = append(removed, u) })
	found := false
	for _, u := range removed {
		if u == unhealthy {
			found = true
		}
	}
	if !found || p.Count() < 5 || p.Count() > 9 {
		t.Fatalf("want remove unhealthy %s with sane size, got %v count=%d", unhealthy, removed, p.Count())
	}
}
