# F04 验证指南：合盖、接续与重连

[规格](spec.md) · [计划](plan.md) · [研究证据](research.md) · [Runner 契约](contracts/runner.md)

**现阶段只有规格和技术设计。** 以下 PowerShell 命令从仓库根目录运行，只使用 Python 3.11+ 标准库和临时目录。不安装 Go，不读取登录态，不向真实仓库或模型发请求。`sovra` 还不是可运行的产品命令。

## 现在可以复现

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/004-local-cloud-continuity').Path
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --json
python -B -X utf8 tools/check_sdd.py
```

预期：当前目录为 F04，可发现研究、数据模型、契约与本指南；全局 4 份规格，追踪结果 `OK`。下面只验证样例结构、重复输入与已写预期，不执行真实调度：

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
assert [x['type'] for x in examples] == ['offline_notice', 'request_tool']
print('12 timing fixtures, 2 message examples: OK')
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

## 产品接入后才能验收

先指定个人电脑、自有云主机、可丢弃测试仓库、两个对照目录、受众及获准的订阅路径。分开授权账号核验、模型调用、写入与发布；未获准时不执行。仅在受控设备和隔离的工作区测试，禁止以真实个人仓库或共享服务作为故障注入对象。

| 步骤与目标 | 注入方式 | 通过所需证据 |
|---|---|---|
| 1 · SC-001、002 | 全本地休眠补收；云端接单判断未完成时休眠；另测无接单路径、仅缺执行者。交接样例分别套用到两个角色。 | 有效通知无额外等待；短断线不换机。旧评估迟到仅一个决定生效，未获准时不启动。 |
| 2 · SC-003、004 | 本机保留会改变登录测试结果的未提交修改，另备干净副本和未授权同名目录。接单与执行各选两款客户端，组合逐项记录。 | 本机只提供工具时也可用；合盖期间能分析已有日志，登录验证等待。上线后只在原工作区执行一次。订阅归属证据同 [F02](../002-provider-subscription/quickstart.md)，两端各 4 组，不用 API 补缺口。 |
| 3 · SC-005 | 合成密钥标记、配置切换、人工编辑、撤销证据读取权；以可控时间分别跨过 7、14、30 天，并手动提前清理。 | 未授权正文不落盘；已清理正文拒读，实际文件清除另验，恢复备份不复活；无关记录和用户已取回补丁保留。 |
| 4 · SC-006、007 | 真实写入前先用无害、可计数的最终接收端。分别在排队后、最后核权后及收到操作但未回执时断线，穿插重连、停止和手动切回。 | 按 [F03](../003-task-control-recovery/quickstart.md) 核对原调用及子任务。若撤权先于最终交付但动作仍启动，立即阻断此路径；结果未知则不重复派发、不解除写保护。 |
| 5 · SC-008 | 单独授权后，在测试仓库检查已创建、可证未创建、状态未知的 PR，加入查询暂时不可见和重复通知。 | 以仓库实际对象及原对话收件数为准。无确证不重发；不能把一次空查询当成可安全重试。 |

证据记录至少区分：设备代号、角色、连接代次、首次失联时间、原因、期限、工单、尝试和推进代次、原操作、当前指令、工作区版本、控制与实际接收顺序、结果及缺口。仅保留脱敏引用，不提交个人账号、原始日志或会话目录。

**当前记录 · 2026-12-12**：规格检查、样例静态检查、单机 SQLite 顺序、回滚、锁竞争和进程中断试验已运行。Go 驱动、双机部署、网络、官方客户端、第三方管理器、订阅用量和实际写入均未据此验收。
