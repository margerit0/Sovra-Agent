-- 这里只登记原请求身份；没有准备、发送、费用许可或执行权。
CREATE TABLE provider_usage_requests (
    request_id TEXT PRIMARY KEY,
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    binding_revision INTEGER NOT NULL CHECK(binding_revision > 0),
    binding_state TEXT NOT NULL CHECK(binding_state IN ('bound','paused')),
    operation_id TEXT NOT NULL,
    fingerprint TEXT NOT NULL CHECK(length(fingerprint)=64),
    UNIQUE(work_id,role,operation_id),
    FOREIGN KEY(work_id,role,binding_revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;

-- 同源同号永远归原请求；不同内容作为变体追加，不覆盖第一份。
CREATE TABLE provider_usage_evidence_keys (
    source TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    request_id TEXT NOT NULL REFERENCES provider_usage_requests(request_id),
    PRIMARY KEY(source,evidence_id),
    UNIQUE(source,evidence_id,request_id)
) STRICT;
CREATE TABLE provider_usage_evidence (
    id INTEGER PRIMARY KEY,
    source TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    digest TEXT NOT NULL CHECK(length(digest)=64),
    evidence TEXT NOT NULL,
    UNIQUE(source,evidence_id,digest),
    FOREIGN KEY(source,evidence_id,request_id) REFERENCES provider_usage_evidence_keys(source,evidence_id,request_id)
) STRICT;

CREATE TABLE provider_usage_checks (
    id INTEGER PRIMARY KEY,
    request_id TEXT NOT NULL REFERENCES provider_usage_requests(request_id),
    evidence_variant INTEGER UNIQUE REFERENCES provider_usage_evidence(id),
    usage TEXT NOT NULL
) STRICT;
CREATE INDEX provider_usage_check_order ON provider_usage_checks(request_id,id);

-- 冻结约束原工作该角色的绑定；没有自动解冻或扩大其他路径授权的语义。
CREATE TABLE provider_usage_freezes (
    work_id TEXT NOT NULL,
    role TEXT NOT NULL,
    binding_revision INTEGER NOT NULL,
    request_id TEXT NOT NULL REFERENCES provider_usage_requests(request_id),
    check_id INTEGER NOT NULL REFERENCES provider_usage_checks(id),
    PRIMARY KEY(work_id,role,binding_revision),
    FOREIGN KEY(work_id,role,binding_revision) REFERENCES provider_bindings(work_id,role,revision)
) STRICT;
