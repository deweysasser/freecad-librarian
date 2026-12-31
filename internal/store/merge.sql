-- A design is its name now, in whatever folders its versions are, so those of one account with the same name become
-- one. "folder" is where the current version is, which Replace keeps up to date.
CREATE TABLE merging AS
	SELECT d.id AS old, (SELECT s.id FROM designs s WHERE s.account = d.account AND s.key = d.key
		ORDER BY s.vanished IS NOT NULL, s.id LIMIT 1) AS new
	FROM designs d;
DELETE FROM merging WHERE old = new;

-- The one that is left is public only if every part was that still had files. Nothing is shared by merging.
DELETE FROM tags WHERE tag = 'public' AND design IN (SELECT m.new FROM merging m JOIN designs o ON o.id = m.old
	WHERE o.vanished IS NULL AND NOT EXISTS (SELECT 1 FROM tags t WHERE t.design = o.id AND t.tag = 'public'));
DELETE FROM grants WHERE design IN (SELECT new FROM merging)
	AND NOT EXISTS (SELECT 1 FROM tags t WHERE t.design = grants.design AND t.tag = 'public');
DELETE FROM agreed WHERE design IN (SELECT new FROM merging)
	AND NOT EXISTS (SELECT 1 FROM tags t WHERE t.design = agreed.design AND t.tag = 'public');
-- It keeps what it shared itself and gets nothing of the others: their files are in other folders, which are not
-- shared, and their grants could share a file of its own that it had held back.

INSERT OR IGNORE INTO tags (design, tag)
	SELECT m.new, t.tag FROM tags t JOIN merging m ON m.old = t.design WHERE t.tag <> 'public';
UPDATE files SET design = (SELECT new FROM merging WHERE old = files.design) WHERE design IN (SELECT old FROM merging);
UPDATE sent SET design = (SELECT new FROM merging WHERE old = sent.design) WHERE design IN (SELECT old FROM merging);
DELETE FROM designs WHERE id IN (SELECT old FROM merging);
DROP TABLE merging;
CREATE UNIQUE INDEX designs_key ON designs (account, key);
