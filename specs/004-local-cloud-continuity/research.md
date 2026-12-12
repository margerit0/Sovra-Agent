# F04 技术研究：换机会话，保留原工作事实

2026-12-12 · [规格](spec.md) · [项目级选型](../../docs/tech-stack.md) · [实施计划](plan.md)

**证据边界**：本页区分官方接口、设计推论和本机试验。[F02 的声明检查](../002-provider-subscription/quickstart.md#adr-004-客户端接口检查)只运行版本、帮助和协议导出命令，没有执行账户查询、真实模型轮次或项目写入。各项决定以[选型总览](../../docs/tech-stack.md)为准。

## 1. 谁判断失联，何时交接（FR-001、002、007、009）

**选择**：由当前部署唯一的 Engine 为每次失联建立记录；有效休眠或主动离线通知使记录立即到期，意外断线记录首次确认时间和当时配置的宽限期。重连与交接竞争同一条记录，不能各自作决定。

**依据**：Windows 的 [Modern Standby 网络与暂停限制](https://learn.microsoft.com/en-us/windows/compatibility/desktop-activity-moderator)意味着不能把“系统会发事件”当作“远端一定收到了”。主动离线可先停止领取、发送通知并等待持久化确认；合盖无法保证做到。只以 Engine 实际收到、通过认证且仍关联当前连接的事件为准。丢失通知按意外断线处理。恢复时先检查连接代次和旧失联记录，避免挂起前的消息影响新连接。

**排除**：一丢心跳就启动另一会话会放大短暂断线；固定等待又会延迟明确休眠。客户端自报时间、反复断线重置期限、每次重新上线自动切回均不采用。检测连接失效的耗时、接续等待和新客户端启动耗时分别记录，不能把 30 秒写成端到端完成承诺。

## 2. 后端、存储和派发（FR-002、003、008、009）

已采纳 [Go 单模块](../../docs/adr/001-backend-runtime.md)。按已采纳的 [ADR 002](../../docs/adr/002-storage.md)，唯一活动 Engine 在所在主机的本地磁盘上管理 SQLite，采用 WAL、完整同步与短写事务。事务内只做校验、状态变更与待发登记。传输方案见 [ADR 003](../../docs/adr/003-runner-transport.md)。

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

### 停止与历史查询竞争

US-005 要求获准的停止立即撤权，US-020 要求断线重连不能恢复旧操作。上面的顺序试验在写入前已经结束查询，不能回答历史读取仍在进行时，停止能否提交。

2026-12-12 在 Windows 上分别用 Python 3.12.16（SQLite 3.53.1）与 Python 3.13.5（SQLite 3.49.1）运行[隔离试验](../../spikes/sqlite_stop/test_stop.py)。每次用一个新建的临时库和两条连接。甲先读取代次 8 的有效工单，按下表释放或保留事务。乙以 `BEGIN IMMEDIATE` 尝试将授权置为无效、代次增至 9、清除待办。每组重复 10 次，锁等待设为 50 毫秒。两版本结果相同，表中为**每个版本**的计数。

| 日志与同步 | 甲已结束读取 | 甲保留读事务 | 甲已持有写事务 |
|---|---|---|---|
| DELETE + FULL（原提案） | 10 次提交 | 10 次 COMMIT 忙 | 10 次 BEGIN 忙 |
| DELETE + EXTRA | 10 次提交 | 10 次 COMMIT 忙 | 10 次 BEGIN 忙 |
| WAL + FULL | 10 次提交 | 10 次提交 | 10 次 BEGIN 忙 |

每次忙时显式回滚，释放锁后重读仍是原状态。WAL 下乙已提交时，甲的旧快照仍显示有效，结束读取才看到撤权。关闭全部连接再打开，所有已撤权用例中，按旧代次登记待办均更新 0 行。另在 WAL + FULL 下让写进程跳过正常清理退出。提交前退出保留原三项，提交后退出保留撤权、代次 9 和零待办。[复现命令与边界](quickstart.md#历史查询期间停止工单)。

原提案的回滚日志可能让历史查询拖延停止。提高同步级别无法消除这类锁冲突，因此改用 [WAL](https://sqlite.org/wal.html)，由独立读连接提供短快照，写入口优先处理控制请求。长读仍会阻碍检查点，另一个写者仍会阻塞停止。SQLite 3.49.1 仅作历史对照，处于官方列出的 WAL-reset 风险范围。试验在同一线程安排两条连接的操作，没有触发并发写入与检查点的竞争，不能据此放行旧版本。

## 3. 云端会话怎样操作本机代码（FR-003 至 008）

按 [ADR 003](../../docs/adr/003-runner-transport.md)，本机 Runner 主动连出，控制消息使用 WSS，正文按需使用独立的 HTTPS 连接，两条路径都采用双向 TLS 认证。客户端进程仅在其所在设备通过受限工具桥提交请求。Engine 将操作路由至唯一工作区。测试提交成功先返回调用标识，后续查询、输入和取消独立于命令是否结束。工具桥不接受模型自报的机器、授权或费用许可。

### 控制消息与大块输出

原提案的“控制帧优先”有歧义。[RFC 6455](https://www.rfc-editor.org/rfc/rfc6455.html#section-5.5) 定义的协议控制帧不包含工单指令。[候选 Go 库](https://pkg.go.dev/github.com/coder/websocket#Conn.Writer) 同一时刻只允许一个消息写者。对向发送互相独立，同向写入要排队。该库的[默认读取上限](https://pkg.go.dev/github.com/coder/websocket#Conn.SetReadLimit)为 32 KiB，低于契约拟定的 64 KiB，正式接入须显式设置并测试。

2026-12-12 在 Windows、PowerShell 7.7.0、.NET 11.0.0 上运行[本机回环试验](quickstart.md#大块输出期间发送停止通知)。使用 [.NET WebSocket](https://learn.microsoft.com/en-us/dotnet/api/system.net.websockets.websocket.createfromstream) 在本机 TCP 上直接交换消息帧。暂停正文读取，分别测试两个方向、两种连接方式、两种消息大小，每组 10 轮。最初使用 64 KiB 发送缓冲时，发送任务可能提前完成，无法证明写者仍被占用。改为请求零发送缓冲，逐轮检查实际发送状态，不从缓冲设置推断结果。

| 正文方向 | 共用连接：哪个写者被占用 | 独立连接：恢复正文读取前 |
|---|---|---|
| Runner 上传日志 | 20 次都在上传未完成时收到停止标记；Runner 写者仍忙，排空正文后发回执 | 20/20 次停止标记与回执均送达，上传仍未完成 |
| Runner 下载差异 | 20 次均观测到 Engine 写者仍忙；排空正文后才发停止标记并收回执 | 20/20 次停止标记与回执均送达，下载仍未完成 |

同一方向改用一系列独立小消息，可以在两条消息之间优先发控制消息，但前提是正在发送的消息能够结束。本次 4 MiB 组均在第一条消息、64 KiB 组均在第二条消息观测到发送未完成。这个条数取决于环境，不是协议阈值。64 KiB 此处是合成二进制块大小，不是对 JSON 大小限制的验收。

共用连接遵守 [.NET 单写者约束](https://learn.microsoft.com/en-us/dotnet/api/system.net.websockets.websocket.sendasync)，没有并发调用两个发送操作。试验观测到的是写者仍忙；等待正文排空后才调度同向标记是测试安排，未测量排队延迟。独立连接也使用 WebSocket 帧，只验证连接隔离，没有测试 HTTPS、TLS 认证、代理或 Go 库，也未据此给 gRPC 与 HTTP 轮询做性能排名。

### 两条连接怎样核对同一设备

按 [Go TLS 配置](https://pkg.go.dev/crypto/tls#Config)，`VerifyPeerCertificate` 在会话恢复时不会再次调用，`VerifyConnection` 则会。拟在常规证书链与服务名校验之外复核配对和信任版本。握手只核对连接建立时的身份；撤销后还要主动断开旧连接，并在每次操作和正文访问时核权。两条路径都应禁止跟随重定向，不能沿用 [HTTP 客户端](https://pkg.go.dev/net/http#Client)的默认跳转策略。以上是实现要求，尚未实测。

### 客户端接入

[ADR 004](../../docs/adr/004-agent-integration.md) 已确定会话接口。[逐机使用条件与局限](../002-provider-subscription/research.md#adr-004-两款客户端的使用边界)由 F02 维护。F04 验证换机时必须复核目标设备的独立登录、实际路由和受限工具，不把本机结果外推到云端。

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
