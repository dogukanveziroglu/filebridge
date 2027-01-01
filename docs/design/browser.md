# Finding, opening and dropping files

This belongs to `engine.md`: sections 7 (API, lists), 8 (queue, trash, replacing) and 11 (risks), and to the rows T6, T7, T9 to T11, T14, T17 to T19, T22 to T26, T30, T32, T69 to T73, T119, T130 and section 2.5 of `docs/coverage.md`. Built are slices 1 to 5 of section 7. *Tried* means that a program of ours has shown it, *read* that it is in a source or a manual. What nobody has checked is called open.

**The rules:**
1. A file at a server is only replaced by a save if it is still the one that was opened. Otherwise nothing happens, and a person chooses.
2. What a program has saved is at the server, or the page says that it is not and why. The copy here is deleted only when the server has the same.
3. A search or a size that is not whole says so, with the number of folders that could not be read.
4. No file is started as a program. Its name, its first bytes and its type decide whether it is opened, and at most between the usual program and the text editor.
5. Everything that changes a server goes through the queue: its proofs, its trash, its waiting and its crashes are those of every copy. The one exception is an empty new file, like a new folder.

## 1. What a person sees

The field "Filter" can also search all folders below, and shows what it finds while it goes on. "Work out the size" says how much a folder holds. Files and folders can be dragged from the desktop into a pane, or chosen with "Upload…". "Edit" opens a file in the usual program of this computer, and each save goes to the server by itself. If somebody else has changed the file meanwhile, filebridge asks which version stays, and the other one is not lost. "Preview" shows a picture or a text in the page, and "Details" everything that is known about a file, or two files side by side. "New file", "Duplicate", cut, copy and paste are in the menu and on the usual keys. The list of a folder can be copied as text. "Recent files" says what has happened to single files, with a click to the folder of each. If something has failed or waits for a person, the system shows a message, also when the page is in the background.

## 2. The rows

Cost: S is up to 300 lines, M up to 1,500, L more, with tests. The number is that of the slice in section 7.

| Row | | Cost | Why, and what it needs |
|---|---|---|---|
| T9, T119 new empty file, `touch` | 1 | S | every week; the last part of both rows |
| T10 duplicate; cut, copy, paste | 1 | S | every day. The queue can do it: a copy into its own folder becomes `name (2)` (*tried*) |
| T11 ask before a move | 1 | S | only for a move with the mouse. *Left out:* a pattern for duplicates; everything else in filebridge knows only `name (2)` |
| T24 list as text | 1 | S | names, paths, or a table for a spreadsheet. *Left out:* print and PDF; paste the table into any program |
| T26 folders that open while dragging; T32 very large folders | 1 | S | the first is needed as soon as files come from the desktop. For the second, nobody knows the number before the list, so the page has "Stop" in place of a question |
| T6 search below, T18 size of a folder | 2, 8 | M | every week; both are the same walk |
| T25 from the desktop into a pane | 3 | M | for many the first thing that they try. *Later:* out of a pane; only Chromium can do it, and the other pane shows this computer |
| T69, T70, T72, T73 edit in a local program | 4a to 4d | L | the reason why many use Cyberduck |
| T30 what a double-click does; start in a folder | 4d, 1 | S | the first has a choice only with "Edit"; the second is `filebridge ui ID:PATH` |
| T130 details | 5 | M | the permissions, headers and versions of `services.md` are parts of it |
| T19 preview | 5 | M | pictures and text; for all else there is "Edit" and "Open to read" |
| M71, M72 recent files; M68 a light for each connection; M70 one place for all that runs; M74, M76 messages of the system | 6 | M | searches, edits and drops join the page Transfers. `sync.md` wants the messages too, for jobs that need somebody |
| T71 another editor; T14 symbolic link | 7 | M, S | the usual program is right for most; few need links, but over SFTP and here they are cheap. On a Mac, web pages need T71 |
| T23 pack and unpack at the server | later | M | SSH only, and filebridge runs no commands at a server so far |
| T7 index of the service | later | M each | five services, five ways, and in rclone only `query` of `drive` (*read*). First a real account has to show that the walk is too slow |
| M67 icon in the bar; M69 what waits in a mounted folder; M75 locked by somebody else | later | | with the apps of the platforms; with part 2 of `volumes.md`; with locks |
| T17 badges; T22 send a command; M73 program that has changed a file | left out | | rclone gives no rights in lists, and one request for each folder costs too much (Details show them); a terminal does it better (M38), and `SITE` commands of FTP are for administrators; Windows only |

## 3. The rules for each thing

### Small things
- **A new file is empty and never replaces anything.** Nobody can see it half-written, so it goes directly to its name where the server can refuse a name in use: `O_EXCL` on this computer and over SFTP (*tried* with OpenSSH; a server that does not know this opens the old file, and nothing is written into it, and a look before that finds a link to nowhere), and in S3 the request of a new folder, with the storage class of the connection. The options of the connection that lock each upload are left out, because there is nothing in the file to protect; the rule of a bucket that locks everything new counts here too. Two calls of this engine for the same name wait for each other, because in S3 a file and a folder have two keys, and other stores refuse nothing. Everywhere else it goes the way of an `Upload` and a `Commit`, without a row in the queue; a crash between the two can leave an empty `fb-….partial`. There, and in object stores that know no condition, the look before has to do: over FTP and in such a store, what somebody else makes under the name in the moment after it is lost, as with every copy ([engine.md](engine.md), "Accepted risks"). Before that the engine reads the list of the folder, because behind a wrapper such as `crypt` nobody can ask for a folder with the name, and some servers ignore case. In an object store it also looks at the folders above that one: below a file, their list is only empty. In S3 two short questions do that. After a lost answer the engine looks: an empty file that was not there before is the new one. Like a new folder, it has one minute. At a place where a program has saved something that was not sent yet, both are `in_use`, or that would get another name. Only the folder in which it belongs can be made.
- **Duplicate** is a copy into the folder where the original is, with `keep_both`. A copy of something into the folder where it is already can only be a second one, whatever is chosen for names that exist: the page sends `keep_both` for it, because the queue leaves out a file that is its own target (`engine.md`). For others that are copied with it, the choice counts. **Cut, copy, paste** (Ctrl+X, C, V): this tab remembers the rows, and writes their names as text into the clipboard of the system (in the event `copy`). They count only as long as the clipboard has this text, so what was copied last wins. Beside the text there is an id that only this page reads, because another tab can have copied a file of the same name from another folder. Paste is a transfer from their folder to the open one, and the menu says "Paste 3 files". A key that is held down pastes once. The middle button of the mouse, with which browsers on Linux paste too, does nothing: it would move what was cut without a question (*tried* with Chromium). A page cannot read the clipboard for its menu without asking for a permission, so the menu pastes what it names. After "Cut" the rows are only grey until the paste or Escape, wherever a pane shows them. If the user has marked text, Ctrl+C copies the text.
- **Files in the clipboard of the system** take the way of a drop, but the page asks first: "Upload “salaries.xlsx” to web/public?" They can be hours old, and the folder can be a web site. The question comes when the folder was read, and the next key can be meant for the list. So the focus begins at "Cancel".
- **A drop from the other pane** copies, as today, and never replaces files. With Shift it moves (it has to be pressed after the drag has begun, because Chromium and WebKit begin none while it is held, *tried*), and asks each time: "Move 3 files to “photos”?" with "Move", "Copy" and "Cancel". If something is held over a folder for 800 ms, the pane opens it, and goes back if the drag ends outside. In the new folder the pointer has to move first, so that nobody who holds still ends up at the bottom of a tree. On the folder where all of it is already, a drop does nothing, and does not go into the one around it either.
- **The list as text** is what the pane shows, or the selected rows, in its order. Names and paths are written as in the pane, so a line break in one makes no second line. In the table, a name with a tab, a quote or a line break is quoted, and one that begins with `=`, `+`, `-` or `@`, also after a blank, gets an apostrophe in front, because a spreadsheet would work it out. The size of a folder is in it if somebody has worked that out and nothing is missing.
- **A slow list.** After four seconds the page says for how long it has waited, as today, and has "Stop", which goes to the folder that the pane has shown before, also after "Back". For the number of names so far it needs `News` from `sync.md`.

