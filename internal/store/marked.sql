-- The content that its owner has deleted. The files stay where they are until the time is up, and nobody sees them
-- unless the owner asks to. A mark is for content, wherever it is: a file that is moved stays deleted, and one that
-- is saved again comes back.
CREATE TABLE marked (
	account TEXT NOT NULL REFERENCES accounts (id),
	sha256  TEXT NOT NULL,
	time    INTEGER NOT NULL, -- when it was marked
	PRIMARY KEY (account, sha256)
) STRICT, WITHOUT ROWID;
