# 多网关 Nginx 前置入口

> **验证状态：本配置尚未执行 `nginx -t` 或真实 Nginx 流量测试。**当前多实例行为通过 `scripts/testlb` 模拟代理验证。上线前必须补做配置解析、seed 头覆盖写入，以及 initialize→tools/call 的同 owner 验证。

`nginx.conf` 是生产多网关的前置 L7 代理参考配置，对应 `docs/design/2026-11-26-multi-instance.md` 第 7-9 节。将文件放入或由主配置在 Nginx `http {}` 上下文中 `include`，并把示例地址 `gateway-a.internal:8080`、`gateway-b.internal:8080` 替换为实际网关地址。

## 两个 upstream 是同一批网关

| upstream | 入口路径 | 调度策略 |
| --- | --- | --- |
| `gateway_mcp` | `/mcp`、`/mcp/{server}`、`/_admin/mcp-sessions/` | 按 `Mcp-Session-Id` 一致性哈希 |
| `gateway_normal` | 其余路径，包括 `/api/**`、其他 `/_admin/**`、`/_console/**`、`/healthz` | 默认轮询 |

两个 upstream 中配置的是**同一批网关 A/B**，不是两套网关服务。区别仅在前置入口选择网关的方式。

- MCP 请求携带 `Mcp-Session-Id` 时，同一会话固定到同一 owner 网关。
- initialize 等尚无 session 的请求使用 Nginx `$request_id` 作为哈希键，避免全部落到同一台网关。
- 控制台按会话 ID 踢除时，请求必须携带相同的 `Mcp-Session-Id`，使 `/_admin/mcp-sessions/{id}` 命中 owner。
- 两类路径都设置 `proxy_next_upstream off`。前置入口不做自动换实例重试，避免与网关自身的安全重试叠加，或重复执行有副作用的请求。
- 配置显式转发常见的 Host、客户端 IP、协议、`Mcp-Session-Id` 等请求头，其余客户端请求头默认继续转发。

## initialize 种子一致性

前置入口用 `$request_id` 作为 initialize 的一致性哈希键，并通过 `X-Gateway-Session-Seed` 覆盖写入同一个值；网关将该值作为最终 `Mcp-Session-Id`。因此「初始化选择的网关」与「后续按会话 ID 哈希选择的网关」必然一致。若省略 seed 头，初始选择与后续哈希可能落到不同实例。

生产 SLB 若不能提供唯一请求键、Header 一致性哈希和覆盖写 seed 头，不能直接照搬本配置，需要单独评审等价方案。控制台 `/_console/api/sessions/{id}` 的 DELETE 同样携带会话头并走 `gateway_mcp`；GET 全局会话列表读共享目录，任意实例可返回。

## MCP 注册、心跳与注销走 normal

以下控制面请求没有 Agent 的下游 MCP 会话，不要求网关粘性，全部由 `gateway_normal` 轮询到任意网关：

```text
POST   /_admin/mcp-servers
POST   /_admin/mcp-servers/{服务名}/heartbeat
DELETE /_admin/mcp-servers/{服务名}/{实例ID}
DELETE /_admin/mcp-servers/{服务名}
```

受理网关把服务/实例注册写入共享 etcd，所有网关 watch 同一份注册表。受理注册的网关宕机不影响已经写入的数据，后续心跳可由其他网关受理。只有 `/_admin/mcp-sessions/` 这一会话管理例外走 `gateway_mcp` 粘性路由。

## 普通 API 的双跳选择

普通 API 不需要入口粘性，一次请求有两级相互独立的选择：

```text
GET /api/user-api/users/1
  → Nginx 的 gateway_normal 轮询选择网关 A 或 B
  → 被选网关从 user-api 健康实例池轮询选择一个实例
  → 转发为 http://<被选实例>/users/1
```

下一次相同请求可以选择另一台网关和另一个 API 实例。第二跳由网关完成，不是 Nginx 直接代理 API 服务实例。

## /healthz

每个网关提供：

```text
GET /healthz → 200 {"ok":true}
```

该接口只表示网关进程可提供服务，不把 MySQL 或 etcd 短暂故障等同于进程失活。通过本 Nginx 入口访问 `/healthz` 会进入 `location /` 并轮询到其中一台网关，不能代替逐实例检查；外部监控或更上层 LB 应分别请求每台网关的 `/healthz`。

配置中的 `max_fails=2 fail_timeout=5s` 是 Nginx 的被动故障摘除参数，并不表示 Nginx 会主动调用 `/healthz`。

## SSE 与故障恢复

`/mcp` 中保留了 `# proxy_buffering off;` 注释。未来支持 SSE 时按需开启，避免流式响应被缓冲，并同时调整长连接读取超时。

MCP 下游会话、上游 `ClientSession` 和会话到 MCP 实例的绑定保存在 owner 网关内存中，不做网络会话迁移：

- owner 网关宕机或扩缩容导致会话被重新映射后，旧会话可能失效；Agent 收到「会话不存在」时必须**重新 initialize**，再重建后续工作流。
- 某个 MCP 服务实例被摘除后，只清理绑定该实例的上游会话，后续请求可重新选择健康实例并建立绑定。
- 失败中的 `tools/call` 不做通用自动重放，避免重复执行有副作用的工具。
