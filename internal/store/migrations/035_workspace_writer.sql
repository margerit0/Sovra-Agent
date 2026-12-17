-- 旧工作区没有逐机证据，不能从会话位置推定工具设备。
CREATE TABLE workspace_writers (
 ticket_id INTEGER PRIMARY KEY REFERENCES workspace_bindings(ticket_id),
 device_id TEXT NOT NULL REFERENCES devices(device_id),
 generation INTEGER NOT NULL CHECK(generation>0),
 identity_ref TEXT NOT NULL UNIQUE,
 content_ref TEXT NOT NULL,
 writer_epoch INTEGER NOT NULL CHECK(writer_epoch>0),
 attempt_id TEXT NOT NULL REFERENCES assignments(attempt_id)
) STRICT;
