# Implementation Plan: 干预和恢复正在执行的工作

**Feature**: `003-task-control-recovery`（F03） · **Git 分支**: `main` · **日期**：2026-12-12 · [规格](spec.md) · [任务清单](tasks.md) · [验证指南](quickstart.md)

## Summary

第一条离线旅程从用户在长测试中说“停一下”开始。目标唯一且有暂停权时，先阻止该单的新操作，再在原对话问一次；能说明当前测试是否真的退出。用户手动改代码后，明确要求继续才复核权限、工作区和在途事实。若明确永久停止，则即刻撤权，重启也不能恢复。第二张工单继续运行，用于验证隔离。

**六条 P0 故事已有离线实验，不开放真实写入。** 已验证本机模拟出口对旧执行者的拦截；T026 按单项授权补无账号 Windows/WSL 系统边界，真实客户端、渠道和跨机写入仍须逐项联验。

## Technical Context

- **实验环境**：Python 3.11+ 标准库、`unittest`、临时 SQLite、固定文本样例和 Git。先在个人 Windows 设备离线运行；用模拟执行端代表本机与自有云。生产方案见 [MVP 技术选型](../../docs/tech-stack.md)，未以实验栈定案。
- **信任边界**：固定事件提供来源、已核实身份、当前策略及分类后的意图。Engine 决定权限和状态，Router 统一答复，Worker 提交处理事实，Runner 按原调用执行或核对。模拟出口独立计数，不用控制器自报成功代替实际接收。离线不解析真实账号或任意命令，不读取客户端配置。
- **规模与时序**：普通名额按 1、2 两组测试，另有且仅有一个人工唤醒名额；控制决定无需等待工作名额。长测试采用可阻塞的替身，要求新指令被处理先于原测试返回，而非以延时猜测。重试、宽限期和断线用可推进的测试时钟。
- **范围**：每张工单只有一个权威工作区和一个有效工作执行者。参考 [F01 的交付规则](../001-issue-to-result/spec.md) 与 [F02 的发送契约](../002-provider-subscription/contracts/provider-routing.md)，不把两套实验数据库直接拼成产品。跨机写权限交由 F04 联验；跨渠道身份与评审、全局暂停分别与 F05、F07 联验。

## Constitution Check

