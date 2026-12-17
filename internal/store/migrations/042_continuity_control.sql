CREATE TABLE continuity_requests (
 operation_id TEXT PRIMARY KEY, actor TEXT NOT NULL, fingerprint TEXT NOT NULL,
 kind TEXT NOT NULL, subject TEXT NOT NULL, expected INTEGER NOT NULL,
 applied INTEGER NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE continuity_settings (
 kind TEXT NOT NULL CHECK(kind IN ('position','grace')), subject TEXT NOT NULL,
 revision INTEGER NOT NULL, value TEXT NOT NULL,
 operation_id TEXT NOT NULL UNIQUE REFERENCES continuity_requests(operation_id),
 PRIMARY KEY(kind,subject,revision)
) STRICT;
CREATE TRIGGER continuity_request_id BEFORE INSERT ON continuity_requests
WHEN (NEW.kind<>'switch' AND EXISTS(SELECT 1 FROM session_switches WHERE operation_id=NEW.operation_id))
 OR EXISTS(SELECT 1 FROM control_events WHERE source='ctl' AND event_id=NEW.operation_id)
 OR EXISTS(SELECT 1 FROM provider_management_operations WHERE operation_id=NEW.operation_id)
BEGIN SELECT RAISE(ABORT,'continuity_id_conflict'); END;
INSERT INTO continuity_requests SELECT operation_id,actor,fingerprint,'switch',role_ref,
 prior_epoch,next_epoch,'switched',created_at FROM session_switches;
CREATE TRIGGER continuity_switch_id BEFORE INSERT ON session_switches
WHEN EXISTS(SELECT 1 FROM continuity_requests WHERE operation_id=NEW.operation_id)
 OR EXISTS(SELECT 1 FROM control_events WHERE source='ctl' AND event_id=NEW.operation_id)
 OR EXISTS(SELECT 1 FROM provider_management_operations WHERE operation_id=NEW.operation_id)
BEGIN SELECT RAISE(ABORT,'continuity_id_conflict'); END;
CREATE TRIGGER continuity_switch_receipt AFTER INSERT ON session_switches
BEGIN INSERT INTO continuity_requests VALUES(NEW.operation_id,NEW.actor,NEW.fingerprint,'switch',NEW.role_ref,
 NEW.prior_epoch,NEW.next_epoch,'switched',NEW.created_at); END;
CREATE TRIGGER continuity_ticket_id BEFORE INSERT ON control_events
WHEN NEW.source='ctl' AND EXISTS(SELECT 1 FROM continuity_requests WHERE operation_id=NEW.event_id)
BEGIN SELECT RAISE(ABORT,'continuity_id_conflict'); END;
CREATE TRIGGER continuity_provider_id BEFORE INSERT ON provider_management_operations
WHEN EXISTS(SELECT 1 FROM continuity_requests WHERE operation_id=NEW.operation_id)
BEGIN SELECT RAISE(ABORT,'continuity_id_conflict'); END;
