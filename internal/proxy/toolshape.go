package proxy

import (
	"encoding/json"
	"sync"
)

// 免费层闸门要求的核心工具名集合（真实 OpenCode 客户端最小工具面）。
// 实测（对 opencode.ai/zen/v1 二分）：请求体 tools 必须含这 7 个工具（真实 schema），
// 否则 403 FreeTierError。同名前缀工具由客户端传入则不重复注入。
var gateToolNames = []string{"bash", "read", "edit", "glob", "grep", "task", "write"}

var (
	gateOnce    sync.Once
	gateTools   []map[string]any
	gateByName  map[string]map[string]any
)

func loadGateTools() {
	gateOnce.Do(func() {
		if err := json.Unmarshal(gateToolJSON, &gateTools); err == nil {
			gateByName = make(map[string]map[string]any, len(gateTools))
			for _, t := range gateTools {
				if fn, ok := t["function"].(map[string]any); ok {
					if name, ok := fn["name"].(string); ok {
						gateByName[name] = t
					}
				}
			}
		}
		if gateByName == nil {
			gateByName = map[string]map[string]any{}
		}
	})
}

// InjectGateTools 向请求体 tools 注入闸门必需核心工具声明（OpenAI chat / Anthropic messages 两种格式）。
// 已存在同名工具则跳过。返回是否发生注入。
func InjectGateTools(body []byte, anthropic bool) ([]byte, bool) {
	loadGateTools()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body, false
	}
	existing := map[string]bool{}
	if tools, ok := m["tools"].([]any); ok {
		for _, t := range tools {
			tm, _ := t.(map[string]any)
			if anthropic {
				if name, ok := tm["name"].(string); ok {
					existing[name] = true
				}
			} else {
				if fn, ok := tm["function"].(map[string]any); ok {
					if name, ok := fn["name"].(string); ok {
						existing[name] = true
					}
				}
			}
		}
	}
	var added []any
	for _, name := range gateToolNames {
		if existing[name] {
			continue
		}
		tool := gateByName[name]
		if tool == nil {
			continue
		}
		if anthropic {
			fn, _ := tool["function"].(map[string]any)
			params, _ := fn["parameters"].(map[string]any)
			props, _ := params["properties"].(map[string]any)
			req, _ := params["required"].([]any)
			added = append(added, map[string]any{
				"name":         name,
				"description":  fn["description"],
				"input_schema": map[string]any{"type": "object", "properties": props, "required": req},
			})
		} else {
			added = append(added, tool)
		}
	}
	if len(added) == 0 {
		return body, false
	}
	existingList, _ := m["tools"].([]any)
	if existingList == nil {
		existingList = []any{}
	}
	m["tools"] = append(existingList, added...)
	out, err := json.Marshal(m)
	if err != nil {
		return body, false
	}
	return out, true
}