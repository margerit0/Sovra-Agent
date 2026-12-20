# Tasks: F03 干预和恢复正在执行的工作

[规格](spec.md) · [计划](plan.md) · [控制契约](contracts/task-control.md) · [验证指南](quickstart.md)。`[US1]`～`[US6]` 按规格顺序对应下列全局故事，均为 P0。T001–T024 使用模拟控制输入和独立出口计数；T026 单项授权可丢弃的无账号自建进程，真实客户端与其他路径逐项另授权。勾选仅表示完成该项指定层级的验证。

## Phase 1：准备

- [X] T001 在 `spikes/task_control_recovery/` 核对标准库、临时目录与 `specs/003-task-control-recovery/contracts/control-cases.json` 的 17 条输入，确认隔离条件（FR-003）。

## Phase 2：公共基础

- [X] T002 [P] 在 `spikes/task_control_recovery/journal.py` 建立临时账本、原子记录边界和稳定工作键，用固定评估结果初始化合成工单（FR-001、FR-005、FR-008）。 依据 [data-model.md](data-model.md)：`Ticket.ticket_id`、`Ticket.requester`、`Ticket.mandate_id`、`Ticket.workspace_id`、`Ticket.phase`、`Ticket.epoch`、`Ticket.instruction_rev`。 依据 [data-model.md](data-model.md)：`Mandate.mandate_id`、`Mandate.basis`、`Mandate.scope`、`Mandate.policy_rev`、`Mandate.status`。
- [X] T003 [P] 在 `spikes/task_control_recovery/runner.py` 实现独立记录启动、退出请求、真实终态和收件的受控替身，可注入离线与丢回执（FR-002、FR-004、FR-005）。 依据 [data-model.md](data-model.md)：`ToolCall.call_id`、`ToolCall.operation_id`、`ToolCall.ticket_id`、`ToolCall.attempt_id`、`ToolCall.workspace_id`、`ToolCall.instruction_rev`、`ToolCall.execution`、`ToolCall.cancel`、`ToolCall.owner_proof`、`ToolCall.risk`、`ToolCall.deadline`、`ToolCall.result_ref`。

## Phase 3：US1 — US-003 满载仍能追问

独立验收：普通名额分别为 1 和 2，人工唤醒只额外占一个名额，不重复派工，人工提问先于 CI 和新单。

- [X] T004 [US1] 在 `spikes/task_control_recovery/test_control.py` 先写满载、同会话复用、设备离线、后台占位和跨单隔离测试（FR-001、SC-001）。
- [X] T005 [US1] 在 `spikes/task_control_recovery/control.py` 实现普通和人工队列、可用名额、唯一执行尝试及只读进度查询（FR-001、AC-18）。 依据 [data-model.md](data-model.md)：`Attempt.attempt_id`、`Attempt.ticket_id`、`Attempt.epoch`、`Attempt.session_ref`、`Attempt.runner_id`、`Attempt.slot`。

## Phase 4：US2 — US-007 中途改令

独立验收：在全量测试未返回时处理新指令，核对无关检查未被取消，同一会话只执行一次定向验证。

- [X] T006 [US2] 在 `spikes/task_control_recovery/test_control.py` 先覆盖已排队、运行中、取消与完成交错、离线和过期验证（FR-002、SC-002）。
- [X] T007 [US2] 在 `spikes/task_control_recovery/control.py` 按原工具调用处理改令与定向退出，记录输入位置、指令版本与验证依据（FR-002、FR-005、AC-09）。 依据 [data-model.md](data-model.md)：`Checkpoint.ticket_id`、`Checkpoint.input_cursor`、`Checkpoint.instruction_rev`、`Checkpoint.progress_ref`、`Checkpoint.pending_refs`、`Checkpoint.call_ids`。

## Phase 5：US3 — US-005 撤权与分级终止

