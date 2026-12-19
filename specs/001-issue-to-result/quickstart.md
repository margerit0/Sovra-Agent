# F01 快速验证

以下 Python 演练从仓库根目录运行，只需 Python 3.11+ 与已在 PATH 中的 Git。样例使用临时目录，结束后不保留补丁或数据库。不会初始化外部仓库、启动模型或联系 GitHub。

```powershell
python -X utf8 spikes/issue_to_result/demo.py
python -X utf8 -m unittest discover -s spikes/issue_to_result -v
python tools/check_sdd.py
```

## 如何判断结果

1. 模拟来源将 `owner/demo#42` 的同一事件送达三次。只产生一张工单，原对话先收到针对 `labels.json` 的一次确认。
2. 固定样例把错误的 `Sing in` 改为 `Sign in`。Git 在临时目录应用统一差异补丁，检查修改后的配置；测试还从结果正文重新取出补丁，在相同基准独立复核。
3. 模拟渠道收下结果后丢失回执。关闭记录并重新打开，待核对数量从 1 变成 0。收件箱仍只有一条确认和一条含补丁的结果。若读不到收件箱，不假定未送达。

## 首轮记录 · 2026-12-12

Windows，Python 3.13.5，Git 2.50.1.windows.1。13 项离线测试通过；故事地图和规格追踪检查通过。见[测试源码](../../spikes/issue_to_result/test_flow.py)。

| 验收目标 | 实际证据 | 不代表 |
|---|---|---|
| SC-001 | 原对话、确认顺序、可重新应用的补丁 | 真实模型已能接单和修复 |
| SC-002 | 固定准入拒绝、重投、同键异文、不同 Issue 同文 | 已校验真实 Webhook 签名或支持并发抢单 |
| SC-003 | 无证据、失败、过期、已停止、跨工单证据均不能触发成功 | 真实客户端已能中断运行中的命令 |
| SC-004 | 发送前关闭记录、回执丢失、查询不可用、停止期间回执未知 | 真实渠道提供强一致读取或已验证断电恢复 |

真实入口、计费与渠道仍需 [T012–T015](tasks.md)。回执试验只重开本地 SQLite 连接，模拟收件箱仍存于同一进程；它不测试进程被杀或在途 Worker 恢复。

## Go 隔离验证

