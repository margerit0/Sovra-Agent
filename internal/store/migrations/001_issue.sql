-- 同一来源在每个仓库按位置补收。业务身份与投递位置、正文指纹相互独立。
CREATE TABLE triggers (
    id INTEGER PRIMARY KEY,
    source TEXT NOT NULL,
    repository TEXT NOT NULL,
    event_id TEXT NOT NULL,
    thread TEXT NOT NULL,
    kind TEXT NOT NULL,
    author_id TEXT NOT NULL,
    author_kind TEXT NOT NULL,
    scope TEXT NOT NULL,
    strength INTEGER NOT NULL,
    body TEXT NOT NULL,
    fingerprint BLOB NOT NULL CHECK(length(fingerprint) = 32),
    position INTEGER NOT NULL CHECK(position > 0),
    state TEXT NOT NULL DEFAULT 'pending',
    reason TEXT NOT NULL DEFAULT '',
    UNIQUE(source, repository, event_id)
) STRICT;
CREATE INDEX thread_order ON triggers(source, repository, thread, id);
CREATE TABLE trigger_conflicts (
    trigger_id INTEGER NOT NULL REFERENCES triggers(id),
    fingerprint BLOB NOT NULL,
    position INTEGER NOT NULL,
    reason TEXT NOT NULL,
    PRIMARY KEY(trigger_id, fingerprint)
) STRICT;
CREATE TABLE source_cursors (
    source TEXT NOT NULL,
    repository TEXT NOT NULL,
    position INTEGER NOT NULL CHECK(position > 0),
    PRIMARY KEY(source, repository)
) STRICT;
