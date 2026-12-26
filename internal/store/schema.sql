-- Times are nanoseconds since 1970, and 0 or NULL when there is none.

CREATE TABLE accounts (
	id           TEXT PRIMARY KEY,
	issuer       TEXT NOT NULL,
	subject      TEXT NOT NULL,
	name         TEXT NOT NULL,
	dir          TEXT NOT NULL UNIQUE CHECK (dir <> ''),
	read_only    INTEGER NOT NULL,
	disabled     INTEGER NOT NULL,
	last_sign_in INTEGER NOT NULL,
	UNIQUE (issuer, subject)
) STRICT;

-- A design whose files have all vanished stays here, hidden, to keep its tags for a while.
CREATE TABLE designs (
	id       TEXT PRIMARY KEY,
	account  TEXT NOT NULL REFERENCES accounts (id),
	folder   TEXT NOT NULL,    -- "." for the top one
	key      TEXT NOT NULL,    -- names.Key of the name
	name     TEXT NOT NULL,    -- as the current version writes it
	modified INTEGER NOT NULL, -- when the last saved version was
	stale    INTEGER NOT NULL, -- an older version was saved after the current one
	vanished INTEGER,
	UNIQUE (account, folder, key),
	UNIQUE (account, id)
) STRICT;

CREATE TABLE tags (
	design TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
	tag    TEXT NOT NULL,
	PRIMARY KEY (design, tag)
) STRICT, WITHOUT ROWID;
CREATE INDEX tags_tag ON tags (tag);

CREATE TABLE files (
	id          TEXT PRIMARY KEY,
	account     TEXT NOT NULL REFERENCES accounts (id),
	path        TEXT NOT NULL,
	folder      TEXT NOT NULL,
	kind        TEXT NOT NULL,
	size        INTEGER NOT NULL,
	modified    INTEGER NOT NULL,
	sha256      TEXT NOT NULL,
	search      TEXT NOT NULL,    -- the file's name and a note's text, as names.Key
	design      TEXT,             -- NULL when it matches none
	made_from   TEXT REFERENCES files (id) ON DELETE SET NULL, -- the version of an export or note
	current     INTEGER NOT NULL, -- the design's highest version
	home        TEXT NOT NULL,    -- the first design an export or note was on, as folder/key, or ''
	doubtful    INTEGER NOT NULL, -- its name has fitted another design as well; this never goes away
	owner_only  INTEGER NOT NULL, -- never shared: doubtful, or not on its first design
	UNIQUE (account, path),
	FOREIGN KEY (account, design) REFERENCES designs (account, id)
) STRICT;
CREATE INDEX files_design ON files (design);
CREATE INDEX files_made_from ON files (made_from);

-- What is remembered of an export or note that has vanished or was replaced, in case it
-- returns or has moved.
CREATE TABLE vanished_files (
	account  TEXT NOT NULL REFERENCES accounts (id),
	path     TEXT NOT NULL,
	sha256   TEXT NOT NULL,
	home     TEXT NOT NULL,
	doubtful INTEGER NOT NULL,
	vanished INTEGER NOT NULL,
	PRIMARY KEY (account, path, sha256)
) STRICT, WITHOUT ROWID;

-- The contents of versions that have vanished or were replaced, to know a renamed design by.
CREATE TABLE vanished_versions (
	design   TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
	sha256   TEXT NOT NULL,
	vanished INTEGER NOT NULL,
	PRIMARY KEY (design, sha256)
) STRICT, WITHOUT ROWID;
CREATE INDEX vanished_versions_sha256 ON vanished_versions (sha256);
