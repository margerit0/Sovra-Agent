# Implementation Plan: 离开本机仍可继续工作

**Feature**: `004-local-cloud-continuity`（F04） · **Git 分支**: `main` · **日期**：2026-12-12 · [规格](spec.md) · [验证指南](quickstart.md)

## Summary

交付目标是电脑合盖后仍能追问和委托，回来后只在绑定的本机工作区验证未提交改动。在云端模式，可信休眠或主动离线通知立即触发接续评估；意外断线默认等待 30 秒，可配置。等待不阻塞撤权。设备上线后先核对旧调用和工作区，保留有效云端会话，用户可手动切回。全本地休眠不转云。

**范围**：五项行为已确认。F01–F04 共用的[五项技术决策](../../docs/tech-stack.md)已采纳。按故事增量实现，不初始化空工程，不改变 [F01](../001-issue-to-result/plan.md)、[F02](../002-provider-subscription/plan.md)、[F03](../003-task-control-recovery/plan.md) 已有实验的证据等级。

## Technical Context

| 维度 | 已采纳基线与待验证条件 |
|---|---|
| 语言与项目类型 | [ADR 001 已采纳](../../docs/adr/001-backend-runtime.md)：Engine 与 Runner 共用一个 Go 模块，基线为 Go 1.27.x。Windows 个人电脑和 Linux 自有云主机为首个目标组合。两种部署共用领域逻辑。 |
| 主要依赖 | Go 标准库进程、TLS、HTTP、SQL 与测试；候选 `modernc.org/sqlite`、`github.com/coder/websocket`。[ADR 004](../../docs/adr/004-agent-integration.md) 选用 Codex app-server 和 Claude Code 双向 stream-json，设备内受限工具桥优先验证 MCP stdio。Git 和原版客户端由用户在获准设备单独安装。 |
| 存储 | [ADR 002 已采纳](../../docs/adr/002-storage.md)。两种部署统一使用 Engine 所在主机本地磁盘的 SQLite + WAL，默认完整同步。仅活动 Engine 写权威账本。Runner 保存原操作记录。受限证据文件的期限按项目、全局、默认 30 天依次取值，过期或提前清理不影响基础记录。 |
| 传输与部署 | [ADR 003 已采纳](../../docs/adr/003-runner-transport.md)。本机默认走进程内通道，远端 Runner 主动连出 WSS 传输控制消息，通过独立 HTTPS 连接按需传输正文，均使用双向 TLS 认证。云端角色与本机工具分别选址，不复制源码工作区、凭据或会话目录。 |
| 控制入口 | [ADR 005 已采纳](../../docs/adr/005-frontend.md)。原对话交付，在 Engine 主机用 `sovra ctl` 直接操作。区分设备离线与 Engine 不可达；Runner 连接不授予管理权限。完整 Web 面板归 F07。 |
| 规模与时序 | 一个维护者、一个活动 Engine、首轮两台设备。普通名额按 1、2 测试，已有单人工唤醒额外最多 1。休眠额外等待 0 秒，意外断线按 29/30 秒及配置后 9/10 秒分界测试；不把模型耗时算作等待策略。 |
| 测试 | 按同一组契约运行 Go 隔离测试和单项试验，分别记录数据库提交、回环实收与执行端事实。真实客户端、平台、渠道和用量另行验收。 |

### 当前主测试拓扑

