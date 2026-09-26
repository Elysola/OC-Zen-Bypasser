package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ---- OpenAI chat/completions <-> Anthropic messages 请求转换 ----

func OpenAItoAnthropicBody(body map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		switch k {
		case "messages":
			continue
		case "model":
			out["model"] = v
		case "max_tokens", "max_completion_tokens":
			out["max_tokens"] = v
		case "temperature", "top_p", "top_k", "metadata", "stream":
			out[k] = v
		case "stop":
			out["stop_sequences"] = v
		case "tools":
			out["tools"] = openAIToolsToAnthropic(v)
		case "tool_choice":
			out["tool_choice"] = openAIToolChoiceToAnthropic(v)
		case "stream_options", "n", "logit_bias", "logprobs", "user", "seed", "frequency_penalty", "presence_penalty", "response_format":
			// 不支持的字段，丢弃或透传
		default:
			out[k] = v
		}
	}
	out["messages"], out["system"] = splitSystemMessages(body["messages"])
	return out
}

func splitSystemMessages(v any) ([]any, any) {
	msgs, ok := v.([]any)
	if !ok {
		return []any{}, nil
	}
	var sys []string
	var rest []any
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			rest = append(rest, m)
			continue
		}
		if msg["role"] == "system" {
			sys = append(sys, contentToString(msg["content"]))
			continue
		}
		rest = append(rest, openAIMessageToAnthropic(msg))
	}
	var system any
	switch len(sys) {
	case 0:
	case 1:
		system = sys[0]
	default:
		system = strings.Join(sys, "\n\n")
	}
	return rest, system
}

func openAIMessageToAnthropic(msg map[string]any) map[string]any {
	role, _ := msg["role"].(string)
	out := map[string]any{"role": role}
	switch {
	case role == "assistant" && msg["tool_calls"] != nil:
		var blocks []any
		if c, ok := msg["content"]; ok && c != nil {
			blocks = append(blocks, openAIContentToBlocks(c)...)
		}
		for _, tc := range msg["tool_calls"].([]any) {
			tcm := tc.(map[string]any)
			fn := tcm["function"].(map[string]any)
			blocks = append(blocks, map[string]any{
				"type": "tool_use",
				"id":   tcm["id"],
				"name": fn["name"],
				"input": parseJSONString(fn["arguments"]),
			})
		}
		out["content"] = blocks
	case role == "tool":
		out["role"] = "user"
		out["content"] = []any{map[string]any{
			"type":        "tool_result",
			"tool_use_id": msg["tool_call_id"],
			"content":     toolResultContent(msg["content"]),
		}}
	default:
		if c, ok := msg["content"]; ok && c != nil {
			out["content"] = openAIContentToBlocks(c)
		} else {
			out["content"] = []any{}
		}
	}
	return out
}

func toolResultContent(v any) any {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func openAIContentToBlocks(v any) []any {
	switch c := v.(type) {
	case string:
		if c == "" {
			return []any{}
		}
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		var blocks []any
		for _, part := range c {
			p, ok := part.(map[string]any)
			if !ok {
				continue
			}
			switch p["type"] {
			case "text":
				blocks = append(blocks, map[string]any{"type": "text", "text": p["text"]})
			case "image_url":
				blocks = append(blocks, imageURLToAnthropic(p["image_url"]))
			case "input_audio":
				blocks = append(blocks, map[string]any{
					"type": "audio",
					"source": map[string]any{
						"type":     "base64",
						"media_type": p["input_audio"].(map[string]any)["format"],
						"data":     p["input_audio"].(map[string]any)["data"],
					},
				})
			default:
				blocks = append(blocks, p)
			}
		}
		return blocks
	}
	return []any{}
}

func imageURLToAnthropic(v any) map[string]any {
	m, _ := v.(map[string]any)
	url, _ := m["url"].(string)
	if strings.HasPrefix(url, "data:image/") {
		meta, b64, _ := strings.Cut(url, ";base64,")
		mediaType := strings.TrimPrefix(meta, "data:")
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mediaType,
				"data":       b64,
			},
		}
	}
	return map[string]any{
		"type": "image",
		"source": map[string]any{"type": "url", "url": url},
	}
}

func openAIToolsToAnthropic(v any) []any {
	var out []any
	tools, _ := v.([]any)
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		if tm["type"] != "function" {
			continue
		}
		fn, _ := tm["function"].(map[string]any)
		out = append(out, map[string]any{
			"name":         fn["name"],
			"description":  fn["description"],
			"input_schema": fn["parameters"],
		})
	}
	return out
}

