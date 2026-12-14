-- 017 及以前没有会话位置证据，保留空值。原 one_worker 和 (ticket_id,epoch) 继续生效。
ALTER TABLE assignments ADD COLUMN session_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE assignments ADD COLUMN runner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE assignments ADD COLUMN slot TEXT NOT NULL DEFAULT '' CHECK(slot IN ('','ordinary','human'));

CREATE TRIGGER ticket_execution_guard BEFORE UPDATE OF phase,epoch ON tickets
WHEN NEW.epoch < OLD.epoch
 OR NEW.phase NOT IN ('queued','running','reconciling','waiting','review','blocked','failed','closed','stopped')
 OR (OLD.phase='stopped' AND NEW.phase<>'stopped')
 OR (OLD.phase<>NEW.phase AND (OLD.phase='running' OR NEW.phase='running') AND NEW.epoch=OLD.epoch)
BEGIN SELECT RAISE(ABORT,'invalid ticket execution transition'); END;

CREATE TRIGGER attempt_generation BEFORE INSERT ON assignments
WHEN NEW.state='active' AND NOT EXISTS (
 SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id
 WHERE t.id=NEW.ticket_id AND t.phase='running' AND m.status='valid'
 AND t.epoch=NEW.epoch AND NEW.epoch>0)
BEGIN SELECT RAISE(ABORT,'invalid attempt generation'); END;
