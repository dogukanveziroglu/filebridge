# Comparing and syncing two folders

This belongs to `engine.md`: sections 7 (lists), 8 (queue, trash, replacing) and 11 (risks), and to the rows T62 to T66, T117, N2, N3, N4, N11, N13 and N22 of `docs/coverage.md`. Slice 1 is built: two folders are compared by hand, and `copy` and `mirror` go in one direction, with the screens and the commands. Slices 2 and 3, both directions and the schedule, are not (section 12); the rules for both directions are there, in `internal/compare`. *Tried* means that a trial has shown it, *measured* that a program of ours has counted it, and *read* that it is in a source or a manual. What nobody has checked is called open.

It stands on `objects.md`, `volumes.md` and `lenses.md`. A place can be seen through several connections, so `Places.Covers` says whether two sides are one place, `Places.Meet` whether one rename can bring something from one folder to another, and `Files.Names` is asked for a place and not for a connection. Between a run and the servers are three layers that translate places: encrypted folders and other connections that are built on one, the check of the engine's own places, and the drives of Windows. All that a run knows is what the user would see.

**The rules:**
1. A name that is missing in a list is only a hint. A thing counts as gone if the list proves it, and if the server, asked for this one name, says so again right before anything is deleted because of it.
2. Only exactly what the plan has shown is deleted or replaced. If anything else is at that place by then, it stays, and the run says so.
3. Each side is compared with what this side itself had at the last run. Between the two sides, times only answer "the same or not", and never which one wins.
4. What is deleted or replaced goes to the trash beside it, as everywhere in filebridge. Where there is no trash, nothing is deleted or replaced.
5. What nobody can tell stays as it is at both sides, is counted, and is shown.
6. Without a memory of the last run nobody wins. In both directions, nothing is deleted or replaced then. In one direction, only a person who has seen the plan can do that: a run without one deletes and replaces only what is still as at the last run.
7. The rows that a person has seen are what is done. A second try of a step does that step again, and never compares anew.

*Rejected:*
- *rclone's `sync` and `bisync`.* An empty source deletes everything at the target in silence (*tried*); a target folder that cannot be listed is overwritten without a copy of the old files (*tried*, rclone issue 10704); after a lost memory `bisync` lets one side win and keeps nothing of the other (*tried*).
- *"The newer file wins", as a rule.* One clock that is wrong is enough to replace new work with old, and reports of lost work point to that (Syncthing issue 6252).
- *A marker file in each side.* It is still there if only a disk below it is gone (Syncthing forum 9028), a read-only source cannot have one, and people make a missing one again by hand because a message seems to ask for it (Syncthing forum 14346).
- *One transfer for a whole run.* A transfer has one target, one marker and one disk to watch, and two directions need two.

## 1. What a person sees

**Slice 1, compare and one direction.** In the page Files, "Compare…" compares the folders of the two panes. The person says which one is the original, and whether the other one only gets what is new and changed, or becomes the same. The engine reads both folders, says how far it is, and changes nothing. Then there is a plan: how many files are new, changed, renamed, gone or unclear, how much there is to copy, and how much room is left. Each group opens as a list, and a single file, a folder or a whole group can be left out. The button names what will happen, such as "Copy 214 files to NAS and delete 12 there". If two files look the same but nothing proves it, the engine can read both and compare their content. What is deleted or replaced goes to the trash, and the report has one button that puts back what the run has deleted. If the plan looks like an accident, such as an empty original, the page says what would be lost and asks a second time. The comparison can be saved under a name, and the next run knows what both sides had. A run goes on after a crash, waits for a server that is away, and ends with a list of what it has done and what it has left.

**Slice 2, both directions.** A job can also carry changes both ways: a new, changed, renamed or deleted file at one side becomes so at the other. The first run deletes nothing and replaces nothing; it copies what is only at one side. If a file was changed at both sides since the last run, nothing happens with it by itself. The page shows both versions with their times and sizes, and the person takes one of them or keeps both; for many files at once also the newer one of each. If a file was changed at one side and deleted at the other, the changed file comes back. A second kind of job goes both ways and never deletes.

**Slice 3, the schedule and old versions.** A job that somebody has begun once can run by itself: at certain times, every few minutes, or soon after something was changed on this computer. If the computer was off or asleep, one run makes up for it. Such a run never waits for an answer: it leaves conflicts alone, and what only the target has ever had, holds back what looks like an accident, and does the rest. The navigation shows how many jobs need somebody, and the page Jobs says why, also if a job has not run for days. Old versions stay for as many days as the job says, and the last ones of each file for longer. An old version of a file can be found by its name and put back. A run can be undone: that is a new plan, which can be looked at before. If the target cannot delete old versions for good, or if filebridge only runs while somebody has started it, the job says so when it is made, and not after a month.

## 2. Words

| Word | Meaning |
|---|---|
| job | two sides, a mode, rules, and perhaps a schedule. Without a name it is a comparison that nobody has saved. The next one of the same two folders uses it again, and it goes 7 days after its last run |
| side | a folder of a connection: **A** and **B**. In one direction, A is the original and B gets the changes. Screens and commands never say A or B. They call a side by the last name of its folder and by its connection, `backup (NAS)`, a folder of this computer without that, `Documents`, and the root of a connection `all of NAS`. If both would have one name, they show the whole paths. The list of the drives of Windows and the root of a connection that shows several folders side by side are no side: what is in them has rules of its own, and nothing can be made beside it |
| mode | `copy`: B gets what is new and changed. `mirror`: B becomes like A. `both`: changes go both ways. `merge`: as `both`, but nothing is ever deleted |
| entry | one name in one folder, with what each side has there |
| run | one look at both sides, one plan, and the work |
| look | the part of a run that reads both sides. It changes nothing there |
| plan | the entries that differ, each with its step |
| step | what a run does with one entry: copy, move, delete, keep both, or nothing |
| memory | what each side had when an entry was last known to be the same at both |
| line | the memory of one entry |
| conflict | an entry that both sides have changed, each in another way |
| brake | a reason why a run, or a part of it, waits for a person |

## 3. Comparing

### What a list proves

| The list of a folder | A name that is missing | The names that are there |
|---|---|---|
| is complete | is gone | count |
| is complete but for links that lead nowhere and special files (`Dead`) | is gone; the dead ones are unsure | count |
| cannot be proven, as every list over FTP and HTTP | is *absent*: perhaps gone, perhaps only hidden | count |
| certainly lacks something (`Lost`) | is unsure | count |
| cannot be read | everything in the folder and below it is unsure | |

- *What is not encrypted* with the password of an encrypted folder belongs to somebody else. It is unsure, and takes the name of nothing of ours, as for every copy. Without that, a mirror would have deleted it (*tried*).
- For an unsure entry nothing happens at either side, its line stays, and no folder around it is deleted.
- *Absent* counts only against deleting: nothing is deleted because of it. But a file may be copied to such a place, because the step asks for the name once more.
- So a mirror *to* an FTP server gets there what is new, and deletes there, because the list of A proves what is gone. A mirror *from* an FTP server never deletes, and the job says so when it is made.
- An object store does not know whether a folder is missing. If A is a prefix without any file, only the brake "empty" helps.
- Google Drive has given lists with 200 names too few, without an error (rclone forum 48931). Rule 1 is for that: the second question asks for the name itself, and not for the list again. `Files.Detail` can do that on this computer, over SFTP, SMB and WebDAV, and in S3. For every other service it has not been written yet, so there no list proves anything, and a mirror from one never deletes.
- A list that says `Unseen` has something that no entry names, such as a file whose name no path can have. It always says `Lost` too, so it proves nothing about anything in it, and the folder stays.
- What a list certainly lacks has no row, because nobody knows its name. The run names the folder in its notes, and counts it as something that needs somebody.

### One side with its memory

A **print** is what a side shows of a file: its size, its time, and a stamp. The *stamp* is a text that changes whenever the content does, and that a list has without a further request: the ETag of an object store, or a hash that a service shows in its lists. It is made only by a reviewed list of backends. An ETag of WebDAV is none, because it can change with a rename. The engine keeps stamps to itself. Through an encrypted folder a stamp stays one, but a hash is lost, because it is that of what is stored.

`compare.Again` says whether a file is the one of the last run:
1. Two sizes that differ: no.
2. Two stamps: they decide, whatever the time says.
3. Two times: the same only if they are equal. If the old one is from the receipt of a copy and not from a list, a time that is the same but for its last digits is equal too, because a server can show a time more exactly for one file than in a list.
4. Otherwise the size alone decides, and the job says "A change that keeps the size of a file cannot be seen on X".

What only one of the two prints has says nothing. No step of a clock, no time zone and no server that shows the time of the upload matters here, because the side is only compared with itself.

### The two sides with each other

That is only needed for an entry without a line, or if both sides have changed. `compare.Between` goes down this table and stops at the first row that fits:

| What both sides say | The answer |
|---|---|
| two sizes that differ | they differ |
| two files with nothing in them | the same. Otherwise a first comparison with a server that keeps no times would ask about every empty file |
| two hashes of one type | the hashes decide |
| two times that a copy keeps, equal within one step | the same |
| two such times that are not equal | they differ |
| anything else | unclear |

- *One step* is how exactly the rougher side keeps times, from 100 ns to 2 seconds. The look finds it in the times themselves: the longest step of which all times of this side are whole multiples. With fewer than 20 files, a step is never longer than one second. So the 2 seconds of FAT only count where a disk really is that rough. Two times are equal if they are less than one step apart, and one of them is a whole number of steps. A disk that is mounted below a root has a step and a clock of its own.
- *A time that a copy keeps:* `Facts.KeepsTimes`. S3 has none in its lists, most WebDAV servers show the time of the upload, and FTP needs `MFMT`.
- *A clock that is shifted.* FAT keeps local time (*read*, Microsoft), so after a journey or a change to summer time all its files are off by whole hours. If, of the files that have the same size in both prints, at least 20 and more than 90 % differ by the same whole number of quarter hours, but for less than one step, that is the clock. The look then compares as if it were not there, says so once, and writes new lines. This holds for a side against its memory, too. But their times must lie further apart than the shift, at least 20 of them must be different within their quarter of an hour, and the difference must be less than 24 hours. Otherwise files that a program writes anew again and again, such as one for each minute in every hour, all with the time of midnight, or each with its own hour, would count as the same, and never be copied again (*tried*). A folder whose files are all from one hour is asked about after a real shift, or copied once more.
- *Unclear* entries are asked for one by one where one request for a file says more than a list (`Facts.OneByOne`): S3 has the time of the original in the metadata. vsftpd tells times only for single files, too, but nobody asks for one name over FTP, so a first comparison with it is a list of unclear files. What is still unclear then is a group of its own in the plan. A person can say "They are the same", or let the engine read both files, or copy A over B in one direction.
- *A time before the year 0 or after 9999* counts as no time, as everywhere in the engine, also if it stands beside an object. A damaged disk can show one.
- *A file without a size,* such as a document of Google, is copied in one direction if its time has changed. In both directions it is left alone, because its copy is another kind of file.

### Names

- Two names are one entry if one of the two sides takes them for one: compared in the NFC form always, and without case if one side ignores case, or if nobody can say it, as over FTP. Each side keeps its own spelling, and an entry that differs only in that is no difference. On this computer and over SFTP the folder itself is asked, with one of its names in another case: a stick with FAT and the share of a NAS ignore case on Linux too, and so does a Mac with an SFTP server. Without that, a folder whose name got another case in A was copied into itself, and in the next run it went to the trash under its old name, while its copies found their names still taken (*tried* on a disk of Linux that ignores case).
- If a side has two names that are one entry, such as `Foo` and `foo`, or two forms of `é`, all of them are left alone at both sides, and shown. rclone copies only one of the two and calls that a success (*tried*), and another program has deleted one of them everywhere (Obsidian forum 120801).
- A ／ in a name is written as each side writes it (`Names.Slash`). A name that the other side cannot have is left alone, with that reason: one with more bytes than `Names.Longest`, or on a disk of Windows that of a device (`names.IsDevice`). The file can be one that the other side still has under its old name, see "What is looked at right before a step".
- An entry is one place. If a file has become a folder, or the other way round, that is a change of this entry, and not one deletion and one new thing.

### What is left out

**Always:**

