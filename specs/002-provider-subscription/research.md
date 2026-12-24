# F02 技术调研：哪些事情能在发送前确认？

2026-12-12 · [规格](spec.md) · [实施计划](plan.md) · 区分上游文档、已安装客户端的接口声明和合成用量试验。没有启动真实模型会话或核验个人登录。

结论：**选择了谁、允许发给谁、最终由谁扣费，是三个不同的问题。** 前两个在发送前解决，第三个要在调用后凭证据核对。估价不回答第三个问题，也不能单独满足严格预算。

## 1. 客户端身份与订阅证据（FR-001–003、007）

**决策**：由运行客户端的 Runner 核对有效认证，只返回脱敏代号和能力。只读检查不启动模型轮次、不刷新登录、不执行项目钩子或自定义凭据脚本。若做不到只读，回报未知。实际用量另按请求归集。

**依据**：

- [Codex 认证](https://developers.openai.com/codex/auth/)与 [app-server 的账户协议](https://developers.openai.com/codex/app-server/#auth-endpoints)提供身份、套餐和用量线索。候选为 `account/read`（`refreshToken: false`）、`account/rateLimits/read` 和运行中的 `thread/tokenUsage/updated`。账户类型、限额窗口和 token 数量都不能单独证明一次请求的最终费用。不得保存返回的邮箱或整份原始响应。
- [Claude Code 认证优先级](https://code.claude.com/docs/en/authentication#authentication-precedence)说明：在本地 `-p` 模式下，环境里的 API Key 可优先于订阅登录。结合 [CLI 状态](https://code.claude.com/docs/en/cli-reference)与实际启动环境核对，不能用交互终端里看到的登录代替。官方[用量说明](https://support.claude.com/en/articles/17154008-monthly-api-credits-for-max-ultra-and-team-plans)区分订阅登录与使用 Console 密钥自行启动的 `-p`；后者有赠送额度也不等于原生订阅。
- [Claude Code 非交互说明](https://code.claude.com/docs/en/headless)指出 `total_cost_usd` 是客户端估算，恢复会话还可能包含过去的用量。解析 `stream-json` 时按事件类型与会话关联；不能每次把累计金额相加。

**舍弃的方案**：不以工具未报错、登录状态、模型名、共享账户的总量变化或另一角色的账单判定通过。只有请求关联可靠、能区分服务方、账户和计费类别的证据才可核实；套餐扣减归属不清则保留待核实。

**部署限制**：OpenAI 的 [app-server 认证说明](https://developers.openai.com/codex/app-server/#auth-endpoints)明确排除商业或托管服务使用该认证，不能把本地或开源应用的说明直接套用到自有云。另一条 [Sign in with ChatGPT 接入路径](https://developers.openai.com/siwc/token-sharing-open-source/codex-app-server)由应用管理授权和续期，[自托管 VM 指南](https://developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms)还涉及转移本地凭据。这不等于用户在各机独立登录原版客户端。当前不采用凭据迁移；在核实个人自用部署的适用路径之前，相关云端组合保持未通过，不用 API 补缺口。

### ADR 004 两款客户端的使用边界

[ADR 004](../../docs/adr/004-agent-integration.md) 采纳的是会话接口，不是对所有运行位置的许可判断。以下是选择及其可被推翻的条件。

**Codex**。按 [app-server 协议](https://developers.openai.com/codex/app-server/)，启动后先完成 `initialize`、`initialized`，再按明确的线程 ID 启动或恢复。`turn/steer` 对应当前轮次；`turn/interrupt` 针对整轮而非其中某个测试。若改令与轮次结束交错，先核对输入是否已被接收，不能在旧轮和新轮各发一次。按安装版本导出协议，不以在线文档中的可选能力代替本机证据。

本机 `codex-cli 0.177.1` 的默认 `thread/start` 没有 `dynamicTools`，另导出 `--experimental` 才出现。故先选[受限 MCP 工具](https://developers.openai.com/codex/mcp/)，不依赖实验字段。`CODEX_HOME` 用于选择配置和会话目录；[凭据存储](https://developers.openai.com/codex/auth/)还可能使用系统密钥库，不能用目录不同证明账号隔离。`refreshToken: false` 不是零网络或零副作用保证，本次没有执行账户查询。

**Claude Code**。按 [CLI 参考](https://code.claude.com/docs/en/cli-reference)优先验证 `-p --input-format stream-json --output-format stream-json --verbose`，恢复时指定原 `--resume` ID，不能按最近会话猜测归属。`--replay-user-messages` 仅作输入回执。先在空白工作目录核查 `--restricted`、`--tools ""`、`--strict-mcp-config` 与指定工具桥的组合；不得把 `--allowedTools` 当作移除其他工具的清单。还需检查托管设置、钩子、插件、子进程和其他联网能力，禁止跳过审批。

[非交互运行说明](https://code.claude.com/docs/en/headless)指出 `-p` 会跳过工作区信任提示，`--bare` 则不读取 Claude.ai 订阅登录。两者都不能作为“既隔离又使用订阅”的证明。[官方使用边界](https://code.claude.com/docs/en/legal-and-compliance)区分用户自行运行原版客户端和第三方代取或转交 OAuth 凭据。[套餐说明](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan)也区分订阅与 API 用量。不能从个人本机可用推定云端托管、无人值守或第三方转发获准。

**仍未解决的风险**：`--restricted` 只加载受管设置和显式传入的设置。如果此举使外部选择失效，不得静默改用其他配置。Sovra 的工具桥能拒绝一项工具请求，不代表能拦住客户端内部的下一次模型请求。真实联验必须能观察并约束重试、备用路由、自动追加额度和撤权后的新发送。无法在不接管凭据的前提下满足要求时，阻断对应配置并重新评审，不自行放宽 US-016。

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

## T025 实施取舍 · 2026-12-13

本次未重新选择技术或查询真实账号。设备接入采用受信装配端逐项登记的脱敏元数据文件，复用既有 Observation 字段，文件不承担 Profile 偏好、许可或绑定状态。选择这种边界是为了在没有读取私人配置、运行凭据脚本或刷新身份的授权时，仍能实际验证文件解析、引用隔离和真实账本落账。不能把合成文件中的声明当作管理工具或个人登录的真实证据。

未采用扫描 HOME、猜测客户端目录、读取 CC Switch/Magpie 私库或把原始日志自动“脱敏”的方案；也不通过代理地址和模型名补齐实际服务。输入须在受信接入端形成明确、已脱敏的元数据，格式校验只负责拒绝常见误传，不识别任意秘密。未知和读取失败分别保存，原绑定只从原 ID/修订查询，避免解析失败变成原生回退或恢复时重新继承。具体字段及失败码见[接入契约](contracts/provider-routing.md#t025-的获准文件接入边界)。

## 生产规划复核 · 2026-12-13

复核的是公开文档，未运行客户端或查询账号。未发现需要改选 ADR 004 的依据；分别保留以下阻断条件：

- [Codex app-server](https://developers.openai.com/codex/app-server/) 将面向本地或开源应用的认证与托管服务区分开。按当前轮次关联改令，不能从线程可恢复推断云端登录适用，亦不能仅凭限额变化认定某次调用使用了指定套餐。
- [Claude Code 非交互模式](https://code.claude.com/docs/en/headless)提示 `--bare` 将来可能成为 `-p` 默认值。按实际版本同时验证订阅来源与隔离，不根据是否手写该参数推断。按[认证顺序](https://code.claude.com/docs/en/authentication)核对非交互环境，按[官方使用边界](https://code.claude.com/docs/en/legal-and-compliance)区分本人在原版客户端登录与代用户处理身份；不能以改造客户端、托管登录或替用 API 补齐证据。

## T027 默认协议支持范围 · 2026-12-13

仅只读取得 OpenAI 官方仓库的 `rust-v0.177.1` 标签（提交 `68bee04c62461278e97c4b88a9b04770aaa8539b`），未运行客户端或查询账号。依据为[默认 ClientRequest schema](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/app-server-protocol/schema/json/ClientRequest.json)、[初始化类型](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/app-server-protocol/src/protocol/v1.rs)、[轮次类型](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/app-server-protocol/src/protocol/v2/turn.rs)、[线程类型](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/app-server-protocol/src/protocol/v2/thread.rs)和[输入、审批类型](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/app-server-protocol/src/protocol/v2/item.rs)。这些是公开声明的核对，不保证本机当前安装版本，亦不核销 T040。

默认 schema 必需 thread/resume.threadId，turn/start.threadId/input，turn/steer.threadId/input/expectedTurnId，turn/interrupt.threadId/turnId；turn/start 与 turn/steer 均包含非实验字段 clientUserMessageId。UserMessage 的 clientId 可关联这个原输入代号，不必按正文相似度猜测送达。默认 thread/start 不包含 dynamicTools；resume 的 history/path、分页与额外实验能力不作为本轮依赖。

适配器只接受明确提供且与支持基线一致的客户端版本。InitializeResponse 没有独立协议版本字段；userAgent、codexHome 和创建原线程时的 cliVersion 都不作为当前安装兼容性的证明。未知版本或缺少本轮需要的字段保持不兼容，不换 SDK、启动 codex exec 或启用 experimentalApi。使用唯一 clientUserMessageId 与原内容指纹核对正向接收证据；历史缺项、轮次结束及 token 数都不能证明输入未送达或已处理。

为跨重启保留未知输入，本轮在既有 Store 追加有界检查点，不建立第二套配置、工作身份或费用账本。审批只记录关联和指纹；显式 decline/cancel 不授予工具权限，accept、会话级许可及策略修订仍由后续受控工具路径处理。本阶段不提供真实进程、MCP 桥或最终模型出口。

## T041 当前精确 Codex 默认声明 · 2026-12-20

2026-12-20 的补证窗口单独获准对已核同一原版文件作一次默认静态导出。实测版本 `0.179.0-alpha.5.1`，文件 SHA-256 为 `3f3cf63676a1904bdaeebd3cfa55e6d112f81b3612f4eb1244ac6995a488a9bd`；333 份类型归档 SHA-256 为 `247558071a3cbbfa5ff5332f122396919fe50bac2d733489b50e8e8c9dfb0400`，完整范围及原退出见 [T040 补证](quickstart.md#f02t040-codex-默认响应与通知声明补证)。这些是该具体程序的公开静态类型，不是最新通用版本、运行行为或身份验证。

七个当前请求、初始化与线程/轮次响应、六类消费通知、三类审批的字段与当前默认文本消费相符。原 clientUserMessageId、可选 clientId、text/text_elements、四种轮次状态、五项必需 token 字段及 decline/cancel 均有声明。版本仅在受信宿主元数据中明确提供，不由响应 userAgent 或创建线程时的 cliVersion 替代。

ThreadStartParams、ThreadResumeParams 声明非实验 approvalsReviewer。其枚举含 user、auto_review 与兼容值 guardian_subagent，公开说明指出合适的 OpenAI 会话可以默认自动审查。因此本次兼容须显式请求 user，并核原响应的审批策略、审查者和沙箱，不能只增加版本字符串。该精确默认 SandboxPolicy 的 readOnly.networkAccess 缺省 false；显式网络 true 或扩大沙箱不接续新输入。

用户已选择对此精确对象做隔离兼容开发。T041 保留原版本和未知版本拒绝，共用两处版本检查，以合成协议和独立测试进程验证。原版客户端、操作系统隔离、真实身份及出口仍未证明，不启动模型、自动审查者或真实工具。

## T028 双向文本协议支持范围 · 2026-12-13

只读取得 Anthropic 官方 Python SDK 仓库 `v0.2.190` 标签对应提交 `ffa7c116e4b18aefad5c3683b2222df2b5094277` 的公开源码；[版本声明](https://github.com/anthropics/claude-agent-sdk-python/blob/ffa7c116e4b18aefad5c3683b2222df2b5094277/src/claude_agent_sdk/_cli_version.py)固定配套 Claude Code **2.1.337**。本轮仅用源码声明设计原版 CLI 协议，不安装或调用 SDK，也不启动客户端。历史 2.1.339 帮助检查只能证明当时的参数声明，不据此声明当前设备兼容；其他版本须另行核对，不能静默升级或换 SDK。

[公开消息与控制类型](https://github.com/anthropics/claude-agent-sdk-python/blob/ffa7c116e4b18aefad5c3683b2222df2b5094277/src/claude_agent_sdk/types.py)、[双向控制实现](https://github.com/anthropics/claude-agent-sdk-python/blob/ffa7c116e4b18aefad5c3683b2222df2b5094277/src/claude_agent_sdk/_internal/query.py)、[用户消息写入](https://github.com/anthropics/claude-agent-sdk-python/blob/ffa7c116e4b18aefad5c3683b2222df2b5094277/src/claude_agent_sdk/client.py)和[CLI 参数构造](https://github.com/anthropics/claude-agent-sdk-python/blob/ffa7c116e4b18aefad5c3683b2222df2b5094277/src/claude_agent_sdk/_internal/transport/subprocess_cli.py)用于核对：stream-json 输入带 type=user、message、parent_tool_use_id、session_id 和可指定的 uuid；控制请求以字符串 request_id 和 request.subtype 关联，响应嵌在 response 内，不是 JSON-RPC。初始化为 control_request/initialize；权限为 can_use_tool，原 tool_use_id 独立于请求号；control_cancel_request 仅撤销该权限请求。

恢复使用明确原 `--resume=<session_id>`，首次使用明确 `--session-id=<session_id>`，均不使用 continue 或无值 resume。权限请求本身没有必需的 session_id，关联来自受信流的固定会话和已核对的工具声明，不能套用 Codex thread/turn。否定响应为 control_response/success，内层 behavior=deny，不传 updatedInput、updatedPermissions、会话授权或跳过审批。未知工具和能力保持阻断。

ResultMessage 的 uuid 是结果号；user_message_uuid/user_message_uuids 可关联原输入，但可能缺失、仅有部分或在中途合并多个输入，不能按“最近发的请求”分摊。输入回显仍须核对原 UUID、原会话和内容指纹；没有充分正向证据时保留 unknown。累计金额和 token 声明按客户端快照保存，缺失为 null；恢复可能包含以前开销，不重复相加、相减或结算到单请求。会话重置会改变会话并清零累计值，本轮将其阻断，不以清零释放原输入、冻结或费用。

本轮不读取会话目录或账户，不实现历史发现。若默认协议没有返回足够的原输入或当前会话证据，只能等待受信流补充，不能发探测输入或重放整轮。客户端声明、bound、Trusted 和可恢复都不提供模型发送或消费许可；真实进程、工具隔离及最终出口仍待 T029、T034、T040 等任务。

## T029 MCP 与进程装配取舍 · 2026-12-14

固定依据 MCP 官方仓库提交 **f440e1ea5997b8d47a736435652f99ccb7b5eeed** 的 2025-11-25 规范：[生命周期](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/f440e1ea5997b8d47a736435652f99ccb7b5eeed/docs/specification/2025-11-25/basic/lifecycle.mdx)、[stdio 传输](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/f440e1ea5997b8d47a736435652f99ccb7b5eeed/docs/specification/2025-11-25/basic/transports.mdx)、[取消](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/f440e1ea5997b8d47a736435652f99ccb7b5eeed/docs/specification/2025-11-25/basic/utilities/cancellation.mdx)、[工具](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/f440e1ea5997b8d47a736435652f99ccb7b5eeed/docs/specification/2025-11-25/server/tools.mdx)及[类型声明](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/f440e1ea5997b8d47a736435652f99ccb7b5eeed/schema/2025-11-25/schema.ts)。只读公开资料，采用固定子集；不把它称为设备当前版本或最新兼容性证明。

实现独立核对初始化顺序、能力、请求/通知、JSON 类型不同的 ID、逐行 UTF-8 和取消关联。服务器只声明 tools，客户端只允许空能力，不依赖采样、任务、插件、资源、HTTP 或实验 dynamicTools。规范允许工具通过不同交互方式暴露；本桥只登记原意图并返回 call_id，实际执行由受信 Runner 另交付，复用 F01 原账本与有效尝试。MCP 取消仅结束协议等待，不用它证明原工具退出。

采用受信 Go ProcessLauncher 能力与两套独立、有界 stdio，不从配置或模型选择任意程序和环境。测试启动实际无账号二进制，使用临时私有目录、合成环境和临时 Git 工作区；真实原版启动器没有默认实现，缺证据保持 ErrSessionDisabled。私有目录、工具列表、参数或提示词都不证明原版客户端能够禁用内建工具、钩子、插件、子进程及其他出口。没有通过更换 SDK、PTY、客户端改造或直接 API 消除这一真实准入缺口。

会话约束复用原 UsageRequest、Binding、Codex/Claude 检查点和 Assignment。首次 Codex thread 仅从该原请求的精确检查点接入，无目标参数、不搜索最近会话；首次连接后来产生检查点不会被恢复标志误拒绝。工具仍须有原输入正向接收证据，unknown 不重发。没有新增迁移或第二份会话账本；停止、冻结、旧尝试和恢复库继续由原 Store 检查。

本轮反例实际捕获初始化响应写入返回竞争、首次连接的检查点限制、返回切片污染缓存、活动角色共用会话、畸形取消误关连接、非法 Wait 阻塞和目录替换后登记等问题。接收、发送与工具交付分开；桥断开前后以原 dispatching 接收点区分尚未执行与迟到事实，不自动重启原工具。现有出口锁对冻结与有界交付排序，长期工具管理、费用许可、最终模型出口和联装分别仍归后续任务。

## T030 许可与规则修订取舍 · 2026-12-14

本阶段只维护费用许可和预算规则，不查询真实账号、客户端或账单，也不重新选择技术。复用原 Profile、完整 Route tuple、WorkRef/Binding 和 Store.write；迁移 **013** 追加当前记录、脱敏历史和共同的管理操作去重空间。没有第二套配置或费用账本，没有 Window/Charge、费用上界或最终模型出口。

选择完整的 `(role, project, purpose)` 范围组合，避免角色、项目和用途各列被重新配对；一条许可必须覆盖本次使用场景的所有付费 tuple。原工作和项目从原 Trigger/Ticket 关系取得，配置及候选路径从原 Binding 最后提交的核对取得，用途由受信 Engine 明确提供。返回的 grant_id/revision 只是当时的费用匹配，不是可缓存的发送能力；原 Policy/Mandate、有效尝试和 T031–T034 的预算、出口检查仍独立。

管理身份采用私有 context 键与不可导出的 Go 能力字段，默认无身份，变更意图拒绝 JSON 反序列化。实际人工认证归 T038，本阶段不能以“受信 Go 装配”声称同系统账号或自动进程已经得到隔离。仅维护者明确意图可以创建、收窄、撤销或改规则；审计中的 actor 和 UTC 生效时间来自 Store 提交时的上下文与时钟，立即生效，不增加未来排程。

操作指纹只包含原维护者、动作、目标、预期修订及规范化意图，不能让后来配置的客户端、显示元数据、账户或修订重新解释原操作。相同 operation_id 重投返回当前修订，收窄/撤销后不返回旧有效许可；同键异义拒绝，未命中原操作的旧修订拒绝。新授权仍须明确且完整的 Profile 与其中的付费 tuple。收窄和撤销从权威旧许可核对身份及子集，不依赖客户端或当前配置可用；预算只以稳定 profile_id 管理规则。这样原配置不可用也能撤销，不能因此向新账户转移许可。

BudgetPolicy 将尚未设置的 revision=0/off 与有历史的显式关闭分开。启用时金额为非负整数，精度明确可空，币种、周期和 IANA 时区必填；Go 内嵌时区资料作为两端后备。设置金额而未选模式取 strict，每次 advisory 修订均需要本次主动选择证据，不能沿用旧模式或把未知金额填零。day/week/month 只定义规则枚举，窗口及跨期金额归属由 T032 实现；模式、周期、币种或时区变化不重置用量、在途或未知费用。

首批 provider、Store 和集成反例分别在缺实现时实际失败。追加行为反例实际捕获配置元数据变化破坏原操作去重、收窄/撤销不必要地依赖完整可用配置，以及非法预算读取返回半份视图，修复时保留失败日志。进程夹具使用无账号测试二进制，在 grant/narrow/revoke/budget 的历史写入后、提交前以 101 退出，提交后以 102 退出；重开只核对原操作。独立回环接收端只验证费用范围匹配与零越权接收，不能拿它证明严格预算已控住真实扣费。完整命令和最终证据见 quickstart 的 T030 章节。

## T031 预算判定取舍 · 2026-12-14

规则和原请求分别复用 T030、T026。核对端把一个期间、一个单位下的金额汇成一份证据。每份上界或硬限额再独立核对原请求、完整路径集合、规则修订、期间和单位。期间只比较受信引用，不在判定里计算日历边界。任一金额均保留未知与明确零的区别。按剩余额度减法比较，避免非负整数相加回绕。

只用一种完整证明计算新增预留建议。选择硬限额时，外部证据须能独立说明整个期间的已用和并发在途，且均不得少于本地已知数。即使拿不到本地单次上界，也能据此保守占用硬限额的剩余额度。两份证明混用时暂停核对，避免绕开较紧的约束。实际服务是否覆盖所有出口、能否同步拒绝超额，仍待单独授权验证。

仅提醒采用含本次的全期预测，历史覆盖不足时保留未知。新增反例发现局部预测低于阈值会漏掉该提示，现已保留已达阈值和无法估算两项独立事实。去重放在纯判定之外，调用方按一次核对批次共享集合，重复判定不丢诊断，也不重复产生提醒。跨重启去重需由后续持久记录承担，本轮没有增加数据库或真实投递。

## T032 费用窗口和证据归属

先在写锁内核对当前原请求，再汇总其他请求，最后调用 T031。这样两个请求即使拿着相同的旧余额，也只有先提交的占用能改变下一笔可用额。复查原请求排除自身，重投不会重复扣款。单一活动 Engine 的进程互斥和写事务仍由 ADR 002 约束。

仅按修订分账会使改模式或换时区重新取得额度。按相交窗口保守计入旧占用，在长周期改短周期时可能多暂停一段时间。硬限额多出的计数保留到期，代价是外部提前解除的在途无法立即复用。对未归期旧证据保留缺口，避免无凭据折算或按零补账。

用纽约春秋换时、阿姆斯特丹跨周、上海闰年二月及圣保罗午夜跳时实测日界。直接构造不存在的当地零点会落到前一日，改用时区偏移分段找到日期首次到达的时刻。按独立发送事实归期，账单迟到、重投或工作停止均只补原事实。进程退出验证提交前后可见性，未模拟硬件断电或跨机写入。

## T033 准备事务与执行权

原 Trigger 在建单前后具有同一工作键，不能仅凭工作键和绑定决定用途。建单前重读运行中的 Eval，沿用 F01 的 Policy 版本与 Gate。建单后按有效 Mandate 和当前工单状态处理，Worker 再核对完整 Assignment。只读与补丁强度分开映射，避免把修复费用许可用在其他用途。已登记的评估请求不能改为进度请求。

设备观测与账本许可针对同一组完整候选。先校验原配置，再按集合比较最新绑定核对与本次观测，最后逐项核实本次披露范围。路线重排不影响结论。合法池内轮换可以保持候选集合不变。集合变化时先重新 Bind 原配置，避免用先前较窄的候选集合核对新的付费备用。观测时间只用于拒绝早于绑定核对的快照，无法证明设备在真正交付时仍在线。

独立调用 ReserveCharge 后再提交准备可能留下孤立占用。复用同一 write 的 reserveCharge，注入准备写失败后窗口及占用都回滚。撤权与准备按原账本的写事务排序。先准备再撤权时保留已登记的占用，撤权后重投不能新增。真实交付时的排序、发送意图和未发证明仍须 T034 另验。

## T034 交接与控制顺序

如果写完意图就交给独立队列，撤权可以在入队之后、实际接收之前先提交。T034 允许在意图与最终检查之间提交控制操作，直到最后接收才结束仲裁。复用活动 Engine 的跨进程独占和 Store 的单写连接。最后一次核对在新事务内完成，提交成功后保留同一连接，直到进程内接收方同步核对有限文本并计数。任何停止、许可或规则变更都必须经过同一写者。先提交的变更在复核中可见，后提交的变更无法越过已完成的交接。接收不等待网络、进程或回执，回执另写。

此结论依赖单活动 Engine、单写连接以及固定的进程内接收方。增加写连接、使用可变代理、允许后台重试或引入真实客户端均需重新证明顺序。不能将持有连接延伸到远程 I/O。原版启动器保持禁用。

反例表明只看用量摘要会漏掉另一份可能已发凭据。用意图对应的检查序号检出新事实。仅凭原请求号也无法区分旧轮次的未发证明，因此要求关联轮次并先排除活跃交接。原用量历史、独立凭据和发送记录共同核对，回执缺失不重发。

## T035 修订与在途核对取舍

直接更新原绑定行会破坏旧用量、冻结和协议检查点的三字段外键，也会让迟到账单读到新配置。因此迁移 017 保留表名、旧引用和完整快照，改为按工作/角色/修订追加；当前选择只取最高版及该版的核对，原请求仍按自己的修订读账。父表重建先延迟检查，显式检查全部外键后结束延迟，不关闭 foreign_keys。带两种旧协议、许可、预算及 200 占用的 016 夹具通过升级；缺失旧引用时整次迁移回滚，不能以结束延迟掩盖缺口。

冻结与改选之间不能把检查端或网络放进写事务。先在原单写者保存管理操作、持久冻结与暂停，再由受信端提供本次目标观测，最后重读工作控制版本、发送、协议和工具。T034 的最终合成接收持有同一写连接，冻结不能插进其已提交的接收窗口；冻结先提交时旧接收被拒绝，意图与回执之间则须先核清。工具端沿用 T029 的有界出口锁，不终止或重启原工具。

客户端 accepted 只证明接收，不能用它消除原模型发送的不确定性。追加反例实际发现 accepted 且无独立 sent 时被换版，以及未来观测被放行；修正后同时保留原占用并暂停。已发且费用未结算可以切到获准目标，但迟到费用和差异仍属旧修订。旧准备、会话恢复、输入与桥的新动作重比当前修订，迟到事件只能补事实。一次核对至多 256 个原请求，超限保持暂停，不截断后声称已核清；同版客户端检查点只展开一次。

改选操作号与许可、预算共用原管理去重空间。成功只追加指定角色，失败保留旧版和冻结；进程中断按原操作暂停，重投不再执行检查，新的明确意图才可重核。此阶段不搬会话目录或工作区，不生成 T036 交接内容，不开放 T038 管理通道、T039 联装或真实出口。单活动 Engine、固定合成接收和受信检查能力的结论不能外推为原版客户端、自有云或跨机验收。

## T036 回归诊断的取舍

两次 Windows 原源码失败发生在不同阶段。启动器把具体错误交给生产监督器后只剩通用中断提示。另一次已启动，但父进程读不到 step-2。子进程即使返回 0 也可能先遇到管道 EOF。现有 overlay 能区分部分分支，普通全量运行没有这些记录。继续增加同类诊断样本无法找回历史现场。

本次在桥测试夹具中按启动序号分开留存父端与两个子进程的记录，失败时随测试输出。子进程使用独占创建的临时文件，避免诊断占用协议管道或覆盖同目录的其他启动。只观察现有调用，成功路径不持续输出，不为取证改变生产错误或增加等待。首要验收是合成故障能否可靠区分。自然故障能否再现、是否与 T036 有关分别判断。双端反例验证了同一 PID 的两次合成启动能分开核对，诊断文件无法创建时原脚本读取失败仍退出 99。写入诊断可能改变时序，一次通过不能证明故障消失。

## T036 来源投影与撤权过滤取舍

本任务沿用已采纳的 Go、原 Store 和 T035 修订，不查询新的上游资料或真实账号。现有账本持有工单、指令修订、报告、工具与模型请求；没有通用日志读取或新的输入消费入口。交接只从原事实生成有界索引，再由受信来源明确提供短摘要、分类片段和依赖。指令投影必须对应当前修订及原输入，缺少映射保持缺口，不为 T036 实现 F03 的输入处理或 T037 恢复。

资料内容与权限分开。默认无读取许可，单条完整目标许可覆盖所有候选 tuple，不从费用许可、维护身份、配置名或缓存推断数据可读。派生摘要声明全部来源，每次递归复核；来源不明、不可用或撤权时同时过滤原文与摘要，下一跳也不泄露。仅按明确公开/敏感片段分类，不把通用正则称为任意密钥检测器。旧交接只是已披露事实，不能授权再次读取，也不能收回接收方已经取得的内容。

为处理初次交接与展开中的交错，资料读锁覆盖当次过滤至同步接收；原 Store 在最后短事务重读并比较控制、绑定和来源事实，提交成功后保留单写连接直到固定合成接收完成。正文与分类处理在事务外。该范围没有网络、客户端或异步队列；真实出口必须另行证明，不能扩展持锁时间到远程 I/O。缺证按待办依赖处理，独立的已知事实仍可披露。

T035 的双端前置首跑、五组 race 各 10 次以及 120 个原受测文件摘要已重新核对。本次未复现历史 WSL TestModelExitOnce/metered 的准备阶段 grant_denied；原首跑失败、源码不改的复跑通过和根因未定位结论均保留，不将其归因于时钟或报告为已修复。新增证据使用 t036 前缀，不覆盖原记录或缓存。

Windows 两次历史失败的上层错误都不足以确定根因。第一次在启动器返回错误后由 `SessionSupervisor.Start` 统一返回 `ErrSessionUnknown`，角色和 MCP 的启动错误都可抵达该分支。第二次发生在调用 `Execute` 和修改返回切片之前。夹具读脚本失败、读回复断管、发布标记失败均可令父进程等不到 `step-2`，即使子进程退出码为 0 也不能确认标记已发布。故障注入只验证这些分支的可观察结果。历史临时根没有留存标记，缺少当时的启动错误、子进程退出和桥统计，无法从耗时或后来的资源采样反推。未证实 T036 引起故障，保留原实现、断言和全量门槛。

[同次启动跟踪](quickstart.md#t036-同次启动跟踪)按临时目录摘要关联启动器与两个夹具，再核 PID 和时间。80 对启动均成功。16 次缓存用例中，父进程在读到标记前共遇到 210 次文件不存在，未观察到改名成功记录之后仍报找不到文件。两个进程 Wait 返回时上下文均已取消。清理阶段的 Kill 错误与启动阶段的 Start 错误分开统计。采样中有 32 对与 Engine 子进程同时出现，仍未触发历史错误。轮询会漏短进程，记录事件也会改变时序，不能据此排除历史资源或调度问题。

[三包进程时序](quickstart.md#t036-三包进程时序)核对了此前未选入的 Store 独占与重启夹具。本次两者的启动至等待返回区间都落在两条目标用例之间，无法验证它们与目标同时运行时的表现。两条目标用例先后使用同一 MCP 进程号，按目录摘要、子进程入口和父进程等待结果可区分。启动器错误发生在角色 PID 校验之前，缓存用例等的是各自目录内的标记，没有证据把 PID 复用解释为历史故障。

[五包调度核对](quickstart.md#t036-五包调度核对)针对原三包试验没有覆盖的启动顺序。本机 Go 1.27.5 的 `cmd/go/internal/test/test.go` 在 `runTestActor.Act` 中先等待上一包放行，再关闭自己的 `r.next`，之后才在 `cmd.Run` 前计时。输出顺序由打印依赖另行约束。`cmd/go/internal/work/exec.go` 中 `Builder.Do` 用三个工作协程同步执行本次 `-p 3` 的动作。因而可以估计包动作放行之间的最小间隔，不能据此还原进程创建或夹具入口时刻。

两次全量外层耗时扣除 integration 后至多余 43.054 和 38.552 秒，均短于各自的 Engine 和 Store 包耗时。假定同次测量可比、无隐藏重试，两包在 integration 放行时都还占用槽位。契约包在这两包之后取得放行，必须先完成才能让出第三个槽位。更早放行的 Runner 在契约包放行时也必须已完成。由此 Engine 比 integration 至少早放行 Runner 和契约包两段耗时之和，Store 至少早放行契约包那段耗时。该推算只使用调度顺序、时长和槽位上限。历史记录缺少各包从放行到实际启动的时间。

五包实测中，角色启动与临时仓库操作的调用区间确实相交，仍未发生启动错误。另有一轮系统采样的轮首时间比其中一个子进程的创建时间早 3 毫秒，说明同轮采到不能当作精确的同一时刻。按同次启动保留各自入口、管道、标记及等待记录。没有依据修改 T029、T035 或 T036 的运行行为。

## T046 Windows 原生约束与观测

B19 使用受信宿主登记的 Windows amd64 PE 和独立合成进程，沿用 T042–T044 的原会话、桥与最终账本检查。实现通过 AppContainer 共享应用组 opt-out、唯一 registryRead 能力、禁止子进程和 Win32k/扩展点/动态代码/映像加载限制、独占 Job、精确目录 ACL 与显式标准管道建立边界。原令牌的有界 TokenSecurityAttributes 必须返回 WIN://NOALLAPPPKG=1，普通 AppContainer 的缺失或非 1 值均明确拒绝；另核原用户、包 SID、唯一能力、权限、默认 DACL 和低完整性，不用访问差分代替身份。

当前 Go 合成运行库在零能力对照中因 Winsock 初始化 10093 使文件 I/O 失败；加入唯一 registryRead 后必要线程和文件 I/O 正常。系统禁网、四种传输的独立接收端及私有服务零新增分别验证。这一受测能力不能外推为所有原版客户端已兼容，也不签发账号或发送许可。

原 CREATE_NO_WINDOW 的合成最小 PE 和 Go 程序均于入口前退出 0xC0000142。只改 DETACHED_PROCESS 后进入预定入口，保留其余策略。Windows 对三项私有环境路径的系统重写只允许当前角色和精确配置的派生路径。后续远程 GetThreadDesktop 在暂停态返回零；保留 Win32k 禁用时目标加载 USER32 返回 1114，移除该策略的单因素诊断才可查询原私有桌面名。产品保留策略，以父端原桌面对象的名称、保护 DACL、低完整性标签，目标的原桌面参数和内核限制共同核验。CreateDesktop 把 GENERIC_ALL 映射为 0xf01ff，按映射后权限比较。名称、ACL、标签反例在创建前拒绝，核准对象正常进入入口并退出 17。

清理失败的实测反例保留角色原退出 17，同时阻断释放占用；解除原镜像的文件占用后只接续剩余清理。已完成资源从待清理集合移除，未知仍保留原句柄。各次首错、单因素副本、原退出和清理记录只留本机 .sovra/b19-84ec5c8/，不把诊断副本当作产品验收。

Windows race 的原合成目标在完整策略下退出 STATUS_DYNAMIC_CODE_BLOCKED (0xc0000604)。同源码的普通目标通过原生产约束，父端的启动、核验、原桥、撤权及最终接收仍由 race 覆盖；夹具构建使用同一公开 Go 工具链，关闭私人 Go 配置、网络下载和 VCS，模块只读。原无输出退出被父端输出写端副本掩盖，修正为确认退出后关闭原副本、先核原码，再有界解码。保留首次挂起、原时限与后续独立对照，不覆盖原失败。
