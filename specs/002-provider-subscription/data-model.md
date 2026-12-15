# F02 数据模型与状态约束

[规格](spec.md) · [接口契约](contracts/provider-routing.md) · 这是业务记录及不变量，不指定生产数据库或传输协议。

## 选择与授权

| 记录 | 身份与主要字段 | 关系与约束 |
|---|---|---|
| 配置 `Profile` | `profile_id`、修订、客户端、管理来源、直连或转发、允许路径集合 | 稳定 ID 不用名称或代理地址。每条路径包含可接收任务的服务方、账户代号和计费类别的**组合**，不能把各列分别取并集后任意配对。一个配置可以是一组订阅。 |
| 设备观测 `Observation` | `runner_id`、本机配置引用、客户端及版本、有效认证类别、可达路径集合、隔离能力、证据引用、时间 | 由该设备证明本机引用对应哪份配置。管理来源未知不等于计费未知。认证冲突、不可控回退、凭据过期或无证据时不得推断可用。 |
| 角色绑定 `Binding` | `(work_id, role, revision)`、`profile_id`、绑定时的允许路径、选择层、`runner_id`、状态 | `work_id` 是一件工作的稳定关联键，接单前关联来源事件，接单后关联原 Ticket；不是会话 ID。每角色至多一版可发。更换设备须重新证明相同身份，不能仅按名称匹配。 |
| 费用许可 `PaidGrant` | `grant_id`、`profile_id`、允许路径、角色、项目和用途范围、状态、版本、操作者与生效时间 | 默认不存在。仅维护者可显式创建、收窄或撤销。单条许可须完整覆盖对应付费路径和使用场景。不能拼接多条不完整的权限。换账号或扩大范围需新授权。 |
| 预算规则 `BudgetPolicy` | `profile_id`、版本、模式、上限、币种、计量精度、周期、时区、生效时间和选择人 | 同一配置同一时间只有一条有效规则，非每张工单一份。变更有历史；仅提醒必须有主动选择记录。无预算不代表免费。 |

**已有的授权仍然独立**：建单前，Router 仅可按当前 Policy 在允许的数据范围内评估；只有 Eval 能创建 Ticket 和 Mandate。建单后校验当前尝试、Mandate、角色、接收方和具体操作权限。若路径可能产生额外费用，再核对 `PaidGrant` 和预算。仅有登录、选中配置或尚有余额均不授予任何上述权限。

## 绑定和交接（FR-001–004、006）

1. **首次选择**：先选运行设备和客户端，Router 无偏好时优先 Codex。按任务对该角色的指定、角色指定、设备上生效的外部配置、无外部配置时原生登录依次取第一个**已指定**项。指定失败与未指定不同；前者保留选择并暂停，禁止向下回退。原事件重投、转为 Ticket 及恢复均不重新继承已有绑定。
2. **继续**：`bound → paused → bound`，恢复必须重新核对。所有可能路径须为原配置允许集合与当前有效权限的子集，且实际出口受此约束。已批准的池内轮换不改绑定版本，池扩容不会自动扩大许可。外部 A 改 B 后，缺少独立 A 时旧任务暂停，即使 B 已获准。
3. **手动改选**：`bound/paused → switching → 新版 bound`。冻结该角色新发送，核对旧调用和目标权限；若检查失败保留旧版并暂停。成功时按旧版号条件更新，废止旧会话发送权，只影响目标角色。未授权内容不得进入新上下文，不能沿用带有旧历史的客户端会话。切换不是重建工作区、接单或重跑命令。
4. **交接单 `Handoff`**：记录工作键、前后版本、进展版本、目标、最新指令、决定、改动、脱敏的命令与结果、待办、在途工具 ID 和状态、权限摘要及历史引用。按接收方过滤每个字段及其来源，摘要也须过滤。引用不能包含密钥或直接下载凭证。每次展开按当前权限重查；已撤权的原文及派生摘要均不返回。证据缺失则暂停依赖步骤。正在运行的测试只追踪原 ID。
5. **人工停止**：当前工作进入 `stopped`，任何绑定均不可再发。撤销付费许可仅阻断相应付费路径，不等同于停止工单。旧尝试只允许补充事实和费用核对，不得更新当前进度或重启工作。

### T024 的 Go 持久化映射

`store.WorkRef` 只接收已登记的 `TriggerID` 或已有 `TicketID`，两者都有时必须对应同一件工作。通过 `Ticket → Mandate → Decision → Trigger` 查询原关系；`work_id` 为 `work:<ledger_identity.origin>:<Trigger ID>`。origin 已由迁移 007 持久保存，普通重启及快照保留它；不同权威账本即使事件数值相同也不串用工作键。解析或绑定都不创建工单与授权。

迁移 009 的 `provider_bindings` 按 `(work_id, role)` 主键和 `(trigger_id, role)` 唯一约束保存初版，绑定修订为 1，配置修订单独保存在 Profile 中。Profile 的管理来源、可空转发标志和完整 route tuple 作为不可被复核覆盖的 JSON 快照。`provider_binding_checks` 按自增序号追加脱敏 Inspection 与 `bound/paused`，绑定查询取最后一条；相邻完全相同的核对不增记，状态变化保留历史。首份快照与首条核对在同一 `write` 事务提交，不接受半份绑定。

本阶段的 `bound` 仅表示设备元数据与原快照匹配，仍为 `not_called`。后续须独立核对 Policy/Mandate、费用、当前尝试与实际出口。只读 `Binding` 可用于查看旧记录，不能据其历史状态解除暂停或恢复旧副本；`Bind` 才执行新的核对和落账，并受 `ErrRestoring` 保护。新设备暂不提供替换原设备的入口：返回 `runner_changed` 并保留原绑定，后续会话接续须另行证明身份。手动改选及其版本转换仍归 T035。

