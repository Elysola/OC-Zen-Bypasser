package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Model struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Free   bool   `json:"free"`
	Native string `json:"native"`
}

type ModelCache struct {
	mu     sync.RWMutex
	byID   map[string]Model
	byName map[string]string
	order  []string
	fetch  func(ctx context.Context) ([]Model, error)
	every  time.Duration
}

func NewModelCache(every time.Duration, fetch func(ctx context.Context) ([]Model, error)) *ModelCache {
	return &ModelCache{
		byID:   map[string]Model{},
		byName: map[string]string{},
		fetch:  fetch,
		every:  every,
	}
}

func (c *ModelCache) RefreshNow(ctx context.Context) error {
	models, err := c.fetch(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byID = map[string]Model{}
	c.byName = map[string]string{}
	c.order = c.order[:0]
	for _, m := range models {
		if _, dup := c.byID[m.ID]; dup {
			continue
		}
		c.byID[m.ID] = m
		c.order = append(c.order, m.ID)
		name := m.Name
		if name == "" {
			name = strings.TrimSuffix(m.ID, "-free")
		}
		if _, taken := c.byName[name]; !taken {
			c.byName[name] = m.ID
		}
	}
	return nil
}

func (c *ModelCache) Run(ctx context.Context) {
	if c.every <= 0 {
		c.every = 5 * time.Minute
	}
	t := time.NewTicker(c.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = c.RefreshNow(ctx)
		}
	}
}

func (c *ModelCache) Resolve(model string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if _, ok := c.byID[model]; ok {
		return model
	}
	if id, ok := c.byName[model]; ok {
		return id
	}
	// tolerate missing -free suffix
	if m, ok := c.byID[model+"-free"]; ok {
		return m.ID
	}
	return model
}

func (c *ModelCache) FreeModels() []Model {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Model, 0, len(c.order))
	for _, id := range c.order {
		if m := c.byID[id]; m.Free {
			out = append(out, m)
		}
	}
	return out
}

func (c *ModelCache) IsFree(model string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, ok := c.byID[model]
	return ok && m.Free
}

// Route maps a resolved model id to the upstream protocol family.
func Route(model string) string {
	switch {
	case strings.HasPrefix(model, "claude-"):
		return "messages"
	case strings.HasPrefix(model, "gpt-"), strings.HasPrefix(model, "o1-"),
		strings.HasPrefix(model, "o3-"), strings.HasPrefix(model, "grok-"):
		return "responses"
	case strings.HasPrefix(model, "gemini-"):
		return "google"
	default:
		return "chat"
	}
}

func FetchModels(ctx context.Context, base string, headers func() http.Header) ([]Model, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range headers() {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("models: %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var list struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("models decode: %w", err)
	}
	out := make([]Model, 0, len(list.Data))
	for _, m := range list.Data {
		out = append(out, Model{
			ID:     m.ID,
			Name:   m.Name,
			Free:   m.ID == "big-pickle" || strings.HasSuffix(m.ID, "-free"),
			Native: Route(m.ID),
		})
	}
	return out, nil
}
