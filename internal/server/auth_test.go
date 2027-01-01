package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/rhencloud/oc-zen-bypasser/internal/auth"
	"github.com/rhencloud/oc-zen-bypasser/internal/config"
	"github.com/rhencloud/oc-zen-bypasser/internal/proxy"
	"github.com/rhencloud/oc-zen-bypasser/internal/stats"
)

func TestAPIKeyHeaders(t *testing.T) {
	store, err := auth.OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Add(auth.Key{Name: "test", Token: "sk-test-1234", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Upstream.Base = "http://127.0.0.1:1"
	id := proxy.NewIdentity(time.Hour, "oc-zen-bypasser", "test", "linux", "amd64")
	cl := proxy.NewClient(cfg.Upstream.Base, id, "", proxy.Timeouts{Connect: time.Second, TLS: time.Second, FirstByte: time.Second})
	mc := proxy.NewModelCache(time.Minute, func(ctx context.Context) ([]proxy.Model, error) { return nil, nil })
	srv := New(cfg, store, fakePool{}, cl, mc, stats.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := srv.Handler()

	cases := []struct {
		name string
		req  func(*http.Request)
	}{
		{"bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer sk-test-1234") }},
		{"x-api-key", func(r *http.Request) { r.Header.Set("x-api-key", "sk-test-1234") }},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		tc.req(req)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", tc.name, rec.Code)
		}
	}
}