### T025 的设备内引用与读取失败

`runner.ConfigFile` 仅在设备内保存 `(profile_id, revision, client)` 对应的获准文件路径及父目录身份，不复制 Profile 的路由或维护选择优先级。它的字段不能通过 JSON 填充，序列化与普通格式化不包含路径。`ConfigObserver` 使用受信装配端指定的 Runner 身份；同名配置在另一设备的观测不能证明原设备可用。

预期 Profile 仍由 SelectionInput 或原 Binding 提供。文件只提供本次 Observation 的公开元数据；解析没有 Trusted，接入端核准来源后才设置。管理来源、转发标志、认证类别及完整服务/账户/计费组合彼此独立，未知不能从 Profile、工具名或代理地址补齐。仅有账户池证据也不能填写具体账户。

`Observation.ReadProblem` 是不进入 JSON 的受信读取失败码，限 `config_not_approved`、`config_unavailable`、`config_invalid`、`config_changed`。它不代表一条实际观测：Inspect 返回 `observed: null`、`unverified/not_called` 及固定诊断，原绑定仍保留并暂停。失败不得转换为 SelectionInput 的 nil。合法文件中的证据缺失与未知路径则保留实际已知字段，按原 Inspect 规则暂停。

本阶段没有新表或迁移。既有 `provider_binding_checks` 保存最终 Inspection，原配置及诊断在 Store.Bind 的同一短 write 事务内提交；设备文件读取和解析不占写事务。相同文件或相同失败重投不重复追加相邻核对，重启后仍读原 ID/修订对应的获准文件。任何历史 bound、受信来源或隔离声明都不授予费用与发送许可。

## 请求与证据（FR-005–007）

- **调用 `Dispatch`**：全局唯一 `request_id`，关联 `work_id`、角色、业务操作 ID、尝试、绑定版本、设备、所依据的权限和预算版本、待发送内容的受保护指纹、时间与结果引用。重投同一操作先查原调用，不能靠生成新 ID 绕开去重。同键不同内容报冲突。每次可独立收费的发送须受控，内部重试也不例外。
- **发送状态**：`prepared`（尚未交给出口）→ `sending`（可能发出）→ `sent` 或 `unknown`。只有能证明未发才可标为 `not_sent`。先持久化发送意图再交给唯一出口，崩溃后遗留的 `sending` 按未知处理；先核对，再决定是否允许新尝试。成功回执不等于已结算。
- **核对 `UsageEvidence`**：按 `(证据来源, evidence_id)` 去重，关联原请求和当时配置，记录实际服务方、账户代号、计费类别、金额依据、时间与脱敏引用。`not_called`（未调用）→ `pending`（已发或可能发出，注明确定程度）→ `verified` 或 `mismatch`。缺失或延迟保持待核实；只有池级证据时不能填写具体账户。已核实后出现矛盾也追加差异，冻结受影响路径，不改写旧结论。
- **业务完成、来源核实和金额结算是独立维度**。可确认套餐归属而无金额；已收到任务结果不代表套餐归属已核实。重启、切换、关闭工单或撤销许可均不能丢弃迟到的结算。审计记录不含私钥、访问令牌、环境变量值、原始对话或完整客户端日志。

### T026 的最小原请求关联与核对

`provider.UsageRequest` 只登记原请求事实，不是 T033 的准备记录或 T034 的发送许可。`store.RecordUsageRequest` 从同一账本的原 Trigger/Ticket 与 Binding 构造目标：请求 ID、原工作、角色、业务操作 ID、受保护内容指纹、绑定修订、原设备、客户端及配置 ID/修订。请求 ID 全库唯一，`(work_id, role, operation_id)` 唯一；重投、转单和重启均复用原身份，同键异义拒绝，不生成新身份绕过。

登记初态为 `not_called`，不从配置观测、工具回执、Ticket 或测试替身推断模型发送。核对输入分为受信的发送事实 `delivery`、业务结果 `result` 和用量凭据 `usage`，每份都须完整匹配原目标。`Trusted` 仅受信接入端设置，不进入 JSON；发送事实只描述 `possible/sent/not_sent`，不提供执行能力。结果完成不改变发送确定程度；用量凭据也不能自行把请求标成已发送。本轮没有真实发送事实来源，测试在测试文件内显式注入合成事实。

`Delivery=not_called` 表示账本尚未录入独立的出口事实；已有业务结果或用量声明时整体状态为 pending，不能据此承诺外部未发生调用。`not_sent` 才是受信出口提供的确认未发事实。`ConflictingID` 仅由 Store 依据证据键设置，JSON 及调用方声明不能代替持久查重。

`Usage` 分开保存发送确定程度、业务结果、来源状态、估算及结算。缺失或延迟保持 pending；已确认发送且取得原范围内完整 service/account/billing tuple 才能核实具体来源。池级凭据只核对原配置修订和完整候选 tuple，具体账户保持未知，池级金额不结算到单请求。请求级结算使用带币种、精度的非负整数，未知为 null；业务完成、token 数和估算金额均不代替结算。后来的相同或缺失凭据不清除已经核实的事实，矛盾保留原事实并追加差异。

