CREATE TABLE session_switches (
 operation_id TEXT PRIMARY KEY, actor TEXT NOT NULL, fingerprint TEXT NOT NULL,
 role_ref TEXT NOT NULL, prior_epoch INTEGER NOT NULL,
 next_epoch INTEGER NOT NULL, attempt_id TEXT NOT NULL UNIQUE REFERENCES role_sessions(attempt_id),
 device_id TEXT NOT NULL, generation INTEGER NOT NULL,
 mode TEXT NOT NULL CHECK(mode IN ('synced','rebuilt')), context_ref TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 UNIQUE(role_ref,prior_epoch),
 FOREIGN KEY(role_ref,prior_epoch) REFERENCES role_sessions(role_ref,epoch)
) STRICT;
