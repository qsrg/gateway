# 任务清单（2026-11-23 盘点定稿）

三桶分类，排序原则 **A 正确性 → B 生产化 → C 扩展**。
当前迭代范围：~~A1–A7 + B6 + B8~~ **已于 2026-11-23 完成**（含测试与 e2e 验证）。下一迭代候选：B1/B2/B3/B4/B5/B7，启动前先盘问。

2026-11-25 已完成常规 API 动态发现改造（ADR-0004）：统一 `/api/<服务ID>` 自动路由、微服务直写 etcd、注册接入包 `pkg/apireg`、受限换实例重试、控制台 API 服务页与全生命周期 e2e。v0.3.1 修复评审复核问题：重注册撤销旧 lease、key 删除自愈、apireg 独立低依赖模块、严格 host 校验、etcd 停机启动超时、根路由与覆盖显示。

## A 桶：正确性缺陷（本轮做）

- [x] **A1 上游会话失效自愈**：`tools/call`/`tools/list` 失败时识别上游会话已死（连接错误/会话关闭），丢弃缓存的 `ClientSession` 并重建一次。现状：上游重启后调用永久失败（`MaxRetries:-1`）。验收：上游进程重启后，同一 agent 会话无需重建即可继续调用。
- [x] **A2 注销清理存量上游会话**：registry watch DELETE 时通知会话层，关闭所有下游会话中该 server 的上游连接。验收：注销后上游侧无残留会话（上游日志可证），且不影响同会话中其他 server 的调用。
- [x] **A3 下游会话 idle 过期**：会话加 idle TTL（默认 30min 可配），后台周期清扫，过期即关闭并回收上游连接。验收：闲置会话在 TTL 后被回收（`/_console/api/sessions` 可见），活跃会话不受影响。
- [x] **A4 优雅停机回收会话**：进程收到退出信号时关闭全部下游会话（连带上游），再退出。验收：停机后上游侧会话被正常关闭。
- [x] **A5 etcd 启动容错**：`NewEtcd` 初始快照失败时退避重试（带日志），不再 panic。验收：先启动网关、后启动 etcd，网关最终自动进入正常服务。
- [x] **A6 简化注册冲突检查**：去掉 O(N) 全量 tools/list fanout（命名空间下全名冲突本就不可能），保留名称唯一 + 新 server 可达性检查。验收：注册耗时不再随注册 server 数线性增长；ADR-0001 相关表述同步更新。
- [x] **A7 calls flush 失败可观测**：flush 连续失败时在 `/_console/api/status` 暴露失败计数/最近错误（当前只记日志）。验收：停掉 MySQL 后状态页能看到写入异常，恢复后数据继续写入（已丢部分如实计数）。

## B 桶：生产化缺口

### 已知小项（缓办）

- [ ] **Nginx 参考配置实测**：当前多实例行为由 testlb 验证；上线前必须用真实 Nginx 执行 `nginx -t`，并验证 seed 头与 initialize→tools/call 同 owner。
- [ ] **故障实例被动避让**：已确认 lease 摘除前可能持续命中死实例，用户决定暂缓；后续做失败实例过滤 + 冷却恢复。
- [ ] **会话目录异步化**：已确认同步 Put/Delete 可能阻塞调用路径，用户决定暂缓；后续可改本地期望状态 + 后台合并同步。

- [x] **invalidateUpstream 比较后删除（compare-and-delete）**：2026-11-27 已修复为 `invalidateUpstreamIf`，旧调用失败不会误删并发新建的健康绑定，并有确定性交错测试。
- [ ] 新增回归测试的验收步骤固化为「必须在旧实现上失败」（评审建议，已在 readTail/生命周期测试上执行）。

### 本轮做（部署化 + 测试）

- [x] **B6 部署物**：Dockerfile（多阶段：前端构建 + go build + 精简运行时）、Makefile（build/test/frontend/docker）、`.gitignore`（`bin/`、`node_modules/`、`var/` 等；`internal/console/dist` 入库保证 clone 即可 go build）。
- [x] **B8 测试补强**：registry/etcd 实现集成测试（Docker etcd 或环境门控）、console API 测试、e2e 冒烟脚本（起依赖 → 注册 → 调用 → 控制台查询 → 摘除验证，一条命令跑完）、基础压测脚本。

### 后续迭代（架构级，单独设计）

- [x] **B1 多实例会话粘性**：已于 2026-11-27 完成。生产多实例完整方案见 [生产多实例改造方案](design/2026-11-26-multi-instance.md)，包含 MCP 多实例注册、会话内上游实例绑定、SLB 粘性、初始化种子一致性、etcd 全局会话目录与多实例 e2e。
- [ ] **B2 tools/list 缓存**：TTL 缓存 + `tools/list_changed` 订阅，替代每次全量 fanout。
- [ ] **B3 Prometheus 指标**：QPS/延迟/错误率/上游健康，控制台接图表。
- [ ] **B4 限流/熔断**：按 agent/server/路由维度。
- [ ] **B5 agent 鉴权体系**：API Key per agent/租户；控制台鉴权仍限内网口径。
- [ ] **B7 控制台体验**：自动刷新、调用信息时间范围选择器（后端已支持 from/to）、前端分包。

## C 桶：能力扩展

- **未来考虑**：C2 下游 SSE/进度通知透传（长任务体验）；C4 灰度/权重/header 路由。
- **继续排除**：C1 resources/prompts 聚合、C3 gRPC 透传/转码、C5 WAF/防重放、C6 控制台路由编辑与用户体系/OIDC、C7 模型网关（永久不做）。

排除项若要翻案，先过盘问并补 ADR。