池候选缺字段时保存在 `UnverifiedPoolRoutes`，不由原配置补齐，也不因未知误冻结；已核实的候选与部分来源事实矛盾时仍追加差异。多个部分声明仅作约束核对，不拼接输出完整路径；原范围完整且不存在同时满足全部声明的 tuple 时，判定证据矛盾。核对摘要按差异类型保留首个出处，各份证据和每次结论仍在历史中完整保存；`UsageEvidence.state` 对应该变体关联的 `UsageEntry.Usage.State`。

迁移 010 在原账本增加请求、证据身份、证据变体、逐次核对与冻结记录。证据按 `(source, evidence_id)` 固定原请求，同键相同规范化内容持久去重；同键不同内容在原请求上追加变体与差异，跨请求复用证据号拒绝。核对历史不可覆盖。冻结键为 `(work_id, role, binding_revision)`，约束该工作该角色的原配置路径；不波及其他角色或工作，不提供自动解冻。冻结与用量核对在同一 write 事务提交，后续 Bind 仍保存原快照并返回 paused/evidence_mismatch。停止工单可补充原请求的迟到事实，不能创建新请求或恢复授权；恢复库即使重复核对已有请求仍返回 ErrRestoring。

原请求关联不包含会话、工具桥、费用许可、预算预留或最终出口。冻结只是现有绑定入口的持久约束，不能冒充后续最终发送保护；历史查询也不授予执行权。

### T027 的 Codex 协议检查点

`CodexKey` 固定原 work_id、角色、绑定修订、设备、配置 ID/修订；客户端固定为 Codex。`CodexOptions.Request` 和每条输入都使用同一账本登记的原 UsageRequest，不从客户端消息创建工作、绑定或调用身份。`CodexInputReceipt.Attempt` 只是该输入的协议提交序号，不是 Assignment 或执行权代次。

| 记录 | 保存的事实 | 不代表什么 |
|---|---|---|
| `CodexCheckpoint` | 条件更新修订、原线程、创建/恢复请求及状态、已知轮次、原输入、审批、中断和 token 快照 | 可恢复的历史不能兑现当前执行或费用许可；每条新连接重新握手并核对当前轮次 |
| `CodexInputReceipt` | 完整 UsageTarget、threadId、expectedTurnId、实际 turnId、已核对的 itemId、原 JSON-RPC ID、协议序号及 unknown/accepted/rejected | accepted 只确认客户端接收，不表示已处理新要求、模型已发送、业务完成或用量已核实 |
| `CodexTurn` / `CodexInterrupt` | 原轮次 ID、inProgress/completed/interrupted/failed，以及中断请求 unknown/acknowledged | 旧轮结束不能关闭新轮；中断回执不是工具退出或整单撤权 |
| `CodexApproval` | 原 JSON-RPC ID 类型、方法、线程、轮次、itemId、规范化内容指纹及 pending/declined/cancelled | 后两者是本地否定决定的登记，不证明服务端已处理；没有自动批准、会话授权或策略修订 |
| `CodexTokens` | 每个已知轮次最近收到的 total、last 和可空上下文窗口 | 累计值不重复相加；缺字段不填零，不产生 Usage 的发送、来源、业务或金额结论 |

迁移 **011** 增加 `provider_codex_sessions` 和 `provider_codex_checks`，前者按原工作/角色/绑定修订唯一，后者按检查点修订追加并引用原 UsageRequest。配置仍由不可覆盖的 Binding 提供，不复制 Profile 或建立第二套账本。首次检查点、后续条件更新和历史在同一 write 事务提交；失败不留半份记录。所有普通写入，包括重复输入、初始化和迟到事件，仍受 ErrRestoring 保护。历史分页为 1–100 条，返回前释放快照。

每类检查点记录上限为 256，超过时拒绝继续，不通过删除旧输入或更换原请求号解除限制。流消息上限 64 KiB，文本至多 32 KiB 且编码后仍受完整消息上限约束。正文、命令、私人目录、原始错误和完整客户端响应均不入检查点；正文指纹、协议解析和外部流都在写事务外。

创建新线程的 pending 先落账，回执丢失时不能再建一个线程。恢复始终指定原 threadId；初始化状态不持久恢复。恢复结果缺少当前活动轮次或原轮终态时只能继续读取历史，不能使用旧 ActiveTurnID 改令。原输入只有匹配 clientUserMessageId/clientId、原内容指纹及线程/轮次的正向证据才确认接收；不同 itemId 重用同一 clientId 属于差异。缺历史和轮次结束都不确认未送达。

协议差异持久阻断本检查点的新输入，不自动解除。用量冻结仍由 T026 的原工作/角色/绑定修订约束，协议恢复不能清除它。当前工作或原绑定不可用时初始化、恢复、输入与否定审批响应均被阻断；停止后的原回执可以补记事实，不能更新 Ticket、Mandate、Assignment、工具调用或用量结论。最终发送、费用许可和工具授权仍由后续任务实现。

### T028 的 Claude 协议检查点

`ClaudeKey` 固定原 work_id、角色、绑定修订、设备和配置 ID/修订；客户端固定为 Claude。适配器与每条输入均复用同一 Store 已登记的原 `UsageRequest`，独立生成的输入 UUID 只用于协议关联，不创建新的工作、调用身份或执行权。`ClaudeConnection` 由受信端与显式流配对，固定客户端版本、session ID 和恢复方式；启动参数描述不证明实际进程应用了这些参数。

