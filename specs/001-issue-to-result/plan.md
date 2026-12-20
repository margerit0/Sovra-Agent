# Implementation Plan: 从 Issue 取得修复结果

**Feature**: `001-issue-to-result` · **日期**：2026-12-12 · [规格](spec.md) · [任务](tasks.md)

## Summary

先验证一件可推翻的假设：在渠道重复投递、执行证据不全或回复回执丢失时，用户仍能得到唯一、可核对的结果。离线演练已完成。首条 Go 隔离旅程已按同一组可观察结果验证，不从实验导入代码；真实客户端与渠道另验。

## Technical Context

- **演练工具**：Python 3.11+ 标准库、Git、临时目录。SQLite 仅用于关闭连接再打开的恢复试验，不构成生产选型。单进程串行；不证明并发、断电耐久性或跨机一致性。
- **替身边界**：来源是已解析的可信事件，授权只允许固定测试身份、仓库和单一修改；固定 Worker 生成真实补丁，Git 在临时目录应用后检查结果。Router 用确定性文本渲染；模拟收件箱与本地记录独立，可注入“收下但丢回执”。无网络、无真实凭据、无外部写入。
- **排除项**：不接收不可信文件路径、Shell 或任意外部补丁。演练不证明模型能修复任意 Issue，不验证 GitHub 鉴权、客户端权限、计费或消息查询能力。

## Constitution Check

