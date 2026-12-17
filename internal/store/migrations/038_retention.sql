-- 期限按首次结束时的设置冻结。重开不重置旧正文期限。
CREATE TABLE evidence_retention (
 revision INTEGER PRIMARY KEY,
 scope TEXT NOT NULL CHECK(scope IN ('default','global','project')),
 scope_ref TEXT NOT NULL,
 days INTEGER CHECK(days>0)
) STRICT;
INSERT INTO evidence_retention(scope,scope_ref,days) VALUES('default','',30);
CREATE INDEX retention_lookup ON evidence_retention(scope,scope_ref,revision);
-- NULL 表示取消该层覆盖，历史规则仍可按修订追溯。
CREATE VIEW current_retention AS SELECT * FROM evidence_retention r
 WHERE days IS NOT NULL AND revision=(SELECT max(revision) FROM evidence_retention
 WHERE scope=r.scope AND scope_ref=r.scope_ref);
ALTER TABLE cloud_evidence ADD COLUMN policy_revision INTEGER REFERENCES evidence_retention(revision);
ALTER TABLE cloud_evidence ADD COLUMN ended_ms INTEGER;
ALTER TABLE cloud_evidence ADD COLUMN reason TEXT NOT NULL DEFAULT '';
-- 旧库已结单而缺少结束时间，拒读并等待核实，不按本次升级时间推算。
UPDATE cloud_evidence SET state='inaccessible',reason='unknown_end'
 WHERE expires_at IS NULL AND ticket_id IN (SELECT id FROM tickets WHERE phase IN ('closed','stopped'));
CREATE TRIGGER evidence_end AFTER UPDATE OF phase ON tickets
WHEN NEW.phase IN ('closed','stopped') AND OLD.phase<>NEW.phase
BEGIN
 UPDATE cloud_evidence SET ended_ms=CAST(round(unixepoch('subsec')*1000) AS INTEGER),
 policy_revision=coalesce(
 (SELECT revision FROM current_retention WHERE scope='project' AND scope_ref=project_ref),
 (SELECT revision FROM current_retention WHERE scope='global'),
 (SELECT revision FROM current_retention WHERE scope='default'))
 WHERE ticket_id=NEW.id AND state='available' AND expires_at IS NULL;
 UPDATE cloud_evidence SET expires_at=ended_ms+86400000*(
 SELECT days FROM evidence_retention WHERE revision=policy_revision)
 WHERE ticket_id=NEW.id AND state='available' AND expires_at IS NULL;
END;
CREATE INDEX evidence_due ON cloud_evidence(state,expires_at);
