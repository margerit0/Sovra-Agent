# Runner 接续与核对契约 v1（提案）

[数据模型](../data-model.md) · [时序样例](handoff-cases.json) · [F03 控制](../../003-task-control-recovery/contracts/task-control.md) · [F02 供应商](../../002-provider-subscription/contracts/provider-routing.md)

这是 Engine 与受信设备间的逻辑契约，**不是可调用的公开服务**。本地和远程入口执行相同的校验。设备通过已配对的身份连接；设备标识、连接代次和角色权限必须与当前认证上下文匹配。以下所有标识和内容均为合成数据。

## 传输与消息

云端采用 Runner 主动连出的双向认证 WSS。全本地使用进程内通道。协议主版本不符拒绝派工；同版本允许忽略未识别的非控制附加字段，未知动作、权限或必需字段缺失一律拒绝。首轮拟将单条控制消息限制在 64 KiB，正文走受限引用，优先处理撤权、停止及核对。队列满时显式拒绝或退回待发，不得静默丢弃控制事件。

```json
{
  "v": 1, "id": "evt-17", "type": "offline_notice",
  "device_id": "pc", "generation": 7,
  "body": {"reason": "sleep"}
}
```

外层字段固定；`generation` 由 Engine 分配，初次注册通过认证握手取得，不能凭设备自报提升。设备事件按 `(device_id, generation, id)` 和内容指纹去重，重连后业务动作还需按原业务标识核对。同键异文拒绝并留审计。只有落账才返 `recorded`，它不表示已执行、已验证或已退出。

| 消息与方向 | 必须携带或核对 | 输出和禁止行为 |
|---|---|---|
| `register` / `capabilities` / `heartbeat`，设备 → Engine | 认证身份、角色能力、可用名额、工作区引用；首轮注册不接受旧代次作为授权 | 返回当前连接代次与允许能力。心跳不是写许可；恢复时先核对旧调用。 |
| `offline_notice`，设备 → Engine | 当前代次、`sleep` 或 `voluntary`；不是用户聊天文字 | 生效后立即评估接续。意外断开由 Engine 自行记录 `loss_id` 和期限；设备不得自定计时起点或宣布自己获得接管权。 |
| `assess` / `start_assignment` / `resume_assignment`，Engine → 设备 | 角色、逻辑会话、尝试、代次、配置引用、当前授权、检查点和输入游标；评估另带规则版本 | 仅接受一个有效尝试。先复核允许的服务、账户与费用，不随换机改用本机的新默认配置。 |
| `deliver_input` / `report` / `event` / `attention`，双向 | 输入序号、指令版本、当前尝试、进展和证据引用 | 送达与已处理分开；旧报告只保留可核实的事实。问题交回 Router 按受众答复，Worker 不直发外部渠道。 |
| `interrupt_assignment` / `stop_assignment`，Engine → 设备 | 目标尝试和生效代次、控制决定及范围 | 不可将断线计时当作强停计时。暂停与永久停止按 F03 区分，退出需独立证明。 |
| `request_tool`，会话 → Engine → 工作区设备 | 下例的业务字段，原工作区身份、操作权限与预期版本 | 先保存原调用，待领取时及实际交给工具前复核。断线只保留有效待办；不在云端当前目录执行本机请求。 |
| `cancel_tool` / `reconcile` / `tool_result`，双向 | 原工单、原调用、原操作、执行设备和证据来源 | `requested` 不是 `exited`。按原标识返回未启动、运行中、已结束或未知。换机不能更换业务键重跑。 |
| `evidence_read`，会话 → Engine | 工单、引用、当前角色、目标服务方、用途和受众 | 逐次核权、核清理状态。返回获准的必要脱敏片段或不可用原因，不泄露本机路径、凭据或跨单正文。 |

```json
{
  "v": 1, "id": "dispatch-8", "type": "request_tool",
  "device_id": "pc", "generation": 8,
  "body": {
    "ticket_id": "T1", "attempt_id": "a9", "epoch": 9,
    "instruction_rev": 3, "operation_id": "verify-login-v3", "call_id": "c12",
    "workspace_ref": "pc-work-1", "expected_ref": "content-32", "action": "test_login"
  }
}
```

示例为 Engine 已解析权限后发往目标设备的消息。`action` 是允许的项目动作引用，不接受会话提交的任意路径或自由命令。真实对话不能伪造 `offline_notice`、退出、用量或授权事实。

## 仲裁规则

- **意外断线**：对受影响的在办角色记录首次确认时间，默认 `due_at = detected_at + 30s`。重复断线不刷新；等待期间收到同一代次有效通知可提前。明确通知的额外等待为 0，不等于 0 秒内已启动模型。全本地模式不创建换机意图。
- **同刻到期与重连**：按 Engine 的持久提交顺序仲裁。先认证恢复则取消尚未完成的交接；已完成交接则旧端只回报事实。等待资源时仍需核查当前授权和代次。旧计时器不得作用于新一轮断线。
- **最终交付**：保存意图不等于允许启动。最终接收方核对当前执行权及原业务键。实际交付点不能证明与撤权的先后时，禁用该路径；已不可撤回的调用只核对，不宣称已回滚。远程连接断开后禁止用缓存授权启动新的外部动作。
- **错误与恢复**：`stale_generation`、`stale_attempt`、`not_authorized` 和 `workspace_changed` 不盲重试；`outcome_unknown` 等待原操作核对。`provider_unverified` 或 `no_capacity` 记录原因，路径恢复后再复核。`evidence_purged` 不从旧缓存恢复正文。`id_conflict` 隔离同键异文。

## 维护者入口

直接控制需要当前可信身份和目标工单；恢复还需本次暂停标识，定向取消需原调用标识。状态答复至少列明两个角色的实际位置、原工作区设备、最新目标、验证版本、所等操作、接续期限或受阻原因。设置断线等待时长以秒计，设置全局或项目级证据保留时长以天计；两者是独立设置。未授权、未送达和未核实不得显示为已生效。

## 样例约定

[12 组时序](handoff-cases.json)各自独立，以云端协调、一个当前有效的本机会话、可用云端名额和已获准配置开始，除暂停与停止仅适用于执行角色外，其余各例分别套用到接单与执行角色。`events` 按 `[相对秒, 事件]` 给出，同秒按数组顺序提交。`lost` 为首次或重复失联，`sleep`、`voluntary` 是当前代次的有效通知，`old_sleep` 是旧代次通知，`deadline` 是原定时器回调而非授权，`reconnect` 表示已认证恢复。`handoff_at` 为首次且唯一有效交接的逻辑时间，空值表示不交接；`holder` 为最终有权推进的位置，空值表示无推进权，不代表命令已退出。样例不模拟客户端启动耗时。
