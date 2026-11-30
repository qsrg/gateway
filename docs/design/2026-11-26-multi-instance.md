# 双能力网关生产多实例改造方案

- 日期：2026-11-26
- 状态：已实施（v0.4.0），含多实例 e2e 验收
- 基线：v0.3.1（commit `000a064`）
- 范围：多个网关实例、多个普通 API 服务实例、多个 MCP 服务实例

## 1. 背景

当前系统已具备：

- 常规 API 微服务直接注册 etcd，自动路由 `/api/<服务ID>/**`，多实例轮询和受限换实例重试；
- MCP 服务通过任意网关 HTTP 注册，由网关写 etcd；
- MCP 聚合与直连端点、下游会话、上游 ClientSession 缓存与失效自愈；
- 控制台注册表、调用、审计与日志能力。

当前缺口：

1. MCP 注册模型为「一个服务名对应一个 URL」，无法表达同服务多个实例；
2. MCP 下游会话及上游连接保存在单个网关内存中，多网关副本会直接丢会话；
3. 尚无 SLB 会话粘性、网关健康检查和多实例验收链路。

## 2. 目标

1. 支持 N 个网关实例同时提供生产服务；
2. 普通 API 服务支持 M 个实例，请求可在任意网关与任意健康实例间分配；
3. MCP 服务支持 M 个实例，同服务实例必须提供相同工具集与协议能力；
4. Agent 的有状态 MCP 调用不跨上游实例跳变；
5. 注册与心跳可落到任意网关，注册数据不依赖受理网关存活；
6. 故障恢复采用「失效后重建」，不承诺无缝迁移网络会话；
7. 保持现有单实例部署、静态路由和旧注册数据可迁移。

## 3. 非目标

本次不做：

- 模型网关、gRPC 透传/转码、WAF；
- 完整共享网络会话或 ClientSession 序列化迁移；
- ContextForge 式 Redis owner 请求转发；
- MCP 无状态服务的每请求微型握手优化；
- MCP 聚合端点上有状态/无状态服务混合调度；
- 主动 HTTP 健康检查、熔断和灰度。

这些能力有独立扩展空间，但不阻塞本次生产多实例改造。

## 4. 目标架构

```text
                        ┌──────────── 普通 API 调用 ────────────┐
                        │ SLB 普通负载均衡                       │
                        │ 网关 A / B / C 任意实例                │
                        │ 按服务实例池轮询                        │
                        └───────────────────────────────────────┘

                        ┌──────────── MCP 调用 ─────────────────┐
                        │ SLB 按 Mcp-Session-Id 一致性哈希       │
                        │ 固定到某个网关实例                      │
                        │ 会话内固定选择 MCP 上游实例              │
                        └───────────────────────────────────────┘

普通 API 实例 ──直接写 etcd──────────────────────────────┐
MCP 实例 ──任意网关注册接口──写 etcd──────────────────────┤
                                                       ▼
所有网关 watch 同一份 API/MCP 注册表；调用与审计写共享 MySQL

网关本地状态：
  - MCP 下游会话
  - 会话到上游实例的绑定
  - 上游 ClientSession 与网络连接
```

## 5. 数据归属

| 数据 | 存储位置 | 可见范围 | 故障语义 |
|---|---|---|---|
| API 服务注册表 | etcd | 所有网关 | 实例 lease 到期自动摘除 |
| MCP 服务注册表 | etcd | 所有网关 | 实例 lease 到期自动摘除 |
| 调用信息与审计 | MySQL | 所有网关 | 共享查询 |
| MCP 下游会话 | 网关内存 | 会话 owner 网关 | 网关故障后重新 initialize |
| MCP 会话目录（仅元数据） | etcd | 所有网关 | 正常结束主动 Delete；owner 实例 lease 到期兜底 |
| MCP 上游实例绑定 | 网关内存 | 会话 owner 网关 | 实例故障后重新绑定 |
| 上游 ClientSession | 网关进程 | 会话 owner 网关 | 不可序列化、不可迁移 |
| 路由文件加载状态 | 各网关本地 | 单实例 | 控制台标注实例 |

