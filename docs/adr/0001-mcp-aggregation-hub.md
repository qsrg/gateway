# 0001 MCP 面定位为聚合枢纽，而非透传代理或 REST 托管

MCP 面要在「透传代理（per-server 原样转发）」「聚合枢纽（统一端点、工具合并、命名空间路由）」「REST 托管（把 REST API 转成 MCP 工具）」三种定位中选择。选定**聚合枢纽**：对 Agent 暴露单一 `/mcp` 端点，合并各 MCP Server 的 `tools/list`，`tools/call` 按命名空间路由回对应 Server。理由：项目立项动机就是「解决 Agent 各自对接多个 MCP Server 的管理混乱」，只有聚合形态直接回应这个动机；透传只是聚合的退化子集（以 `/mcp/{server}` 直连端点形式一并实现），托管则引入完全不同的转换问题域。

协议实现分工（实施时确定）：上游（网关→MCP Server）用 modelcontextprotocol/go-sdk 客户端；下游（Agent→网关）为手写的受限 JSON-RPC 层——MVP 只处理 initialize/notifications/ping/tools/list/tools/call，POST 直接回 application/json，GET 流 405（规范允许）。go-sdk 的 ServerTool 机制面向静态工具集，不适合按注册表动态变化的聚合视图，这是不走 go-sdk 服务端的原因。

## Considered Options

- 透传代理：实现最简，但不解决「Agent 要逐个对接」的原始问题，故不选。
- REST 托管（Higress 模式）：把 REST API 转成 MCP 工具暴露。问题域完全不同（需逐 API 建模工具 schema），明确不做。

## Consequences

- 网关必须维护「下游会话 → 各上游会话」的映射，透传代理则不需要。
- 工具名需要命名空间前缀避免跨 Server 重名（见 GLOSSARY.md「命名空间」）。
- 只聚合 tools，resources/prompts 不支持；不做 REST→MCP 托管，未来也不在计划内。
