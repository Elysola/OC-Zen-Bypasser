package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var idCounter atomic.Uint64

// openCodeID 生成 OpenCode 客户端风格的标识：prefix_ + 12 hex + 14 base62。
// 12 hex 来自 (unix-ms<<12|counter) 低 48 位，invert 时按位取反（会话号新者在前）。
// tail 14 位 base62 在 seed 非空时由 sha256(seed) 确定性派生（保持对话粘性），否则加密随机。
func openCodeID(prefix string, invert bool, seed string) string {
	ts := uint64(time.Now().UnixMilli())
	v := (ts << 12) | (idCounter.Add(1) & 0xFFF)
	v &= 0xFFFFFFFFFFFF
	if invert {
		v = ^v & 0xFFFFFFFFFFFF
	}
	hexPart := fmt.Sprintf("%012x", v)

	var tail []byte
	if seed != "" {
		sum := sha256.Sum256([]byte(seed))
		tail = make([]byte, 14)
		for i := range tail {
			tail[i] = base62[sum[i]%62]
		}
	} else {
		raw := make([]byte, 14)
		_, _ = rand.Read(raw)
		tail = make([]byte, 14)
		for i := range tail {
			tail[i] = base62[int(raw[i])%62]
		}
	}
	return prefix + "_" + hexPart + string(tail)
}

type Identity struct {
	mu          sync.Mutex
	rotatedAt   time.Time
	rotateEvery time.Duration
	rotator     string
	project     string
	version     string
	goos        string
	goarch      string
}

func NewIdentity(rotateEvery time.Duration, project string, version string, goos, goarch string) *Identity {
	if rotateEvery <= 0 {
		rotateEvery = 5 * time.Minute
	}
	if project == "" {
		project = "oc-zen-bypasser"
	}
	return &Identity{
		rotateEvery: rotateEvery,
		project:     project,
		version:     version,
		goos:        goos,
		goarch:      goarch,
		rotatedAt:   time.Now(),
		rotator:     randomHex(4),
	}
}

func stableID(prefix, signal string) string {
	sum := sha256.Sum256([]byte(signal))
	return prefix + "_" + hex.EncodeToString(sum[:6])
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (id *Identity) maybeRotate() {
	if time.Since(id.rotatedAt) > id.rotateEvery {
		id.rotatedAt = time.Now()
		id.rotator = randomHex(4)
	}
}

func (id *Identity) Session(clientHeader, bodySignal string) string {
	id.mu.Lock()
	defer id.mu.Unlock()
	if clientHeader != "" {
		return clientHeader
	}
	id.maybeRotate()
	seed := id.rotator
	if bodySignal != "" {
		seed += bodySignal
	}
	return openCodeID("ses", true, seed)
}

func (id *Identity) Request() string {
	return openCodeID("msg", false, "")
}

func (id *Identity) Project() string {
	id.mu.Lock()
	defer id.mu.Unlock()
	return stableID("prj", id.project+id.rotator)
}

func (id *Identity) UserAgent() string {
	return "opencode/" + id.version + " ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.2"
}

func bodySignal(data []byte) string {
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		return ""
	}
	if cid, ok := body["conversation_id"].(string); ok && cid != "" {
		return cid
	}
	if meta, ok := body["metadata"].(map[string]any); ok {
		if sid, ok := meta["session_id"].(string); ok && sid != "" {
			return sid
		}
	}
	if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
		if first, ok := msgs[0].(map[string]any); ok {
			if content, ok := first["content"].(string); ok && content != "" {
				return strings.TrimSpace(content)
			}
		}
	}
	return ""
}