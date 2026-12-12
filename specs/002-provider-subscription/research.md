# F02 技术调研：哪些事情能在发送前确认？

2026-12-12 · [规格](spec.md) · [实施计划](plan.md) · 依据为上游文档与本地合成数据，不是用户环境的运行记录。

结论：**选择了谁、允许发给谁、最终由谁扣费，是三个不同的问题。** 前两个在发送前解决，第三个要在调用后凭证据核对。估价不回答第三个问题，也不能单独满足严格预算。

## 1. 客户端身份与订阅证据（FR-001–003、007）

**决策**：由运行客户端的 Runner 核对有效认证，只返回脱敏代号和能力。只读检查不启动模型轮次、不刷新登录、不执行项目钩子或自定义凭据脚本。若做不到只读，回报未知。实际用量另按请求归集。

**依据**：

- [Codex 认证](https://developers.openai.com/codex/auth/)与 [app-server 的账户协议](https://developers.openai.com/codex/app-server/#auth-endpoints)提供身份、套餐和用量线索。候选为 `account/read`（`refreshToken: false`）、`account/rateLimits/read` 和运行中的 `thread/tokenUsage/updated`。账户类型、限额窗口和 token 数量都不能单独证明一次请求的最终费用。不得保存返回的邮箱或整份原始响应。
- [Claude Code 认证优先级](https://code.claude.com/docs/en/authentication#authentication-precedence)说明：在本地 `-p` 模式下，环境里的 API Key 可优先于订阅登录。结合 [CLI 状态](https://code.claude.com/docs/en/cli-reference)与实际启动环境核对，不能用交互终端里看到的登录代替。官方[用量说明](https://support.claude.com/en/articles/17154008-monthly-api-credits-for-max-ultra-and-team-plans)区分订阅登录与使用 Console 密钥自行启动的 `-p`；后者有赠送额度也不等于原生订阅。
- [Claude Code 非交互说明](https://code.claude.com/docs/en/headless)指出 `total_cost_usd` 是客户端估算，恢复会话还可能包含过去的用量。解析 `stream-json` 时按事件类型与会话关联；不能每次把累计金额相加。

**舍弃的方案**：不以工具未报错、登录状态、模型名、共享账户的总量变化或另一角色的账单判定通过。只有请求关联可靠、能区分服务方、账户和计费类别的证据才可核实；套餐扣减归属不清则保留待核实。

**部署限制**：在用户控制的设备上使用获准的官方客户端，不把本机登录态搬到云端。OpenAI 在上述 app-server 文档中区分本地/开源场景与托管服务，[自托管 VM 指南](https://developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms)描述的是另一套授权流程，不能据此推断任意云 Runner 已获许可。实测前逐环境核对适用的接入方式；不满足条件的组合保留缺口，不换成 API 凑数。

## 2. 外部管理与单任务隔离（FR-001–004）

**决策**：首次选择保存配置身份与允许的路径集合。后续调用必须能约束实际出口，包括代理、重试、备用模型、账户轮换和故障转移。单次读到的选中项不是固定路由的能力。

| 上游材料（固定到查阅的提交） | 能用来设计什么 | 仍须验证什么 |
|---|---|---|
| [CC Switch 路由与故障转移](https://github.com/farion1231/cc-switch/blob/74136b06f997d59f3f5847bb4529596e30b52ba9/README.md#local-routing--failover) · [独立启动记录](https://github.com/farion1231/cc-switch/blob/74136b06f997d59f3f5847bb4529596e30b52ba9/CHANGELOG.md) | 共享代理的后续请求会受切换及故障转移影响；部分类型有独立启动机制 | 目标客户端版本能否在不改全局配置的情况下持续固定 A，包含会话恢复和代理改选后的下一轮 |
| [CC Switch 统计说明](https://github.com/farion1231/cc-switch/blob/74136b06f997d59f3f5847bb4529596e30b52ba9/docs/user-manual/zh/4-proxy/4.4-usage.md) | 路由日志与 CLI 会话统计不是同一来源，会话统计不能确定具体供应商 | 能否从获准的记录中按请求关联真实上游和计费凭据 |
| [Magpie 参考手册](https://github.com/yetone/magpie/blob/df5ea9863ce03f993b00e5eba9eb3da111dd92a5/docs/reference.md) | 有账户池、备用路由及 `X-Magpie-Account` 单账户选择机制；网关金额按估价计算，未知价格可不计，并发可能超出 | 客户端能否逐次传递限定条件，网关能否排除未获准路径，实际账户是否有请求级证据 |

**舍弃的方案**：不轮流改全局配置再恢复，不从代理地址推断底层服务，不因同时安装两个管理工具而拒绝。能证明原池内所有路径仍受约束时允许池内轮换；只能观察、不能约束的路径可展示但不得发送任务。

## 3. 付费授权与严格预算（FR-005、007）

**决策**：许可决定能否付费，预算只控制已获准的消费。所有使用这份配置的任务共享同一账本。严格模式需要可证的整次费用上界和原子预留，或同范围、同周期、无法绕过的硬限额。首轮**没有认定任何真实路径具备硬限额**。仅提醒须主动选择；金额未知不填零。

**依据**：[Claude Code CLI 的 `--max-budget-usd`](https://code.claude.com/docs/en/cli-reference)按估价控制，允许超出，且不包含恢复前的开销。Magpie 的估价预留也不是结算保证。[OpenAI API 项目预算](https://help.openai.com/en/articles/9186755-managing-projects-in-the-api-platform)可以只监控，也可以启用强制限制；官方说明强制生效存在延迟，仍可能略微超支。因此单凭该设置不能证明严格不超额，也不能证明 Codex 订阅扣减。限制轮数、估算输出长度都不能涵盖不受控制的子请求。付费路径如果不能在每次实际发送前检查撤销，三种预算状态下都不可用。

**本地可行性试验**：[SQLite 写事务](https://www.sqlite.org/lang_transaction.html)可串行化单文件上的预留。Windows、Python 3.13.5、SQLite 3.49.1，两个独立连接在屏障后同时申请 200，余额 300；`BEGIN IMMEDIATE` 后按请求键查重、求和并决定是否写入，提交后用新连接复核。25/25 轮仅一笔预留，重复请求不增记，新连接仍拒绝第三笔 200。只验证这种竞争条件，不证明进程崩溃、跨机一致性或实际费用。

**舍弃的方案**：不为每个 Runner 发一份完整余额，不先发后扣，不按超时释放不明调用，不把提醒升格为严格保障。账本覆盖该配置经 Sovra 发送的费用，不承诺限制其他客户端的独立支出。若共用账户使范围无法分辨，严格模式暂停。

## 4. 会话切换与失败恢复（FR-004、006、007）

**决策**：使用[架构第 4、5、8 节](../../orca-claude-codex-architecture.md)已有的事件、工单、尝试和工具调用标识。切换前封住旧会话的新发送，核对已发动作，按目标权限生成交接单；仍运行的工具按原 ID 跟踪。后续召回重新鉴权。迟到用量可补账，但不能让旧会话恢复写权限。

**依据与取舍**：完整会话既含不适合新接收方的内容，又不能代替工作区状态。不迁移客户端会话目录，不因回执丢失重放，不用数据库提交冒充外部已接收。无法核实的操作保留在原记录上，阻止依赖它的步骤，而非新开一张工单。
