package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/rhencloud/oc-zen-bypasser/internal/auth"
	"github.com/rhencloud/oc-zen-bypasser/internal/proxy"
	"github.com/rhencloud/oc-zen-bypasser/internal/stats"
)

const directLabel = "direct"

func (s *Server) dispatchToUpstream(w http.ResponseWriter, r *http.Request, k *auth.Key, stream, clientStream bool,
	modelName, session, endpoint, native string, upstreamPath string, outBody []byte, extra http.Header, convertResp bool) {

	keyName := "unknown"
	if k != nil {
		keyName = k.Name
	}
	st := s.stats

	// 请求起始
	st.Inc(stats.Key, keyName, "request")
	st.Inc(stats.Model, modelName, "request")
	st.Inc(stats.Session, session, "request")

	maxRetries := s.cfg.Retry.MaxRetries
	cooldown := s.cfg.Retry.Cooldown
	var rateLimited bool

	for attempt := 0; attempt <= maxRetries; attempt++ {
		label := directLabel
		proxyURL := ""
		if p, err := s.pool.Next(); err == nil {
			proxyURL = p
			label = p
		}
		st.Inc(stats.Proxy, label, "request")
		if attempt > 0 {
			st.Inc(stats.Key, keyName, "retry")
			st.Inc(stats.Model, modelName, "retry")
			st.Inc(stats.Session, session, "retry")
		}

		ctx := r.Context()
		cancel := func() {}
		if !stream {
			ctx, cancel = context.WithTimeout(ctx, s.cfg.Timeout.Total)
		}
		resp, err := s.client.Do(ctx, upstreamPath, outBody, proxyURL, stream, extra)
		if err != nil {
			cancel()
			s.pool.MarkFail(label, cooldown)
			st.Inc(stats.Proxy, label, "error")
			s.log.Warn("upstream transport error", "attempt", attempt, "proxy", label, "err", err.Error())
			continue
		}

		if isRetryable(resp.StatusCode, s.cfg.Retry.RetryStatuses) {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			cancel()
			s.pool.MarkFail(label, cooldown)
			st.Inc(stats.Proxy, label, "fail")
			if resp.StatusCode == http.StatusTooManyRequests {
				rateLimited = true
			}
			st.Inc(stats.Key, keyName, "retry")
			st.Inc(stats.Model, modelName, "retry")
			st.Inc(stats.Session, session, "retry")
			s.log.Warn("upstream retryable status", "attempt", attempt, "proxy", label, "status", resp.StatusCode)
			continue
		}

		s.pool.MarkSuccess(label)
		s.serveUpstreamResponse(w, r, resp, stream, clientStream, endpoint, native, convertResp, modelName, keyName, session)
		cancel()
		st.Inc(stats.Key, keyName, "success")
		st.Inc(stats.Model, modelName, "success")
		st.Inc(stats.Session, session, "success")
		st.Inc(stats.Proxy, label, "success")
		return
	}

	st.Inc(stats.Key, keyName, "fail")
	st.Inc(stats.Model, modelName, "fail")
	st.Inc(stats.Session, session, "fail")
	if rateLimited {
		writeErr(w, http.StatusTooManyRequests, "rate_limit_exhausted", "upstream rate limit exceeded on all proxies")
		return
	}
	writeErr(w, http.StatusBadGateway, "upstream_error", "upstream request failed after retries")
}

func (s *Server) serveUpstreamResponse(w http.ResponseWriter, r *http.Request, resp *http.Response,
	stream, clientStream bool, endpoint, native string, convertResp bool, modelName, keyName, session string) {
	contentType := resp.Header.Get("Content-Type")
	isSSE := stream || isEventStream(contentType)
	defer resp.Body.Close()

	if res := resp.StatusCode; res != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(res)
		_, _ = w.Write(body)
		return
	}

	if !isSSE {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if err != nil {
			writeErr(w, http.StatusBadGateway, "upstream_error", "failed reading upstream body")
			return
		}
		s.writeJSONResponse(w, body, endpoint, convertResp, modelName)
		return
	}

	if !clientStream {
		// 强制流式（匿名层闸门）但客户端要非流式：累积上游 SSE 后转 JSON
		upstreamOpenAI := true
		if convertResp {
			upstreamOpenAI = endpoint == "messages"
		} else {
			upstreamOpenAI = endpoint == "chat"
		}
		var body []byte
		var err error
		if upstreamOpenAI {
			body, err = proxy.SSEOpenAIToJSON(resp.Body)
		} else {
			body, err = proxy.SSEAnthropicToJSON(resp.Body)
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, "upstream_error", "failed accumulating stream")
			return
		}
		s.writeJSONResponse(w, body, endpoint, convertResp, modelName)
		return
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	var err error
	switch {
	case convertResp && endpoint == "chat":
		err = proxy.ConvertAnthropicStreamToOpenAI(resp.Body, w, modelName)
	case convertResp && endpoint == "messages":
		err = proxy.ConvertOpenAIStreamToAnthropic(resp.Body, w, modelName)
	default:
		err = proxy.CopySSERewriteModel(resp.Body, w, modelName)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		s.log.Warn("stream copy error", "err", err.Error())
	}
}

func (s *Server) writeJSONResponse(w http.ResponseWriter, body []byte, endpoint string, convertResp bool, modelName string) {
	if convertResp {
		var m map[string]any
		if json.Unmarshal(body, &m) == nil {
			if endpoint == "chat" {
				m = proxy.AnthropicResponseToOpenAI(m)
			} else {
				m = proxy.OpenAIChatResponseToAnthropic(m)
			}
			body, _ = json.Marshal(m)
		}
	}
	body = proxy.RewriteModelJSON(body, modelName)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func isRetryable(status int, statuses []int) bool {
	for _, s := range statuses {
		if status == s {
			return true
		}
	}
	return false
}

func isEventStream(ct string) bool {
	i := 0
	for i < len(ct) && ct[i] != ';' && ct[i] != ',' && ct[i] != ' ' {
		i++
	}
	return string(ct[:i]) == "text/event-stream"
}