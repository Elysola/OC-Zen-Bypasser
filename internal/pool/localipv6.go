package pool

import (
	"context"
	"fmt"
	"net"
	"strings"
)

type LocalIPv6Provider struct {
	Prefix    *net.IPNet
	Interface string
	Addresses []net.IP
	Source    string
}

func NewLocalIPv6Provider(prefix, iface string, addresses []string) (*LocalIPv6Provider, error) {
	p := &LocalIPv6Provider{Interface: iface, Source: "localIPv6"}
	if len(addresses) > 0 {
		seen := make(map[string]bool, len(addresses))
		for _, raw := range addresses {
			ip := net.ParseIP(strings.TrimSpace(raw))
			if ip == nil || ip.To4() != nil {
				return nil, fmt.Errorf("invalid localIPv6 address %q", raw)
			}
			key := ip.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			p.Addresses = append(p.Addresses, ip)
		}
		if p.Interface == "" {
			p.Interface = detectInterfaceIP(p.Addresses[0])
		}
		return p, nil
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
	p.Prefix = ipnet
	if p.Interface == "" {
		p.Interface = detectInterface(ipnet)
	}
	return p, nil
}

func detectInterfaceIP(ip net.IP) string {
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
			if ok && ipn.IP.Equal(ip) {
				return iface.Name
			}
		}
	}
	return ""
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

func (p *LocalIPv6Provider) Size() int {
	if len(p.Addresses) > 0 {
		return len(p.Addresses)
	}
	if p.Prefix == nil {
		return 0
	}
	ones, bits := p.Prefix.Mask.Size()
	n := bits - ones
	if n > 8 {
		n = 8
	}
	if n < 0 {
		return 0
	}
	return 1 << n
}

func (p *LocalIPv6Provider) Fetch(ctx context.Context) ([]string, error) {
	out := make([]string, 0, len(p.Addresses)+1)
	seen := make(map[string]bool)
	add := func(ip net.IP) {
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
			return
		}
		u := "ip6://[" + ip.String() + "]"
		if seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	for _, ip := range p.Addresses {
		add(ip)
	}
	if p.Prefix != nil {
		ones, bits := p.Prefix.Mask.Size()
		n := bits - ones
		if n < 0 {
			n = 0
		}
		if n > 8 {
			n = 8
		}
		for i := 0; i < (1 << n); i++ {
			ip := make(net.IP, 16)
			for j := 0; j < 16; j++ {
				ip[j] = p.Prefix.IP.To16()[j] & p.Prefix.Mask[j]
			}
			if ones <= 56 && n >= 8 {
				ip[(ones+7)/8] = byte(i)
				ip[15] = 0x10
			} else {
				ip[15] = byte(i)
			}
			add(ip)
		}
	}
	return out, nil
}