### Search and size
Both are a **walk**: the engine reads every folder below, the near ones first. It lives in memory only, and a crash ends it.
- *What is found:* names, not content. Without `*` and `?`, a name that has the text anywhere in it; with them, the whole name has to fit. Case, Unicode forms and marks on letters do not matter: "calisma" finds "Çalışma" (`keyOf` in `internal/walk/folder.go`). The filter of a folder has the same rule, also for `*` and `?`, and one table tests both (`match.cases.json`). More filters: files or folders, larger or smaller than, changed after or before. A file of which the filter cannot be answered, because the server shows no time, is not shown, but counted (`Unknown`).
- *At the same time* there are as many lists as `Files.Room` says for a connection, all walks together: four, or two over FTP. At most four walks work at a time. *A server that is slow or away.* Every list goes through `Gates.Ask`, so a wrong password is sent once. A list can take longer than the 30 seconds of `Ask`; it goes on (`Unhurried`), as for a volume, and the walk takes the next folder meanwhile. (Later `Reach` of `sync.md` takes the place of `Ask`.) A folder that has no answer after two and a half minutes counts as not read, and one on a dead disk of this computer after 30 seconds. If the computer has slept meanwhile, the connection of the list was dead and not the folder, so it is asked for once more. If the gate shuts, the walk waits, says why, and goes on where it was. After ten minutes it ends, with what it has.
- *A refusal* (`AboutServer`) is about the server or about the folder, so the walk asks for the root right after it. If the user has changed the password since that call began, the folder goes through the gate once more instead, or each of these questions would send the new one.
  - If the root is refused too, as by an FTP server without a free connection, that does not count against the folder. For a minute there are only as many lists as the server has taken. If it takes not even one, because a copy has all connections, the walk waits as behind a gate, and asks again every five seconds.
  - If the root has an answer, it is about the folder, as with one in Nextcloud that shows another server. Then the folder waits for five seconds and until all others are read. After three times it counts as not read.
  - In a connection that joins others, the root is that of the part. Each part has a queue of its own, so one that takes not even one list does not hold up the others, and the walk waits only for that one.
- *Two walks at one server:* the one with fewer lists on their way comes first, and then the one that has waited longer.
- *The connection leads to other files meanwhile,* or one that it needs does, such as a server on the way (`Files.Follow`): the walk looks at that after each list and ends with `changed`, because no result may mix two places. It does not hold up the change. A new password lets it go on, and so does the same address in another way of writing, or what rclone finds out by itself and saves, such as the drive of the user.
- *What is not read* is counted, and the first 100 are named with the reason: "3 folders could not be read, so there can be more." A list with `complete: false` counts too, except over FTP and HTTP, where no list is ever proven; there one sentence says so for the whole walk.
- *Left out:* every trash and unfinished copy of ours (`internal/names`), the places of the engine and folders that show a volume (`ownFiles` refuses both), what is not encrypted in an encrypted folder (`foreign`, no path leads to it), and on this computer the file systems of the kernel, such as `/proc`, by the table of mounts. A search in the folder of a mounted server asks the server, and its hits have the paths of this computer, so what cannot be done in that folder is refused for them too.
- *Folders that look like one above them* (`names.LeadsBack`): a link that leads back, or a copy of a folder in itself and an unpacked `backup/backup/backup/backup`, which look the same in a list. So the server is asked whether the two are one folder (`Files.IsSame`, `Backend.IsSameFolder`). If they are, it is left out without a word, because the walk has all of it above. If they are not, it is read. Where nobody knows, it is left out and counts as not read, with the reason: it can be a copy with more in it, so `find` and `size` end with 1 as after every other folder that is missing. After five such folders in each other, that is so for the next one too, because a disk behind a server can follow links by itself.
  - *This computer:* the number of the folder on its disk. *SFTP:* the links on the way, and where a path ends after all of them, as OpenSSH says it. A link to a copy somewhere else is read then. *SMB:* the number that Windows and Samba have for each file, asked for with one open for each of the two, and for the upper one again: some servers make up a new one each time. 0 and -1 (ReFS) are no numbers. Each disk has its own, so the same number only counts with the same times, or a disk that is mounted in the share could look like the share itself. *FTP:* `unique` of the folder itself (`type=cdir`) in `MLSD`, as ProFTPD and Pure-FTPd have it.
  - *Nobody knows:* vsftpd, WebDAV, web pages, and the services that show times of folders.
  - *Before:* all of them were left out without a word, also on this computer, and a size said that it was all.
- *A size* adds up files. A place that is named in another one counts once. If the walk does not come by there, as with a link, a trash or a missing name, it is read by itself at the end. A file without a size, such as a document of Google, is counted by itself, and then the sum is "at least". Links on servers look like what they lead to, so a file can count twice. On this computer it is the size of the content, not the room on the disk.
- *Object stores.* Each folder is a request that can cost money. So after 10,000 requests a walk there asks once: "This has sent 10,000 requests, and the service may charge for them. Go on?" `find` and `size` ask that at a terminal; `--yes` answers it, and without a terminal they stop and end with 1. From slice 8, S3 gives everything below a name in one long list, 1,000 names for each request (`Files.Tree` of `sync.md`). The question stays, because a large bucket still needs many.
- *The end.* The engine keeps at most 10,000 hits that no client has fetched; then the walk waits. A page of hits stays until the next one is asked for. The web page stops after 10,000 hits and says so; `find` goes on to the end. A walk that nobody has asked about for five minutes is forgotten. *Hits are rows* like all others: they can be opened, copied, moved and deleted, from many folders at once. Of a folder and something in it, only the folder is sent, and sums count that once (`withoutNested`). What has changed since is caught by the queue (`changed`), because a row is sent with what was shown of it.
- *After a transfer* nobody reads the folders of the hits again. What it has taken away stays as a grey row, "moved", "deleted" or "perhaps deleted", and nobody can choose it any more. After "Put back" it is a normal hit.
- *What needs one folder* is missing among the hits, because nobody sees which one is meant: a new file or folder, a new name, and a drop next to the rows. Ctrl+V says so, and what was cut stays cut. A drop on a folder among them goes there, and "Copy to …" in the other pane goes into the folder that was searched, whose name is on the button.
- *What each row can do in its own folder* works as there: "Share…", and "Duplicate", which puts each second copy beside its original. Every folder has a transfer of its own for that, so at most 100 of them are possible at once. A copy into the folder where one of the hits is gives that one a second copy. A move does nothing then, and names it. As text, a table of hits has a column with the folders.
- *The search goes on* while a drag looks into a folder that it has found, and stops if something is dropped there. So do the sizes that somebody wants to know. If the folder that the connection shows first goes away meanwhile, the hits stay, and only "Back to the folder" leads to where the connection begins.

### Files from the desktop
A page gets the content of what is dropped on it, and never its path (*tried* with Chromium). So the browser hands the bytes to the engine, the engine puts them into a folder of its own, a **drop**, and then the queue copies from there. The queue has to read a file twice and after a restart. The button "Upload…" does the same for people without a mouse and for a browser on another computer.

