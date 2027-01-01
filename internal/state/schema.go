package state

// migrations bring the database from version i to version i+1. A released one is never
// changed; a change of the tables is a new one at the end.
var migrations = []string{queueTables, trashTables, eraseTables, replaceTables, newsColumns, betweenTables, objectTables, volumeTable, changeTables, usesTable, originColumn, linkTable, lensTables, trustTable, speedTable, jobTables, goneColumn, givenUpColumn, halfColumns, pauseTable, noticesTable, editTables}

// Times are milliseconds since 1970. Paths are stored as they are, also when they are not
// valid UTF-8.
const queueTables = `
CREATE TABLE transfers (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	connections       TEXT NOT NULL, -- JSON; those of the sources, each once
	target_connection TEXT NOT NULL,
	target_path       TEXT NOT NULL,
	-- Where the disk with the target folder is mounted, so that nothing goes to the disk below it
	-- after an unmount. Empty where nobody can tell; NULL until the folder was seen.
	target_mount      TEXT,
	-- 1 if the user has paused the transfer while it waited because nothing of it was at the target
	-- any more, and 2 if that was still so afterwards. Then somebody takes the files away on purpose.
	emptied           INTEGER NOT NULL DEFAULT 0,
	-- How many files were skipped although the file at the target differs.
	outdated          INTEGER NOT NULL DEFAULT 0,
	on_conflict       TEXT NOT NULL,
	-- Unlike the state of an item, this one is in no index that would show a damage.
	state             TEXT NOT NULL CHECK (state IN ('active', 'paused', 'finished', 'cancelled')),
	warnings          TEXT NOT NULL DEFAULT '[]', -- JSON
	more_warnings     INTEGER NOT NULL DEFAULT 0, -- how many there was no room for
	created_at        INTEGER NOT NULL,
	finished_at       INTEGER,
	-- The triggers below keep these up to date.
	total             INTEGER NOT NULL DEFAULT 0,
	done              INTEGER NOT NULL DEFAULT 0,
	skipped           INTEGER NOT NULL DEFAULT 0,
	failed            INTEGER NOT NULL DEFAULT 0,
	bytes_total       INTEGER NOT NULL DEFAULT 0,
	bytes_done        INTEGER NOT NULL DEFAULT 0
) STRICT;

-- What the user chose, for clients only. It can be a megabyte, and every change of an item writes
-- the whole row of its transfer.
CREATE TABLE sources (
	transfer          INTEGER PRIMARY KEY,
	list              TEXT NOT NULL -- JSON
) STRICT;

-- One row for everything that was found at the sources.
--
-- What the user chose starts with an empty kind and in the state scan, until the planner has
-- looked at it. A folder goes from scan (its content is not read yet) over make (it is not
-- made at the target yet) to done; a file from queued over copying and committing to done.
-- Every row can also end as skipped or failed.
CREATE TABLE items (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	transfer          INTEGER NOT NULL,
	parent            INTEGER NOT NULL DEFAULT 0, -- the folder in which it was found; 0 for what the user chose
	place             INTEGER NOT NULL DEFAULT 0, -- the folder in whose target it goes; 0 is the target of the transfer
	kind              TEXT NOT NULL, -- file, folder, or what else a listing calls it
	source_connection TEXT NOT NULL,
	source_path       TEXT NOT NULL,
	target_path       TEXT NOT NULL,
	state             TEXT NOT NULL,
	size              INTEGER,
	mtime             TEXT, -- seconds and nanoseconds since 1970, because a file can have any year
	verified          TEXT NOT NULL DEFAULT '',
	attempts          INTEGER NOT NULL DEFAULT 0,
	renames           INTEGER NOT NULL DEFAULT 0, -- how often its name was taken when it was to be copied
	not_before        INTEGER NOT NULL DEFAULT 0,
	starts            INTEGER NOT NULL DEFAULT 0, -- steps that began since one has ended in good order; more than one means crashes
	error             TEXT, -- JSON
	-- Only for folders:
	inside            INTEGER NOT NULL DEFAULT 0, -- the folder of this transfer it was merged into, which has the same target
	existed           INTEGER NOT NULL DEFAULT 0, -- whether the target had this folder before
	problem           TEXT, -- JSON; why its listing was not complete
	-- Folders are not counted and not shown, unless something is wrong with them.
	shown             INTEGER NOT NULL GENERATED ALWAYS AS (kind NOT IN ('', 'folder') OR state IN ('failed', 'skipped')) VIRTUAL,
	bytes             INTEGER NOT NULL GENERATED ALWAYS AS (iif(kind = 'file' AND state <> 'skipped', coalesce(size, 0), 0)) VIRTUAL
) STRICT;

CREATE INDEX items_by_transfer ON items (transfer);
CREATE INDEX items_by_state ON items (transfer, state);
CREATE INDEX items_by_place ON items (transfer, place);
CREATE INDEX items_to_do ON items (transfer, state, source_connection, not_before)
	WHERE state = 'scan' OR state = 'make' OR state = 'queued'; -- SQLite would not use it with IN

CREATE INDEX items_done ON items (transfer, kind) WHERE state = 'done';

CREATE TRIGGER items_added AFTER INSERT ON items BEGIN
	UPDATE transfers SET
		total       = total + new.shown,
		done        = done + (new.shown AND new.state = 'done'),
		skipped     = skipped + (new.state = 'skipped'),
		failed      = failed + (new.state = 'failed'),
		bytes_total = bytes_total + new.bytes,
		bytes_done  = bytes_done + iif(new.state = 'done', new.bytes, 0)
	WHERE n = new.transfer;
END;

CREATE TRIGGER items_changed AFTER UPDATE OF kind, state, size ON items BEGIN
	UPDATE transfers SET
		total       = total + new.shown - old.shown,
		done        = done + (new.shown AND new.state = 'done') - (old.shown AND old.state = 'done'),
		skipped     = skipped + (new.state = 'skipped') - (old.state = 'skipped'),
		failed      = failed + (new.state = 'failed') - (old.state = 'failed'),
		bytes_total = bytes_total + new.bytes - old.bytes,
		bytes_done  = bytes_done + iif(new.state = 'done', new.bytes, 0) - iif(old.state = 'done', old.bytes, 0)
	WHERE n = new.transfer;
END;

-- Every upload that has begun and that is not done. Its row is written before the target is
-- touched, and removed after the file has its final name or after its rest was deleted. So
-- this is the complete list of what the queue may delete.
--
-- The marker of a transfer is here too, the file by which the queue knows the target folder again.
-- It has no item and no source, and a receipt as long as it can be relied on.
CREATE TABLE uploads (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE, -- the name of the temporary file is made from it
	transfer          INTEGER NOT NULL, -- which can be gone, like the item
	item              INTEGER NOT NULL, -- 0 for a marker
	source_connection TEXT NOT NULL,
	source_path       TEXT NOT NULL,
	size              INTEGER,
	mtime             TEXT,
	target_connection TEXT NOT NULL,
	target_path       TEXT NOT NULL,
	target_key        TEXT NOT NULL, -- target_path as the target compares names
	receipt           TEXT, -- JSON; set when the copy is verified and only needs its final name
	tries             INTEGER NOT NULL DEFAULT 0,
	not_before        INTEGER NOT NULL DEFAULT 0,
	starts            INTEGER NOT NULL DEFAULT 0, -- as in items
	-- Two uploads never go to the same place at the same time.
	UNIQUE (target_connection, target_key)
) STRICT;
`

