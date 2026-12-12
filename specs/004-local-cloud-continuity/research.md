# F04 技术研究：换机会话，保留原工作事实

2026-12-12 · [规格](spec.md) · [项目级选型](../../docs/tech-stack.md) · [实施计划](plan.md)

**证据边界**：本页区分官方接口、设计推论和本机试验。没有启动真实客户端、读取个人配置、使用模型额度或提交真实写入。下述研究不代表整体技术栈已获批准，各项决定以[选型总览](../../docs/tech-stack.md)为准。

## 1. 谁判断失联，何时交接（FR-001、002、007、009）

**选择**：由当前部署唯一的 Engine 为每次失联建立记录；有效休眠或主动离线通知使记录立即到期，意外断线记录首次确认时间和当时配置的宽限期。重连与交接竞争同一条记录，不能各自作决定。

**依据**：Windows 的 [Modern Standby 网络与暂停限制](https://learn.microsoft.com/en-us/windows/compatibility/desktop-activity-moderator)意味着不能把“系统会发事件”当作“远端一定收到了”。主动离线可先停止领取、发送通知并等待持久化确认；合盖无法保证做到。只以 Engine 实际收到、通过认证且仍关联当前连接的事件为准。丢失通知按意外断线处理。恢复时先检查连接代次和旧失联记录，避免挂起前的消息影响新连接。

**排除**：一丢心跳就启动另一会话会放大短暂断线；固定等待又会延迟明确休眠。客户端自报时间、反复断线重置期限、每次重新上线自动切回均不采用。检测连接失效的耗时、接续等待和新客户端启动耗时分别记录，不能把 30 秒写成端到端完成承诺。

## 2. 后端、存储和派发（FR-002、003、008、009）

**选择**：推荐 Go 单模块，控制面本机磁盘上的 SQLite 为业务事实来源。首轮采用单写者、短事务、回滚日志和完整同步，事务中只做校验、状态变更与待发登记。将可重放的时序夹具与 Go 的最终实现分开。语言和传输的替代方案见 [ADR 001](../../docs/adr/001-backend-runtime.md)、[ADR 003](../../docs/adr/003-runner-transport.md)。

**依据**：[Go 版本记录](https://go.dev/doc/devel/release)列出 2026-12-08 发布的 1.27.5；[os/exec](https://pkg.go.dev/os/exec)可按可执行文件和参数启动进程；[database/sql](https://go.dev/doc/database/execute-transactions)提供事务边界。[modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)提供无需 CGo 的驱动，列出 Windows、Linux amd64。正式构建需固定依赖并核验其内嵌 SQLite 版本、事务模式、并发锁和恢复表现；本次没有用该驱动跑测试。

[SQLite 事务说明](https://www.sqlite.org/lang_transaction.html)区分读快照与写事务，单库一次只有一个写事务。**单写者不排除旧读取**：计时器若把查询结果直接放进队列，查询结束到派发之间仍可能发生撤权。应在同一写事务内按当前代次、失联编号、期限和可执行状态条件更新；只有实际更新一行时才登记唯一待发意图。事务提交后，执行端仍须复核。

**本机反例**：Windows，Python 3.13.5 标准库，SQLite 3.49.1，临时文件、两个连接，`journal_mode=delete`、`synchronous=2`。连接甲读取一条到期候选，乙提交下列变更，甲再竞争交接。详见[复现步骤](quickstart.md)。

| 乙先提交 | 只看旧快照的候选数 | 甲条件更新登记数 | 再次登记数 |
|---|---:|---:|---:|
| 无变化 | 1 | 1 | 0 |
| 原设备已重连 | 1 | 0 | 0 |
| 永久停止 | 1 | 0 | 0 |
| 已是另一次断线 | 1 | 0 | 0 |
| 已由另一方交接 | 1 | 0 | 0 |

另在更新代次和登记意图后、提交前回滚：保留原代次 8，意图 0 条。**这只验证 SQL 顺序和回滚，不是并发压力、断电、网络或真实撤权证明**。不共享数据库文件，不让本机与云端各自判定同一工单的执行权。若将来需要多个控制节点同时写入，再评估 PostgreSQL 与领导权机制。

## 3. 云端会话怎样操作本机代码（FR-003 至 008）

**选择**：本机 Runner 主动建立双向认证的加密连接。客户端进程仅在其所在设备通过受限工具桥提交请求；Engine 将操作路由至唯一工作区。测试提交成功先返回调用标识，后续查询、输入和取消独立于命令是否结束。工具桥不接受模型自报的机器、授权或费用许可。

**依据与门槛**：

- [Codex app-server](https://developers.openai.com/codex/app-server/)支持线程和轮次控制，`turn/steer` 需要匹配活动轮次；它不是取消某个工具调用的接口。无活动轮次时保留新输入，在下一有效轮次处理。`account/read` 与用量信息只作线索，须按 [F02](../002-provider-subscription/research.md) 核对真实归属。
- [OpenAI 认证说明](https://developers.openai.com/codex/app-server/#auth-endpoints)明确区分本地或开源应用与托管服务。[自托管 VM 文档](https://developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms)描述的授权迁移不等同于本项目要求的逐机独立登录。不能从“自有服务器”推断任意接入都获准。云端方案须先确认适用的官方路径，不代管或跨机复制登录态。无适用路径则 AC-02 至 AC-04 的相关组合保持未通过。
- [Claude Code CLI](https://code.claude.com/docs/en/cli-reference)的双向 `stream-json` 和输入回显不等于读入改令。[认证顺序](https://code.claude.com/docs/en/authentication#authentication-precedence)说明非交互路径中环境密钥会影响选择；[套餐用量](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan)区分订阅登录与 Console 密钥。遵循[原版客户端和身份边界](https://code.claude.com/docs/en/legal-and-compliance)，不得提取或转交登录令牌。先核对无人值守使用条件，再实测。
- 两端都要求验证：关闭未受控的项目工具及其他写入路径；模型只能读获准证据；全量测试未结束时能在同一会话消费改令并取消原调用。不能仅凭环境变量、客户端名、进程存活或文本回显判定。无法限制额外出口的组合只做无副作用核验。

**排除**：不以交互终端文本作决策协议，不把模型服务 SDK 当作订阅凭据，不把 CC Switch 或 Magpie 的代理地址视作实际服务方。继承配置和故障转移必须延续 [F02 契约](../002-provider-subscription/contracts/provider-routing.md)。任何无法约束的备选线路默认阻断。

## 4. 旧操作、停止、证据和渠道（FR-006 至 010）

**选择**：独立跟踪会话、操作和工作区写入。对每一项可能已有外部影响的操作先核对，再决定是否允许新动作。操作标识与会话生命周期无关。

- [Windows Job Object](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects)的[活动进程计数](https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-jobobject_basic_accounting_information)及 [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html) 的递归 `populated` 可作为受控任务树的证据候选。须先证明启动即受管、没有脱离或共享，封住新增工作后再核对；不能证明远程写入或外部系统已停止。暂停不能触发 [systemd 的超时强停](https://www.freedesktop.org/software/systemd/man/latest/systemd.kill.html)。
- [GitHub PR 查询](https://docs.github.com/en/rest/pulls/pulls)可按源分支、目标分支和状态找候选。再核对目标仓库、来源仓库、提交和交付标识，包含已关闭的 PR。权限不足、尚未可见、结果不唯一或单次空查询均不足以断言未创建。沿用 [F01](../001-issue-to-result/spec.md) 的默认补丁交付，不默认开启发布。
- 授权后的必要正文单独保留，基础记录只存摘要、适用版本和引用。清理先禁止从所有引用读取，再删除正文并核对；失败显式重试，不能把逻辑不可见当作已物理清除。恢复备份时先应用清理记录，不承诺删除第三方保留副本或用户已取得的成果。

**排除**：没有跨 SQLite、客户端、文件系统和远端渠道的共同事务。租约超时、心跳、关掉父进程或收到取消回执均不等于写入结束。无法证明控制先于实际外发时，该执行路径不得开通真实写入，不把不确定窗口改称“恰好一次”。
