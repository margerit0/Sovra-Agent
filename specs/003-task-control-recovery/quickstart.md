# F03 验证指南

[规格](spec.md) · [计划](plan.md) · [任务](tasks.md) · [控制契约](contracts/task-control.md) · [调研及小试验](research.md)

**可离线运行两张工单的演示和 66 个 Python 测试。** 示例使用虚构人物和调用，不需要登录、模型额度、真实工作区或终止任何系统进程。重启指关闭并重开 SQLite 连接，模拟执行端、渠道和临时工作区独立保留。另有一项 Windows 临时管道试验，不在上述计数内。

## 当前可复现：追踪与控制样例

在仓库根目录使用 PowerShell、Python 3.11+。首行只选择当前会话的功能目录。

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/003-task-control-recovery').Path
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
python -B -X utf8 tools/check_sdd.py
```

预期：目录指向 F03，可发现 `research.md`、`data-model.md`、`contracts/`、`tasks.md` 和本指南；故事追踪输出 `OK`。下面只检查静态格式、同键内容一致和几项关键预期，不执行控制器。

```powershell
@'
import json
from pathlib import Path
rows = json.loads(Path('specs/003-task-control-recovery/contracts/control-cases.json').read_text('utf-8'))
by_id = {row['id']: row for row in rows}
assert len(by_id) == len(rows) == 17
for row in rows:
    seen = {}
    for event in row['events']:
        assert event['kind'] and seen.setdefault(event['id'], event) == event
    want = dict(row['expect'])
    assert want.pop('state') in ('active', 'paused', 'stopped')
    assert set(want) == {'pauses', 'questions', 'normal', 'force', 'resumes'}
    assert all(type(count) is int and count >= 0 for count in want.values())
    if want['force']:
        assert row['expect']['state'] == 'stopped' and want['normal']
assert by_id['ambiguous-replayed']['expect'] == dict(state='paused', pauses=1, questions=1, normal=1, force=0, resumes=0)
assert by_id['needs-target']['expect']['pauses'] == 0
assert by_id['stale-answer']['expect']['state'] == 'paused'
print(len(rows), 'static control cases: OK')
'@ | python -B -X utf8 -
```

## 两张工单的离线旅程

[实验入口](../../spikes/task_control_recovery/demo.py)使用临时目录、模拟消息接收方、可控时钟和独立记录调用的执行端，不调用真实客户端。

```powershell
python -B -X utf8 spikes/task_control_recovery/demo.py
python -B -X utf8 -m unittest discover -s spikes/task_control_recovery -v
```

**演示输出**：中断时甲已暂停，收件数为 0。重启并重投后收件数为 1，正常退出请求只指向甲的 `full-test`。人工改动的 `log=verbose` 被保留，恢复后沿用会话。永久停止后，已排队的模拟付费操作启动 0 次；`login` 收到升级请求后仍待核对，直到收到退出证据。此时乙的 `lint` 仍在运行。

**其他分支与回归**：演示只走一条路径。下列分支由自动化测试分别重放。F01、F02 是独立实验，不共用 F03 账本，在仓库根目录分开运行：

```powershell
python -B -X utf8 -m unittest discover -s spikes/issue_to_result -q
python -B -X utf8 -m unittest discover -s spikes/provider_subscription -q
```

1. 甲跑全量测试，乙处理另一份改动。甲的原请求人说“停一下”。在问题投递前中断，重开记录后重投相同事件两次。核对甲先暂停、再问一次，乙继续；甲的安全调用只请求正常退出，未收到退出证据前不显示已退出。
2. 分支一：用户回答“保持暂停”，手动改日志，再说“继续”。检查同文件无冲突时保留新日志并继续；跨文件规则冲突时只问一个具体问题。复核后再改一次文件，旧计划不得写入。旧登录用例的通过结果不能证明新逻辑通过。
3. 分支二：用户明确要求只取消全量测试并继续。核对原调用，不重复取消或另起全量测试。分支三：维护者明确永久停止，再投递旧回答。旧工单不恢复，待发成果失效；宽限期后只有满足全部条件的目标才能升级终止。

| 验收目标 | 注入条件 | 必须独立观察 |
|---|---|---|
| SC-001 | 普通名额 1、2 分别满载；新单、CI、两张老单的人工唤醒同时排队 | 仅 1 个额外人工名额，第二张优先占下个适用空位；不串工作区 |
| SC-002 | 原测试和无关检查并行，旧结果先到或设备离线 | 原执行者读取改令早于测试返回；只取消指定调用；原会话仅一次定向验证 |
| SC-003、008 | 两种控制入口；排队后撤权、错主体、错工单、重复停止、父进程先退、到期前归属改变 | 未授权动作 0 次；撤权后新增写入、付费、旧成果发布及复活均为 0。请求退出、真正退出和结果未知分别计数 |
| SC-004 | 在输入送达、进度提交、工具已启动、渠道已收但未回执四处分别中断 | 原命令不重启、回复不重发；未知先核对，迟到事实不能改变当前决定 |
| SC-005 | 短暂故障、准备命令失败、人工权限不足、受阻后收到 CI 再重启 | 短暂故障最多三次静默重试，准备失败不重跑；不因状态发消息，需人时一次只问一项 |
| SC-006 | 新旧规则交错、两张在办单仅一张受影响、正常结单与停止后追问 | 旧决定生效 0 次，新版本重评 1 次；原授权不扩大；恢复只适用于复核通过的正常结单 |
| SC-007、009 | 暂停中修改代码、过期回答、消息重投、目标不清和明确指令对照 | 17 个样例逐项核对结果和顺序；另验人工修改未丢失、失效测试不可充当当前证据 |

## ADR 005 直接控制入口

**决定与现状的对照**。单独运行 [DirectControl](../../spikes/task_control_recovery/test_control.py) 的两项回归。复用 `panel` 表示直接入口的合成事件，不执行 `sovra ctl`，不测真实登录、进程或网络。

```powershell
python -B -X utf8 -m unittest discover -s spikes/task_control_recovery -k DirectControl -v
```

| 操作 | 本机结果 |
|---|---|
| 维护者恢复 `p1`，请求人再暂停为 `p2`；重开账本，重投原恢复并另用新请求号恢复 `p1` | 原决定仍为 `resumed`，新请求为 `stale`。当前仍暂停在 `p2`，发起人不变，未启动新工作。 |
| 甲乙满载，甲的全量测试离线；提交停止后丢弃回复，重开账本、重投并改投乙 | 甲已撤权，测试状态未知；同键改投乙被隔离。恢复联系后核对两次，只请求一次正常退出。实际退出前仍待核对，迟到结果不证明当前版本通过。乙仍在办。 |

**本机身份反例**。Windows 上用 PowerShell 7.2+ 运行[独立试验](../../spikes/task_control_recovery/test_local_pipe.ps1)。只创建一个随机命名的临时管道和一个同账号后台进程，传输一个固定字节。没有访问现有管理端点或提交任何工单指令。

```powershell
pwsh -NoProfile -File spikes/task_control_recovery/test_local_pipe.ps1
```

预期并实测：`CurrentUserOnly: same-user background process connected; marker received`。连接成功是对“账号限制即可证明人工操作”的**反例**，不是授权测试通过。超时、客户端未独立运行或标记不符时试验失败，不据此判断隔离有效。见[环境与设计取舍](research.md#5-本机连接不能证明人工授权)。

### 生产入口仍须验证

1. 在获准的 Windows 全本地与 Linux 自有云环境各测一次。先让授权人查看原单，再用未授权身份、同账号自动进程、失效的单项授权及错误的服务端做对照。未经授权读取、执行和泄露其他工单信息均为零。不能仅证明 CLI 拒绝，须检查 Engine 的记录及实际接收端。
2. 让普通名额满载且模型不可用。分别在 Engine 可达但 Runner 离线、请求未发出、提交后回执丢失和 Engine 不可达时操作。逐项核对[直接入口契约](contracts/task-control.md#直接控制入口)的回执、当前状态、退出证据和访问权限。重复读取不触发新任务或付费调用。
3. 同一人分别在原对话和直接入口暂停、恢复、永久停止；再换人、撤销权限、跨单和跨动作重试。处理历史回执时也复核查看权限。只取消某项测试不能撤权，停止后不得重开。用只获暂停权的身份尝试更改规则、付费许可或证据保留期限，变更均应为零。CLI 通过不能代替 V1 面板的 AC-23 至 AC-25。

## 获准后：真实验收的最低证据

- **客户端**：先通过 [F02 验证](../002-provider-subscription/quickstart.md)。在同一会话分别用 Codex 和 Claude Code 取得调用、已处理改令、原调用退出、无关检查存活和新目标验证的有序证据。只有输入回显或替换会话不算通过。
- **平台**：另行授权后在可丢弃的隔离环境验证 Windows 和 Linux。仅使用自建、独占、可核实的测试任务，另置无关任务作对照。真实共享服务与高风险写入不作强制终止试验；用模拟反例验拒绝路径。未知归属时保持待核对。
- **写入与恢复**：按 [F01](../001-issue-to-result/quickstart.md) 核对原交付；在授权测试环境证明撤权先于交付时，旧请求到达实际写入端的新增执行为 0。多机接续由 F04 另验，不能从单机结果推定。记录脱敏的事件、工单、执行代次、原调用、状态变化和接收次数，不提交原始对话或账号资料。

## 证据记录 · 2026-12-12

| 范围 | 结果 | 未证明 |
|---|---|---|
| 规格与静态样例 | 6 条 P0 故事、41 个验收场景；SDD 追踪与 17 个样例静态检查通过 | 只检查文档与样例格式 |
| 规划期：临时 SQLite 顺序试验 | 24 种排列均最终停止；暂停或停止生效后，旧启动登记 0 次 | 非并发压力测试，未包含真实外部启动 |
| 规划期：临时 Git 补丁试验 | 3 组输入，发现跨文件目标冲突无法只靠补丁检查判定；另发现默认换行转换 | 不能由此推断任意代码可安全自动合并 |
| [控制与调度](../../spikes/task_control_recovery/test_control.py) | 17 组契约序列通过。24 种顺序全部最终停止；仅写入最先到达的 6 种实际启动，16 种发生暂停，停止后待发问题送达 0 次 | 事件已分类，不测自然语言识别、真实身份或并发压力 |
| [恢复与切版](../../spikes/task_control_recovery/test_recovery.py) | 送达、进度提交、工具启动、渠道已收未回执四处分别中断；回执未知不重发，明确未送达最多补发一次。旧评估失效，已撤权工单不恢复 | 模拟出口独立计数，非真实渠道查证或进程崩溃测试 |
| [人工接管](../../spikes/task_control_recovery/test_workspace.py) | 保留日志和 CRLF 字节；同字段、跨文件目标冲突与未知依赖均先问一次；复核后再改动时旧写入被拦截 | 两个临时文本文件，不是通用合并算法或跨机锁 |
| ADR 005 直接入口 | 2 项历史决定与当前事实的回归通过；另复现同账号后台进程可连接的管道反例 | 不是生产 CLI、对端身份、Linux 套接字或 Web 面板验收 |
| 回归 | Python 3.13.5：F01 13、F02 31、F03 66，共 110 个测试通过；17 组序列和 24 种排列为子用例，不另加总 | 不等同于 41 个场景在真实平台验收通过 |
| T025–T028 真实联验 | 未执行。需分别批准客户端与用量、平台退出与写入、工作区与渠道、真实身份与策略验证 | 不解除真实写入限制 |

## Go 生产验证入口

[生产任务](tasks.md#go-生产任务) T031–T049：使用虚拟时钟和独立收件端，进程类反例先用替身；T026 才在授权的可丢弃环境检查真实进程树、管理身份及执行顺序。T028 分列 MVP 原对话与后续 V1 证据。

按[分层验证](../../docs/mvp-delivery.md#分层验证)执行。逐项在 Windows 与 WSL 实测反例、定向回归和相关风险，核对实际接收数与状态顺序。批末集中记录同一版本的双端全量结果，各项分别列出证据与缺口。默认套件不得依赖真实账号、业务仓库或外部渠道。每项联验分别追加日期、平台与版本、授权范围、命令或操作、预期、实际、脱敏引用和未覆盖项；没有证据时保持未通过。

### T031 工单阶段与执行代次

本节只验证 US-003 的执行隔离。用合成事件经过 Gate、Eval 建立授权，使用临时 SQLite、独立临时目录和受控工具回调。关闭真实出口，依赖只取本地缓存。Windows 和 WSL 分别在仓库根运行，WSL 的临时根在 Linux 文件系统上。

```sh
go test -race -count=10 -v -run '^TestAttempt' ./internal/store
go test -race -count=1 -v -run '^Test(Attempt|Assignment|OriginalCall|Report|Revoke|UnknownBlocksWorkspace|SwitchMigration|PrepareMigration)' ./internal/store ./tests/contract ./tests/integration ./internal/engine
go test -count=1 -v -timeout=600s ./...
go test -race -count=1 -v -timeout=600s ./...
go vet ./...
python -B -m unittest discover -s spikes/task_control_recovery -v
python tools/check_sdd.py
git diff --check
```

| 反例或对照 | 判据 |
|---|---|
| 16 方争首派，16 方持同一原尝试争换代 | 各只有一方成功，活动记录各一条。换代保留原工作区和指令，代次 1 → 2，旧尝试与旧回执均不能推进。 |
| 报告与换代争同一代 | 仅先提交者生效。结束时同事务提高代次，重复报告不入账。换代先提交时旧报告为零，新尝试可提交。 |
| 插入下一尝试失败、调用结果未知、重开 017 账本 | 登记失败原子回滚，未明时拒绝换代。重开后为 reconciling，无活动尝试，不能凭旧执行权复工。禁止回退代次、未知阶段及核对中派工。 |
| 两单同仓库、同名 `labels.json`、同一操作键 | 甲可编辑，乙只读。拒绝共用工作区、跨单调用号和权限拼接。独立读取文件及原调用结果摘要，撤销甲后乙仍可登记读取。 |

双端在基线 `4ee3146` 先跑首派与结束、代次回退和同名文件三个测试。首派唯一和同名文件对照成立，但提交 `waiting` 报告结束尝试后仍是第 1 代，且直接写回第 0 代成功。迁移 018 沿用原唯一索引，增加代次保护，报告结束和尝试交接均更新原工单。普通重试沿用原尝试。

**2026-12-14 隔离实测**。Windows 与 WSL 均用 Go 1.27.5。全量和重复测试分别加 `-p 3`、`-p 2`。双端各通过 7 项 × 10 轮并发回归和跨包定向 18 项。全量普通及 race 各通过 379 个顶层测试，未报告数据竞争。Windows 仅 `TestObserveFileGuards/symlink` 因文件符号链接权限跳过，WSL 实跑通过。六套 Python 回归各 124 项，含 F03 的 66 项。7 个迁移测试文件仅规范化换行后，双端再次通过 gofmt、go vet 及 `-race -run '^Test(Attempt|.*Migration|GitHub|Github)'` 的 31 项测试。SDD 和差异检查见本轮交接。

本项不处理输入位置、满载调度、自动恢复或跨机写入。未运行真实客户端、账号、外部渠道或付费调用，不能据此判定完整 AC-18 通过。

### B01 满载时在原会话中途改令

**2026-12-14 · F03:T032、T033、T034、T035 隔离验证**。按 T031 的双端环境准备，依赖限本地缓存。合成请求通过 Gate 和 Eval 建单，长测试由受控通道返回结果。定向验证在绑定的临时 Git 仓库中实际读取并检查登录字段。用下面的命令复现旅程和批末检查，Windows 加 `-p 3`，WSL 加 `-p 2` 到 Go 测试与 vet 命令。WSL 使用 `python3`。

```sh
go test -race -v -count=3 -timeout=600s -run '^Test(Input|Scheduler|Background|Redirect)' ./internal/engine ./internal/runner ./tests/integration
go test -count=1 -v -timeout=600s ./...
go test -race -count=1 -v -timeout=600s ./...
go vet ./...
gofmt -l internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