原则：**注册数据共享，网络会话不共享。**

## 6. 普通 API 多实例改造

普通 API 已具备主要能力，本次以验证和补齐生产部署为主。

### 6.1 注册与路由保持现状

```text
注册 key：/api-services/<服务ID>/<leaseID>
注册 value：host:port
自动路由：/api/<服务ID>/**
```

- API 实例直接写 etcd，不经过网关；
- 任意网关实例都可处理请求；
- 实例池按请求轮询；
- GET/HEAD/OPTIONS 无体请求仅在建连失败时换实例最多重试一次；
- 无实例 503、连接失败 502、无路由 404。

### 6.2 有状态普通 API 的边界

本方案假设普通 API 请求可独立处理。如果业务把会话保存在实例内存，应优先外置到 Redis/MySQL。

若确有不能外置的状态，后续为显式路由增加服务级 `lbPolicy`（如 `roundRobin`、`consistentHash`）和 hash key 配置；本次不默认引入该复杂度。

## 7. MCP 注册协议改造

### 7.1 新 key 规范

从：

```text
/mcp-gateway/servers/<服务名>
```

改为：

```text
/mcp-gateway/servers/<服务名>/<实例ID>
```

例如：

```text
/mcp-gateway/servers/user-mcp/vm-a-9101
/mcp-gateway/servers/user-mcp/vm-b-9101
```

value 仍为 JSON，至少包含：

```json
{
  "name": "user-mcp",
  "instanceId": "vm-a-9101",
  "url": "http://10.0.0.11:9101",
  "authHeaders": {}
}
```

### 7.2 实例 ID 约束

- 同一服务内唯一；
- 非空，建议 `主机名-端口` 或部署侧稳定实例 ID；
- 仅用于注册与路由标识，不作为 MCP 协议字段；
- 重启产生新实例 ID 时，旧注册依赖 lease 到期清理；复用实例 ID 时新注册覆盖旧注册并刷新 lease。

### 7.3 服务副本不变量

同一 MCP 服务名的所有实例必须具有：

- 相同工具名与 schema；
- 相同 resources/prompts 能力声明（当前虽未聚合，也不能语义不同）；
- 兼容的 MCP 协议版本；
- 相同的会话状态模型。

如果实例工具集不同，应拆成不同服务名，不能作为副本。

**一致性由 MCP 服务提供方与发布系统负责，网关不增加 toolsHash 或逐 schema 注册校验。**网关假定同服务副本满足上述契约；违反契约属于服务发布问题，不通过网关额外校验放大注册复杂度。

### 7.4 注册、心跳与注销接口

保留现有服务级注册入口，在请求体中新增 `instanceId`：

```text
POST /_admin/mcp-servers
POST /_admin/mcp-servers/{服务名}/heartbeat
```

心跳体必须携带同一 `instanceId`。

新增实例级注销：

```text
DELETE /_admin/mcp-servers/{服务名}/{实例ID}
```

现有服务级注销：

```text
DELETE /_admin/mcp-servers/{服务名}
```

保留为「注销该服务全部实例」。

### 7.5 多网关注册语义

**MCP 服务的注册、心跳和注销全部走 `gateway_normal`，不使用 `gateway_mcp`。**这些请求没有 Agent 的下游 MCP 会话，不要求固定到某个网关。

- 注册和心跳经 SLB 普通负载均衡到任意网关；
- 所有网关使用一致的 token、etcd endpoints 与前缀；
- 同 key 心跳/注册为幂等 upsert；
- 受理注册的网关宕机不影响后续心跳切换其他网关；
- 每个 MCP 实例独立 lease、独立摘除，不互相覆盖。

只有 Agent 对 `/mcp`、`/mcp/{server}` 的 initialize、tools/list、tools/call、DELETE 等数据面调用使用 `gateway_mcp`。`gateway_mcp`/`gateway_normal` 是前置入口的调度策略名称，不是 MCP 服务或普通 API 服务自己的选择配置。

## 8. Agent 到网关：SLB 会话粘性

