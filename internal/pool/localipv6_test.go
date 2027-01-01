package pool

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"testing"
	"time"
)

type stubRefresher struct {
	name string
	size int
	gen  func(n int) []string
}

func (s stubRefresher) Name() string { return s.name }
func (s stubRefresher) Size() int    { return s.size }
func (s stubRefresher) Fetch(ctx context.Context) ([]string, error) {
	return s.gen(s.size), nil
}

func TestLocalIPv6Provider(t *testing.T) {
	for _, prefix := range []string{"2001:db8:1234::/56", "2001:db8:1234::/64", "2001:db8::/112"} {
		p, err := NewLocalIPv6Provider(prefix, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		urls, err := p.Fetch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(urls) != 256 {
			t.Fatalf("%s: want 256 urls, got %d", prefix, len(urls))
		}
		_, ipnet, _ := net.ParseCIDR(prefix)
		seen := map[string]bool{}
		for _, u := range urls {
			if seen[u] {
				t.Fatalf("%s: duplicate %s", prefix, u)
			}
			seen[u] = true
			parsed, err := url.Parse(u)
			if err != nil || parsed.Scheme != "ip6" {
				t.Fatalf("%s: bad url %s: %v", prefix, u, err)
			}
			ip := net.ParseIP(parsed.Hostname())
			if ip == nil || !ipnet.Contains(ip) {
				t.Fatalf("%s: bad host in %s", prefix, u)
			}
		}
	}
	if _, err := NewLocalIPv6Provider("1.2.3.0/24", "", nil); err == nil {
		t.Fatal("expected error for ipv4 prefix")
	}
}

func TestLocalIPv6PrefixRepresentatives(t *testing.T) {
	p, err := NewLocalIPv6Provider("2001:db8:1234::/56", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	urls, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 256 || urls[0] != "ip6://[2001:db8:1234::10]" || urls[1] != "ip6://[2001:db8:1234:1::10]" || urls[255] != "ip6://[2001:db8:1234:ff::10]" {
		t.Fatalf("unexpected representatives: %v %v %v", urls[0], urls[1], urls[len(urls)-1])
	}
}

func TestSyncBoundedAndKeepsHealthy(t *testing.T) {
	gen := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "ip6://[2001:db8:1234::" + string(rune('a'+i)) + "]"
		}
		return out
	}
	prov := stubRefresher{name: "localIPv6", size: 4, gen: gen}
	p := NewPool(1, "full", time.Hour)
	p.Sync(context.Background(), prov, nil)
	if p.Count() != 4 {
		t.Fatalf("want 4, got %d", p.Count())
	}
	p.Sync(context.Background(), prov, nil)
	if p.Count() != 4 {
		t.Fatalf("pending agents must be reused, got %d", p.Count())
	}
	for _, u := range p.order {
		p.SetHealthy(u, true)
	}
	for i := 0; i < 3; i++ {
		p.Sync(context.Background(), prov, nil)
	}
	if p.Count() != 4 {
		t.Fatalf("repeated sync must stay at 4, got %d", p.Count())
	}
	genB := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "ip6://[2001:db8:1234::" + string(rune('e'+i)) + "]"
		}
		return out
	}
	provB := stubRefresher{name: "localIPv6", size: 4, gen: genB}
	p.mu.Lock()
	first := p.order[0]
	p.proxies[first].healthy = false
	p.proxies[first].fails = 3
	p.proxies[first].cooldownUntil = time.Now().Add(time.Hour)
	p.mu.Unlock()
	removed := []string{}
	p.Sync(context.Background(), provB, func(u string) { removed = append(removed, u) })
	if len(removed) != 1 || removed[0] != first || p.Count() != 4 {
		t.Fatalf("failed agent should be replaced: removed=%v count=%d", removed, p.Count())
	}
	p.Sync(context.Background(), provB, nil)
	if p.Count() != 4 || len(p.Healthy()) != 3 {
		t.Fatalf("healthy agents must not be replaced: count=%d healthy=%d", p.Count(), len(p.Healthy()))
	}
}

func TestCheckAllProbesPendingLocal(t *testing.T) {
	p := NewPool(1, "full", time.Hour)
	p.Add("http://1.2.3.4:8080", "static")
	p.SetHealthy("http://1.2.3.4:8080", true)
	p.Add("ip6://[2001:db8:1234::a]", "localIPv6")
	probed := map[string]bool{}
	p.checkAll(func(u string) bool {
		probed[u] = true
		return true
	})
	if !probed["ip6://[2001:db8:1234::a]"] {
		t.Fatal("pending local ipv6 agent must be probed even when minHealthy satisfied")
	}
	if !probed["http://1.2.3.4:8080"] {
		t.Fatal("healthy agent should still be probed")
	}
	if len(p.Healthy()) != 2 {
		t.Fatalf("want 2 healthy, got %d", len(p.Healthy()))
	}
}

func TestLocalIPv6ExplicitAddresses(t *testing.T) {
	p, err := NewLocalIPv6Provider("", "", []string{"2001:db8:1:0::1", "2001:db8:1:1::1", "2001:db8:1:0::1"})
	if err != nil {
		t.Fatal(err)
	}
	urls, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 2 || p.Size() != 2 {
		t.Fatalf("want 2, got %v size=%d", urls, p.Size())
	}
}

func TestFixedAddressList(t *testing.T) {
	addresses := make([]string, 0, 256)
	for i := 0; i < 256; i++ {
		addresses = append(addresses, fmt.Sprintf("2001:db8:1234:%02x::10", i))
	}
	p, err := NewLocalIPv6Provider("", "", addresses)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Size(); got != 256 {
		t.Fatalf("want 256, got %d", got)
	}
	urls, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 256 || urls[0] != "ip6://[2001:db8:1234::10]" || urls[255] != "ip6://[2001:db8:1234:ff::10]" {
		t.Fatalf("unexpected first/last: %v/%v", urls[0], urls[len(urls)-1])
	}
}

func TestFormatCooldown(t *testing.T) {
	if got := formatCooldown(0); got != "" {
		t.Fatalf("want empty, got %q", got)
	}
	if got := formatCooldown(10*time.Minute + 46*time.Second + 186*time.Millisecond); got != "10m46s" {
		t.Fatalf("want 10m46s, got %q", got)
	}
	if got := formatCooldown(time.Hour + 2*time.Minute + 3*time.Second); got != "1h2m3s" {
		t.Fatalf("want 1h2m3s, got %q", got)
	}
}
