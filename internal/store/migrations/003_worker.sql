ALTER TABLE tickets ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tickets ADD COLUMN instruction_rev INTEGER NOT NULL DEFAULT 1;
CREATE TABLE workspace_bindings (
 ticket_id INTEGER PRIMARY KEY REFERENCES tickets(id),
 workspace_id TEXT NOT NULL UNIQUE,
 base_ref TEXT NOT NULL,
 target TEXT NOT NULL
) STRICT;
CREATE TABLE assignments (
 assignment_id TEXT PRIMARY KEY,
 attempt_id TEXT NOT NULL UNIQUE,
 ticket_id INTEGER NOT NULL REFERENCES workspace_bindings(ticket_id),
 epoch INTEGER NOT NULL,
 state TEXT NOT NULL,
 UNIQUE(ticket_id,epoch)
) STRICT;
CREATE UNIQUE INDEX one_worker ON assignments(ticket_id) WHERE state='active';
CREATE TABLE tool_calls (
 call_id TEXT PRIMARY KEY,
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 operation_id TEXT NOT NULL,
 attempt_id TEXT NOT NULL REFERENCES assignments(attempt_id),
 instruction_rev INTEGER NOT NULL,
 action TEXT NOT NULL,
 expected_ref TEXT NOT NULL,
 parameter_ref TEXT NOT NULL,
 fingerprint BLOB NOT NULL,
 state TEXT NOT NULL,
 result_ref TEXT,
 UNIQUE(ticket_id,operation_id)
) STRICT;
CREATE UNIQUE INDEX one_uncertain ON tool_calls(ticket_id) WHERE state IN ('dispatching','unknown');
-- 全本地由同一写者代存原设备事实。独立于授权与消息号，绝不依据回执授予执行权。
CREATE TABLE local_receipts (
 ticket_id INTEGER NOT NULL,
 operation_id TEXT NOT NULL,
 call_id TEXT NOT NULL UNIQUE REFERENCES tool_calls(call_id),
 fingerprint BLOB NOT NULL,
 state TEXT NOT NULL,
 result_ref TEXT,
 PRIMARY KEY(ticket_id,operation_id)
) STRICT;
CREATE TABLE local_messages (
 message_id TEXT PRIMARY KEY,
 call_id TEXT NOT NULL REFERENCES local_receipts(call_id)
) STRICT;
CREATE TABLE operation_conflicts (
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 operation_id TEXT NOT NULL,
 fingerprint BLOB NOT NULL,
 reason TEXT NOT NULL,
 PRIMARY KEY(ticket_id,operation_id,fingerprint,reason)
) STRICT;