1. The page goes through the entries. A list of a dropped folder comes in parts of 100, and ends with an empty one (*tried*); who reads only once loses the rest. If names of what lies directly in the drop are in use in the target folder, the page asks before anything is sent: "3 of 14 names are in use here." with "Keep both", "Replace (the old ones go to the trash)" and "Skip". "Replace" follows the rules of `engine.md`, also inside of folders, and is missing for object stores. For other places the page does not know whether files can be replaced, and the transfer names what could not. The list of the folder is read anew before the question, and names that differ only in case or in the Unicode form count as the same.
2. `POST /v1/drops` with the target, the rule, the number and the bytes. The target is refused here for whatever the transfer would be refused at the end. The engine asks its disk: there has to be room for all of it, for what other drops have announced, and 1 GiB more, else `no_room` with these numbers. If the target is on the same disk, the files need their room twice until the copy has ended. So the engine also counts what the copies of drops that were sent have still to write, also while they are paused. After its start it does that only for “This computer”, because to look at another connection can ask the user for a password. What has no bytes always finds room. A disk that says no size, such as one in memory without a limit, is not asked. If the disk gets full later, a piece is `no_room`, and the same piece can be sent again.
3. Each file in pieces of 4 MiB, one after the other (70 MiB in a second; with 1 MiB half of that, *tried*). A piece says where it begins; one that comes twice is written once more at the same place, one with a gap is `changed`. A lost answer costs one piece. *Two files with one name* can come from a search, without their folders (*tried*). So each file has a number, and a piece for a name that another number has, also in another case, is `exists`. The page then sends it as `report (2).pdf` and says so. It takes a number that no name at the target has, or "Replace" would also take something away that the question has not named. With "Skip", the second file with a name that is in use is left out and named. So is, with "Replace" and "Skip", every second file in a folder that is there already: the page knows only what lies directly in the target. A file gets its time with its last piece and is flushed to the disk, or half a file could look like a whole one after a failure of the power.
4. `send` says how many files the page has handed over; if the engine has another number, it is `changed`. With the same number, what is only half there is a file that the page has given up, and it is deleted. Then the engine makes the transfer: a normal copy with the rule that was chosen, whose sources are what is directly in the drop. A second `send` after a lost answer gives the same transfer. If the queue gives no answer, nobody deletes anything until it does.
5. The folder goes when the transfer has ended and every file is `done`, `skipped` or `unchanged`, or when it is cancelled or removed from the list. If something has failed, only that stays, for "Try again" (`Left` in `internal/queue/origin.go`).
- *Changed meanwhile:* the browser refuses to read a file that was changed after the drop (`NotReadableError`, *tried*). It is left out and named. *Links* in a dropped folder are left out by the browser without a word (*tried*). A folder that was chosen with "Upload…" lacks its empty folders too (*tried*). So a message and the line of the copy say: "A browser leaves out links, and with “Upload” also empty folders. To copy a folder exactly, open it in a pane." What is known to be missing is in a message that stays until somebody closes it, because the line goes with the next copy. The other screens show that message too: the transfer has no word about it, and the page can be closed there.
- *What waits:* the page sends a piece again if its answer was lost or the disk is full, and `send` too if the disk has no room for the transfer in the database, or while another transfer still has the names at the target. It says why, and waits five seconds at most before the next try, so the engine does not forget the drop. After an error the next piece has half the size, down to 64 KiB, because a slow line has only a minute for it. The same holds for a disk that does not give a piece to the page in a minute and a half. If somebody cancels when the drop was sent already, the page cancels the transfer.
- *The connection of the target* can be led to another server meanwhile. Until `send`, the files count as a transfer there, so whoever changes it is asked whether the same files are at the new place. And nobody can delete it, also not with `force`: 409 `in_use` with `details.uses`. Before the first request, while the page reads and asks, nobody is asked, so the page looks itself: if the connection leads somewhere else than at the drop, or than when somebody has begun to choose the files, nothing is copied.
- *The page is closed or loaded again* before `send`: the browser asks first (`beforeunload`), from the moment of the drop on. The drop is forgotten after ten minutes without a piece, and at the next start of the engine.
- *Kept:* names, folders, also empty ones, and the time of files. *Lost:* permissions, owners, extended attributes. *Names* pass `CheckPath`, ours are refused (`isReserved`), and the files are made through `os.Root`, so none leaves the folder. *Most:* 100,000 files in one drop; for more, the message names the pane.
- *Where:* `.incoming/<id>` beside the folders of the volumes (`volumesFolder`), because `ownFiles` refuses the folders of the engine as a source. Mode 0700. With `--home` or `FILEBRIDGE_HOME`, this folder and `Open files` are in that home, or a second engine would delete the drops of the first as leftovers. The volumes stay in `~/filebridge`. With other settings, such as `XDG_STATE_HOME`, two engines still share this folder. So each id begins with a hash of the folder with the database, without links in its path, and an engine only touches its own. The home folder can have two paths as well, so what stays for another try is found by its path in the drop. No volume can be in this folder. If one was put around it, there are no drops, because the engine would wait for itself. Nor are there new ones while an encrypted folder is around it, because the files wait as they are.

### Files that are open in a program
An **edit** is one file of a server, its copy on this computer, and what the server had when the copy was made (its **base**). "Edit" on the same file again opens the same copy. **Only the program writes into a copy, never filebridge.** Where another version is needed, the edit ends, and a new one begins in a folder of its own: after "Use theirs", "Get the last version back" and "Open it again", and at "Edit" if the server has a newer version and nothing was saved here. If a program still holds the old copy then, "Edit" says so (`in_use`) and opens nothing. So a window with the old version never replaces the new one without a question.

**An edit is a volume with one file, and needs no driver.** What a program has saved goes into the spool and is a **change**, as if it had written it in a mounted folder ([volumes.md](volumes.md), section 11). So the base with its hash, the proof, the trash, outages, crashes, many saves, the permissions, `in_use` for whoever works at the same place, and a connection that cannot go as long as a save is only here are those of the volumes, and a mounted folder shows the save at once. Only two things are an edit's own: `internal/edits` finds out that a program has saved, and a change with an edit (`changes.Change.Edit`) never gets the name of a conflict by itself. It has `failed` with `changed`, and a person is asked. *Rejected:* a rule `replace_seen` of the queue and parts as those of `sync.md`, as this paper had it before the volumes could write. `changes.Base` is that rule already, and a second one would have needed all the crashes of the first one once more.

**Opening.** First the engine asks whether the name is a symbolic link, as `sites-enabled/shop.conf` is on most web servers: nothing ever takes the place of one. Over SFTP the edit is about the file to which it leads, also over several links, if that is inside of the connection (`behindLinks` in `internal/engine/edits.go`). Otherwise it is `cannot_write`: "This is a link to another file. Open that one." Over WebDAV nobody can tell, see section 8.

Then the engine asks for the file with `Look` and writes the answer down; a list will not do, because over FTP it has only minutes. Then the queue copies the file, as a copy with the origin `edit:<id>` that no list shows, and the engine asks again. If that is another answer, all of this begins once more, five times at most. What a person has to answer first, such as about the key of the server, is the answer to the request itself. A copy to read takes what has come: a log can grow all the time. Then the program starts. If the copy has taken more than two minutes, it does not, because nobody expects a window by then.
- *The copy* has its name in the folder `Open files/<id>/` beside the folders of the volumes. It must not be a hidden place: programs from a snap see only names without a dot in the home folder (*read*). Mode 0600, so nothing can be started from it; the folder 0700. The id begins with a hash of the state folder, because several engines can have one home folder.
- *Larger than 100 MB:* the page asks first: "It is fetched as a whole, and each save sends all of it again." 2 GB were fetched in 4 seconds and sent in 8, from one disk to the same one, with 134 MB of memory (*tried*).
- *A connection that cannot replace files* (object stores so far, `union` and others, vaults of Cryptomator, and documents of a service that have no size) is told by the same question as for programs in a mounted folder (`MayWrite`) before anything is fetched: `cannot_write`. The page then offers "Open to read".
- *A copy to read* has the mode 0400. Programs that save by renaming can change it all the same (*tried*). So the engine looks at it too, and a change is a question (`read_only`). "Edit" makes a copy of its own. On macOS a copy to read gets the mark `com.apple.quarantine`, and on Windows a `Zone.Identifier`, as a download of a browser does, so the system or Office warns.
- *A file of this computer* is opened where it is, without any of this. *From an encrypted folder:* as long as it is open, its line says that a copy which can be read is on this computer.

**Which program.** The usual one of the system for this kind of file. But files that are a text and that programs run or show (`html`, `svg`, `js`, `php`, `py`, `sh`, `desktop`, `command`, `bat`, `ps1` and others, the list `texts` in `internal/desktop/kind.go`) go to the text editor: the usual program of an HTML file is the browser (*tried*). **A program is not opened:** `cannot_open`, "“setup.exe” is a program, or leads to one, and filebridge starts none." One of these is enough:
- the ending is on a reviewed list (`programs` in the same file), also behind blanks and dots at the end of the name. On Windows, `AssocIsDangerous` is asked too;
- the first bytes are those of a program for Windows, Linux or macOS, of Java, or of a link of Windows, or the file has no ending and is no text;
- on Linux, `xdg-mime query filetype` names the type of a program, because `xdg-open` goes by it: a Windows program called `setup` has one (*tried*), and Wine starts it, also with the mode 0600 (*read*).

