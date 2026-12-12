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
