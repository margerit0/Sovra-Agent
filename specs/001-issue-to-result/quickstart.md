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

WSL 使用 Linux 本地 ext4 临时目录，不是自有云。**意图不等于已发确认，接单不等于派工或交付**。未接真实 GitHub、订阅、模型、渠道、工作区和 CLI；本批不判定 AC-01、完整 EX-01 或任何真实门槛通过。

### T021 · 本机派工与原操作（2026-12-13）

两端运行 `go test -count=1 -v ./tests/contract`、上述 vet、普通及 race 全量测试。真实接单后四路竞争只有一个 Worker；只读授权不能改文件。不同消息号对应同一调用，三路交付只进入一次受控接收点；同键异文和复用消息号均拒绝。领取前、登记后撤权均未执行；丢失结果后冲突动作未启动，重开库仍为 `unknown`。本轮为本机短动作契约，不证明真实命令退出、人工控制权限或跨机撤权。

### T022 · 隔离 Git 修改与补丁（2026-12-13）

两端执行 `go test -count=1 -v ./internal/runner`，使用 Git 2.50.1.windows.1 / 2.43.0。中文空格目录下先检查目标 JSON 字段失败，受控修改后同一检查通过；独立临时克隆能应用 Git 补丁。原文件其他字段的未提交编辑和旁文件保留，不进入补丁。拒绝越界、任意命令、同基准目录替换、硬链接、重复键及写前再改。测试仅针对已配置的隔离仓库和有界 JSON 检查，不是通用 Shell、任意不可信仓库沙箱或防恶意并发替换的证明。

### T023 · Router 与原请求确认（2026-12-13）

两端执行 `go test -count=1 -v ./internal/engine -run TestRouter` 及全量 vet、普通与 race 测试。接单后中断，三路推进再重开，仅一条关联原触发事件的确认和一轮主记录；未完成的评估阻止越序，重启标记失效后才消费下一项。原受众可预览带自动化首行、工单号和具体文件的确认；错误对话、仓库、受众及撤权均拒绝，正文日志未进入回复，Worker 没有发言动作。此时只入队；结果和真实发送顺序分别由 T024、T025 验证。

### T024 · 验证事实与结果发布（2026-12-13）

两端执行 `go test -count=1 -v -run TestReport ./tests/integration` 对应测试、vet 及全量普通和 race 测试。验证失败先只记可重试，明确终局才排入失败说明，等待单独记问题引用。自由文本、伪造/缺少检查、基准或目标不符、旧尝试、旧指令、写后变化、撤权及缺补丁都没有成功消息。真正通过时确认排在结果前，原补丁能按回复键取回。注入结果入队失败，报告和结单一起回滚，孤立补丁不可读；删除或破坏已引用文件后拒绝成功预览。未发送到外部服务。

### T025 · 投递与对账（2026-12-13）

两端执行 `go test -count=1 -run TestDelivery ./internal/engine` 对应测试、vet 及全量普通和 race 测试。已收只补记，明确未收且有权限才发；空响应、错目标、失联及结果未知均不发。来源停用期间不访问渠道，核对中停用或撤权也不发送。永久失败与不再监听停止补发。四路竞争丢回执只收一份。按受控时间核对 5、10、20、40、80、160、300、300 秒，前序失败两次仍阻挡，第三次后允许后序。此为本机受控收件点，不验证真实网络的延迟可见性。

## Go 首条旅程（计划，尚未运行）

[生产任务](tasks.md#go-生产任务) T016–T020 已验证至待派工；T021 起的独立证据见上文。以下为整条旅程的门槛，在 Windows、Linux 各自运行，不把交叉编译算作实测：

```powershell
go test -count=1 ./internal/source/github
go test -count=1 ./internal/... ./tests/contract/... ./tests/integration/...
```

1. 用合成身份、独立临时库、固定 Issue 和两个同基准临时 Git 目录。仅测试进程注入模型和非去重的收件端。禁止携入个人环境、真实仓库路径及网络凭据。
2. 三投同一事件，核一次接受与确认；同键异文隔离、异键同文分别评估。追踪事件→Eval→Ticket/Mandate→尝试→原操作与登记→版本化验证→回复收据。无权、撤权及错版分别核实际调用或成功消息为零。
3. 从收件端取回补丁与摘要，不读取执行目录作为答案。对照目录先验失败，应用所取补丁后通过。独立复核不计入 Worker 执行数。
4. 在发送前和已收未记回执时退出服务进程，保留独立收件端和持久记录。重启核原标识、相同补丁摘要和收件数；未知时零补发，已收只补记，明确未收且仍获准才补发。修改与目标验证各一次。

T027–T029 另验旧备份、假渠道和本机装配。真实 T012–T015 须按任务依赖逐项获准，在此追加日期、环境、命令、预期、实际、脱敏事件/操作/结果引用及未覆盖项；本节不构成通过记录。
