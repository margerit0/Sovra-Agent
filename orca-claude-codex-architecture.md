# Sovra Agent 架构与需求

Sovra 用可恢复的 Router 主会话协调工单，每张工单由自己的 Worker 跟进。Router 和 Worker 各自选择个人订阅的 Codex 或 Claude Code。两者都可以在联网的本机或自有云主机上运行。云端 Worker 可以在电脑休眠后继续处理工单，依赖本机未提交改动或专用工具的步骤等电脑上线后接续，其他工单可以使用已授权的托管机器或按需创建的环境。

## 1. 已确认需求

**设计原则：用户明确提出的需求优先，其余设计默认向 DeepSeek Super Agent 对齐。** 这条原则同样适用于以后新增功能和本文尚未覆盖的细节。做取舍时，先参考《Super-agent 设计探索》描述的行为，再用 DSH 公开原型核对具体机制。若参考设计与已确认需求冲突，以用户需求为准，只调整受影响的部分。[设计文章](https://mp.weixin.qq.com/s/zoS7GlReWPhfCjENGxXCdg) · [DSH 架构](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/007-architecture.md)

Sovra 自建 Engine，参考 Orca 管理官方客户端进程和会话的方式，实现个人订阅调用及两种部署。[Orca Bots](https://orca.dev/docs/bots)

- 个人使用，使用自己的 Codex 和 Claude 登录态
- 第一版同时提供云端控制面加本地开发环境，以及全本地模式
- Router 默认优先使用 Codex 订阅额度，API 可以作为备用
- Router 和 Worker 各自选择 Codex 或 Claude Code，可以使用同一种客户端，也可以混用。订阅模式使用个人账户登录官方客户端，直接模型 API 是另行启用的选项
- Router 有可恢复的主会话，按事件唤醒，负责接单和跨工单协调。每张工单由自己的 Worker 跟进
- 用户在自有云主机上分别登录官方客户端。Router 和 Worker 均可调用云端的 Codex 或 Claude Code，各自的 Provider 和会话位置独立配置
- Worker 默认持续执行，将关键决定、结果和需要协助的问题交给 Router。Router 统一对外回复，并保留各渠道共享的工单进展
- Worker 并发数可配置。普通 Slot 满时，另有一个 Slot 供人工追问或状态查询唤醒已有工单
- 需求不绑定后端技术栈。F01–F04 的实现选择及评审状态见[技术选型](docs/tech-stack.md)与[生产架构提案](docs/system-architecture.md)

云端模式由云端 Engine 管理工单、会话和工具请求。Worker 会话和开发环境分别选择。每张代码工单绑定一个权威 worktree，位置可以是个人电脑、托管机器或按需创建的环境。全本地模式使用同一协议，所有组件在本机运行。

## 2. DSH 概念映射

| DSH 概念 | 本项目实现 |
|---|---|
| Source | GitHub（F01 从 Issue 开始，F05 跟进 PR）、飞书（F05），以及 Sovra 扩展的 Webhook 和定时任务（F08） |
| Trigger | Source 产生的不可变事件 |
| Thread | 同一事件流的有序上下文，可关联多张 Ticket |
| Subscription | Ticket 对 Thread 的订阅，区分负责处理追问和只读上下文 |
| Main Session | Router 主会话，协调多个 Thread 和 Ticket |
| Eval | Gate 加 Router Assessment |
| Decision | accept、stop、ignore、unavailable |
| Mandate | 接单时固定的授权范围、强度、Policy 版本、来源及发送者、准入依据和命中规则 |
| Ticket | 一项被授权的工作 |
| Assignment | Ticket 和 Executor 的一次绑定 |
| Executor Session | Codex 或 Claude Worker 会话 |
| Channel | GitHub 评论、PR、飞书原对话或其他回复地址 |
| Report | Worker 的结构化状态 |
| Attention | 需要用户决定的具体问题 |
| Runner | 执行环境和 Provider 连接，属于基础设施层 |
| Watchdog | 由主系统外的定时器唤醒的独立会话，检查基础设施与工单进展，可调用维护工具在线纠偏 |

Engine 保持 DSH 的核心规则：

- 一个 Thread 同时只有一个 Eval
- Trigger 具有幂等键，重复接收同一事件不会重复建单
- 只有 Eval 可以创建 Ticket 和 Mandate
- Mandate 记录接受时的 Policy 版本和 Scope
- Ticket 的状态独立于某次 Executor Session
- Engine 根据当前 Assignment 的结构化 Report、待处理输入、人工操作和 PR 事件更新工单状态，不从 Worker 的自由文本推断状态
- Attention 一次只询问一个具体问题
- Router 简短确认人工请求、直接回答追问。后台工作按规则静默执行，有可交付结果、需人行动或确定无法完成时才主动通知

## 3. 两种部署模式

### 云端 Router、云端 Worker 与按任务选择的开发环境

云端模式支持接入个人开发机（BYOM）、托管机器和按需创建的隔离环境。Engine 分别决定在哪里运行模型会话、在哪里操作代码。[DeepSeek《Super-agent 设计探索》第 5.2 节](https://mp.weixin.qq.com/s/zoS7GlReWPhfCjENGxXCdg)

- 需要本机未提交改动时，绑定包含这些改动的已授权工作区，不能用从同一提交新建的干净 worktree 代替。电脑离线时，Worker 可以先分析已有的 CI 日志，等设备上线后再验证本机代码。
- 只需要指定提交时，可在托管机器或按需环境中编辑和测试。回收临时环境前保存基准提交、待交付或接续的修改与验证记录。
- MVP 只接续会话，不迁移已绑定的工作区，不提供手动搬迁或双向同步。本机离线时，依赖本机文件和工具的步骤等待原设备上线；云端仍可处理独立步骤。若后续版本支持迁移，须先停止旧环境的写入，核对并恢复代码与未提交改动，再转移唯一写权限。无法确认状态时等待原设备。

~~~text
GitHub / 飞书 / Webhook / 定时任务
          ↓
Cloud Source + Engine + Policy + Eval
  ├── Cloud Database + Scheduler + Outbox
  ├── Cloud Runner → Router 会话、各 Ticket 的 Worker 会话
  │                  每个角色独立选择 Codex / Claude Code
  ├── API Adapter（可选）→ Router
  ├── 托管或按需创建的环境 → 对应 Ticket 的 worktree 和工具
  └── Local Runner（本机主动连接）
        ├── 可承载 Router 或 Worker 会话
        └── 工具服务 → 对应 Ticket 的 worktree、文件、终端和测试
~~~

云端保存领域状态、Policy、Ticket、Assignment、Report 和消息投递记录。Runner 主动连接云端，接收已经通过 Policy 授权的 Assignment，并回传事件和 Report。

Sovra 在自有云按需保留本机工作证据。除工单、指令、进度摘要、文件引用和验证结论外，只保存本单获准且必要的代码片段、文件差异、命令输出和测试日志，标明来源与适用版本。保存前剔除凭据、密钥和未授权内容，不自动归档全部读取结果或复制完整工作区。再次读取和交接按第 8 节复核权限；旧证据可用于离线分析，不代表当前文件已经验证。这一约束不替第三方模型服务承诺留存策略。

自有云中的详细工作证据（代码片段、文件差异、命令输出和测试日志）自工单正常结束或被永久停止起默认保留 30 天。维护者可设置全局期限，项目设置优先，也可提前清理指定工单的证据。到期自动清理，旧引用不再返回已清理的正文。清理不影响工单、指令、决定、授权、进展、验证结论及交付引用等基础记录，也不删除原工作区或用户已取得的交付物。

新会话默认优先在本机启动。用户也可以分别指定哪个角色优先在云端启动。本机失联时，云端只有在具备该角色允许的 Provider、有效登录和可用 Slot 时才能创建或接续会话。云主机和个人电脑分别保管各自的客户端登录态；另行启用的 Router API 可用于评估。

对已经运行的本机 Router 或 Worker 会话，Engine 收到当前连接的有效休眠或主动离线通知后立即尝试接续；意外断线则自首次确认失联起默认等待 30 秒，时长可配置。重复断线事件不重置期限，等待中确认休眠可提前接续。原设备已恢复时取消旧计时，过期通知无效。等待只影响该次换机，不延后暂停或撤权，也不证明在途命令已退出。接续前复核当前状态，先使旧尝试失效再允许新尝试推进。

本机重新上线后，仍然有效的云端 Router 和 Worker 会话留在云端。恢复使用本机工作区工具、收到工具结果或开始下一轮对话都不触发自动切回。用户可以手动把指定会话切回本机；按第 8 节核对原操作和期间已提交的进展，不改变其他会话、工作区绑定或供应商配置。

本机休眠期间，新 Issue 仍可完成评估、建单并立即派给有空闲 Slot 的云端 Worker。Engine 按工单保存绑定本机的工具请求。Worker 可以继续处理与该请求无依赖的步骤和新输入；当剩余步骤都依赖本机时才进入 waiting，并记录所等的设备和请求。设备上线后主动领取仍有效的请求，执行结果作为输入唤醒原工单。

本机休眠时已经运行的 Worker，按第 8 节从最近一次提交的工单记录在云端接续。Router 没有可用调用路径时，Engine 保存事件，待恢复后重评；只有 Worker 暂不可用时，已接受的 Ticket 等待下一个合适的执行 Slot。

### 全本地模式

~~~text
Local Engine + Source + Policy + Eval + Database + Outbox
                         ↓
                    Local Runner
                         ↓
                 Codex / Claude Code Router 和 Worker
~~~

全本地模式指电脑联网，Engine、Router、Worker、数据库和开发环境都在本机。Engine 和 Runner 可以部署在同一个进程，也可以作为两个本地进程运行，直接使用本机已配置的 Provider。

本机休眠期间，全本地 Engine 也暂停。唤醒后从已保存的状态继续运行，并按各 Source 的游标或重投能力补收事件。

## 4. Runner Protocol

Runner 是云端和本地模式之间的稳定边界。协议语义与传输分开；[F04 契约提案](specs/004-local-cloud-continuity/contracts/runner.md)补充注册与连接换代、持久登记回执、可信离线通知、重连仲裁、原操作核对和受限证据读取。

最小协议包括：

~~~text
register
heartbeat
capabilities
assess
start_assignment
deliver_input
resume_assignment
interrupt_assignment
stop_assignment
request_tool
cancel_tool
tool_result
event
report
attention
~~~

Runner 注册的信息包括：

~~~json
{
  "runner_id": "local-main",
  "roles": ["router", "worker", "workspace_tools"],
  "providers": ["codex", "claude"],
  "auth_sources": ["codex_subscription", "claude_subscription"],
  "repositories": ["org/repo"],
  "worker_slots": 2,
  "execution_modes": ["local_worktree", "streamed_session"]
}
~~~

本地与云端 Runner 可分别注册 `router`、`worker` 和 `workspace_tools`。只提供工具的设备无需保存模型会话或登录模型客户端，只声明环境类型、获准访问的工作区和可用工具。承载会话的 Runner 另行声明 Provider、认证方式和 Slot。Engine 分别选择两类能力。`assess` 携带主会话 ID、尝试 ID、上下文版本、事件及权限 Profile。接单候选另带 `eval_id`，决定与协调请求由 Engine 校验并提交。

Codex 和 Claude Code 的远程工作区工具都通过 request_tool 路由到工单绑定的环境。请求携带 tool_call_id、Ticket、当前 Assignment 尝试、目标环境、worktree 引用和操作参数。Engine 与目标工具服务分别校验授权范围和当前执行权。结果携带原调用 ID、状态和输出引用。若工单绑定个人电脑，云端客户端的 cwd 仅用于会话运行，项目文件、Shell 和测试都在该电脑的 worktree 中操作。

承载当前会话的本机在一轮中途休眠时，Engine 将原尝试标记为失效，从最后提交的位置在云端发起新尝试。建单、转交追问和 Outbox 投递均以已提交的操作标识去重。原 Runner 恢复后上报的迟到结果只用于核对。

MVP 的[跨机通信](docs/adr/003-runner-transport.md)由本机 Runner 主动连接 Engine。控制消息和回执走 WSS，获准的正文按需通过独立 HTTPS 连接传输。两条路径都使用双向 TLS 认证。仅控制连接参与设备失联判断；登记回执不证明操作已经执行或命令已经退出。全本地模式可将同一协议映射为进程内接口。Engine 保存 Runner、账户和会话引用，登录凭据由运行对应客户端的 Runner 保管。


## 5. Provider Adapter

Model Profile、Transport、Runtime 和权限分开配置。[ADR 004](docs/adr/004-agent-integration.md) 选用原版 Codex app-server 和 Claude Code 双向 stream-json。Go Runner 在登录设备为每个角色会话启动独立进程。下列 Profile 描述 Sovra 的设计意图，不是可直接运行的客户端配置，也不证明本机或自有云已获准使用相应订阅。

用户可以在 Sovra 之外用 CC Switch 或 Magpie 管理订阅和供应商。选定客户端后，Sovra 默认继承该机器上的外部配置，也允许为 Router、Worker 或单个任务独立指定配置。任务指定优先于角色指定，角色指定优先于外部继承。独立指定不改写全局配置，也不影响其他任务。指定项不可用时暂停相关调用，不静默换回默认配置。

外部工具改选供应商只影响后续继承该配置的新任务。已有任务保留原配置，重试、重启和换机不重新继承。若不能隔离原配置，暂停受影响的调用。用户可手动切换指定任务的配置，核对授权及在途操作后从下一次调用起生效，原工单和进展不变。已授权订阅池在原范围内自动轮换账号不算改选供应商。

本文中的 Codex、Claude Code 指运行的客户端，不能单凭客户端名判断请求最终发给谁、消耗哪份额度。每个角色分别核对运行地点、客户端、实际服务方、账户代号与计费方式。外部工具的当前选择不等于给 Sovra 新增授权；来源不明或可能转到未获准服务时，暂停受影响的调用。下文的订阅示例是原生路径，不代表第三方转发已通过订阅验收。详见 [F02 规格](specs/002-provider-subscription/spec.md)。

按量收费的第三方配置默认不可用。维护者明确授权后，同一配置可跨任务和重启复用许可。每次发送前，Engine 核对实际服务方、账户、计费方式、角色与使用范围，不凭配置名放行。许可可随时收窄或撤销，对尚未发送的请求及重试生效。已发出的调用继续对账，原工单授权不因费用许可变化而扩大或自动撤销。

预算按供应商配置独立设置，未设置时不检查金额。**设置预算默认严格**：发送前须能保证已用、在途和本次费用合计不超限，或已核实存在等效硬限额；无法可靠执行或余额不足时暂停，不自动降级。**仅提醒**须由维护者主动选择：达到预算则提醒，标明估算或未知以及可能超支，不因金额超限或未知而阻断。三种状态均不改变付费授权或数据接收范围。

下文的 `worktree: new-child` 只适用于会话与工作区同机且需要新建工作区的首次派工。已有绑定时沿用原工作区，不能因重试或恢复而重新检出。工作区绑定由 Engine 管理，不等于客户端的工作目录。自动会话只访问隔离的会话目录、已授权的上下文和显式提供的工具。同机和跨机的项目操作均通过第 4 节的工作区工具服务，设备内优先采用受限 MCP stdio 桥。两种 Adapter 都需验证后台返回、改令和取消事件能进入同一 Worker 会话。

### Codex 的三种接入方式

| 接入方式 | 本项目用途 | 优点 | 限制 |
|---|---|---|---|
| codex exec headless | 有界的单次 Assessment 或短任务 | 无 TUI，输出适合机器处理，进程生命周期简单 | 单次结果需交回 Engine 关联主会话 |
| codex app-server | Router 主会话和 Worker 的默认路径 | JSON-RPC 事件、持久 Thread、流式进度、中断、恢复和审批 | 需要实现协议、进程监管和版本兼容 |
| PTY 启动 codex TUI | 本地人工接管和调试，不自动回退 | 保留原生 TUI 和人工操作体验 | 屏幕文字不证明任务完成，实际结果另行核对 |

官方 Codex 文档也把这三层区分为 codex exec 的有界任务、SDK 的程序化封装和 app-server 的产品级持久会话。SDK 会启动本地 Codex CLI 并通过 JSONL 通信，因此它不是另一种模型额度来源，也不是 Orca 的 app-server 替代品。[Codex as a platform](https://developers.openai.com/blog/codex-as-a-platform)

本项目不把 SDK 作为核心抽象。Go Runner 直接管理客户端的进程、标准输入输出、超时和事件关联，不引入额外语言运行时封装同一个 CLI。

### Codex Router

选中的 Runner 在相应账户的 CODEX_HOME 下使用 codex app-server 创建或恢复 Router 的 Thread。每个事件推动一轮协调。独立的规则评估也可通过 codex exec 执行，再将结构化结果交回主会话。Runner 在本机和自有云主机上使用相同的调用协议。

~~~yaml
router-codex-subscription:
  provider: codex
  auth_source: codex_subscription
  transport: codex_app_server
  runtime: resumable
  sandbox: read-only
  session_mode: resumable
  output_schema: router_turn_v1
~~~

Router 不启动原生 TUI。PTY 只用于本地调试或人工复核，因为 TUI 的屏幕输出不应成为 Router 的业务协议。

仅配置 API 不构成使用许可。Engine 只在维护者明确启用且本次费用、数据范围和执行权均获准时选择对应路径。Router 模型不能自行切换凭据或权限。

### Codex Worker

Worker 默认由 Runner 为当前 Assignment 单独启动 codex app-server。通过标准输入输出交换 JSON-RPC 消息，关联 Thread、Turn、Item、工具调用、审批请求、错误和完成事件。有活动轮次时 `turn/steer` 必须匹配 `expectedTurnId`。`turn/interrupt` 中断整轮，不能代替对原调用的 `cancel_tool`。

~~~yaml
worker-codex-subscription:
  provider: codex
  auth_source: codex_subscription
  transport: codex_app_server
  runtime: resumable
  session_mode: resumable
  worktree: new-child
  sandbox: read-only
  project_tools: runner_bridge
  approval_policy: controlled
  report_schema: worker_report_v1
~~~

第一版建议每个 Assignment 使用自己的 app-server 进程和明确的 CODEX_HOME、cwd、环境变量及 worktree。不要一开始依赖共享 managed daemon。共享 daemon 会让不同 Worker 的账户、环境和 hooks 归属更难隔离。Orca 文档也区分了每个 Codex terminal 的独立 server 与共享 server，并说明独立 server 能保持每个终端的状态隔离。[Codex in Orca](https://github.com/stablyai/orca/blob/main/docs/site/content/docs/agents/codex.mdx)

PTY Worker 作为第二种执行模式保留：

~~~yaml
worker-codex-pty:
  provider: codex
  auth_source: codex_subscription
  transport: pty
  runtime: interactive
  session_mode: attached
  worktree: new-child
  report_source: hooks_and_process_state
~~~

PTY 模式用于用户明确要求原生 TUI、需要人工直接操作或 app-server 暂时不支持的能力。它不能和同一 worktree 上的 app-server Worker 并发写入。切换模式前，Engine 必须先停止或结束原 Assignment，并记录新的执行尝试。

`CODEX_HOME` 用于选择配置和会话目录，不证明账户已经隔离。还须核实[实际凭据来源](https://developers.openai.com/codex/auth/)、服务方与计费方式。不能通过复制登录目录或轮换全局设置来切换角色。各机的适用登录路径按 [F02 调研](specs/002-provider-subscription/research.md#adr-004-两款客户端的使用边界)分别核对。


### Claude

Claude Code 的接入方式分成三层：

| 接入方式 | 本项目用途 |
|---|---|
| PTY 启动本地 claude TUI | 本地人工操作、调试和接管 |
| 直接启动 claude 的 stream-json 模式 | Router 和 Worker 的结构化自动执行 |
| @anthropic-ai/claude-agent-sdk | TypeScript 的程序化封装，可代替手写 CLI 进程和消息协议管理 |

Claude Agent SDK 会启动 Claude Code CLI 子进程并返回结构化消息。SDK 默认可以使用包内匹配版本的 Claude Code 二进制，也可以通过 pathToClaudeCodeExecutable 指向单独安装的 claude 二进制。因此，使用 Agent SDK 时不必同时依赖一个全局安装的 CLI；需要复用用户已有 CLI、登录态和版本时，可以显式指定本地二进制。[Claude Agent SDK TypeScript reference](https://code.claude.com/docs/en/agent-sdk/typescript)

### Orca 的 Claude 方案

Orca 的 Terminal 视图直接在 worktree 中启动 claude，使用用户的 ~/.claude 登录态，并通过状态 hook 和终端状态显示 Agent 状态。[Claude Code in Orca](https://github.com/stablyai/orca/blob/main/docs/site/content/docs/agents/claude-code.mdx)

Orca 的 Native Chat 视图使用 SDK 模式启动 Claude Code，进程参数包含 --output-format stream-json、--input-format stream-json 和 --permission-prompt-tool stdio，并通过结构化消息驱动会话。Orca 的 package.json 也包含 @anthropic-ai/claude-agent-sdk 依赖。[Orca Native Chat launch](https://github.com/stablyai/orca/issues/37252) · [Orca package dependencies](https://github.com/stablyai/orca/blob/main/package.json)

这两条路径对应不同的产品体验。PTY 保留原生 TUI，stream-json 保留机器可读的事件、输入、审批和会话控制。

### 本项目的 Claude Profile

Router 使用 Claude Code 的结构化会话。Runner 保存所选账户及客户端返回的会话 ID，在同一环境内继续该会话，跨环境时根据 Engine 保存的主会话记录接续。

~~~yaml
router-claude-cli:
  provider: claude
  auth_source: claude_subscription
  transport: claude_stream_json
  runtime: resumable
  permission_mode: plan
  session_mode: resumable
  output_schema: router_turn_v1
~~~

Worker 采用持续的 stream-json 进程，Runner 向 stdin 写入后续消息，从 stdout 读取事件，并将需要用户决定的问题转换为 Attention。输入回显不等于已按新指令工作；恢复时须指定会话 ID，不能按最近使用时间猜测：

~~~yaml
worker-claude-cli:
  provider: claude
  auth_source: claude_subscription
  transport: claude_stream_json
  runtime: resumable
  project_tools: runner_bridge
  session_mode: resumable
  worktree: new-child
  report_schema: worker_report_v1
~~~

若原版 CLI 无法可靠处理必要的会话事件，再单独评估 Claude Agent SDK。下例是另行授权的 API 配置，不用于替代官方 Claude Code CLI 的订阅验收。[Claude Code headless](https://code.claude.com/docs/en/headless)

~~~yaml
worker-claude-agent-sdk:
  provider: claude
  auth_source: api_key
  transport: claude_agent_sdk
  runtime: resumable
  project_tools: runner_bridge
  session_mode: resumable
  worktree: new-child
  report_schema: worker_report_v1
~~~

SDK 和直接 spawn 的业务协议保持一致。Engine 只接收统一的 Session Event、Attention 和 Report。

### Claude 的最终选择

第一版保留三个 Adapter：

~~~text
claude_pty
claude_stream_json
claude_agent_sdk
~~~

自动会话优先实现 `claude_stream_json`，保留对进程、环境变量、`CLAUDE_CONFIG_DIR`、退出码和日志的直接控制。PTY 限人工使用；SDK Profile 需独立验证并由用户单独启用。三者不自动相互回退。

使用 Claude Code 的 --bare 模式时，官方文档说明它不使用 claude.ai 订阅登录态。订阅 Runner 应避免无意启用 --bare，或明确配置所需的认证方式。[Claude Code headless mode](https://code.claude.com/docs/en/headless)

订阅路径仅考虑用户在获准设备自行登录并运行未修改的 Claude Code。Sovra 不代理登录、不收集或转发 OAuth 令牌。自有云和无人值守使用条件须单独核实，不能由本机登录成功推断。[Claude Code legal and compliance](https://code.claude.com/docs/en/legal-and-compliance)

## 6. Router 和 Eval

Engine 维护一个逻辑主会话，接收新候选、Worker 提问和用户的协调指令。Router 负责判断、协调和对外答复，不直接修改项目或运行测试。它可以查询工单状态、询问 Worker、传递上下文，或建议将新消息附到已有 Ticket。每个操作都由 Engine 校验当前授权、目标工单和尝试标识后执行。[DSH 主会话与 Engine](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/007-architecture.md)

新候选经过以下接单流程：

~~~text
Trigger batch + Thread snapshot + Policy snapshot
                         ↓
                 Deterministic Gate
                         ↓
           主会话路由 / 按规则评估候选
                         ↓
                    Decision
~~~

Deterministic Gate 检查：

- Source 是否启用
- 来源和发送者是否允许
- 是否是 Agent 自己的消息
- Trigger 是否已经处理
- Thread 是否已有相同范围的 Ticket
- 当前 Policy 是否允许该强度的请求

### 飞书准入与跨平台身份

F05 只接收配置范围内的飞书消息。私聊和群内明确提及机器人（@）的消息视为直接发给 Agent，仍须核对发送者资格和请求意图。接收群内全部消息需按群单独配置。已有工单的人工追问按下文的 Thread 订阅规则处理。[DSH 飞书准入规则](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/002-authorization.md#admission)

用户可以关联或解除自己的 GitHub 与飞书账号。关联须核验两端账号的归属，记录平台、账号稳定标识、适用范围和生效状态。显示名相同、消息自述或转发的链接都不能证明是同一人。未关联、关联冲突或失效时，只按当前入口独立核实的身份与权限处理。

确认是同一人后，仍按来源、目标工单和具体动作分别核权。解除关联后，排队、重试和恢复的操作均不得沿用依赖该关联的权限。某人可以在 GitHub 读取私有 PR，不代表整个飞书群都能查看。对外答复按第 7 节复核受众。

### 明确请求与推断候选

明确请求由主会话建议接受、关联到已有工单、停止或忽略。明显与启用规则无关的推断候选可直接忽略；要接受推断候选，必须对每条已启用规则各评估一次，且至少命中一条。机器人必须在来源的允许名单中，并且直接提及 Agent 或在接收全部消息的范围内发言，才可形成推断候选。机器人不能提出明确请求或叫停工单。

Router 的协调请求与最终 Decision 分开记录。关联消息通过 Engine 投递给已有 Ticket。接受新工作时，Router 提议范围和预设 Worker Profile，Engine 根据 Policy 生成 Mandate 并决定是否建单。一次只读模型评估是其中一个步骤。[DSH 授权与路由](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/002-authorization.md)

第一版沿用 DSH 的接单模式，默认使用 observe：

~~~text
observe：评估候选，符合条件时记录为 ignore 并标记 would accept，不建单
auto：满足规则时自动创建 Ticket
off：推断信号不进入候选队列
~~~

以上模式只控制推断候选。符合授权的明确请求在三种模式下均可处理。

### Policy 变更与恢复授权

接单模式、主动规则和各 Source 的准入策略共同决定 Policy 版本。监听哪些会话属于 Source 配置，与准入策略分开管理。[DSH 授权的版本与恢复](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/002-authorization.md)

| 变更时的状态 | Engine 的处理 |
|---|---|
| Eval 仍在进行 | 旧 Eval 记为 `unavailable`，按新版本重新排队其 Trigger。提交时核对版本，旧结果不能建单或停止工单 |
| Ticket 仍在办理 | 保留原 Mandate。仅向受影响的工单说明变化，如规则被停用、请求人失去资格或不再自动接单。扩大范围必须另行接单 |
| 正常结束，收到人工追问 | 恢复前确认来源仍监听原 Thread，再复核原 Mandate。通过后沿用原工单，不重新接单；失败则撤销授权，拒绝再关联旧工单。无其他工单承接的消息回到 Eval，不向 Router 发送追问已送达的通知 |
| 已被人工停止 | 授权已撤回，不能恢复、重试或重新关联到这张工单。新请求按当前 Policy 重新评估 |

复核针对原工单的授权依据，而不是要求追问者与原请求人相同。来源仍监听原 Thread 时：

- 因明确追问而获得的授权仍然有效。
- 通过准入表接单的，按原接收范围、原消息是否指向 Agent 和发送者当前的成员资格重新查表。准入强度不得低于接单时的强度。
- 依赖允许名单接单的，检查原请求人或机器人是否仍在相应名单内。
- 凡属推断接单，还要求当前模式为 `auto` 且当初命中的规则仍启用。

### Thread 订阅与候选批处理

Source 先保存 Trigger，Engine 再按订阅分发。每张工单独立记录投递和读取位置。仅送达不算已读：会话须把输入纳入推理步骤，随后提交 Report 或结束一轮。订阅不授予新权限。[DSH 追问归属与退回](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/002-authorization.md)

- **工单自己的 Thread**：在办工单的人工追问直达原 Worker，Router 同步收到带出处的通知。单独暂停的工单保留追问归属，先保存输入，不因追问唤醒 Worker。已结束工单先按上表复核，复核通过后再投递。只要仍有 Worker 负责，就不再启动接单 Eval，Router 也不能自行转派或忽略这条追问。人工叫停和从 Panel 退回 Eval 按第 7 节处理。
- **仅作参考的 Thread**：消息可供 Worker 读取，不归它处理，也不因此恢复已结束工单。是否接单独立评估。机器人和 CI 事件也可独立成为候选，但不能叫停工单或唤醒已结束的工单。
- **退回与释放**：超出授权或属于别单时，Worker 退回该条消息并说明原因，保留订阅。结单时释放未读且未确认、未回答、未退回的追问。不再有工单负责时，Engine 将消息连同退回原因送入一次 Eval；已经读过的致谢等消息不再派工。

Router 忙时，Engine 将新候选入队，在下一轮合批提交，保留各自的 Trigger、Thread 顺序、Policy 版本和 Eval 标识。同一 Thread 的有效 Eval 串行。结果按候选独立校验和提交，单项缺失或解析失败时只重评该项。

候选送达主会话后才开始计时。超时可重试两次，第三次超时或评估失败时记为 `unavailable`，可从 Panel 重新评估。Policy 版本冲突则按上表立即重排。每个候选仍有独立的授权和审计记录。[DSH 接单与路由](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/002-authorization.md)

### 上下文注入与链式召回

Engine 用 Inline & Spill 为 Router 和 Worker 组装事件和工具结果。先给当前对象的 ID、摘要和紧密关联对象的 ID，再按预算附上相邻内容。飞书回复带被引原话和原对话中的相邻消息，PR 评审带对应代码片段和同一讨论串的相邻意见。超长内容保留开头、截断位置及可续读的稳定引用。首次注入和每次展开都按当前权限取数，展开结果仍附带下一跳的摘要与 ID。

链式召回（Chain of Recall）通过关联对象继续取数。例如，飞书追问引用旧 Ticket，Ticket 引用 PR，PR 再引用具体评审。会话可沿引用找到当初决定的原文。原文不可用时，Engine 返回来源和可用状态。已提交的决定和验证结果保留出处，换机会话也可以按需展开。[DeepSeek《Super-agent 设计探索》第 3.3 节](https://mp.weixin.qq.com/s/zoS7GlReWPhfCjENGxXCdg)

飞书图片和文件附件随所属消息关联到原话题和工单，保留来源引用和可用状态。原 Worker 可按需读取报错截图、日志附件等材料，分别标出结论所依据的材料。首次读取、换机续读和交给模型前，按第 8 节复核当前权限。附件内容仅作证据，不能授予执行权。遇到过期、无权访问或格式不支持时说明限制，仅暂停依赖缺失材料的步骤。重复投递同一消息不另建单。

### 主动调查与静默结单

每条主动规则记录匹配信号、授权范围、完成条件与通知方式。命中规则的流程和通知要求优先于第 7 节的默认约定，但不能扩大授权。

在飞书群中，F05 先核对监听范围、发送者和追问归属。群内未提及机器人的普通报错，只有在该群允许接收全部消息、没有负责处理该追问的工单且准入策略允许时，才交给 F06 按推断模式处理。开启群消息接收不改变默认的 `observe`。只有显式选择 `auto`、命中启用的规则并通过 Eval 才能建单。同一事件重投只处理一次。[F05 与 F06 联验](docs/user-story-map.md#补充验收)

以讨论组的“静默复现并修复”规则为例，observe 只记录本来会接受的候选。auto 下，Worker 在隔离工作区尝试复现，寻找并验证规则范围内的简单修复。确认缺陷并得到可交付的简单修复后，Router 才向原讨论组发结果。完成授权范围内的调查仍无法复现，或仅复现而未找到简单修复时，Worker 保存证据，以 `dropped` 静默结单。测试仍在运行或依赖离线设备时，工单保留待办。是否提交 PR 由该规则的 Mandate 决定。[DeepSeek《Super-agent 设计探索》第 3.4 节](https://mp.weixin.qq.com/s/zoS7GlReWPhfCjENGxXCdg)

## 7. Worker 和 Executor

每张 Ticket 有独立的工作目录，当前 Assignment 绑定执行它的 Worker 会话。例如，用户在原 PR 下说“给过期 token 补个测试”，原 Worker 在授权范围内沿用原 worktree。若要求顺便改另一个项目，原 Worker 按第 6 节退回该请求，不扩展本工单的权限。[DSH 追问归属](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/003-execution.md)

普通 Worker Slot 数由部署配置。准备工作区、执行当前轮次或等待正在运行的后台任务时占用 Slot。已交给人处理，或本轮结束且没有后台任务在运行时，释放 Slot。排队等待离线设备领取的请求不占 Slot。

普通 Slot 满时，系统另留一个 Slot，专供人工追问或状态查询唤醒已有工单。如果这个额外 Slot 也已占用，下一次有合适的空位时仍优先唤醒这类工单。新工单和 CI 等后台输入排普通队列。[DSH 并发调度](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/003-execution.md)

~~~text
Ticket
  └── Assignment
        └── Executor Session
              ├── provider thread/session
              ├── 绑定环境的 worktree 引用
              ├── scoped environment
              └── structured Report
~~~

Worker 的输入来自：

- Ticket 的 Mandate
- Thread 中的相关 Trigger
- Policy 变更
- 用户对 Attention 的回答
- 相关 Thread 的上下文订阅

Worker 的 Report 状态采用 DSH 语义：

~~~text
progress
waiting
ready
blocked
failed
dropped
~~~

`waiting` 记录正在等待的输入或设备。短暂的网络或模型服务故障先按递增间隔重试三次，恢复过程只记在 Panel。工作区准备命令失败时保留输出，不自动重跑。

进入 `blocked` 或 `failed` 后，Engine 记录原因并暂停自动唤醒：CI 和机器人消息只留档，重启也不解除暂停。收到人工消息、人工重试或 Worker 提交不再受阻或失败的新 Report 后才继续。Worker 的问题先交 Router 协调，只有人必须作决定、授权或提供资源时才提出 Attention。

### 工单控制权限

维护者拥有暂停、恢复和永久停止权限，但永久停止后的工单不能复活。默认情况下，原请求人是自然人且仍获准时，可暂停自己的工单，并恢复本人发起的本次暂停；永久停止仅限维护者。重复暂停不改变发起人，旧恢复请求不能解除之后的暂停。查看进度、提交修改意见或参与讨论不会自动取得控制权。

维护者可以按人员、工单范围和动作显式授予或撤销控制权。仅授予暂停权不包含恢复权，解除他人发起的暂停也须有相应权限。对话和直接控制入口都在操作生效前核对身份、目标、动作与当前规则；排队、重试和跨渠道消息不得绕过复核。身份不明的请求、CI 和机器人不能行使人工控制权。控制决定保留依据，不改变原工单的执行范围或另行计费的许可。

按 [ADR 005](docs/adr/005-frontend.md)，MVP 的直接入口为活动 Engine 所在主机上的 `sovra ctl`，不依赖模型、工作名额或完整面板。它只提交明确的控制请求，不直接写账本。Engine 按当前权限提交决定；丢失回执后按原请求号核对，区分当次决定、工单现状和在途命令的实际结果。设备配对或同一系统账号本身不授予人工控制权。

### 单工单暂停与恢复

用户只说“停一下”时，先核实发言人、干预意图和目标。若能唯一确定工单且用户有暂停权，但不清楚是取消某次调用、暂停还是永久停止，Engine 先对该单执行安全暂停，再由 Router 在原对话说明在途情况并只问一个具体问题。目标不明确时先问目标，不批量暂停。明确指令按所请求的动作核权，不额外询问，也不把无权执行的停止指令改成暂停。

问题与原请求和本次暂停关联。重复投递、重启或无人回答不重复提问、不自动恢复或撤权。回答须仍对应本次暂停，按每个动作复核当前权限；仅指定取消某次调用不代表恢复工单。用户明确要求继续时，仍须通过以下恢复检查。

有权用户要求“先暂停这单，等我确认”时，Engine 立即禁止该单发起新的执行、付费调用和成果发布，已排队的工作也不能启动。对归属明确且可安全中断的本单任务请求正常退出，其余按原调用 ID 核对；暂停本身不升级为强制终止。仍在写入或设备离线时，Router 应区分“已暂停新操作”和“已确认所有命令退出”。其他工单不受影响。

暂停保留 Ticket、Mandate、工作区、上下文和待办。新消息和在途回执继续记录，但普通追问、CI、机器人消息、重试、重启和解除全局暂停都不能恢复该单。仅在有权用户明确要求继续后，复核本次暂停、当前权限、工作区、在途状态和最新要求。复核通过才接续原工单，不重放已完成或已被取代的动作。单工单恢复不能解除全局暂停，也不能恢复已经永久停止的工单。

收到明确的恢复指令并复核读取权限后，先重新读取绑定工作区的当前内容，包含用户未提交的修改。按实际影响调整待办：同一文件内互不影响的改动可以保留并接续；存在冲突、目标矛盾或影响不明时，先由 Router 说明分歧并询问用户，不执行有争议的改动。写入前若内容再次变化，重新核对。恢复不能扩大授权或擅自覆盖用户修改。原测试结果保留出处；受影响或无法确认仍适用的证据不再证明当前版本通过，按最新要求重新验证或说明缺口。

### 交付、结单与停止

`ready` 表示交付物可以审查或使用。没有关联 PR 时直接结单；有关联 PR 时继续接收审查意见和修改请求。工单自己创建的 PR 全部关闭后，按最后一个相关 PR 的关闭结果结单；若只跟踪已有 PR，则等待所有跟踪的 PR 关闭。恢复或重试后还有修改尚未交付，或已确认的追问尚未处理完时，关闭 PR 不会提前结单。

正常结单保留订阅与 Mandate。PR 重开恢复跟踪，不等于重新授权执行。人工追问经第 6 节复核后才能恢复执行。[DSH 交付与恢复](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/003-execution.md)

**永久停止不同于单工单暂停或取消一次工具调用。** CLI 或 Panel 的明确停止请求经 Engine 核权确认后直接生效；对话中的叫停请求由 Gate 和 Eval 判断，Worker 不能自行认定用户已撤回授权。人工停止撤回 Mandate，结束当前 Assignment，取消待执行的调用，按原 ID 核对已启动的调用。旧工单不再接收输入，迟到结果只供核对。除非另一张工单退回了同一条消息，否则停止指令本身不再进入 Eval。若用户说“停止这单，改做另一件事”，新工作仍需单独接受并创建新的 Ticket 和 Mandate。[DSH 人工停止](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/002-authorization.md)

整单停止采用**分级终止**。撤权立即生效，不等命令退出。对本单可单独控制的任务先请求正常退出；宽限期届满后，按原调用 ID 重新核对，只强制终止仍在运行、由本单独占且可安全中断的任务。共享服务、归属不明的命令、高风险写入及离线设备上未确认的操作保留待核对原因，不强制终止。用户能分别看到工单已撤权和各项命令的实际结果；发出终止请求不等于已退出。不得自动回滚已有改动或重发已提交的动作。

### 异步工具与中途改指令

长测试或构建提交后立即返回调用 ID。Runner 在后台执行，Worker 在每个推理步边界消费新输入。用户说“停全量测试，只跑登录模块”时，Worker 撤销指定调用，保留当前工单和会话，按新指令提交目标测试。工具状态区分待执行、运行中、已请求取消和最终结果。尚未领取的请求可直接撤销；已在离线设备运行的命令要等该设备确认退出或返回实际结果。完成与取消交错时保留事实记录，并以当前指令决定后续步骤。

### 独立 Watchdog

Watchdog 在主系统进程外运行，由独立定时器唤醒，使用自己的会话与维护工具读取服务健康状态、工单目标、Report、工具结果和等待原因。Engine 停摆时定时器仍可发起检查。云端模式在云主机调度，全本地模式在电脑唤醒后补查。

Watchdog 对照工单目标和前后两次检查的证据，识别无效循环和方向偏离。例如测试反复报同一错误而代码没有变化，或用户已要求只测登录模块，Worker 却仍反复启动全量测试。已登记的离线等待不算空转，人工暂停和停止也不能被自动恢复。

在维护授权内，Watchdog 可以恢复故障服务、向 Worker 发送纠偏指令，并持续复查暂时性故障。维护者可以直接询问故障原因，要求在线修改提示词或触发规则。修改通过设置的版本接口保存依据、变更内容和结果；影响 Policy 的变更遵循第 6 节。Watchdog 复查是否恢复进展，同一故障合并提醒。[DeepSeek《Super-agent 设计探索》第 6 节](https://mp.weixin.qq.com/s/zoS7GlReWPhfCjENGxXCdg)

### 对外发言与渠道

Worker 把决定、进展和证据作为带 Ticket 和来源引用的 Report 交回 Router，不直接向外发消息。Router 按序将指令变更、执行结果和待答问题写入可恢复的主会话。回答跨渠道追问前，先读取相关工单已提交的更新，区分“用户要求改为 B”“Worker 已按 B 执行”和“B 已验证”。同一工单可以跨渠道共享进展，但引用原文或链接前须确认目标受众有权查看。[DeepSeek《Super-agent 设计探索》第 2、3.2、4.2 节](https://mp.weixin.qq.com/s/zoS7GlReWPhfCjENGxXCdg)

| 触发条件 | Router 如何答复 |
|---|---|
| 收到人工工作请求 | 按请求而非工单确认一次，说明具体要改什么。直接提问直接答，不额外发接单消息。机器人、CI 和静默调查免确认 |
| 仍可自行推进 | 例行进度、重试、草稿 PR 和待完成的检查只记在 Panel。`blocked` 或 `failed` 标签本身不触发 IM |
| 需要人介入或确定无法完成 | 在原对话说明具体障碍和最小必要操作；确实无法完成时说明未交付的部分和原因 |
| 交付物已验证、可审查或使用 | 回原对话给出结果和实际链接，不等 PR 合并。PR 保留背景、改动、验证和限制 |

GitHub 评论、评审回复和 PR 描述首行标明由自动化 Agent 发布。已修复、推送并验证的评审意见直接标为已解决，不再另发完成消息；不采纳的建议在原讨论串简述一次理由。

IM 沿用原对话的语言，单次回复不超过 100 词。默认一句话说清结果和链接，只有影响使用的限制或需要人处理的障碍才补充说明。飞书回复和补发均按发送时的原对话受众核权。无法确认受众有权查看时，省略受限的 PR 原文、链接、图片、附件及其中的私有信息，只发送获准披露的内容。

Engine 将主会话记录与待发消息一起提交，再经 Outbox 投递。确认按原请求去重，交付按工单、目标渠道和结果版本去重。同一工单在同一对话中先确认后答复；前一条连续失败三次后，Panel 显示故障，后续消息不再被阻塞。失败只重试受影响的渠道；来源暂时关闭则等待，目标对话已不再监听或确认永久不可投递时记录原因并停止补发。[DSH 沟通约定](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/prompts/team/communication.md) · [渠道与暂停](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/003-execution.md)

### Panel 的监督操作

V1 的 F07 提供可操作的 Web Panel，不以 MVP 的 CLI 或只读列表代替。首页先列需要人处理的工单，再列系统健康问题，并可从一条 Trigger 追到 Eval、Mandate、Ticket 和 Assignment。用户可以在面板执行以下操作。[DSH Panel](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/005-panel.md)

- 全局暂停处理时，Source 继续保存事件，进行中的 Worker 轮次可以结束。新 Eval、Eval 超时计时、派工、输入及回复投递暂停。恢复时顺序处理积压，Eval 截止时间顺延，需唤醒的已结束工单先复核授权。
- 将仍由 Worker 持有的人工追问送回 Eval，或重新评估尚无有效判断的 Trigger。保留退回原因和订阅关系。若重新关联到原工单，可再次投递该条输入，但不重复确认或执行已完成的操作。
- 只有工单未结束，且输入投递失败或因 `blocked`、`failed` 等待人工处理时，才提供工单重试。先结束旧 Assignment，再以新 Assignment 接续原会话、工作区、分支和 PR，只补投尚未进入会话历史的输入。Outbox 补发只处理失败渠道，不重启 Worker。
- 查看各组设置的保存历史，编辑提示词、预览组装后的全文、比较版本或恢复默认内容。维护者通过 Panel 或 Watchdog 做出的修改进入对应的设置或提示词版本历史。

## 8. 核心数据和恢复

MVP 由唯一活动的 Engine 在所在主机的本地磁盘上管理 [SQLite + WAL](docs/adr/002-storage.md)。全本地与自有云共用同一套提交和恢复规则。Runner 只在原设备保存必要的调用与回执记录，不能据此独立授予工单执行权。

Engine 至少持久化：

~~~text
sources
triggers
threads
subscriptions
follow_up_ownership
input_deliveries
evals
decisions
mandates
tickets
assignments
attempts
runner_sessions
main_sessions
provider_sessions
tool_calls
worker_checkpoints
watchdog_checks
recall_links
workspace_bindings
policy_versions
prompt_versions
settings_history
processing_state
reports
attentions
outbox
~~~

关键引用包括：

~~~text
trigger_id
thread_id
eval_id
policy_version
decision_id
mandate_id
ticket_id
assignment_id
attempt_id
runner_id
provider_thread_id
main_session_id
environment_id
worktree_id
tool_call_id
~~~

恢复规则：

- Engine 重启先恢复全局与单工单暂停标记、追问归属、输入读取位置和各渠道投递记录。对未暂停且重启前仍在执行的工单，结束旧 Assignment，创建带恢复说明的新 Assignment。原本在等待、待审查、受阻或失败的工单，只有在上次 Report 后收到符合唤醒条件的新输入时才接续
- 发往会话的输入和发往外部渠道的消息均先持久化。输入投递失败后从 2 秒开始加倍重试，最长间隔 60 秒；渠道投递从 5 秒开始加倍重试，最长间隔 300 秒。恢复期间先核对会话历史和投递记录，避免重放已处理的输入和已送达的回复
- Engine 持久化主会话已提交的输入、协调操作和结果、工单引用、待回答问题及处理位置。同一主会话的轮次按序提交。每次切换 Runner、账户或 Provider 都从这个位置继续
- 手动切换供应商时，即使在同一台机器上，也按原工单生成结构化交接单，不转发完整会话。交接内容包括原始目标、最新指令、关键决定、已确认进展、文件改动、命令与测试结果、待办、在途调用 ID 及状态、当前授权范围和历史引用。沿用原工作区和在途调用，不重复执行
- 新会话按第 6 节的链式召回按需查阅历史原文和证据。首次交接和每次读取均按工单、角色及目标供应商的当前权限过滤并脱敏，不传递凭据、密钥或未获准的数据。引用不授予读取权限；证据缺失时暂停依赖该证据的步骤
- 未切换供应商时，同环境优先恢复有效的客户端会话。切换环境时创建新的客户端会话，从 Engine 重建上下文并重投未提交输入。回到先前环境时，须先同步期间已提交的记录，或重新创建客户端会话
- Worker 每轮提交工单目标、已确认进展、输入游标、待处理问题和工具调用 ID。按第 3 节确定接续时机。Engine 收回旧尝试的执行权后，才能授予新尝试唯一有效的执行权。云端从工单记录重建客户端会话，沿用同一 Ticket、Mandate 和工作区引用，旧客户端的迟到 Report 不再驱动状态
- 已经发出的工具调用独立于客户端尝试，换机会话可按原 ID 等待结果。本机重连后，工具服务按当前执行权核对待办，确认旧命令是否已执行、退出或仍在写入；确认前串行阻挡冲突的工作区写入。对创建 PR 等有外部影响的操作先核对结果，禁止因超时盲目重放。已确认的结果只投递一次
- 同一个 Trigger 重放时依靠幂等键避免重复 Ticket
- Provider 额度不足、登录过期和 Runner 离线都进入结构化错误状态
- 没有可用 Provider 时记录 unavailable，并在需要时生成 Attention


## 9. 第一版实现顺序

以下列表描述技术依赖，不决定用户故事的优先级。实际交付按[故事地图](docs/user-story-map.md)中的用户旅程和版本门槛组织。

1. 定义 DSH Domain 类型和状态转换
2. 定义 Runner Protocol，分开会话执行权、工作区工具能力和异步工具事件
3. 实现 Codex app-server Adapter，验证订阅登录、Router 主会话和 Worker 会话的隔离、推进与恢复
4. 实现单次 Assessment 的 Codex exec Adapter，将结果映射回对应的 Eval
5. 实现 Codex PTY Adapter，提供原生 TUI 的人工接管和调试入口
6. 实现 Claude stream-json Adapter，验证 Router 和 Worker 的结构化事件
7. 实现持久化、Thread 多订阅者分发、候选合批与逐项提交，再接入 Inline & Spill、链式召回和 Policy 变更重评
8. 实现工作区环境绑定、普通与人工唤醒 Slot、后台命令、定向取消、工具结果核对、停止与恢复，验证原对话和同机 CLI 两个控制入口
9. 实现全本地启动模式
10. 接入云端持久化与调度，验证云端双 Provider、跨机接续和本机、托管、按需环境的工具回传
11. 接入飞书与 GitHub PR 的跨渠道追问、身份关联和附件读取，联验群聊主动调查、外部 Watchdog、Router 统一回复、分渠道 Outbox 和可操作的 Panel，按第 10 节及[补充验收](docs/user-story-map.md#补充验收)检查
12. 根据开发工具所需权限接入容器或操作系统级沙箱

MVP 的 Engine 与 Runner [统一使用 Go](docs/adr/001-backend-runtime.md)。Runner 协议不依赖实现语言；CLI、app-server、PTY 和 Claude stream-json 的差异留在适配器内，更换 Runner 实现或 Provider 不改变 DSH Domain 的业务规则。

## 10. 第一版验收场景

| 编号 | 场景 | 可观察的结果 |
|---|---|---|
| AC-01 | 电脑联网，全本地启动，关闭 API Adapter | 用两种官方客户端分别担任 Router 和 Worker，覆盖两种同配和两种混配。从收到 Issue 到产出交付记录均在本机完成。核对实际认证来源和套餐用量，排除环境中的 API Key 意外接管调用 |
| AC-02 | 云端 Engine、本机在线，API 关闭 | 验证默认本机优先和显式选择云端。云端 Router 与云端 Worker 覆盖 Codex、Claude Code 的四种组合。云端 Worker 通过工具服务读到仅存在于本机 worktree 的改动，修改文件、运行测试并取回结果；核对运行地点与订阅认证来源 |
| AC-03 | 本机在 Router 评估中途休眠 | 分别使用自有云主机上已登录的 Codex 和 Claude Code 接续。云端能回答已有工单的进度或接受新工单。旧评估迟到时，只有一个决定生效，只生成一张新工单 |
| AC-04 | 本机在领取新工单前已休眠 | 两种云端 Worker 都能启动，分析 Engine 中已有的 CI 日志，将追问结论交回 Router。请求本机测试后可先处理独立步骤，依赖测试的步骤进入等待。设备上线后执行一次，结果进入原 Ticket |
| AC-05 | 已有本地 Worker 在写入或运行命令时断线 | 云端 Worker 接续同一工单并处理新输入。重连后按调用 ID 核对旧操作，冲突写入不会并行；迟到结果不会覆盖新决定，同一个 PR 只创建一次 |
| AC-06 | 本机休眠、云端认证失效且 API 关闭 | 新事件留在 Engine 中，记录不可用原因。配置的执行路径恢复后重新评估，同一事件只处理一次 |
| AC-07 | 在已有 PR 下追问，之后关闭或重开 PR | 范围内的修改沿用原工单，跨范围的请求回到主会话重新评估。审查、结单和恢复均能追溯到该 PR |
| AC-08 | Worker 心跳正常，但重复失败测试或偏离用户最新指令 | Watchdog 记录目标与实际动作的差异，投递一次纠偏指令并复查结果。等待离线设备、人工暂停或已停止的工单不被强制唤醒 |
| AC-09 | Codex 或 Claude Code 跑长测试时收到改指令 | 两种 Worker 均能在测试返回前读取新指令，只取消对应调用；定向测试在原会话中运行，以新指令所要求的结果交付 |
| AC-10 | 在长评审串里说“按上面第二条改”，在关联的飞书话题补充截图和日志，换机会话随后询问依据 | 首次输入包含被引意见和相邻讨论，超长部分带续读引用。新会话能沿工单和 PR 取回获准读取的原文，并区分评审意见、截图与日志各自提供的依据 |
| AC-11 | 同一 Thread 有两个负责追问的工单和一个仅作参考的工单 | 上下文按工单各投递一次。首个 Worker 退回时不重评；最后一个也退回后，只产生一次 Eval，保留两份退回原因。参考订阅既不阻止重评也不接单 |
| AC-12 | Router 忙时多个未归属候选到达，一项返回结果无法解析 | 下一轮合批，逐项提交。同一 Thread 不并行评估，失败项单独重评，其他已提交决定不重放 |
| AC-13 | 在获准接收全部消息的飞书群中，从普通报错触发主动调查，分别遇到未复现、仅复现和验证了简单修复 | `observe` 只记录评估结果，`off` 不产生候选。`auto` 下，前两种在完成调查后仅留内部证据，第三种由 Router 向获准的原话题交付修复与验证。测试仍待设备执行的工单继续等待 |
| AC-14 | 获准用户在飞书私聊发起请求，先生成草稿 PR，验证后可审查，向飞书投递结果失败 | 草稿阶段不主动通知。验证后从 Panel 单独重试飞书投递。原私聊只收到一份结果，含结论和获准访问的 PR 链接且不超过 100 词。补发不重复写 PR 或重新派工 |
| AC-15 | 用户在飞书群内提及机器人并约定 A，用已核验关联的 GitHub 账号在 PR 改为 B，在 Worker 执行前后各回原话题追问一次 | 各渠道由 Router 统一回复。第一次说明已收到 B、尚未执行，第二次依据原 Worker 的 Report 说明 B 的实际进展。仅在群内受众有权查看时引用 PR 原话或链接。换机或重试后不重复确认、不退回 A |
| AC-16 | 本机离线，两张工单分别依赖本机未提交改动和仓库已推送提交 | 第一张等待绑定电脑，不会用干净副本的测试结果代替本机验证。第二张分别用托管机器和按需环境完成测试，回收后仍能取回变更与证据 |
| AC-17 | Engine 进程停摆，恢复后维护者要求修正规则 | 独立定时器唤醒 Watchdog，后者记录停摆原因并在维护权限内恢复服务。维护者能查询原因、在线修改规则或提示词，Panel 显示新版本，Watchdog 复查生效情况 |
| AC-18 | 普通 Slot 全满，新单和已有工单的人工追问、状态查询同时排队 | 一个已有工单使用额外 Slot，另一个优先获得下一个合适的空位。新单和 CI 等待普通 Slot |
| AC-19 | 同一张工单收到新的人工修改请求，短暂报错后需要用户提供权限 | 原对话收到一次具体确认。重试期间静默，需要授权时只问一个可操作的问题。交付后收到结果和链接 |
| AC-20 | 工单报告 `blocked` 或 `failed`，随后收到 CI、机器人消息并重启 Engine | 只记录自动输入，不唤醒 Worker，也不因状态标签发 IM。人工消息到达后可以继续；若没有人工消息，可由 Panel 单独重试 |
| AC-21 | 分别对正常结单和人工停止的 Ticket 重开 PR 并追问 | 前者恢复跟踪并复核 Mandate 后接续。后者保持结束，旧尝试不能提交状态；后续请求须经新 Eval 接受后另建工单 |
| AC-22 | 修改 Policy 时有在途 Eval、受影响和不受影响的在办工单 | 旧 Eval 记为 `unavailable`，迟到决定无效，Trigger 按新版本重评一次。两张在办工单都保留原授权，只有受影响的一张收到变化说明 |
| AC-23 | Panel 暂停期间，用户追问一张已结束的工单，恢复前禁用原接单规则 | 暂停时继续记录事件，派工和回复等待，在途 Eval 不超时。恢复后按当前 Policy 复核，原推断授权失效，旧工单不唤醒。无人持有的追问只回到 Eval 一次 |
| AC-24 | Panel 将追问送回 Eval，Router 再关联到原工单 | 原订阅保留，Worker 能重新收到这条消息。同一请求只确认一次，已完成的操作不重做 |
| AC-25 | Panel 对输入投递失败的工单重试 | 旧 Assignment 结束，新 Assignment 沿用原 Ticket、工作区、分支和 PR，只补投未进入会话历史的输入。已结束工单不提供该操作 |

## 附录　早期方案与 Orca 调研

<details>
<summary>展开早期设计、调用示例和方案取舍</summary>

以下保留方案演变记录。早期出现过由 Orca 承担执行层、一次性 Router 和仅 Codex 的架构；现行需求、接口和验收以正文为准。

### A.1 范围和假设

本文按 `stablyai/orca`（[orca.dev](https://orca.dev)）讨论 Orca 的调用方式，并把它作为本地 Agent Runtime 和执行层使用。

目标系统参考 DeepSeek `dsh-superagent` 的思想，但不依赖 DeepSeek Harness。系统需要支持以下能力：

- Router 根据外部事件判断是否接单
- Worker 使用本地 Claude Code 或 Codex 执行任务
- 每个任务拥有独立工作目录和可恢复会话
- 任务支持并发、重试、人工提问和审查
- 权限、授权、审计和状态由宿主系统控制

DeepSeek 原型中可复用的抽象是 `Trigger → Eval → Ticket → Assignment → Executor`。其中 Source、Policy、Mandate、Ticket 和 Assignment 属于控制面，Executor 属于执行面。[DeepSeek domain model](https://github.com/deepseek-ai/dsh-superagent-prototype/blob/main/docs/001-domain.md)

### A.2 核心判断

Orca 主要提供 Agent Runtime、IDE、Git worktree、会话管理和人机协同。上一版自建方案主要提供事件驱动的 Router、授权策略、任务状态、重试和消息投递。

两者的底层调用方式相近，都可以启动本地 Claude Code 或 Codex。控制面和状态归属不同，因此推荐把 Orca 放在执行层，自己的 Engine 放在控制层。

```mermaid
flowchart LR
    S[GitHub / Slack / Webhook] --> I[自建 Intake]
    I --> G[Deterministic Gate]
    G --> R[Router Agent]
    R --> T[Ticket + Mandate]
    T --> O[Orca Run / Task / Dispatch]
    O --> W[Claude Code 或 Codex Worker]
    W --> P[Worker Report]
    P --> D[自建数据库]
    D --> X[Outbox / PR / 消息]
```

### A.3 Orca 调用 Claude Code 和 Codex 的方式

#### A.3.1 终端模式

终端模式下，Orca 为任务创建独立 Git worktree，然后在 worktree 中启动 CLI 和 PTY。

```text
Orca Runtime
  ├── Git worktree
  ├── PTY terminal
  │     ├── claude
  │     └── codex
  └── session / status / transcript
```

Claude 使用本机的 `~/.claude` 登录状态。Codex 使用 `~/.codex`，额外账户可以使用独立的 `CODEX_HOME`。Orca 通过 PTY、终端标题、hooks 和进程状态判断 Agent 是否工作、等待输入或结束。[Claude Code in Orca](https://orca.dev/docs/agents/claude-code) · [Codex in Orca](https://orca.dev/docs/agents/codex) · [Agents and sessions](https://orca.dev/docs/model/agents-sessions)

#### A.3.2 Structured Chat 模式

对于支持的本地环境，Orca 可以使用 Structured Chat。这个模式由 Orca 的 provider runtime 处理结构化事件。

- Claude Code 使用 `stream-json` 输入输出模式
- Codex 使用 `codex app-server` 的 JSON-RPC 协议
- Orca 将消息、工具调用、审批、文件修改、子 Agent 和会话状态映射到 Chat UI

Claude 的 headless 入口支持 `--input-format stream-json` 和 `--output-format stream-json`。Codex app-server 提供 `thread`、`turn`、`item` 和流式通知。公开的 Orca 实现记录也显示了 Claude `stream-json` 子进程和 Codex `app-server` 子进程。[Orca Native Chat](https://orca.dev/docs/agents/native-chat) · [Orca issue #42611](https://github.com/stablyai/orca/issues/42611) · [Claude headless mode](https://code.claude.com/docs/en/headless) · [Codex App Server](https://learn.chatgpt.com/docs/app-server)

WSL、SSH 或不具备结构化实现的 Agent 会继续使用终端-backed 模式。Orca 的 Chat 和 CLI 选择会影响新会话的启动方式，已经存在的会话保持原来的模式。[Orca Native Chat](https://orca.dev/docs/agents/native-chat)

#### A.3.3 Orca Orchestration Worker

Orca 提供 `Run → Task → Dispatch → Worker` 的编排模型。`Run` 是编排命名空间，`Task` 表示工作项，`Dispatch` 表示一次执行尝试，`Worker` 是实际的 Claude Code、Codex 或其他 Agent 会话。

```bash
orca orchestration run-create \
  --objective "修复登录模块"

orca orchestration task-create \
  --task-title "Auth fix" \
  --spec "修复 token 刷新失败并补充测试"

orca orchestration worker-start \
  --task <task_id> \
  --worktree new-child \
  --agent codex \
  --setup run
```

使用 Claude 时，把 `--agent codex` 换成 `--agent claude`。Worker 通过 `worker_done` 报告结果，通过 `ask` 请求决策。Orca Runtime 负责 Dispatch ID、任务依赖、decision gate、停止、恢复和 Worker 生命周期。[Orca Orchestration](https://orca.dev/docs/cli/orchestration)

Worker 完成消息可以采用如下形式：

```bash
orca orchestration send \
  --type worker_done \
  --subject "完成登录修复" \
  --body "修复 token 刷新逻辑并补充测试" \
  --task-id <task_id> \
  --dispatch-id <dispatch_id> \
  --outcome succeeded \
  --files-modified "src/auth/refresh.ts,tests/auth.test.ts"
```

#### A.3.4 Orca Bots 和外部事件

Orca Bots 可以接收 Slack、GitHub、Linear 和定时任务，并在本机使用 Claude Code 或 Codex。代码变更通常交给独立 worktree 中的 Worker，会话和结果保留在 Orca 中。[Bots quickstart](https://orca.dev/docs/bots)

### A.4 Orca 与自建方案的差异

| 维度 | Orca | 自建 Engine + Router 方案 |
|---|---|---|
| Provider 调用 | PTY CLI 或 provider structured runtime | `codex exec`、`claude -p`，也可以接 app-server 或 SDK |
| Router | Coordinator Agent 加 Orca Task/Dispatch 状态 | Engine 加 Deterministic Gate，再调用 Router Agent |
| Worker | Orca 中的长期 Agent session | 一个 Ticket 对应一个可恢复 Assignment |
| 结果协议 | `worker_done`、`ask`、终端日志和会话记录 | JSON Schema 校验的结构化 Report |
| Canonical state | Orca Runtime、worktree 和 provider session | 自己的 SQLite 或 Postgres |
| 权限 | 新 Agent 默认预填全自动权限参数 | 宿主机固定 router/worker profile，并按任务授权 |
| 隔离 | Git worktree 隔离 checkout | worktree 加容器、沙箱、路径和网络策略 |
| 外部事件 | Bots、connectors 和 schedules | Source、Trigger、事件游标和幂等处理 |
| 人工交互 | Orca UI、审批卡、提问和手机端 | Outbox、结构化 Attention 和外部渠道 |
| 主要场景 | 本地 IDE、并行编码、人工审查和接管 | Webhook、GitHub 事件、后台任务和审计 |

Orca 默认会为 Claude 预填 `--dangerously-skip-permissions`，为 Codex 预填 `--dangerously-bypass-approvals-and-sandbox`。worktree 隔离 Git 文件视图，进程可以访问的文件、网络和凭据仍由操作系统环境决定。无人值守 Worker 应改成 Manual、Auto 或受控权限模式，并在需要时增加容器或操作系统级沙箱。[Supported agents](https://orca.dev/docs/agents/supported)

### A.5 推荐组合架构

#### A.5.1 自建系统负责的部分

自建 Engine 应负责以下状态和规则：

```text
sources
triggers
threads
decisions
tickets
mandates
assignments
agent_sessions
reports
outbox
```

Engine 应负责：

- 记录 Source 的读取位置，避免事件重放
- 对每个 Thread 串行执行 Router Eval
- 在模型调用之前执行身份、来源、权限和幂等检查
- 将 Router 的 provider 选择限制在白名单 profile
- 保存 `ticket_id`、`dispatch_id`、`worktree_id` 和 provider session ID
- 处理租约、并发、超时、指数退避和重启恢复
- 把 Worker 结果转换成统一 Report
- 通过 Outbox 发送评论、PR、Slack 或飞书消息

#### A.5.2 Orca 负责的部分

Orca 适合作为执行层，负责：

- 创建和管理 Git worktree
- 启动 Claude Code、Codex 和其他本地 Agent
- 管理 CLI 登录、账户切换和 provider 环境
- 提供 PTY 或 Structured Chat
- 管理远程主机、SSH worktree 和运行中的进程
- 展示 diff、终端输出、审批、问题和会话历史
- 承载 Worker 的人工接管

#### A.5.3 建议的控制流

```text
1. Source 收到 GitHub Issue 或 Slack 请求
2. Engine 写入不可变 Trigger
3. Deterministic Gate 校验来源和基础授权
4. Router 以只读 profile 判断 accept、stop、ignore 或 unavailable
5. Engine 将模型输出转换为 Mandate
6. Engine 创建 Ticket
7. Engine 创建 Orca Run、Task 和 Dispatch
8. Orca 在独立 worktree 启动 Claude Code 或 Codex
9. Worker 发送 worker_done 或 ask
10. Engine 校验 dispatch_id 并生成 Report
11. Review policy 决定是否需要继续、审查或提交 PR
12. Outbox 向原始渠道发送结果
```

### A.6 Router 设计

Router 建议使用只读权限。它可以读取以下信息：

```text
get_thread
get_open_tickets
get_recent_decisions
get_repository_metadata
get_changed_files
```

Router 只能返回 profile key，不应直接决定可执行文件、任意命令、sandbox 或凭据：

```json
{
  "action": "accept",
  "worker_profile": "codex-worker",
  "scope": {
    "repository": "org/repo",
    "base_ref": "main",
    "allowed_paths": ["src/", "tests/"],
    "allowed_actions": ["edit", "test", "commit", "pull_request"]
  },
  "reason": "用户明确要求修复登录错误"
}
```

Engine 再根据静态 profile 解析 provider 和权限：

```yaml
profiles:
  router-codex:
    provider: codex
    sandbox: read-only
    session_mode: ephemeral

  router-claude:
    provider: claude
    permission_mode: plan
    allowed_tools: [Read, Grep, Glob]
    session_mode: ephemeral

  worker-codex:
    provider: codex
    sandbox: workspace-write
    session_mode: resumable

  worker-claude:
    provider: claude
    permission_mode: acceptEdits
    allowed_tools: [Read, Edit, Bash]
    session_mode: resumable
```

### A.7 Worker Report

Orca 的 `worker_done` 消息适合做传输信号。Engine 仍应将它转换成统一 Report：

```json
{
  "status": "ready",
  "summary": "修复 token 刷新逻辑并补充测试",
  "changed_files": [
    "src/auth/refresh.ts",
    "tests/auth.test.ts"
  ],
  "tests": [
    {
      "command": "pnpm test",
      "result": "passed"
    }
  ],
  "question": null
}
```

`waiting`、`blocked`、`failed` 和 `ready` 应由结构化字段决定。Engine 不应从自由文本推断任务状态。

### A.8 两条落地路径

#### 路径 A 直接使用 Orca

适合本地 IDE 和人工参与较多的工作流。

```text
Orca Bot / Chat
    ↓
Orca Coordinator
    ↓
Orca Task / Dispatch
    ↓
Claude Code 或 Codex Worker
    ↓
Orca Review / PR
```

优点是开发量小，worktree、会话、登录、UI 和人工接管都已经存在。限制是授权、事件幂等、Report 规范和后台状态会较多地依赖 Orca Runtime。

#### 路径 B Orca 作为执行层

适合构建 DSH 风格的长期运行系统。

```text
自建 Source
    ↓
自建 Engine / Router / Policy / Database
    ↓
调用 Orca Run / Task / Dispatch
    ↓
Orca Worker
    ↓
自建 Report / Outbox
```

推荐采用这条路径。它能复用 Orca 的本地 Agent 能力，同时保留自己的授权、审计、重试和事件模型。

#### 路径 C 直接调用 CLI Adapter

适合没有 Orca UI 或需要独立后台服务的场景。

```text
Router
  ├── codex exec --json
  └── claude -p --output-format stream-json
```

这种方式更容易做严格的 JSON Report 和服务端调度。人工接管、PTY、原生审批和 UI 集成需要自己实现。

### A.9 实施顺序

1. 先实现 SQLite、Trigger、Ticket、Assignment 和 Report
2. 接入一个 Webhook Source
3. 实现 Deterministic Gate
4. 实现 Router 的只读 profile
5. 通过 Orca CLI 创建 worktree 和 Worker
6. 接收 `worker_done`、`ask` 和 Dispatch 状态
7. 增加重试、租约、重启恢复和 Outbox
8. 增加 Claude 与 Codex 的 profile 切换
9. 增加容器或操作系统级隔离
10. 最后再接入更多 connector、远程主机和自动化任务

### A.10 结论

对于本地多 Agent 编码，直接使用 Orca 可以快速获得完整的工作区、会话和人工审查体验。

对于 DeepSeek 风格的自主 Agent 系统，建议采用：

```text
自己的 Engine / Router / Policy / Database
                 ↓
       Orca Runtime / Worktree / Worker
                 ↓
        Claude Code 或 Codex
```

这样可以把 Orca 当作统一的本地执行器，而不是把整个业务状态和授权逻辑绑定在一个桌面 Agent IDE 里。

### A.11 其他同名 Orca 项目

如果这里指的是 [hcthisen/Orca](https://github.com/hcthisen/Orca)，它的设计更接近 Headless Adapter。一个默认的 Anthropic Orchestrator 负责拆分任务，在独立 worktree 中启动 Claude Code 或 Codex，完成后由另一家供应商进行 blind review，拒绝时恢复原 Worker 会话继续修改。这个调用方式与本文的路径 C 更接近。

### A.12 用户需求与本轮修正

本项目的目标是构建自己的 Super Agent，而不是直接把 Orca 作为控制面或运行时依赖。Router 和 Worker 采用不同的模型调用方式，同时优先使用 Codex 订阅中的模型额度。

许多使用者没有独立的 GPT API 额度，但已经登录 Codex 并拥有订阅额度。因此系统需要支持使用 Codex 的本地登录态调用模型。Router 可以支持 API 调用，但 API 不是使用 Codex 订阅额度的前提。

这里的“采用 Orca 的方式”指参考 Orca 源码中启动和管理 Codex 进程、处理 codex exec 或 codex app-server 事件、保存会话标识和恢复会话的实现。它不要求 Super Agent 依赖 Orca UI、Orca Runtime、Orca 数据库或 Orca Orchestration。

需求边界如下：

- 自建 Engine、Router、Policy、Database、Ticket、Assignment、Report 和 Outbox
- Router 和 Worker 可以使用不同的调用模式、会话模式和权限 profile
- 支持 Codex 订阅登录态作为模型调用来源
- 支持直接 API 作为可选 provider
- 支持单用户本地运行和多账户隔离
- 不把订阅凭据、任意命令或权限参数交给 Router 模型

### A.13 Codex 订阅额度优先的调用架构

#### A.13.1 设计定位

Orca 在本方案中是源码和实现方式的参考，不是必须部署的执行层。模型、传输方式和 Agent Runtime 分开配置。Router 和 Worker 即使使用同一个 Codex 模型，也使用不同的会话、工具和权限。

~~~text
自建 Super Agent Engine
  ├── Router Service
  │     ├── Codex Subscription Adapter
  │     └── API Adapter（可选）
  └── Worker Service
        └── Codex Subscription Adapter
              ├── codex exec --json
              └── codex app-server
~~~

这是一条“路径 C 的订阅版”路线。Engine 直接调用 Codex Adapter，Adapter 参考 Orca 的进程启动、事件解析和会话管理方式，但不依赖 Orca 的 UI 和 Runtime 状态。

#### A.13.2 Router 调用方式

默认优先使用 Codex Subscription Adapter。Router 由自建服务直接启动 codex exec --json，或者使用轻量的 codex app-server 客户端。Adapter 可以参考 Orca 源码处理进程启动、JSON 或 JSON-RPC 事件、session ID、超时和错误恢复。

Router 使用 ephemeral session、只读工具和严格 JSON Schema。它不创建工作区、不修改文件、不执行任意命令，只返回 action、worker_profile、scope 和 reason。如果用户配置了 API，API Adapter 可以作为替代或降级路径。

Router profile 示例：

~~~yaml
profiles:
  router-codex-subscription:
    provider: codex
    auth_source: codex_subscription
    transport: codex_exec_json
    runtime: ephemeral
    sandbox: read-only
    tools: [read_thread, read_tickets, read_repository_metadata]
    output_schema: router_decision_v1

  router-api:
    provider: api
    auth_source: api_key
    transport: responses_api
    runtime: stateless
    output_schema: router_decision_v1
~~~

#### A.13.3 Worker 调用方式

Worker 使用 Codex Subscription Adapter 启动可恢复的 Codex 会话。推荐使用 codex app-server 处理 thread、turn、item 和流式通知，并在独立 worktree、容器或操作系统沙箱中执行。环境不支持 app-server 时，可以使用 codex exec 或 PTY 方式。

Worker 的业务状态仍由自建 Engine 保存。Engine 需要保存 ticket_id、assignment_id、dispatch_id、worktree_id、CODEX_HOME 引用和 provider session ID，并把 Codex 事件转换为统一的 Worker Report。

Worker profile 示例：

~~~yaml
profiles:
  worker-codex-subscription:
    provider: codex
    auth_source: codex_subscription
    transport: codex_app_server
    runtime: resumable
    worktree: new-child
    sandbox: workspace-write
    report_schema: worker_report_v1

  worker-codex-cli:
    provider: codex
    auth_source: codex_subscription
    transport: codex_exec_json
    runtime: resumable
    worktree: new-child
    sandbox: workspace-write
    report_schema: worker_report_v1
~~~

#### A.13.4 统一调用流程

~~~text
1. Source 收到外部事件
2. Engine 写入 Trigger 并执行去重和基础授权
3. Router 使用 Codex 订阅 Adapter 或 API Adapter 返回结构化决定
4. Engine 根据静态 profile 解析 provider、工具和权限
5. Engine 创建 Ticket、Mandate 和 Assignment
6. Worker Adapter 启动 Codex 会话并绑定独立 worktree
7. Worker 发送事件、worker_done 或 ask
8. Engine 校验 session 和 assignment，并生成统一 Report
9. Review policy 决定继续、重试、人工处理或提交 PR
10. Outbox 向原始渠道发送结果
~~~

#### A.13.5 多账户与部署边界

单用户本地部署可以直接使用该用户的 Codex 登录态和 CODEX_HOME。多用户服务必须为每个账户隔离运行环境、CODEX_HOME、会话、worktree、配额记录和审计记录。不能让不同用户共享一份登录态来执行任务。

Engine 只保存账户引用和 provider session ID，不把原始订阅凭据放进 Router 输入、Ticket 或 Worker Report。账户没有可用的 Codex 订阅登录态时，系统应转到配置好的 API Adapter、其他 provider 或人工处理路径。

Codex CLI 和 app-server 的具体参数、登录行为和订阅额度规则取决于当前 Codex 版本与账户配置。实现应使用受支持的 CLI 或 app-server 接口，并在目标版本上验证额度和会话恢复行为。

### A.14 Codex 接入示例

以下示例展示 Codex Adapter 的调用方式。部署位置和 Claude Code 路径见正文。

~~~text
自建 Engine / Router / Policy / Database
        │
        ├── Router：Codex 订阅 Adapter 优先，API Adapter 可选
        │       ├── codex exec --json
        │       └── codex app-server client
        │
        └── Worker：Codex 订阅 Adapter
                ├── codex app-server
                └── codex exec / PTY fallback
~~~

Router 和 Worker 都由自建系统直接管理。Orca 只作为 Codex 调用、事件处理和会话恢复的源码参考。这样可以使用用户已有的 Codex 订阅额度，同时保留自己的状态、授权、审计、重试和多账户模型。

</details>