| What | If the folder around it is to be deleted |
|---|---|
| our trash folders, also those of other computers (`names.IsTrash`) | they go along, as with every deletion, and their entries keep their places (`engine.md`) |
| our temporary files, `fb-<id>.partial`, and the folders in which they begin on some servers (`names.IsTemporary`) | the folder stays: somebody may be copying into it |
| the places of the engine, the folder for files that a page hands over, a folder that shows a server and one that only shows what the system does (`Files.KeepsOut`); at a side that changes, everything in an encrypted folder, without leading through it (`Files.Exposes`); a folder that seems to be the other side itself, see below; a folder that leads back to one above it (`names.LeadsBack`) | the folder stays, and the plan shows the thing as `left`, with the reason |

*An encrypted folder in the target:* what would be copied there is refused, because everybody could read it. And its names say nothing, so all of its files look as if only the target had them: a mirror of a folder to the root of a server would have deleted each of them, although the folder itself stayed (*tried*). So nothing in it changes, with the name of its connection as the reason. Only the store says which folders these are, so a plan waits as long as that is locked, also for two folders of this computer.

*The other side itself:* a folder whose list is exactly that of the root of the other side and not empty, with the same names, sizes and times in whole seconds, those of the folders in it too. A second connection can lead there, and then a mirror would delete its own original. Somebody can work there during the look, so a folder that is only like that root, with half of the names and something of the same size and time, is looked at again: the root is read once more, and if that has changed, the folder, too. What has changed between its two lists says nothing, and everything else has to be the same. Without that, one new file or a log that grows was enough, and the plan deleted the original (*tried*). A copy of that folder has other times for its folders. If the list has nothing but folders, and the server shows no times of them, their names alone say nothing, so up to 20 folders in them are read at both places, until a file or a time says more. If only one of the two servers shows times in its lists, as beside many FTP servers, names and sizes have to do, and then at least three files with something in them have to be the same, because one small `index.html` is in many folders. Names that a server or a computer makes by itself do not count, such as `@eaDir`, `#recycle` and `.DS_Store`: one way can hide what another one shows. Without these two rules, a mirror emptied its own original (*tried* with vsftpd, and with `veto files` of Samba, where the run said `done`). If the target is such a folder in the original, it is not enough to leave that one alone: what seems to be only in the target is a file of the original, and a mirror took it away there (*tried*). So the run is stopped, in both modes of one direction, and says which folder it is. It is also stopped if nobody can tell, because the original does not let anybody read what is in such a folder: a pattern that leaves the folder out helps then. If it is the target that does not show it, nothing in there is deleted anyway, so the folder is only left alone, with that reason (*tried*: a run was stopped for nothing).

**Files that each computer makes by itself,** as long as the job does not want them (`with_system_files`): `.DS_Store`, `._*`, `Thumbs.db`, `desktop.ini`, `~$*`, `.Trash-*`, `.Trashes`, `.Spotlight-V100`, `.fseventsd`, `$RECYCLE.BIN`, `System Volume Information`, `lost+found`. The first five go along with a folder of which everything else is deleted, and the plan counts them with it. Otherwise one `.DS_Store` would keep every folder that somebody has deleted. Only files do that: nobody knows what is in a folder with such a name, so it is compared like every other one. The others can hold what people have deleted or lost, so the folder around them stays, and so it does if a pattern of the job fits one of the first five, too.

**By rules of the job,** one pattern in each line:

| Pattern | Leaves out |
|---|---|
| `*.tmp` | every file and folder with such a name, at any depth |
| `cache/` | only folders with this name, with everything in them |
| `/docs/drafts` | only this one, from the root of the sides |
| `photos/**/raw` | `raw` at any depth below any `photos` |

- `*` and `?` stop at a slash. `\*`, `\?` and `\\` are the characters themselves. Case and Unicode forms do not matter, because a pattern that leaves out too much can delete nothing.
- *Rejected:* `!` for exceptions. What a list with exceptions means depends on the order of its lines, and people get that wrong. The screen shows for each pattern how many entries it has left out in the last look.
- "Never copy this" in a plan (`never`) adds the pattern of exactly this path to the rules of the job, at once. There it can be seen and taken away again.
- What a rule leaves out is never deleted, never replaced, and never counts as gone. A folder that holds something of it is not deleted; the other files in it go one by one. Its line goes with the next run that somebody begins, also if only the memory still has the name, so if the rule is taken away later, the entry is one without a memory. No hash of the rules is needed for this. If a rule fits only what one side has, such as `cache/` with a folder in A and a file in B, the entry is unsure.

### Links, special files, empty folders

- *A link or a special file of this computer* is not copied, and shown with its reason. If a file has become a link, nothing happens at the other side: the link is there, so nothing is gone.
- *A link on a server* looks like what it leads to, and is copied as that. But nothing is deleted, replaced or renamed behind one: with OpenSSH, a deletion in `backup/current/` has taken the file out of the folder to which `current` leads (*tried*). So before the plan is ready, `Files.IsLink` is asked for each folder on the way to such a step, with the name of something in it, because some servers tell only by that. Where a server does not say it, as over WebDAV, the answer is no, see "Accepted risks". The step asks once more, see "What is looked at right before a step".
- *Empty folders* are entries like files, if both sides have real folders. With an object store at one side, folders are not compared at all, because there a folder ends with its last file: files are deleted one by one, and empty folders stay at the other side.
- Rights, owners, access lists and extended attributes are neither compared nor copied, as with every copy.

### How a look goes

1. *The roots.* `Files.Folder` for both. If one is not there, the run is stopped with `path_not_found`, and nobody makes the folder. `Files.Disks` says which disk of this computer has the root and which ones are mounted below it. If they are not those that the job knows, see "The brakes".
2. *Folder by folder,* from the top. Both lists and the lines of one folder are brought together, every name comes out once, and each difference becomes a row. Up to 200 folders are written in one transaction, or what one second has brought, but never a part of a folder. So after a crash a look goes on where it was. The whole tree is never in memory.
3. *Settling,* when all is read: the step of the times and a shifted clock, from what each transaction of the look has saved about them (`compare.Clock`), because files that are the same have no row; single questions for unclear files; the folders, from the deepest up (section 5); renames; links; numbers, room and brakes. Every part of it works on the rows and can begin again.

- *As many lists at a time as `Files.Lists` says* for a server, all runs together: four, or two over FTP, and one if an option of the connection allows only so many connections. Two connections can lead to one server, so it counts and not the connection. Those of a volume that is shown come on top. OpenSSH begins to refuse connections when ten of them have not signed in yet (*read*, `MaxStartups`). When a list has brought more than 50,000 names, no other folder is begun until it is compared.
- *Reading takes nothing.* A look is in nobody's way, and nobody is in its way: whatever changes meanwhile is found by the checks right before each step. Such a file is only told as `changed`, and the next run has it.
- *A file that is being written* is read as every copy reads it: compared with its list before, and with itself afterwards. If it goes on changing, it has failed after three attempts, and the next run tries again.
- *Never compared:* the content, unless a person asks for it. So a look at a folder with files that are only in the cloud downloads nothing.

### Known gaps

- An edit that changes neither size, time nor stamp is not seen, by nobody who trusts times (*tried* with rclone). An update that is unpacked over the old folder can do that, because many archives give each file one fixed time (*tried* with three packages: each time it was one file). On a server with whole seconds, the wait of an update (`engine.md`, "Replacing files") is kept for the files that a run copies. A copy of ours can be such an edit, too: if the engine ends before its result is saved, and the original goes back to the content before it, both sides look as at the last run (*tried*).
- At the first comparison of two files, a difference in time of less than one step hides an edit that keeps the size. Later runs have this gap only if both sides have changed since the last one: then two files of one size that were written within one step count as the same (*tried*). If only one of them has changed, each side is compared with itself.
- A file with a time of whole seconds that no other file has can be taken for the new name of one that has gone, if last name, size and time are the same. Then the old content gets the new name at the other side.
- If somebody changes only the case of a name, a side that ignores case keeps the old spelling.
- An FTP server without `MLSD` shows minutes for a new file, and only the day after half a year. Then all files there look changed once, and are copied once more. In the mode `copy` they are asked about.
- The case rule of a comparison is that of its roots. A disk below a root that ignores case where the root does not, such as a FAT stick, costs steps that fail, and no file (*not tried*). So does a WebDAV server that ignores case, because nobody asks it. A folder that is not there yet counts as the one around it, and so does one of an SFTP server without a letter of ASCII in its name. If a disk begins just there, that can be wrong.
- A new time without a new content, as `touch` sets it, looks like a change, and the file is copied once more. After a look at the content, one request could set the time at the other side (`Files.SetTime`, from `volumes.md`). That is for later.

## 4. One direction

For files, in the modes `copy` and `mirror`. "Known" means as at the last run, "stays" that nothing happens at B:

| A | B | `copy` | `mirror` | Group |
|---|---|---|---|---|
| there | not there or absent, without a line | copied | copied | `new` |
| there | gone, or absent with a line | copied | copied | `returns`: somebody has deleted it in B |
| known | known | – | – | none, only counted |
| changed | known | replaced | replaced | `changed` |
| changed | changed; they differ | replaced | replaced | `other_changed` |
| known | changed | stays | replaced | `other_changed` |
| there, without a line, or both have changed | there, and the same | the line is written | the same | none |
| there, without a line, or both have changed | there; nobody can tell | stays | stays | `unclear` |
| there, without a line | there; they differ, and A is not older | replaced | replaced | `changed` |
| there, without a line | there; they differ, and A is older | stays | replaced | `older` |
| gone | known | stays; a folder is one row, and nobody reads it | deleted | `gone` |
| not there, or gone | there without a line, or changed | the same | deleted | `only_there` |
| gone or absent | gone or absent | the line goes | the same | none |
| a file | a folder, or the other way round | stays | B's thing is deleted, then A's copied | `kind` |
| unsure at A or at B; or absent at A, and there at B | | stays | stays | `left` |

