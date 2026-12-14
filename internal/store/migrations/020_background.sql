-- 只为受信执行端的独占、可协作退出的只读验证登记。归属和代次沿原调用与尝试查询。
CREATE TABLE background_checks (
 call_id TEXT PRIMARY KEY REFERENCES tool_calls(call_id),
 target TEXT NOT NULL CHECK(target IN ('full','independent')),
 cancellation TEXT NOT NULL DEFAULT 'none' CHECK(cancellation IN ('none','requested','acknowledged')),
 verdict TEXT NOT NULL DEFAULT ''
) STRICT;