| 记录 | 保存的事实 | 约束与独立维度 |
|---|---|---|
| `ClaudeCheckpoint` | 条件更新修订、原 session ID、pending/confirmed/failed、持久阻断及各类协议记录 | 每条连接重新初始化；历史 confirmed 不能代替当前会话证据或解除停止、用量冻结和恢复库阻断 |
| `ClaudeInputReceipt` | 完整原 UsageTarget、独立 UUID、原会话、unknown/accepted | 原内容指纹已在 Target 中；unknown 先提交再写流，只有原 UUID、会话和正文指纹一致的回显才确认协议接收，不推进已读、业务完成或模型发送事实 |
| `ClaudePermission` | 字符串 request_id、原会话、tool_use_id、工具名、请求及输入指纹、显式输入 UUID、pending/denied/cancelled 和取消标志 | 否定意图先落账；重复保留决定，异义阻断。只允许明确 deny，未知工具或输入关联不能响应；客户端取消不证明工具退出 |
| `ClaudeTool` / `ClaudeToolResult` | 原会话、tool_use_id、工具名、输入或结果指纹、显式原输入关联及可空错误标志 | 工具声明和工具结果独立于用户输入回显，不保存命令、参数或结果正文，不更新原工具执行状态 |
| `ClaudeResult` | 结果自身的可空 UUID、原会话、声明指纹、subtype/is_error、终止原因、显式主输入 UUID、最多 64 项输入列表及已知原 request_id | 结果号不是输入号；列表可以截断，主输入另存。缺失或未知关联不按最近请求补齐；结果不确认输入送达或业务完成 |
| `ClaudeUsage` | `scope=session_snapshot`、可空 input/output/cache token、可空精确十进制 USD 金额字符串 | 原客户端累计快照可以含恢复前开销；重复不相加、不做差额分摊，不把缺失填零，也不写 Usage 的来源、金额结算或预算记录 |

迁移 **012** 在原账本增加 `provider_claude_sessions` 与 `provider_claude_checks`，按原工作/角色/绑定修订唯一，检查点修订及历史在同一短 write 事务提交。历史关联已有 UsageRequest，按 1–100 条分页并在返回前释放读快照；不复制 Binding 配置或建立第二套账本。CAS 拒绝旧修订，写失败原子回滚，重复核对仍受 ErrRestoring 保护。停止或冻结后仅允许补记已有检查点的迟到协议事实，不能增加输入或权限响应意图。

恢复明确指定原 session ID，初始化状态不从历史恢复。恢复缺少当前会话证据或仍有 unknown 输入时阻断新输入；核对仅读取原检查点并等待受信流，不发现历史目录、发送探测输入或重放整轮。错会话、异义、认证冲突和会话重置保留阻断，不能通过更换会话清空原输入或冻结。

流帧上限 64 KiB，正文至多 32 KiB 且编码后仍受整帧限制，各类记录至多 256 项，检查点至多 1 MiB。正文指纹、JSON 解析及外部 Send/Receive 在写事务外；检查点与对外事件不带原对话、命令、私人目录或原始客户端错误。真实进程、工具桥、费用许可和最终发送分别由后续任务实现。

### T029 的独立角色与受限工具桥

本阶段服务 US-002、US-016（FR-001、FR-003、FR-004），复用已有 `UsageRequest`、Binding、Codex/Claude 检查点和 F01 的 Assignment、Operation、Call、Receipt。没有新表或迁移，仍为 **001–012**；进程和桥的内存状态不是另一份工作、会话或费用账本。

| 记录或能力 | 原关联与边界 |
|---|---|
| `store.RoleSession` | 原 UsageRequest、固定客户端版本、原 thread/session、明确恢复方式和 Worker 的原 Assignment；Router 的 Assignment 必须为空。克隆配置集合，启动与工具动作均从同一 Store 重读原请求、工作、绑定、冻结和有效尝试。 |
| `runner.SessionIdentity` | 由受信装配从 RoleSession 得到工作、角色、设备、客户端、配置及绑定修订、原会话和尝试；客户端消息、clientInfo 和环境字段都不能更换身份。 |
| `runner.SessionRoot` / `SessionSupervisor` | 受信部署登记非项目的本地私有根目录。角色目录包含独立 home、tmp、config、appdata；根与子目录固定文件身份。工作/角色锁及设备/客户端/原会话锁保持独占，最多 16 个活动或待启动角色。 |
| `runner.SessionStream` / `Bridge` | 客户端 JSONL 与 MCP 分属两套 stdio，接收与发送解耦。MCP 只登记或查询原操作；同连接请求 ID 与跨连接业务操作键分别核对，工具结果缓存与返回切片独立。 |
| `ProcessExit` / `BridgeStats` | 所属进程退出与有界协议计数，用于本机诊断；不更新工具终态、Ticket、Assignment、模型输入接收或 Usage 的独立维度。 |

Linux 目录要求当前 UID 和 0700，锁文件须为私有单链接普通文件；Windows 使用当前用户拥有的受保护 DACL，并拒绝重解析点和多硬链接。启动前及使用角色流、登记和交付工具时复核原目录身份。非法启动结果不等待无界的 Wait；确认所属进程退出前保留锁和容量。真实原版启动器没有默认实现，缺少隔离及准入证据返回 `ErrSessionDisabled`。这些目录与管道约束不证明原版客户端的系统沙箱。

首次 Claude 会话已有明确 ID；首次 Codex 进程可以尚无 thread ID，此时工具保持阻断。受信端在原 Codex 检查点取得 thread 后调用无目标参数的 `Session.AttachOriginal`，只按该原请求的精确键读取，并取得会话独占；不搜索最近线程、移动目录、清空输入或建立替代会话。恢复方式只限制启动，首次连接后来产生检查点不因此失去工具关联；每项新工具仍须有该原请求在原会话的 accepted 输入证据。