The name is looked at before anything is fetched, and the rest when the copy is here. The right to be started counts for nothing: on disks with exFAT or NTFS every file has it (*read*). What begins with `#!`, and an entry for a desktop under any name, goes to the text editor. A name is always one argument of a program, and no shell ever reads it.
- *On a Mac,* `open -t` is TextEdit if the user has chosen nothing else. It shows a web page as formatted text, and writes all of it anew when it saves (*read*). So `html`, `htm`, `xhtml` and `svg` are `cannot_open` there until slice 7, and the text names `filebridge edit`.
- `internal/desktop` has `Open` and `Show`: `/usr/bin/open`, `open -t` and `open -R` on macOS; `ShellExecute`, `notepad.exe` and the Explorer on Windows; on Linux `xdg-open`, and for text the program that `xdg-mime query default text/plain` names, by the line `Exec` of its entry, without a shell. If that needs a terminal, as vim does, nothing is opened, and never the usual program instead. No client sends a program or a command line.
- *The program outlives the engine.* When the systemd unit of the engine stops, as for an update, everything in it is ended, also a process with a session of its own, and what was not saved is lost. So if systemd has started the engine, it starts the program with `systemd-run --user --scope`, in a unit of its own, with `--expand-environment=no`: version 259 puts the values of variables into a name such as `${HOME}.txt` otherwise (*tried*). Where that does not work, `Setsid` has to do.
- *Which desktop.* An engine that was started by a service has none, and `xdg-open` then tries browsers for the terminal (*tried*). So `filebridge ui` sends the names of its display along with its request for a ticket (a fixed list of variables, such as `WAYLAND_DISPLAY`), and only sessions from such a ticket can open programs. A session over SSH reads: "filebridge runs on another computer than the one in front of you, or has no desktop here, so it cannot open a program." The commands open files themselves.

**Watching.** Once a second the engine looks at size, both times and number (inode) of the copy; every ten seconds if nothing was saved for an hour. *Rejected:* events of the system, which get lost and differ on each platform.
- Some programs save under another name and rename the file (`sed -i`). Others empty it for a moment and write it again (`vim`, Python). A save counts when the file looks the same for two seconds. If a program still has it open for writing, the wait is ten seconds. A pause of four seconds in the middle of a write used to send the first half (*tried*).
- Linux grants a read lease (`F_SETLEASE`) only if nobody writes. Windows refuses a conflicting open. On a Mac, the engine checks the device and inode of files open for writing by programs of the current user, including the engine itself. It uses the same bounded `proc_info` calls as mounted folders. If a program does not answer, such as one with a file at another server that is silent, a save waits for the same ten seconds, and the end is described below. The system can hide protected programs. An editor that pauses longer than the wait can still send an incomplete save before the next one.
- *Then the engine takes a snapshot* into the spool, with its SHA-256, and looks at the copy again. If it has changed, the snapshot is thrown away. The queue only ever reads the snapshot. So no mix is sent.
- *Nothing is sent* if the content is that of the last save, or of the server (T70), and nothing happens there if the copy is missing for more than ten seconds. If it is suddenly empty, as after a full disk or a crash of the program, a person is asked. Both questions (`missing`, `empty`) go by themselves when the file has content again, and an answer that comes at the same moment is `changed` and deletes nothing. As long as a save is on its way or was refused, that is what the edit says, and `missing` comes after it: the spool has the save. If a change was only in the copy, as in one to read, `missing` takes the place of its question: nobody has the change any more, and every other answer would need the copy. If that comes back, its content is compared with what the server has, and the question is back too (`TestEditWhoseChangeIsGone`).
- *Many saves:* as long as a program does not rest for two seconds, nothing is sent, and of several that wait only the newest goes. Of 400 saves in 8 seconds, at most ten were sent (*tried*). Other files in the folder, such as `.swp` or a "save as", are not sent.
- *From the moment in which a program has written* until somebody knows whether anything is new, the edit says `saved` and not `open`: nobody may read that all of it is at the server.

**Sending** is that of every change. As soon as the server has a version, the transaction that says so also writes it into the edit (`tellsEdit`), by the number of the version. So after a crash nobody reads that a save is not there, or that it is.
- *A program in a mounted folder* that saves the same file counts for an edit as somebody else, although both are of this computer: the copy does not show what it has saved. If it goes on with a save of the edit that still waits, that is its own change from then on, and the edit asks.
- *If people rename or delete the file on the screens,* the next save asks (`gone`). If a program renames it in a mounted folder, the edit goes along.
- *The disk of this computer is full:* the save stays in the copy, the edit says so, and it is tried again every ten seconds.

| The engine ends | The next one finds | and does |
|---|---|---|
| while the file is fetched | an edit with a transfer, or without one yet | waits for its end, or begins anew, and opens no program |
| after somebody has given up a fetch | the folder, with what was half there | deletes it |
| after a save, or during the snapshot; or somebody saves while no engine runs | a copy whose SHA-256 is not that of the last snapshot | the same as after a save. What the spool has without a row goes |
| at any time after the transaction with the change | a change, as from a mounted folder | sends it, with the rules for that |
| after the end of an edit, before its copy is deleted | a copy with the content that is safe | deletes it |

**When a person has to choose.** The edit has a `question`, and nothing is sent until it is answered. The page shows both versions with size and time, and looks at the server again every 30 seconds. A save after the question belongs to the answer: "mine" is always the newest, and if a program is in the middle of a save, the answer waits until it rests, so that no half of a file is sent.

| `question` | Text | Buttons |
|---|---|---|
| `changed` | "“report.docx” was changed at the server while you edited it." | "Keep both" (mine becomes `report (conflict 2026-12-26 18.04).docx`, as in a mounted folder, and the edit goes on with that), "Use mine" (theirs goes to the trash of NAS), "Use theirs" (mine can be put back for 7 days, as a change that was deleted, and theirs opens), "Keep it only here…" |
| `gone` | "“report.docx” is not at its place any more. Somebody has moved or deleted it, or its disk is not there." If it is back, the save goes on by itself | "Put mine there", "Keep it only here…" |
| `empty` | "“report.docx” is empty since the last save." | "Send the empty file", "Get the last version back" |
| `missing` | "The copy on this computer is gone. The server has the last version that was sent." | "Open it again", "Stop editing" |
| `refused`: every other failure that is no outage | "“report.docx” was not sent. …" | "Try again", "Keep both", "Keep it only here…" |
| `read_only` | "You have changed a copy that was only for reading. It is not at the server." | "Send it" (as an edit, with the base of then; `cannot_write` where files cannot be replaced), "Keep it only here…" |

"Use mine" names the version that the person has seen (`seen`): if it is another one by then, the question comes again. "Keep it only here…" asks for a folder of this computer, with the one for downloads filled in. The copy goes there, never over another file, and the edit ends. If a program has emptied the copy while the save before that still waits, that save goes there: nobody else has it. In "Not sent" such a save has no buttons, because everything about it is decided here.

**The end.** "Stop editing" ends an edit, and the copy on this computer goes away. Nobody has to press it: one that is wholly at the server ends 7 days after it was last opened or saved, but only if this computer has been started again since the program was opened. Before that a window can still be open, and nobody can see it: `nano` does not hold the file (*tried*). Windows has no name for its starts, so none ends by itself there. If a save is not at the server: 409 `changed`, and the page offers "Keep it only here". If a program has the copy open for writing, as LibreOffice has it all the time: `in_use`, "Close it there first", or what it saves next would go into a file without a name. On Windows that is also so for a program that only shows the file, if it lets nobody delete it. On a Mac nobody can look into a program that does not answer, which can be so for days, and mostly it has nothing to do with the file. So that one holds up nothing: the edit ends, and the copy stays until every program has answered. If it was open there after all, the next save is found, see below (`TestEditBesideAProgramThatDoesNotAnswer`). Linux and Windows ask about the file and not the programs. If the copy cannot be deleted all the same, the answer has it in `copy`, the words say so, and it is tried again every minute. The copy is only deleted if its SHA-256 is the one that the server has given or got. Before that is read, it gets a name that no program knows: what a program saves at the same moment is another file then, and stays. If both have to stay, the first one gets the name of a conflict and is in `stays` and `left`, because a program that had it open can still save into it. As long as a program can still write to the copy, or does not answer, nothing happens to it, and it is only read again when it looks different. The folder of the edit goes with the last thing in it. Other files, such as a "save as", stay, and the message names them. Where nobody is there to read one, as when an edit ends by itself or a newer version takes its place, `GET /v1/edits` still has them in `left`, and `filebridge edits` names them. A copy that nobody could delete is in that list too. If it is from a vault, locking that says so, and goes on only with `anyway`. So it does if the copy is from an encrypted place whose connection was deleted since, such as an alias: nobody knows then which vault it is from.

