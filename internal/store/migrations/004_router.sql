-- 主会话只有一条提交序列。评估位置单独递增，报告轮次不消耗 eval 游标。
CREATE TABLE main_turns (
 seq INTEGER PRIMARY KEY,
 eval_position INTEGER UNIQUE REFERENCES evals(position),
 trigger_id INTEGER NOT NULL REFERENCES triggers(id),
 ticket_id INTEGER REFERENCES tickets(id),
 outcome TEXT NOT NULL,
 question_ref TEXT NOT NULL DEFAULT '',
 result_ref TEXT NOT NULL DEFAULT ''
) STRICT;
-- 正文由 Router 从不可变事实渲染；队列不接受 Worker 的自由文本。
CREATE TABLE outbox (
 key TEXT PRIMARY KEY,
 turn INTEGER NOT NULL UNIQUE REFERENCES main_turns(seq),
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 trigger_id INTEGER NOT NULL REFERENCES triggers(id),
 kind TEXT NOT NULL CHECK(kind IN ('confirmation','delivery','failure')),
 source TEXT NOT NULL,
 repository TEXT NOT NULL,
 thread TEXT NOT NULL,
 audience TEXT NOT NULL,
 version TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending',
 CHECK((kind='confirmation')=(version=''))
) STRICT;
CREATE UNIQUE INDEX one_confirmation ON outbox(trigger_id) WHERE kind='confirmation';
CREATE UNIQUE INDEX one_delivery ON outbox(ticket_id,source,repository,thread,audience,version) WHERE kind<>'confirmation';
CREATE TRIGGER confirmation_first BEFORE INSERT ON outbox WHEN NEW.kind<>'confirmation'
 AND NOT EXISTS(SELECT 1 FROM outbox o WHERE o.kind='confirmation' AND o.ticket_id=NEW.ticket_id
 AND o.trigger_id=NEW.trigger_id AND o.turn<NEW.turn AND o.source=NEW.source
 AND o.repository=NEW.repository AND o.thread=NEW.thread AND o.audience=NEW.audience)
 BEGIN SELECT RAISE(ABORT,'missing confirmation'); END;