// trashTables is for moving, deleting and the trash.
const trashTables = `
-- copy, move, delete or restore.
ALTER TABLE transfers ADD COLUMN operation TEXT NOT NULL DEFAULT 'copy';
-- The new name of the only source, or empty.
ALTER TABLE transfers ADD COLUMN name TEXT NOT NULL DEFAULT '';
-- The name of something that a client has seen in the target folder, or empty.
ALTER TABLE transfers ADD COLUMN target_has TEXT NOT NULL DEFAULT '';

-- What the next step does with a queued item: copy it, move it within its connection, or put it into
-- the trash. Such a step is in the state copying too. Its kind can be 'tree', a folder that is moved
-- as a whole, or 'unknown', as long as nobody has looked.
ALTER TABLE items ADD COLUMN how TEXT NOT NULL DEFAULT 'copy';
-- JSON; what a client has shown of something that the user chose, and what the next try has to know
-- of a move that was given up although nobody knows how it has ended.
ALTER TABLE items ADD COLUMN seen TEXT;
-- The row of the table trash that the item brings back, or 0.
ALTER TABLE items ADD COLUMN trash INTEGER NOT NULL DEFAULT 0;

-- The same as items.how. The table has every move that has begun and is not done, so that nobody
-- forgets one whose end is not known.
ALTER TABLE uploads ADD COLUMN step TEXT NOT NULL DEFAULT 'copy';

-- Everything that is in the trash of a connection. A row is written before the thing gets there, and
-- removed when it is back, or when it has certainly never left its place. It stays when its transfer is
-- removed.
CREATE TABLE trash (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	transfer          INTEGER NOT NULL, -- which can be gone, like the item
	transfer_id       TEXT NOT NULL,
	item              INTEGER NOT NULL,
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL, -- where it was
	place             TEXT NOT NULL, -- where it is
	place_key         TEXT NOT NULL, -- place without case, to find what is inside of a folder
	kind              TEXT NOT NULL,
	size              INTEGER,
	created_at        INTEGER NOT NULL,
	upload            INTEGER NOT NULL DEFAULT 0, -- its row there, as long as nobody knows whether it has got here
	restore           INTEGER NOT NULL DEFAULT 0  -- the last transfer that was asked to bring it back
) STRICT;
CREATE INDEX trash_by_transfer ON trash (transfer);
CREATE INDEX trash_by_connection ON trash (connection);
CREATE INDEX trash_by_place ON trash (connection, place_key);
`