`sovra_operation` 通过 Worker.Plan → Claim → runner.Record 返回原 call_id 和 `recorded`，不执行操作。受信 Runner 另调 Bridge.Execute，经原 Workspace.Run → Worker.Execute 完成最后核权和有界交付；模型没有 Execute、Shell、目录、验证结论或新增授权入口。`WithRoleSessionLifetime` 在原 withCall 的短 write 中核对会话约束和存活条件，停止、冻结、旧尝试及断桥后尚未交付的操作不能兑现。原 F01 普通入口保持原语义。

工具进入 `dispatching` 后，断桥、MCP 取消和角色退出不生成工具终态；原执行端使用独立上下文补记该调用的 completed 或 unknown。unknown、已完成调用和客户端 unknown 输入均不重跑。用量核对复用现有出口锁，与最终有界本机交付排序；流处理、等待、工具执行和指纹计算不占账本写事务。恢复库连重复核对仍返回 `ErrRestoring`，重开账本的旧 Assignment 不自动成为活动 Worker。

帧至多 64 KiB，角色收发队列各 16，MCP 请求及响应队列各 16、工作协程 4、每连接请求 ID 总数 256；写入等待上限 2 秒，请求处理上限 5 秒，角色 stderr 最多读取并丢弃 1 MiB。超限关闭该路径，不静默丢帧后沿最近输入继续。MCP 只返回原调用状态与结果摘要，不返回工作区正文、会话目录、环境、账号或原始错误。

### T030 的许可和预算修订映射

许可的 `scope` 为至多 256 个完整 `(role, project, purpose)` 组合，角色仅 router/worker，项目为脱敏稳定代号或明确的 owner/repository，用途为脱敏稳定代号。不支持通配或从各列拼接范围。`routes` 为至多 256 个完整 extra_paid/metered tuple，规范排序去重；创建时须在受信端明确提供的 Profile 内。收窄沿用 grant_id/profile_id，路径和范围均为原集合的子集且至少一项严格减少，空范围须显式撤销。撤销保留原范围与历史，不恢复原工作、不删除用量或输入。

迁移 **013** 在现有 Store 追加当前许可、许可历史、当前预算、预算历史及共同的管理操作记录。当前许可只持有一份 grant_id 的最新修订，历史不能作为活动许可；预算同一 profile_id 只持有最新一条规则。当前记录、操作指纹和历史在同一 write 内提交，CAS 拒绝旧修订。共同 operation_id 在许可与预算间也不得复用异义，指纹覆盖受信 actor、动作、目标、预期修订和规范化意图；相同操作重投返回当前记录，不重新执行或兑现旧修订。

`ManagementIdentity` 只由已核准的 Go 接入端创建，context 私有键与不可导出的字段不能由模型 JSON 填充。变更意图不是网络 DTO，不接收自报 actor、许可状态、修订结果或生效时间；T038 另行认证人工主体并映射明确意图。`PaidGrant.actor/effective_at` 与 `BudgetPolicy.actor/effective_at` 在提交时来自该上下文和 Store 的 UTC 时钟，立即生效，不支持未来排程。读取克隆路径、范围、金额和精度，历史分页后释放读快照。普通变更、重复核对和费用检查均受 ErrRestoring 保护，历史查询不提升恢复库。

BudgetPolicy 的修订 0、mode=off、金额/精度为空表示尚未设置；显式关闭保留正修订、操作者和时间。启用时 limit 为非负 int64（0 有效，null 非零），currency 为三个大写 ASCII 字母，precision 必须显式为 0–9，period 为 day/week/month，timezone 为可解析的 IANA 名称（不接受依赖宿主的 Local）。mode 留空时按 limit 是否存在取 strict/off；advisory 须保留本次受信管理意图的 advisory_chosen=true，strict/off 不继承旧提醒证据。字段不完整或矛盾拒绝整条规则，不自动填金额、币种、精度或周期。

费用匹配只查看最新许可，并要求单条完整覆盖本场景全部付费路径；订阅路径不从而取得额外付费权。Store 从原 WorkRef/Binding 推导项目与路径，不接受替换工作或配置快照；用途仅由受信 Engine 明确给出。返回值记录 matched grant_id/revision，是当时的领域结论，没有模型发送许可。T031/T032 必须复用预算修订与原请求身份，规则变化不提供已用/在途归零、释放未知费用或结算能力。

原操作指纹不包含后来 Profile 的可用性或元数据，重投先核对原意图后返回当前修订。新的 grant 必须校验完整明确的 Profile；narrow/revoke 仅依赖稳定目标与权威旧记录，预算仅依赖明确 profile_id，配置离线不阻止维护者收窄或撤销。费用匹配最多检查同一配置 256 条当前许可，超限拒绝整次检查，不截断候选后宣称匹配。

## 每份配置的预算（FR-005、EX-10）

`Window` 按 `(profile_id, start_utc, end_utc)` 唯一，边界按规则时区计算，左闭右开。启用预算时 `Charge` 以请求 ID 唯一关联一个窗口，保留上界依据、预留、估算、最终金额及结算证据。金额用约定精度的非负整数，保守上界向上取整；未知为 `null`，不视作 0。金额与币种、精度必须一致。

| 模式 | 发送前决定 | 调用后 |
|---|---|---|
| `off` 未设置 | 不判断金额，不跳过许可 | 保留可用证据 |
| `strict` 设置预算时默认 | 在权威账本原子预留，或核实等效硬限额；无法保证则暂停 | 核实最终费用后以实付替换原预留，仅一次 |
| `advisory` 仅提醒 | 明示非硬限额；达到或预计达到阈值时提醒，无法估算时提示未知，不因金额阻断 | 复核阈值，区分已结算和估算；同一证据重投不重复提醒 |

