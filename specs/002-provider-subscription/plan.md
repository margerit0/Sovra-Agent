# Implementation Plan: 选择并核对订阅与供应商

**Feature**: `002-provider-subscription`（F02） · **Git 分支**: `main` · **日期**：2026-12-12 · [规格](spec.md) · [验证指南](quickstart.md)

## Summary

先让维护者在**不发送任务**的情况下看清 Router 与 Worker 各自会使用的客户端、设备、服务方和计费方式。然后用两张工单验证：更改 CC Switch 或 Magpie 的默认选择，不会让已经接手代码的任务悄悄换供应商；不能保证这一点时，只暂停受影响的调用。

两个 P0 故事一起约束真实接入。US-002 交付独立选择和可核对的用量，US-016 保证切换、授权撤回、预算不足和恢复时不误发。**当前 Go 已完成 T023 的[被动配置检查](quickstart.md#go-只读配置检查)、T024 的[持久初始绑定](quickstart.md#go-初始配置绑定)、T025 的[获准设备观测](quickstart.md#go-获准设备配置观测)、T026 的[原请求用量核对](quickstart.md#go-原请求用量核对)、T027 的[Codex 协议](quickstart.md#go-codex-app-server-协议)、T028 的[Claude 协议](quickstart.md#go-claude-双向-stream-json-协议)、T029 的[独立角色与受限 MCP 桥](quickstart.md#go-独立角色进程与受限-mcp-stdio-桥)、T030 的[显式费用许可与预算规则](quickstart.md#go-显式费用许可与预算规则修订)、T031 的[预算判定与硬限额](quickstart.md#go-预算判定与硬限额)、T032 的[原子预留与跨期结算](quickstart.md#go-原子预留与跨期结算)、T033 的[模型请求准备](quickstart.md#go-模型请求准备)、T034 的[模型出口](quickstart.md#go-模型出口)、T035 的[指定角色改选](quickstart.md#go-指定角色改选)和 T036 的[结构化交接](quickstart.md#go-目标限定结构化交接)，均通过双端隔离验证；两条完整故事及原版客户端、订阅和费用仍未真实验收。**

## Technical Context

- **环境和依赖**：实验用 Python 3.11+ 标准库、`unittest`、临时 SQLite，先在个人 Windows 设备离线运行。自有云 Linux Runner 共用契约。单文件账本只验证本地竞争；不把共享文件当作跨机协调服务，生产基线以 ADR 001–005 为准。
- **接入边界**：沿用[架构第 4、5、8 节](../../orca-claude-codex-architecture.md)。Engine 管理授权、角色绑定和预算，Runner 在登录设备检查并约束出口。[ADR 004](../../docs/adr/004-agent-integration.md) 选用 Codex app-server 和 Claude Code 双向 stream-json。外部工具管理配置，不接管 Sovra 权限；系统不接管登录、购额或修改全局设置。
- **当前实测环境**：后续采用 Windows 与本地 WSL2，按[准入计划](quickstart.md#windows-与-wsl2-后续真实准入计划)分别核原版文件、版本、角色、使用条件、只读身份、系统隔离与出口。Linux 准入可独立准备和逐项授权；WSL2 使用独立 Linux 目录与配置，不复用 Windows 的凭据或准入记录。实际云部署另核，原角色组合、费用判据与未验出口的状态保持。
- **可观测目标**：先覆盖 2 个角色、2 种客户端、2 类部署、2 款管理工具。预检调用数、越权接收数、未批准付费数、重放次数和原始凭据泄露数均为 0。模拟出口独立计数，不能只断言内部状态是“已拒绝”。
- **并发边界**：同一配置所有角色和设备共用唯一权威账本。不同配置不共享预算。无法取得当前执行权、约束路由或验证严格限额时，宁可暂停，不允许本地缓存自行放行。仅提醒模式的金额未知不是拒绝理由。

### T040 分项准入策略

2026-12-21，沿用 US-002、US-016 和 T040 原判据。按设备、原版文件与版本、角色、配置修订及隔离方式限定结论。先按[分项执行步骤](quickstart.md#客户端准入分项执行)验证无账号边界，再核获准的只读身份。按对象独立推进，共用边界失效时暂停所有依赖该边界的对象。

Windows 原方案要求正向证明 LPAC 身份。保留该方案的限制，同时允许独立评估其他可证明相同约束的方案。候选须说明操作系统如何强制执行、如何独立观察及如何证伪。技术选型和真实操作授权分别判断。验证夹具、运行环境、产品实现的缺陷分开处理，任何候选都不自动启用生产启动器。

## Constitution Check

后续按[宪法 1.2.0](../../.specify/memory/constitution.md)和[生产索引](../../docs/mvp-delivery.md#隔离开发批次)组批。管理入口与 F03 的身份核对一起验证。恢复与适配器装配共用原请求，分别核对送达、处理、计费与撤权。每项保留原依赖和验收要求，批末共用[双端全量回归](../../docs/mvp-delivery.md#分层验证)。

原调研及设计依据宪法 1.0.0，T031 按[宪法 1.1.0](../../.specify/memory/constitution.md)复核。两个阶段均通过**设计门槛**，无豁免；不表示产品验收通过。

| 原则 | 调研前的要求 | 设计后核对 |
|---|---|---|
| I 用户结果 | 能独立选择、核对并恢复 | 两个故事都用用户可见结果和实际出口计数判定，不按 Adapter 数量交付 |
| II 订阅与费用 | 默认 Codex 个人订阅、费用显式选择 | 分离管理来源、实际路径和结算；严格默认，不能保证就暂停，零隐式回退 |
| III 用户控制 | 只有 Eval 能接单，停止、撤权有效 | 付费许可不代替 Policy 或 Mandate；最终交付前再核权，不接受旧版许可 |
| IV 单一答复 | 不让供应商或 Worker 自行对外宣告成功 | Engine 接收结构化事实，Router 按受众答复；用量核实与任务完成分开 |
| V 工作事实 | 重启、换机或换供应商不重复执行 | 保存原绑定、工作区、调用和预留；已发结果未知先核对，交接不复制会话 |
| VI 可复现证据 | 模拟不解除真实验收 | 静态样例、并发试验、后续离线旅程与真实组合分别记账，未证实不报通过 |

## Phase 0：可行性结论

见[调研与取舍](research.md)。无影响规划的未决需求。下列能力须按客户端、版本和设备逐项证明，不能由产品名推断。

| 需要证明 | 证据不足时的行为 |
|---|---|
| 选定配置能限定全部接收方，且在外部切换后仍保持原路由 | 展示预期和缺口，不向不确定的出口发任务 |
| 能在每次实际交付前核对撤权，包括后台重试与备用路径 | 该路径不开放；仅在启动 CLI 时检查一次不合格 |
| 能证明本次全部费用上界或存在等效硬限额 | 严格模式暂停；由维护者决定是否主动改为仅提醒 |
| 实际服务方与计费证据能关联到原请求 | 待核实不重发；矛盾时冻结路径，保留已发记录 |

## Phase 1：设计与验收路径

[数据模型](data-model.md)规定哪些事实必须跨重启保留；[操作契约](contracts/provider-routing.md)规定谁能检查、改选、授权、发送与核对。先使用合成配置与可计数的替身验证，再对获准的真实来源逐个解除限制。

1. **US-002：检查 → 选择 → 核实**。分别选设备与客户端，按任务指定、角色指定、外部继承、原生默认解析。持久化每个任务和角色的首选结果，不在恢复时重新继承。预检只给出可能路径，事后以原请求的用量证据核实。未证实的供应商不能显示为已使用某套餐。
2. **US-016：改选 → 暂停或交接 → 恢复**。已授权订阅池内部可轮换。脱离原集合须明确改选，核对在途并按目标权限交接。配置不明时保留待评估事件或原工单；重投、迟到和恢复不重做。已停止工单不得恢复。
3. **US-016：付费前核对 → 预留 → 交付 → 对账**。按配置长期授权，逐次检查账户、角色和使用范围。默认不开付费；不开预算仅跳过金额校验。严格预留与准备记录原子提交，实际发送前另存发送意图，未知结果不得释放。只有主动选择仅提醒时才允许用估算提醒代替硬控制。撤销在所有模式下都对后续发送生效。

| 覆盖 | 独立检查 | 真实验收依赖 |
|---|---|---|
| FR-001–003、007 → SC-001、002 | 四种搭配、同名异设备、外部 A / 角色 B / 任务 C、未核实零误报 | F01 本地、F04 云端各 4 组；两款工具各一组对照。AC-01、AC-02、EX-08 |
| FR-004–006 → SC-003、004 | 切换、召回过滤、撤权、三种预算状态、并发及重启，重投三次仅一单 | F03 联验停止、迟到和工具去重，F04 验证换机仍保持绑定。AC-06、EX-09、EX-10 |
| FR-007 → SC-005 | 注入延迟、缺失、矛盾与重复凭据，核对原调用次数 | 真实证据关联不到请求时保留缺口。EX-08、EX-09 |

## Project Structure

**ADR 004 单项检查**：`spikes/client_protocol/check_interfaces.py` 在临时目录中对比 Codex 默认与实验协议，检查 Claude Code 是否同时声明流式输入、输出与工具限制。`test_interfaces.py` 用合成反例检查缺字段、帮助文本误匹配和环境隔离。对应 US-002 的能力检查和 US-016 的拒绝隐式替代；不加载用户项目、不做身份查询，不是 T017–T020 的真实验收。

### 生产切片与归属 · 2026-12-13 复核

沿用[共用布局](../004-local-cloud-continuity/plan.md#project-structure)和 F01 工作键、授权及事务。先交付无账号的只读核对，再用受控出口验证切换和费用，最后接入获准的原版客户端。不能把测试出口放进真实启动路径。

- **US-002**：`internal/provider/` 解析角色优先级、固定配置并适配 Codex app-server、Claude Code 双向 stream-json；`internal/runner/` 在登录设备监督隔离进程和受限 MCP stdio 桥，沿用 F01 工具入口。`internal/control/` 复用 F03 的同机人工通道展示选择和脱敏核对记录，不依赖模型授权管理动作。
- **US-016**：`internal/engine/` 组织准备、发送、冻结、交接和召回；`internal/store/` 在同一 Engine 账本追加配置修订、费用许可、预留和结算。模型最终出口归 F02，工作区、渠道由各自执行端复核；工具桥不能证明客户端内部发送受控。F03 提供停止与输入游标，F04 复用交接过滤和原绑定，不再实现一套计费或登录。
- **验证**：包内 `*_test.go` 测路径集合、窗口和协议事件；`tests/contract/` 复用 16 个预算向量；`tests/integration/` 统计实际接收、进程重启、隔离及越权。先证实逐次可控再申请调用，不能核实的组合保持禁用。T017–T020 分别保留逐机原生用量、外部对照、切换恢复和另批费用证据。F01/F04 消费同一组原生记录，不以整项 T017 完成作为开发前置。

**T023 的被动检查边界**：`internal/provider/inspect.go` 接收 Engine 指定的设备、角色、客户端和配置修订，以及受信 Runner 已归一化的观测；校验对象一致性，分别保留预期路径与观测到的完整路径组合，生成只含脱敏代号和固定原因的维护者视图。设备内配置引用不进入返回值，缺证、认证冲突、需要凭据脚本或未知上游保持未核实；预检始终标为未调用。该层没有文件发现、进程、网络、钩子或配置写入能力。`inspect_test.go` 先验证错误设备、路径拼接、凭据回显和输入被修改等反例。具体设备配置读取由 T025 的 `managed.go`、`runner/observe.go` 接入；管理入口的身份核验归 T038，真实身份与出口准入归 T040。本阶段不新增数据库或服务。

**T024 的初始绑定归属**：`internal/provider/select.go` 只解析单个角色的初始优先级并复用 `Inspect` 核对原快照。`internal/store/binding.go` 通过 `WorkRef` 解析已登记的 Trigger 或 Eval 创建的 Ticket；工作键为 `work:<ledger origin>:<原 Trigger ID>`，不以会话、投递位置或 Ticket 数值重新生成。迁移 `009_binding.sql` 在既有账本增加固定配置和追加核对记录，按工作/角色及事件/角色唯一约束；配置 ID、配置修订、初始设备、选择层及完整路径集合只在首次提交时固定。所有绑定写入经过 `write`，恢复库仍返回 `ErrRestoring`。

`select_test.go` 验证优先级、缺证不降级、跨设备拒绝、池内轮换和禁止扩容；`internal/store/binding_test.go` 验证并发首次选择、核对历史、事务回滚、008 升级及重开后的原池范围；`tests/integration/binding_test.go` 沿用真实的 Record → Eval → Ticket 关系，验证原事件三投、两个提交中断点、停止及旧快照保护。GitHub 的 007 迁移夹具同步移除新增表，以保持其原来的旧队列反例。这些路径不装配真实角色会话；配置采集、跨设备身份证明、改选、费用与最终发送仍按后续任务接入。`bound` 只表示本次元数据完整，不是可发送状态；只读查询返回最后一次已提交的历史核对，不能替代下一次使用前的复核。

**T025 的获准设备观测归属**：`internal/provider/managed.go` 严格解析显式提供的脱敏元数据文件，复用 Observation 与完整 Route tuple；解析结果不授予信任。`internal/runner/observe.go` 的 `AllowConfigFile` 由受信装配端登记配置 ID、修订、客户端与本机文件的对应关系，固定父目录身份；`ConfigObserver` 只读这些引用，不保存第二份 Profile、选择偏好或绑定账本。它不发现默认目录、不读取管理工具私库，不接受原始客户端配置、凭据、脚本或模型输出。

`ConfigObserver.Bind` 先从原 Trigger/Ticket 查询现有绑定，再通过 T024 的 Select 确定本次核对目标，在写事务外读取原配置修订的文件。文件正文不能自报 Trusted 或改写目标设备；受信接入点才设置 Trusted，实际身份仍交给 Inspect 比对。读取失败携带固定 ReadProblem，Inspect 仅生成诊断、不生成实际观测，最终由原 Store.Bind 经 write 原子落账。原快照、并发首次提交、相邻去重及 ErrRestoring 均沿用 T024；不新增数据库迁移，仍为 001–009。没有原引用不等于该层未指定；最新默认或同名新修订不能填补原绑定。

`tests/integration/selection_test.go` 先于实现运行反例，覆盖两设备、四种角色客户端搭配、两款管理来源分别直连或转发、A/B/C 并行与后续任务、原事件三投和转单重启、池轮换与扩容、读取失败、零网络及全局不变、停止和旧快照。`managed_test.go` 检查重复键、大小写别名、自报信任、敏感字段及未知保留；`runner/observe_test.go` 检查引用登记、文件大小、链接和目录替换、取消与独立读取。这是无账号元数据的生产解析、接入与持久化；管理主体、真实客户端身份、实际出口和用量依然分别由后续任务验证。

**T026 的最小请求与用量归属**：`internal/provider/reconcile.go` 复用 Profile、Route 与 Binding，分别核对发送事实、业务完成、来源及金额；`internal/store/usage.go` 在同一 Store 登记原工作/角色/业务操作的唯一请求身份，按当时的设备和绑定修订追加脱敏凭据、变体及核对历史。必要表由 `internal/store/migrations/010_usage.sql` 追加；普通写入仍经 write，历史读取不解除恢复阻断。请求初态 not_called，测试替身只在测试注入，不装配真实发送源。

冻结限定原工作/角色/绑定修订，与差异同事务提交；`internal/store/binding.go` 只扩展该约束，后续观测恢复不能自动解冻。`internal/provider/reconcile_test.go` 先写延迟、缺失、重复、完整 tuple、池级、不同维度及矛盾反例；`internal/store/usage_test.go` 验证身份、持久去重、原子性和 009 升级；`tests/integration/usage_test.go` 复用真实 Record/Eval/Binding，验证转单、重投、重启、停止、旧快照及零发送。已有旧版迁移夹具只同步移除新增表，不重做原任务。不提前实现客户端、费用许可、预算、prepare/send 或控制入口。

**T027 的协议适配归属（已完成阶段）**：`internal/provider/codex.go` 只适配显式注入的原版 app-server 双向消息流，不启动进程或发现客户端。支持范围固定到已核对的 `rust-v0.177.1` 默认协议；接入端必须另行核对实际安装版本，不从 initialize 的 userAgent、原线程 cliVersion 或在线文档推定设备兼容。按 initialize → initialized 顺序，首次 thread/start 与明确 threadId 的 thread/resume 分开；恢复失败和新线程创建回执丢失都不另建线程重放。

原工作、角色、配置和请求复用 T024–T026。`internal/store/codex.go` 与迁移 `011_codex.sql` 在同一账本保存有界协议检查点及追加历史；新输入的原 UsageTarget、内容指纹、线程、expectedTurnId、协议请求号和 unknown 回执先经 write 落账，再交给注入流。正文与外部流处理不占事务，检查点不保存对话、命令、目录或客户端原始响应。重开后重新初始化并明确恢复原线程；仅匹配原输入 clientUserMessageId 的回执或历史能确认接收，缺少历史不能证明未送达。

输入接收、轮次终态、审批和累计 token 统计各自记录，不写 Ticket、Assignment 或 Usage 的发送、业务、来源和金额结论。审批保留双向请求的原 ID、线程、轮次、item 与规范化指纹；本层仅允许显式拒绝或取消，不提供批准和扩大权限入口。中断整轮不取消原工具或整单。协议未知与差异阻断本会话的新输入，原角色的用量冻结不能由恢复解除。所有普通检查点写入仍经 write；停止只允许原事实补记，恢复库仍 ErrRestoring。

`codex_test.go` 先运行反例，再以合成双向流验证初始化、明确恢复、当前轮改令、结束交错、断流、历史核对、审批、错对象、版本不兼容及默认能力限制；`internal/store/codex_test.go` 和 `tests/integration/codex_test.go` 验证原工作关联、持久未知、并发条件更新、短事务、停止、冻结和旧快照。既有旧版迁移夹具只同步还原新增表和最新版本，不重做原任务。T027 阶段未实施 T028、T029、费用许可与最终发送。

**T028 的 Claude 协议归属**：`internal/provider/claude.go` 接收受信端明确注入并声明版本、原 session ID 及恢复方式的双向流，不启动客户端。纯启动描述固定 `-p`、双向 stream-json、verbose、输入回显和 stdio 权限请求；首次指定 session ID，恢复明确指定原 `--resume` ID。该描述与流的元数据不能证明真实进程已应用参数；进程、目录隔离和工具桥仍归 T029。公开类型基线见 research，不从历史帮助文本推定消息结构。

原输入复用 T026 的 UsageRequest，由独立的 Claude UUID 与原工作、角色、会话及内容指纹关联；unknown 先保存，回显仅补协议接收事实。结果、工具声明和客户端用量快照分别保存；没有正向原输入证据时不重发。初始化与当前会话核对每条连接重做，恢复失败或缺少当前会话证据阻断新输入，不猜最近会话、不换 SDK。

`internal/store/claude.go` 与迁移 `012_claude.sql` 在同一 Store 保存有界 Claude 检查点与追加历史，复用原 WorkRef、Binding、UsageRequest、停止和用量冻结。普通写入均经 write；历史不提升恢复库。解析、内容指纹与外部 Send/Receive 不占写事务。权限请求按原 request_id、tool_use_id、会话及内容指纹核对，只支持明确否定，未知关联不能答复；客户端取消不证明工具退出。`claude_test.go`、Store 包内与 `tests/integration/claude_test.go` 先反例后实现，并验证持久未知、CAS、原子回滚、双向背压、停止/冻结和旧快照。既有迁移夹具仅同步新表及最新版本，不重做 T027 或扩展其他任务。

**T029 的最小旅程与接口设计（2026-12-14 已完成）**：原 Worker 在自己的角色进程中提出一项获准工作区操作，设备内 MCP stdio 桥从受信装配取得原工作、角色、设备、配置/绑定修订、Assignment/尝试及 thread/session，不接受消息自报目标。桥复用 Worker.Plan → Claim → runner.Record，先返回原 call_id 和登记状态；受信 Runner 另行通过原 Workspace.Run → Worker.Execute 交付有界动作。客户端流、桥请求、工具终态和用量分别记录，长动作与阻塞输出不占桥接收循环。

`internal/runner/session.go` 管理显式注入的进程能力、每角色私有会话目录、独立且有界的双向 JSONL 与 MCP 管道。`session_windows.go`、`session_linux.go` 负责私有目录、固定身份和工作/角色及原客户端会话两类独占锁；最多 16 个活动或待启动角色，非法 Wait 确认退出前保留占用。首次 Codex thread 通过无目标参数的 AttachOriginal 从精确原检查点接入，不重建原输入。启动能力只来自受信 Go 装配，消息与生产配置没有可执行程序、任意环境或测试模式入口。当前没有经 T040 核准的原版客户端启动器，缺少能力保持禁用；测试在 *_test.go 中显式启动无账号测试二进制，不据此证明原版客户端的系统沙箱。

`internal/runner/bridge.go` 固定 MCP 2025-11-25 的初始化、空客户端能力、tools/list、tools/call、ping 和取消通知子集；服务端只声明 tools，不接受实验任务、采样、任意 Shell、钩子、插件或其他出口。操作键跨 MCP 请求号去重，MCP ID 不代替原业务键。取消只结束相应协议等待，断桥和角色退出不为原工具生成退出事实，不自动重启。

`internal/store/session.go` 在既有 Store 的短 write 中核对原 UsageRequest、Binding、客户端检查点、已确认输入和有效尝试，不增加迁移或第二份权威账本。桥给原 Worker 的调用上下文附受信会话及存活约束，`worker.go` 的 withCall 在原计划、登记和最终交付事务内复核；`usage.go` 复用现有出口锁对冻结与最终有界交付排序。这两处公共小幅调整只服务 T029，F01 普通入口及 T027/T028 的 unknown 和恢复规则保持；网络、流和工具执行留在事务外。`tests/integration/bridge_test.go` 先写反例，统计真实临时工作区、原调用与独立测试进程的结果；`internal/runner/bridge_test.go` 核协议、容量与初始化竞争。双端专项、全量、vet、race 和每端 124 项 Python 回归通过，本阶段只勾选 T029。

**T030 的最小旅程与接口设计（2026-12-14 已完成）**：维护者通过受信 Go 管理上下文为明确的 Profile 授予费用许可，两张范围内工单复用；随后收窄或撤销，重投与重开账本只能取得当前修订。管理身份是不可由 JSON 构造的 Go 能力，本阶段不建设 T038 的人工认证通道。许可范围保存完整的 `(role, project, purpose)` 组合，路径仍为完整 Route tuple；单条许可须覆盖整个使用场景的付费路径，不能拼接多条许可或范围各列。

`internal/provider/grant.go` 负责显式管理意图、合法范围、严格收窄、当前修订匹配与预算规则的规范化；`grant_test.go` 先写无许可、越权、拼接、旧修订、自报身份及默认严格/主动仅提醒反例。`internal/store/grant.go` 在既有短 write 内重读操作号和当前记录，以预期修订 CAS 原子保存当前修订、脱敏历史及操作指纹；迁移 `013_grant.sql` 追加许可、预算和共同的管理操作去重记录，不另建配置或费用账本。`internal/store/grant_test.go` 验证并发、回滚、迁移和独立快照，`tests/integration/grant_test.go` 沿用原 Record/Eval/Binding，统计独立受控接收端并验证进程中断、停止/冻结和恢复库拒写。

管理接口接收受信端明确提供的 Profile 与完整变更意图，校验稳定 ID、原路径和预期修订；它不发现或认证客户端配置。`CheckPaidGrant` 从原工作和 Binding 取得项目、角色、配置及最后提交的完整候选路径，用途由受信 Engine 明确提供，返回费用匹配的领域快照，没有执行能力。预算未设置与显式关闭以修订 0/正修订区分；设置金额而未选模式取 strict，advisory 每次规则修订均需本次主动选择证据。金额和精度显式可空，启用时币种、精度、day/week/month 周期和 IANA 时区必填；两类变更均立即提交，UTC 生效时间由 Store 记录，不增加未来生效调度。规则变化不重置用量或在途请求，不实现 T031–T034 的上界、预留、结算、prepare 或 send。

旧迁移夹具仅同步新增表与最新版本。Windows race 的原 T029 接入用例暴露测试信号发布的空文件窗口，`tests/integration/bridge_test.go` 仅将原步骤标记改为写完后原子改名并补诊断，以避免把未写完的 call_id 判成真实拒绝；生产协议和工具接口没有改动。该小幅公共测试调整必须重新通过双端完整回归，不重做 T029 的交付或勾选。

**T031 预算判定（US-016，FR-005，SC-003，EX-10）**。依据[宪法 1.1.0](../../.specify/memory/constitution.md)复核费用显式选择、授权独立和证据边界。维护者已保存规则及许可，受信端在原请求上核对本期费用，取得暂停原因、应新增的预留值或维护者提醒。调用端还须核实原 Policy/Mandate、当前尝试和单条完整费用许可，遇到停止、冻结或恢复库阻断时不得继续。新规则不清空历史。

`internal/provider/budget.go` 提供 `DecideBudget` 纯判定和按证据去重的 `BudgetNotices.Take`。复用原 UsageRequest、完整 Route、BudgetPolicy.Validate 与脱敏 UsageProof。受信 Go 接入端明确提供当前期间引用、本期金额、整次上界或同范围强制限额，见[证据契约](contracts/provider-routing.md#t031-预算判定)。本层不解析客户端配置或估价，不计算自然周期，不增加迁移、账本或模型出口。T032 才能在原写事务中核对和预留，T033、T034 分别负责准备和实际交付。

`tests/contract/budget_test.go` 直接读取原始 16 例并比较完整三元组，追加未知、已达阈值、漏备用、硬限额与重复提醒反例。通过原 Store、合成配置与测试接收端核对三种模式下的零越权。金额极值、证明错配、规则修订和提醒并发也在同一契约入口验证。

**T032 原子预留与跨期结算（US-016，FR-005、FR-007，SC-003、SC-005，EX-10、EX-09）**。沿用 ADR 002 单活动 Engine 的短写事务和 T026 的原请求。迁移 `internal/store/migrations/014_charge.sql` 追加自然窗口、请求占用及无期间历史的缺口索引。`internal/store/charge.go` 在写锁内复用从 `grant.go` 提取的许可核对，读取当前规则、原身份和相交期间，调用 T031 后保存预留。时区和交叠规则见[数据模型](data-model.md#t032-的费用窗口与结算)。

`internal/store/usage.go` 在原证据去重后同事务结算或释放。`internal/provider/reconcile.go` 沿用原差异、诊断和冻结语义，避免新增对账入口。`internal/store/charge_test.go` 通过合成发送事实、并发屏障、进程退出、旧库迁移和备份恢复核对余额。Store 中 binding、usage、codex、claude、grant 的旧库测试和 `tests/integration/github_test.go` 仅同步迁移夹具。准备及交付仍由 T033、T034 分别实现，未开放模型出口。

**T033 模型请求准备（US-016，FR-004–006，SC-003、004，AC-06、EX-09、EX-10）**。沿用 ADR 002 单活动账本。受信控制面先提供 T026 原目标和本次披露范围，`internal/engine/prepare.go` 在事务外计算客户端内容指纹。`internal/store/dispatch.go` 在一次 write 内查重、核对当前 Eval 与 Policy 或 Ticket 与 Mandate、原尝试、路径和权限，按需调用 T032 的 reserveCharge。`internal/store/migrations/015_dispatch.sql` 按原请求保存准备与暂停记录，不新增发送状态。旧库迁移夹具同步版本和回退测试表清单。

`internal/engine/prepare_test.go` 先用合成观测和临时账本验证异文、失联、旧尝试、冻结、撤权、备用和零发送，另核对并发重投、跨期、重启、恢复库及写失败回滚。T034 另行约束实际交付。原版启动器保持禁用。

### T034 模型交付

`internal/engine/send.go` 组织发送，`internal/runner/model_exit.go` 仅接入固定路径的合成接收端。`internal/store/send.go` 与迁移 016 关联准备轮次、意图与回执，复用同一写者及原用量、预留、授权检查。正文留在事务外。`internal/provider/input.go` 统一准备与实际文本的协议指纹。`internal/store/open.go` 约束提交与接收的先后，`dispatch.go`、`charge.go` 和 `usage.go` 共同防止重用意图与误释放。旧库测试同步迁移夹具。`tests/integration/model_exit_test.go` 先验证失败，再按实际接收次数、重启后的费用及用量记录验收。逐一插入权限变化、错误候选、证据丢失和重复调用，排除不可排序的真实出口。

### T035 指定角色改选设计

US-016 的最小旅程是甲保持 A、乙首次继承外部 B，随后维护者只改选甲的 Worker。`internal/engine/switch.go` 组织冻结、事务外的受信目标检查及最终提交；`internal/provider/switch.go` 规范化明确的目标意图，`internal/store/switch.go` 沿用管理身份、共同操作去重、原工作与单写者。不启动客户端或发送正文，不建设 T036 的交接单和召回。

先在短 write 中核对目标工作、角色、旧修订及当前授权，保存操作与该角色的持久暂停，再检查目标。最终 write 重读控制版本、原发送与协议输入、在途工具和目标许可。旧发送仍在交接或结果未知时不换版；已发且尚待结算可以换版，费用留在原请求。失败或进程中断保留旧版及暂停，必须再次明确改选，普通 Bind 不能解除。成功追加旧修订加一的新快照；原工作、其他角色、全局配置、工具、旧请求和费用均不重建。

迁移 `017_switch.sql` 将 `provider_bindings` 扩为按工作/角色/修订保存的历史，当前读取只取最高修订及该版核对。原外键继续引用旧快照。重建父表时延迟外键检查，迁移末逐项核对所有外键后结束延迟，不关闭连接的 foreign_keys。旧用量仍按原修订查询；旧准备与旧角色会话在当前入口重新比较修订。冻结和最后合成接收共用 T034 写者；工具端沿用 T029 出口锁。真实客户端及跨机顺序仍未获准。

`tests/integration/switch_test.go` 先反例后实现，覆盖甲乙、池内轮换、仅指定角色、错误目标、旧修订、重复及竞争、冻结与发送意图/接收/回执交错、未知不释放、旧会话失效、迟到旧账、失败持久暂停、迁移回滚和恢复库。两端实跑专项、T031–T034、回归、vet、全量普通与 race、六套 Python 和 SDD 后才勾选 T035。

### T036 结构化交接设计与覆盖

唯一实现任务为 T036，直接前置 T035 已完成；对应 US2 / US-016、P0、FR-004、FR-006、SC-004、EX-09。开工基线为 `27a41cb82a56f1c619b4ad4ec443313c92743f8a`，原工作区的 AGENTS.md 和 README 交接说明单独保留。先完成接口澄清和以下覆盖，再写反例并实际失败，最后实现；不启动 T037 或后续任务。

`internal/store/handoff.go` 在原 Store 的短事务中读取工作、有效 Mandate 或当前 Eval、绑定修订、指令修订、原工作区、已提交报告及原工具/请求状态；不取整段事件正文、不新增表或账本。返回的事实是本次核对快照，不是执行能力。最终重新读取并比较快照，提交成功后在归还原写连接前完成有界的合成接收；正文组装和资料过滤在写事务外完成。暂停可保留为交接中的事实，停止和恢复库拒绝披露；读取不解冻或改写任何状态。

`internal/engine/handoff.go` 提供受信 Go 入口 `DeliverHandoff` 和 `RecallHandoff`。`HandoffCatalog` 只登记明确提供的、带原来源引用的分类片段，不发现文件、账号或会话；初始无资料权限。受信维护上下文分别变更资料可用性和完整目标许可，数据登记本身不授予读取权。输入拒绝 JSON 构造，普通格式化及序列化不回显资料正文或敏感片段。资料最多 256 项，单项正文至多 32 KiB，首次使用短摘要，整份交接至多 32 KiB；超限返回缺口或固定错误，不截断成完整验收。

计划只选择本单必要的引用和带依赖的待办。目标、最新指令、决定、进展、改动、命令和结果逐条对应原事实；历史只给获准引用。指令投影由受信来源明确关联当前 `instruction_rev` 和原输入，交接不实现 F03 的输入写入或消费。原工具终态须与两端原记录一致，旧指令结果只作历史；客户端 accepted、请求结果和费用维度仍独立。资料锁覆盖当次过滤至最终同步接收，撤权返回后后续展开不能兑现旧摘要；旧投影及缓存只有内容，没有权限。

原目标 trigger 只适用指令修订 1，后续只接受原范围内已路由的人工追问映射。可选 `HandoffProof` 保留原 Fact 的副本；两端 completed 和匹配 ResultRef 只确认完成，passed 还须原 call_id、请求指纹、验证版本及当前指令匹配。已提交报告从原 status/verdict/version 和对应验证调用取结论。资料、片段和证明的格式化不回显正文；测试另有有效 Router 与另一工单拒绝对照，以及临时真实 Git 工作区的成功/失败报告。

| 规格覆盖 | 先跑反例与独立验收 |
|---|---|
| 原目标、最新指令、决定、进展、改动、命令、结果、待办、原测试 ID | `internal/engine/handoff_test.go` 在临时真实 Store 中核对合成接收方看到的结构、来源及原测试启动次数；首次无完整历史 |
| 错目标、旧修订、跨工作/角色/配置、完整候选范围 | 拒绝或过滤，受限接收正文为零；同名不同配置或账户不能复用资料许可 |
| 初次前撤权、交接后撤权、展开交错、派生来源及缓存 | 保留首轮失败；撤权先生效时原文与摘要均不可读，接收先完成时只记录已经披露的事实。另在本机用两条来源汇合再派生的样例，逐点撤权并向同一接收方再次展开 |
| 密钥日志、未知来源、缺正文、旧结果、依赖缺证 | 公开片段可读，敏感片段零回显；未知不报通过，只有依赖步骤阻断 |
| 原工单、工作区、工具、T035 暂停、旧用量 | 数量、原 ID 与账本记录保持，不启动客户端或重新执行 |
| 停止、旧快照、并发和事实变更 | 最终重核失败不交接；双端专项、并发 race 与全量回归 |

[同次启动跟踪](quickstart.md#t036-同次启动跟踪)仅在本机 `.sovra/` 通过 Go overlay 观测合成夹具。按同一次启动关联父子进程、标记、管道与桥统计，保留原断言及等待时限。[三包进程时序](quickstart.md#t036-三包进程时序)另在 Store 和 Engine 的合成测试夹具记录子进程入口与父进程等待结果，按原包内顺序核对两条桥用例。[五包调度核对](quickstart.md#t036-五包调度核对)保留 Runner 和契约包对执行顺序的影响，在 `internal/engine/handoff_test.go` 的本机诊断副本记录临时 Git 调用，和 `tests/integration/bridge_test.go` 的角色启动对照。诊断构建与原源码验收分别记录，原文件及测试断言保持不变。

新增代码和测试只属于上述两个目录，README 与生产索引同步入口，F02 的规格、模型、契约、调研、quickstart 和 tasks 同步本任务。不修改技能、脚手架、依赖或迁移夹具。两端重新运行 T031–T035、原 16 向量、五组各 10 次并发、模块、格式、vet、全量普通/race、六套 Python、SDD 和只读前置。Windows race 使用 `-p 3 -timeout=600s`；WSL 使用无 profile 的 Bash、Linux 本地新临时根和 python3。历史 WSL `grant_denied` 首跑失败及复跑证据保留，根因仍未定位；本轮前置首跑通过不等于已修复。

### T036 回归中的许可时刻核对

按 US-016、FR-005、EX-10 核对 T032 的重启预留。先在 `internal/store/charge_test.go` 验证同一预留的账期和许可使用同一受信时刻，生效前拒绝且不占用，生效点才可预留。用本机测试替换单独模拟第二次读取回拨，和自然失败分开记录。双端反例已证实偏差。`internal/store/charge.go`、`grant.go`、`dispatch.go` 同一写事务内传递同一判定时刻，`switch.go` 独立检查仍取当次时间。公开入口不接收调用方时钟，每次新事务重核最新许可，不提前生效、不回退撤权。

放行前要求双端新反例、原费用用例、交接和桥诊断、普通及 race 全量通过，无新增跳过或数据竞争。保留历史桥故障及原诊断，未复现不作为已修复，若再现则按同次启动与管道证据定位。当前有失败时不以重复挑选通过替代修复。

### T036 验证调整与文件归属

**历史阶段仅处理两条桥测试的现场缺失**。沿用 US2 / US-016、P0、FR-004/006、SC-004、EX-09。T035 已完成，T036 当时仍受阻。T029 已完成的交付及其生产代码保持。已按本轮委托将诊断接入下列两个测试文件，替代此前的本机 overlay。按宪法 III–VI 复核，无新增权限、外部动作、业务状态或验收豁免。

| 文件 | 责任与限制 |
|---|---|
| `tests/integration/bridge_test.go` | 在原 `bridgeLauncher`、`TestBridgeProcessFixture`、`bridgeAwait` 和清理点记录阶段。只观察已有 Start、Wait、管道、发布、读取与上下文，不改生产监督器或桥。 |
| `tests/integration/bridge_diagnostics_test.go` | 新增仅测试可用的有界记录、脱敏输出与反例。先写能在旧夹具上执行的失败断言，验证缺失现场，再接入观察点。临时文件只在本次隔离根内。 |
| `internal/engine/handoff.go`、`internal/engine/handoff_test.go`、`internal/store/handoff.go` | 保留已有实现和覆盖，本次诊断不改。确证 T036 缺陷后另按反例处理。 |

父进程在进入启动器时分配序号，在首次创建子进程前建立关联，启动错误在被归一化前记录。子进程只向独立临时记录写入离散阶段，禁止占用 stdio 或用标记文件兼作诊断。启动错误在清理前记录类别、系统码及上下文，等待超时在原断言之前输出读取摘要和当时快照。失败时在关闭会话前及清理结束时分别取样，补入已有 Wait 的结果。正常清理引起的取消与首个错误分栏。诊断记录不可用时保留原错误和缺口，不增加重试、等待、进程控制或工具执行。并发回调只更新同步保护的有界数据，由测试所属协程输出。按[验证步骤](quickstart.md#t036-桥夹具失败诊断计划)核对，现场可取与原故障解决分别报告。

### B03 供应商管理

F02:T038 依赖 T036 与 F03:T038，覆盖 US-002、US-016（P0）。`internal/control/provider.go` 向原入口注册只读、指定、切换、许可和预算动作。仅经认证且与独立登记相符的维护者能访问。配置目录、被动观测和获准路径由宿主分别提供。`provider_test.go` 在本机连接上核对拒绝时的明细、变更次数、旧请求、并发撤销与迟到用量。

`internal/store/migrations/023_preferences.sql` 扩展管理操作类型并保存设备上的角色偏好。`preference.go` 和 `binding.go` 在首次绑定事务内处理当前偏好和单项指定，`internal/runner/observe.go` 在观测前选同一目标。`internal/provider/inspect.go` 复用代号校验。`internal/store/grant.go` 和 `switch.go` 合并入口指纹与已有领域摘要。Store 的 binding、charge、claude、codex、grant、usage、Engine 的 prepare 及集成 switch 迁移夹具同步更新。预算公开入口保留事务内系统时钟，包内测试独立控制跨事务修订时刻，以区分模式切换和回拨拒绝。初次指定保持 T024 的元数据语义，改选沿用 T035，交接和最终发送仍要各自核权。见[验证记录](quickstart.md#b03-供应商管理)。

### B07 原配置恢复

T037 对应 US2 / US-016（P0）、FR-004、FR-006、SC-004、AC-06、EX-09。沿用 T036 的原请求身份及 F03:T043 的恢复位置。

- `internal/engine/provider_recovery.go` 的 ProviderEval 复用 Eval 领取与最终决定。首次配置不足时按事件保留绑定和诊断。已有请求须匹配原身份及正文指纹。只在本轮已发送、未冻结且有完成事实时返回当前尝试的结构化建议。RecoverProvider 只交回授权核对结果与已提交检查点，不生成新尝试或执行工具。
- `internal/store/binding.go` 以预期修订限制恢复复核，`preference.go` 保持原管理入口语义。`dispatch.go` 在既有派工记录保存已消费位置、末位、送达与未知数量，`send.go` 在最终写事务重新取值。不拷贝原文，不增加表或迁移。
- `tests/integration/provider_recovery_test.go` 覆盖三投、竞争接续、游标变化、未知收件、重启、停止与迟到账单。已知进度与待办分别核实，缺少结果时不产生成功结论。

### B07 双角色接续

T039 对应 US-002、US-016（P0），覆盖 FR-001、FR-003–007、SC-001、SC-003–005、AC-01、AC-02、AC-06、EX-09、EX-10 的隔离部分。直接前置为 T037、T038 与 F03:T035。

- `internal/runner/roles.go` 在受信 Session 上按原角色选择适配器。OpenSyntheticRole 只初始化双向协议并核对会话。Dispatch 通过 T034 在最终事务提交后同步交接给固定的进程内接收方。仅在原发送已确认时，才在无账号测试进程中回放同一输入。进程读写、回显与工具不占用交付写连接。回放失败保留已发事实，不能以补证为由重放。
- RoleInput 按原工单、位置、触发事件、设备和会话核对检查点。缺回执保持未知。只有当前 Worker 单独提交进展才推进消费位置。工具沿用 MCP 原调用键。角色切换不发起工具或重放已发请求。
- `internal/provider/reconcile.go` 核对固定接收方与独立来源证据，`internal/store/usage.go` 和 `send.go` 分别处理账单后到和先到。接收记录不能填补缺失的来源。即使池内两个账户均已授权，证据冲突也冻结原修订。
- `tests/integration/roles_test.go` 验证两类真实测试进程、四种角色搭配、未知与并发、撤权和切换。`internal/store/usage_test.go` 在回执事务重建费用先到顺序。未新增真实启动器、CLI、远端通道或数据库迁移。

### T041 当前精确 Codex 版本的隔离兼容

2026-12-20，用户明确选择 `0.179.0-alpha.5.1` 作为本次隔离兼容对象。默认声明、原退出和清理已由 [EVID:T005](quickstart.md#f02t040-codex-默认响应与通知声明补证)补录。直接前置为 T027、T039；真实准入 T040 不作为隔离代码依赖，原版启动器和未验出口继续禁用。

`internal/provider/codex.go` 提供不可变的两份精确版本判断，适配器构造与 `internal/store/session.go` 的原角色校验复用它，不接受范围、别名或其他 alpha 构建。适配器仅保留受信宿主传入的连接版本以选择对应默认文本行为，不从 userAgent 或 Thread.cliVersion 推断安装版本，不改变检查点、迁移、工作身份或费用账本。

新版本声明可默认采用自动审批审查。该分支的 thread/start 和 thread/resume 必须明确请求 `approvalsReviewer=user`；原响应须匹配 untrusted、user、readOnly 及禁用网络。缺失、畸形、别名、自动审查或扩大沙箱时持久阻断，原 Thread 通知不能替代设置响应。旧版本保持既有行为。其余轮次、输入关联、历史、用量、否定审批及实验能力关闭沿用原默认文本契约。

`internal/provider/testdata/codex_desktop_default.json` 仅保存原公开声明的最小字段集合、枚举和来源摘要；`codex_desktop_test.go` 使用合成值贯穿生命周期及拒绝设置，避免依靠版本字符串单独放行。`tests/integration/codex_desktop_roles_test.go` 复用受信无账号角色进程、真实 Store 与临时 Git；现有桥夹具仅按本次合成版本提供默认设置响应。核两角色、实际接收、三投、停止、未知版本零启动及原退出。

先在未改产品代码的副本验证有效新版本被构造和角色入口拒绝，再实现并做双端定向。共享角色校验及审批设置是风险点，三轮 race 覆盖原 Codex、角色和桥；批末在相同最终源码完成普通/race 全量、模块、vet、格式、SDD、工具和文档检查。任务、代码、测试和证据作为一个 F02:T041 中文本地提交。仅隔离开发，不执行原版客户端、账号、模型、付费 API、真实仓库或渠道操作；完成不勾选 T040。

本轮共同回归在 `TestModelExitLostReceipt` 的重启后撤销许可处出现首错，原错误与取时诊断保留。`tests/integration/model_exit_test.go` 仅将该回执用例置于稳定合成时间中，继续核意图回滚、未知回执、重启零重发、在途预留及单次迟到结算；许可生效前的保守拒绝用隔离覆盖层另验。费用实现与生产时钟不作修改，首次失败缺少同步取时证据，不断言历史根因。此测试变化后重跑受影响用例与双端最终全量。

### 规划与既有实验

```text
specs/002-provider-subscription/
├── spec.md                       # 两条 P0 故事和五项澄清
├── checklists/requirements.md    # 规格质量检查
├── plan.md                       # 当前计划与设计门槛
├── tasks.md                      # 离线记录、生产任务与真实联验门槛
├── research.md                   # 上游资料、决策与局限
├── data-model.md                 # 绑定、授权、调用与预算状态
├── contracts/
│   ├── provider-routing.md       # 管理与 Runner 操作语义
│   └── budget-cases.json         # 可复用的静态输入与预期
└── quickstart.md                 # 验证方法、证据与未覆盖项
```

**已实现的隔离实验**：`spikes/provider_subscription/`。`demo.py` 串起两张工单和可计数的模拟出口，`routing.py` 处理选择、交接和权限复核，`ledger.py` 保存调用与预留；`test_routing.py` 和 `test_ledger.py` 分别断言旅程结果和并发恢复。只读复用上述 JSON，不依赖 F01 实验内部实现。与真实后台分开，避免将模拟凭据、实验账本或测试出口带入生产。

[任务清单](tasks.md)将两条故事的离线交付和真实联验分开。离线实验以工作键模拟一张工单，只使用预分类的合成资料、单路径分项授权和 UTC 自然日的美元分账本。真实服务的费用上界、强制出口、凭据隔离和远程恢复仍需另行验证，详见[证据记录](quickstart.md)。