// eraseTables is for deleting for good what is in the trash. From here on, trash.restore is the last
// transfer that was asked to bring something back or to delete it for good. For what is deleted for good,
// items.inside is how many other entries were inside of it when it was chosen.
const eraseTables = `
-- The time of a file, as in items. NULL if nobody knows.
ALTER TABLE trash ADD COLUMN mtime TEXT;
-- An item that was tried again has more than one row there, and its time is that of the newest.
UPDATE trash SET mtime = items.mtime FROM items WHERE items.n = trash.item AND trash.kind = 'file'
	AND trash.n IN (SELECT max(n) FROM trash GROUP BY item);
-- If a part of it can be gone for good, the number of the entry that was to be deleted then: this one,
-- or a folder around it. Otherwise 0. It cannot be brought back any more.
ALTER TABLE trash ADD COLUMN erased INTEGER NOT NULL DEFAULT 0;
-- JSON; why the last try to bring it back or to delete it for good has failed.
ALTER TABLE trash ADD COLUMN problem TEXT;
-- If a server has shown a symbolic link on the way to it as the folder to which that leads: the place of the last
-- such link. The thing is in the trash of another folder then, and no folder around the link takes it along.
-- Otherwise ''.
ALTER TABLE trash ADD COLUMN behind TEXT NOT NULL DEFAULT '';

-- The moves that were given up although nobody knows how they have ended. The thing can be at either
-- place, or in part at both, and with it everything in the trash that is inside of it or around it. A
-- row goes when somebody has found out.
CREATE TABLE doubts (
	id                TEXT PRIMARY KEY, -- as in uploads; if the thing was to go to the trash, also as in trash
	item              INTEGER NOT NULL, -- which can be gone, like its transfer
	step              TEXT NOT NULL, -- as in uploads
	connection        TEXT NOT NULL,
	source            TEXT NOT NULL, -- the two places. They change with the folders above them.
	target            TEXT NOT NULL,
	ignore_case       INTEGER NOT NULL, -- 1 if the server compares names like that, or if nobody knows
	last              INTEGER NOT NULL -- the highest number in the table trash then; what is newer is certain
) STRICT;
INSERT INTO doubts (id, item, step, connection, source, target, ignore_case, last)
	SELECT tried.id, tried.n, tried.how, tried.connection, coalesce(own.place, tried.source), iif(tried.how = 'trash', other.place, tried.target), 1, tried.last
	FROM (SELECT n, how, trash, source_connection AS connection, source_path AS source, target_path AS target, json_extract(seen, '$.tried') AS id,
		(SELECT max(n) FROM trash WHERE trash.connection = items.source_connection) AS last FROM items WHERE seen IS NOT NULL) AS tried
	LEFT JOIN trash AS own ON own.n = tried.trash LEFT JOIN trash AS other ON other.id = tried.id
	WHERE tried.id <> '' AND tried.last IS NOT NULL AND (tried.how <> 'trash' OR other.place IS NOT NULL);
`

