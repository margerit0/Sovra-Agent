-- 原控制决定仍是权威记录；问题关联与原输入指纹在同一事务保存。
CREATE TABLE intent_links (
 source TEXT NOT NULL,event_id TEXT NOT NULL,trigger_id INTEGER NOT NULL REFERENCES triggers(id),
 kind TEXT NOT NULL,question_id TEXT REFERENCES questions(question_id),expected_pause TEXT NOT NULL,
 fingerprint BLOB NOT NULL CHECK(length(fingerprint)=32),
 PRIMARY KEY(source,event_id),FOREIGN KEY(source,event_id) REFERENCES control_events(source,event_id)
) STRICT;
CREATE UNIQUE INDEX one_scope_question ON questions(pause_id) WHERE kind='stop_scope';
