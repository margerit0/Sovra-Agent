# Git 提交身份

本说明只约束本项目的开发提交，不改变产品的工单、订阅或真实验收范围。

## 原因与修复

2026-12-17 的历史批次脚本用 `-c user.name=Codex` 和 `-c user.email=codex@local.invalid` 覆盖了维护者身份，部分脚本还隐藏全局配置并指定空钩子目录。修改全局 Git 身份不能阻止这些命令行覆盖。

仓库级 `user.name`、`user.email` 和 `user.useConfigOnly=true` 保证 Windows 与 WSL 使用同一明确身份。另用本机 `sovra.commitIdentityName` / `sovra.commitIdentityEmail` 固定预期身份；`prepare-commit-msg` 钩子在写入提交前核对实际 author 与 committer，不匹配时拒绝。本机配置与钩子不入 Git，代码和本说明随仓库保留。

## 新检出与检查

先选用已获维护者确认、能被 GitHub 归属的提交邮箱。不要从操作系统用户名猜测邮箱，不要把占位身份用于本项目。以下占位参数必须由维护者的既有身份替换：

```powershell
python tools/check_commit_identity.py --install --name '<维护者姓名>' --email '<已确认的提交邮箱>'
python tools/check_commit_identity.py
```

WSL 将 `python` 换为 `python3`。同一仓库的 linked worktree 共用配置与钩子；新克隆须再次安装。安装器不修改全局配置，遇到已有其他钩子或 `core.hooksPath` 时停止并保留它们，须先协调既有配置。

## 日常提交

按[任务提交](mvp-delivery.md#任务提交)核对暂存内容。每次提交前后按[验证与提交](../AGENTS.md#验证与提交)执行检查。前置检查须确认实际 author 和 committer 都等于本仓库固定身份，钩子检查失败也须停止提交。提交后立即核对写入的元数据。

```powershell
python tools/check_commit_identity.py --commit HEAD
```

检查器默认核对固定身份、实际 author/committer、配置与钩子；`--commit` 额外检查已写入的元数据。隐藏全局配置不影响仓库级固定身份；身份环境变量、命令行配置或 `--author` 导致实际身份不同会被拒绝。

`--no-verify` 不能跳过此 `prepare-commit-msg` 钩子。显式覆盖 `core.hooksPath`、删除钩子或直接使用 `commit-tree` 仍可绕开 Git 钩子，因此项目约定禁止这些提交方式，独立检查器也会拒绝异常钩子配置。钩子是开发防错措施，不是对恶意进程的安全隔离。

禁止通过 `-c user.name`、`-c user.email`、`--author`、`GIT_AUTHOR_*` 或 `GIT_COMMITTER_*` 覆盖身份。隔离验证隐藏全局配置时仍保留本仓库身份，合成身份只用于临时测试仓库。

`.sovra/` 中历史批次的提交脚本只保留作追溯，不得复用。新脚本须先核对身份和提交钩子。

## 隔离回归

```powershell
python -B -m unittest tools.test_check_commit_identity -v
python tools/check_sdd.py
python -B -m unittest discover -s tools -v
```

WSL 用同样的 `python3` 命令。测试仅在无账号临时仓库创建合成提交，不修改本仓库历史、不连接 GitHub。反例先证明只设置配置仍能被命令行覆盖，再验正确身份、错误 author/committer、`--author`、`--no-verify`、隐藏全局配置、linked worktree、已有钩子保留及提交后元数据核对。

GitHub 归属需另核实际远端提交。修改本地配置或安装钩子不会修正既有提交，也不授权推送或重写历史。
