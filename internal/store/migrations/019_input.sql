-- 来源内容只引用原 Trigger。按单分配连续位置，投递状态不代表已处理。
CREATE TABLE worker_inputs (
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 pos INTEGER NOT NULL,
 trigger_id INTEGER NOT NULL UNIQUE REFERENCES triggers(id),
 delivery TEXT NOT NULL DEFAULT 'pending' CHECK(delivery IN ('pending','unknown','delivered')),
 session_ref TEXT NOT NULL DEFAULT '',
 runner_id TEXT NOT NULL DEFAULT '',
 failures INTEGER NOT NULL DEFAULT 0,
 retry_ns INTEGER NOT NULL DEFAULT 0,
 consumed_by TEXT REFERENCES assignments(attempt_id),
 instruction_rev INTEGER,
 progress_ref TEXT,
 pending_ref TEXT,
 PRIMARY KEY(ticket_id,pos)
) STRICT;
