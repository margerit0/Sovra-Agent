# F02 路由与费用契约 v1

[数据约束](../data-model.md) · [预算样例](budget-cases.json) · [验证步骤](../quickstart.md)

下列名称是 [Runner Protocol](../../../orca-claude-codex-architecture.md) 的语义扩展，不是现成命令或公网 API。`inspect` 属于能力查询，准备与发送用于 `assess`、`start_assignment`、`deliver_input`、`resume_assignment` 等可能触发模型调用的路径；核对通过 `event`、`report`、`attention` 反馈。全本地也走同样的检查。

## 操作和权限

变更带 `operation_id`、目标和预期版本；身份来自经验证的调用上下文，不信任模型声明。重复操作返回当前记录，不能再次发送；同键异义返回 `id_conflict`，旧版写入返回 `stale_revision`。非法枚举、缺少必填字段、目标或权限无法核实都不得放行。仅提醒或未设预算时允许金额未知；调用后才会出现的用量凭证不作为预检必填项。

| 操作 | 请求的最小信息 | 结果和副作用 |
|---|---|---|
| `inspect` 维护者经 Engine → Runner | 设备、角色、客户端、可选配置引用 | 只返回管理来源、是否转发、认证类别、所有可能路径与隔离能力。不得附任务正文、启动模型、改全局选择或创建许可。 |
| `bind` Engine | 工作键、角色、设备、客户端、任务与角色指定项、设备观测 | 确定初始绑定及来源层，或带原因暂停。已有绑定只复核，不重新择优。 |
| `switch` 维护者 → Engine | 工作键、角色、原绑定版本、目标配置、目标设备 | 暂停旧出口，核对在途并按目标权限生成交接单。成功才换版；不重放旧请求。 |
| `recall` 新会话 → Engine | 工作键、角色、绑定版本、引用 | 对原文及派生内容重新鉴权，返回获准的脱敏片段或缺口，不返回已撤权摘要。 |
| `grant` / `narrow` / `revoke` / `budget` 维护者 → Engine | 配置、允许路径、角色、项目和用途或相应许可 ID；预算另带规则 | 查看或变更许可与规则的脱敏版本。为未授权配置设预算不能启用付费。撤销不删除旧账。 |
| `prepare` Engine | 请求和工作键、业务操作、当前尝试、角色、绑定版本、内容指纹、受信观测、费用依据 | 查重、核权、核路径、核预算。返回 `prepared` 或 `paused`；严格本地预留与记录原子提交。此时发送数仍为 0。 |
| `send` 受控出口 | 请求 ID、绑定和尝试版本、实际待发送内容、最新设备证明 | 最终复核并单次交付，返回发送状态；不能将 `prepared` 当作可离线兑现的许可。 |
| `reconcile` Runner 或授权核对方 → Engine | 原请求 ID、证据来源与 ID、原调用状态、实际路径和费用依据 | 追加脱敏证据，结算或保留预留，输出 `pending`、`verified`、`mismatch` 或确认未发。无新模型调用。 |

## 客户端会话与业务操作

[ADR 004](../../../docs/adr/004-agent-integration.md) 选择两种设备内会话接口。会话、模型请求和工具调用分别关联，不能互相代替。