**A save after the end.** Many programs then say that the folder is gone, but Visual Studio Code makes it again without a word (*read*). So the row of an ended edit stays for 30 days, and longer while its folder is there. Once a minute the engine looks at its place. If a file is there again, the edit is back, with its old base: if the server has a newer version, it asks.

**A folder in `Open files` that no row names,** as after a lost database, is never deleted. The list of edits names it. What waited to be sent is a normal change then, and can get the name of a conflict.

**On the command line** `filebridge edit` starts `$VISUAL` or `$EDITOR` in this terminal, waits for its end, sends, and ends the edit. If the file was open before, its edit goes on, because another program can have the same copy in a window. If a program still holds the copy, the command says so and waits. If nothing was changed and the editor has ended within three seconds, it can be a program whose window goes on by itself: "Nothing was changed. If the file is still open in a window, save it there. Press Enter when you are done." Each question can be answered there, and after "theirs" the editor opens the version of the server. Without a terminal the edit stays, and the command names `filebridge edits stop ID`. "Mine" over a version of somebody else needs `--seen` with the short name of that version, which the list has: between the list and the answer there can be another one.

### Details and preview
**The rule:** a file at a server is written by somebody else. Nothing in it ever acts as a part of the page, and looking at it changes nothing, neither at the server nor here. (A disk can note when a file was read last, as it does for every program. The details show that time.) The owner has agreed to pictures and texts of a server on the page, by exactly the rules below.

- **Who decides is the engine,** by the bytes and never by the name or by what the server says (`internal/preview`). A page gets one of three things: a *picture* (PNG, JPEG, GIF, WebP, up to 20 MiB), the beginning of a *text*, or *nothing* with a sentence that says what the file is. HTML, SVG and everything with a script is a text. A text is valid UTF-8 without NUL, or UTF-16 with a mark at its beginning, and it always arrives in UTF-8. Other encodings look alike, so nobody guesses. PDF, sound and film say what they are: a PDF has scripts and needs a viewer that belongs to the page, and for the other two a browser wants an address that it can ask again and again.
- **The answer is good for nothing but the script that has asked for it.** It needs the token, which no address, picture, frame, form or script of another page can send, and the engine refuses other origins before that. If a browser came by it all the same: the type is `application/octet-stream` with `nosniff`, `attachment` lets it only be saved, `sandbox`, `frame-ancestors 'none'` and `Cross-Origin-Resource-Policy: same-origin` keep it out of frames and other pages, and `no-store` out of the cache. In front of the bytes is a line of JSON that describes them (`wire.Preview`), so the answer itself is no picture, no page and no script. Without the token and the check of the origin, and also without the headers, a hostile page in a real browser still got nothing (*tried* with Chromium).
- **A web session gets no more than that.** Whole files (`/content`, the command `cat`) are for programs only: whoever has got hold of a page could read every file at every server otherwise.
- **The page** writes a text as text, with signs that turn it around or that nobody can see written out. It does so in pieces of at most 4,096 signs, each in a box of its own (`inPieces`): the time for one box grows with the square of its length if a text turns around often, and 256 KiB of Hebrew and Latin letters in turn held up Chromium for 17 seconds, now for less than one (*tried*). WebKit, the engine of Safari, needed 11 seconds for 100 kB of them in such pieces, and as long again each time that the page was drawn. So a piece turns around at most 128 times, an Arabic word that has no end is cut every 64 signs (to break a line in the middle of one, WebKit works through all of it), a text is taken apart once, and each of its signs is looked up in a table and not with a regular expression, for which WebKit needs 30 µs: now it is less than a second (*tried*). What somebody copies stays the same. A name of 150 kB, which only a server can have made up, held up each browser for a second in each row, so everything but such a text is cut off after 4,096 signs, as long as a path can be. A picture is unpacked with `createImageBitmap`, with one of four types that are fixed in the page, and drawn. So it never has an address. An earlier version of this paper wanted `img-src blob:`, but such an address can be opened in a window of its own, and that belongs to the page. The policy of the page stays as it is. An animated picture stands still, and the page says so. One picture is unpacked at a time, and one that nobody looks at any more is left out: with the keys held down in a folder of large ones, Chromium needed 2.7 GB before and 0.9 GB now (*tried*).
- **A bomb** is a small file that needs a lot of memory once it is unpacked. The engine reads the size in pixels before the page gets a byte, and refuses more than 64 Mi pixels or a side of more than 32,767. A file names its size in several places, and a decoder can believe each of them (the second picture of a GIF can be larger than the GIF says itself), so the largest one counts. A JPEG that goes over the whole picture more than 100 times is refused too: 2,000 passes over 64 million pixels need 315 kB, and kept Chromium busy for six seconds (*tried*), so a file of 20 MiB would do so for many minutes. A decoder goes on behind a mark that does not exist, and behind a length that is too short, so passes behind these count too. And an animated file can have 10,000 pictures: before Chromium shows the first one, it goes through all those before it for each picture of a WebP, and 100,000 took ten seconds, 400,000 more than a minute (*tried*). For everything that was not found this way, the decoder of the browser is the last line, see section 8.
- **What it costs.** One open of the file in the version of the row (`volume.Files.Open`), and at first 256 KiB of it; in an encrypted folder 192 KiB, because only whole blocks can be opened, and the next one would need a second request. The rest is read only of a picture that can be shown, and is sent only when all of it has come from one version: else the answer is `changed`. What has no size, such as an online document, is read up to 256 KiB and shown only if that is all of it. For a version that the service has kept, only the first part is asked for too (`GlanceAt`); one in the trash of filebridge is a file like others.
- **It goes last.** One file at a time is read for each connection. If an option allows only so many connections, a preview waits as long as the steps of the transfers and the programs in mounted folders could need all of them, and it gives its connection back as soon as one of them comes, and begins once more (`volume.Guest`, `queue.Busy`). After 30 seconds it says so. Without such an option nobody knows how many a server allows, and there a preview takes one like the list of a folder. At most two whole pictures are in the memory of the engine.
- **A quick walk through a list** asks for the first file at once and then only for the one on which somebody stays for 300 ms. What is still on its way ends. A silent server is named after four seconds, with "Stop", and gives up after 30.
- **Where it is shown.** F3 opens a window, with "Previous" and "Next", also with the arrow keys. "Keep it beside the lists" puts it into a column that follows the selection of the pane with the keys, for windows from 1,000 pixels on. The column has two tabs, "Preview" and "Details". Old versions have "Preview" in their window. The space bar goes on selecting rows.
- **Details** (Alt+Enter) are one window and one command (`info`), also for the permissions and headers of `services.md`: its parts are "General", "Permissions", "Checksums" and "What the service says", so what can be changed one day stands together. They show what one request for this thing says (`rcl.Backend.Info`), and name at the end what the server does not say. What a service has noted beside a file was often written by whoever has written the file, also the names: so `info` puts "Service says" in front of each line of it, and nobody takes a "sha-256" there for one that filebridge knows. More than 200 of them are only counted. In an encrypted folder, what the server says about its own form of the file is left out, but for the permissions and the owner. For several things there are their number, the sum of the known sizes and the range of times, from the list. *Later:* two files side by side, and "Compare the content".
- *A checksum* that the service knows is shown with its type. One that a server would work out by reading the file, as over SFTP, needs the button "Work out the checksum" (SHA-256, by `queue.Files.SHA256`), with "Stop". It has no progress so far. It goes last too, so a long one can end because a copy needs the only connection.
- `filebridge cat` prints a file in pieces of 4 MiB, each one in the version of the first. A terminal gets only a text, with every control sign written out.

### Recent files, lights, messages
- **Recent files** are the last 1,000 files, or folders that went as a whole, whose item has ended as `done` or `failed`. A trigger in the database writes them. So nothing is missing after a crash, and the list stays when a transfer is removed. "Uploaded", "downloaded" and "copied" follow from which side is this computer. "Clear the list" empties it.
- **A light** has a word beside it: "In use" (a transfer, a stream or a walk), "Connected", "Not connected" (this is no fault: the next click connects), "Waiting: …" with the reason of the gate. It asks no server.
- **A message** comes for: something that needs a person (a password, a server key, a `question` of an edit, a volume that was taken away), a transfer that has ended with failures, and one that has ended well after more than a minute. Each of the three can be switched off. At most one message in ten seconds; more become one, "4 things need you in filebridge". The text has the name of the connection and numbers, and a file name only for an edit: others can read a locked screen. On Linux the engine sends it (`org.freedesktop.Notifications`), also when no page is open. Elsewhere, and if there is no such service, a page that is open does it, after the browser has asked the person once.