后续本机装配按[分层验证](../../docs/mvp-delivery.md#分层验证)执行。逐项核对反例、接收次数与状态顺序，批末共用双端全量记录。以下保留各阶段复现步骤和当时的验证范围。

2026-12-13，在 Windows amd64 与同机 WSL2 Ubuntu 24.04 linux/amd64 分别运行。两端均用 [官方 Go 1.27.5](https://go.dev/doc/devel/release#go1.27.5)，安装前对照下载清单核验 SHA-256。`go.mod` 的 go 行指定最低修订，复现时用该版本执行并设置 `GOTOOLCHAIN=local`，先核版本，不把自动切换当作锁定。需将上述 Go 的 `bin` 加到当前终端 PATH；示例不改系统环境。竞态检测启用 CGO，Windows 用 LLVM-MinGW 20261202 的 clang，Linux 用 GCC 13.3。无需账户。

```powershell
$env:GOTOOLCHAIN = 'local'
# Linux 使用 export GOTOOLCHAIN=local
go version
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
python -B -X utf8 -m unittest discover -s spikes/issue_to_result
```

- **T016**：两端 `go test -count=1 ./internal/source/github` 符合预期：完整保留可信来源、发送者、对话和单文件范围，正文冒充管理员无效，未核身份和字段缺失等反例拒收。不证明真实 GitHub 鉴权。
- **T017**：`go test -count=1 -v ./internal/store`。两端 `modernc.org/sqlite v1.64.0` 实测内嵌 **3.54.1**，高于 [WAL-reset 修复线 3.51.3](https://sqlite.org/wal.html#the_wal_reset_bug)。一个写连接、同时两个独立只读连接均报告 `wal / synchronous=2 / foreign_keys=1 / busy_timeout=500`（毫秒）；读连接 `query_only=1`。配置不符拒绝，旧快照不挡提交，第二写者有限等待，第二 Engine 子进程被拒，失败迁移回滚。此为 Go 驱动实测，不以 Python 试验代替。
  - 使用可信父目录下新建的专用目录：Windows 固定盘、私有 ACL；Linux 本地 ext 系、XFS 或 Btrfs、目录 0700。拒绝链接、项目标记、网络路径、已知同步根和显式排除目录。非标准项目及自定义同步根须由部署者列入 `Location.ExcludedRoots`，不能自动发现任意同步软件。未实测云主机、物理断电、磁盘满、旧备份恢复。
- **T018**：`go test -count=1 -v ./internal/store -run "TestConcurrent|TestConflict|TestCursor|TestTrigger"`。三路并发同键仅一条原记录，异 Issue 同文独立；改正文、身份、范围或对话只记录冲突摘要与原因，原事件不变。游标写失败时事件也回滚；提交后子进程不关闭账本直接退出，两次重开仍能查到位置 1 和同一待评估事实。
- **T019**：`go test -count=1 -v ./internal/domain -run TestGate`。15 组确定性分流都符合预期；停用、越权、冒充、自发、强度不足返回固定原因码，不含输入内容。后续评论和同范围已有归属均不进入新工作评估。此项单测不证明真实渠道的身份或执行权限。
- **T020**：运行下列隔离集成测试。只在测试中提供 Issue 元数据和确定性 Router 建议；Gate、Policy、Eval、互斥、事务、迁移及恢复均走生产代码。测试用另一个只读连接独立清点落账行。

```powershell
go test -count=1 -v ./tests/integration
go test -race -count=5 -timeout=90s -run 'TestConcurrent|TestPolicyChange|TestProcessCrash' ./tests/integration
```

| 预期 | 2026-12-13 实测 |
|---|---|
| 同一请求最多接受一次 | 顺序三投及三路并发均只有一次有效评估接受、一个 Ticket、一份 Mandate、一个待发确认意图；异 Issue 同文独立。工单为 `queued`，未创建 Worker 尝试，不占名额。 |
| 无权输入不启动工作 | 停用、不同来源、越权、自发和机器人未获工单或确认意图；后续评论和已有归属留给追问路由；无模型、工作区及渠道执行入口。未配置 Policy 或 Router 不自动批准。 |
| 不凭旧判断或建议扩大权限 | 同对话按原输入位置串行，切版令在途评估 `unavailable`，原事件待重评。旧尝试、自由文本不能接受，重新启用不重放拒绝；篡改 Router 输入副本不改变原只读授权。 |
| 崩溃不留下半张工单 | 测试子进程在确认意图插入后、提交前直接退出（41）：重启四项均为 0，原输入待重评。提交后退出（42）：四项各 1，重投不增加。另注入末条写入失败，四项均回滚，解除故障后仅接受一次。 |

两端的 `go vet`、普通测试及竞态检测均通过（24 个顶层测试，含 9 个集成测试，子用例不重复计）；Windows 另将并发、切版与崩溃用例在竞态检测下重复 5 次。Windows 上 SDD 检查通过，Python 回归 8 + 13 + 31 + 66 + 4 + 2 = 124 项通过。补充命令：

```powershell
python -B -X utf8 -m unittest discover -s spikes/provider_subscription
python -B -X utf8 -m unittest discover -s spikes/task_control_recovery
python -B -X utf8 -m unittest discover -s spikes/client_protocol
python -B -X utf8 spikes/sqlite_stop/test_stop.py
```

WSL 使用 Linux 本地 ext4 临时目录，不是自有云。**意图不等于已发确认，接单不等于派工或交付**。T016–T020 未接真实 GitHub、订阅、模型、渠道、工作区和 CLI；该批不判定 AC-01、完整 EX-01 或任何真实门槛通过。

### T021 · 本机派工与原操作（2026-12-13）

两端运行 `go test -count=1 -v ./tests/contract`、上述 vet、普通及 race 全量测试。受控接单后四路竞争只有一个 Worker；只读授权不能改文件。不同消息号对应同一调用，三路交付只进入一次受控接收点；同键异文和复用消息号均拒绝。领取前、登记后撤权均未执行；丢失结果后冲突动作未启动，重开库仍为 `unknown`。本轮为本机短动作契约，不证明真实命令退出、人工控制权限或跨机撤权。

### T022 · 隔离 Git 修改与补丁（2026-12-13）

两端执行 `go test -count=1 -v ./internal/runner`，使用 Git 2.50.1.windows.1 / 2.43.0。中文空格目录下先检查目标 JSON 字段失败，受控修改后同一检查通过；独立临时克隆能应用 Git 补丁。原文件其他字段的未提交编辑和旁文件保留，不进入补丁。拒绝越界、任意命令、同基准目录替换、硬链接、重复键及写前再改。测试仅针对已配置的隔离仓库和有界 JSON 检查，不是通用 Shell、任意不可信仓库沙箱或防恶意并发替换的证明。

### T023 · Router 与原请求确认（2026-12-13）

两端执行 `go test -count=1 -v ./internal/engine -run TestRouter` 及全量 vet、普通与 race 测试。接单后中断，三路推进再重开，仅一条关联原触发事件的确认和一轮主记录；未完成的评估阻止越序，重启标记失效后才消费下一项。原受众可预览带自动化首行、工单号和具体文件的确认；错误对话、仓库、受众及撤权均拒绝，正文日志未进入回复，Worker 没有发言动作。此时只入队；结果和受控发送顺序分别由 T024、T025 验证。

### T024 · 验证事实与结果发布（2026-12-13）

两端执行 `go test -count=1 -v -run TestReport ./tests/integration` 对应测试、vet 及全量普通和 race 测试。验证失败先只记可重试，明确终局才排入失败说明，等待单独记问题引用。自由文本、伪造/缺少检查、基准或目标不符、旧尝试、旧指令、写后变化、撤权及缺补丁都没有成功消息。真正通过时确认排在结果前，原补丁能按回复键取回。注入结果入队失败，报告和结单一起回滚，孤立补丁不可读；删除或破坏已引用文件后拒绝成功预览。未发送到外部服务。

### T025 · 投递与对账（2026-12-13）

两端执行 `go test -count=1 -run TestDelivery ./internal/engine` 对应测试、vet 及全量普通和 race 测试。已收只补记，明确未收且有权限才发；空响应、错目标、失联及结果未知均不发。来源停用期间不访问渠道，核对中停用或撤权也不发送。永久失败与不再监听停止补发。四路竞争丢回执只收一份。按受控时间核对 5、10、20、40、80、160、300、300 秒，前序失败两次仍阻挡，第三次后允许后序。此为本机受控收件点，不验证真实网络的延迟可见性。

## Go 首条旅程

**T026 · 2026-12-13，隔离验证通过。** 在 Windows amd64 与同机 WSL2 Ubuntu 24.04 linux/amd64 使用上述工具链和本地临时目录。两端实测 SQLite 3.54.1。仓库根执行：

```powershell
go test -count=1 -v -run 'TestIssueRestart|TestIssueFlowRejectsBeforeWork' ./tests/integration
go test -race -count=3 -timeout=120s -run 'TestIssueRestart|TestOriginalCall|TestDeliveryRace' ./tests/integration ./tests/contract ./internal/engine
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
```

[集成测试](../../tests/integration/issue_restart_test.go)中，服务子进程实际运行 `IssueFlow` 和 SQLite，父进程作为独立收件端，收到就追加，不按键去重。来源元数据、Router 建议、Worker 字段值建议和渠道仅在测试中提供。每个中断点使用独立账本，重启前移走 Worker 目录，恢复进程不配置模型。对照副本在修复之前建立；只取收件箱里的补丁，先检查失败，再运行 `git apply --check`、`git apply`，独立解析配置确认通过。

| 中断或对照 | 预期与两端实测 |
|---|---|
| 结果保存后、发送前（退出 71） | 原确认已收，结果为 `pending`。重启查询失败，新增发送 0；再启动证明未收，只补一份原结果。 |
| 远端已收、未写回回执（退出 72） | 收件箱已有两条，结果仍为 `sending`。重启查询失败，新增发送 0；再启动按原键补记 `receipt-2`，不重发。 |
| 原请求三投 | 每组 1 个 Trigger、1 次 Eval、1 份授权、1 张工单、1 次派工。建议、读取、失败基线、修改、修复后验证、生成补丁各有 1 个完成调用及匹配的本机事实；1 条确认、1 份结果，顺序和受众正确。 |
| 未授权及自发消息 | 派工、工作区绑定、工具调用、待发消息均为 0；Git 工作树未变。 |

两端两组取回的样例补丁 SHA-256 均为 `aea8805f356c3636e87e5257925587d7dafa0068eca11b0f7504f750666e5527`，与发送前账本及收件摘要相同。独立副本的 `login` 字段由 `Sing in` 变成 `Sign in`，独立复核不计入 Worker 验证次数。

本批最终回归：Windows 与 WSL Linux 各通过 `go vet`、普通与 race 全量测试（45 个顶层测试，其中 15 个集成测试）；两端另在 race 下重复 3 次上述原调用、并发投递和进程重启场景。Windows 按本页前列命令复跑 SDD 及工具、F01、F02、F03、客户端协议、SQLite 停止实验，8 + 13 + 31 + 66 + 4 + 2 = 124 项 Python 回归通过。Python 实验的 SQLite 3.49.1 不作为 Go 证据。

**边界**：仅受控短动作和已提交结果的进程恢复，不是任意仓库修复、在途命令自动接续、掉电或真实网络恰好一次的证明。没有真实客户端、付费 API、真实目标仓库、GitHub 投递、推送、PR 或云部署。F03 另验最终出口和控制时序；F01:T027–T029 另验旧备份、假渠道和本机装配。真实 T012–T015 仍须逐项获准，按依赖记录环境、命令、预期、实际、脱敏事件/操作/结果引用及未覆盖项。T026 不代表 AC-01 或 MVP 通过。

## Go 旧快照恢复保护

**T027 · 2026-12-13，隔离验证。** 按上节环境在 Windows 和 WSL 分别运行，另按“Go 隔离验证”执行全量命令。

```powershell
go test -count=1 -v -run TestRestore ./tests/integration
go test -race -count=3 -timeout=180s -run 'TestRestore|TestIssueRestart|TestOriginalCall|TestDeliveryRace' ./tests/integration ./tests/contract ./internal/engine
```

- **步骤**：对受保护的临时原库调用 `Backup(ctx, snapshotDir)`；另用空私有目录执行 `store.Restore(ctx, snapshotDir, destination)`，随后 `Open` 目标。不得覆盖原库。备份含事件原文等敏感状态，不包含独立补丁正文；不上传、不入库。中断目标可能留有私有临时文件，拒绝作为活动库打开。只支持此接口封存的快照，不支持手工回滚磁盘或替换原库。
- **预期和实际**：旧快照中仍有有效授权、待发确认和排队工单。恢复后包括再次重开、直接调用底层派工或使用旧发送检查结果，均未新增执行或发送。`RestoreChecks` 按页列出四类区间缺口和单项事实；`ReconcileRestore` 只从同源原账本补记已撤权、已收和两端匹配的原调用，另列快照后新增对象，不据此重建工作。错源、坏库、非空目标、缺证和取消均未放行。
- **核对限制**：`NoteRestoreFact` 只接收 Engine 已核准、绑定快照和工单的原费用请求、清理凭据引用。测试以合成引用验证未结到已结、缺证到已清理、错误对象拒绝和重复核对。没有 F02 的完整费用账或 F04 的清理历史，单条凭据不能证明区间完整；恢复库仅供隔离核对，**没有提升为活动 Engine 的入口**。原库丢失时无法比对的项目保持未知，不允许用旧授权自动接管。
- **写争用**：固定历史读事务，使已提交数据仍在 WAL，另一写者持有未提交的停止。还原得到已提交工单和游标，不含未提交停止。两端样例长读时 PASSIVE 回写 59/91 帧（WAL 374952 字节），释放后 93/93（383192 字节）。3 次写锁超时；Windows / WSL 单写池累计排队约 507 / 535 ms，BEGIN IMMEDIATE 累计耗时约 1522 / 1601 ms（含锁等待），解锁后撤权提交约 3.7 / 7.6 ms。页数、等待和耗时为单次样例，非性能承诺。

两端 vet、普通和 race 全量通过（51 个顶层测试，含 21 个集成测试），上述竞态专项各重复 3 次。Windows SDD 及 124 项既有 Python 回归通过。未验证掉电、磁盘满、云端清理或真实撤权、账费和渠道，不计入真实门槛。

## Go GitHub 隔离验证

**T028 · 2026-12-13。** 从仓库根执行。只由 [github_test.go](../../tests/integration/github_test.go) 创建本机 HTTPS 假服务并注入 HTTP 传输、模型建议，假服务每收到一次 POST 就新增一条评论，不做去重。无账号、无真实仓库、无推送或 PR。

```powershell
go test -count=1 -v -timeout=90s -run TestGitHub ./tests/integration
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test -race -count=3 -timeout=240s -run 'TestGitHub|TestRestore|TestIssueRestart|TestOriginalCall|TestDeliveryRace' ./tests/integration ./tests/contract ./internal/engine
```

| 反例或旅程 | 预期及实测 |
|---|---|
| 通知、两种列表第二页分别中断、页写入失败 | 通知只合并唤醒。重开后从未完成页继续；整页事务失败不留半页或越过断点。切版后旧页拒绝提交。 |
| 重叠页、重复扫描、同号 Issue 与评论、同键异文 | 三个输入位置分别对应原请求、追问和未授权发言；只接一单。改写内容仅留冲突，原请求不变。补收本身不派工、不发评论。 |
| 错源、跨站分页、同号不同 Issue ID、仓库或身份不符、权限变化 | 不跟随跨站地址。停用、叫停、锁定、撤销访问、只读配置及直接伪造发送均无新增 POST；原请求人访问权丢失不派工。 |
| 并发首发、丢回执、暂时不可见、冒名或改文、错目标回执 | 四路竞争只写一条。已收后断开 HTTP，重开账本，空列表及非匹配查询均不重发；第二页出现原作者、原地址标识和完整原文后只补记评论 901。错目标 201 不算成功。 |
| 补收后重开 → 原触发记录接单 → 临时 Git 修改与验证 → 评论取回 | 一次确认、一份结果，实际收件两条。解码结果评论中的 Base64 补丁后 SHA-256 匹配原版本。自发回声不把补丁带回事件表。 |

**首发与补发**：迁移 008 对旧消息保守标为已尝试。新回复仅当账本证明尚未进入发送窗口，查询完成且目标获准时可首发；在调用渠道前持久标记已尝试。空查询只返回 `not_visible`，绝不转换为明确未收；已尝试后没有正向凭据就保持待核对。没有自动补发或人工放行捷径。

**范围**：单个受信 HTTPS 站点、明确指定的私有仓库及 Issue。发布许可针对该仓库的读者，不是给请求人的私信。每轮每条流和单次原回复核对各限 100 页，每页最多 100 条；入站留断点，核对不完整不发。结果正文超过本实现 64000 字节限制时不截断、不改走其他渠道。该路径不证明真实权限、网络出口与撤权先后或 GitHub 可见性保证；T012–T015、AC-01、MVP 仍未验收。T029 仍需 F02:T039、F03:T049。

**验证记录**：Windows 与 WSL Linux 最终均通过 vet、全量普通及 race 测试（62 个顶层测试，含 32 个集成测试，其中 11 个 GitHub 测试）和上述 3 轮专项。Windows 的 SDD 检查和 124 项既有 Python 回归通过。

- Windows 首次 race 构建时系统盘空间不足；将本次进程的 `TEMP`、`TMP`、`GOTMPDIR`、`GOCACHE` 指向项目外独立临时目录，race 命令加 `-p 3` 后通过。没有关闭检测或改动全局配置。
- WSL 第一次全量 race 通过，随后 3 轮专项曾在 `TestGitHubNoWorkAfterAccessLoss` 初始化账本的迁移阶段报一次竞态。两处写入同属 goroutine 2901，栈在 `modernc.org/libc.Xfree` 与 `modernc.org/sqlite/lib._exprIsConst`。保持同一代码和工具链，另跑 GitHub race 8 次、混合专项 5 次，再按上列命令复跑全量和 3 轮专项，均未复现。根因未确认，保留观察，不据重跑将该报告判作误报。

## B09 本机装配

F01:T029，2026-12-15。直接前置为 T027、T028、F02:T039、F03:T049。以下只用合成身份、两类无账号协议进程、独立不去重收件端与临时 Git，覆盖 US-001、US-014，FR-003–005，SC-001/003，AC-01、EX-02 的隔离部分。真实身份、原版客户端、订阅、费用、渠道和跨机仍需逐项授权验收。

### 配置与启动边界

`cmd/sovra/main.go` 为唯一入口，`local.go` 接收显式非敏感配置路径，`ctl.go` 转交同机控制。配置格式示例：

```json
{
  "version": 1,
  "ledger_ref": "ledger",
  "source_ref": "source",
  "project_ref": "project",
  "control_ref": "control",
  "repository": "owner/demo",
  "scope": "labels.json",
  "router": {"client": "codex", "config_ref": "router-profile"},
  "worker": {"client": "claude", "config_ref": "worker-profile"},
  "slots": 1
}
```

`sovra local --help` 显示用法；`sovra local --config <文件>` 只解析引用，不发现账号或配置目录。受信 Go 宿主须独立提供来源、受保护的账本位置、项目、角色能力、证书登记、查看权和同步接收端。无宿主、未登记维护者、角色或引用不符时，在创建账本之前拒绝。JSON 不能构造 Host、来源身份、程序、环境、出口或测试模式；未知字段、别名、重复键、尾随值和超长输入均拒绝。独立程序使用空宿主并返回非零，生产配置不能选择替身。

`internal/local/` 建立一个 Store、Scheduler 和 SessionSupervisor。来源输入经原 Record→ProviderEval 接单，Router 角色完成原请求之后才能接单确认，Worker 通过绑定工作区与 MCP 原工具事实提交报告，Router 在原对话交付。两角色的实际模型接收、协议输入、业务结果和用量各自记录。原对话停止由接收循环直接提交；业务队列与控制共用账本，控制不等模型或名额。Windows 每次请求后按同一身份重新监听，空闲超时和关闭仍核对连接生命周期。

### 反例与定向复验

```text
go test -p 1 -race -count=1 -v -timeout=900s -run '^TestB09|^TestIdentity' ./internal/local ./cmd/sovra ./internal/control ./tests/integration
go test -p 1 -race -count=1 -v -timeout=900s -run '^TestB09LocalRevocation$|^TestB09LocalClosedStopOnly$|^TestB09LocalReceiptLoss$|^TestB09MarkerSharingWindow$' ./tests/integration
```

旧 IssueFlow 反例先在两端实测四组合：Router 0、Worker 0，文件却已改为 Sign in，原对话实收 2 条。证据为本机 `.sovra/b09/windows/red09` 与 `linux/redFixed09` 的 JSON/log，原反例源码为 `red-test.go.txt`。准备时的临时目录和夹具失败不计行为反例。

| 装配路径 | 接收与事实判据 |
|---|---|
| 四种角色搭配、原请求三投 | 各 Router/Worker 模型接收 1、协议输入 1，原工具 5，确认和结果共 2；独立只读连接核单张工单、两请求及匹配原工具事实。同基准副本仅应用原对话补丁，login 由 Sing in 变为 Sign in。 |
| 缺身份、配置篡改、错源/仓库/范围、机器人或未知请求人 | 两角色、工具与原对话实收均 0，文件保持原值；缺宿主或未登记身份时账本目录也不存在。第二 App 被原 Engine 锁拒绝。 |
| Router 不可用、Worker 不可用、未知输入、无业务完成、未验证、验证失败或错版 | 每种搭配分别核模型与进程实收；失败不建成功报告，不发送结果。未知重开后不增加输入、工具或确认。 |
| 四搭配 × 两入口 × 三个最终屏障 | worker-send 前撤权时 Worker/工具为 0；worker-edit 前撤权时工具只有原读取与失败基线 2 次、文件未改；channel-query 前撤权时已完成工具 5 次，原对话仍只有确认 1 条。重投和重开均不增加。 |
| 正常结单、成果尚未实收 | 两入口仍可永久撤回有效原授权，取消尚未发送回复；已执行事实保留。pause/resume/cancel 和无停止权者仍拒绝，已收结果之后撤权也不重做或恢复。 |
| 渠道收下后丢回执 | 实收 2 条，未知查询不重发；按原地址出现正向收件证据后只补记。Router 离线时仍能核对原结果。 |
| 模型收下后回执事务失败 | 原模型实际接收 1，进程协议输入 0，工具 0；撤权和重开后只补记原收件，业务仍 unknown，不补投协议。 |
| 非同步出口、控制连接与配置修订 | 只有查询能力的渠道不能装配；连续认证请求、未知证书、撤销和跨十秒空闲关闭分别实测。重开保留 Policy 2、控制 2、并发 2，不重新启用来源。 |

`boundRed09`、`closePendingRed09`、`runRed09` 分别实证未登记维护者被误放行、Windows 空闲关闭阻塞和主循环被 Worker 阻塞。修复后由身份、连接和主循环专项核对。`focusFix09` 另暴露正常结单在成果发送前无法停止，最小修复只让有效原授权的 stop 接受 closed；暂停、恢复、取消仍拒绝。`channelFix09` 已核撤权，只剩装配误查询 cancelled；Flush 跳过取消回复，unknown 仍查原键。Windows step-9 共享冲突由原期限内等待和真实排他句柄测试核对，其他读取失败不被吞掉。首错、版本、命令、退出码、资源和诊断见 `.sovra/b09/first-error.md` 及各平台同名记录，不以择优重跑消除失败。

### B09 共同回归

冻结同一最终 Go、测试、迁移和模块文件，在 Windows 与 WSL 的独立临时目录执行：

```text
go mod verify
go test -p 1 -race -count=1 -v -timeout=900s -run '^TestB09|^TestIdentity|^TestB08|^TestB07Role|^TestB06Reopen' ./...
go test -p 1 -count=1 -v -timeout=900s ./...
go test -p 1 -race -count=1 -v -timeout=900s ./...
go vet ./...
gofmt -l <全部 Go 文件>
python tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

另将 unittest 的 tools 依次换为 `spikes/issue_to_result`、`spikes/provider_subscription`、`spikes/task_control_recovery`、`spikes/client_protocol` 和 `spikes/sqlite_stop`。使用 Go 1.27.5 与离线模块缓存，Windows 限并发且构建临时根放在 D 盘，WSL 测试根位于 ext4，内存盘只作构建缓存。竞态全量错峰；逐轮记录可用磁盘、物理和提交内存、墙钟及单调时钟，保留历史启动和回拨风险。最终命令与结果保存在 `.sovra/b09/` 的 fullB09 系列，完整提交与暂存树在本机交接核实。

### B09 最终结果

上述共同命令在两端通过。最终 222 份生产源码、测试、迁移和模块文件摘要一致：`8dc15707503e1459cb81b760dd0b64d479181431811146a61536193b30bc5e95`，冻结后未变。旅程 Windows 44 项、WSL 43 项，均 157 个子例；Windows 多出真实共享冲突句柄专项，旅程无跳过。四种搭配取得的原对话补丁摘要均为 `aea8805f356c3636e87e5257925587d7dafa0068eca11b0f7504f750666e5527`，同基准独立应用由失败变通过。

普通与 race 全量：Windows 各 496 项、WSL 各 495 项，均 847 子例，名称只差该 Windows 专项，无竞争报告。Windows 两轮仅 `TestObserveFileGuards/symlink` 因权限跳过，WSL 两轮实跑通过。模块校验、vet、gofmt、SDD、Git 差异检查、每端 8 项仓库工具与 116 项 Python 实验通过。原命令与计数、跳过原因、资源及实际接收对照见本机 `audit.json` 和两端 `fullB09-*`。WSL 本轮墙钟回拨保留采样，单调时钟未回退，不据通过宣称修复宿主时钟或历史进程启动故障。

提交前以完整暂存树独立导出，核与冻结源码一致、双端构建及入口/配置测试，另在隔离副本检查正向应用、反向应用和批前文件恢复。仅做一个 F01:T029 中文本地提交，完整树、差异和验证保存在本机 `index29.json`、`index29.patch` 与两端 `index29-*`，完整提交号由最新交接核实。该项只完成隔离验证，不解除真实门槛；独立入口与真实出口仍禁用。

## F01:T030 GitHub 来源 URL 大小写修复

2026-12-19，基线 `9448ac83f6305506eb1cd62cc6e3ecad0b30c481`。F01:T012 的原生只读补收先核数值身份、私有测试仓库与合成 Issue，三个 GET 均退出 0 / HTTP 200；原 `Client.Poll` 退出 1，未继续读取、派工或回复。服务端返回的 canonical 仓库名保留大小写，固定 Policy 使用小写，完整 URL 相等检查误拒同一对象。旧首错见本机 `.sovra/a01-f01-t012-native-source-9448ac8-results/`，保留原命令、退出码与过滤字段。

新增 T030 直接依赖 T028。仅对 `/repos/` 后 owner/repository 两段允许 ASCII 大小写差异，Issue、评论及原回执共用严格对象 URL 检查；命名仓库分页复用路径规则，原数值仓库路径与下一页参数仍独立核对。源站、协议、端点、ID/编号、PR 类型、权限、正文及版本仍按原契约判断，用户信息、空或非空查询/片段及编码对象路径拒绝。分页只使用原固定请求路径。

### 双端反例与验证命令

Windows 与 WSL Ubuntu-24.04 在独立临时树使用 Go 1.27.5 与已核离线模块；race 分别使用原 LLVM-MinGW clang 和 GCC 13.3。先只加入合成测试，在旧实现运行下列 Canonical 命令：两端原退出码均为 1，三个顶层测试、四个大小写子例因有效来源被拒而失败，其余 30 子例通过；没有编译失败。对应本机记录为 `.sovra/a01-f01-t030-results/{windows,linux}/red-canonical.*`。

```text
go test -json -p 1 -count=1 -timeout=180s -run '^TestGitHubCanonical(Issue|Comment|Pagination)URLCase$' ./internal/source/github
go test -json -p 1 -race -count=3 -timeout=900s -run '^TestGitHub|^TestRestore|^TestIssueRestart|^TestOriginalCall|^TestDeliveryRace' ./internal/source/github ./tests/integration ./tests/contract ./internal/engine
go mod verify
go test -json -p 1 -count=1 -timeout=1800s ./...
go test -json -p 1 -race -count=1 -timeout=1800s ./...
go vet -p 1 ./...
gofmt -l <全部 Go 文件>
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

WSL 使用 `python3`。冻结最终代码后按上述命令核定向与原三轮专项，再做双端普通/race 全量、格式、模块、SDD、工具与链接检查。原 Canonical 三项修复后，两端各 3 顶层、58 子例通过；与 F04:T025 合并核风险专项，两端各 87 顶层、252 子例通过，保持原三轮要求。

### 最终共同验证 · 2026-12-20

本批按 F04:T025、F01:T030 顺序分别提交，完整 Go、契约与迁移文件的共同指纹为 `74a0785bc4964e40be2554d588df98a3719d7a25a282306189fc989df214853b`。Windows 与 WSL 的最终隔离树及当前工作树逐文件核相同原始字节；各提交的原始 Git 对象另导出，核独立任务的构建、专项与文档。共同记录在本机 `.sovra/a01-f04-t025-final-results/`、`.sovra/a01-resume-20261220-results/` 与 `.sovra/a01-continue-20261220/`。

| 检查 | Windows | WSL |
|---|---|---|
| Canonical 原来源与反例 | 3 顶层、58 子例，退出 0 | 3 顶层、58 子例，退出 0 |
| F04 四点顺序及原独立接收 | 2 顶层、9 子例，退出 0 | 2 顶层、9 子例，退出 0 |
| 原三轮风险专项 | 87 顶层、252 子例，退出 0 | 87 顶层、252 子例，退出 0 |
| 普通全量 | 619 顶层、1,242 子例，退出 0 | 618 顶层、1,243 子例，退出 0 |
| race 全量 | 619 顶层、1,242 子例，退出 0 | 618 顶层、1,243 子例，退出 0 |
| 模块、vet、gofmt | 通过，格式零差异 | 通过，格式零差异 |
| SDD、仓库工具、文档链接 | 通过，21 项工具测试 | 通过，21 项工具测试 |

原普通全量先发现四点相同采样的误拒，按 [F04:T025](../004-local-cloud-continuity/quickstart.md#f04t025-四点顺序与相同时间采样)修正验证判据；不改产品时钟或授权。WSL 原实际 cgroup 用例缺少委派，按既有验证要求在专属用户 scope 中核原失败路径后通过。上述原首错、退出码和源码均保留。

完整 race 的 900 秒包期限在 Windows 与 WSL 均不足，原完整超时保留；最终以 1,800 秒包期限和足以覆盖串行编译及多包运行的外层期限完成同一源码。Windows 总命令 1,929.704 秒、WSL 1,423.078 秒，不以命令总耗时混同单包期限；业务期限、用例、断言及三轮专项未改变。

Windows 普通全量曾在 SQLite/libc 互斥锁释放处出现内存访问异常。分配器与账本诊断未复现；随后对未加入额外 TestMain 或 GC 夹具的原集成测试二进制进行独立原生采样，902 个测试通过、原退出码 0、未捕获访问异常，再完成原 Go 普通全量。保留完整原失败与可再次采样的准备，不宣称历史内存异常的根因已修复。Windows 仅既有 `TestObserveFileGuards/symlink` 因当前权限不足跳过，WSL 实测该用例，本批新增用例无跳过。

### 获准的原 Issue 单次只读复验

本窗口明确授权后，在全部双端离线检查通过且 F04:T025 已提交的工作树上执行一次原 `Client.Poll`。固定六个 GET 分别核读取主体、原私有测试仓库、原合成 Issue、其第一页、空评论和请求人权限；均原退出 0、HTTP 200，数值身份、对象、正文及原 write 权限保持，未遇额外分页或评论。仓库名称保留大小写仍可通过严格原对象核验。

原接入器退出 0，隔离账本只有 1 个原事件，内容与前期已验的三次重投输入完全一致；eval、ticket、mandate、确认、派工、工作区绑定、工具调用和 outbox 均为 0，实际工作区未改动。没有配置 Worker 或外发渠道，没有新增外部写入、模型调用、自动重试、推送或发布。脱敏原始记录保存在本机 `.sovra/a01-continue-20261220/github-native-read/`，成功清理仅限本项新建临时目录。

上述结果完成 T030 的来源修复与单次只读复验。随后独立授权完成的 F01:T012 停止结果及全项判定见[本轮记录](#f01t012-a01-来源重投与停止验收)，T012 不因来源修复而自动完成。

## F01:T012 A01 来源、重投与停止验收

2026-12-20（本地日期，Asia/Shanghai）。本记录按 [A01](../../docs/mvp-delivery.md#真实验收批次)核 F01:T012 的来源身份、事件重放、授权和 F03 叫停，关联 F01:T029 的 `90e878c88266abd0daa9dec2eab11ec8a44e2618`、F01:T030 的 `b513ed447938be2ab87ca463490820d5de69e4cb`，以及 F03:T026 全项补录 `9448ac83f6305506eb1cd62cc6e3ecad0b30c481`。由工具清单的 EVID:T003 仅补录证据，不改变产品代码或原验收标准。

### 原来源与准入证据

本窗口逐项获准核固定私有测试仓库、原合成 Issue、双方数值身份与请求人的实际访问权。先前原生读取后的准入三投，只有一次受控 Router 建议、一份原接受决定、一张工单、授权和确认意图；同键异文保留一个冲突，重开仍返回原决定。来源停用、不同来源、不同仓库、自发、未经授权的请求人、机器人及越界七种合成反例各三投，接受、派工、工具、工作区修改和外发回复均为零。这些反例是合成对照，不是新建的真实 GitHub 对象。

原接入器在来源 URL 修复后另获单次只读复验授权，六个固定 GET 全部原退出 0、HTTP 200，身份、对象、完整合成输入和原访问权保持。原 `Client.Poll` 只入账一个原事件，没有评估、工单、派工或回复；与上述三投输入按原始字节核相同。源码比较确认三投实际使用的 `Issue.Event`、领域、Engine、Store、控制、Runner、协议和模块未改变，故复用这份已通过的准入与拒绝记录，不追加 GitHub 读取。

### 双端停止与独立接收

在 Windows 和 WSL Ubuntu-24.04 的独立临时树使用同一产品源码，指纹为 `74a0785bc4964e40be2554d588df98a3719d7a25a282306189fc989df214853b`。固定原事件先经 Record、Gate、Eval 接受，在临时账本中登记无账号维护者并排队一个无害 Verify 调用。控制主体的临时密钥只在受信测试宿主内存，经产品的双方认证管道或 Unix 套接字调用原 `engine.Stop`，不从事件正文获得控制权。

独立接收子进程收到 probe 就递增，既不按调用键去重，也不依赖测试宿主的接收计数。正例必须实际接收一次，停止例核其持久文件为零，退出原进程并核退出码 0。停止提交后，三次旧调用与原事件重投不能推进；关闭并重开原账本后再试三次旧调用，仍不执行。账本另核一张停止工单、一个 withdrawn 授权和一份 stopped 控制决定，临时 Git 工作区的文件集合和摘要不变。

```text
source-stop.test[.exe] -test.v -test.count=1 -test.timeout=120s -test.failfast -test.run=^TestA01T012SourceStopReceiver$
source-stop.test -test.v -test.count=1 -test.timeout=120s -test.failfast -test.run=^TestA01T012SourceStopReceiver$/^stop-before-delivery$
```

第一条是本窗口双端各一次的原夹具命令；第二条是修正准备后另外获准的 WSL 停止分支补验，不重复 Windows 或 WSL 正例。

| 观察结果 | Windows | WSL |
|---|---|---|
| 未停止的原调用实际接收 | 1 次，原接收进程退出 0 | 初次正例 1 次，原接收进程退出 0 |
| 停止后的旧调用与三次重投 | 独立接收 0 次 | 补验独立接收 0 次 |
| 重开后的三次旧调用 | 独立接收仍为 0 次 | 独立接收仍为 0 次 |
| 停止例原接收进程及测试退出 | 均为 0 | 补验均为 0 |
| 工作区、模型和真实回复 | 文件不变，模型及真实回复 0 次 | 文件不变，模型及真实回复 0 次 |

WSL 初次命令退出 1，正例已通过，停止入口返回“管理请求未获准”。原夹具使用的 `t.TempDir()` 子目录按 0777 和当前 umask 0022 建立，未满足产品要求的 0700，路径也过长。修正仅在本机忽略目录准备当前用户所有的 0700 独占目录和 95 字节套接字路径，保留产品的所有权限检查；新夹具编译通过后另获一次授权，只补停止分支，原退出 0。原失败、首错和该次成功分别保留，不能将初次失败记为整体通过。

### 取证、清理与全项结论

原准入与七反例在本机 `.sovra/a01-f01-t012-replay-9448ac8-results/`；其获准的成功临时根已清理。原生接入复验在 `.sovra/a01-continue-20261220/github-native-read/`；双端停止原命令、原退出与接收证据为同目录下 `windows/t012-source-stop-once.*`、`linux/t012-source-stop-once.*`，WSL 补验为 `linux/t012-source-stop-linux-fixed-once.*`。`t012-full-acceptance.json` 逐项汇总原判据，编译摘要与授权记录分别保留，不提交真实主体、合成正文、临时密钥或会话目录。

成功后核精确绝对路径与链接状态，已移除原生只读的新临时根、成功的 Windows 停止目录、WSL 新补验目录及套接字目录。WSL 原失败根、其他失败现场、共享 SDK 和模块缓存保留；没有重复清理旧专项。费用 0，停止补证没有新增 GitHub 请求、模型调用或真实渠道发送。

本项来源、重投、授权及叫停的原判据均已有适用证据，所需 F01:T029、F03:T026 和来源修复提交齐备；双端文档、链接、SDD、工具及 Git 检查通过后，随 EVID:T003 勾选 F01:T012。共同产品代码与最终普通/race 全量未变，复用[本轮最终回归](#最终共同验证--2026-12-20)，无需因纯文档补录重复 Go 全量。

该结论只完成 F01:T012。临时维护者不证明真实 GitHub 控制消息身份，后者由 F03:T028 核验；F02:T040、真实客户端、真实回复、双机及完整 EX-01、F01 和 MVP 分别判断，未验出口保持关闭。
