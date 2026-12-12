# F03 验证指南

[规格](spec.md) · [计划](plan.md) · [控制契约](contracts/task-control.md) · [调研及小试验](research.md)

**现在只可运行文档和静态样例检查。** 示例使用虚构人物和调用，不需要登录、模型额度、真实工作区或终止任何系统进程。以下分开列出已做的检查、后续实验和发布门槛。

## 当前可复现：追踪与控制样例

在仓库根目录使用 PowerShell、Python 3.11+。首行只选择当前会话的功能目录。F03 尚无任务清单，不加 `--require-tasks`。

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/003-task-control-recovery').Path
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --json
python -B -X utf8 tools/check_sdd.py
```

预期：目录指向 F03，可发现 `research.md`、`data-model.md`、`contracts/` 和本指南；故事追踪输出 `OK`。下面只检查静态格式、同键内容一致和几项关键预期，不执行控制器。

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

## 实现后：两张工单的离线旅程

以下是[拟建实验](plan.md#project-structure)的约定入口，**当前不存在**。测试使用临时目录、模拟消息接收方、可控时钟和独立记录调用的执行端，不调用真实客户端。

```powershell
python -B -X utf8 spikes/task_control_recovery/demo.py
python -B -X utf8 -m unittest discover -s spikes/task_control_recovery -v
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

## 获准后：真实验收的最低证据

- **客户端**：先通过 [F02 验证](../002-provider-subscription/quickstart.md)。在同一会话分别用 Codex 和 Claude Code 取得调用、已处理改令、原调用退出、无关检查存活和新目标验证的有序证据。只有输入回显或替换会话不算通过。
- **平台**：另行授权后在可丢弃的隔离环境验证 Windows 和 Linux。仅使用自建、独占、可核实的测试任务，另置无关任务作对照。真实共享服务与高风险写入不作强制终止试验；用模拟反例验拒绝路径。未知归属时保持待核对。
- **写入与恢复**：按 [F01](../001-issue-to-result/quickstart.md) 核对原交付；在授权测试环境证明撤权先于交付时，旧请求到达实际写入端的新增执行为 0。多机接续由 F04 另验，不能从单机结果推定。记录脱敏的事件、工单、执行代次、原调用、状态变化和接收次数，不提交原始对话或账号资料。

## 证据记录 · 2026-12-12

| 范围 | 结果 | 未证明 |
|---|---|---|
| 规格与静态样例 | 6 条 P0 故事、41 个验收场景；SDD 追踪与 17 个样例静态检查通过 | 未运行控制器 |
| 临时 SQLite 顺序试验 | 24 种排列均最终停止；暂停或停止生效后，旧启动登记 0 次 | 非并发压力测试，未包含真实外部启动 |
| 临时 Git 补丁试验 | 3 组输入，发现跨文件目标冲突无法只靠补丁检查判定；另发现默认换行转换 | 不能由此推断任意代码可安全自动合并 |
| F03 实验、客户端、实际退出和写入联验 | 尚未执行 | 不解除真实写入限制 |
