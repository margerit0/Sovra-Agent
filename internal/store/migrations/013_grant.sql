CREATE TABLE provider_management_operations (
    operation_id TEXT PRIMARY KEY,
    actor TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('grant','narrow','revoke','budget')),
    target TEXT NOT NULL,
    profile_id TEXT NOT NULL,
    expected_revision INTEGER NOT NULL CHECK(expected_revision >= 0),
    applied_revision INTEGER NOT NULL CHECK(applied_revision > 0),
    fingerprint TEXT NOT NULL CHECK(length(fingerprint) = 64),
    effective_at TEXT NOT NULL
);

CREATE TABLE provider_paid_grants (
    grant_id TEXT PRIMARY KEY,
    profile_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK(revision > 0),
    state TEXT NOT NULL CHECK(state IN ('active','revoked')),
    record TEXT NOT NULL CHECK(json_valid(record))
);
CREATE INDEX provider_paid_grants_profile ON provider_paid_grants(profile_id,state,grant_id);

CREATE TABLE provider_paid_grant_history (
    grant_id TEXT NOT NULL REFERENCES provider_paid_grants(grant_id),
    revision INTEGER NOT NULL CHECK(revision > 0),
    operation_id TEXT NOT NULL UNIQUE REFERENCES provider_management_operations(operation_id),
    record TEXT NOT NULL CHECK(json_valid(record)),
    PRIMARY KEY(grant_id,revision)
);

CREATE TABLE provider_budget_policies (
    profile_id TEXT PRIMARY KEY,
    revision INTEGER NOT NULL CHECK(revision > 0),
    record TEXT NOT NULL CHECK(json_valid(record))
);

CREATE TABLE provider_budget_history (
    profile_id TEXT NOT NULL REFERENCES provider_budget_policies(profile_id),
    revision INTEGER NOT NULL CHECK(revision > 0),
    operation_id TEXT NOT NULL UNIQUE REFERENCES provider_management_operations(operation_id),
    record TEXT NOT NULL CHECK(json_valid(record)),
    PRIMARY KEY(profile_id,revision)
);
