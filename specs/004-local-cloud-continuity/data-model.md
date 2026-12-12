# F04 数据模型：一次换机，三种独立身份

[规格](spec.md) · [计划](plan.md) · [消息契约](contracts/runner.md)

沿用 [F02 绑定与预算](../002-provider-subscription/data-model.md)和 [F03 授权与操作](../003-task-control-recovery/data-model.md)。下表描述逻辑记录，不是生产迁移脚本。**连接变了不必换会话；尝试变了不另起原命令；会话换机不改工作区。**

| 记录 | 最小字段 | 唯一性与校验 |
|---|---|---|
| Device 受信设备 | `device_id`, `cert_ref`, `trust_rev`, `roles`, `workspace_refs`, `disabled_at` | 只绑定获准的设备证书，不保存设备私钥。工具能力不能推导出会话资格。撤销信任后现有控制连接和正文许可同时失效。 |
| Connection 连接 | `device_id`, `generation`, `trust_rev`, `observed_at`, `state`, `capability_rev` | Engine 为每台设备递增分配控制连接代次，仅一个当前值。独立正文连接复核同一设备与代次，不产生新代次或更新心跳。旧连接的迟到证据经当前受信通道上报，不恢复旧连接的派工权。 |
| Loss 一次失联 | `loss_id`, `device_id`, `generation`, `reason`, `detected_at`, `grace_s`, `due_at`, `state` | 同一连接首次失联建一条；Engine 记录时间及配置快照。有效通知可提前到期，重复消息不得延长。 |
| Continuation 接续 | `loss_id`, `role_ref`, `prior_epoch`, `state`, `next_epoch`, `decision_ref` | 唯一键 `(loss_id, role_ref, prior_epoch)`。一个设备可同时影响 Router 和多张工单，各自决定；不能只以设备或工单去重。 |
| RoleSession 角色会话 | `role_ref`, `thread_or_ticket`, `attempt_id`, `epoch`, `device_id`, `session_ref`, `binding_rev`, `cursor`, `slot` | Router 按逻辑主会话，Worker 按工单分别限一个有效尝试；每个客户端会话引用只在所属设备有意义。 |
| WorkspaceBinding 原工作区 | `ticket_id`, `workspace_ref`, `device_id`, `identity_ref`, `base_ref`, `content_ref`, `writer_epoch` | 工单唯一绑定，真实身份及内容均需核对。写保护按工作区而非单个会话互斥；不以路径、分支或同一提交替代。 |
| Operation 原操作 | `operation_id`, `ticket_id`, `call_id`, `attempt_id`, `epoch`, `instruction_rev`, `workspace_ref`, `expected_ref`, `state`, `cancel`, `receipt_ref` | `(ticket_id, operation_id)` 表示同一业务副作用，`call_id` 关联一次派发的原事实；改换尝试不能重置二者。 |
| LocalReceipt 工具端事实 | `device_id`, `ticket_id`, `operation_id`, `call_id`, `fingerprint`, `state`, `ownership_ref`, `result_ref` | 原设备按 `(ticket_id, operation_id)` 独立保存；同键同文返回原事实，同键异文隔离。失去本机记录时不能把“查不到”当作未执行。 |
| Evidence 详细证据 | `evidence_id`, `ticket_id`, `project_ref`, `origin_ref`, `version_ref`, `scope_ref`, `body_ref`, `expires_at`, `state` | 正文与摘要分开，引用不可直接读取。每次展开按当前工单、角色、目标服务及受众复核，含脱敏状态。 |
| Transfer 正文传输 | `transfer_id`, `device_id`, `generation`, `ticket_id`, `direction`, `purpose`, `content_ref`, `version_ref`, `size`, `digest`, `scope_ref`, `expires_at`, `state` | 引用只对应指定内容与方向。传输许可有独立期限，不能延长证据保留期。每次请求复核权限，控制连接失效后旧许可不可用。校验通过才发布一次。 |
| RetentionPolicy 期限 | `scope`, `scope_ref`, `revision`, `days` | 已配置的项目期限优先，其次全局，最后 30 天。按工单结束时生效的规则记录适用期限及来源，作为待评审的实现约定。 |
| Delivery 交付 | `effect_id`, `ticket_id`, `audience_ref`, `result_rev`, `target_ref`, `state`, `receipt_ref` | 确认按来源请求，结果按工单、目标、版本去重。PR 对应唯一发布意图，查询不得创建新 PR。 |

## 状态与提交规则

1. **连接与失联**：`online → suspect → recovered / due`。有效休眠或主动离线通知直接进入 `due`。等待期间旧执行端无权脱机发起新动作。重连须重新认证，按旧连接代次关联未完成的失联，先同步事实。若已交接，只核对，不自动切回。时钟不可靠时不得据此授予新执行权。
2. **交接**：`pending → cancelled / waiting_capacity / assigned / held`。到期事务核对失联、角色、原代次、当前授权、业务阶段、暂停与最新指令。先废止旧推进权，再决定能否创建新尝试；缺路径或名额保留一条等待记录，之后再核权。变更和待发登记一起提交。连接恢复与到期互斥；无效定时器不改新一代状态。未到期时的已处理输入不得重放，未处理输入保留原顺序。
3. **操作与写保护**：`queued → dispatching → running → terminal`，回执缺失进入 `unknown`，只按原标识核对；`confirmed_absent` 需可信反证，不是超时。取消请求与退出状态独立。失联时仍可能写入的操作不释放冲突保护。旧尝试只补历史事实，不推进输入位置、不生成新命令或成功交付。
4. **详细证据**：在办、等待、暂停和受阻不启动结单倒计时。正常结束或永久停止时设定期限。`available → inaccessible → purged`；到期即拒绝正文访问，不等清理任务完成。提前清理走相同路径，失败继续拒读并重试。正常重开须先按 F03 核权，不能复活已清理证据或重置旧正文期限。需要的内容已经清理时显示缺口，重新取证必须有独立授权。
5. **投递**：`ready → sending → received / unknown`。已发送但回执丢失先查原目标，确认未发生且仍获准才可补发。撤权后不得发送旧结果，仍可补记外部已发生的事实。清理详细证据不删除基础记录、用户已取回的交付物或操作去重依据。

## 故障后恢复顺序

先恢复信任、规则、暂停、停止、费用许可与清理状态；再核对连接、失联期限及原调用，恢复会话和输入位置；最后放行符合条件的派工及外发。Engine 重启不假定设备仍离线或已经在线；保留原失联期限，重验连接并使旧执行权失效，不能额外再等一个完整宽限期。新会话只交接已授权事实及历史引用，不复制登录态或完整客户端目录。
