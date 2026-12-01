# gateway — 双能力网关

基于 go-zero 的单进程双能力网关：

- **常规 API 面**：`/api/<服务ID>/**` 统一前缀自动发现路由，微服务直写 etcd 注册，无需逐服务配置；实例轮询、lease 摘除、幂等请求连接失败换实例重试一次；显式路由（自定义 service 路径或静态 upstream）优先并支持热加载；
- **MCP 面（聚合枢纽）**：对 Agent 暴露统一 `/mcp` 端点，合并各 MCP Server 的工具（`<server>__<tool>` 命名空间），`tools/call` 按前缀路由；另有 `/mcp/{server}` 直连端点（单 server 视图、原始工具名）。MCP Server 通过注册 API 动态注册，etcd lease + HTTP 心跳实现故障自动摘除。
- **控制台**：内嵌 `/_console`（Vue 3 + Element Plus SPA），注册表管理、路由只读、会话列表与踢会话、调用信息、审计、日志 tail。免鉴权（信任内网，勿暴露公网）。

不是模型网关（不做 LLM Provider 路由 / Key 轮换 / Token 计量）。

设计共识见 [GLOSSARY.md](GLOSSARY.md)、[docs/adr/](docs/adr/)。

## 快速开始

依赖：Go 1.26+，etcd（本机 2379）。

```bash
go build -o bin/gateway .
go build -o bin/demo-upstream ./cmd/demo-upstream

# 起一个演示上游（echo/add 两个工具）
./bin/demo-upstream -addr 127.0.0.1:19101

# 起网关
./bin/gateway -f etc/gateway.yaml
```

注册（心跳间隔建议 leaseTTL/3 = 20s）：

```bash
curl -X POST http://127.0.0.1:8080/_admin/mcp-servers \
  -H 'X-Register-Token: change-me' \
  -d '{"name":"demo1","instanceId":"demo1-i1","url":"http://127.0.0.1:19101"}'
```

Agent 侧（JSON-RPC 2.0 over Streamable HTTP，`POST /mcp`）：

```bash
SID=$(curl -si -X POST http://127.0.0.1:8080/mcp \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
  | grep -i mcp-session-id | awk '{print $2}' | tr -d '\r')

curl -s -X POST http://127.0.0.1:8080/mcp \
  -H 'Content-Type: application/json' -H "Mcp-Session-Id: $SID" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'

curl -s -X POST http://127.0.0.1:8080/mcp \
  -H 'Content-Type: application/json' -H "Mcp-Session-Id: $SID" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"demo1__echo","arguments":{"message":"hi"}}}'
```

## 生产多实例

完整方案见 [生产多实例改造方案](docs/design/2026-11-26-multi-instance.md)，参考配置见 [deploy/](deploy/README.md)。核心模型：

- 普通 API：前置入口与 API 实例都轮询，无需粘性；
- MCP 注册/心跳：任意网关受理，写共享 etcd；
- MCP Agent 调用：前置入口按 `Mcp-Session-Id` 一致性哈希；
- initialize 的 `$request_id` 同时作为哈希键与 `X-Gateway-Session-Seed`，保证初始选择与后续会话归属一致；
- 网关在每个 Agent 会话内用 Rendezvous 哈希绑定一个 MCP 上游实例，同服务副本不重复聚合工具；
- 控制台通过 etcd 元数据目录展示全局会话，实例 lease 负责故障清理；踢会话复用粘性路由；
- 故障采用重建而非网络会话迁移。

新增 `GET /healthz` 供逐实例健康检查。

## 配置

`etc/gateway.yaml`（全部超时/端口/TTL 可调），`routes.yaml` 为常规 API 面路由表（改文件 2s 内热加载，或 `kill -HUP`）：

```yaml
routes:
  - prefix: /api/demo
    stripPrefix: true      # 可选，默认 false
    upstreams:
      - http://127.0.0.1:19001
      - http://127.0.0.1:19002
```

## 常规 API 自动服务发现（ADR-0004）

### 调用与注册

微服务注册后自动获得路由，无需修改 `routes.yaml`：

```text
/api/user-api/users/1 → http://<user-api实例>/users/1
/api/user-api         → http://<user-api实例>/
```

注册协议（与 MCP `/mcp-gateway/servers` 完全隔离）：

