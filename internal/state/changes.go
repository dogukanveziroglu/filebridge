package state

// changeTables is for writing in volumes, see docs/design/volumes.md, section 11. Only internal/changes writes into the first five.
const changeTables = `
-- What programs have written in volumes and what is not at the server yet. A place is the exact path; no second change can
-- have it in another spelling if the server ignores case.
CREATE TABLE changes (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	volume            TEXT NOT NULL, -- through which it was begun; it can be gone
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL, -- its place, or where it was
	path_key          TEXT NOT NULL, -- path as the server compares names
	ignore_case       INTEGER NOT NULL, -- 1 also if nobody knows
	-- The last three have left their place. That a version is just being sent is in uploads.
	state             TEXT NOT NULL CHECK (state IN ('open', 'settling', 'queued', 'failed', 'kept', 'incomplete', 'interrupted', 'deleted')),
	file              TEXT NOT NULL, -- which file it is for programs, see volume.Node
	base              TEXT, -- JSON; the only version of the file that may be replaced. NULL: nothing was there
	-- These are numbers of versions, or 0: what the server has, for a program that has the file open; the last one that is whole
	-- and not sent; and the one that is being written.
	fetched           INTEGER NOT NULL DEFAULT 0,
	whole             INTEGER NOT NULL DEFAULT 0,
	next              INTEGER NOT NULL DEFAULT 0,
	since             INTEGER NOT NULL DEFAULT 0, -- when the first version came that was not sent, or when the one began that is being written
	due               INTEGER NOT NULL DEFAULT 0, -- when the whole one can be sent; 0 is at once
	neighbours        TEXT NOT NULL DEFAULT '[]', -- JSON; up to three other names that its folder had
	forced            INTEGER NOT NULL DEFAULT 0, -- 1 if the user says that the folder is the right one
	untold            INTEGER NOT NULL DEFAULT 0, -- 1 if it has got the name of a conflict and no version is there yet, so nobody has heard of it
	item              INTEGER NOT NULL DEFAULT 0, -- the deletion that has taken it away
	error             TEXT, -- JSON
	created_at        INTEGER NOT NULL,
	left_at           INTEGER, -- when it has left its place
	mode              TEXT, -- JSON; who may use the file at the server. NULL: whoever can use every new file there, or the one before it
	-- When the queue can send it: a minute after since at the latest, also if a program has begun the next version.
	ready             INTEGER NOT NULL GENERATED ALWAYS AS (iif(next = 0 OR due = 0, min(due, since + 60000), since + 60000)) VIRTUAL
) STRICT;
CREATE UNIQUE INDEX changes_by_place ON changes (connection, path_key) WHERE state IN ('open', 'settling', 'queued', 'failed', 'kept');
CREATE INDEX changes_to_send ON changes (ready) WHERE state = 'settling';
-- Whether a version still belongs to a change is asked for each one that goes.
CREATE INDEX changes_by_fetched ON changes (fetched);
CREATE INDEX changes_by_whole ON changes (whole);
CREATE INDEX changes_by_next ON changes (next);

-- The files of the spool. The number is the name of the file, and is never used again. A row is written before its file is
-- made and goes before the file does. So a file without a row can go, if this table has given out its number.
CREATE TABLE versions (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	size              INTEGER, -- NULL as long as nobody has closed it
	mtime             TEXT, -- as in items
	sha256            TEXT NOT NULL DEFAULT '',
	closed_at         INTEGER, -- when a program has last closed it; NULL if something was written since
	sent              INTEGER NOT NULL DEFAULT 0 -- 1 as soon as it has its name at the server: nobody may write to it then either
) STRICT;

-- What the server still has from us, for the last 10,000 files: as long as it shows exactly this, programs see their own time.
CREATE TABLE sent (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	path_key          TEXT NOT NULL,
	version           INTEGER NOT NULL UNIQUE,
	file              TEXT NOT NULL,
	size              INTEGER NOT NULL,
	mtime             TEXT, -- at the server
	shown             TEXT, -- as the program has set it
	sha256            TEXT NOT NULL
) STRICT;
CREATE INDEX sent_by_place ON sent (connection, path_key);

-- Which version of a file each program has last opened or saved, as it was when a folder was last unmounted: a program can read a file,
-- and save it when the next engine is there. The one that was used last has the highest n.
CREATE TABLE seen (
	n                 INTEGER PRIMARY KEY,
	pid               INTEGER NOT NULL,
	started           INTEGER NOT NULL, -- when the program was started, in nanoseconds
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	base              TEXT, -- JSON, as in changes. NULL: something of this program was forgotten, and nobody knows of which files
	listed            INTEGER NOT NULL -- 1 if the time in it is only that of a list
) STRICT;

-- Until when programs have opened files in a folder at a server, and nobody knows which, because an engine did not end in order.
CREATE TABLE unseen (
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	until             INTEGER NOT NULL,
	PRIMARY KEY (connection, path)
) STRICT, WITHOUT ROWID;

-- The spool that belongs to this database, by a random name. After a damage a new database takes the place of this one, and it must
-- not delete the files that only the old one knew.
CREATE TABLE spool (id TEXT NOT NULL) STRICT;
INSERT INTO spool (id) VALUES (lower(hex(randomblob(16))));

-- The volume of a transfer with the operation volume, or empty. There is one for each hour.
ALTER TABLE transfers ADD COLUMN volume TEXT NOT NULL DEFAULT '';
CREATE INDEX transfers_by_volume ON transfers (volume) WHERE volume <> '';
-- The change that an item sends or deletes, or 0. Such an item can go before its transfer does.
ALTER TABLE items ADD COLUMN change INTEGER NOT NULL DEFAULT 0;
-- For all items, because SQLite uses an index with a condition only for a query that has the same one.
CREATE INDEX items_by_change ON items (change);
CREATE TRIGGER items_gone AFTER DELETE ON items WHEN old.change <> 0 BEGIN
	UPDATE transfers SET
		total       = total - old.shown,
		done        = done - (old.shown AND old.state = 'done'),
		skipped     = skipped - (old.state = 'skipped'),
		failed      = failed - (old.state = 'failed'),
		replaced    = replaced - (old.state = 'done' AND old.replaced),
		bytes_total = bytes_total - old.bytes,
		bytes_done  = bytes_done - iif(old.state = 'done', old.bytes, 0)
	WHERE n = old.transfer;
END;
-- For an upload, the version that it sends. For a rename and a deletion of a volume, the highest number in versions when it began:
-- what was written later does not go along. Otherwise 0.
ALTER TABLE uploads ADD COLUMN version INTEGER NOT NULL DEFAULT 0;
`

// speedTable is for the limits of the speed, see docs/design/engine.md, "A limit for the speed".
const speedTable = `
-- What the user has set for everything together. There is one row at most.
CREATE TABLE speed (
	n                 INTEGER PRIMARY KEY CHECK (n = 1),
	limits            TEXT NOT NULL, -- JSON, see wire.SpeedLimits
	-- When somebody has turned the limits off, and when that ends. 0: they are on; it has no end.
	off_since         INTEGER NOT NULL DEFAULT 0,
	off_until         INTEGER NOT NULL DEFAULT 0
) STRICT;
-- The limit of one transfer for each way, in bytes per second. 0 is none.
ALTER TABLE transfers ADD COLUMN speed_limit INTEGER NOT NULL DEFAULT 0;
`
