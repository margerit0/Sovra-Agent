# ADR 004 · 原版客户端管理会话，Sovra 管理工作区操作

**已采纳接口方案 · 2026-12-12** · [选型总览](../tech-stack.md) · [接口实测](../../specs/002-provider-subscription/quickstart.md#adr-004-客户端接口检查) · [使用条件](../../specs/002-provider-subscription/research.md#adr-004-两款客户端的使用边界)

**决定**：由登录设备上的 Go Runner 直接启动原版客户端。Codex 用 `app-server` 的标准输入输出协议，Claude Code 用 `-p` 的双向 `stream-json`。Router 和 Worker 分别选择客户端。客户端会话与工作区工具分开，首选设备内受限的 MCP 标准输入输出桥。**这项决定选定接入接口，不授权真实调用，也不表示任何订阅组合已通过验收。**

## 为什么选这两条路径

| 选择 | 需要的能力与取舍 | 不作为默认路径的方案 |
|---|---|---|
| Codex app-server | 用 `threadId` 恢复会话，按 `turnId` 跟踪轮次、改令及中断。Runner 要处理双向请求、事件、版本差异和进程退出。 | `codex exec` 仅用于另行选择的有界评估，不能在会话失败后重跑整单。当前版本的 `thread/start.dynamicTools` 只出现在实验协议中，首版不依赖它。 |
| Claude Code CLI | Runner 保持输入输出流，按具体会话 ID 接续。能沿用 Go 进程管理，不额外引入 Python 或 TypeScript 运行时。输入回显不等于已按新要求工作。 | 如果 CLI 不能可靠处理同会话输入或权限事件，再独立评估官方 SDK。SDK 仍需核对实际身份和费用，不是另一份订阅。 |
| [MCP stdio](https://modelcontextprotocol.io/specification/latest/basic/transports) | 两款客户端共用少量工具。客户端启动设备内桥进程，Runner 校验其所属会话和操作范围。跨机只走 [ADR 003](003-runner-transport.md)，不公开客户端或 MCP 端口。 | 直接开放项目目录和内建 Shell 难以保证唯一写权限。若桥无法约束其他出口，停用受影响路径，不改为自动批准命令。 |

PTY 只用于明确的人工接管或调试，不能从屏幕文本认定完成。直接模型 API 是另外授权的配置，不用于补齐订阅组合，也不因登录、额度或协议失败自动启用。

## 用户把全量测试改为只验登录时

1. Worker 通过工具桥请求全量测试。Engine 校验工单和尝试，绑定工作区的 Runner 登记原操作，返回调用标识 `c12`。提交请求不等待测试结束，客户端仍可接收输入；断开桥进程也不能据此认定测试已退出。
2. Engine 持久保存新要求，更新指令版本。Codex 有活动轮次时以匹配的 `expectedTurnId` 调用 `turn/steer`；确认无活动轮次则在原线程开启下一轮。Claude Code 向原会话写入新消息。送达不明先核对，不能用新会话重放。
3. 只对目标调用 `c12` 执行获准的 `cancel_tool`。模型轮次中断、MCP 请求取消、停止整张工单是不同动作。按 [F03](../../specs/003-task-control-recovery/quickstart.md#获准后真实验收的最低证据) 核对原命令退出、无关任务仍运行和同一会话消费改令的顺序。只接受新要求与当前文件版本对应的验证结果。

## 哪些条件不满足就不发送

- **登录与费用**：用户在每台设备上通过原版客户端独立登录。Sovra 不代理登录，不提取或转交令牌。按[费用契约](../../specs/002-provider-subscription/contracts/provider-routing.md)逐角色核对任务指定、角色指定、首次继承和原生默认。不能限制备用路径、额外收费或客户端自行重试时暂停。用量证据缺失则标为待核实，不把 token 数或估价当作扣费凭据。
- **外部配置**：不读写 CC Switch 或 Magpie 的私有数据库，不轮换全局设置来模拟隔离。代理地址不能证明真实上游。外部切换只影响新任务，手动改选须独立授权并按目标范围交接。
- **设备与授权**：本机和自有云分别核对适用的官方接入条件。没有符合逐机登录要求的路径时，保留事件或原工单等待，不复制登录态、不改用干净检出、不以 API 代跑。恢复时先核对既有操作；换机只交接获准的事实与引用。
- **工具与数据**：每个角色会话独立进程，使用隔离的会话目录。Router 不获得项目写权限。Worker 的项目读写和测试也必须经过受控工具；配置、插件、钩子、内建工具、子进程和外发路径均须核查。只读设置、工具清单和提示词都不能单独证明隔离。最终接收端不能证明动作与撤权先后时不放行。

[本机检查](../../spikes/client_protocol/check_interfaces.py)只读取协议声明。真实验收仍需本机和自有云各四种搭配、两款管理工具的隔离对照，以及两款 Worker 的改令、撤权和恢复证据。缺口按 [F02 T017–T020](../../specs/002-provider-subscription/tasks.md)、[F03 T025–T028](../../specs/003-task-control-recovery/tasks.md) 和 [F04 验证指南](../../specs/004-local-cloud-continuity/quickstart.md) 分项记录。