```text
key:   /api-services/<服务ID>/<leaseID>
value: host:port                 # 不写 http/https
TTL:   10 秒，自动 KeepAlive
```

- 服务 ID：1–63 位小写字母/数字/连字符；
- 微服务直接写 etcd，只有 ready 后才注册，退出前主动注销；
- 默认上游统一 HTTP；`apiUpstreamScheme: https` 可统一切换 HTTPS，客户端到网关的 TLS 独立；
- 无实例返回 503，连接失败返回 502，无匹配路由返回 404；
- 仅 GET/HEAD/OPTIONS 且无请求体的请求，在建连失败且未收到上游响应时换实例最多重试一次；上游已响应、非幂等请求与 MCP tools/call 不重试。

### 微服务接入

接入包是独立 Go module，不依赖 go-zero，也不会把网关的 go-zero/clientv3 版本传给业务服务。业务模块可直接引入远程版本：

```go
require github.com/qsrg/gateway/pkg/apireg v0.1.0
```

本地源码开发时，可按实际相对/绝对路径添加 `replace github.com/qsrg/gateway/pkg/apireg => ../gateway/pkg/apireg`。

```go
registration, err := apireg.Register(apireg.Config{
    Endpoints: []string{"127.0.0.1:2379"},
    ServiceID: "user-api",
    Address:   "10.0.0.12:8081", // 本实例对网关可达的地址
})
if err != nil { return err }
defer registration.Close() // 退出前主动注销
```

导入包为 `github.com/qsrg/gateway/pkg/apireg`。可运行示例：

```bash
go build -o bin/demo-api-upstream ./cmd/demo-api-upstream
./bin/demo-api-upstream -addr 127.0.0.1:18201 -service user-api
./bin/demo-api-upstream -addr 127.0.0.1:18202 -service user-api
curl http://127.0.0.1:8080/api/user-api/users/1
```

注意：go-zero v1.11.0 自带 Publisher 的 etcd client 会拒绝现有 3.5 集群，因此接入包使用 client/v3 直接实现同等 lease/KeepAlive/断线重注册语义，不要求升级 etcd。

### 显式路由（可选）

显式路由优先于自动发现路由，用于自定义服务路径或未注册的外部上游：

```yaml
routes:
  # 自定义路径 → 动态服务
  - prefix: /internal/user
    service: user-api
    stripPrefix: true

  # 静态 upstream，保留兼容
  - prefix: /api/demo
    stripPrefix: true
    upstreams:
      - http://127.0.0.1:19001
      - http://127.0.0.1:19002
```

`service` 与 `upstreams` 必须且只能配置一个。例如已有 `/api/demo` 显式路由时，服务 ID `demo` 不会抢占它。

## MCP 面 API

| 端点 | 方法 | 说明 |
|---|---|---|
| `/mcp` | POST | 统一聚合端点。支持 initialize / notifications / ping / tools/list / tools/call；批量数组不支持（解析错误）；回 application/json；GET 流 405 |
| `/mcp/{server}` | POST | 直连端点，单 server 视图，工具名无前缀 |
| `/mcp`、`/mcp/{server}` | DELETE | 关闭会话（含对应上游会话） |
| `/_admin/mcp-servers` | POST | 注册实例 `{name,instanceId,url,authHeaders}`；token 鉴权；同实例 409；不可达 502 |
| `/_admin/mcp-servers/{server}` | DELETE | 注销该服务全部实例 |
| `/_admin/mcp-servers/{server}/{instance}` | DELETE | 只注销指定实例 |
| `/_admin/mcp-servers/{server}/heartbeat` | POST | 心跳体重放 `{name,instanceId,url,...}`，刷新该实例 lease |
| `/_admin/mcp-sessions/{id}` | DELETE | 踢会话；路径与 `Mcp-Session-Id` 头必须一致，供前置粘性定位 owner |

会话语义：网关重启后会话全部失效（Agent 重连）；会话按端点作用域隔离（聚合会话不能用于直连端点）。

上游错误透传：上游 JSON-RPC error 原样返回；网关自身故障（不可达/超时/未注册）返回错误码 `-32001`；不重试、不 fallback。

## 代码结构

