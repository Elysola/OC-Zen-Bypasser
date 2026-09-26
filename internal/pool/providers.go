package pool

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type StaticProvider struct {
	name    string
	proxies []string
}

func NewStaticProvider(name string, proxies []string) *StaticProvider {
	return &StaticProvider{name: name, proxies: proxies}
}

func (p *StaticProvider) Name() string { return p.name }

func (p *StaticProvider) Fetch(ctx context.Context) ([]string, error) {
	return p.proxies, nil
}

var addrRe = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}:\d{2,5}`)

type ScrapeProvider struct {
	name string
	urls []string
	cli  *http.Client
}

func NewScrapeProvider(name string, urls []string) *ScrapeProvider {
	return &ScrapeProvider{
		name: name,
		urls: urls,
		cli:  &http.Client{Timeout: 20 * time.Second},
	}
}

func (p *ScrapeProvider) Name() string { return p.name }

func (p *ScrapeProvider) Fetch(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, u := range p.urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "curl/8.0")
		resp, err := p.cli.Do(req)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if err != nil {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			continue
		}
		for _, m := range addrRe.FindAllString(string(body), -1) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no proxies scraped from %d sources", len(p.urls))
	}
	return out, nil
}

func DefaultFreeSources() []string {
	return []string{
		"https://raw.githubusercontent.com/TheSpeedX/PROXY-List/master/http.txt",
		"https://raw.githubusercontent.com/TheSpeedX/PROXY-List/master/socks4.txt",
		"https://raw.githubusercontent.com/TheSpeedX/PROXY-List/master/socks5.txt",
		"https://raw.githubusercontent.com/monosans/proxy-list/main/proxies/http.txt",
		"https://raw.githubusercontent.com/monosans/proxy-list/main/proxies/socks4.txt",
		"https://raw.githubusercontent.com/monosans/proxy-list/main/proxies/socks5.txt",
		"https://raw.githubusercontent.com/jetkai/proxy-list/main/online-proxies/txt/proxies-http.txt",
		"https://raw.githubusercontent.com/jetkai/proxy-list/main/online-proxies/txt/proxies-socks5.txt",
		"https://raw.githubusercontent.com/mmpx12/proxy-list/master/http.txt",
		"https://raw.githubusercontent.com/mmpx12/proxy-list/master/socks5.txt",
		"https://raw.githubusercontent.com/roosterkid/openproxylist/main/HTTP_RAW.txt",
		"https://raw.githubusercontent.com/ShiftyTR/Proxy-List/master/http.txt",
		"https://raw.githubusercontent.com/ShiftyTR/Proxy-List/master/socks5.txt",
		"https://raw.githubusercontent.com/clarketm/proxy-list/master/proxy-list-raw.txt",
		"https://raw.githubusercontent.com/proxy4parsing/proxy-list/main/raw.txt",
	}
}

func NormalizeScheme(proxy string) string {
	proxy = strings.TrimSpace(proxy)
	if !strings.Contains(proxy, "://") {
		return "http://" + proxy
	}
	return proxy
}
