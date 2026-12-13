-- 协议检查点复用原工作、角色、绑定和请求；不保存第二套配置或原始会话。
CREATE TABLE provider_codex_sessions (
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    binding_revision INTEGER NOT NULL,
    revision INTEGER NOT NULL CHECK(revision > 0),
    checkpoint TEXT NOT NULL,
    PRIMARY KEY(work_id,role,binding_revision),
    FOREIGN KEY(work_id,role,binding_revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;

-- 追加有界事实摘要。写意图先提交，外部流与正文处理不占写事务。
CREATE TABLE provider_codex_checks (
    id INTEGER PRIMARY KEY,
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    binding_revision INTEGER NOT NULL,
    revision INTEGER NOT NULL CHECK(revision > 0),
    request_id TEXT NOT NULL REFERENCES provider_usage_requests(request_id),
    action TEXT NOT NULL,
    checkpoint TEXT NOT NULL,
    UNIQUE(work_id,role,binding_revision,revision),
    FOREIGN KEY(work_id,role,binding_revision) REFERENCES provider_codex_sessions(work_id,role,binding_revision)
) STRICT;
CREATE INDEX provider_codex_check_order ON provider_codex_checks(work_id,role,binding_revision,id);