```
main.go                     组装与启动（go-zero rest + NotFound 位挂常规 API 面）
internal/config/            配置与默认值
internal/registry/          MCP 服务/实例注册表：独立 lease/watch + 实例回调
internal/sessiondir/        etcd 全局会话目录（仅元数据，实例级 lease）
internal/discovery/         API 服务注册表：/api-services 前缀 watch + 实例校验
internal/mcpplane/          MCP 面：会话存储、上游管理、JSON-RPC 处理、管理 API
internal/apiplane/          常规 API 面：自动发现/显式路由 + 安全重试 + 反向代理
pkg/apireg/                 微服务 HTTP 注册接入包
cmd/demo-upstream/          冒烟用演示 MCP Server
cmd/demo-api-upstream/      自动发现演示 HTTP 微服务（直写 etcd）
```

协议实现分工：**上游（网关→MCP Server）用 modelcontextprotocol/go-sdk 客户端**（含 initialize 握手、分页）；**下游（Agent→网关）为手写的受限 JSON-RPC 层**（MVP 只支持 5 个方法，见 ADR-0001）。

## 测试

```bash
go test ./...          # 单测（默认跳过外部依赖集成测试）
make test              # 同上
make e2e               # 端到端冒烟（需本机 etcd :2379 + MySQL :3306/gateway_test）
make bench             # 基础压测（对 :8080 的网关发 tools/call）
```

集成测试门控：`OBS_TEST_DSN`（MySQL）、`ETCD_TEST_ENDPOINTS`（etcd）环境变量设置后自动纳入。

`make build` 串起前端构建 + go build；`make docker` 构建镜像；`make fmt` 格式化。任务清单与后续迭代见 [docs/TODO.md](docs/TODO.md)。

## Docker 部署

```bash
make docker   # 构建 gateway:latest（多阶段：前端 → go → alpine 运行时）

# 配置通过挂载注入（镜像不内置开发配置，示例在 /app/etc/gateway.example.yaml）
docker run -p 8080:8080 \
  -v $(pwd)/etc:/app/etc \
  -v $(pwd)/routes.yaml:/app/routes.yaml \
  gateway:latest
```

容器内 etcd/MySQL 地址需指向容器外可达地址（不要用 127.0.0.1）。

冒烟（真实 etcd）已验证：注册/心跳/注销、lease 到期自动摘除、双实例 watch 共享视图、聚合与直连端点、跨 server 工具调用、会话作用域隔离、GET 405、常规 API 前缀路由与去前缀。

## 控制台

打开 `http://<host>:8080/_console/`。功能：实例状态、MCP 注册表（服务/多实例、注册/注销/工具列表）、API 服务（集群级注册实例与引用路由）、路由表只读、全局会话目录与踢会话、调用信息（MySQL 持久化，可分页/过滤，含重试次数与上游实例）、审计、日志 tail。

- **免鉴权**（ADR-0003）：任何能连到网关的人都能注册任意 MCP Server，**控制台与管理端点不得暴露公网**。
- 人机双入口：`/_console/api/*`（控制台，免鉴权）与 `/_admin/*`（机器调用，保留 `X-Register-Token`），共用管理逻辑。
- 数据归属：注册表/调用/审计 = 集群级（etcd/MySQL 共享，记录带 `instance` 列可过滤）；会话/日志/路由状态 = 实例级。
- 存储：`mysqlDSN` 配置（空 = 禁用，相关查询 503）；`calls` 异步批量写入（满则丢新并计数），`audits` 同步写；保留 `retentionDays` 天（默认 7），每小时清理；启动自动建表。
- 日志 tail 依赖 `log: {mode: file, path: var/log}`（logx 按类型分文件 access/error/...）。

### 前端开发

```bash
cd frontend && npm install
npm run dev    # vite dev server，代理 /_console/api 到 :8080
npm run build  # 产物到 internal/console/dist（go:embed 进二进制）
go build -o bin/gateway .   # 前端改动后需重新编译二进制才生效
```

## MVP 边界（后续迭代候选）

无鉴权/限流/熔断/灰度；无 gRPC；无 resources/prompts 聚合；无工具列表缓存与 `tools/list_changed` 订阅；多网关采用 header 粘性 + 失效重建，不做共享网络会话迁移；下游不做 SSE 流（进度通知不透传）；控制台无用户体系/RBAC、无路由编辑。
