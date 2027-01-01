package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/rhencloud/oc-zen-bypasser/internal/auth"
	"github.com/rhencloud/oc-zen-bypasser/internal/config"
	"github.com/rhencloud/oc-zen-bypasser/internal/pool"
	"github.com/rhencloud/oc-zen-bypasser/internal/proxy"
	"github.com/rhencloud/oc-zen-bypasser/internal/stats"
)

type PoolPicker interface {
	Next() (string, error)
	MarkSuccess(string)
	MarkFail(string, time.Duration)
	Status() []pool.ProxyStatus
}

type Server struct {
	cfg    config.Config
	keys   *auth.Store
	pool   PoolPicker
	client *proxy.Client
	models *proxy.ModelCache
	stats  *stats.Runtime
	log    *slog.Logger
}

func New(cfg config.Config, keys *auth.Store, p PoolPicker, cl *proxy.Client, mc *proxy.ModelCache, st *stats.Runtime, log *slog.Logger) *Server {
	return &Server{cfg: cfg, keys: keys, pool: p, client: cl, models: mc, stats: st, log: log}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", s.auth(s.handleModels))
	mux.HandleFunc("/v1/chat/completions", s.auth(s.handleCompletion))
	mux.HandleFunc("/v1/responses", s.auth(s.handleResponses))
	mux.HandleFunc("/v1/messages", s.auth(s.handleMessages))
	return mux
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if token == "" || token == authHeader {
			token = strings.TrimSpace(r.Header.Get("x-api-key"))
		}
		k, err := s.keys.Validate(token)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "invalid_api_key", "invalid or disabled API key")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, k)
		next(w, r.WithContext(ctx))
	}
}

type ctxKey struct{}

func keyFrom(r *http.Request) *auth.Key {
	if k, ok := r.Context().Value(ctxKey{}).(*auth.Key); ok {
		return k
	}
	return nil
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	k := keyFrom(r)
	allowed := modelAllowlist(k)
	models := s.models.FreeModels()
	var out []proxy.Model
	if allowed != nil {
		allowedSet := map[string]bool{}
		for _, m := range allowed {
			allowedSet[m] = true
		}
		for _, m := range models {
			if allowedSet[m.Name] || allowedSet[m.ID] {
				out = append(out, m)
			}
		}
	} else {
		out = models
	}
	if out == nil {
		out = []proxy.Model{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

func (s *Server) handleCompletion(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, "chat")
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, "messages")
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, "responses")
}

func modelAllowlist(k *auth.Key) []string {
	if k == nil || len(k.Models) == 0 {
		return nil
	}
	return k.Models
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request, endpoint string) {
	k := keyFrom(r)
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "cannot read body")
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	modelName, _ := req["model"].(string)
	if modelName == "" {
		writeErr(w, http.StatusBadRequest, "missing_model", "model field is required")
		return
	}
	if err := s.checkAllowed(k, modelName); err != nil {
		writeErr(w, http.StatusForbidden, "model_forbidden", err.Error())
		return
	}
	clientStream, _ := req["stream"].(bool)
	stream := clientStream

	native := proxy.Route(modelName)
	upstreamPath, convertBody, convertResp := plan(endpoint, native)
	if upstreamPath == "" {
		writeErr(w, http.StatusBadRequest, "protocol_mismatch", "model "+modelName+" must be used via /v1"+nativePath(native))
		return
	}

	// 匿名免费层：强制流式 + 注入闸门工具形状（绕过 403 FreeTierError）。
	// 闸门要求请求体 stream 字段为 true（Accept 头不够）。
	anonymous := s.client.Key == ""
	if anonymous {
		stream = true
		req["stream"] = true
		body, _ = json.Marshal(req)
	}

	outBody := body
	if convertBody {
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
		var converted map[string]any
		if endpoint == "chat" {
			converted = proxy.OpenAItoAnthropicBody(m)
		} else {
			converted = proxy.AnthropicToOpenAIBody(m)
		}
		outBody, _ = json.Marshal(converted)
	}

	// 匿名免费层：上游若走 chat/messages，补充闸门工具声明
	if anonymous && (upstreamPath == "/chat/completions" || upstreamPath == "/messages") {
		anthropicBody := upstreamPath == "/messages"
		var injected bool
		outBody, injected = proxy.InjectGateTools(outBody, anthropicBody)
		s.log.Debug("gate-inject", "model", modelName, "injected", injected, "outLen", len(outBody), "anonymous", anonymous)
	}

	extra := make(http.Header)
	extra.Set("Content-Type", "application/json")
	if anonymous {
		extra.Set("Accept", "text/event-stream")
	} else if ua := r.Header.Get("Accept"); ua != "" {
		extra.Set("Accept", ua)
	}
	if upstreamPath == "/messages" {
		extra.Set("anthropic-version", "2023-06-01")
	}
	session := s.client.Identity.Session(r.Header.Get("x-opencode-session"), string(body))
	extra.Set("x-opencode-session", session)
	if prj := r.Header.Get("x-opencode-project"); prj != "" {
		extra.Set("x-opencode-project", prj)
	}

	s.dispatchToUpstream(w, r, k, stream, clientStream, modelName, session, endpoint, native, upstreamPath, outBody, extra, convertResp)
}

func nativePath(native string) string {
	switch native {
	case "messages":
		return "/messages"
	case "responses":
		return "/responses"
	default:
		return "/chat/completions"
	}
}

// plan 依据客户端端点与模型原生协议决定上游路径是否需转换请求/响应。
func plan(endpoint, native string) (path string, convertBody, convertResp bool) {
	if endpoint == native {
		return nativePath(endpoint), false, false
	}
	switch {
	case endpoint == "chat" && native == "messages":
		return "/messages", true, true
	case endpoint == "messages" && native == "chat":
		return "/chat/completions", true, true
	case native == "google":
		return "", false, false
	}
	return "", false, false
}

func (s *Server) checkAllowed(k *auth.Key, model string) error {
	allowed := modelAllowlist(k)
	if allowed == nil {
		return nil
	}
	for _, m := range allowed {
		if m == model {
			return nil
		}
	}
	return &forbiddenErr{msg: "model not allowed for this key"}
}

type forbiddenErr struct{ msg string }

func (e *forbiddenErr) Error() string { return e.msg }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"type": "invalid_request_error", "code": code, "message": msg},
	})
}