// replaceTables is for copies that replace files. The state unchanged is that of a file that an update has
// left alone; such rows go when their transfer ends without a failed file. In a copy, items.seen has the
// file at the target that is to be replaced.
const replaceTables = `
-- 1 for the old version of a file whose name a copy has got. trash.upload is the copy, as long as
-- nobody knows whether both files are where they belong.
ALTER TABLE trash ADD COLUMN replaced INTEGER NOT NULL DEFAULT 0;
CREATE INDEX trash_by_upload ON trash (upload) WHERE upload <> 0;
-- How exactly the target keeps the times of files, in nanoseconds; 0 if it does not, NULL if nobody
-- has looked yet. Only for an update.
ALTER TABLE transfers ADD COLUMN time_step INTEGER;
ALTER TABLE transfers ADD COLUMN unchanged INTEGER NOT NULL DEFAULT 0;
ALTER TABLE transfers ADD COLUMN replaced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN replaced INTEGER NOT NULL DEFAULT 0; -- 1 if an older file had its name

-- Unchanged files are in no other number.
DROP TRIGGER items_added;
DROP TRIGGER items_changed;
CREATE TRIGGER items_added AFTER INSERT ON items BEGIN
	UPDATE transfers SET
		total       = total + (new.shown AND new.state <> 'unchanged'),
		done        = done + (new.shown AND new.state = 'done'),
		skipped     = skipped + (new.state = 'skipped'),
		failed      = failed + (new.state = 'failed'),
		unchanged   = unchanged + (new.state = 'unchanged'),
		replaced    = replaced + (new.state = 'done' AND new.replaced),
		bytes_total = bytes_total + iif(new.state = 'unchanged', 0, new.bytes),
		bytes_done  = bytes_done + iif(new.state = 'done', new.bytes, 0)
	WHERE n = new.transfer;
END;
CREATE TRIGGER items_changed AFTER UPDATE OF kind, state, size, replaced ON items BEGIN
	UPDATE transfers SET
		total       = total + (new.shown AND new.state <> 'unchanged') - (old.shown AND old.state <> 'unchanged'),
		done        = done + (new.shown AND new.state = 'done') - (old.shown AND old.state = 'done'),
		skipped     = skipped + (new.state = 'skipped') - (old.state = 'skipped'),
		failed      = failed + (new.state = 'failed') - (old.state = 'failed'),
		unchanged   = unchanged + (new.state = 'unchanged') - (old.state = 'unchanged'),
		replaced    = replaced + (new.state = 'done' AND new.replaced) - (old.state = 'done' AND old.replaced),
		bytes_total = bytes_total + iif(new.state = 'unchanged', 0, new.bytes) - iif(old.state = 'unchanged', 0, old.bytes),
		bytes_done  = bytes_done + iif(new.state = 'done', new.bytes, 0) - iif(old.state = 'done', old.bytes, 0)
	WHERE n = new.transfer;
END;
`

// newsColumns are for what an erase has found in the trash in the place of something else.
const newsColumns = `
-- JSON; what problem was then. It stays until the entry is gone, whatever problem says later: whoever wants to delete the
-- thing for good has to read of it first.
ALTER TABLE trash ADD COLUMN news TEXT;
-- When that was, but later than every time that was here, also if somebody has set the clock back. 0 without news.
ALTER TABLE trash ADD COLUMN news_at INTEGER NOT NULL DEFAULT 0;
-- The highest number of a transfer then. Only somebody who has asked for a later one can have read of it.
ALTER TABLE trash ADD COLUMN news_after INTEGER NOT NULL DEFAULT 0;
UPDATE trash SET news = problem, news_at = created_at, news_after = (SELECT coalesce(max(n), 0) FROM transfers)
	WHERE problem ->> '$.code' = 'changed';
`

// betweenTables is for moves between two connections. Everything that was chosen has two rows in items there: that of
// the copy, and one for the original, with how = 'trash', place = -1 and the row of the copy as parent. That one has
// the state waits until nothing is left to copy, and is in no number of the transfer.
const betweenTables = `
-- JSON; for the original of such a move, where its copy went. Otherwise NULL.
ALTER TABLE trash ADD COLUMN moved_to TEXT;
-- For such an original: '' as long as nobody has found it in the trash as it was copied, and then, for a
-- folder, a hash over everything in it. An erase compares that before it begins. Otherwise NULL.
ALTER TABLE trash ADD COLUMN seal TEXT;
-- How often an erase has left such an original at its place because something was written into it.
ALTER TABLE trash ADD COLUMN refused INTEGER NOT NULL DEFAULT 0;
-- If something inside of an entry was taken off the list although something in it can be nowhere else: the path where the
-- first such thing was, and how many others there are. From then on, an erase of everything leaves the entry. Otherwise ''.
ALTER TABLE trash ADD COLUMN forgotten TEXT NOT NULL DEFAULT '';
ALTER TABLE trash ADD COLUMN more INTEGER NOT NULL DEFAULT 0;
CREATE INDEX trash_by_item ON trash (transfer, item);
CREATE INDEX trash_behind ON trash (connection, place_key) WHERE behind <> '';

DROP TRIGGER items_added;
DROP TRIGGER items_changed;
CREATE TRIGGER items_added AFTER INSERT ON items WHEN new.place >= 0 BEGIN
	UPDATE transfers SET
		total       = total + (new.shown AND new.state <> 'unchanged'),
		done        = done + (new.shown AND new.state = 'done'),
		skipped     = skipped + (new.state = 'skipped'),
		failed      = failed + (new.state = 'failed'),
		unchanged   = unchanged + (new.state = 'unchanged'),
		replaced    = replaced + (new.state = 'done' AND new.replaced),
		bytes_total = bytes_total + iif(new.state = 'unchanged', 0, new.bytes),
		bytes_done  = bytes_done + iif(new.state = 'done', new.bytes, 0)
	WHERE n = new.transfer;
END;
CREATE TRIGGER items_changed AFTER UPDATE OF kind, state, size, replaced ON items WHEN new.place >= 0 BEGIN
	UPDATE transfers SET
		total       = total + (new.shown AND new.state <> 'unchanged') - (old.shown AND old.state <> 'unchanged'),
		done        = done + (new.shown AND new.state = 'done') - (old.shown AND old.state = 'done'),
		skipped     = skipped + (new.state = 'skipped') - (old.state = 'skipped'),
		failed      = failed + (new.state = 'failed') - (old.state = 'failed'),
		unchanged   = unchanged + (new.state = 'unchanged') - (old.state = 'unchanged'),
		replaced    = replaced + (new.state = 'done' AND new.replaced) - (old.state = 'done' AND old.replaced),
		bytes_total = bytes_total + iif(new.state = 'unchanged', 0, new.bytes) - iif(old.state = 'unchanged', 0, old.bytes),
		bytes_done  = bytes_done + iif(new.state = 'done', new.bytes, 0) - iif(old.state = 'done', old.bytes, 0)
	WHERE n = new.transfer;
END;
`