## 4. What there is already

| For | There is | Missing |
|---|---|---|
| duplicate, paste | `POST /v1/transfers` with the own folder as the target; `free` in `internal/queue/names.go` (*tried*, with files and folders); `clipboard.ts` and `drag.ts` in `ui/src/screens/files`. `requestsFor` there puts hits from many folders into requests | files from the clipboard of the system, which need the drops of slice 3 |
| new file | `NewFile` in `internal/engine/folder.go` and `internal/rcl/transfer/newfile.go`; the route, `touch` and the screens | |
| walk | `internal/walk`, `internal/engine/walks.go`; the routes, `find`, `size` and the screens (`useSearch.ts`, `folderSizes.ts`) | `digest`, if `sync.md` needs it, and `Tree`. rclone's `operations/list` with `recurse` and `ListR` are not used: they go past our checks for lost entries (`internal/rcl/lost.go`) |
| edit | `internal/edits`, `internal/changes/edits.go`, `internal/engine/edits.go`, `internal/desktop`; the routes, `edit`, `open`, `edits` and the screens (`EditLines.tsx`, `useOpenFile.tsx`, `editWords.ts`) | another program than the usual one, with slice 7 |
| details | `Info` in `internal/rcl/info.go`, `internal/rcl/transfer/info.go` and `through`; the route, `info` and the screens (`Look.tsx`, `useLook.tsx`) | two files side by side; changing anything |
| symbolic link | `Client.Symlink` of `github.com/pkg/sftp`; it refuses a name in use, also at OpenSSH (*tried*). `netstorage` has a command, no other backend (*read*) | |
| preview | `internal/preview`, `internal/engine/contents.go`, `internal/api/contents.go`; the routes, `cat` and the screens (`Look.tsx`, `preview.ts`) | "Edit" and "Open to read" beside what cannot be shown, with slice 4 |
| light, messages | `generations` in `internal/rcl/open.go`, `Service.Shut`; `github.com/godbus/dbus/v5`, linked for the vault | a function that reads the table |

## 5. The API, the commands, the screens

| Route | Result |
|---|---|
| `POST /v1/connections/{id}/files` `{path}` | 201 with the entry; 409 `exists` |
| `POST /v1/walks` `{at: [location], find, count}` | 201 with the walk; one of the last two; `digest` is `bad_request`, because a checksum has a route of its own; 409 `in_use` with 16 walks |
| `GET /v1/walks/{id}?cursor=` | the walk with one page of 500 hits; clients ask every half second while it works |
| `POST /v1/walks/{id}/go_on`, `DELETE /v1/walks/{id}` | after its question; its end, 204 |
| `POST /v1/drops` `{target, target_has, on_conflict, files, bytes}` | 201 with the drop; `on_conflict` is `keep_both`, `skip`, `replace` or `update`, and `target_has` is that of `POST /v1/transfers`; 507 `no_room` |
| `PUT /v1/drops/{id}/content?n=&path=&from=&size=&mtime=` | 204; the body is a piece, `application/octet-stream`, at most 4 MiB, 60 seconds for it. `n` is the number of the file, from 1, `size` that of all of it, and `mtime` a time as in all routes. 409 `changed` for a gap, `exists` if another `n` has this name |
| `POST /v1/drops/{id}/folders` `{path}`, `/send` `{files}`; `DELETE /v1/drops/{id}` | 204, for empty folders; 201 with the transfer, or 409 `changed` if there is another number of whole files than `files` says; those that are not whole go; 204, or 409 `in_use` with `details.transfer` if it was sent |
| `GET /v1/edits`, `/{id}`; `POST /v1/edits` `{connection, path, read_only, start}` | `{edits, strays, left, has_desktop}`, the newest first, the folders that no edit has, what programs have left beside copies that are not open any more, and whether whoever asks sits in front of a desktop on which `show` works; one; 201, also with the one that is there. With `start`, the engine opens the program when the copy is there; the commands do that themselves. 422 `cannot_write`, `cannot_open`, the second with `details.missing: ["desktop"]` if there is none |
| `POST /v1/edits/show` `{file}` | 204; shows the folder of something in `strays` or `left` in the file manager. 404 `not_found` for every other path |
| `POST /v1/edits/{id}/open` `{folder, here}` | 204; starts the program again, or shows the folder of the copy. With `here`, whoever asks opens it, and the engine only notes that it is in use. So does every `POST /v1/edits` for a file that is open already |
| `POST /v1/edits/{id}/answer` `{question, choice, seen}` | 200 with the edit, for `theirs` and `again` with the new one; `choice` is `both`, `mine` (also "Put mine there", "Send it" and "Send the empty file"), `theirs` (also "Get the last version back"), `again` or `retry`; `choices` of the edit has those that the question can have. 409 `changed` if the question is another one by now, or if `seen` is not what the server has |
| `DELETE /v1/edits/{id}?connection=&keep=` | 200 `{file, copy, stays}`; the end. `keep` is a folder of this computer: a save on its way is stopped first, the copy goes there, and `file` is its name. `copy` is the copy itself if nobody could delete it yet, and `stays` are other files beside it |
| `GET /v1/connections/{id}/info?path=&kind=`; `/checksum?path=&size=&mtime=` | everything about one thing; its SHA-256, after the whole file was read. `size` and `mtime` are those of the row, and can be left out |
| `GET /v1/connections/{id}/preview?path=&size=&mtime=`, or `?path=&version=`; `/content?path=&size=&mtime=&from=&to=` | a line of JSON (`wire.Preview`, `wire.Content`), and then the bytes of what a page may show, or for programs only of a part of the file, at most 4 MiB. 409 `changed` if it is another file than the one that was shown, `in_use` if transfers or programs need the connection all the time |
| `GET /v1/recent?cursor=`, `DELETE /v1/recent` | the newest first; empties it |
| `GET /v1/connections/lights` | a list of `{connection, light, reason}`; the page asks every two seconds while it shows them |
| `GET`, `PUT /v1/shown` | beside the two folders also `double_click`: `preview`, `details`, `edit` or `read`. Whoever leaves it out changes nothing about it. A browser would forget it |
| `POST /v1/ui/tickets` `{desktop}` | the body is new and can be left out |
| events | `edit`, `edit_removed` |

*New codes:* `no_room` (507), `cannot_open` (422). `DELETE /v1/connections/{id}` is `in_use` with `details.edits` as long as one of its files is open in a program, and with `details.changes` as long as a save is not at the server, also with `force`. A file that somebody saves after both, in an old window, asks: its connection is gone, so it can only be kept on this computer, also if it was only to read. If it is empty, the edit can just be ended too.

```
filebridge touch PATH...                         like mkdir; a name in use is an error
filebridge find ID:PATH [TEXT] [--files|--folders] [--larger 10M] [--newer 2026-12-01] [--long|--json] [--yes]
filebridge size ID:PATH... [--yes]               12.4 GB in 3,210 files and 118 folders
filebridge info PATH [--hash]                    filebridge cat PATH
filebridge edit ID:PATH                          filebridge open ID:PATH [--read]
filebridge edits [list | open ID | answer ID both|mine|theirs|again|retry [--seen VERSION] | keep ID [FOLDER] | stop ID]
filebridge recent [--clear]                      filebridge ui [PATH]
```
`find` prints each hit at once, writes to the standard error what could not be read, and ends with 1 then, so a script knows that there can be more. Without TEXT it lists everything. `cp` with the own folder as the target duplicates, and does what a drop does.