- If only one of the two has changed, they are not the same, whatever their times say. A model of these rules compared their times at first, and an edit within one step of a rough clock was lost from sight (*tried*).
- "Different" means not the same, also if A has the older time. A restored file with an old time would otherwise never reach B (*tried* with today's `update`).
- Every replacement of a file by one with an earlier time is in the group `older`, in all modes and also with a line, whatever the table says. The time decides only where it is shown: people should see it when a side was reset to an old state.
- `kind`: if B's folder holds something that is left out or unsure, it is not deleted, and the entry is `left`. The step is the copy, and what is in its way goes right before. In `copy` that happens only if somebody chooses it, so there B's folder is read as well, and nobody is offered it if something in there cannot go: what is left out or unsure, or what somebody has "left like this" (`Inside.HoldsB`). In both directions, the choice that would take such a folder away is missing. Before a folder makes room, A is asked for the name as B writes it, too: if A tells `d` and `D` apart, its list can lack the folder `D` and show a new file `d`.
- A target that cannot put an old version into a trash, as some stores, has no step for that: what is only there or gone stays as in `copy`, and what would be replaced stays with the choice `nothing`. Each of these steps would fail in every run.
- `other_changed` and `only_there` are groups of their own, because nobody but B has ever had this content. A run without a person leaves both alone (rule 6).

### Files that got another name

A file of the side that has changed is the same one under a new name, if all of this is true:
- its old entry is gone there, and at the other side it is as at the last run;
- the new entry has no line, and its name is free at the other side;
- both have the same trace: the same size, not 0, and the same stamp or time at that side (`compare.Trace`). A time counts only if no other file of this side has it, neither now nor in the memory, and one of whole seconds only together with the same last name (`compare.Renamed`). Archives give one time to all of their files, and by size, time and last name alone, one file of each of three updates was taken for the old one, though its content was new (*tried*);
- exactly one entry is gone with this trace, and exactly one is new;
- the old line is one of two files that were the same. One that was "left like this" proves nothing: in the model, the wrong content got the new name (*tried*);
- one rename can bring it there. If the other side shows folders of several servers, `Places.Meet` can say no.

Then the step is one rename at the other side, and not a new copy and a deletion. Without a memory there are no renames in a plan. *Why at all:* a renamed folder with a terabyte would be sent again, and the brakes would take it for a loss (*tried* with `bisync`, which stopped after 6 of 7 files had got a new name). This holds in all modes, also in those that delete nothing: a rename takes no content away, and the plan shows it as a group of its own. What is not found is copied and deleted, which is slower and just as right. That is also so once the server has answered the last rename of the job with `cannot_move`: otherwise each run would plan the same again, and the file would never get to its new name. *Not yet:* a folder as a whole; its files are renamed one by one.

### The order

1. Both roots and disks once more, as in step 1 of a look. If one is another one now, the run is stopped.
2. New folders, from the top down.
3. Renames.
4. Copies, first those that need no place to be made free. Then places that have to be free, with their copies: if a file takes the place of a folder or the other way round, or if the side is an object store, where nothing can be replaced with a rename, the old thing goes to the trash right before. These come in parts of up to 100 files or 1 GiB, so that few names are missing at a time, and the copies begin when the part that frees their places has ended. The other copies come before that, because what is in a folder that makes room can be the last copy of a file that has not come yet. As soon as the new file is there, the entry of the old one in the trash says `replaced`: "Put back the 12 deleted files" is not about it, and would bring it back as a second file beside the new one (*tried*).
5. Deletions. A folder of which everything goes is one step, one rename and one entry in the trash: the highest such folder.

*Deletions come last,* so that nothing is missing in B while its new place is still being filled. That needs more room, and the old versions stay in the trash anyway. So the plan compares what is to be copied with the free room, and counts nothing as freed.

**A part** is a transfer of the queue with up to 1,000 things of one kind and one side. Its origin is `run:<id>`, as that of files that a page hands over is `drop:<id>`, so nothing new says to whom it belongs. Its gates, proofs, pauses and crashes are those of every transfer, and what is different is in one file, `internal/queue/part.go`. Within one step of this order, the next part begins as soon as fewer than eight things of the last one are left. The next step begins when the last part of the one before has ended: otherwise a copy would find its name still taken (*tried*), and a deletion would come before a copy that can still fail. Each thing is an item with `parent` 0, so `in_use` counts exactly these places, and only while the part is there: the user can work everywhere else. If something is in the way of a part, the run waits, says for which transfer, and tries again when that has ended. If a folder could not be made, nothing that was to go into it is tried: it has failed too, and says that the folder is missing. Parts of one run are never in the way of each other, because within one step of the order a plan has each path once.

### What is looked at right before a step

| Step | It is done only if |
|---|---|
| copy to a free name | the name is still free; the source is still a file. A newer version of the source is copied in its place |
| replace | what has the name is exactly the file of the plan: `Old.Seen` |
| move | the old name at this side has the file of the plan, the new one is free; at the other side the new name has the file of the plan, and the old one is certainly not there |
| delete a file | it is the file of the plan; at the other side its name is certainly not there, and the root is, on the same disk |
| delete a folder | the same for the folder; and all of it is read once more: every name in it is in the plan and is to be deleted, with its size, time and stamp, or goes along by section 3, and nothing is new. No connection is built on it or on something in it (`Places.BuiltOn`), and no disk is mounted there (`Files.CanMove`). After the rename the trash is read, too, but only by names and sizes if the server shows times of its own: those can be others by then. If something new is in it, the entry there is "unproven", as after a move to another connection. The same is so if the root of the other side is gone since: then it was in this folder, and the run is stopped |

- Otherwise the entry has failed with `changed`, at once and without a second try. The next run sees it as it is then. If it is a connection or a disk that is in the way, the error is `in_use` and says so.
- The root of the other side is asked for after the name: a disk that goes in between makes every name look gone. If a disk below a root is another one than at the look, what is there has failed with `changed`, and the rest goes on.
- To read all of a folder can take an hour, so the other side is asked before that and once more after it.
- `Checks.Before` says `path_not_found` only for a root. If it says that for anything else, the part waits for ever.
- A plan can wait for days until somebody begins the work, and a folder of it can be a link by then. So before something is replaced, renamed or deleted, the part asks `Files.IsLink` again for each folder between the root and its places, but for one folder not more than once a minute. If one is a link, the entry has failed with `changed`. Without that, files went out of the folder to which such a link led (*tried* on this computer and over SFTP).
- A link that leads nowhere, in the place of a file that is to get a new name, is another thing than in the plan: over SFTP it was renamed, and the run said that the file has its new name (*tried*). One in the place of a file that is to be deleted goes to the trash, because what it led to can have gone a moment ago with the same part.
- If the old file is deleted by somebody while its new version is copied, nothing has the name any more, and the copy is done, without an entry in the trash. Before the copy begins, the same is `changed`.
- If a folder on the way to the source has become a file, the source is gone: `changed`, at once.
- What a program has saved in a mounted folder and what was not sent yet is in the way of a part like another transfer: the run waits, and says for what.
- If the root of the other side is not there, or is on another disk, no deletion fails: the part waits with `path_not_found`, as a copy does whose target is gone. A copy whose original is on that disk has failed with `changed`, because its file is not there. So before each further part, the run looks at both roots and their disks again. If one is missing, it waits and says so, and at most the files of one part have failed: otherwise each of a million would have. If a disk below a root is another one by then, and something is still to be done there, the run is stopped.
- If somebody has set up an encrypted folder around a file since the plan, nothing is renamed or deleted there, and nothing makes room: `changed`. The names in it say nothing any more.
- "Certainly not there" is the answer to a question for this one name (`Files.Detail`), and never one from a list. The name is asked for as this side has once written it, as the other side writes it, and in both forms of Unicode, all of the path and only the last name. Otherwise a folder is deleted that somebody has made again with the other `é`, if a list hides it, or a file in a folder that has the first one (both *tried*). For a service that cannot be asked like that, no list proves anything (`Proves` is false). If more than ten things of one folder shall go, one new list of that folder, not older than a minute, does it for all of them, if it proves what is gone and if ten of the missing names, spread over the folder, are asked for one by one. If one of them is there, the list proves nothing, and nothing that it lacks is deleted. Then nobody believes this list for the rest of the run. If the list proves nothing, or takes half a minute, each name is asked for by itself. A Samba server with `hide unreadable` gave a list with 2 of 14 names and no error, and the question for one of the others found it (*tried*).
- The model shows why both are needed: with a list taken for complete that was not, nothing was lost as long as the second question was asked. Without both, files went that were still at the other side (*tried*).
- A file is not deleted if a new or changed one with the same trace did not get to this side: it can be the same one under another name, and this its last copy. A changed one counts because many programs save under a second name, and rename that over the old file. If the step of the new one has failed, or waits for the answer to a brake, the deletion waits for the next run and says for which file, also a whole folder with such a file in it, and one that was to make room. If its name cannot be there (section 3), the deletion is `left`, with that reason. As soon as both sides have the new one, because somebody has had the two read or copies A over B, the old one goes with the same run. Until then its row says for what it waits. A new name that takes the place of a folder around the file is no reason to wait: if `d/a` gets the name `d`, each of the two would wait for the other in every run (*tried*).
- What makes room for a file goes only if the other side still has that file, and nothing else under the other ways to write its name. An FTP server says of such a name only that it is in none of its lists, and here that is enough: without that, no file with an `ş` or an `é` in its name ever got its new version from an FTP server into an object store (*tried*).
- Everything else that fails, fails for its own entry. One folder that can never be read must not stop all deletions, or people switch the brakes off.

### What a run remembers

A line is written only for an entry that is proven to be the same at both sides. If the look finds that without any doubt, or if somebody has had both files read, the line is written at once, also if nobody begins the run: it is a fact, and a million files that are the same need no rows. *Without any doubt* means before all times are known: two folders, two empty files, two hashes that say it, or one size and exactly the same time, if a copy keeps it. A look writes nothing else into the memory, above all not that something is gone or left out, and nothing at all for a place that `other_side` holds. The result of each step (`Receipt.Shown`: the size, the time and the stamp that the target shows) is saved in the transaction in which its item is `done`. At the end of the run, each folder gets its new lines in one transaction, from the old ones and the rows of the plan. If a rename can have changed a stamp, the line has none, and the next look writes it again with the one that the list shows. So it does with a line of an older version that did not know this stamp. Otherwise the size alone would decide about such a file in every later run, because lists of an object store have no times: nobody would see an edit that keeps the size, and in both directions a deletion at the other side would take it away (*tried*). The source as it was read can have a time with more digits than its list, as the copy can, so both prints are from a receipt (`Print.Rough`). Some servers that show times of their own do a rename as a copy, and then the file has another time than its receipt says. There the queue looks once more after the rename, and only if it reads the same content does the new time count: somebody can have saved the file since.

If a folder is at neither side any more, gone or only absent, or if both sides have a file in its place, all lines below it go as well, at any depth, also if the folder itself has no line. Nobody would read them any more. If somebody then puts the folder back at one side from a backup, with the old times, its files would count as known there and as gone at the other side, and would be deleted (*tried*). *Absent* is enough for this, as for a single line: beside an FTP server, no list would ever prove it for both sides.

A line that is missing costs one more comparison, a copy or a question. A line that is wrong could hide a difference or delete a file, so none is ever written by a guess.

## 5. Both directions

**The memory** belongs to the job and is in our database, not in the folders and not in a cache: a file in the folder is lost or copied with it, and one in a cache is deleted by cleaners. For each entry it has the kind, the spelling and the print of each side. It counts for every entry that it has, however old it is. It does not count
- for an entry whose line is missing, because a rule left it out, a database was lost, or the last run could not finish it;
- below a place, or for a whole side, that `other_side` holds (section 6).

The rows of the table for A and B hold in both directions:

| One side | The other | What happens | Group |
|---|---|---|---|
| known | known | nothing | – |
| changed | known | it replaces the other | `changed` |
| gone | known | `both`: deleted, too. `merge`: copied back | `gone`; `returns` |
| gone or absent | gone or absent | the line goes | – |
| changed | gone or absent | the changed file is copied back | `returns` |
| changed | changed, the same | a new line | – |
| changed | changed, they differ | nothing | `conflict` |
| no line, there | not there or absent | copied | `new` |
| no line, there | there, the same | a line | – |
| no line, there | there, they differ | nothing | `conflict` |
| there; no line, or both have changed | there; nobody can tell whether they are the same | nothing | `unclear` |
| has become a folder (a file) | the file (the folder) as known, with all in it | `both`: the known one is deleted, the new thing copied. `merge`: nothing | `kind`; `conflict` |
| has become a folder (a file) | anything else | nothing | `conflict` |
| unsure | whatever | nothing | `left` |
| absent | known | nothing, because somebody may have deleted it there | `left` |

- *A changed file is never lost to a deletion.* It comes back, and whoever wants it gone deletes it once more.
- *The first run* has no lines, so by this table it only copies what is at one side, and asks about what differs. The same is so after the memory was lost: it costs questions, and never a file.
- *A folder that is gone at one side.* What is in it at the other side is decided first. If nothing stays there, it is deleted as a whole. If something in it is copied back, the folder is made again. If something stays only because it is left out, left or unsure, the folder stays where it is, alone, and is not made again at the other side. In all modes, a folder is made wherever something is copied into it, also if somebody has left it as it was: a new file in it is a new file.
- *Renamed at one side, changed at the other.* The old name is gone here and changed there, so it comes back with the change. The new name is new, so it is copied. Both sides have both files then. *Renamed at both sides:* both have both names. Nothing is lost, and the plan shows all of these rows.
- *Two computers with one server* are two jobs, each with its own memory. If both write at the same time, "exactly the file of the plan" protects each from the other.

**A conflict** stays as it is until somebody decides, and is counted in each run. The choices:

| Choice | What happens |
|---|---|
| "Keep both" (`both`) | the version of A keeps the name. That of B is renamed there to `report (NAS 2026-12-27).docx`, with the name of its connection, a number if that is taken, and the same ending. Then each side gets the file that it lacks |
| "Use the one from X" (`a`, `b`) | it replaces the other one, which goes to the trash |
| "Use the newer one of each" (`newer`) | only for many conflicts at once, and if both sides keep times: each gets `a` or `b`, and those with equal times stay as they are |
| "Compare the content" (`read`) | for any two files of the same size: both are read, up to four at a time. If they are the same, only the line is written. For a group in which files can have another size, the menu says "Compare the content of those with the same size", without a number |
| "They are the same" (`same`) | only for `unclear`: the line is written |
| "Leave it" (`leave`) | nothing, see below. The button says "Leave it in NAS" for a deletion or a replacement, and "Not this time" for a copy or a rename |

One of the two has to keep the name. `bisync` renames both, and then every program that opens the file fails (*tried*). It is always the version of A: what is stable needs no clock. With `keep_both`, a job does the first of these by itself. That is only for two files. A file against a folder waits for a person in such a job, too, and the choices there are `a`, `b` and `leave`: to keep both, a whole folder would get another name, and what the plan says about everything in it would be about the old one.

**"Leave it"** holds for more than one run, if it is about a conflict, an unclear file, a deletion or a replacement. The line then says what both sides had, also a file at one side and a folder at the other, and that somebody wants it like this. As long as both stay so, no run touches the entry, also none of the schedule: otherwise the night would delete what a person has left out in the evening. As soon as one of the two changes, the entry counts as one without a line. "Ask me again" on the page of the job removes the lines, of all these entries at once: no route lists them yet. For every other step, such as a copy of what one side does not have, it holds for this run only: a file that somebody has left out once on a slow line would otherwise never be in the backup, and nobody would be told. Whoever leaves out a folder leaves out everything that is in it now. The lines are written when the run ends, so a plan in which nothing is left to do needs an end, too: the button says "End without changes" then, and `runs choose` names `runs start`. Without them, the answer was gone with the next comparison, and a run with `--yes` deleted a file that somebody had wanted to stay (*tried*). So it was with "They are the same".

## 6. The brakes

They are tested on the finished plan, before its first step. A limit that is reached in the middle has done half of the damage by then: `--max-delete` of rclone and rsync first deletes as many files as it may (*tried*).

| Brake | When | What waits |
|---|---|---|
| `other_side` | on this computer, the root or a place below it is on another disk than the job knows, or a disk that it knows is not mounted at its place, also if the folder has gone with it; or nobody can say whether it is another disk, and none of the 3 files or more that it had at the last run is as it was, and something would be deleted or replaced because of that; or the engine signs in with another user name at the server that has the root | the whole run; if it is a place below the root, all steps below that |
| `empty` | a side has no file at all, or none of the 10 files or more that it had at the last run; and because of that the other one would lose some | the whole run |
| `no_room` | more is to be copied to a side than it has free | the whole run |
| `many_deleted` | at one side, more than 20 files and more than 25 % of its files would be deleted, or more than 5 and more than half, or more than 1,000 | the deletions at this side. If `empty` is about the other side, this is no second question: they are the same files, and that one names their number. Its answer counts for both |
| `many_replaced` | at one side, more than 100 files and more than 50 % of its files would be replaced | the deletions and replacements at this side |
| `went_back` | at one side, at least 3 files, and more than half of those that have changed, are older than at the last run | the deletions and replacements at the other side |
| `emptied_folder` | a folder that had 10 files or more, in it or below, is still there, but none of them is, and they were not renamed | the deletions in this folder |

- *What a brake has held back stays held* in every later run, until somebody has accepted the brake, or until none of its deletions and replacements is left to do. If nobody can say whether something is left, it stays held: if a folder that had files at the last run could not be read or its disk is away, if a list proves nothing, if a server does not say what is a link, or if a file waits for another one. Otherwise one night in which a server is slow would let it go (*tried* for each of these). When the condition in the table is not true any more, the brake holds only these, also `empty`, and the rest is done. Otherwise new files alone would let it go: 30 of 100 are more than a quarter, and 30 of 121 are not (*tried*). A `many_replaced` of which only deletions are left has the number 0, and its sentence says that nothing would be replaced any more. Only `no_room` and `other_side` end by themselves, with more room or with the disk that the job knows.
- *A deletion that waits can be in the way.* If a file of this side has the place of a folder of the other one, and the deletions wait, nothing can be copied into that folder either. So the brake holds that, too (*tried*: without this, each of these files failed).
- *Another disk.* Below its place the lines do not count, and the look writes none, so the plan there is that of a first run, and somebody has to say that it is the right disk. The job gets to know its disks and its user names with its first line, and other ones only by that answer, which also takes away the lines of the old ones. A disk that is mounted during the first run of a job, because the look has asked for it, is one that it knows. So a disk that stays away is noticed each night, and not only in the first one. A test for an empty side does not see a disk that is missing below the root (*tried* with rclone: all files below the empty mount point were deleted at the target). A disk is known by the UUID of its file system, or else by its type and source, from the table of mounts. An unmounted disk shows another one there at once, without asking it (*tried*). The number that the system gives a device is no proof: it can change with the next start, and the next disk in memory gets the number of the last one (*tried*).
- *A disk without a UUID.* The source is the name of a disk if it is the address of a server with its folder (`cifs //nas/photos`, `nfs4 nas:/export`, `fuse.sshfs me@nas:/files`), a path, as gocryptfs writes that of its folder, a pool or a share. For the image of a disk it is the path of the image, and for an overlay its upper folder. ext4, btrfs and a disk in memory have a number of their own (`f_fsid`), also in a container, where nobody tells the UUID; one in memory gets a new one with each mount, and that is right, because what was in it is gone. So a folder in memory below a side is another disk after each start of the computer, until somebody leaves it out. What is left says nothing: `s3fs` has the source "s3fs" for each bucket, and `/dev/sdb1` is the name of whatever stick is there. Such a disk is `Vague`, and then its files have to say it: if not a single one is as it was at the last run, it waits as for another disk, with a sentence that says so (*tried* with two disks in memory, two folders of gocryptfs, and two of them with one name: before, a run without a person deleted three of five files in the copy of the first one). One or two files are too few for that, because all of them can change each day. To accept it means that it is the same disk, so the memory stays, and the plan is right as it is.
- *At a server* nobody says what is mounted. There, `emptied_folder` and rule 1 have to do.
- *The files of a side* are those that the look has found there, or those in the memory if only changed folders were read.
- *A side that went back.* If a server gets its state of last week from a backup, its files have changed, and those made since are gone. In both directions that would undo the work of a week at the other side, and in one direction the same happens if the original goes back. The times choose nothing here, they only ask. A new comparison without a name, in the mode `copy` from the other side, brings such a server up to date.
- *The numbers.* Twenty files are still seen one by one in a list. In a smaller folder, half of the files gone is the sign of a disk that is not there. A quarter of a side is more than most people delete in a day; 50 %, as others have it, would let half of a million files go. 1,000 is the limit of the OneDrive client for Linux. Half of all files replaced is the work of a program that encrypts them, or of a clock; in a small folder, one change of a branch in git does that too, so this begins at 100. All of them are judgement and not measured, and stand in one place in the code.
- *Many small runs are one large one.* What runs without a person have deleted at this side in the last 24 hours counts for `many_deleted` as well. Otherwise a job that runs every five minutes would empty a side without ever reaching a limit.
- *Renames do not count*, and neither do files that come back.
- *A clock that is wrong* can bring up `went_back`, but nothing else, because times never choose between two contents. Section 3 has the shifted clock, and section 7 what a wrong date does to the schedule and to old versions.
- *What is new is copied all the same,* unless the whole run waits. A backup must not end for weeks because somebody has cleaned up one folder.
- *A job that deletes much every time,* such as one with logs, can have a limit of its own (`may_delete`): then more than that number is too much, the shares do not count, and `emptied_folder`, and `empty` for a side that has other files, begin above this number, too. There is no "without a limit".

**How somebody goes on.** The plan shows for each brake what will happen, with the number, the side and the first names. The page offers the safe way first: "Compare again", and for `empty` and `emptied_folder` "Look at the folder". Then the person chooses between "Delete these 1,204 files in NAS" and "Keep them for now", and only then the button works, or presses "Leave them in NAS", which happens at once. That is a button of its own: as a third answer in the list, the arrow keys gave it to whoever only went through the list (*tried*). If what waits has the place of a folder, the copies into that wait too, so the button says "Copy up to 52 files to NAS". In the API the first two are the kind of the brake in `accept` or in `hold`, and the third is the choice `leave` for these rows, so that the question does not come again each day. A brake for the whole run can only be accepted, but `empty` can be held if it is only left from an earlier run. The answer holds for this plan, and no setting of a job and no option of `compare` or `run` gives it in advance: a `--force` that somebody has written into a script once is how such brakes die.

## 7. The schedule and old versions

**When a job runs.** Every 30 seconds the engine compares the clock on the wall with the jobs. A timer for hours would be late after a sleep, because its clock stands still then (*read*).

| Schedule | A run is due |
|---|---|
| `at` with `days` | if one of the times has passed since the last run began. A time that a day does not have, when the clocks go forward, is one hour later, and one that it has twice counts once (*tried* with Go) |
| `every` | so many minutes after the end of the last run |
| `changes` | 10 seconds after the last change in a side on this computer, and 60 seconds after something was deleted there, because many programs save by deleting and renaming; at the latest 5 minutes after the first change. Then only the changed folders are read, at both sides. It can stand beside one of the other two |

- *Asleep or off:* however many times have passed, one run makes up for them, two minutes after the start or the waking, so that the network is there.
- *A clock that was set back:* if `due_from` is later than now, it is set to now and saved, once. Otherwise a job that has run once with a clock a year ahead would be silent for a year (*tried*).
- *Changes at a server* are found only by a full look. So for a job that takes something from a server, the dialog proposes `every` hour beside `changes`. What a run itself has written on this computer leads to one more look, which finds nothing.
- *Changes on this computer* are seen on Linux (inotify; 20,000 folders in 25 ms, *tried*). A full look comes once a day, after each start, and whenever the system says that it has lost changes. If there are more folders than the system watches, on a network drive, and on macOS and Windows in this slice, the job looks every 15 minutes, and says so.
- *Not before somebody has begun a run* of the job as it is now (`seen`). New sides cannot be given to a job, and whatever lets a run do more than before takes that back: another mode, a pattern that goes, system files that come in, `keep_both`, a larger limit, a shorter `keep`. A new pattern does not, because it can delete nothing.
- *A plan without anything to do* ends by itself, as `done` or `needs_you`.
- *Two runs of one job* never exist: the database refuses the second. If a run is due while the last one works, it is left out and the page says so; the next regular time counts. A plan that waits for a person gives way if nobody has touched it for an hour, or for a day if somebody has made choices in it, and ends after 7 days. A command with `--yes` is such a run, too: somebody has gone through a plan in the evening, and the script of the night must not throw that away. Only a plan at which people have just looked gives way to it at once, because whoever writes the script wants a run now. When a plan gives way, `never` stays, because it is in the rules of the job, and the other choices go with the plan.
- *Two jobs:* before its look and before its first step, a run waits for one that is at work, if one of the two changes a folder that the other one reads or changes. Two jobs that only read `Documents` never wait for each other, or a dead server would stop the backup to another one. A plan that waits for a person is in nobody's way.
- *Only while the engine runs.* It starts at the sign-in to the computer only if the user has switched that on (`engine.md`, section 10). The dialog says: "Jobs run only while filebridge is running on this computer."

**What a run without a person does with a question.** That is each run that a schedule has begun, and each one of a command with `--yes`, because a script can have written that:

| Question | It |
|---|---|
| a conflict, an unclear or left entry | leaves it |
| something that would be deleted or replaced, and is not as at the last run (rule 6) | the same |
| a brake | holds back what the table says, and does the rest; or is stopped |
| a password, a one-time code, a server key or a certificate, a locked store | waits at the gate, as every transfer. When the next time is due, it is still the same run. After 24 hours, or at its next time if that is later, it is stopped with this reason, and in nobody's way any more |
| a server that is away, or another run that is at work | the same |
| a side that is not there | is stopped. The next time tries again |

Its end is `done`, `needs_you` with a number, or `stopped` with a reason. The number counts what somebody has to decide or to repair: conflicts, unclear files, what rule 6 has left, files of the groups `older`, `other_changed` and `kind` that stay in the mode `copy`, because B does not have what A has, steps that have failed or that a brake holds back, names that the other side cannot have or cannot tell apart, folders that could not be read, and files of which a server did not say whether they are behind a link. Links, special files, what the mode never deletes, what is only absent, and what somebody has decided to leave are in the report, but not in the number: one that never goes away is one that nobody reads.

**A job needs somebody** (`Job.Needs`)
- if its last run had such a number, or was stopped;
- if a run in the mode `copy` has found no file at all in the original, although the target has some. Nothing goes because of that, so it is no brake, but it is `needs_you` without a number: a disk that is missing would look like a good backup, night after night (*tried*). If a folder could not be read, that is the reason, and not this;
- if a run waits for a password, a server key or the store, or has waited for anything else, or been paused, for more than a day;
- if it has a schedule, but nobody has begun a run of the job as it is now;
- if its last complete run, one that has ended as `done` or `needs_you`, is older than three of its periods, and at least two days.

The navigation counts these jobs, and the page Jobs says why.

### Old versions

A backup is a job in the mode `mirror` or `copy` with `keep`. *Where:* what it replaces or deletes is in the trash beside its old place, as everywhere, and each entry there knows its job and its run. So nothing new has to be proven, and an old version is found without filebridge, too. The price is a hidden folder in each folder of the target in which something was changed.

- *How long:* without `keep`, nothing ever goes by itself. With it, everything stays for `days`, and of a file that still exists, the newest `versions` stay for longer. The dialog proposes 30 days and 3 versions. A file exists as long as it is not certainly gone at both sides, so also if A cannot be read any more and B has lost its copy in a step that failed. When it is gone, its versions go together with its last entry, mostly that of its deletion, and not before; if they stayed, a backup would never get smaller. If a run renames a file, its old versions belong to the new name (`trash.now_path`).
- *Who takes them away:* the end of a run, with an erase as the user could ask for it. Only what this job has put there; only after a run that ended by itself and had no brake but `no_room`, or a full disk would keep itself full; never an entry that is unproven, unclear or incomplete, has a problem, or holds one of somebody else.
- *A clock that is wrong* must not empty the trash. So the age of an old version is not the difference of two dates. The engine counts how old each job has become: once an hour and after each start it adds the time since the last count, but at least 0 and at most 26 hours (`jobs.age`). Each entry of the trash has the age of its job at that moment, and is too old when the job has become `days` older. So a clock that jumps costs one day at most, and a time in which the engine was off counts as one day at most.
- *Where nothing can be deleted for good* (`erase.md`: most WebDAV servers, FTP servers and online services), old versions only grow in number. The check before a job is saved says so.
- *How they come back:* "Old versions" of a job finds a file by its path and shows each version with its time and size. "Copy to Documents" copies one to the original side, beside the file there, because in the backup the next run would take it away again. What lies in the trash folder beside this path without a row is shown, too, as after a new installation: the name of its folder says when it came (`engine.md`, section 8).
- *A run undone* is a new plan, for the last run of a job that has changed something: what the run has copied goes to the trash, what it has deleted or replaced comes back, and renames are turned round. It touches only entries that are still as the run has left them. The lines of these entries go, and the schedule of the job is paused, because the next run would do the same again; the page says so.
- *Not here:* the state of a whole folder on a certain day, content that is saved once for many files, and encryption of its own. That is another kind of backup. The target can be an encrypted folder (`lenses.md`).

## 8. Crash, cancel, pause

| When the engine ends | What the next start does |
|---|---|
| during the look | goes on with the folders that are not read. One in which it has crashed three times is unsure; an orderly end does not count |
| while it settles the plan | settles it again, from the rows. After the third time the run is stopped, so that it cannot end the engine at each start |
| while the plan waits for a person | shows it as it was |
| between two parts | nothing is lost: a part is made in the transaction that marks its rows as given |
| in a part | the queue goes on, with the rules of `engine.md` for uploads, renames and replacements |
| after a part, before its results were read | reads them from the items, and removes the transfer in the same transaction |
| while it writes the memory | goes on with the folders whose rows are not noted yet |
| the database is damaged and an empty one takes its place | there are no jobs and no memory. A job that is made anew asks like a new one |

- *Pause.* The parts are cancelled, half-copied files are deleted, renames that were sent come to their end, and the rows go back into the plan. So a paused run is in nobody's way. In an object store, files whose places were made free are missing as long as it is paused, and the page names them. `resume` looks at the roots and disks again and goes on with the same plan. What is still left of the parts looks at the server at once then, as with `transfers resume`: after a request without an answer the next look comes only after half a minute, and the next night waited for that although the server was back (*measured*: 31 seconds, and now one). Every step is still checked, so an old plan can only fail and not do harm.
- *Cancel.* The same, and then the lines of what is done are written. A run that is stopped in the middle ends like this, too. What is done stays done, and the page offers to undo the run (slice 3).
- *A copy that is missing after its place was made free:* if the run ends there, the old version is in the trash and the name is free. The next run copies it in every mode, because A still has it, and in both directions a changed file comes back. The page names such files until then, with "Put back".
- *A new run* begins only when nothing of the last one can still be at work at a server (`TakePart` says `in_use`). Otherwise a late rename would look like the wish of somebody. Only the rest of an unfinished copy does not count any more ten minutes after a pause or a cancellation: it has a name of its own, and if its disk or its server is gone for good, nobody could compare the two folders again or delete the job (*tried*). The run names such copies in its notes, and the queue deletes them if the server comes back. For a rename without an answer the run waits as long as it takes.
- *A server that never comes back.* Nothing gives it up by itself, however long that takes: only a person can know that a NAS was replaced. So a run that was cancelled or stopped, and still waits, says what its server can do yet (`Run.unanswered`), and somebody can end it without waiting. The page and the commands ask first: "“NAS” has not answered since 26 December, 14:05. It may still rename 3 files or folders and delete 2. filebridge will not notice." A script needs `--give-up --yes`. Then, in the transaction that takes each part back (`GiveUp`), every step that the server can have done has failed with "nobody knows whether…" and with both of its places. An old version that was being replaced stays in the trash as "unclear", so an erase of everything leaves it. Nobody tries any of that again, and nobody takes for ours, or deletes, what the server does with it later. Only an unfinished copy, which has our own mark in its name, still goes if the server comes back. The next comparison finds what is there as if somebody else had done it. `runs.gives_up` says that somebody has said so, or a crash in between would let the run wait again.
- *Two crashes at one entry* put it off, as for every item.

## 9. The API, the commands, the screens

| Route | Result |
|---|---|
| `GET /v1/jobs`, `GET /v1/jobs/{id}` | all, by name; one, with its last run |
| `POST /v1/jobs/check` | the body of a new job; 200 with what each side can do, and the warnings of section 9, "Texts". Asks the servers |
| `POST /v1/jobs` | 201; without a name, it is the comparison of the same two sides again if there is one, with the new options. With `?unseen=true`, for `--yes`, it is refused already where the `compare` after it would be, or a script that does nothing would still have changed what the comparison does. 400 `bad_request` with the field that is wrong; 409 `exists` for the name; 422 `cannot_write` if a side that has to change cannot be written |
| `PATCH /v1/jobs/{id}` | everything but the sides: another side is another job. A field that is missing stays as it is, and `null` takes it away. 409 `in_use` while a run works |
| `DELETE /v1/jobs/{id}` | 204; the job, its memory and its runs go. What it has put into the trash stays there. 409 `in_use` with `details.run` while a run works, or if it was paused in the middle of its work: its report says what is missing at the target, so somebody has to cancel or finish it first. With `?give_up=true`, a run of it that was cancelled and still waits for a server is given up first, as below |
| `POST /v1/jobs/{id}/pause`, `/resume` | the schedule |
| `POST /v1/jobs/{id}/ask` `{paths}` | 200 with the job; the lines that were "left like this" go, all of them without `paths` |
| `POST /v1/jobs/{id}/compare` `{unseen}` | 201 with the run. With `unseen`, for `--yes`, it is a run without a person (section 7): it does not wait for a `start`, and the job does not become `seen`. 409 `in_use` with `details.run` if one is at work; a plan that waits is replaced, but with `unseen` it is 409 `needs_answer` with `details.run` if somebody has made choices in it and touched it in the last day |
| `GET /v1/runs?job=&cursor=`, `GET /v1/runs/{id}` | newest first; one |
| `GET /v1/runs/{id}/entries?group=&to=&folder=&state=&cursor=` | one page of 200 rows, by path |
| `POST /v1/runs/{id}/choose` `{ids}` or `{group, to, folder}`, `{choice}` | 200 with the run and its new numbers; 400 for a choice that an entry does not have |
| `POST /v1/runs/{id}/start` `{seen, accept, hold}` | 200. 409 `changed` if the plan is not the one of `seen` any more; 409 `needs_answer` with `details.brakes` if a brake has no answer |
| `POST /v1/runs/{id}/pause`, `/resume`, `/cancel` | 200, also if asked twice |
| `POST /v1/runs/{id}/cancel` `{give_up: true}` | 200; a run that was cancelled does not wait any more for a server that has not answered (section 8). 409 `changed` if it was not cancelled |
| `POST /v1/runs/{id}/undo` | slice 3; 201 with a run that waits for a person |
| `GET /v1/jobs/{id}/versions?path=&cursor=` | slice 3; entries of the trash, the newest first, and what lies there without an entry |
| `GET /v1/trash?run=` | new parameter: what a run has put there |
| `GET /v1/transfers?run=` | the parts of a run. Without `run`, neither the list nor the events `transfer` and `transfer_removed` have parts, and nobody can pause, retry or remove one of them. Who shows a run asks again after an event `run`, and who shows a folder or the trash after the end of one. If a part is in the way of another transfer, that is refused with `details.run`, and not with the id of the part |
| `DELETE /v1/connections/{id}` | new: 409 `in_use`, also with `force`, with `details.jobs` as long as a saved job has a side there, or with `details.run` as long as a run is open that has one. This is asked before the transfers. A connection that is to lead somewhere else is `in_use` too, with `details.uses.jobs`, until somebody says that the same files are there |
| events | `job`, `job_removed`, `run`; at most four in a second for one run |

`Run.pausing` is true from a pause until the last server has answered. Until then, `state` is still `looking` or `working`.

`look.equal` counts the files that are the same: those that the lists show as such, and those of which only the plan or their content could say it, such as a file that was saved in the seconds before the look, because a list is no proof for that one. Without these, "There is no new difference" said that somebody had left something (*tried*).

In the mode `copy`, nobody reads a folder that only B has. `GroupCount.folders` says how many of the "files" of a group are such folders, and the page and the commands say it beside the number of files of that side: "13 files, not counting what is in 1 folder that only it has". Otherwise a full backup has "0 files", which looks like a wrong direction. A look that has not come to its end has no numbers and no "There is no difference".

While a run waits for a server, `reason.message` begins with the name of that connection, because a run can have two of them. That holds for its parts too: there the queue names in `details.connection` which connection is out of order, and the run takes that away again if it is one of its sides, because it stands for a server on the way everywhere else. Only an error that costs an attempt, and closes no gate, comes without a name.

`undo` and `versions` come with slice 3. A run says the mode with which it was begun (`Run.mode`), because the job can have another one before somebody begins the work. After `hold`, `steps.total` and `bytes.total` still count what the brake holds back, so the page shows no share of the whole for such a run.

**The choices of an entry** (`choose`). The first one holds until somebody says something else; `nothing` means that the entry stays as it is and is asked about again. It is a word of its own in the API, so a request that lacks its choice is no choice:

| Group | Choices |
|---|---|
| `new`, `returns`, `moved` | `do`, `leave`, `never` |
| `changed`, `gone`, `only_there`, `kind`, and `older` and `other_changed` where the table has a step | `do`, `leave` |
| `older` and `other_changed` where the file stays | `nothing`, `do`, `leave` |
| `gone` and `only_there` in `copy`; `left` | none; `never` if a name is the reason |
| `conflict` | `nothing` (`both` with `keep_both`), `both`, `a`, `b`, `newer`, `leave`; without `both` and `newer` for a file against a folder |
| `unclear` | `nothing`, `same`, `leave`; in one direction also `do`, which copies A over B; in both also `both`, `a`, `b` |
| all rows with a file of the same size at both sides | also `read` |

A choice that something else stops is taken, and the entry still shows `nothing`, although that is not one of its choices: a file in a folder that is left beside a file, for example. A choice for a group is one for each folder in it with all that is in it, so taking back such a folder takes back its files. What somebody has left out by itself stays left out then, and so does the folder around it.

What the choices mean is in section 5, and `never` in section 3. A choice for something below a folder settles the folders around it again, up to the root, and with them the numbers and the brakes, in the same transaction. So a folder that would go as a whole stays if one file in it stays.

*Refused with 400,* with the field: two sides that are one place, or one inside of the other, by `Covers` or else in one connection; a trash or a folder in one; `keep` in the modes `both` and `merge`; a place of the engine, or on this computer a folder with one in it, if this side can change; a folder that shows a server (`volumes.md`): the job has to name the connection; one that only shows what the system does; the list of the drives of Windows, and the root of a connection that shows several folders side by side; if this side can change, the list of all shares or buckets of a server; the folder for files that a page hands over, because they are deleted afterwards; and if this side can change, a folder with the files of an encrypted one as they are stored: the job has to name that one, or everybody could read what comes there (`Places.Exposes`). A side is a folder, so if its last name is a link, it is what that leads to: a mirror of `docs` into a link to `docs/old` would otherwise have deleted its own original (*tried*). For two connections to one server nobody can say it from the paths. Then the check of a replacement finds it (`proveApart`), and a folder that is the other side itself is left out by its list, or stops the run if the target is in the original (section 3). If both sides are the same folder, there is no difference, and so no step.

**Commands**

```
filebridge compare ORIGINAL TARGET [--delete-extra | --merge | --both] [--leave-out PATTERN]... [--only-look] [--yes] [--give-up-after TIME]
  Documents: 12,411 files, the newest from today 14:03. NAS: 13,603 files, the newest from 3 March.
  12,359 files are the same.
  40 changed files: replace them in NAS, 1.2 GB
  12 new files: copy them to NAS, 88 MB
  1,204 files that are only in NAS: delete them there
  2 links are not copied: bin/run, bin/stop

  STOP: 1,204 files are 9 % of NAS, and more than 1,000. They would go to the trash of NAS. The first ones: photos/2019/a.jpg, …
  Leave these files alone for now, and do only the rest with: filebridge runs start r_ab12 --hold many_deleted
  Copy 12 files to NAS, replace 40 there and delete 1,204 there with: filebridge runs start r_ab12 --accept many_deleted
filebridge jobs [list]                      name, sides, next run, last result, what needs you
filebridge jobs add NAME A B [--delete-extra | --merge | --both] [--leave-out PATTERN]... [--with-system-files] [--may-delete N] [--keep-both]
                             [--at 03:00 [--on mon,fri] | --every 60] [--on-change] [--keep-days 30 --keep-versions 3]
filebridge jobs change NAME [the options of add] [--name NEW] [--copy] [--by-hand] [--keep-all] [--take-in PATTERN]...
filebridge jobs show | rm | pause | resume NAME
filebridge run NAME [--only-look] [--yes] [--give-up-after TIME]
filebridge runs NAME                        what each run has done
filebridge runs show RUN [--group GROUP]    the entries, each side with its time and size
filebridge runs choose RUN (--group GROUP | PATH...) (--do | --leave | --never | --read | --same | --both | --use first|second|newer)
filebridge runs start RUN [--accept BRAKE]... [--hold BRAKE]... [--give-up-after TIME]
filebridge runs pause | resume | cancel RUN
filebridge runs cancel RUN --give-up [--yes]   the server never comes back; also: jobs rm NAME --give-up [--yes]
filebridge versions NAME PATH               slice 3
```

- Sides are written as for `cp`: `ID:PATH`, or a path of this computer. But `cp` puts a folder into the target, and `compare` looks at the two folders themselves. The help says so: after `cp ~/Pictures NAS:backup` the other side is `backup/Pictures`, and with `backup` every photo would be new (*tried*).
- `--delete-extra` is the mode `mirror`. The word "mirror" is not used, because in Cyberduck it means both directions without deleting (*read*); that is `--merge` here.
- What the commands print has the name of a connection, as in `NAS:backup`, which each command takes. It is the ID if two connections have that name, or if it could be read as something else. In `--json`, the sides have the IDs, and `a_name` and `b_name` stand beside them.
- NAME is that of a job in any case, or the ID of a comparison that nobody has saved. `jobs` lists these too, so somebody can name one (`jobs change ID --name NAME`) or remove it.
- After a STOP nobody is asked, also at a terminal: the command names the two ways to go on, `--accept` and, if a part can wait, `--hold`. The line with `--accept` says what it would do, with the side and the numbers, as the button of the page does: people take the last line (*tried*).
- `--give-up-after` is that of `cp` (`engine.md`, section 2), with the exit code 5. When the time is over, the command does the same as after a Ctrl+C: a look ends, and work that has begun is paused. The next command with `--yes` for the same two folders goes on with a paused run if a command with `--yes` has begun it, waits for its end, and compares again after that, because the old plan does not have what is new since. Otherwise one night in which the server was away would block all nights after it (*tried*). What a person has begun and paused stays as it is, and the error says how to go on. If the server has not answered yet what it was asked for before the pause, the run is still at work for everybody else; `Run.pausing` says so, and `resume` takes the pause back.
- Ctrl+C ends a look, which has changed nothing, and pauses the work. While the files of a plan are read (`--read`), it only ends the command: the choices in the plan stay.
- After a pause, or if a run ends in the middle, the command names each file whose place was made free and whose new version has not come, with the command that puts the old one back. The page does that too, also for a copy that has failed after that.
- `trash --run RUN` shows what a run has put into the trash, `trash restore --run RUN` puts back what it has deleted, as the button of the report does, and says that this is the target and not the original, and `trash empty --run RUN` deletes only that for good.
- In `runs choose`, the path of a folder without an entry of its own is about everything in it that has this choice.
- `jobs change` changes only what it names. `--copy`, `--by-hand`, `--keep-all` and `--take-in` take back the mode, the schedule, `keep` and a pattern.
- Without a terminal and without `--yes`, `compare` and `run` only look. With `--yes` they begin a run without a person (section 7). Only a "yes" at the terminal and `runs start` stand for somebody who has seen the plan, and only `runs start` answers a brake, for one plan, once.
- *Exit codes:* 0, nothing is left to do; 1, stopped, or a step has failed; 4, as for `cp`: nothing has failed, but there are differences that nobody has decided, or entries that need somebody, or the original has no file at all although the target has some, or `--yes` has found a plan in which somebody has made choices, and names it with the commands that begin and end it; 5, the time of `--give-up-after` was over first. So a script never takes a run for complete that is not.

**Screens**
1. *Files:* "Compare…" between the panes. The dialog asks first "Which one is the original?" with both folders, and then what shall happen, with the texts below, because these name the two sides. `copy` is chosen until somebody takes another one, and so is the folder on this computer, or the left one between two of a kind, but never one that is empty beside one that is not. The pane that was used last says nothing: people open the original first and then the folder for the copy, and with that one as the original they read "Done" and had no backup (*tried*). If the two have different names, the dialog says that no folder with the name of the original is made in the target. If one folder is selected in a pane, and nothing else, that folder is meant, and not the open one. The title says so, and if the other pane has only an open folder, the first question is whether its folder of the same name is meant, which is chosen, or the open one itself. If there is none, the first answer is "Make “Pictures” in Backup (NAS) and compare with it": then the selected folder is the original, because the new one has nothing. Button: "Compare", or "Make “Pictures” and compare".
2. *The look:* "Comparing: 12,400 folders read, at least 3,100 to go. 412,000 files so far, 214 differences." With a slow folder: "Reading “photos/raw” for 40 seconds, 120,000 names so far." There is no per cent, because nobody knows the total. The differences found so far can be opened already.
3. *The plan:* first both sides with their number of files and their newest date, and "Swap the two" as long as the comparison has no name: a wrong direction is the most common cause in the reports we have read. If one side has a folder with the name of the other side, and the two have no other name in common, it says so (`Run.Notes`): "“backup (NAS)” has a folder “Pictures”. Did you mean that one?" Then the brakes. Then the groups, one line each, with number and size, opened as a tree with a box for each entry; only what differs is shown. Then the button.
4. *The run:* what each part does, as in Transfers, then the report: what was done, with the same numbers as on the button; the groups of which nothing was done; done, failed and not changed, each as a list; "Put back the 1,204 deleted files in NAS" if there are any, by the routes of the trash, with the hint that they do not come back in Documents; a link to the old versions of what was replaced; and "Undo this run…" (slice 3). If the original has no file at all, the title is "Nothing was copied: the original is empty", and never "Done".
5. *Jobs,* a new page: for each job its sides, when it runs next, how the last run has ended, what it needs, "Compare", "Change…", "Get files back from NAS…" and "Old versions". "Get files back" opens a comparison without a name, with the sides swapped and in the mode `copy`; it stands also at the groups `gone` and `only_there` and at the brake `empty`. The navigation shows "Jobs (2)" if two jobs need somebody. The empty page says: "To back up a folder, or to keep two folders the same, open both in Files and press “Compare…”. The comparison can then be saved as a job."
6. *The dialog of a job,* for "Save as a job…" and "Change…", in this order: the name; what shall happen; what is left out, one pattern in each line, with the number of the last look beside it; when it runs: "Only when I begin it", "Every day at…" with the days of the week, "Every … minutes", and "Soon after a change on this computer"; how long old versions stay. Under "More": "Stop if more than … files would be deleted", "Keep both versions in a conflict", "Also files that computers make by themselves". Below are the warnings of the check. A field comes with its slice (section 12).

**Texts.** `Documents` and `NAS` stand for the names of the two sides, by the rule of section 2.

| Where | Text |
|---|---|
| `copy`, `mirror` | "NAS gets what is new and changed. Nothing is deleted there." / "NAS becomes like Documents. What is only in NAS goes to the trash there." |
| `mirror` with `keep`, in the dialog and by `jobs add` | "What you delete in Documents is deleted in NAS too, and is gone there for good after 30 days. If you delete here to make room, choose “Nothing is deleted there”." |
| `merge`, `both` | "Each gets what is new and changed in the other. Nothing is deleted." / "Each gets all changes of the other, also deletions." |
| `new`, `changed` | "12 new files: copy them to NAS" / "40 changed files: replace them in NAS" |
| `moved` | "30 files have another name or place: rename them in NAS" |
| `gone`, `only_there` | "12 files were deleted in Documents: delete them in NAS" / "1,204 files are only in NAS: delete them there" / "…: they stay". With folders that nobody has read, "2 files and 1 folder are gone from Documents": one of them can just have another name |
| `kind` | "“notes” is a file in Documents and a folder in NAS: the folder goes to the trash of NAS" |
| `older` | "3 files are newer in NAS: replace them with the older ones" / "…: they stay" |
| `other_changed` | "2 files were changed in NAS: replace them with those of Documents" / "…: they stay" |
| `returns` | "1 file is missing in NAS, where it was deleted: it comes back" |
| `conflict`, `unclear` | "4 files are different at the two sides, and no rule says which one is right" / "7 files have the same size, and nobody can tell whether they are the same" |
| `left` | "5 things cannot be compared or copied", each with its reason |
| Buttons | "Copy 12 files to NAS", "Copy 12 files to NAS, replace 40 there and delete 1,204 there", "Copy 52 files in both directions and delete 3", "Not this time", "Leave it in NAS", "Leave it", "Never copy this", "Take it in again", "Keep both", "Use the newer one of each", "Use the one from NAS", "Compare the content (3.1 GB)", "They are the same", "Save as a job…", "Compare again" |
| Never | "Sync", "OK", "Go on anyway", or a button without the side and the number, if something is deleted or replaced |
| nothing is left to do | "Nothing would be changed with these choices.", "Only then does filebridge remember what you have said here.", and the button "End without changes"; if a brake is held, "Go on with these answers" |
| `empty` | "Documents is empty." / "None of the 12,411 files of the last run is in Documents." and "If you go on, 13,603 files in NAS go to its trash. Is the disk there?" |
| `many_deleted` | "1,204 of 13,603 files in NAS would go to its trash. The first ones: …" The command has a sentence of its own, see its example |
| `emptied_folder` | "“photos/2019” in Documents had 212 files at the last run, and none of them is there now. Is a disk missing?" |
| `went_back` | "NAS shows older versions of 40 files than at the last run. Was it restored from a backup? If you go on, they replace those in Documents." |
| `other_side` | "Documents is on another disk than at the last run, on 26 December. If that disk is not connected, connect it and compare again. If this is the right one now, choose “This is the right disk”." |
| `other_side`, if nobody can say it | "None of the 5 files that Documents had at the last run is as it was, and nothing tells this disk from others. If it is not the right one, connect that one and compare again. If it is, choose “This is the right disk”." |
| the same three, but only held from an earlier run | "Documents was empty in an earlier comparison.", "In an earlier comparison, “music” in Documents had lost all of its 12 files. If you go on, what waits because of that goes to the trash of NAS." What the condition says is not true any more then, and with some of the files back, the old sentence said that none of them was there (*tried*) |
| `many_replaced` | "9,100 of 12,411 files in NAS would be replaced. If you have not changed so many, look at some of them in Documents first: a program can have damaged them." |
| `no_room` | "40 GB are to be copied, and NAS has 12 GB left. Old versions in the trash take up 31 GB." |
| two jobs that change one folder, or each the original of the other | "“Photos” changes the same folder in NAS. Each of the two jobs can undo what the other has done." |
| what a job needs | "4 files or folders need you", because a folder with all that is in it is one of them / "The original is empty, so nothing was copied" / "Stopped. There is not enough room" / "Waits for the password of NAS since 3 March" / "Stopped: Documents is not there" / "Does not run by itself until you have looked at it once" / "The last complete run was 12 days ago" |
| a run that has ended and waits | "It waits for the last answer of a server", and the button "End it without waiting". The question has the sentences of section 8, and "All of that counts as failed then, and the report says where to look for it. The next comparison shows what is there." |
| the first run in both directions | "There is no memory yet, so files that were deleted or renamed at one side come back." |
| warnings of a check | "NAS does not say what is gone, so this job never deletes anything in Documents." / "A change that keeps the size of a file cannot be seen on NAS." / "Files in NAS cannot be replaced, so only new ones are copied." / "Old versions in NAS can only be deleted with another program, so they become more and more." / "Rights, owners and links are not copied." |
| `changed` at a step | "“a.txt” was changed in NAS after the comparison, so it was not replaced" / "“a.txt” is in Documents again, so it stays in NAS" |

New error code: `needs_answer`. New in `details`: `brakes`, `run`, `jobs`.

## 10. Limits

| What | Numbers |
|---|---|
| **A million files** in 20,000 folders: the memory | 30 to 95 MiB, by what their prints hold; up to 44 s to write all of it, 5 s to read it (*measured*) |
| … a plan in which every file differs | 160 to 370 MiB; 9 to 12 s to write; 0.4 to 0.8 s to count its groups, 0.14 s to look for renames, 1 ms for one page. With 80,000 files in folders that got another name, settling takes 11 s. A choice for 900,000 rows takes 3 s, in which the queue waits (*measured*) |
| … the parts in the table `items` | at most 2,000 rows at a time, and not a million with 290 MiB |
| … in memory | the lists of up to four folders for each connection, a few MiB; all paths in one table would be 172 MiB for each side (*measured*), so there is none |
| The database file | never gets smaller. Its free pages are used again, and cost nothing when the engine starts: 1 ms in place of 2.8 s for a full plan (*tried*) |
| **The look over SFTP** at 20 ms, 20,000 folders | about 16 minutes with four lists at a time, 40 with one. Four requests for each folder of up to 100 names (*measured*) |
| … over WebDAV | about 5 minutes: rclone waits 10 ms after each request (*read*) |
| … in an object store | one request for each folder. From slice 3 one for each 1,000 files (`Files.Tree`): each night 20,000 requests less, which cost money |
| **The work,** a small file over SFTP | 25 requests if it is new, 43 if it replaces one, 9 if it is deleted (*measured*), and one more for the look before. A folder that goes as a whole costs one deletion and one more look at it. In an object store, each deleted file costs about nine requests (`objects.md`) |
| **10,000 small files** in 200 folders, the built program and OpenSSH on one computer | the first look 0.3 s, the copies 13 s, a look that finds nothing 0.1 s, 2,000 deletions 2 s; 260 MiB after the copies, as after a plain copy, and 410 MiB after the deletions (*measured*) |
| **A folder with 300,000 names** | about 220 MiB in memory for both lists and the lines, with stamps and names of 25 characters (*measured*), and 4 s to write if all of them differ; 92 s over SFTP at 20 ms. At 80 ms the list ends today with `remote_timeout` after two and a half minutes, each time (*tried*). So a look lists with `queue.WithNews`: as long as names come, there is no limit but that of 5 million names. A page of a store without any name is no sign of life |
| **200 levels** | each path is stored once in `folders`, and rows have only the name |
| The report | all rows of the last run; of older ones what was deleted, replaced, renamed or has failed, up to 100,000 rows for each job |
| The runs of a job | the newest 500, all of the last 30 days, and of the older ones those with something in a trash, the last complete one, the last one that nobody has cancelled, and the last one that has renamed a file or was refused that. `Runs.older_gone` says that others were there (`jobs.runs_gone`) |

A copy of a million small files takes many hours by its requests alone. The plan says how many files there are, and the page shows files and not only bytes.

## 11. The contract

The code is the contract. All of it is there, with comments that say what each function has to do, and it builds. What nobody has filled yet returns `errors.ErrUnsupported`. `internal/compare` has the rules as pure functions. `internal/jobs` has the runs, and imports `compare`, `names`, `queue`, `state` and `wire`, and no rclone. The queue does not know jobs: it gets parts, and asks `Checks`. From `compare` it only takes `Saved`.

| Package | What is in it |
|---|---|
| `internal/wire/jobs.go` | every type of the API, the events, and `RunOrigin`. New elsewhere: `Entry.Stamp` and `Entry.Hash`, `needs_answer`, `Details.Brakes`, `Run` and `Jobs`, `Uses.Jobs`, `TrashFilter.Run` |
| `internal/compare` | complete, with a model |
| `internal/state` | the tables (`jobTables`, and `goneColumn` for the runs that are not kept) |
| `internal/queue/part.go` | `Part`, `Thing`, `Result`, `Checks`, `Facts`, `Disk`, `WithNews`, and the calls `Use`, `Told`, `Parts`, `AddPart`, `TakePart`, `Reach`; in `giveup.go` `GiveUp` and `Unanswered` |
| `internal/queue/files.go` | `Files` has `Facts`, `Disks` and `Detail`, and `Receipt` has `Shown` |
| `internal/rcl/transfer/{facts,disks,detail}.go` | the same for the servers |
| `internal/engine/{through,own,drives}.go` | their translation, complete |
| `internal/engine/jobs.go` | `compared`, which are the files as a run sees them, what no job can have as a side, and who keeps a connection |
| `internal/jobs` | the service. `rows.go` has the rows of the tables, `sides.go` the names of the sides in sentences, `words.go` the words of the API; these three are complete |
| `internal/api/jobs.go` | the routes, with what they refuse without the service; complete |
| `ui/src/engine/types.ts`, `ui/src/fake/jobs.ts` | the types, compared with those of Go by a test, and what a fake engine has of a job and a run |

**What has changed since the first draft of this contract,** and why:
- *No column `transfers.run` and no `Transfer.Run`.* `transfers.origin` came with the drops and says who has made a transfer and waits for its end. A part has `run:<id>` there.
- *No `Files.Digest`.* `Files.SHA256` came with the volumes and does the same. What was missing is how far it is: `queue.WithNews` says that, for a long list as well as for a large file.
- *`Files.IsLink` is the one that was there.* It says no where a server does not tell, and gets the name of something in the folder.
- *No `Files.Tree` yet.* Only slice 3 needs it, and each layer would have to translate it.
- *`jobs.Files` has `Lists`, `MayBeSide`, `KeepsOut` and `User`,* and all of `queue.Places`. These are questions about connections, about places of the engine and about what the system shows, so `internal/engine` answers them.
- *`jobs.Queue` is an interface,* so that the runs can be built and tested beside the parts.
- *A part knows the root of the other side* (`Part.Other`, `transfers.other`). Right before a deletion the other side is asked, so each step needs both servers, and a part waits at once if one of them is away.
- *`Inside` has `HoldsA` and `HoldsB`.* In the mode `copy` everything in B stays anyway, so nobody could tell whether a folder can go if somebody chooses that.
- *`trash.job` and `trash.run` are the ids* and no numbers, as `trash.transfer_id` is, so the queue can choose by them and need not know the table of the runs.
- *`choice` has the word `nothing`.* An empty text would be a request that has forgotten its choice.
- *`Service.Subscribe`* takes the place of `Config.Notify`, as for the volumes and the transfers.

**Who writes what in the database.** Each column has one writer:

| Columns | Who |
|---|---|
| `jobs`; `runs.stage`, `starts`, `paused`, `result`, `reason`, `waits_since`, `choices`, `touched_at`, `gives_up`, in `numbers` `NeedsYou`, and the answers in `brakes`; `entries.choice`, when somebody has chosen | the service (`service.go`, `requests.go`) |
| `folders`, but for `inside`; `runs.a_is`, `b_is`, `clocks`, and in `numbers` `Look` and the facts; the rows of `entries` with `a`, `b`, `line`, `kind`, `size` and a first `trace` | the look (`look.go`) |
| `folders.inside`, worked out anew each time from `looked` and from the entries; of an entry `grp`, `step`, `side`, `other`, `whole`, `trace`, `choices` and its first `choice`, and in `a` and `b` the state after a shifted clock and `Why` of the group `left`; the rest of `numbers` with `Steps.Total`; `brakes`, `notes`; `jobs.held`, but for what is accepted | settling (`settle*.go`; its head says what each column means) |
| of an entry `state`, `transfer` and `result`; in `numbers` `Steps.Done` and `Failed`; `job`, `run`, `job_age` and `now_path` of `trash` | the work (`work.go`) |
| `memory`, `entries.noted`; `jobs.a_is` and `b_is` with the first line | the look for what is the same, and closing (`memory.go`) |
| `items.entry` and `result` | the queue (`part.go`) |

**What came while it was built:** `LookProgress.NowNames`, `NowSince` and `LeftOut` (what each pattern has left out), `RunEntry.Along` (files that a computer has made by itself, and that go with a folder), `compare.Which`, and `folders.along_a` and `along_b`. `Service.Uses` also returns the comparisons without a name: if a connection leads to other files, their memory is wrong, too.

**Rules for all functions of a stage.** It returns nil when the stage is done. It can be called again after a crash at any point. It returns the error of its context when it has to end. An error of `wire` makes the run `stopped` with this reason. Every question to a server goes through `Service.reach`, so that the run says for what it waits. An error that nobody knows (`remote_error`) is asked about once more after five seconds, before it counts: a broken connection of an FTP server had ended a whole run, and left a folder out of another one (*tried*).

- `folders` and `entries` of a run go when they are not needed for a report any more, up to 10,000 rows in one transaction.
- A row of `memory` is written only if a line in it changes. A night in which nothing has changed writes nothing there.

**For slice 3,** and not in the code yet: `Service.Undo` with its route, `GET /v1/jobs/{id}/versions`, `Files.Tree(ctx, at, each func(folder string, l wire.Listing) error)`, which lists everything below a folder with as few requests as the service allows, and in `jobs.Config` a function that watches the folders of this computer. The tables have all that these need.

## 12. The work

### Slice 1: compare, `copy` and `mirror`, by hand

It refuses with 400, and with the field: the modes `both` and `merge`, `schedule`, `keep` and `keep_both` (`jobs.refuse`). The dialog of a job has the name, the mode, the patterns, the limit and the system files.

**It is done.** The parts, each of which was built on fakes of the others:

| What | Files | Tests that prove the rules |
|---|---|---|
| the look and the memory | `internal/jobs/{look,memory}.go` | every row of "What a list proves"; the engine ends after any transaction, and the rows are the same; a disk that stays away writes no line, and neither does another user; what a rule leaves out stands in `folders.looked`; a link that leads back at A, at B and at both; a side that is inside of the other through a second connection, in both ways; 300,000 names in one folder, and a million files, with a limit for the memory of the test; as many lists as `Lists` says, for two connections to one server too; a memory that is folded twice; lines of a folder that is at neither side; a result with a time that is more exact than the list |
| the parts in the queue | `internal/queue/*` | the old file is another one, the free name is taken, the thing is there again: `changed`, once, and never `name (2)`; a part and its rows are never without each other; a part that is made in a transaction which ends late begins at once; a crash in a part, and nothing goes on before `Use`; `Before` with a lost connection; `After` that finds something new; `in_use` in both directions, also with a program that has saved something there, and none between parts of one run; one wrong password for a run and a volume is sent once; a cancelled part with a rename whose answer is lost; a server that goes away for good at each point of each kind of step, with every end that a person can give it then; the tests of the queue as they are |
| the servers | `internal/rcl/*`, `internal/rcl/transfer/*` | for each kind of server of the tests, also through an encrypted folder: the print of a copy right after it, in the next list and after a rename; stamps without one request more; `Facts` against what the server does; `Detail` never makes a list, and finds what Samba hides with `hide unreadable`; a disk that is unmounted, mounted again, and another one in its place, on Linux, and what macOS and Windows say; `WithNews` with a list of 300,000 names that takes five minutes, and with a large file |
| the service | `internal/jobs/{service,requests,check}.go` | the loop with stages that a test replaces: an end at any moment, three times in one stage, an error of `wire`, a pause and a cancel in each stage, a run that waits; `start` with an old `seen`, with and without `accept` and `hold`; `compare` with `unseen`; a choice for a group and for a folder; a change with a missing field and with `null`; two jobs with a common folder that both read, and one that writes; each value of `Job.Needs`; at most four events in a second |
| the plan | `internal/jobs/{settle,content,clean}.go` | rows written by hand: a disk of 2-second steps where only 15 of 5,000 files differ; a shifted clock; two equal files and one that is gone are no rename, and neither is one that `Meet` refuses; `b.txt` becomes `A.txt` beside `a.txt`, and nothing is deleted; one file at depth 3 is left out of a folder that goes, and taken in again; a line that somebody has "left like this"; links on the way; each brake, a brake that is held in three runs, and one whose numbers have become smaller; a folder on which a connection is built; two files of one size are read, and only a line is written; a million rows |
| the work, and then all of it with real files | `internal/jobs/{work,checks}.go`, `internal/jobs/join_test.go` | the order of the steps; the last deletion of a part is held up, and its copies do not begin; the last copy fails, and nothing with its trace is deleted; a list that hides names, against the ten questions; a pause frees all places; and questions 1 to 8 |
| the engine, the rest of the API, the commands | `internal/engine/jobs.go` and what it needs beside it, `internal/connection/*`, `internal/api/routes.go`, `internal/client/*`, `cmd/filebridge/{compare,jobs,runs}.go` | what no job may have as a side, each way to write its path; a connection with a job, and with a comparison without a name at work, also with `force`, and one that shall lead elsewhere; nobody pauses, retries or removes a part; `GET /v1/transfers?run=`; exit codes; output without a terminal; and question 9 |
| the screens and their fake engine | `ui/*` | every text and every dialog of section 9; no button without side and number; a plan with a million rows; a run that waits for a password; and question 10 |

**All of it together.** `TestMeet` in `internal/jobs` plays with everything that is real but the engine: the look, the plan, choices, the queue, the work, and files on this computer, over SFTP and WebDAV and in an S3 server of the tests. `internal/engine/jobs_work_test.go` has runs through encrypted folders, also one in another one, an alias and a combine, several side by side, and one with a server that stops to answer. Ten tests were written before the work, each a question that none of the parts could answer alone: `TestJoin…` in `internal/jobs/join_test.go` (1 to 8) and in `internal/engine/jobs_join_test.go` (9), and the first one in `ui/e2e/fake.jobs.spec.ts` (10).

**With the built program,** in `internal/acceptance/jobs_test.go`, `jobs_linux_test.go` and `jobs_browser_test.go`, which are a part of their own in the CI: OpenSSH, Samba, vsftpd, Apache, the S3 server of the tests, an encrypted folder and this computer, each once as the original and once as the target. `engine.md`, section 13, says what they do. Their question is that of the model: *is every content that was there still somewhere, and does the plan say the truth?*

### Slice 2: `both` and `merge`

First one person: the choices `both`, `a`, `b` and `newer` in the service and the commands, and the model with a person who chooses at random. Then three: conflicts, "Keep both" as two steps (`internal/jobs/choices.go`); the screens; the acceptance tests in all pairs, with edits at both sides between any two steps, and with two engines that use one server.

### Slice 3: the schedule and old versions

First one person: `Schedule` and `Keep` in the service, `Undo` and the route of the versions, `Files.Tree` in all layers, the columns that are used now. Then four: the clock, sleep, waiting for each other (`internal/jobs/schedule.go`), with a clock of the test: both changes of summer time, a clock that jumps a year ahead and back, after which the job runs on the next day; a server that stays away beside a second job with the same original; 20 jobs at the same time. Changes on this computer (`internal/watch`), with editors that save by renaming, 1,000,000 files, and a queue of the system that overflows. Old versions and undoing (`internal/jobs/{keep,undo}.go`): nothing is erased that a rule does not name, with every mix of days, numbers and clocks, after a rename, and after a copy that has failed for 40 nights. `Files.Tree` for the stores, against the lists folder by folder, and the screens of the slice.

**What slice 1 must already have for them:** the prints, spellings and "left" lines of both sides in the memory; `job`, `run`, `job_age` and `now_path` in the trash; the brakes that are held; the results of each entry, which `undo` needs; and `by` in a run.

## 13. At the end

### Accepted risks

- *Links behind WebDAV and old Samba servers.* Nobody can say that a folder there is a link. A deletion in it then changes the folder to which it leads. The file goes to a trash in that folder, and can be put back.
- *Between the look at the disk of a target and the request after it,* somebody can pull the disk out. Then a folder is made in the place of the disk, or a copy begins there. No file gets its name there, and with the disk everything is done again (*tried*: 3 of 60 times).
- *Between the last look and the rename* there is one request. What somebody writes in this time to a file that is deleted goes along to the trash. A file that is replaced is compared once more by `Files.Replace`.
- *A server that lies* can make a whole side look empty or gone. The brakes and the trash are what is left.
- *A saved job acts after the web session has ended* in which it was made. It can do nothing that the session could not.
- *A server that was put back to an older state* shows that only by files that are older now. If only new files were made since, both directions delete them at the other side, as long as they are few enough for `many_deleted`. They are in its trash, and no `keep` takes them away in this mode.
- *A disk that goes away at a server while a part is at work.* Nobody notices it if the folder of its mount point stays. What goes into the root then lands below it. In one direction the next run copies it again. In both directions it would look like a deletion, so slice 2 needs an answer.
- *In a bucket that keeps versions,* a deletion that had begun before a crash goes on without a new question. The version stays, and can be put back.
- *Requests cost money* in some object stores. The plan shows the number of files, and never a price.

### What was tried, and what was not

*Tried,* with programs outside of the repository, but for the second model:
- **A model** of sections 3, 4 and 5 with 1,100 lines of Go: two sides with other steps of time, with and without kept times and case; random edits, also between any two steps; restored files with old times; lists that fail or lack names; a run that ends anywhere, also before the last result is saved; a lost memory; a person who leaves out steps or keeps both. After each step no content was gone from both sides and the trash; nothing was deleted that was still at the other side or had just been written; and in the end the next plan was empty and, except in `copy`, both sides were the same. In 600,000 worlds with 4.5 million steps, 150,000 for each mode, this held. It found two mistakes in earlier rules, which are named in section 4. With one rule broken on purpose it noticed each time: no comparison of the old file, no look into a folder, the newer file wins, left out files that do not count, two names that become one. An incomplete list that counts as complete was caught by the question before the deletion; with both rules broken, files were lost. Then the model got sides whose lists prove nothing, runs without a person, copies that are left out for one run only, and a person who leaves out one file of a folder that goes. In 100,000 more worlds for each mode nothing was lost, and with rule 6 broken it noticed that.
- **A second model,** `internal/compare/model_test.go`, written from this text by somebody who had not seen the rules, and then played with the real ones: 5.5 million worlds in eleven minutes, over all four modes, now also with object stores, links, names that a side cannot have, patterns, and a file against a folder. 15 of them stopped, each because of a slip in the model and not in the rules, and they pass since. It found what sections 3 to 5 say about the lines below a folder that is gone, about `d/a` that becomes `d`, and about a result that is lost. With 37 rules broken on purpose, one at a time, it noticed each within 10,000 worlds. After that it got object stores whose lists have no times, and asks also beside a side that proves nothing whether a line stays for something that is gone. Both questions found a mistake that the rules and the model had shared, about the stamp after a rename and about the lines below a folder; section 4 has them.
- *The database:* a plan with a million rows, the search for renames in it, the check at the start with free pages.
- *Times:* 20,000 made-up sides with six steps from 100 ns to 2 s, five shifts, and some files that were edited since: the step and the shift were right each time.
- *Many nights:* a second model with one run without a person each night, `keep`, the brakes and wrong clocks, in 300 worlds of 90 nights for each case: `mirror` and `both`, with and without edits at the target, with and without clocks that jump by years. With the rules of sections 6 and 7 no content was lost, and no old version went before its days, but for one day for each jump. Without rule 6 for runs that nobody watches, every world lost something. Disks that are not mounted, a brake that new files would let go, and a server that went back were single scenes in it.
- *Real archives:* three public packages, before and after an update, with the size, the time and the last name of each file. *A clock against files that are written anew:* 30 files with the time of midnight, 25 of a nightly job, and a real shift; later also one file for each minute of an hour and one for each hour of ten days, which had counted as a shifted clock. *Samba* with `hide unreadable`, asked with a list and for one name.
- *Disks:* the entry in the table of mounts before a mount, with a disk, after the unmount and with another disk at the same place; 20,000 folders watched.
- *Today's queue* with parts as section 4 has them, over the servers of its own tests: new folders and files on two levels, renames into other folders, and deletions, each as an item with `parent` 0; `in_use` counted exactly these places, and a cancelled part gave them back.
- *Today's engine,* with rows written by hand: copies with replaced files; a second update in S3 and over a WebDAV server without times; a link at an SFTP target; a folder that was changed before its deletion; a folder with 300,000 names at 20 and at 80 ms.
- *rclone 1.76.1 and rsync 3.5.2* on local folders: the cases that are named here.
- *All parts together* (`internal/jobs/meet_test.go`): random edits at both sides, also while a run is at work, lists that fail, lack a name and say so, or hide it, a clock that is one hour off, a crash before any transaction, pauses, and people who choose. In 1,500 worlds at the end no content was lost, the plan named every difference, each run did exactly what its rows say, each line of the memory stood for one content, and the last plan was empty. It found six mistakes between the parts, each of which has a test in `meet_cases_test.go`, and that a name has to be asked for in both forms of Unicode before a deletion. In 1,500 more worlds with the work itself, answers got lost, and the target did not take some files: a file whose new name had not come stayed under its old one.
- *A disk that goes* (`work_linux_test.go`): the disk of the original was unmounted before the first step, and in the moment in which the first file was asked for. Nothing was deleted, and the run went on when it was back. *A list of a folder without its disk* is empty, and proved for a minute that everything is gone, also when the disk was back already, so the root is looked at before such a list counts.
- *The built program between real servers* (`internal/acceptance/jobs_test.go`): some hundred worlds with random trees and edits, more than 700 kills, pauses and cancels at any moment, networks that were cut and stood still, and disks that were pulled out more than 1,000 times. No content was lost, every plan named what differed, and the target became the same. What it found is in sections 4 and 11: files that failed one after the other when the disk of the original had gone, one broken connection that ended a run, names with an accent that never got from an FTP server into a store, and an old name that stayed although its new one was there. After a kill, a WebDAV server can be at work on a rename for five minutes, and the run waits for that. vsftpd ends some uploads of a megabyte over TLS with 426, in every try, also those of a plain copy; the next run copies them.
- *The contract* as code: every type and every row into the database and back, with names that are not UTF-8, the year 10001 and stamps; a database from before the jobs, and an older program that finds a newer one; each route with its refusals; the translation of the new questions through every layer. Clocks in a map that were no pointers were empty after a restart, and nothing said so.

*Not tried:* patterns with `**`, most system files and a shifted clock in a model; what goes on when a run gives way after 24 hours; FAT, exFAT, macOS and Windows; any real online service, and what its stamps do after a rename; a look at two trees with a million files at once at real servers (with fakes it takes 5 to 13 s); the wait after a sleep; what Cyberduck, FreeFileSync, Unison and Syncthing do is from their manuals, their source or reports of their users.

### What is open

1. **The numbers of the brakes** are judgement. After some weeks of real use somebody should look at how often each has stopped a run for nothing.
2. **Jobs are in `state.db`.** If that is damaged, they are gone together with the memory. Should their sides and rules be saved in the file of the connections, too? Today nobody would even notice that a backup has stopped.
3. **What starts the engine** when nobody has opened filebridge? Without a service, a nightly backup is a promise with a condition. It should come before slice 3 is called finished.
4. **A message outside of the page** when a job needs somebody: the desktop, or a mail. Without one, only people who open the page see it.
5. **Replacing in an object store** takes the old object away before the new one is there. In a bucket that keeps versions, one request could do both. That belongs to `objects.md`.
6. **Files that are only in the cloud** (iCloud, OneDrive): a first backup would download all of them. The plan shows the size, but not that it has to be fetched.
7. **Folders with a new name** as one rename, and a limit for the speed at certain hours.
8. **A trash at the root of the target** would make a backup easier to look through than a hidden folder in each folder. But a rename into it can lead to another disk, and other people may see it.
9. **Two disks that are used in turn** at one place: a job knows one of them, so each change asks for a person.
10. **More than size and time on this computer:** the time of the last change of the file itself (`ctime`) would show edits that keep both, and the number of the file (inode) would prove a rename.
