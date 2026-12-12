# Sovra Agent 开发约定

- 需求和设计说明使用中文。开始前先读 [项目宪法](.specify/memory/constitution.md)、[故事地图](docs/user-story-map.md)和对应的 `specs/*/spec.md`。架构文档以第 1–10 节为准，附录仅供追溯。
- 故事优先级使用 P0/P1/P2/P3，不套用模板中 P1 最高的示例。全局 `US-xxx`、`AC-xx` 不回收；Spec Kit 局部 `User Story 1` 必须注明对应的全局编号。
- 先澄清规格，再计划、拆任务、检查覆盖、实现和验收。按最小用户旅程交付，不按技术层宣告完成。技术验证不得暗中锁定生产技术栈。
- 用 `python tools/check_sdd.py` 校验追踪关系。涉及运行行为时还要运行该功能的测试。报告时区分离线演练和真实验收。
- 不提交客户端凭据、会话目录或原始个人数据。不要为验证而默认启用付费 API、操作真实仓库或向真实渠道发消息。

## 目录与文件归属

当前目录树见 [README 的项目结构](README.md#项目结构)。新增或移动文件时按以下规则处理：

- **跨功能需求**：用户故事和发布范围维护在 `docs/user-story-map.md`；系统行为与 `AC-xx` 验收基线维护在 `orca-claude-codex-architecture.md`。功能规格引用全局编号，不复制整张故事表。
- **单个功能**：使用 `specs/NNN-short-name/`，三位数字与功能编号对应，例如 `F01` → `001-issue-to-result`。需求写入 `spec.md`，代码和测试的路径及理由写入 `plan.md` 的 `Project Structure`，进度更新到 `tasks.md`，复现步骤和证据写入 `quickstart.md`。
- **代码与工具**：隔离实验及其测试放在 `spikes/<实验名>/`，跨功能的仓库工具放在 `tools/`。生产实现按功能计划中选定的路径落地，不直接依赖实验代码。
- **流程配置**：项目原则维护在 `.specify/memory/constitution.md`。除非任务涉及工作流本身，不修改 `.specify/` 中的脚手架或 `.agents/skills/` 中的技能。
- **同步更新**：主要目录或运行入口变化时，在同一变更中更新 README 和相关功能计划。文件归属规则变化时再更新本节，避免维护两份目录树。
