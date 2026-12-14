-- 每个 T026 原操作只有一份当前准备结论。旧库的纯占用不推断为已准备。
CREATE TABLE provider_dispatches (
    request_id TEXT PRIMARY KEY REFERENCES provider_usage_requests(request_id),
    purpose TEXT NOT NULL CHECK(purpose IN ('assess','progress','read','repair')),
    decision TEXT NOT NULL CHECK(decision IN ('paused','prepared')),
    checked_utc INTEGER NOT NULL,
    record TEXT NOT NULL
) STRICT;
