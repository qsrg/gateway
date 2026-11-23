# 0002 MCP Server 动态注册：网关注册 API + etcd lease + HTTP 心跳

MCP Server 需要支持运行时注册/摘除。选定方案：网关暴露内部注册 API（HTTP，静态 token 鉴权），注册数据由网关代写进 etcd 并挂 lease；MCP Server 定期调网关的 HTTP 心跳接口续 lease，lease 到期 etcd 自动删 key、网关 watch 后自动摘除。

理由：要接的 MCP Server 不保证全是自研（存在外部/第三方可能），纯 etcd 自注册要求每个 Server 内嵌 etcd 客户端，对外部 Server 断路；而「注册 API + 心跳续 lease」把故障自动摘除的语义装进了 HTTP 通道，任何能发 HTTP 的 Server 都能接入。注册数据放 etcd 同时解决持久化（网关重启不丢）和多实例共享视图（为后续多副本留口）。

## Considered Options

- 静态 YAML 配置 + 热加载：被否，需动态注册。
- 纯 etcd 自注册（Server 直写 etcd、网关 watch）：仅在全部 Server 自研时成立，外部 Server 无法接入，故不选。
- 独立控制面服务：MVP 2 人周投入下明显过重。

## Consequences

- 显式注销 = 删 key，顺带支持；故障摘除依赖心跳，TTL 到期即摘除，网关不做主动健康探测。
- 摘除后该 Server 的工具不再出现在聚合 `tools/list` 中。
- 注册端点必须鉴权（拿到注册权即可引流到任意地址），MVP 用静态共享 token。
