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

## Go 目标限定结构化交接

**F02:T036 · 2026-12-14 · 基线 `27a41cb82a56f1c619b4ad4ec443313c92743f8a` · US-016 / FR-004、FR-006 / SC-004 / EX-09**。使用原 Store、明确登记的分类资料及固定进程内合成接收方。[交接契约](contracts/provider-routing.md#t036-的结构化交接与逐次展开)与[数据模型](data-model.md#t036-的交接事实资料及当次访问)说明最小接口。没有新增依赖、迁移或客户端会话。

| 独立观察 | 实测判据 |
|---|---|
| 初次交接 | 保留原目标、唯一最新指令、决定、进展、改动、命令、结果、待办、工作区和原工具 ID；只有短摘要及稳定引用，没有整段历史原文 |
| 逐次核权 | 完整工作/角色/绑定/配置/设备/客户端与全部 Route 候选匹配；有效但未获资料许可的 Router、另一工单和同名不同账户均看不到 Worker 资料 |
| 撤权、展开与派生摘要 | 初次前、交接后及缓存展开后撤权，原文、派生摘要和下一跳都不可读；来源缺失、跨范围或循环也过滤，独立待办不被阻断 |
| 指令与结果 | 原目标输入不能冒充后续指令，其他来源、对话、请求人、范围、自动作者或未路由输入不成为最新要求；旧指令保留缺口。完成事实与 passed 分开核对，旧结果、缺证、错 Fact、实际 failed 或错验证版本均不标通过 |
| 密钥日志与输入边界 | 公开片段可展开，敏感片段不进入正文、摘要或格式化；常见凭据标记在公开片段中拒绝，不宣称任意日志密钥检测。JSON、自报权限、非法引用、重复计划及超限均拒绝 |
| 最终接收顺序 | 初次和展开均在最后重读原控制、绑定和来源；变化不披露。接收先完成时只保留已披露事实，撤权返回后任何后续交接或展开都不能取回旧正文和摘要 |
| 原事实保持 | 原工具、工单、工作区、T035 暂停、旧请求、费用许可、预留、用量和发送记录不变；无账号原测试进程只启动一次。另以临时 Git 工作区实际修复/验证、提交原报告，再对照成功与失败结论 |

**当前结论**。双端隔离验证通过。下文保留分阶段失败记录，最终结果见[费用许可时刻回归](#t036-费用许可时刻回归)。

### 复现 T036

从仓库根分别执行以下两套命令。SDK 和只读 file 模块代理是本机已核对的离线路径，其他设备换为自己的核准路径。缓存和临时根只属于本次验证，不覆盖历史记录。两端均核退出码、源摘要、用例与跳过；专项应有 T036 **23 个顶层、73 个子例**，T035–T031 依次 **20、12、10、20、11** 个顶层，原预算 **16** 个向量。六套 Python 依次 **8、13、31、66、4、2** 项。Windows race 使用 `-p 3 -timeout=600s`。

```powershell
$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath 'D:\Sovra Agent'
$sovraT036Sdk = 'D:\sovra-t026-sdk-6a6f4d9393df43cd983b11f7eae79852'
$env:PATH = "$sovraT036Sdk\go\bin;$sovraT036Sdk\llvm-mingw-20261202-ucrt-x86_64\bin;" + $env:PATH
$env:GOENV = 'off'
$env:GOFLAGS = ''
$env:GOTOOLCHAIN = 'local'
$env:CGO_ENABLED = '1'
$env:CC = 'clang'
$env:GOPROXY = 'file:///C:/Users/ml/go/pkg/mod/cache/download'
$env:GOSUMDB = 'off'
$env:GIT_CONFIG_GLOBAL = 'NUL'
$env:GIT_CONFIG_NOSYSTEM = '1'
$env:GIT_TERMINAL_PROMPT = '0'
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
$env:SPECIFY_FEATURE_NO_PERSIST = '1'
$sovraT036Tmp = Join-Path ([IO.Path]::GetTempPath()) ('sovra-t036-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $sovraT036Tmp | Out-Null
$env:TEMP = $sovraT036Tmp
$env:TMP = $sovraT036Tmp
$env:GOTMPDIR = $sovraT036Tmp
$env:GOCACHE = Join-Path $sovraT036Tmp 'cache'
$env:GOMODCACHE = Join-Path $sovraT036Tmp 'modules'
$env:GOPATH = Join-Path $sovraT036Tmp 'gopath'
function Invoke-SovraT036 {
    param([string]$Program, [string[]]$Arguments)
    & $Program @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$Program 验证失败" }
}
Invoke-SovraT036 go @('mod','download')
Invoke-SovraT036 go @('mod','verify')
$sovraT036Files = @(rg --files internal tests -g '*.go')
$sovraT036Format = @(gofmt -l @sovraT036Files)
if ($LASTEXITCODE -ne 0 -or $sovraT036Format.Count) { throw 'gofmt 未通过' }
foreach ($item in @(@('Handoff','./internal/engine'),@('Switch','./tests/integration'),@('ModelExit','./tests/integration'),@('Prepare','./internal/engine'),@('Charge','./internal/store'),@('Budget','./tests/contract'))) {
    Invoke-SovraT036 go @('test','-p','3','-count=1','-v','-timeout=180s','-run',('^Test'+$item[0]),$item[1])
}
$sovraT036Pattern = '^Test(Handoff|Switch|ModelExit|Prepare|Charge|Budget|PaidGrant|ManagementIdentity|GrantManagement|Bridge|Session|Claude|Codex|Binding|Usage|Select|Inspect|Managed|Observe|Reconcile|Restore|Revoke|OriginalCall|Workspace|AssignmentAndScope|UnknownBlocksWorkspace|SQLiteSettings|GitHubLegacy|PolicyChange|Report|IssueRestart)'
Invoke-SovraT036 go @('test','-p','3','-count=1','-v','-timeout=360s','-run',$sovraT036Pattern,'./internal/engine','./internal/provider','./internal/runner','./internal/store','./tests/contract','./tests/integration')
Invoke-SovraT036 go @('vet','-p','3','./...')
Invoke-SovraT036 go @('test','-p','3','-count=1','-v','-timeout=360s','./...')
Invoke-SovraT036 go @('test','-p','3','-race','-count=1','-v','-timeout=600s','./...')
Invoke-SovraT036 go @('test','-p','3','-race','-count=10','-v','-timeout=180s','-run','^Test(Switch(IntentInterleaving|ConcurrentDuplicateAndStale|ConcurrentDifferentTargets)|ModelExit(ConcurrentControl|Once))$','./tests/integration')
Invoke-SovraT036 go @('test','-p','3','-race','-count=10','-v','-timeout=180s','-run','^TestHandoff(ReceivingAndRevocation|ConcurrentCopies|PreparedFactsRecheck|InitialAndRecallRecheck|OriginalTestProcess)$','./internal/engine')
foreach ($suite in @('tools','spikes/issue_to_result','spikes/provider_subscription','spikes/task_control_recovery','spikes/client_protocol','spikes/sqlite_stop')) {
    Invoke-SovraT036 python @('-B','-X','utf8','-m','unittest','discover','-s',$suite,'-v')
}
Invoke-SovraT036 python @('-B','-X','utf8','tools/check_sdd.py')
Invoke-SovraT036 python @('-B','-X','utf8','.specify/scripts/python/check_prerequisites.py','--require-spec','--require-tasks','--include-tasks','--json')
```

WSL Ubuntu-24.04 用 `bash --noprofile --norc` 执行以下脚本，临时根及缓存在 Linux 本地 `/tmp`，Python 明确为 `python3`。本轮完整通过的矩阵使用 `-p 1` 控制构建/测试包并行度，包内并发、race、断言及包累计时限保持；之前 `-p 3` 编译阶段中断的证据保留。不加载私人 Git 或 Go 配置。

```bash
set -eu
cd '/mnt/d/Sovra Agent'
export PATH='/home/ml/.cache/sovra-f01-sdk-1275/go/bin:/usr/bin:/bin'
export GOENV=off GOFLAGS= GOTOOLCHAIN=local CGO_ENABLED=1 CC=gcc GOPROXY=file:///mnt/c/Users/ml/go/pkg/mod/cache/download GOSUMDB=off
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export SPECIFY_FEATURE_DIRECTORY='/mnt/d/Sovra Agent/specs/002-provider-subscription' SPECIFY_FEATURE_NO_PERSIST=1
sovra_t036_tmp=$(mktemp -d /tmp/sovra-t036-XXXXXXXX)
export TMPDIR="$sovra_t036_tmp" GOTMPDIR="$sovra_t036_tmp" TEMP="$sovra_t036_tmp" TMP="$sovra_t036_tmp"
export GOCACHE="$sovra_t036_tmp/cache" GOMODCACHE="$sovra_t036_tmp/modules" GOPATH="$sovra_t036_tmp/gopath"
go mod download
go mod verify
if command -v rg >/dev/null 2>&1; then
    sovra_t036_files=$(rg --files internal tests -g '*.go')
else
    sovra_t036_files=$(find internal tests -type f -name '*.go')
fi
sovra_t036_format=$(gofmt -l $sovra_t036_files)
test -z "$sovra_t036_format"
for pair in Handoff:internal/engine Switch:tests/integration ModelExit:tests/integration Prepare:internal/engine Charge:internal/store Budget:tests/contract
do
    go test -p 1 -count=1 -v -timeout=180s -run "^Test${pair%%:*}" "./${pair#*:}"
done
sovra_t036_pattern='^Test(Handoff|Switch|ModelExit|Prepare|Charge|Budget|PaidGrant|ManagementIdentity|GrantManagement|Bridge|Session|Claude|Codex|Binding|Usage|Select|Inspect|Managed|Observe|Reconcile|Restore|Revoke|OriginalCall|Workspace|AssignmentAndScope|UnknownBlocksWorkspace|SQLiteSettings|GitHubLegacy|PolicyChange|Report|IssueRestart)'
go test -p 1 -count=1 -v -timeout=360s -run "$sovra_t036_pattern" ./internal/engine ./internal/provider ./internal/runner ./internal/store ./tests/contract ./tests/integration
go vet -p 1 ./...
go test -p 1 -count=1 -v -timeout=360s ./...
go test -p 1 -race -count=1 -v -timeout=360s ./...
go test -p 1 -race -count=10 -v -timeout=180s -run '^Test(Switch(IntentInterleaving|ConcurrentDuplicateAndStale|ConcurrentDifferentTargets)|ModelExit(ConcurrentControl|Once))$' ./tests/integration
go test -p 1 -race -count=10 -v -timeout=180s -run '^TestHandoff(ReceivingAndRevocation|ConcurrentCopies|PreparedFactsRecheck|InitialAndRecallRecheck|OriginalTestProcess)$' ./internal/engine
for suite in tools spikes/issue_to_result spikes/provider_subscription spikes/task_control_recovery spikes/client_protocol spikes/sqlite_stop
do
    python3 -B -X utf8 -m unittest discover -s "$suite" -v
done
python3 -B -X utf8 tools/check_sdd.py
python3 -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
```

**反例与保留记录**。先跑 `.sovra/t036-red-{windows,linux}.log`，因接口不存在编译失败。随后两个语义边界和片段日志反例在两端实际失败，见 `t036-semantics-red-p3-windows.log`、`t036-semantics-red-exec-linux.log`。修正来源映射、独立核对原 Fact 和片段日志保护；恢复库测试捕获初始 Store 后关闭，原断言保留。补充测试的自动作者常量编译错误及不同 source 的游标准备失败均保留并修正夹具，没有放宽生产断言。

首轮 Windows vet 拒绝交接目录 JSON 方法按值复制读写锁，改为指针接收后通过；原源码按首份摘要回存于 `.sovra/t036-before-vetfix/`。第二轮原源码的全量 race 在 `TestBridgeRolesProcessesAndSyntheticEnvironment`、`bridge_test.go:413` 返回启动中断，未报告数据竞争。原启动接口汇总底层错误，首跑未记录具体客户端/角色或底层原因；单例及原全量上下文只追加启动诊断的 overlay 均未复现，不能认定已修复。原失败、overlay 映射与摘要、退出码及包装文件名冲突都保留；最终门槛另核不带 overlay 的原全量 race。

不带 overlay 的后一次全量 race 在 `TestBridgeResultCacheCannotBeChangedByCaller`、`bridge_test.go:762` 等待原 `step-2` 超时，保持原断言与 600 秒包时限，未报告数据竞争。两份原源码失败分别见 `.sovra/t036-complete-2-windows-race.log` 与 `t036-canonical-rest-windows-race.log`，T036 的 23 项在两轮均通过。未再反复重跑全量到通过，也不修改 T029 实现；当前保持 T036 未完成。

Windows 同次初跑曾在启动 vet 时报告分页文件不足，WSL 启动层返回 `WSL_E_VM_CRASHED`；两项均未进入反例，不计为测试。记录见 `t036-semantics-red-windows.log`、`t036-semantics-red-linux-not-run.log`。改用本次进程 `-p 3`、顺序执行双端后实际进入语义反例；不据此宣称环境根因已修复。WSL 的旧临时缓存不可用以及默认 Shell 包装对正则的引号失败另保留；最终包装用 `--exec bash --noprofile --norc`，没有读取或修改私人配置，也未删除旧缓存。

WSL `complete-2` 的模块、格式和 SDD 通过，但专项编译阶段进程退出，随后发行版显示 Stopped；专项日志为空且没有专项退出码，不能计为实跑通过，见 `t036-linux-matrix-interruption.json`。资源核对中原缓存及已登记缓存均不可用，原因未定位。后一次使用新 Linux 缓存及临时根，把 Go 构建/测试包并行度降至 `-p 1`，包内并发、race、原断言和 360 秒包累计时限不变；完整结果记录在 `t036-complete-p1-linux-*`。本机 WSL 没有 rg，复现命令提供 find 回退，不改变用例。

**首次验证记录**。双端 T036 专项均有 23 个顶层、73 个子例通过，T031–T035 和原 16 个预算向量通过。Windows 全量普通通过 367 个顶层、566 个子例，只有 `TestObserveFileGuards/symlink` 因权限跳过；两次原源码全量 race 均退出 1，因此 T036 仍未勾选、未提交。WSL 新 Linux 临时根及 `-p 1` 的完整矩阵退出 0，全量普通与 race 各 367 个顶层、567 个子例，无跳过。两端原五组及 T036 五组 race 各重复 10 次，共各 100 个顶层通过；六套 Python 各 124 项通过。模块校验、格式、vet、SDD、前置和 16/16 只读清单也通过。

Windows 成功前段及首个 race 失败使用 `t036-complete-2-windows-*`，第二个原 race 失败使用 `t036-canonical-rest-windows-race.*`；仅补并发和 Python 的命令为 `python -B -X utf8 .sovra/t036-final-windows-rest.py supplemental-rest`，结果在 `t036-supplemental-rest-windows-*`，没有再次重跑全量。WSL 成功矩阵使用 `t036-complete-p1-linux-*`，包装退出码和原始输出在 `t036-p1-matrix-wsl-wrapper.{log,bin}`，完整命令为 `python -B -X utf8 .sovra/t036-wsl-record.py p1-matrix '/mnt/d/Sovra Agent/.sovra/t036-final-linux-p1.sh' complete-p1`。这些本机脚本和证据均不加入 Git。

`.sovra/t036-source-2.json` 固定 156 个受测/核心验证文件，首份摘要保留；原 T035 的 120 个文件摘要保持不变，追加诊断及续跑脚本另留摘要。历史 WSL `TestModelExitOnce/metered` 准备阶段 `paused/grant_denied` 的首跑失败和源码不改的复跑通过保留，本轮前置和重复未复现；根因仍未定位，不能归因于时钟或称已修复。

**范围**。T036 只披露获准事实，不能增加执行权、费用或发送许可，不能解除 T035 暂停或恢复旧客户端会话。固定合成接收具有本机同步顺序，已经披露的事实无法收回；后续展开必须重核。真实身份、账号、订阅、费用、原版客户端、跨机、断电、自有云、完整 US-016/EX-09 和 MVP 未验收。T037 恢复依赖 F03:T043，T038 管理依赖 F03:T038；生成交接不启动下一任务。

### T036 续查记录

2026-12-14 在同一基线核对原 156 个文件、T035 的 120 个原文件和上次审计的 119 份证据摘要，均一致。以下只补充诊断，不抵扣两次 Windows 原源码全量 race 失败。未改产品代码或已登记测试，历史失败和先前通过记录均保留。

| 本机隔离检查 | 结果与解释 |
|---|---|
| 启动与管道跟踪 | Windows 只替换测试夹具的诊断构建记录启动阶段、Win32 错误、退出、管道、标记和桥统计。原两例各 6 次、与 T036 及 Charge 同跑 44 项、保留 integration 前缀顺序 68 项均未复现。 |
| 注入启动错误 | 分别让合成角色、MCP 启动时指向不存在的夹具文件，两个 Start 均报 Win32 2，上层都返回角色中断。历史第一次只可确定启动器返回错误。 |
| 注入标记缺失 | 读脚本失败时收到 0 帧、退出 99。读回复断管时收到 3 帧、退出 0。标记改名失败时收到 3 帧、退出 99，仍有临时标记。三者均未执行工具，均触发原 8 秒等待失败。历史第二次没有这些区分信息。 |
| Windows 原源码定向 race | 在原 `-p 3 -timeout=600s` 下用 `-json -failfast -count=1 -v` 选择 T036、Charge 和 integration 从开头到结果缓存用例，68 顶层、108 子例通过，无跳过。进程采样见两例分别新启 8、2 个 integration 夹具，随后才进入 T036 原测试进程用例。只说明本次时序，不能据此认定历史资源状况。 |
| 双端多层来源 | 本机额外测试把评审派生资料与日志合并再派生。先展开并修改返回的引用副本，分别撤销评审、派生资料、日志、合并节点或最终节点。在同一接收方再次展开均为 unavailable，无正文、摘要及下一跳。新交接只阻断依赖待办。Windows 和 WSL race 各 5 个子例通过，未计入原专项。 |

本机证据均在 `.sovra/`，以 `t036-trace4-` 开头。原源码定向命令见 `native.json`，原始逐例事件见 `native.log`，测试进程与系统提交量采样分别见 `native.procs.csv`、`native.csv`。诊断构建命令、摘要及日志见 `pair`、`overlap`、`prefix` 各组。prefix 的首个 -run 消耗了 -json，实际按后一个正则运行，按普通文本核对用例，逐例时序只使用 native。故障对照见 `control-{role,mcp,early,pipe,rename}.{json,log}`，五次退出 1 均为注入预期。双端多层来源见 `{windows,linux}-joined.{json,log}`。本机脚本使用独立临时根及只读离线代理，复用时另取新文件名。只有取得自然失败分支并证实与本任务有关，才修改 T036 并重跑双端完整矩阵。

### T036 同次启动跟踪

2026-12-14 在原基线复核上次审计、156 个受测文件与 119 份历史证据。Windows 和 WSL 使用各自新临时根与离线 file 代理，`go mod download`、`go mod verify` 均退出 0。仅 Windows 通过 Go overlay 给 `tests/integration/bridge_test.go` 的合成夹具加观测。未改仓库源码或原测试，未重跑全量。

一次定向运行使用 `go test -p 3 -race -overlay .sovra/t036-trace5-map.json -count=16 -v -timeout=600s -failfast -json -run '^Test(BridgeRolesProcessesAndSyntheticEnvironment|BridgeResultCacheCannotBeChangedByCaller|HandoffOriginalTestProcess|HandoffConcurrentCopies|ChargeProcessBoundaries|ChargeRaceAcrossRolesAndRestart|ChargeConcurrentDuplicateAndProof)$' ./internal/engine ./internal/store ./tests/integration`。保留原 8 秒等待和断言。7 条各 16 次通过，无跳过或数据竞争报告，测试和监测进程均退出 0。该命令只说明本次取样，旧 overlay 的输出目录已存证，不直接复用。

| 同次启动的证据 | 观测结果 |
|---|---|
| 启动和退出 | 80 对角色和 MCP 的启动、子进程入口、PID、Wait 及上下文记录相符。160 次 Wait 记录的子进程退出码均为 1，取上下文时均已取消。独立采样只捕获其中 156 次退出。 |
| 管道、标记和读取 | MCP 发出 176 帧，收到 96 次回复，176 个标记均写入并改名成功。缓存用例 16 次都读到非空 step-2，从首次读返回到成功读返回最长约 111 毫秒。每次返回前桥均收 3 帧、登记 1 次、执行 1 次。 |
| 同轮进程与资源采样 | 64 对环境检查中有 28 对、16 对缓存检查中有 4 对与 Engine 子进程在同一轮采样出现。系统提交余量在定时采样和夹具事件中最低分别为 7244 和 7243 MiB。只能解释本次观察。 |

本机证据前缀为 `.sovra/t036-trace5-`。按 `natural.json` 核命令、退出码和输入输出 SHA-256。逐例日志在 `natural.log`，系统采样与进程记录在 `natural.csv`、`natural.procs.csv`。按 `events/` 中的目录摘要与 PID 关联各阶段，核对 `summary.json` 和 `overlap.json`。记录不含消息、标记正文或合成环境值。进程跟踪未复现历史失败，不能替代原源码验收或支持修改 T029、T035 或 T036。

### T036 三包进程时序

2026-12-14 复核两轮 Windows 原源码全量 race。按 integration 包内各顶层用例报告的耗时累加，环境检查前约 13 秒，缓存检查前约 47 秒。包间没有逐例绝对时间，不能用输出顺序推断重叠。先前的 68 项与 112 次诊断都没有选入 Store 的 `TestExclusiveEngine` 和 `TestTriggerRestart`。

仅做一次 Windows 定向诊断。沿用历史临时目录前缀，在新根和独立缓存中，按两份失败日志共同的包内顺序，选取 Engine 前 23 项至 `TestHandoffOriginalTestProcess`、Store 前 60 项至 `TestTriggerRestart`、integration 前 26 项至缓存用例。用本机 overlay 记录合成测试进程，保留原断言和 8 秒等待。命令为 `go test -p 3 -race -overlay <新映射> -count=1 -v -timeout=600s -failfast -run <三包精确用例正则> ./internal/engine ./internal/store ./tests/integration`。109 个顶层与 112 个子例通过，未跳过，无数据竞争报告，测试和监测退出码均为 0。

| 观测对象 | 本轮结果 |
|---|---|
| 两条目标用例 | 5 对角色和 MCP 均启动，10 次 Wait 记录退出码 1，随后取上下文均已取消。两条用例各有一次 MCP 使用同一 PID，前一次已退出，目录摘要不同。 |
| 进程先后 | Charge 第二个子进程与环境检查子进程在同一轮采样出现。独占和重启夹具均在环境检查结束后启动，缓存用例开始前已退出。T036 原测试子进程在缓存用例结束后才启动。 |
| 缓存和资源 | 父进程前 12 次读取均在改名成功记录前报文件不存在，第 13 次读到非空 step-2，轮询约 71 毫秒。返回前桥收 3 帧、登记 1 次、执行 1 次。定时与桥事件采样的最低系统提交余量分别为 7891 和 7870 MiB。 |

本机证据以 `.sovra/t036-trace6-` 为前缀。`prefix.json` 保存选例，`natural.json` 保存完整命令、摘要和退出码。核对 `natural.log`、`natural.csv`、`natural.procs.csv`、`events/` 和 `peers/`，加载 `.sovra/t036-env.ps1` 后用 `python -B -X utf8 .sovra/t036-trace6-audit.py audit` 只读复算 `summary.json`。旧映射含已存证目录，不直接复用。三包调度与全量不同，本次没有复现历史失败，不能排除其他并行条件或替代原源码验收。

### T036 五包调度核对

2026-12-14 在原基线只查第一次失败所在的角色启动。两次原源码全量 race 的包耗时和本机 Go 调度规则给出一个可检查的差异。按[调研中的条件](research.md#t036-来源投影与撤权过滤取舍)，Engine 测试动作早于 integration 放行的下限分别为 22.119 和 18.641 秒。此前两份三包 JSON 中相应的 start 事件仅相差约 0.609 和 2.751 秒。包放行与子进程启动要分开核对。

本次只做一次 Windows 定向诊断。选取形成上述槽位约束的五包，保留 Engine、Runner、Store、契约包全部用例和 integration 开头至 `TestBridgeRolesProcessesAndSyntheticEnvironment` 的 15 项。使用新临时根、独立缓存和只读 file 代理。仅对五个测试文件的本机副本加观测。未延迟进程、注入错误或改变退出与断言，未选第二处失败的缓存等待用例。

```text
go test -p 3 -race -overlay <新映射> -count=1 -v -timeout=600s -failfast -json -run <五包精确用例正则> ./internal/engine ./internal/runner ./internal/store ./tests/contract ./tests/integration
```

| 核对项 | 本次结果 |
|---|---|
| 用例和退出 | 40、13、69、15、15 个顶层和 206 个子例通过。仅 Windows 的 `TestObserveFileGuards/symlink` 跳过，既有 WSL 原源码记录实跑通过。测试与监测均退出 0，无数据竞争报告。 |
| 调度 | Runner 结束后契约包开始，契约包结束后 integration 开始。Engine 和 Store 的 JSON start 分别提前约 20.042 和 19.450 秒。 |
| 夹具交错 | 首对角色和 MCP 的 Start 调用均落在 `TestHandoffRealWorkspaceAndReport/Sign_in` 的 `git add` 调用区间内。Store 重启子进程在八个桥子进程进入后、各自 Wait 返回前进入。T036 原测试子进程在环境用例结束后才启动。 |
| 启动与标记 | 四对启动均成功，每对桥收到 2 帧，登记和执行均为 0。8 次 Wait 返回退出码 1，紧接着读取上下文均已取消。两进程等待结束后，能读到各自已改名的握手标记 step-0 和 step-1。该检查不涉及缓存用例的 step-2。 |
| 资源 | 系统提交余量最低值在定时采样和夹具事件中分别为 6510 和 6493 MiB。按原日志窗口核对系统资源耗尽事件和测试程序应用错误事件均无匹配。另一次已知分页文件不足的 vet 失败窗口也没有对应资源事件，不能据此排除历史资源问题。 |

本机证据前缀为 `.sovra/t036-trace7-`。双端离线模块下载与校验均退出 0。Windows 加载 `.sovra/t036-env.ps1` 后用 `python -B -X utf8 .sovra/t036-trace7-bounds.py audit` 复算时长条件，用 `python -B -X utf8 .sovra/t036-trace7-audit.py audit` 复核定向结果。查看 `cases.json`、`natural.json` 中的选例、命令、摘要和退出码，对照 `natural.log`、`natural.csv`、`natural.procs.csv`、`events/`、`peers/` 和 `summary.json`。输出路径不复用。此轮只验证了调度差异可以产生交错，无法确定历史调用是否交错或为何失败。未改源码，不以诊断构建抵扣原源码验收。

### T036 桥夹具失败诊断计划

**已执行，见[诊断结果](#t036-桥夹具诊断结果)**。以下保留本轮顺序及停止条件。先核对两份历史失败日志及摘要，保留原 T036 实现、已通过结果和旧证据。使用上方[复现 T036](#复现-t036)的双端离线环境，新建隔离临时根、缓存及本机证据目录。每个阶段独立保存命令、源文件清单与 SHA-256、脱敏原始输出、退出码和用例清单。不得把旧摘要改成新版本。

**先验证缺口**。先写一个能在旧夹具上编译的 `TestBridgeDiagnostics` 反例。让隔离测试子进程在空临时目录调用原 `bridgeAwait` 等待 step-2。父测试先确认内层命中原 8 秒超时并失败，再要求输出包含父读阶段和找不到文件的类别。旧版应仅在缺少这些字段的断言处失败。编译失败、测试驱动未启动或无匹配用例不计。接入诊断后同一父测试应通过，内层仍按原语义失败。随后用下表补齐各条路径。故障只在显式合成反例中触发，原例和普通运行不启用注入。

| 反例 | 必须能核对的事实 |
|---|---|
| 角色 Start 失败、MCP Start 失败 | 区分进程类型、调用阶段、合成客户端与角色，记录原系统错误码或固定错误类别。未创建的进程没有伪造的 PID、入口和退出码。 |
| 未到夹具入口、脚本读取失败、回复管道 EOF | 区分无入口证据、读脚本和读回复的最后阶段。原有 0 或 99 退出语义不变，未取得退出结果则标未知。 |
| 临时标记写入或改名失败、父读失败 | 区分写入、改名、父读，记录步骤、读取次数、是否存在、长度和固定错误类别。成功发布握手标记不能证明 step-2。保留原 8 秒等待、原轮询及缓存切片断言。 |
| 诊断写入失败、并发清理、同 PID 不同启动 | 即使只有父端记录也能看到首错和缺口。后续取消、Kill 或 Wait 不覆盖首错。不同启动不串记录，输出不含环境、原路径、原始错误文本、协议帧、标记正文或测试哨兵。 |

两端先运行下列定向命令，`<并行度>` 在 Windows 为 3，在 WSL 为 1。第一条在反例和实现后各执行一次，第二条在实现后执行。检查用例实际命中，成功的普通用例不打印诊断正文。失败时按同次启动关联进程、上下文、管道、标记、桥计数及本次隔离进程资源采样。采样缺失不得推定原因。

```text
go test -p <并行度> -race -count=1 -v -timeout=180s -run '^TestBridgeDiagnostics' ./tests/integration
go test -p <并行度> -race -count=1 -v -timeout=180s -run '^Test(BridgeRolesProcessesAndSyntheticEnvironment|BridgeResultCacheCannotBeChangedByCaller)$' ./tests/integration
```

**回归与停止条件**。定向通过后按新源码运行双端完整矩阵，不带 overlay 或故障触发参数。原 367 个全量、327 个跨包以及各专项用例按名称逐项保留，新增诊断用例单列并纳入适用的总数。Windows 全量 race 为 `go test -p 3 -race -count=1 -v -timeout=600s ./...`，WSL 为 `go test -p 1 -race -count=1 -v -timeout=360s ./...`。同一源码每端各一次。首个自然失败立即保存现场，停止该失败路径的重复运行。独立可做的检查照常留证。

- 自然失败有明确证据时，分别定位两条路径。仅证实属于 T036 才进入对应的最小反例和修复。需要改 T029 行为或其他任务时单列阻断。
- 诊断缺字段或影响原测试时，先修正诊断并核同一反例。不能用放宽断言、重试、延时、跳过或吞错换取通过。
- 双端通过但未复现时，报告诊断覆盖和本次矩阵结果，保留历史原因未知。停止重复取样，列出尚缺证据和待决事项。原门槛下不勾选、不提交 T036、不跳项。

### T036 桥夹具诊断结果

**2026-12-14，基线 27a41cb，诊断覆盖通过，T036 仍受阻。** 两次历史桥故障都没有同次底层记录，本次新源码未自然复现。另有 WSL 费用预留失败。没有证据证明故障已经消除或由结构化交接引起。

1. 只加父测试。Windows 与 WSL 的无账号子进程在空目录等待 step-2，原 8 秒超时断言触发并退出 1。父测试确认内层原因后，分别在 8.05 秒和 8.02 秒因缺少父读阶段和文件不存在类别失败，Go 命令均退出 1。
2. 接入诊断后同一反例通过，内层仍失败。新增 4 个顶层、8 个子例，覆盖角色与 MCP 各自的 Start 失败、无入口证据、脚本读取失败、回复 EOF、标记临时写入及改名失败、诊断不可用、同 PID 不同启动及并发清理。对照原退出 0/99、握手已发布而 step-2 缺失、首错不被清理覆盖和哨兵不回显。原 5 毫秒轮询、8 秒等待、原子发布和结果切片断言保持。
3. 两条原用例定向 race 在双端均通过。用同一受测源码逐端各跑一次无 overlay、无故障参数的完整矩阵。原清单按名称和次数核对，表中子例通过数不含跳过项。

| 检查 | Windows | WSL Ubuntu-24.04 |
|---|---|---|
| Go 1.27.5、离线模块、格式、vet | clang 23.1.7，通过 | GCC 13.3.0，通过 |
| T036，T035 至 T031 | 23 顶层 / 73 子例，20、12、10、19、11 顶层，含 16 个预算向量 | 同左 |
| 跨包 | 原 327 + 新 4 顶层，原 503 + 新 8 子例通过 | 原 327 + 新 4 顶层，原 504 + 新 8 子例通过 |
| 普通、race 全量各一次 | 各原 367 + 新 4 顶层，原 566 + 新 8 子例通过 | 普通原 367 + 新 4 顶层、原 567 + 新 8 子例通过。race 原 366 + 新 4 顶层、原 566 + 新 8 子例通过，原 1 顶层及其 1 子例失败 |
| 两组 race 各五条，各 10 次 | 50 + 50 顶层通过 | 50 + 50 顶层通过 |
| 六套 Python、SDD、前置 | 8、13、31、66、4、2，通过 | 同左 |

Windows 跨包及两次全量仅 `TestObserveFileGuards/symlink` 因权限跳过，WSL 三处均实跑通过。全量 race 的命令见上，Windows 用 `-p 3 -timeout=600s`，WSL 用 `-p 1 -timeout=360s`，分别退出 0 和 1，均无数据竞争报告。

**WSL 新阻断**。全量 race 的 `TestChargeModeChangeAndRelease/advisory` 在 `internal/store/charge_test.go:271` 失败。从仅提醒切至严格后，对请求 a 登记未发送、重启并重复登记，随后检查请求 b。预期 `prepared` 且预留 300，实际决策为空、预留 0，返回“当前场景没有完整有效的费用许可”。同一例在此前专项、跨包和普通全量通过。首次发现立即保存 `matrix/linux/first-failure.{log,json}`，完整命令退出后按 `race.log` 与 `race.json` 另核 `race-audit.json`，未重跑失败路径。两组独立并发重复均不含该例。

只读核对发现 `checkCharge`、`checkPaidGrant` 与 `MatchPaidGrant` 多处能返回同一错误。没有同次分支、绑定观测、冻结状态及许可匹配依据，无法据此确定原因。未改费用代码或测试，不与旧 `TestModelExitOnce/metered` 合并归因。

**本机证据**保存在 `.sovra/t036-diag9/`，依次为 `red/`、`focus/`、`matrix/` 下的 `windows/` 与 `linux/`。各阶段有独立临时根、缓存、`source.json`、命令、输出、用例及退出码。反例保留 `red.go.txt`，定向看 `diagnostics.log` 和 `original.log`，完整矩阵看 `*-audit.json`、`race.log`、`race.json` 和 `result.json`。离线运行脚本及核对脚本以 `.sovra/t036-diag9` 为前缀，不加入 Git。旧源码、两份原失败日志和前次文档摘要分开保留。

**停止增样**。第一次仍缺当时失败的进程类型、系统码和上下文。第二次仍缺同次入口、管道读写、标记写入与改名、父读及退出的先后证据。新增诊断可能影响时序，不能从成功样本推断历史原因。待取得新的自然失败记录或维护者明确裁定历史阻断如何处理。此前 WSL 的 grant_denied、编译中断和缓存问题也未定位。不勾选、不提交、不跳项，真实客户端、账号、费用、跨机和 MVP 未验收。

### T036 费用许可时刻回归

在上述隔离环境运行以下命令，覆盖原请求跨模式、释放后重启、许可生效边界和撤销。全量命令不带 overlay。

```sh
go test -race -count=1 -v -timeout=180s -run '^TestCharge(ModeChangeAndRelease|GrantEffectiveAtRestart|PublicReservationAndRevoke)$' ./internal/store
```

2026-12-14，旧实现的预留和许可各读一次时间。双端新增反例在重启后把预留判定时刻定在许可生效前 1 纳秒，旧代码按稍后的墙钟核许可，错误返回 prepared/300。另在 WSL 仅对旧代码使用临时 overlay，确认请求 a 的 released=1 后，模拟许可核对读到生效前 1 纳秒，原 advisory 用例在旧第 271 行返回许可错误、预留 0。同一许可在生效点匹配成功。早期注入以 hold 为空为条件，误中更早的第 267 行，未用作重启证据。

新实现按写事务内同一受信时刻核对预留和许可。重启后生效前拒绝，费用与窗口均为零行，恰好生效时原请求只预留一次。公开接口的时间仍由 Store 读取。合成账期取持久许可生效次日的 UTC 正午，重启子进程从同一记录推导。生效边界、原释放用例与撤销在双端 race 通过。

历史归因有明确限制。WSL 原例在临时诊断中先运行 45 次，随后按实测回拨间隔另设 95 次上限、首错即停的旧实现对照，两次均未自然复现。独立采样每约 50 毫秒比较系统时间和单调时钟，12,000 次中出现 17 次系统时间倒退，前后相邻读数差约 364–545 毫秒，单调时钟仍前进。见本机 `.sovra/fix36/clock.log` 和 `linux/clockprobe.log`。注入证明两次取时能产生相同症状，无法证明历史故障当时发生回拨。Windows 角色启动与 step-2 等待仍缺当时现场。保留诊断，若再发生，分别核同次启动首错和子进程、管道、发布、父读及退出顺序。按本轮确认的处理方式独立跟踪历史故障，以新反例及当前双端完整回归判定本次交付，不把历史故障标作已修复。

本机证据位于 `.sovra/fix36/{windows,linux}/`。对照 `red.log` 和 `green.log`，WSL 的 `diag.log`、`simulate.log`、`release.log` 分别记录自然取样、偏早注入和释放后注入。`full-src.json`、各命令同名 JSON 和日志记录源码摘要、退出码、用例及跳过项。

**最终结果**。两端 Go 1.27.5，Windows 使用 `-p 3`，WSL 使用 `-p 1`，全量普通及 race 各一次，包时限均为 600 秒。两端均用本机只读模块代理，Windows 复用此前隔离构建缓存，WSL 使用 Linux 临时根。每个用例按名称及次数与诊断阶段清单核对，只增加许可生效边界用例。Windows 仅文件观测的 symlink 子例因权限跳过，WSL 实跑通过。无数据竞争报告。

| 双端检查 | 实测结果 |
|---|---|
| T036 和 T035 至 T031 | 23 个顶层与 73 个子例，另 20、12、10、20、11 个顶层，含 16 个预算向量 |
| 跨包与全量 | 跨包 332 个顶层，普通与 race 各 372 个顶层通过 |
| 并发与进程交错 | 改选与模型出口、交接各 5 个用例，每例 race 重复 10 次，两组各 50 次通过 |
| 辅助检查 | 模块校验、格式、vet、六套 Python 共 124 项、SDD 和只读前置通过 |

## B03 供应商管理

2026-12-15，F02:T038，US-002、US-016，FR-001–005、FR-007，SC-002、SC-003、SC-005，EX-08–10。先复现 [F03:T038 同机管理身份](../003-task-control-recovery/quickstart.md#b03-同机管理身份)，再用同一通道、合成配置与内存证书访问临时 SQLite。Go 1.27.5，Windows 使用 clang，WSL 使用 gcc，禁用外部模块获取和全局 Git 配置。

```text
go test -race -v -count=1 -timeout=600s -run 'Migration|TestBinding|TestObserve|TestSwitch' ./internal/store ./internal/runner ./tests/integration
go test -race -v -count=3 -timeout=600s -run TestProvider ./internal/control
go test -race -v -count=1 -timeout=600s -run TestPrepareMigrationAndWindow ./internal/engine
go test -race -v -count=3 -timeout=600s -run 'TestChargeModeChangeAndRelease|TestProviderPaidBoundary|TestProviderRace' ./internal/store ./internal/control
```

**双端反例**。基线没有供应商管理入口。用错误的接入映射把单项控制权当作维护权，内部审计接口向错主体和仅有暂停权的主体返回了费用明细，后者还能撤销许可。已有事务能拒绝旧修订与操作号冲突，仍须在调用前核实维护者。反例源码保存在本机 `.sovra/b03/red02.go.txt`。

| 专项 | 两端实际观察 |
|---|---|
| TestProviderMissingGate | 独立登记维护者，另给一人只授本单暂停。错主体及仅有暂停权者均未获得详情，触发观测零次。自报身份、操作号改义、跨动作复用、错误读写修订均被拒。授权、收窄、撤销共三条历史，预算只有一条，重开后重投旧授权仍为已撤销。 |
| TestProviderSelection、TestProviderPreferenceObserver | 角色偏好优先于外部来源，未登记文件时固定并暂停。清空或改偏好不覆盖已绑定工作。单项指定后只切换 Worker，重投未再次检查目标。迟到用量只按原角色和原修订可查。 |
| TestProviderRace、TestProviderPaidBoundary | 仅提醒缺本次主动选择被拒。两条连接按同一旧修订竞争撤销，一条成功，另一条拒绝。只设预算不产生费用许可。授权后原工作可匹配，配置目录失联仍能撤销，此后再核不放行。 |

**迁移与回归**。两端迁移、绑定、观测和改选专项各 44 个顶层，管理专项各 5 项 × 3 轮。首次全量 race 在两端发现 Engine 的 TestPrepareMigrationAndWindow 将当前库回降至 014 时遗留 provider_preferences，升级遇同名表。单测复现后仅修改该夹具，回降时删除新增表、预期版本更新到 23。保留原跨期预留和重复准备断言，双端原例通过。初轮结果作废，使用修正后的相同源码从批次旅程重新验证。

### B03 批末回归

在两端仓库根执行下列命令。Go 的包并行上限 Windows 为 3，WSL 为 2。另对全部 Go 源文件逐个传入 `gofmt -l`，并将下列 unittest 的目录依次替换成 `spikes/` 下的 issue_to_result、provider_subscription、task_control_recovery、client_protocol、sqlite_stop。

```text
go test -race -count=1 -v -timeout=600s -run '^TestIdentity|^TestProvider|^TestModelExitConcurrentControl|^TestStopPaidBarrier|^TestSwitchIntentInterleaving' ./internal/control ./tests/integration
go test -race -count=1 -v -timeout=600s ./...
go test -count=1 -v -timeout=600s ./...
go vet ./...
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

**本机证据**。查看 `.sovra/b03/windows/` 和 `.sovra/b03/linux/` 下的日志与同名 JSON。red02、migration02、focus02 分别记录反例与两组专项，full-race、redMigration、fixMigration 记录首错、复现和修正。fullFinal 的普通与 race 测试均通过，但 gofmt 列出了 7 个迁移夹具。逐文件比较确认只有 CRLF 与 LF 差异，见 format.json。统一换行后的 fullClean 在 WSL 普通回归触发下述预算边界，保留该轮记录。stage03 另在不含 F02 增量的临时源码副本运行通道 race 用例。

**预算时间反例**。WSL 的 fullClean-test 日志显示 TestChargeModeChangeAndRelease/off 在重启后按原修订关闭严格预算时收到 ErrBudgetRule。原例预留用合成账期，预算修订取系统时间。两端用本机 overlay 将第二次修订时刻设为上次生效前 1 纳秒，均在同一行复现拒绝，见 redClock。事后独立采样在 linux/clock.log 记录到系统时间倒退，但首次失败没有同步时钟证据，不能断定现场原因。它与旧的首次预留许可失败分别记录。

公开入口仍在写事务内读取系统时间，早于上次生效时间仍拒绝。仅包内模式切换夹具让后续成功路径按合成时序推进。新增重启后回拨 1 纳秒的断言，核对拒绝且当前预算、历史和操作数不变，保留原跨模式占用和释放检查。clockFix 在两端各 9 项次、6 个子例通过。最终同版回归使用 fullClock 前缀。

**最终结果**。两端同版 163 个文件，旅程各 12 个顶层测试和 2 个子例。普通与 race 各通过 411 个顶层测试，含原 402 个和新增 9 个。未发现数据竞争。Windows 仅 TestObserveFileGuards/symlink 因无创建文件符号链接权限跳过，WSL 普通和 race 均实跑通过。vet、gofmt、依赖、SDD、Git 差异检查和六套 Python 各 124 项通过。两项共用结果见本机 `.sovra/b03/audit.json` 和两端 fullClock 日志与摘要。

**限制**。管理读写只涉及脱敏引用、规则和账本事实。未操作真实账户或外部仓库，未启动客户端、模型或付费出口，未接入 CLI、跨机、T037 恢复与 T039 联装。真实身份隔离、真实费用、订阅和完整验收场景仍待另行授权。

## B07 原配置恢复

2026-12-15，F02:T037。在 Windows 与 WSL 的无账号环境执行下列命令，使用本机 Go 1.27.5、离线模块和隔离临时仓库。Windows 使用 `-p 1`，WSL 使用 `-p 2`。

```text
go test -race -v -timeout=600s -count=1 -run '^TestB07Provider' ./tests/integration
go test -race -v -timeout=600s -count=1 -run '^TestB07Provider|^TestModelExit|^TestRecovery|^TestPrepare|^TestSwitch' ./tests/integration ./internal/engine
```

两端 `red37` 均复现原配置恢复后三投仍为零单，以及输入变成未知或已消费后旧准备仍各交接一次。停止与旧费用补账原本已通过。`green37` 通过原反例，补入 Worker 重启接续后 `risk37` 各通过 50 项、74 个子例。五方争用只形成一份决定、授权、工单、确认意图和发送。Worker 缺配置时仅能核实已处理位置与待验证登录步骤，改用其他配置被拒绝。重启复核原请求后仅发送一次。停止后迟到费用重复提交只结算 97 个合成单位。

本机证据位于 `.sovra/b07/{windows,linux}/` 的同名 JSON 和日志。这里只验证受信控制面的进展引用与固定合成接收，不代表真实账号、模型、渠道、跨机或订阅验收。

## B07 双角色接续

2026-12-15，F02:T039。沿用上节的双端环境，使用两个无账号进程分别播放角色与 MCP 事件。模型接收计数来自固定合成接收方，进程另写独立计数。协议检查点、消费位置和费用分别查原账本。

```text
go test -race -count=1 -v -timeout=600s -run '^TestB07Role|^TestUsage|^TestReconcile' ./tests/integration ./internal/provider
go test -race -count=1 -v -timeout=600s -run '^TestB07RoleBillFirst|^TestB07RolePaidBarrier|^TestModelExitAdditionalEvidence' ./internal/store ./tests/integration
```

- 两端 `red39run` 各命中 6 个反例。直接调用协议时，禁用和未授权组合的角色进程均实收一次。正常路径协议收件一次，固定接收方却为零，账本仍为未调用。`green39` 验证上述路径。`final39` 各通过 22 项、24 个子例。四种组合并发争用每轮只交接一次。进程收到输入后，协议确认仍须独立读取。确认时消费位置为零，提交处理后为一。禁用、错误账户、停止及撤销先到均零新增。未知回执重开原会话不重发，Codex 换到 Claude 后原读取工具仍只执行一次。
- `billRed` 在两端复现池内另一账户账单先到时被误认已核实。`billFix` 各通过 3 项、6 个子例。两个顺序都保留差异并冻结原路径。许可撤销后原调用重复补账只结算一次。未知用量保持待核，不据进程事件推断费用。
- 排查记录见本机 `.sovra/b07/first-error.md`。首次编译缺空间、夹具多余导入、未显式指定 Worker 客户端、冻结前的旧观测、验证脚本变量顺序及不受支持的临时目录均单独处理。这些失败不计入行为反例。历史偶发故障不据此认定修复。

### B07 批末回归

以下共同结果覆盖 T037、T039 的最终版本。双端使用 `GOMAXPROCS=2`、`GOMEMLIMIT=512MiB`，Windows 旅程和普通测试用 `-p 1`，WSL 用 `-p 2`，两端竞态全量按平台错峰用 `-p 1`。Go 测试均加 `-v -timeout=600s`。

```text
go mod verify
go test -race -count=1 -run '^TestB07|^TestSwitchSentAndLateOldFacts|^TestRecoveryJourney|^TestModelExitLostReceipt|^TestBridgeActualSessionStreams|^TestRedirect$|^TestHandoff|^TestPrepareUnavailable' ./...
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
gofmt -l internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

两端旅程各 39 项、101 子例，普通和 race 全量各 467 项、727 子例，顶层名称一致。Windows 两轮仅 TestObserveFileGuards/symlink 因符号链接权限跳过，WSL 两轮通过该子例。模块、vet、格式、SDD 和 Git 差异检查通过。204 份文件摘要一致，汇总 SHA-256 为 0b6d094c705355f5c9394e935c9a813bb8cf8bb3aeceb09372c3d1aaa2191f7a。仓库工具各 8 项。用同一 unittest 命令将目录分别换为 `spikes/` 下的 `issue_to_result`、`provider_subscription`、`task_control_recovery`、`client_protocol` 和 `sqlite_stop`，各端合计 116 项。证据见 `.sovra/b07/audit.json` 和两端 `fullB07-*`。Windows 普通全量第一次编译因 D 盘空间不足退出 1，零命中。将编译缓存、构建和测试临时目录分配到 C 盘后，`tempC-test` 原命令和同一源码通过。较早的 `fullFinal` 因补充账单顺序反例触发源码变化保护，未采用。

首次 `fullB07-race` 两端退出 1。Windows 两组桥测试的角色和 MCP 子进程在入口记录出现前退出 66。隔离子进程单独限制为 64 和 128 MiB 时，竞态检测器分配失败，系统错误 1455，退出 66 且无入口记录。256、512 MiB 和不加限制时均进入并退出 0。首次专项复验 `isolatedBridge` 编译也见 1455 和空间不足。恢复原模块路径、核验依赖、资源回升后 `isolatedRoom` 两项通过。WSL 的许可提交中断测试在 revoke/before 重开后报变更无效。只在临时诊断覆盖层复核原许可，生效前 1 纳秒拒绝、生效点允许撤销。WSL 串行复验的相邻采样中，墙钟曾倒退约 0.501 秒，单调时钟仍前进。首错没有同次采样。去掉覆盖层的 `isolatedGrant` 八组中断顺序均通过。两端保留首错，原失败没有同时刻完整的分配或取时证据，不能断定根因或声称历史故障已修复。采用 `serial-race` 同一源码全量结果，记录内存与时钟，不改变断言、许可、超时或跳过条件。

受信本机回放进程没有真实模型出口。只证明固定合成接收与控制提交可排序，未证明外部进程、网络或真实计费具有同等保证。WSL 不等同自有云。真实准入、订阅、账户、费用、跨机、渠道、CLI 与 MVP 均未验收。

## 后续 Go 生产验证入口

[生产任务](tasks.md#go-生产任务) T036–T039 已通过隔离验证。T027/T028 提供显式双向流的客户端协议与原账本检查点，T029 完成受控角色进程和受限工具桥，T030 完成显式许可和预算规则修订，T031 完成预算判定，T032 完成原子预留与跨期结算，T033 完成准备，T034 仅接入合成出口，T035 完成指定角色按修订改选及持久暂停。真实原版启动器默认禁用，本轮不自动扩展后续任务。T040 只作逐机准入，T017 使用 F01:T013 和 F04:T022 同一次运行的证据汇总，不重复运行模型。

按[分层验证](../../docs/mvp-delivery.md#分层验证)执行。逐项在 Windows 与 WSL 实测反例、定向回归和相关风险，核对实际接收数与状态顺序。批末集中记录同一版本的双端全量结果，各项分别列出证据与缺口。默认套件不得依赖真实账号、业务仓库或外部渠道。每项联验分别追加日期、平台与版本、授权范围、命令或操作、预期、实际、脱敏引用和未覆盖项；没有证据时保持未通过。

## F02:T040 Windows Codex 无账号声明与准入缺口

2026-12-20（本地日期，Asia/Shanghai）。前一窗口对固定 Windows 桌面内置 Codex 原版可执行文件逐项获得无账号声明检查授权，当前仅由 EVID:T004 补录已取得的结果，不继续执行客户端。其文件 SHA-256 为 `3f3cf63676a1904bdaeebd3cfa55e6d112f81b3612f4eb1244ac6995a488a9bd`，实际 `--version` 为 **0.179.0-alpha.5.1**。公开包元数据或初始化响应不能替代这份原可执行文件版本证据；原产品适配器的支持范围仍为 [0.177.1 默认文本协议](#go-codex-app-server-协议)。

### 原命令与结果

四条命令在本项新建的空临时目录执行，每条最多一次、期限 30 秒，标准输入关闭。子进程仅继承必要 Windows 系统变量，并明确使用空 HOME、USERPROFILE、CODEX_HOME 与临时配置目录；未传账号、项目、提示词或代理变量。

```text
codex.exe --version
codex.exe app-server --help
codex.exe app-server generate-json-schema --out default
codex.exe app-server generate-json-schema --out experimental --experimental
```

全部原退出码为 0；只执行版本、帮助与静态类型导出，未启动 app-server 服务或模型轮次。默认及实验声明分别保留 ClientRequest 原始字节，核 `thread/start`、`thread/resume`、`turn/start`、`turn/steer`、`turn/interrupt` 与 `account/read` 六个方法唯一存在；恢复所需 threadId、改令所需 threadId/expectedTurnId/input、取消所需 threadId/turnId 均在对应必需字段中。account/read 仅查类型，不发送身份请求。实验声明用于对照，不启用产品实验能力。

| 请求声明 | 方法数 | 原文件 SHA-256 |
|---|---:|---|
| 默认 | 110 | `7cd844aed36deb8cf1692e6a7b826ecfa831837297ce1f83f408976c4e849141` |
| experimental | 196 | `5851566096cb36aca43d565e88ba76c277c3367d9aebae677c27eed34693d7a0` |

### 证据、清理与限制

原四次命令、退出、版本与摘要保存在本机 `.sovra/a01-continue-20261220/codex-no-account-result.json`，请求类型为同目录的 `codex-default-ClientRequest.json` 和 `codex-experimental-ClientRequest.json`。成功后核精确独占目录与链接状态，清理本项临时根及其 842 个条目；共享 SDK、缓存和其他失败现场保留，见 `cleanup-codex-no-account.json`。未读取真实账号或私人配置，模型调用为 0，费用为 0，无真实外发。当前补录复用这些原记录，不重跑声明或清理。

上述结果仅证明所检查的请求声明。**实测版本与支持版本不符，不能据方法名与必需字段相同认定兼容。** 这份原记录未保存初始化响应、服务端通知、审批请求与相应响应的完整类型；本窗口之后另获授权的补证见[下一节](#f02t040-codex-默认响应与通知声明补证)。后续兼容修复须独立登记与验证，不得仅改版本常量、关闭版本检查或启用 experimental 来放行。空目录和最小环境也不证明操作系统隔离、系统密钥库不可达或全部出口可控。

T040 保持未勾选。当前还缺逐机逐角色的原版版本及使用条件、操作系统隔离、获准的真实只读身份与可控出口证据；Claude Code 和独立 Linux 设备另核。未来每次真实操作仍按 [A01 与逐项授权](../../docs/mvp-delivery.md#同一窗口内推进)准备，操作前重核具体文件、权限与环境。此记录不放行设备或角色，不证明订阅、真实用量、完整 T017、F03:T025 或 MVP。

本轮仅修改本指南、T040 的证据链接和工具清单。双端文档、链接、SDD、21 项工具及 Git 检查通过后，EVID:T004 独立本地提交；产品源码、依赖和测试未变，复用 [A01 最终共同回归](../001-issue-to-result/quickstart.md#最终共同验证--2026-12-20)，不重复 Go 全量。

## F02:T040 Codex 默认响应与通知声明补证

2026-12-20；EVID:T004 已提交为 `59c29fbbd33ce03a6913d345c9ef62f6efc7ddc3`。当前窗口明确授权固定同一 SHA-256 的 `0.179.0-alpha.5.1` 原版程序，在新建独占临时目录和空配置环境只执行一次下列默认静态导出，30 秒期限，不自动重试。此次授权仅补齐声明，不包含版本修改、账户查询、app-server 服务、experimental、模型或真实外发。

```text
codex.exe app-server generate-json-schema --out default
```

原退出 0，取得 **333 份 JSON 类型**。原 ClientRequest 摘要保持 `7cd844aed36deb8cf1692e6a7b826ecfa831837297ce1f83f408976c4e849141`；默认声明包括 110 个客户端请求、10 个服务端请求和 88 个通知。初始化、线程新建/恢复/查询、轮次启动/改令/取消响应及服务端通知、审批类型齐备。原类型归档 SHA-256 为 `247558071a3cbbfa5ff5332f122396919fe50bac2d733489b50e8e8c9dfb0400`。

### 对照当前适配器

对照的是同一产品源码 `internal/provider/codex.go` 实际消费的字段，不以整个声明集合推定产品支持全部能力。

| 范围 | 静态观察 | 实测缺口 |
|---|---|---|
| 初始化响应 | userAgent、platformFamily、platformOs 均有字符串声明 | 实际值与原初始化收件 |
| 线程和轮次 | thread/turn/turnId、线程 id/status/turns 及四种轮次状态均存在 | 实际对象身份、恢复与结束顺序 |
| 输入关联 | clientUserMessageId、可选 clientId、text/text_elements 均存在 | 原输入实收、处理和缺项核对 |
| 通知与用量 | 六类消费通知各唯一，tokenUsage 的原对象和五项必需计数有声明 | 实际通知时序、原请求用量及消费 |
| 审批 | 三类审批原对象字段、decline/cancel 与空权限的 turn 范围有声明 | 原版内建工具、系统隔离和出口 |

这些字段的存在只完成默认声明补证，不证明运行值、通信行为或完整兼容。当前 `NewCodex` 在使用流和账本前仍要求版本精确等于 `0.177.1`，所以该具体对象继续被拒绝；产品、版本检查和 experimentalApi 均未修改。扩大支持范围须先明确对象，再登记独立兼容任务，完成合成协议及双端回归；不能仅凭静态字段直接放行 T040。

### 取证和清理

原命令与退出、一次启动限制、源码及类型摘要在本机 `.sovra/a01-resume-evidence-20261220/codex-default-schema-result.json`、`codex-default-schema-inventory.json` 和 `codex-default-protocol-comparison.json`；公开类型为 `codex-default-schema-types.zip`。固定原版文件在执行前再次核摘要，未重跑版本、帮助、实验导出、GitHub 或旧清理。成功归档后核精确路径、链接与重解析点，已清理本项新建独占临时目录。模型与账户请求均为 0，费用为 0，没有真实外发。

本项仅由 EVID:T005 补录，双端文档、链接、SDD、21 项仓库工具与 Git 检查通过后独立本地提交，提交前后继承并核维护者身份。产品源码和测试未变，复用同一最终 Go 回归。T040 保持未勾选，剩余为支持对象与兼容验证、逐机逐角色的使用条件、系统隔离、获准只读身份和可控出口；F04:T021 的独立 Linux 设备仍缺失，不转 A02。

## F02:T041 当前精确 Codex 版本的隔离兼容

2026-12-20；开发基线 `189862782f03efa6a6abb2f9fb3a128754f0122d`。用户明确选择为 `0.179.0-alpha.5.1` 做隔离兼容开发，保留 `0.177.1` 与未知版本拒绝。范围、依赖和批准对象见 [T041 计划](plan.md#t041-当前精确-codex-版本的隔离兼容)与[支持契约](contracts/provider-routing.md#t041-当前精确-codex-版本)。本轮隔离兼容与最终验证已通过，T041 随本次本地提交完成；真实逐机准入 T040 保持未勾选。

只使用合成请求、独立无账号测试进程和临时 Git，不运行原版客户端、账号、模型、付费 API 或真实渠道。新版本请求与原响应均核人工审批审查、原 untrusted 和只读/禁网设置。最小公开声明夹具只含字段和枚举，全部测试身份、目录和输入为合成值。

```text
go test -json -p 1 -count=1 -timeout=300s -run '^TestCodexDesktopProtocol$|^TestCodexDesktopRoleVersion$' ./internal/provider ./tests/integration
go test -json -p 1 -count=1 -timeout=300s -run '^TestCodexDesktop' ./internal/provider ./tests/integration
go test -json -p 1 -race -count=3 -timeout=1800s -run '^TestCodex|^TestBridge|^TestB07Role' ./internal/provider ./tests/integration
go mod verify
go vet -p 1 ./...
go test -json -p 1 -count=1 -timeout=1800s ./...
go test -json -p 1 -race -count=1 -timeout=1800s ./...
gofmt -l <全部 Go 文件>
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

第一条先在旧实现执行，要求有效新版本分别在构造和角色入口因原精确版本检查失败，既有版本通过；不是编译失败。修复后再核全部新版本用例、未知版本零发送/零启动、审批或沙箱设置不符零新输入、两角色独立接收、重投、停止及原退出。WSL 使用 python3，在自己的 ext4 临时树执行。双端定向与风险专项通过后，对同一最终源码完成共同回归，记录首错、版本、源码、命令、计数和清理，再独立本地提交 F02:T041；真实 T040 不因隔离通过而勾选。

### T041 最终验证结果与证据

2026-12-20；最终产品与测试共 335 个文件，双端摘要相同：`3540939b682a5ed16480170c322f185416f7256d67e9777994a54a8f1826e7e1`。Windows 使用独占 NTFS 临时副本，WSL Ubuntu-24.04 使用独占 ext4 副本；Go 1.27.5、离线模块与隔离缓存。普通验证关闭 CGO，race 启用 CGO；原版客户端、账号、模型、付费 API 与真实渠道均未调用，费用为 0。

完整旧反例在两端均实测：0.177.1 的适配器、Router、Worker 通过，0.179.0-alpha.5.1 在相同三个入口因原精确版本检查失败；无编译失败。新版本支持与原角色入口复用不可变版本判断，未知版本零协议发送、零角色启动。启动与恢复显式请求人工审查，原响应不符时持久阻断；线程通知不代替设置响应。

| 检查 | Windows | WSL Linux |
|---|---:|---:|
| 当前精确版本定向 | 7 主测试 / 61 子测试 | 7 主测试 / 61 子测试 |
| 回执丢失 race ×20 | 20 主测试 / 0 子测试 | 20 主测试 / 0 子测试 |
| Codex、角色与桥 race ×3（复用） | 219 主测试 / 390 子测试 | 219 主测试 / 390 子测试 |
| 最终普通全量 | 626 主测试 / 1303 子测试 | 625 主测试 / 1304 子测试 |
| 最终 race 全量 | 626 主测试 / 1303 子测试 | 625 主测试 / 1304 子测试 |

模块核验、290 个 Go 文件格式、最终 `go vet -p 1 ./...` 均双端通过。最小公开声明夹具的原归档及 11 份来源摘要已核，包含 24 类最小对象；它是字段与枚举证据，不是完整 Schema 引擎或真实客户端准入。最终 SDD、工具、链接和 Git 文档检查在本次提交前单独记录。

**复用边界**：三轮专项与模块证据来自前一产品摘要 `5a3c2b555f97ed050928e958330d42bbc6b6c08a426a5a457b39492a666a00e0`。逐文件核对仅 `model_exit_test.go` 的回执测试增加稳定合成时间包裹；原函数体和断言完整保留，被专项选择或调用的代码、夹具、包级状态、模块及环境均未变化。最终摘要仍重新通过当前版本定向、受影响用例、格式、vet 与双端普通/race 全量。复用依据为本机 `final-evidence-reuse.json`，原记录不覆盖。

**首错与处理**：继承的第一份反例因会话中断缺退出码，补测发现角色退出结构比较的编译错误，随后发现重投断言未沿用已发送意图的明确拒绝契约。修正夹具后以 `red-version-valid` 取得完整反例，不把先前不完整或编译失败算作通过。第一份普通全量中，Windows 通过，WSL 的 `TestModelExitLostReceipt` 在重启后撤销许可时拒绝。双端覆盖层将撤销时刻设为原生效前 1 纳秒，都在同一行复现拒绝；WSL 带取时记录的 120 次自然诊断未复现，首次现场没有同步取时证据，不断言时钟回拨是其根因。该回执用例改用稳定合成时间，继续验证意图回滚、未知回执、重启零重发、在途预留与单次迟到结算；生产费用实现和保守拒绝边界保持，最终两端重跑通过。

**跳过与未验范围**：Windows 的既有 `TestObserveFileGuards/symlink` 因权限 1314 跳过，WSL 同例实测通过；未提升全局权限。无测试文件的辅助包不计为功能通过。当前版本定向、回执专项与三轮风险专项无跳过。T040 的原版进程实际设置、操作系统隔离、身份与出口控制仍需逐项真实验收；本轮不放行设备或角色，不核销 T017 或真实订阅组合。A01 仍为 2/4 项完成，F02:T040 与缺独立 Linux 设备的 F04:T021 保持未完成。

**Windows 包级时限**：第一次最终 race 的集成包在累计 30 分钟时超时，当时活动的 BSXA 单例仅运行 4 秒，已完成用例没有断言或构建失败；原日志与退出 1 保留。仅将 Windows 同一最终源码的包级总时限改为 3600 秒，以 `go test -json -p 1 -race -count=1 -timeout=3600s ./...` 重跑完整全量；测试、断言、业务期限、并发限制和跳过条件均不变。WSL 保留其已通过的 1800 秒完整结果。依据为本机 `windows-race-timeout-review.json` 与 `windows/final-full-race-budget.json`。

本机完整证据目录：`.sovra/a01-resume-evidence-20261220/t041/`。保留全部首次错误、原退出码、逐项计数、`red-valid` 与 `green-final` 清单、范围复用、默认声明来源和后续取时覆盖层；公开提交只记录本节脱敏结论。

**提交行尾核对**：声明夹具在受测副本中使用 CRLF，Git 按仓库 `text=auto` 保存 LF。逐字节去除行尾 CR 后与暂存内容相同，JSON 解析值完全一致；其余本项 Go 源码和测试与受测字节一致。这是合法文本存储转换，未改变声明字段、输入或运行行为，原双端证据继续适用。核对见本机 `staged-json-line-ending-review.json`。

## Windows 与 WSL2 后续真实准入计划

2026-12-20，用户确认以 Windows 与本地 WSL2 为后续主要测试环境。本节只同步计划，尚未启动新一轮原版客户端或取得真实身份、模型及用量证据；T040 保持未勾选，T041 的已完成隔离兼容和历史记录保留。Linux 侧准入可在 WSL2 逐项准备和授权，无需等待独立云主机就绪。

Windows 与 WSL2 分别记录原版可执行文件、精确版本、设备与角色、使用条件、原响应、只读身份、系统隔离和实际出口。先无账号，再针对获准对象核只读身份；模型调用与费用另行授权。WSL2 的配置、工作目录和证据使用 Linux 文件系统内的独占目录，不继承 Windows 凭据、私有配置或准入结论；挂载目录、互操作、敏感文件访问及网络约束按实际受测条件核验。空目录、默认声明或适配器版本支持都不单独证明准入。

Router/Worker 和两种客户端仍分别判定，缺证只阻断对应对象。每份结果注明 Windows 或 WSL2 环境与适用范围；同机 Linux 准入不证明独立自有云的身份、权限、订阅或出口条件，也不自动核销 T017 及完整组合。与 F04 复用同一次获准运行时，关联原角色、工单、尝试及操作，分别记录通信与客户端结果。

通信、断连与恢复按 [F04 主测试方案](../004-local-cloud-continuity/quickstart.md#windows-与-wsl2-主测试方案)准备，实际执行遵守 [A01 逐项授权](../../docs/mvp-delivery.md#同一窗口内推进)。真实 Windows 休眠事件链和独立云部署另留证，当前 A01 的原任务状态及依赖保持。

## F02:T042 受信启动与早退诊断

受信启动加核验后，旧 `TestB09LocalRunControl` 将启动与协议准备计入 5 秒撤权期限，Windows race 在尚未到达 Worker 屏障时失败。保留 `final-v2-race-win` 及 `control-diagnostic-win` 首错；隔离对照显示 Windows 到达屏障约 7 秒、屏障后完成约 0.16 秒，WSL 同样通过。夹具现在先在 20 秒内确认准备完成，由测试显式放行停止输入，再保持原 5 秒撤权断言及实收计数，避免准备耗时和控制阻塞混判。修改后的双端 race 定向通过，见本机 `final-control-fixture-*`；此测试变化后的源码另做双端普通与 race 全量。

`TestLauncherActualEarlyExitBeforeInput` 另让独立无账号角色在首个输入前实际退出 17，核原等待、零后续输入及脱敏诊断；主动清理与意外早退分开，不把原 stderr 写入记录。

最终复核另以 `TestLauncherImageGrowthExceedsReadLimit` 在两端让合成镜像于读取期间从 256 MiB 增长一字节，旧读取路径均实际返回空对象和空错误。修正后超过读取上限明确拒绝；首错与定向通过见本机 `t042-growth-red-*`、`t042-growth-fixed-*`。此修改使前一摘要的全量证据失效，按更新后的同一最终代码重新验证。

B17 使用 `NewTrustedLauncher` 固定设备、角色、精确版本、配置与隔离修订、镜像摘要及文件身份。平台创建和原句柄核验均须显式提供，缺失时返回 `ErrSessionDisabled`。登记、创建前及输入前核完整镜像，并复核原创建身份、实际镜像、环境、参数、目录与限制；不发现或启动原版客户端。

`LaunchError.Diagnostic()` 与 `Session.Diagnostic()` 只给离散阶段、问题码、系统码、原等待及清理结果，不采集 stderr、环境正文或账号。部分创建先关闭已建端点并停止所属进程，确认退出才释放独占；未知等待保持占用，`ReconcileExit` 只核原退出，不重启或重放。已收的有界协议帧可在原退出后读完，不能据此新增输入或工具。

先在旧入口实际失败的三例为 `TestLauncherEarlyFailureDiagnostic`、`TestLauncherUnknownWaitRetainsOwnership`、`TestLauncherImageReplacementBeforeInput`。修复后追加固定对象、原句柄替换、配置与限制冲突、正常握手一次及部分创建清理。命令（两端相同，WSL 使用 Linux 工具链和独立临时根）：

```text
go test -count=1 -v -run '^TestLauncher|^TestSession|^TestBridge|^TestCodex|^TestClaude|^TestB07Role' ./internal/runner ./internal/provider ./internal/store ./tests/integration
```

首轮回归捕获退出后队列无法读完，以及 Windows 测试临时根未规范化造成的工作区拒绝。保留首错，恢复队列读取语义并仅修正隔离测试环境的路径。开发证据在本机 `.sovra/b17-15e74c6/`；共同最终验证随 T044 记录。T040、T045、T046 及真实准入保持未完成。

## F02:T045 Linux 受限启动器

B18 仅承接 T045。`NewLinuxLauncher` 从受信宿主登记固定协调镜像、角色/桥镜像、参数和显式公开 ELF 运行库，不发现客户端或账号。`local.LinuxInspectionLauncher` 与 `local.LinuxRoleLauncher` 分别装配检查和业务用途。无账号检查不接受业务正文，生产角色缺原运行的身份/出口核验能力时拒绝；普通配置不能构造这些能力。

Linux amd64 的每个角色和桥在独立 user/mount/pid/net/ipc 名称空间中执行。根为只读，只有原角色会话挂载可写且不可执行；不挂载宿主 `/proc`、WSL 互操作、其他角色或工作区。协调入口清除能力、锁定 root 特权恢复并对全部线程安装 seccomp，只允许必要运行线程，拒绝任意进程派生、挂载/名称空间变更、IPv4/IPv6/Unix socket、共享 IPC、异步 I/O 和进程窥探旁路。固定协调程序在同一 PID 执行目标镜像，原角色和桥分别退出，不增加 cgroup 委派或宿主权限。

父端以原 pidfd 和创建时间核实际镜像、根/cwd、两套管道、参数/环境、身份映射、挂载标记及每个线程的限制。准备阶段扫描镜像摘要，最终账本入口仅取有界本机原进程观测。重开或迟到只核原事实，失效的原 pidfd 不由新进程替代。部分创建先停止所属端点，退出未明保留占用。挂载源须属于当前名称空间，挂载前后都与父端原目录 FD 核 inode；执行失败通过仅就绪/诊断用途的 close-on-exec 管道保留原系统码。

本批证据仅存 `.sovra/b18-250d4d3/`。旧普通进程反例实测能读取跨角色合成标记、创建 IPv4/Unix socket 及派生进程。首个原生实现的继承 O_PATH 挂载源返回 EINVAL，细分到 `linux_mount_session` 后改用本名称空间路径并保留前后身份核验。派生探针的默认 stdio 先因无 `/dev/null` 失败，显式使用原三个管道后实测 clone 拒绝 EPERM；两份错误各自留证，不能将缺文件当作进程隔离通过。Windows 旧 PowerShell 包装器将离线模块下载的 stderr 当异常，改用项目 PowerShell 7 并保留 Go 原退出。WSL 一次缺失临时目录的提取失败发生在测试之前，恢复本批目录后继续，未重复原反例或真实操作。

Windows 首轮共用旅程因本批包装器使用前斜杠 `TEMP` 而失败。隔离副本细分到 `Workspace.Bind`，实际观察为 absolute=true、canonical=false、scope=true、local=true；保持原生产检查，修正本批 `TEMP/TMP/GOTMPDIR` 为 Windows 规范路径后，同一诊断用例通过。诊断只改独立副本并保留两端原命令，未将定位修改带入产品或修改旧断言。首轮整包失败保留，不计通过。

原生协议用例通过两款生产适配器初始化和原会话核对；合法 Worker 在原工作区实收一次，Router 清单为空。原生并行两单分别交付一次，一单原退出后另一单继续；迟到调用不重放。撤权与身份冲突先到时零新工具登记。五项额外启动环境反例在旧路径实际创建角色，现完整匹配主管派生的环境并在创建前拒绝，脱敏记录只含类别、系统码及原退出。

本机旧 `final-v1` 不作为最终版本通过。新增协议及环境反例后共同源码更新为 `final-v3`；旧 WSL race 的 Go 日志保留，但更新运行中的 Bash 包装器造成后续解析失败，整体原退出缺证，缺证不计通过。最终使用单独固定的包装器，运行期间不再修改。

`final-v3` WSL 普通在既有 `TestB07RolePaidBarrier/codex/revoked` 的原费用撤权断言失败，错误为许可变更无效。原现场没有同步的许可生效与检查取时，未断言宿主回拨。双端独立合成账本将原许可生效时间设到检查时刻之后，都在原 `model_exit_test.go:157` 的撤权断言复现拒绝。该四分支顺序夹具现使用独立合成时钟，双端各 20 轮/80 子例通过；保留获准准备、撤权先到零接收、先收后撤权一次、迟到账户冲突与两次结算断言，生产许可时间检查不改，不解释为宿主时钟已修复。测试变化后最终共同版本为 `final-v4`。

```text
go test -count=1 -v -run '^TestB18' ./internal/local ./tests/integration
go test -race -count=1 -v -run '^TestB18|^TestLauncher|^TestSession|^TestB09' ./internal/runner ./internal/local ./tests/integration
```

**B18 最终共同验证 · 2026-12-22**。Go/测试/模块共 304 份，同一规范化源码摘要 `d3304cae97b75460b4b0a189b0d9e683f143bf6f33ad1883e4a239f95399feca`。工作区、Windows 私有副本和 WSL Linux 私有副本逐文件与完整集合一致；两端 Go 1.27.5，模块校验、格式与 vet 通过。

| 最终检查 | Windows | WSL Ubuntu-24.04 |
|---|---|---|
| 普通全量 | 645 顶层、1372 子例、13 测试包；原退出 0 | 653 顶层、1396 子例、13 测试包；原退出 0 |
| race 全量 | 645 顶层、1372 子例、13 测试包；原退出 0 | 653 顶层、1396 子例、13 测试包；原退出 0 |
| 原生平台旅程 | 共同能力/用途拒绝及受影响旅程通过 | 两客户端/两角色、生产协议初始化与原会话、合法桥、13 运行/拒绝对照、环境拒绝、原退出及恢复通过 |

原命令与退出见本机 `.sovra/b18-250d4d3/final-v4-{plain,race}-{win,wsl}.log`；四组均采用 `go test -count=1 -p 4 -timeout=3600s -json -skip '^TestF03T026(Identity|ProcessExit|ExitSafety)$' ./...`，race 另加 `-race`。时限仅为整包累计，未放宽业务期限。上述三组原授权专项本轮排除、不计通过，不因历史验收而重跑；Windows 的旧文件符号链接子例因权限跳过，WSL 同例实测通过。原生 B18 用例无跳过，无竞争报告。最终 SDD、26 项工具、前置、链接和 Git 检查通过后仅核销 F02:T045，继承维护者身份作一个本地提交。

原版客户端、真实只读身份、模型及订阅出口、独立云部署和 T040 未验收。直接网络始终封闭；宿主核验能力不得将该系统限制改报为可直接外发。B19 与 A01 不在本轮委托内。

## F02:T046 Windows 受限启动器

B19 仅承接 F02:T046，开发基线 main / 84ec5c8219f3e540e6cbc21d0da99ecf50bd3d5f，直接前置为 T043、T044 和 F01:T029。Windows amd64 受信宿主登记固定角色、桥、参数及显式运行库，普通 JSON 不能构造能力；检查和生产分别通过 local.WindowsInspectionLauncher 与 local.WindowsRoleLauncher 装配，业务仍需绑定原运行的身份与出口核验。原版客户端、账号、模型、付费 API、真实仓库和渠道均未调用。

目标执行前固定原镜像并施加共享应用组 opt-out、唯一 registryRead、禁止派生、Win32k/扩展点/动态代码/映像加载策略、独占 Job、精确目录权限与各端三个标准管道。父端核原令牌、实际镜像、创建时间、参数、环境、目录及管道对象；桌面按原持有对象、映射后的精确 DACL、低完整性标签、原进程参数和内核限制联合核验。原角色和桥分别退出，清理失败保持占用，只允许核原退出并接续未完成资源。其他平台明确拒绝 Windows 装配。

先前旧普通进程已实测跨角色读取、多余句柄、任意派生及本机网络可达。正常 Worker 在原工作区完成一次合法操作，Router 无工具；两款生产适配器分别初始化并核原会话，撤权与身份失效先到零新增，原退出 17、另一单继续、迟到与 unknown 不重放分别留证。共享应用标记用普通 AppContainer 作读取正对照，私有假服务先核真实接收，再核受限实例零新增；IPv4/IPv6 的 TCP/UDP 四个接收端同样先核正对照。

本窗口接续保留最后一版的编译失败与桌面观测失败。远程线程桌面查询在当前限制下返回零；单因素诊断确认 USER32 加载受 Win32k 禁用阻断，产品改为原对象、创建参数与内核限制的联合核验。具体权限映射差异及桌面名称、ACL、标签三项拒绝均已实测。首错和有效专项按 .sovra/b19-84ec5c8/ 逐次保存，原始失败不覆盖；默认 WSL v1 的历史故障及 B18 放行阻断继续保留。

```text
go test -count=1 -timeout=300s -p 1 -v -run '^TestB19' ./internal/local ./internal/runner ./tests/integration
go test -race -count=1 -timeout=600s -p 1 -v -run '^TestB19' ./internal/local ./internal/runner ./tests/integration
go test -count=1 -timeout=300s -p 1 -v -run '^TestB19|^TestLauncherBridge|^TestLauncherTrustedHandshakeAndChangedIdentity$|^TestLauncherEgress' ./internal/local ./internal/runner ./tests/integration
python -B -X utf8 tools/verify.py batch --base 84ec5c8219f3e540e6cbc21d0da99ecf50bd3d5f --plan
python -B -X utf8 tools/verify.py batch --base 84ec5c8219f3e540e6cbc21d0da99ecf50bd3d5f
```

前两条在 Windows 独占临时副本运行，第三条在 WSL ext4 临时副本核共同桥、出口和平台拒绝。Windows race 覆盖启动器、原桥、撤权与最终接收的父端；合成子进程按同源码构建普通目标，保留完整系统策略。原 instrumented 目标因动态代码策略退出 0xc0000604 的现场保留，不以放宽策略取得通过。共享夹具确认原退出后先关闭父端持有的输出写端副本，非零原码先报错，随后有界读取原回复。批末工具按 L3 对同一源码执行双端普通/race 全量、格式、vet、SDD、工具和 Git 检查；无输入变化时复用有效专项。真实准入和三组需要原授权的 T026 系统专项不纳入本轮，T040 保持未完成。

### B19 最终验证 · 2026-12-24

Go 1.27.5 的双端同版 L3 已通过，命令为上面的 `batch --base 84ec5c8219f3e540e6cbc21d0da99ecf50bd3d5f`，总耗时 1576.805 秒。本机原始证据为 `.sovra/verify/20261224-022049-95d68f2d/`，两端 `result.json` 和共同 `summary.json` 均为通过；产品输入摘要为 `4ce2cb8f973906920e6f7d281a49af9f5254f17d5bf97c9a79047c34444aa322`，工具与日志摘要一致。

| 验证 | Windows | WSL | 本机证据 |
|---|---|---|---|
| B19 定向 race | 26 顶层、63 子例通过，无跳过 | 不执行 Windows 原生用例 | `b19-84ec5c8/continuation-windows-race-final/` |
| 共同桥、出口和平台拒绝 | 已包含于专项及全量 | 12 顶层、61 子例通过，无跳过 | `b19-84ec5c8/continuation-wsl-common/` |
| 普通全量 | 671 顶层通过；1435 子例通过、1 子例跳过 | 655 顶层、1396 子例通过，无跳过 | L3 两端 `plain-*.log` |
| race 全量 | 671 顶层通过；1435 子例通过、1 子例跳过 | 655 顶层、1396 子例通过，无跳过 | L3 两端 `race-*.log` |
| 模块校验 | `go mod verify` 通过 | `go mod verify` 通过 | `b19-84ec5c8/continuation-{windows,wsl}-modules/` |
| 格式、vet | 通过 | 通过 | L3 两端 `format.log`、`vet.log` |
| SDD、工具、Git 检查 | 通过，工具 40 项 | 通过，工具 40 项 | L3 `win-checks.log`、`wsl-checks.log` |

两端普通和 race 均按各自发现的完整清单核对开始、结束、重复、缺失及原退出，零失败；B19 无跳过。唯一 Windows 跳过为既有 `TestObserveFileGuards/symlink`，原因是本机符号链接权限不足，WSL 普通和 race 同例均通过。`TestF03T026Identity`、`TestF03T026ProcessExit`、`TestF03T026ExitSafety` 按原授权边界单列排除，不以本轮结果核销。

上述原批末证据的产品输入、工具摘要、原始日志及完整用例集合已独立复核，无缺失或重复。用户随后明确要求完成后提交并推送；提交前新增验证及夹具修正见下节，旧版全量不替代修正后的最终结果。F02:T046 的实现、测试、文档及清单仅在最终验证通过后随本项独立提交核销。默认 WSL v1 的历史缺陷与 B18 放行阻断保留，真实客户端、身份、模型、费用及出口未验收，T040 未放行。

当前通过专项的私有根清理均有确认。此前自动审批以 `blocked by policy` 拒绝终止挂起测试和递归清理的组合命令，未执行且未绕过；原命令按其既定超时自然退出 1，所属临时根随后删除。原失败的应用配置对象缺独立删除证据，保留这一限制，不扫描私人注册表或处理其他历史 Windows 目录。

### B19 提交前补验 · 2026-12-24

本机 `20261224-141123-7565b933` 的复用检查在两端 Go 版本查询处找不到工具，测试未启动。恢复既有公开 Go 1.27.5 和编译器路径后，`20261224-142026-5bd2a67e` 新跑双端 L3；WSL 普通全量的 `TestPrepareMigrationAndWindow` 和 `TestSwitchUnknownProtocolAndTools/tool` 在费用准备处返回 `grant_denied`，首错与原版本日志保留，不能使用旧通过覆盖。

两项夹具分别覆盖迁移/跨期预留和未知协议/工具/外部接收的暂停。在新独立合成账本中将许可生效时间置于准备检查之后，Windows 和 WSL 各两例均确认原准备返回 `paused/grant_denied`，证明生产的保守拒绝保持。首错没有同次生效与检查采样，不断言宿主时钟是历史根因。仅为上述两个测试体增加稳定合成时序，未改共享夹具、生产许可时间检查、预算、迁移或未知不重放断言。

修正后两端普通及 race 定向均通过，证据为 `20261224-143208-0db28fc7`（迁移/跨期预留）和 `20261224-143208-37ac7570`（未知事实四分支），原退出均为 0。未来许可的独立拒绝对照保留在 `.sovra/b19-84ec5c8/future-grant-counter/`；首个 Windows 记录脚本未解析工具路径、测试零启动，修正路径后 Windows `win-retry` 和 WSL 各两例 race 通过并确认临时根清理。记录脚本修正不改变产品输入。

修正后的同一最终产品输入重新执行 `python -B -X utf8 tools/verify.py batch --base 84ec5c8219f3e540e6cbc21d0da99ecf50bd3d5f`，通过本机已明确的离线工具链入口完成双端 L3，记录为 `.sovra/verify/20261224-150536-56d107cc/`，原退出 0，耗时 1868.335 秒。最终产品摘要为 `4894f61695ef4224c6fe2ea6f08b202f068599cfda8c187fe9fa18210431d342`，源码、验证工具和原始日志摘要均复核相符。没有拼接原批末或未修正版的分片。

| 最终验证 | Windows | WSL |
|---|---|---|
| 普通全量 | 671 顶层、1435 子例通过，1 子例跳过 | 655 顶层、1396 子例通过，无跳过 |
| race 全量 | 671 顶层、1435 子例通过，1 子例跳过 | 655 顶层、1396 子例通过，无跳过 |
| 格式、vet、SDD、工具和 Git | 通过，工具 40 项 | 通过，工具 40 项 |

各端普通和 race 均按完整适用清单核开始、结束、重复、缺失及包结果，全部通过；仅 Windows 既有 `TestObserveFileGuards/symlink` 因权限跳过，WSL 同例通过。三组 T026 系统专项仍按原授权边界排除。最终文档及清单更新另做双端 L0，核对受影响链接、SDD、40 项工具和工作区/暂存区；文档不改变最终产品输入，不再重跑 Go 全量。本项随独立 F02:T046 提交核销，真实 T040 与旧默认 WSL/B18 阻断保持。

## F02:T043 角色与工具桥绑定

`LaunchSpec` 固定桥镜像、参数摘要和修订；平台观测须同时证明原角色创建身份、桥创建身份及两套不同的管道。Router 清单为空，Worker 仅登记 T029 的原操作。原 `WithRoleSessionVerifier` 在 Worker 的计划、登记和最终交付事务内再次核原桥，不新增权限、表或账本。复核只允许有界本机句柄观测，不在事务内扫描镜像、执行进程或联系网络。

旧入口的 `TestLauncherBridgeBindingBeforeRegistration` 在两种协议下实测错桥与跨角色各登记了一项意图；断桥、撤权与内建工具对照当时已拒绝。修复后全部零新增，`TestLauncherBridgeLegalOnceAndRouterEmpty` 核两款 Worker 各交付一次、查询不重放及 Router 零工具，`TestLauncherBridgeFinalBindingBarrier` 在最终交付前替换原桥仍为零接收。原角色和桥分别取 `EndpointExit`，任一未知保留独占。

```text
go test -count=1 -v -run '^TestLauncher|^TestSession|^TestBridge|^TestB07Role' ./internal/runner ./internal/store ./tests/integration
go test -race -count=1 -v -run '^TestLauncher|^TestBridgeDisconnectBeforeFinal|^TestSessionRejected' ./internal/runner ./internal/store ./tests/integration
```

本机证据沿用 `.sovra/b17-15e74c6/`。Windows 首轮 race 捕获旧非法启动夹具将创建耗时算入拒绝 Wait 的断言，并在创建失败后调用空 Wait；保留首错，增加创建完成屏障后仍按原 700 ms 检查拒绝不等待，创建错误原样返回。平台原句柄观测在测试中显式注入；本次不证明原版客户端能使用该桥或其系统隔离，不放行 T040。

## F02:T044 身份检查和业务出口分离

后续 `final-v4` 的 WSL 普通通过，但 race 在 `TestPrepareChargeRollbackAndNarrow` 回滚后的再次准备返回 `grant_denied`。首错没有同时刻的许可生效与检查采样，未断言归因。双端受控夹具把许可生效时间设到未来，都在原再次准备断言复现拒绝；该回滚与收窄用例现使用独立合成时钟，双端各 20 轮通过，原预留、回滚和收窄断言保留，生产许可时间校验不改。被替代的 v4 运行明确终止并核所属进程退出，最终共同记录改为 `final-v5-*`。

上一版 `final-v3` 的 Windows 普通/race 及 WSL 普通完整通过，但 WSL race 的 `TestSwitchIntentInterleaving/在途尚未核清` 在原发送已确认未发后的再次明确改选返回 `isolation_lost`。首错缺少同步取时证据，未断言根因。双端受控覆盖层将观测设为冻结前 1 纳秒，都在原最后断言复现拒绝；生产时间检查保持不变。该交错夹具现于每个分支内使用独立合成时钟，双端各 20 轮、40 子例通过，原未知占用、未发确认和零重复交付断言保留。初版对照将子测试放入时钟泡而触发框架限制，失败记录保留，调整位置后通过。本次测试变化后的共同证据使用 `final-v4-*`，不把稳定夹具解释为宿主时钟已修复。

`LaunchPurpose` 明确无账号检查、只读身份和业务运行三种用途。检查进程不装配业务工具，流只接受有限的无业务协议消息；身份读取禁止刷新，不能转换为业务出口。`ReadIdentity` 只返回同一次原句柄核验的脱敏对象，既不是费用许可也不是业务发送权。

`NewRunModelExit` 绑定原 Session、固定完整 Route 和同一 Store。业务运行须同时核同一镜像/配置/隔离修订、原角色与桥、只读身份来源、固定接收方以及每次重试、备用和代理的可约束性。未知或缺实现默认禁用。`engine.Send` 与 `OpenRole` 的派发共用 `ModelExit.deliver` 和 T034 的原发送意图、授权与费用账本；最终短事务再核原运行，提交后保持同一写连接到有界合成接收完成。撤权先到新增零次，接收先完成保留已发事实。

旧入口在两种协议下各接收一次检查阶段的业务输入；身份/运行证据改变后，独立无账号接收进程仍收到正文。反例首错保存在本机 `.sovra/b17-15e74c6/t044-red-*.log`。修复后 `launcher_egress_test.go` 覆盖检查零模型、合法一次、身份冲突、重试/备用/代理不可控、最终撤权、接收先完成、回执丢失与重开账本不重放；原模型费用和控制出口回归另核。测试只显式注入合成原句柄观测与固定接收进程，不读取账号、不启动原版或模型。

```text
go test -count=1 -v -run '^TestLauncher|^TestModelExit|^TestB07Role|^TestControlRace|^TestB16FinalModel' ./internal/runner ./internal/store ./tests/integration
go test -race -count=1 -v -run '^TestLauncherEgress|^TestModelExitConcurrentControl|^TestModelExitLostReceipt' ./tests/integration
```

本批不开放真实出口，不勾选 T040/T045/T046，也不执行 A01 或转入 B18/B19。原历史失败和停止状态保留。

### B17 最终共同验证 · 2026-12-22

T042、T043、T044 的最终 Go 文件、测试与模块共 297 份，规范化 SHA-256 汇总为 `7a6fa5774e1ceb48389af4e7c6568edc2a16f5e41bbe6b1204ee8b9e8a5f99bc`。两端以同一源码分别执行普通及 race 全量，Go 1.27.5，Windows 与 WSL Ubuntu-24.04 使用各自原生工具链、独立临时目录和离线模块缓存。

| 检查 | Windows | WSL |
|---|---|---|
| 普通全量 | 644 主测试 / 1372 子测试，13 包 | 643 主测试 / 1373 子测试，13 包 |
| race 全量 | 644 主测试 / 1372 子测试，13 包 | 643 主测试 / 1373 子测试，13 包 |
| 独立 T042 / T043 版本的启动与控制专项 | 11 / 15 主测试通过 | 11 / 15 主测试通过 |
| 模块、格式、vet、SDD、工具、链接和差异 | 通过；工具 26 项 | 通过；工具 26 项 |

最终普通命令为 `go test -json -count=1 -v -p 4 -timeout=3600s -run . -skip '^TestF03T026(Identity|ProcessExit|ExitSafety)$' ./...`，race 另加 `-race`。3600 秒仅是包累计时限，业务期限、权限和撤权断言保持。两端最终四份日志均有原退出 0，所有测试包完成且已开始的测试均结束。独立提交版本从基线及分项快照构建，逐份核 Go 文件等于格式化后的已测源码；各项实现、测试、状态和记录分别随完整编号提交，共同记录随 T044 提交。

上一版 `final-v3` 的 Windows 普通/race 及 WSL 普通完整通过，但 WSL race 的 `TestSwitchIntentInterleaving/在途尚未核清` 在原发送已确认未发后的再次明确改选返回 `isolation_lost`。首错缺少同步取时证据，未断言根因。双端受控覆盖层将观测设为冻结前 1 纳秒，都在原最后断言复现拒绝；生产时间检查保持不变。该交错夹具现于每个分支内使用独立合成时钟，双端各 20 轮、40 子例通过，原未知占用、未发确认和零重复交付断言保留。初版对照将子测试放入时钟泡而触发框架限制，失败记录保留，调整位置后通过。本次测试变化后的共同证据使用 `final-v5-*`，不把稳定夹具解释为宿主时钟已修复。

后续 `final-v4` 的 WSL 普通通过，但 race 在 `TestPrepareChargeRollbackAndNarrow` 回滚后的再次准备返回 `grant_denied`。首错没有同时刻的许可生效与检查采样，未断言归因。双端受控夹具把许可生效时间设到未来，都在原再次准备断言复现拒绝；该回滚与收窄用例现使用独立合成时钟，双端各 20 轮通过，原预留、回滚和收窄断言保留，生产许可时间校验不改。被替代的 v4 运行明确终止并核所属进程退出，最终共同记录改为 `final-v5-*`。

**首错与排除**：早期未排除的 WSL 全量在 `TestF03T026Identity`、`TestF03T026ProcessExit`、`TestF03T026ExitSafety` 因缺少 cgroup 委派失败。本批不执行 A01、不提权或更改委派，最终两端明确排除这三组，记为未验证且不计通过。Windows 的 `TestObserveFileGuards/symlink` 子例因权限跳过，WSL 同例实际通过。上述隔离通过不表示原版客户端、真实身份、真实系统隔离或业务出口通过。

镜像增长修正后，前一摘要的全量已失效。其后 Windows race 又在旧控制夹具尚未到达 Worker 屏障时超时；WSL race 在仍运行约 3 秒的恢复测试处触发 1200 秒包累计时限。首错保留在 `final-v2-race-*`，没有用后来通过覆盖。双端隔离对照先证实准备和撤权计时混用，再增加显式停止输入屏障、保留原 5 秒撤权断言并定向通过。修改后的 `final-v5-*` 是本批最终共同证据。旧版本进行中的 `continuation-race-*` 已明确终止并核实所属测试进程退出，未作为最终结果。

早期 Windows 普通集成包 600 秒超时、旧 WSL 日志截断、CRLF/临时根设置失败与 Windows 分项包装脚本切换目录后的相对路径错误均保留；后者在第二项测试启动前失败，已使用绝对路径补齐 T043。当前源码、四份全量和两端分项完成记录独立核对，缺失或失败的旧运行不算通过。

本机 `.sovra/b17-15e74c6/` 保留 `final-v5-{plain,race}-{win,wsl}.log`、`final-v5-static-*`、`final-v3-staged{42,43}-*`、`source-manifest.json`、`validation-audit.json`、`execution-results.json`、`commit-candidate-audit.json` 和 `candidate-extra-audit.json`。未覆盖的真实门槛不变，T040/T045/T046 保持未完成，不转 B18/B19/A01。

### 生产启动器隔离验证

以下为 T042–T046 的复现步骤；T042–T044 见 [B17](#b17-最终共同验证--2026-12-22)，T045 见 [B18](#f02t045-linux-受限启动器)，T046 见 [B19](#b19-最终验证--2026-12-24)。按[批次](../../docs/mvp-delivery.md#客户端启动器开发与准入)逐项验证。全程使用合成配置、无账号测试进程、独立计数的无害接收端和隔离临时仓库。不得用本机历史验收脚本接替 Runner，不启动原版、不读账号、不调用模型。测试通过只核销对应开发任务。

| 任务 | 先在旧实现实测的反例 | 实现后必须同时看到的结果 |
|---|---|---|
| T042 启动 | 进程在首次输入前退出，或检查与启动之间镜像被替换。核对是否漏掉首错或错误发送 | 正常对象能收到一次握手。替换对象零输入，早退保留脱敏错误类别、系统返回值、原退出及清理结果，未知退出仍占用 |
| T043 桥接 | 用其他角色的桥、同名替换程序或断开的管道请求操作 | Router 零工具动作。两种 Worker 各自只通过本会话的桥完成一次获准操作。独立接收端核合法一次、越界零次，查结果不重新执行 |
| T044 出口 | 只读检查夹带业务输入，或在准备和接收之间撤销、切换代理、触发重试 | 只读时模拟模型端零接收。获准交付一次，撤销先到零接收。丢回执后重启不重发，不能限制备用路径时连首次输入也阻断 |
| T045 Linux | 合成进程需要运行线程，同时尝试读取另一角色标记、访问宿主挂载、互操作或私有代理 | 在 WSL2 走实际 Linux 实现，核必要线程可用、专属目录可写、越界拒绝、两角色退出和桥实收 |
| T046 Windows | 合成进程尝试继承多余句柄、读取共享标记、启动非核准子进程或借服务转发 | 在 Windows 走实际 Windows 实现，独立核身份、句柄、进程归属及受限桥。必要路径成功，其他接收端零次 |

每个平台都用两种协议跑 Router、Worker，区分权限核对、协议写入、独立接收和实际退出。再从验收入口尝试投递任务正文，从未准入的生产入口尝试启动角色，两者均须拒绝。另测两单并行、迟到回执、撤权和原进程被替换。平台专项必须在目标系统实测；另一端运行共用契约和受影响回归。仅编译、零命中或只拒绝所有请求不算通过。按[分层验证](../../docs/mvp-delivery.md#分层验证)记录首错、同次进程证据、实际计数及未验范围。

### 客户端准入分项执行

2026-12-21 修订。[T040](tasks.md#go-生产任务) 全项依赖 T039、T045、T046 和 F03:T026。T045、T046 分别承接 T042–T044。按[分平台顺序](../../docs/mvp-delivery.md#客户端启动器开发与准入)核对可先做的部分，不将其他设备的成功结论移植到本机。

按[补验顺序](../../docs/mvp-delivery.md#a01-补验顺序)为 Windows、WSL2 各列 Codex 和 Claude Code 的 Router、Worker，共八行。每行写明设备、原版来源与摘要、精确版本、使用条件、配置修订代号、隔离方法和授权账本。逐格填已证、缺证、失败或未开始，关联同次运行的脱敏证据、下一动作和停止条件。共用证据须注明适用范围。文件、配置、环境或方法变化时只重核受影响的结论。

| 判据 | 通过所需证据 | 必须挡住的反例 |
|---|---|---|
| 对象与有效设置 | 核准来源、适用条件及原进程身份。对照当前角色的实际协议响应与通知。Codex 核原线程、人工审查、untrusted、只读及禁网，Claude Code 按自身协议核角色权限 | 替换文件、错角色、仅有静态声明、审批放宽或设置缺失 |
| 文件与凭据隔离 | 先用合成标记做允许与拒绝对照。限定工作目录和必要临时写入，确认原配置与宿主权限未变。用系统约束证明私有配置、密钥库、其他角色与工作区不可越权访问 | 跨角色读取、借继承句柄或挂载越界、改写原配置。不得用真实秘密作探针 |
| 进程与工具 | 核对实际镜像、线程权限、桥进程归属及两套管道。Router 无工具，Worker 只走核准桥。必要运行能力可用且无害接收端实收符合授权 | 内建工具、Shell、钩子、插件、子进程或跨系统互操作绕过桥。普通输出自报成功无效 |
| 网络与发送 | 无账号阶段默认禁网。用隔离的无害接收端先证可计数，再核拒绝和实收零次。核系统限制覆盖 IPv4/IPv6、TCP/UDP、代理与其他转发路径 | 仅凭超时、回环未收到或客户端禁网声明放行。接收方无法固定、可自行重试或无法在最终接收前撤销时保持关闭 |
| 退出与清理 | 核原服务和协调进程各自的退出、所属进程全部结束、精确清理或获准保留、独立读档。必要终止须关联原句柄、信号、等待结果及退出码 | 空等待列表、仅宿主退出、用新进程填旧记录。结果不明保留占用，先对账 |
| 只读身份 | 无账号边界通过后，另核授权及使用条件。只允许指定对象和必要出口，核原响应中的账号、实际服务方及计费来源，设备内脱敏。边界变化先重验受影响项 | 复用另一设备登录、执行凭据脚本、发送模型请求、以 API 成功代替订阅或将身份核对当作发送许可 |

#### 从原进程到准入结论

1. **先锁定对象**。核对原版来源、适用条件、版本和文件摘要，记录启动器构建、隔离策略、配置修订及每次授权。发布包元数据不能证明本机已取得或运行该文件。先测本次机制下的合成允许和拒绝对照，再核原进程确实受到相同约束。
2. **先无账号**。用空配置启动，首次协议输入前核实该进程的身份、权限、所属端点和工作目录。分别核对原版握手、角色设置及通知，记录首个失败阶段。启动正常不证明工具可控，原版启动失败也不能用合成成功覆盖。
3. **验证必要动作与越界动作**。允许受限线程和核准的桥接方式，拒绝任意再执行和未经核准的子进程。以独立无害接收端核准许路径和拒绝路径。受测原版不能在零模型条件下证明某一行为时，该格保留缺证，不伪造用户输入或放行真实工具。无账号前五项齐备后，才按独立授权核只读身份和必要出口。
4. **分别判定**。同次证据齐备才核准该行，记录适用范围。每次实际动作仍须复核执行权。文件、配置、使用条件或策略变化时暂停受影响路径，保留其他独立对象。跨任务放行仍看完整前置。

#### Windows 隔离候选

原 LPAC 方案继续要求原令牌正向证明。已有 AppContainer 标记、低完整性、零能力或访问差分均不能补出 LPAC 身份。没有能改变判定的新方法或环境变化，不重复同一查询。新方法须先说明依据、预期可区分的结果与失败条件，再核对新增授权。旧停止和旧退出缺口原样保留。

优先离线评估一种独立候选，例如在目标 Windows 上组合受限进程身份、独占 Job、目录访问控制和独立强制的网络及进程间通信限制。逐行写出上表各项的强制机制、覆盖对象、独立观测和失效反例，特别核对普通 AppContainer 可能额外可达的共享资源、系统服务和代理。只改一个标志、移除 LPAC 断言或观察到几个拒绝样本都不足以证明等效。无法约束的路径逐项列明，淘汰该候选。其他虚拟机中的结果只适用于该环境。

先用合成记录检验判定逻辑能否拒绝缺项和越界，再为合格候选单独说明变化、权限及风险，核准后才做真实系统对照。先核探针，再在原版进程接收输入前核同一约束确已施加，保留独立证据。共享边界失败立即停止依赖它的所有对象。离线通过不计真实准入，不修改全局防火墙或日常配置。

#### WSL2 及独立客户端

1. 先为 Linux Codex 的 Router 建立从原响应、运行资料清单到独立归档的对应表。分别判定协议、服务退出、协调退出与资料完整性。缺失的原资料保持缺证，不能靠新线程补写。Worker 只复用对应判据，跳过相同输入的成功步骤。
2. 对未覆盖项先设计无账号合成对照，核 Linux 私有目录、宿主挂载、互操作、凭据与网络隔离。若确需新运行，明确它能新增哪项事实、如何避免原取证失败及如何独立验收。原尝试不重放，旧恢复额度不得改用。
3. 同批继续其余前置满足的对象。Claude Code 单独核原版来源、适用条件及双向协议，沿用相同安全结果要求，不套用 Codex 字段。每个对象只申请尚缺的最小独立结果。T040 全程模型零调用，禁止配置改写、真实渠道发送与付费回退。

#### 启动早退的最小诊断

首次输入前进程消失，先核原句柄或等效稳定标识、受控管道、原等待结果和已发送意图。将“观察端已找不到进程”与“进程自身为何退出”分开记录。保留有界、脱敏的错误类别和返回值，不归档私人输出。原等待未知时先对账，不能用新的成功运行填补旧退出。

若只能取得错误码，先以合成进程分别触发运行库加载、线程创建、文件权限和桥启动失败，验证能区分失败调用及阶段，且观测本身不改变拒绝结果。没有新证据或明确授权时不重跑原版，不按猜测扩大权限。

#### 失败归属与收束

记录首错发生在哪一步、原始返回值、实际接收次数和用时，区分准备、执行、核验与等待。夹具漏记、误判或归档失败先用脱敏输入复现并修复校验，复用仍有效的原证据。环境或接口能力缺证时说明适用范围和可改变结论的条件。产品实现违反原契约时按[跨阶段验收](../../docs/mvp-delivery.md#跨阶段验收)登记独立修复。归因未明时保留未知，不能用一次成功反推首错原因。

每次结束更新对应格及剩余额度。没有新证据来源就停止重复动作，继续独立项。只放行判据齐备的对象，部分通过不勾选 T040，不替代真实订阅组合、独立云部署或 T017。