// objectTables is for things that get another place in an object store, see docs/design/objects.md.
const objectTables = `
-- versions or copy, see wire.Way, or empty for everything else. A row with it is no doubt: a look at both places says
-- how far it is.
ALTER TABLE uploads ADD COLUMN way TEXT NOT NULL DEFAULT '';
-- copy, remove or undo, see queue.Phase.
ALTER TABLE uploads ADD COLUMN phase TEXT NOT NULL DEFAULT '';
-- As in items, because the item can be gone.
ALTER TABLE uploads ADD COLUMN kind TEXT NOT NULL DEFAULT '';
-- How many there are. NULL until somebody has counted them and seen that the new name is free.
ALTER TABLE uploads ADD COLUMN objects INTEGER;

-- As in uploads. With versions nothing is at place: that is only the name that it would have by copy.
ALTER TABLE trash ADD COLUMN way TEXT NOT NULL DEFAULT '';
-- When the rules of the bucket can delete it for good. NULL if there is none about it, and 0 if nobody may read them.
ALTER TABLE trash ADD COLUMN until INTEGER;
ALTER TABLE trash ADD COLUMN objects INTEGER;
-- The earlier versions that go with it if it is deleted for good.
ALTER TABLE trash ADD COLUMN earlier INTEGER NOT NULL DEFAULT 0;
ALTER TABLE trash ADD COLUMN earlier_bytes INTEGER NOT NULL DEFAULT 0;

-- What has to be known of each object, up to 1,000 in a part. The owner is the entry in the trash with versions, and
-- otherwise the upload.
CREATE TABLE objects (
	owner             TEXT NOT NULL,
	part              INTEGER NOT NULL,
	list              BLOB NOT NULL, -- JSON, packed with gzip
	UNIQUE (owner, part)
) STRICT;
CREATE TRIGGER uploads_gone AFTER DELETE ON uploads WHEN old.way = 'copy' BEGIN DELETE FROM objects WHERE owner = old.id; END;
CREATE TRIGGER trash_gone AFTER DELETE ON trash WHEN old.way = 'versions' BEGIN DELETE FROM objects WHERE owner = old.id; END;
`

// volumeTable has what the user has chosen, see docs/design/volumes.md. Nothing about files is in it.
const volumeTable = `
-- The folders of connections that this computer shows.
CREATE TABLE volumes (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	name              TEXT NOT NULL,
	name_key          TEXT NOT NULL UNIQUE, -- the name without case and in one Unicode form
	place             TEXT NOT NULL UNIQUE, -- without links
	ours              INTEGER NOT NULL, -- whether the engine has made the folder at the place, and removes it with the volume
	read_only         INTEGER NOT NULL,
	at_start          INTEGER NOT NULL,
	-- 1 from before the mount until after the unmount. At the start of the engine: a crash can have left something there.
	mounted           INTEGER NOT NULL DEFAULT 0,
	created_at        INTEGER NOT NULL
) STRICT;
CREATE INDEX volumes_by_connection ON volumes (connection);
`

// usesTable is for the order "last used", see docs/design/connections.md.
const usesTable = `
-- When somebody has last used a connection. Nothing depends on it.
CREATE TABLE connection_uses (
	connection TEXT PRIMARY KEY,
	used_at    INTEGER NOT NULL
) STRICT;
`

