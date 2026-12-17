CREATE TABLE transfers (
 id TEXT PRIMARY KEY,
 device_id TEXT NOT NULL REFERENCES devices(device_id),
 generation INTEGER NOT NULL,
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 direction TEXT NOT NULL CHECK(direction IN ('upload','download')),
 purpose TEXT NOT NULL, content_ref TEXT NOT NULL, version_ref TEXT NOT NULL,
 size INTEGER NOT NULL, digest TEXT NOT NULL, scope_ref TEXT NOT NULL,
 expires_at INTEGER NOT NULL, epoch INTEGER NOT NULL, instruction_rev INTEGER NOT NULL,
 checked_at INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('ready','active','published','revoked')),
 transferred INTEGER NOT NULL CHECK(transferred BETWEEN 0 AND size)
) STRICT;
