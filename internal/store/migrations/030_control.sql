CREATE TABLE control_limits (
 revision INTEGER PRIMARY KEY,
 slots INTEGER NOT NULL CHECK(slots>0)
) STRICT;
