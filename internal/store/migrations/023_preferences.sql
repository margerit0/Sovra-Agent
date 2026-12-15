-- 新指定与费用、改选共用操作号。沿用 017 的父表重建和提交前外键核查。
PRAGMA defer_foreign_keys=ON;
CREATE TABLE provider_management_operations_next (
    operation_id TEXT PRIMARY KEY,
    actor TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('grant','narrow','revoke','budget','switch','assign','preference')),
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

CREATE TABLE provider_preferences (
    runner_id TEXT NOT NULL,
    role TEXT NOT NULL CHECK(role IN ('router','worker')),
    revision INTEGER NOT NULL CHECK(revision>0),
    profile TEXT NOT NULL CHECK(json_valid(profile)),
    operation_id TEXT NOT NULL UNIQUE REFERENCES provider_management_operations(operation_id),
    PRIMARY KEY(runner_id,role)
) STRICT;
