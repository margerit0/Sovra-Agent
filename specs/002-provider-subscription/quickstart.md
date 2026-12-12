# F02 验证指南

[计划](plan.md) · [接口契约](contracts/provider-routing.md) · [调研证据](research.md)

**当前可运行的是规格与契约检查。** 下文的客户端组合、路由切换和费用试验是验收方法，不是已实现的功能。所有例子使用虚构标识；无需提供密钥或账户文件。

## 现在：检查规格和预算样例

在仓库根目录用 PowerShell 和 Python 3.11+ 执行。仅设置当前进程的 Spec Kit 目录；F02 此时还没有任务清单，不加 `--require-tasks`。

```powershell
$env:SPECIFY_FEATURE_DIRECTORY = (Resolve-Path 'specs/002-provider-subscription').Path
python -B -X utf8 .specify/scripts/python/check_prerequisites.py --require-spec --json
python -B -X utf8 tools/check_sdd.py
```

预期：目录指向 `002-provider-subscription`，可发现调研、数据模型、契约和本指南；故事追踪输出 `OK`。下面交叉检查[预算样例](contracts/budget-cases.json)的期望，**没有调用 Sovra 决策代码**。

```powershell
@'
import json
from pathlib import Path
rows = json.loads(Path('specs/002-provider-subscription/contracts/budget-cases.json').read_text('utf-8'))
assert rows and len({r['id'] for r in rows}) == len(rows)
for r in rows:
    decision, reason, hold = r['expected']
    limit, upper, forecast = r['limit'], r['upper'], r['forecast']
    if r['gate'] != 'ok':
        assert (decision, reason, hold) == ('paused', r['gate'], 0), r['id']
    elif limit is None:
        assert (decision, reason, hold) == ('prepared', None, 0), r['id']
    elif r['mode'] == 'advisory':
        warn = 'advisory_unknown' if forecast is None else ('advisory_threshold' if forecast >= limit else None)
        assert (decision, reason, hold) == ('prepared', warn, 0), r['id']
    else:
        assert r['mode'] in (None, 'strict')
        left = limit - r['spent'] - r['held']
        if upper is None or left <= 0 or upper > left:
            why = 'bound_unknown' if upper is None else 'budget_exhausted'
            assert (decision, reason, hold) == ('paused', why, 0), r['id']
        else:
            assert (decision, reason, hold) == ('prepared', None, upper), r['id']
print(len(rows), 'contract examples: OK')
'@ | python -B -X utf8 -
```

## 实现后：离线用户旅程

以下是[拟建实验](plan.md#project-structure)的运行入口，目录与命令尚未交付。实验只能访问临时数据和计数出口，不读取真实环境、启动客户端或建立外部连接。

```powershell
python -B -X utf8 spikes/provider_subscription/demo.py
python -B -X utf8 -m unittest discover -s spikes/provider_subscription -v
```

| 场景 | 操作 | 判定依据 |
|---|---|---|
| 选择与检查 · US-002 1–7 | 对两台虚拟设备独立检查两个角色；外部 A、Worker B、特殊任务 C，并行运行再开一张普通单；注入同名异账户、无效指定 | 预检 0 次发送；Router A、普通 B、特殊 C、后续 B；全局不变，指定失败不降级，未知不冒充原生 |
| 接单与恢复 · US-016 1–6 | 云端认证失效时投递同一事件 3 次，恢复后再让 Worker 离线；注入不可控备用、冲突、缺失、延迟和矛盾证据 | 仅 1 个有效决定、1 张工单；Router 只答已知事实。未授权目标 0 次接收，补账 0 次重发，矛盾冻结路径 |
| 固定与交接 · US-016 7–10 | 甲继承 A，外部改 B，乙继承 B；模拟重启、换机、A 不可固定。手动仅改甲的 Worker，测试仍在运行；撤销一条引用，另一条含模拟密钥 | 改选前甲到 B 为 0 次。改选后新会话能复述收窄后的指令，沿用原测试 ID。首包无完整历史，召回无密钥、无越权摘要或原文 |
| 许可 · US-016 11、12、16 | 授权项目甲 Worker，连续两张工单，再换角色、项目和账户；在准备后发送前撤销并重启。另测人工停止、迟到回执 | 合法两单只授权一次；三种预算状态下越权或撤销后新增付费发送均为 0。已发只核对，停止后不恢复 |
| 预算 · US-016 13–15 | 逐条送入预算样例；并发争用、模拟发送前后崩溃及跨期迟到结算；仅提醒改严格；另给一份配置设置仅提醒 | 对比决定、提示及新增预留；重投不重扣、未知不释放、迟到回原账。严格不超放，另一配置超支或未知只提醒。验证等效硬限额时加入未覆盖的备用路径作反例 |

**并发试验复现条件**：每轮使用空的临时 SQLite 账本、同一配置和周期、上限 300。让两个独立连接在屏障后按不同请求键各申请 200，在同一写事务内完成查重、求和、条件写入并提交。重放成功键后关闭并重开连接，再用第三个键申请 200。重复 25 轮，每轮应仅 1 条预留、总额 200，第三次申请被拒。后续实现还须在真实进程中强制中止和重启，不能用关闭连接代替。

## 获准后：真实验收矩阵

1. 维护者明确允许测试设备、客户端、账户、项目和数据范围。先核对接入方式是否受支持；禁用额外付费和未批准回退。不要求粘贴密钥。只做配置检查时模型调用数必须为零。
2. 按[规格四种组合](spec.md)分别在本机（F01）与自有云（F04）执行，共 8 组、16 份角色记录。每组都要有真实订阅用量归属，转发订阅单列。F03 未证明撤权和停止前不开放真实写入。任一组合没有授权、证据或可控路径，标记未通过及原因，不替换为模拟或付费调用。
3. CC Switch、Magpie 各做一组同客户端不同来源对照。重复并行选择和 A 改 B 的过程，核对改选前后实际去向、隔离、全局配置未被 Sovra 改写。若无法保证隔离，验收应观察到暂停，而非将请求发往未知目标做探测。
4. 只在另有显式付费授权、可控成本及脱敏核对方式时验证真实账单。仅提醒测试用合成费用触发阈值，不为验收耗尽真实额度。结果按时间、设备、版本、角色、工作/请求代号、选择层、预期与实际路径、用量证据类型、状态和差异记录；不提交原始响应、账号、项目内容或登录态。

## 证据记录 · 2026-12-12

| 层级 | 结果 | 不能据此声称 |
|---|---|---|
| 规格与契约 | 追踪检查 `OK`；16 条静态预算样例一致 | 已执行真实权限判断或已实现预算控制 |
| 单独的 SQLite 可行性试验 | 25/25 轮满足预期，见[调研](research.md) | 已验证进程崩溃、多机并发或真实限额 |
| F02 离线用户旅程 | 未实现，未执行 | F01 已有演练可代替 F02 |
| 真实客户端、管理工具与端到端验收 | 未执行 | 已支持用户当前配置、订阅或付费路径 |