| 要核对的事实 | 关联依据 | 不足以证明该事实的信号 |
|---|---|---|
| 当前会话可接续 | 工作键、角色、设备、绑定修订、尝试和原线程或会话 ID 均匹配，当前授权有效 | 同名配置、进程存活、最近打开的会话 |
| 新要求已经处理 | 当前尝试提交与输入序号、指令版本对应的处理事实 | 写入 stdin、`turn/steer` 返回、Claude 输入回显 |
| 实际发生的调用 | 原 `request_id` 与可信出口记录关联，逐次核对隐式重试和费用来源 | 启动一次客户端或完成一个模型轮次，不代表只发出一次请求 |
| 某项测试已经退出 | [Runner 原操作](../../004-local-cloud-continuity/contracts/runner.md#重连后核对原调用)的工单、`operation_id`、`call_id` 和执行端终态 | 轮次结束、断开工具桥或进程收到退出请求 |

客户端只提出操作意图，设备内工具桥从受信会话取得绑定，不接受模型自报的账号、工单权限、工作目录或费用许可。仅当当前尝试及工作区仍匹配时才可执行。模型会话更换不重置调用和预算预留。客户端内部无法逐次约束的路径不能从 `inspect` 进入 `send`。

## 维护者看到的结果

| 例子 | 预检 | 外发后 |
|---|---|---|
| 本机 Router 由 CC Switch 选择 Codex，实际直连 | `外部继承 · CC Switch 管理 · 直连 · 预期使用订阅 · 未调用` | 只有拿到该角色的套餐用量证据后，才显示 `原生订阅已核实` |
| 云端 Worker 由 Magpie 轮换已批准的 A、B | `任务指定 · Magpie 管理 · 转发 · 预计使用 A/B 订阅池 · 未调用` | 只证实使用该池时显示 `转发使用订阅 · 具体账户待核实`，不填写 A，也不算作原生验收 |
| 原 Worker 不能固定到 A | `Worker 暂停 · 无法保持原配置 A · 请恢复 A 的独立路由或手动改选` | 不向 B 发送内容；Router 可报告已提交进度 |

## 示例：只检查配置，再尝试付费

### T023 的 Go 被动观测边界

`internal/provider/inspect.go` 的 `Inspect` 消费 Engine 指定的 `InspectTarget`、预期 `Profile` 和可缺省的 `Observation`，不是读取客户端原始配置的接口。T025 负责在设备内接入具体配置来源，T038 负责管理主体权限，T040 负责真实设备准入。不得将模型输出或来源未核实的 JSON 直接当作设备观测。

- 对象以设备、客户端、稳定配置 ID 和修订核对；同名配置不跨设备复用。`Trusted` 只能由核实来源的接入端设置，JSON 中的同名字段不授予信任。设备内 `LocalRef` 不进入返回结构，普通格式化和 JSON 序列化均不包含它。
- 输出将 `expected` 与 `observed` 分开。管理来源取显式枚举，`forwarded: null` 表示未知；两者互不推断。认证类别另支持 `unknown`、`unavailable`、`conflict`、`helper_required`。需要脚本或刷新时只产生固定诊断，不执行核实动作。
- 只接收已脱敏的稳定代号：1–128 个 ASCII 字符，首字符为字母或数字，其余只允许字母、数字、`-`、`_`、`:`；拒绝 URL、路径、邮箱和常见密钥前缀。版本为至多 64 字符的归一化三段版本号，可带预发布或构建后缀。路径集合各至多 256 项，按服务、账户、计费的完整组合比较；缺服务、账户或计费信息时保留未知项，不丢弃备用路径。接入端仍须去除原始凭据；格式检查不是任意日志的自动脱敏器。
- `status: observed` 只表示这份输入的观测完整、身份匹配且路径未超出预期，`unverified` 表示存在缺口；两者的 `usage` 都是 `not_called`。没有观测则 `observed: null`。缺证、认证冲突、未知路径或隔离依据不足时不保留肯定的 `constrained` 声明。该字段也不是发送权、实际出口验证或后续持续有效的证明。
- 不合法或错对象的输入返回不含原值的固定错误，不返回半份结果。有效结果复制路径切片及可空标志，之后修改输入或显示结果不会改写另一方。包内无文件发现、进程、网络或写配置入口。

### T024 的 Go 初始绑定边界

`provider.Select` 是受信 Engine 使用的纯选择函数；`store.Bind(ctx, WorkRef, SelectionInput, observation)` 是真实的并发落账入口。它在现有短写事务内查询原工作及绑定，不接收模型自报的已有绑定。`store.Work` 只解析稳定工作键，`store.Binding` 只读最后一次核对事实，二者不提供发送能力。

- `SelectionInput` 指定设备和单个角色。首次客户端须先确定，Router 留空时取 Codex，Worker 明确提供。`Task`、`RoleDefault`、`External`、`Native` 是预期 Profile 的可空引用，严格取第一个非 nil 项。nil 必须表示确知未指定，不能把解析失败或观测缺失改为 nil。原生也须提供稳定引用；全部缺少或指定对象结构无效时返回固定错误，不虚构登录或回落到后面的可用配置。
- 已知 ID/修订但观测缺失时，照常保存选中项及 `paused`。不受信、错设备/客户端/ID/修订、非法观测产生固定诊断，不保存或回显原始输入。结果保留预期与实际的区别，`Trusted` 不能由 JSON 自报，设备内引用不入账。
- 工作键由账本 origin 和原 Trigger ID 确定；通过 Ticket 查询时沿 Eval 的原关系解析。重复、并发请求和重启只复核已有快照，忽略新偏好和最新 Profile。首次选择不创建 Ticket/Mandate；初版和核对结果原子提交，相邻重复核对不追加历史。
- 选择层为 `task`、`role`、`external`、`native`。配置修订与绑定修订分别保存。原池内完整 tuple 的子集可以通过元数据复核；新增账户、计费类别、服务或备用路径不能扩大原快照。首次未知的集合也不能由后续“同名最新配置”自动填充。缺失范围应保持暂停，后续明确改选走 T035。
- 换设备返回 `runner_changed`，原设备及工作键保持不变，不自行匹配同名配置。原观测恢复时可以重新核对原绑定；已撤权的工单仍 `paused/work_denied`，不会重新接单。此处不实现跨机身份证明或会话恢复。
- `bound`、`observed`、`constrained` 及 `not_called` 均不是模型发送许可。`Binding` 读取的状态属于历史事实；后续准备和每次实际交付必须按各自任务复核。普通 `Bind` 始终调用 `write`，旧快照恢复库返回 `ErrRestoring`，即使只是重投已有绑定也不能绕过。

生产表和恢复验证见[数据模型](../data-model.md#t024-的-go-持久化映射)及[Go 初始配置绑定](../quickstart.md#go-初始配置绑定)。T025 配置采集、T030 费用许可、T033–T034 最终发送、T035 手动改选及 T038 管理身份不由本接口代替。

### T025 的获准文件接入边界

`runner.AllowConfigFile(profile, absolutePath)` 由已经核准读取范围的设备装配端登记**一个明确的脱敏元数据文件**，仅提取 Profile 的稳定 ID、修订与客户端作为查找键。父目录必须存在、无符号链接别名并固定身份，文件暂不可读不表示配置未指定。引用不能由网络 JSON 或模型构造，默认没有任何登记；不检查用户的 HOME、客户端配置目录、管理工具私库或全局环境。此函数不负责 T038 的管理主体认证或 T040 的真实设备准入。

`runner.NewConfigObserver(runnerID, files...)` 创建该设备的只读接入上下文，同一查找键不得登记多个文件。`Observe(ctx, target)` 只读取与该设备及目标完全对应的引用，返回 Observation，不返回本机路径。读取有 64 KiB 上限，拒绝非普通文件、多硬链接、重解析点、父目录替换及读中检测到的文件变化，不执行任何内容。`ConfigFile` 和 ConfigObserver 的普通格式化及 JSON 序列化均不含设备内路径。

文件只接受 Observation 的公开元数据字段：`runner_id`、`profile_id`、`profile_revision`、`client`、`client_version`、`manager`、`forwarded`、`auth_class`、`possible_routes`、`constrained`、`evidence_ref`、`observed_at`。每条路径仅有 `service`、`account_ref`、`billing`。设备、ID、正修订及客户端必填；可缺省的管理来源、认证和计费归为 unknown，转发未知为 null，其余证据缺失保持缺口。不存在从预期、模型名、客户端名或转发地址补齐的路径。

`provider.DecodeManaged` 拒绝多份 JSON、重复键（含转义后的重复）、大小写别名、未知字段、非法枚举及未脱敏元数据。凭据、钩子、代理 URL、`trusted`、`LocalRef` 和 `ReadProblem` 不能混入文件；解析结果的 Trusted 始终为 false。只有已登记设备的接入点在读取后设置该标志，文件声明的设备、客户端、ID 和修订仍须由 Inspect 与实际目标比对。受信来源不等于已经验证真实上游或费用。

读取失败分别返回固定的 `config_not_approved`、`config_unavailable`、`config_invalid` 或 `config_changed`，没有原文、路径或系统错误。Inspect 将其记录为 `observed: null` 的暂停诊断，不伪造认证、账户或隔离能力。合法但缺证或未知上游的输入仍展示已知字段并暂停。**这些情况都不能使 SelectionInput 的某层变成 nil**。

同机组合入口 `ConfigObserver.Bind(ctx, store, WorkRef, SelectionInput)` 先查权威账本，优先确定原绑定目标；不以最新偏好选择待读文件。读取发生在事务外，随后原 Store.Bind 在 write 中重读并仲裁首次选择或复核，保留事件到 Ticket 的工作键、原设备、选择层和完整 Profile 快照。并发首次竞争以首个提交为准，输了竞争的其他观测只能导致暂停，不能替换胜出的配置。恢复库仍返回 ErrRestoring，停止工单仍为 work_denied。

这不是原版客户端配置格式或管理工具私库的读取器。当前生产入口消费获准的脱敏元数据，测试只使用显式临时文件和合成账户；真实登录、两款工具的隔离与请求级用量仍待 T040、T018 等任务分别取证。下方费用准备样例是逻辑协议消息，不是此文件格式。所有返回状态仍为元数据核对，不能据此发送模型请求。

### T026 的原请求核对边界

`store.RecordUsageRequest(ctx, WorkRef, UsageRequestInput)` 只登记身份，从账本原绑定取得配置与设备，不接收替换快照。请求号及原工作/角色/业务操作唯一，内容指纹须为受保护摘要；重复返回原身份，异义拒绝。登记时仍为 not_called，不能调用客户端、建单、派工或授权消费。

`provider.Reconcile(request, previous, evidence)` 是纯规则：输入来自已核准的原请求与受信事实；`store.ReconcileUsage` 经 write 持久化去重、变体、核对与冻结。证据携带完整原目标、source、evidence_id、时间及脱敏引用，分为 delivery/result/usage，不能混合字段或自行提交核实状态。JSON 不能自报 Trusted，所有别名与引用沿用 T023 的脱敏格式。delivery 的 possible 不等于 sent，result 完成不证明发送，usage 不提供执行权。

请求级用量按完整 tuple 与当时的原绑定核对，部分字段不拆列合并成完整路径；仅池级证据不能猜测具体账户或把总金额归到本请求。请求级实付与估算分别保存，金额携带币种及精度，null 不是零。缺证、迟到或信息不足保持 pending；来源已核实也可没有结算金额，金额可已结算但来源仍待核实。新的不完整证据不降级旧事实，矛盾追加差异并保持 mismatch。

同一 source/evidence_id 的相同规范化内容跨重启只记一次，改变内容保留原变体和新变体；跨请求重用证据号拒绝。实际来源、最终金额或发送事实互相矛盾时，冻结原工作/角色/绑定修订，后续 Bind 返回 paused/evidence_mismatch，其他工作和角色不受影响。冻结与差异原子提交；没有自动解冻，也不重发补证。`Usage` 与分页 `UsageHistory` 只读历史，恢复库仍不能经重复登记或核对写入。

时间统一为 UTC，候选按完整 tuple 排序去重，空集合与未提供集合统一，不能因此误记证据变体。未知池候选单独显示为待核实，不填充账户或金额；多个部分来源声明只约束原完整路径，不拼成一条新来源。当前摘要校验独立发送/结果出处、金额依据及派生状态，非法旧摘要不得被当成既有核实事实。

这是原请求事实的接收接口，不是 prepare/send 或真实客户端协议。本轮仅在测试显式注入合成发送与费用事实，不能据此声称真实请求、订阅或账单已经验证。现有 F01 工具调用不转成模型发送记录，当前费用、尝试、最终出口仍由各自后续任务核对。

### T027 的 Codex app-server 适配边界

`provider.NewCodex(ctx, CodexOptions)` 接收原 UsageRequest、明确核对的客户端版本、显式 CodexStream 和同一 Store 的 CodexJournal。T027 的支持基线为 **0.177.1 默认协议文本输入子集**；T041 的当前精确版本扩展按[下述契约](#t041-当前精确-codex-版本)独立验证。不从在线资料或 initialize.userAgent 判断安装版本；其他版本保持不兼容。没有默认流、进程启动、客户端发现、账户查询、凭据脚本、SDK 或 codex exec 回退。

### T041 当前精确 Codex 版本

目标为精确 `0.179.0-alpha.5.1`，保留原 `0.177.1`，不接受其他后缀、版本范围或自报安装信息。构造和原 RoleSession 使用同一版本判断；未知版本不发送协议，不启动角色进程。该判断只表示默认文本协议支持，不授信设备或开放真实出口。

新版本 thread/start、thread/resume 必须请求 untrusted、read-only 和 `approvalsReviewer=user`。成功响应必须明确返回原 untrusted 审批策略、user 审查者、readOnly 沙箱；networkAccess 缺省按该精确声明的 false 处理，显式值只允许布尔 false。缺字段、null、错误类型、自动审查、其他策略/沙箱、网络 true、重复字段或大小写别名均阻断后续输入，不重新创建线程或自动重试。线程通知或历史查询不替代这份当前连接的设置响应。

默认输入、clientUserMessageId/clientId 正向接收、expectedTurnId、原取消、历史核对、token 快照和否定审批沿用 T027。experimentalApi 保持 false，未知请求和能力不自动批准。当前版本的声明与隔离结果不能证明原版客户端实际应用设置、操作系统隔离、订阅身份或出口排序，T040 仍须逐项真实验收。

| 入口或事件 | 关联和结果 |
|---|---|
| `Initialize` | 发送 initialize 后等待对应响应，再发送无 ID 的 initialized；当前通知写入完成前不发线程请求。重开连接重新握手，旧线程响应不能绕过初始化。experimentalApi 始终 false。 |
| `OpenThread` | 只有无历史的新工作可用空 ID 调用 thread/start；恢复明确发送原 threadId。创建 pending 先保存，未知不再创建。恢复失败不猜最近会话；thread/started 可在响应前后到达，但只保留原线程。 |
| `DeliverInput` | 每个原业务操作已有独立 UsageRequest；正文须匹配原内容指纹。有当前轮时必需匹配 expectedTurnId，发送 turn/steer；确认无活动轮时才发 turn/start。两者都带原 request_id 作为 clientUserMessageId。 |
| 输入响应和历史 | 写入流仍 unknown；原关联的 turn/start、turn/steer 响应或带同一 clientId、指纹和原轮次的 UserMessage 才标 accepted。轮次结束、空历史、相同正文或别的 clientId 都不确认送达。 |
| `ReconcileInput` | 只向原线程发送 thread/read(includeTurns=true)，不发模型输入。恢复缺少当前轮次证据时允许继续查询，保持新输入阻断。匹配原输入的两个不同 itemId、错线程或错轮次拒绝并保留差异。 |
| 明确拒绝与再次提交 | 原请求验证错误 -32600/-32602 可记录 rejected；其他服务端错误和写失败保持 unknown。只在明确拒绝且原轮已结束后，由调用端显式把同一原输入提交到原线程下一轮；不自动重发或整轮重跑。 |
| 审批请求 | 保留原整数/字符串 ID、方法、线程、已知轮次、itemId 和内容指纹，不自动响应。恢复交错时可以记录原审批，恢复完成前不能答复。重复同义不新增，异义持久阻断。 |
| `ReplyApproval` | 仅接受显式 decline/cancel；权限请求返回空 permissions 与 turn 范围。拒绝 accept、acceptForSession 和策略修订，不承担 T029 工具授权。否定决定的登记或响应写入都不证明工具已退出。 |
| `Interrupt` 与轮次事件 | 明确原 threadId/turnId，回执单独记录。只有原轮次终态关闭该轮；已结束轮的迟到 started 不恢复，旧轮的 completed 不关闭当前新轮。没有 cancel_tool 或停止整单副作用。 |
| token 统计与其他通知 | total、last 原样快照，缺字段拒绝，不累加或结算。未使用的通知不形成业务事实，也不回显原文；动态工具和凭据刷新请求不作为支持能力。 |

JSON-RPC 保留双向请求、响应及通知的区别，字符串 ID 规范化转义但不与同值整数合并。消息拒绝重复键、大小写别名、错关联、非法 ID、多份 JSON、非法状态与超限输入。错误和事件不带原文、命令、目录、邮箱、凭据或原始客户端响应。

原输入和控制意图经 SaveCodex → write 提交后才交给流，外部 Send 与 Receive 分开，阻塞写者不占状态锁或写事务。收到的事实保存失败时阻断该连接后续输入，不能沿旧摘要继续。Store 对原请求、当前工作、固定配置和持久冻结重新核对；历史 bound、Trusted、not_called 或客户端可恢复均不是发送和消费许可。协议核对不更新 Usage 的独立维度。

本轮只用测试注入的双向流和临时账本验这些规则。真实进程、会话目录隔离、受限 MCP 桥、模型最终出口、费用与角色联装分别归 T029、T030–T034、T039、T040 等后续任务；不据此开放真实客户端或核销 AC-01/AC-02。

### T028 的 Claude 双向 stream-json 适配边界

`provider.NewClaude(ctx, ClaudeOptions)` 接收原 UsageRequest、T025 的受信脱敏 Observation、显式 ClaudeStream 和同一 Store 的 ClaudeJournal。支持范围固定为已核对公开声明的 **Claude Code 2.1.337 文本协议子集**，依据见[调研](../research.md#t028-双向文本协议支持范围--2026-12-13)。Observation 与连接版本须匹配；解析或客户端自报不能授信。其他版本、认证冲突或缺证保持可诊断阻断，不读取账号、刷新身份、执行 helper 或回退 SDK/API。

| 入口或事件 | 关联和结果 |
|---|---|
| `ClaudeConnection.Args` | 纯描述固定 `-p`、双向 stream-json、verbose、输入回显和 stdio 权限请求。首次显式 `--session-id=<ID>`，恢复显式 `--resume=<原ID>`；不使用 continue 或无值 resume。流元数据和描述不证明真实进程应用参数，T029 仍需单独验证。 |
| `Initialize` / `control_response` | 初始化意图先保存，再发送带字符串 request_id 的 control_request/initialize；只接受原 ID 对应的成功响应，拒绝混合 success/error。每条连接重新握手，旧响应不能绕过初始化；失败不创建替代会话。 |
| `system/init` | 核对原 session ID、固定版本、认证来源及支持的权限模式。恢复必须取得本连接的会话证据，不能依赖历史 confirmed；认证来源未知、helper 或与原观测冲突均阻断，不查询真实环境补齐。 |
| `DeliverInput` | 正文须匹配原 UsageRequest 内容指纹，写流前持久保存原目标、独立 UUID、session ID 和 unknown。原请求重投复用原 UUID；unknown 不重发，已 accepted 的重投也不再次写流。有未核清输入或恢复缺当前会话证据时不能提交新输入。 |
| 用户回显 | 同一原 UUID、原会话和正文指纹的正向回显才记 accepted。相同正文、不同 UUID、结果完成或写成功都不确认原输入送达；accepted 只表示协议接收，不推进已读、指令处理或模型发送事实。 |
| `ReconcileInput` | 只核对原检查点并等待受信流补充，不发历史查询或探测输入，不读取会话目录。缺少正向证据继续 unknown，不按最近会话或请求猜测，不重放整轮。 |
| `control_request/can_use_tool` | 保留字符串 request_id、tool_use_id、原会话及规范化请求/输入指纹；与已知工具声明和显式原输入关联核对。协议没有必需会话字段时仍依赖固定受信流；若外层或内层声明会话，必须一致。重投同义保留原决定，异义阻断；子代理和其他控制能力不支持。 |
| `ReplyPermission` | 仅支持显式 deny；须有原工具、相同输入指纹及已确认的原输入关联。否定意图先保存，再发 control_response/success 内嵌 behavior=deny；未知关联不能响应。无 allow、updatedInput、updatedPermissions 或会话授权入口，响应写入不证明客户端处理或工具退出。 |
| `control_cancel_request` | 只取消原权限 request_id，保留关联及此前的否定决定；不取消工具、停止整单或产生执行终态。 |
| assistant 工具声明 / user 工具结果 | 按原 tool_use_id、会话和指纹单独保存；未知、错对象或异义不能借回显取得权限。工具结果不当作用户输入送达，也不更新原执行记录。 |
| result 与用量 | 结果自身 UUID 与 user_message_uuid/user_message_uuids 分开，显式主输入与最多 64 项列表独立保存，只映射已知原请求。缺项、截断、合并输入或恢复前开销不分摊；累计 token 与精确十进制 USD 金额按 session_snapshot 保存，可空，不相加、不结算。 |
| 其他消息与会话重置 | 未使用通知不形成业务事实或返回原文。会话重置、认证状态冲突、错会话及不兼容能力持久阻断，不能通过新会话清零、改源或重放恢复。 |

这不是 JSON-RPC，不采用 Codex thread/turn 和回执规则。输入拒绝重复 JSON 键、大小写别名、多份 JSON、非法 UUID、错关联及超限帧；事件只返回脱敏协议事实。各类记录有界，完整限制及字段见[数据模型](../data-model.md#t028-的-claude-协议检查点)。

原输入和否定响应经 SaveClaude → write 提交后才写流，外部 Send/Receive 分开且不占写事务；接收事实保存失败时阻断该连接的后续输入。Store 重新核对原请求、工作、配置、停止和用量冻结，CAS 与历史原子提交；所有普通写入仍受 ErrRestoring 保护。迟到事实只补已有检查点，不能创建新输入或否定响应意图。客户端声明、bound、Trusted、not_called 与可恢复均不提供消费许可，协议事实不更新 Usage 的发送、业务、来源和结算维度。

本阶段用合成双向流、测试进程和临时真实 Store 验证。真实客户端、独立进程/会话目录、受限 MCP 桥、最终发送、费用与联装仍由 T029、T030–T034、T039、T040 等后续任务完成；本契约不核销 AC-01/AC-02 或真实订阅验收。

### T029 的角色进程与 MCP stdio 边界

此入口服务 US-002、US-016（FR-001、FR-003、FR-004；SC-001、SC-003；AC-01、AC-02、EX-09）。`NewSessionSupervisor` 只接收受信 Go 装配能力；生产没有命令选择、测试模式、客户端发现或默认启动器，缺少原版隔离证据保持禁用。测试只在 *_test.go 显式启动无账号二进制，不能据此放行原版客户端、内建工具、钩子、插件或其他出口。

固定支持 **MCP 2025-11-25 stdio 子集**，公开依据见[调研](../research.md#t029-mcp-与进程装配取舍--2026-12-14)。消息为有界 UTF-8 JSON-RPC 2.0，逐行分帧；客户端协议与 MCP 是两套独立管道。身份来自所属角色与原 Store 关联，消息不能提供 work、角色、设备、binding、session、目录或授权。

| 消息或入口 | 支持行为 |
|---|---|
| `initialize` → `notifications/initialized` | 客户端能力必须为空，服务器只声明 tools。只有明确请求固定版本、完整写出响应且收到 initialized 后才进入工具阶段；处理客户端已读响应而 Write 尚未返回的竞争，不放行未完成握手的工具。 |
| `ping` | 可在初始化期间请求，空结果；独立接收不等待工具执行。其他未协商方法返回固定错误，未知通知阻断连接。 |
| `tools/list` | Worker 只得到 sovra_operation 与 sovra_result，Router 工具清单为空；不支持分页、实验任务、采样、资源、插件或权限扩展。工具清单不授予操作许可。 |
| `tools/call: sovra_operation` | 只接受 operation_id、read/edit/verify/patch、原版本 expected 和 edit 的有界 value。原 Assignment 与工作区来自装配；按原操作键 Plan、Claim、Record，返回原 call_id 和登记状态。 |
| `tools/call: sovra_result` | 只接受本桥所属的 call_id，查询状态及已取得的工具摘要；不能跨桥或跨工作查询，不重启工具来补结果。 |
| `notifications/cancelled` | 按同方向原请求 ID 的 JSON 类型取消仍在处理的协议等待，不返回响应；未知、已完成、初始化及畸形取消忽略。取消不终止原工具、模型轮次或整张工单。 |
| 受信 `Session.AttachOriginal` / `Bridge.Execute` | 前者无目标参数，只从精确原 Codex 检查点取得首次 thread；后者通过 F01 原工作区及 Worker 最后交付。两者均不是 MCP 方法。 |

请求 ID 接受非空有界字符串或规范整数，字符串与整数不合并，null、小数、同连接重用和异义均拒绝；换 MCP ID 不改变原业务操作键。重复原操作仍返回原 call_id，同键不同动作、版本或参数持久记冲突。畸形 JSON、重复键、大小写别名、超限帧、未知字段和篡改目标不能产生新操作；接口只返回固定错误或关闭路径，不回显原值。

下面是隔离样例文件的一项登记请求；expected 是原文件摘要，没有 Shell、路径或验证结论：

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sovra_operation","arguments":{"operation_id":"edit-original","action":"edit","expected":"d6f1319c9620f4dc2551012701a3b0ecc909a64f7de915ef8022292de3fdcc72","value":"Sign in"}}}
```

成功响应的 content 与 structuredContent 包含相同的 `{call_id, state:"recorded"}`，isError 为 false；**登记不是执行、完成或消费许可**。受信 Runner 明确交付后才能补工具事实，MCP 查询只返回版本、验证结论和数据摘要。返回结果的切片不能修改缓存；缓存缺失不触发重跑。

启动、原输入、工具计划、登记和最终交付分别核对当前工作、绑定、原冻结及有效尝试。缺 accepted 原输入不能登记工具；未知输入、会话重置、错版本、原配置不可保持、目录替换和旧快照均阻断。断桥发生在最终交付前时零新增动作；已经 dispatching 的原工具可补迟到事实，未知不能自动重启。用量冻结与有界本机交付经原出口锁排序，不把长等待放进短 write。

角色流与 MCP 的资源上限见[数据模型](../data-model.md#t029-的独立角色与受限工具桥)。输出堵塞、队列满、角色退出和桥断开不等于工具已退出；单一管道关闭不影响另一套管道的接收能力。没有自动重启或改换请求/目标的恢复入口。模型输入回显、MCP 登记、工具终态和客户端用量各自记录，不改变原 Usage 的发送、业务、来源或结算结论。

### T030 的显式管理与费用匹配边界

`TrustManagementIdentity` / `WithManagementIdentity` 仅供已核准的受信 Go 接入端装配，不能用模型、项目命令、同一系统账号或 JSON 自报 maintainer 建立管理身份。本阶段没有默认管理上下文；实际人工认证通道归 T038。`GrantChange`、`BudgetChange` 不接受 JSON 反序列化，未来管理入口须先认证，再将严格解析的 DTO 映射成显式领域意图。

| 入口 | 输入和结果 |
|---|---|
| `ChangePaidGrant` | 受信 Profile、operation_id、grant/narrow/revoke、grant_id、profile_id、预期修订及完整路径/范围。grant 只创建不存在的身份；narrow 必须严格减少原集合；revoke 只改变状态并保留历史。返回当前 PaidGrant，不产生模型调用。 |
| `SetBudgetPolicy` | 受信 Profile、operation_id、profile_id、预期修订和完整 BudgetRule。未选模式默认 strict/off；advisory 必须有本次 advisory_chosen。每次明确修订保留历史，不能沿旧模式暗中降级。 |
| `PaidGrant` / `PaidGrantHistory`、`BudgetPolicy` / `BudgetPolicyHistory` | 只供受信内部审计的独立快照，历史有限分页；T038 负责对外读取权限。尚未设置预算返回 revision=0 的 off，而显式关闭有正修订与历史。 |
| `CheckPaidGrant` | 原 WorkRef、角色和受信 Engine 明确给出的用途。原项目、配置及候选路径从同一 Store 的原工作/Binding 取得；停止、冻结、暂停、未知路径或缺少完整单条许可均拒绝。匹配只返回费用领域结论，不能作为离线兑现的发送能力。 |

同一 operation_id 在许可与预算中共用去重空间。相同规范化意图重投返回最新记录；换主体、目标、动作、预期修订或内容返回 id_conflict，未命中原操作的旧版变更返回 stale_revision。两类变更的 UTC 生效时间由 Store 在提交时产生，立即生效，不从请求接受时间或自报时间猜测。CAS、当前记录、历史和操作键一起提交，失败不得留下有效半记录。恢复库的普通写入及重复检查仍 ErrRestoring。

后来配置的客户端、账户、配置修订或可用性不进入原操作指纹，也不能在重投时重新授权。新 grant 才校验完整 Profile 与明确付费路径；narrow/revoke 从权威旧许可核对稳定 ID 和子集，只需明确的 Profile ID，预算同样不依赖其他元数据。当前配置无法使用也可撤销，换账号或扩大范围仍需新的明确授权。

完整 Route tuple 与 `(role, project, purpose)` 均按整体核对，不能把两条不完整许可拼成一份；新的账号、路径或扩大范围需要新 grant_id 的明确授权。预算记录不授予费用或工单权限，撤销费用也不自动停止工单。T030 不触及原输入 unknown、工具终态、用量、Window/Charge 或 T031–T034 的实际预算与发送；管理保存和检查本身零模型/付费调用。

### T031 预算判定

`provider.DecideBudget(request, policy, periodID, facts)` 由受信 Go 调用端使用。原 UsageRequest 和当前 BudgetPolicy 来自同一权威账本，periodID 独立指明本次适用期间。各份证据须由已核实来源的接入端归一化，拒绝 JSON 自报。模型、配置文件、估价、CLI 参数和历史规则都不能证明存在硬限额。此函数不接收 gate，前序权限和当前出口检查由调用端独立执行。

- 目标及规则须合法且配置相同。未设置或显式关闭只跳过金额。默认严格由 T030 规范化，缺少本次主动选择的仅提醒规则无效。
- 严格模式只采纳[完整证明](../data-model.md#t031-的预算证据与提醒)。本地分支检查本期已用及其他请求在途，再核对整次上界。外部硬限额分支单独核对其同范围金额和强制性，不依赖本地上界。一次只提交一种证明，不从两份不完整的证据拼出可用余额。已耗尽或余额不足返回 paused/budget_exhausted，证明不足返回 paused/bound_unknown，均无新增预留。暂停时 NextAction 指出应核对的依据。
- 仅提醒用已结算额和含本次的全期预测分别与上限比较，不累加二者。历史覆盖不全时不能把局部预测当作全期预测，仍保留已知已结算额的达标事实。达到或预计达到阈值给出 advisory_threshold，无法估算给出 advisory_unknown，两者同时成立给出 advisory_both。金额未知仍为 prepared，负数、错维度或错对象属于无效输入，返回错误且不给有效判定。提醒带已核实与预测金额、可能超支说明，仅供有权维护者查看。
- `BudgetNotices.Take` 只提取本批次首次出现的提醒，不发送消息。prepared 表示预算这一项满足条件，reserved 是待原子写入的新增值。最终出口仍须复核授权、原调用、期间、余额及证明有效性。

### T032 原请求费用核对

`BudgetWindow(policy, at)` 返回 UTC 左闭右开窗口。受信端将 `Window.ID()` 与原目标、规则修订和完整费用证明一起传入 `Store.ReserveCharge(ctx, ref, purpose, facts)`。只接受有对应付费路径的原请求。Store 在取得写锁后重算窗口、检查原工作和当前完整许可，按配置汇总其他请求。传入的已用和在途不能覆盖账本，更高的快照提示历史缺口。仅提醒和未设预算不取得严格预留。

- `prepared` 只表示预算核对通过。相同请求、规则、期间及占用重投返回新增值 0。身份不符、已存在调用事实或同一期间同一修订变更占用时拒绝复用。严格预算暂停返回 T031 的原因和核对建议。事务失败不返回有效决定，恢复库仍拒写。
- `ReconcileUsage` 继续接收独立用量与发送凭据。`delivery=sent` 的时间是原调用时间，账单到达时间不改变窗口。`not_sent` 须有独立证据，初始 `not_called`、停止、撤销、断线和重启均不触发退款。池级证据及估算不结算。差异码 `charge_overrun`、`charge_unit`、`charge_period` 分别表示超界、单位不符和越期交付。原差异冻结与费用变化原子提交。
- 后续准备必须复用同一写事务内的 `reserveCharge`。单独读取预留、历史或许可均不能授权实际发送。T032 不提供准备、发送、自动重试或解冻入口。

### T033 的 Go 准备入口

`engine.Prepare(ctx, ledger, in, text)` 由受信控制面调用。先用 T026 登记原操作。传入 `store.Preparation` 的原目标、工作引用和当前 Eval 或 Assignment，另给出已按用途过滤的文本、本次内容获准披露的完整路径集合 `Allowed`、受信设备观测、额度状态 `Quota` 和费用证据。此结构拒绝 JSON 反序列化。Engine 在写锁外按 Codex 或 Claude 文本协议计算指纹。只支持非空、不含 NUL、至多 32 KiB 的 UTF-8 文本。

- `Store.PrepareDispatch` 用一次普通写事务重读原请求。原目标、操作或内容不符，以及已登记的用途被改变，均返回 `ErrUsageConflict`。无当前执行权返回 `paused/work_denied`。恢复库拒绝重投。授权分支见[准备记录](../data-model.md#t033-的准备记录)。
- 证据冻结返回 `evidence_mismatch`。原调用已有交付、结果或用量事实，原协议有本次输入、未明输入或会话阻断时，返回 `outcome_unknown` 待核对。准备不清理原记录。
- 重检固定配置，不能以历史 `bound` 代替观测。本次完整候选集合须与最近绑定核对一致且逐项获准披露。观测不得早于该核对。认证、隔离或任一备用不合格均暂停。只有 `Quota=available` 通过，`exhausted` 和未知分别返回 `quota_exhausted`、`quota_unknown`。恢复时由受信端重新核对原路径。
- 全订阅不写费用占用。含付费候选时，单条当前许可须覆盖全部付费路径和原角色、项目、用途。按 T032 重算规则和窗口，严格预留与本次记录一起提交。保留仅提醒的判定及通知依据。提交失败返回空结果和错误。
- 成功只返回 `store.Dispatch` 的准备结论，没有模型或渠道调用。失联时保留原事件或原工单，重新评估和接单仍走 F01。T034 负责发送前再次核对。

### T034 模型出口契约

`engine.Send(ctx, ledger, dispatch, exit)` 只从准备结果取原目标和本轮 `PreparationID`。其余字段从原账本读取。无准备、旧轮次、重复提交和恢复库均拒绝。内部重试、备用和额外付费没有独立通道。每次尝试都要经过此入口。没有可约束的最终接收方时禁用。

1. 仅提供 `runner.NewSyntheticModelExit(route, inspect)`。接收方固定一个完整服务、账户和计费组合。受信的 `inspect` 在意图提交后取得本次 `store.Preparation` 与已过滤文本。它在事务外运行，不能据此启动客户端或发送正文。输入须独占且代表交接时实际可约束的状态。没有实时依据时不提供肯定观测。
2. 交接复核原操作、内容、用途、当前 Policy 或 Mandate、尝试和指令、冻结、协议输入、候选集合、披露范围、实际接收方、额度、许可及其修订。严格模式按其他请求重算余额，本次预留须存在且期间、依据类别和金额匹配，不在此处补做预留。仅提醒模式返回当次预算提示。
3. `SendResult.State` 为 `sent`、`not_sent` 或 `unknown`。空结果和错误不能用来推断未发。退出或回执提交失败时只核对原请求。已发只证明合成接收，不证明实际服务方、业务成功或结算。未发可按原操作重新准备，旧轮次永久失效。
4. 对退出后未决意图，受信的独立 `delivery=not_sent` 证据须以 `Ref` 关联该轮 `PreparationID`，由原 `ReconcileUsage` 入口去重。编号本身不构成证明。活跃交接时拒绝退款，错误轮次及未解决的冲突不能释放。未接入客户端或模型自报的未发结论。

### T035 指定工作与角色的改选

`engine.Switch` 只接受受信维护上下文、原 WorkRef、角色、预期绑定修订、明确目标 Profile/Runner 及该角色获准的完整接收方集合。目标意图拒绝 JSON 自报；操作号与许可、预算共用管理去重空间。同号同义只读当前结果，不再次检查或切换；异义、错主体、错误工作或旧修订不能改动任何角色。

1. 原工作仍获授权时，先保存指定角色的冻结和旧修订。目标检查在事务外进行，只有受信、当次、完整且可隔离的观测、可用额度及当前目标许可才可能通过；管理身份本身不授予接收范围或付费权。
2. 最终事务再次核对原控制版本与在途状态。发送意图尚未核清、可能已发、协议输入未知或工具结果不明时保留旧版并暂停，不重发、不释放。冻结前已完成的接收只能补回执及费用；可证未发的原发送按 T034 核对，不复用旧准备。目标检查失败、停止、撤销或中断均不能变成切换成功。
3. 成功只追加指定工作/角色的下一修订，保存完整目标核对并撤掉本次冻结。原修订、工单、工作区、工具、进展与旧用量不覆盖。旧准备、旧会话及旧桥的新动作在当前入口被拒绝；迟到事实仍引用旧修订。下一次新调用另行准备及复核费用，不因切换获得发送权。
4. 失败的持久暂停不能由外部默认改选、普通 Bind、重投或重启解除。新的明确改选可以重新检查。池内合法轮换继续使用原绑定修订；脱离原池必须明确改选。无 T036 交接内容、实际客户端或跨机保证。

**许可与预留的时刻**。一次准备、预留或交付复核在取得写锁后由 Store 确定本次判定时刻。按该时刻核对当前许可的生效边界及本次预算期间。生效前拒绝，不创建预留；恰好生效仍须满足全部其他条件。再次准备、实际交付及重启后各自重新取时、读当前修订，调用方不得指定授权时钟。

### T036 的结构化交接与逐次展开

`engine.DeliverHandoff` 接收原 Store、明确的受信资料目录、原 WorkRef、完整 HandoffTarget、必要引用/待办计划及固定合成接收方。`engine.RecallHandoff` 只接收同一对象和一个稳定 ref，不能把上次交接或缓存正文作为输入兑现。二者均为 Go 能力接口，拒绝 JSON 自报的资料、计划或目标权限；没有文件发现、模型、客户端、工具执行或渠道发送能力。

1. 在原账本读取本次工作、有效授权、当前绑定与控制修订、原工作区和来源索引；错工作、角色、目标配置、设备、客户端或旧修订拒绝。原工单停止或恢复库阻断时不披露。T035 的暂停可如实交接，读取不解除暂停，也不给执行或费用许可。
2. 每条资料须对应本单的原 trigger/report/call/request。目标与指令投影分别对应原请求和当前指令修订，旧指令不能顶替最新要求。命令、结果、改动与进展须核原调用状态及结果出处；旧修订单列历史，缺证或未知不报当前验证通过。仅用明确分类的公开片段，敏感片段不进入初次、展开、错误、日志或资料格式化。
3. 单条资料许可覆盖完整目标与该配置全部可能接收方。初次使用短摘要与获准引用，整段历史只按需展开。每次展开重查资料及全部派生来源的当前许可和可用性，受限下一跳也过滤。多条来源汇合后再派生时，任一分支失权都不能以其余分支或先前成功展开的缓存返回合并正文和摘要。不区分无权、来源不明和不存在的详细原因，返回固定缺口。
4. 待办逐项声明依赖。资料缺失只使相关步骤 blocked；独立且已知步骤仍 available。原测试按原 call_id 跟踪，未开始、在途、unknown、缺证与已完成分开；交接和召回不调用任何测试、工具或客户端。接收方核对原调用 ID 和原账本状态。PID 相同或采样时间重叠都不能用来合并调用。夹具的启动和退出码仅作诊断，不能推断工具状态或验证结论。
5. 资料过滤与正文组装在写事务外；资料访问锁保留到最终检查及同步合成接收。最后短事务重新读取并比较原事实，提交成功后在归还同一写连接前接收。撤权先生效时后续原文和摘要接收为零，接收先完成时保留已披露事实。只支持有界固定的进程内接收方，无远程 I/O、后台重试或真实客户端保证。

指令映射不能把原目标 trigger 标为修订 2 或更高；后续修订只接受原范围内已路由的人工追问，缺唯一当前映射保持缺口。`confirmed` 表示两端完成及结果出处一致，`Verified` 另核原 Fact 的 call_id、请求指纹、结果引用与 passed 结论，以及当前指令和验证版本；已完成但 failed、没有 Fact 或旧版本均不能标为通过。报告从原已提交记录核 status、verdict 及对应验证调用。原资料、单个片段及可选 Fact 的普通格式化和 JSON 都不回显正文。

默认资料目录无权限。受信维护上下文分别登记资料、变更完整目标许可和可用性；登记或保留正文不授予权限，不能用同号变更来源。最多 256 项资料/引用/原事实，单项正文与整份交接至多 32 KiB，摘要有独立较小上限。超限不给半份可用结果。不新增迁移或第二份工作/授权/费用账本，T037 恢复、T038 管理认证和 T039 联装仍独立。

**测试诊断边界**。桥夹具在测试内部保留启动器首错的阶段和脱敏错误码。记录失败不重试、不改变原错误及退出码。子进程读回复遇到 EOF 后仍可退出 0，不能据此认定已发布标记。握手步骤发布成功也不能证明后续步骤已完成。对外仍按既有 T029 契约返回通用错误。诊断不占用角色或 MCP 的协议帧，不向模型、调用者、资料目录或交接接收方增加任何字段。原调用是否通过仍由 T036 的原事实判据决定。

### 费用准备样例

下面是虚构的设备观测。`manager` 可为 `native`、`cc_switch`、`magpie` 或 `unknown`，与 `forwarded` 相互独立。`billing` 区分 `subscription`、`extra_paid`、`metered`、`unknown`。`constrained` 表示能在发送时强制限定集合，而非仅观察到当前首选项。

```json
{
  "v": 1, "op": "inspect", "role": "worker", "runner_id": "local-1",
  "client": "claude", "profile_id": "profile-a", "manager": "magpie",
  "forwarded": true, "auth_class": "gateway", "constrained": true,
  "possible_routes": [{"service": "svc-a", "account_ref": "acct-7", "billing": "metered"}],
  "evidence_ref": "obs-41", "usage": "not_called"
}
```

即使上述路径和费用许可都有效，设置预算后没有可靠上界时，`prepare` 仍应返回下列决定。维护者能看到恢复建议；普通渠道只收到有权查看的工单进度，不披露账户或预算细节。

```json
{
  "v": 1, "op": "prepare", "request_id": "req-9", "work_id": "work-4",
  "role": "worker", "runner_id": "local-1", "binding_revision": 2,
  "profile_id": "profile-a", "mode": "strict", "decision": "paused",
  "reason": "bound_unknown", "usage": "not_called", "reserved": 0,
  "next_action": "核对整次调用的费用上界，或由维护者另行选择预算模式。"
}
```

## 发送与恢复边界

1. `prepare` 的输入来自可信控制面与设备，不采纳模型自报的费用上界、获准账户或权限。预留按 [Window 和 Charge 规则](../data-model.md)计算。离线向量的 `gate` 是前序检查的**模拟结果**，不是调用方可提交的放行字段。
2. `send` 对内容指纹、执行权、授权版本、当前路由及所有回退、预算窗口和预留再检查。撤销、切换、停止与提交到实际出口必须有唯一顺序：撤销先于交付则该请求不能发；已交付的调用只核对。预检与出口之间禁止依赖可被全局切换的裸代理。不能保证顺序、控制客户端后台重发或联系权威端时暂停，不能只检查一次 CLI 启动。
3. 只有唯一出口能把请求从 `prepared` 变为 `sending`。先持久化意图，崩溃窗口内不得再发。权限变更且确定尚未外发时取消旧准备并释放预留。回执丢失不释放，`reconcile` 先按原调用核对，迟到证据只记原配置。已确定未发可经新一轮授权和准备重试，不复用旧发送权。
4. 只在维护者视图展示原因、设备、角色、已发状态及下一步。不同工作或不同配置相互隔离。接单前保留待评估事件，已接单保留 Ticket，均不得隐式回退。若 Router 仍可用，它只能根据已提交事实答复。

| 暂停或提醒码 | 行为与恢复建议 |
|---|---|
| `route_unknown` / `route_unapproved` / `isolation_lost` | 证据不足、含越界备用或不能保持原配置；恢复受限路径或明确改选后复核。 |
| `auth_unavailable` / `quota_exhausted` | 在指定设备恢复登录、代理或额度；不自动开通付费。 |
| `work_denied` / `grant_denied` | 分别核对执行权与费用许可。已停止工单不得恢复。 |
| `bound_unknown` / `budget_exhausted` | 严格模式无法证明上界或剩余额度不足，核对预留、消费和有效规则。 |
| `advisory_threshold` / `advisory_unknown` / `advisory_both` | **提醒，不是拒绝**；标注金额依据、可能超支或无法估算。 |
| `outcome_unknown` / `evidence_mismatch` | 核对原请求；矛盾时冻结对应路径、列出受影响的已发请求，保留差异。 |

## 静态预算向量的读法

[budget-cases.json](budget-cases.json) 每行是一笔独立的模拟付费申请。`limit` 为 `null` 代表没有预算；有预算但 `mode` 为 `null` 取严格。`spent` 已结算，`held` 其他请求在途预留，`upper` 为整次可证上界，`forecast` 为含本次在内的全期预测总额；样例均为同一期同一币种的最小单位。`gate` 非 `ok` 时立即暂停。实际使用中已知已结算额达到预算时，即使后续费用未知也要同时提醒已达阈值与剩余费用未知。`expected` 依次为决定、原因或提醒、**新增**预留金额；0 不表示实际免费。仅覆盖本地预留分支，真实授权、并发与外部硬限额另验。

### T038 同机维护动作

复用 F03 的一次认证连接。仅独立登记的维护者可以读取或变更，授权工单暂停不产生查看权。请求带 ID、Action、Expected 与按动作编码的 Args。未知字段、重复字段、自报身份及不匹配的修订不返回明细。

| 动作 | 对象与预期修订 |
|---|---|
| inspect、binding、usage | 分别核对目标配置版本、当前工作角色绑定版本、原用量所属工作角色及当时绑定版本。只读，不发送模型请求。 |
| showPreference、showGrant、showBudget | 查询设备角色偏好、许可或配置预算的当前修订。使用 ProviderQuery 生成 q- 开头的只读编号。 |
| preference、assign、switch | 设备角色偏好修改或清空按当前偏好修订。单工作首次指定仅可用 0。改选须给出旧绑定修订。指定配置另带明确的配置 ID 和版本。 |
| grant、narrow、revoke、budget | 原许可或预算修订。费用范围由完整路径及角色、项目和用途组成，预算不能创建许可。 |

变更保留稳定操作号，不使用只读前缀。重投返回当前事实或原改选决定与当前选择。管理端只传脱敏代号和规则，观测与允许路径不接受正文注入。断连或提交不明须按原操作核对。