// originColumn is for transfers that something in the engine has made for somebody, see docs/design/browser.md.
const originColumn = `
-- What has made the transfer and still wants to know about it: drop:<id>. Empty for those that a client has asked for.
ALTER TABLE transfers ADD COLUMN origin TEXT NOT NULL DEFAULT '';
CREATE INDEX transfers_by_origin ON transfers (origin) WHERE origin <> '';
`

// linkTable has every link that filebridge has made, see docs/design/services.md. The address of a link is in no table: who has it has the
// file.
const linkTable = `
CREATE TABLE links (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	connection        TEXT NOT NULL,
	account           TEXT NOT NULL, -- who was signed in; empty if nobody can take the link back
	path              TEXT NOT NULL, -- where the thing is now, also in the trash
	kind              TEXT NOT NULL,
	follows           INTEGER NOT NULL, -- 1 if the link belongs to the thing, 0 if to the name, as in object stores
	ref               TEXT NOT NULL DEFAULT '', -- what the service needs to take the link back
	removable         INTEGER NOT NULL,
	ends              INTEGER, -- NULL for never
	created_at        INTEGER NOT NULL,
	-- 1 from before the request until the service has said how it has ended.
	unclear           INTEGER NOT NULL DEFAULT 1,
	-- As long as it is unclear: JSON with what was asked for, without a password, and the refs of the links that were there before.
	asked             TEXT NOT NULL DEFAULT '',
	problem           TEXT -- JSON; why the last try to take it back has not ended
) STRICT;
CREATE INDEX links_by_place ON links (connection, path);
`

// lensTables is for connections that are built on another one, see docs/design/lenses.md. Several of them can lead to one server, so the
// ids of the connections alone do not say any more what a move is and which server a step needs.
const lensTables = `
-- 1 for a move whose things go to another server, or are written with another key there: they are copied, and then the originals go to
-- the trash.
ALTER TABLE transfers ADD COLUMN apart INTEGER NOT NULL DEFAULT 0;
UPDATE transfers SET apart = 1 WHERE operation = 'move' AND NOT EXISTS (SELECT 1 FROM json_each(connections) WHERE value = target_connection);
-- JSON; the target as the user has named it, if the steps have another one, because the sources and the target meet in another connection.
-- The sources of the request are in the table sources.
ALTER TABLE transfers ADD COLUMN asked TEXT;
-- 1 if the user has said that files may go into an encrypted folder as they are, where everybody can read them who can read that folder.
ALTER TABLE transfers ADD COLUMN unencrypted INTEGER NOT NULL DEFAULT 0;
-- The connections on the way from source_connection to the server of the source, one in each line. Empty if it is that of source_connection.
-- For what a program has saved, those behind the connection of its volume, on the way to the server that gets it.
ALTER TABLE items ADD COLUMN server TEXT NOT NULL DEFAULT '';
DROP INDEX items_to_do;
CREATE INDEX items_to_do ON items (transfer, state, source_connection, server, not_before)
	WHERE state = 'scan' OR state = 'make' OR state = 'queued'; -- as before, SQLite would not use it with IN
`

// trustTable is for certificates, see docs/design/engine.md, section 6.
const trustTable = `
-- The servers whose certificate this computer has trusted without a question, each as one connection leads there. If one of them shows
-- another certificate later, the question about that says so. Without a row, it is the usual question about a server at home.
CREATE TABLE trusted_servers (
	connection TEXT NOT NULL,
	server     TEXT NOT NULL, -- the SHA-256 of host:port, because this file is not encrypted and the addresses of connections are
	key        TEXT NOT NULL, -- the SHA-256 of the public key in the last certificate, in hexadecimal digits
	PRIMARY KEY (connection, server)
) STRICT;
`

