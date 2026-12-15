CREATE TABLE resume_reviews (
 pause_id TEXT NOT NULL REFERENCES pauses(pause_id),
 source TEXT NOT NULL,event_id TEXT NOT NULL,
 current_ref TEXT NOT NULL,intent_ref TEXT NOT NULL,
 latest INTEGER NOT NULL,verify_only INTEGER NOT NULL,
 impact TEXT NOT NULL,proof_refs TEXT NOT NULL,
 version TEXT NOT NULL,attempt_id TEXT REFERENCES assignments(attempt_id),
 asked INTEGER NOT NULL,
 PRIMARY KEY(source,event_id)
) STRICT;
CREATE UNIQUE INDEX one_review_question ON resume_reviews(pause_id) WHERE asked=1;
