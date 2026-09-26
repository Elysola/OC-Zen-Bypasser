package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ---- 非流式响应转换 ----

func OpenAIChatResponseToAnthropic(body map[string]any) map[string]any {
	out := map[string]any{
		"id":      body["id"],
		"type":    "message",
		"role":    "assistant",
		"model":   body["model"],
		"content": []any{},
	}
	if created, ok := body["created"].(float64); ok {
		out["created_at"] = created
	}
	if usage, ok := body["usage"].(map[string]any); ok {
		out["usage"] = map[string]any{
			"input_tokens":  usage["prompt_tokens"],
			"output_tokens": usage["completion_tokens"],
		}
	}
	choices, _ := body["choices"].([]any)
	if len(choices) > 0 {
		ch, _ := choices[0].(map[string]any)
		msg, _ := ch["message"].(map[string]any)
		out["content"] = openAIMessageToBlocks(msg)
		out["stop_reason"] = openAIFinishReasonToAnthropic(ch["finish_reason"])
	}
	return out
}

func openAIMessageToBlocks(msg map[string]any) []any {
	var blocks []any
	if c, ok := msg["content"]; ok && c != nil {
		blocks = append(blocks, openAIContentToBlocks(c)...)
	}
	if tcs, ok := msg["tool_calls"].([]any); ok {
		for _, tc := range tcs {
			tcm, _ := tc.(map[string]any)
			fn, _ := tcm["function"].(map[string]any)
			blocks = append(blocks, map[string]any{
				"type":  "tool_use",
				"id":    tcm["id"],
				"name":  fn["name"],
				"input": parseJSONString(fn["arguments"]),
			})
		}
	}
	if len(blocks) == 0 {
		return []any{map[string]any{"type": "text", "text": ""}}
	}
	return blocks
}

func openAIFinishReasonToAnthropic(v any) any {
	switch v {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter":
		return "refusal"
	}
	return v
}

func AnthropicResponseToOpenAI(body map[string]any) map[string]any {
	content, _ := body["content"].([]any)
	msg := anthropicBlocksToOpenAIMessage(content)
	out := map[string]any{
		"id":      body["id"],
		"object":  "chat.completion",
		"created": 0,
		"model":   body["model"],
		"choices": []any{map[string]any{
			"index":         0,
			"message":       msg,
			"finish_reason": anthropicStopReasonToOpenAI(body["stop_reason"]),
		}},
	}
	if usage, ok := body["usage"].(map[string]any); ok {
		in, _ := usage["input_tokens"].(float64)
		on, _ := usage["output_tokens"].(float64)
		out["usage"] = map[string]any{
			"prompt_tokens":     in,
			"completion_tokens": on,
			"total_tokens":      in + on,
		}
	}
	return out
}