// jobTables is for comparing and syncing two folders, see docs/design/sync.md. JSON with the names of files is that of internal/compare, because
// that of internal/wire changes a name that is not UTF-8.
const jobTables = `
CREATE TABLE jobs (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	name              TEXT NOT NULL, -- empty for a comparison that nobody has saved
	name_key          TEXT NOT NULL, -- without case
	mode              TEXT NOT NULL CHECK (mode IN ('copy', 'mirror', 'both', 'merge')),
	a_connection      TEXT NOT NULL,
	a_path            TEXT NOT NULL,
	b_connection      TEXT NOT NULL,
	b_path            TEXT NOT NULL,
	options           TEXT NOT NULL, -- JSON; the rest of wire.NewJob
	-- JSON; the user name and the disks that the job knows at each side, see "The brakes". NULL as long as there is no line.
	a_is              TEXT,
	b_is              TEXT,
	seen              INTEGER NOT NULL DEFAULT 0, -- 1 as soon as a person has begun a run of the job as it is now
	paused            INTEGER NOT NULL DEFAULT 0, -- only the schedule
	due_from          INTEGER, -- since when the schedule counts: the last time that was due, or the end of the last run
	-- JSON; the brakes that nobody has accepted yet. Settling adds them, and the start of a run takes away what is accepted.
	held              TEXT NOT NULL DEFAULT '[]',
	age               INTEGER NOT NULL DEFAULT 0, -- in seconds, see "Old versions"
	counted_at        INTEGER, -- when age has last grown
	created_at        INTEGER NOT NULL
) STRICT;
CREATE UNIQUE INDEX jobs_by_name ON jobs (name_key) WHERE name_key <> '';

-- What both sides had when an entry was last known to be the same. One row for each folder, whatever is in it.
CREATE TABLE memory (
	job               INTEGER NOT NULL,
	folder            TEXT NOT NULL, -- the key of its path
	files             INTEGER NOT NULL, -- in it, not below
	lines             BLOB NOT NULL, -- JSON, packed with gzip: a list of compare.Line. Their keys are made anew, because JSON would change them
	PRIMARY KEY (job, folder)
) STRICT, WITHOUT ROWID;

CREATE TABLE runs (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	job               INTEGER NOT NULL,
	started_by        TEXT NOT NULL CHECK (started_by IN ('person', 'schedule', 'change', 'script', 'undo')),
	stage             TEXT NOT NULL, -- looking, settling, reading, ready, working, closing or ended
	starts            INTEGER NOT NULL DEFAULT 0, -- of settling, as in items
	paused            INTEGER NOT NULL DEFAULT 0,
	result            TEXT NOT NULL DEFAULT '', -- as in wire.Run
	reason            TEXT, -- JSON
	job_as            TEXT NOT NULL, -- JSON; the job as it was when the run began
	waits_since       INTEGER,
	a_is              TEXT, -- as in jobs, at the look
	b_is              TEXT,
	clocks            TEXT NOT NULL DEFAULT '{}', -- JSON; compare.Clock by disk, written together with the folders that they have seen
	numbers           TEXT NOT NULL DEFAULT '{}', -- JSON; what clients see of the look and of the groups
	brakes            TEXT NOT NULL DEFAULT '[]', -- JSON; with what was answered
	notes             TEXT NOT NULL DEFAULT '[]', -- JSON
	choices           INTEGER NOT NULL DEFAULT 0, -- grows with each; it is in wire.Run.Seen
	touched_at        INTEGER NOT NULL, -- when somebody has last looked at the plan
	started_at        INTEGER NOT NULL,
	ended_at          INTEGER
) STRICT;
-- Never two runs of one job.
CREATE UNIQUE INDEX runs_open ON runs (job) WHERE stage <> 'ended';
CREATE INDEX runs_by_job ON runs (job, n);

-- Every folder that a run has found, at one side or at both. They go with the end of the run, except for those that entries need.
CREATE TABLE folders (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	run               INTEGER NOT NULL,
	-- 0 for the sides themselves. A look finds a folder after the one above it, so whoever goes up from one comes to an end.
	above             INTEGER NOT NULL CHECK (above >= 0 AND above < n),
	depth             INTEGER NOT NULL,
	path              TEXT NOT NULL, -- the key, as in memory
	a_path            TEXT, -- as the side writes it; NULL if it does not have the folder
	b_path            TEXT,
	-- to_read, read, or unread with a reason in why. Read means that all rows of its entries are there.
	state             TEXT NOT NULL,
	starts            INTEGER NOT NULL DEFAULT 0, -- as in items
	why               TEXT NOT NULL DEFAULT '',
	-- Both have the bits of compare.Inside, in its order. looked is what only the look knows: something that a rule leaves out has no row in entries.
	-- inside is all of it, also from the folders below. Settling works it out anew each time.
	looked            INTEGER NOT NULL DEFAULT 0,
	inside            INTEGER NOT NULL DEFAULT 0,
	a_print           BLOB, -- names.Print of each list, against links that lead back
	b_print           BLOB,
	a_time            TEXT, -- of the folder, as the list above it has it, for the same; as in items
	b_time            TEXT,
	files_a           INTEGER NOT NULL DEFAULT 0, -- in it, not below
	files_b           INTEGER NOT NULL DEFAULT 0,
	along_a           INTEGER NOT NULL DEFAULT 0, -- files of a system in it that are not compared, and go with it if it goes
	along_b           INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX folders_to_read ON folders (run, n) WHERE state = 'to_read';
CREATE INDEX folders_by_depth ON folders (run, depth);
CREATE INDEX folders_by_path ON folders (run, path);

-- What differs, and what became of it. A name without a difference has no row.
CREATE TABLE entries (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	run               INTEGER NOT NULL,
	folder            INTEGER NOT NULL,
	key               TEXT NOT NULL, -- compare.Pair.Key
	kind              TEXT NOT NULL,
	a                 TEXT, -- JSON; compare.Found
	b                 TEXT,
	line              TEXT, -- JSON; what the memory had
	grp               TEXT NOT NULL,
	step              TEXT NOT NULL,
	side              TEXT NOT NULL, -- the one that changes
	other             INTEGER NOT NULL DEFAULT 0, -- of a move: the row of the old name, which has the step none
	whole             INTEGER NOT NULL DEFAULT 0, -- the row of the folder that takes this one along when it is deleted as a whole
	size              INTEGER NOT NULL DEFAULT 0,
	trace             BLOB, -- compare.Trace, only for what is new or gone, or left because of its name
	choices           TEXT NOT NULL, -- JSON
	choice            TEXT NOT NULL,
	state             TEXT NOT NULL, -- open, given (a part has it), done, failed or left
	transfer          TEXT NOT NULL DEFAULT '', -- the id of the part
	result            TEXT, -- JSON; queue.Result
	noted             INTEGER NOT NULL DEFAULT 0 -- 1 once the memory has it
) STRICT;
CREATE INDEX entries_by_group ON entries (run, grp);
CREATE INDEX entries_by_folder ON entries (folder, key);
CREATE INDEX entries_by_trace ON entries (run, trace) WHERE trace IS NOT NULL;
CREATE INDEX entries_to_do ON entries (run, step, side) WHERE state = 'open';

-- A part of a run is a transfer with the origin run:<id>. Each of its items is one row in entries, and result is what queue.Result needs of a copy.
-- It is written in the transaction in which the item is done. other is the root of the other side: right before a step, somebody asks there too, so
-- each step needs both servers.
ALTER TABLE transfers ADD COLUMN other TEXT; -- JSON
ALTER TABLE items ADD COLUMN entry INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN result TEXT;

-- internal/jobs writes these four in the transaction in which it takes the result of a part.
ALTER TABLE trash ADD COLUMN job TEXT NOT NULL DEFAULT ''; -- the ids, as transfer_id
ALTER TABLE trash ADD COLUMN run TEXT NOT NULL DEFAULT '';
ALTER TABLE trash ADD COLUMN job_age INTEGER NOT NULL DEFAULT 0; -- jobs.age when it came
-- The path that the file has now, so that its old versions are found. It changes in the transaction that takes the result of a rename.
ALTER TABLE trash ADD COLUMN now_path TEXT NOT NULL DEFAULT '';
CREATE INDEX trash_by_job ON trash (job, now_path) WHERE job <> '';
CREATE INDEX trash_by_run ON trash (run) WHERE run <> '';
`

