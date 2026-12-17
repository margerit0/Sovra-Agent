CREATE TABLE role_sessions (
 role_ref TEXT NOT NULL, epoch INTEGER NOT NULL,
 role TEXT NOT NULL CHECK(role IN ('router','worker')),
 thread_or_ticket TEXT NOT NULL, trigger_id INTEGER NOT NULL REFERENCES triggers(id),
 ticket_id INTEGER REFERENCES tickets(id), attempt_id TEXT NOT NULL UNIQUE,
 device_id TEXT NOT NULL, generation INTEGER NOT NULL, session_ref TEXT NOT NULL,
 binding_rev INTEGER NOT NULL, cursor INTEGER NOT NULL, slot TEXT NOT NULL,
 PRIMARY KEY(role_ref,epoch)
) STRICT;

CREATE TABLE role_dispatch (
 decision_ref TEXT PRIMARY KEY REFERENCES continuations(decision_ref),
 attempt_id TEXT NOT NULL UNIQUE REFERENCES role_sessions(attempt_id),
 instruction_rev INTEGER NOT NULL, created_at INTEGER NOT NULL
) STRICT;
ALTER TABLE continuations ADD COLUMN reason TEXT NOT NULL DEFAULT '';

-- 本机会话失联后不能靠旧评估、旧 Assignment 或常规重启路径继续。
CREATE VIEW detached_roles AS
 SELECT r.* FROM role_sessions r
 JOIN continuations c ON c.role_ref=r.role_ref AND c.prior_epoch=r.epoch
 JOIN losses l ON l.loss_id=c.loss_id AND l.device_id=r.device_id AND l.generation=r.generation
 WHERE c.state IN ('pending','waiting_capacity','held');