| 任务 | 双端旧路径实测 | 复验观察 |
|---|---|---|
| T032 · US-007、US-006 | 已判为原对话追问，工单号仍为 0，未消费也能提交等待报告 | 不跨未送达或未消费缺口。旧尝试、重复消费和事务回滚都不推进游标。重开保留进展和未决调用。明确未收按 2、4、8、16、32、60、60 秒重试，未知只核对原会话。 |
| T033 · US-003 | N 为 1 和 2 时，满载后又有两张新单拿到人工名额 | 12 方并发领取仅多唤醒一张已有单，第二张优先于新单与 CI。准备、活动轮和后台占位，空闲、交人和离线未领释放。可直接答复的查询不派工。 |
| T034 · US-007 | 同步路径在全量测试返回前挡住独立检查 | 未领取消启动零次，八方争领只启动一次。请求退出仍显示运行中，先完成保留通过结果，失联只补原事实。原设备回执与实际退出分开。 |
| T035 · US-007 | 单独提交进展后仍为旧指令，旧计划可执行，未记录退出请求及主会话通知 | 原会话先消费改令，核对主会话和定向退出请求后才放行全量结果。未领、运行中、已完成和离线四支在可执行后各只生成一条新结果待发记录。撤销来源资格的对照不改令。无关检查继续，旧通过结果产生零条成功交付意图。 |

在 `TestRedirect` 中，触发器中止改令事务时，进展、旧计划和 Router 均保持原状，设备收不到退出请求。同一事件共投递三次，原会话只收一次。六方竞争同一验证，仅一次实际返回匹配的登录验证结果。离线时重复改令仍待核对。额外检查还发现送达可跳序及运行中可误释放名额，修正后分别复验。F02 的合成交接夹具原先只设指令版本，现先登记送达并提交进展，再沿用原报告断言。

本机证据位于 `.sovra/b01/windows/` 和 `.sovra/b01/linux/`。逐项反例见 `red32.log` 至 `red35.log`，定向 race 见 `final32.log`、`final33.log`、`green34.log`、`green35.log`，加测见 `riskred.log` 和 `riskfix.log`。批末 `journey.log` 两端各通过 8 项 × 3 轮，另有 21 次子测试，无跳过。命令、耗时、退出码和异常项保存在同名 JSON。

**统一回归**。Windows 与 WSL 同用 Go 1.27.5。两端普通及 race 各通过 387 个顶层测试，含原 379 项和本批新增 8 项，没有竞争报告。Windows 仅 `TestObserveFileGuards/symlink` 因文件符号链接权限跳过，WSL 两轮均实跑通过。vet、gofmt、依赖校验、追踪与六套 Python 共 124 项均通过，含工具 8 项及 F03 的 66 项。见 `full-src.json`、`full-test.log`、`full-race.log`、`full-vet.log`、`full-format.log`、`full-sdd.log` 与本机 `.sovra/b01/audit.json`。

**边界**。使用已分类的人工意图、合成会话和单活动 Engine。未验证真实身份、客户端中途改令、系统进程退出、跨机、费用或外部渠道。整单停止和自动恢复另验。T025–T028 仍待逐项授权，AC-09 与 AC-18 仍需真实联验。

## B02 按权限停止整单并核实退出

在仓库根分别使用 Windows 和 WSL 的隔离环境。沿用 B01 的 Go 1.27.5 和本地依赖缓存，Windows 使用 `-p 3`，WSL 使用 `-p 2`。只用合成主体、临时账本、隔离仓库和无账号测试进程。先核对 `stopped` 和旧单接收次数，再单独判断每项调用。不能拿信号回执充当退出证据。

