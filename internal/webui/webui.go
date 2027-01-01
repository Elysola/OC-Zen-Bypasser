package webui

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rhencloud/oc-zen-bypasser/internal/auth"
	"github.com/rhencloud/oc-zen-bypasser/internal/logger"
	"github.com/rhencloud/oc-zen-bypasser/internal/pool"
	"github.com/rhencloud/oc-zen-bypasser/internal/proxy"
	"github.com/rhencloud/oc-zen-bypasser/internal/stats"
)

//go:embed static
var staticFS embed.FS

const adminCookie = "oczen_admin"

type Admin struct {
	token   string
	keys    *auth.Store
	pool    *pool.Pool
	models  *proxy.ModelCache
	stats   *stats.Runtime
	mu      sync.Mutex
	started time.Time
}

func NewAdmin(token string, keys *auth.Store, p *pool.Pool, mc *proxy.ModelCache, st *stats.Runtime) *Admin {
	return &Admin{
		token:   token,
		keys:    keys,
		pool:    p,
		models:  mc,
		stats:   st,
		started: time.Now(),
	}
}

func (a *Admin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/keys", a.guard(a.keysHandler))
	mux.HandleFunc("/api/models", a.guard(a.modelsHandler))
	mux.HandleFunc("/api/pool", a.guard(a.poolHandler))
	mux.HandleFunc("/api/stats", a.guard(a.statsHandler))
	mux.HandleFunc("/api/logs", a.guard(a.logsHandler))
	mux.HandleFunc("/api/status", a.guard(a.statusHandler))
	mux.HandleFunc("/api/events", a.guard(a.eventsHandler))
	mux.Handle("/", a.guardFile())
	return mux
}

func (a *Admin) authorized(r *http.Request) bool {
	if a.token == "" || r.Header.Get("X-Admin-Token") == a.token {
		return true
	}
	c, err := r.Cookie(adminCookie)
	return err == nil && c.Value == a.token
}

func (a *Admin) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.authorized(r) {
			next(w, r)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
	}
}

func (a *Admin) guardFile() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		switch r.URL.Path {
		case "/login":
			if r.Method == http.MethodPost {
				a.handleLogin(w, r)
				return
			}
			if data, err := staticFS.ReadFile("static/login.html"); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(data)
				return
			}
		case "/logout":
			http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			if a.token != "" && !a.authorized(r) {
				data, err := staticFS.ReadFile("static/login.html")
				if err != nil {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(data)
				return
			}
			data, err := staticFS.ReadFile("static/index.html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
			return
		}
		if !a.authorized(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		data, err := staticFS.ReadFile("static/" + path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, path, time.Time{}, bytes.NewReader(data))
	}
}

func (a *Admin) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if a.token != "" && r.FormValue("token") != a.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *Admin) eventsHandler(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher.Flush()
	send := func() {
		keys, _ := a.keys.List()
		payload := map[string]any{
			"stats": a.stats.Snapshot(),
			"status": map[string]any{
				"uptime":  formatDuration(time.Since(a.started)),
				"keys":    len(keys),
				"proxies": a.pool.Count(),
				"healthy": len(a.pool.Healthy()),
				"models":  len(a.models.FreeModels()),
			},
			"keys":   keys,
			"models": a.models.FreeModels(),
			"pool":   a.pool.Status(),
			"logs":   logger.Recent(),
		}
		data, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
	}
	send()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

func (a *Admin) keysHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := a.keys.List()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPost:
		var in struct {
			Name    string   `json:"name"`
			Token   string   `json:"token"`
			Models  []string `json:"models"`
			Enabled *bool    `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad json"})
			return
		}
		if in.Name == "" || in.Token == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name and token required"})
			return
		}
		if len([]rune(in.Token)) < 9 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token must be at least 9 characters"})
			return
		}
		k := auth.Key{Name: in.Name, Token: in.Token, Models: in.Models, Enabled: true}
		if in.Enabled != nil {
			k.Enabled = *in.Enabled
		}
		if err := a.keys.Add(k); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		id, _ := r.URL.Query()["id"]
		if len(id) == 0 || id[0] == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id query required"})
			return
		}
		if err := a.keys.Delete(id[0]); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodPut:
		var in struct {
			ID      string   `json:"id"`
			Name    string   `json:"name"`
			Models  []string `json:"models"`
			Enabled bool     `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad json"})
			return
		}
		if in.ID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id required"})
			return
		}
		if err := a.keys.Update(in.ID, in.Name, in.Models, in.Enabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (a *Admin) modelsHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.models.FreeModels())
}

func (a *Admin) poolHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.pool.Status())
	case http.MethodPost:
		var in struct {
			URL     string `json:"url"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil || in.URL == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "url required"})
			return
		}
		a.pool.SetEnabled(in.URL, in.Enabled)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (a *Admin) statsHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.stats.Snapshot())
}

func (a *Admin) logsHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, logger.Recent())
}

func (a *Admin) statusHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"uptime":  formatDuration(time.Since(a.started)),
		"keys":    lenKeys(a.keys),
		"proxies": a.pool.Count(),
		"healthy": len(a.pool.Healthy()),
		"models":  len(a.models.FreeModels()),
	})
}

func lenKeys(s *auth.Store) int {
	list, err := s.List()
	if err != nil {
		return 0
	}
	return len(list)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Millisecond)
	h := int64(d / time.Hour)
	d -= time.Duration(h) * time.Hour
	m := int64(d / time.Minute)
	d -= time.Duration(m) * time.Minute
	s := float64(d) / float64(time.Second)
	if h > 0 {
		return fmt.Sprintf("%dh%dm%.3fs", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%.3fs", m, s)
	}
	return fmt.Sprintf("%.3fs", s)
}