**严格预留算法**：在串行化事务内读取最新规则、窗口和原请求记录。设 `S` 为已结算合计、`H` 为所有未结预留、`U` 为本次可证明的最大额、`L` 为上限。只有 `S + H < L` 且 `S + H + U ≤ L` 才可新增预留；已预留请求复核时不能再加一次自身。上界要覆盖输入输出、内部调用、重试、备用路径和附加费。缺任一上界、历史有未覆盖的费用、周期归属不明或账本不可达，均不得靠估算放行。

**等效硬限额**：另一路证据，要求外部强制拒绝超额、覆盖相同账户和所有出口、金额和期间不宽于当前预算、计入并发在途且无法绕过。已耗尽时禁止发送。切换限额机制须先核对之前的支出与在途，不另发一份余额。离线只用模拟证明，不预设任何真实服务满足条件。

**恢复与变化**：预留在发送前明确取消且证明未发时释放；发送状态未知或结算延迟时保留，不因超时或重启归零。按实际发送归属窗口，跨界未发要重新预留，迟到结算回原窗口。修改金额、许可或模式不重置用量；变更周期、时区或币种时不得产生重叠可用余额。由仅提醒或未设置改为严格时若本期旧消费无法可靠计入则暂停。若实付超过承诺上界，保留真实金额、标记控制失效并冻结路径，不能截断金额来维持表面达标。

### T031 的预算证据与提醒

`BudgetFacts` 只描述本次判定的事实。已用、其他请求在途与含本次的全期预测共用明确币种及精度，均为可空的非负 int64 最小单位。已用是已结算额，预测是估算。历史覆盖不全时不能把局部小计当作本期全部费用。上界与硬限额各带独立的 `BudgetEvidence`，核对完整 UsageTarget、预算修订、周期、时区、当期稳定引用、币种、精度和脱敏出处。受信端对同一份证据只使用一个来源及编号，变体冲突按原证据核对规则处理。

- `CallBound` 是受信端证明的整次上界。输入、输出、内部调用、重试、备用、附加费逐项确认，覆盖的完整路径集合与原绑定一致。按剩余额度逐项减，避免大整数相加回绕。
- `HardLimit` 必须覆盖同一期间和全部出口，额度至多等于规则上限。独立证明已计入此前支出和并发在途，不能少于本地已知数。外部无条件拒绝超额且不可绕过。按其扣除已用及在途后的全部剩余额度给出保守预留建议，避免再发一份余额。切换机制仍需核对未结费用。
- `BudgetDecision` 只给出判断、原因或提醒码、依据、暂停后的核对建议和待预留金额。判定不改变账本。提醒按配置、规则修订、原请求号、证据来源与编号排重。一个 `BudgetNotices` 由调用方在同一批核对及重投间共享，首次取出一份独立快照，重复取出为空，原判定码保留。结束该批次后释放，跨进程持久去重及真实投递不在此层。

### T032 的费用窗口与结算

- 迁移 014 在原 Store 以配置和 UTC 起止秒为窗口主键。规则时区的自然周从周一开始，自然月从一日开始。日界取当地日期首次到达的时刻，覆盖零点跳时、重复小时和闰年二月。换规则时保守计入每笔相交旧窗口的完整金额，每个请求只计一次。未设置或关闭预算时无窗口，按原时刻记录，收到首次已发证明后以实际调用时间归期。
- `provider_charges.request_id` 引用 T026 的原请求。保存规则修订、窗口、依据、脱敏证明引用、单位、整次上界、当前占用及实付。请求级估算和结算出处分别从同一请求的 `Usage.Estimate` 和 `AmountProof` 读取。未设置及仅提醒无严格占用，实付未知保留空值。原凭据及变体仍只在用量历史追加。
- 共用预算不以设备、工作、角色、许可或配置修订分账。权威金额来自当前事务，逐项核对币种、精度与整数范围。改用硬限额时，证明须覆盖已知支出和其他请求占用。超过本地已知数的部分分别保留在窗口的 `extra_spent`、`extra_held`，不会随这笔调用释放。本地不能把未核销的外部在途提前还回。
- `provider_charge_gaps` 仅索引缺少可靠期间的原请求，包含从 013 升级的未明调用。它没有金额或授权。明确未发且无矛盾可移除相应缺口。历史不全不能用本地上界放行，仍可另核 T031 的完整等效硬限额。计量维度不兼容或累计溢出时严格模式暂停。
- 仅有预留、没有调用事实的请求可以在重新核对后换期。交付出口接入后还须在同事务排除发送意图。已发和可能已发保留占用，明确未发且没有冲突或业务结果才释放。请求级实付与已发送凭据可按任一顺序到达，齐备后以全额替换占用。迟到事实不改工作、尝试和授权。超界、单位不符或越过核准期间时，原绑定路径冻结，原差异与新事实一起保留。

### T033 的准备记录

迁移 015 的 `provider_dispatches.request_id` 主键引用 T026 的原请求。原表仍约束工作、角色、业务操作的唯一性。升级不补造准备记录，也不移动已有占用。首次有效核权固定用途。同一原请求的重复准备会重新检查，结论变化时更新一行。相同结论不改写时间。

| 场景 | 权限依据与用途 |
|---|---|
| 接单前 Router | 原 Trigger 仍在评估，Eval 与 Attempt 均有效，Policy 修订仍为当前且 Gate 允许评估。用途为 `assess`。 |
| 接单后 Router | 原 Ticket 仍在排队、运行或核对中，Mandate 有效。仅准备已提交进度的答复，用途为 `progress`。记录当前工单代次和指令版本，不使用 Worker 的 Assignment。 |
| 接单后 Worker | 原 Ticket 正在运行，Mandate、原工作区、Assignment、尝试、代次、指令修订和强度均匹配。按只读或补丁强度分别使用 `read` 或 `repair`。 |