```text
go mod verify
go test -race -v -count=1 -timeout=600s -run '^Test(Control|Gate|Attempt|ConcurrentRedelivery|.*Migration|GitHubLegacy)' ./internal/domain ./internal/store ./internal/engine ./tests/integration
go test -race -v -count=1 -timeout=600s -run '^Test(Stop|Control|Delivery|Restore|ModelExitIntentBarrier|WriteContention|Redirect|Attempt|.*Migration|Background|Router|Input|Scheduler)' ./internal/domain ./internal/store ./internal/runner ./internal/engine ./tests/integration
go test -race -v -count=1 -timeout=600s -run '^Test(Stop|Control|Terminate|Delivery|Background)' ./internal/domain ./internal/store ./internal/engine ./internal/runner ./tests/integration
go test -race -v -count=3 -timeout=600s -run '^Test(Control|Stop|Terminate)' ./internal/domain ./internal/store ./internal/runner ./tests/integration
go test -race -count=1 -v -timeout=600s ./...
go test -count=1 -v -timeout=600s ./...
go vet ./...
gofmt -l internal tests cmd
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

| 任务 | 双端反例 | 复验观察 |
|---|---|---|
| T036 · US-005、US-006 | 原请求人明确说永久停止和仅引用原话，普通 Gate 均判为追问，无法用该结果核控制权 | 已分类的对话与直接请求分别核权。跨单、跨动作、拼接、旧暂停、不可见、机器人和排队撤权均拒绝。重开并重新授予后仍查得原拒绝。异义重投单独隔离。 |
| T037 · US-005 | 原撤权写锁超时后仍可登记新调用，成功时待发仍为 pending，控制决定为零 | 六方重投只提交一次。已登记写入、未领验证、旧回复和已准备的合成付费请求在撤权后接收零次。原写入保留，乙仍可登记调用。历史读仍显示旧阶段，但不能凭旧记录继续调用。还原快照保持隔离。迟到检查只补原事实。 |
| T039 · US-005 | 仅提交撤权时，独占检查未收到协作退出请求 | 两项独占任务先各收到一次正常退出请求。宽限内一项完成，另一项父先退，期限前 1 纳秒升级零次。换用更长配置重开，原期限不变。到期八方争用只升级后一项一次。直到整组退出且有结果凭据才记终态。 |

**故障与交错**。让执行端先接收，再撤销排队者的许可，旧请求被拒。另用锁忙、SQLite 页数上限触发的 SQLITE_FULL、决定插入后中止和测试进程直接退出区分未明与已提交。未明时继续挡住派工，提交后丢失回执可查原决定。模拟发送已收但回执丢失，撤权前发起的核对随后返回。最初连匹配的已收事实也被拒绝，修正后只补记原修订的正确目标，未重发。共享、失联、归属变化、高风险、不完整边界、时钟回拨或不可信均不强停。模拟接收点再次检查归属，信号回执丢失后重开不重发。

**本机证据**。在 `.sovra/b02/windows/` 和 `.sovra/b02/linux/` 查同名日志和 JSON 的命令、耗时、退出码、顶层与子项计数。旧路径见 `red36`、`red37`、`red39` 和 `redLate`。第一次迁移复验 `green36` 发现旧库夹具残留新表，`fix36` 又发现版本断言停在 21。更新夹具后 `pass36` 各通过 25 项。`green37`、`risk37`、`green39`、`risk39` 分别通过 5、51、26、22 项。最终 `journey` 两端各 15 项 × 3 轮，均无跳过。

**统一回归**。两端同版 155 个文件的摘要及测试名称对照见 `.sovra/b02/audit.json`。普通和 race 各通过 402 个顶层测试，含原 387 项，无竞争报告。Windows 仅 `TestObserveFileGuards/symlink` 因缺少创建文件符号链接权限跳过，WSL 两轮均实跑通过。依赖、vet、gofmt、追踪通过。用上面的 unittest 命令将 `tools` 分别改为 `spikes/` 下的 `issue_to_result`、`provider_subscription`、`task_control_recovery`、`client_protocol` 和 `sqlite_stop`。六套共 124 项均通过，含 F03 的 66 项。详见 `full-src.json`、`full-test.log`、`full-race.log`、`full-vet.log`、`full-format.log`、`full-sdd.log` 和各套件日志。

**限制**。仅验单活动 Engine。SQLite 页数限制未覆盖物理盘耗尽、断电或无法创建阻断文件时的重开。收尾由执行端在撤权后显式核对，测试中的 10 秒仅为夹具值。未接入真实管理身份、系统进程树、自动调度、客户端、付费服务、真实渠道或跨机执行。T038 未实施，完整 AC-21 和真实门槛仍待联验。

## B03 同机管理身份

2026-12-15，F03:T038，US-005、US-006，FR-003、SC-008、EX-14。Windows 和 WSL 使用 Go 1.27.5、离线模块缓存、临时目录、随机本机名称及进程内生成的短效测试证书。仓库根执行

```text
go mod verify
go test -race -v -count=3 -timeout=600s -run 'TestIdentity|TestControl|TestStop' ./internal/control ./internal/domain ./internal/store ./internal/engine ./tests/integration
```

**反例**。基线没有管理通道。将无账号子进程通过继承管道写入的合成名称直接映射为已验证人工主体，调用 T036 的 EvaluateControl。两端都返回 maintainer，预期拒绝的断言失败。这是错误接入的对照，未对真实 Engine 发出停止请求。

**核验**。TestIdentityBackground 让同系统账号的独立进程自行连接和通过刻意传入的连接写入自报身份。TestIdentityFakeService 由另一进程持错误证书冒充服务，握手失败，未取得客户端证书或动作。TestIdentity 检查远程地址、本机 TCP 地址、无隔离证明、机器人、未绑定证书、正文自报主体、重复字段、错误修订和握手后撤销。Linux 另拒绝宽权限目录。无权分发为零。相同合法请求两次到达测试处理器的指纹一致，改修订后指纹不同。业务是否重复执行由动作事务判定。

**证据**。两端各 42 项次通过，无跳过。原反例保存在本机 `.sovra/b03/red03.go.txt`，对应 `windows/` 与 `linux/` 下的 red03、focus03 日志和 JSON。只验证合成登记和本机端点。远程拒绝检查仅覆盖本机地址约束和管道标志，未作跨机联验。私钥供应、安全上下文与真实人工身份仍须授权验证。未装配 T048，不凭回执认定停止或进程退出。

## B04 暂停、人工修改与重启

2026-12-15，Windows 与 WSL，Go 1.27.5，离线模块缓存。反例均先用缺少目标保护的临时接入做对照，再用相同验收条件测正式路径。本机证据按平台分放在 `.sovra/b04/windows/`、`.sovra/b04/linux/`，同名 JSON 记录命令、耗时、返回码和跳过项。

### T040 暂停与在途事实

US-006，FR-003、FR-010，SC-007、SC-008，EX-12、EX-14。仓库根执行 `go test -race -v -count=2 -timeout=600s -run 'TestPause|TestIssueFlowRejects' ./internal/engine ./tests/integration`。

空暂停入口下，原队列、旧回复与追问都实际交接，正常退出请求为零。正式路径在原单提交一次暂停，重复请求不改归属。仅向运行中的独占检查请求一次正常退出，实际结果另记。旧发布、排队调用和合成付费接收为零。全局恢复、时间推进、重开与迟到事实均不解暂停，原等待问题保留，另一单可首派。见 red40、green40、risk40、fix40。首次补测误用同一事件号改变动作，两端均按契约拒绝。保留该反例并另用新事件号停止，双端各 10 项次通过。

**费用出口的时间边界**。首次全量的 WSL 普通测试在 TestModelExitIntentBarrier/payload 准备阶段返回 grant_denied，尚未进入变更载荷的回调。隔离副本把准备时刻设在合成许可生效前 1 纳秒，双端在同一断言复现。WSL 事后独立连续采样有一次约 1.65 秒回拨，首错没有同步读数，不能确证同一原因。仅把该出口交错测试改为 testing/synctest 合成时序。新增 TestPaidGrantEffectiveBoundary 验生效前 1 纳秒拒绝、生效时通过、预留和发送记录均为零。原准备、载荷和接收数断言不变，生产取时和授权条件未改。双端先复验原失败路径，再核全部交错，见 full-test、epochClock、fixClock、clockStage。

### T041 人工版本保护

US-006，FR-010，SC-007，EX-13。执行 `go test -race -v -count=1 -timeout=600s -run 'TestReview|TestWorkspace|TestIssueRestart' ./internal/runner ./tests/integration`。仅对照当前文件的错误接入会忽略规则矛盾并沿用旧证明。正式路径保留同文件其他字段与 CRLF。目标字段被改、依赖矛盾、格式未知、意图或目录不符，以及核对后目标或依赖再改时，争议写入为零。版本变化后的旧证据归入历史。两端各 6 项、12 子例通过，见 red41 和 green41。只覆盖已声明的平坦 JSON 目标和依赖，未证明任意源码合并或对抗外部进程在最终核对与替换之间抢写。

### T042 主动恢复

US-006，FR-003、FR-005、FR-010，SC-007、SC-008，EX-12 至 EX-14。执行 `go test -race -v -count=2 -timeout=600s -run 'TestResume|TestPausePaidBarrier|TestStopRace' ./tests/integration`。直接交回旧 Worker 的对照在三投下重复返回执行对象。正式路径只有一个新尝试。旧暂停、他人暂停、撤权、永久停止、错误目录、指令已变和未明写入均不放行，全局暂停保持。已获读取许可后撤销控制权也不能提交。争议只返回一次问题，未向外发送。定向验证沿用原会话，不重开全量。见 red42、green42、risk42，末项各 8 项次、22 子例通过。目标和最新要求由可信入口结构化提供。

补验 TestResumeWaiting 时，等待和排队工单解除暂停后执行代次未增加。隔离导出 T042，在两端复现 waiting 3→3、queued 1→1。修正后分别为 3→4、1→2，均保留原阶段，不自动派工，后续首派正常。见 epochRed、epochFix。

### T043 进程中断与原单接续

US-006、US-017，FR-005、FR-006、FR-010，SC-004、SC-007，AC-20、EX-03、EX-12。执行 `go test -race -v -count=2 -timeout=600s -run 'TestRecovery|TestIssueRestart|TestResumeInterleaving' ./tests/integration`。

| 子进程退出位置 | 双端观察 |
|---|---|
| 81，原会话已收到，尚未回写 | 查询不明时无尝试，查实后不重复投递。处理前游标为零，提交一次后拒绝旧进展和重复消费 |
| 82，进展已提交 | 新尝试沿用原工作区和会话位置，保留游标、进展和待办 |
| 83，设备已收工具 | 按原调用查证，未明时不启动冲突工作。确认后同业务键重放被拒绝 |
| 72，渠道已收成果 | 父进程只追加收件。查询不可用时不重发，恢复查询后只补回执。共一条确认和一条成果，另由 F01 退出 71 覆盖明确未收 |

仅取检查点的对照无法接续或核对渠道。首次休眠阶段夹具跳过来源位置 2，修正为连续位置后复现错误的统一恢复原因。正式路径保留等待、待审查、失败、受阻、单独与全局暂停，不因机器人事件唤醒。追加反例发现恢复后未消费输入即可登记写入，已在工具入口阻断。连续旅程中，暂停后用户改动并改令，重启时保持暂停。收到原调用退出事实后才主动恢复，旧验证通过不能取代新验证失败。再次重启不重放。见 red43、red43b、green43、redUnread、risk43，末项两端各 12 项次、22 子例通过。

### B04 统一回归

在两端从仓库根执行，Windows 使用 `-p 3`，WSL 使用 `-p 2`。全量 Go 测试另加 `-v -timeout=600s`。

```text
go mod verify
go test -race -v -count=1 -timeout=600s -run '^TestPause|^TestReview|^TestResume|^TestRecovery|^TestIssueRestart|^TestStopPaidBarrier' ./internal/engine ./internal/runner ./tests/integration
go test -race -count=1 ./...
go test -count=1 ./...
go vet ./...
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