独立验收：甲停止后不能再启动或发布，乙不受影响。退出请求与退出证据分离，宽限期后只升级仍安全且独占的目标。

- [X] T008 [P] [US3] 在 `spikes/task_control_recovery/test_control.py` 先覆盖控制入口、显式授权、身份不明、跨单、排队撤权、迟到与重投（FR-003、SC-008、EX-14）。
- [X] T009 [P] [US3] 在 `spikes/task_control_recovery/test_recovery.py` 先写宽限期、归属变化、父先退出、离线、待发写入和付费模拟出口测试（FR-004、SC-003、EX-11）。
- [X] T010 [US3] 在 `spikes/task_control_recovery/control.py` 实现分项控制许可、入口复核、请求去重与永久撤权（FR-003、FR-004、AC-21）。 依据 [data-model.md](data-model.md)：`ControlGrant.actor`、`ControlGrant.target_scope`、`ControlGrant.actions`、`ControlGrant.revision`、`ControlGrant.status`。 依据 [data-model.md](data-model.md)：`ControlEvent.source`、`ControlEvent.event_id`、`ControlEvent.actor`、`ControlEvent.target`、`ControlEvent.intent`、`ControlEvent.fingerprint`、`ControlEvent.decision`、`ControlEvent.reason`。
- [X] T011 [US3] 在 `spikes/task_control_recovery/control.py` 和 `spikes/task_control_recovery/runner.py` 区分正常退出、到期复核、强制终止与原调用核对，拦住旧执行者（FR-004、FR-005、EX-11）。

## Phase 6：US4 — US-006 安全暂停和恢复

独立验收：仅恢复获得许可的原单；中断后不盲目重放；保留人工改动，不把过期证据当成当前结果。

- [X] T012 [P] [US4] 在 `spikes/task_control_recovery/test_recovery.py` 先覆盖暂停归属、复核失败、跨重启输入游标、旧尝试、未知回执、已送达与未送达（FR-005、FR-006、FR-010、SC-004、SC-007）。
- [X] T013 [P] [US4] 在 `spikes/task_control_recovery/test_workspace.py` 先覆盖同文件独立修改、跨文件冲突、依赖未知、写前再改和旧证据失效（FR-010、EX-13）。
- [X] T014 [US4] 在 `spikes/task_control_recovery/workspace.py` 实现固定样例版本复核、影响判断与保留人工改动的有条件写入（FR-010、SC-007）。 依据 [data-model.md](data-model.md)：`Review.pause_id`、`Review.baseline_ref`、`Review.current_ref`、`Review.intent_ref`、`Review.impact`、`Review.proof_refs`。
- [X] T015 [US4] 在 `spikes/task_control_recovery/control.py` 保存本次暂停与原上下文，复核权限、在途动作和修改后才主动恢复（FR-003、FR-010、SC-007、SC-008、EX-12、EX-14）。 依据 [data-model.md](data-model.md)：`Pause.pause_id`、`Pause.ticket_id`、`Pause.opened_by`、`Pause.prior_phase`、`Pause.baseline_ref`、`Pause.state`。
- [X] T016 [US4] 在 `spikes/task_control_recovery/journal.py` 和 `spikes/task_control_recovery/control.py` 处理待发动作、重开账本、原调用核对及失效代次保护（FR-005、FR-006、AC-20、EX-03）。 依据 [data-model.md](data-model.md)：`Outbound.effect_id`、`Outbound.kind`、`Outbound.ticket_id`、`Outbound.epoch`、`Outbound.audience`、`Outbound.status`、`Outbound.receipt_ref`。

## Phase 7：US5 — US-017 必要时再问

独立验收：按契约重放 17 条输入序列，并枚举重投、暂停、启动与永久停止顺序。按实际收件数判断是否重复询问。

