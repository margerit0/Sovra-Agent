# F04 验证指南：合盖、接续与重连

[规格](spec.md) · [计划](plan.md) · [研究证据](research.md) · [Runner 契约](contracts/runner.md)

从仓库根目录运行以下检查。规格和存储试验用 Python 3.11+，独立的回环试验用 PowerShell 7.2+。文末的 [B10 隔离验证](#b10-隔离验证)使用 Go 1.27.x。全程使用合成数据，双机部署尚待验收。

## 现在可以复现

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/004-local-cloud-continuity').Path
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --require-tasks --include-tasks --json
python -B -X utf8 tools/check_sdd.py
```

预期：当前目录为 F04，可发现研究、数据模型、契约、任务与本指南；全局 4 份规格，追踪结果 `OK`。下面只验证样例结构、重复输入与已写预期，不执行真实调度：

```powershell
@'
import json, re
from pathlib import Path
folder = Path('specs/004-local-cloud-continuity')
rows = json.loads((folder/'contracts/handoff-cases.json').read_text('utf-8'))
by_id = {row['id']: row for row in rows}
assert len(rows) == len(by_id) == 12
for row in rows:
    times = [t for t, _ in row['events']]
    assert times == sorted(times) and times[0] == 0
    assert row['expect']['holder'] in (None, 'local', 'cloud')
    assert (row['expect']['handoff_at'] is not None) == (row['expect']['holder'] == 'cloud')
for name, when in {'sleep':0, 'voluntary':0, 'sustained':30, 'custom-sustained':10,
                   'notice-during-grace':4, 'deadline-first':30}.items():
    assert by_id[name]['expect']['handoff_at'] == when
for name in ['brief', 'custom-brief', 'reconnect-first', 'stale-notice']:
    assert by_id[name]['expect']['holder'] == 'local'
for name in ['pause', 'stop']:
    assert by_id[name]['expect']['holder'] is None
contract = (folder/'contracts/runner.md').read_text('utf-8')
examples = [json.loads(x) for x in re.findall(r'```json\n(.*?)\n```', contract, re.S)]
assert [x['type'] for x in examples] == ['offline_notice', 'request_tool', 'recorded']
_, request, receipt = examples
assert receipt['body']['ref_id'] == request['id'] != receipt['id']
for key in ('v', 'device_id', 'generation'):
    assert request[key] == receipt[key]
for key in ('ticket_id', 'operation_id', 'call_id'):
    assert request['body'][key] == receipt['body'][key]
print('12 timing fixtures, 3 message examples, receipt correlation: OK')
'@ | python -B -X utf8 -
```

## 旧的到期查询不能直接派工

以下为两条独立连接的确定性顺序试验。没有实现计时器、传输或控制器。甲先读到到期候选，乙提交变更，甲再以当前条件登记交接意图；再次投递旧请求不能重复登记。

```powershell
@'
from contextlib import closing
from pathlib import Path
import sqlite3, tempfile
with tempfile.TemporaryDirectory() as d:
    path = Path(d)/'control.sqlite'
    with closing(sqlite3.connect(path)) as a, closing(sqlite3.connect(path)) as b:
        a.executescript("""CREATE TABLE ticket(id TEXT PRIMARY KEY,epoch INT,loss TEXT,due INT,active INT,holder TEXT);
                           CREATE TABLE intent(ticket TEXT,epoch INT,UNIQUE(ticket,epoch));""")
        claim = """UPDATE ticket SET epoch=epoch+1,holder='cloud',loss=NULL
                   WHERE id='A' AND epoch=8 AND loss='L1' AND due<=30 AND active=1 AND holder='local'
                   RETURNING epoch"""
        changes = ['SELECT 1', 'UPDATE ticket SET loss=NULL', 'UPDATE ticket SET active=0,epoch=epoch+1',
                   "UPDATE ticket SET loss='L2',due=60", "UPDATE ticket SET epoch=9,holder='cloud',loss=NULL"]
        counts = []
        for change in changes:
            with a:
                a.execute('DELETE FROM intent')
                a.execute("INSERT OR REPLACE INTO ticket VALUES('A',8,'L1',30,1,'local')")
            assert a.execute('SELECT epoch FROM ticket WHERE active=1 AND due<=30').fetchall() == [(8,)]
            with b:
                b.execute(change)
            with a:
                a.execute('BEGIN IMMEDIATE')
                won = a.execute(claim).fetchall()
                a.executemany("INSERT INTO intent VALUES('A',?)", won)
            with b:
                assert not b.execute(claim).fetchall()
            counts.append(b.execute('SELECT count(*) FROM intent').fetchone()[0])
        assert counts == [1,0,0,0,0]
        with b:
            b.execute("UPDATE ticket SET holder='local',loss='L1',epoch=8,due=30,active=1")
            b.execute('DELETE FROM intent')
        a.execute('BEGIN IMMEDIATE')
        assert a.execute(claim).fetchall() == [(9,)]
        a.execute("INSERT INTO intent VALUES('A',9)")
        a.rollback()
        assert b.execute('SELECT epoch,loss FROM ticket').fetchone() == (8,'L1')
        assert b.execute('SELECT count(*) FROM intent').fetchone() == (0,)
        print(sqlite3.sqlite_version, counts, 'rollback OK')
'@ | python -B -X utf8 -
```

预期：`[1, 0, 0, 0, 0] rollback OK`，依次为正常到期、重连、撤权、新失联、另一方已完成交接。示例使用 SQLite 3.35+ 的 `RETURNING`。只证明这一个条件提交假设，不能推出网络分区时真实执行端不会收到错误指令。

## 历史查询期间停止工单

[ADR 002](../../docs/adr/002-storage.md) 的隔离试验只使用临时库与本次创建的子进程。在仓库根目录运行，优先用内嵌 SQLite 3.51.3 或更新修复版的 Python。

```powershell
python -B -X utf8 spikes/sqlite_stop/test_stop.py -v
```

- `test_locks` 对三组日志和同步配置，分别测试无占锁、历史读未结束和已有写事务。每种组合重复 10 次。保持读事务时，预期 DELETE 提交遇忙、WAL 成功。已有写事务时三种配置都应在开始写入时遇忙。释放事务再读、关闭后重开，核对状态及旧代次能否登记。
- `test_process_exit` 在 WAL + FULL 下分别于提交前、提交后直接退出写进程。重新打开库，预期前者仍有原授权和待办，后者已撤权且无待办。

**实测**。Windows 上 SQLite 3.53.1 和 3.49.1 各完成 90 次锁试验、2 次进程中断，两项测试均为 `OK`。详见[逐组结果](research.md#停止与历史查询竞争)。3.49.1 仅供离线对照。试验不测停止响应时限、实际掉电、目标 Go 驱动、PostgreSQL 性能或远端命令是否退出。

## 大块输出期间发送停止通知

```powershell
pwsh -NoProfile -File spikes/runner_transport/test_backpressure.ps1
```

[ADR 003](../../docs/adr/003-runner-transport.md) 试验只监听 `127.0.0.1` 临时端口，需要允许本机回环。分别让 Runner 上传日志或下载差异，接收端先不读正文。发送一条 4 MiB 合成消息，或依次发送独立的 64 KiB 消息（合计最多 4 MiB），直到一次发送等待 100 毫秒后仍未完成。这段等待只用来确认试验条件，不是停止的响应时限。

停止标记总是由 Engine 发往 Runner，回执反向发送。共用连接时只在写者空闲的方向发送标记；分开时必须在正文发送仍未完成时完成停止往返。随后排空已开始的消息，逐条核对边界与字节数，补发共用连接上尚未发送的标记。没有复现受阻、字节数不符或单轮超过 10 秒均判失败。

**实测：8 组各 10 轮，全部通过。** 每组输出 `10 trials OK`。`messages` 记录开始发送了多少条正文消息，本机 4 MiB 组为 `1..1`、64 KiB 组为 `2..2`；不要求其他主机与本机条数相同。见[环境、逐项结果与解释](research.md#控制消息与大块输出)。

这里的停止与回执均为传输标记。测试没有执行工单或持久化回执。两条连接都使用 WebSocket 帧，生产的 WSS 与独立 HTTPS 仍需按下列条件联验。

### Go 通信实现的待验项

- 直连和经 TLS 透传代理分别建立双向认证的 WSS 和独立 HTTPS 连接。逐项测试未配对设备、证书轮换、撤销当前设备、TLS 会话恢复、重定向和伪造身份。未获准时，新增派工与正文读取均为零。主版本不兼容的新注册不得挤掉有效连接。
- 断开正文连接但保持控制在线，不触发换机；反过来保留正文连接而断开控制，旧许可不得继续传输。重新注册后送入旧代次的关闭通知、回执和传输引用，不影响新连接。正文截断、摘要不符或证据过期时不可读，重复确认只有一条有效记录。
- 对完整 JSON 消息测试 65,535、65,536、65,537 字节，含多字节字符和分片。前两组合法消息可处理，最后一组、重复键及未知动作不得派工。限速并暂停大文件上传和下载，填满普通队列，核对控制仍能独立处理，分别记录本地撤权、送达、登记和退出时刻。
- 在执行端已启动测试、回执未写回时断线。按[契约](contracts/runner.md#重连后核对原调用)重连三次，改传输消息标识、复用原操作标识，再注入同键异文。原命令启动总计一次，冲突隔离，未知状态不重发。另测断线期间取消、暂停、永久停止和证据到期。

## Windows 与 WSL2 主测试方案

2026-12-20，用户确认后续以 Windows 与本地 WSL2 为主要测试拓扑。本节是执行计划，尚无新实测结果。使用真实 Windows/Linux 进程、真实连接及隔离临时工作区逐项留证；合成模型和渠道仍标为合成对照，原版客户端与真实订阅另按 [F02 准入计划](../002-provider-subscription/quickstart.md#windows-与-wsl2-后续真实准入计划)验证。

### 拓扑与准备

云端模式的受测 Engine 和获准 Router/Worker 放在 WSL2，Windows Runner 保有绑定工作区与原操作记录。两个受测端分别登记身份、连接代次和证书；只有一个活动 Engine 与权威账本，持久目录各自独立。WSL2 的代码、账本与证据使用 Linux 文件系统内的专用目录；Windows 挂载、互操作和客户端出口逐项核验，WSL2 不借共享目录直接操作原工作区或继承 Windows 凭据。全本地模式另在各自环境运行。

先核 WSL2、发行版、内核、源码版本及双方权限，再为本项确定可丢弃工作区、两个对照目录、独立收件端、受测进程和两条链路。实际运行、客户端、账号核验、故障注入和清理仍按 [A01 授权规则](../../docs/mvp-delivery.md#同一窗口内推进)逐项准备与申请；方案确认不代替执行授权。

### 故障与通过证据

| 场景 | 注入对象与方式 | 应观察的结果及证据边界 |
|---|---|---|
| 意外失联 | 在指定 Windows Runner 与 WSL2 Engine 的既有控制、正文链路注入断开及静默丢包；保留 WSL2 和所需外部通道。另验仅正文或仅控制故障。 | 以 Engine 确认失联为计时起点。默认 29 秒内恢复无新增交接，持续至 30 秒且条件齐备只交接一次；配置为 10 秒时验 9/10 秒。仅正文故障不触发换机，旧代次无效，三次重连不重放。 |
| 已通知离线 | 由当前受信 Runner 发出合法离线通知，确认原接收事实后断链或暂停受测进程。 | 旧尝试先失效，重核授权、登录与名额，额外等待为 0。通知丢失按意外失联处理；此项只证明收到通知后的逻辑，真实 Windows 休眠事件产生与送达另验。 |
| 旧进程存活及停止恢复 | 先保留断链后的原进程，核冲突保护；另对明确独占的受测进程分别暂停、终止和重启。 | 断链不假定原进程退出。核两端单写、控制与实际退出顺序、原调用记录及迟到结果，未知不重发；进程号、标记或停止请求均不单独证明退出或通过。 |
| 存储与虚拟设备中断 | 对获准的可丢弃虚拟设备或专用存储层，在原记录写入断点注入中断，并明确是否模拟未同步写入丢失、重排或部分写入。 | 重启后核已确认记录、原操作、账本恢复、旧备份与单写。仅终止进程或停止虚拟设备时，按实际效果记为对应中断恢复；未证明存储故障语义时不宣称完整掉电恢复。 |

网络故障、进程故障与存储故障分别取证。参考 [Microsoft 故障类型](https://learn.microsoft.com/en-us/azure/chaos-studio/chaos-studio-fault-library)及 [SQLite 崩溃测试](https://sqlite.org/testing.html#crash_testing)；这些资料说明注入方式，不能代替本项目的实测记录。故障作用范围只包含当项获准对象，不影响非目标任务或共享资源。

### 结果记录与剩余验收

每份记录关联任务、完整源码版本、Windows/WSL2 环境、角色和设备身份、连接代次、原工单及操作、准确注入对象、失联原因、Engine 判定与期限、控制/实收/退出顺序、恢复次数、原文件和持久记录，以及未覆盖的范围。按实际故障语义分别记录通过、失败与未验，不能仅凭“连接已断”判定进程停止或掉电恢复。

Windows 与 WSL2 的同机实测可证明上述运行与故障条件。真实 Windows 休眠事件链、独立自有云部署的权限及实际运行结果仍按原产品目标单列；已通知离线或同机角色运行不代替这些证据。保留 F02:T040、F04:T021–T024 的原前置、全部判据及未完成状态，只有相应任务的全部适用证据齐备后才勾选。已有专项和历史记录保持，不因选择新拓扑重复核销或宣称新方案已执行。

## 产品接入后才能验收

按[主测试方案](#windows-与-wsl2-主测试方案)先指定 Windows/WSL2 受测端、可丢弃测试仓库、两个对照目录、受众及获准的订阅路径；独立部署另指定自有云主机。分开授权账号核验、模型调用、写入与发布；未获准时不执行。仅在受控设备和隔离的工作区测试，禁止以真实个人仓库或共享服务作为故障注入对象。

| 步骤与目标 | 注入方式 | 通过所需证据 |
|---|---|---|
| 1 · SC-001、002 | 按主测试方案分别注入全本地不可用、已通知离线及意外断链；另测无接单路径、仅缺执行者。交接样例分别套用到两个角色，真实休眠事件链另列证据。 | 有效通知无额外等待；短断线不换机。旧评估迟到仅一个决定生效，未获准时不启动。 |
| 2 · SC-003、004 | 本机保留会改变登录测试结果的未提交修改，另备干净副本和未授权同名目录。接单与执行各选两款客户端，组合逐项记录。 | 本机只提供工具时也可用；合盖期间能分析已有日志，登录验证等待。上线后只在原工作区执行一次。订阅归属证据同 [F02](../002-provider-subscription/quickstart.md)，两端各 4 组，不用 API 补缺口。 |
| 3 · SC-005 | 合成密钥标记、配置切换、人工编辑、撤销证据读取权；以可控时间分别跨过 7、14、30 天，并手动提前清理。 | 未授权正文不落盘；已清理正文拒读，实际文件清除另验，恢复备份不复活；无关记录和用户已取回补丁保留。 |
| 4 · SC-006、007 | 真实写入前先用无害、可计数的最终接收端。分别在排队后、最后核权后及收到操作但未回执时断线，穿插重连、停止和手动切回。 | 按 [F03](../003-task-control-recovery/quickstart.md) 核对原调用及子任务。若撤权先于最终交付但动作仍启动，立即阻断此路径；结果未知则不重复派发、不解除写保护。 |
| 5 · SC-008 | 单独授权后，在测试仓库检查已创建、可证未创建、状态未知的 PR，加入查询暂时不可见和重复通知。 | 以仓库实际对象及原对话收件数为准。无确证不重发；不能把一次空查询当成可安全重试。 |

证据记录至少区分：设备代号、角色、连接代次、首次失联时间、原因、期限、工单、尝试和推进代次、原操作、当前指令、工作区版本、控制与实际接收顺序、结果及缺口。仅保留脱敏引用，不提交个人账号、原始日志或会话目录。

**当前记录 · 2026-12-12**：规格检查、样例静态检查、单机 SQLite 顺序、回滚、锁竞争和进程中断试验、WebSocket 本机回环试验已运行。Go 驱动、双机部署、真实网络、官方客户端、第三方管理器、订阅用量和实际写入均未据此验收。

## Go 生产验证入口

[生产任务](tasks.md#go-生产任务) T001–T020：先在本机用临时信任、独立收件端和受控回环连接验证消息及故障顺序。T021–T024 分别记录真实平台、双机角色、重连清理和 PR，PR 另行授权。

按[分层验证](../../docs/mvp-delivery.md#分层验证)执行。逐项在 Windows 与 WSL 实测反例、定向回归和相关风险，核对实际接收数与状态顺序。批末集中记录同一版本的双端全量结果，各项分别列出证据与缺口。默认套件不得依赖真实账号、业务仓库或外部渠道。每项联验分别追加日期、平台与版本、授权范围、命令或操作、预期、实际、脱敏引用和未覆盖项；没有证据时保持未通过。

## B10 隔离验证

### T001 消息边界

```text
go test -race -count=1 -v -run '^TestB10Envelope$|^TestOriginalCall' ./tests/contract
```

旧路径用普通 JSON 映射时，后一个合法动作会覆盖前一个未知动作，两种歧义都被放行。新入口先核字段集，再核值、动作和方向。三份契约样例通过。含汉字的分片流与 gzip 解压流分别累计 65535、65536、65537 字节，前两者通过，超限、截断、非法 UTF-8、重复键、大小写歧义及未知动作均拒绝。校验通过不授予执行权。

### T002 设备信任

```text
go test -race -count=1 -v -run '^TestB10Trust$|Migration|^TestGitHubLegacy' ./internal/protocol ./internal/store ./internal/engine ./tests/integration
```

仅验证证书链时，未配对设备在两个入口各送达一次。现在由受信宿主显式配对，控制及正文各自握手。未配对、服务名或指纹错误、伪造转发头均未送达，重定向目标实收为零。保持两路响应在途，实际观察 TLS 会话恢复，换钥和撤销后两路都中断，旧证书不能重用。此处用两个 HTTPS 路径测试握手和中断，不涉及正文授权或发布。

旧库测试需移除新增的设备对象再还原旧版本号。保留版本、原数据与回滚断言，生产迁移仍拒绝同名表冲突。

### T003 注册和连接换代

```text
go test -race -count=1 -v -run '^TestB10' ./...
```

仅做双向认证时，同一设备的两条控制流可以同时保持。使用临时证书和回环 WSS 后，两端各通过 5 个顶层用例、6 个子例。六次成功注册均由独立 SQLite 连接核对。只允许零代次注册，角色与工作区取交集。错误版本、错误身份及注入注册写入失败均未替换旧连接。换代后旧连接断开，旧关闭和旧代次消息无效。下行重复注册、错设备与错代次均拒绝。实际发送 65536 字节消息成功，独立掩码分片用例另核跨帧累计上限。WSS 没有协商压缩。

同方向重投只取原回执，同键异文隔离留痕。下行工具请求由测试在服务端登记，上行回执经 WSS 实收，双向同号分别去重。错误业务键拒绝，重复回执后下一条消息只收到自己的回执。工具、分派和输入记录均为零。注入回执写入失败后对端未收到回执，原消息也未落库。重开账本可查已提交回执。未接入远程执行器、断线仲裁、正文许可、反向代理或真实云机。

### 批末回归

2026-12-16，Go 1.27.5，同一份源码在 Windows 与 WSL Linux 通过 [分层验证](../../docs/mvp-delivery.md#分层验证)。普通和竞态全量每轮 Windows 501 个顶层用例，WSL 500 个，两端各 853 个子例。Windows 额外覆盖共享冲突句柄，符号链接子例因权限跳过，WSL 实跑通过。模块、vet、gofmt、SDD、仓库工具及五套 Python 实验均通过。PowerShell 回环试验仅在 Windows 运行，共 80 轮。双端另核 12 组静态样例和 SQLite 顺序，接续决策仍待实现。

首轮全量发现旧库样本保留新增表，11 个顶层用例升级失败。修正测试建库顺序后，迁移与 B10 专项两端各 21 个顶层用例、10 个子例通过，再冻结并重跑全量。Windows 竞态集成包首次达到 900 秒总时限，剩余用量用例单独复验通过。双端以 2400 秒包级上限错峰跑完整竞态套件，业务时限不变。本机记录见 `.sovra/b10/` 的 `first-error.md`、两平台的 `fixtures3` 和 `fullB10v2-*`。以上均为隔离证据。

## B11 隔离验证

### T004 唤醒补收与控制连接

用 `TestB11Wake` 在评论第二页注入 503。原路径只返回渠道错误，唤醒入口现在说明补收缺口，恢复后三次轮询仍只有三条不同输入。`TestB11Presence` 对照正文连接与超时心跳，核主动离线先停领、通知丢失按意外失联，网络中断随机退避上限 30 秒，认证与版本错误不重试。双端证据为 `red4b`、`green4` 和最终旅程 `fullB11-journey`。

### T005 按角色仲裁

原库关闭连接后查不到第一次失联期限。用 `TestB11Loss` 读取 [12 组时序](contracts/handoff-cases.json)，Router 10 例、Worker 12 例。核休眠和主动离线立即到期，默认第 29/30 秒、配置后第 9/10 秒、通知提前、重复、同刻两序、旧通知、暂停和停止。契约层以云端条件齐备为前提，到期只登记等待分配。双端证据为 `red5b`、`green5` 和 `resumeMigration`，含旧库升级与失败回滚。

### T006 交接和恢复

旧入口在仅握手且期限已到时仍接受原判断。用 `TestB11OldDecision` 验两种合成客户端、缺 Router 保留原事件、三投一单一确认。`TestB11Worker` 复核原配置、目标许可、名额、可信时间和重启读取的原期限，缺 Worker 保留原单。三路并发只产生一个新尝试。`TestB11Atomic` 在插入待发时中断，检查旧尝试、接续决定和待发整笔回滚。另验撤权及两角色重连顺序。双端证据为 `red6`、`fix6`、`risk6`、`final6`、`risk7`。时钟可信度和已同步会话由受信 Engine 提供。仅验证指定订阅候选的隔离交接，额外计费候选保持等待，未开启真实发送。

### T007 等待本机与独立分析

原路径在设备失联时仍可领取且占用普通名额。`TestB11WaitDevice` 用两种合成客户端核甲单的追问、片段、失败日志和 v1 来源。历史答复标明 v1 失败，待办单独列出 v2 未验证。撤销访问后拒读，仍有独立追问时不能释放名额。仅余设备步骤时甲释放普通名额，乙能运行。原设备恢复后仍核名额和版本，三次领取仅一次进入受控收件端，v2 结果只在甲可查。双端证据为 `red7`、`fix7b`、`risk7`。这里只验原设备的隔离领取与结果回填，未实现远程工具执行、持久正文传输或工作区迁移。

### B11 共同回归

在 Windows 和 WSL 的独立测试根使用 Go 1.27.5，关闭在线模块下载。下列命令在仓库根运行，Go 测试附加 `-v -timeout=2400s`，Windows 用 `-p 2`，WSL 用 `-p 3`，竞态全量错峰。包级上限不改变业务期限。

```text
go mod verify
go test -race -count=1 -run '^TestB11' ./...
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
gofmt -l cmd internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

两端旅程各 9 个顶层、28 个子例。普通和竞态全量每轮 Windows/WSL 分别为 510/509 个顶层，各 881 个子例。Windows 特有共享冲突测试，符号链接子例在 Windows 因权限跳过、WSL 通过。仓库工具 8 项以及 `spikes/` 下 issue_to_result、provider_subscription、task_control_recovery、client_protocol、sqlite_stop 五套实验共 116 项通过。另核本页的时序和 SQLite 顺序，Windows 复验回环背压 80 轮，WSL 无原生 pwsh。

本机证据根为 `.sovra/b11/`。两端 `fullB11-src.json` 记录 250 个源码与依赖文件，规范化摘要为 `50dc2e264675ac7bcf7c20283186ebaf43eefc45c952df5f8bdb06bbbab6dd47`。`audit.json` 汇总命令、返回码和时钟采样。首次格式检查发现历史迁移夹具使用 CRLF。用 gofmt 统一为 LF 后，两端 `fullB11-format-lf` 通过。修正前后的 Git 对象和规范化源码摘要相同，沿用同一源码的全量结果，并补跑迁移竞态测试。详见 `first-error.md` 和 `eol.json`。上述结论只适用于隔离测试，未验真实云机、客户端、费用或渠道。

## B12 角色位置与原工作区

### F04:T008 逐角色选址

2026-12-17，US-019，FR-001、FR-004。运行 `go test -race -count=1 -run '^TestB12(TrackGuards|Placement|LocalOnly)' ./tests/integration`。证据在本机 `.sovra/b12/` 的 windows、linux 子目录。

旧登记入口在观测指向新默认配置、借用别机登录、额度耗尽、候选额外计费时都写入了角色记录。改选中的请求原来就会拒绝。双端 `red8` 保存这组对照。修正后四类请求均未登记，改选仍被拦截。两端 `green8` 联验 F02 双向协议替身、改选和 B11 接续，`risk8` 另验两角色接续后重连、撤权和三路争用。

用已固定的 F02 配置分别选择两角色。新会话默认优先本机，显式云端优先和两种分机安排均可识别。两类合成客户端在四组云端搭配中各登记独立会话，本机工具无需登录，模型发送记录为零。已登记的有效会话重连后仍在原设备，额度不足时保留等待原因。目标观测、可用名额、许可和时间来自受信宿主，跨机只接受已核实的订阅候选。选址不授予发送或写入权限。

### F04:T009 原设备写入

US-019、US-020，FR-005、FR-006。运行 `go test -race -count=1 -run '^TestB12|^TestWorkspace|^TestReview|Migration' ./internal/runner ./internal/store ./tests/integration`。双端 `red9` 中，原入口能识别同名副本、干净检出和再次改动，但移动目录重绑、连接身份丢失、换代或断线时仍会写入。第二台设备声明同一工作区时也没有迁移拒绝入口。

`green9`、`risk9`、`joint9` 复查真实临时 Git 文件、账本及迁移。三次并发续权只有一次生效，旧代次与未带绑定的编辑均失败。同文件的独立修改保留，目标冲突、依赖矛盾或不明、再次人工修改、移动和替换目录均未覆盖文件。明确拒绝迁移，无法通过再次首绑改换设备。撤销设备后重开仍能核对原记录，不能复活权限。034 升级未凭空授予设备写权，注入冲突保留旧版本和原绑定。

`TestB12CloudAndOriginalWriter` 在同一账本登记两个云端角色，在原设备的隔离仓库执行一次本地编辑，人工字段保留，写代次由 1 变为 2。覆盖范围沿用 F01 根级 JSON 和 F03 的可选只读依赖。首次绑定由受信宿主指定已授权目录和设备。替换前核对身份、内容、权限与代次，不能保证与不遵守该协议的外部编辑器跨进程原子互斥。结果未知时保持阻断。

### B12 双端共同回归

Go 1.27.5，Windows 用 `-p 2`，WSL 用 `-p 3`，Go 测试均加 `-v -timeout=2400s`。两端临时目录独立，竞态全量错峰执行。

```text
go mod verify
go test -race -count=1 -run '^TestB12' ./...
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
gofmt -l cmd internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

两端 B12 旅程各通过 10 个顶层用例、35 个子例。普通和竞态全量每轮 Windows 520 个顶层用例、WSL 519 个，各 916 个子例。Windows 特有共享冲突测试，符号链接子例因权限跳过，WSL 实跑通过。仓库工具 8 项以及 `spikes/` 下 issue_to_result、provider_subscription、task_control_recovery、client_protocol、sqlite_stop 五套实验共 116 项通过。另验时序、消息样例和 SQLite 顺序，Windows 复验回环背压 80 轮，WSL 无原生 pwsh。

本机证据见 `.sovra/b12/` 的 `audit.json`、`eol.json` 和两端 `fullB12-*`。冻结的 259 个源码与依赖文件摘要为 `99fc124f9b42814b0003062ee142814ef7614ec4693666a2ad387b0ec1c47f52`，结束时一致。冻结前 16 个历史 SQL 仅统一换行，逐字节符合 Git 原始对象。专项和全量采样中 WSL 墙钟有回拨，双端单调时钟未回退。未验证真实订阅、云主机、双机执行、正文传输、费用或外部渠道，AC-02、AC-05 和 MVP 仍待真实验收。

## B13 受限正文与证据清理

### F04:T010 独立传输与一次发布

2026-12-17，Windows 与 WSL，Go 1.27.5。复现用 `go test -race -count=1 -run '^Test(B13Transfer|B10|B12Writer)' ./internal/store ./internal/protocol ./tests/contract`。本机证据位于 `.sovra/b13/` 两个平台子目录，命令和退出码见同名 JSON。

`red10` 的对照仅用原设备握手和测试接收端，七种异常仍送达。新入口核完整许可指纹，单个处理器最多两条并发正文，每条上限 4 MiB，每 16 KiB 至少等待 8 毫秒。三路并发上传只接收一次，三次确认不重发。双端 `green10b`、`risk10b` 包括旧代、断控制、改向、改版本、短包、错误摘要、失效、半途撤权及迁移。中途撤权补记本地读写进度，已进入套接字的字节不能撤回，提交至内存接收之间崩溃仍需核对。

`green10` 先修正测试漏引包。`risk10` 在 WSL 出现短许可签发被拒，同轮见墙钟回拨。用握手基线与单调时长计算测试期限，加回拨用例并记录双钟，生产校验保持拒绝过期。未认定宿主时钟已修复。

### F04:T011 按单保存和逐次授权

运行 `go test -race -count=1 -run '^Test(B13|Handoff|B11WaitDevice|StopWithdraw)' ./tests/integration ./internal/store ./tests/contract ./internal/engine`。首次磁盘遍历遇到 Windows 互斥文件锁，`red11b` 排除该锁，核对正文文件、主库及日志。原服务许可不区分必要片段和受众，也没有云端持久正文。原有敏感标记及间接来源撤权过滤有效。

`green11`、`risk11` 以临时证书上传，按单核对四类文件。明示必要且获准才发送，复用交接层的敏感片段过滤。测试另注入未获留存许可的内容和模拟密钥，均未持久保存。来源、工单、版本、目标角色及服务、范围或受众不符均拒绝。间接来源撤权后旧引用及先前发放的下载均不可用，普通交接不能从云端引用派生可绕过核权的摘要。依赖缺口与独立步骤另由 F02 交接和 B11 等待用例覆盖。分类和完整来源清单依赖受信接入端，当前仅验合成数据，重启后须重新建立当前许可。

### F04:T015 到期与提前清理

运行 `go test -race -count=1 -run '^Test(B13Retention|Restore|B06Reopen$|StopWithdraw|.*Migration)' ./internal/store ./internal/engine ./tests/integration`。首次用只读检查连接注入结单失败，改用临时库独立写连接。`red15b` 确认旧实现不计时，到期仍可读，删除故障未先失效，旧副本缺逐项清理记录。`redpolicy` 另确认初版不能追溯采用的规则。`policy15` 核项目 7 天覆盖全局 14 天、仅全局 14 天和默认 30 天。用 SQLite 结束时间核毫秒差和修订，再在临时库平移期限，未修改宿主时钟。

`green15`、`joint15` 核正常结单、永久停止、暂停、等待、受阻、重开、提前清理、文件占位故障、三路重试和恢复。永久停止立即撤执行权，保留期不授予继续执行的权限。活动账本启动及每分钟检查，读取和下载也核期限。运行期间墙钟和单调推算任一先到即拒读，两者均到才执行自动删除。维护者可以提前清理已结束的指定单。删除失败保持不可读，其他单、原工作区和 F01 合成修复的实际补丁、验证结论仍保留。旧快照默认无正文，恢复库保持隔离。旧库缺少结束时间时拒读待核实。

`risk15` 发现云端清理状态误拒原补丁清理证明，已按种类分开。`risk15b` 联验原恢复、停止、重开和双路传输。`red10bytes` 另复现中途撤销后最后一块漏记，补记后核实本地已写 16384 字节且未发布。现场与复验见本机 `.sovra/b13/first-error.md`。

### B13 批末验证

2026-12-17，Windows 11 和 WSL 2，Go 1.27.5。两端各 12 个 B13 顶层用例、21 个子例。普通与竞态每轮 Windows 532 个顶层、WSL 531 个顶层，各 937 个子例。Windows 缺少创建符号链接权限，跳过该子例，WSL 实跑通过。仓库工具 8 项，五套 Python 实验 116 项。另验 12 组时序、三份消息样例、SQLite 交错和回滚。Windows 以 PowerShell 跑回环背压 80 轮，WSL 无原生 pwsh。

首轮 `fullB13-*` 通过后发现迁移 038 的工作区换行与 Git 归档不同。统一 LF 后按原始字节重新冻结并双端完整复验，最终证据见 `lfB13-*`、`audit.json` 和 `eol.json`。273 个文件的清单 SHA-256 为 `7fe372701ba28f38bb090287cc48369914e60ae2fe2dd90ee92bd112906a0ccf`。命令如下。Go 测试增加 `-v -timeout=2400s`，Windows 用 `-p 2`，WSL 用 `-p 3`，竞态全量先 Windows 后 WSL。

```text
go mod verify
go test -race -count=1 -run '^TestB13' ./...
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
gofmt -l cmd internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

WSL 仍观察到墙钟回拨。跨重启时间可信度、掉电与物理介质清除仍需另验。本批仅用合成资料、临时证书、隔离仓库和回环，未验真实云机、双机、客户端、外部渠道、第三方留存或 AC-02、AC-03、AC-05。

## B14 原设备工具与重连核对

按原编号依次验证 T012、T013、T016，逐项记录，真实操作另授权。

### F04:T012 原工作区的读、改、测与补丁

运行 `go test -race -count=1 -run '^TestB14(DirtyWorkspace|ToolOfflineAndAuthority|RemoteBridge|ToolRaceAndLastCheck)$' ./tests/integration`。`red12` 在旧接续路径中双端拒绝原设备读取；`green12`、`risk12` 和最终 `lfB14-journey` 覆盖两类无账号角色、实际 stdio 桥、原设备独有的未提交依赖、读改测及补丁取回。两个对照与云端 cwd 零写入，人工字段保留。三路登记和执行只完成一次，登记后撤权、换代或内容变动均不能执行旧动作。

当前工具端复用同一受信 Engine 的隔离执行点；真实双机、模型与工作区迁移未验收。

### F04:T013 原调用核对与控制同步

运行 `go test -race -count=1 -run '^TestB14Reconnect|^TestB14JournalProcessRestart|^TestRecovery$|Migration' ./...`。双端 `red13` 复现未同步即执行与旧终态拒绝重复核对。`green13initial` 保留私有目录夹具首错，改用构造器建立私有子目录后 `fix13directory` 通过。`green13` 的取消缺口和暂停/停止误带 call_id 已分别修正，`fix13control` 与 `risk13` 通过。详见本机 `.sovra/b14/first-error.md`。

写入半途保持冲突保护，测试已结束但回执丢失则从原设备记录补事实；两断点各重连三次，换消息号不重跑、不切回，不推进新输入游标。新目标先同步，旧结果保留历史。缺记录、原进程消失和异文不解写保护。取消、暂停与永久停止各重连三次仍生效，旧控制快照被拒。独立记录运行标记后退出 81 是合成进程故障注入。核对不授予恢复、写入或发布权限。

### F04:T016 PR 只核假服务与原授权

运行 `go test -race -count=1 -run '^TestB14Pull|^TestGitHub|^TestDelivery|Migration' ./tests/integration ./internal/store ./internal/engine ./internal/source/github`。`red16` 复现旧评论查询无法核对已建 PR；`green16` 和 `risk16` 在 TLS 回环假服务上通过。精确核仓库及身份、头/基分支与提交、完整交付正文及标识、链接和已关闭对象。确认已建沿用原链接，单次空查和多义均不补发；只有假服务证明原操作未创建且独立许可仍有效，才补做一次。

回执丢失、暂不可见、已撤权的迟到事实、最后发送前撤销、旧许可重投及三路并发均核实际对象与请求数。原对话只取回一份带已核实链接的结果。普通网络客户端没有同步创建能力；真实 GitHub、推送、账号与外部发布未验收。

### B14 批末验证

Windows 与 WSL 使用 Go 1.27.5、离线模块和独立测试根，源自同一份原始 Git blob。Windows 使用 `-p 2`，WSL 使用 `-p 3`，Go 测试加 `-v -timeout=2400s`，竞态全量错峰。两端 B14 旅程各 20 顶层、49 子例；普通和竞态全量每轮 Windows 552 顶层、WSL 551 顶层，各 986 子例。Windows 多出的顶层用例为平台专属 `TestB09MarkerSharingWindow`；`TestObserveFileGuards/symlink` 子例因权限跳过，WSL 实跑通过。

```text
go mod verify
go test -race -count=1 -run '^TestB14' ./...
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
gofmt -l cmd internal tests
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
git diff --check
git diff --cached --check
```

本机证据根 `.sovra/b14/`：反例及首错见 `first-error.md`，逐项差异见 `task12/13/16.patch`，最终完整日志、命令、退出码、进程及资源采样见两平台 `lfB14-*`。288 个 Go/SQL 源码与依赖文件的原始清单 SHA-256 为 `4a1e3d5b01cb2263dfcb3ed9a4d957e0ac2148e8ff3dbcc6b406f1e64467b8ef`，起止与最终代码相同。初次默认归档被 Windows 过滤为 CRLF，保留错误归档后改用原始 blob，没有改变产品源码或择优选取测试结果。

本次复现入口为 `python -B -X utf8 .sovra/b14/full.py`，依次运行 `prepare`、`journey`、`checks`、`test`、错峰 `race` 与 `finish`；各标签只创建一次，不覆盖原日志。无该本机证据目录的检出使用上面的仓库命令，并自行提供离线 SDK、模块缓存与独立临时根。测试关闭 Go/Git 的私人及系统配置、模块下载和交互提示，WSL 根置于 ext4，资源与双钟同步采样。单项反例和修正按上面各节的原判定复验。

仓库工具 8 项、五套 Python 实验 116 项均通过，另核 12 组时序、三份消息及 SQLite 交错。Windows 回环背压 80 轮通过；WSL 无原生 pwsh，实际 Go 双路及工具回环在两端运行。WSL 墙钟回拨的采样继续保留，未认定时钟问题修复。

各项使用独立索引准备完整暂存树，保存 `index12/13/16.json` 与对应补丁。从原始 blob 导出 Windows 与 WSL ext4 独立目录，逐树核 `go build ./...`、B14 定向测试、SDD、Git 差异及源码起止；正反补丁须返回准确的前后树。构建和测试记录见两平台 `index12/13/16-*`，提交的父版本、完整树和完整哈希见 `commit12/13/16.json`。本机入口为 `stage.py`、`trees.py` 和 `release.py`，只使用隔离索引和临时测试仓库。

全部属于 B14 的隔离验证。当时 T014、T017 及后续未实施；真实云主机、双机、客户端、订阅、费用、渠道、掉电和介质持久性未验收，未宣称 AC-02 至 AC-05 或 MVP 通过。未推送、创建真实 PR 或发布。三项实现、测试和文档各随一项中文本地提交。

## B15 指定切回与本机管理

### F04:T014 指定会话切回

运行 `go test -race -count=1 -v -run '^TestB15(NoAutomatic|Manual|Switch|Migration)' ./tests/integration ./internal/store`。双端 `red14` 先证明重连、工具回执和追问仍在云端，旧选址入口无法执行明确手动切回。`diagnostic14` 在修正独立记录夹具后通过，同一次逐阶段 SQL 检查逐文件核完整性与结构。完整证据、源码与首错保存在本机 `.sovra/b15/`。

只迁移明确指定的原角色。当前授权、原配置、设备、最新指令、消费位置、进展和原调用都匹配才提交；同步不完整则从已确认记录重建。原输入和工具保留原 ID，已知运行中的无账号测试保持运行，切回后只补事实；未知不解保护。手动三投只创建一个新尝试，同号异义被拒，重启重查不派发。其他角色、工作区、工具写权与原回复不改变。暂停、永久停止、撤权、旧修订、配置失效和最终快照变化均不能切回。

`green14` 首轮两端发现缺记录夹具错误拼接了文件名；修正为在本用例私有目录准确删除唯一原记录，未降低未知判据。Windows 还在碰撞注入前的常规建库遇到一次 `assignments after add column` SQL 错误。保留原日志和版本，追加迁移阶段标识与逐阶段完整性检查；后续未再现时不宣称修复。若再现，按首次失败迁移、原脚本摘要、schema、资源和双钟定位，不择优重跑。

双端 `risk14` 将本项与原设备工具、重连、工作区、恢复及迁移一起竞态复核，各 51 顶层 / 92 子例通过。本项差异已经保存；清单勾选以 B15 相同最终源码的双端批末验证和本项完整暂存树核对为依据。共同结果随 F04:T018 记录。

### F04:T018 同机管理

运行 `go test -race -count=1 -v -run '^TestB15Continuity' ./internal/control ./internal/store ./tests/integration`。双端 `red18` 先证明旧入口没有合法断线设置操作，且旧保留 setter 可以改写后来设置。`green18` 各 12 顶层 / 6 子例通过：工单许可和设备身份不能修改设置，同号异义和旧修订不写回；三投、重开及设备描述变化只核对原决定。两类角色通过管理入口指定切回，已知原记录不重放；回执不包含会话输入或派发许可。回环 TLS 实收证明配对撤销同时结束控制及正文，旧请求不结束后来配对的新连接。清理失败后持续拒读，重开后原请求重试只删除已失效正文，基础记录和他单保留。后续风险回归另含同机宿主装配、旧切回记录升级与纳秒期限边界。

管理命令须连接受信宿主装配的同机入口，独立程序缺省不具管理身份。以下是语法示例；修订和角色主键从当前状态取得，不能照抄示例值操作真实设备。

| 操作 | 命令示例 |
|---|---|
| 配对/撤销指定设备 | `sovra ctl continuity pair pc --revision 0`；`sovra ctl continuity revoke pc --revision 1` |
| 新角色的位置偏好 | `sovra ctl continuity position worker cloud --revision 0` |
| 意外断线秒数 | `sovra ctl continuity grace 10 --revision 0` |
| 指定原角色及代次切回 | `sovra ctl continuity switch worker:1 pc --revision 2` |
| 全局/项目保留天数 | `sovra ctl continuity days 14 --revision 0`；`sovra ctl continuity days 7 --project org/repo --revision 0` |
| 指定结束工单清理 | `sovra ctl continuity clear 1 --revision 3` |
| 当前设置/可见工单 | `sovra ctl continuity state grace`；`sovra ctl continuity status 1` |
| 核对原请求 | `sovra ctl continuity receipt <原请求号>` |

位置与断线设置分别递增修订，保留天数按项目/全局层的最新修订核对，设备操作核信任修订，切回核原角色代次，清理核工单当前代次。返回的 `Applied` 是原请求生效版本，`Current` 是当次现状；二者不一致不代表旧设置已恢复。旧修订有 `stale` 决定且不修改设置。保留零天取消该层覆盖，继续按项目、全局、默认 30 天取值，已结束正文的期限不重置。`clearing` 只表示清理尚待核对，不能报正文已删除。位置偏好不迁移已有会话；查询、重连、回执与后续追问均不发起切回。

指定切回须由 Go 宿主提供可信时钟、原设备观测和仅准备会话的能力；管理参数不提供这些许可。状态按当前受众显示实际分配位置、活动/非活动、原工作区和等待原因，受限受众不取得角色、工作区、调用和原输入。全本地入口只沿用当前本机业务，未扩展双机启动。所有记录均为隔离验证；T017、T019 及以后和真实验收仍在委托之外。

双端 `risk18` 将 B15 与原选址、保留期限、重连、工作区、恢复、同机控制及迁移一起竞态复核，各 87 顶层 / 106 子例通过。原 TLS 信任专项以准确入口 `TestB10Trust` 单独补验，两端各 1 顶层通过；初次大范围选择在协议包零命中，不计该包通过。旧切回回执在迁移后仍可查询，历史同号异义导致迁移回滚；同机宿主未启动 Router、Worker、工具或渠道。状态查询错误明确失败。`red18bounds` 双端证明超大的秒数被旧设置入口接受，失联入口虽受数据库约束保护却返回 CHECK 错误；新增范围检查后两层均明确拒绝，不记录新失联。历史时钟回拨未认定修复。

初版最终源码 `v1` 在双端普通全量、旅程与静态检查，以及 Windows 竞态全量通过后，复核发现部署字段与 Worker 位置混同。`red18deployment` 双端实测云端 Engine 指定切回后误显示 `local`；修正入口由受信宿主提供部署模式，Store 只读实际角色位置。`risk18deployment` 两端各 5 顶层通过，覆盖切回后的部署、状态、受众、CLI 及本机装配。初版记录仅作历史，最终源码以 `lfB15v2-*` 重新冻结和统一验证。

### B15 共同验证与提交依据

最终 `v2` 使用同一份 Git 原始 blob。Windows 根 `D:\sovra-b15-final-v2-akybdh71`，WSL 根 `/home/ml/.cache/sovra-b15-final-v2-5f20qaoc` 为 ext4。300 个 Go 源码、迁移和依赖文件清单 SHA-256 为 `ebc730ae587c9b38d49e38fd73f46a56258869c2181fd60375f1583e02f26dcd`；双端起止及原工作区一致。Go 1.27.5、离线 SDK 和模块缓存，不读取账号或私人客户端配置。

两端 `go mod verify`、`go test -race -count=1 -v -run '^TestB15' ./...`、普通全量、错峰竞态全量、`go vet ./...`、全部 Go 格式、SDD、仓库工具及适用实验通过。测试加 `-timeout=2400s`，Windows `-p 2`、WSL `-p 3`。旅程每端 27 顶层 / 30 子例；普通及竞态全量每轮 Windows 579 顶层、WSL 578 顶层，两端各 1016 子例。Windows 额外一个共享冲突句柄专项；符号链接子例因权限跳过，WSL 实跑通过。

仓库工具各 8 项，五套 Python 实验共 116 项；12 组时序、三份消息及 SQLite 交错检查通过。Windows PowerShell 回环背压 80 轮通过，WSL 无原生 pwsh，Go 实际回环双路撤销两端通过。工作区、暂存区及包含新增文件的完整树差异检查通过。额外树检查首轮在空历史冻结根查询原提交退出 128，原日志保留；仅修正 `git -C` 路径后同树通过，未更改源码或择优重跑。

T014 的独立完整树在 Windows 与 WSL 构建及 B15 竞态定向各 10 顶层 / 22 子例通过，未引入 T018 的增量。T018 的最终完整树沿用同一最终 Go 源码，分别核独立构建、B15 定向、SDD、差异及源码起止。两项正反补丁须准确回到各自前置树，按依赖逐项核实际完整暂存树后本地提交。相关清单按这一批末结果及逐树核对勾选，共同记录随 T018，不另做收尾提交。

全部属于隔离验证。未验真实云主机、双机、客户端、订阅、费用、外部渠道、第三方留存、掉电或介质擦除；未宣称 AC-02 至 AC-05 或 MVP 通过。T017、T019 及以后和真实验收不属于本批，未推送、创建 PR 或发布。历史 SQL 与时钟异常仍保留原证据，未再现不宣称修复。

## B16 控制背压与双部署

### F04:T017 控制持续读取与独立名额

2026-12-18，Windows 与 WSL，Go 1.27.5。运行 `go test -race -count=1 -v -run '^TestB16Queue|^TestB16Backpressure|^TestB16Listener' ./internal/protocol ./tests/integration`。本机证据为 `.sovra/b16/`，标签保留各自源码、命令、退出码、PID、双钟及资源，不覆盖首错。

双端 `red17fix` 先实测旧同步回执使慢写阻读、普通处理满载阻控制、断线不能及时关闭阻写。初次 `red17` 仅夹具编译失败，不计反例。`green17` 的 B16/B10 各 8 顶层、8 子例通过后，`red17ack` 另复现两方向普通未确认各 8 项时，第九条消息挡住原回执。普通回执改用独立普通空间并绕过等待消息，`green17ack` 各 3 顶层通过；控制仍有自己的队列与未确认名额。错业务回执不释放名额，同号同文不再入队，异文拒绝，超时及断线不重发。

独立无账号进程先在私有文件同步登记原撤权，回执到 Engine 后仍保持运行，收到明确退出信号后才由原 PID 的 Wait 证明退出 0。四点按单调时钟分别记录：撤权提交、控制实收、接收端持久登记、实际进程退出；三类旧出口在撤权后新增为零。并行上传与下载同时占满两条真实 TLS 正文通道，第三路拒绝；在正文尚未结束时控制及持久回执仍往返，释放后原正文各发布一次。正文、控制与回执均不提供新操作许可。

`risk17` 的正文池夹具观察通道阻住第三连接和清理，两端均保留首错；WSL SIGQUIT 栈明确定位 Accept 的通道发送，Windows 只停止核实属于本批的测试 PID。修为非阻塞观察，四次接入及正文池断言通过。同期 TLS 五秒期限实际等到约十秒，`red17deadline` 双端再次实测失败；先断原底层连接后按同一六秒观察上限复验，原期限与授权标准未降低。

最终 `risk17final` 双端各 118 顶层、157 子例通过，含 B10/B13/B14/B15、正文、设备、同机身份、原工作区、恢复、停止、模型准备与出口。已保存本项差异；清单等待 B16 相同最终源码的双端批末验证和逐树核对。真实客户端、云主机、双机、费用、渠道和掉电仍未验收。

### F04:T019 隔离本地与回环装配

2026-12-18，Windows / WSL，Go 1.27.5。`sovra engine --config <文件>`、`sovra runner --config <文件>` 只解析显式非敏感引用，受信 Go 宿主提供能力。独立程序缺宿主时保持关闭，配置不能选择替身、程序、维护者或证书。Engine 复用本地 App 和唯一 Store；Runner 只有原设备记录。回环工具能力仍经过原授权、费用、设备和最终写权核对，不接受自由工具回调。

复查：`go test -race -count=1 -v -run '^TestB16Deployment|^TestB16Cloud|^TestB16ToolControl' ./cmd/sovra ./tests/contract ./tests/integration`。先用 `red19entry` 实测缺少两种入口；`green19entry` 双端核入口及严格配置。`journey19` 双端核四搭配、三投一次、五个原工具请求、原对话两条回复，缺设备、断线、角色失败、未知、身份与唯一 Engine。`red19locations` 双端实测原装配未登记角色位置；启动前复用原定位事务后，本地和回环状态均显示真实位置，Worker 原尝试和客户端会话不变。

`green19locations` 的 B09 与装配定向用例双端通过，整条命令因独立接收进程清理失败退出 1，不能报整组通过。子进程原业务断言六组均满足，失败是父测试上下文在 Cleanup 前被取消；改用独立有界生命周期，关闭输入、等待实际退出后再取消。`risk19wire` 的编辑参数缺项和 `risk19final` 的 TLS 关闭返回值也分别保留：补齐夹具参数；关闭后以队列实际退出判定，不把已关闭连接的返回值当业务失败。首错、冻结源码、命令、退出码、PID、双钟与资源均保存在 `.sovra/b16/`。

契约中的独立接收进程不去重。完成和已收未回执各实收一次，撤权先到为零；重复执行保留 consumed/unknown/denied 原因。原工具传输意图经过三次换连接、换消息号仍不再首发，已确认继续核原回执，未确认继续保持未知；十二个并发首次登记只产生一个传输意图。同调用异文拒绝。批末同一源码双端全量与逐树验证前不勾清单，不替代真实双机或账号验收。

最终契约 `risk19contract` 两端各 3 顶层 / 8 子例通过；装配及位置用例在 `risk19final` 两端通过，该整组的 TLS 清理断言首错随后已按原断开条件复验。B09 定向用例在 `green19locations` 两端通过。T019 增量单独保存，最终交付仍等待 B16 整批同一版本的双端验证。

### F04:T020 最终接收与撤权交错

2026-12-18，Windows / WSL，Go 1.27.5。运行 `go test -race -count=1 -v -run '^TestB16Final' ./tests/integration`。仅独立无账号进程、合成输入、临时仓库及受控回环；接收端不去重，执行后才写 `received.json`，原模型请求、工具调用和回复键分别核对。

- 排队后先撤权：三个出口实收均为零；保存或排队不是执行许可。
- 最终核权后中断：模型管道及渠道已到接收窗口但尚未执行，原工作区还要在 `ReplaceWorkspace` 复核；最终进程实收为零，缺回执保持未知，不把登记或已发送当作执行。
- 已执行未回执：各原键实收一次，模型业务仍未知，原工作区实物保留；改令仍属于原单，冲突写入被阻止，停止及重开后三次旧请求新增为零。原工作区的对照副本零写入，原设备写权及内容基线不会因未知或重启转移。

两种模型协议均复用原 `SendModel`。固定管道只由测试 Go 宿主显式连接，不从配置、环境或客户端发现；回执核完整原键、文本指纹和接收时刻。正常回执记 sent；错键、EOF、取消或超时均不证明未收，原意图和合成预算占用保留。三秒时关闭原管道，已经开始交接的原请求不换管道重发。后到的撤权与同步最终接收有唯一顺序，已收事实可在停止后补记，不能当作业务验证通过。

先以 `red20receiver` 双端实测缺少独立模型接收能力。`green20model` 在 WSL 两种协议、三个断点通过；Windows 明确拒绝标准管道期限，`red20pipe` 记录两个句柄的管道类型及不支持期限的首错。改为取消或期限关闭原管道后，Windows `green20pipe` 通过；该组 WSL 的清理首错是 stdout 关闭后测试框架写 PASS 导致 SIGPIPE，接收进程保存原事实后直接退出，不容忍未知退出码。`risk20boundaries` 中改令误用只供首次派工的 WorkInput，改用原输入归属核对。生产授权、次数和未知断言均未降低。

`risk20final` 双端各 6 顶层 / 21 子例通过，包含两个模型、两种部署的原工作区/渠道、正常及错键回执、三秒期限和合成费用占用。后到撤权的顺序另在 `risk20order` 留证。首错、原源码、PID、命令、退出码、双钟及资源保存在 `.sovra/b16/`，不覆盖历史。最终共同全量与逐树核对前不勾清单；真实账号、客户端、云主机、双机、费用、渠道、掉电和介质擦除均未验收。

首次整批 `fullB16-normal` 双端在既有 `TestModelExitAdditionalEvidence` 的 possible/sent 两例失败：新错误返回错误地覆盖了“独立原证据已到、没有新增发送”的正常核对路径。只对本次固定管道实际交接未知返回错误，原状态、次数、预算及禁止重放不变。`fix20compat` 双端 8 顶层 / 23 子例通过，覆盖原首错及全部最终边界。原冻结源码、两端完整失败和证据保留，最终代码重新冻结，不选择旧版本的通过部分。

`final16v2` 的普通全量双端通过；WSL race 全量在 `TestChargeStopRevokeRestoreAndLateProof` 撤销许可处失败。资源记录确有墙钟回拨；`red20clock` 双端受控反例确认，倒序费用变更返回原拒绝且不改原许可，等时/按序撤销才生效。该原回归改用稳定合成时序，生产时间检查不改。`fix20clock` 双端 10 顶层 / 23 子例通过，原停止、恢复库、迟到费用和全部最终接收断言保留。复查 `go test -race -count=1 -v -run '^TestB16ChargeClockGuard|^TestChargeStopRevokeRestoreAndLateProof' ./internal/store`。原完整失败、双钟与源码保留，再冻结 `final16v3`；不宣称 WSL 或历史时钟/SQL 问题已修复。

### B16 最终共同验证与提交依据

2026-12-18，Windows / WSL，离线 Go 1.27.5。`final16v3` 从同一工作区原始字节冻结 427 文件，两端均核 SHA-256；272 个 Go 文件及 go.mod/go.sum 的共同指纹为 `49577a4ff95172446abd3dec8ecaeb8e8456547e702fba7ffbda02c65b1adcd7`。WSL 源码、编译与测试目录在 ext4。最后只补验证说明与清单，Go 代码保持该指纹。

| 检查 | Windows | WSL | 证据标签 / 命令 |
|---|---|---|---|
| 普通全量 | 607 顶层 / 1077 子例，退出 0 | 606 / 1077，退出 0 | `fullB16-normal3`；`go test -count=1 -v ./...` |
| 错峰 race 全量 | 607 / 1077，退出 0 | 606 / 1077，退出 0 | `fullB16-race3`；`go test -race -count=1 -v ./...` |
| 模块、静态、规格及格式 | 通过 | 通过 | `fullB16-verify3/vet3/sdd3/format3`；`go mod verify`、`go vet ./...`、`python tools/check_sdd.py`、272 文件 gofmt 零差异 |
| 仓库工具 | 21 通过 | 21 通过 | `fullB16-tools3`；`python -B -m unittest discover -s tools -v` |
| Python 实验 | 116 通过 | 116 通过 | `fullB16-experiments3`；F01 13、F02 31、F03 66、SQLite 2、客户端契约 4 |
| PowerShell 实验 | 双向背压 8 组各 10 次及独立管道通过 | Windows 管道不适用 | `fullB16-backpressureps/localpipeps`；脚本和输入未变，复用实测，Go 双端另核相应契约 |

Windows 仅既有 `TestObserveFileGuards/symlink` 因当前身份缺少创建文件符号链接权限跳过，Linux 实测该用例；不修改全局权限，不宣称 Windows 该路径通过，B16 用例无跳过。WSL 双钟继续捕获回拨，保留逐样本资源及首错；合成费用旅程稳定时序不等于修复宿主时钟。历史 SQL、锁、桥及用量偶发问题未复现时仍保留原证据，不宣称修复。

各独立树在直接前置上导出完整原始 blob，双端 `go build ./...` 与 SDD 通过。T017 的 `treeB16-17-test` 各 11 顶层 / 11 子例通过；T019 的 `treeB16-19-test` 各 8 / 29 通过；T020 的 `treeB16-20-build3/sdd3` 通过，其 Go 指纹与本次完整普通及 race 全量一致。各项的实现、测试、清单与相关文档按任务提交，正反补丁、完整索引及身份前后检查记录在本机 `.sovra/b16/release-*/`，不合并任务、不另做收尾提交。

上述均为隔离验证。未启动真实模型或客户端，未读取私人账号配置或客户端凭据，未调用付费 API、向真实渠道发信、推送、创建 PR 或发布。真实双机、订阅、费用、渠道、休眠/掉电及介质持久性仍需按 F03:T026 与 F04:T021–T024 逐项授权，不以本次实验宣称 AC-02 至 AC-05 或 MVP 已验收。

## F04:T025 四点顺序与相同时间采样

2026-12-19。A01 的 F01:T030 在基线 `9448ac83f6305506eb1cd62cc6e3ecad0b30c481` 上修复来源 URL 后，Windows 普通全量原退出 1，唯一顶层失败为 `TestB16BackpressureStopFourPoints`。四点名称顺序正确，撤权提交与控制送达的单调采样均为 144394400，旧严格递增断言误拒；原实际接收与退出断言没有失败。完整首错、命令、源码与退出码保存在本机 `.sovra/a01-f01-t030-results/windows/final-full.*`，没有重复旧测试择优放行。

独立时钟诊断不改系统或产品：200,000 对连续采样有 199,999 对相同；10,000 对由无缓冲通道明确排序的采样有 9,993 对相同，均无倒退。见同目录 `clock-diagnostic.json`、`clock-probe.*`。该结果说明采样相同不能否定独立顺序证据，不证明宿主时钟可信或已经修复。

仅改原测试判据。四个原观察点在短互斥区取得 1–4 连续序号并发布采样，名称、点数、唯一连续序号与单调不倒退共同核对。保持原撤权提交、固定控制发送、持久登记、独立无账号接收、真实退出及零新增执行断言；不增加延迟、假时钟或对异常退出的容忍。新增 `TestB16StopPointOrder` 覆盖相同/递增采样，以及错序、重复、缺号、缺点、多点和倒退。

```text
go test -json -p 1 -count=1 -timeout=900s -run '^TestB16StopPointOrder$|^TestB16BackpressureStopFourPoints$' ./tests/integration
go test -json -p 1 -race -count=3 -timeout=900s -run '^TestB16Backpressure|^TestB16StopPointOrder|^TestGitHub|^TestRestore|^TestIssueRestart|^TestOriginalCall|^TestDeliveryRace' ./internal/source/github ./tests/integration ./tests/contract ./internal/engine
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

两端使用同一最终源码和已核 Go 1.27.5，race 分别使用原 clang/GCC；WSL 的实际 cgroup 进程在本项专属用户 scope 中执行，命令外包 `systemd-run --user --scope --collect --property=Delegate=yes`，不使用默认未委派的 init.scope。F01:T030 原全量的 WSL 首错保留，专属 scope 复验其三个失败路径后 3 顶层、9 子例通过。

2026-12-20 最终验证通过。双端顺序与独立接收专项各 2 顶层、9 子例通过；保留原三轮要求的背压、GitHub 与恢复专项各 87 顶层、252 子例通过。仅含 T025 的候选树在原直接前置上分别导出，两端构建、SDD 和原顺序/背压旅程均通过，候选中不含 F01:T030 的来源修改。记录在本机 `.sovra/a01-f04-t025-final-results/`。

共同最终代码指纹为 `74a0785bc4964e40be2554d588df98a3719d7a25a282306189fc989df214853b`。Windows 普通与 race 全量各 619 顶层、1,242 子例通过；WSL 各 618 顶层、1,243 子例通过。原 race 的 900 秒包期限不足，在保留完整原超时和源码后，以 1,800 秒期限完成相同代码与判据；不缩减测试、不修改业务期限。共同命令、检查与首错汇总随本批最后一项 F01:T030 记录。

Windows 普通全量曾在 SQLite/libc 的互斥锁释放处发生内存访问异常。先完成分配器与账本诊断，再对未加入额外 GC 夹具的原集成测试二进制进行独立原生采样：902 个测试通过、原退出码 0，未捕获访问异常。随后原 Go 普通全量通过；新记录在 `.sovra/a01-continue-20261220/`，原失败保留且不宣称历史内存异常的根因已修复。Windows 仅既有文件符号链接用例因权限不足跳过，WSL 实测该用例，本项无跳过。

本项独立本地提交后勾选 T025。F01:T012、F04:T021–T024 与完整 MVP 不因隔离验证通过而放行。

## F04:T021 A01 同机双端全项验收

2026-12-21。Windows 与 WSL2 / Ubuntu-24.04 的无账号真实进程联验已覆盖 T021 全部适用判据。关联原开发提交 `80c8e790c873758561b4d08e4b7ab66f2f9b088d`（T020）、顺序修复 `da4ae80d11a698b9e1c79d478cfd8554a660522e`（T025）及 F03:T026 全项记录 `9448ac83f6305506eb1cd62cc6e3ecad0b30c481`。后续专项逐项另获授权、各只执行一次，原范围和停止条件保持；本次仅补录证据，不重跑专项。

原专项基线 `6050e027eca2f4dc59df977a164ddc4f481e4a69` 至本次 `4384da92cbbabf28bc26a575783e3187fd81920a` 仅有工具与流程维护；11 份专项清单各自原 366 个产品、测试、规格输入与当前工作区逐字节一致。专项只在独占副本增加入口，Windows 与 Linux 各项最终 367 个输入一致；产品源码、原测试、依赖均未改动。运行及归档摘要保留在本机 `.sovra/`，不加入 Git。

| 原判据 | 已取得的结果 | 本机原证据目录 |
|---|---|---|
| 直连、TLS 透传、双路 mTLS | 12 个身份对照拒绝；两条路径均有 WSS 原注册、双向控制、独立 HTTPS 上传/下载实收及四条持久发布记录 | `a01-channel-trust-proof-20261220-01`、`a01-channel-legal-only-20261220-01` |
| 换钥、撤销和真实 TLS 恢复 | 4 次注册、8 个认证流实收、4 次成功 DidResume；旧/新证书拒绝及恢复拒绝有原服务端记录，错修订零变更、连接实际结束、旧密钥不能复活 | `a01-trust-lifecycle-20261220-01` |
| 背压、撤权、控制与退出 | 直连/透传普通队列和双向正文池满载，第三正文拒绝；停止实收、同步文件、回执持久登记和原 PID Wait 有因果链，旧请求最终收件零新增 | `a01-backpressure-stop-20261220-01` |
| 三次重连和原调用不重发 | 每条路径分别在未实收与已执行未回执两断点进行三次真实注册，代次 1→4；启动数保持 0/1，同键异文、旧代次回执/关闭拒绝 | `a01-reconnect-20261220-01` |
| 双端活动账本与旧备份 | 原生第二进程及同进程重复 Open 均 ErrActive；原备份/恢复保持冻结，旧调用零执行，同源停止对账不改变原快照，持有者实际退出后才可重开 | `a01-single-writer-20261220-01` |
| 双端原工作区单写与撤销 | 接管和同 HEAD 副本拒绝；并发两编辑只成功一次，人工字段及两个对照副本保留；补验在原最后替换处撤销，回调 0、unknown、文件及写代次不增，两端 Wait 0 | `a01-workspace-writer-20261220-01`、`a01-workspace-revoke-20261220-01` |
| 原 Store 正常持久化基线 | 隔离 ext4 上原 Store/Engine.Stop 建账、正常重建一次、独立原 Store 同库重开；origin、停止及旧调用拒绝保留，完整性/外键/WAL/FULL/私有权限与实际退出通过 | `a01-store-filesystem-20261221-01` |
| 获准设备故障及确认记录恢复 | 原已停止账本保持打开，实际未同步 B 丢失而 A 保留，原子进程唯一 signal 9 后同库恢复，停止及确认记录保留、旧调用零执行 | `a01-store-power-loss-20261221-01` |
| 原在途写入断点及 unknown 不重放 | 原 Worker.Execute 提交 dispatching 后保持屏障，Store 未关闭、目标账本 3 个 fd；实际 B 未同步丢失、唯一 signal 9、一次同 backing 重建；原 call/receipt unknown、ticket reconciling、mandate 仍 valid，旧回执/新派工拒绝、最终收件 0、拒绝后库不变 | `a01-store-inflight-20261221-01` |

最后一项仅 Windows 离线交叉构建，块及文件系统故障在 WSL2 专用 root 进程执行。新 64 MiB 合成镜像前 40 MiB ext4，各 Store 子进程使用私有挂载命名空间；父挂载保持原值。O_DIRECT 写/读 B 各 4096，从 B 到缓存丢失无 FLUSH/FUA，重建后实读 A。原子进程 PID 1079 Wait 为 exit_code -1、signal 9；恢复 PID 1094 和协调 PID 974 Wait 均为 0。原 origin `2a06f92d86e06d45336527a292e8aab7`、业务键及确认记录保留，仅有原 interruptWorkers 规定的状态和 epoch 变化。原旧执行返回失效错误，unknown 由原数据库独立核实，未用已停止授权替代未知保护。

该项 367 输入摘要 `25927f9b36ee2d4788355f123e05ae3b827ac4d33f823e34c73758e92a82941e`，原 Linux 归档 SHA-256 `93794cf8daedb88c5154232e4b4595f13f4b6637cddaf92e7caef8bb754bab3e`。独立归档校验无错误；额外以无设备、无挂载的归档 ext4 读取及 SQLite 只读 immutable 核验原 BLOB 指纹，与原 Call/固定 Event 计算值一致，补足表格 JSON 的二进制字符串转换限制。证据分别为 `original-archive-proof.json`、`archived-binary-fingerprint-proof.json` 和 `coverage-input-and-regression-proof.json`。

### 当前共同验证及首错

复用 [F02:T041 最新最终验证](../002-provider-subscription/quickstart.md#t041-最终验证结果与证据)。逐文件核当前 335 个产品/测试输入，10 个 Go 文件仅 CRLF/LF 存储转换，规范化后均与原清单一致，运行语义、依赖和测试未改变。原摘要为 `3540939b682a5ed16480170c322f185416f7256d67e9777994a54a8f1826e7e1`。四份原 stdout 重新计数、无 fail，且原退出 0：Windows 普通/race 各 626 主测试、1303 子测试，Linux 各 625/1304；原模块、格式及 vet 均双端通过。本次没有盲用旧 T025 或不完整的全量结果。

原全量命令为 `go test -json -p 1 -count=1 -timeout=1800s ./...`；Windows 最终 race 为 `go test -json -p 1 -race -count=1 -timeout=3600s ./...`，Linux race 保留 1800 秒。Windows 先前 race 包级超时和历史内存异常保留，未宣称根因已修复；既有 Windows 文件符号链接用例因权限 1314 跳过，Linux 实测，不扩大全局权限。辅助无测试包不当成功能通过。

保留回环不可达、私有地址首次夹具误判、仓库内账本被保护拒绝及工作区首轮关闭管道取证失败。各缺口由另获授权的最小补验闭合，不覆盖历史失败，也不重做已取得的有效原证据。工作区首轮仅复用已经完成的接管、并发和旧代次对照，其专项仍记录为失败，撤销与双端正常退出由补验单独证明。

各专用进程已 Wait、网络监听关闭、临时私钥删除；存储模块及 nbd0 已卸载，Linux 精确根已归档后清理。Windows 合成副本和私有账本按授权保留，未重试此前平台 `blocked by policy` 拒绝的递归删除，不声称全部临时目录删除成功。

本次只补录三份文档，双端文档、链接、SDD、工具及 Git 检查通过并按维护者身份完成 EVID:T006 独立本地提交后勾选 T021。A01 为 3/4，F02:T040 仍未完成，不转 A02。无原版客户端、账号、模型、付费 API、真实渠道或真实仓库写入，费用 0。本项证明获准的同机网络与隔离设备故障语义，不证明真实硬件掉电、Windows 休眠事件、独立自有云、真实订阅、人工解除 unknown 或完整 F04/MVP；这些按原后续任务分别核验。