### 8.1 路由规则与两跳选择

入口路径与调度策略必须按请求类型区分：

| 入口请求 | 前置 upstream | 网关选择策略 | 进入网关后的服务选择 |
|---|---|---|---|
| MCP Agent：`/mcp`、`/mcp/{server}` | `gateway_mcp` | 按 `Mcp-Session-Id` 粘性 | 会话内绑定一个 MCP 上游实例 |
| 普通 API：`/api/**` | `gateway_normal` | 普通轮询，任意健康网关 | 按 API 服务实例池轮询 |
| MCP 注册/心跳/注销：`/_admin/**` | `gateway_normal` | 普通轮询 | 写共享 etcd，不选择 MCP 调用实例 |
| 控制台：`/_console/**` | `gateway_normal` | 普通轮询 | 会话列表读共享目录；会话管理由会话 ID 定位 owner |

普通 API 的两跳示例：

```text
GET /api/user-api/users/1
  → 前置入口轮询选择网关 B
  → 网关 B 从 user-api 实例池轮询选择 a2
  → 转发为 http://<a2>/users/1
```

下一次相同请求可以由前置入口选择网关 A，再由 A 选择 a1；没有会话粘性要求。

MCP 的两跳示例：

```text
Agent 会话 S0 → 前置入口固定选择网关 A
网关 A 内：S0 + user-mcp → 固定绑定 a1
同一会话的 tools/list、tools/call → 始终经 A 调用 a1
```

无 session ID 的 initialize 可分配到任意健康实例；前置入口可用请求唯一 ID 作为哈希键，避免所有 initialize 固定落到一个实例。

**关键约束：initialize 的选择键必须与最终 `Mcp-Session-Id` 相同。**否则「初始化随机选实例、后续按新 session 哈希」可能在第一跳就错位。参考实现中，前置入口为 initialize 生成唯一 `$request_id`，用它完成一致性哈希，同时写入 `X-Gateway-Session-Seed`；网关用该 seed 作为最终下游会话 ID。后续请求按相同 ID 哈希，必定回到初始 owner。

前置入口必须覆盖客户端自带的 seed 头，避免伪造；直连网关且无前缀种子时使用网关随机 ID。若生产 SLB 不能同时提供「唯一初始化键 + 一致性哈希 + 覆盖写入 seed header」，不能直接套用此配置，需要单独评审等价能力。

普通 API、注册/心跳、常规控制台查询不要求粘性。

### 8.2 前置负载均衡的角色与 Nginx 参考配置

前置入口不是网关内部组件，也不要求客户端或 MCP 服务安装 Nginx。它由运维/部署侧维护，可以是已有 Nginx、云 SLB/ALB、Envoy 或其他支持 HTTP Header 一致性哈希的 L7 代理；Nginx 只是参考实现。

职责划分：

```text
客户端 → 前置入口（统一地址、健康检查、按策略分发）→ 网关 A/B/C → 业务/MCP 服务
```

- 前置入口代理的是**到网关的流量**，包括 MCP 协议流量；不绕过网关直接代理 MCP 服务实例；
- 普通 API 客户端、MCP Agent 和 MCP 服务只使用统一入口，不需要了解 Nginx 配置；
- 单实例开发环境不需要前置代理；
- 若新增独立 Nginx 节点，其自身高可用由现有云 SLB、Keepalived 等机制承担；已有高可用入口则直接复用；
- 若生产入口不支持按 `Mcp-Session-Id` 哈希，应先评估入口能力，不默认引入 Redis owner 转发。

配置中的 `gateway_mcp` 与 `gateway_normal` **指向同一批网关实例**，只是两种逻辑调度策略：

| upstream | 使用路径 | 调度策略 |
|---|---|---|
| `gateway_mcp` | `/mcp`、`/mcp/{server}` | 按 `Mcp-Session-Id` 一致性哈希，保证同一会话固定到同一网关 |
| `gateway_normal` | `/api/**`、`/_admin/**`、`/_console/**` 等 | 普通负载均衡，不要求粘性 |

