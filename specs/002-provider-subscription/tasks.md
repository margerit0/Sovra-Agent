# Tasks: F02 选择并核对订阅与供应商

[规格](spec.md) · [计划](plan.md) · [操作契约](contracts/provider-routing.md) · [验证指南](quickstart.md)。`[US1]` 对应全局 US-002，`[US2]` 对应 US-016，均为 P0。路径相对仓库根目录。离线实验使用合成证据，不导入登录态；带“联验”的任务须另外获准，不可用离线结果勾选。

## Phase 1：准备

- [X] T001 核对 `specs/002-provider-subscription/contracts/budget-cases.json` 和 `spikes/provider_subscription/` 的隔离边界、标准库运行条件与临时文件策略（FR-003）。

## Phase 2：共同基础

- [X] T002 按契约在 `spikes/provider_subscription/routing.py` 定义不可变配置、设备观测、路径组合与暂停诊断，默认不接触外部系统（FR-002、FR-003）。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Profile.profile_id`、`Profile.revision`、`Profile.client`、`Profile.manager`、`Profile.forwarded`、`Profile.routes`。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Observation.runner_id`、`Observation.profile_id`、`Observation.client_version`、`Observation.auth_class`、`Observation.possible_routes`、`Observation.constrained`、`Observation.evidence_ref`、`Observation.observed_at`。

## Phase 3：User Story 1 — US-002 选择和核对来源（P0）

目标：只检查不调用，运行后能按角色区分实际去向。独立检查：`test_routing.py` 的选择用例与 `test_ledger.py` 的证据用例，验证四组合、三层并行选择、重投和待核实状态。

- [X] T003 [P] [US1] 在 `spikes/provider_subscription/test_routing.py` 写设备隔离、默认客户端、四组合、两种管理来源、池内轮换、显式指定失败和零发送用例（FR-001–003，SC-001、SC-002）。
- [X] T004 [P] [US1] 在 `spikes/provider_subscription/test_ledger.py` 写请求去重、按角色查账、延迟、缺失、矛盾和重复证据的失败用例（FR-007，SC-005）。
- [X] T005 [US1] 在 `spikes/provider_subscription/routing.py` 实现只读检查、首次选择、每次出口范围校验和独立模拟计数出口（FR-001–004，SC-002）。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Binding.work_id`、`Binding.role`、`Binding.revision`、`Binding.profile_id`、`Binding.routes`、`Binding.layer`、`Binding.runner_id`、`Binding.state`。
- [X] T006 [US1] 在 `spikes/provider_subscription/ledger.py` 持久化绑定、业务键去重、发送意图和按原请求追加的核对记录；冻结矛盾路径（FR-004、FR-006、FR-007，SC-005）。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Dispatch.request_id`、`Dispatch.work_id`、`Dispatch.role`、`Dispatch.operation_id`、`Dispatch.attempt`、`Dispatch.binding_revision`、`Dispatch.runner_id`、`Dispatch.policy_versions`、`Dispatch.fingerprint`、`Dispatch.state`、`Dispatch.result_ref`、`Dispatch.time`。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`UsageEvidence.source`、`UsageEvidence.evidence_id`、`UsageEvidence.request_id`、`UsageEvidence.actual_route`、`UsageEvidence.amount`、`UsageEvidence.state`、`UsageEvidence.time`、`UsageEvidence.ref`。
- [X] T007 [US1] 在 `spikes/provider_subscription/test_routing.py` 联合验证普通、指定、后续任务的实际出口和全局不变，核对同名异设备及转发订阅不冒充原生（EX-08，SC-002）。

## Phase 4：User Story 2 — US-016 切换、撤权和预算保护（P0）

目标：不能隔离时暂停，不因切换、重试或重启而越权发出请求。独立检查：向模拟出口注入切换、撤销、断线和费用变化，核对每个目标的接收数、旧调用与剩余预留。

