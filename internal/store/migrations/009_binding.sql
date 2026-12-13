-- work_id 由本账本 origin 与原 Trigger ID 确定；转 Ticket 不另建工作身份。
-- 配置快照只在首次绑定时写入，后续复核追加独立记录，不读最新配置覆盖它。
CREATE TABLE provider_bindings (
    work_id TEXT NOT NULL,
    trigger_id INTEGER NOT NULL REFERENCES triggers(id),
    role TEXT NOT NULL CHECK(role IN ('router','worker')),
    revision INTEGER NOT NULL CHECK(revision > 0),
    runner_id TEXT NOT NULL,
    layer TEXT NOT NULL CHECK(layer IN ('task','role','external','native')),
    profile TEXT NOT NULL,
    PRIMARY KEY(work_id,role),
    UNIQUE(trigger_id,role),
    UNIQUE(work_id,role,revision)
) STRICT;

-- state 是本次元数据核对结果，绝非发送许可。相邻相同结果不重复记账。
CREATE TABLE provider_binding_checks (
    id INTEGER PRIMARY KEY,
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    revision INTEGER NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('bound','paused')),
    inspection TEXT NOT NULL,
    FOREIGN KEY(work_id,role,revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;
CREATE INDEX provider_binding_check_order ON provider_binding_checks(work_id,role,id);