- [X] T017 [P] [US5] 在 `spikes/task_control_recovery/test_control.py` 写控制契约向量、明确指令、含糊停止和一次一问测试（FR-003、FR-007、SC-009、EX-15）。
- [X] T018 [P] [US5] 在 `spikes/task_control_recovery/test_recovery.py` 写故障重试、受阻静默、自动输入、控制问题与旧指令交错测试（FR-006、SC-005、AC-20）。
- [X] T019 [US5] 在 `spikes/task_control_recovery/control.py` 实现先暂停后询问、目标不明先问目标、答复去重和过期校验（FR-003、FR-007、FR-010、SC-009）。 依据 [data-model.md](data-model.md)：`Question.question_id`、`Question.ticket_id`、`Question.event_id`、`Question.pause_id`、`Question.audience`、`Question.state`。
- [X] T020 [US5] 在 `spikes/task_control_recovery/control.py` 实现工作确认、静默重试、受阻和失败后的人工接续路径（FR-006、FR-007、SC-005、AC-19）。

## Phase 8：US6 — US-018 规则切换与结单复核

独立验收：旧决定不可用，只重排受影响的候选；在办授权不扩大；正常结束须复核通过，人工停止不可重开。

- [X] T021 [US6] 在 `spikes/task_control_recovery/test_recovery.py` 先写新旧决定交错、规则影响范围、混合指令及结单后追问测试（SC-006、AC-21、AC-22）。
- [X] T022 [US6] 在 `spikes/task_control_recovery/control.py` 和 `spikes/task_control_recovery/policy.py` 实现同对话评估串行、新版本重评、在办变更说明与正常结单复核（FR-008、FR-009、SC-006）。 依据 [data-model.md](data-model.md)：`Evaluation.event_id`、`Evaluation.thread_id`、`Evaluation.policy_rev`、`Evaluation.status`。

## Phase 9：离线交付

- [X] T023 在 `spikes/task_control_recovery/demo.py` 演示甲乙并行、暂停及重投、人工修改、受控恢复和永久停止，展示实际模拟出口证据（SC-001、SC-003、SC-007、SC-009）。
- [X] T024 按 `specs/003-task-control-recovery/quickstart.md` 运行演练、F01–F03 回归和 `tools/check_sdd.py`，同步 `README.md` 与 `specs/003-task-control-recovery/plan.md`，记录未覆盖边界（SC-001 至 SC-009）。

## Phase 10：真实联验（另行授权，不能以模拟勾选）

