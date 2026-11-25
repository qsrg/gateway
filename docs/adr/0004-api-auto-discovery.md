# 0004 常规 API 采用统一前缀自动发现路由与 etcd 自注册

常规 API 面从静态 upstream 升级为微服务动态发现，采用 Zuul/Spring Cloud Gateway 风格的统一前缀自动路由：`/api/<服务ID>/...` 自动映射到对应 API 服务，去掉 `/api/<服务ID>` 后转发。显式路由保留用于自定义路径或静态 upstream，并优先于自动发现路由；不再要求每个微服务注册后还配置一条 YAML。

API 微服务直接写 etcd 自注册，不经网关代理注册。注册协议采用 go-zero Publisher 风格的 lease 机制，但使用独立命名空间：默认 key 为 `/api-services/<服务ID>/<leaseID>`，value 仅为 `host:port`，默认 TTL 10 秒并自动 KeepAlive；正常退出 Revoke，故障停止续约后自动摘除。接入包直接使用 etcd client/v3 实现该语义，而非 go-zero v1.11.0 Publisher——其实测依赖的 etcd client v3.7 开启 RejectOldCluster，不兼容现有 3.5 集群。MCP Server 继续通过网关 HTTP 注册/心跳，由网关写 `/mcp-gateway/servers`；两类注册对象和协议保持隔离。

注册不携带协议，网关默认统一以 HTTP 调用上游，提供全局 `apiUpstreamScheme` 供未来统一切换 HTTPS；客户端到网关的 TLS 与上游协议独立。实例池轮询，无主动健康检查；已知路由无实例返回 503，实例连接失败返回 502。仅 GET/HEAD/OPTIONS 等幂等且无请求体的请求，在连接建立失败且尚未收到上游响应时，换实例最多重试一次；上游已响应、读超时、非幂等请求与 MCP tools/call 均不重试，重试共享原请求总超时。控制台新增只读 API 服务页，展示所有已注册服务、实例及引用路由。

## Considered Options

- 每个服务仍配置 `prefix → service` 路由：注册后还需网关配置，操作重复，否。
- value 使用 JSON 或每个服务写 HTTP/HTTPS scheme：当前无混部需求，否；协议由网关全局默认决定。
- API 服务也通过网关 HTTP 注册：增加对网关可用性的耦合，且不能复用 go-zero 原生保活，否。
- 所有注册 key 与 MCP 共用 `/mcp-gateway/servers`：对象和 value 语义不同，否。

## Consequences

- 所有按规范注册的服务自动获得 `/api/<服务ID>/...` 入口；当前内网信任模型下可接受，未来鉴权需覆盖该入口。
- 显式路由优先保证兼容性，例如已有 `/api/demo` 静态路由不会被服务 ID `demo` 抢占。
- zrpc/gRPC 地址不会因注册到 etcd 自动成为 HTTP 上游；仅符合 API 命名空间与格式约定的数据参与发现。
- 本次交付网关、独立低依赖 HTTP 注册子模块、示例微服务与接入文档，不直接修改同级业务仓库；子模块当前通过明确的本地 `require + replace` 分发，不继承网关的 go-zero/clientv3 版本。
