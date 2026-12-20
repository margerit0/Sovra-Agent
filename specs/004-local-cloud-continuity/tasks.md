# Tasks: F04 离开本机仍可继续工作

[规格](spec.md) · [计划](plan.md) · [Runner 契约](contracts/runner.md) · [验证指南](quickstart.md)

## Go 生产任务

[US1] 对应 US-004，[US2] 对应 US-019，[US3] 对应 US-020。只接续会话，不迁移工作区。已有 SQLite 与回环试验均不抵扣本表。

全部为 P0，路径相对仓库根。`隔离` 只用临时数据、无账号替身和受控端点；`授权` 必须逐项获准，先核使用条件，再按允许范围验证，证据记入[验证指南](quickstart.md)。依赖只列直接前置，同功能省略前缀；`[P]` 表示前置齐备后可与不同文件的任务并行。按[隔离开发批次](../../docs/mvp-delivery.md#隔离开发批次)安排窗口。每项先实测反例，再实现并做双端定向回归。批内专项通过后可推进后继，批末按[分层验证](../../docs/mvp-delivery.md#分层验证)统一回归，逐项核实后勾选。全局故事和本功能 FR、SC 见行尾，场景只覆盖本功能部分。

### Phase 1 · 同一工单的两种部署

从 F01 的本地消息开始，远程不能改变同一动作的身份或授权。

- [X] T001 [P] 在 `internal/protocol/envelope.go` 严格校验版本、方向、动作和完整 UTF-8 JSON；验：`tests/contract/envelope_test.go` 读取 `specs/004-local-cloud-continuity/contracts/runner.md` 三例，核 65535/65536/65537 字节、分片多字节及解压累计，重复键、大小写歧义、缺字段、未知动作拒绝。〔US-004；FR-001、FR-002；SC-002；AC-03、AC-04；依赖：F01:T021；隔离〕

### Phase 2 · 先确认哪台设备可以继续

设备与角色、连接与执行代次分离；本节仅测试临时证书和本机受控连接。

- [X] T002 在 `internal/protocol/trust.go`、`internal/store/device.go` 实现显式配对、设备私钥留机、两路 mTLS 及信任轮换；验：`internal/protocol/trust_test.go` 覆盖错服务、未配对、假转发头、重定向、撤销及 TLS 恢复，失信中止存量连接和正文，不降级。〔US-004、US-020；FR-001、FR-009；SC-002、SC-007；AC-03、AC-05；依赖：T001；隔离〕
  - 按 [data-model.md](data-model.md)：`Device.device_id`、`Device.cert_ref`、`Device.trust_rev`、`Device.roles`、`Device.workspace_refs`、`Device.disabled_at`。

- [X] T003 在 `internal/protocol/control.go`、`internal/store/connection.go` 实现 Runner 主动连出 WSS，注册取能力交集并持久换代；验：`tests/contract/register_test.go` 零代次仅注册、失败不挤掉旧连接、旧关闭无效，按方向去重，持久后才 recorded，不对回执再发回执、不据此推进执行。〔US-004、US-020；FR-002、FR-009；SC-002、SC-007；AC-03、AC-05；依赖：T002；隔离〕
  - 按 [data-model.md](data-model.md)：`Connection.device_id`、`Connection.generation`、`Connection.trust_rev`、`Connection.observed_at`、`Connection.state`、`Connection.capability_rev`。

### Phase 3 · US1 / US-004 合盖后仍能接新任务和看到进度

独验：双角色各跑断线边界。云端只接受一次，能据获准历史说明失败；等待本机的步骤不占住乙单。全本地唤醒只补收，不转云。

- [X] T004 [P] [US1] 在 `internal/engine/deployment.go`、`internal/runner/presence.go` 分离本地唤醒与云端失联，来源按游标补收，主动离线停止领取并通知；验：`tests/integration/wake_test.go` 可补收只生效一次、缺口可见，丢通知按意外失联，仅控制连接判活，重连有界随机退避，认证错误不循环。〔US-004；FR-001、FR-002；SC-002；AC-03、AC-04；依赖：T003、F01:T028；隔离〕

- [X] T005 [P] [US1] 在 `internal/store/loss.go`、`internal/engine/deadline.go` 持久记录首次失联与期限，按角色和旧代次条件仲裁；验：`tests/contract/handoff_test.go` 按角色适用范围回放 `specs/004-local-cloud-continuity/contracts/handoff-cases.json` 全 12 例，含立即、29/30、9/10 秒、通知提前、重复、同刻两序、暂停和撤权。〔US-004；FR-002、FR-009；SC-002；AC-03、AC-04；依赖：T003；隔离〕
  - 按 [data-model.md](data-model.md)：`Loss.loss_id`、`Loss.device_id`、`Loss.generation`、`Loss.reason`、`Loss.detected_at`、`Loss.grace_s`、`Loss.due_at`、`Loss.state`、`Continuation.loss_id`、`Continuation.role_ref`、`Continuation.prior_epoch`、`Continuation.state`、`Continuation.next_epoch`、`Continuation.decision_ref`。

- [X] T006 [US1] 在 `internal/engine/continue.go` 在一次短事务中废止旧推进权、提交决定和待发，核角色原绑定、权限、登录与名额；验：`tests/integration/continuation_test.go` 旧判断迟到且三投一单一确认，缺 Router 留事件、缺 Worker 留单，重启不续期、时钟不可信不授权、仅握手不算恢复。〔US-004；FR-002、FR-007、FR-009；SC-001、SC-002；AC-03、AC-04；依赖：T004、T005、F02:T037、F03:T043；隔离〕
  - 按 [data-model.md](data-model.md)：`RoleSession.role_ref`、`RoleSession.thread_or_ticket`、`RoleSession.attempt_id`、`RoleSession.epoch`、`RoleSession.device_id`、`RoleSession.session_ref`、`RoleSession.binding_rev`、`RoleSession.cursor`、`RoleSession.slot`。

- [X] T007 [US1] 在 `internal/engine/wait_device.go` 区分独立日志分析和本机待办，按原单回传进度及证据版本；验：`tests/integration/wait_device_test.go` 甲缺文件时仅依赖步骤等待，输入留甲、乙能运行，云端能答历史失败而不报当前通过，设备三次领取仅一次生效。〔US-004；FR-002、FR-003、FR-007；SC-001、SC-003；AC-03、AC-04；依赖：T006、F03:T033；隔离〕

### Phase 4 · US2 / US-019 云端会话验证本机未提交改动

独验：用干净检出和同名未授权目录作对照，只在原设备读改测，取回对应版本的补丁；工具机无需模型登录。

- [X] T008 [P] [US2] 在 `internal/engine/placement.go` 独立选择两角色位置和工具能力；验：`tests/integration/placement_test.go` 新会话本机优先、显式云端、原绑定不重新继承、无登录工具端、四组合替身、额度不足及改选冲突，禁止借用登录态和隐式付费。〔US-019；FR-001、FR-004；SC-004、SC-005；AC-02；依赖：T006、F02:T039；隔离〕

- [X] T009 [P] [US2] 在 `internal/runner/binding.go` 将 F01 工作区绑定扩展到设备身份与独占写代次，复用 F03 内容复核；验：`internal/runner/binding_test.go` 换目录、同名副本、干净检出、身份不明、再次人工修改与迁移请求均不误写、不复制，独立修改保留。〔US-019、US-020；FR-005、FR-006；SC-004、SC-005；AC-02、AC-05；依赖：T003、F03:T041；隔离〕
  - 按 [data-model.md](data-model.md)：`WorkspaceBinding.ticket_id`、`WorkspaceBinding.workspace_ref`、`WorkspaceBinding.device_id`、`WorkspaceBinding.identity_ref`、`WorkspaceBinding.base_ref`、`WorkspaceBinding.content_ref`、`WorkspaceBinding.writer_epoch`。

- [X] T010 [P] [US2] 在 `internal/protocol/transfer.go`、`internal/store/transfer.go` 由 Runner 发起独立 HTTPS，引用绑定用途/版本并限流限量，复核后一次发布；验：`tests/contract/transfer_test.go` 断控制、过期、错代、错方向、半包、摘要不符、重复完成均不越权，正文断开不触发换机。〔US-019、US-020；FR-005、FR-007、FR-009；SC-005、SC-007；AC-02、AC-05；依赖：T003；隔离〕
  - 按 [data-model.md](data-model.md)：`Transfer.transfer_id`、`Transfer.device_id`、`Transfer.generation`、`Transfer.ticket_id`、`Transfer.direction`、`Transfer.purpose`、`Transfer.content_ref`、`Transfer.version_ref`、`Transfer.size`、`Transfer.digest`、`Transfer.scope_ref`、`Transfer.expires_at`、`Transfer.state`。

- [X] T011 [US1] 在 `internal/store/cloud_evidence.go` 按单保存获准必要片段、差异、输出、日志，复用交接过滤；验：`tests/integration/evidence_test.go` 查磁盘及回复，模拟密钥、无关正文和未授权内容留存零项，撤权后引用/摘要不泄露，缺口不影响独立步骤。〔US-004、US-019、US-020；FR-003、FR-007；SC-001、SC-005；AC-03、AC-02、AC-05；依赖：T010、F02:T036；隔离〕
  - 按 [data-model.md](data-model.md)：`Evidence.evidence_id`、`Evidence.ticket_id`、`Evidence.project_ref`、`Evidence.origin_ref`、`Evidence.version_ref`、`Evidence.scope_ref`、`Evidence.body_ref`、`Evidence.expires_at`、`Evidence.state`。

- [X] T012 [US2] 在 `internal/runner/remote_tool.go`、`internal/engine/tool_route.go` 将工具桥意图送原设备，Engine 与工具端在领取和实际执行处核权；验：`tests/integration/dirty_workspace_test.go` 只含未提交修改时才通过，工具机断线保持等待，云端 cwd 及两对照目录零写入，原对话取回对应补丁。〔US-019；FR-003、FR-004、FR-005、FR-006；SC-003、SC-004、SC-005；AC-02、AC-04；依赖：T007、T008、T009、T011；隔离〕

### Phase 5 · US3 / US-020 重连不破坏文件或重复提交

独验：写入中与测试后丢回执分别断线，接收改令再重连三次；旧操作未核清前零冲突写入，不自动切回、重做、复活或重发。

- [X] T013 [P] [US3] 在 `internal/runner/reconcile.go`、`internal/engine/reconnect.go` 先同步指令/控制，再关联 F01 两端原记录，核未启动、运行中、已结束或未知；验：`tests/integration/reconnect_test.go` 重连换消息号只启动一次，异文隔离，丢记录非未执行，迟到不覆盖改令，三类离线控制仍生效。〔US-020；FR-006、FR-008、FR-009；SC-006、SC-007；AC-05；依赖：T009、F03:T043；隔离〕
  - 按 [data-model.md](data-model.md)：`Operation.operation_id`、`Operation.ticket_id`、`Operation.call_id`、`Operation.attempt_id`、`Operation.epoch`、`Operation.instruction_rev`、`Operation.workspace_ref`、`Operation.expected_ref`、`Operation.state`、`Operation.cancel`、`Operation.receipt_ref`、`LocalReceipt.device_id`、`LocalReceipt.ticket_id`、`LocalReceipt.operation_id`、`LocalReceipt.call_id`、`LocalReceipt.fingerprint`、`LocalReceipt.state`、`LocalReceipt.ownership_ref`、`LocalReceipt.result_ref`。

- [X] T014 [US3] 在 `internal/engine/switch_back.go` 复核指定会话后补齐云端进展或重建，其他角色与工具绑定不变；验：`tests/integration/switch_back_test.go` 重连、工具回执、下一轮对话均不切回，手动切回只一有效尝试，已处理输入与在途测试不重放。〔US-020；FR-007、FR-008；SC-006、SC-007；AC-05；依赖：T012、T013；隔离〕

- [X] T015 [P] [US3] 在 `internal/store/retention.go` 实现项目、全局、默认期限及按工单提前清理，先拒读再删除与重试；验：`tests/integration/retention_test.go` 对结单及永久停止模拟 7/14/30 天，暂停等待受阻不计时，删除失败、重开和旧备份不复活，基础记录、他单及已取回补丁不删。〔US-020；FR-007；SC-005；AC-05；依赖：T011、F01:T027；隔离〕
  - 按 [data-model.md](data-model.md)：`RetentionPolicy.scope`、`RetentionPolicy.scope_ref`、`RetentionPolicy.revision`、`RetentionPolicy.days`。

- [X] T016 [P] [US3] 在 `internal/source/github/pull.go` 扩展 F01 交付核对，仅对单独获准的目标允许 PR 动作；验：`tests/integration/pull_test.go` 用假服务核仓库、头/基分支、提交、交付标识及已关闭对象，已建沿用，可证未建且仍获准才补做，空查、多义、失权零新增。〔US-020；FR-010；SC-008；AC-05；依赖：T013、F01:T028；隔离〕
  - 按 [data-model.md](data-model.md)：`Delivery.effect_id`、`Delivery.ticket_id`、`Delivery.audience_ref`、`Delivery.result_rev`、`Delivery.target_ref`、`Delivery.state`、`Delivery.receipt_ref`。

### Phase 6 · 双部署控制与故障联装

先用本机回环、受控进程和合成正文核对实际接收，不能把传输回执当退出证据。

- [X] T017 [P] 在 `internal/protocol/queue.go` 持续读、按方向串行写，为控制保留队列和未确认名额，正文池独立；验：`tests/integration/backpressure_test.go` 双向慢读、普通队列满、写超时及断线，核撤权提交、送达、登记、退出四时点，超时不重发旧操作。〔US-020；FR-008、FR-009；SC-006、SC-007；AC-05；依赖：T010、T013；隔离〕

- [X] T018 在 `internal/control/continuity.go` 注册配对/撤销、角色位置、断线秒数、指定切回、保留天数和清理操作；验：`internal/control/continuity_test.go` 按受众显示实际位置与等待原因，普通工单权限、设备身份、旧请求均不能更改设置。〔US-004、US-019、US-020；FR-001、FR-002、FR-004、FR-007；SC-002、SC-004、SC-005、SC-006；AC-03、AC-02、AC-05；依赖：T014、T015、F03:T048；隔离〕

- [X] T019 在 `cmd/sovra/engine.go`、`cmd/sovra/runner.go` 集成双机启动并复用本地授权；验：`tests/contract/parity_test.go` 对本地及回环运行相同操作和撤权序列，比较原业务键、实际接收次数及不可用原因，失联设备不能成为第二 Engine。〔US-004、US-019、US-020；FR-001、FR-003、FR-005、FR-008、FR-009；SC-002、SC-003、SC-004、SC-006、SC-007；AC-03、AC-04、AC-02、AC-05；依赖：T016、T017、T018、F01:T029；隔离〕

- [X] T020 在 `tests/integration/final_boundary_test.go` 分别在排队后、最后核权后及已收未回执断线，穿插撤权、改令、重启；验：独立接收端证明撤权先到时工作区、模型、渠道零新增，不可判定不重放、不解写保护；更新 `README.md` 与 `specs/004-local-cloud-continuity/quickstart.md`。〔US-020；FR-006、FR-008、FR-009；SC-006、SC-007；AC-05；依赖：T019；隔离〕

### Phase 7 · 授权后的真实联验

各项在 `specs/004-local-cloud-continuity/quickstart.md` 记录脱敏证据。按路径分开授权，不默认启用真实写入。

- [X] T021 [US1] 按 `specs/004-local-cloud-continuity/quickstart.md` 在目标 Windows/Linux 先无账号联验直连和 TLS 透传、双路 mTLS、证书轮换撤销、背压与三次重连；验：无害最终接收端拦住撤权后操作，记录控制与退出顺序，验证两端单写、旧备份及获准隔离设备的掉电恢复。〔US-004、US-020；FR-001、FR-002、FR-008、FR-009；SC-002、SC-006、SC-007；AC-03、AC-05；依赖：T020、F03:T026；授权〕

  - 2026-12-20：后续按 [Windows 与 WSL2 主测试方案](quickstart.md#windows-与-wsl2-主测试方案)逐项联验同机双端。断连、旧进程存活、进程停止与存储中断分别留证；缺少独立云主机不阻止这些范围内的准备和授权。单纯断链不核销掉电恢复，缺原判据证据时本项仍未完成；本次尚未执行新方案。

  - 2026-12-21：同机 Windows/WSL2 全部适用判据通过，见 [A01 全项记录](quickstart.md#f04t021-a01-同机双端全项验收)。原通信、信任、背压、重连、双端单写及旧备份与原 Store 正常重开、确认记录设备故障和 dispatching→unknown 补验证据齐备。输入与最新双端全量已核，保留首错与 Windows 合成目录，按 EVID:T006 文档检查及独立本地提交后勾选；休眠事件、独立云和真实订阅另验，F02:T040 不放行。

- [ ] T022 [US1] 按 `specs/004-local-cloud-continuity/quickstart.md` 步骤 1–2 联验全本地唤醒及真实云端两种 Router、两种 Worker 和四搭配；验：休眠中断、双角色时序、缺登录/名额、日志与追问、工具机未提交修改及对照目录，原单仅一次验证。用量交 F02:T017 同次核对。〔US-004、US-019；FR-001、FR-002、FR-003、FR-004、FR-005、FR-006、FR-007；SC-001、SC-002、SC-003、SC-004、SC-005；AC-03、AC-04、AC-02；依赖：T021、F02:T040、F03:T025、F01:T012；授权〕

  - WSL2 可承担 Linux 侧角色及接续的受测运行环境。合法离线通知加故障注入只验证通知被接收后的逻辑，真实 Windows 休眠事件链和自有云部署结果单列待验；所有角色仍经 F02:T040 准入，模型及订阅按原范围另授权，本项未勾选。

- [ ] T023 [US2] 按 `specs/004-local-cloud-continuity/quickstart.md` 步骤 3–4 联验两断点、三种离线控制、手动切回、真实工作区人工修改及云端清理；验：三次重连旧操作不复活、不自动切回，核物理清除和备份，复用记录供 F02:T019、F03:T027 核验。〔US-019、US-020；FR-006、FR-007、FR-008、FR-009；SC-005、SC-006、SC-007；AC-02、AC-05；依赖：T022；授权〕

- [ ] T024 [US3] 按 `specs/004-local-cloud-continuity/quickstart.md` 步骤 5 单独指定隔离仓库、分支、身份、发布和受众权限；验：真实 PR 已建、可证未建最终各一对象一回复，未知、延迟不可见或撤权零新增，以实际仓库和收件数为准。〔US-020；FR-010；SC-008；AC-05；依赖：T023；授权〕

### 后续修复 · 四点顺序证据

- [X] T025 在 `tests/integration/backpressure_test.go` 修正相同单调采样值导致的四点顺序误拒；缺陷来自 A01 的 F01:T030 Windows 全量回归，旧撤权提交与控制送达已有原记录而采样相同。验：先复用原失败及有通道顺序的真实时钟诊断，再以互斥区连续序号、四个原名称、完整点数和单调不倒退核顺序；`TestB16StopPointOrder` 拒绝错序、重复、缺点、多点及倒退，原独立无账号接收、持久登记、真实退出与零新增执行断言保持，完成双端定向、三轮 race 和同一最终源码的普通/race 全量，独立验证与本地提交。不修改生产时钟或真实门槛。〔US-020；FR-008、FR-009；SC-006、SC-007；AC-05；依赖：T017；隔离〕

### 依赖、并行与交付

T001–T003 → US1 接续 → US2 远程验证 → US3 重连与核对 → 双部署联装 → 逐项授权。US1 的 T004/T005 可并行；US2 的 T009/T010 可与接续逻辑并行，T008 等原配置可用；US3 的 T013、T015 分别随原调用、证据存储就绪推进，T016 可与 T017 并行。先完成独立日志分析和等待旅程，再证明原工作区操作，最后才验发布结果；没有实际证据的路径保持禁用。
