# 0005 生产多实例：共享注册、MCP 双层会话路由与 etcd 元数据目录

生产部署支持多个网关、普通 API 服务实例和 MCP 服务实例。普通 API 保持无状态：前置入口与 API 实例均可轮询。MCP 使用两层模型：Agent→网关按 `Mcp-Session-Id` 一致性哈希；网关→MCP 服务在 Agent 会话内用 Rendezvous 哈希绑定固定实例，避免有状态调用跳实例，同时让不同会话分散负载。

MCP 注册改为 `/mcp-gateway/servers/<服务名>/<实例ID>`，任意网关受理注册/心跳并写共享 etcd，各实例独立 lease；旧单实例格式不再读取，只作一次性迁移输入。会话目录使用 `/mcp-gateway/session-directory/<网关实例ID>/<会话ID>`，仅存元数据；每个网关用实例级 lease 管理目录，正常结束主动删除，实例故障由 lease 自动清理。踢会话请求携带同一会话头，复用前置粘性定位 owner，不通过目录转发请求。

initialize 必须保证初始选择与后续哈希一致：前置入口以唯一请求 ID 做一致性哈希，并通过 `X-Gateway-Session-Seed` 把同一个值交给网关作为最终下游会话 ID。前置 LB 和 MCP 数据面都禁止自动重放有副作用请求。

## Considered Options

- 共享网络会话/序列化 ClientSession：连接和在途请求不可迁移，否。
- Redis owner + Pub/Sub 请求转发：可参考 ContextForge，但当前不需要额外 owner 目录转发复杂度，否。
- 所有 MCP 每请求重新握手：适用于明确无状态服务，本次不自动识别，也不强制有状态服务采用，否。
- 每个 MCP 服务仍只注册一个 URL：无法支持同服务多实例，否。

## Consequences

- 网关 owner 故障或扩缩容重映射后，Agent 重新 initialize；上游实例故障后重新绑定，不承诺旧状态无缝恢复。
- 同一 MCP 服务名副本的工具集/协议一致性由服务提供方与发布系统保证，网关不做 toolsHash 校验。
- 控制台会话目录只读全局展示；真实会话和上游连接仍在 owner 网关内存。
- 本 ADR 更新 ADR-0002 中「单服务单 URL」的注册数据模型；lease/HTTP 心跳与外部 MCP 服务接入原则不变。
- 详细迁移、部署与验收见 docs/design/2026-11-26-multi-instance.md。