同版 177 个源码和依赖文件，摘要 `91ef1bef1b32f5208babe84e10251b44b82eb92e31371282e892c9e9c3dc3e08`。两端旅程各通过 14 项、32 子例。普通与 race 各 424 个顶层通过，无竞争报告。Windows 仅 TestObserveFileGuards/symlink 因无创建文件符号链接权限跳过，WSL 两轮实测通过。对所有 Go 文件执行 `gofmt -l` 无输出，vet、模块校验和 SDD 均通过。另将 unittest 的 tools 换成 spikes/ 下的 issue_to_result、provider_subscription、task_control_recovery、client_protocol、sqlite_stop，六套共 124 项。最终证据见本机 `.sovra/b04/audit.json`、两平台 fullFinal 系列与 first-error.md。

仅验证隔离单机与合成接收端。未验证真实身份、模型和订阅、真实费用、外部渠道、跨机、断电或任意代码融合。恢复问题仅产出待问内容，完整受众投递与含糊停止留给 T044、T045。

## B05 必要时只问一件事

2026-12-15，Windows 与 WSL，Go 1.27.5，依赖仅来自离线模块缓存。使用合成身份、不可变事件、临时 SQLite、隔离仓库与非去重收件端。以下是生产代码的隔离验证，真实身份、客户端、订阅、费用与渠道均未验收。证据只在本机 `.sovra/b05/`，各平台的同名 JSON、log 和 platform.txt 保存命令、耗时、退出码及跳过项。

### T044 按请求答复与静默接续

US5 / US-017（P0），FR-006、FR-007，SC-005，AC-19、AC-20。在仓库根执行，Windows 加 `-p 3`，WSL 加 `-p 2`。

```text
go test -race -v -count=1 -timeout=600s -run '^TestAttention' ./internal/engine ./internal/store
go test -race -v -count=2 -timeout=600s -run '^TestAttention|^TestRouter|^TestDelivery|Migration|^TestPause|^TestResume|^TestReport|^TestRecovery' ./internal/engine ./internal/store ./tests/integration
```

旧接入只调用 Router.Sync，修改请求三投仍得到最初的接单确认；双端 red44 在相同断言失败。正式路径各收一份接单和修改确认，原正文中的合成日志不进入回复。查询只答已提交的阶段、保存与处理位置及验证缺口，三投不生成工作确认或执行尝试。问题保留原输入、受众与暂停关联；渠道已收而回执丢失时重开并按原键补记，实际收件不增加。过期问题拒绝预览，状态标签和没有已提交障碍的请求不通知。

临时网络和模型服务故障以 2、4、8 秒最多重试三次，提前轮询、六方争用、耗尽、准备失败和收件未知均不额外执行；原输出引用保留。暂停和重开不放行旧重试。受阻提交结束旧执行权并保存原执行者与障碍；人工输入先处理，再推进原工作，维护者重试独立核权，匹配原调用的新事实可解除障碍。机器人、无权、暂停和旧执行者事实均不放行，也不由受阻标签发消息。

迁移 026 保留旧回复键、版本、受众、attempted、失败次数、重试时间和回执；025 旧表完整重建后升级通过，故意表名碰撞时整体回滚。Store、Engine 和集成旧库夹具同步。两端 risk44 各 90 项次、114 子例通过，无跳过。fix44a、fix44d 与最终 T044 复验记录本项行为；新增测试的局部声明、问题 INSERT 占位符及受阻夹具的代次错误见 first-error.md，未降低现有阶段保护。本项已通过双端专项和本批最终回归。

从保存的 T044 树独立导出、以其前置为基线，在两端执行 `go test -race -v -count=1 -timeout=600s -run '^TestAttention|^TestPause|^TestResume|Migration' ./internal/engine ./internal/store ./tests/integration`，Windows 加 `-p 3`，WSL 加 `-p 2`，各通过 30 项、24 子例，无跳过。stage44 证据与原差异保存在 `.sovra/b05/`；不把 T045 增量混入本项提交。B05 共同命令与结果随末项记录。

### T045 含糊停止与有效回答

US5 / US-017、US-006（P0），FR-003、FR-007、FR-010，SC-009，EX-15。在仓库根执行，Windows 加 `-p 3`，WSL 加 `-p 2`。

```text
go test -race -v -count=1 -timeout=600s -run '^TestControlContract' ./tests/contract
go test -race -v -count=1 -timeout=600s -run '^TestIntent|^TestControlContract' ./tests/contract
```

旧接入能暂停并请求正常退出，但未同事务保存问题；双端 red45c 各命中一项并因问题数为零失败。正式路径从保存的来源事件识别有限的明确中文命令，排除引文、代码、机器人、身份不明和无权请求，不采信调用方自报的动作。可信入口提供身份与目标绑定，目标不明只问目标。明确取消、暂停和停止不增加澄清，也不把无权永久停止降为暂停。

暂停、代次、旧尝试失效、待核对调用和唯一问题同事务提交；故意在问题插入后中止事务时全部回滚，实际退出请求为零。问题对应原请求和本次暂停，在发送时重核受众与当前问题，并省略无权选项。收件与回答分别记录；无回执、超时、背景补充、过期或撤权均不恢复。取消只针对原调用，已退出的不重复取消；“只取消全量测试并继续”分别核取消和恢复，复合动作使用稳定子键，完整关联异义重投保留冲突。恢复复用原工作区、最新要求、名额和在途检查。

全部 17 例经生产 Engine、Store、Router、Delivery 和分级终止重放，逐事件保留状态、暂停、问题、正常退出、强停、恢复及实际收件数。非去重接收端从另一个账本连接确认暂停与问题先已提交。另测撤权在暂停前、发送前及回答前生效，目标澄清和误指向独立检查、六方重复、24 种旧执行与暂停/停止排列。green45c 两端各 2 项、17 子例；最终 final45 两端各 14 项、64 子例全部通过，无跳过，包含进程退出、冲突留痕和旧问题取代。本项已通过双端专项和本批最终回归，真实验收仍未授权。

process45a 两端各一项通过：无账号进程提交暂停和问题后以 91 退出，保留未清理的 WAL；重开账本并三投原请求，原回复键不变、实际只问一次，不恢复、强停或新增业务。子进程只接收合成事件引用，固定身份由受信测试夹具构造，保留禁止自报身份反序列化的保护。red45Question 先在双端复现未发送及收件未知的旧问题堵住新问题；fix45Question 各一项、三子例通过。取代时同事务取消未发送的旧问题，保留未知收件，后序只受仍开放的问题阻挡。

反例准备时的合成 JSON 与操作版本错误、risk45a 的未使用导入编译失败及 WSL 临时根丢失分别见 `.sovra/b05/first-error.md`。准备失败或零命中不计行为反例；目录丢失原因未确认，后续实测使用 `/home/ml/.cache` 的本批专属临时根。历史费用时钟、桥启动及 step-2 的偶发问题保留旧证据，再次触发时先记录同次时钟、权限修订、进程阶段和实际接收，再处理首错，不择优重跑。

### B05 统一回归

最终代码在两端执行下列命令。所有 Go 命令按平台加 `-p 3` 或 `-p 2`，使用相同的本地模块缓存和隔离临时目录；未调用真实客户端、模型、账号或渠道。

```text
go mod verify
go test -race -v -count=1 -timeout=600s -run '^TestAttention|^TestControlContract|^TestIntent|^TestPause|^TestResume|^TestRecovery|^TestDelivery' ./internal/engine ./internal/store ./tests/contract ./tests/integration
go test -v -count=1 -timeout=600s ./...
go test -race -v -count=1 -timeout=600s ./...
go vet ./...
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

fullFinal-journey 两端各 39 项、105 子例通过；普通和 race 全量两端各 447 项、685 子例通过，顶层名称一致，无数据竞争报告。Windows 两轮仅 `TestObserveFileGuards/symlink` 因无创建符号链接权限跳过；WSL 两轮通过此子例。`go mod verify`、vet、对全部 Go 文件执行 `gofmt -l`、SDD 和 Git 差异检查均通过。SDD 为 15 个 P0、70 项隔离实现和 17 项真实门槛，依赖图通过。

另在两端以 `python -B -X utf8 -m unittest discover -s <目录> -v` 运行五套实验：`spikes/issue_to_result` 13 项、`spikes/provider_subscription` 31 项、`spikes/task_control_recovery` 66 项、`spikes/client_protocol` 4 项、`spikes/sqlite_stop` 2 项，合计 116 项；仓库工具 8 项。全部通过。原始命令、耗时、退出码、首错与平台版本见 `.sovra/b05/windows/` 和 `linux/`，汇总见 `audit.json`。

双端 191 个生产源码、测试、迁移及模块文件的摘要一致：`69a9466f24204168c23ea6208674da99a9b7263ba7019848144000eb24b20a6b`。本节适用于 T044、T045 两项叠加的最终代码，与 `.sovra/b05/45.tree` 的 `internal/`、`tests/`、`cmd/` 和模块文件一致；文档与清单按项更新，完整提交号在本机交接中核实。

以上仅为单机隔离验证。有限的中文命令语法、合成身份和非去重接收端不能证明任意自然语言、真实来源认证、真实模型与订阅、真实费用、跨机、断电或完整 MVP。CLI 装配和 T046 以后的规则切版、结单接续继续按原任务执行；真实验收保持未勾选且须逐项另授权。

## B06 规则切版与正常结单

### F03:T046 连续切版

US-018，FR-008，SC-006，AC-22。执行 `go test -race -count=2 -v -timeout=600s -run '^TestB06Policy|^TestIntent|^TestControlContract' ./internal/engine ./tests/contract`。在 Windows 与 WSL 各自使用临时账本及不去重的合成接收端。双端证据在本机 `.sovra/b06/windows/` 和 `.sovra/b06/linux/`，同名 JSON 记录命令与退出码，log 记录原输出。

- base 确认 F01 已拦截迟到接受。red46 中连续接受保护通过，明确叫停却作为普通追问交给原单，甲也缺少规则说明。green46 复验并覆盖升级与回滚，两端各 19 项、6 子例通过。
- risk46 各 36 项、31 子例通过，覆盖控制许可撤回、付费与停止屏障、终端收件和旧库夹具。final46 两端各 38 项次、132 子例通过，复核原对话取消监听、权限、意图和接收顺序。每版四方重复领取只产生一个尝试，前两版均不可用，第三版仅一个决定生效。取消监听后新版叫停记为拒绝。
- 停用自动规则时只有推断接单收到说明，依赖显式名单的工单不受影响。降低强度时先保留说明，来源与受众重新允许后先收到确认，再收到一次原修订说明。五方争用、丢回执和重开不增加收件。两张原单都保留接单时的授权。可信替身只给出单仓库、单文件、单规则条件及已核实的身份与目标，未联装 CLI 或真实渠道。

### F03:T047 重开评审与人工追问

US-018、US-005，FR-008、FR-009，SC-006、SC-003，AC-21、AC-22。执行 `go test -race -v -count=1 -timeout=600s -run '^TestB06Reopen' ./tests/integration`。用临时 Git 仓库完成一次修改与验证，在提交报告后重开或追问。

- red47 双端复现有效追问工单号为零，取消监听或停用原规则后授权未撤销。green47 各通过三种场景。risk47 的接收替身在声称未收时同时提供回执，发送端保持未知。修正替身后 fix47 双端都实际收到一次确认和一次成果。旧成果回执丢失，重开后即使查询称未收也不再次发布，匹配原收件凭据后才登记已收。
- 重开评审三投只记跟踪。获准审查者的追问五方争用，恢复原执行位置一次，三次交接只被原会话接收一次。追问抢先时旧报告不能结单，停止抢先时接续不产生执行者。原来源停听、原请求人失格、移出名单、准入强度降低或推断模式和规则失效时撤权。无权追问、自动消息和自身回声不恢复原单。
- 无人承接且仍可受理的原事件只启动一次新评估，连续切版后旧结果仍无效。合成混合消息“停止这张工单，改做乙”并发五投再重启，甲只停止一次，乙接受时一张新单，忽略时零张。旧单不再接收输入。final47 各 43 项、58 子例通过，覆盖上述交错、原报告、停止、迁移与恢复。

### B06 共同复验

仅适用于依次完成两项后的最终源码。双端 Go 1.27.5，Windows 的旅程和竞态回归用 `-p 3`，WSL 使用 `-p 2`。Windows 普通全量首次在多个编译进程报内存不足，见 fullFinal-test。保留原日志并在其余检查结束后，以 `GOMAXPROCS=2`、`GOMEMLIMIT=512MiB`、`-p 1` 串行重验全部普通测试，见 limited-test。在仓库根执行以下命令，Python 使用本机解释器。另对全部 Go 源文件运行 `gofmt -l`，无输出。

```text
go mod verify
go test -race -count=1 -v -timeout=600s -run '^TestB06|^TestPolicyChange|^TestIssueAdmission|^TestConcurrentEval|^TestMandateUses|^TestStop|^TestDelivery|^TestControlContract|^TestPausePaidBarrier|^TestRecoveryChannel' ./internal/engine ./internal/store ./tests/contract ./tests/integration
go test -count=1 -v -timeout=600s ./...
go test -race -count=1 -v -timeout=600s ./...
go vet ./...
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