**Screens**
1. *Filter field:* as soon as it has a text, "Search all folders below" stands above the list (Shift+Enter). The pane then shows "“*.pdf” in photos: 17 found, 1,240 folders read", "Stop" and "Back to the folder". A hit has its folder in a column of its own, and "Go to its folder" in the menu. Questions, and what is missing, stand below the list: above it, they would push another row below the pointer. *A size* stands in the column of the folder until the list is read again, as "at least 12.4 GB" if something is missing.
2. *Menu of a row:* "Preview" (F3), "Edit" (F4), "Open to read", "Details" (Alt+Enter), "Duplicate" (Ctrl+D), "Cut", "Copy", "Paste 3 files", "Copy the list as" with "Names", "Paths", "Table", and for folders "Work out the size". Beside "New folder": "New file" (Shift+F7) and "Upload…".
3. *A drop:* the whole pane or the folder below the pointer has a frame, with "Copy here". Below the panes: "Handing over 214 files, 1.2 of 3.4 GB. Do not close this page yet." Then it is a normal line for a copy, "214 files from this browser to photos".
4. *Edits:* a line below the panes for each: "“report.docx” from NAS is open. The version of 18:04 is at the server", "saved at 18:04, and on its way to the server", "saved at 18:04, and not at the server yet: the server does not answer", or its question with the buttons of section 3. Those with a question come first. Buttons: "Open", "Show in folder", and a cross, "Stop editing". Below them and the lines of the last transfers, which it must not push out of sight, what is still on this computer from files that are not open any more (`left`, `strays`), each with its path, and with "Show in folder" if the engine has a desktop there. Nothing can be deleted from there, because nobody but a person can say whether it is needed. Folders that no edit has (`strays`) can hold a save, so "Not sent yet" names them too and leads here, and never says that the servers have everything while there are some or while the open files could not be read. The status bar says "1 file is open", or in red "1 save is not at the server". *Not built:* the same lines on the page Transfers.
5. *Transfers* gets a second tab, "Recent files": "Uploaded photo.jpg to NAS/photos, 18:04" with "Go to its folder".
6. *Settings:* "A double-click on a file shows a preview / shows its details / opens it in its program to edit / opens it in its program to read", in the menu at the top right. The first one is the default, until the owner has answered question 3. The Enter key does the same. With messages come the three boxes for them. Folders always open.

## 6. The contract

New packages, none of which imports rclone: `internal/walk`, `drops`, `edits`, `notices`, and `desktop` and `settings` if `transfers.md` has not made them. New files in `internal/wire` and, with a function for the routes of each as `volumeRoutes`, in `internal/api`. `ui/src/engine/types.ts` gets the types of `wire` with the same names of fields.

```go
// internal/wire. The JSON names are those of the fields, in small letters with underscores.
type NewWalk struct{ At []Location; Find *Find; Count, Digest bool } // one of the three. Digest reads the files of At to their ends, and is not built
type Find struct {
	Name            string    // "" for all
	Kind            EntryKind // file, folder or ""
	Hidden          bool      // also names with a dot in front, and what is in such folders
	Larger, Smaller *int64
	After, Before   *time.Time
}
type Walk struct {
	ID                    string
	State                 string        // working, waiting, asks, done or stopped; working also while 10,000 hits wait for the client
	Reason                *ErrorPayload // of waiting and stopped
	Folders, Files, Bytes int64
	Requests              int64     // to an object store; it asks at 10,000
	Unsized, Unknown      int64     // files without a size; entries of which nobody can say whether they fit
	Unread                int64     // folders that were not read, or not wholly
	Problems              []Problem // the first 100 of these: a Location and its Error
	IsProven              bool      // false if no list of this server can prove that it is whole
	Hits                  []Hit     // an Entry, its Connection, and for Digest its SHA256
	Next                  *string   // also while it works: the same cursor then gives more later
}
// Edit, NewEdit, EditAnswer, EndedEdit and Edits are in internal/wire/edit.go, with what each field means.
// Transfer has Origin: "edit:<id>", "drop:<id>", "run:<id>" or "", and NewTransfer too, with json:"-".
type Info struct {
	Entry
	Shown              string // the whole path as the server knows it, or with the names of an encrypted folder
	LeadsTo            string // of a link, also where lists show what it leads to
	Mode, Owner, Group string // "rw-r--r--"; a name, or a number if the server says no more; "" if nobody knows
	Created, Read      *time.Time
	Type               string
	Hashes, More       map[string]string // hashes that cost no reading; what else the service says, as it calls it
	Encrypted          bool
}
type Preview struct { // the line in front of the bytes
	Kind, Format  string // picture, text or nothing; png, jpeg, gif, webp, UTF-8, UTF-16, or what people call it
	Width, Height int64
	Moves, Whole  bool // more than one picture; false if the text goes on
	Size          *int64
	MTime         *time.Time
	Bytes         int64
	Refused       *ErrorPayload // why there is nothing to see
}
// queue.Files gets these. IsLink, Digest and Tree are those of sync.md.
	// NewFile makes an empty file and replaces nothing: ErrExists. The name must not be in the list of the folder. After a Refused
	// error nothing has happened, and after every other one the file can be there.
	NewFile(ctx context.Context, at wire.Location) (wire.Entry, error)
	// RealPath says where a link leads in the end. cannot_write: out of the real path of the root, or the server does not say it.
	RealPath(ctx context.Context, at wire.Location) (wire.Location, error)

// internal/walk
type Files interface {
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	Room(at wire.Location) volume.Room
	// and from slice 8 Tree
}
func New(f Files, g volume.Gates, skips func(at wire.Location) bool) *Service // skips: the file systems of the kernel
func (s *Service) Start(n wire.NewWalk) (wire.Walk, error)
func (s *Service) Get(id, cursor string) (wire.Walk, error)
func (s *Service) GoOn(id string) error
func (s *Service) Stop(id string)

// internal/drops. Create goes through the checks of internal/engine, as every request.
type Queue interface {
	Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error)
	// From returns the transfer with this origin, or not_found.
	From(ctx context.Context, origin string) (wire.Transfer, error)
	// Left is what a retry of the transfer with this origin would still read.
	Left(ctx context.Context, origin string) (left []wire.Location, hasEnded, isThere bool, err error)
	Subscribe(changed func(wire.Transfer), removed func(id string))
}

// internal/edits. Config has all that it needs of the others, and says what each of it is.
func Open(ctx context.Context, cfg Config) (*Service, error) // goes on with what the last engine has left
func (s *Service) Create(ctx context.Context, n wire.NewEdit, then func(wire.Edit)) (e wire.Edit, isNew bool, err error)
func (s *Service) Answer(ctx context.Context, id string, a wire.EditAnswer, then func(wire.Edit)) (wire.Edit, error)
func (s *Service) End(ctx context.Context, id string, keep *wire.Location) (wire.EndedEdit, error)

// internal/desktop
type Session map[string]string // the variables of the session of the user; nil: there is no desktop
func Open(on Session, file string) error // cannot_open: nothing was started, and the error says why
func Show(on Session, file string) error
func Booted() string // names the last start of this computer: boot_id on Linux, kern.bootsessionuuid on macOS; "": unknown, and no edit ends by itself
```

**The database,** one migration for each slice that needs one:

```sql
ALTER TABLE transfers ADD COLUMN origin TEXT NOT NULL DEFAULT '';
CREATE INDEX transfers_by_origin ON transfers (origin) WHERE origin <> '';
-- The table edits, and the column edit of changes, are in internal/state/edits.go.
CREATE TABLE recent (
	n INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, transfer INTEGER NOT NULL, operation TEXT NOT NULL, kind TEXT NOT NULL,
	source_connection TEXT NOT NULL, source_path TEXT NOT NULL, target_connection TEXT NOT NULL, target_path TEXT NOT NULL,
	size INTEGER, replaced INTEGER NOT NULL, error TEXT, origin TEXT NOT NULL
) STRICT;
CREATE TRIGGER items_recent AFTER UPDATE OF state ON items
WHEN new.state IN ('done', 'failed') AND old.state <> new.state AND new.kind NOT IN ('', 'folder') AND new.place >= 0 BEGIN
	INSERT INTO recent (at, transfer, operation, kind, source_connection, source_path, target_connection, target_path, size, replaced, error, origin)
		SELECT unixepoch('subsec') * 1000, new.transfer, operation, new.kind, new.source_connection, new.source_path, target_connection,
			new.target_path, new.size, new.replaced, new.error, origin FROM transfers WHERE n = new.transfer;
	DELETE FROM recent WHERE n <= last_insert_rowid() - 1000;
END;
```

There can be two edits of one file, if one comes back after its end; each has its own base. "Edit" takes the newest that has not ended, with the same `read_only`, and the service makes one at a time.

A drop has no table: it is a folder until `send`, and then the `origin` of a transfer. At its start the engine deletes every folder in `.incoming` that no transfer names.

**What changes in files of others:**

