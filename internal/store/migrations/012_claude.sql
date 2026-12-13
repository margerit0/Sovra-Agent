-- Claude 独立协议检查点，复用原 Binding 与 UsageRequest；不复制配置或会话正文。
CREATE TABLE provider_claude_sessions (
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    binding_revision INTEGER NOT NULL,
    revision INTEGER NOT NULL CHECK(revision > 0),
    checkpoint TEXT NOT NULL,
    PRIMARY KEY(work_id,role,binding_revision),
    FOREIGN KEY(work_id,role,binding_revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;

-- 条件更新和历史同事务提交；外部流、正文与指纹处理留在事务外。
CREATE TABLE provider_claude_checks (
    id INTEGER PRIMARY KEY,
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    binding_revision INTEGER NOT NULL,
    revision INTEGER NOT NULL CHECK(revision > 0),
    request_id TEXT NOT NULL REFERENCES provider_usage_requests(request_id),
    action TEXT NOT NULL,
    checkpoint TEXT NOT NULL,
    UNIQUE(work_id,role,binding_revision,revision),
    FOREIGN KEY(work_id,role,binding_revision) REFERENCES provider_claude_sessions(work_id,role,binding_revision)
) STRICT;
CREATE INDEX provider_claude_check_order ON provider_claude_checks(work_id,role,binding_revision,id);