`decision` 仅有 `paused`、`prepared`。记录含 UTC 核对时间、原目标、授权依据、可核实的观测和费用版本或暂停原因与下一步。原文、凭据、私人路径和工作区内容不入表。新增预留只在提交成功时返回，当前占用以 T032 为准。旧尝试和无执行权的请求只返回拒绝，不覆盖当前记录。

准备时 `Dispatch.result_ref` 为空，没有外部结果可引用。本表只反映最后一次有效尝试的检查。停止、Policy 改版、撤销费用许可、冻结和重启均可使历史结论失效。准备阶段没有发送意图，也不因暂停释放旧占用。后续出口必须另行排序和复核。

### T034 的发送意图和回执

迁移 016 追加 `provider_sends`。每次准备成功产生随机轮次，旧版 015 记录缺少轮次，须重准备。轮次只用于关联，不授予权限。记录按轮次唯一，保存原请求、准备快照、意图对应的用量检查序号、UTC 时刻、状态、原因和已接收的合成路径。受保护正文不落账。每个原请求至多一轮处于未决或已发状态。

- 意图与原用量 `possible` 同事务提交。活跃库重启将残留的 `sending` 记为 `unknown`。原请求身份、费用窗口及占用不变。独立证据即使没有改变摘要，只要新增了检查记录，也阻断本次交接。
- 接收在事务外完成。回执与用量、费用变化同事务写回。`sent` 可等待迟到的实付，不复用旧准备。明确未交付且没有矛盾时记 `not_sent` 并释放占用。重新准备按原身份追加新的用量检查，沿用原证据历史和去重键，按当前规则重新预留。
- 已发或结果未知的请求不能通过单独预留、再次准备、跨期或旧回执恢复发送。遇到外部证据按[出口契约](contracts/provider-routing.md#t034-模型出口契约)处理。恢复库始终不可发送。

### T035 修订历史与持久冻结

迁移 017 保留 `provider_bindings` 表名及原三字段外键，主键扩为 `(work_id, role, revision)`。同一工作/角色按连续修订追加，初版仍为 1；当前读取取最高版，历史核对必须同时匹配该修订。Profile、设备和选择层不可覆盖，旧 UsageRequest 继续通过其原修订取得完整快照。

`provider_switches` 关联共同的管理 operation_id，记录旧修订、目标意图、控制版本、冻结时间及 checking/bound/paused 结果。`provider_binding_holds` 按工作/角色保存本次持久冻结，引用原修订与操作。成功时新快照、核对、应用修订及移除本次冻结同事务提交；失败留旧版，重启将遗留 checking 记为暂停且不解除冻结。历史记录不形成第二份工作或费用账本。

切换检查不结算、释放或迁移旧费用。已发且尚待结算的请求可以在原账核对；未知发送、未知协议输入或未知工具不能被新修订抹去。迟到的原差异只冻结其原修订，不能误把新配置的观测写入旧版或暂停另一角色。未尝试的旧准备保留原记录及占用，旧轮次没有新的发送权。真实出口与结构化交接仍按后续任务取证。

### T036 的交接事实、资料及当次访问

`HandoffTarget` 固定原 work_id、role、binding_revision、runner_id、client、profile_id 与 profile_revision。每次初次交接和展开均与原 Store 当前绑定逐项比较，不能从旧 UsageTarget 或会话恢复记录替代。`HandoffFacts` 在同一短事务读取原工作、控制与指令修订、工作区、进展版本以及有界来源索引；来源仅有原 trigger、report、call 和 request，不包含历史正文。最终重新读取快照，变化或提交失败时不披露。

`HandoffMaterial` 的稳定 ref、work_id、类别、原来源、适用指令修订、结果出处、公开/敏感片段及派生来源由受信 Go 接入端明确提供。登记后正文和来源不可被同号覆盖；可用性及许可独立维护。`HandoffAccess` 是一个完整目标与完整 Route 集合，单条须覆盖该配置全部可能接收方，不拼接不完整许可。默认无许可，JSON 或缓存不能建立访问权。多条 Sources 同时成立才可披露，逐层复核至所有来源。每次交接或展开单独建立投影，任何派生来源撤权或缺失均过滤原文与摘要；已分类敏感片段始终剔除。

`Handoff` 保留 work_id、当前完整绑定/配置目标、上一绑定修订、当前指令/进展修订、原目标、最新指令、决定、已确认进展、改动、脱敏命令与结果、待办、原工具 ID/状态及适用修订、原授权摘要及 refs。首次仅短摘要，历史不内嵌正文。`Recall` 只展开明确 ref，原文、摘要和下一跳均按当次权限过滤；不可用统一返回缺口。`HandoffStep` 的证据依赖显式保存于本次受信计划，缺证只阻断依赖步骤。旧指令结果不证明当前版本通过，未知不晋升为成功。

资料目录是有界的受信接入投影，不是新的权威账本或会话缓存。重建目录初始无权限，内容快照不能恢复旧许可。资料读锁覆盖过滤到最终有界合成接收，权限变更与接收具有明确顺序。交接不建立工具、客户端或发送意图，不变更工单、工作区、T035 hold、原请求或 Charge；恢复库仍拒绝普通披露，真实远程顺序另验。

`HandoffProof` 保存可选的原 `protocol.Fact` 副本。`confirmed` 只确认原工具两端完成和结果引用匹配；`Verified` 独立核对原 call_id、请求指纹、结果 Ref、passed、验证版本和当前指令。原报告从已提交 status、verdict、version 及对应验证调用取得结论。原目标 trigger 只能对应指令修订 1；后续修订须关联同范围内已路由的人工追问，没有唯一映射时给出缺口。交接不修改输入消费游标。夹具 PID 可能在不同启动间复用。目录摘要、PID 和起止时间只用于关联诊断记录。[五包调度核对](quickstart.md#t036-五包调度核对)分开记录包放行、进程创建、夹具入口和等待返回。这些时间、标记文件和系统资源采样都不能替代原 call_id 或写入 HandoffProof。

### T036 测试夹具的临时记录

每次启动单独分配序号，关联用例、合成角色、进程类型和阶段。进程创建成功后才有 PID。启动结果、子进程入口、最后阶段、首次错误、上下文、退出和父读结果分别记录，未观察到的事实保留未知。每次启动有一份父端摘要，轮询只累计本次等待的次数和首末状态。两个子进程分别独占临时文件，按序写入阶段、步骤、固定类别及系统码，遇到首错即停止记录。每份最多 512 行，父端只接受 64 KiB 以内符合白名单的完整行。桥计数、当前测试进程的 goroutine 数和已有 Wait 报告的子进程 CPU 时间仅用于诊断。记录仅随测试存活，不新增业务实体、持久字段、迁移或资料许可。

## 任务引用的字段索引

以下是上文约束的逻辑字段名，非表结构要求。组合字段（如 `routes` 和 `scope`）按整体核对，不拆开拼接权限。

| 约束所在记录 | 逻辑字段 |
|---|---|
| Profile | `Profile.profile_id`、`Profile.revision`、`Profile.client`、`Profile.manager`、`Profile.forwarded`、`Profile.routes` |
| Observation | `Observation.runner_id`、`Observation.profile_id`、`Observation.client_version`、`Observation.auth_class`、`Observation.possible_routes`、`Observation.constrained`、`Observation.evidence_ref`、`Observation.observed_at` |
| Binding | `Binding.work_id`、`Binding.role`、`Binding.revision`、`Binding.profile_id`、`Binding.routes`、`Binding.layer`、`Binding.runner_id`、`Binding.state` |
| PaidGrant | `PaidGrant.grant_id`、`PaidGrant.profile_id`、`PaidGrant.routes`、`PaidGrant.scope`、`PaidGrant.state`、`PaidGrant.revision`、`PaidGrant.actor`、`PaidGrant.effective_at` |
| BudgetPolicy | `BudgetPolicy.profile_id`、`BudgetPolicy.revision`、`BudgetPolicy.mode`、`BudgetPolicy.limit`、`BudgetPolicy.currency`、`BudgetPolicy.precision`、`BudgetPolicy.period`、`BudgetPolicy.timezone`、`BudgetPolicy.effective_at`、`BudgetPolicy.actor` |
| Handoff | `Handoff.work_id`、`Handoff.revisions`、`Handoff.progress`、`Handoff.tools`、`Handoff.scope`、`Handoff.refs` |
| HandoffTarget | `HandoffTarget.work_id`、`HandoffTarget.role`、`HandoffTarget.binding_revision`、`HandoffTarget.runner_id`、`HandoffTarget.client`、`HandoffTarget.profile_id`、`HandoffTarget.profile_revision` |
| HandoffMaterial / HandoffAccess | `HandoffMaterial.ref`、`HandoffMaterial.origin`、`HandoffMaterial.instruction`、`HandoffMaterial.proof_ref`、`HandoffMaterial.sources`、`HandoffAccess.target`、`HandoffAccess.routes` |
| HandoffProof / Recall | `HandoffProof.fact`、`Recall.ref`、`Recall.state`、`Recall.instruction`、`Recall.verified`、`Recall.refs` |
| Dispatch | `Dispatch.request_id`、`Dispatch.work_id`、`Dispatch.role`、`Dispatch.operation_id`、`Dispatch.attempt`、`Dispatch.binding_revision`、`Dispatch.runner_id`、`Dispatch.policy_versions`、`Dispatch.fingerprint`、`Dispatch.state`、`Dispatch.result_ref`、`Dispatch.time` |
| UsageEvidence | `UsageEvidence.source`、`UsageEvidence.evidence_id`、`UsageEvidence.request_id`、`UsageEvidence.actual_route`、`UsageEvidence.amount`、`UsageEvidence.state`、`UsageEvidence.time`、`UsageEvidence.ref` |
| Window | `Window.profile_id`、`Window.start_utc`、`Window.end_utc` |
| Charge | `Charge.request_id`、`Charge.window`、`Charge.upper`、`Charge.hold`、`Charge.estimate`、`Charge.actual`、`Charge.evidence_ref` |

### T038 角色偏好和首次指定

迁移 023 在原管理操作表增加 assign 和 preference，重建后按原迁移流程核对外键。provider_preferences 以设备、角色为联合主键，保存当前偏好修订、脱敏 Profile 和最新操作号。取消指定存 JSON null 且修订递增。未设置的偏好为修订 0。单项指定只在原绑定不存在时与首版、检查记录和操作号一起提交。已有工作不跟随偏好变化，改选必须走冻结流程。

直接入口的操作摘要同时包含受信主体、原请求指纹及规范化意图，旧内部操作保持原摘要。读请求使用按查询内容计算的独立编号，不建操作记录。撤销和收窄只依赖原许可身份，即使当前配置不可读也能执行。
