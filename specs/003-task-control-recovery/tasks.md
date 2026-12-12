# Tasks: F03 干预和恢复正在执行的工作

[规格](spec.md) · [计划](plan.md) · [控制契约](contracts/task-control.md) · [验证指南](quickstart.md)。`[US1]`～`[US6]` 按规格顺序对应下列全局故事，均为 P0。使用模拟控制输入和独立出口计数，不连接实际客户端或对系统进程发信号。勾选仅表示完成该项指定层级的验证。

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
- [ ] T026 [US3] 在授权的可丢弃环境验证 Windows 和 Linux 独占工作的退出证据、真实写入与撤权顺序，在 `specs/003-task-control-recovery/quickstart.md` 记录跨平台结果（EX-11、SC-003、SC-008）。
- [ ] T027 [US4] 与 F01/F04 检查真实工作区、跨机唯一写权限、实际渠道回执和断线恢复，在 `specs/003-task-control-recovery/quickstart.md` 记录脱敏证据（SC-004、SC-007）。
- [ ] T028 [US5] 与 F05/F07 核对真实对话身份、控制意图、通知受众、问答与规则生效，按 `specs/003-task-control-recovery/quickstart.md` 保留待验项（SC-005、SC-006、SC-009）。

## ADR 005 · 直接控制入口选型（不代替真实联验）

- [X] T029 [US3] 在 `spikes/task_control_recovery/test_local_pipe.ps1` 检查同一系统账号的自动进程是否能连入本机管道。将对端身份、人工权限和两种部署的边界写入 `research.md`、`contracts/task-control.md`（FR-003、SC-008、EX-14）。
- [X] T030 [US3] [US4] 在 `spikes/task_control_recovery/test_control.py` 重放直接入口的旧恢复回执、离线停止和重投，分别检查历史决定、当前工单和原调用；按 `quickstart.md` 核对证据等级（FR-004、FR-005、FR-010、SC-003、SC-007、SC-008）。

## 依赖、并行与交付策略

准备 → 共用记录与出口 → US1 调度 → US2 原调用 → US3 撤权 → US4 恢复 → US5 询问 → US6 切版 → 离线交付。先跑最小两单，再加入每个失败分支。同文件串行。US1、US2 和 US6 在各自测试与实现之间不并行；US3 的 T008/T009、US4 的 T012/T013、US5 的 T017/T018 可分别并行。T025–T028 按授权、部署和所依赖功能单独验收，真实写入前必须先验证能撤权。
