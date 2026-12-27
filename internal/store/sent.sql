-- The files that were sent to Bambuddy, so that those of older versions can be removed there. Another
-- server gives its files the same IDs, so each entry is for one address only.
CREATE TABLE sent (
	account TEXT NOT NULL REFERENCES accounts (id), -- who sent it, not whose design it is
	server  TEXT NOT NULL,    -- Bambuddy's address
	id      INTEGER NOT NULL, -- the file's ID there
	design  TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
	file    TEXT NOT NULL,    -- the version's file name, which has the version in it
	name    TEXT NOT NULL,    -- the rest is what Bambuddy had when the file arrived
	folder  INTEGER NOT NULL, -- 0 if in none
	size    INTEGER NOT NULL,
	sha256  TEXT NOT NULL,
	user    INTEGER,          -- the user there, 0 if it has none, or NULL if that is not known
	time    INTEGER NOT NULL,
	PRIMARY KEY (account, server, id)
) STRICT, WITHOUT ROWID;
CREATE INDEX sent_design ON sent (design);

-- Who wants files of older versions to be ticked for removal when a newer one is sent.
CREATE TABLE remove_older (
	account TEXT PRIMARY KEY REFERENCES accounts (id)
) STRICT, WITHOUT ROWID;
