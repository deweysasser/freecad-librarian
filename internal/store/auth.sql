-- Sessions and tokens are found by the SHA-256 of their secret, which is not kept.

CREATE TABLE sessions (
	key     BLOB PRIMARY KEY,
	account TEXT NOT NULL REFERENCES accounts (id),
	ends    INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
CREATE INDEX sessions_account ON sessions (account);

CREATE TABLE tokens (
	id      TEXT PRIMARY KEY,
	account TEXT NOT NULL REFERENCES accounts (id),
	key     BLOB NOT NULL UNIQUE,
	name    TEXT NOT NULL,
	write   INTEGER NOT NULL,
	created INTEGER NOT NULL,
	expires INTEGER NOT NULL,
	used    INTEGER NOT NULL
) STRICT;
CREATE INDEX tokens_account ON tokens (account);