Nginx 默认的 upstream 自动重试可能绕过网关的安全重试边界，甚至重复执行有副作用请求，因此下面两条路径都显式 `proxy_next_upstream off`。网关自身的受限安全重试与前置 LB 不得重复叠加。

```nginx
map $http_mcp_session_id $mcp_route_key {
    default $http_mcp_session_id;
    ""      $request_id;
}

upstream gateway_mcp {
    hash $mcp_route_key consistent;
    server 10.0.0.21:8080 max_fails=2 fail_timeout=5s;
    server 10.0.0.22:8080 max_fails=2 fail_timeout=5s;
}

upstream gateway_normal {
    server 10.0.0.21:8080 max_fails=2 fail_timeout=5s;
    server 10.0.0.22:8080 max_fails=2 fail_timeout=5s;
}

server {
    listen 80;

    location /mcp {
        proxy_pass http://gateway_mcp;
        proxy_http_version 1.1;
        proxy_read_timeout 65s;
        proxy_next_upstream off;
    }

    # 按会话 ID 踢除：携带同一个 Mcp-Session-Id，复用粘性路由到 owner。
    location /_admin/mcp-sessions/ {
        proxy_pass http://gateway_mcp;
        proxy_http_version 1.1;
        proxy_next_upstream off;
    }

    location / {
        proxy_pass http://gateway_normal;
        proxy_http_version 1.1;
        proxy_next_upstream off;
    }
}
```

未来若支持 SSE，再补充 `proxy_buffering off`。

### 8.3 健康检查

新增：

```text
GET /healthz → 200 {"ok":true}
```

只表示网关进程可提供服务，不将 MySQL/etcd 短暂故障直接等同于进程失活；依赖故障通过独立状态与指标暴露。

### 8.4 客户端恢复约定

网关返回「会话不存在」时，客户端重新 initialize，再重建后续工作流。

不提供「旧会话无缝迁移」承诺。

## 9. 网关到 MCP 实例：会话内绑定

### 9.1 绑定模型

将当前：

```text
agentSession.upstreams[服务名] → ClientSession
```

扩展为：

```text
agentSession.upstreams[服务名] → {
  instanceID,
  instanceInfo,
  clientSession
}
```

绑定在「该下游会话第一次使用某 MCP 服务」时建立。

### 9.2 实例选择算法

推荐使用 **Rendezvous/最高随机权重哈希**：

```text
对每个健康实例计算 hash(下游会话ID + 服务名 + 实例ID)
选择得分最高者
```

相比简单 `hash % 实例数`，实例上下线时只移动受影响绑定，避免全局重排。

不同下游会话可分布到不同上游实例；同一会话内绑定保持稳定。

### 9.3 tools/list

每个 MCP 服务只访问当前会话绑定的一个实例，不访问所有副本：

```text
user-mcp = [a1, a2]
order-mcp = [b1, b2]

一次聚合 tools/list：
  user-mcp → 绑定实例 a1
  order-mcp → 绑定实例 b2
```

同一服务的多个副本不得重复贡献同名工具。

tools/list 失败时保持当前「该服务本次列表缺席」语义；绑定失效可在后续请求中重建。

### 9.4 tools/call

```text
工具全名 <服务名>__<工具名>
  → 确定 MCP 服务
  → 查当前会话绑定
  → 无绑定则选择一个健康实例并建立上游会话
  → 调用该实例
```

MCP 的实例选择与普通 API 的每请求轮询是两套独立机制。

### 9.5 摘除与重绑定

注册表 onRemove 回调需要携带：

```text
服务名 + 实例ID
```

清理时：

- 只关闭「绑定到该实例」的上游会话；
- 不影响同服务其他实例或其他服务的会话；
- 后续请求重新选择健康实例并建立绑定。

**失败中的 tools/call 不做通用自动重放。**需要区分「建连失败」与「调用已发出后响应丢失」，避免重复执行有副作用的工具。本次实现必须保留这一安全边界。

## 10. 故障语义

