CREATE TABLE reports (
 id INTEGER PRIMARY KEY,
 ticket_id INTEGER NOT NULL REFERENCES tickets(id),
 turn INTEGER NOT NULL UNIQUE REFERENCES main_turns(seq),
 attempt_id TEXT NOT NULL REFERENCES assignments(attempt_id),
 instruction_rev INTEGER NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('waiting','retry','failed','ready')),
 before_id TEXT REFERENCES tool_calls(call_id),
 edit_id TEXT REFERENCES tool_calls(call_id),
 verification_id TEXT REFERENCES tool_calls(call_id),
 patch_id TEXT REFERENCES tool_calls(call_id),
 base_ref TEXT NOT NULL,
 version TEXT NOT NULL,
 target TEXT NOT NULL,
 verdict TEXT NOT NULL,
 patch_digest TEXT,
 CHECK((status='ready')=(patch_digest IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX one_ready ON reports(ticket_id,patch_digest) WHERE status='ready';
