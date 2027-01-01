package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rhencloud/oc-zen-bypasser/internal/auth"
	"github.com/rhencloud/oc-zen-bypasser/internal/config"
	"github.com/rhencloud/oc-zen-bypasser/internal/pool"
	"github.com/rhencloud/oc-zen-bypasser/internal/proxy"
	"github.com/rhencloud/oc-zen-bypasser/internal/stats"
	"github.com/rhencloud/oc-zen-bypasser/internal/webui"
)

type fakePool struct{}

func (fakePool) Next() (string, error)          { return "", nil }
func (fakePool) MarkSuccess(string)             {}
func (fakePool) MarkFail(string, time.Duration) {}
func (fakePool) Status() []pool.ProxyStatus     { return nil }
func (fakePool) Count() int                     { return 0 }

func newTestServer(t *testing.T, adminToken string) http.Handler {
	t.Helper()
	store, err := auth.OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := config.Default()
	cfg.Upstream.Base = "http://127.0.0.1:1"
	id := proxy.NewIdentity(time.Hour, "oc-zen-bypasser", "test", "linux", "amd64")
	cl := proxy.NewClient(cfg.Upstream.Base, id, "", proxy.Timeouts{Connect: time.Second, TLS: time.Second, FirstByte: time.Second})
	mc := proxy.NewModelCache(5*time.Minute, func(ctx context.Context) ([]proxy.Model, error) { return nil, nil })
	srv := New(cfg, store, fakePool{}, cl, mc, stats.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	admin := webui.NewAdmin(adminToken, store, &pool.Pool{}, mc, stats.New())
	adminHandler := admin.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || !strings.HasPrefix(r.URL.Path, "/v1/") {
			adminHandler.ServeHTTP(w, r)
			return
		}
		srv.Handler().ServeHTTP(w, r)
	})
}

func TestMergedWebUIAndAPI(t *testing.T) {
	h := newTestServer(t, "tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Admin Token") {
		t.Fatalf("root without token: want login page, got %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Admin-Token", "tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("root with token: want html, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Header.Set("X-Admin-Token", "tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/status: want 200, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/v1/models without key: want 401, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/api/status without token: want 401, got %d", rec.Code)
	}
}