| 故障 | 处理 |
|---|---|
| MCP 注册受理网关宕机 | 注册已在 etcd；心跳切换其他网关 |
| 某个 MCP 服务实例宕机 | lease 摘除；只清理绑定该实例的上游会话；后续请求重绑定 |
| 某个 API 服务实例宕机 | lease 摘除；新请求进入剩余实例；安全请求可换实例重试 |
| 某个网关实例宕机 | 该实例上的 MCP 会话失效；Agent 重新 initialize；其他网关接管 |
| 扩缩容导致哈希重映射 | 只重建被移动的会话/绑定，不做无缝迁移 |
| MySQL 不可用 | 转发继续，调用记录采用现有的异步丢弃与错误暴露语义 |
| etcd 不可用 | 网关使用最近快照并持续重同步；注册可用性和 lease 过期风险单独告警 |

## 11. 控制台改造

1. MCP 注册表由「服务 → 单 URL」改为「服务 → 实例列表」；
2. 实例展示：实例 ID、URL、最近注册/变更时间、lease 状态；
3. 注册表单增加 `instanceId`；
4. 支持实例级注销；服务级注销需明确提示影响全部实例；
5. 会话页提供**全局只读列表**，从共享目录读取；每条记录显示 owner 实例，但运维不需要选择或直连各实例；
6. 踢会话由运维提供会话 ID，管理请求携带 `Mcp-Session-Id`，经 `/_admin/mcp-sessions/{id}` 复用 Nginx 粘性到 owner；不依赖目录做内部转发；
7. 调用信息补充上游 MCP 实例 ID；普通 API 记录选中的上游 host:port，日志同时包含服务与实际实例；
8. API 服务页保持现有实例视图与自动路由展示。

### 11.1 全局会话目录（etcd，仅元数据）

目录 key：

```text
/mcp-gateway/session-directory/<网关实例ID>/<会话ID>
```

value 仅包含 `sessionId`、`ownerInstance`、`scope`、`createdAt`、`upstreamCount` 等路由与展示元数据，不保存 ClientSession、TCP 连接或在途请求。

写入与清理：

- initialize 创建会话时 Put 一次；
- Agent DELETE、控制台踢除、idle 清扫时 Delete；
- 每个网关只维护一个**实例级 lease**，该实例全部目录 key 共用此 lease；
- 网关优雅停机 Revoke 实例 lease；进程崩溃时 lease 到期，自动删除其所有目录记录；
- Agent 数据面调用不写 etcd；`lastActive` 不做每请求刷新；
- 控制台通过 watch/快照读取全局目录；目录故障只影响全局视图，不影响 Agent 调用或按会话 ID 踢除。

目录以最终一致为目标，允许短暂延迟；访问已失效会话时由 owner 返回「会话不存在」。会话数量/ churn 过大时需评估独立 etcd 或迁移目录实现，不将调用级遥测写入该目录。

## 12. 兼容与迁移

### 12.1 注册协议不保留旧格式兼容

新版只支持：

```text
/mcp-gateway/servers/<服务名>/<实例ID>
```

旧格式 `/mcp-gateway/servers/<服务名>` 不再读取、不参与路由，也不存在新旧格式混用时的优先级、重复工具或回滚歧义。MCP 服务名与实例 ID 是唯一注册维度。

不兼容范围仅限于**MCP 注册协议**；Agent 的 `/mcp` 调用协议、普通 API 自动发现、显式路由和静态 upstream 均不受影响。

### 12.2 升级后重新注册

在变更窗口执行：

1. 部署支持新注册协议的 MCP 服务接入代码和网关；
2. 各 MCP 服务实例按新协议重新注册，显式提供 `name`、`instanceId` 和 URL；
3. 校验新格式注册表与工具调用正常；
4. 确认新实例全部注册后，由运维删除旧 key；
5. 旧格式心跳或注册请求返回明确错误，提示升级到实例级协议，不能静默成功。

不提供自动迁移工具，旧格式数据不作为运行期备用注册表，也不提供自动回退。

### 12.3 切换边界

