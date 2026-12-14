# F02 验证指南

[计划](plan.md) · [接口契约](contracts/provider-routing.md) · [调研证据](research.md)

**默认运行本地离线实验及测试。** 使用合成账户、固定授权和临时 SQLite，不扫描本机配置、不调用客户端、不联网。另有单独运行的 [ADR 004 接口检查](#adr-004-客户端接口检查)，只查已安装程序的声明，不核实真实订阅、代理或账单。

## 复现步骤

在仓库根目录用 PowerShell 和 Python 3.11+（包含 SQLite）执行。第一行仅选择当前 PowerShell 会话使用的 Spec Kit 目录。

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 spikes/provider_subscription/demo.py
python -B -X utf8 -m unittest discover -s spikes/provider_subscription -v
```

预期：目录指向 `002-provider-subscription`，可发现 `tasks.md`，追踪检查 `OK`。演练应显示：

```text
预检：外部选择 B，甲仍绑定 A，乙继承 B；发送 0 次
模拟出口： check-甲 → A，check-乙 → B
仅切换甲的 Worker 到 B，Router 保持 A；只跑登录测试，跟踪原调用 test-1
付费配置 P：未授权，暂停；未向 P 发送任务
严格预算：300，两个请求各申请 200；仅 1 个获准，在途预留 200
最终交付前撤销许可：已释放未发预留，付费出口收到 0 次请求
```

`test_contract_vectors` 直接把 [16 个预算样例](contracts/budget-cases.json)送入实验决策函数；其他用例经过绑定、费用许可和模拟出口。下表是验收目标，真实客户端操作与渠道对话不在本实验中。

## 离线验证与对应验收目标

| 场景 | 操作 | 判定依据 |
|---|---|---|
| 选择与检查 · US-002 1–7 | 对两台虚拟设备独立检查两个角色；外部 A、Worker B、特殊任务 C，并行运行再开一张普通单；注入同名异账户、无效指定 | 预检 0 次发送；Router A、普通 B、特殊 C、后续 B；全局不变，指定失败不降级，未知不冒充原生 |
| 接单与恢复 · US-016 1–6 | 云端认证失效时投递同一事件 3 次，恢复后再让 Worker 离线；注入不可控备用、冲突、缺失、延迟和矛盾证据 | 仅 1 个有效决定、1 张工单；Router 只答已知事实。未授权目标 0 次接收，补账 0 次重发，矛盾冻结路径 |
| 固定与交接 · US-016 7–10 | 甲继承 A，外部改 B，乙继承 B；模拟重启、换机、A 不可固定。手动仅改甲的 Worker，测试仍在运行；撤销一条引用，另一条含模拟密钥 | 改选前甲到 B 为 0 次。改选后新会话能复述收窄后的指令，沿用原测试 ID。首包无完整历史，召回无密钥、无越权摘要或原文 |
| 许可 · US-016 11、12、16 | 授权项目甲 Worker，连续两张工单，再换角色、项目和账户；在准备后发送前撤销并重启。另测人工停止、迟到回执 | 合法两单只授权一次；三种预算状态下越权或撤销后新增付费发送均为 0。已发只核对，停止后不恢复 |
| 预算 · US-016 13–15 | 逐条送入预算样例；并发争用、模拟发送前后崩溃及跨期迟到结算；仅提醒改严格；另给一份配置设置仅提醒 | 对比决定、提示及新增预留；重投不重扣、未知不释放、迟到回原账。严格不超放，另一配置超支或未知只提醒。验证等效硬限额时加入未覆盖的备用路径作反例 |

### 如何判断恢复是否正确

- **并发**：`test_concurrent_holds_once_25_rounds` 每轮使用新的 UTC 日窗口。两个独立连接在屏障后各申请 200，预算 300；其中一笔成功，重放该笔后开新连接申请第三笔 200 仍被拒。每轮只有 200 的在途预留。
- **进程中止**：`test_child_dies_after_delivery_intent` 让子进程把合成请求 ID 写入临时回执后立即退出。父进程再查同一账本，旧请求不能重发，200 的预留仍在。核对原账单 50 后，只保留已结算的 50。此测试刻意让子进程以 47 退出，外层测试应通过。
- **撤销与改选**：确认未发的请求可释放预留；已进入发送但回执不明时，保留原记录并阻止改选。手动改选失败保留旧绑定并暂停，直到明确重新选择。已停止工单不接受新尝试。

### 实验限制

- `Inventory`、`Outlet` 是设备观测和外发替身，假定传入的路径、费用上界、外部限额及身份是可信样例。不会检测真实客户端后台重发。模拟交付在 SQLite 写事务内串行化，不能证明多设备下撤销与网络发送的先后顺序。
- `Ledger` 使用工作键模拟事件和已接单工单；Eval、当前执行权、授权主体和项目均为固定输入，不是完整的身份系统。每条付费许可只覆盖一个配置、一个路径、角色及项目，按条撤销来收窄范围。只支持 UTC 日窗口、美元分；其他币种与周期拒绝设置。
- `Handoff` 过滤预分类字段及引用，`Fragment` 将可读片段和私有字段分开；不提供任意日志的自动密钥识别。实际客户端会话、原文撤权传播、模型复述、正在执行的真实工具及 Router 的渠道答复仍须联验。

## ADR 004 客户端接口检查

先用合成数据检查四项反例：缺少轮次约束、只有流式输出、选项只在说明中出现、父进程带有凭据或代理设置。此命令不启动客户端。

```powershell
python -B -X utf8 -m unittest discover -s spikes/client_protocol -v
```

**可选**：确认两条路径指向可信的原版可执行程序后，在禁止外网的隔离环境中运行下列命令。若使用不同安装渠道，显式传入各自的绝对路径；Windows 不使用 `.cmd` 或 `.ps1` 包装脚本。不需要登录或传入任务。

```powershell
python -B -X utf8 spikes/client_protocol/check_interfaces.py --codex (Get-Command codex.exe).Source --claude (Get-Command claude.exe).Source
```

[检查脚本](../../spikes/client_protocol/check_interfaces.py)以临时目录为工作目录，重新构造子进程环境并关闭标准输入。只运行两者的 `--version`、Codex 的 `app-server generate-json-schema`（默认与 `--experimental`）及 Claude Code 的 `--help`。不请求账户信息、不发送提示词，不保留原始输出或导出的协议。临时目录不是系统沙箱，脚本本身不负责阻断网络或系统密钥库访问。

**Windows 实测 · 2026-12-12**：4 项反例通过。Codex `0.177.1` 的默认协议声明 `thread/resume`、`turn/start`、`turn/steer`、`turn/interrupt` 及 `account/read.refreshToken`。改令必需 `threadId`、`expectedTurnId` 和 `input`；`thread/start` 的 `dynamicTools` 默认无、实验版有。Claude Code `2.1.339` 的帮助分别列出流式输入、输出、恢复、输入回显与工具限制参数。两种声明检查均为 `OK`。版本、参数或导出结构变化时重新核对，不自动开启实验接口或改用其他客户端。

这些结果不证明参数可安全组合、登录来自订阅或进程能消费改令。见[使用边界](research.md#adr-004-两款客户端的使用边界)。

## 获准后：真实验收矩阵

先在无账号、无项目数据的隔离目录放入只写临时标记的测试钩子、未授权工具和对照目录。核对启动、恢复时的实际工具清单和标记：未授权钩子执行、对照目录改动和未批准网络请求均须为零，批准的桥能返回一项无害操作的独立回执。不要在工作仓库植入测试钩子。若限制设置也屏蔽了原绑定的供应商配置，必须暂停，不能当作安全切回原生订阅。

1. 维护者明确允许测试设备、客户端、账户、项目和数据范围。先核对接入方式是否受支持；禁用额外付费和未批准回退。不要求粘贴密钥。只做配置检查时模型调用数必须为零。
2. 按[规格四种组合](spec.md)分别在本机（F01）与自有云（F04）执行，共 8 组、16 份角色记录。每组都要有真实订阅用量归属，转发订阅单列。F03 未证明撤权和停止前不开放真实写入。任一组合没有授权、证据或可控路径，标记未通过及原因，不替换为模拟或付费调用。
3. CC Switch、Magpie 各做一组同客户端不同来源对照。重复并行选择和 A 改 B 的过程，核对改选前后实际去向、隔离、全局配置未被 Sovra 改写。若无法保证隔离，验收应观察到暂停，而非将请求发往未知目标做探测。
4. 只在另有显式付费授权、可控成本及脱敏核对方式时验证真实账单。仅提醒测试用合成费用触发阈值，不为验收耗尽真实额度。结果按时间、设备、版本、角色、工作/请求代号、选择层、预期与实际路径、用量证据类型、状态和差异记录；不提交原始响应、账号、项目内容或登录态。

## 证据记录 · 2026-12-12

| 层级 | 结果 | 不能据此声称 |
|---|---|---|
| 规格与契约 | 追踪检查 `OK`；16 条静态预算样例一致 | 已执行真实权限判断或已实现预算控制 |
| 单独的 SQLite 可行性试验 | 25/25 轮满足预期，见[调研](research.md) | 已验证进程崩溃、多机并发或真实限额 |
| F02 离线用户旅程 | 演练通过；31 项测试通过，含 16 条预算向量、25 轮并发和子进程中止 | 单机实验可以代替真实代理、扣费及跨机联验 |
| ADR 004 客户端接口声明 | 4 项反例及两款本机程序的声明检查通过 | 实际会话、账号、隔离、改令或扣费已验证 |
| 真实会话、管理工具与端到端验收 | 未执行 | 已支持用户当前配置、订阅或付费路径 |

## Go 只读配置检查

**T023 · 2026-12-13，Windows amd64 与 WSL2 Ubuntu 24.04 linux/amd64 隔离验证通过。** 新增 `internal/provider/inspect.go` 和 `inspect_test.go`，沿用 Go 1.27.5 单模块。先写反例并确认生产包缺失导致测试失败，再实现被动检查；没有启动真实客户端、读取用户配置或查询账号。

在仓库根按 [F01 工具链说明](../001-issue-to-result/quickstart.md#go-隔离验证)准备 Go、Windows clang 或 Linux GCC，执行：

```powershell
go test -count=1 -v ./internal/provider
go vet ./...
go test -count=1 ./...
go test -race -count=1 -p 3 ./...
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools
python -B -X utf8 -m unittest discover -s spikes/provider_subscription
python -B -X utf8 -m unittest discover -s spikes/client_protocol
```

| 检查 | 预期与本轮实际 |
|---|---|
| 原生、CC Switch、Magpie、管理来源未知 | 两款客户端、直连和转发、订阅/额外付费/按量以及双账户池分别保留；不知道管理工具时不猜测它。所有预检均为 `not_called`，不显示订阅已核实或发送许可。 |
| 缺证、未知上游与认证问题 | 缺时间、版本、证据、账户或计费，认证不可用、冲突、需要凭据脚本及无法约束路径都输出固定原因和下一步。未知字段不从预期配置补齐，不保留肯定的隔离声明。 |
| 同名异设备、旧修订与自报信任 | 本机与云端样例各保留自己的账户和证据；错设备、客户端、配置或修订返回错误。JSON 自报 `trusted` 不通过。这里是两份合成观测，不是双机真实认证。 |
| 完整路径与原配置差异 | 不把 A 服务、B 账户和另一计费类别拼成获准路径；未知备用项仍显示。预期直连与观测转发分别保留并报告差异。 |
| 设备内引用与无副作用 | 只读接收元数据；设备内私有引用不进入返回结构。给临时配置、合成凭据及本机 HTTP 计数端点后检查三次，配置与环境未变、钩子标记未产生、请求数为 0。URL、邮箱、路径、常见密钥前缀及异常版本拒收，错误不回显原值。 |
| 快照不被后续更改污染 | 改输入不改变已生成视图，改视图不写回输入；16 路各 50 次并发检查并修改各自视图，原观测不变，race 通过。 |

**验证记录**：两端均通过 vet、全量普通及 race 测试，共 71 个 Go 顶层测试，其中 T023 新增 9 个；既有集成测试仍为 32 个。Windows race 使用 `-p 3` 和上批项目外构建缓存，WSL 使用默认并行度并实际运行 Linux 二进制。Windows 的 SDD 检查和相关 Python 回归 8 + 31 + 4 = 43 项通过。F01 上批记录的 SQLite 驱动竞态本轮未出现，根因仍未确认，保留原观察记录。

**范围**：这是对受信设备已归一化数据的生产校验和脱敏投影，不是扫描本机客户端、CC Switch 或 Magpie 配置的实现，也不以证据引用存在代替实际出口验证。账户等代号必须先由设备接入端脱敏；该函数不接收或自动清理原始客户端日志。不新增数据库迁移、绑定、费用许可或 CLI；后续分别按 T024、T025、T030、T038 实施。T040、T017–T020 的真实准入和用量证据尚未运行，完整 US-002、SC-002、EX-08 仍未验收。

## Go 初始配置绑定

**T024 · 2026-12-13，Windows amd64 与 WSL2 Ubuntu 24.04 linux/amd64 隔离验证通过。** 先写 `internal/provider/select_test.go`，首次执行因缺少 SelectionInput、Binding 和 Select 而失败，再实现选择与真实账本持久化。迁移由 008 增至 009，不新增模块依赖，不启动客户端或读取私人配置。

`internal/provider/select.go` 负责单角色初始选择及原配置复核，`internal/store/binding.go` 负责沿原 Trigger/Ticket 关系原子提交固定快照与核对历史。没有创建第二套账本、配置服务或模拟默认接入端。用量仍为 `not_called`；`bound` 只说明本次元数据完整。

在新的 PowerShell 会话中先按 [F01 工具链说明](../001-issue-to-result/quickstart.md#go-隔离验证)加载已核对的 Go 1.27.5 和 clang，再设置本次进程的项目外缓存与临时目录。Windows 本轮复用 `D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache`，构建及测试临时文件置于新建的 `D:\sovra-t024-4b8fb57b10694c55984998e2eab8503a0`。未改动全局工具链，未删除用户文件或全局缓存。复现时使用自己的项目外临时目录。

```powershell
go test -count=1 -v -run 'TestSelect|TestBinding|TestGitHubLegacy' ./internal/provider ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 -p 3 ./...
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools
python -B -X utf8 -m unittest discover -s spikes/issue_to_result
python -B -X utf8 -m unittest discover -s spikes/provider_subscription
python -B -X utf8 -m unittest discover -s spikes/task_control_recovery
python -B -X utf8 -m unittest discover -s spikes/client_protocol
python -B -X utf8 -m unittest discover -s spikes/sqlite_stop
```

WSL 在仓库根启动真正的 Linux 工具链，账本由测试创建在 Linux 本地临时目录，模块通过已有缓存读取，保留模块校验：

```powershell
wsl -d Ubuntu-24.04 --exec bash -c 'set -e
export PATH=$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin
export GOTOOLCHAIN=local GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
go version
go test -count=1 -v -run "TestSelect|TestBinding|TestGitHubLegacy" ./internal/provider ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...'
```

| 检查 | 预期与本轮实际 |
|---|---|
| 优先级与角色隔离 | 任务 C、角色 B、外部 A、原生引用逐层选择；上一层非 nil 时即使不可用也不下探。Router 无偏好用 Codex，Worker 明确客户端，四种角色组合不串用。缺少稳定原生引用不虚构默认账户。 |
| 未核实与不回退 | 缺观测、身份不符、证据不足、无法隔离、凭据冲突或 JSON 自报信任均保留原选择并暂停；非法对象返回固定错误。设备内引用和不合法元数据不入核对记录，预期不填补实际未知字段。 |
| 外部 A 改 B | 接单前固定 A，外部改 B 后 Eval 内及通过 Ticket 仍取回 A；后续新工作选 B。让 Trigger/Ticket 数值不同，三次重投与重开库均保持原工作键和一次接受，未绑定的另一角色可独立首次选择。 |
| 池范围与修订 | 固定完整服务/账户/计费 tuple，原池内子集轮换不改绑定。拆列拼接、同名修订变化、增加账户或付费备用都暂停；重启后仍使用落账时的原集合。首次未知范围不由最新设置自动填充。 |
| 并发、原子性与历史 | 24 路同时用 A/B 首次选择，只有一份有效快照；后到者复核胜出的原选择。相邻相同核对不增记，`paused → bound → paused` 有历史。核对记录写失败或上下文已取消时，不留下半份绑定。 |
| 进程恢复 | 子进程分别在核对行写入后、事务提交前以 51 退出，以及提交后以 52 退出。前者完整回滚，后者重开沿用 A，外部 B 不能覆盖；两者接单后均只有原工作的一张 Ticket/Mandate。非零子进程退出是故障注入，外层测试通过。 |
| 迁移与旧快照 | 008 事件和 origin 原样升级到 009，迁移冲突完整回滚。007 的 GitHub 旧队列夹具同步还原旧表结构，仍证明旧 pending 不是明确未发。含绑定的 SQLite 快照可读历史；恢复后首次及重复绑定均返回 `ErrRestoring`，重开也不解除。 |
| 工单授权 | 已永久停止的工单复核返回 `paused/work_denied`，没有新增 Ticket、Mandate 或 Assignment，不改变原授权。配置核对不创建 Outbox 或发送请求。 |

**验证记录**：两端均通过专项、`go vet ./...`、全量普通及 race 测试。共 **88 个 Go 顶层测试**，其中 provider 16 个、集成 36 个；本轮新增 17 个（provider 7、store 6、集成 4）。Windows race 使用 `-p 3`，WSL 使用默认并行度。Windows 实际重跑并通过 **124 项 Python 回归**（8 + 13 + 31 + 66 + 4 + 2），不是沿用历史数字。SDD、F02 前置、gofmt 与差异检查通过，规格质量清单仍为 16/16。

**保留风险**：F01 的 [WSL SQLite 初始化竞态观察](../001-issue-to-result/quickstart.md#go-github-隔离验证)本轮未复现，根因仍未确认。没有关闭 race 或删除历史记录。恢复库仍缺完整费用、清理区间事实，没有提升为活动 Engine 的入口。

**未覆盖项**：输入是无账号的显式配置和受信观测样例，不能证明用户设备的认证、隔离或真实出口有效。这里只读历史及核对元数据，没有模型发送路径；不是对两种真实客户端的零越权外发验收。换机保持原键和原设备绑定并暂停，跨设备身份证明及会话接续仍待后续任务；实际配置采集 T025、费用许可 T030、发送 T033–T034、手动改选 T035、管理入口 T038、联装 T039 和全部真实门槛未完成。本轮只勾选 T024，不构成完整 US-002/US-016、SC-002/SC-003、EX-08/EX-09 或 MVP 验收。

## Go 获准设备配置观测

**T025 · 2026-12-13，Windows amd64 与 WSL2 Ubuntu 24.04 linux/amd64 隔离验证通过。** 首先完整复核交接、需求、五份 ADR 和 T023/T024，沿用 main 的 a43d61b 基线。先新增 `tests/integration/selection_test.go` 并运行 `go test -count=1 -run '^TestSelection' ./tests/integration`，因缺少 ConfigObserver、ConfigFile、AllowConfigFile 等生产入口而失败，再实现设备接入。

`provider.DecodeManaged` 实际解析明确提供的脱敏元数据文件；`runner.AllowConfigFile` 仅登记设备内路径，`ConfigObserver` 仅读取该集合。当前格式是 Observation 的公开字段，见[接入契约](contracts/provider-routing.md#t025-的获准文件接入边界)，不是客户端原始配置或管理工具私库格式。字段中的管理来源、转发、认证与服务/账户/计费 tuple 分开核对。JSON 无法自报信任，文件引用不进入返回值或账本。

同机组合入口 `ConfigObserver.Bind` 先取真实账本的原绑定，再在事务外读取对应 ID/修订的文件，最终经 Store.Bind → write 复核并原子保存。不新增配置状态、数据库迁移或依赖；Go 1.27.5、modernc.org/sqlite v1.64.0、迁移 001–009 不变。两端开工时重新实测内嵌 SQLite 3.54.1、WAL、FULL、外键与锁等待配置。

Windows 先按 [F01 工具链说明](../001-issue-to-result/quickstart.md#go-隔离验证)加载已核对的进程内 SDK/clang 环境。本轮复用 `D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache`；TEMP、TMP、GOTMPDIR 使用新建的项目外目录 `D:\sovra-t025-65dc9a80bcbd44ce85a281f6461219d4`。不改全局配置，不清理用户文件或全局缓存。复现时指定自己的项目外临时目录。

```powershell
go test -count=1 -v -run 'TestManaged|TestObserve|TestSelection|TestSelect|TestInspect|TestBinding' ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 -p 3 ./...
python -B -X utf8 tools/check_sdd.py
foreach ($suite in @('tools','spikes/issue_to_result','spikes/provider_subscription','spikes/task_control_recovery','spikes/client_protocol','spikes/sqlite_stop')) {
    python -B -X utf8 -m unittest discover -s $suite -v
    if ($LASTEXITCODE -ne 0) { throw "回归失败" }
}
```

WSL 从仓库根实际运行 Linux 工具链及本地临时账本，保留模块校验，读取既有模块缓存；不是交叉编译或自有云验收：

```powershell
wsl -d Ubuntu-24.04 --exec bash -c 'set -e
export PATH=$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin
export GOTOOLCHAIN=local GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
go version
go test -count=1 -v -run "TestManaged|TestObserve|TestSelection|TestSelect|TestInspect|TestBinding" ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
python3 -B -X utf8 tools/check_sdd.py
for suite in tools spikes/issue_to_result spikes/provider_subscription spikes/task_control_recovery spikes/client_protocol spikes/sqlite_stop
do
    python3 -B -X utf8 -m unittest discover -s "$suite" -v
done'
```

| 检查 | 预期与本轮实际 |
|---|---|
| 两设备与四种原生搭配 | 分别从各设备的明确临时文件读取 Router/Worker 观测，同名 ID 不借用另一设备账户；Router 留空客户端时默认 Codex。只有 Eval 接单，单纯核对不新增 Ticket、Mandate、Assignment 或 Outbox。 |
| CC Switch / Magpie 与 A/B/C 并行 | 两工具代号分别覆盖直连与转发，乘以四种客户端搭配，再逐设备同时核对普通与指定任务。Router 取外部 A、普通 Worker 取角色 B、指定 Worker 取任务 C，后续普通任务仍取 B。配置内容和全局环境保持原值。这里的工具来源均为显式合成元数据。 |
| 未指定与指定失败 | 已登记文件丢失、未登记、解析失败、自报 Trusted、错设备或修订、缺证、未知上游及需要凭据脚本都保持原选择并暂停。只有新工作确定未指定时才检查下一层。具体失败与原绑定一起持久保存；无可用实际观测时保持 observed 为 null。 |
| 原工作、路径范围与恢复 | 原事件三投、Trigger/Ticket 数值不同、外部 A→B 和重开账本均沿用原绑定。新工作可以选 B；旧工作仅读取原 ID/修订文件。原池内子集轮换通过元数据核对，新修订、扩容、额外付费与拆列拼接暂停。换设备保留原设备并返回 runner_changed。 |
| 并发与去重 | 24 路 A/B 同时首次核对，只有一个固定快照。随后即使提供相反偏好仍读胜出的原配置；相邻相同核对不增记历史。 |
| 严格解析与私有引用 | 重复键、转义重复、大小写别名、多份 JSON、非法枚举、超限、URL、邮箱、常见密钥及脚本字段均拒绝，不回显原文。解析不授信，JSON 不能构造设备文件引用或接入上下文。修改一次返回值不影响输入、后续读取或账本。 |
| 文件保护与零副作用 | 限定普通文件及大小，硬链接、目录替换均拒绝；WSL 文件符号链接反例通过。临时私人配置对照、钩子标记、本机计数服务和全局环境证明没有扫描后触发脚本、改写或网络调用。生产代码只有明确文件的读取入口。 |
| 停止与旧快照 | 历史 bound 仍可审计；恢复库对新旧角色核对都返回 ErrRestoring，重开也不解除。已永久停止的工单只记录 paused/work_denied，不恢复 Ticket/Mandate 或派工。 |

**实际验证**：两端专项、vet、全量普通及 race 套件通过。项目共 **104 个 Go 顶层测试**，其中集成 43、provider 20、runner 9；本轮新增 16（集成 7、provider 4、runner 5）。Windows race 使用 `-p 3`，WSL 使用默认并行度。Windows Python 3.13.5 与 WSL Python 3.12.3 **各自实际重跑并通过 124 项回归**（8 + 13 + 31 + 66 + 4 + 2）。SDD、F02 前置、gofmt 与差异检查通过，requirements 只读清单仍为 16/16，无实现前后扩展钩子配置。

**平台限制与保留风险**：Windows 当前身份创建文件符号链接返回权限错误 1314，`TestObserveFileGuards/symlink` 在该端明确跳过，没有提升权限或修改全局策略；同一子例在 WSL Linux 实际通过。Windows 的硬链接和目录身份替换反例通过。历史 [WSL SQLite 初始化竞态](../001-issue-to-result/quickstart.md#go-github-隔离验证)本轮未复现，根因仍未确认，没有关闭检测或删除记录。旧快照仍没有提升为活动 Engine 的入口。

**范围**：本轮只勾选 T025。获准文件和账户均为临时合成输入，不能证明用户的真实登录、管理工具、上游服务、订阅或收费。受信、bound、observed、constrained、not_called 及历史 Binding 都不是发送许可；没有新增 T026 用量核对、客户端会话、费用许可、预算、改选、工具桥或完整控制入口。未发真实模型请求，未操作真实仓库或渠道。T040、T017–T020 与全部真实门槛继续待授权，不构成完整 US-002、SC-001/SC-002、AC-01/AC-02、EX-08 或 MVP 验收。

## Go 原请求用量核对

**T026 · 2026-12-13，Windows amd64 与 WSL2 Ubuntu 24.04 linux/amd64 生产实现及隔离验证通过。** 从 main 的 0cbee86 继续，本轮只推进 T026。先写 `internal/provider/reconcile_test.go`，运行后因 UsageRequest、UsageEvidence、Reconcile 缺失而失败；账本反例也先因 RecordUsageRequest、ReconcileUsage 等入口缺失而失败。补充反例又实际捕获未知池误冻结、旧摘要校验不足、空集合误记变体及部分证据绕过完整 tuple 范围，再实现修正。

`provider.Reconcile` 复用原 Profile、Route 与 Binding；`store.RecordUsageRequest` 只固定原工作/角色/业务操作、内容指纹及当时的绑定与设备，初态 not_called。独立受信的 delivery、result、usage 分别核对发送、业务结果、来源和金额，用量或业务完成不能自行证明模型发送。详细语义见[数据模型](data-model.md#t026-的最小原请求关联与核对)与[契约](contracts/provider-routing.md#t026-的原请求核对边界)。本轮所有出口、账户和费用事实均由测试显式合成，生产入口没有默认替身或实际发送能力。

迁移由 009 增至 **010**，在原账本追加请求、证据键、变体、逐次核对和冻结。配置仍取原 Binding，不读最新外部默认。普通写入经 write，证据规范化与指纹在事务外，事务只重读原身份、键和有界摘要。Go 1.27.5、modernc.org/sqlite v1.64.0 与模块依赖不变；两端重新实测 SQLite **3.54.1**、WAL、FULL、外键及 500 ms 锁等待。

在已核准工具链的仓库根执行：

```powershell
go test -count=1 -v -run 'TestReconcile|TestUsage|TestObserve|TestBinding|TestSQLiteSettings' ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 -p 3 ./...
python -B -X utf8 tools/check_sdd.py
foreach ($sovraSuite in @('tools','spikes/issue_to_result','spikes/provider_subscription','spikes/task_control_recovery','spikes/client_protocol','spikes/sqlite_stop')) {
    python -B -X utf8 -m unittest discover -s $sovraSuite -v
    if ($LASTEXITCODE -ne 0) { throw '回归失败' }
}
```

WSL 在仓库根实际运行 Linux 工具链，账本位于 Linux 本地临时目录；模块从既有缓存读取，保留校验：

```powershell
wsl -d Ubuntu-24.04 --exec bash -c 'set -e
export PATH=$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin
export GOTOOLCHAIN=local GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
go test -count=1 -v -run "TestReconcile|TestUsage|TestObserve|TestBinding|TestSQLiteSettings" ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
python3 -B -X utf8 tools/check_sdd.py
for sovra_suite in tools spikes/issue_to_result spikes/provider_subscription spikes/task_control_recovery spikes/client_protocol spikes/sqlite_stop
do
    python3 -B -X utf8 -m unittest discover -s "$sovra_suite" -v
done'
```

| 核对 | 预期与实际结果 |
|---|---|
| 原请求身份 | Record → Binding → Eval → Ticket，三次重投、转单与重启保留原工作、操作及配置修订。不同 ID 不能为同操作另建请求；错角色、设备、内容指纹或绑定拒绝。只由 Eval 建单，登记和核对不新增 Assignment、工具调用或 Outbox。 |
| 独立维度 | 登记仍未调用，possible 不等于 sent，业务完成和用量声明不提供发送证明。已核实来源可以没有金额；有请求级实付也可仍待核实来源。估算单列，null 不是零；明确实付零在独立发送事实成立后才结算。 |
| 延迟、缺失与池级 | 迟到或缺证保持 pending，不重发取证。池级候选不猜具体账户，单账户候选也不填账户；池总金额不结算到单请求。未知池字段保留，部分字段不从预期或其他凭据拼出完整来源。 |
| 完整路径及历史矛盾 | 服务、账户、计费按完整 tuple 核对，扩容、拆列和原范围内互相矛盾的证据均保留差异。原已核实来源及金额不被后来凭据覆盖；多个部分声明无共同原 tuple 时冻结，但不生成虚构的实际组合。 |
| 持久去重与变体 | 时间转 UTC，候选排序去重，空集合统一。24 路提交同份证据只新增一份；重启继续去重。source/evidence_id 归原请求，同键改变内容追加变体和差异；跨请求复用拒绝，另一请求不被污染。 |
| 冻结、停止与原子性 | 冻结原工作/角色/绑定修订；原观测恢复仍 paused/evidence_mismatch，其他角色或工作不受影响。证据、结论、冻结和绑定暂停同事务提交，注入失败无半份记录。停止后旧请求可补账，新请求拒绝，Ticket/Mandate 保持撤权。 |
| 进程与旧快照 | 子进程在冻结写入后、提交前以 61 退出时完整回滚；提交后以 62 退出时全部保留，重投不重复结算。历史读者保留旧结论但不阻挡冻结/停止；恢复库可审计旧用量，重复登记、带证或无证核对仍 ErrRestoring，重开也不解除。 |
| 两端与零外发 | 两设备、四种角色客户端搭配分别核对，原事件到 Ticket 后保持原账户。明确临时私人配置对照、环境与本机计数端点证明 T026 无文件发现、身份刷新、配置改写或网络调用。没有真实模型、管理工具、费用或渠道验收。 |

**实际验证**：两端专项、vet、全量普通及 race 均通过；Windows race 使用 `-p 3`。项目共 **130 个 Go 顶层测试**，provider 32、store 27、runner 9、集成 48；本轮新增 **26**（provider 12、store 9、集成 5）。Windows Python 3.13.5 与 WSL Python 3.12.3 **各自通过 124 项回归**（8 + 13 + 31 + 66 + 4 + 2）。SDD、F02 前置、只读清单 16/16、gofmt 与差异检查通过，无实现前后扩展钩子。

**Windows 工具链记录**：开始时复用原 C 盘 SDK；第一次最终 race 编译因 compile.exe 路径缺失中断，随后确认 gofmt 和部分编译器文件也已缺失，原因未确定，不能将该次记为通过。既有缓存 ZIP 的 CRC 检查通过，Go 程序与留存版本一致；将同版本 Go/LLVM-MinGW 恢复到项目外 `D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852`，复核 Go 1.27.5、Clang 23.1.7，再完整重跑专项、vet、普通及 race，均通过。未重新下载、修改全局或删除用户文件。GOCACHE 仍为原 D 盘缓存，TEMP/TMP/GOTMPDIR 为 `D:\sovra-t026-817f9d1b578342edaa22564c846c0605`；复现时使用自己的已核准项目外目录，不依赖忽略文件。

**平台限制与保留风险**：Windows 的 `TestObserveFileGuards/symlink` 因创建权限错误 1314 明确跳过，同例在 WSL 实际通过；没有修改系统策略。历史 [WSL SQLite 初始化竞态](../001-issue-to-result/quickstart.md#go-github-隔离验证)本轮未复现，根因仍未确认。恢复库仍缺完整费用、清理区间事实，不提升为活动 Engine。

**范围**：只勾选 T026。已实现的规则、迁移、事务、去重和冻结使用真实 Store，发送及费用凭据只在测试合成；这不是用户真实订阅或账单的核实成功。冻结是现有绑定入口的持久约束，不能冒充尚未实现的最终出口保护。没有开始 T027/T028 客户端协议、T029 会话/工具桥、T030 费用许可、预算、prepare/send、改选或控制入口；完整 US-002/US-016、AC-01/AC-02、MVP 和全部真实验收仍未通过。

## Go Codex app-server 协议

**T027 · 2026-12-13，Windows amd64 与 WSL2 Ubuntu-24.04 linux/amd64 的生产协议适配及隔离验证通过。** 从 main 的 32f313c 继续，仅推进 T027。先写 `internal/provider/codex_test.go` 并实际运行，因 Codex、检查点及相关类型缺失而失败；存储反例也先因 LoadCodex/SaveCodex 缺失失败。追加反例实际捕获缺失 token 被填零、审批 ID 编码拆分、同一输入的两个历史 item、迟到响应改关联、未加载线程被放行、旧活动轮次被复用、接收事实提交失败后继续发送、恢复交错丢审批、旧响应绕过初始化，以及响应后的正常 thread/started 被拒绝。修正后再实际运行两端验证。

`internal/provider/codex.go` 消费显式 CodexStream，不发现或启动客户端。原版 **0.177.1 默认文本协议**的公开声明固定到官方标签提交，见[调研](research.md#t027-默认协议支持范围--2026-12-13)。这是支持范围，不是本机安装版本的保证；没有运行真实客户端、查询账号、读取私人配置或执行凭据脚本。Initialize 的 userAgent 与原线程 cliVersion 不替代安装版本核对，experimentalApi 始终 false。

`internal/store/codex.go` 复用原 WorkRef/Binding/UsageRequest，在迁移 **011** 的同一账本保存有界检查点与追加历史。原输入 unknown 和完整原关联先提交再交给流，正文、解析及外部 Send/Receive 不占写事务。保存失败不沿旧活动轮继续发送；冻结、停止及 ErrRestoring 仍生效。检查点不保存正文、命令、私人目录或原始客户端响应。输入接收、轮次终态、审批和 token 数不会更新 Ticket、Assignment、工具终态或 Usage 的独立维度。

Windows 使用本轮重新确认的 D 盘 SDK，Go **1.27.5**、Clang **23.1.7**；没有新增依赖，modernc.org/sqlite 仍为 **v1.64.0**。两端均实测 SQLite **3.54.1**、WAL、FULL、外键、500 ms 锁等待及只读连接。下列缓存与临时目录是本机复用路径，其他机器使用各自已核准的项目外目录，SDK 不放在 TEMP 中。

```powershell
$sovraSdk = 'D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852'
$env:PATH = "$sovraSdk\go\bin;$sovraSdk\llvm-mingw-20261202-ucrt-x86_64\bin;" + $env:PATH
$env:GOTOOLCHAIN = 'local'
$env:CGO_ENABLED = '1'
$env:CC = 'clang'
$env:GOCACHE = 'D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache'
$env:TEMP = 'D:\sovra-t026-817f9d1b578342edaa22564c846c0605'
$env:TMP = $env:TEMP
$env:GOTMPDIR = $env:TEMP
$env:GOPROXY = 'file:///C:/Users/ml/go/pkg/mod/cache/download'
go test -count=1 -v -run '^TestCodex|^TestInspect|^TestSelect|^TestManaged|^TestObserve|^TestSelection|^TestBinding|^TestReconcile|^TestUsage|^TestSQLiteSettings|^TestGitHubLegacy|^TestRestore|^TestIssueRestart|^TestPolicyChange' ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 -p 3 ./...
python -B -X utf8 tools/check_sdd.py
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
$env:SPECIFY_FEATURE_NO_PERSIST = '1'
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
foreach ($sovraSuite in @('tools','spikes/issue_to_result','spikes/provider_subscription','spikes/task_control_recovery','spikes/client_protocol','spikes/sqlite_stop')) {
    python -B -X utf8 -m unittest discover -s $sovraSuite -v
    if ($LASTEXITCODE -ne 0) { throw '回归失败' }
}
```

WSL 进入仓库根后在 **Bash** 中执行，使用 Linux 本地临时账本及 Linux 工具链，不用交叉编译替代实际运行。保留模块校验，从既有本地模块缓存读取。以下不依赖忽略脚本：

```bash
cd '/mnt/d/Sovra Agent'
set -euo pipefail
export PATH=$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin
export GOTOOLCHAIN=local
export GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
export GOCACHE=/home/ml/.cache/go-build
go test -count=1 -v -run '^TestCodex|^TestInspect|^TestSelect|^TestManaged|^TestObserve|^TestSelection|^TestBinding|^TestReconcile|^TestUsage|^TestSQLiteSettings|^TestGitHubLegacy|^TestRestore|^TestIssueRestart|^TestPolicyChange' ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
python3 -B -X utf8 tools/check_sdd.py
export SPECIFY_FEATURE_DIRECTORY='/mnt/d/Sovra Agent/specs/002-provider-subscription'
export SPECIFY_FEATURE_NO_PERSIST=1
python3 -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
python3 -B -X utf8 -m unittest discover -s tools -v
python3 -B -X utf8 -m unittest discover -s spikes/issue_to_result -v
python3 -B -X utf8 -m unittest discover -s spikes/provider_subscription -v
python3 -B -X utf8 -m unittest discover -s spikes/task_control_recovery -v
python3 -B -X utf8 -m unittest discover -s spikes/client_protocol -v
python3 -B -X utf8 -m unittest discover -s spikes/sqlite_stop -v
```

| 验证边界 | 预期与实际 |
|---|---|
| 初始化与原线程 | initialize/initialized 顺序正确，旧响应不能绕过新连接握手。明确恢复原 threadId；失败不猜最近会话或创建替代线程。thread/started 在响应前后均保留原关联。 |
| 当前轮改令与结束交错 | expectedTurnId 必须匹配原活动轮。完成先于改令回执时输入继续 unknown，不向下一轮重发；迟到匹配回执只确认接收，不复活旧轮。旧轮结束不关闭新轮。 |
| 未知与历史核对 | 写成功、写失败、断流、服务端不明确错误、重启及轮次结束都不能自行确认未送达。thread/read 只核原 clientId、指纹、线程和轮次；缺项不重发，两个不同 itemId 重用原 clientId 拒绝。 |
| 恢复所需证据 | 缺少当前轮次或原轮终态时不兑现历史 ActiveTurnID；允许继续读原历史。只有明确拒绝且原轮已结束后，调用端才能显式把同一输入提交到原线程下一轮；原业务操作和请求不变。 |
| 审批与中断 | 整数与字符串 ID 不合并，等价字符串编码规范化；审批重投不自动批准，异义持久阻断。恢复期间可记录原审批，完成恢复前不能答复。显式拒绝/取消不授予权限；turn/interrupt 回执和 interrupted 均不证明原工具退出或停止整单。 |
| token 与用量 | total、last 保留快照，重复不相加，缺字段不填零。输入 accepted、轮次 completed 和统计事件均未改变 Usage 的 not_called、业务 unknown、来源和金额；没有真实订阅或账单核实。 |
| 原工作、持久化与并发 | 原事件三投、Trigger/Ticket 数值不同、外部 A→B 和重开账本保留原工作与 A。24 路重复提交同一输入仅一次写流。CAS 拒绝旧检查点，记录及历史写失败原子回滚；迁移 010→011 保留原绑定、origin 和用量。 |
| 停止、冻结与旧快照 | 停止/冻结后迟到回执只补协议事实，初始化、恢复及重复输入仍拒绝。旧快照可读历史，普通写入连重复和事件都 ErrRestoring，重开不解除。外部写流阻塞和旧历史读者不占停止写事务。 |
| 进程中断与零真实外发 | 测试子进程在意图提交后、合成接收前以 71 退出，以及合成接收后、回执前以 72 退出；两端重开均保留 unknown，不重发。子进程是测试二进制，非原版客户端，没有模型、真实工具或渠道外发。 |

**实际验证**：Windows 与 WSL 的专项、vet、全量普通及 race 全部通过；Windows race 使用 `-p 3`。项目共 **170 个 Go 顶层测试**，本轮新增 **40**（provider 30、store 5、集成 5）；现有 provider 62、store 32、runner 9、集成 53。Windows Python 3.13.5 与 WSL Python 3.12.3 **各自通过 124 项回归**（8 + 13 + 31 + 66 + 4 + 2），不是复用旧日志。SDD、明确选择 F02 的前置、只读 requirements 16/16、gofmt 与差异检查通过，无实现前后扩展钩子配置。

**失败记录与限制**：WSL 首次 Python 调用的命令包装未发现测试，以 5 退出；保留失败日志，改为 Bash 脚本中直接执行六套命令并实际补跑通过，不把 0 项算作回归。Windows `TestObserveFileGuards/symlink` 仍因权限 1314 明确跳过，WSL 同例通过；没有提升权限。历史 WSL SQLite 初始化竞态本轮未复现，根因仍未确认，没有关闭检测或删除旧记录。

**T027 阶段范围**：只完成并勾选 T027；原请求依赖明确补入 T026，没有重排或重做已完成任务。全部双向流和模型相关事实均在测试显式合成，生产没有默认真实客户端或最终发送装配。该阶段未开始 T028、T029、费用许可、预算、最终出口、改选、控制入口及联装；T040、T017–T020 和所有真实门槛仍待单独授权。WSL 不是自有云真实验收，不能据此宣布完整 US-002/US-016、AC-01/AC-02 或 MVP 完成。

## Go Claude 双向 stream-json 协议

**T028 · 2026-12-13，Windows amd64 与 WSL2 Ubuntu-24.04 linux/amd64 的生产协议适配及隔离验证通过。** 从 main 的 f6e3b02 继续，仅推进 T028。先写 provider、Store 和集成反例并实际失败，保留 `.sovra/t028-provider-red.log`、`t028-store-red.log`、`t028-integration-red.log`。追加行为反例实际捕获嵌套权限错会话、矛盾输入 UUID、初始化响应混合成功/错误，以及截断列表丢失显式主输入 UUID；失败记录在 `.sovra/t028-protocol-ambiguity-red.log`，修复后再完成两端验证。这些日志仅留本机忽略目录，不进入提交。

`internal/provider/claude.go` 只消费受信端显式注入的 ClaudeStream。公开声明基线固定为 **Claude Code 2.1.337**，见[调研](research.md#t028-双向文本协议支持范围--2026-12-13)；没有安装或调用 SDK，也没有运行真实客户端。连接元数据及纯启动描述明确首次 session ID 或原 `--resume` ID，不能证明实际进程应用参数。恢复重新初始化，缺当前会话证据阻断新输入，不猜最近会话、不发探测输入、不创建替代会话或重放整轮。

`internal/store/claude.go` 与迁移 **012** 复用原 WorkRef、Binding、UsageRequest，保存独立 Claude 检查点及追加历史。原输入 UUID、会话、内容指纹和 unknown 先落账再写流；回显只记协议接收。权限只支持关联核清后的显式 deny，客户端取消不证明工具退出。结果 UUID、显式主输入 UUID、最多 64 项输入列表和已知原请求分别保存；累计 token 与精确十进制 USD 金额按 session_snapshot 保存，可空，不重复相加、分摊或结算。协议事实不推进已读、Ticket、Assignment、原工具终态或 Usage 的独立维度。

Windows 复用已核准 D 盘 SDK，Go **1.27.5**、Clang **23.1.7**；没有新增依赖，modernc.org/sqlite 仍为 **v1.64.0**。两端均实测 SQLite **3.54.1**、WAL、FULL、外键、500 ms 锁等待及只读连接。以下从仓库根执行，不依赖忽略脚本；缓存、SDK 和临时目录为本机复用路径，其他设备使用各自核准的项目外路径。包装命令遇到非零退出即失败，Python 另核对实际发现数量。

```powershell
$sovraSdk = 'D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852'
$env:PATH = "$sovraSdk\go\bin;$sovraSdk\llvm-mingw-20261202-ucrt-x86_64\bin;" + $env:PATH
$env:GOTOOLCHAIN = 'local'
$env:CGO_ENABLED = '1'
$env:CC = 'clang'
$env:GOCACHE = 'D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache'
$env:TEMP = 'D:\sovra-t026-817f9d1b578342edaa22564c846c0605'
$env:TMP = $env:TEMP
$env:GOTMPDIR = $env:TEMP
$env:GOPROXY = 'file:///C:/Users/ml/go/pkg/mod/cache/download'
New-Item -ItemType Directory -Path '.sovra' -Force | Out-Null
function Invoke-SovraT028 {
    param([string]$Name, [string]$Program, [string[]]$Arguments, [int]$ExpectedTests = 0)
    $sovraLog = ".sovra/t028-reproduce-windows-$Name.log"
    & $Program @Arguments *> $sovraLog
    if ($LASTEXITCODE -ne 0) {
        Get-Content -LiteralPath $sovraLog -Tail 40
        throw "$Name 失败"
    }
    if ($ExpectedTests -gt 0) {
        $sovraFound = [regex]::Match((Get-Content -LiteralPath $sovraLog -Raw), 'Ran (\d+) tests?')
        if (!$sovraFound.Success -or [int]$sovraFound.Groups[1].Value -ne $ExpectedTests) {
            throw "$Name 未发现 $ExpectedTests 项测试"
        }
    }
    Write-Output "${Name}: PASS"
}
$sovraPattern = '^TestClaude|^TestCodex|^TestInspect|^TestSelect|^TestManaged|^TestObserve|^TestSelection|^TestBinding|^TestReconcile|^TestUsage|^TestSQLiteSettings|^TestGitHubLegacy|^TestRestore|^TestIssueRestart|^TestPolicyChange'
Invoke-SovraT028 'modules' 'go' @('mod','verify')
Invoke-SovraT028 'special' 'go' @('test','-count=1','-v','-run',$sovraPattern,'./internal/provider','./internal/runner','./internal/store','./tests/integration')
Invoke-SovraT028 'vet' 'go' @('vet','./...')
Invoke-SovraT028 'test' 'go' @('test','-count=1','./...')
Invoke-SovraT028 'race' 'go' @('test','-race','-count=1','-p','3','./...')
Invoke-SovraT028 'sdd' 'python' @('-B','-X','utf8','tools/check_sdd.py')
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
$env:SPECIFY_FEATURE_NO_PERSIST = '1'
Invoke-SovraT028 'prerequisites' 'python' @('-B','-X','utf8','.specify/scripts/python/check_prerequisites.py','--require-spec','--require-tasks','--include-tasks','--json')
$sovraSuites = [ordered]@{ 'tools'=8; 'spikes/issue_to_result'=13; 'spikes/provider_subscription'=31; 'spikes/task_control_recovery'=66; 'spikes/client_protocol'=4; 'spikes/sqlite_stop'=2 }
foreach ($sovraSuite in $sovraSuites.Keys) {
    Invoke-SovraT028 ('python-' + ($sovraSuite -replace '/', '-')) 'python' @('-B','-X','utf8','-m','unittest','discover','-s',$sovraSuite,'-v') $sovraSuites[$sovraSuite]
}
```

WSL 进入仓库根后在 **Bash** 中执行，使用 Linux 工具链和 Linux 本地临时账本，不以交叉编译代替实际运行。以下同样不依赖忽略脚本，并检查六套 Python 的发现数量：

```bash
cd '/mnt/d/Sovra Agent'
set -euo pipefail
export PATH="$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin"
export GOTOOLCHAIN=local
export GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
export GOCACHE=/home/ml/.cache/go-build
go mod verify
go test -count=1 -v -run '^TestClaude|^TestCodex|^TestInspect|^TestSelect|^TestManaged|^TestObserve|^TestSelection|^TestBinding|^TestReconcile|^TestUsage|^TestSQLiteSettings|^TestGitHubLegacy|^TestRestore|^TestIssueRestart|^TestPolicyChange' ./internal/provider ./internal/runner ./internal/store ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
python3 -B -X utf8 tools/check_sdd.py
export SPECIFY_FEATURE_DIRECTORY='/mnt/d/Sovra Agent/specs/002-provider-subscription'
export SPECIFY_FEATURE_NO_PERSIST=1
python3 -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
mkdir -p .sovra
for sovra_case in tools:8 spikes/issue_to_result:13 spikes/provider_subscription:31 spikes/task_control_recovery:66 spikes/client_protocol:4 spikes/sqlite_stop:2; do
    sovra_suite="${sovra_case%:*}"
    sovra_count="${sovra_case##*:}"
    sovra_log=".sovra/t028-reproduce-linux-python-${sovra_suite//\//-}.log"
    python3 -B -X utf8 -m unittest discover -s "$sovra_suite" -v > "$sovra_log" 2>&1
    python3 -B -X utf8 - "$sovra_log" "$sovra_count" <<'PY'
import pathlib, re, sys
data = pathlib.Path(sys.argv[1]).read_text(encoding='utf-8')
found = re.search(r'Ran (\d+) tests?', data)
if not found or int(found.group(1)) != int(sys.argv[2]):
    raise SystemExit('Python 测试发现数量不符')
print(f'{sys.argv[1]}: PASS ({sys.argv[2]})')
PY
done
```

| 验证边界 | 预期与实际 |
|---|---|
| 明确会话与初始化 | 首次指定 session ID，恢复固定原 ID。新连接重新初始化，旧成功响应不能绕过；缺当前会话证据不能发新输入。版本、认证来源、权限模式冲突和会话重置均阻断，不启动客户端或改源。 |
| 原输入与回显 | 原请求/工作/角色/指纹与独立 UUID 固定。只有同 UUID、会话及正文指纹回显确认协议接收；同正文异 UUID、结果完成或断流不确认。重投、失败写入及重启均不重发 unknown。 |
| 权限与工具 | 原 request_id、tool_use_id、会话和指纹核对；只有已确认原输入和工具的显式 deny 能响应。嵌套错会话、矛盾 UUID、异义、子代理和未知能力阻断，重投不扩大权限。客户端取消、工具声明及工具结果各自保存，不推断工具退出。 |
| 结果与累计用量 | 结果号、主输入 UUID、最多 64 项列表独立保存，截断时不丢主输入。未知、缺失或合并关联不归到最近请求。累计快照含恢复前开销也不相加、分摊或结算；缺字段为 null，金额保留精确十进制字符串。 |
| 原工作与短事务 | 原事件重投、Trigger/Ticket 不同数值、转单、外部 A→B 和重开账本仍保留原工作与 A。24 路重复原输入只写流一次。CAS 拒绝旧修订，记录和历史失败原子回滚，迁移 011→012 保留 Codex、Binding、origin 和 Usage。 |
| 停止、冻结及恢复库 | 初始化、重复输入、核对和否定响应仍检查当前工作与原冻结。停止后可补原事实，不能增加输入或权限响应意图；旧快照可读历史，普通写入仍 ErrRestoring。外部写流阻塞、并行接收和旧读者不占停止写事务。 |
| 测试进程中断 | 测试子进程在 unknown 落账后、合成接收前以 **81** 退出；合成接收后、回执前以 **82** 退出。两端重开都保留原 UUID 和 unknown，零次重发；子进程为测试二进制，没有客户端、模型或渠道外发。 |
| 容量与数据边界 | 帧 64 KiB、正文 32 KiB、各类记录 256 项、检查点 1 MiB；超限不删原输入或更换请求。指纹、解析及外部流在事务外，不保存正文、命令、私人路径或原始客户端错误。 |

**实际验证**：T028 专项及 Codex、Binding、Usage、原工作、停止/冻结、恢复、SQLite 和旧迁移回归在两端通过；`go vet ./...`、`go test -count=1 ./...` 及 race 全部通过，Windows race 使用 `-p 3`。新增 **40 个 Go 顶层测试**（provider 29、store 6、集成 5），全库 **210**（provider 91、store 38、runner 9、集成 58，其余 14）。Windows Python 3.13.5 和 WSL Python 3.12.3 **各实际通过 124 项**（8 + 13 + 31 + 66 + 4 + 2）；包装脚本核对数量，不把 0 项算通过。SDD、明确选择 F02 的前置、只读 requirements **16/16**、gofmt 和差异检查通过，没有实现前后扩展钩子配置。

完整本机验证日志为 `.sovra/t028-windows-*.log`、`.sovra/t028-linux-*.log`，对应 `.sovra/t028-verify-windows.ps1` 和 `t028-verify-linux.sh`；不复用 T027 的验收日志。Windows `TestObserveFileGuards/symlink` 仍因权限 **1314** 跳过，WSL 同例实际通过；没有提升权限。历史 WSL SQLite 初始化竞态本轮未复现，根因仍未确认，不宣称已排除。

**T028 阶段范围**：该阶段只完成并勾选 T028，实际依赖补入 T026 及理由，未改变其他任务标记。所有外部流、认证和用量声明在测试显式合成；真实 Store 的持久不变量已验证，真实客户端、订阅和账单未验。该阶段未实施 T029、费用许可、预算、最终出口、改选、控制入口与联装；T029 的后续证据见下节。T040、T017–T020 和全部真实门槛仍待单独授权。WSL 不等同于自有云真实验收，完整 US-002/US-016、AC-01/AC-02 和 MVP 尚未完成。

## Go 独立角色进程与受限 MCP stdio 桥

**T029 · 2026-12-14，Windows amd64 与 WSL2 Ubuntu-24.04 linux/amd64 的生产实现及隔离验证通过。** 从 main 的 593f747 继续，仅推进 T029。先写 runner 与集成反例并实际失败，保留 `.sovra/t029-runner-red.log`、`t029-integration-red.log`、`t029-boundaries-red.log` 和 `t029-lifetime-red.log`；实际捕获初始化响应写入竞争、首次连接检查点限制、返回切片污染缓存、活动角色共用原会话、畸形取消误关连接、非法 Wait 阻塞及目录替换后登记，再修复并完成两端验证。日志和验证脚本仅留本机忽略目录。

`internal/runner/session.go` 由受信 Runner 装配原工作、角色、设备、配置/绑定修订、Assignment/尝试和客户端 thread/session，每角色使用私有独占目录。客户端与所属 MCP 使用两套独立、有界 stdio，不能把 Codex 动态工具或 Claude 控制消息当作 MCP。`ProcessLauncher` 只作为显式 Go 能力注入，不从模型或生产配置选择任意程序、目录或环境；默认原版启动器缺失，返回 `ErrSessionDisabled`。测试只启动无账号测试二进制，环境显式合成，工作区为隔离临时 Git 仓库。

`internal/runner/bridge.go` 固定 MCP **2025-11-25 子集**，公开依据见[调研](research.md#t029-mcp-与进程装配取舍--2026-12-14)。只支持初始化、空客户端能力、tools/list、tools/call、ping 和取消通知。Router 工具清单为空，Worker 只有 `sovra_operation` 和 `sovra_result`；前者登记原操作，后者查询本桥已取得的原调用事实。消息不能指定工作、会话、绑定、路径、Shell、内建工具、钩子、插件或新授权。桥通过原 `Worker.Plan → Claim → runner.Record` 登记意图并返回原 call_id，受信 Runner 独立调用 `Bridge.Execute → Workspace.Run → Worker.Execute` 才实际交付。登记回执不等于执行许可或工具完成。

`internal/store/session.go` 复用原 UsageRequest、Binding、Codex/Claude 检查点和有效尝试，在既有短 write 中复核受信身份、原输入正向接收及桥存活。`Session.AttachOriginal(ctx)` 没有目标参数，只从精确原 Codex 检查点接入首次 thread，不搜索最近会话。`worker.go` 的公共调整将会话检查加入原 withCall 事务；`usage.go` 复用既有出口锁对原冻结与最终有界交付排序。没有新增迁移或依赖，仍使用 **001–012** 和 modernc.org/sqlite **v1.64.0**，没有第二份会话账本。

Windows 从仓库根执行，使用已核准 D 盘 SDK（Go **1.27.5**、Clang **23.1.7**）。以下不依赖忽略脚本；SDK、缓存及临时目录为本机路径，其他设备替换为各自核准的项目外路径。每阶段核对退出码，六套 Python 另核对实际发现数量：

```powershell
$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath 'D:\Sovra Agent'
$sovraSdk = 'D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852'
$env:PATH = "$sovraSdk\go\bin;$sovraSdk\llvm-mingw-20261202-ucrt-x86_64\bin;" + $env:PATH
$env:GOTOOLCHAIN = 'local'
$env:CGO_ENABLED = '1'
$env:CC = 'clang'
$env:GOCACHE = 'D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache'
$env:TEMP = 'D:\sovra-t026-817f9d1b578342edaa22564c846c0605'
$env:TMP = $env:TEMP
$env:GOTMPDIR = $env:TEMP
$env:GOPROXY = 'file:///C:/Users/ml/go/pkg/mod/cache/download'
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
$env:SPECIFY_FEATURE_NO_PERSIST = '1'
New-Item -ItemType Directory -Path '.sovra' -Force | Out-Null
function Invoke-SovraT029 {
    param([string]$Name, [string]$Program, [string[]]$Arguments, [int]$ExpectedTests = 0)
    $sovraLog = ".sovra/t029-reproduce-windows-$Name.log"
    & $Program @Arguments *> $sovraLog
    if ($LASTEXITCODE -ne 0) {
        Get-Content -LiteralPath $sovraLog -Tail 60
        throw "$Name 失败"
    }
    if ($ExpectedTests -gt 0) {
        $sovraFound = [regex]::Match((Get-Content -LiteralPath $sovraLog -Raw), 'Ran (\d+) tests?')
        if (!$sovraFound.Success -or [int]$sovraFound.Groups[1].Value -ne $ExpectedTests) {
            throw "$Name 未发现 $ExpectedTests 项测试"
        }
    }
    Write-Output "${Name}: PASS"
}
$sovraGoFiles = @('internal/runner/session.go','internal/runner/session_windows.go','internal/runner/session_linux.go','internal/runner/bridge.go','internal/runner/bridge_test.go','internal/store/session.go','internal/store/worker.go','internal/store/usage.go','tests/integration/bridge_test.go')
$sovraFormatted = @(gofmt -l @sovraGoFiles)
if ($LASTEXITCODE -ne 0 -or $sovraFormatted.Count -ne 0) { throw 'gofmt 核验失败' }
$sovraPattern = '^TestBridge|^TestSession|^TestClaude|^TestCodex|^TestInspect|^TestSelect|^TestManaged|^TestObserve|^TestSelection|^TestBinding|^TestReconcile|^TestUsage|^TestWorkspace|^TestOriginalCall|^TestAssignmentAndScope|^TestRevoke|^TestUnknownBlocksWorkspace|^TestSQLiteSettings|^TestGitHubLegacy|^TestRestore|^TestIssueRestart|^TestPolicyChange|^TestReport'
Invoke-SovraT029 'modules' 'go' @('mod','verify')
Invoke-SovraT029 'special' 'go' @('test','-count=1','-v','-timeout=240s','-run',$sovraPattern,'./internal/provider','./internal/runner','./internal/store','./tests/contract','./tests/integration')
Invoke-SovraT029 'vet' 'go' @('vet','./...')
Invoke-SovraT029 'test' 'go' @('test','-count=1','-timeout=300s','./...')
Invoke-SovraT029 'race' 'go' @('test','-race','-count=1','-timeout=360s','-p','3','./...')
Invoke-SovraT029 'sdd' 'python' @('-B','-X','utf8','tools/check_sdd.py')
Invoke-SovraT029 'prerequisites' 'python' @('-B','-X','utf8','.specify/scripts/python/check_prerequisites.py','--require-spec','--require-tasks','--include-tasks','--json')
$sovraSuites = [ordered]@{ 'tools'=8; 'spikes/issue_to_result'=13; 'spikes/provider_subscription'=31; 'spikes/task_control_recovery'=66; 'spikes/client_protocol'=4; 'spikes/sqlite_stop'=2 }
foreach ($sovraSuite in $sovraSuites.Keys) {
    Invoke-SovraT029 ('python-' + ($sovraSuite -replace '/', '-')) 'python' @('-B','-X','utf8','-m','unittest','discover','-s',$sovraSuite,'-v') $sovraSuites[$sovraSuite]
}
foreach ($sovraChecklist in Get-ChildItem -LiteralPath 'specs/002-provider-subscription/checklists' -File) {
    $sovraData = Get-Content -LiteralPath $sovraChecklist.FullName -Raw
    $sovraTotal = [regex]::Matches($sovraData, '(?m)^- \[[ xX]\]').Count
    $sovraDone = [regex]::Matches($sovraData, '(?m)^- \[[xX]\]').Count
    if ($sovraTotal -eq 0 -or $sovraTotal -ne $sovraDone) { throw '只读质量门槛未满足' }
    Write-Output "$($sovraChecklist.Name): $sovraDone/$sovraTotal"
}
if (Test-Path -LiteralPath '.specify/extensions.yml') { throw '扩展钩子配置变化，需复核' }
```

WSL 在 **Bash** 中执行，使用 Linux 工具链和 Linux 本地临时账本，不能用交叉编译替代实际运行：

```bash
cd '/mnt/d/Sovra Agent'
set -euo pipefail
export PATH="$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin"
export GOTOOLCHAIN=local
export GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
export GOCACHE=/home/ml/.cache/go-build
export SPECIFY_FEATURE_DIRECTORY='/mnt/d/Sovra Agent/specs/002-provider-subscription'
export SPECIFY_FEATURE_NO_PERSIST=1
sovra_format=$(gofmt -l internal/runner/session.go internal/runner/session_windows.go internal/runner/session_linux.go internal/runner/bridge.go internal/runner/bridge_test.go internal/store/session.go internal/store/worker.go internal/store/usage.go tests/integration/bridge_test.go)
test -z "$sovra_format"
go mod verify
go test -count=1 -v -timeout=240s -run '^TestBridge|^TestSession|^TestClaude|^TestCodex|^TestInspect|^TestSelect|^TestManaged|^TestObserve|^TestSelection|^TestBinding|^TestReconcile|^TestUsage|^TestWorkspace|^TestOriginalCall|^TestAssignmentAndScope|^TestRevoke|^TestUnknownBlocksWorkspace|^TestSQLiteSettings|^TestGitHubLegacy|^TestRestore|^TestIssueRestart|^TestPolicyChange|^TestReport' ./internal/provider ./internal/runner ./internal/store ./tests/contract ./tests/integration
go vet ./...
go test -count=1 -timeout=300s ./...
go test -race -count=1 -timeout=360s ./...
python3 -B -X utf8 tools/check_sdd.py
python3 -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
mkdir -p .sovra
for sovra_case in tools:8 spikes/issue_to_result:13 spikes/provider_subscription:31 spikes/task_control_recovery:66 spikes/client_protocol:4 spikes/sqlite_stop:2; do
    sovra_suite="${sovra_case%:*}"
    sovra_count="${sovra_case##*:}"
    sovra_log=".sovra/t029-reproduce-linux-python-${sovra_suite//\//-}.log"
    python3 -B -X utf8 -m unittest discover -s "$sovra_suite" -v > "$sovra_log" 2>&1
    python3 -B -X utf8 - "$sovra_log" "$sovra_count" <<'PY'
import pathlib, re, sys
data = pathlib.Path(sys.argv[1]).read_text(encoding='utf-8')
found = re.search(r'Ran (\d+) tests?', data)
if not found or int(found.group(1)) != int(sys.argv[2]):
    raise SystemExit('Python 测试发现数量不符')
print(f'{sys.argv[1]}: PASS ({sys.argv[2]})')
PY
done
python3 -B -X utf8 - <<'PY'
import pathlib, re
for path in pathlib.Path('specs/002-provider-subscription/checklists').glob('*.md'):
    data = path.read_text(encoding='utf-8')
    total = len(re.findall(r'^- \[[ xX]\]', data, re.M))
    done = len(re.findall(r'^- \[[xX]\]', data, re.M))
    assert total > 0 and done == total, '只读质量门槛未满足'
    print(f'{path.name}: {done}/{total}')
assert not pathlib.Path('.specify/extensions.yml').exists(), '扩展钩子配置变化，需复核'
PY
```

| 验证边界 | 预期与实际 |
|---|---|
| 独立进程与目录 | 中文空格路径、同账本多工作及两角色使用不同实际 PID、目录和合成环境。工作/角色及原客户端会话锁跨 supervisor 生效；共享会话、错误身份、目录替换或无默认启动器均阻断。私人环境、自动发现的测试钩子/插件及未批准动作均为零。 |
| MCP 生命周期与身份 | 两套实际管道分别处理客户端与 MCP。初始化、版本、空能力、逐行 UTF-8、JSON 类型不同的 ID、请求/通知及取消独立核对；错工作、错角色、错会话、篡改目标、畸形、重复异义和超限均拒绝。MCP ID 与原 operation_id/call_id 不混用。 |
| 工具登记与执行 | Router 空工具清单；内建工具、Shell、钩子、插件及 Worker 越界请求零动作。合法请求只登记原调用，独立临时工作区不变；受信 Runner 显式执行后仅原获准动作生效，重投保留原 call_id 且不重复执行。返回切片无法污染缓存。 |
| 双向背压与容量 | 客户端或桥输出阻塞时仍接收另一侧输入、ping 与取消，停止写事务不被长流占用。每帧 **64 KiB**，队列 **16**，写等待 **2 秒**；每连接最多 **256** 个请求、**4** 个处理协程、**5 秒**请求期限，角色活动或待启动上限 **16**。超限阻断并保留原关联，不删除输入换请求。 |
| 断桥、取消与角色退出 | 未到最终 dispatching 的原调用零影响；已 dispatching 的在途调用仍能补迟到事实。MCP 取消、桥断开或真实测试角色退出均不产生工具终态、不撤回整单授权、不重启原调用。非法 Wait 不阻塞启动返回，也不提前释放仍有进程的独占。 |
| 停止、冻结和恢复库 | 登记及最终有界交付重新核对原工作、有效尝试、Binding、原输入和桥存活。停止/冻结在登记后发生仍阻断新增动作；普通写入继续受 `ErrRestoring` 保护，旧快照不能启动角色或提升为活动 Engine。 |
| 原客户端会话与 unknown | 首次 Codex thread 只由精确原检查点接入；首次 Claude 输入保留原 UUID 和会话。实际角色流写入后、正向回显前中断并重开进程与账本，两客户端各保留原输入及 unknown，零次重发；不能按最近输入关联或创建替代会话。 |

**实际验证**：T029 专项及 F01 原工具/工作区、有效尝试、Codex、Claude、Binding、Usage、停止/冻结、恢复和旧迁移回归在两端通过。`go vet ./...`、`go test -count=1 ./...` 及 race 全部通过，Windows race 使用 `-p 3`。全库 **243 个 Go 顶层测试**（provider 91、store 38、runner 13、集成 87，其余 14），本轮新增 **33 个**（runner 4、集成 29，含无账号进程夹具入口）。Windows Python **3.13.5** 与 WSL Python **3.12.3** 每端实际通过 **124 项**（8 + 13 + 31 + 66 + 4 + 2），核对发现数量。SDD、明确选择 F02 的前置、只读 requirements **16/16**、gofmt 和差异核验通过，没有实现前后扩展钩子配置。

完整脚本为 `.sovra/t029-verify-windows.ps1`、`t029-verify-linux.sh`，最终日志为 `.sovra/t029-{windows,linux}-verification.log`、对应专项/vet/test/race 及六套 Python 日志。首次 vet 的 copylocks 和 WSL 输出超限夹具判据失败保留在 `.sovra/t029-first-{windows,linux}-vet.log`、`t029-first-linux-special.log`；修复后 WSL 输出超限专项重复三次通过，再完成双端全部验证。Windows `TestObserveFileGuards/symlink` 仍因权限 **1314** 跳过，WSL 同例实际通过；没有提权。历史 WSL SQLite 初始化竞态本轮未复现，根因仍未确认。

**范围**：只完成并勾选 T029，原任务正文及依赖不变。真实客户端启动器默认禁用；私有目录、合成环境、工具列表、参数或提示词都不证明原版客户端已隔离内建工具、钩子、插件、子进程及其他出口。真实客户端、模型、账号、订阅与费用未验收。T030–T039、T040、T017–T020 和其他真实门槛仍待各自委托；F01:T029 仍依赖 F02:T039、F03:T049，尚未联装。WSL 不等同于自有云，完整 US-002/US-016、AC-01/AC-02 和 MVP 尚未完成。

## Go 显式费用许可与预算规则修订

**T030 · 2026-12-14，Windows amd64 与 WSL2 Ubuntu-24.04 linux/amd64 的生产领域实现及隔离验证通过。** 从 main 的 d43b937 继续，仅推进 F02:T030。先写 provider、Store 和集成反例，分别实际编译失败；再实现 `internal/provider/grant.go`、`internal/store/grant.go` 与迁移 **013**。追加运行反例实际捕获配置元数据变化破坏原操作去重、收窄/撤销依赖不必要的完整可用配置，以及非法预算读取返回半份快照，失败日志均保留。

最小旅程是维护者为明确配置授权完整路径及角色/项目/用途，两张范围内原工单复用一条许可；收窄或撤销后，重投和重启只取得当前修订。费用匹配从原 Record/Eval/Binding 取得项目和路径，单条许可须完整覆盖全部付费 tuple，不能拼接多条许可或范围各列。管理身份来自私有 Go 上下文，变更意图拒绝 JSON 自报身份；真实人工管理通道仍归 T038。新增许可校验完整 Profile，收窄和撤销从权威旧记录核对，配置不可用也能撤销。预算只维护规则，未选模式默认 strict，advisory 每次修订均要有本次主动选择；不计算费用上界、预留或结算。

Windows 从仓库根执行，采用上节核准的 D 盘 Go **1.27.5** 与 Clang **23.1.7**。以下不依赖忽略脚本；SDK、缓存和临时目录为本机路径，其他设备替换为自己的核准项目外目录。每项核退出码，六套 Python 还核实际发现数量：

```powershell
$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath 'D:\Sovra Agent'
$sovraSdk = 'D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852'
$env:PATH = "$sovraSdk\go\bin;$sovraSdk\llvm-mingw-20261202-ucrt-x86_64\bin;" + $env:PATH
$env:GOTOOLCHAIN = 'local'
$env:CGO_ENABLED = '1'
$env:CC = 'clang'
$env:GOCACHE = 'D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache'
$env:TEMP = 'D:\sovra-t026-817f9d1b578342edaa22564c846c0605'
$env:TMP = $env:TEMP
$env:GOTMPDIR = $env:TEMP
$env:GOPROXY = 'file:///C:/Users/ml/go/pkg/mod/cache/download'
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
$env:SPECIFY_FEATURE_NO_PERSIST = '1'
New-Item -ItemType Directory -Path '.sovra' -Force | Out-Null
function Invoke-SovraT030 {
    param([string]$Name, [string]$Program, [string[]]$Arguments, [int]$ExpectedTests = 0)
    $sovraLog = ".sovra/t030-reproduce-windows-$Name.log"
    & $Program @Arguments *> $sovraLog
    if ($LASTEXITCODE -ne 0) {
        Get-Content -LiteralPath $sovraLog -Tail 60
        throw "$Name 失败"
    }
    if ($ExpectedTests -gt 0) {
        $sovraFound = [regex]::Match((Get-Content -LiteralPath $sovraLog -Raw), 'Ran (\d+) tests?')
        if (!$sovraFound.Success -or [int]$sovraFound.Groups[1].Value -ne $ExpectedTests) {
            throw "$Name 未发现 $ExpectedTests 项测试"
        }
    }
    Write-Output "${Name}: PASS"
}
$sovraPattern = '^TestPaidGrant|^TestBudgetPolicy|^TestManagementIdentity|^TestGrantManagement|^TestBridge|^TestSession|^TestClaude|^TestCodex|^TestBinding|^TestUsage|^TestSelect|^TestInspect|^TestManaged|^TestObserve|^TestSelection|^TestReconcile|^TestRestore|^TestRevoke|^TestOriginalCall|^TestWorkspace|^TestAssignmentAndScope|^TestUnknownBlocksWorkspace|^TestSQLiteSettings|^TestGitHubLegacy|^TestPolicyChange|^TestReport|^TestIssueRestart'
Invoke-SovraT030 'modules' 'go' @('mod','verify')
Invoke-SovraT030 'special' 'go' @('test','-count=1','-v','-timeout=240s','-run',$sovraPattern,'./internal/provider','./internal/runner','./internal/store','./tests/contract','./tests/integration')
if (-not (Select-String -LiteralPath '.sovra/t030-reproduce-windows-special.log' -Pattern '^--- PASS: TestPaidGrantIntegrationProcessCommitAndRollback' -Quiet)) { throw 'T030 进程集成反例未发现' }
Invoke-SovraT030 'vet' 'go' @('vet','./...')
Invoke-SovraT030 'test' 'go' @('test','-count=1','-timeout=300s','./...')
Invoke-SovraT030 'race' 'go' @('test','-race','-count=1','-timeout=360s','-p','3','./...')
Invoke-SovraT030 'sdd' 'python' @('-B','-X','utf8','tools/check_sdd.py')
Invoke-SovraT030 'prerequisites' 'python' @('-B','-X','utf8','.specify/scripts/python/check_prerequisites.py','--require-spec','--require-tasks','--include-tasks','--json')
$sovraSuites = [ordered]@{ 'tools'=8; 'spikes/issue_to_result'=13; 'spikes/provider_subscription'=31; 'spikes/task_control_recovery'=66; 'spikes/client_protocol'=4; 'spikes/sqlite_stop'=2 }
foreach ($sovraSuite in $sovraSuites.Keys) {
    Invoke-SovraT030 ('python-' + ($sovraSuite -replace '/', '-')) 'python' @('-B','-X','utf8','-m','unittest','discover','-s',$sovraSuite,'-v') $sovraSuites[$sovraSuite]
}
```

WSL 在 **Bash** 中实际运行 Linux 工具链和本地临时账本；同一 Go 套件不依赖真实客户端、账号或渠道：

```bash
cd '/mnt/d/Sovra Agent'
set -euo pipefail
export PATH="$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin"
export GOTOOLCHAIN=local
export GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download
export GOCACHE=/home/ml/.cache/go-build
export SPECIFY_FEATURE_DIRECTORY='/mnt/d/Sovra Agent/specs/002-provider-subscription'
export SPECIFY_FEATURE_NO_PERSIST=1
go mod verify
sovra_pattern='^TestPaidGrant|^TestBudgetPolicy|^TestManagementIdentity|^TestGrantManagement|^TestBridge|^TestSession|^TestClaude|^TestCodex|^TestBinding|^TestUsage|^TestSelect|^TestInspect|^TestManaged|^TestObserve|^TestSelection|^TestReconcile|^TestRestore|^TestRevoke|^TestOriginalCall|^TestWorkspace|^TestAssignmentAndScope|^TestUnknownBlocksWorkspace|^TestSQLiteSettings|^TestGitHubLegacy|^TestPolicyChange|^TestReport|^TestIssueRestart'
go test -count=1 -v -timeout=240s -run "$sovra_pattern" ./internal/provider ./internal/runner ./internal/store ./tests/contract ./tests/integration
go vet ./...
go test -count=1 -timeout=300s ./...
go test -race -count=1 -timeout=360s ./...
python3 -B -X utf8 tools/check_sdd.py
python3 -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
mkdir -p .sovra
for sovra_case in tools:8 spikes/issue_to_result:13 spikes/provider_subscription:31 spikes/task_control_recovery:66 spikes/client_protocol:4 spikes/sqlite_stop:2; do
    sovra_suite="${sovra_case%:*}"
    sovra_count="${sovra_case##*:}"
    sovra_log=".sovra/t030-reproduce-linux-python-${sovra_suite//\//-}.log"
    python3 -B -X utf8 -m unittest discover -s "$sovra_suite" -v > "$sovra_log" 2>&1
    python3 -B -X utf8 - "$sovra_log" "$sovra_count" <<'PY'
import pathlib, re, sys
data = pathlib.Path(sys.argv[1]).read_text(encoding='utf-8')
found = re.search(r'Ran (\d+) tests?', data)
assert found and int(found.group(1)) == int(sys.argv[2]), 'Python 测试发现数量不符'
print(f'{sys.argv[1]}: PASS ({sys.argv[2]})')
PY
done
```

| 核验边界 | 预期与实际 |
|---|---|
| 默认关闭与两单复用 | 无许可、登录、bound、预算或工具权限均不授予费用；两张 Eval 接受的原工单匹配同一 grant_id/revision，独立回环接收端恰收两次。 |
| 单条完整许可 | 跨角色、项目、用途、配置与同名换账户均零接收；完整服务/账户/计费 tuple 和完整范围组合逐条核对，不拼接多条许可。 |
| 收窄、撤销与原操作 | 沿原身份严格减少集合；重投返回当前修订，旧修订和同键异义拒绝。原配置元数据变化不重新解释意图，失去配置可用性也可撤销；新授权仍校验完整 Profile。 |
| 独立预算规则 | revision=0/off 与有历史的显式关闭区分；默认 strict，advisory 有本次主动选择。0 与 null、币种、精度、day/week/month 和 IANA 时区均校验；跨配置不串规则，不继承旧提醒模式。 |
| 持久化、CAS 和进程中断 | 当前记录、操作键和历史原子提交；24 路首次去重和旧修订并发仅一项成功。grant/narrow/revoke/budget 各在提交前后中断，以 101/102 退出，重开核原操作且不重复变更。 |
| 原工作与迟到事实 | 收窄/撤销或预算修改不停止工单，不删原 UsageRequest、possible 发送事实或核对历史；停止/冻结仍阻断费用匹配，unknown 输入不重发。 |
| 快照与恢复库 | 返回路径、范围、金额和精度独立，修改调用方数据不污染账本；旧快照可审计原 active 记录，但普通变更、重投及费用检查均 ErrRestoring，重开不解除。 |
| 原行为与零真实外发 | T027/T028 协议、T029 进程/MCP/工具与 F01 工作区、停止、恢复均回归；费用管理和检查零模型调用、零凭据读取/脚本执行、零全局改写。 |

本机独立失败日志为 `.sovra/t030-provider-red.log`、`t030-store-red.log`、`t030-integration-red.log` 和 `t030-boundaries-red.log`。验证脚本为 `t030-verify-windows.ps1`、`t030-verify-linux.sh`；所有日志、临时账本、账号替身和进程目录仅留本机或测试临时目录，不提交。迁移只增加 013，旧 008/009/010/011 与 GitHub 007 夹具只同步删除新增表和最新版本，原反例语义保留。

**实际验证**：最终 Go 修改后，Windows/WSL 的 T030 专项、原 Profile/Route、Binding、Usage、工单、停止/冻结、恢复及 T027/T028/T029 协议/工具回归全部通过；`go vet ./...`、全量普通和 race 均通过，Windows race 使用 `-p 3`。全库实际发现 **272 个 Go 顶层测试**（provider 102、store 50、runner 13、集成 93，其余 14），本轮新增 **29 个**（provider 11、store 12、集成 6，含无账号进程夹具入口）。Windows Python **3.13.5** 与 WSL Python **3.12.3** 每端实际通过 **124 项**（8 + 13 + 31 + 66 + 4 + 2），逐套核发现数量与退出码。两端重新核对 SQLite **3.54.1**、WAL、FULL、外键、500 ms 锁等待和只读连接。SDD、明确 F02 的前置、只读 requirements **16/16**、gofmt、复现代码语法与差异核验通过，没有实现前后扩展钩子。

首次 Windows race 在原 `TestBridgeFreshCodexSessionAttachesOnlyOriginalCheckpoint` 报未取得 call_id，未报告数据竞争，保留在 `t030-first-windows-race.log`；单独重跑原例 10 次未复现。检查原夹具发现 WriteFile 创建后、内容写入前的可见空文件窗口，隔离屏障复现见 `t030-marker-repro.log`。仅将原步骤标记改为写完临时文件后原子改名，并补错误诊断；修正后该接入 race 在两端**各连续 20 次通过**，再完整重跑两端全部套件。最终汇总为 `t030-{windows,linux}-verification.log`，对应专项/vet/test/race 与六套 Python 日志均为本轮新结果。没有改变生产客户端协议、重做 T029 或删除其原反例。

Windows `TestObserveFileGuards/symlink` 仍因创建权限 **1314** 跳过，WSL 同例实际通过；没有提权。历史 WSL SQLite 初始化竞态本轮未复现，根因仍未确认。首次文档代码提取用 Windows 默认 CRLF 导致 Bash 语法检查失败，提取时显式写 LF 后通过，失败保留在 `t030-first-quickstart-syntax.log`。文档同步后再核对两端 SDD、前置、只读清单及钩子；11 个 Go 文件与最终运行前保存的指纹一致。

**范围**：T030 只提供费用领域与持久化接口及隔离验证。独立回环接收端只测费用匹配与零越权，不证明严格预算或真实扣费；T031/T032 的费用上界、硬限额、Window/Charge、预留结算和 T033/T034 的 prepare/send 尚未实施。真实原版启动器保持禁用，真实管理身份、客户端、订阅、账号、费用、完整 US-016/EX-10 及联装/MVP 未验收，WSL 不等于自有云。

## Go 预算判定与硬限额

**F02:T031 · 2026-12-14 · US-016 / FR-005 / SC-003 / EX-10**。开发基线 `bbe1b65`。Windows 与 WSL Ubuntu-24.04 均用 Go 1.27.5、原模块缓存和临时账本运行。没有新增依赖或迁移。原 JSON 保持不变。

| 核对项 | 隔离观察 |
|---|---|
| 原始契约 | `TestBudgetContractVectors` 从 [budget-cases.json](contracts/budget-cases.json) 读取 16 个唯一编号，逐条比较决定、提示码（含 null）及新增预留。gate 仅由测试映射前置拒绝。 |
| 默认严格 | 已用 50、在途 50、整次上界 200 时恰好满足 300，建议预留 200。已达 300 即使本次为零也暂停。缺金额、历史有缺口、漏备用、拆列拼接、旧规则或错请求不放行。最大 int64 附近的两种溢出均未绕过上限。 |
| 同范围硬限额 | 合成限额 270，独立计入已用 60、在途 40，建议保守占用剩余 170。错误期间、遗漏账户、未计并发、少计历史、额度更宽、未知或可绕过时均拒绝。该证明不依赖本地单次上界。 |
| 主动仅提醒 | 已用 290、全期预测 299 未触发 300 阈值。达到阈值且后续未知时返回 advisory_both。金额依据与超支风险分别可查，非法输入不给有效决定。相同证据并发重投 24 次，测试收集到 1 份提醒。新证据、来源、请求、修订、配置分别核对。 |
| 费用与工单授权 | 利用原 Eval、Binding、UsageRequest 和 Store.CheckPaidGrant，三种预算模式下无许可、漏备用、撤销及停止后测试接收数增量均为 0。各模式有效对照均收到 1 次，原用量保持 not_called。 |

**先失败再实现**。本机 `.sovra/t031-contract-red.log` 记录缺少领域接口的首次失败。`t031-branches-red.log` 记录本地严格分支通过时硬限额和仅提醒仍失败。原向量通过后，`t031-history-red.log` 捕获历史不全的局部预测漏提醒。修复后将局部预测视为未知，保留已经触发阈值的结算事实，见 `t031-contract-fixed.log`。

### 复现 T031

从仓库根执行。以下为本机已核对的离线路径，其他机器替换为对应 SDK、模块缓存和项目外临时目录。两端都核对退出码及实际发现数量。预期 T031 专项有 11 个顶层测试、93 个子测试，包含 16 个向量。Python 六套依次为 8、13、31、66、4、2 项。命令只用合成数据和测试进程。

```powershell
$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath 'D:\Sovra Agent'
$sovraSdk = 'D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852'
$env:PATH = "$sovraSdk\go\bin;$sovraSdk\llvm-mingw-20261202-ucrt-x86_64\bin;" + $env:PATH
$env:GOENV = 'off'
$env:GOFLAGS = ''
$env:GOTOOLCHAIN = 'local'
$env:CGO_ENABLED = '1'
$env:CC = 'clang'
$env:GOCACHE = 'D:\sovra-t028-d397dda8f9c14eea8d3b321134c85bf0\cache'
$env:TEMP = 'D:\sovra-t026-817f9d1b578342edaa22564c846c0605'
$env:TMP = $env:TEMP
$env:GOTMPDIR = $env:TEMP
$env:GOPROXY = 'file:///C:/Users/ml/go/pkg/mod/cache/download'
$env:GOSUMDB = 'off'
$env:GIT_CONFIG_GLOBAL = 'NUL'
$env:GIT_CONFIG_NOSYSTEM = '1'
$env:GIT_TERMINAL_PROMPT = '0'
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
$env:SPECIFY_FEATURE_NO_PERSIST = '1'
function Invoke-SovraBudgetCheck {
    param([string]$Program, [string[]]$Arguments)
    & $Program @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$Program 验证失败" }
}
$sovraPattern = '^Test(Budget|PaidGrant|ManagementIdentity|GrantManagement|Bridge|Session|Claude|Codex|Binding|Usage|Select|Inspect|Managed|Observe|Reconcile|Restore|Revoke|OriginalCall|Workspace|AssignmentAndScope|UnknownBlocksWorkspace|SQLiteSettings|GitHubLegacy|PolicyChange|Report|IssueRestart)'
$sovraFormat = @(gofmt -l internal/provider/budget.go tests/contract/budget_test.go)
if ($LASTEXITCODE -ne 0 -or $sovraFormat.Count) { throw 'gofmt 未通过' }
Invoke-SovraBudgetCheck go @('mod','verify')
Invoke-SovraBudgetCheck go @('test','-count=1','-v','-timeout=90s','-run','^TestBudget','./tests/contract')
Invoke-SovraBudgetCheck go @('test','-count=1','-v','-timeout=240s','-run',$sovraPattern,'./internal/provider','./internal/runner','./internal/store','./tests/contract','./tests/integration')
Invoke-SovraBudgetCheck go @('vet','./...')
Invoke-SovraBudgetCheck go @('test','-count=1','-v','-timeout=300s','./...')
Invoke-SovraBudgetCheck go @('test','-race','-count=1','-p','3','-v','-timeout=360s','./...')
foreach ($suite in @('tools','spikes/issue_to_result','spikes/provider_subscription','spikes/task_control_recovery','spikes/client_protocol','spikes/sqlite_stop')) {
    Invoke-SovraBudgetCheck python @('-B','-X','utf8','-m','unittest','discover','-s',$suite,'-v')
}
Invoke-SovraBudgetCheck python @('-B','-X','utf8','tools/check_sdd.py')
Invoke-SovraBudgetCheck python @('-B','-X','utf8','.specify/scripts/python/check_prerequisites.py','--require-spec','--require-tasks','--include-tasks','--json')
```

WSL Ubuntu-24.04 使用 `bash --noprofile --norc`，临时账本及仓库在 Linux 本地目录。

```bash
set -eu
cd '/mnt/d/Sovra Agent'
export PATH="$HOME/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin"
export GOENV=off GOFLAGS= GOTOOLCHAIN=local CGO_ENABLED=1 CC=gcc GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download GOSUMDB=off GOCACHE=/home/ml/.cache/go-build TMPDIR=/tmp
export SPECIFY_FEATURE_DIRECTORY='/mnt/d/Sovra Agent/specs/002-provider-subscription' SPECIFY_FEATURE_NO_PERSIST=1
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
sovra_pattern='^Test(Budget|PaidGrant|ManagementIdentity|GrantManagement|Bridge|Session|Claude|Codex|Binding|Usage|Select|Inspect|Managed|Observe|Reconcile|Restore|Revoke|OriginalCall|Workspace|AssignmentAndScope|UnknownBlocksWorkspace|SQLiteSettings|GitHubLegacy|PolicyChange|Report|IssueRestart)'
sovra_format=$(gofmt -l internal/provider/budget.go tests/contract/budget_test.go)
test -z "$sovra_format"
go mod verify
go test -count=1 -v -timeout=90s -run '^TestBudget' ./tests/contract
go test -count=1 -v -timeout=240s -run "$sovra_pattern" ./internal/provider ./internal/runner ./internal/store ./tests/contract ./tests/integration
go vet ./...
go test -count=1 -v -timeout=300s ./...
go test -race -count=1 -v -timeout=360s ./...
for suite in tools spikes/issue_to_result spikes/provider_subscription spikes/task_control_recovery spikes/client_protocol spikes/sqlite_stop
do
    python3 -B -X utf8 -m unittest discover -s "$suite" -v
done
python3 -B -X utf8 tools/check_sdd.py
python3 -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
```

**双端结果**。两端均通过专项、243 个顶层回归测试、gofmt、离线模块校验、vet、全量普通及 race。每端全库 283 个 Go 顶层测试，其中契约包 15 个，本轮新增 11 个。Windows 以 `-coverpkg=./internal/provider` 对 T031 契约专项补测，`go tool cover -func` 报告新增 `budget.go` 的 10 个函数语句覆盖率均为 100%，不代表所有输入组合已穷举。Windows Python 3.13.5 和 WSL Python 3.12.3 各通过 124 项。SQLite 3.54.1 的 WAL、FULL、外键、500 ms 锁等待和只读连接均核对通过。两端 SDD、明确 F02 前置及只读清单 16/16 通过，未配置实现扩展钩子。本机脚本 `.sovra/t031-verify.py` 与 `t031-linux.sh` 按项核对退出码、数量和源文件指纹，日志见 `.sovra/t031-verify-{windows,linux}-*.log`。

Windows 的 `TestObserveFileGuards/symlink` 因创建权限错误 1314 明确跳过，WSL 同例通过。历史 [WSL SQLite 初始化竞态](../001-issue-to-result/quickstart.md#go-github-隔离验证)本轮未复现，原因仍未确定。

**范围**。只核验预算判定和批次内提醒去重。当前期间引用与金额证明由受信测试端提供。预留值尚未入账，未执行并发扣款、真实渠道提醒或实际模型发送。WSL 只提供 Linux 隔离验证。真实身份、订阅、费用、原版客户端隔离、完整 US-016/EX-10、联装和 MVP 均未验收。

## Go 原子预留与跨期结算

**F02:T032 · 2026-12-14 · US-016 / FR-005、FR-007 / SC-003、SC-005 / EX-10、EX-09**。开发基线 `3b251a0`。迁移 014 追加在 001–013 后。使用临时 Store、合成时间和无账号测试进程。保持原始 16 例不变。

| 反例 | 账本断言 |
|---|---|
| 两个不同工作、设备和角色在屏障后各申请 200 | 余额 300 只提交一笔，重开后赢家新增 0，另一笔仍暂停。另测同键并发 12 次和实付重投。 |
| 提交前后进程直接退出、冻结写入失败、旧库及恢复库 | 重开后窗口和占用全无或全有。超界实付、证据与冻结原子回滚。013 未明调用不归零，恢复库拒绝预留与补账。 |
| 换日、换周、换月、夏令时、规则及计量单位变更 | 原窗口按规则时区左闭右开。重叠期间不重复发放余额，错币种、精度或溢出不作可用金额。 |
| 关闭、提醒、严格及硬限额切换 | 旧实付计入，不能把未知金额当零。硬限额须覆盖本地已知数，外部额外计数不会因切换消失。 |
| 停止、撤销、断线、估算或迟到账单 | 可能已发和未结算保留占用。独立未发证明仅释放一次。已发与实付齐备后结算原窗口，超界保留全额并冻结原路径。 |

### 复现 T032

在 Windows 和 WSL 分别使用[复现 T031](#复现-t031)的环境和完整命令。将两端回归正则开头的 `^Test(Budget|` 改为 `^Test(Charge|Budget|`，在各自 `go mod verify` 后增加以下专项和格式检查。临时目录每次独立创建，Linux 端使用本地文件系统。保留 T031 专项、跨包回归、vet、全量普通和 race、六套 Python、SDD 及前置检查。

```powershell
$sovraChargeFiles = @('internal/store/charge.go','internal/store/charge_test.go','internal/store/grant.go','internal/store/usage.go','internal/provider/reconcile.go','internal/store/grant_test.go','internal/store/binding_test.go','internal/store/usage_test.go','internal/store/codex_test.go','internal/store/claude_test.go','tests/integration/github_test.go')
$sovraChargeFormat = @(gofmt -l @sovraChargeFiles)
if ($LASTEXITCODE -ne 0 -or $sovraChargeFormat.Count) { throw 'gofmt 未通过' }
Invoke-SovraBudgetCheck go @('test','-count=1','-v','-timeout=90s','-run','^TestCharge','./internal/store')
```

```bash
charge_format=$(gofmt -l internal/store/{charge,grant,usage}.go internal/store/{charge,grant,binding,usage,codex,claude}_test.go internal/provider/reconcile.go tests/integration/github_test.go)
test -z "$charge_format"
go test -count=1 -v -timeout=90s -run '^TestCharge' ./internal/store
```

测试先暴露缺失接口，再证明无结算时迟到实付未入账、未发占用无法释放、超界未冻结。追加负数快照和圣保罗跳过午夜的失败用例，修正后复测。日志见本机 `.sovra/t032-contract-red.log`、`t032-settlement-red.log`、`t032-edges-red.log` 和 `t032-run-{windows,linux}-*.log`。

**双端结果**。Windows 与 WSL Ubuntu-24.04 均用 Go 1.27.5、SQLite 3.54.1。模块、格式、vet 和 SDD 通过。每端 T032 专项 19 个顶层及 6 个子测试、T031 专项 11 个顶层及 93 个子测试全部通过，跨包回归 262 个顶层，全量普通和 race 各 302 个顶层通过。两端另以 `-race -count=10` 复跑双抢与同键并发均通过。Windows 仅 `TestObserveFileGuards/symlink` 因权限 1314 跳过，WSL 同例通过。历史 WSL SQLite 初始化竞态本次未复现，原因仍未确定。两端 Python 六套分别通过 8、13、31、66、4、2 项，各 124 项。完整命令及退出码见本机 `.sovra/t032-run-{windows,linux}-verification.log`。

仅验证单个活动 Engine 和临时 SQLite。未发送模型输入、未使用真实费用或真实渠道，未验证硬件掉电、跨机一致性、客户端隔离、生产硬限额、完整 US-016、联装、自有云或 MVP。

## Go 模型请求准备

**F02:T033 · 2026-12-14 · 基线 4a8d291 · US-016 / FR-004–006 / SC-003、SC-004 / AC-06、EX-09、EX-10**。使用合成文本、观测、费用依据、回环接收端和临时单机账本。入口及授权条件见[准备契约](contracts/provider-routing.md#t033-的-go-准备入口)。

| 反例 | 断言 |
|---|---|
| 接单前失联、认证失效、额度用尽、重投三次 | 原事件保留，恢复原路径后仅由 Eval 接受一次。回环接收零次，原用量保持未调用，没有付费占用。 |
| 同键异文、替换操作、工作、请求或绑定版本 | 拒绝冲突，原记录不变。已准备的评估不能改作进度请求。 |
| Policy 变更、旧尝试、改令、停单 | 旧评估失效。已接单按原 Mandate 核对，失联 Worker 不影响 Router 准备进度答复，撤权后均拒绝。 |
| 未授权备用、未受限设备、错修订、只读 Claude 输入、过时观测 | 只允许完整候选集合，按原强度核用途，不沿用旧观测。 |
| 严格预算、收窄、撤销、重投、重启 | 写失败无新增窗口或占用。八次并发重投只新增 200，重启后当前评估重核新增 0。撤权先提交时无新占用。 |
| 014 旧库、换日、恢复库、可能已发、用量冻结 | 升级不推断准备。跨期纯预留重核一次，恢复库拒绝重投，未明或冻结不继续。 |

### 复现 T033

使用[复现 T031](#复现-t031)的双端环境及完整命令，保留[复现 T032](#复现-t032)的格式检查与专项。跨包回归正则开头改为 `^Test(Prepare|Charge|Budget|`，在回归包列表的 `./internal/provider` 前加入 `./internal/engine`。两端在模块验证后增加下列检查。Linux 临时目录位于本地 /tmp。Windows 的 race 使用 `-p 3`。

```powershell
$sovraPrepareFormat = @(gofmt -l internal/engine/prepare.go internal/engine/prepare_test.go internal/store/dispatch.go)
if ($LASTEXITCODE -ne 0 -or $sovraPrepareFormat.Count) { throw 'gofmt 未通过' }
Invoke-SovraBudgetCheck go @('test','-count=1','-v','-timeout=90s','-run','^TestPrepare','./internal/engine')
Invoke-SovraBudgetCheck go @('test','-race','-p','3','-count=10','-v','-timeout=180s','-run','^TestPrepareConcurrent','./internal/engine')
```

```bash
prepare_format=$(gofmt -l internal/engine/prepare.go internal/engine/prepare_test.go internal/store/dispatch.go)
test -z "$prepare_format"
go test -count=1 -v -timeout=90s -run '^TestPrepare' ./internal/engine
go test -race -count=10 -v -timeout=180s -run '^TestPrepareConcurrent' ./internal/engine
```

先验证缺少接口，再用最小接口跑出 7 项运行时失败。追加反例暴露只读工单误用修复用途和旧观测通过，修正后 10 项通过。见本机 `.sovra/t033-red.log`、`t033-contract-red.log`、`t033-edges-red.log`、`t033-fixed.log`。双端并发专项各重复通过 20 次，见 `t033-repeat-{windows,linux}.log`。

WSL 首次全量 race 的 `TestChargeModeChangeAndRelease/advisory` 在首次预留时返回费用许可拒绝，见 `.sovra/t033-run-linux-race.log`。保持原断言用 `go test -race -v -count=20 -timeout=120s -run '^TestChargeModeChangeAndRelease$' ./internal/store` 单独复测，20 次通过。复跑期间独立采样发现 4 次系统时钟回拨，最大约 1.60 秒。费用检查拒绝尚未生效的许可。首次失败缺少同时采样，原因未确证。日志见 `t033-recheck-linux.log` 和 `t033-clock.log`。

**双端结果**。Windows 与 WSL Ubuntu-24.04 使用同一份源码、Go 1.27.5 和 SQLite 3.54.1。模块、格式、vet 和 SDD 通过。每端准备专项 10 项、费用预留专项 19 项、预算专项 11 项含 16 向量，跨包回归 272 项。全量普通及 race 各通过 312 个顶层测试。Windows 仅 `TestObserveFileGuards/symlink` 因权限 1314 跳过，WSL 同例通过。每端 Python 六套分别通过 8、13、31、66、4、2 项，共 124 项。完整验证见本机 `.sovra/t033-run-windows-verification.log` 和 `.sovra/t033-retry-linux-verification.log`，保留 WSL 首轮失败记录。

准备阶段不启动真实客户端或模型，不验证真实额度、扣款、订阅、发送或跨机撤权顺序。完整 US-016、联装、自有云和 MVP 均未验收。

## Go 模型出口

**F02:T034 · 2026-12-14 · 基线 31263cf · US-016 / FR-004、FR-005、FR-007 / SC-003、SC-005 / EX-09、EX-10**。仅使用临时账本、合成文本、固定的进程内接收方和无账号测试进程。[出口契约](contracts/provider-routing.md#t034-模型出口契约)说明未发证明和重试边界。

| 插入点 | 验收依据 |
|---|---|
| 意图事务失败、恢复库、无可用出口 | 接收零次，不返回发送权。 |
| 意图提交后、最终交接前 | 改文、错操作、旧代次、撤销、停止、冻结、失联、预算变化、缺备用覆盖、额外付费或独立交接证据均阻断。 |
| 并发重投与控制提交 | 八次争用只接收一次。控制提交返回后计数不再增加。再次准备和独立预留不能绕开意图。 |
| 进程退出、回执写失败、跨日 | 保留 200 单位占用。旧轮次证明不退款。可证未发才重新准备。迟到实付 123 重投只结算一次。 |
| 三种预算模式 | 仅提醒返回超限提示且可交接。各模式撤销后均无新增接收。 |

### 复现 T034

复用[复现 T031](#复现-t031)的双端环境及完整验证命令，保留 T032、T033 专项，跨包回归模式开头用 `^Test(ModelExit|Prepare|Charge|Budget|`，包列表含 `./internal/engine`。Windows 全量 race 加 `-p 3`。WSL 使用 Linux 本地新临时目录。两端另执行以下命令，格式检查应无输出。

```sh
gofmt -l internal/engine/prepare.go internal/engine/send.go internal/runner/model_exit.go internal/provider/input.go internal/store/open.go internal/store/dispatch.go internal/store/charge.go internal/store/usage.go internal/store/send.go tests/integration/model_exit_test.go
go test -count=1 -v -timeout=90s -run '^TestModelExit' ./tests/integration
go test -race -count=10 -v -timeout=180s -run '^TestModelExit(ConcurrentControl|Once)$' ./tests/integration
```

首次接口缺失和运行时失败见本机 `.sovra/t034-red.log`、`t034-runtime-red.log`。追加反例见 `t034-proof-red.log` 和 `t034-interleave-red.log`，覆盖错误轮次、活跃交接被退款、迟到回执与独立可能已发事实。仅提醒反例的预期同步为达到阈值时应返回提示。修正后见 `t034-proof-fixed.log` 和 `t034-interleave-fixed.log`。

**双端结果**。Windows 与 WSL Ubuntu-24.04 均用 Go 1.27.5 和 SQLite 3.54.1。模块、格式、vet、SDD、前置检查和清单 16/16 通过。每端模型出口 12 个顶层及 21 个子例，准备 10 项、费用 19 项、预算 11 项含 16 向量，跨包回归 284 项。全量普通及 race 各 324 项，两组并发用例加 race 各重复 10 次。Windows 仅 `TestObserveFileGuards/symlink` 因无创建权限跳过，WSL 同例通过。每端六套 Python 分别通过 8、13、31、66、4、2 项，共 124 项。见本机 `.sovra/t034-run-{windows,linux}-verification.log`、`t034-audit.log` 与分项日志。

仅验证隔离出口。未验收真实客户端、订阅、硬限额、付费、真实管理身份、跨机顺序、断电、自有云、完整 US-016、EX-09/10 或 MVP。

## Go 指定角色改选

**F02:T035 · 2026-12-14 · 基线 8546ebe · US-016 / FR-003、FR-004、FR-006 / SC-003、SC-004 / EX-09**。仅使用合成配置、临时真实 Store、固定的进程内合成出口和无账号测试进程。入口与持久冻结见[T035 契约](contracts/provider-routing.md#t035-指定工作与角色的改选)。

| 场景 | 隔离断言 |
|---|---|
| 外部 A→B 与池内轮换 | 甲仍使用 A，乙首次继承 B；原池内合法账户轮换保持绑定修订。预检与改选本身不发送模型内容。 |
| 明确只改甲的 Worker 或 Router | 只追加该工作/角色的下一修订，原工作、工单、工作区、另一角色、全局样例、工具和旧用量保持。新的调用须另行准备。 |
| 意图后冻结、接收前冻结及回执缺失 | 冻结先提交时旧接收为零。核清原未发回执后可切；仍在途或回执丢失则留旧版并暂停，200 占用不释放。已发只核原账，迟到 123 只结算一次。 |
| 旧准备、旧会话及旧桥 | 当前入口重比绑定修订，旧输入或工具动作不能兑现。原输入 unknown 或仅 accepted 而无独立 sent 事实时暂停；旧事件只补事实，迟到差异仅冻结原修订。 |
| 重投、竞争、撤销及控制变化 | 同号同义不再次检查，异义拒绝；两个目标竞争只有一个可提交。旧改选请求不回退新配置。新目标许可在检查期间撤销、旧评估失效或指令改变时不能切换成功。 |
| 失败、中断、旧库与快照 | 目标失败或取消保留旧版及持久暂停，普通 Bind、重投和重启不解除。提交前后无账号进程分别以 53/54 退出。带原协议、许可和占用的 016 升级保留全部事实，缺旧外键完整回滚；恢复库始终拒写。 |

### 复现 T035

复用[复现 T031](#复现-t031)的双端进程环境及完整验证命令，保留 T032–T034 专项。Windows 的 TEMP、TMP、GOTMPDIR 使用新建的项目外临时目录，race 加 `-p 3`。WSL 用 `bash --noprofile --norc` 和 Linux 本地新临时目录。模块代理保持 `file://` 离线，`GOENV=off`、`GOTOOLCHAIN=local`，不加载私人 Git 配置或凭据脚本。

跨包回归模式以 `^Test(Switch|ModelExit|Prepare|Charge|Budget|` 开头，包列表保留 engine、provider、runner、store、contract 和 integration。两端增加以下命令；Windows 的并发专项可加 `-p 3`。T035 应有 20 个顶层、41 个子例，T034 12 个顶层、21 个子例；T033、T032、T031 分别 10、19、11 项，原预算 16 向量保持。六套 Python 依次实际发现 8、13、31、66、4、2 项。

```sh
gofmt -l internal/engine/switch.go internal/provider/switch.go internal/store/switch.go internal/store/binding.go internal/store/open.go internal/store/send.go internal/store/dispatch.go internal/store/usage.go internal/store/grant.go internal/store/codex.go internal/store/claude.go tests/integration/switch_test.go
go test -count=1 -v -timeout=120s -run '^TestSwitch' ./tests/integration
go test -race -count=10 -v -timeout=180s -run '^Test(Switch(IntentInterleaving|ConcurrentDuplicateAndStale|ConcurrentDifferentTargets)|ModelExit(ConcurrentControl|Once))$' ./tests/integration
```

**失败与修正**。首次接口缺失见本机 `.sovra/t035-red.log`。追加运行反例 `t035-boundaries-red.log` 捕获 accepted 输入被误当成已发、未来观测被放行；修正后见 `t035-boundaries-fixed.log`。双端首轮矩阵在 T033 的 014 夹具失败，因为未移除新表；只同步夹具的新表清单与最新版本，不改变原窗口断言。失败保留在 `t035-run-{windows,linux}-prepare.log`。

Windows 后一轮“冻结前观测”夹具使用相邻墙钟时间，未保证严格早于冻结。独立采样见 `t035-clock-precision.log`，将过期输入明确设置为一小时前，保留原拒绝断言；原失败保留在 `t035-retry-windows-switch.log`。冻结前观测用例加 race 连续 20 次通过，见 `t035-clock-fixture-fixed.log`。

Windows 全量 race 首次达到六分钟的包总超时，当前子例仅执行一秒，未报告数据竞争，见 `t035-complete-windows-race.log`。保持源码与断言不变，改用 `go test -race -p 3 -count=1 -v -timeout=600s ./...` 实际重跑通过；WSL 的完整 race 使用 `-timeout=360s` 通过。成功的先前检查没有重做，失败日志保留。验证脚本只留本机，不参与生产运行。

**双端结果**。Windows 与 WSL Ubuntu-24.04 使用同一份源码、Go 1.27.5 和 SQLite 3.54.1。模块、格式、vet、SDD、前置检查及只读清单 16/16 通过。每端改选专项 20 个顶层及 41 个子例，模型出口 12 个顶层及 21 个子例，准备、预留和预算分别 10、19、11 项，原 16 个预算向量保持。跨包回归各 304 项，全量普通与 race 各 344 个顶层；五组并发用例加 race 各重复 10 次，共 50 次。每端六套 Python 分别通过 8、13、31、66、4、2 项，共 124 项。Windows 仅 `TestObserveFileGuards/symlink` 因无创建权限跳过，WSL 同例通过。受测 120 个文件摘要全程一致。

Windows 已通过的专项、回归、vet 和普通全量见本机 `.sovra/t035-complete-windows-verification.log`；race、并发重复及 Python 见 `t035-remaining-windows-verification.log`，Linux 完整矩阵见 `t035-complete-linux-verification.log`。分项日志与 `.sovra/t035-verify.py`、`t035-linux.sh` 保留完整命令及退出码，`t035-review.py` 比较两端用例名、计数、跳过项与源码摘要。文档门槛复核见 `t035-final-{windows,linux}-verification.log`。

**范围**。只交付 T035 的元数据改选与隔离最终出口顺序。没有 T036 的结构化交接、真实管理通道、原版客户端、订阅、费用、跨机、断电、自有云、完整 US-016/EX-09 或 MVP 验收。真实原版启动器仍禁用。改选不释放未核清或未尝试的旧预留；原请求只经独立事实接口核对。受信检查端须提供本次独占的有效观测，墙钟时间或配置声明不能单独证明真实隔离。单次最多核对 256 个原请求，超限保持暂停。初始冻结提交失败时只能报告未确认，不能称为已暂停或继续外发。

## 后续 Go 生产验证入口

[生产任务](tasks.md#go-生产任务) T036–T039 的结构化交接、恢复和角色联装尚未实施。T027/T028 提供显式双向流的客户端协议与原账本检查点，T029 完成受控角色进程和受限工具桥，T030 完成显式许可和预算规则修订，T031 完成预算判定，T032 完成原子预留与跨期结算，T033 完成准备，T034 仅接入合成出口，T035 完成指定角色按修订改选及持久暂停。真实原版启动器默认禁用，本轮不自动扩展后续任务。T040 只作逐机准入，T017 使用 F01:T013 和 F04:T022 同一次运行的证据汇总，不重复运行模型。

有相应生产包后在仓库根执行 `go test -count=1 ./...`，按任务指定的 `*_test.go` 核对反例、实际接收数与状态顺序。受支持的工具链另跑 `go test -race -count=1 ./...`。默认套件不得依赖真实账号、业务仓库或外部渠道。每项联验分别追加日期、平台与版本、授权范围、命令或操作、预期、实际、脱敏引用和未覆盖项；没有证据时保持未通过。
