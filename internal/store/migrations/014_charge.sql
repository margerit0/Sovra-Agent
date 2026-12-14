-- 同一配置的自然窗口不随规则修订重建。外部硬限额多出的计数不可
-- 在请求释放或改用本地上界时消失，保守保留到窗口结束。
CREATE TABLE provider_budget_windows (
    profile_id TEXT NOT NULL,
    start_utc INTEGER NOT NULL,
    end_utc INTEGER NOT NULL CHECK(end_utc>start_utc),
    extra_spent INTEGER NOT NULL DEFAULT 0 CHECK(extra_spent>=0),
    extra_held INTEGER NOT NULL DEFAULT 0 CHECK(extra_held>=0),
    currency TEXT,
    precision INTEGER,
    PRIMARY KEY(profile_id,start_utc,end_utc)
) STRICT;

CREATE INDEX provider_window_end ON provider_budget_windows(profile_id,end_utc);

CREATE TABLE provider_charges (
    request_id TEXT PRIMARY KEY REFERENCES provider_usage_requests(request_id),
    profile_id TEXT NOT NULL,
    policy_revision INTEGER NOT NULL CHECK(policy_revision>=0),
    booked_utc INTEGER NOT NULL,
    start_utc INTEGER,
    end_utc INTEGER,
    basis TEXT NOT NULL CHECK(basis IN ('off','advisory','local','hard_limit')),
    proof TEXT CHECK(json_valid(proof)),
    currency TEXT,
    precision INTEGER CHECK(precision BETWEEN 0 AND 9),
    upper_bound INTEGER CHECK(upper_bound>=0),
    hold INTEGER CHECK(hold>=0),
    actual INTEGER CHECK(actual>=0),
    released INTEGER NOT NULL DEFAULT 0 CHECK(released IN (0,1)),
    uncertain INTEGER NOT NULL DEFAULT 0 CHECK(uncertain IN (0,1)),
    CHECK((start_utc IS NULL)=(end_utc IS NULL) AND (basis='off')=(start_utc IS NULL)),
    CHECK(start_utc IS NULL OR (booked_utc>=start_utc AND booked_utc<end_utc)),
    CHECK((basis IN ('local','hard_limit'))=(upper_bound IS NOT NULL)),
    CHECK(basis='off' OR (currency IS NOT NULL AND precision IS NOT NULL AND proof IS NOT NULL)),
    CHECK((hold IS NOT NULL)=(upper_bound IS NOT NULL AND actual IS NULL AND released=0)),
    CHECK(hold IS NULL OR hold=upper_bound),
    CHECK(actual IS NULL OR (currency IS NOT NULL AND precision IS NOT NULL AND released=0)),
    FOREIGN KEY(profile_id,start_utc,end_utc) REFERENCES provider_budget_windows(profile_id,start_utc,end_utc)
) STRICT;
CREATE INDEX provider_charge_period ON provider_charges(profile_id,end_utc,start_utc);
CREATE INDEX provider_charge_off ON provider_charges(profile_id,booked_utc) WHERE start_utc IS NULL;

-- 旧库或未经过预留的调用缺可信期间。只索引请求身份，不能把缺口当零。
CREATE TABLE provider_charge_gaps (
    request_id TEXT PRIMARY KEY REFERENCES provider_usage_requests(request_id),
    profile_id TEXT NOT NULL
) STRICT;
CREATE INDEX provider_charge_gap_profile ON provider_charge_gaps(profile_id);
INSERT INTO provider_charge_gaps(request_id,profile_id)
SELECT request_id,json_extract(usage,'$.request.target.profile_id')
FROM provider_usage_checks
WHERE id IN (SELECT MAX(id) FROM provider_usage_checks GROUP BY request_id)
AND (json_extract(usage,'$.delivery') IN ('sent','possible')
    OR json_extract(usage,'$.call_claimed') OR json_extract(usage,'$.frozen')
    OR json_extract(usage,'$.business')<>'unknown');
