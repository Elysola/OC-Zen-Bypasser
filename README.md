# OC-Zen-Bypasser

通过IP代理池绕过 OpenCode 免费层（FreeTier）速率限制，反代多种AI协议API供外部程序调用。

## 功能特性

- **多协议镜像**：OpenAI (`/v1/chat/completions`)、Anthropic (`/v1/messages`)、自定义 (`/v1/responses`)
- **免费层绕过**：自动注入7个核心工具 + 强制流式请求 (`stream:true`)
- **代理池管理**：静态列表 + 公共免费代理抓取 + 健康检查 + 自动轮换
- **动态配置**：API key 可在 WebUI 中动态管理，按 key 过滤模型白名单
- **统计面板**：按 key/模型/会话/代理聚合请求统计（成功率、重试次数等）
- **单二进制部署**：Go embed WebUI，无外部依赖
- **多架构容器**：支持 Docker / Podman，多阶段优化到 18MB

## 快速开始

### 从源码运行

```bash
# 克隆仓库
git clone https://github.com/Elysola/OC-Zen-Bypasser.git
cd OC-Zen-Bypasser

# 构建并运行
go build -o oc-zen-bypasser ./cmd/oc-zen-bypasser
./oc-zen-bypasser -config config.example.yaml
```

### 使用 Docker

```bash
# 拉取官方镜像
podman pull ghcr.io/elysola/oc-zen-bypasser:latest

# 运行容器
podman run -d \
  -p 8080:8080 \
  -e OCZEN_ADMIN_TOKEN=your-admin-token \
  -e OCZEN_DB=/data/oczen.db \
  ghcr.io/elysola/oc-zen-bypasser:latest
```

或本地构建：

```bash
docker build -t oc-zen-bypasser:local .
docker run -d -p 8080:8080 -e OCZEN_ADMIN_TOKEN=your-admin-token oc-zen-bypasser:local
```

访问 http://localhost:8080/v1/... 调用 API，http://localhost:8080 访问 WebUI（密码：`your-admin-token`）。

### 使用环境变量

以下环境变量可覆盖配置文件（优先级高于 YAML）：

| 变量名 | 说明 | 示例 |
|--------|------|------|
| `OCZEN_LISTEN` | 主 API 监听地址 | `0.0.0.0:8080` |
| `OCZEN_ADMIN_LISTEN` | WebUI 独立监听地址（默认空，与主 API 共用；填写则单独监听） | `0.0.0.0:8081` |
| `OCZEN_ADMIN_TOKEN` | WebUI 管理密码 | `admintest` |
| `OCZEN_DB` | bbolt 数据库路径 | `/data/oczen.db` |
| `OCZEN_UPSTREAM_BASE` | 上游 API 地址 | `https://opencode.ai/zen/v1` |
| `OCZEN_MAX_RETRIES` | 最大重试次数 | `3` |

## 配置说明

编辑 `config.example.yaml`：

```yaml
server:
  listen: "127.0.0.1:8080"
  adminListen: ""  # 留空 = WebUI 与主 API 共用监听
  adminToken: "change-me"

upstream:
  base: "https://opencode.ai/zen/v1"
  apiKey: ""  # 可选，填写 opencode 付费 key，留空走匿名免费层

keys:
  - name: "alice"
    key: "sk-test-alice-1234"
    models: []  # 空 = 全部免费模型，可填白名单
    enabled: true

pool:
  providers:
    static:
      proxies:
        - "http://1.2.3.4:8080"
        - "socks5://user:pass@5.6.7.8:1080"
    freeSources:
      enabled: true
      urls: []  # 空 = 使用内置默认 15 个源
    localIPv6:
      enabled: false
      prefix: "2001:db8:1234::/56"  # 本机可用的 IPv6 段；按每个 /64 选固定 ::10 代表地址
      addresses: []                 # 可选：用显式固定地址列表替代 prefix 自动生成（推荐与 NDP 代理配套）
      interface: ""                 # 留空自动探测含该段 IPv6 的网卡

  minHealthy: 1
  checkInterval: 60s
  validate: "full"

retry:
  maxRetries: 3
  retryStatuses: [429, 401, 403, 408, 425, 500, 502, 503, 504]
  cooldown: 30s

timeout:
  connect: 10s
  tls: 10s
  firstByte: 3s
  total: 300s

session:
  rotateEvery: 5m
```

## API 使用示例

### OpenAI 兼容接口

```bash
curl -X POST http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-test-alice-1234" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "big-pickle",
    "messages": [{"role": "user", "content": "Hello!"}],
    "stream": false
  }'
```

### Anthropic 接口

```bash
curl -X POST http://localhost:8080/v1/messages \
  -H "Authorization: Bearer sk-test-alice-1234" \
  -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "big-pickle",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

### 获取模型列表

```bash
curl http://localhost:8080/v1/models \
  -H "Authorization: Bearer sk-test-alice-1234"