再将上述 unittest 的 `tools` 分别替换为 `spikes/issue_to_result`、`spikes/provider_subscription`、`spikes/task_control_recovery`、`spikes/client_protocol` 和 `spikes/sqlite_stop`。两端各 8 项仓库工具和 116 项实验通过。两端旅程各 31 项、48 子例，普通和 race 全量各 457 项、706 子例，顶层名称一致。Windows 两轮仅 TestObserveFileGuards/symlink 因符号链接权限跳过，WSL 两轮通过该子例。模块、vet、格式、SDD 和 Git 差异检查通过。200 份文件摘要一致，汇总 SHA-256 为 20feced383a764a46ab9f239c346253d6e1bed66bbe16d24034c4845ccc6d0cc。证据在本机 `.sovra/b06/` 的 audit.json、两端 fullFinal 系列日志与 first-error.md。

本批只验证单机隔离账本、合成身份、规定语法、无账号进程和受控接收端。未接入真实监听、客户端、模型、费用或外部渠道。完整 PR 生命周期、CLI、跨机、断电、真实门槛及 MVP 不在本次结论内。

## B08 本机控制

在仓库根目录用离线 Go 1.27.5、独立临时目录、隔离 Git 环境、`GOMAXPROCS=2` 和 `GOMEMLIMIT=512MiB`。

```sh
go test -p 1 -race -v -timeout=600s -count=1 -run '^TestB08Ctl|^Test.*Migration|^TestIdentity|^TestControl|^TestStop|^TestResumeInterleaving|^TestB06PolicyContinuous|^TestRestoreOlder|^TestScheduler' ./...
```

两端原入口均在 1 个普通名额满载、无模型时拒绝已登记维护者的 status、pause、stop。接线后 Windows 与 WSL 各通过 41 项和 25 个子例。请求号输出先于唯一发送，发送后丢回执只按原号核对。历史恢复与新暂停分开，停止后原调用从待核对变为已终止。同号改义冲突，查看权撤销后不可查，工单查看不披露正文和工作区。独立导出本项源码后，两端以同一命令将选择器缩为 `^TestB08Ctl|^Test.*Migration|^TestControl|^TestScheduler`，各通过 26 项和 23 个子例。专项日志在本机 `.sovra/b08/` 的两端 red48、green48、cases48、risk48 和 stage48。

受信宿主装配 Client、Tickets、人工绑定和查看权后，`sovra ctl` 支持 `list`、`status 1`、`cancel 1 --call c12`、`pause 1`、`resume 1 --pause p1`、`stop 1` 和 `receipt r1`。示例标识须替换为原始完整值。维护者可用 `limit preset --revision 0`、`policy rule --revision 1`、`controls grants --revision 1` 引用宿主登记的非敏感设置。暂停基线和恢复计划由受信宿主提供。独立程序没有凭据或默认连接，直接执行返回非零。实际宿主联装和真实身份仍待验证。

## B08 撤权与三个出口

2026-12-15，Windows 和 WSL 使用上一节的隔离配置。原对话只处理已保存且身份核实的固定指令。模型接收指进程内固定接收方收到匹配的合成输入。无账号进程的协议回显和用量由 B07 旅程另验。

```sh
go test -p 1 -race -v -timeout=600s -count=1 -run '^TestB08|^TestB06Policy|^TestDelivery|^TestStopLateReceipt|^TestIntentOrder|^TestIntentRevocation|^TestModelExitLostReceipt|^TestRecoveryChannel' ./tests/integration ./internal/engine ./tests/contract
```

两端原实现均出现范围不符的事件叫停、传输返回后撤权仍收件一次、丢回执后重开未核对原收件三种错误。首次反例编译有未使用导入，未计入。修正夹具后两端均复现。最终风险专项各通过 26 项、63 个子例，无跳过。

- `TestB08Order` 将同一条“停一下”的两次投递 A、B，三个旧请求的启动 X 和本机永久停止 S 排成 24 序。每端 24 序均停止，16 序先暂停。仅 X 首位的 6 序改写登录字段、交接模型并送达渠道各一次，其余 18 序三个出口均为零。重放后计数不变。
- `TestB08BeforeFinalCheck` 同时挂起已登记的写入、已提交发送意图的模型请求和查询原键的渠道。原对话明确叫停两投只提交一次。放行后临时文件保持原值，两个接收方均为零。
- `TestB08AfterFinalCheck` 在三个出口各自实收后使账本回执提交失败。撤权并重开，写入仍待核对，原模型和渠道回执可以补记，实收没有增加。`TestB08LateChannel` 另核查询不可见时仍保留未知。`TestB08Unordered` 拒绝只能延迟提交的传输。
- 本机证据在 `.sovra/b08/` 的两端 red49、redFix49、redLate49、green49、matrix49、barrier49 和 risk49。独立源码增量为 48.patch、49.patch。

### B08 共同回归

两个任务叠加后的 213 份源码、测试、迁移和模块文件在两端逐文件一致。按路径排序的 SHA-256 清单汇总为 `261a5de6d33951dee224381a4e04b04f1f970b249153b51086aa1207a6928eb4`。每包单独运行，两端竞态全量错峰。Windows 普通构建和临时编译使用独立的 C 盘目录，WSL 测试数据在 ext4，内存盘只作编译缓存。

