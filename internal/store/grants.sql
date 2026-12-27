-- What others may see of a public design: this content, whatever its path. A design that is not public has none.
-- Those with a kind the design got by itself since "public" was added, and they count for files of that kind only.
CREATE TABLE new_grants (
	design TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
	sha256 TEXT NOT NULL,
	kind   TEXT NOT NULL, -- '' if it was in the list that the owner agreed to
	PRIMARY KEY (design, sha256, kind)
) STRICT, WITHOUT ROWID;

-- Nobody knows any more which of them were in the list. Exports and notes may show a hidden version, so theirs end.
INSERT INTO new_grants (design, sha256, kind)
	SELECT DISTINCT g.design, g.sha256, f.kind FROM grants g JOIN files f ON f.design = g.design AND f.sha256 = g.sha256
	WHERE f.kind = 'design';
DROP TABLE grants;
ALTER TABLE new_grants RENAME TO grants;
