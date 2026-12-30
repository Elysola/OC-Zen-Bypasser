package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

type Timeouts struct {
	Connect   time.Duration
	TLS       time.Duration
	FirstByte time.Duration
}

type Client struct {
	Base      string
	Identity  *Identity
	Key       string
	Timeouts  Timeouts
	DirectTLS bool

	mu      sync.Mutex
	direct  *http.Transport
	byProxy map[string]*http.Transport
}

func NewClient(base string, id *Identity, key string, to Timeouts) *Client {
	if to.Connect <= 0 {
		to.Connect = 10 * time.Second
	}
	if to.TLS <= 0 {
		to.TLS = 10 * time.Second
	}
	if to.FirstByte <= 0 {
		to.FirstByte = 3 * time.Second
	}
	c := &Client{
		Base:     base,
		Identity: id,
		Key:      key,
		Timeouts: to,
		byProxy:  make(map[string]*http.Transport),
	}
	c.direct = c.buildTransport(nil)
	return c
}

func (c *Client) buildTransport(proxyURL *url.URL) *http.Transport {
	dialer := &net.Dialer{Timeout: c.Timeouts.Connect, KeepAlive: 30 * time.Second}
	t := &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   c.Timeouts.TLS,
		ResponseHeaderTimeout: c.Timeouts.FirstByte,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
	}
	if proxyURL == nil {
		t.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	} else {
		switch strings.ToLower(proxyURL.Scheme) {
		case "ip6":
			ip := net.ParseIP(proxyURL.Hostname())
			if ip == nil || ip.To4() != nil {
				return nil
			}
			local := &net.TCPAddr{IP: ip}
			d := &net.Dialer{Timeout: c.Timeouts.Connect, KeepAlive: 30 * time.Second, LocalAddr: local}
			t.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
			t.DialContext = d.DialContext
		case "socks5", "socks5h":
			auth := &proxy.Auth{}
			if proxyURL.User != nil {
				auth.User = proxyURL.User.Username()
				if pw, ok := proxyURL.User.Password(); ok {
					auth.Password = pw
				}
			}
			d, err := proxy.SOCKS5("tcp", proxyURL.Host, auth, dialer)
			if err != nil {
				return nil
			}
			t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				return d.Dial(network, addr)
			}
		default:
			t.Proxy = http.ProxyURL(proxyURL)
		}
	}
	return t
}

func (c *Client) transportFor(proxyURL string) (*http.Transport, error) {
	if proxyURL == "" {
		return c.direct, nil
	}
	if strings.HasPrefix(proxyURL, "ip6://") {
		t, err := c.buildTransportURL(proxyURL)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		if old := c.byProxy[proxyURL]; old != nil {
			old.CloseIdleConnections()
		}
		c.byProxy[proxyURL] = t
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.byProxy[proxyURL]; ok {
		return t, nil
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("bad proxy url %q: %w", proxyURL, err)
	}
	t := c.buildTransport(u)
	if t == nil {
		return nil, fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
	c.byProxy[proxyURL] = t
	return t, nil
}

func (c *Client) Forget(proxyURL string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.byProxy[proxyURL]; t != nil {
		t.CloseIdleConnections()
		delete(c.byProxy, proxyURL)
	}
}

func (c *Client) Do(ctx context.Context, path string, body []byte, proxyURL string, stream bool, extra http.Header) (*http.Response, error) {
	t, err := c.transportFor(proxyURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = c.identityHeaders(extra)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	return t.RoundTrip(req)
}

func (c *Client) buildTransportURL(proxyURL string) (*http.Transport, error) {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("bad proxy url %q: %w", proxyURL, err)
	}
	t := c.buildTransport(u)
	if t == nil {
		return nil, fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
	return t, nil
}

// Probe 通过指定代理 GET /models 探活，返回是否可用。
func (c *Client) Probe(proxyURL string) bool {
	t, err := c.transportFor(proxyURL)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeouts.FirstByte+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/models", nil)
	if err != nil {
		return false
	}
	req.Header = c.identityHeaders(nil)
	resp, err := t.RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode == http.StatusOK
}

func (c *Client) identityHeaders(extra http.Header) http.Header {
	h := make(http.Header, 8)
	for k, vs := range extra {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	if c.Key != "" {
		h.Set("Authorization", "Bearer "+c.Key)
	} else {
		h.Set("Authorization", "Bearer public")
	}
	h.Set("x-opencode-client", "cli")
	if h.Get("x-opencode-session") == "" {
		h.Set("x-opencode-session", c.Identity.Session("", ""))
	}
	h.Set("x-opencode-request", c.Identity.Request())
	if h.Get("x-opencode-project") == "" {
		h.Set("x-opencode-project", c.Identity.Project())
	}
	h.Set("User-Agent", c.Identity.UserAgent())
	return h
}

// IdentityHeaders 返回当前身份头（用于模型列表等上游调用）。
func (c *Client) IdentityHeaders() http.Header { return c.identityHeaders(nil) }
