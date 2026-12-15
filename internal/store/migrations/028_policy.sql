ALTER TABLE policy_versions ADD COLUMN conditions TEXT NOT NULL DEFAULT '{}';

-- 同一 Trigger 只能绑定一个经过分类的控制目标。切版不刷新控制许可。
CREATE TABLE stop_candidates (
 trigger_id INTEGER PRIMARY KEY REFERENCES triggers(id),
 fingerprint BLOB NOT NULL CHECK(length(fingerprint)=32)
) STRICT;
CREATE TABLE policy_notices (
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 revision INTEGER NOT NULL REFERENCES policy_versions(revision),
 reply_key TEXT UNIQUE REFERENCES outbox(key),
 PRIMARY KEY(ticket_id,revision)
) STRICT;
