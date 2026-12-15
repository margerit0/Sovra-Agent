-- 重开评审只登记跟踪。正常接续或撤权与原输入的处置同事务。
CREATE TABLE reopen_checks (
 trigger_id INTEGER PRIMARY KEY REFERENCES triggers(id),
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 policy_rev INTEGER NOT NULL REFERENCES policy_versions(revision),
 epoch INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('tracking','resumed','revoked'))
) STRICT;
CREATE INDEX reopen_ticket ON reopen_checks(ticket_id,epoch);
