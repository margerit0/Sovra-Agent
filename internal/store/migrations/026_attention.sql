-- 原回复键、受众、发送窗口与回执保持不变。问题可在尚未定位工单时存在。
CREATE TABLE outbox_026 (
 key TEXT PRIMARY KEY,
 turn INTEGER NOT NULL UNIQUE REFERENCES main_turns(seq),
 ticket_id INTEGER REFERENCES tickets(id),
 trigger_id INTEGER NOT NULL REFERENCES triggers(id),
 kind TEXT NOT NULL CHECK(kind IN ('confirmation','delivery','failure','request_confirmation','status_answer','question')),
 source TEXT NOT NULL, repository TEXT NOT NULL, thread TEXT NOT NULL, audience TEXT NOT NULL,
 version TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
 failures INTEGER NOT NULL DEFAULT 0, next_ms INTEGER NOT NULL DEFAULT 0,
 revision INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', receipt_id TEXT NOT NULL DEFAULT '',
 attempted INTEGER NOT NULL DEFAULT 1 CHECK(attempted IN (0,1)),
 CHECK((kind='confirmation')=(version='')),
 CHECK(ticket_id IS NOT NULL OR kind='question')
) STRICT;
INSERT INTO outbox_026 SELECT * FROM outbox;
DROP TABLE outbox;
ALTER TABLE outbox_026 RENAME TO outbox;
CREATE UNIQUE INDEX one_confirmation ON outbox(trigger_id) WHERE kind='confirmation';
CREATE UNIQUE INDEX one_delivery ON outbox(ticket_id,source,repository,thread,audience,version) WHERE kind IN ('delivery','failure');
CREATE TRIGGER confirmation_first BEFORE INSERT ON outbox WHEN NEW.kind IN ('delivery','failure')
 AND NOT EXISTS(SELECT 1 FROM outbox o WHERE o.kind='confirmation' AND o.ticket_id=NEW.ticket_id
 AND o.trigger_id=NEW.trigger_id AND o.turn<NEW.turn AND o.source=NEW.source
 AND o.repository=NEW.repository AND o.thread=NEW.thread AND o.audience=NEW.audience)
 BEGIN SELECT RAISE(ABORT,'missing confirmation'); END;

CREATE TABLE questions (
 question_id TEXT PRIMARY KEY, ticket_id INTEGER REFERENCES tickets(id),
 trigger_id INTEGER NOT NULL REFERENCES triggers(id), pause_id TEXT NOT NULL,
 kind TEXT NOT NULL, resource TEXT NOT NULL, source TEXT NOT NULL, repository TEXT NOT NULL,
 thread TEXT NOT NULL, audience TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('open','answered','expired','superseded','stopped'))
) STRICT;
CREATE UNIQUE INDEX one_open_question ON questions(ticket_id) WHERE ticket_id IS NOT NULL AND state='open';
CREATE UNIQUE INDEX one_target_question ON questions(source,repository,thread,audience) WHERE ticket_id IS NULL AND state='open';
CREATE TABLE attention_content (
 key TEXT PRIMARY KEY REFERENCES outbox(key), data TEXT NOT NULL,
 question_id TEXT REFERENCES questions(question_id)
) STRICT;
CREATE TABLE attention_requests (
 trigger_id INTEGER PRIMARY KEY REFERENCES triggers(id),
 kind TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL,
 key TEXT NOT NULL UNIQUE REFERENCES outbox(key)
) STRICT;
CREATE TABLE question_requests (
 trigger_id INTEGER NOT NULL REFERENCES triggers(id), kind TEXT NOT NULL, resource TEXT NOT NULL, pause_id TEXT NOT NULL,
 question_id TEXT NOT NULL REFERENCES questions(question_id),
 PRIMARY KEY(trigger_id,kind,resource,pause_id)
) STRICT;
CREATE TRIGGER stop_questions AFTER UPDATE OF phase ON tickets WHEN NEW.phase='stopped'
BEGIN
 UPDATE questions SET state='stopped' WHERE ticket_id=NEW.id AND state='open';
END;
CREATE TABLE attention_retries (
 ticket_id INTEGER NOT NULL REFERENCES tickets(id), key TEXT NOT NULL,
 attempt_id TEXT NOT NULL REFERENCES assignments(attempt_id), kind TEXT NOT NULL,
 output_ref TEXT NOT NULL, retries INTEGER NOT NULL CHECK(retries BETWEEN 0 AND 3), next_ns INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('pending','running','unknown','recovered','failed','exhausted')),
 PRIMARY KEY(ticket_id,key)
) STRICT;
CREATE TABLE attention_wakes (
 source TEXT NOT NULL,event_id TEXT NOT NULL, fingerprint BLOB NOT NULL CHECK(length(fingerprint)=32),
 ticket_id INTEGER NOT NULL REFERENCES tickets(id), state TEXT NOT NULL, reason TEXT NOT NULL,
 PRIMARY KEY(source,event_id)
) STRICT;
CREATE TABLE attention_blocks (
 ticket_id INTEGER PRIMARY KEY REFERENCES tickets(id), attempt_id TEXT NOT NULL REFERENCES assignments(attempt_id),
 epoch INTEGER NOT NULL, resource TEXT NOT NULL
) STRICT;