// goneColumn is for the runs of a job that are not kept, see "Limits" in docs/design/sync.md.
const goneColumn = `
ALTER TABLE jobs ADD COLUMN runs_gone INTEGER NOT NULL DEFAULT 0; -- how many of its runs are not kept any more
`

// givenUpColumn is for a run whose server never comes back, see "Crash, cancel, pause" in docs/design/sync.md.
const givenUpColumn = `
ALTER TABLE runs ADD COLUMN gives_up INTEGER NOT NULL DEFAULT 0; -- 1 if a person has said that nobody waits for an answer any more
`

// halfColumns is for copies that go on where they were, see docs/design/resume.md.
const halfColumns = `
-- JSON; queue.Half. What an unfinished copy has at the target for certain. It is written after the target has said so, and never before.
ALTER TABLE uploads ADD COLUMN half TEXT;
-- 1 if the next try goes on with it, and 2 if nobody may do that any more. 0 as long as there is nothing worth it.
ALTER TABLE uploads ADD COLUMN goes_on INTEGER NOT NULL DEFAULT 0;
`

// pauseTable is for the pause for everything, see docs/design/engine.md.
const pauseTable = `
-- There is one row at most, and none if nothing is paused.
CREATE TABLE pause (
	n                 INTEGER PRIMARY KEY CHECK (n = 1),
	since             INTEGER NOT NULL,
	until             INTEGER NOT NULL -- 0 if somebody has to end it
) STRICT;
`

// noticesTable is for what the user has chosen about notifications, see docs/design/tray.md.
const noticesTable = `
-- There is one row at most.
CREATE TABLE notices (
	n                 INTEGER PRIMARY KEY CHECK (n = 1),
	show              TEXT NOT NULL CHECK (show IN ('all', 'needs', 'off')),
	names             INTEGER NOT NULL -- 1 if they can have the names of connections and jobs
) STRICT;
`
