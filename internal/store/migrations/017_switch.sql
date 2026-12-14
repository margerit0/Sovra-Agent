-- 父表重建期间只延迟检查；migrate 在核对全部外键后结束延迟，foreign_keys 始终开启。
PRAGMA defer_foreign_keys=ON;
CREATE TABLE provider_bindings_next (
    work_id TEXT NOT NULL,
    trigger_id INTEGER NOT NULL REFERENCES triggers(id),
    role TEXT NOT NULL CHECK(role IN ('router','worker')),
    revision INTEGER NOT NULL CHECK(revision > 0),
    runner_id TEXT NOT NULL,
    layer TEXT NOT NULL CHECK(layer IN ('task','role','external','native')),
    profile TEXT NOT NULL CHECK(json_valid(profile)),
    PRIMARY KEY(work_id,role,revision),
    UNIQUE(trigger_id,role,revision)
) STRICT;
INSERT INTO provider_bindings_next SELECT * FROM provider_bindings;
DROP TABLE provider_bindings;
ALTER TABLE provider_bindings_next RENAME TO provider_bindings;

CREATE TRIGGER provider_binding_append BEFORE INSERT ON provider_bindings
WHEN NEW.revision <> coalesce((SELECT max(revision)+1 FROM provider_bindings WHERE work_id=NEW.work_id AND role=NEW.role),1)
 OR EXISTS(SELECT 1 FROM provider_bindings WHERE work_id=NEW.work_id AND trigger_id<>NEW.trigger_id)
 OR EXISTS(SELECT 1 FROM provider_bindings WHERE trigger_id=NEW.trigger_id AND work_id<>NEW.work_id)
BEGIN SELECT RAISE(ABORT,'invalid binding revision'); END;
CREATE TRIGGER provider_binding_no_update BEFORE UPDATE ON provider_bindings
BEGIN SELECT RAISE(ABORT,'immutable binding revision'); END;
CREATE TRIGGER provider_binding_no_delete BEFORE DELETE ON provider_bindings
BEGIN SELECT RAISE(ABORT,'immutable binding revision'); END;

-- 许可、预算和改选共用原管理操作号，旧记录及历史外键保持。
CREATE TABLE provider_management_operations_next (
    operation_id TEXT PRIMARY KEY,
    actor TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('grant','narrow','revoke','budget','switch')),
    target TEXT NOT NULL,
    profile_id TEXT NOT NULL,
    expected_revision INTEGER NOT NULL CHECK(expected_revision >= 0),
    applied_revision INTEGER NOT NULL CHECK(applied_revision > 0),
    fingerprint TEXT NOT NULL CHECK(length(fingerprint)=64),
    effective_at TEXT NOT NULL
);
INSERT INTO provider_management_operations_next SELECT * FROM provider_management_operations;
DROP TABLE provider_management_operations;
ALTER TABLE provider_management_operations_next RENAME TO provider_management_operations;

CREATE TABLE provider_switches (
    operation_id TEXT PRIMARY KEY REFERENCES provider_management_operations(operation_id),
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    expected_revision INTEGER NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('checking','bound','paused')),
    reason TEXT NOT NULL DEFAULT '',
    record TEXT NOT NULL CHECK(json_valid(record)),
    FOREIGN KEY(work_id,role,expected_revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;
CREATE TABLE provider_binding_holds (
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    revision INTEGER NOT NULL,
    operation_id TEXT NOT NULL UNIQUE REFERENCES provider_switches(operation_id),
    PRIMARY KEY(work_id,role),
    FOREIGN KEY(work_id,role,revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;