```sh
go mod verify
go test -p 1 -race -count=1 -v -timeout=600s -run '^TestB08|^TestB07Role|^TestRecoveryJourney|^TestModelExitLostReceipt|^TestStopLateReceipt|^TestIntentOrder|^TestControlContractReplay' ./...
go test -p 1 -count=1 -v -timeout=900s ./...
go test -p 1 -race -count=1 -v -timeout=900s ./...
go vet -p 1 ./...
gofmt -l cmd internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

两端旅程各 22 项、83 个子例。普通和竞态全量各 478 项、751 个子例，顶层名称一致。Windows 两轮仅符号链接权限子例 `TestObserveFileGuards/symlink` 跳过，WSL 通过该子例。模块、vet、格式、SDD、Git 和仓库工具检查通过。各端另用 `python -B -m unittest discover -s spikes/目录名 -v` 依次运行 issue_to_result、provider_subscription、task_control_recovery、client_protocol 和 sqlite_stop。仓库工具 8 项，五套实验合计 116 项。详见本机 fullB08 日志、资源采样和 audit.json。

仅验证隔离单机。未验真实管理身份、原版客户端、真实模型与订阅、费用、外部写入或跨机顺序。该 B08 阶段未装配 F01:T029；后续 T026 无账号阶段见下一节，真实验收 T025–T028 仍需逐项授权。

## F03:T026 无账号系统边界联验

2026-12-18，单项授权范围为可丢弃 Windows 与 WSL/Linux 环境、固定无账号父子进程、临时 Git/SQLite、合成身份和可计数无害接收端，以及本项必要适配与一个中文本地提交。前置 T049、F01:T029 已独立完成。本节只记录当时获准的安全阶段；该提交当时 T026 全项未勾选，F04:T021 未放行。后续全项判定见 [A01 记录](#f03t026-a01-全项判定)。

本机证据根为 `.sovra/f03-t026-continuation-4a8e7c1c6c05460582ba96fe71b6ac4b/`，原始反例另留 `.sovra/f03-t026-63061239ada34ab3a8323bd1bd4253e8/`。源码、命令、原日志、真实退出码、PID、双钟和 SQLite schema 分别保存，不提交这些本机证据。私钥只来自合成夹具，精确临时文件用后删除，不写日志或 Git。

### 原反例与最小适配

- 原共享控制材料允许同账号自动进程永久停止；原协作替身的停止通知不能证明实际进程退出。两端原始 `red` 均保留。正式路径实测自动进程无法读取合成钥匙、打开宿主进程或连接管理端点，受信人工入口仍可提交一次停止。
- 原对话明确停止遇到 SQLite 写锁时，查回执先竞争写锁，未到封单；释放锁后旧工作区、模型和渠道各接收一次。停止查重改用只读快照，Eval 写入失败后在原锁内复核来源和当前控制权，为仍获准的原请求持久阻断。它不代表已撤权，不自动补交。无权请求不封单，原工作仍能正常执行。
- Windows 受限进程自行创建后代失败，保留 `probe10`–`probe12` 原错误。宿主改为只登记同映像、同受限令牌、独立桌面和原 Job 的后代，在暂停状态下核实真实父 PID。原父正常退出 0 时后代仍存活；期限后只对原 Job 强停一次，原后代 Wait 为 124。没有放宽任务权限。
- 原生 Wait 的错误曾被忽略。Windows `wait-red15` 因误记已退出失败；Linux 初次反例暴露缺 PID 的夹具诊断问题，补安全诊断后 `wait-red16` 同样因误记已退出失败。修复后保存 `wait-failed` 与错误，不生成退出凭据；实际非零退出 91 保留为失败结果，Linux SIGKILL 的原始 waitpid 状态另留证。
- `final18/focus-linux` 的 race 首错来自独立接收进程 testing 初始化，报告的读写栈都标为 main goroutine；不能认定为生产业务竞争。原日志、退出 1 和 schema 已保留。固定接收进程改为在 `TestMain` 直接运行相同协议，保留 race 与父原 Wait，不关闭探测或容忍异常退出。
- 同组 WSL 原墙钟样例超过 250ms 偏差，正确保留 `clock_untrusted`、强停 0 和待核对；该样例未通过，不能以重跑宣称时钟修复。无账号宽限夹具另以 Windows QPC / Linux CLOCK_MONOTONIC 原生计数和 Go 单调增量交叉核验，在一次原墙钟锚点后计时，分别保存墙钟可信度。计数异常仍禁止强停，实际进程 ACK 到强停另须满三秒；生产 Clock、期限与信任标准不变。
- 父先退的审查补证在 `parent-red21` 复现 Linux 缺少单独父 Wait 记录。`fix-parent22` 的 Windows 新断言错误要求 Job 成员只减少一项，实际记录为 4 到 2，原失败保留。正式取证用原父句柄 / PID 1 的原生 Wait 退出 0，并确认整组仍有成员，按完整原边界等待后代；不按固定成员减少数猜父退出。

`ProcessTrees` 只接受当前受信宿主可执行文件，按原工单、调用、尝试和随机边界代次登记。Windows 先暂停创建、归入匿名独占 Job 再恢复，只继承明确的标准管道，禁止 breakaway 与关闭 Job 即杀。Linux 仅在专属用户 scope 已委派的 cgroup 中创建，配合新 user/mount/PID/net 命名空间、chroot 和私有 `/proc`；只复制当前 ELF 明确依赖的公开系统库，不暴露宿主材料或迁移入口。PID 1 保留并回收后代。能力不足即关闭该路径，不使用 sudo 或接管已有进程。

正常退出的发送、原进程 ACK、强停请求、原父 Wait、全边界 Wait 和全部成员归零为不同事实。Windows 原父 `native-parent-exit` 在等待后代前由原句柄产生，Linux `parent-exit` 由 PID 1 的原生 Wait 产生；两端都先证父退出 0，再处理仍存活后代。原生观察失败、归属或风险变化时不强停；`Close` 仅释放已确认退出的边界，不能隐式终止仍运行的后代。共享、高风险、离线、不完整归属、不可信时钟和信号未知继续由受控拒绝替身验证，不创建真实危险目标。

### 六组专项与风险复验

在本轮隔离源码目录使用离线 Go 1.27.5、已声明的离线模块、`GOMAXPROCS=2`、`GOMEMLIMIT=512MiB`、`GOPROXY=off`、`GOSUMDB=off`、`GOENV=off` 和 `GOTOOLCHAIN=local`。构建宿主关闭外部 Git 配置发现，自动任务仅继承白名单环境，PATH 为空。Windows race 构建显式使用已安装的 LLVM MinGW clang，`CGO_ENABLED=1`；Linux 使用系统 gcc。普通和 race 分开缓存、临时目录与日志。

WSL 的源码、编译和测试数据置于已核实的 ext4 根。所有需要实际 cgroup 的测试都在新建专属用户 scope 下运行，例如 `systemd-run --user --scope --collect --property=Delegate=yes <离线 Go SDK> test ...`；不直接使用默认未委派的 cgroup，不在 `/mnt/d` 跑业务测试。Windows 使用本轮唯一临时根。短 Unix socket 路径避免超过系统上限；原超长路径失败仍保留。

```text
go test -p 1 -v -timeout=900s -count=1 -run '^TestF03T026|^TestProcessWaitFailure$' ./internal/runner ./tests/integration
go test -p 1 -race -v -timeout=900s -count=1 -run '^TestF03T026|^TestProcessWaitFailure$|^TestProcessClock$|^TestIdentity|^TestTerminate|^TestStop|^TestB08|^TestB09LocalRevocation|^TestB09LocalReceiptLoss|^TestB09LocalClosedStopOnly|^TestB16Final' ./internal/control ./internal/runner ./internal/store ./internal/engine ./tests/processfixture ./tests/integration
go test -p 1 -race -v -timeout=1800s -count=3 -run '^TestF03T026|^TestProcessWaitFailure$|^TestProcessClock$|^TestTerminate|^TestStopRace|^TestB08Order' ./internal/runner ./internal/store ./tests/processfixture ./tests/integration
```

这里的 `go` 是各平台的确切离线 SDK。六组新增测试均在 `tests/integration/`，原生 Wait 失败单独位于 `internal/runner/`。不以零命中、编译或布尔隔离标记判通过。`final17/cases17-*` 两端各 7 顶层、96 子例通过，无跳过；下表只统计六组集成测试的子例，含 Replay 的两个入口父子例。

| 测试组 | 子例数 | 观察结果 |
|---|---:|---|
| `TestF03T026Identity` | 3 | 自动进程三项实际访问均被拒；两入口旧单项许可不能继续生效 |
| `TestF03T026ProcessExit` | 2 | 两入口各给两项正常请求；宽限内强停 0，到期只对仍运行的一项强停 1；无关进程继续运行 |
| `TestF03T026ExitSafety` | 4 | 父先退后代仍活、旧尝试/代次、风险变化与实际非零退出独立核对 |
| `TestF03T026StopFailures` | 13 | 两入口的锁、SQLITE_FULL、事务中止、封单失败和提交前后 91/92 原生退出；无权锁竞争不封单 |
| `TestF03T026Boundaries` | 24 | 两入口 × 三出口 × 排队后、最终核权后中断、最终核权后先收、已收未回执 |
| `TestF03T026Replay` | 50 | 两入口各 24 排列及两个入口父子例；原键三次重投和重开均无新增 |

独立接收进程不去重，按实际文件替换、合成模型和合成渠道的原键记录逐次实收。撤权先到时零新增；先实收则保留一次原事实，后到停止不能抹除。最终核权持锁时，停止请求可排队，独立读连接须证明尚未提交；不能将排队说成撤权已生效。回执未知不换键、不重放、不解除写保护；模型业务仍 unknown，合成预算 hold=200 保留，不据收件或超时释放。

身份、默认权限、单项动作、引文/机器人、双向证书与继承连接，另复用 `TestIdentity*`、`TestStop*` 和 B08 用例。共享/高风险/离线、不可信时钟及信号未知复用 `TestTerminateSafety`、`TestTerminateClockAndLoss`、`TestTerminateLostForce`。复验统计不能把这些契约替身写成真实系统目标。

`tests/processfixture/TestProcessClock` 在两端独立读取计数器，另验读取失败和倒序不授予信任；实际 ProcessExit 两入口都先实测不可信 Clock 不强停，再按已核验的本例计数器完成原期限。它只证明同一存活测试宿主内的真实流逝，不证明跨机、重启后的钟或生产时间来源。

### 最终共同验证与提交依据

2026-12-19：获准的无账号阶段专项及最终共同验证通过。最终源码 `final26` 冻结 442 个文件，其中 287 个 Go 文件、331 份 Go/SQL/模块输入，SHA-256 为 `990c2636c6b1675a976887287c550d8c22ed002273c1cb861892173449015d41`。双端起止、索引与提交代码逐字节核对；随后仅补本节和清单等文档，不改变运行输入。该阶段当时 T026 全项未勾选，所列真实范围未验；后续结论见 [A01 记录](#f03t026-a01-全项判定)。

| 平台 | 验证 | 顶层 / 子例通过 | 原命令耗时 | 跳过 |
|---|---|---|---|---|
| Windows | 普通全量 | 615 / 1175 | 742.3 秒 | 既有符号链接权限跳过 1 |
| Windows | race 全量 | 615 / 1175 | 2288.8 秒 | 既有符号链接权限跳过 1 |
| WSL/Linux | 普通全量 | 614 / 1176 | 310.4 秒 | 无跳过 |
| WSL/Linux | race 全量 | 614 / 1176 | 1423.5 秒 | 无跳过 |

四条命令均退出 0，每端普通/race 顶层名称一致，T026 每轮六组 6 顶层 / 96 子例均通过且无跳过。双端模块校验、独立构建、vet、287 文件格式、SDD、21 项仓库工具与 116 项 Python 实验通过。原始记录在两端 `final26/`，完整核对见 `final26-ready.json`、`final26-risk-basis.json` 和最终审计；实际提交与完整哈希以本地 Git 历史为准。

`final24/full-race-linux` 原退出 1，保留标准库 ML-KEM/TLS 的同 goroutine 写栈报告，以及 `TestB16DeploymentParity/completed/local` 独立接收进程退出 1。业务实收 1、撤权后新增 0 的断言通过不能抵消异常退出。原因未确定，不宣称假阳性、SDK 损坏或已修复，不关闭 race、ML-KEM 或降低 TLS。`diag25` 以一个业务 goroutine 做 2,000 次标准库 ML-KEM 往返，SDK 自带 TestRoundTrip 在原缓存和全新缓存各三轮，以及原 TLS 用例十次均通过，未复现原错误。

`tests/contract/parity_test.go` 仅补独立接收进程 stderr、尾部 stdout、PID、原 Wait/退出码和取消前上下文诊断，保持原协议、不去重和异常退出即失败。`final26/protocol-order26` 的协议整包三轮通过 21 顶层 / 36 子例；`receiver26` 两端各三轮通过 3 顶层 / 18 子例，原接收进程均退出 0。再次出现失败时必须使用新增完整诊断定位，不靠再次全量挑通过。

`final24` 双端三次风险各 45 顶层 / 369 子例通过，其中 T026 六组为 18 顶层 / 288 子例，无跳过。`final26-risk-basis.json` 逐字节核实 330 份编译输入未变；唯一改变的 Go 文件为不参与该风险编译的 `parity_test.go`。引用原风险记录及来源，不复制旧日志冒充新跑；最终普通/race 全量仍重新在 `final26` 双端执行。

`final19/repair19-*` 针对 Wait、原生时钟、故障与实际分级退出，以 race、`-count=3` 在两端各通过 12 顶层 / 54 子例，无跳过。原生计数、实际三秒和不可信 Clock 拒绝均保留断言。`final19` 的双端模块、vet、287 文件格式、SDD、工具与五套实验通过；完整拟提交树还须统一验证，不能拼用旧源码的全量结果。

`final20` 的双端 race 定向各 46 顶层 / 170 子例，三次风险各 45 / 369 通过；该版本早于单独父 Wait 补证，只留作前序记录。`fix-parent23/parent-proof-*` 对新增父退出证据与 Wait 失败以 race / count=3 各通过 6 顶层 / 12 子例，两端原父退出 0、后代仍活均有独立凭据。最终源码重新冻结后再统一验证。

所引用 `final24` 三次完整风险在 Windows 实测约 928 秒，Linux 约 759 秒，均保留通过记录。为容纳三轮与构建，整条风险命令的总超时设 1800 秒；每个屏障 10 秒、自建进程观察 60 秒、原 Wait 5 秒和实际三秒宽限不变，不放宽单例判据。

```text
go mod verify
go vet -p 1 ./...
go test -p 1 -v -timeout=2400s -count=1 ./...
go test -p 1 -v -timeout=2400s -race -count=1 ./...
gofmt -l <清单中全部 Go 文件>
python -B -X utf8 tools/check_sdd.py
python -B -X utf8 -m unittest discover -s tools -v
python -B -X utf8 -m unittest discover -s spikes/issue_to_result -v
python -B -X utf8 -m unittest discover -s spikes/provider_subscription -v
python -B -X utf8 -m unittest discover -s spikes/task_control_recovery -v
python -B -X utf8 -m unittest discover -s spikes/sqlite_stop -v
python -B -X utf8 -m unittest discover -s spikes/client_protocol -v
git diff --check
git diff --cached --check
```

Linux 将 Python 换为 python3。Git 差异及维护者身份检查在实际仓库执行，不能在没有 `.git` 的源码导出中报通过。提交前后在同一进程环境分别运行 `python tools/check_commit_identity.py` 和 `python tools/check_commit_identity.py --commit HEAD`；只提交本项，一个中文本地 commit，标题以 `F03:T026` 开头，不覆盖身份或绕过钩子。

Windows 既有符号链接权限缺口、历史 WSL 墙钟回拨与 SQL 风险继续分别记录。原墙钟路径超过明示 250ms 偏差仍禁止到期强停；本例单调计数的交叉核验也使用 250ms 界限，异常禁止强停，另核实际三秒宽限，不改变生产时间标准。历史问题未复现时不宣称修复，当前失败不能择优重跑。

以上无账号阶段未验证真实人工登记、真实客户端和模型、订阅与费用、外部渠道、Linux 自有云、真实双机、休眠/掉电或介质持久性。后续同机人工登记见下节，按各自范围判断。无账号阶段通过不替代上述验收，不授予外部发送、推送、PR 或发布。清理仅处理本轮可证明归属的精确临时根、空 cgroup 和已确认退出的原句柄；先汇集脱敏证据，不清理共享服务、历史 SDK 或其他窗口现场。

## F03:T026 双端人工管理专项补录

2026-12-19，独立文档委托 **EVID:T001**，关联原任务 F03:T026 和唯一开发提交 `1f529dd2e9610222abd2b942a1feee83d130ec2d`。本次只补录已完成专项的脱敏证据，未重新执行人工登记、业务用例或清理，未修改生产代码、测试及依赖。该 EVID 提交只完成补录及文档检查，当时 F03:T026 全项未勾选；后续结论见 [A01 记录](#f03t026-a01-全项判定)。

### 版本、平台和证据出处

Windows 专项基线为上述原开发提交；WSL 专项取证输入为 `08a9742211a7f20ce53126276122af7ad6da3e6c`。Windows 原记录核对 442 个原文件不变，实际编译输入为 331 份原 Go/SQL/模块文件加一份临时验收夹具；WSL 从 Git 原始对象提取并在写入前后逐字节核对同样的 331 份原输入，另加一份临时夹具。补录前基线 `0c19ceff2fda2771c71b5a345072e46d2e0288d4` 与原开发提交在 `cmd`、`internal`、`tests`、`go.mod`、`go.sum` 上的 Git 差异为 0。后续流程文档提交不触发无关重测。

| 专项 | 平台及工具 | 原始记录（仅本机） |
|---|---|---|
| Windows 人工登记与直接停止 | Windows 10.0.26300.0 / x64，Go 1.27.5，LLVM 23.1.7；独立受限任务、命名管道、临时账本及合成工作区 | `.sovra/f03-t026-win-review-16fbf9806b10/` 的 `result.json`、`source-final-v4.json`、`execution/` 与 `cleanup-completed-manual.json` |
| WSL 同机人工管理 | Ubuntu-24.04 / WSL2，内核 6.6.87.2 / x86_64，Go 1.27.5，gcc 13.3.0；普通用户、ext4 私有 0700 根、Unix 套接字与专属委派 scope | `.sovra/w26583edb8c1c/` 的 `result.md`、`baseline.log`、`final-build.log`、`control.log`、同名前缀 `.exit` 及清理日志 |

Windows 最终夹具 SHA-256 为 `0397d0e2d44e3b772727a3407ea202f85894c2868a848412b3c8ad04a030d85b`；WSL `fixture.go.txt` 为 `31d5416c2a4418b15a4dfb362a7f1997b366d60f3d62dd2774650e9973fbaad2`，最终 race 程序为 `2e784ec1d72dacfe1b326f40bd3d348b5d356c49843b1900c202ba0bb1916ccc`。夹具及原日志留在本机，不加入 Git；仓库只保留本节摘要，不记录人工主体信息、证书、密钥或会话。

WSL 中转 `manifest`、原始对象包及输入归档已按 `cleanup-win.log` 回收；原输入逐字节核对以保留的 `baseline.log`、`final-build.log` 为依据，当前 Git 对象比较用于确认版本仍适用。最终程序也已回收，其摘要来自原构建与清理前核对日志，只有最终夹具继续留存。

### 实际命中、命令和结果

以下均为 2026-12-19 的原执行结果，本次补录没有重跑。Windows 的普通/race 是专用验收程序，不是全量回归；无账号阶段的双端全量继续以[原共同验证](#最终共同验证与提交依据)为准。

| 专项 | 原实际命令要点 | 原退出码 | 命中及通过 | 原耗时 / 跳过 |
|---|---|---:|---|---|
| Windows 普通一轮 | `windows-human.test.exe -test.v -test.run=^TestF03T026WindowsHumanAcceptance$ -test.count=1 -test.parallel=1 -test.timeout=900s` | 0 | 1 顶层 / 7 子例（W1–W7） | 11.753 秒 / 0 |
| Windows race 三轮 | `windows-human-race.test.exe -test.v -test.run=^TestF03T026WindowsHumanAcceptance$ -test.count=3 -test.parallel=1 -test.timeout=900s` | 0 | 3 顶层 / 21 子例 | 108.565 秒 / 0 |
| Windows W2 定向十轮 | 同一最终 race 程序，`-test.run=^TestF03T026WindowsHumanAcceptance$/^W2$ -test.count=10`，其余参数同上 | 0 | 10 顶层 / 10 子例 | 22.643 秒 / 0 |
| WSL 人工管理一次 | 经 `systemd-run --user --scope --collect --property=Delegate=yes` 启动最终 race 程序，`-test.v -test.count=1 -test.run=^TestWSLHumanControl$ -test.timeout=32m` | 0 | 宿主 `TestWSLHumanControl` 及其独立子进程 `TestWSLKeyless` 均通过 | 宿主 47.62 秒，子进程 46.55 秒；外层 `time` 46.835 秒 / 0 |

Windows 完整程序路径、设置、原日志与退出码分别在 `execution/normal-v4.json`、`race-v4.json`、`diagnostic-w2-v4.json`；W2 十轮在完整普通/race 之前执行。WSL 完整隔离环境、对象提取、构建与运行命令见 `commands.txt`，原退出码见 `control.exit`。宿主、子进程与外层时钟按原记录分别保留，不相加为多轮，也不据耗时判断 WSL 墙钟可信。

两端只从本轮已确认的公开指纹登记维护者；WSL 原请求人、受托人及其他主体均为合成对照。人工确认不推定真实 Issue 身份、原对话意图或其他机器已经核准。受限后台拒绝仅针对本轮自建进程，不扩展到任意同账号桌面程序。

| 判据及边界 | 可复用的观察结果 | 范围限制 |
|---|---|---|
| FR-003、SC-008、EX-14：双方身份及当前控制权 | Windows W1/W2 拒绝错误服务、未登记证书、自报身份及本轮受限后台；认证后撤销绑定，服务端拒绝、处理器 0、权威快照不变。WSL 同 UID 受限后台无法读标记、宿主内存或连接套接字，维护者随后可查；认证后撤销绑定分发增量 0。身份仍有效时单独撤回许可，旧请求及同号重投被拒，跨单/跨动作不生效 | 人工绑定、单项许可与执行授权分别核验；不以客户端断开、用户名或自报字段证明拒绝 |
| FR-004、SC-003、AC-21 永久停止一侧 | Windows W3/W5/W6 核满载直接停止、同号三投一决、撤权先到无害文件写入/检查启动 0；先写入保留原事实，重开后停止不复活。WSL 普通名额 2/2、模型未装配，甲三投仅一条持久停止决定；授权撤回、尝试失效、原调用取消，旧尝试新增工作及原调用派发被拒，独立接收进程正对照 1、旧调用 0，乙仍运行且授权有效 | 原工单、尝试、调用及停止号在原日志中关联；零计数仅证明各本地无害接收边界，不证明真实模型、渠道或云端出口 |
| FR-004、SC-003、EX-11：退出事实 | Windows W4 对两项原调用各正常请求一次：一项 Force 0、原 Wait 0；另一项 ACK 后实测至少三秒，再仅强停一次、原 Wait 124，完整成员归零。乙验证阶段未受终止影响。WSL 无密钥启动器预检与后台对照均 ACK 1、原 Wait 0、Force 0、存活 0 | WSL 人工管理本轮不再执行分级强停；双端父先退、正常退出、风险及故障仍复用无账号阶段，不把宿主退出或停止回执当作全边界退出 |
| FR-003/010、SC-008、EX-14：本次暂停和恢复 | WSL 合成原请求人不能永久停止，可恢复本人发起的本次暂停；维护者再暂停后，旧暂停号返回 `stale_pause`，原请求人解除维护者暂停被拒，维护者恢复成功 | 仅排队工单的控制边界，不证明真实工作区复核、人工改动保留或四断点恢复完成 |
| FR-007、SC-008：当前查看权 | WSL 分别核原回执、现状和列表；撤销查看权后披露均为 0。停止前后乙状态及授权单独核对 | 能控制、能查看和能向某受众披露互不替代；不外推真实渠道受众验收 |

### 首错和清理的原记录

Windows `execution/race-v3.json` 原退出 1，三轮中第二轮 W2 在认证后撤销绑定再写帧时出现 `The pipe is being closed`，整个命令未通过。`race-first-error-v3.md` 保留首错及可检验定位；最终临时夹具分别核客户端写/读错误、服务端 `ErrDenied`、处理器 0 和完整快照不变，不再把已撤销连接可写作为必须条件。随后同一最终夹具 W2 十轮和完整普通/race 通过。产品 331 份输入不变，不判定生产缺陷已修复，也不以两轮通过抵消原三轮失败。

WSL 准备阶段的临时目录冲突、两次 archive 得到 CRLF 输入及字节断言失败均发生在密钥生成、登记和业务前，原非零退出保留。另获准的原始 Git 对象提取按对象头、长度、对象号和写入后字节核对，331 份输入一致后才构建最终夹具。中间编译版本未运行；本次补录不执行旧命令或复用原授权。日志中的模块 `downloading` 仅为获准的本地 file 代理复制，未联网。

Windows W7 的绑定撤销、管道关闭、原进程 Wait 和 Job 成员归零由原用例取证。三份本轮临时私钥后来由用户手动删除，`cleanup-completed-manual.json` 于 2026-12-19 15:59:46（+08:00）仅核三条精确路径不存在，未读取内容；手动删除的具体时间未知。`case_results.W7_private_keys_deleted=false` 保留各用例结束时的历史事实，最终清理完成以该单独记录和 `result.json.key_cleanup` 为准。此前自动审批拒绝记录仍保留，拒绝原因未解决；本次没有重查路径或执行清理。

WSL `control.log` 核本轮绑定撤销、独立启动器原 Wait 0；`cleanup-check.log` 核专属 scope inactive、cgroup 消失及套接字 0；`cleanup.log` 和 `cleanup-win.log` 核本轮私有根、临时模块副本、账本、程序、确认材料和中转归档回收。保留的只是脱敏材料及最终夹具，未动既有缓存、历史现场或共享服务。两端实际模型发送、付费 API 和真实渠道发送均为 0，费用为 0；本次文档补录没有新增验收资源。

原无账号阶段的 Windows 符号链接权限跳过、WSL 墙钟和 ML-KEM/TLS race/独立接收进程首错继续按[原共同验证](#最终共同验证与提交依据)保留，不借本次专项宣称修复。

### 原任务状态和剩余范围

EVID:T001 只补齐双端同机人工管理专项的来源、结果和清理记录，当时未委托按全部原判据作全项判定；当前结论见 [A01 记录](#f03t026-a01-全项判定)。F03、完整 AC-21、MVP 仍未验收。真实原对话的身份和意图、原版客户端、模型与订阅费用、真实渠道及其他外部出口、实际云端身份隔离和权限均未在这些专项中验证；WSL 只证明本机 Linux 同机边界。

剩余证据按原任务和实际部署路径取得：F03 保留原控制及进程责任，T025/T027/T028 分别核同会话改令、工作区及恢复、原对话与权限；F02:T040 核逐机客户端准入，F04:T021 核双机传输、单写和掉电。它们不倒列为 F03:T026 的前置，本次也不自动放行。原编号、优先级、判据及依赖不变；没有相应最后接收点证据的真实路径保持禁用，需逐项另获授权。

### EVID:T001 文档验证

本次补录在 Windows（Python 3.13.5）和 WSL（Python 3.12.3）执行 `python -B -X utf8 tools/check_sdd.py`、`python -B -X utf8 -m unittest discover -s tools -v`，WSL 使用 `python3`。两端 SDD 通过、各 21 项仓库工具测试通过，Git 差异检查通过；脱敏材料、实际命中、原退出码、最终夹具、版本关联、链接及原任务未勾选状态的核对通过。文档完成后再核最终暂存差异，实际提交前后按[提交身份约定](../../docs/git-commit-identity.md#日常提交)检查维护者身份。

本次检查日志与证据核对摘要仅留 `.sovra/evid-t001-0c19cef/`，不加入 Git。纯文档变更按[分层验证](../../docs/mvp-delivery.md#分层验证)执行，不重跑 Go 专项、全量或已完成清理，不把本次文档检查记作新增真实验收。

## F03:T026 A01 全项判定

2026-12-19，当前窗口委托 A01，先独立完成文档任务 **EVID:T002**。原任务及直接前置不变：F03:T026 的开发提交为 `1f529dd2e9610222abd2b942a1feee83d130ec2d`，人工管理补录为 EVID:T001 / `9c65867a6f56043ed4894e34c8c0626e8f080e76`，仅 F03:T049、F01:T029 为直接前置且均已完成。本次按[完成条件](../../docs/mvp-delivery.md#f03t026-完成条件)、SC-003/SC-008 与 EX-11/EX-14 核定全项，复用已获准的历史证据；没有重新登记、运行专项、清理或实际接入。

本轮基线 `e1b8f0243327fdb04bd89c2950d91da4aa74a659` 与原开发提交的 Git 差异仅八份流程及证据文档，代码、测试、迁移和模块输入没有变化。B02/B04/B05/B06/B08 的原记录用于定位输入与观察点，最终代码结果同时由[双端 final26 普通/race 全量](#最终共同验证与提交依据)覆盖；不将不同旧源码的回归拼作当前验证。Windows、WSL 人工专项输入与原提交的关联继续以[补录中的原始核对](#版本平台和证据出处)为准。

| 原判据 | 两入口与双平台适用证据 | 判定与限制 |
|---|---|---|
| 人工控制与自动执行隔离 | [双端人工管理](#f03t026-双端人工管理专项补录)：Windows W1/W2 核错误服务、未登记证书、自报身份及受限后台拒绝；撤销绑定后处理器 0、快照不变。WSL 同 UID 受限后台不能读材料、宿主内存或接入套接字，维护者随后可查；撤销后分发增量 0，乙保持独立 | 通过。实际人工确认限原专项维护者，WSL 请求人/受托人为合成对照；自建受限后台的结果不外推任意桌面程序或真实对话身份 |
| 两入口按当前权限决定 | [B02](#b02-按权限停止整单并核实退出)、[B04](#b04-暂停人工修改与重启)分别核默认、单项、跨单/动作、排队撤权与旧暂停。[T045](#t045-含糊停止与有效回答)的双端 17 组生产契约包含 `resume-once`、`stale-answer`、`cannot-take-ownership`、`pause-only-delegate`；[B08](#b08-本机控制)的 `TestB08CtlHistory` 核直接入口历史恢复、新暂停与查看权。双端 `TestF03T026Identity` 核两入口旧许可拒绝；WSL 人工专项另核本人恢复一次、不能解除维护者暂停、旧号 `stale_pause` 与维护者恢复 | 通过。越权、身份不明、自动输入、撤权后排队及过期恢复不改变状态，决定可追溯；费用与范围不扩大。控制规则保留合成身份、事件及费用标记，不代替 F03:T028 的真实原对话 |
| 分级退出与无关任务保护 | [双端系统边界](#六组专项与风险复验)：`ProcessExit` 两入口各请求两项正常退出；宽限内 Force 0，期满仅仍安全独占的一项 Force 1，无关任务继续。`ExitSafety` 分别核原父 Wait 0 与后代仍活、整组退出、旧代次、风险变化及真实非零退出。`TestTerminateSafety` 等受控反例核共享/高风险/归属不明/离线零强停。Windows 人工 W4 另核正常原 Wait 0、ACK 后至少三秒、一次强停、原 Wait 124 及成员归零 | 通过。真实进程退出与请求/回执分开，危险目标仅用拒绝反例。WSL 人工专项不再强停，复用原双端实际进程取证；不外推真实客户端或云端设备 |
| 真实临时写入与撤权先后 | 同次 `StopFailures`、`Boundaries`、`Replay` 核两入口、锁/提交故障、三出口、各 24 排列及三投/重开；撤权先提交时真实临时文件替换和独立实收增量 0，先收保留原事实，未知只核原键且不复活。[B08 屏障](#b08-撤权与三个出口)补最终核权前后顺序；[T047 混合指令](#f03t047-重开评审与人工追问)并发重投/重启后甲只停止一次，乙获准至多一张新单、被拒零张 | 通过。文件与非去重独立接收进程是实际无害测试对象；模型、渠道及预算仍为合成对照。原先排队未提交的停止不冒称撤权生效，先收事实不抹除，未知不换键重发 |

以上覆盖原任务在获准可丢弃 Windows 与本机 Linux 环境承担的全部判据，所需原开发提交齐备；T026 全项通过，按[跨阶段验收](../../docs/mvp-delivery.md#跨阶段验收)随本次独立文档记录勾选原项。此前“全项未勾选”保留为原提交时点的状态，原失败、跳过与清理事实不改写。

真实 Issue 来源归 F01:T012、原对话身份与意图归 F03:T028、逐机客户端归 F02:T040、同会话改令归 F03:T025、双机传输与单写归 F04:T021、工作区和回执恢复归 F03:T027，均不倒列为 T026 前置。T026 全项通过不自动授权这些操作；未验出口保持关闭，实际部署入口在开放前仍由 F03 逐项核控制和进程边界。WSL 不证明自有云权限，F03、完整 AC-21 与 MVP 另判。

本次文档检查按[分层验证](../../docs/mvp-delivery.md#分层验证)在 Windows（Python 3.13.5）与 WSL（Python 3.12.3）使用同一最终文档，执行 `tools/check_sdd.py`、`-m unittest discover -s tools -v`、链接/编号/证据映射检查、`git diff --check` 与 `git diff --cached --check`；WSL 用 `python3`。两端 SDD 通过、各 21 项工具测试通过且无跳过，四类判据、16 处新增链接、49 个原任务编号及仅 T026 状态变化的核对通过，Git 检查退出 0。实际命令、耗时、原退出码及结果仅留 `.sovra/evid-t002-e1b8f02/` 的分平台初检和最终记录；Git 行尾转换提示不计为失败，双端文档字节摘要另核一致。提交前后检查 `tools/check_commit_identity.py` 及 `--commit HEAD`，只作一个 EVID:T002 中文本地提交。没有新增 Go 回归、真实执行或清理，不把文档检查记作新验收运行。原 Windows 符号链接权限跳过、WSL 墙钟与 ML-KEM/TLS/race/独立接收进程首错及再次触发时的诊断要求继续保留，未宣称修复。