后续按[宪法 1.2.0](../../.specify/memory/constitution.md)和[生产索引](../../docs/mvp-delivery.md#隔离开发批次)组批。改令批次串起输入、调度、后台调用和定向验证。撤权、恢复及最终出口按各自的故障点单独留证。每项保留原依赖和验收要求，批末共用[双端全量回归](../../docs/mvp-delivery.md#分层验证)。

按[宪法 1.0.0](../../.specify/memory/constitution.md)做调研前及设计后复核。两轮均通过**设计门槛**，无例外。真实执行权、订阅与进程退出仍是验收条件。

| 原则 | 调研前约束 | 设计后核对 |
|---|---|---|
| I 用户结果 | 人能改令、暂停、恢复和叫停 | 从两张工单和原对话出发，检查实际动作、状态和回答顺序 |
| II 订阅与费用 | 不能因恢复或提问静默付费 | 复用 F02 授权语义，控制答复可用已知事实；暂停、撤权后不新发付费任务 |
| III 用户控制 | 只有有效评估能接单，控制动作逐项核权 | 暂停不撤权，取消不结束工单，永久停止不可恢复。旧规则、旧暂停和旧执行代次不能复用 |
| IV 一个对话主体 | 区分收件、执行与验证 | Router 负责去重、按受众答复；Worker 回报处理位置，状态标签不直接触发通知 |
| V 保住工作事实 | 不重放、不覆盖人工改动 | 核对原调用、工作区和验证依赖；外部结果未知时不重发，冲突时不写入 |
| VI 可复现证据 | 模拟不解除真实验收 | 静态样例、设计试验、后续实验与真实联验分别记录，明确反例和未覆盖项 |

## Phase 0：研究结论与开放条件

见[调研记录](research.md)。五项用户决定已明确。以下是实现与真实联验必须用证据解决的能力问题，不再用新的默认行为替代用户决定。

| 风险 | 首轮决策 | 不满足时 |
|---|---|---|
| 模型被长命令阻塞 | 测试由执行端后台运行，按调用标识控制；输入接收与已处理分开 | 未证明两种客户端同会话中途改令，AC-09 不通过 |
| 旧工作已排队 | 每单执行代次与最终出口复核；对控制生效、外部启动分别记证据 | 无可靠控制顺序的路径不得开放真实写入 |
| 退出请求影响其他任务 | 先用模拟执行端验证安全退出及分级终止，平台能力另验 | 缺独占、安全或退出证据则待核对，禁止扩大终止范围 |
| 同文件可独立、跨文件也会冲突 | 在固定样例中比较实际内容、计划及已知依赖；写前再检查版本 | 影响不明先问，不复用失效验证结论 |

## Phase 1：设计与用户旅程

[数据模型](data-model.md)定义身份、控制权和事实记录；[接口契约](contracts/task-control.md)定义输入、动作和回报；[17 个合成场景](contracts/control-cases.json)已用于控制器回放测试。先验证“能否继续”，再决定“如何执行”。

1. **接收与决定**：记录来源事件及业务键，当前身份和规则决定可做的动作。明确指令直接按权限处理；“停一下”先区分目标不清与停止范围不清。只有后者且目标唯一、具备暂停权才先暂停。暂停、执行代次变化和待问问题一起提交，避免重启后问题丢失或重复。
2. **操作与交付**：执行端按原调用处理。撤权只阻止未来动作，不证明既有动作已退出。控制通知、收尾和核对不授予新的业务执行权。模拟时用相同的串行边界仲裁控制与启动，并在实际外发前注入竞态。真实部署还须证明最终执行端能拒绝失效工作；仅在排队时检查无效。
3. **恢复与人工接管**：先恢复暂停标记、输入位置和已发记录。只在本次暂停得到明确恢复指令、复核通过后继续。发生冲突或无法判断时，原对话一次只问一个具体问题。旧动作可能仍在写入时先核对；新测试只证明当前版本。
4. **满载和异常**：已有工单的人工唤醒优先，新单与自动输入不能使用额外名额。重启不清除受阻状态；策略切换时只重评失效候选，不扩大在办授权。永久停止与正常结单分开处理。

| P0 用户旅程 | 功能要求与标准 | 验收依据 |
|---|---|---|
| US-003 满载仍能追问 | FR-001 → SC-001 | AC-18 |
| US-007 中途改为定向测试 | FR-002、FR-003、FR-005 → SC-002 | AC-09 |
| US-005 撤权与安全收尾 | FR-003、FR-004、FR-009 → SC-003、SC-008 | AC-21、EX-11、EX-14 |
| US-006 暂停、人工修改与重启 | FR-003、FR-005、FR-006、FR-010 → SC-004、SC-007、SC-008、SC-009 | AC-20、EX-03、EX-12、EX-13、EX-14、EX-15 |
| US-017 一次只问一个问题 | FR-003、FR-006、FR-007、FR-010 → SC-005、SC-009 | AC-19、AC-20、EX-15 |
| US-018 旧评估失效和结单复核 | FR-008、FR-009 → SC-006 | AC-22、AC-21 |

## Project Structure

### T031 工单阶段与执行代次 · 2026-12-14

US-003 的 FR-001、SC-001 本轮只核对执行隔离。F01:T021 已提供单写事务、每单唯一活动尝试和工作区约束。沿用原接单决定与 Mandate，不以会话或名额授予执行权。

- `internal/domain/execution.go` 定义阶段和尝试位置。保留 F01 的 queued、running、reconciling，区分可推进的 running 与等待核对。`internal/protocol/local.go` 在原 Assignment 携带本次逻辑会话引用、Runner 和名额。空值表示未指定，原全本地调用无须虚构设备或会话。
- `internal/store/attempt.go`、`worker.go` 和 `evidence.go` 共用派工、核权与结束路径。由 Engine 按原尝试换代，在同单交付锁和写事务内作废旧尝试、沿用绑定并递增代次。`internal/store/migrations/018_attempt.sql` 扩展原 assignments，保护代次。Store、`internal/engine/prepare_test.go` 和 `tests/integration/` 的旧版迁移夹具同步还原原表。
- `internal/store/attempt_test.go` 先验证并发首派、迟到报告、代次回退和两单同名文件，再覆盖并发换代、回滚、重开和未明调用。T032 输入、T033 名额分配、控制与自动恢复另验，完整 AC-18 仍待联验。

### B01 满载时在原会话中途改令 · 2026-12-14

- T032 在 `internal/store/accept.go` 提交原对话归属。迁移 `019_input.sql` 以原 Trigger 引用保存工单内顺序。`internal/store/checkpoint.go` 与 `internal/engine/input.go` 在接收前记未知，原会话查证后才能补投。按连续消费位置提交进展，未决调用从原账本的同一快照读取。`internal/store/evidence.go` 拒绝跨过未读追问结束工作。
- T033 在 `internal/engine/scheduler.go` 由单个活动 Engine 管理普通队列和人工优先顺序。`internal/store/attempt.go` 在写事务复核原尝试与额外名额。名额和指令会变化，`internal/engine/worker.go`、`dispatch.go`、`report.go` 使用同一 Worker 的同步快照，最终执行仍由账本复核。
- T034 在 `internal/runner/background.go` 通过有界启动回调交接独占只读检查，后台等退出。迁移 `020_background.sql` 和 `internal/store/background.go` 记录目标、取消及终态。`internal/store/worker.go` 继续按原业务键去重，未知仍拦截冲突写入。仅模拟协作退出，未引入系统进程树控制。
- T035 在 `internal/engine/redirect.go` 提交原执行者的结构化改令。迁移 `021_redirect.sql` 与 `internal/store/redirect.go` 关联原调用、输入、策略修订、主会话通知及新验证。先原子提交，再在同单锁内向原设备请求退出。F01 报告可沿用同一尝试的基线和编辑，验证必须来自本次指定调用，补丁与工作版本仍须核验。
- 三份迁移位于 `internal/store/migrations/`，旧版账本测试按逆序还原。定向反例在 `internal/engine/input_test.go`、`internal/engine/scheduler_test.go`、`internal/runner/background_test.go` 和 `tests/integration/redirect_test.go`。F02 交接夹具补齐已消费进展。离线复核和限制见[验证指南](quickstart.md#b01-满载时在原会话中途改令)。

### B02 按权限停止整单并核实退出

- T036 在 `internal/domain/control.go` 区分控制动作、原请求人、本次暂停及单条显式授权。受信配置首次绑定维护者，后续仅本人能按修订替换许可集。每条许可只对应一人、一单和一个动作，仅当前修订内的条目有效，旧修订可追溯。`internal/store/control.go` 用当前 Policy 和许可复核，原决定和冲突分开留存。回执供内部核对，不作为新许可。
- T037 的 `internal/engine/stop.go` 接收已核实、已分类的单项请求。`internal/store/stop.go` 与 `open.go` 复用同单锁和单写连接，控制写入优先于后到的普通事务。核权通过后在私有账本目录创建 `pending-stop-<工单号>` 空标志，提交失败或中断时阻断原单。只有 SQLite 中的决定能确认撤权。重开只把仍有效的对应授权置为 `stop_pending`，不得从标志推断停止成功或自动重发。明确再提交须重新核权。`worker.go` 阻止未明首派，`outbox.go`、`delivery.go`、`restore.go` 分别处理撤销未发意图、迟到的原收件凭据及旧快照核对。沿用原回复键、种类、受众、状态与回执。成果的执行代次从 `outbox.turn → reports.attempt_id → assignments.epoch` 追溯，接单确认来自原评估，没有执行尝试。
- T039 的 `internal/store/terminate.go` 读取撤权时登记的原调用，信号交付前先记未知。由执行端在提交后单独调用 `internal/runner/terminate.go` 的 `Terminator.Sweep`，按原目标、独占边界和中断风险逐次复核。宽限期从协作请求确认后计算并持久化。`tree_windows.go` 和 `tree_linux.go` 只判断受控替身提供的边界证据。现有 `Background.StopChecks` 仅请求协作退出，未接入系统进程树、自动调度或真实入口。
- 三项共用 `internal/store/migrations/022_control.sql`。控制决定、撤权和在途清单同事务提交，旧库夹具按逆序还原。定向反例与回归在 `internal/domain/control_test.go`、`internal/store/control_test.go`、`internal/store/stop_test.go`、`tests/integration/stop_test.go`、`internal/runner/terminate_test.go`，重开复用 `internal/runner/workspace_test.go` 的临时仓库。复现见 [B02 验证记录](quickstart.md#b02-按权限停止整单并核实退出)。

### B03 同机管理身份

F03:T038 对应 US3（US-005、US-006，P0），以 T036 的人工主体为边界。`internal/control/endpoint_windows.go` 只创建当前用户 SID 专用、拒绝远程的首实例管道，`endpoint_linux.go` 只接受当前用户拥有的 0700 目录中的具名 Unix 套接字。两端均使用不可默认继承的连接。`identity.go` 在传输之上核实双向 TLS 证书，按已登记证书绑定主体，分发单次请求。服务名 sovra.local 仅用于校验证书，不查 DNS。

受信宿主须在隔离安全上下文内提供各自的私钥、独立核对的证书和人工登记。没有隔离证明或有效绑定时关闭入口。一个连接处理一次请求，传输回执只关联请求号与指纹。动作所属事务负责核权、去重与保存历史。`identity_test.go` 用独立进程和内存证书检查冒充、继承与撤销，见[验证记录](quickstart.md#b03-同机管理身份)。不在端点访问账本，不装配 CLI 或工单动作。

### B04 暂停、人工修改与重启

T040 对应 US4（US-006）。`internal/engine/pause.go` 处理明确请求，`internal/store/pause.go` 与迁移 `024_pause.sql` 保存本次暂停和原阶段。原进展、阻塞原因与在途事实留在原表。冻结和换代一次提交，优先保留已接收事实。首派、输入、工作区、模型、改选与回复在最终放行处核对暂停。`internal/runner/background.go` 只接入原账本的协作退出。反例在 `internal/engine/pause_test.go` 和 `tests/integration/pause_test.go`。

T041 在 `internal/runner/review.go` 对照目录和 Git 身份、目标字段与未提交版本。受信项目可在首派前加入一个另获只读许可的规则文件，规则名进入工作区绑定，规则内容进入证据版本。`workspace.go` 在替换前核对文件、字节、权限与依赖。`review_test.go` 和 `workspace_test.go` 使用独立临时仓库验证。

T042 由 `internal/engine/resume.go` 先核读取许可，在写事务外复核工作区。`internal/store/resume.go` 和 `025_review.sql` 关联原暂停、工作版本、目标、追问、证明和新尝试。落账时复核控制许可、授权、全局暂停、最新输入、执行位置、名额及在途事实。`worker.go` 对恢复后的工具按复核版本与指令放行。`tests/integration/resume_test.go` 覆盖并发重投与撤权交错。两次新增迁移分别同步 Engine、Store 和集成测试的逆向夹具。

T043 在 `internal/store/open.go` 和 `recover.go` 先核对账本关联，再废止旧尝试。`internal/engine/recover.go` 按原单核对送达、调用与回复，最后在调度锁和单工单锁内重核代次与控制。未读输入仍须在工具启动前处理。`tests/integration/recovery_test.go` 复用 F01 的非去重收件端，进程中断与连续旅程见[隔离记录](quickstart.md#b04-暂停人工修改与重启)。

### B05 必要时只问一件事

T044 对应 US5（US-017，P0）。`internal/engine/attention.go` 复用 Router 和 Delivery，只接受结构化的修改目标、查询和障碍引用。`internal/store/attention.go` 将请求、主记录与待发一起提交；`026_attention.sql` 扩展原 Outbox 种类，保留原键、受众、发送窗口和回执。问题可以没有目标工单；已定位的工单最多一个未决问题，问题保留原输入和本次暂停的关联。未知收件仍按原键核对，不唤醒 Worker。

`internal/store/attention_retry.go` 在重试交接前保存运行窗口，临时故障仅在确认可安全重试时按 2、4、8 秒最多三次。准备失败和收件不明不自动执行。`attention_wake.go` 结束受阻执行权并保存原执行者与障碍引用；有效人工输入、维护者明确重试或原执行者提交的匹配调用事实须分别复核，只有通过才接续原工作区。自动输入、暂停、停止、旧事实和失效权限不解除障碍，不产生通知。

反例和用户结果在 `internal/engine/attention_test.go`、`attention_flow_test.go`，旧库升级和失败回滚在 `internal/store/attention_test.go`。新增迁移同步 Store、Engine 与集成测试的逆向夹具及版本断言。复现与隔离范围见[验证指南](quickstart.md#b05-必要时只问一件事)。含糊停止的事务和回答动作留给 T045；CLI、真实身份、模型和渠道不在本批。

T045 对应 US5（US-017、US-006，P0）。`internal/engine/intent.go` 读取已保存的来源正文，只识别有限的明确中文命令，排除引用、代码和自动消息；可信入口提供已核实身份及唯一目标，正文和调用方自报动作不能授予权限。`internal/store/intent.go` 在同一控制事务内保存暂停、执行代次、旧尝试失效和唯一问题，迁移 `027_intent.sql` 关联原输入、问题、本次暂停和完整控制指纹。同键异义进入原 `control_conflicts`，不覆盖原决定；已处理控制输入不再进入普通 Eval 或 Worker。

目标不明只生成目标问题。范围不明且确有暂停权时沿用 T040 冻结规则，问题按提问人的当前权限列选项；`store/attention.go` 与 `delivery.go` 在实际发送边界核对问题和受众，控制许可变更与接收串行。回答提交时再次核对问题、本次暂停和各项动作；定向取消不恢复，复合取消与恢复分别核权并用稳定子键去重。恢复复用 T042 的工作区、在途和最新要求检查，明确停止复用原停止封单机制。问题过期、撤权、重投、重启和背景补充均不自动恢复或强制终止。

`tests/contract/control_test.go` 和 `control_replay_test.go` 以生产 Engine、Store、Router 和分级终止重放全部 17 个契约样例，逐事件记录状态并由非去重收件端确认先暂停后发问。`control_risk_test.go` 覆盖事务回滚、撤权、问题过期、复合动作、独立调用、并发冲突、24 种旧执行与控制排列，以及无账号进程在提交后、发送前退出。固定命令语法和合成入口的证据不证明任意自然语言识别或真实身份与渠道；CLI 装配仍按原任务另行实现。

T046 对应 US6（US-018，P0）。`internal/engine/policy.go` 对已核实的原对话和唯一目标识别明确叫停。`internal/store/policy_stop.go` 和 `stop.go` 复用 F01 的原事件排队和停止优先通道，旧尝试在封单前拒绝，新决定与撤权同事务提交。控制候选以原控制指纹绑定目标和授权修订，重排只换接单规则版本，普通接单建议无法提交它。

`internal/store/migrations/028_policy.sql` 为原版本表追加条件，旧版本按单请求人显式名单处理。受信替身可提交推断候选，默认关闭自动接单。单规则配置按来源、仓库、对话、文件、原请求人和强度复核，推断还依赖自动模式和原规则。`policy_notice.go` 比较切换前后条件，按工单和修订记录变化，通过原状态答复队列跟在确认后发送。来源或受众失效时保留待核对状态。专项见 `internal/engine/policy_test.go`。

T047 对应 US6（US-018、US-005，P0）。`internal/store/reopen.go` 与迁移 `029_reopen.sql` 将原对话、原请求人和原强度复核放在 Eval 领取事务中。重开评审只记跟踪。人工追问获准后沿用原工作区和会话，旧尝试保持结束。`internal/engine/reopen.go` 按原输入和代次进入恢复检查，`recover.go`、`resume.go` 保留核对与名额限制。指定的追问者只有追问权。复核失效只撤销原单，原输入仍符合当前准入且无人承接时回到 Eval。原先启动的旧成果只查回执，不重发。

合成入口标记混合输入后，按保存的明确语法分别核对停止和新请求。控制账本与接单账本各用一次原事件键，停止决定先提交。拒绝乙不影响甲。通过 `tests/integration/reopen_test.go` 核对接续、拒绝、迟到与实际收件。

### T048 同机命令与控制记录

`cmd/sovra/ctl.go` 仅转交明确命令。`internal/control/cli.go` 先输出请求号，单次调用原双向认证通道。`ticket.go` 核对主体、工单查看权和资料披露权。`internal/store/ticket.go` 在同一读快照取得原决定和现状。直接请求的服务端修订随决定保存，重放只按原主体和用户意图比对，兼容旧指纹。

`internal/store/settings.go` 与迁移 `030_control.sql` 持久化并发修订，复用原 Policy 和许可替换事务。管理操作共用 ctl 请求号，工单号 0 仅用于维护决定。`internal/engine/scheduler.go` 在调度锁内重读最新上限。旧库夹具同步到 030。`tests/integration/ctl_test.go` 用临时认证连接核查提交及重开后的事实。

### T049 撤权和接收顺序

`internal/engine/control_dispatch.go` 接收 `internal/control/ticket.go` 交来的已认证操作。原对话经 `internal/domain/gate.go`、`internal/store/intent.go` 和 `internal/engine/intent.go` 核对原输入与明确意图。工单维护者和单项受托人可以不在接单名单中，提交仍须逐项核权。`internal/store/accept.go` 允许明确停止越过待评估的普通输入，保留同一对话只运行一次评估的约束。`policy_stop.go` 与 `stop.go` 在撤权事务中关联评估、原请求和问题。

工作区沿用 `DispatchLocal` 的同单锁和受控文件写入，模型沿用 `SendModel` 的单写连接与固定合成接收方。`internal/engine/delivery.go` 仅允许在调用内完成收件的受信实现通过 `ReceiveInline` 发送。普通 GitHub 适配器只能查询，假服务的包装仅在测试中存在。`internal/store/delivery.go` 在暂停和撤权后允许对账原发送窗口，仍检查来源和受众。`tests/integration/control_race_test.go` 从临时文件、固定接收方和不去重的渠道取证。原渠道、恢复、策略与契约测试显式标明同步接收边界。

### T026 无账号系统边界联验

本项按单独授权推进，归属 US-005、US-006、FR-003/004/010、SC-003/008 和 EX-11/14；不启动 F04:T021，不把 WSL 结果当作 Linux 自有云验收。所有新增接口、夹具、文档和验证增量均属于 F03:T026，共用文件不另分任务。

- `internal/runner/process.go` 提供由受信宿主装配的 `ProcessTrees`。按原工单、调用和尝试保留边界，正常退出要求带新请求号的 ACK；强停请求、原父 Wait、全边界 Wait 和全成员归零分开。Windows 在等待后代之前保存原父句柄的退出结果，Linux 由 PID 1 保存业务父进程的原生 Wait；父已退出不代表整组已退。原生观察失败保存 `wait-failed`，不生成退出凭据，也不释放未确认的边界；已取证的非零退出仍记失败结果。`ReviewRisk` 使到期前的旧安全判断失效。没有平台能力则关闭路径；不接管已有 PID，不提供账号或客户端发现。
- `process_windows.go` 在受限令牌与独立桌面下暂停创建当前宿主的副本，只继承两个明确的标准管道，加入匿名独占 Job 后才恢复。随机限制 SID 仅获得本轮目录权限，管理钥匙、父进程及管理管道仍受原 ACL 保护。仅受信宿主可登记一个同映像、同令牌、同桌面和同 Job 的后代，用原 `PARENT_PROCESS` 句柄建立父子关系，暂停时独立核实父 PID 后恢复。每次核原进程创建时间、Job 完整成员及禁止脱离/关闭即杀的配置；没有放宽受限进程自行创建后代的权限。
- `process_linux.go` 仅使用用户 scope 已委派的 cgroup，在创建时原子归组；使用新用户、挂载、PID 和网络命名空间，私有 `/proc` 与 chroot 不暴露宿主目录和 cgroup 写入口。只复制当前 ELF 明确依赖的公开系统库。PID 1 收尸器保留后代；原业务父退出不隐式杀后代。强停仅向原 cgroup.kill 写入，原 Wait、原始信号状态和成员数分别核对。
- `cmd/sovra/main.go` 在普通命令分发前接入受限子进程引导，不添加账号或真实执行入口。`tests/processfixture/` 为固定无账号协作进程；`clock.go` 只为本例内宽限读取原生单调计数器，与 Go 单调增量交叉核验，并分别保存墙钟是否可信。实际 ACK 到强停还须满三秒；不改变生产 Clock 或宣称 WSL 墙钟通过。`tests/integration/t026_*_test.go` 从两入口检查身份、原退出、风险变化、故障、独立接收及重投。既有替身仅证明契约，不成为操作系统证据。
- `internal/store/intent.go` 对明确停止先用只读快照查原回执，避免查重先争写锁；同键异义仍在原写事务留痕。`policy_stop.go` 在 Eval 写入失败后，持原锁复核来源与当前控制权，仅为获准原事件保存持久阻断。它不替代撤权决定，不自动补交；无权请求不能封单。本项沿用现有迁移，不新增 schema 或版本。
- `internal/runner/process_wait*_test.go` 核原生观察失败；T026 的实际非零退出和强停用例另核退出事实。现有 `control_race_test.go` 增加稳定原事件与合成用量夹具；`final_boundary_test.go` 的固定独立接收进程在 `TestMain` 直接处理原协议，仍启用 race，不让测试框架输出混入回执。共享变更均随 T026 提交。
  - `tests/contract/parity_test.go` 在本轮共同回归失败后补独立接收进程 stderr、尾部 stdout、PID、原 Wait/退出码及取消前上下文诊断。保持原协议、非去重计数与异常退出即失败，不因缺日志容忍退出 1；此项验证增量归 T026，不重做 B16 已提交实现。

本项无账号证据和真实路径分开记录到 [quickstart](quickstart.md#f03t026-无账号系统边界联验)；未取证的原 T026 范围保持未勾选。新宿主适配不自动接入真实客户端、共享服务或模型。

### 生产切片与归属 · 2026-12-13 复核

遵循[共用布局](../004-local-cloud-continuity/plan.md#project-structure)。依赖 F01 的工单、Policy 版本检查、操作登记、唯一工作区和 Outbox；不另建账本或第二套执行权。先用可计数的替身验证，真实客户端联验依赖 F02，双机联验依赖 F04，不能反过来阻塞本地控制实现。

| 用户旅程 | 生产职责 | 验证归属 |
|---|---|---|
| 满载追问、改令 | `internal/engine/` 扩展调度、输入游标和指令版本；`internal/runner/` 管理异步调用、定向取消与平台进程树，复用 F01 原操作。F02 只适配客户端会话。 | 包内 `*_test.go` 验证顺序、名额、旧证据；`tests/integration/` 两单对照，实际改令必须早于测试返回。 |
| 两入口撤权、暂停、人工修改与恢复 | `internal/domain/` 定义分项权限、暂停和终止，`internal/store/` 优先提交控制决定，`internal/engine/` 仲裁最终交付及重启。`cmd/sovra/` 接入 ctl，`internal/control/` 持有同机受保护入口及请求回执，供 F02/F04 注册维护动作。 | `tests/contract/` 消费 17 组事件，`tests/integration/` 覆盖双入口、同账号后台反例、锁竞争、工作区重读、子进程与在途事实。 |
| 一次一问、调整规则 | `internal/engine/` 复用 F01 Eval、Router 和待发记录，区分原对话 Gate/Eval 与直接操作。`internal/control/` 提供并发、规则及控制许可维护；CLI 绝不直写账本。 | 包内及集成测试检查重评、暂停问题、失效答复与受众。T028 的原 Issue、身份及规则是 MVP 门槛；完整评审与面板仍归 V1。 |

Windows 限本机命名管道、Linux 私有目录套接字都须核对双方及显式绑定的人工主体。无法排除自动进程就不开放。先在获准的可丢弃环境按 T026 验证实际撤权顺序，再放行相应写入；T025、T027 的同会话与跨机证据不能由控制器回放替代。

### 既有实验

**ADR 005 单项验证**：在 `spikes/task_control_recovery/test_control.py` 复用已有的直接入口替身与临时账本，检查恢复回执迟到和停止回执丢失。`spikes/task_control_recovery/test_local_pipe.ps1` 单独验证 Windows 的“仅当前用户”管道能否排除同账号自动进程；只传合成标记，不接入控制器。两项分别验证业务事实和传输边界，不创建生产 CLI 或 F07 面板。

```text
specs/003-task-control-recovery/
├── spec.md                       # 6 条故事、5 项澄清及 41 个场景
├── checklists/requirements.md    # 规格质量检查
├── plan.md                       # 技术计划、交付边界与追踪关系
├── tasks.md                      # T001–T024 离线；T025–T028 真实联验；T029–T030 接口选型；T031 起为生产任务
├── research.md                   # 上游能力与设计试验
├── data-model.md                 # 状态、授权、调用与恢复约束
├── contracts/
│   ├── task-control.md           # 控制意图、回报与恢复接口
│   └── control-cases.json        # 合成事件序列与期望结果
└── quickstart.md                 # 离线演练、证据与真实门槛
```

**隔离实验**：[spikes/task_control_recovery/](../../spikes/task_control_recovery/)。`control.py` 处理事件、权限、暂停和调度；`policy.py` 将原授权依据复核、同对话排队与策略切版独立出来；`journal.py` 保留检查点、问题及待发动作；`runner.py` 用受控替身记录工具调用和退出证据；`workspace.py` 比较固定样例及验证依据。`demo.py` 串起两张工单，`test_control.py`、`test_recovery.py`、`test_workspace.py` 分别验证控制、恢复与人工接管。分开执行端与控制端，以便模拟“对方已经收到，但本地没有回执”。

## 实现边界与后续验证

- 临时 SQLite 用单条 JSON 快照和 `BEGIN IMMEDIATE` 串行提交控制决定。调用与发信先保存意图，交付前再读一次当前授权、代次与状态。用故障注入使接收端已经收到、本地回执却未提交，重开连接后按原标识核对。不把单写者顺序试验当作分布式事务。
- 固定 `auth.cfg` 和 `policy.cfg` 表达同一字段、独立日志和跨文件依赖。只在临时目录操作，按完整字节版本核验，不推论可合并任意代码。测试中的角色、意图、付费许可及退出证据均为合成事实，不会从账号、真实模型或系统进程读取。
- 生产实现后按 [T025–T028](tasks.md#phase-10真实联验另行授权不能以模拟勾选) 分别取得授权与环境后联验。具体缺口见[验证指南](quickstart.md)。
