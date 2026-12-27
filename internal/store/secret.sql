-- Each account's Bambuddy API key, sealed with a key that is not in here.
CREATE TABLE bambuddy_keys (
	account TEXT PRIMARY KEY REFERENCES accounts (id),
	sealed  BLOB NOT NULL
) STRICT, WITHOUT ROWID;
