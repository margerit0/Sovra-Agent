CREATE TABLE pauses (
 pause_id TEXT PRIMARY KEY, ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 opened_by TEXT NOT NULL, opened_ns INTEGER NOT NULL, prior_phase TEXT NOT NULL,
 baseline_ref TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('open','resumed','stopped'))
) STRICT;
CREATE UNIQUE INDEX one_pause ON pauses(ticket_id) WHERE state='open';
CREATE TRIGGER stop_pause AFTER UPDATE OF phase ON tickets WHEN NEW.phase='stopped'
BEGIN
 UPDATE pauses SET state='stopped' WHERE ticket_id=NEW.id AND state='open';
 UPDATE tickets SET pause_id='',paused_by='' WHERE id=NEW.id AND pause_id<>'';
END;
CREATE TABLE global_hold (id INTEGER PRIMARY KEY CHECK(id=1)) STRICT;
CREATE VIEW runnable_tickets AS SELECT * FROM tickets WHERE pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold);