- 新版网关只读新格式，因此旧版网关与新版网关不能依赖同一批新注册数据长期混跑；
- 若需滚动切换，应让旧实例继续读取旧格式，直到对应服务完成重新注册并切流；不为追求滚动升级引入长期双协议栈；
- 回滚通过恢复旧版本和重新执行注册实现，不依赖旧 key 自动生效。

## 13. 实施拆分

### 阶段 1：MCP 多实例注册

- 注册体与 key 规范增加实例 ID；
- registry 快照、watch、lease、注销改为服务/实例二维模型；
- 旧格式请求报错与升级后重新注册说明；
- 管理 API 与控制台实例列表。

### 阶段 2：会话与上游实例绑定

- agentSession 增加绑定实例元数据；
- Rendezvous 实例选择；
- tools/list 每服务只调一个实例；
- onRemove 精确清理与重绑定；
- 禁止失败中有副作用工具调用的通用自动重放。

### 阶段 3：多网关部署

- `/healthz`；
- Nginx/Envoy header 粘性参考配置；
- 两网关部署示例；
- 客户端会话重建接入说明。

### 阶段 4：验证与观测

- etcd 全局会话目录（仅元数据）、实例级 lease 与目录清理；
- 按会话 ID 踢除复用 Nginx 粘性；
- 多实例 e2e；
- 绑定/重绑定/故障恢复测试；
- 实例归属日志与必要指标；
- 文档与升级演练。

## 14. 验收标准

### 注册

- 两个 MCP 实例可分别通过不同网关注册；
- 所有网关看到一致的服务/实例列表；
- 心跳可交替落到不同网关；
- 停止单个实例心跳只摘除该实例。

### 普通 API

- 请求可经不同网关进入；
- 同服务多个实例参与轮询；
- 实例摘除后自动恢复与空池 503 行为正确；
- 现有安全重试不扩大到非幂等请求。

### MCP

- 同一会话的请求经 SLB 始终命中同一网关；
- 同服务多实例的 tools/list 不产生重复工具；
- 同一会话对同一服务的调用持续命中同一上游实例；
- 不同会话可分散到不同上游实例；
- 摘除一个上游实例只影响绑定它的会话，后续调用可重绑定；
- 网关 owner 故障后客户端重新 initialize 可恢复；
- 控制台能从任一网关看到全局会话目录，正常 DELETE/idle 后自动移除，owner 崩溃后由实例 lease 到期清理；
- 按会话 ID 踢除不依赖目录或数据库转发，仍能正确定位 owner；
- 失败中的有副作用 tools/call 不被通用自动重放。

### 兼容

- 单网关、静态路由、MCP 聚合/直连端点均保持可用；
- 旧注册格式不兼容，所有 MCP 服务实例必须按新协议重新注册；
- 重新注册步骤、旧格式报错与回滚方式有文档与验证记录。

## 15. 风险与决策点

1. **SLB 不支持按 MCP header 哈希**：先确认生产 LB 能力；若完全不能支持，再评审 owner 转发方案，不默认引入 Redis Pub/Sub。当前 Nginx 参考配置未执行 `nginx -t` 或真实 Nginx 流量验证，上线前必须补做语法、seed 头和同 owner 调用验收。
2. **客户端不自动重建会话**：提供最小重试封装或明确客户端改造要求。
3. **上游有状态实例故障**：只能保证服务重建，不能保证旧实例私有业务状态恢复。
4. **同服务副本工具集一致性**：由 MCP 服务方和发布系统保证，网关不做 toolsHash 校验；违规副本不属于网关保证范围。
5. **无状态 MCP 混合优化**：本方案不启用；后续按显式 `sessionMode` 独立设计，不自动猜测服务状态。

## 16. 最终决策建议

- 普通 API：沿用当前共享注册 + 任意网关 + 实例轮询；
- MCP 注册：任意网关写共享 etcd，升级为服务/实例二维注册；
- Agent 到网关：`Mcp-Session-Id` 一致性哈希；
- 网关到 MCP 实例：会话内 Rendezvous 绑定；
- 故障：会话与绑定失效后重建，不做网络会话迁移；
- 暂不引入共享会话存储、Redis owner 转发或无状态 MCP 自动识别。
