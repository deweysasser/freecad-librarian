-- What each FreeCAD file links to, as paths in its account's folder, and what stands for links that are not known:
-- internal/fcstd says what. "direct" is what the file itself says, and the others are found through those files.
CREATE TABLE links (
	file   TEXT NOT NULL REFERENCES files (id) ON DELETE CASCADE,
	path   TEXT NOT NULL,
	direct INTEGER NOT NULL,
	PRIMARY KEY (file, path)
) STRICT, WITHOUT ROWID;

-- The links that the owner of a public design was shown and agreed to when adding "public". Like grants, a
-- design that is not public has none.
CREATE TABLE agreed (
	design TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
	path   TEXT NOT NULL,
	PRIMARY KEY (design, path)
) STRICT, WITHOUT ROWID;

-- Nobody has looked yet what these link to, or agreed to anything.
INSERT INTO links (file, path, direct) SELECT id, 'links that nobody has looked for', 1 FROM files WHERE lower(path) LIKE '%.fcstd';
