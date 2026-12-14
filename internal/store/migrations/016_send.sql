-- 沿用原请求，准备轮次只可消费一次。旧准备缺少轮次，须重核。
CREATE TABLE provider_sends (
    preparation_id TEXT PRIMARY KEY,
    request_id TEXT NOT NULL REFERENCES provider_dispatches(request_id),
    state TEXT NOT NULL CHECK(state IN ('sending','unknown','sent','not_sent')),
    prepared TEXT NOT NULL CHECK(json_valid(prepared)),
    intent_check INTEGER NOT NULL REFERENCES provider_usage_checks(id),
    started_utc INTEGER NOT NULL,
    finished_utc INTEGER,
    route TEXT CHECK(json_valid(route)),
    reason TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX provider_send_request ON provider_sends(request_id);
CREATE UNIQUE INDEX provider_one_send ON provider_sends(request_id) WHERE state <> 'not_sent';