func anthropicBlocksToOpenAIMessage(blocks []any) map[string]any {
	var textParts []string
	var toolCalls []any
	for _, b := range blocks {
		bm, _ := b.(map[string]any)
		switch bm["type"] {
		case "text":
			textParts = append(textParts, fmt.Sprintf("%v", bm["text"]))
		case "tool_use":
			args, _ := json.Marshal(bm["input"])
			toolCalls = append(toolCalls, map[string]any{
				"id":   bm["id"],
				"type": "function",
				"function": map[string]any{
					"name":      bm["name"],
					"arguments": string(args),
				},
			})
		}
	}
	msg := map[string]any{
		"role":    "assistant",
		"content": strings.Join(textParts, "\n"),
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return msg
}

func anthropicStopReasonToOpenAI(v any) any {
	switch v {
	case "end_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	}
	return v
}

// ---- 流式响应转换 ----

type sseEvent struct {
	event string
	data  string
}

type sseScanner struct {
	s *bufio.Scanner
}

func newSSEScanner(r io.Reader) *sseScanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if atEOF && len(data) == 0 {
			return 0, nil, nil
		}
		if i := bytes.Index(data, []byte("\n\n")); i >= 0 {
			return i + 2, data[:i], nil
		}
		if i := bytes.Index(data, []byte("\r\n\r\n")); i >= 0 {
			return i + 4, data[:i], nil
		}
		if atEOF {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	return &sseScanner{s: sc}
}

func (ss *sseScanner) next() (sseEvent, bool) {
	if !ss.s.Scan() {
		return sseEvent{}, false
	}
	ev := sseEvent{}
	for _, line := range strings.Split(string(ss.s.Bytes()), "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "event:"):
			ev.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			ev.data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	return ev, true
}

func writeSSE(w io.Writer, ev sseEvent) error {
	var b bytes.Buffer
	if ev.event != "" {
		b.WriteString("event: ")
		b.WriteString(ev.event)
		b.WriteString("\n")
	}
	b.WriteString("data: ")
	b.WriteString(ev.data)
	b.WriteString("\n\n")
	_, err := w.Write(b.Bytes())
	return err
}

func writeSSEData(w io.Writer, data string) error {
	return writeSSE(w, sseEvent{data: data})
}

// OpenAI SSE stream -> Anthropic SSE events
type openAIStreamToAnthropic struct {
	in      *sseScanner
	w       io.Writer
	outModel string
	started bool
	toolIdx map[int]bool
}

func ConvertOpenAIStreamToAnthropic(r io.Reader, w io.Writer, outModel string) error {
	c := &openAIStreamToAnthropic{
		in:       newSSEScanner(r),
		w:        w,
		outModel: outModel,
		started:  false,
		toolIdx:  map[int]bool{},
	}
	for {
		ev, ok := c.in.next()
		if !ok {
			break
		}
		if ev.data == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(ev.data), &chunk); err != nil {
			continue
		}
		if c.outModel == "" {
			if m, ok := chunk["model"].(string); ok {
				c.outModel = m
			}
		}
		if !c.started {
			msg := map[string]any{
				"type":  "message",
				"role":  "assistant",
				"model": c.outModel,
			}
			c.emit("message_start", map[string]any{"message": msg})
			c.started = true
		}
		c.processChunk(chunk)
	}
	c.emit("message_delta", map[string]any{
		"delta":       map[string]any{"stop_reason": "end_turn"},
		"usage":       map[string]any{"output_tokens": 0},
	})
	c.emit("message_stop", map[string]any{})
	return nil
}

func (c *openAIStreamToAnthropic) emit(event string, data map[string]any) {
	b, _ := json.Marshal(data)
	_ = writeSSE(c.w, sseEvent{event: event, data: string(b)})
}

func (c *openAIStreamToAnthropic) processChunk(chunk map[string]any) {
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	ch, _ := choices[0].(map[string]any)
	delta, _ := ch["delta"].(map[string]any)
	if content, ok := delta["content"].(string); ok && content != "" {
		c.emit("content_block_start", map[string]any{
			"index": 0,
			"content_block": map[string]any{"type": "text", "text": ""},
		})
		c.emit("content_block_delta", map[string]any{
			"index": 0,
			"delta": map[string]any{"type": "text_delta", "text": content},
		})
		c.emit("content_block_stop", map[string]any{"index": 0})
	}
	if tcs, ok := delta["tool_calls"].([]any); ok {
		for _, tc := range tcs {
			tcm, _ := tc.(map[string]any)
			idx := int(tcm["index"].(float64))
			if !c.toolIdx[idx] {
				c.toolIdx[idx] = true
				c.emit("content_block_start", map[string]any{
					"index": idx + 1,
					"content_block": map[string]any{
						"type": "tool_use",
						"id":   tcm["id"],
					},
				})
			}
			if fn, ok := tcm["function"].(map[string]any); ok {
				if name, ok := fn["name"].(string); ok && name != "" {
					c.emit("content_block_delta", map[string]any{
						"index": idx + 1,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": name},
					})
				}
				if args, ok := fn["arguments"].(string); ok && args != "" {
					c.emit("content_block_delta", map[string]any{
						"index": idx + 1,
						"delta": map[string]any{"type": "input_json_delta", "partial_json": args},
					})
				}
			}
			c.emit("content_block_stop", map[string]any{"index": idx + 1})
		}
	}
}

// Anthropic SSE events -> OpenAI SSE stream
type anthropicStreamToOpenAI struct {
	in      *sseScanner
	w       io.Writer
	model   string
	toolIdx map[int]map[string]any
}

func ConvertAnthropicStreamToOpenAI(r io.Reader, w io.Writer, outModel string) error {
	c := &anthropicStreamToOpenAI{
		in:      newSSEScanner(r),
		w:       w,
		model:   outModel,
		toolIdx: map[int]map[string]any{},
	}
	finish := "stop"
	for {
		ev, ok := c.in.next()
		if !ok {
			break
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(ev.data), &data); err != nil {
			continue
		}
		switch ev.event {
		case "message_start":
			if c.model == "" {
				if msg, ok := data["message"].(map[string]any); ok {
					if m, ok := msg["model"].(string); ok {
						c.model = m
					}
				}
			}
			c.emitRole()
		case "content_block_start":
			idx := int(data["index"].(float64))
			cb, _ := data["content_block"].(map[string]any)
			if cb["type"] == "tool_use" {
				c.toolIdx[idx] = map[string]any{"id": cb["id"], "name": cb["name"]}
				c.emitToolStart(idx, cb["id"], cb["name"])
			}
		case "content_block_delta":
			idx := int(data["index"].(float64))
			delta, _ := data["delta"].(map[string]any)
			switch delta["type"] {
			case "text_delta":
				c.emitContent(fmt.Sprintf("%v", delta["text"]))
			case "input_json_delta":
				if m, ok := c.toolIdx[idx]; ok {
					c.emitToolArgs(idx, fmt.Sprintf("%v", delta["partial_json"]), m)
				}
			}
		case "message_delta":
			if d, ok := data["delta"].(map[string]any); ok {
				if sr, ok := d["stop_reason"].(string); ok {
					finish = anthropicStopReasonToOpenAI(sr).(string)
				}
			}
		case "message_stop":
			// fallthrough
		}
	}
	c.emitFinal(finish)
	return nil
}

func (c *anthropicStreamToOpenAI) emit(data string) {
	_ = writeSSEData(c.w, data)
}

func (c *anthropicStreamToOpenAI) emitRole() {
	c.emit(`{"id":"` + "chatcmpl" + `","object":"chat.completion.chunk","created":0,"model":"` + c.model + `","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`)
}

func (c *anthropicStreamToOpenAI) emitContent(text string) {
	c.emit(`{"id":"chatcmpl","object":"chat.completion.chunk","created":0,"model":"` + c.model + `","choices":[{"index":0,"delta":{"content":` + jsonString(text) + `},"finish_reason":null}]}`)
}

func (c *anthropicStreamToOpenAI) emitToolStart(idx int, id, name any) {
	c.emit(`{"id":"chatcmpl","object":"chat.completion.chunk","created":0,"model":"` + c.model + `","choices":[{"index":0,"delta":{"tool_calls":[{"index":` + fmt.Sprint(idx) + `,"id":` + jsonString(fmt.Sprintf("%v", id)) + `,"type":"function","function":{"name":` + jsonString(fmt.Sprintf("%v", name)) + `,"arguments":""}}]},"finish_reason":null}]}`)
}

func (c *anthropicStreamToOpenAI) emitToolArgs(idx int, args string, m map[string]any) {
	c.emit(`{"id":"chatcmpl","object":"chat.completion.chunk","created":0,"model":"` + c.model + `","choices":[{"index":0,"delta":{"tool_calls":[{"index":` + fmt.Sprint(idx) + `,"id":` + jsonString(fmt.Sprintf("%v", m["id"])) + `,"function":{"arguments":` + jsonString(args) + `}}]},"finish_reason":null}]}`)
}

func (c *anthropicStreamToOpenAI) emitFinal(finish string) {
	c.emit(`{"id":"chatcmpl","object":"chat.completion.chunk","created":0,"model":"` + c.model + `","choices":[{"index":0,"delta":{},"finish_reason":` + jsonString(finish) + `}]}`)
	c.emit("[DONE]")
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// CopySSERewriteModel 透传 SSE 流，仅改写每行 data 中的 model 字段。
func CopySSERewriteModel(r io.Reader, w io.Writer, modelName string) error {
	ss := newSSEScanner(r)
	for {
		ev, ok := ss.next()
		if !ok {
			break
		}
		if ev.data != "" && ev.data != "[DONE]" && modelName != "" {
			var m map[string]any
			if json.Unmarshal([]byte(ev.data), &m) == nil {
				m["model"] = modelName
				if b, err := json.Marshal(m); err == nil {
					ev.data = string(b)
				}
			}
		}
		if err := writeSSE(w, ev); err != nil {
			return err
		}
	}
	return nil
}

// RewriteModelJSON 改写非流式 JSON 响应的 model 字段。
func RewriteModelJSON(body []byte, modelName string) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	m["model"] = modelName
	if b, err := json.Marshal(m); err == nil {
		return b
	}
	return body
}

// SSEOpenAIToJSON 把 OpenAI 风格 SSE 流聚合成单个非流式 JSON 响应。
func SSEOpenAIToJSON(r io.Reader) ([]byte, error) {
	var acc struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		Model   string `json:"model"`
		Choices []struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role      string          `json:"role"`
				Content   string          `json:"content"`
				ToolCalls []map[string]any `json:"tool_calls,omitempty"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	acc.Object = "chat.completion"
	ss := newSSEScanner(r)
	for {
		ev, ok := ss.next()
		if !ok || ev.data == "[DONE]" {
			break
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(ev.data), &chunk); err != nil {
			continue
		}
		if id, ok := chunk["id"].(string); ok && acc.ID == "" {
			acc.ID = id
		}
		if model, ok := chunk["model"].(string); ok {
			acc.Model = model
		}
		if created, ok := chunk["created"].(float64); ok {
			acc.Created = int64(created)
		}
		if usage, ok := chunk["usage"].(map[string]any); ok {
			if p, ok := usage["prompt_tokens"].(float64); ok {
				acc.Usage.PromptTokens = int(p)
			}
			if c, ok := usage["completion_tokens"].(float64); ok {
				acc.Usage.CompletionTokens = int(c)
			}
		}
		choices, _ := chunk["choices"].([]any)
		for _, c := range choices {
			cm, _ := c.(map[string]any)
			idx, _ := cm["index"].(float64)
			finish, _ := cm["finish_reason"].(string)
			delta, _ := cm["delta"].(map[string]any)
			if len(acc.Choices) <= int(idx) {
				acc.Choices = append(acc.Choices, acc.Choices[0:0]...)
				for len(acc.Choices) <= int(idx) {
					acc.Choices = append(acc.Choices, struct {
						Index        int    `json:"index"`
						FinishReason string `json:"finish_reason"`
						Message      struct {
							Role      string          `json:"role"`
							Content   string          `json:"content"`
							ToolCalls []map[string]any `json:"tool_calls,omitempty"`
						} `json:"message"`
					}{})
				}
			}
			ch := &acc.Choices[int(idx)]
			if finish != "" {
				ch.FinishReason = finish
			}
			if role, ok := delta["role"].(string); ok {
				ch.Message.Role = role
			}
			if content, ok := delta["content"].(string); ok {
				ch.Message.Content += content
			}
			if tcs, ok := delta["tool_calls"].([]any); ok {
				for _, tc := range tcs {
					tcm, _ := tc.(map[string]any)
					if tcidx, ok := tcm["index"].(float64); ok {
						for len(ch.Message.ToolCalls) <= int(tcidx) {
							ch.Message.ToolCalls = append(ch.Message.ToolCalls, map[string]any{})
						}
						tcObj := ch.Message.ToolCalls[int(tcidx)]
						if fn, ok := tcm["function"].(map[string]any); ok {
							if name, ok := fn["name"].(string); ok {
								tcObj["name"] = name
							}
							if args, ok := fn["arguments"].(string); ok {
								tcObj["arguments"] = jsonStringOrRaw(tcObj, args)
							}
						}
					}
				}
			}
		}
	}
	acc.Usage.TotalTokens = acc.Usage.PromptTokens + acc.Usage.CompletionTokens
	if len(acc.Choices) == 0 {
		acc.Choices = append(acc.Choices, struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role      string          `json:"role"`
				Content   string          `json:"content"`
				ToolCalls []map[string]any `json:"tool_calls,omitempty"`
			} `json:"message"`
		}{Message: struct {
			Role      string          `json:"role"`
			Content   string          `json:"content"`
			ToolCalls []map[string]any `json:"tool_calls,omitempty"`
		}{Role: "assistant"}})
	}
	return json.Marshal(acc)
}

func jsonStringOrRaw(m map[string]any, args string) string {
	if _, ok := m["arguments"]; ok {
		return m["arguments"].(string) + args
	}
	return args
}

// SSEAnthropicToJSON 把 Anthropic 风格 SSE 流聚合成单个非流式响应。
func SSEAnthropicToJSON(r io.Reader) ([]byte, error) {
	out := map[string]any{
		"type":  "message",
		"role":  "assistant",
		"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
	}
	var content []any
	var stopReason string
	ss := newSSEScanner(r)
	for {
		ev, ok := ss.next()
		if !ok {
			break
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(ev.data), &data); err != nil {
			continue
		}
		switch ev.event {
		case "message_start":
			if msg, ok := data["message"].(map[string]any); ok {
				if id, ok := msg["id"].(string); ok {
					out["id"] = id
				}
				if model, ok := msg["model"].(string); ok {
					out["model"] = model
				}
			}
		case "content_block_start":
			if cb, ok := data["content_block"].(map[string]any); ok {
				content = append(content, cb)
			}
		case "content_block_delta":
			if delta, ok := data["delta"].(map[string]any); ok {
				if idx, ok := data["index"].(float64); ok && int(idx) < len(content) {
					if block, ok := content[int(idx)].(map[string]any); ok {
						if text, ok := delta["text"].(string); ok {
							mergeText(block, text)
						}
						if partial, ok := delta["partial_json"].(string); ok {
							mergeJSON(block, partial)
						}
					}
				}
			}
		case "message_delta":
			if delta, ok := data["delta"].(map[string]any); ok {
				if sr, ok := delta["stop_reason"].(string); ok {
					stopReason = sr
				}
			}
			if usage, ok := data["usage"].(map[string]any); ok {
				if ot, ok := usage["output_tokens"].(float64); ok {
					out["usage"].(map[string]any)["output_tokens"] = int(ot)
				}
			}
		}
	}
	out["content"] = content
	out["stop_reason"] = orDefault(stopReason, "end_turn")
	return json.Marshal(out)
}

func mergeText(block map[string]any, text string) {
	if existing, ok := block["text"].(string); ok {
		block["text"] = existing + text
	} else {
		block["text"] = text
	}
}

func mergeJSON(block map[string]any, partial string) {
	if existing, ok := block["partial_json"].(string); ok {
		block["partial_json"] = existing + partial
	} else {
		block["partial_json"] = partial
	}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
