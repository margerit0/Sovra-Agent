CREATE TABLE redirects (
 trigger_id INTEGER PRIMARY KEY REFERENCES worker_inputs(trigger_id),
 original_id TEXT NOT NULL UNIQUE REFERENCES background_checks(call_id),
 replacement_id TEXT NOT NULL UNIQUE REFERENCES tool_calls(call_id),
 policy_rev INTEGER NOT NULL REFERENCES policy_versions(revision),
 turn INTEGER NOT NULL UNIQUE REFERENCES main_turns(seq)
) STRICT;
