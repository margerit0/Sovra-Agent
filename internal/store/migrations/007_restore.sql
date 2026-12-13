-- 恢复库不是活动账本。origin 用于排除另一套部署中恰好同号的工单。
CREATE TABLE ledger_identity (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 origin TEXT NOT NULL,
 role TEXT NOT NULL CHECK(role IN ('active','snapshot','restored')),
 snapshot_id TEXT NOT NULL,
 CHECK((role='active')=(snapshot_id=''))
) STRICT;
INSERT INTO ledger_identity VALUES(1,lower(hex(randomblob(16))),'active','');

-- ticket_id=0 代表快照无法列举的后续事实。单条回执不证明已查清整个区间。
CREATE TABLE restore_checks (
 kind TEXT NOT NULL,
 ticket_id INTEGER NOT NULL,
 subject TEXT NOT NULL,
 status TEXT NOT NULL,
 proof TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(kind,ticket_id,subject)
) STRICT;
