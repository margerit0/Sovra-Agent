-- 仅对已撤权工单的原调用登记收尾，信号和实际结果分开。
CREATE TABLE stop_calls (
 call_id TEXT PRIMARY KEY REFERENCES tool_calls(call_id),
 boundary TEXT NOT NULL DEFAULT '', risk TEXT NOT NULL DEFAULT 'unknown',
 normal TEXT NOT NULL DEFAULT 'none' CHECK(normal IN ('none','unknown','received')),
 forced TEXT NOT NULL DEFAULT 'none' CHECK(forced IN ('none','unknown','received')),
 observed_ns INTEGER NOT NULL DEFAULT 0, deadline_ns INTEGER NOT NULL DEFAULT 0,
 reason TEXT NOT NULL DEFAULT 'outcome_unknown'
) STRICT;

-- 每次替换完整许可集，撤销不删除原决定所依据的版本。
CREATE TABLE control_rules (
 revision INTEGER PRIMARY KEY,
 owner TEXT NOT NULL,
 grants TEXT NOT NULL
) STRICT;
ALTER TABLE tickets ADD COLUMN pause_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tickets ADD COLUMN paused_by TEXT NOT NULL DEFAULT '';
CREATE TABLE control_events (
 source TEXT NOT NULL, event_id TEXT NOT NULL,
 actor TEXT NOT NULL, ticket_id INTEGER NOT NULL, action TEXT NOT NULL,
 call_id TEXT NOT NULL, pause_id TEXT NOT NULL,
 fingerprint BLOB NOT NULL CHECK(length(fingerprint)=32),
 policy_rev INTEGER NOT NULL, grant_rev INTEGER NOT NULL,
 decision TEXT NOT NULL, reason TEXT NOT NULL,
 PRIMARY KEY(source,event_id)
) STRICT;
CREATE TABLE control_conflicts (
 source TEXT NOT NULL, event_id TEXT NOT NULL, fingerprint BLOB NOT NULL,
 PRIMARY KEY(source,event_id,fingerprint),
 FOREIGN KEY(source,event_id) REFERENCES control_events(source,event_id)
) STRICT;
