# ADR 001 · Engine 与 Runner 统一使用 Go

**已采纳，2026-12-12** · [选型总览](../tech-stack.md) · [Runner 契约](../../specs/004-local-cloud-continuity/contracts/runner.md)

**决定**：Sovra MVP 后端采用全 Go 方案。Engine 和 Runner 职责独立，使用同一个 Go 模块，按平台各构建一份 `sovra`。全本地可在同一进程运行，跨机时各设备独立运行。`cmd/sovra` 拟提供 `local`、`engine`、`runner`、`ctl` 入口。Git、Agent 客户端和项目工具仍需单独安装。

## 为什么不拆成 Go Engine 和 Rust Runner

首个部署组合是一台 Windows 电脑和一台 Linux 云主机。个人维护者需要在两端排查同一次操作：谁授权、是否启动、何时退出、断线后能否重试。全 Go 可以共用消息校验、诊断和测试工具，按平台维护一套构建流程。混用两种语言还要维护两套工具链，验证两端对同一消息的解释一致，并为全本地模式增加进程间通信或跨语言调用。

例如用户要求“停全量测试，只跑登录模块”（US-007），此时电脑又断线（US-020）。[Go 的 `Process.Kill`](https://pkg.go.dev/os#Process.Kill) 只针对指定进程；[Rust 的 `Child`](https://doc.rust-lang.org/std/process/struct.Child.html) 离开作用域也不会自动终止子进程。无论哪种语言，Runner 都要核对原调用及其受控进程树，Engine 在结果不明时不能放行冲突写入。换语言不能替代这项验收。

| 候选 | 取舍 |
|---|---|
| **全 Go（采纳）** | 标准库覆盖进程管道、HTTP、TLS 和取消通知。仍须实现平台监督、客户端协议与版本检查。 |
| Go Engine + Rust Runner | Rust 的[所有权机制](https://doc.rust-lang.org/book/ch04-01-what-is-ownership.html)适合精细控制资源生命周期。目前没有实测证据表明 Runner 的资源开销值得引入第二套工具链。 |
| 全 Rust | 同样可用单一工具链。当前重点是会话调度、外部进程和恢复，尚无必须绕开垃圾回收的约束，优先使用 Go 标准库完成这些工作。 |
| TypeScript + Node.js | [子进程 API](https://nodejs.org/api/child_process.html)可接入两类 CLI，但需管理运行时或打包。若将来必须使用专用 SDK，先隔离单个适配器，再评估整体迁移。 |
| Python | [异步子进程](https://docs.python.org/3/library/asyncio-subprocess.html)便于验证；保留现有工具与实验，不把实验代码拼装成生产后端。 |

## 验证与重新评估

- 以 Go 1.27.x 为基线，调研版本 [1.27.5](https://go.dev/doc/devel/release)。建工程时复核安全修订并锁定工具链。两端都要实际运行，覆盖中文及空格路径、双向管道、输出背压、定向取消、残留子进程和断线重连。选型不代表这些验证已经通过。
- Runner 契约以版本化消息、状态语义和[跨部署样例](../../specs/004-local-cloud-continuity/contracts/handoff-cases.json)为准，不依赖 Go 内存对象。若实测定位到 Go Runner 自身的内存或控制延迟超出明确预算，或平台隔离要求无法满足，才比较替代实现。Rust 原型须在同一负载下解决该问题并通过同一组控制与恢复验收，再考虑只替换 Runner。
