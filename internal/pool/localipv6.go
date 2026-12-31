package pool

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"strings"
)

type LocalIPv6Provider struct {
	Prefix    *net.IPNet
	Interface string
	PoolSize  int
	Source    string
}

func NewLocalIPv6Provider(prefix, iface string, size int) (*LocalIPv6Provider, error) {
	p := &LocalIPv6Provider{Interface: iface, PoolSize: size, Source: "localIPv6"}
	if p.PoolSize <= 0 {
		p.PoolSize = 16
	}
	if strings.TrimSpace(prefix) == "" {
		return p, nil
	}
	_, ipnet, err := net.ParseCIDR(strings.TrimSpace(prefix))
	if err != nil {
		return nil, fmt.Errorf("invalid localIPv6 prefix %q: %w", prefix, err)
	}
	if ipnet.IP.To4() != nil || !ipnet.IP.To16().Equal(ipnet.IP) {
		return nil, fmt.Errorf("localIPv6 prefix %q must be IPv6", prefix)
	}
	if ones, _ := ipnet.Mask.Size(); ones > 112 {
		return nil, fmt.Errorf("localIPv6 prefix %q too small to generate addresses", prefix)
	}
	p.Prefix = ipnet
	if p.Interface == "" {
		p.Interface = detectInterface(ipnet)
	}
	return p, nil
}

func detectInterface(prefix *net.IPNet) string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() != nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			if prefix.Contains(ipn.IP) {
				return iface.Name
			}
		}
	}
	return ""
}

func (p *LocalIPv6Provider) Name() string { return p.Source }

func (p *LocalIPv6Provider) Size() int { return p.PoolSize }

func (p *LocalIPv6Provider) Fetch(ctx context.Context) ([]string, error) {
	if p.Prefix == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, p.PoolSize)
	ones, bits := p.Prefix.Mask.Size()
	sub := bits - ones
	if sub < 16 {
		sub = 16
	}
	hostBytes := (sub + 7) / 8
	prefix := p.Prefix.IP.To16()
	maskBytes := make([]byte, 16)
	for i := 0; i < 16; i++ {
		remain := ones - i*8
		switch {
		case remain >= 8:
			maskBytes[i] = 0xff
		case remain > 0:
			maskBytes[i] = ^byte(0xff >> remain)
		}
	}
	for tries := 0; len(out) < p.PoolSize && tries < p.PoolSize*8; tries++ {
		ip := make(net.IP, 16)
		rnd := make([]byte, hostBytes)
		if _, err := rand.Read(rnd); err != nil {
			return nil, err
		}
		copy(ip[16-hostBytes:], rnd)
		for i := 0; i < 16; i++ {
			ip[i] = ip[i]&^maskBytes[i] | prefix[i]&maskBytes[i]
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
			continue
		}
		u := "ip6://[" + ip.String() + "]"
		if seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out, nil
}
