package state

// migrations bring the database from version i to version i+1. A released one is never
// changed; a change of the tables is a new one at the end.
var migrations = []string{queueTables}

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
