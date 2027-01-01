package state

// editTables is for files that are open in a program, see docs/design/browser.md, section 3. Only internal/edits writes into edits, and
// internal/changes in the one moment in which the server has got a version of one.
const editTables = `
CREATE TABLE edits (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE, -- also the name of the folder with the copy
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	stage             TEXT NOT NULL CHECK (stage IN ('fetching', 'open', 'ended')),
	read_only         INTEGER NOT NULL,
	name              TEXT NOT NULL DEFAULT '', -- of the copy, as this computer writes it. Empty until it is here
	file              TEXT NOT NULL, -- which file it is for programs in a mounted folder, see volume.Node
	base              TEXT, -- JSON; the version that a save may replace. NULL: nothing was there
	looked            TEXT, -- JSON; what the server has said before the copy was fetched
	ignore_case       INTEGER NOT NULL DEFAULT 1, -- this and the next one are as in changes
	mode              TEXT,
	encrypted         INTEGER NOT NULL DEFAULT 0, -- 1 if the server has the file only in an encrypted form
	at_server         TEXT NOT NULL DEFAULT '', -- SHA-256 of what the server has given, or has got
	taken             TEXT NOT NULL DEFAULT '', -- SHA-256 of the last save that was taken into the spool. The same is not sent twice
	version           INTEGER NOT NULL DEFAULT 0, -- the number of that in versions
	question          TEXT NOT NULL DEFAULT '', -- those that the change itself does not have, see wire.Edit
	theirs            TEXT, -- JSON; what the server has instead of the base, as somebody was shown it
	reason            TEXT, -- JSON; why it was not fetched, or no save can be taken
	opened            TEXT NOT NULL DEFAULT '', -- which start of this computer it was when a program was last opened. Empty: nobody knows
	created_at        INTEGER NOT NULL,
	saved_at          INTEGER, -- the last save that was seen
	sent_at           INTEGER, -- the last one that is at the server
	used_at           INTEGER NOT NULL,
	ended_at          INTEGER
) STRICT;
CREATE INDEX edits_by_place ON edits (connection, path);
CREATE INDEX edits_by_version ON edits (version) WHERE version <> 0;
-- The edit that has saved it, or empty. Such a change never gets another name because of a conflict: a person is asked.
ALTER TABLE changes ADD COLUMN edit TEXT NOT NULL DEFAULT '';
CREATE INDEX changes_by_edit ON changes (edit) WHERE edit <> '';
`