后续按[宪法 1.2.0](../../.specify/memory/constitution.md)和[生产索引](../../docs/mvp-delivery.md#隔离开发批次)组批。本机装配单列一批，逐一核对四种组合、拒绝路径和真实出口禁用状态。每项保留原依赖和验收要求，批末共用[双端全量回归](../../docs/mvp-delivery.md#分层验证)。

| 约束 | 本轮检查 | 接入前仍需证明 |
|---|---|---|
| I、VI 用户结果和证据 | 补丁能独立应用；失败及中断可复现 | 真实 Issue 到原对话，使用者取回的结果一致 |
| II 订阅与计费 | 不启动任何客户端 | F02 四种组合与实际认证来源，未启用 API 不回退 |
| III 授权 | 固定准入、旧尝试与无效授权不提交 | F03 撤权、取消及在途执行隔离；真实身份验证 |
| IV 单一答复 | Worker 只有结构化结果，确认和结果分开去重 | 真实主会话能重建，按受众过滤证据 |
| V 保持工作事实 | 暂存结果后独立核对渠道，未知时挂起 | 真实查询权限、延迟可见性与并发写入保护 |

## 既有离线实验的事件、记录与提交边界

1. **接单**：来源、仓库、事件 ID 组成业务键，完整内容指纹只用于检测冲突。重复投递返回原决定；同键异文留痕。拒绝只存审计，不分配工单。接受时在同一事务保存决定、授权范围、工单、当前尝试和待发确认。
2. **验证**：只处理测试仓库中 `labels.json` 的指定拼写。报告绑定工单、尝试、基准摘要、补丁摘要和检查结果。无证据保持未验证，失败不发成功消息；仅确认不能继续时发送失败说明。已结束工单不再接收新结果。
3. **交付**：保存有效证据与待发结果在同一事务。回复身份为工单和用途；本切片每单只有一版结果。按确认、结果顺序投递。重启只恢复未送达消息，先按身份查询收件箱。已送达补记回执，明确未送达再发，未知保留待核对。模拟收件箱不主动去重，以便暴露重复发送。

## 后续技术验证门槛

| 风险 | 实验 | 未通过时 |
|---|---|---|
| 官方客户端能否使用指定订阅 | 在获准的隔离账号环境分别验证两种角色和四种组合，记录脱敏的认证来源、使用量和失败原因 | 停在未验证状态，不换成付费 API |
| 执行能否及时收回 | 两种客户端分别在长测试中取消指定调用、停止整单、注入迟到结果 | 不开放真实写入；回到 F03 收紧执行边界 |
| 渠道能否可靠核对 | 在获准测试仓库注入回执丢失、读取失败和延迟可见性，核对原消息与受众 | 无法判定时转人工核对，不承诺远端恰好一次 |
| 远程工作区是否真实 | 本机保留一个仅未提交版本可通过的测试，云端处理并在断线后核对调用 | 不宣布云端就绪；不能退回干净副本验证 |

以上风险用于检验 [MVP 技术选型](../../docs/tech-stack.md)，未通过的路径不启用。[ADR 005](../../docs/adr/005-frontend.md) 明确原对话是交付入口，CLI 的控制回执不算用户已经收到交付物。真实 GitHub 写入前需维护者指定测试仓库、允许身份、权限与交付方式。

## Project Structure

### 生产切片与归属 · 2026-12-13 复核

遵循[共用布局与五项 ADR](../004-local-cloud-continuity/plan.md#project-structure)。F01 **不依赖其他功能先完成**。从受控 Issue 开始，在临时 Git 仓库跑真实准入、操作、验证、交付与重启；只替换外部来源、模型和收件端。测试替身只在测试中注入，不是 `local` 的默认身份或路由。

单模块 `sovra` 的 `go.mod` 指定 Go 1.27.5。`internal/source/github/issue.go` 只接收核验后的来源元数据，转换为 `internal/domain/event.go` 的不可变值语义，避免领域规则反向依赖适配器。`issue_test.go` 只用合成身份；真实来源核验留给 T028、T012。

`internal/store/open.go` 用 `database/sql` 和固定版本的 `modernc.org/sqlite`；迁移按 `migrations/NNN_*.sql` 顺序嵌入，在持有独占 Engine 锁后原子升级。`location.go` 校验部署路径，`location_windows.go`、`location_linux.go` 分别实现系统权限和进程锁。`open_test.go` 在独立临时目录实测第二进程、故障回滚及历史快照。

`internal/store/trigger.go` 按来源、仓库、稳定事件 ID 查重，指纹只判冲突。每个来源和仓库的接入端依次提交从 1 开始的连续补收位置，不将稀疏的平台事件 ID 当游标。`trigger_test.go` 覆盖并发重投、游标写入失败及进程中断。

`internal/domain/gate.go` 按本规格的显式准入表分流，既不直接接单也不调用 Router。`gate_test.go` 验证身份、范围、强度、原归属和重放，包括正文不能改变决定。

`internal/engine/eval.go` 在事务外调用只给建议的 Router；`internal/store/policy.go`、`accept.go`、`migrations/002_eval.sql` 保存版本、原输入引用、主会话位置与评估尝试。切版或重启让旧尝试失效，原事件回到待评估。提交前从账本重读当前规则、原范围及归属；`tests/integration/accept_test.go` 用进程中断和独立查询验证决定、授权、工单、确认意图全有或全无。T021 从 `queued` 工单和原 Mandate 开始重新核权，T023 以 `confirmation_intents.trigger_id` 为请求键接续主会话和外发队列。

`internal/engine/worker.go`、`dispatch.go` 用 `internal/protocol/local.go` 的执行尝试与原操作串接本机 `internal/runner/receipt.go`。`internal/store/worker.go`、`migrations/003_worker.sql` 在单写者下分表保存意图和本机事实；回执不授权。最终有界交付和已核准的撤权按单串行，工具在写事务外执行。中断在途操作转未知，旧执行权失效，主动接续由 F03 负责。`tests/contract/local_test.go` 验证重投、并发、撤权和冲突保护。

`internal/runner/workspace.go`、`identity_linux.go`、`identity_windows.go` 按目录和 `.git` 的系统标识绑定获准临时仓库，`verify.go` 用项目配置的字符串字段检查和受限 Git 命令生成基准补丁。首片只处理根级单一小型平坦 JSON；写前重读文件与版本。`internal/engine/dispatch.go` 逐动作沿用原调用登记和交付；`internal/runner/workspace_test.go` 验证负例、人工修改与同基准独立应用。

`internal/engine/router.go` 只从获准事实渲染；`internal/store/outbox.go`、`migrations/004_router.sql` 将主轮次、原输入位置、协调结论、待答引用和回复意图一起提交。由原 `confirmation_intents` 派生唯一确认，结果另按工单、目的地、版本排重。`internal/engine/router_test.go` 覆盖并发恢复、游标缺口和受众。

`internal/engine/report.go` 编排固定动作并接收结构化报告，`internal/protocol/local.go` 绑定结果摘要。`internal/store/evidence.go`、`migrations/005_evidence.sql` 匹配两端原记录，先在私有工单目录同步并重读补丁，在事务外复核工作版本，再一起提交主会话、报告、结果意图和工单阶段。`tests/integration/report_test.go` 核对失败、错版、缺证、迟到与事务中断。

`internal/engine/delivery.go` 只接受显式渠道，匹配回复键、原目的地和结果版本；`internal/store/delivery.go`、`migrations/006_delivery.sql` 记录接收凭据、失败、到期时间和修订。核对在事务外，交付前再读受众、来源、单据和前序；`sending` 中断也要先核对。`internal/engine/delivery_test.go` 验并发、失联、撤权和重试时序。

`internal/engine/issue.go` 用 `IssueFlow.Prepare` 串联受控事件、原请求确认、独立 Worker 建议、修复和报告；`Flush` 只从已保存的回复核对渠道，不要求原工作区或模型可用。`tests/integration/issue_restart_test.go` 在子进程运行同一生产路径，父进程通过管道充当不去重的独立收件端，并对修复前创建的同基准临时副本独立验补丁。两个中断点都只覆盖结果已提交后的恢复，不扩展到中途任务自动接续。

`internal/store/backup.go` 经独立读连接和 SQLite 在线备份接口建立一致副本，在私有临时库内核完整性、外键、角色并封存，之后才发布单文件。`migrations/007_restore.sql` 记录账本来源、快照身份和隔离核对项；`open.go` 在暴露账本前恢复身份，在共用写入口拦住业务操作，`worker.go` 和 `outbox.go` 另封住只读派工判断和预览。`restore.go` 对照同源原账本补记撤权、回执和原调用，独立记录费用与清理凭据。`tests/integration/restore_test.go` 另测 WAL 长读、写争用、旧备份和缺证，不改 T026 的普通重启语义。

`internal/source/github/poll.go` 固定受信 API 站点、仓库与 Issue 身份，按列表分别补收 Issue 和评论；通知只唤醒。`internal/store/source.go`、`trigger.go`、`policy.go`、`migrations/008_source.sql` 在页提交时复核 Policy 与断点版本，复用事件冲突和连续位置，在同一事务提交下一页。`internal/engine/issue.go` 从已存 Trigger 接续，派工前复核平台目标及原输入。`internal/source/github/comment.go` 独立遍历原对话、核对作者和完整内容；`internal/engine/delivery.go` 与 `internal/store/{outbox,delivery}.go` 区分从未交付与结果未知，在交付窗口前持久标记尝试，为本次回调签发一次性许可。`tests/integration/github_test.go` 注入本机 HTTPS 假服务，真实使用上述事务、HTTP 客户端与 Git 路径。没有默认站点、凭据发现或生产假服务配置。

| 用户可见结果 | 生产代码归属与提交边界 | 独立检查 |
|---|---|---|
| 拒绝或只接一单 | 根 `go.mod`、`go.sum` 和 `cmd/sovra/` 随首条旅程建立。`internal/source/github/` 负责来源身份、补收及实际渠道；`internal/domain/` 定义业务键与授权，`internal/engine/` 负责 Gate、串行 Eval、Router 主记录和 Outbox。接受决定、Ticket、Mandate、确认意图同事务；**不是**实验里的接单即派工。 | 包内 `*_test.go` 验证重复、越权与 Policy 失效；`tests/integration/` 用重复输入及进程中断核对实际收件数。 |
| 在原基准取回补丁 | `internal/store/` 提供唯一 Engine 账本、短写事务、迁移、一致快照与证据引用；`internal/protocol/` 定义最小进程内消息；`internal/runner/` 在绑定工作区校验身份、版本、写保护及本机原操作。仅获执行权后创建有效尝试；每次实际交付再核权。 | `tests/contract/` 验证登记不等于执行；`tests/integration/` 从原对话独立取回并重放，核对失败→通过、错版与撤权零误报。 |
| 重启仍取回原结果 | F01 持有回复业务键、证据发布和回执核对。结果与待发回复同事务；确认按请求、结果按工单/目标/版本去重。原结果归档与渠道补送不重派 Worker。 | 进程重启而非仅重开连接；分别注入已送达、可证未送达与未知，核对补丁摘要、验证次数与交付数。 |

F03 在这些记录上增加调度、控制与恢复，F02 接入真实角色，F04 扩展传输与云端证据治理。真实仓库写入和对话发送前，须先通过 F03 的撤权与最终出口验证、F02 对应路径的身份及调用约束，并另获指定仓库、动作、受众授权。T012–T015 仍是独立门槛，AC-01 与 F02 共用四组记录。默认不推送、不开 PR。

### 既有实验

`spikes/issue_to_result/` 中的 `flow.py` 负责离线记录及交付，`demo.py` 提供受控输入、补丁和验证，`test_flow.py` 复现实验。运行方式见[快速验证](quickstart.md)。

### B09 本机装配与文件归属

F01:T029 的直接前置 T027、T028、F02:T039、F03:T049 已通过隔离验证。对应 US-001、US-014（P0），沿用 FR-003–005、SC-001/003、AC-01、EX-02。Windows 与 WSL 先运行旧 IssueFlow 的反例：两个独立无账号角色接收端均为零，原对话却已收到确认与成功结果。此反例证明缺少角色装配，不能据旧有界字段建议认定两角色已经执行。

`internal/local/config.go` 只解析版本、账本/来源/项目/控制引用、仓库和单文件范围、两角色的客户端与配置引用、并发上限。拒绝未知字段、大小写别名、重复键、尾随值和替身/程序/环境/凭据/出口选项。`internal/local/local.go` 从受信 Go 宿主独立核对这些引用，装配一个 Store、Scheduler、SessionSupervisor、控制端点与原对话；配置只选择已登记对象，不提供信任、身份或启动能力。`cmd/sovra/main.go` 为唯一 main，`local.go` 处理显式配置路径，原 `ctl.go` 保留同机命令转交。独立程序没有原版启动器、人工绑定或可排序的外部出口，保持禁用。

来源每次提供经核验的 Issue 元数据，接单走原 ProviderEval；Router 与 Worker 的原请求、配置绑定、准备和协议收件分别核对。Worker 只能提交带两端工具事实的结构化报告，Router 再经原报告与 Outbox 交付。本机控制复用 Tickets、Intent、查看权及原账本；原对话控制可在业务输入等待时独立核权。重启不覆盖已有 Policy、控制许可或并发修订，不新建账本，不自动重跑已接受的工作。未知模型或渠道收件只核对。

`tests/integration/local_test.go` 使用两类无账号协议进程、受限 MCP、临时 Git 和独立不去重收件箱验证四搭配；逐一核对接单、角色实收、协议、原工具、原对话和同基准补丁。配置和身份拒绝、第二 Engine、两个控制入口、撤权最终屏障、失败/未知及接收后回执丢失另有反例与定向 race。源码、入口、测试及 README、tasks、quickstart、生产索引增量只归 T029，不改迁移、依赖、其他任务或真实验收状态。批末冻结同一源码进行双端全量，全部通过后只做一个中文本地提交。

装配专项另实证报告正常结单与成果实收之间的撤权缺口。`internal/store/control.go` 只让仍有有效原授权的 closed 工单接受 stop；暂停、恢复、取消仍按在办条件拒绝。`stop.go` 在原同单锁和优先事务中撤回授权、废止代次并取消尚未发送的原回复，保留已执行和已接收事实。此最小增量归 T029，不改变其他任务的完成记录。`App.Flush` 跳过 cancelled，unknown 保持原键核对。`tests/integration/local_fixture_test.go` 在原期限内等待标记完整发布；`local_fixture_windows_test.go` 用真实排他句柄验证 Windows 共享冲突的等待，不把该夹具现象归因于生产进程启动。

### F01:T030 原来源 URL 大小写修复

F01:T012 的原生只读补收已核原主体、私有测试仓库和 Issue 的固定数值身份，但服务端返回的仓库名称保留大小写，原 `checkIssue` 对完整 URL 作相等检查，误拒了同一对象。新增 T030 直接依赖 T028，按[跨阶段验收](../../docs/mvp-delivery.md#跨阶段验收)先复现再修复；未通过的 T012 不作为开发前置。

`poll.go` 仅对 `/repos/` 后 owner/repository 两段容许 ASCII 大小写差异，Issue 与评论/原回执复用同一严格 URL 检查；命名仓库分页沿用该路径规则，原固定数值仓库路径和下一页参数仍独立核对。受信协议与源站、其余端点、Issue ID/编号、PR 类型、权限、正文与版本约束保持；用户信息、查询、片段及编码对象路径拒绝。不跟随响应 URL，也不新增发布能力。

`url_case_test.go` 使用合成站点和对象，直接调用既有方法，实测旧实现的行为失败后再修复。Windows 与 WSL 对同一最终源码核定向、原三轮 GitHub/恢复专项、普通/race 全量及工具检查。修复后的原 Issue 只读复验须单项授权，最多六 GET；本项只记录来源补收与事件一致性，T012 的叫停先于执行和无害接收端仍另验。结果见[修复记录](quickstart.md#f01t030-github-来源-url-大小写修复)。
