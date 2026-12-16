CREATE TABLE devices (
 device_id TEXT PRIMARY KEY,
 cert_ref TEXT NOT NULL UNIQUE,
 trust_rev INTEGER NOT NULL CHECK(trust_rev > 0),
 roles TEXT NOT NULL,
 workspace_refs TEXT NOT NULL,
 disabled_at INTEGER
) STRICT;

-- 退役证书不能在新版本或另一台设备上再次启用。
CREATE TABLE device_keys (
 cert_ref TEXT PRIMARY KEY,
 device_id TEXT NOT NULL,
 trust_rev INTEGER NOT NULL,
 UNIQUE(device_id, trust_rev)
) STRICT;