2026-12-20，后续按[Windows 与 WSL2 主测试方案](quickstart.md#windows-与-wsl2-主测试方案)准备实测：云端模式的受测 Engine 和获准角色位于 WSL2，Runner 及绑定工作区位于 Windows；全本地模式分别在两端验证。两个受测端使用各自的身份、证书和持久目录，仅一个活动 Engine 写权威账本，WSL2 不通过 Windows 挂载目录绕过 Runner 访问原工作区。

分别验证意外断链、有效离线通知后的接续、旧进程仍存活、明确独占进程停止和存储中断恢复。网络注入覆盖控制与正文链路，单路故障按原契约区分；计时以 Engine 确认的失联事实为准。记录实际中断效果和恢复证据，进程退出不证明介质掉电，虚拟设备停止也不自动证明未同步写入丢失。

该拓扑可推进同机真实运行与故障注入，原版客户端仍须逐机逐角色准入。真实休眠事件产生与送达、独立云主机的使用条件和运行结果单独核实；原任务的编号、直接依赖和全部判据保持。当前只有方案确认，无新增通过记录。

## Constitution Check

后续按[宪法 1.2.0](../../.specify/memory/constitution.md)和[生产索引](../../docs/mvp-delivery.md#隔离开发批次)组批。按配对、离线接续、工作区绑定、证据保留、重连对账、手动切回和部署验证分批。回环结果与真实双机验收分开记录。每项保留原依赖和验收要求，批末共用[双端全量回归](../../docs/mvp-delivery.md#分层验证)。

设计前以[项目宪法](../../.specify/memory/constitution.md)六项原则为门槛，设计后逐项复核。**设计通过，真实验收未通过；无原则豁免。**

| 原则 | 设计前门槛 | 设计后核对与尚缺证据 |
|---|---|---|
| I 用户结果 | 以三条 P0 旅程交付 | 见下表，不能由连接成功或接口完成替代。 |
| II 订阅与费用 | 两角色独立、默认无付费回退 | 逐机逐角色核权，外部改选不影响旧单。云端许可、实际用量和严格预算能力待验证。 |
| III 控制权 | 旧尝试、重复事件和失效规则不能授予执行权 | 交接和撤权以条件提交仲裁；实际出口不能证明顺序时保持禁用。 |
| IV 统一答复 | Worker 只提交事实，原对话区分已收、已做、已验证 | 证据按权限和版本读取；真实渠道回执与受众待验。 |
| V 工作事实 | 一份权威工作区、一个有效执行者，未知不重发 | 独立原调用记录与冲突保护；工作区身份及进程树须在两台设备证明。 |
| VI 可复现 | 分开记录文档、实验与端到端证据 | [研究](research.md)记录顺序反例；[验证指南](quickstart.md)列出真实验收条件。 |

## Phase 0：研究与决策

[调研记录](research.md)说明选择、备选及证据不足时的行为；[五项技术决策](../../docs/tech-stack.md)比较运行时、持久化、传输、客户端和控制界面。优先验证会推翻选型的假设：客户端接入许可及原生订阅归属、跨机撤权和原操作核对、两端构建及工具隔离。禁止以另一套模拟系统填补真实证据。

## Phase 1：设计与独立验收

| 用户旅程 | 规格追踪 | 独立可验的结果 |
|---|---|---|
| US-004 · 合盖后接单与追问 | FR-001、FR-002、FR-003、FR-007、FR-009 → SC-001、SC-002、SC-003；AC-03、AC-04 | 在接单判断中途、领取前及短暂断线分别切断连接。一个决定生效，云端能解释已有日志，等待本机不阻塞其他工单。 |
| US-019 · 验证本机未提交改动 | FR-001、FR-003、FR-004、FR-005、FR-006 → SC-003、SC-004、SC-005；AC-02、AC-04 | 云端各角色四种搭配，读取和测试原工作区；对照副本未改，默认位置与显式指定可区分。 |
| US-020 · 断线不破坏文件或重复提交 | FR-006、FR-007、FR-008、FR-009、FR-010 → SC-005、SC-006、SC-007、SC-008；AC-05 | 旧操作未核清前无冲突写入。重连不切回，手动切回不重放；证据到期不再可读。PR 已建、未建和未知分别核对。 |

## Project Structure

### Documentation

- `docs/tech-stack.md`、`docs/system-architecture.md`、`docs/adr/`：共享选型、进程职责和五份可独立替换的决策记录。
- `specs/004-local-cloud-continuity/`：[规格](spec.md)、[清单](checklists/requirements.md)、本计划、[研究](research.md)、[数据模型](data-model.md)、[Runner 契约](contracts/runner.md)、[时序样例](contracts/handoff-cases.json)及[验证指南](quickstart.md)。[生产任务](tasks.md)按三条旅程区分隔离验证与真实联验。

### ADR 002 单项试验

用 [spikes/sqlite_stop/test_stop.py](../../spikes/sqlite_stop/test_stop.py) 隔离验证 US-005、US-020 的一个假设。保持历史读取或另一笔写事务，检查停止能否提交、旧代次能否再次登记动作。再让写进程在提交前后分别退出，重新打开临时库核对撤权和待办。该文件只测 SQLite，避免引入会话、网络和调度器对锁行为的干扰。结果见[验证指南](quickstart.md)，不计为 SC-007 通过。

### ADR 003 单项试验

用 [spikes/runner_transport/test_backpressure.ps1](../../spikes/runner_transport/test_backpressure.ps1) 验证 US-005、US-007、US-020 涉及的消息排队风险。PowerShell 7 自带的 .NET WebSocket 只用于观察本机消息顺序，不引入生产依赖。

1. 暂停接收正文，分别模拟上传日志和下载差异，定位与正文争用同一写者的是停止通知还是回执。
2. 对照单条 4 MiB 消息与多条独立的 64 KiB 消息。仅在确实观测到写入未完成时，检查分开连接后能否先完成停止往返，再恢复正文读取。
3. 按 [Runner 契约](contracts/runner.md)检查连接换代、正文许可与原操作的关系。SC-005 至 SC-007 仍需在实际传输与执行端验证受限读取、原操作和撤权顺序。

### 生产代码（按 ADR 规划，随任务逐步建立）

```text
cmd/sovra/                 # 统一入口，选择 local / engine / runner / ctl
internal/
  domain/                  # 工单、授权、代次、状态转换；不依赖网络或客户端
  engine/                  # 评估、调度、接续计时、控制和待发动作
  store/                   # Engine 事务、迁移、恢复与证据清理
  protocol/                # 与语言无关的消息契约、进程内和远程连接
  runner/                  # 设备能力、本机操作记录、工作区校验和平台监督
  provider/                # 角色绑定、费用检查、Codex 与 Claude Code 适配
  source/github/           # Issue 接收、补收、原交付核对
  control/                 # 维护者查询与控制入口，不直写数据库
tests/contract/            # 跨部署契约与离线时序
tests/integration/         # 默认隔离，真实客户端及真实写入另行授权
```

单元测试与 Go 包同目录。领域逻辑与外部适配器分离，防止客户端或连接状态决定授权。只在实际交付故事时创建所需目录，不建空项目骨架，不引用实验包。客户端声明检查归属 [F02](../002-provider-subscription/plan.md#project-structure)，直接入口的身份与回执试验归属 [F03](../003-task-control-recovery/plan.md#project-structure)，均不能代替云端许可或跨机实测。

### B10 消息与设备连接

`internal/protocol/envelope.go` 按消息方向、主版本和动作核对完整解压流。用 `tests/contract/envelope_test.go` 直接读取三份契约样例，防止文档和实际入口分离。

`internal/protocol/trust.go` 复核两路 mTLS 身份，`internal/store/device.go` 和迁移 031 保存指纹、信任版本及范围。私钥由原宿主持有。`trust_test.go` 用 `internal/protocol/testcert/` 的临时证书核在途连接。三组旧库升级测试共用 `internal/store/testschema/` 还原新增表之前的结构，目标版本由测试独立声明。

`internal/protocol/control.go` 使用 Go 标准库处理 WSS 文本消息、分片和串行写入，不协商压缩扩展，候选库仍可另评。`internal/store/connection.go` 和迁移 032 在同一账本持久换代、分方向登记与审计冲突。`control_test.go` 覆盖帧与下行边界，`tests/contract/register_test.go` 在回环实测换代和提交失败。设备连接不授予人工管理或派工权。

### B11 合盖与接续

`internal/engine/deployment.go` 复用 F01 的逐页补收。设备通过 `internal/runner/presence.go` 停止领取并通知，`internal/store/presence.go` 只看 B10 当前控制代次。由 `tests/integration/wake_test.go` 对照本机唤醒与云端失联。

`internal/engine/deadline.go` 接收 Engine 的确认时刻与宽限配置，`internal/store/loss.go` 和迁移 033 保存一次失联及各角色的候选决定。用 `tests/contract/handoff_test.go` 逐行回放契约。

`internal/engine/continue.go` 与 `internal/store/continue.go` 在迁移 034 的角色记录上复用 Eval、Assignment、输入游标和原绑定。失联时限制原评估、Worker、常规恢复和模型出口，按原单串行交接。由 `tests/integration/continuation_test.go` 验旧决定、缺路径、重启和回滚。两次迁移同步维护 `internal/store/testschema/legacy.go`。

`internal/engine/wait_device.go` 复用获准的交接目录。由 `internal/store/wait_device.go` 联结交接决定与 F03 原调用，按设备、版本和当前指令领取。用 `tests/integration/wait_device_test.go` 核对两单名额、历史解释及原单结果。

### B12 角色位置与原工作区

`internal/engine/placement.go` 分别为 Router、Worker 排列候选位置，单独查询工具能力。`internal/store/placement.go` 在登记事务核对当前尝试、改选、设备能力、登录和名额，复用 `internal/store/continue.go` 的订阅检查与迁移 034。由 `tests/integration/placement_test.go` 对照四种客户端搭配、重连及费用边界。

`internal/runner/binding.go` 在 F01 目录上复用 F03 内容复核。`internal/store/workspace_writer.go` 和迁移 035 以原绑定为键保存设备、身份摘要、内容基线与写代次。`internal/store/placement.go` 查询工具时排除异机，`internal/store/worker.go` 和 `internal/runner/workspace.go` 在本机交付与替换文件时复核。旧库夹具见 `internal/store/testschema/legacy.go`。由 `internal/runner/binding_test.go`、`internal/store/workspace_writer_test.go`、`tests/integration/placement_writer_test.go` 分别验证写入交错、升级回滚和同单两种位置。

### B13 受限正文与证据清理

`internal/protocol/transfer.go` 复用 `trust.go` 的双向 TLS，上传和下载由 Runner 新建 HTTPS 请求。`internal/store/device.go` 保留握手时间，`internal/store/transfer.go` 在控制连接锁与短事务内核代次、当前授权、指令、有效期和发布状态。迁移 036 不放正文。用 `tests/contract/transfer_test.go` 验回环双路，`internal/store/transfer_test.go` 验时间和迁移。各项增量更新 `internal/store/testschema/legacy.go`，旧版工作区测试也从对应版本开始。

`internal/engine/cloud_evidence.go` 复用 `handoff.go` 的片段分类和来源递归检查，额外核对受众、范围和完整目标。`internal/store/cloud_evidence.go` 将已发布上传的净化正文分单存入受保护目录，迁移 037 仅记引用和校验信息。`internal/store/transfer.go` 在每次下载检查中复核来源。用 `tests/integration/evidence_test.go` 联验网络、磁盘、答复和撤权，`internal/store/cloud_evidence_test.go` 核升级及回滚。

`internal/store/retention.go` 与迁移 038 在工单首次结束时按项目、全局或默认规则固定正文期限。修订可追溯，重开不重置旧期限。`internal/store/cloud_evidence.go` 在交接前拒绝过期正文，`internal/store/open.go` 启动回收和定时清理，`internal/store/restore.go` 从同源活动库逐项核对清理事实。用 `internal/store/retention_test.go` 验时钟边界与升级回滚，`tests/integration/retention_test.go` 验结束、重开、删除失败、重试、旧备份和交付物保留。

### F04:T012 原设备工具路由

`internal/engine/tool_route.go` 把工具桥的原意图交给 `internal/runner/remote_tool.go`，云端 stdio 会话只持有工作区引用。`internal/store/remote_tool.go` 复用 F01 原调用和 F04 写代次，在原设备领取和实际替换前复核。`internal/runner/bridge.go` 与 `session.go` 支持远程工具能力，不要求会话目录装入项目。`report.go` 通过原工具端复核版本后沿用原补丁交付。

用 `tests/integration/dirty_workspace_test.go` 将本机未提交的 `rule.json` 设为必要只读依赖，核两个干净对照、云端 cwd、工具机无模型登录、离线等待、三投一次、人工修改和原对话补丁。该受信工具服务在隔离环境内调用同一 Engine，双机传输装配仍归后续任务。

### F04:T013 重连先同步，再核原调用

`internal/store/reconnect.go` 与迁移 039 保存每代连接的控制快照和逐调用核对结果，`worker.go` 在最后操作事务复查同步引用。`internal/runner/reconcile.go` 在原设备的私有独占目录独立记录原调用、内容指纹、运行归属和结果摘要。`internal/engine/reconnect.go` 先同步控制与当前指令，再查询该记录，核清后才完成同步屏障；不重建角色或恢复暂停。旧进程消失和丢记录均保持未知。

`internal/store/recover.go` 允许精确原终态幂等补记；`intent.go` 将待执行的远程意图纳入定向取消。迁移同步更新 `internal/store/testschema/legacy.go`。`tests/integration/reconnect_test.go` 用无账号原进程验证写入半途、测试结束后回执丢失、各三次重连、同键异文、独立记录丢失、控制变动和进程退出。私有记录经过文件同步和替换，当前只证明隔离进程中断恢复，不证明目标设备掉电持久性。

### F04:T016 假服务 PR 与独立许可

`internal/source/github/pull.go` 按原交付、仓库、头/基分支、两端提交和完整交付标识查询所有状态。`internal/store/pull.go` 与迁移 040 保存唯一原交付意图、独立维护许可和回执；权限不从仓库读取、补丁或评论发布推导。复用 F01 工单锁、出口锁与意图先落账的顺序，确认未创建且当前仍获准才消费一次发送许可。普通客户端只有查询能力，不能直接创建。`comment.go` 在原交付回复附已核实链接，沿用一次回复键。

`tests/integration/pull_test.go` 仅以 TLS 回环假服务提供权威未创建证据，核已建、已关闭、空查、多义、错目标、迟到、撤权、许可重投和并发；`internal/store/pull_test.go` 核旧库升级与失败回滚。原始正文仍按 F01 当前访问权取数，无法读取时留待核对。真实 GitHub、推送和真实发布须另授权。

### F04:T014 指定会话切回

`internal/engine/switch_back.go` 只接受明确的原角色主键和受信本机观测，复用 F03 的人工管理身份。同步回调先准备最新上下文；旧本机会话不能证明完全一致时，只从已确认记录准备独立会话。两个回调都不执行模型、工具或交付。`internal/store/switch_back.go` 在连接锁与短事务中复核原授权、配置、输入送达与处理位置、进展和原调用，事务外准备上下文，最后按同一快照条件提交唯一新尝试。已知仍运行的原调用保留，未知不放行。其他角色、原工作区写权和原工具记录不变。

迁移 041 保存原请求、角色、前后代次、上下文摘要和原决定。已处理输入保持原消费记录，已送达未处理输入随同步上下文保留送达标记，不重新发送；重复请求只返回原决定与当前角色代次，不返回新的派发。`tests/integration/switch_back_test.go` 验两类无账号角色、手动三投、重建、并发、原测试进程、暂停/撤权、错误配置、未知及最终变动。`internal/store/switch_back_test.go` 验旧库升级、失败回滚及逐阶段 SQL 结构；`testschema/legacy.go` 同步逆向夹具，`open.go` 在失败时附迁移名，未改变迁移事务边界。

### F04:T018 同机管理与当前设置

`internal/control/continuity.go` 复用 F03 已核身份的单次本机入口，管理配对/撤销、角色位置、断线秒数、指定切回、保留天数及清理。维护者须同时匹配宿主登记和当前规则；工单控制许可、设备证书与请求正文均不能获得设置权。`continuity_cli.go` 解析 `sovra ctl continuity`，提交前显示请求号，状态与设置回执分别解码，不自动重发。`internal/local/local.go` 在同一受信本机入口注册这些路由；设备描述只来自可选 Go 宿主回调，全本地不创建云端会话。独立启动保持缺省关闭，双机启动归 T019。

`internal/store/continuity.go` 与迁移 042 将原意图、决定、预期修订和实际生效版本共同持久化，操作号与原工单控制、费用管理及指定切回共用冲突检查。配对先核对原请求，再解析当前设备描述；重复请求只返回原决定和当前状态，不复原旧设置、不撤销新连接。`device.go` 复用同一配对事务，撤销中止控制及正文两路。`retention.go` 的重试只删除已拒读的正文，不重新标记后来记录。旧库迁移沿用原切回回执，同号异义导致事务回滚，`testschema/legacy.go` 同步更新。

`engine/placement.go` 将每角色的位置偏好用于首次定位，已有有效尝试继续复用。`deadline.go` 在首次发现失联时读取秒数，原失联记录不延长；设置及 `store/loss.go` 均核纳秒期限范围。指定切回还须由宿主提供可信时钟、目标设备和会话准备能力；人工回执只含原决定与当前位置，详细上下文和派发许可留在受信宿主。状态在同一读快照按受众显示已分配位置、活动/非活动、原工作区和等待原因，缺资料明确受限，查询错误不伪造现状。

`internal/control/continuity_test.go` 核身份、受众、旧修订、同号异义、并发、重开回执与 CLI；`tests/integration/continuity_test.go` 核两类角色的指定切回、位置与失联设置、同机宿主、回环 TLS 双路撤销、清理失败和重试、旧切回记录升级及纳秒边界。全部只使用临时数据、无账号进程、临时证书与受控回环。

部署字段由当前入口的受信宿主补齐，不从 Worker 或其原配置推断；云端 Engine 将指定 Worker 切回本机后，部署仍为云端，Worker 位置单独显示本机。

### F04:T017 控制队列与未确认名额

`internal/protocol/queue.go` 在注册后建立持续读者、串行写者及独立的普通/控制登记者。每方向普通队列 32、控制队列 16，普通与控制未确认名额各 8；回执不再要求回执。普通回执使用普通空间并绕过等待名额的消息，不能耗控制回执空间或让双向名额互等。每连接至多记住 4096 个原消息指纹，满时明确拒绝新意图。普通满载不阻读，未确认消息仍须由原业务账本核对，不自动重发。正文沿用原独立 HTTPS 两名额池。

`control.go` 在注册回执写出后启动队列，受信宿主可取得当前连接；控制帧也交给同一串行写者。五秒写期限先断底层连接，避免 TLS 关闭等待当前写锁。`envelope.go` 严格核暂停、撤权、取消及核对的最小字段；`store/connection.go` 只登记原收发与业务回执，新增控制语法不授予执行权或自动执行动作，无新迁移。

`tests/integration/backpressure_test.go` 在 TLS 回环先复现旧同步回执阻读、普通满载和断线，使用独立无账号进程核撤权提交、实收、持久登记与实际退出四点，并在双向正文池满时完成控制往返。`internal/protocol/queue_test.go` 核双向未确认名额、回执互等、优先顺序、错回执、异文和断线。记录通道不占监听器接入名额，夹具错误和产品 TLS 期限反例分别留证。最终执行仍复用 F03/F04 的原授权、代次与未知保护；真实双机另验。

### F04:T019 本地与回环装配

`cmd/sovra/engine.go`、`runner.go` 解析各自的非敏感配置引用；默认没有 Host，合法配置也不能选择程序、替身、证书或维护者身份。`internal/local/deployment_config.go` 复用本地严格解析。`engine.go` 在受控回环注册 WSS 与独立正文入口，复用 `App`、唯一 `Store`、Scheduler、F02 原绑定与费用以及 F03 同机管理。Engine 只有工作区引用；受信宿主将原工具能力接入现有 `ToolRoute`，不创建第二份授权或工作区。

`internal/local/runner.go` 只以临时 mTLS 身份登记能力、持续读取并写原 `LocalJournal`，没有 Engine、调度器或模型启动器。`local.go` 在启动角色前用现有 `PlaceRole` 登记宿主自身的位置（generation 0），复用 Worker 原尝试和逻辑会话，客户端会话仍独立。状态明确显示实际分配设备及等待原因。

`protocol/tool.go` 将完整原调用指纹放入可选 `request_ref`。`store/tool_control.go` 只提交首次传输意图，确认后才由 `wireTool` 进入原工具端；未知、换连接或换消息号均不重发。持久回执不是执行或退出事实。`runner/control.go` 保存认证连接的原消息与业务关联，最后执行继续核原设备、授权、内容和写权。

`tests/integration/deployment_test.go` 核四种角色搭配、三投一次、原设备五次工具收件、位置、缺设备、角色失败和唯一 Engine；`tests/contract/parity_test.go` 用独立无账号进程核本地/回环原键及完成、未知、撤权后的实收次数，另核三次重连和并发首发。只用临时数据、证书、进程和隔离仓库，不能外推为真实双机验收。

### F04:T020 最终接收与撤权交错

`tests/integration/final_boundary_test.go` 使用独立无账号进程，只在实际执行后记录原模型请求、工具调用或回复键，不去重。三个断点分别为保存意图后、最终核权后尚未执行、已执行未回执；本地/回环工作区与渠道、两种模型输入协议各自验证。工作区复用原 `DispatchLocal` 和 `ReplaceWorkspace`，模型复用 F02 准备/费用/发送，渠道复用原 `Delivery`。改令留在原单，未知继续阻止冲突写入，停止及重开不能重新交接。

`internal/store/synthetic_pipe.go` 为已有模型替身增加固定无账号管道，显式 Go 宿主提供已创建的管道文件；没有程序、地址、后台队列或自由回调。原准备和最终核权仍在 `SendModel`，完整原键、文本指纹和接收时刻由独立进程回执核对。首次交接后不能更换接收端；取消或三秒超时关闭原管道。未知保持原发送意图及预算占用，不记成未发送，不自动重试。`internal/runner/model_exit.go` 只暴露这项明确的合成能力，生产配置和默认装配均不提供它。

另核正常回执、错键回执、期限实效、合成费用占用及后到撤权的唯一提交顺序。隔离回环、同步接收和当前原工具能力不是对真实双机或客户端的准入结论。

整批回归遇到 WSL 墙钟回拨时，`internal/store/charge_test.go` 的原停止/恢复/迟到费用旅程改用 `synctest` 稳定合成时序；原授权、恢复库拒写、预留和实际费用断言保留。新增受控反例验证倒序费用变更仍被生产领域检查拒绝，等时或按序撤销生效。此项只稳定本批必做回归，不修改生产费用或时钟策略，不宣称修复 WSL 回拨。

### F04:T025 四点顺序与相同时间采样

A01 的 F01:T030 全量回归实证旧 `TestB16BackpressureStopFourPoints` 在 Windows 误拒四点记录：撤权提交和控制送达具有已有通道顺序，单调采样与墙钟却相同。独立诊断确认明确排序的通道观察也可取得相同单调值，不据此宣称宿主时钟已经修复。按[跨阶段验收](../../docs/mvp-delivery.md#跨阶段验收)新增 T025，直接依赖原 T017，不依赖尚未完成的真实门槛。

仅修正 `backpressure_test.go` 的验证判据。四点在同一短互斥区分配连续序号并发布原采样，核四个原名称、唯一连续序号、完整点数及单调不倒退；相邻采样相同以独立顺序证据判断。原撤权提交、固定控制发送、独立接收登记、原 `Wait` 退出和零新增执行断言保持，不加入延迟或假时钟。确定性反例覆盖错序、重复、缺点、多点、缺号与倒退，原接收旅程另做双端实测。

Windows 与 WSL 使用已核离线工具链、独立临时根与缓存，实际 Linux 进程按既有 F03 验证要求进入本项专属委派用户 scope。与 T030 冻结同一最终代码完成双端普通/race 全量和工具检查；T025 的暂存树单独导出，核直接前置上的构建及背压/顺序旅程，独立提交。记录见[修复验证](quickstart.md#f04t025-四点顺序与相同时间采样)，不改变生产代码、系统权限或真实 T021–T024 的状态。

### F04 接续顺序与验收归属 · 2026-12-13 复核

1. **US-004**：`cmd/sovra/` 增加 engine / runner 两种启动方式；`internal/protocol/` 在 F01 进程内契约外实现远程连接、设备认证和持久回执；`internal/engine/` 按角色仲裁接续，`internal/store/` 记录连接代次与失联期限。复用 F01 补收、F02 原绑定与 F03 调度，不在 Runner 重建 Engine。
2. **US-019**：`internal/runner/` 将工具路由到原设备，沿用 F01 工作区身份和 F03 写前复核。`internal/protocol/` 独立传输正文，`internal/store/` 管理云端证据期限。`internal/control/` 复用 F03 的人工入口，增加配对、位置选择、断线等待、手动切回和证据管理。设备认证不是人工或费用授权。
3. **US-020**：`internal/engine/` 先同步控制再按原操作核对，`internal/source/github/` 仅扩展单独获准的 PR 查询与发布核对，不复制 F01 的交付队列。`tests/contract/` 复用 12 组时序并比较本地与远程语义；包内 `*_test.go` 检查消息和状态，`tests/integration/` 注入断线及背压，另验 Windows / Linux、双机真实工作区、清理和 PR。真实双向认证及无害出口撤权验证先于跨机写入，AC-02 至 AC-05 各按[验证指南](quickstart.md)取证。

**衔接**：F01 持有单模块、权威库与本机操作基础，F02、F03、F04 分别追加自己的迁移和适配文件，不并行修改同一入口或迁移号。协议、存储和进程测试可先用本机替身；双机生产组合复用同一授权、尝试和预算，不能用独立测试夹具绕开任一项。候选库、消息大小及期限快照按契约做验证，不把候选实现变成新的产品承诺。
