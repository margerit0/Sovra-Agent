-- 每次受信重连先同步控制，再按原调用核对。同步记录不授予执行权。
CREATE TABLE remote_sync (
 device_id TEXT NOT NULL REFERENCES devices(device_id),
 generation INTEGER NOT NULL,
 ticket_id INTEGER NOT NULL REFERENCES workspace_bindings(ticket_id),
 control_ref TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('syncing','synced','ready','held')),
 PRIMARY KEY(device_id,generation,ticket_id)
) STRICT;
CREATE TABLE remote_checks (
 device_id TEXT NOT NULL, generation INTEGER NOT NULL, ticket_id INTEGER NOT NULL,
 call_id TEXT NOT NULL REFERENCES tool_calls(call_id),
 control_ref TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('absent','running','completed','unknown')),
 receipt_ref TEXT NOT NULL,
 PRIMARY KEY(device_id,generation,ticket_id,call_id),
 FOREIGN KEY(device_id,generation,ticket_id) REFERENCES remote_sync(device_id,generation,ticket_id)
) STRICT;