func openAIToolChoiceToAnthropic(v any) any {
	switch c := v.(type) {
	case string:
		switch c {
		case "none":
			return map[string]any{"type": "none"}
		case "auto":
			return map[string]any{"type": "auto"}
		case "required":
			return map[string]any{"type": "any"}
		}
	case map[string]any:
		if c["type"] == "function" {
			if fn, ok := c["function"].(map[string]any); ok {
				if name, ok := fn["name"].(string); ok {
					return map[string]any{"type": "tool", "name": name}
				}
			}
		}
	}
	return map[string]any{"type": "auto"}
}

func AnthropicToOpenAIBody(body map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		switch k {
		case "messages", "system":
			continue
		case "model":
			out["model"] = v
		case "max_tokens":
			out["max_tokens"] = v
		case "stop_sequences":
			out["stop"] = v
		case "tools":
			out["tools"] = anthropicToolsToOpenAI(v)
		case "tool_choice":
			out["tool_choice"] = anthropicToolChoiceToOpenAI(v)
		case "temperature", "top_p", "top_k", "metadata", "stream", "thinking":
			out[k] = v
		default:
			out[k] = v
		}
	}
	out["messages"] = anthropicMessagesToOpenAI(body["messages"], body["system"])
	return out
}

func anthropicMessagesToOpenAI(msgsV, systemV any) []any {
	var out []any
	if s, ok := systemV.(string); ok && s != "" {
		out = append(out, map[string]any{"role": "system", "content": s})
	}
	msgs, _ := msgsV.([]any)
	for _, m := range msgs {
		msg, _ := m.(map[string]any)
		role, _ := msg["role"].(string)
		if role == "user" && msg["content"] != nil {
			if blocks, ok := msg["content"].([]any); ok && len(blocks) > 0 {
				if hasToolResult(blocks) {
					out = append(out, blocksToToolMessages(blocks)...)
					continue
				}
			}
		}
		out = append(out, map[string]any{
			"role":    role,
			"content": anthropicBlocksToOpenAIContent(msg["content"], role),
		})
	}
	return out
}

func hasToolResult(blocks []any) bool {
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok && m["type"] == "tool_result" {
			return true
		}
	}
	return false
}

func blocksToToolMessages(blocks []any) []any {
	var out []any
	for _, b := range blocks {
		m, _ := b.(map[string]any)
		switch m["type"] {
		case "tool_result":
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": m["tool_use_id"],
				"content":      m["content"],
			})
		default:
			out = append(out, map[string]any{
				"role":    "user",
				"content": []any{b},
			})
		}
	}
	return out
}

func anthropicBlocksToOpenAIContent(v any, role string) any {
	blocks, ok := v.([]any)
	if !ok {
		return v
	}
	var textParts []string
	var toolCalls []any
	var parts []any
	for _, b := range blocks {
		bm, _ := b.(map[string]any)
		switch bm["type"] {
		case "text":
			textParts = append(textParts, fmt.Sprintf("%v", bm["text"]))
			parts = append(parts, bm)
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
		case "image":
			parts = append(parts, anthropicImageToOpenAI(bm))
		default:
			parts = append(parts, bm)
		}
	}
	if role == "assistant" && len(toolCalls) > 0 {
		out := map[string]any{
			"content":    strings.Join(textParts, "\n"),
			"tool_calls": toolCalls,
		}
		return []any{out}
	}
	if len(textParts) == len(parts) && len(parts) > 0 {
		return strings.Join(textParts, "\n")
	}
	return parts
}

func anthropicImageToOpenAI(bm map[string]any) map[string]any {
	src, _ := bm["source"].(map[string]any)
	if src["type"] == "base64" {
		return map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": fmt.Sprintf("data:%v;base64,%v", src["media_type"], src["data"]),
			},
		}
	}
	return map[string]any{
		"type": "image_url",
		"image_url": map[string]any{"url": src["url"]},
	}
}

func anthropicToolsToOpenAI(v any) []any {
	var out []any
	tools, _ := v.([]any)
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        tm["name"],
				"description": tm["description"],
				"parameters":  tm["input_schema"],
			},
		})
	}
	return out
}

func anthropicToolChoiceToOpenAI(v any) any {
	m, _ := v.(map[string]any)
	switch m["type"] {
	case "none":
		return "none"
	case "any":
		return "required"
	case "tool":
		return map[string]any{
			"type": "function",
			"function": map[string]any{"name": m["name"]},
		}
	default:
		return "auto"
	}
}

func parseJSONString(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	var out any
	if err := json.Unmarshal([]byte(s), &out); err == nil {
		return out
	}
	return v
}

func contentToString(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, part := range c {
			if m, ok := part.(map[string]any); ok && m["type"] == "text" {
				b.WriteString(fmt.Sprintf("%v", m["text"]))
			}
		}
		return b.String()
	}
	return ""
}