| Where | What |
|---|---|
| `internal/queue/send.go`, `internal/changes` | `errAsks` in place of the name of a conflict for a change with an edit; `Edited`, `Renewed`, `PutAside`, and `tellsEdit` in `Sent` |
| `internal/queue/origin.go` (slice 3) | `From`, `Left` |
| `queue.Files`, `ownFiles`, the fakes | `NewFile` (slice 1), `IsLink`, `RealPath`, `Digest` (4b), `Tree` (8). `Info` (5) is only in `through`, because the queue does not need it |
| `internal/api/server.go` | `check` and `readBody` let a piece of a drop through: another type, 4 MiB, 60 seconds; a session knows its desktop |
| `internal/engine/core.go`, `internal/connection`, `internal/volume/place.go` | makes and closes the new services; `Unsent` before a connection goes; no volume gets the name or the place of `Open files` and `.incoming`; `incomingFolder` gets the home that was chosen with `--home` |
| `internal/volume`, `internal/queue/visit.go` (slice 5) | `Guest`, `Room.Most`, `Busy`: for whoever lets all others go first |
| `ui/src/screens/files/{Pane,index,requests,usePane,drag}` | everything of section 5; `Picked.from` becomes the folder of each row, for hits |

*With others:* `Tree`, `Digest` and `News` are those of `sync.md`; whoever comes first builds them as they stand there. A transfer has one `origin`, `run:<id>` for a run. The permissions and headers of `services.md` are parts of "Details", to which its line in the menu leads. A page with settings is that of `transfers.md` and `connections.md`. `internal/desktop` never opens a file with `Show`, and `Open` has the rules of section 3.

## 7. The slices

| | What | Files, lines | Tests that prove the rules |
|---|---|---|---|
| 1 | New file, duplicate, clipboard, list as text, Shift+drop, folders that open, "Stop", `touch`, `ui ID:PATH` | 30; 1,800 | `NewFile` on each kind of server of the tests: a name in use, in another case, as a dead link, one that somebody makes in between: never replaced; a lost answer. Paste into the own folder, after the folder has gone, after a cut that was pasted twice. A table with names that begin with `=`. e2e with the fake engine |
| 2 | Walks: search and size, without `Tree` | 45; 2,700 | a fake server with chosen lists: errors, lists that are not complete, a folder that never answers, links that lead back, 300,000 names, a gate that shuts and opens: each hit once, and `Unread` right. Random trees and errors, the sum against the truth or "at least". Two walks over FTP never have more than two lists. `find` prints 25,000 hits, and waits for a slow reader. S3 with 10,001 folders: the question, at a terminal, with `--yes` and without both |
| 3 | Drops and "Upload…" | 35; 2,400 | pieces twice, with a gap, too long, with names that leave the folder or that another file has; a full disk before and during; the engine ends before `send`, after it, and during the copy: nothing at the server is half, and no folder stays for ever, also after "Skip"; each rule with a name in use; one file of ten fails, and only that stays; 250 files in one folder; a file that changes after the drop; a second engine with `--home`. In a real browser with a folder from the disk (`Input.dispatchDragEvent`) |
| 4a | A save replaces only the version that was seen, and otherwise asks. Built with the rules of the volumes, without `replace_seen` and `cp --if-unchanged` | 10; 400 | the file is another one or gone: before the upload, during it and right before the rename with the server of the tests (`TestEditAsksForChanged`, `TestEditAsksDuringTheUpload`), and before the upload over SFTP, WebDAV, FTP and SMB (`TestEditOverSFTP`, `TestEditOverWebDAV`, `TestEditOnRealServers`) |
| 4b | Edits with all their questions, and `filebridge edit`. Built | 25; 2,600 | `TestEditModel`: random scenarios with saves in every way of an editor, somebody else, lost answers, outages, a full disk and crashes, against what a plain disk would have. `TestEditKilled`: the engine is killed at any moment, and saves go on. Ten rules taken away one by one; a test notices each |
| 4c | `desktop.Open`, copies to read, the commands `open` and `edits`. Built | 20; 1,500 | `TestKindOf`, `TestOpenOnLinux`, `TestOpenCommand`: programs of the test in the place of a desktop, and hostile names, first bytes and types. *Not tried:* a real desktop, and a unit of systemd that stops |
| 4d | The screens for edits, and the double-click. Built | 20; 1,200 | each state and question; a page that is loaded again; a session without a desktop; the keys alone; `TestEditInBrowser` with the real engine |
| 5 | Details, preview. Built, but for two files side by side | 45; 3,700 | hostile files of each kind over SFTP, FTP, SMB, WebDAV and S3 and in encrypted folders, with the bytes counted at the server; a picture that is none, one with 100,000 × 100,000 pixels, a text with NUL, a file that changes in the middle; HTML and SVG stay text; the headers of each answer; a hostile page in a real browser that has the token; 40 rows quickly; a silent server; the only connection during a copy; memory |
| 6 | Recent files, lights, messages | 40; 2,400 | every operation in the list, once, also after a crash; 100,000 files leave 1,000 rows; which messages come and which not, one for ten; no bus, a bus that does not answer; no file name in a message |
| 7 | Another editor, symbolic link; pack and unpack after a design of its own | 25; 1,500 | a link never replaces anything; the program is one of the list of the system, never a text of a client; on a Mac, web pages open in it |
| 8 | `Tree` for S3, if `sync.md` has not built it | 10; 700 | against the lists folder by folder; one request for 1,000 names; a list that breaks off is not whole |

Slices 1, 2, 3 and 4a can be built at the same time; whichever of 3 and 4a comes first makes the column `origin`. 5 needs 2 only for the checksum. Each one brings its rows in `coverage.md` and `coverage-tests.md`, and its test with the built program in `internal/acceptance`.

## 8. Risks and open questions

**Accepted:**
- *Two saves at the server in the same second with the same size* cannot be told apart over SFTP; the one that is replaced is in the trash. *Between the last look and the rename,* one request long, another one's save can be put into the trash in place of the version that we know.
- *Every save leaves an old version in the trash* and needs room there. *Colleagues do not see that a file is open here.*
- *A link that looks like a file,* over WebDAV and at older Samba servers, is replaced by the saved file, and what it leads to stays as it was. The link is in the trash.
- *A window that is open for more than 30 days after the end* of its edit can save where nobody looks.
- *Copies of open and dropped files* are on the disk of this computer and in the backups of the user, also those of encrypted folders.
- *A web session* can now open a file in a program of this computer, also a document with macros, about which the program then asks, and write files into `.incoming`. *A hostile picture* meets the decoder of the browser, as on every web site. It is one of four kinds, its size is known before, and it is not animated.
- *Where nobody knows how many connections a server allows,* a preview can take one that a transfer would have got a moment later. The transfer then waits, as after the list of a folder.

**Open, by trials:** Safari itself (*tried* with its engine, WebKit, on a Mac: the keys for cut, copy and paste, the menu, and dragging); what Safari and Firefox do with dropped folders, links and changed files; macOS as a whole, above all `open` from an engine that launchd has started; KDE; programs from a flatpak that save by renaming; on macOS, a program that writes its file with pauses of more than two seconds (half of it would be sent first, and the whole one after it); whether a Mac can say what `open -t` would start; the type of a file on a Linux without `xdg-mime`.

*Office documents on SharePoint* are changed by the service when it gets them, so size and hash are other ones afterwards (*read*, `webdav.md` and `onedrive.md` of rclone). Each save would ask, and the copy may not even pass its proof. Until somebody has tried it with an account: there (the vendor `sharepoint` or `sharepoint-ntlm` of WebDAV, a `documentLibrary` of OneDrive), what the look right after our own upload finds is the new base, with the warning "This service changes documents when it gets them, so filebridge cannot always notice if two people edit one."

**For the owner:**
1. *Answered:* the page may show pictures and texts of a server, by the rules of section 3, "Details and preview".
2. Forty saves are forty old versions in the trash. Shall those in between, which only we have sent within one hour, be deleted for good when the edit ends? The first and the last one would stay.
3. Shall a double-click on a file open it to edit, as in Cyberduck, or only to read? Until the answer it shows the preview, as before, and everybody can choose.
4. Shall copies to edit on a Mac have the mark of a file from the internet, too? Then the system warns, and some programs open them protected. Cyberduck sets it only for downloads (*read*), and so does this paper.
5. The folder `~/filebridge` gets `Open files` and `.incoming`. Is that right?
