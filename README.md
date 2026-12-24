# Sovra Agent

B17 的 [受信启动](specs/002-provider-subscription/quickstart.md#f02t042-受信启动与早退诊断)、[角色与工具桥](specs/002-provider-subscription/quickstart.md#f02t043-角色与工具桥绑定)及[身份与业务出口](specs/002-provider-subscription/quickstart.md#f02t044-身份检查和业务出口分离)共用原句柄与权威账本。检查零模型，业务在最终接收处核权，未知保持占用。[B18 的 Linux 原生实现](specs/002-provider-subscription/quickstart.md#f02t045-linux-受限启动器)已完成合成旅程验证；B19 的 [Windows 原生路径](specs/002-provider-subscription/quickstart.md#f02t046-windows-受限启动器)已通过双端同版 L3 隔离验证，随 F02:T046 独立提交核销。默认 WSL 历史缺陷及逐机真实准入仍未完成。

把开发任务交给一个能持续跟进的 Agent。用户在原对话下达、追问或撤回请求；每件工作有独立授权与工作区。目标是在个人电脑和自有云主机上用自己的 Codex 或 Claude Code 订阅完成这些工作。

**当前进度：F01:T016–T029 已在 Windows 和 WSL Linux 验证首条 Go 隔离旅程、旧快照保护、GitHub 本机假服务收发及 B09 本机装配。F03:T026 部分专项已通过，真实验收按[批次](docs/mvp-delivery.md#真实验收批次)推进。** MVP 后端统一用 Go，两种部署都采用 [SQLite + WAL](docs/adr/002-storage.md)，[跨机通信](docs/adr/003-runner-transport.md)采用 WSS 控制消息与独立 HTTPS 正文传输。[客户端接口](docs/adr/004-agent-integration.md)选用 Codex app-server 和 Claude Code 双向 stream-json。[控制入口](docs/adr/005-frontend.md)先采用原对话和 Engine 所在主机的 CLI，V1 提供可操作的 Web 面板。CLI 已接入隔离管理通道，独立启动时保持关闭。面板尚未实现。

F02:T023–T026 已通过两端[只读配置检查](specs/002-provider-subscription/quickstart.md#go-只读配置检查)、[初始绑定](specs/002-provider-subscription/quickstart.md#go-初始配置绑定)、[获准设备观测](specs/002-provider-subscription/quickstart.md#go-获准设备配置观测)和[原请求用量核对](specs/002-provider-subscription/quickstart.md#go-原请求用量核对)的隔离验证。Runner 只读取显式登记的脱敏元数据文件，按原配置 ID、修订和设备核对；读取失败不降低选择层，未知不由预期补齐。两设备、四种客户端搭配及外部 A/角色 B/任务 C 并行不串用，事件转工单、重投和重启保留原账本绑定。用量按原工作、角色、业务操作及当时绑定追加，分别核对发送事实、业务结果、来源和结算；重复持久去重，矛盾保留历史并冻结原角色路径，池级证据不猜账户或单请求金额。`go test -count=1 -v -run 'TestReconcile|TestUsage|TestManaged|TestObserve|TestSelection|TestBinding' ./internal/provider ./internal/runner ./internal/store ./tests/integration` 可复现。核对不产生发送许可；真实身份、管理工具隔离、真实用量和模型会话仍待分别验证。

F02:T027 已通过两端 [Codex app-server 协议隔离验证](specs/002-provider-subscription/quickstart.md#go-codex-app-server-协议)。显式注入双向流，按原工作、角色、绑定和请求保存协议检查点；改令关联原线程与 expectedTurnId，送达不明先核对，不重发或另建会话重跑。审批不自动批准，轮次终态、输入回执和 token 统计不充当业务、工具退出或用量证据。`go test -count=1 -v -run '^TestCodex' ./internal/provider ./internal/store ./tests/integration` 可复现。没有真实客户端启动或最终模型发送装配。

F02:T028 已通过两端 [Claude 双向协议隔离验证](specs/002-provider-subscription/quickstart.md#go-claude-双向-stream-json-协议)。支持基线是公开核对的 2.1.337 文本协议，传输由受信端显式注入，恢复描述明确指定原 session ID。原输入 UUID、工作和内容指纹先持久保存，unknown 不重发，回显不推进已读。权限只接受明确否定，结果、工具声明和客户端累计用量分别记录，不分摊或结算。`go test -count=1 -v -run '^TestClaude' ./internal/provider ./internal/store ./tests/integration` 可复现。迁移为 001–012，停止、原冻结和恢复库保护仍有效；该阶段止于协议与检查点，受控进程和工具桥见 T029。

F02:T029 已通过 Windows/WSL 的[独立角色进程与受限 MCP stdio 桥验证](specs/002-provider-subscription/quickstart.md#go-独立角色进程与受限-mcp-stdio-桥)。角色使用私有独占目录，客户端与 MCP 分属两套有界管道；桥只登记原操作，受信 Runner 另经原 Worker/Workspace 核权执行。同账本多工作、两角色、背压、篡改、停止/冻结、迟到事实和原输入 unknown 已用无账号测试进程验证，未批准工具动作零次。`go test -count=1 -v -run '^TestBridge|^TestSession' ./internal/runner ./tests/integration` 可复现。真实客户端启动器仍默认禁用，不证明原版客户端沙箱、订阅或费用。

F02:T030 已通过双端[显式费用许可与预算规则验证](specs/002-provider-subscription/quickstart.md#go-显式费用许可与预算规则修订)。受信维护者可创建、收窄或撤销完整路径与角色/项目/用途范围，两张原工单复用同一许可；重投、旧修订和重启不能复活旧授权。预算按配置修订，设置金额默认严格，仅提醒须本次主动选择。迁移 013 在原 Store 原子保存当前记录、脱敏历史和共同操作去重；规则不重置用量，费用检查不提供模型发送能力。`go test -count=1 -v -run '^TestPaidGrant|^TestBudgetPolicy|^TestManagementIdentity|^TestGrantManagement' ./internal/provider ./internal/store ./tests/integration` 可复现。真实费用与管理通道仍待验证。

F02:T031 已通过 Windows 和 WSL 的[预算判定与硬限额隔离验证](specs/002-provider-subscription/quickstart.md#go-预算判定与硬限额)。严格模式核对整次费用上界或同范围强制限额，证据不足或额度耗尽时暂停。仅提醒模式区分已达阈值与金额未知，同批重投不重复提醒。`go test -count=1 -v -run '^TestBudget' ./tests/contract` 可复现原 16 例和追加反例。判定只给出建议预留值。

F02:T032 在同一 SQLite 账本实现[按配置原子预留与跨期结算](specs/002-provider-subscription/quickstart.md#go-原子预留与跨期结算)。余额 300 时，两个角色并发各申请 200 只通过一笔。未知占用跨重启保留，迟到实付归原窗口，超界保留全额并冻结原路径。`go test -count=1 -v -timeout=90s -run '^TestCharge' ./internal/store` 可复现。该阶段仅用合成发送证据。

F02:T033 实现[模型请求准备](specs/002-provider-subscription/quickstart.md#go-模型请求准备)。接单前按当前 Policy 核对评估，接单后按原 Mandate 核对工单。原请求查重、路径检查和费用预留在同一事务完成。失联保留原工作，订阅失效不启用 API。运行 `go test -count=1 -v -timeout=90s -run '^TestPrepare' ./internal/engine` 复现。准备阶段发送零次。

F02:T034 的[模型出口](specs/002-provider-subscription/quickstart.md#go-模型出口)先记录意图，交接时复核正文、执行权、路由和额度。停止或撤销先提交时，合成接收方收不到请求。回执丢失保留占用，确认未发后才可重新准备。运行 `go test -count=1 -v -timeout=90s -run '^TestModelExit' ./tests/integration` 复现。真实客户端和费用尚未验收。

F02:T035 完成[指定角色按修订改选](specs/002-provider-subscription/quickstart.md#go-指定角色改选)。先持久冻结原出口，核对在途操作和目标权限后只追加指定工作/角色的新修订。甲保留 A、乙继承 B；旧准备与会话的新动作失效，迟到费用归旧修订，切换失败保持暂停。运行 `go test -count=1 -v -timeout=120s -run '^TestSwitch' ./tests/integration` 复现。Windows 与 WSL 的专项、回归、vet、全量普通和 race 及六套 Python 已通过，仅验收隔离合成出口。

F03:T038 提供[同机管理身份核验](specs/003-task-control-recovery/quickstart.md#b03-同机管理身份)。Windows 管道和 Linux 私有套接字只接受受信宿主装配的双向验证，默认没有管理监听器。`go test -race -count=1 -run TestIdentity ./internal/control` 可复查隔离反例。CLI 与真实管理身份仍待联验。

F03:T040–T043 的[单工单暂停与恢复](specs/003-task-control-recovery/quickstart.md#b04-暂停人工修改与重启)已通过 Windows 和 WSL 隔离验证。受控 JSON 工作区按版本复核，原会话、工具和渠道按原标识对账。可运行 `go test -race -count=1 -run TestRecoveryJourney ./tests/integration`。真实客户端、跨机和渠道仍待授权。

F03:T044 在[一次一问的隔离路径](specs/003-task-control-recovery/quickstart.md#b05-必要时只问一件事)按后续请求确认，直接查询已提交事实，不派工；问题按原回复键核对送达。临时故障最多静默重试三次，受阻后分别复核人工输入、维护者重试和原调用新事实。运行 `go test -race -count=1 -run TestAttention ./internal/engine ./internal/store` 复现。真实身份、客户端与渠道仍未验收。

F03:T045 在同一账本按已保存正文处理明确控制语法：目标唯一且有权的“停一下”原子提交暂停和唯一问题；取消、恢复和永久停止分别核权。运行 `go test -race -v -count=1 -run '^TestControlContract|^TestIntent' ./tests/contract` 重放全部 17 例与风险场景，核对状态顺序和实际收件。任意自然语言、真实身份、渠道与 CLI 装配仍未验收。

F03:T046 的[规则切版验证](specs/003-task-control-recovery/quickstart.md#b06-规则切版与正常结单)覆盖在途接单和叫停。运行 `go test -race -v -count=1 -run "^TestB06Policy" ./internal/engine` 可检查连续切版、受影响工单的说明与原回执核对。

F03:T047 复核正常结单的原授权。运行 `go test -race -v -count=1 -run "^TestB06Reopen" ./tests/integration` 可检查重开评审只跟踪、人工追问接续、失效撤权和混合指令。真实身份、客户端和渠道仍待授权。

F02:T038 从同一入口提供[供应商管理](specs/002-provider-subscription/quickstart.md#b03-供应商管理)。维护者可核对配置和用量、指定角色偏好与单项配置、改选并管理费用许可和预算。工单权限不授予管理或查看权。运行 `go test -race -count=1 -run TestProvider ./internal/control` 复现，无需账号。

F02:T037 在原请求上复核角色绑定和输入位置。运行 `go test -race -v -count=1 -run "^TestB07Provider" ./tests/integration` 可检查[三次投递、恢复与停止](specs/002-provider-subscription/quickstart.md#b07-原配置恢复)。

F02:T039 用无账号进程回放 Codex 和 Claude 两种协议。运行 `go test -race -v -count=1 -run "^TestB07Role" ./tests/integration ./internal/store` 可检查[角色接续与用量核对](specs/002-provider-subscription/quickstart.md#b07-双角色接续)。真实客户端启动器仍禁用。[B17–B19](docs/mvp-delivery.md#客户端启动器开发与准入)安排共用启动、工具桥与出口控制，再分别交付 Linux 和 Windows 实现。真实准入仍按 F02:T040 逐设备、逐角色核验。

F02:T036 已通过[目标限定结构化交接](specs/002-provider-subscription/quickstart.md#go-目标限定结构化交接)的双端隔离验证。切换供应商时只给出获准的摘要与引用，展开时重新核权，原测试按原 ID 跟踪。运行 `go test -count=1 -v -timeout=180s -run '^TestHandoff' ./internal/engine` 复现。另见[许可生效边界修复与历史故障记录](specs/002-provider-subscription/quickstart.md#t036-费用许可时刻回归)。真实账号、费用和跨机尚未验收。

`go test -count=1 -v -run TestIssueRestart ./tests/integration` 可复现一次委托：受控 Issue 接单、唯一 Worker 在临时 Git 仓库修改并验证配置、Router 确认与交付。服务分别在发送前和已收未记回执时退出，重启后独立收件端只收到一份补丁；同基准副本应用后由失败变通过。这条重启用例的来源、模型与渠道只在测试里注入。[复现条件与证据](specs/001-issue-to-result/quickstart.md#go-首条旅程)。

`go test -count=1 -v -run 'TestRestore|TestGitHub' ./tests/integration` 可复现[旧快照隔离](specs/001-issue-to-result/quickstart.md#go-旧快照恢复保护)和[只读补收、授权评论与丢回执核对](specs/001-issue-to-result/quickstart.md#go-github-隔离验证)。后者只访问测试启动的本机 HTTPS 服务，不使用账号或真实仓库。

以下是独立的 Python 演练：F01 通过固定 Issue 和模拟收件箱演示真实 Git 补丁的验证与取回。F02 用合成配置演示任务切换、费用许可、预算竞争和断线恢复。F03 用两张工单演示改令、暂停、人工修改、重启恢复与永久撤权。已检查本机两款客户端的接口声明，尚未接入真实模型会话、GitHub、CC Switch 或 Magpie，不是可部署的 Agent。

F03:T048 已验证[满载时的本机控制和回执](specs/003-task-control-recovery/quickstart.md#b08-本机控制)。命令行不接受自报身份或凭据。

F03:T049 已用[两种入口和三个接收端](specs/003-task-control-recovery/quickstart.md#b08-撤权与三个出口)核对撤权顺序。普通网络渠道没有同步收件能力，不能通过交付入口发送。真实写入、模型和渠道仍待授权验证。

F03:T026 已获准并完成[无账号 Windows/WSL 专项与共同验证](specs/003-task-control-recovery/quickstart.md#f03t026-无账号系统边界联验)：用受限自建进程核人工材料隔离、原父子退出、锁与提交故障，以及两入口和三个独立接收端的撤权顺序。实际 Wait、通知与收件分别取证，未知不重放；批末回归和提交状态见同节。后续 [Windows 与 WSL 同机人工管理专项](specs/003-task-control-recovery/quickstart.md#f03t026-双端人工管理专项补录)已通过。T026 全项仍未勾选，见[完成条件](docs/mvp-delivery.md#f03t026-完成条件)。真实原对话、客户端、渠道及自有云按路径另验。

F01:T029 的[本机装配](specs/001-issue-to-result/quickstart.md#b09-本机装配)把受信来源、两角色、本地 Runner、原对话与 CLI 接到同一 Engine 账本。`go test -p 1 -race -count=1 -v -run '^TestB09|^TestIdentity' ./...` 可复现四种搭配、身份拒绝、撤权和失败时的实际接收。配置只选择已登记的非敏感引用；`sovra local --config <文件>` 的独立程序没有已放行的身份、真实启动器或外部出口，保持禁用。原对话能在 Worker 等待期间处理停止，正常结单仍可撤回原授权，重开不重新发送已取消回复。

F02:T045 的 [Linux 受限启动器](specs/002-provider-subscription/quickstart.md#f02t045-linux-受限启动器)由受信宿主固定镜像、配置及原角色和桥，使用独立名称空间、原 pidfd 和线程级限制。`cmd/sovra-launcher/` 提供固定协调入口，`internal/local/` 分开装配检查与生产用途；普通配置没有选择程序或准入开关。B18 在 WSL2 验证合成角色、合法桥接及越权拒绝，真实原版、身份及出口仍按 F02:T040 核准。

F02:T046 的 [Windows 受限启动器](specs/002-provider-subscription/quickstart.md#f02t046-windows-受限启动器)由受信宿主固定 PE 镜像、原角色与桥，以独占应用配置、Job、精确目录/桌面权限和原管道约束运行。`internal/local/` 分开检查与生产装配，原令牌、实际镜像及原退出由父端核实，缺准入能力不开放业务。合成 Worker 经原桥只交付一次，Router、撤权、错身份和网络旁路分别拒绝；Windows race 核父端，同源码普通合成目标保留完整系统策略。默认 WSL 历史缺陷与 B18 放行阻断仍保留，真实客户端、账号和出口继续按 T040 核准。

## 从哪里开始

| 你想了解什么 | 入口 |
|---|---|
| 如何换窗口继续开发 | 在同一工作区的新会话里说“继续”或“继续开发”即可[接续](docs/development-handoff.md#简短续接)。也可按本机 `.sovra/next-prompt.txt` 的[模型建议](docs/development-handoff.md#新窗口模型推荐)手动选模型并粘贴完整委托。若只待授权或决定，在当前窗口答复即可。 |
| 下一步从哪里开发、哪些任务要先授权 | [隔离开发 B01–B19](docs/mvp-delivery.md#隔离开发批次)与[真实验收 A01–A07](docs/mvp-delivery.md#真实验收批次)均默认一轮一批。按功能清单和直接依赖选项，真实操作逐项核权，[有效授权跨窗口继承](docs/development-handoff.md#授权续接)，只问缺口。按[验证和提交约定](docs/mvp-delivery.md#任务提交)逐项交付，批末交接一次。 |
| 哪些需求优先、MVP 包含哪些用户旅程 | [用户故事地图与发布门槛](docs/user-story-map.md) · MVP 从 GitHub Issue 开始。V1 计划支持飞书与 PR 跨渠道追问、图片和附件、账号关联及按规则主动调查群内报错 |
| 什么设计不能为了实现方便而改变 | [项目宪法](.specify/memory/constitution.md) · [开发约定](AGENTS.md) |
| 组件职责、双部署和第一版验收 | [架构与需求](orca-claude-codex-architecture.md)（第 1–10 节） |
| 为什么选 Go、SQLite 和 WSS，客户端与控制入口如何分工 | [技术选型与五份决策记录](docs/tech-stack.md) · [生产架构提案](docs/system-architecture.md) |
| 第一条 Issue 怎样变成一份可取回的结果 | [F01 规格](specs/001-issue-to-result/spec.md) · [计划](specs/001-issue-to-result/plan.md) · [任务](specs/001-issue-to-result/tasks.md) |
| 如何复现、哪些证据还缺 | [离线演练与限制](specs/001-issue-to-result/quickstart.md) |
| 如何核对 CC Switch 或 Magpie 管理的订阅和供应商 | [F02 规格](specs/002-provider-subscription/spec.md) · [计划](specs/002-provider-subscription/plan.md) · [调研](specs/002-provider-subscription/research.md) · [任务](specs/002-provider-subscription/tasks.md) · [验证指南](specs/002-provider-subscription/quickstart.md) |
| 如何暂停、改令、停止整单或在重启后接续 | [F03 规格](specs/003-task-control-recovery/spec.md) · [计划](specs/003-task-control-recovery/plan.md) · [调研](specs/003-task-control-recovery/research.md) · [任务](specs/003-task-control-recovery/tasks.md) · [验证指南](specs/003-task-control-recovery/quickstart.md) |
| 合盖后哪些工作能继续、怎样保住本机未提交的改动 | [F04 规格](specs/004-local-cloud-continuity/spec.md) · [计划](specs/004-local-cloud-continuity/plan.md) · [研究](specs/004-local-cloud-continuity/research.md) · [任务](specs/004-local-cloud-continuity/tasks.md) · [验证指南](specs/004-local-cloud-continuity/quickstart.md) |

## 项目结构

以下是仓库中与开发有关的主要路径。以 F01 为例，`specs/` 说明要交付什么、如何验收，`spikes/` 保存可运行的实验。

```text
.
├── README.md                           # 项目入口与本地验证
├── AGENTS.md                           # 常驻约束与按需阅读入口
├── orca-claude-codex-architecture.md   # 架构基线与第一版验收场景
├── go.mod、go.sum                      # 单模块 sovra，Go 1.27.5 与依赖校验
├── cmd/sovra/                          # 应用主入口、本机装配与 ctl；独立启动保持禁用
├── cmd/sovra-launcher/                 # 受信宿主固定的 Linux 受限协调入口
├── internal/
│   ├── control/                        # 本机身份、工单控制与供应商维护
│   ├── domain/                         # 来源事件、业务键与确定性准入
│   ├── engine/                         # 评估、派工、模型准备/出口、角色改选、逐次核权交接与回复编排
│   ├── local/                          # 非敏感配置引用、唯一 Engine 与本机用户旅程装配
│   ├── protocol/                       # 全本地操作、执行尝试、登记回执与 Runner 消息校验、设备双向认证及 WSS 注册
│   ├── provider/                       # 配置与改选意图、用量、费用许可、预算及 Codex/Claude 文本协议
│   ├── runner/                         # 获准观测、独立角色进程、受限 MCP 桥、Job/cgroup 观察与隔离 Git 工具
│   ├── store/                          # SQLite、设备信任与连接代次、绑定修订、持久冻结、许可/预算、交接事实、预留结算与恢复保护
│   └── source/github/                  # Issue 与评论只读补收、身份核对和授权投递
├── tests/contract/                     # 本地操作、重投、撤权、预算与 Runner 消息契约
├── tests/integration/                  # 受控输入、真实账本与进程恢复
├── tests/processfixture/               # T026 固定无账号协作进程与平台探针
├── docs/
│   ├── user-story-map.md               # 用户故事、优先级与版本范围
│   ├── mvp-delivery.md                 # 隔离开发与真实验收批次、分层验证和验收归属
│   ├── development-handoff.md          # 本机交接、启动说明与模型推荐
│   ├── git-commit-identity.md          # 维护者身份与提交检查
│   ├── tech-stack.md                   # MVP 选型状态和改选条件
│   ├── system-architecture.md          # 两种部署与执行边界
│   └── adr/                            # 五项技术决策的理由与替代方案
├── specs/
│   ├── 001-issue-to-result/            # F01：从 Issue 取得修复结果
│   │   ├── spec.md                     # 用户场景与成功标准
│   │   ├── plan.md                     # 技术方案与目录决策
│   │   ├── tasks.md                    # 实现与验收任务
│   │   └── quickstart.md               # 复现步骤、结果与限制
│   ├── 002-provider-subscription/      # F02：选择并核对订阅与供应商
│   │   ├── spec.md                     # 客户端、实际服务方与计费边界
│   │   ├── plan.md                     # 接入边界与验收路径
│   │   ├── tasks.md                    # 实验记录、生产任务与真实联验
│   │   ├── research.md                 # 客户端、管理工具与限额调研
│   │   ├── data-model.md               # 绑定、授权、调用与预算状态
│   │   ├── contracts/                  # 操作契约与预算样例
│   │   ├── quickstart.md               # 离线演练与后续真实验收矩阵
│   │   └── checklists/requirements.md  # 规格质量检查，非实测结果
│   ├── 003-task-control-recovery/      # F03：干预和恢复正在执行的工作
│   │   ├── spec.md                     # 并发、改令、叫停、重启与规则变化
│   │   ├── plan.md                     # 设计与验收路径
│   │   ├── tasks.md                    # 六条故事的实验、生产任务与真实联验
│   │   ├── research.md                 # 客户端、退出证据及恢复试验
│   │   ├── data-model.md               # 工单状态、执行权与在途事实
│   │   ├── contracts/                  # 控制契约与合成事件序列
│   │   ├── quickstart.md               # 离线证据与真实联验门槛
│   │   └── checklists/requirements.md  # 规格质量检查，非实测结果
│   └── 004-local-cloud-continuity/     # F04：离开本机仍可继续工作
│       ├── spec.md                     # 双部署、会话接续、工作区与重连
│       ├── plan.md                     # 生产归属、目录与验收路径
│       ├── tasks.md                    # 接续、工作区、重连及真实联验
│       ├── research.md                 # 官方依据、风险和条件提交试验
│       ├── data-model.md               # 连接、失联、尝试和原操作
│       ├── contracts/                  # Runner 契约与接续时序样例
│       ├── quickstart.md               # 可复现检查与待授权联验
│       └── checklists/requirements.md  # 规格质量检查，非实测结果
├── spikes/
│   ├── issue_to_result/                # F01 离线演练、示例与测试
│   ├── provider_subscription/          # F02 模拟路由、费用账本与恢复测试
│   ├── task_control_recovery/          # F03 控制恢复测试、ADR 005 本机管道试验
│   ├── sqlite_stop/                    # ADR 002 停止工单时的锁竞争与进程中断试验
│   ├── runner_transport/               # ADR 003 控制消息与大块输出的本机回环试验
│   └── client_protocol/                # ADR 004 客户端接口声明检查与反例测试
├── tools/
│   ├── tasks.md                        # 仓库工具与流程维护任务
│   ├── verify.py                       # 双端验证计划、调度与证据复核
│   ├── verify_go.py                    # 各平台离线执行、分片和用例核对
│   ├── test_verify.py                  # 风险升级、漏测和证据失效反例
│   ├── acceptance.py                   # 离线构建验收程序、只读汇总专项记录
│   ├── test_acceptance.py              # 缓存隔离、失败保留与汇总反例
│   ├── check_commit_identity.py        # 维护者身份与提交钩子检查
│   ├── test_check_commit_identity.py   # 临时仓库提交测试
│   ├── check_sdd.py                    # 故事、规格、生产任务及依赖检查
│   └── test_check_sdd.py               # 追踪检查的回归与反例
├── .specify/                           # Spec Kit 配置、模板、脚本与工作流
│   └── memory/constitution.md          # 项目宪法
└── .agents/skills/                     # 仓库内的 Spec Kit 技能
```

### 目录与文件归属

- [故事地图](docs/user-story-map.md)维护用户故事与发布范围，[架构正文](orca-claude-codex-architecture.md)维护系统行为与 `AC-xx` 基线。功能规格引用全局编号，不复制整张故事表。
- 功能目录用三位编号 `specs/NNN-short-name/`，如 F01 对应 `001-issue-to-result`。需求写入 `spec.md`，代码和测试路径及理由写入 `plan.md` 的 `Project Structure`，进度写入 `tasks.md`，复现步骤与证据写入 `quickstart.md`。
- 隔离实验及测试放在 `spikes/<实验名>/`，跨功能工具放在 `tools/`。[生产目录](specs/004-local-cloud-continuity/plan.md#project-structure)按功能计划逐步建立，不直接依赖实验代码。
- [项目宪法](.specify/memory/constitution.md)维护项目原则。仅工作流本身的任务可修改 `.specify/` 脚手架或 `.agents/skills/` 技能。
- 主要目录或运行入口变化时同步更新 README 和相关功能计划。归属规则变化时更新本节。

## 本地验证

隔离开发按[分层验证](docs/mvp-delivery.md#分层验证)执行。在 Windows 仓库根运行 `python tools/verify.py batch --plan` 先看本批范围。按[验证工具](docs/mvp-delivery.md#验证工具)准备离线环境后，用 `targeted` 做双端定向，`batch` 做一次批末验证，`full` 强制双端普通和 race 全量。高风险、影响不明、阶段验收、发布前及周期到期用全量。单项委托也按一批验收。批内分项提交复用同一最终版本的有效证据。环境和证据见 [F01 快速验证](specs/001-issue-to-result/quickstart.md#go-隔离验证)。

以下离线实验使用 Python 3.11+ 和 Git，无需登录、模型额度或额外 Python 包。

```powershell
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
python -X utf8 spikes/issue_to_result/demo.py
python -X utf8 -m unittest discover -s spikes/issue_to_result -v
python -X utf8 spikes/provider_subscription/demo.py
python -X utf8 -m unittest discover -s spikes/provider_subscription -v
python -X utf8 spikes/task_control_recovery/demo.py
python -X utf8 -m unittest discover -s spikes/task_control_recovery -v
```

前两条检查故事、规格、验收编号及 P0 任务依赖，并运行检查器反例。它们不检查业务实现或真实证据。随后分别演练 F01 补丁交付、F02 供应商选择与费用控制、F03 工单控制与恢复。三项实验只操作临时样例，不向任何平台发消息。

准备真实验收时，按[专项构建与进度汇总](docs/mvp-delivery.md#专项构建与进度汇总)复用批内编译缓存。运行 `python -B -X utf8 tools/acceptance.py report <专项目录> ...` 可只读查看各次构建、执行耗时和记录状态。工具不会启动验收程序或变更授权。

## SDD 工作流

项目内已初始化 Spec Kit 1.5.0，使用 Codex 集成和 Python 脚本。`.specify/` 与 `.agents/skills/` 的上游脚手架保留 [Spec Kit 许可](.specify/LICENSE)。Python 用于仓库工具和离线实验，生产后端采用 [Go](docs/adr/001-backend-runtime.md)。F01 从受控 Issue 开始，首条隔离旅程已验证[补丁取回与进程重启](specs/001-issue-to-result/quickstart.md#go-首条旅程)。

先在故事地图确定用户结果和优先级，再为对应 Feature 编写规格、澄清、计划、任务、一致性检查与验收。`F01` 对应 `specs/001-issue-to-result/`，全局故事编号跨功能保持不变。新检出时可明确选择工作目录，避免依赖未入库的本机指针：

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/001-issue-to-result').Path
python .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
```

检查 F02 时，把上面的目录改为 `specs/002-provider-subscription`。[ADR 004 接口检查](specs/002-provider-subscription/quickstart.md#adr-004-客户端接口检查)单独运行，默认测试不会启动客户端。真实订阅与外部供应商尚未验证。开放真实写入前还需 F03 撤权验证；离线演练不能替代 AC-01。

F03 [任务清单](specs/003-task-control-recovery/tasks.md)的 T001–T024 离线演练和 T029–T030 接口检查已完成。按[验证指南](specs/003-task-control-recovery/quickstart.md)可重放 17 组控制事件、24 种派发顺序和中断恢复场景。T025–T028 需另行授权；模拟执行端不能证明真实客户端可中途改令或真实进程已退出。

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/003-task-control-recovery').Path
python .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
```

Windows 可另用 PowerShell 7.2+ 运行 [ADR 005 直接控制入口试验](specs/003-task-control-recovery/quickstart.md#adr-005-直接控制入口)。同账号后台进程能连上临时管道，说明“仅当前用户”不能证明操作来自人工。脚本不连接真实管理端点。

```powershell
pwsh -NoProfile -File spikes/task_control_recovery/test_local_pipe.ps1
```

[F04 设备连接隔离验证](specs/004-local-cloud-continuity/quickstart.md#b10-隔离验证)已在 Windows 和 WSL 运行。F04:T001 的消息校验覆盖三份契约样例和 64 KiB 边界。T002 在临时证书下验证控制与正文两路绑定、轮换和撤销。T003 在回环 WSS 上验证持久换代和分方向去重，登记回执不推进执行。

[F04 合盖与接续隔离验证](specs/004-local-cloud-continuity/quickstart.md#b11-隔离验证)覆盖本机补收、失联期限、角色交接与本机待办。设备重连仍须核对权限和版本，真实双机与远程工具尚未验收。

[F04 B14 原设备工具与重连核对](specs/004-local-cloud-continuity/quickstart.md#b14-原设备工具与重连核对)已通过双端隔离验证。云端工具桥只操作绑定工作区，重连先同步控制再核原调用，未知保持保护；PR 仅用本机假服务核对目标与独立许可，普通客户端保持查询能力。真实双机、客户端及发布另行验收。

[F04 B15 指定切回与同机管理](specs/004-local-cloud-continuity/quickstart.md#b15-指定切回与本机管理)提供 `sovra ctl continuity`。受信宿主在原同机人工入口管理配对/撤销、角色位置、断线秒数、指定切回、保留天数和清理；设备身份与工单许可不授予设置权。只有明确指定的角色会话可切回，已处理输入与原调用不重放。独立启动缺省关闭，双机装配和真实验收单列。

F04 已有[生产任务清单](specs/004-local-cloud-continuity/tasks.md)，未执行双机验收。以下命令检查规划产物并复现 [ADR 002](docs/adr/002-storage.md) 的 SQLite 锁竞争与进程中断试验。[验证指南](specs/004-local-cloud-continuity/quickstart.md)另有 12 组时序样例的静态校验和 SQLite 顺序试验，不用真实账号。

[F04:T017 控制背压](specs/004-local-cloud-continuity/quickstart.md#f04t017-控制持续读取与独立名额)已通过双端定向与风险验证。普通/控制队列及未确认名额分别保留，正文仍走独立池；TLS 慢写、普通满载、双向回执互等及断线按原消息核对。独立无账号接收进程分别留下撤权提交、实收、登记和实际退出证据。运行 `go test -race -count=1 -v -run '^TestB16Queue|^TestB16Backpressure' ./internal/protocol ./tests/integration` 复查，隔离验证不替代真实双机验收。

[F04:T019 双部署装配](specs/004-local-cloud-continuity/quickstart.md#f04t019-隔离本地与回环装配)增加 `sovra engine --config <文件>` 与 `sovra runner --config <文件>`。配置仅选择非敏感引用，受信 Go 宿主提供临时身份、回环连接和原设备能力；独立程序缺少这些能力时明确关闭。Engine 复用本地旅程、唯一账本及原授权，Runner 仅持久登记原消息。运行 `go test -race -count=1 -v -run '^TestB16Deployment|^TestB16Cloud|^TestB16ToolControl' ./cmd/sovra ./tests/contract ./tests/integration`，比较四种角色搭配、原调用、实收次数、不可用原因与实际位置；断线和新消息号不能重复原未知操作。

[F04:T020 最终接收边界](specs/004-local-cloud-continuity/quickstart.md#f04t020-最终接收与撤权交错)用独立无账号进程核工作区、模型及原回复的真实接收。在排队后、最终核权后、已收未回执处断开交接，穿插改令、停止与重启：撤权先到零新增，已收未明保持原键与写保护。固定模型管道仅由测试 Go 宿主显式连接，三秒超时或取消关闭原管道，不启动真实客户端。运行 `go test -race -count=1 -v -run '^TestB16Final' ./tests/integration`；收件、工具完成、进程退出与业务验证分别判断。

B16 的[最终共同验证](specs/004-local-cloud-continuity/quickstart.md#b16-最终共同验证与提交依据)已在相同冻结代码上通过：Windows / WSL 普通及错峰 race 全量、模块校验、vet、格式、SDD、工具及适用实验。Windows 一项既有符号链接用例因权限跳过，B16 用例无跳过；WSL 墙钟回拨仍留证。交付按 F04:T017、T019、T020 三项独立本地提交判定，真实双机、客户端、账号、费用和外部渠道仍未验收。

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/004-local-cloud-continuity').Path
python .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
python -B -X utf8 spikes/sqlite_stop/test_stop.py -v
```

另用 PowerShell 7.2+ 运行 [ADR 003 回环试验](specs/004-local-cloud-continuity/quickstart.md#大块输出期间发送停止通知)。在本机临时端口上暂停合成数据的上传或下载，比较共用与独立连接上的停止通知和回执。仅验证 WebSocket 消息顺序，尚未验证双向 TLS、HTTPS 或跨机执行。

```powershell
pwsh -NoProfile -File spikes/runner_transport/test_backpressure.ps1
```