```

**返回格式**（OpenAI 风格）：

```json
{
  "object": "list",
  "data": [
    {"id": "big-pickle", "object": "model", "owned_by": "opencode", "free": true},
    {"id": "space-bunny-free", "object": "model", "owned_by": "opencode", "free": true}
  ]
}
```

**部分 key 仅允许某些模型**：只返回白名单模型。

## WebUI 说明

WebUI 默认与主 API 共用监听地址（`OCZEN_ADMIN_LISTEN` 为空时），访问 `http://localhost:8080` 进入面板；若配置了 `adminListen` 则单独的监听地址也提供相同管理接口。启动后访问：
- **API 查询**：`http://localhost:8080/api/keys` 列出所有 key
- **模型管理**：`http://localhost:8080/api/models` 查看免费模型列表
- **代理池状态**：`http://localhost:8080/api/pool` 查看代理健康 + 可手动启用/禁用
- **统计面板**：`http://localhost:8080/api/stats` 按维度聚合统计
- **日志查询**：`http://localhost:8080/api/logs` 查看最近日志
- **首页**：`http://localhost:8080` 进入 Web UI 面板

**管理请求鉴权**：使用 `X-Admin-Token` 头（不是 `Authorization: Bearer`）。

**示例**：

```bash
# 添加新 key
curl -X POST http://localhost:8080/api/keys \
  -H "X-Admin-Token: your-admin-token" \
  -H "Content-Type: application/json" \
  -d '{"name":"bob","token":"sk-xyz123","models":["big-pickle"]}'

# 查看代理池
curl http://localhost:8080/api/pool \
  -H "X-Admin-Token: your-admin-token"

# 手动禁用代理
curl -X POST http://localhost:8080/api/pool \
  -H "X-Admin-Token: your-admin-token" \
  -H "Content-Type: application/json" \
  -d '{"url":"http://1.2.3.4:8080","enabled":false}'
```

## 本机 IPv6 代理池（localIPv6）

`pool.providers.localIPv6` 允许程序直接绑定本机可用的 IPv6 地址发起上游请求，不经过外部 HTTP/SOCKS 代理。适合服务商分配了一个 IPv6 前缀、需要从该前缀内多个地址出站的场景。

```yaml
pool:
  providers:
    localIPv6:
      enabled: true
      prefix: "2001:db8:1234::/56"  # 本机可用的 IPv6 前缀
      addresses: []                 # 可选：显式地址列表；为空时按 prefix 枚举 /64
      interface: ""                 # 留空自动探测包含该前缀的网卡
```

工作方式：
- 使用 `prefix` 时，按每个 `/64` 选择一个固定代表地址（例如 `2001:db8:1234:00::10` 到 `2001:db8:1234:ff::10`）；也可以直接使用 `addresses` 显式列表，适合与固定 NDP proxy 表项一一对应。地址以 `ip6://[地址]` 形式加入现有代理池，参与健康检查和失败冷却。
- 拨号时通过 `IPV6_FREEBIND` 绑定源地址，不需要把每个地址逐个配置到网卡；如果系统策略禁止非本地绑定，需要先在部署环境确认。
- 健康检查会探测新增的本机地址，失败地址按现有代理池规则冷却并在同步时替换。

Linux 侧的地址分配、绑定验证和公网测试步骤见 [Linux IPv6 实验指南](https://gist.github.com/w9auto/8b4268ebf54868dadfa65ceb236b40e4)。

## 项目架构

```
cmd/oc-zen-bypasser/     # 主程序入口
  └─ main.go (version=1.18.31)

internal/
  ├─ auth/keys.go         # 动态 key 管理（bbolt）
  ├─ config/config.go     # YAML 配置加载
  ├─ logger/logger.go     # 结构化 JSON 日志
  ├─ pool/               # 代理池 (健康检查/自动轮换)
  │   ├─ pool.go
  │   ├─ providers.go    # 配置来源
  │   └─ ...             # Provider 接口
  ├─ proxy/             # 核心转发逻辑
  │   ├─ identity.go    # 会话/请求头合成
  │   ├─ models.go      # 模型路由 + 白名单
  │   ├─ upstream.go    # 多层代理请求
  │   ├─ convert.go     # chat/messages 协议转换
  │   ├─ convert_response.go  # 响应转换
  │   └─ toolshape.go   # 免费层闸门工具注入
  ├─ server/            # HTTP 路由 + 鉴权
  │   └─ server.go
  ├─ stats/             # 统计聚合
  └─ webui/             # WebUI（Go embed）
      └─ static/app.js / index.html
```

**免费层绕过原理**：
- OpenCode 免费层要求请求体同时满足：携带7个核心工具（`bash/read/edit/glob/grep/task/write` 的真实 schema）+ `stream:true`。网关自动注入缺失工具并强制流式实现。
- 会话头合成：`X-Opencode-Session: ses_<12hex><14base62>`，随机请求头 `X-Opencode-Request: msg_<12hex><14base62>`，项目头 `X-Opencode-Project: prj_<12hex>`。

## 许可证

本项目仅供学习，不构成商业用途。基于 AGENTS.md 全局配置的软件协议和版权原则。

***
**作者**：RhenCloud  
**GitHub**：[@RhenCloud](https://github.com/RhenCloud)  
**邮箱**：i@rhen.cloud  
**GPG**：4A0D 0DE4 379A EB45 62ED  5EC0 A574 A617 378C 4E0B
