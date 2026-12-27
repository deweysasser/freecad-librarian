-- The Bambuddy folder that each account's files go to unless the person chooses another: its ID there,
-- and the path that the person saw when they chose it.
CREATE TABLE bambuddy_folders (
	account TEXT PRIMARY KEY REFERENCES accounts (id),
	id      INTEGER NOT NULL,
	path    TEXT NOT NULL
) STRICT, WITHOUT ROWID;
