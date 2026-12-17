CREATE TABLE cloud_evidence (
 id TEXT PRIMARY KEY,
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 project_ref TEXT NOT NULL, origin_ref TEXT NOT NULL, version_ref TEXT NOT NULL,
 scope_ref TEXT NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('snippet','diff','output','log')),
 transfer_id TEXT UNIQUE NOT NULL REFERENCES transfers(id),
 body_ref TEXT NOT NULL UNIQUE, digest TEXT NOT NULL,
 expires_at INTEGER,
 state TEXT NOT NULL CHECK(state IN ('available','inaccessible','purged'))
) STRICT;
CREATE INDEX evidence_ticket ON cloud_evidence(ticket_id,state);