- [X] T008 [P] [US2] 在 `spikes/provider_subscription/test_routing.py` 先写外部改选、手动切换、在途工具跟踪、受限引用召回、冲突及停止场景（FR-003、FR-004、FR-006，SC-003、SC-004）。
- [X] T009 [P] [US2] 在 `spikes/provider_subscription/test_ledger.py` 先写预算契约、跨范围拒绝、排队撤权、并发竞争、进程中止、迟到结算和周期变更用例（FR-005–007，SC-003–005）。
- [X] T010 [US2] 在 `spikes/provider_subscription/routing.py` 实现按目标和当前权限过滤的结构化交接、按需召回及旧工具跟踪，不复制历史（FR-004，EX-09）。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Handoff.work_id`、`Handoff.revisions`、`Handoff.progress`、`Handoff.tools`、`Handoff.scope`、`Handoff.refs`。
- [X] T011 [US2] 在 `spikes/provider_subscription/ledger.py` 实现长期费用许可、收窄和撤销，区分接单前事件、已接单及停止；最终出口复核角色、项目和执行权（FR-004–006，EX-10）。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`PaidGrant.grant_id`、`PaidGrant.profile_id`、`PaidGrant.routes`、`PaidGrant.scope`、`PaidGrant.state`、`PaidGrant.revision`、`PaidGrant.actor`、`PaidGrant.effective_at`。
- [X] T012 [US2] 在 `spikes/provider_subscription/ledger.py` 实现三种预算状态与规则历史、同配置跨任务原子预留、核实后的单次结算及外部硬限额模拟。实验只覆盖 UTC 日窗口和单币种，不支持的规则拒绝启用（FR-005、FR-007，EX-10）。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`BudgetPolicy.profile_id`、`BudgetPolicy.revision`、`BudgetPolicy.mode`、`BudgetPolicy.limit`、`BudgetPolicy.currency`、`BudgetPolicy.precision`、`BudgetPolicy.period`、`BudgetPolicy.timezone`、`BudgetPolicy.effective_at`、`BudgetPolicy.actor`。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Window.profile_id`、`Window.start_utc`、`Window.end_utc`。 依据 [data-model.md](data-model.md#任务引用的字段索引)：`Charge.request_id`、`Charge.window`、`Charge.upper`、`Charge.hold`、`Charge.estimate`、`Charge.actual`、`Charge.evidence_ref`。
- [X] T013 [US2] 在 `spikes/provider_subscription/ledger.py` 串起手动切换与最终发送复核，验证停单、重投、未发释放、未知保留和旧尝试只补账（FR-004–007，SC-003–005）。
- [X] T014 [US2] 按 `specs/002-provider-subscription/quickstart.md` 运行两条故事的离线测试，包括 25 轮并发、重开连接及进程中止后核对，检查模拟出口计数（SC-003、SC-004）。

## Phase 5：离线交付

- [X] T015 在 `spikes/provider_subscription/demo.py` 串起两张工单、切换、授权及并发预算结果，只显示合成的维护者视图（FR-003–007）。
- [X] T016 运行 `tools/check_sdd.py`、两项实验和回归测试，更新 `README.md`、`specs/002-provider-subscription/plan.md` 和 `specs/002-provider-subscription/quickstart.md` 的入口、证据及未覆盖项（SC-001–005）。

## Phase 6：真实联验（另行授权，发布前必需）

- [ ] T017 [US1] 联验：按 `specs/002-provider-subscription/quickstart.md` 与 F01/F04 分别实测本机和自有云四种原生组合，记录两角色的脱敏订阅凭据（SC-001，AC-01、AC-02）。
- [ ] T018 [US1] 联验：在 `specs/002-provider-subscription/quickstart.md` 记录 CC Switch、Magpie 各自对照、预检零调用、并行隔离与请求级用量差异（SC-002、SC-005，EX-08）。
- [ ] T019 [US2] 联验：与 F03/F04 实测换机、取消、停止、迟到、实际出口约束和交接，在 `specs/002-provider-subscription/quickstart.md` 记录结果（SC-003–005，AC-06、EX-09）。
- [ ] T020 [US2] 联验：获准且可控时核对真实费用上界、账户和撤销顺序，在 `specs/002-provider-subscription/quickstart.md` 记录证据。不可靠的路径应暂停，禁止为测试耗尽额度（SC-003、SC-005，EX-10）。

## ADR 004 · 客户端接口选型（独立于真实联验）

- [X] T021 [US1] 在 `spikes/client_protocol/` 用反例检查协议字段、输入输出参数及子进程环境。核对原版客户端的接口声明，不发任务、不请求账户信息（FR-001、FR-003；不替代 SC-001）。
- [X] T022 [US2] 在 `research.md`、`contracts/provider-routing.md`、`quickstart.md` 区分接口存在、可用身份、出口受控与实际扣费，列明无法隔离、改令及撤权时的阻断条件（FR-004–007；与 F03、F04 联验）。

## 依赖、并行与交付顺序

T001 → T002 → US1 → US2 → T015 → T016。US1 的 T003 与 T004、US2 的 T008 与 T009 可分别并行；同一文件的实现串行。先交付 US1 的只读核对与模拟调用，再启用 US2 的费用模拟；两者都完成才构成最小离线旅程。T017–T020 分开记证据，未通过不解除 MVP 门槛。真实写入另依赖 F03 撤权验证。

## Go 生产任务

T001–T022 保留原状。生产 [US1] 为 US-002，[US2] 为 US-016。先在不启动客户端时完成配置核对；任何真实身份查询、模型轮次和付费分别授权。

全部为 P0，路径相对仓库根。`隔离` 只用临时数据、无账号替身和受控端点；`授权` 必须逐项获准，先核使用条件，再按允许范围验证，证据记入[验证指南](quickstart.md)。依赖只列直接前置，同功能省略前缀；`[P]` 表示前置齐备后可与不同文件的任务并行。按[隔离开发批次](../../docs/mvp-delivery.md#隔离开发批次)安排窗口。每项先实测反例，再实现并做双端定向回归。批内专项通过后可推进后继，批末按[分层验证](../../docs/mvp-delivery.md#分层验证)统一回归，逐项核实后勾选。全局故事和本功能 FR、SC 见行尾，场景只覆盖本功能部分。

### 生产 1 · 不发任务的配置检查

先准备无账户样例与诊断视图；复用 F01 模块，不创建独立服务。

- [X] T023 [P] 在 `internal/provider/inspect.go` 建只读设备观测和脱敏视图；验：`internal/provider/inspect_test.go` 以原生、CC Switch、Magpie、转发未知及同名异设备样例，确认不执行钩子、不刷新身份、不发送任务、不写全局、不返回凭据。〔US-002；FR-002、FR-003；SC-002；EX-08；依赖：F01:T016；隔离〕
  - 按 [data-model.md](data-model.md)：`Profile.profile_id`、`Profile.revision`、`Profile.client`、`Profile.manager`、`Profile.forwarded`、`Profile.routes`、`Observation.runner_id`、`Observation.profile_id`、`Observation.client_version`、`Observation.auth_class`、`Observation.possible_routes`、`Observation.constrained`、`Observation.evidence_ref`、`Observation.observed_at`。

### 生产 2 · 从事件到工单保持原选择

角色与工作键贯穿接单和执行；绑定不等于发送许可。

- [X] T024 在 `internal/provider/select.go`、`internal/store/binding.go` 按任务、角色、外部、原生顺序绑定并沿用原工作键；验：`internal/provider/select_test.go` 核 Router 默认优先 Codex、显式不可用不降级、转单重启不重新继承、池扩容不得扩大许可。〔US-002、US-016；FR-001、FR-004；SC-002、SC-003；EX-08、EX-09；依赖：T023、F01:T020；隔离〕
  - 按 [data-model.md](data-model.md)：`Binding.work_id`、`Binding.role`、`Binding.revision`、`Binding.profile_id`、`Binding.routes`、`Binding.layer`、`Binding.runner_id`、`Binding.state`。

### 生产 3 · US1 / US-002 知道两角色实际发给谁

独验：原生四组合和两款管理工具分别对照；并行甲乙与后续任务不串配置，预检模型请求为零，不能凭客户端名核实订阅。

- [X] T025 [P] [US1] 在 `internal/provider/managed.go`、`internal/runner/observe.go` 分离本机获准的管理配置引用与有效上游、账户和计费组合；验：`tests/integration/selection_test.go` 分两设备、四搭配、外部 A/角色 B/任务 C 并行核对，未知不猜、不读私库或改全局。〔US-002；FR-001、FR-002、FR-003；SC-001、SC-002；AC-01、AC-02、EX-08；依赖：T024；隔离〕
  - 2026-12-13：[获准临时元数据文件及真实账本的双端验证](quickstart.md#go-获准设备配置观测)通过；解析不授信、读取失败保留原选择、恢复库仍拒写。Windows 文件符号链接子例缺创建权限，明确跳过；WSL 同例实际通过。不核销真实身份、管理工具或模型出口验收。

- [X] T026 [P] [US1] 在 `internal/store/usage.go`、`internal/provider/reconcile.go` 按原请求追加脱敏用量与差异，分别表示业务完成、来源核实和金额结算；验：`internal/provider/reconcile_test.go` 覆盖延迟、缺失、矛盾、重复及池级证据，不重发、不误报，矛盾冻结路径。〔US-002、US-016；FR-007；SC-001、SC-005；AC-01、AC-02、EX-08、EX-09；依赖：T024；隔离〕
  - 2026-12-13：[原请求与真实账本的双端隔离验证](quickstart.md#go-原请求用量核对)通过；迁移 010，证据持久去重、变体与冻结原子追加，停止与恢复库边界保持。发送和费用事实仅在测试显式合成；没有客户端、预算或实际发送入口，不核销真实验收。
  - 按 [data-model.md](data-model.md)：`UsageEvidence.source`、`UsageEvidence.evidence_id`、`UsageEvidence.request_id`、`UsageEvidence.actual_route`、`UsageEvidence.amount`、`UsageEvidence.state`、`UsageEvidence.time`、`UsageEvidence.ref`。

- [X] T027 [P] [US1] 在 `internal/provider/codex.go` 接入原版 app-server 初始化、显式线程恢复、轮次与审批事件；验：`internal/provider/codex_test.go` 用合成双向流核当前轮次改令、结束交错、送达不明与不兼容版本，拒绝错线程和实验能力依赖，不整轮重跑。〔US-002；FR-001、FR-003；SC-001；AC-01、AC-02；依赖：T025、T026；隔离〕
  - 2026-12-13：[Codex 双向协议与真实账本的双端隔离验证](quickstart.md#go-codex-app-server-协议)通过；先写反例，复用 T026 原请求并追加迁移 011 的协议检查点。输入未知不重发，恢复缺当前轮次证据继续核对，审批不自动批准，停止、原冻结及恢复库仍阻断。支持已核对的 0.177.1 默认文本协议，不代表设备当前安装兼容或真实模型验收；本轮仅勾选 T027。

- [X] T028 [P] [US1] 在 `internal/provider/claude.go` 接入原版双向 stream-json、指定会话恢复和权限事件；验：`internal/provider/claude_test.go` 合成回显、断流、错会话、认证冲突和累计用量，回显不推进已读，不按最近会话猜测、不自动换 SDK。〔US-002；FR-001、FR-003；SC-001；AC-01、AC-02；依赖：T025、T026；隔离〕
  - 复用 T026 已登记的原 UsageRequest，持久保存未知输入及原内容指纹；这项实际依赖不引入准备、费用许可或最终发送。
  - 2026-12-13：[Claude 双向协议与真实账本的双端隔离验证](quickstart.md#go-claude-双向-stream-json-协议)通过；先反例后实现，迁移 012 保存独立检查点及追加历史。unknown 不重发，恢复缺当前会话证据阻断新输入，权限仅明确 deny；结果、回显、工具与累计用量独立记录，不分摊或结算。停止、原冻结、CAS、原子回滚及恢复库边界保持。支持已核对的 2.1.337 文本协议，不代表实际客户端版本兼容或真实模型验收；本轮仅勾选 T028。

- [X] T029 [US1] 在 `internal/runner/session.go`、`internal/runner/bridge.go` 每角色独立进程与会话目录，首选受限 MCP stdio 桥转交受信绑定的操作意图；验：`tests/integration/bridge_test.go` 用无账号测试进程覆盖中文空格路径、双向背压、断桥、篡改目标、Router 写入、内建工具/钩子/插件绕行，未批准操作零次。〔US-002、US-016；FR-001、FR-003、FR-004；SC-001、SC-003；AC-01、AC-02、EX-09；依赖：T027、T028、F01:T021；隔离〕
  - 2026-12-14：[独立角色进程与受限 MCP stdio 桥的双端隔离验证](quickstart.md#go-独立角色进程与受限-mcp-stdio-桥)通过；先反例后实现，复用已完成 F01:T021/T022 的原调用与工作区，登记和显式执行分开。多工作、两角色、独占、畸形/异义、真实管道背压、断桥/退出、篡改及绕行、停止/冻结、恢复库和原输入 unknown 均实测，未批准动作零次。没有新增迁移、依赖或第二份账本；原版启动器默认禁用，真实客户端、订阅和费用未验收。本轮仅勾选 T029。

### 生产 4 · US2 / US-016 切换不丢工作，撤销后不再付费

独验：原绑定 A 在手动改选前不向 B 发送，交接不重启测试；三种预算状态下未授权出口接收零次，严格预算并发和重启不超放。

- [X] T030 [P] [US2] 在 `internal/provider/grant.go`、`internal/store/grant.go` 维护显式许可、收窄、撤销及预算修订；验：`internal/provider/grant_test.go` 默认付费关闭，合法两单复用同一许可，跨角色/项目/账户及拼接权限拒绝，提醒须主动选择。〔US-016；FR-004、FR-005；SC-003；EX-10；依赖：T024；隔离〕
  - 按 [data-model.md](data-model.md)：`PaidGrant.grant_id`、`PaidGrant.profile_id`、`PaidGrant.routes`、`PaidGrant.scope`、`PaidGrant.state`、`PaidGrant.revision`、`PaidGrant.actor`、`PaidGrant.effective_at`、`BudgetPolicy.profile_id`、`BudgetPolicy.revision`、`BudgetPolicy.mode`、`BudgetPolicy.limit`、`BudgetPolicy.currency`、`BudgetPolicy.precision`、`BudgetPolicy.period`、`BudgetPolicy.timezone`、`BudgetPolicy.effective_at`、`BudgetPolicy.actor`。
  - 2026-12-14：[显式费用许可与预算规则的双端隔离验证](quickstart.md#go-显式费用许可与预算规则修订)通过；先反例后实现，迁移 013 在原 Store 原子保存当前修订、脱敏历史和共同操作去重。两单复用、完整 tuple/范围、禁止拼接、收窄/撤销重投及重启、错主体、CAS、原子回滚、默认严格/主动仅提醒、原工作/用量与恢复库均核验，未批准接收零次。Windows/WSL 的专项、vet、全量、race 和各 124 项 Python 回归通过；原桥夹具信号改为原子发布后接入 race 各连续 20 次通过。真实费用、管理身份与 T031–T034 的预算/发送未验收，本轮仅勾选 T030。

- [X] T031 [US2] 在 `internal/provider/budget.go` 处理未设置、默认严格与仅提醒，核对整次上界或同范围硬限额；验：`tests/contract/budget_test.go` 读取 `specs/002-provider-subscription/contracts/budget-cases.json` 全 16 例，追加未知、已达阈值、备用未覆盖与重复提醒反例。〔US-016；FR-005；SC-003；EX-10；依赖：T030；隔离〕
  - 2026-12-14：[预算判定与硬限额双端隔离验证](quickstart.md#go-预算判定与硬限额)通过。直接读取原 16 例，追加未知、整数边界、漏备用、错范围限额、规则切换、并发重投提醒及零越权接收反例。Windows 和 WSL 均通过专项、vet、全量普通、race 及各 124 项 Python 回归。仅计算建议预留值，未落账或发送，真实费用和完整 EX-10 仍待验收。本轮仅勾选 T031。

- [X] T032 [US2] 在 `internal/store/charge.go` 按配置及周期原子预留，迟到结算回原窗口；验：`internal/store/charge_test.go` 余额 300 双抢 200 只过一笔，跨时区/币种/精度/周期、模式切换和重启不重复释放，实付超界保留并冻结。〔US-016；FR-005、FR-007；SC-003、SC-005；EX-10、EX-09；依赖：T026、T031；隔离〕
  - 按 [data-model.md](data-model.md)：`Window.profile_id`、`Window.start_utc`、`Window.end_utc`、`Charge.request_id`、`Charge.window`、`Charge.upper`、`Charge.hold`、`Charge.estimate`、`Charge.actual`、`Charge.evidence_ref`。
  - 2026-12-14：[原子预留与跨期结算双端隔离验证](quickstart.md#go-原子预留与跨期结算)通过。迁移 014 复用原 Store 和用量去重。余额 300 双抢 200 只过一笔。换期、规则切换、进程退出和重投不重复占用或释放，迟到实付回原窗口，超界保留全额并冻结。Windows 与 WSL 通过专项、回归、vet、全量普通及 race、各 124 项 Python 和 SDD。仅勾选 T032，未实施准备与发送，真实费用未验收。

- [X] T033 [US2] 在 `internal/engine/prepare.go`、`internal/store/dispatch.go` 区分接单前 Policy 与接单后 Mandate，查重、核路径和预留同事务，不在事务内调用模型；验：`internal/engine/prepare_test.go` 原键异文隔离，失联时保留原事件或工单，订阅失效不启用 API，准备阶段发送零次。〔US-016；FR-004、FR-005、FR-006；SC-003、SC-004；EX-09、EX-10、AC-06；依赖：T032；隔离〕
  - 按 [data-model.md](data-model.md)：`Dispatch.request_id`、`Dispatch.work_id`、`Dispatch.role`、`Dispatch.operation_id`、`Dispatch.attempt`、`Dispatch.binding_revision`、`Dispatch.runner_id`、`Dispatch.policy_versions`、`Dispatch.fingerprint`、`Dispatch.state`、`Dispatch.result_ref`、`Dispatch.time`。
  - 2026-12-14：[模型请求准备双端隔离验证](quickstart.md#go-模型请求准备)通过。迁移 015 按原请求保存准备或暂停结论。接单前核对当前 Policy 与 Eval，接单后核对 Mandate 和角色对应的执行权。查重、核路径和预留同事务，准备发送零次。双端专项、回归、vet、全量普通及 race、各 124 项 Python 和 SDD 通过。WSL 首轮费用许可用例失败，单独复测及全套重跑通过，原因待确认。仅勾选 T033，未实施最终出口，真实验收未开始。

- [X] T034 [US2] 在 `internal/runner/model_exit.go`、`internal/engine/send.go` 持久化发送意图并在每次真实交接处复核内容、授权、代次、路由集合及额度；验：`tests/integration/model_exit_test.go` 对内部重试、备用、额外额度、停止和撤销插入屏障，不能排序或无法约束则禁用；崩溃未知不释放，可证未发才重新准备。〔US-016；FR-004、FR-005、FR-007；SC-003、SC-005；EX-09、EX-10；依赖：T029、T033；隔离〕
  - 2026-12-14：[模型出口双端隔离验证](quickstart.md#go-模型出口)通过。迁移 016 保存发送意图和回执，交接复核执行权、内容、候选及费用，独立证据或结果不明时禁止重发。进程退出、回执丢失、撤权和未发后重新准备均实测。两端专项、回归、vet、全量普通及 race、各 124 项 Python 和 SDD 通过。仅勾选 T034，真实出口未开放。

- [X] T035 [US2] 在 `internal/engine/switch.go` 冻结原出口，核在途后按修订切指定角色；验：`tests/integration/switch_test.go` 甲留 A、乙继承 B，合法池内轮换，无法隔离或切换失败则暂停，未改选角色、全局配置和旧用量不变。〔US-016；FR-003、FR-004、FR-006；SC-003、SC-004；EX-09；依赖：T034；隔离〕
  - 2026-12-14：[指定角色改选的双端隔离验证](quickstart.md#go-指定角色改选)通过。先反例后实现，迁移 017 按修订保留原绑定与旧外键；先冻结、核在途及当前权限，再只追加指定角色。未知不重发、不释放，失败或中断持久暂停，旧会话失效，迟到费用归旧修订。两端专项、304 项回归、vet、全量普通及 race 各 344 项、并发重复、各 124 项 Python 和 SDD 通过。Windows 全量 race 首次包总超时，保持源码与断言以 600 秒重跑通过，失败证据保留。仅勾选 T035，T036 未实施，真实客户端、管理身份、订阅、费用及跨机未验收。

- [X] T036 [US2] 在 `internal/engine/handoff.go` 生成目标限定的结构化交接，按引用重新核权；验：`internal/engine/handoff_test.go` 对照目标、指令、进展、待办和原测试 ID，不附整段历史，撤权后原文与派生摘要均不可读，缺证只阻断依赖步骤。〔US-016；FR-004、FR-006；SC-004；EX-09；依赖：T035；隔离〕
  - 按 [data-model.md](data-model.md)：`Handoff.work_id`、`Handoff.revisions`、`Handoff.progress`、`Handoff.tools`、`Handoff.scope`、`Handoff.refs`。
  - 2026-12-14 [交接验证](quickstart.md#go-目标限定结构化交接)与[许可时刻回归](quickstart.md#t036-费用许可时刻回归)通过。双端交接 23 项、跨包 332 项、普通及 race 各 372 项顶层通过。历史桥两处失败未复现，保留诊断，未断言历史根因。真实客户端、订阅、费用、跨机及完整 US-016 未验收。

见 [B07 原配置恢复](quickstart.md#b07-原配置恢复)。

- [X] T037 [US2] 在 `internal/engine/provider_recovery.go` 按原操作、输入游标和绑定复核后接续；验：`tests/integration/provider_recovery_test.go` 无可用 Router 三投恢复仅一单，Worker 不可用只答已知事实，停止不复活、旧调用只补账。〔US-016；FR-004、FR-006；SC-004；AC-06、EX-09；依赖：T036、F03:T043；隔离〕

### 生产 5 · 维护者检查与两角色联装

只注册维护动作，不另建 CLI、凭据存储或管理通道。见 [B03 供应商管理](quickstart.md#b03-供应商管理)。

- [X] T038 在 `internal/control/provider.go` 提供只读核对、配置指定/切换、费用许可及预算管理；验：`internal/control/provider_test.go` 错主体、旧修订、同键异义、仅有工单权限都不能变更或读取敏感明细。〔US-002、US-016；FR-001、FR-002、FR-003、FR-004、FR-005、FR-007；SC-002、SC-003、SC-005；EX-08、EX-09、EX-10；依赖：T036、F03:T038；隔离〕

见 [B07 双角色接续](quickstart.md#b07-双角色接续)。

- [X] T039 在 `internal/runner/roles.go` 将两款适配器接入评估、派工、输入、恢复和用量核对；验：`tests/integration/roles_test.go` 以隔离进程播放双向事件，确认接收与处理分离、非预期接收方零次、单次工具不受换会话影响，未核实出口一律禁用。〔US-002、US-016；FR-001、FR-003、FR-004、FR-005、FR-006、FR-007；SC-001、SC-003、SC-004、SC-005；AC-01、AC-02、AC-06、EX-09、EX-10；依赖：T037、T038、F03:T035；隔离〕

- [ ] T040 在 `specs/002-provider-subscription/quickstart.md` 逐机记录原版客户端版本及使用条件、隔离标记、真实只读身份和出口可控性；验：先无账号再经许可检查，模型零调用、配置无改写，无法核实则阻断对应设备/角色。只放行已核准的设备和角色，本地验证不等云端；此项不核销 T017。Windows 的声明结果见 [Codex 无账号记录](quickstart.md#f02t040-windows-codex-无账号声明与准入缺口)及[默认响应与通知补证](quickstart.md#f02t040-codex-默认响应与通知声明补证)；当前精确版本的隔离兼容见 T041，原版运行与实测准入仍缺证，设备和角色未放行。〔US-002、US-016；FR-001、FR-002、FR-003、FR-004、FR-005；SC-001、SC-002、SC-003；AC-01、AC-02、EX-08、EX-09；依赖：T039、T045、T046、F03:T026；授权〕

  - 2026-12-20：按 [Windows 与 WSL2 后续真实准入计划](quickstart.md#windows-与-wsl2-后续真实准入计划)逐机逐角色准备，Linux 侧可在 WSL2 实测；每个对象仍需原版文件、使用条件、身份、隔离及出口证据，独立云部署另核。本次只确认方案，T040 仍未勾选。

### 后续兼容 · 当前精确 Codex 版本

- [X] T041 [US1] 在 `internal/provider/codex.go`、`internal/store/session.go` 以同一不可变精确版本校验支持 `0.179.0-alpha.5.1`，保留 `0.177.1`，其他版本继续拒绝。依据已补录的默认声明，在新版本线程启动/恢复请求中明确 `approvalsReviewer=user`，响应必须核原 untrusted 策略、人工审查、只读沙箱及禁用网络；缺失、异义、大小写别名或扩大设置阻断新输入。验：`internal/provider/codex_desktop_test.go`、最小默认声明夹具及 `tests/integration/codex_desktop_roles_test.go` 先在旧实现实测有效新版本的构造与角色启动反例，再核初始化、原线程/轮次、输入/改令/取消、历史 clientId、token 和否定审批；两角色以独立无账号进程核实际接收、重复与停止，未知版本在构造和角色入口均零发送/零启动。仅为当前新版本补充 `tests/integration/bridge_test.go` 的合成响应，生产启动器仍禁用。完成 Windows/WSL 定向、三轮 Codex/角色/桥 race 专项及同一最终源码的普通/race 全量、模块、格式、vet、SDD、工具和文档检查；本轮共同回归的 `tests/integration/model_exit_test.go` 回执丢失用例使用稳定合成时间，保留原断言与首错，另核许可生效前拒绝并重跑受影响用例及全量；同步规格、计划、支持契约与验证记录，继承维护者身份独立本地提交。只用合成数据、无账号测试进程和临时仓库，不调用真实客户端/模型、账号、付费 API 或真实渠道；T040 保持未勾选。〔US-002、US-016；FR-001、FR-003、FR-004、FR-005；SC-001、SC-002、SC-003；AC-01、AC-02、EX-08、EX-09；依赖：T027、T039；隔离〕

  - 2026-12-20：[当前精确 Codex 版本的隔离兼容](quickstart.md#f02t041-当前精确-codex-版本的隔离兼容)完成。两端旧反例、最终版定向、回执丢失 20 次 race、普通/race 全量、格式、vet 和文档检查通过；三轮协议/角色/桥及模块证据按逐文件边界复用。保留首次全量错误和取时归因限制，仅勾选 T041，T040 与设备/角色真实准入未放行。

### 生产 6 · 原版客户端启动与约束

T044 的检查零模型、原运行绑定、独立最终接收与撤权/未知顺序见 [身份与业务出口记录](quickstart.md#f02t044-身份检查和业务出口分离)。三项已通过 [B17 最终共同验证](quickstart.md#b17-最终共同验证--2026-12-22)，按完整编号逐项独立本地提交核销；真实准入仍未通过。

T043 的桥归属反例、两种协议合法一次及最后账本入口复核见 [角色与桥记录](quickstart.md#f02t043-角色与工具桥绑定)，双端专项与 B17 共同回归通过，随 F02:T043 独立本地提交核销；真实准入仍未通过。

T042 的旧入口反例、受信构造器、正常握手及原退出清理见 [受信启动记录](quickstart.md#f02t042-受信启动与早退诊断)。已通过双端专项与 B17 同一最终代码的共同回归，随 F02:T042 独立本地提交核销。

按[隔离验证](quickstart.md#生产启动器隔离验证)先验反例，再实现。每项交付生产路径和测试，使用显式注入的无账号测试进程验证。真实启动、身份查询与发送仍各按原授权边界处理。

- [X] T042 [US1] 在 `internal/runner/launcher.go`、`internal/runner/session.go` 实现受信启动与首个输入前核验。固定角色、设备、版本、镜像、配置和隔离修订，分别记录早退、等待与清理，缺实现保持禁用。验：`internal/runner/launcher_test.go` 先复现早退漏因和镜像替换，核正常启动、错对象零输入、部分创建回收、未知退出保留独占及诊断脱敏。〔US-002、US-016；FR-001、FR-003、FR-004；SC-001、SC-003；AC-01、AC-02、EX-09；依赖：T029、T041；隔离〕

- [X] T043 [US1] 在 `internal/runner/bridge.go`、`internal/runner/roles.go` 将核准的桥实例绑定到原角色进程及两套独立管道，Router 无工具，Worker 只可请求原工作区操作。验：`tests/integration/launcher_bridge_test.go` 核两种协议各一次合法桥接，替换桥、跨角色串线、内建工具绕行、断桥及撤权先到时新增接收为零，停止后分别核原进程与桥退出。〔US-002、US-016；FR-001、FR-003、FR-004；SC-001、SC-003；AC-01、AC-02、EX-09；依赖：T042；隔离〕

- [X] T044 [US2] 在 `internal/runner/model_exit.go`、`internal/engine/send.go` 区分无账号检查、只读身份和业务交付，按同一运行的受信证据复核配置、服务方、计费与最终接收路径。验：`tests/integration/launcher_egress_test.go` 核只读零模型调用、获准合成接收一次、身份冲突与撤销先到零接收，内部重试、备用路径或代理不可控即停，回执未知保留占用且不重放。〔US-016、US-002；FR-002、FR-003、FR-004、FR-005、FR-007；SC-002、SC-003、SC-005；AC-06、EX-08、EX-09、EX-10；依赖：T042、T034、F03:T049；隔离〕

- [X] T045 [US1] 在 `internal/runner/launcher_linux.go` 实现 Linux 受限启动，通过 `internal/local/` 分开装配验收检查和生产角色，核原镜像、线程、文件视图、端点和进程归属。验：`tests/integration/launcher_linux_test.go` 在 WSL2 走两客户端的合成角色旅程，允许必要启动与桥接，拒绝宿主挂载、互操作、跨角色读取、任意派生和代理旁路，独立核实收、早退和回收。〔US-002、US-016；FR-001、FR-003、FR-004、FR-005；SC-001、SC-003；AC-01、AC-02、EX-09；依赖：T043、T044、F01:T029；隔离〕

- [X] T046 [US1] 在 `internal/runner/launcher_windows.go` 实现 Windows 受限启动，通过 `internal/local/` 分开装配验收检查和生产角色，核原身份、镜像、进程组、句柄与共享资源限制。验：`tests/integration/launcher_windows_test.go` 在 Windows 走两客户端的合成角色旅程，允许必要启动与桥接，拒绝错身份、句柄泄漏、共享读取、服务代办、任意派生和网络旁路，独立核实收、原退出和清理。〔US-002、US-016；FR-001、FR-003、FR-004、FR-005；SC-001、SC-003；AC-01、AC-02、EX-09；依赖：T043、T044、F01:T029；隔离〕

  - 2026-12-24：[Windows 受限启动器原批末](quickstart.md#b19-最终验证--2026-12-24)及[提交前最终验证](quickstart.md#b19-提交前补验--2026-12-24)通过，Windows 原生专项无跳过。共同回归的迁移/跨期预留和未知协议/工具夹具采用独立合成时序，原断言及生产时间检查保持，双端未来许可拒绝对照、普通/race 定向和修正后的同版双端 L3 通过；模块及未受影响专项沿用原证据，格式、vet 与 L0 齐备，随 F02:T046 独立提交核销。默认 WSL 历史缺陷及 B18 放行阻断保留，真实客户端、身份和出口仍归 T040，未放行。

### 原联验的依赖与取证（不另建任务）

按 `specs/002-provider-subscription/quickstart.md` 留脱敏证据；先按 T040 逐机放行，T017 为联合验收汇总，不能倒作本地开发或 F03 改令的前置。

- **T017** 同一批运行按本机、云端各四组核对共 16 份角色记录，缺一保持未通过。〔US-002；FR-001、FR-002、FR-003、FR-007；SC-001；AC-01、AC-02；依赖：F01:T013、F04:T022；授权〕

- **T018** 两工具分别对照实际出口和全局不变，转发订阅单列，证据冲突冻结。〔US-002；FR-001、FR-002、FR-003、FR-007；SC-002、SC-005；EX-08；依赖：T040；授权〕

- **T019** 复用双机断线记录，核外部 A/B、改选与调用总数，认证恢复后只形成一个有效决定。〔US-016；FR-004、FR-005、FR-006、FR-007；SC-003、SC-004、SC-005；AC-06、EX-09；依赖：F03:T025、F04:T023；授权〕

- **T020** 另批费用和上限后核对实际账单与撤销顺序；不足则保留未通过，不故意耗尽额度。〔US-016；FR-005、FR-007；SC-003、SC-005；EX-10；依赖：T040；授权〕

### 执行顺序与并行

T023 → T024 → US1 的设备与会话路径、US2 的费用许可路径 → T034 最终出口 → T035–T039 集成。T025 与 T026、T027 与 T028 可分别并行；T030–T031 可与 T025–T029 并行。先交付无调用核对，真实身份及用量分开验。

2026-12-21 补充 T040 的生产实现前置。T042 后分别完成 T043、T044，再独立推进 Linux T045 和 Windows T046。各平台完成后可按范围准备本平台取证。T040 全项需两端实现及原有前置全部满足，详见[分项准入](quickstart.md#客户端准入分项执行)。原 T041 兼容结论、T040 既有部分证据和未勾选状态保留。
