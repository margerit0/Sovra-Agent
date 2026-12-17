-- PR 另行授权，沿用原交付键。未知窗口只核对，不从空查询重发。
CREATE TABLE pull_deliveries (
 effect_id TEXT PRIMARY KEY, reply_key TEXT NOT NULL UNIQUE REFERENCES outbox(key),
 target_ref TEXT NOT NULL, target TEXT NOT NULL,
 revision INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL DEFAULT 'ready' CHECK(state IN ('ready','sending','sent','unknown','held')),
 attempted INTEGER NOT NULL DEFAULT 0 CHECK(attempted IN (0,1)),
 receipt_ref TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE TABLE pull_grants (
 effect_id TEXT PRIMARY KEY REFERENCES pull_deliveries(effect_id),
 revision INTEGER NOT NULL, actor TEXT NOT NULL, enabled INTEGER NOT NULL CHECK(enabled IN (0,1))
) STRICT;
CREATE TABLE pull_grant_changes (
 operation_id TEXT PRIMARY KEY, actor TEXT NOT NULL, effect_id TEXT NOT NULL REFERENCES pull_deliveries(effect_id),
 fingerprint TEXT NOT NULL, revision INTEGER NOT NULL
) STRICT;
