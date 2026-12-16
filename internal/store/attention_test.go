package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/store/testschema"
)

const dropAttentionSchema = testschema.DropDevice + `DROP TABLE control_limits; DROP TABLE reopen_checks; DROP TABLE policy_notices; DROP TABLE stop_candidates; ALTER TABLE policy_versions DROP COLUMN conditions; DROP TABLE intent_links; DROP TABLE attention_blocks; DROP TABLE attention_wakes; DROP TABLE attention_retries;
DROP TABLE question_requests; DROP TABLE attention_requests; DROP TABLE attention_content; DROP TRIGGER stop_questions; DROP TABLE questions;`

// 完整还原 025 的回复约束，不以新表的列数冒充旧库迁移。
const legacyAttentionOutbox = `ALTER TABLE outbox RENAME TO outbox_before_026;
CREATE TABLE outbox (
 key TEXT PRIMARY KEY,turn INTEGER NOT NULL UNIQUE REFERENCES main_turns(seq),
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),trigger_id INTEGER NOT NULL REFERENCES triggers(id),
 kind TEXT NOT NULL CHECK(kind IN ('confirmation','delivery','failure')),
 source TEXT NOT NULL,repository TEXT NOT NULL,thread TEXT NOT NULL,audience TEXT NOT NULL,
 version TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'pending',
 failures INTEGER NOT NULL DEFAULT 0,next_ms INTEGER NOT NULL DEFAULT 0,revision INTEGER NOT NULL DEFAULT 0,
 reason TEXT NOT NULL DEFAULT '',receipt_id TEXT NOT NULL DEFAULT '',
 attempted INTEGER NOT NULL DEFAULT 1 CHECK(attempted IN (0,1)),CHECK((kind='confirmation')=(version=''))
) STRICT;
INSERT INTO outbox SELECT * FROM outbox_before_026;
DROP TABLE outbox_before_026;
CREATE UNIQUE INDEX one_confirmation ON outbox(trigger_id) WHERE kind='confirmation';
CREATE UNIQUE INDEX one_delivery ON outbox(ticket_id,source,repository,thread,audience,version) WHERE kind<>'confirmation';
CREATE TRIGGER confirmation_first BEFORE INSERT ON outbox WHEN NEW.kind<>'confirmation'
 AND NOT EXISTS(SELECT 1 FROM outbox o WHERE o.kind='confirmation' AND o.ticket_id=NEW.ticket_id
 AND o.trigger_id=NEW.trigger_id AND o.turn<NEW.turn AND o.source=NEW.source
 AND o.repository=NEW.repository AND o.thread=NEW.thread AND o.audience=NEW.audience)
 BEGIN SELECT RAISE(ABORT,'missing confirmation'); END;
PRAGMA user_version=25;`

func TestAttentionMigration(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "upgrade", true: "rollback"}[fail], func(t *testing.T) {
			ctx := t.Context()
			loc := location(t)
			s := mustOpen(t, loc)
			o, _ := attemptTicket(t, s, 1, domain.Patch)
			list, err := s.Replies(ctx, o.TicketID)
			if err != nil || len(list) != 1 {
				t.Fatal(list, err)
			}
			key := list[0].Key
			if _, err = s.writer.Exec(`UPDATE outbox SET state='unknown',attempted=1,failures=2,next_ms=100000,revision=7,reason='lost',receipt_id=''`); err != nil {
				t.Fatal(err)
			}
			before, err := s.Replies(ctx, o.TicketID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.writer.Exec(dropAttentionSchema + legacyAttentionOutbox); err != nil {
				t.Fatal(err)
			}
			if fail {
				if _, err = s.writer.Exec(`CREATE TABLE questions(collision INTEGER)`); err != nil {
					t.Fatal(err)
				}
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			if fail {
				if reopened, e := Open(ctx, loc); e == nil {
					reopened.Close()
					t.Fatal("迁移碰撞仍成功")
				}
				db, e := sql.Open("sqlite", filepath.ToSlash(filepath.Join(loc.Dir, ledger)))
				if e != nil {
					t.Fatal(e)
				}
				defer db.Close()
				var version int
				var old string
				if e = db.QueryRow("PRAGMA user_version").Scan(&version); e != nil || version != 25 {
					t.Fatal(version, e)
				}
				if e = db.QueryRow(`SELECT key FROM outbox WHERE state='unknown' AND revision=7 AND attempted=1`).Scan(&old); e != nil || old != key {
					t.Fatal(old, e)
				}
				return
			}
			s = mustOpen(t, loc)
			after, err := s.Replies(ctx, o.TicketID)
			if err != nil || len(after) != 1 || after[0] != before[0] {
				t.Fatal(after, before, err)
			}
			var version int
			if err = s.reader.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != testschema.Version {
				t.Fatal(version, err)
			}
			state, query, err := s.CheckDelivery(ctx, key, time.UnixMilli(99999))
			if err != nil || query || state.Revision != 7 || !state.Attempted || state.Failures != 2 || state.Reason != "lost" || state.Next.UnixMilli() != 100000 {
				t.Fatal(state, query, err)
			}
		})
	}
}