- [ ] T025 [US2] 按 `specs/003-task-control-recovery/quickstart.md` 与 F02 联验真实 Codex 和 Claude Code 的同会话改令、定向取消及两份实际用量记录（AC-09、SC-002）。
- [X] T026 [US3] 在授权的可丢弃环境验证 Windows 和 Linux 独占工作的退出证据、真实写入与撤权顺序，在 `specs/003-task-control-recovery/quickstart.md` 记录跨平台结果（EX-11、SC-003、SC-008）。
  - 2026-12-19：2026-12-18 获准的无账号 Windows/WSL 阶段专项及最终普通/race 全量通过，成果按本项独立本地提交，见 [T026 记录](quickstart.md#f03t026-无账号系统边界联验)。原 race/接收进程首错保留，未判根因；该无账号阶段未验真实人工登记、客户端、渠道和 Linux 自有云等范围，全项保持未勾选，不放行 F04:T021。
  - 2026-12-19（EVID:T001）：后续 Windows 与 WSL 同机人工管理专项及清理已通过，见[双端补录](quickstart.md#f03t026-双端人工管理专项补录)。仅将已有脱敏证据关联原开发提交 `1f529dd2e9610222abd2b942a1feee83d130ec2d`，不重验、不改代码；人工确认仅限本轮维护者，原请求人与受托人为合成对照。真实原对话身份和意图、客户端、模型、订阅费用、外部渠道与实际云端等范围未验，F03:T026 全项仍未勾选，F02:T040、F04:T021 不自动放行。
  - 2026-12-19（EVID:T002）：按 [A01 完成条件](../../docs/mvp-delivery.md#f03t026-完成条件)核定全项，见[全项记录](quickstart.md#f03t026-a01-全项判定)。原开发提交 `1f529dd2e9610222abd2b942a1feee83d130ec2d`、EVID:T001 及 B02/B04/B05/B06/B08 的双端证据覆盖两入口的原判据；原提交后只有文档变化，运行输入不变。T026 在获准可丢弃 Windows 与本机 Linux 范围全项通过，双端文档检查通过，原项随本次独立记录勾选。无新增真实执行；WSL 不证明自有云权限，实际出口按相应路径逐项取证，完整 AC-21、F03 与 MVP 另判。
- [ ] T027 [US4] 与 F01/F04 检查真实工作区、跨机唯一写权限、实际渠道回执和断线恢复，在 `specs/003-task-control-recovery/quickstart.md` 记录脱敏证据（SC-004、SC-007）。
- [ ] T028 [US5] 与 F05/F07 核对真实对话身份、控制意图、通知受众、问答与规则生效，按 `specs/003-task-control-recovery/quickstart.md` 保留待验项（SC-005、SC-006、SC-009）。

## ADR 005 · 直接控制入口选型（不代替真实联验）

- [X] T029 [US3] 在 `spikes/task_control_recovery/test_local_pipe.ps1` 检查同一系统账号的自动进程是否能连入本机管道。将对端身份、人工权限和两种部署的边界写入 `research.md`、`contracts/task-control.md`（FR-003、SC-008、EX-14）。
- [X] T030 [US3] [US4] 在 `spikes/task_control_recovery/test_control.py` 重放直接入口的旧恢复回执、离线停止和重投，分别检查历史决定、当前工单和原调用；按 `quickstart.md` 核对证据等级（FR-004、FR-005、FR-010、SC-003、SC-007、SC-008）。

## 依赖、并行与交付策略

准备 → 共用记录与出口 → US1 调度 → US2 原调用 → US3 撤权 → US4 恢复 → US5 询问 → US6 切版 → 离线交付。先跑最小两单，再加入每个失败分支。同文件串行。US1、US2 和 US6 在各自测试与实现之间不并行；US3 的 T008/T009、US4 的 T012/T013、US5 的 T017/T018 可分别并行。T025–T028 按授权、部署和所依赖功能单独验收，真实写入前必须先验证能撤权。

## Go 生产任务

T001–T030 的证据不变。生产 [US1]–[US6] 依次对应 US-003、US-007、US-005、US-006、US-017、US-018。首轮目标是能在甲运行时控制它，乙的执行不受影响。

全部为 P0，路径相对仓库根。`隔离` 只用临时数据、无账号替身和受控端点；`授权` 必须逐项获准，先核使用条件，再按允许范围验证，证据记入[验证指南](quickstart.md)。依赖只列直接前置，同功能省略前缀；`[P]` 表示前置齐备后可与不同文件的任务并行。按[隔离开发批次](../../docs/mvp-delivery.md#隔离开发批次)安排窗口。每项先实测反例，再实现并做双端定向回归。批内专项通过后可推进后继，批末按[分层验证](../../docs/mvp-delivery.md#分层验证)统一回归，逐项核实后勾选。全局故事和本功能 FR、SC 见行尾，场景只覆盖本功能部分。

### 生产 1 · 两张单各自推进

沿用 F01 创建的 Ticket 和 Mandate；不从测试数据或 Worker 创建授权。

- [X] T031 [P] 在 `internal/domain/execution.go`、`internal/store/attempt.go` 扩展工单阶段和单调执行代次；验：`internal/store/attempt_test.go` 竞争同一工单仅一有效尝试，两单同名文件不串授权、工作区或结果。〔US-003；FR-001；SC-001；AC-18；依赖：F01:T021；隔离〕
  - 按 [data-model.md](data-model.md)：`Ticket.ticket_id`、`Ticket.requester`、`Ticket.mandate_id`、`Ticket.workspace_id`、`Ticket.phase`、`Ticket.epoch`、`Ticket.instruction_rev`、`Mandate.mandate_id`、`Mandate.basis`、`Mandate.scope`、`Mandate.policy_rev`、`Mandate.status`、`Attempt.attempt_id`、`Attempt.ticket_id`、`Attempt.epoch`、`Attempt.session_ref`、`Attempt.runner_id`、`Attempt.slot`。

### 生产 2 · 已送达不等于已处理

T032–T035 的反例、双端定向及整批回归见 [B01 验证记录](quickstart.md#b01-满载时在原会话中途改令)。

当前尝试提交进展或结束已消费的轮次才推进处理位置，后续控制和换机共用。

- [X] T032 在 `internal/engine/input.go`、`internal/store/checkpoint.go` 保存有序输入、追问归属、指令与未决调用；验：`internal/engine/input_test.go` 已送达不越过未处理缺口，旧尝试不能提交，失败按 2 秒倍增至 60 秒，未知先核对会话。〔US-007、US-006；FR-005；SC-002、SC-004；AC-09、EX-03；依赖：T031；隔离〕
  - 按 [data-model.md](data-model.md)：`Checkpoint.ticket_id`、`Checkpoint.input_cursor`、`Checkpoint.instruction_rev`、`Checkpoint.progress_ref`、`Checkpoint.pending_refs`、`Checkpoint.call_ids`。

### 生产 3 · US1 / US-003 满载仍能追问

独验：N=1、2 分别满载，现有单最多多唤醒一张，下一人工唤醒优先，新单与 CI 不抢额外名额。

- [X] T033 [P] [US1] 在 `internal/engine/scheduler.go` 实现普通和唯一额外人工队列；验：`internal/engine/scheduler_test.go` 核准备、活动轮和后台占位，离线未领、交人和空闲释放，活动单复用原 Worker，可直接答复时不启动。〔US-003；FR-001；SC-001；AC-18；依赖：T032；隔离〕

### 生产 4 · US2 / US-007 改为只测登录

独验：原会话处理改令早于全量测试返回，无关检查继续，只有一次新验证。

- [X] T034 [P] [US2] 在 `internal/runner/background.go` 扩展原调用为异步提交、领取、取消与退出分离；验：`internal/runner/background_test.go` 验证未领即取消、运行中正常退出请求、先完成保留实际结果、离线保持未知，重投不重启。〔US-007；FR-002、FR-005；SC-002；AC-09；依赖：T032；隔离〕
  - 按 [data-model.md](data-model.md)：`ToolCall.call_id`、`ToolCall.operation_id`、`ToolCall.ticket_id`、`ToolCall.attempt_id`、`ToolCall.workspace_id`、`ToolCall.instruction_rev`、`ToolCall.execution`、`ToolCall.cancel`、`ToolCall.owner_proof`、`ToolCall.risk`、`ToolCall.deadline`、`ToolCall.result_ref`。

- [X] T035 [US2] 在 `internal/engine/redirect.go` 让范围内追问直达原 Worker 并通知 Router，更新指令、废止待发旧计划、按原调用核权取消；验：`tests/integration/redirect_test.go` 用屏障验证消费先后、重复输入、旧全量结果零成功及同会话定向测试，取消不结束工单。〔US-007；FR-002、FR-003、FR-005；SC-002；AC-09；依赖：T033、T034、F01:T024；隔离〕

### 生产 5 · US3 / US-005 撤权先于收尾

独验：两入口对甲撤权后新增写入、收费、发布、恢复均为零；乙不受影响。退出请求不能当作已退出。

T036、T037、T039 的反例、双端定向及整批回归见 [B02 验证记录](quickstart.md#b02-按权限停止整单并核实退出)。T038 的通道反例和专项见 [B03 同机管理身份](quickstart.md#b03-同机管理身份)。

- [X] T036 [P] [US3] 在 `internal/domain/control.go`、`internal/store/control.go` 区分维护者、仍获准原请求人和分项授权；验：`internal/domain/control_test.go` 拒绝跨单、跨动作、拼接许可、引用、机器人、排队撤权、旧暂停；同键异义隔离、决定和依据可查。〔US-005、US-006；FR-003、FR-004；SC-008；EX-14；依赖：T032；隔离〕
  - 按 [data-model.md](data-model.md)：`ControlGrant.actor`、`ControlGrant.target_scope`、`ControlGrant.actions`、`ControlGrant.revision`、`ControlGrant.status`、`ControlEvent.source`、`ControlEvent.event_id`、`ControlEvent.actor`、`ControlEvent.target`、`ControlEvent.intent`、`ControlEvent.call_id`、`ControlEvent.pause_id`、`ControlEvent.fingerprint`、`ControlEvent.policy_rev`、`ControlEvent.grant_rev`、`ControlEvent.decision`、`ControlEvent.reason`。

- [X] T037 [US3] 在 `internal/engine/stop.go`、`internal/store/stop.go` 核权后先封单，优先原子提交撤权、代次失效、取消待办与决定；验：`tests/integration/stop_test.go` 历史读、旧快照、锁忙、磁盘满、崩溃及回执丢失，提交不明保持阻断、不报成功；迟到仅补事实，禁自动回滚。〔US-005；FR-003、FR-004；SC-003、SC-008；AC-21、EX-11、EX-14；依赖：T034、T036、F01:T023；隔离〕
  - 按 [data-model.md](data-model.md)：`Outbound.effect_id`、`Outbound.kind`、`Outbound.ticket_id`、`Outbound.epoch`、`Outbound.audience`、`Outbound.status`、`Outbound.receipt_ref`。

- [X] T038 [P] [US3] 在 `internal/control/endpoint_windows.go`、`internal/control/endpoint_linux.go` 与 `internal/control/identity.go` 建同机受限管道/私有套接字，双向核对并显式绑定人工主体，提供共用请求号、指纹、预期修订与回执分发；验：`internal/control/identity_test.go` 拒绝远程、假服务、自报身份、同账号后台及继承句柄，不暴露管理 TCP，不读写账本。〔US-005、US-006；FR-003；SC-008；EX-14；依赖：T036；隔离〕

- [X] T039 [P] [US3] 在 `internal/runner/terminate.go`、`internal/runner/tree_windows.go`、`internal/runner/tree_linux.go` 按调用跟踪独占边界、协作退出和到期复核，重启不重置宽限期；验：`internal/runner/terminate_test.go` 用替身核两项独占仅一项升级一次，父先退不算全退，共享、归属变化、高风险、离线及时钟不可信不强停。〔US-005；FR-004；SC-003；EX-11；依赖：T037；隔离〕

### 生产 6 · US4 / US-006 暂停、人工修改与重启

独验：四个断点不重做；暂停中不执行、不强停，只有有权的明确恢复才接续原单，保留人工改动。

- [X] T040 [US4] 在 `internal/engine/pause.go` 创建本次暂停并冻结新业务及旧发布，仅请求安全操作正常退出；验：`internal/engine/pause_test.go` 重复暂停不夺归属，追问、自动输入、超时、全局恢复及重启均不解暂停，保留在途与原阻塞原因。〔US-006；FR-003、FR-010；SC-007、SC-008；EX-12、EX-14；依赖：T037；隔离〕
  - 按 [data-model.md](data-model.md)：`Pause.pause_id`、`Pause.ticket_id`、`Pause.opened_by`、`Pause.prior_phase`、`Pause.baseline_ref`、`Pause.state`。

- [X] T041 [P] [US4] 在 `internal/runner/review.go` 对照工作区身份、未提交内容、意图和依赖，实际写前再核版本；验：`internal/runner/review_test.go` 保留同文件独立修改和换行，直接冲突、跨文件矛盾、未知及写前再改均不覆盖；受影响证据降为历史。〔US-006；FR-010；SC-007；EX-13；依赖：T040；隔离〕
  - 按 [data-model.md](data-model.md)：`Review.pause_id`、`Review.baseline_ref`、`Review.current_ref`、`Review.intent_ref`、`Review.impact`、`Review.proof_refs`。

- [X] T042 [US4] 在 `internal/engine/resume.go` 复核本次暂停、操作者、工作区、在途和最新要求；验：`tests/integration/resume_test.go` 三投仅恢复一次，旧暂停、无权、未决写入、永久停止不放行，争议内容先问，不解除全局暂停。〔US-006；FR-003、FR-005、FR-010；SC-007、SC-008；EX-12、EX-13、EX-14；依赖：T035、T041；隔离〕

- [X] T043 [US4] 在 `internal/engine/recover.go` 先复原控制、归属、游标和待发，再废止旧 Assignment，仅为可继续的在办单创建恢复尝试；验：`tests/integration/recovery_test.go` 在送达、进展提交、工具启动、渠道已收四处退出，核原 ID，未知挡冲突，等待/待审查/受阻/失败不因重启唤醒。〔US-006、US-017；FR-005、FR-006、FR-010；SC-004、SC-007；AC-20、EX-03、EX-12；依赖：T042、F01:T026；隔离〕

### 生产 7 · US5 / US-017 必要时只问一件事

独验：可恢复错误静默；“停一下”目标明确且有权时先暂停再问一次，过期回答不改变新状态。

- [X] T044 [P] [US5] 在 `internal/engine/attention.go` 复用 Router 和 Outbox 依受众答复；验：`internal/engine/attention_test.go` 修改三投一确认、查询直接答、可重试临时故障递增最多三次、准备失败不重跑、自动输入不解阻塞，人工输入/重试或有效解除事实复核后再推进。〔US-017；FR-006、FR-007；SC-005；AC-19、AC-20；依赖：T032、F01:T025；隔离〕
  - 按 [data-model.md](data-model.md)：`Question.question_id`、`Question.ticket_id`、`Question.event_id`、`Question.pause_id`、`Question.audience`、`Question.state`。

- [X] T045 [US5] 在 `internal/engine/intent.go` 核真实干预意图和目标，排除引文、代码和机器人，将暂停、代次和唯一问题同事务提交；验：`tests/contract/control_test.go` 重放 `specs/003-task-control-recovery/contracts/control-cases.json` 全 17 例并核序，目标不明只问目标、无权不降级、明确指令不追问、取消非恢复、过期答复无效。〔US-017、US-006；FR-003、FR-007、FR-010；SC-009；EX-15；依赖：T042、T044；隔离〕

### 生产 8 · US6 / US-018 改规则不扩大授权

独验：切版后旧接受和旧叫停均无效，每个新版只重排一次，只有受影响的在办单收到说明。两项结果见 [B06 验证记录](quickstart.md#b06-规则切版与正常结单)。

- [X] T046 [P] [US6] 在 `internal/engine/policy.go` 扩展 F01 Eval 切版与重排，保持原 Mandate；验：`internal/engine/policy_test.go` 连续切版、重复事件、在途接受/叫停、两单仅一受影响，旧决定均 unavailable，授权不扩大。〔US-018；FR-008；SC-006；AC-22；依赖：T036；隔离〕
  - 按 [data-model.md](data-model.md)：`Evaluation.event_id`、`Evaluation.thread_id`、`Evaluation.policy_rev`、`Evaluation.status`。

- [X] T047 [US6] 在 `internal/engine/reopen.go` 对正常结单复核监听、原资格/强度、名单、模式与命中规则；验：`tests/integration/reopen_test.go` 重开仅跟踪，失效撤权，无人承接且可受理只重评一次，永久停止不复活，“停甲改乙”独立决定且乙最多一单。〔US-018、US-005；FR-008、FR-009；SC-006、SC-003；AC-21、AC-22；依赖：T037、T046；隔离〕

### 生产 9 · 两入口共用一份控制事实

不依赖模型和 Slot 的直接控制是独立门槛，不能用 CLI 回执替代原对话交付。

- [X] T048 在 `cmd/sovra/ctl.go`、`internal/control/ticket.go` 接入 list/status/cancel/pause/resume/stop/receipt 及并发、Policy、控制许可维护；验：`tests/integration/ctl_test.go` 模型不可用且满载，提交前显示请求号，区分未提交、未确认及已提交，重查历史/现状/终态并核查看权，失败非零退出，不自动重发。〔US-005、US-006、US-007、US-003、US-018；FR-001、FR-002、FR-003、FR-004、FR-008、FR-010；SC-001、SC-002、SC-003、SC-007、SC-008；AC-18、AC-09、AC-21、AC-22、EX-12、EX-14；依赖：T038、T039、T043、T045、T047；隔离〕

- [X] T049 在 `internal/engine/control_dispatch.go` 汇合已核权 CLI 与原对话 Gate/Eval，复核动作并连接工作区、模型、渠道三个最终出口；验：`tests/integration/control_race_test.go` 枚举重复请求/启动/停止 24 序和核权前后屏障，核独立接收数，撤权先到零启动，未知只核对；不能证明顺序的路径禁用。〔US-005、US-006、US-017；FR-003、FR-004、FR-005、FR-007、FR-010；SC-003、SC-004、SC-007、SC-008、SC-009；AC-21、EX-03、EX-11、EX-12、EX-14、EX-15；依赖：T048、F02:T039；隔离〕

### 原联验的依赖与取证（不另建任务）

先 T026，再分路径取证。证据归 `specs/003-task-control-recovery/quickstart.md`，按原任务勾选；未完成的跨版本范围独立注明。

- **T025** 获准后两款 Worker 均以原会话消费改令、原调用退出、旁路检查存活和新目标一次通过为准。〔US-007；FR-002、FR-003、FR-005；SC-002；AC-09；依赖：F02:T040；授权〕

- **T026** 先无账号、可丢弃自建进程及可计数无害接收端，在 Windows/Linux 核实人工隔离、父子进程退出、锁与提交故障、两入口撤权先后；不触碰共享服务。真实路径逐项再证，不能据此开放所有写入。〔US-005、US-006；FR-003、FR-004、FR-010；SC-003、SC-008；AC-21、EX-11、EX-14；依赖：T049、F01:T029；授权〕

- **T027** 共用双机在途记录，核四个中断点、人工改动及原渠道，无冲突写入和重复发布。〔US-006、US-005；FR-004、FR-005、FR-006、FR-010；SC-004、SC-007；AC-20、EX-03、EX-12、EX-13；依赖：F01:T015、F04:T023；授权〕

- **T028** 在原 Issue 与同机入口核 N=1/2 满载、真实身份和意图、问答、单项授权与切版。MVP 单列结论；F05 完整评审、F07 面板另留 V1，不阻塞本项 P0 取证。〔US-017、US-018、US-003、US-005、US-006；FR-001、FR-003、FR-006、FR-007、FR-008、FR-009、FR-010；SC-001、SC-005、SC-006、SC-008、SC-009；AC-18、AC-19、AC-20、AC-21、AC-22、EX-14、EX-15；依赖：F01:T012、T025；授权〕

### 执行顺序与并行

T031 → T032 后，US1 调度、US2 后台调用、US3 权限可分文件并行。US3 撤权后，进程监督与 US4 工作区复核并行；US5 常规问答可先做，含糊停止等暂停与恢复；US6 切版可与暂停并行。T048–T049 汇合后进入原联验。
