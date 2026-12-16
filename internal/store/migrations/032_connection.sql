CREATE TABLE device_connections (
 device_id TEXT PRIMARY KEY REFERENCES devices(device_id),
 generation INTEGER NOT NULL CHECK(generation>0),
 trust_rev INTEGER NOT NULL,
 observed_at INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('online','closed')),
 capability_rev INTEGER NOT NULL,
 capabilities TEXT NOT NULL
) STRICT;

CREATE TRIGGER invalidate_connection AFTER UPDATE ON devices BEGIN
 UPDATE device_connections SET state='closed' WHERE device_id=NEW.device_id;
END;

CREATE TABLE control_messages (
 device_id TEXT NOT NULL REFERENCES devices(device_id),
 generation INTEGER NOT NULL,
 direction TEXT NOT NULL CHECK(direction IN ('runner','engine')),
 id TEXT NOT NULL,
 fingerprint TEXT NOT NULL,
 kind TEXT NOT NULL,
 body TEXT NOT NULL,
 reply BLOB,
 PRIMARY KEY(device_id,generation,direction,id)
) STRICT;

CREATE TABLE control_message_conflicts (
 device_id TEXT NOT NULL,
 generation INTEGER NOT NULL,
 direction TEXT NOT NULL,
 id TEXT NOT NULL,
 fingerprint TEXT NOT NULL,
 observed_at INTEGER NOT NULL,
 PRIMARY KEY(device_id,generation,direction,id,fingerprint)
) STRICT;
