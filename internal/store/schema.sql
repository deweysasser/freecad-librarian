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
	text_unknown INTEGER NOT NULL, -- search lacks a note's text, which could not be read
	design      TEXT,             -- NULL when it matches none
	made_from   TEXT REFERENCES files (id) ON DELETE SET NULL, -- the version of an export or note
	rank        INTEGER NOT NULL, -- of a design's versions, 0 for the highest; 0 for other files
	names_private INTEGER NOT NULL, -- its name fits another design as well: the owner's alone
	UNIQUE (account, path),
	FOREIGN KEY (account, design) REFERENCES designs (account, id)
) STRICT;
CREATE INDEX files_design ON files (design);
CREATE INDEX files_made_from ON files (made_from);
CREATE INDEX files_sha256 ON files (account, sha256);

-- What others may see of a public design: this content, whatever its path. A design that is
-- not public has none.
CREATE TABLE grants (
	design TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
	sha256 TEXT NOT NULL,
	PRIMARY KEY (design, sha256)
) STRICT, WITHOUT ROWID;

-- Where content has been and is no more. It is kept while the content is anywhere in the
-- account, and 90 days after. It tells content that is new from content that only moved, and
-- knows a renamed design by its versions.
CREATE TABLE past_places (
	account TEXT NOT NULL REFERENCES accounts (id),
	sha256  TEXT NOT NULL,
	design  TEXT NOT NULL,    -- where it surely belonged, or ''; the design may be forgotten
	seen    INTEGER NOT NULL, -- when the content was last known to be in the account
	PRIMARY KEY (account, sha256, design)
) STRICT, WITHOUT ROWID;
