CREATE TABLE policy_versions (
    revision INTEGER PRIMARY KEY,
    rule_id TEXT NOT NULL,
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
    source TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    requester TEXT NOT NULL,
    repository TEXT NOT NULL,
    scope TEXT NOT NULL,
    max_strength INTEGER NOT NULL
) STRICT;

-- 单个逻辑主会话的评估输入序列。原文由不可变 trigger 引用，不复制正文。
CREATE TABLE evals (
    position INTEGER PRIMARY KEY,
    eval_id TEXT NOT NULL UNIQUE,
    attempt_id TEXT NOT NULL UNIQUE,
    trigger_id INTEGER NOT NULL REFERENCES triggers(id),
    policy_rev INTEGER NOT NULL REFERENCES policy_versions(revision),
    status TEXT NOT NULL CHECK(status IN ('running','committed','unavailable')),
    reason TEXT NOT NULL,
    UNIQUE(eval_id,trigger_id,policy_rev)
) STRICT;
CREATE UNIQUE INDEX one_active_per_trigger ON evals(trigger_id) WHERE status='running';
CREATE UNIQUE INDEX one_active_per_thread ON triggers(source,repository,thread) WHERE state='evaluating';

CREATE TABLE decisions (
    id INTEGER PRIMARY KEY,
    trigger_id INTEGER NOT NULL UNIQUE REFERENCES triggers(id),
    policy_rev INTEGER NOT NULL REFERENCES policy_versions(revision),
    eval_id TEXT,
    state TEXT NOT NULL CHECK(state IN ('denied','follow_up','accepted','ignored')),
    reason TEXT NOT NULL,
    CHECK(state NOT IN ('accepted','ignored') OR eval_id IS NOT NULL),
    FOREIGN KEY(eval_id,trigger_id,policy_rev) REFERENCES evals(eval_id,trigger_id,policy_rev)
) STRICT;
CREATE TABLE mandates (
    id INTEGER PRIMARY KEY,
    decision_id INTEGER NOT NULL UNIQUE REFERENCES decisions(id),
    policy_rev INTEGER NOT NULL REFERENCES policy_versions(revision),
    basis TEXT NOT NULL,
    rule_id TEXT NOT NULL,
    source TEXT NOT NULL,
    requester TEXT NOT NULL,
    repository TEXT NOT NULL,
    scope TEXT NOT NULL,
    strength INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'valid'
) STRICT;
CREATE TABLE tickets (
    id INTEGER PRIMARY KEY,
    mandate_id INTEGER NOT NULL UNIQUE REFERENCES mandates(id),
    phase TEXT NOT NULL DEFAULT 'queued'
) STRICT;
-- 仅确认意图，目标对话和改动范围由原请求确定。不是外发回执或 Worker 尝试。
CREATE TABLE confirmation_intents (
    id INTEGER PRIMARY KEY,
    trigger_id INTEGER NOT NULL UNIQUE REFERENCES triggers(id),
    ticket_id INTEGER NOT NULL UNIQUE REFERENCES tickets(id),
    state TEXT NOT NULL DEFAULT 'pending'
) STRICT;
