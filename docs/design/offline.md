# Files that stay on this computer

This belongs to [volumes.md](volumes.md) and to section 9 of `engine.md`, where a volume with the mode `smart` is this one. It is about the rows M2, M5, M6, M26, M27, M31, M42 to M50, M52, M162 and M163 of `docs/coverage.md`, and about what a badge (M24) has to know. **Built so far: the store** (`internal/copies`, with what `internal/spool` needed for it). Nobody calls it yet, so nothing stays on a computer. Where the code has shown that this paper was wrong, the text says what is so now, and section 16 says why. *Tried* means that a small program or a run on Linux has shown it, with kernel 7.0, rsync 3.5.2 and SQLite as in `go.mod`. *Read* means that it is in the source of filebridge. What nobody has checked is called open.

What programs have **saved** in a mounted folder waits on this computer until it is at the server. What they have **read** is gone after a moment, and without a network the folder has no list and no file. With this design, what somebody has opened stays here as far as there is room, chosen folders stay here as a whole, and people can go on working without a network: open, save, make folders, rename and delete.

**The rules:**
1. The server is the authority for uploaded files. The store holds copies. Only the spool and `state.db` hold changes that still need to reach the server.
2. While online, the engine serves a stored copy only after a version check within the last five seconds. The limits of timestamps and operating system caches are in sections 3 and 9.
3. Offline, a program sees the last known listing, pending work and the versions available here, or an error. An unknown folder never appears empty. An older copy has its own size and time.
4. Work done without a network waits on this computer. Before any change at the server, filebridge checks what the program saw. If that cannot be proved, it keeps the work here or under a new name, and says why. The gap between a check and a write is a limit of some servers, see section 7.
5. A missing name in a list never frees a copy by itself. Section 5 says how long it can be recovered.
6. The default keeps no copies of reads on disk. Pending saves already have their own spool.

## 1. What a person sees

**In the dialog "Use as a folder…"** there is one more question, "What stays on this computer?":
- *Nothing.* "Programs need the server for every file." This is chosen, and the sentence of today stays true.
- *What programs open.* "Up to 10 GB, and also without the server. Other programs on this computer can read it."

**On a folder or a file in the page Files:** "Keep on this computer". filebridge counts first and says what it would be: "4,210 files, 31 GB. This computer has 212 GB free." After confirmation the files start coming. The mark says how many have arrived. Only a complete round with every file verified can say “All here”, with the time of that round. Files added later come in the next rounds. This works whatever was chosen in the dialog. "Do not keep any more" lets the files stay until their room is needed, or takes them away at once.

**Without the server** the folder stays as it was. Its row under Connections says "The server has not answered since 18:04. You see what is here: 1,204 files." Files that are not here are in the lists too, and opening one fails once the outage is known. What somebody saves, renames and deletes is in the list of what was not sent yet, in the order in which it will go. When the server is back, work that can be checked goes on by itself. If something could not be done as it was meant, the list explains why and the tray can notify the user where supported. For example, “plan.odt changed at the server. Your deletion is on hold.”

**In Settings:** how much is here, by connection, the limits, and the button "Free up 8.2 GB". It takes away what the server has too, and never what a person has asked to keep or what was not sent. The button says the number before, and the rest beside it: "31 GB stay, because you keep them here."

## 2. How much is new

| Word | Meaning |
|---|---|
| copy | the content of one version of one file of a server, whole, on the disk of this computer. Nobody ever writes to it |
| kept | a file or a folder of which a person has said that it stays here. In the database it is a **pin** |
| away | a volume is away as long as its server cannot be asked, and programs get what is here |
| step | a new folder, a rename or a deletion that waits for the server |
| aside | a copy that the server does not have any more, see section 5 |

A volume, a change, the spool, the gate and a weak version are what they are in `volumes.md`.

**Three new parts** use the queue and the core, with the changes in section 12.

1. **`internal/copies`, a store for copies and lists,** in a folder of its own with a small database of its own. It holds no unsent work. Losing it costs offline access and can cost a copy set aside for recovery. The pins and pending steps survive in `state.db`. The files in it are those of `internal/spool`, opened a second time with other limits: a copy is a file of a spool that nobody has changed. But it has no row in `changes`. Such a row holds its place, keeps a connection from being deleted and is in the list of people, and a copy may do none of that.
2. **A keeper** (`internal/keep`) for what a person wants to keep. It looks at the folders again and again, and gives the queue what is missing, as parts that no list shows (`internal/queue/part.go`, as the runs of a job do it). The queue can then enforce the gates, pause, speed limits and proof. A partial copy can continue only where both ends support it and the proof of the source still holds ([resume.md](resume.md)).
3. **A list of steps that wait,** the table `later`, in the order in which programs have done them. They need the same server operations as `MakeFolder`, `Move` and `Trash`, plus durable evidence of what a program saw and which earlier steps it depends on.

The core consults the store for a listing during an outage and for a verified copy when a file is opened. The queue can hand a verified upload to the store while the spool still holds the version. Section 10 describes crash recovery.

**Other approaches considered**
- *A job with one direction, from the server into a folder of this computer.* It would bring schedules, brakes and a memory. But its target is a real folder with real names, which people open and change, so there would be two truths, and a program that saves in the mounted folder would change the other one only at the next run. A name that this computer cannot have would be missing. The same file would be here twice, once for the job and once for the volume. And it could not show a list of what is not here. Whoever wants a real folder that is the same as one at the server has the jobs.
- *A cache in front of the servers,* as a layer of `volume.Files` like `through`. It would need no change in the core. But the gate is asked before this layer, so it would never be asked while a server is away; it knows neither which list is out of date nor which version is weak; and what our own steps have changed would be known in one place more.
- *The cache of rclone* is rejected in `volumes.md`.

## 3. When a copy is the truth

### As long as the server answers

A program gets a copy only if all of this is so. Otherwise it reads from the server, as today.

1. *The answer is fresh.* Count five seconds from the start of the request, using elapsed time in this session. A list may stay in memory for up to two minutes for browsing. Once the five seconds have passed, ask again with `Look` before serving a copy. If the answer itself took longer, read from the server. A restart, wake, change of connection or later change at this place ends the five seconds. A stored wall time is only for display.
2. *It is the same file.* Compare the listing with `isSameLine` and check the version as well. `isSameLine` compares neither `Stamp` nor `Hash`. A different stamp or content rules the copy out. If the only evidence was a stamp that the new list omits, ask about the file itself or fetch it.
3. *The copy is firm,* see below.

**Firm enough to read.** Servers that report whole seconds can show the same size and time for two saves. Use two observations of the same version, the first at least two seconds before requesting the first byte and the second after the last byte. For FTP with minute or day precision wait a full minute or two days respectively. Measure elapsed time within one awake session. A trustworthy version stamp that covers the whole read also works. *Rejected:* trusting an apparently day-old file on first sight. A laptop two days fast would trust a file saved this very second. Even two observations cannot rule out a program that puts the time back. These rules cover reading only.
- *A copy that is not firm* is only for a time without the server. A kept one is fetched once more as soon as it can be firm.
- *What we have sent ourselves* also needs the check. A proof of our upload says what was sent. A colleague can replace it in the same second.
- *A file with neither a time nor a reliable version stamp,* as in plain WebDAV, is never firm. With the server, programs read from there. What is kept is fetched again once a day, because nobody can tell whether it has changed, and the page says so at the folder.
- *A time that says nothing* (`isFixed`, the files of packages) is the same as none.
- *Left over:* a program that changes a file and puts its time back, or two people whose clients set the same time. That is the accepted risk of `volumes.md`, but for longer.

**Where that is decided.** `IsFirm` in `internal/copies/firm.go` is a function without a memory: it gets the first sight of the version, from when to when its content was read, and the last sight. The store calls it once for each file that a stream has brought (`Catch.Whole`), and the keeper will do it for what the queue fetches. Whoever calls keeps the first sight of each version since the engine has started. How long the version has to be known before the first byte was asked for:

| The two sights have | Known for |
|---|---|
| the same stamp, or the same hash of the server | nothing: both cover the whole read |
| a time with seconds or fractions of them | 2 seconds, because on FAT each time stands for two of them |
| a time of a full minute | 1 minute |
| a time of a full day | 2 days |
| no time in common, or one that says nothing | never firm |
| another time, size, stamp or hash | never firm |

- *A time counts only if it has the clock of the process in it.* The one on the wall can be turned between two sights, so without the other one the answer is no. If that clock stands still while the computer sleeps, the wait only becomes longer.
- *Both sights have to say the time in the same way.* The minute of an FTP list and the second of the file are two things: a file that is known to the list for an hour can have been saved twice in the last second.
- *What we have sent ourselves is never firm,* however often somebody looks at it. If a colleague has replaced it in the same second, every later look shows just that version. Only reading the file at the server tells, and that makes a copy of its own.
- *Whether a fresh line shows the version of a copy* says `Copy.Matches`. It compares what `isSameLine` does, and the stamps and hashes too. If the time says nothing, a stamp or a hash has to say yes.

**Somebody saves on top of it.** Before an online edit, check the current version again. Copy the chosen bytes to the spool and verify their hash before relying on them. On damage, fetch the expected version again or fail the edit. For an offline edit keep the base of the bytes actually shown, even if a newer entry is known. A hash in `changes.Base` alone is insufficient. `isBase` in `internal/queue/send.go` can accept equal size and time without reading those bytes. Use `Base.InDoubt()` for a base from the store and keep that requirement through `baseOf` and any rename. With a hash, require the content check. Without one, use `Unknown` and save a conflict if the name is taken. A version number in `sent` must never weaken that rule.

**Steps of people** say `News.Touched`, because the next file at the place can have the same size and time. Then the copies there are not firm any more, and what is kept is fetched again.

### When it does not answer

**A volume is away** for all its programs at once, and not file by file:
- *at once* if the gate is shut. Without any network that is so after less than a millisecond, because the system says "network is unreachable" (*tried*).
- *after five seconds* in which a program waits for a list or an open and nothing at all has come over this connection, no answer and no byte of any file. A hotel that swallows everything costs one wait of five seconds, for the first program. All others get what is here from then on, and the calls that are on their way go on. Only an answer from the expected server ends it. A hotel sign-in page, a redirect to another host or a failed identity check cannot refresh a list or release pending work.
- *Not within the first five seconds after a start, a mount or a sleep.* A laptop has no network in its first seconds after the lid was opened, and the system says so at once. Otherwise an editor would load the version of three weeks ago, although the server is there a moment later.

A network outage permits a stored answer. A locked store or vault, a changed server key, an untrusted certificate or a refusal of access blocks that fallback. While sign-in is required, hold replay and leave access to stored files subject to the owner decision in section 17. After sign-in, check the connection, its root and the rights afresh before replay. A pause by the user delays sending and says nothing about whether the server is reachable. The table assumes a network failure and a volume that allows the operation. Only a request that has not gone to the server can become a new offline step.

| A program wants | the server is silent | the gate is shut |
|---|---|---|
| a list that was seen once | what is here, after five seconds | what is here, at once |
| a list that nobody has seen | up to 30 seconds, then the error of today | "Host is down", at once |
| to read a file that is here | what is here, after five seconds | at once |
| to read one that is not | up to 30 seconds, then an error | "Host is down", at once |
| to change a file that is here | up to 30 seconds, then an error: the server can still say what it has | the copy, at once |
| to make a file | the same | at once |
| a folder, a rename, a deletion | up to 30 seconds, then the error of today, and nobody knows whether it has happened | it is written down, and the program has its yes |
| to write, `close`, `fsync` | never waits for a server, as today | |

"At once" is without the second for which a program waits for a new try today. The try begins all the same, five seconds after the last one, so whoever works in the folder finds out first that the server is back.

**How old it is.** A program cannot see that it has an old version. The volume has `away` with the time since when, and each file the time at which the server has last shown it. The row, the icon, `filebridge mounts` and one notification say it. Nothing is put into the folder for that, such as a file with a note, because a backup would copy it.

**An older version than the last known one.** A list can already have shown the new version of Friday when the lid was closed, and only the copy of Thursday is here. Then the folder shows the one that is here, with its own size and its own time, and the row counts such files. An edit has Thursday as its base. If Friday differs, the edit gets a conflict name. A rename or deletion of Thursday cannot take Friday away. *A question for the owner,* see the end: the other way is an error.

**When it is back,** the lists count by their own rules again, and the next look shows what is new. An open file goes on with its copy to the end: a new version is another file for the kernel, as today.

## 4. Lists

**What is stored** is the answer of the server, as it came (`wire.Listing`), with the time at which it was asked for. It goes through the same function as a fresh one (`view.read`), so names, doubles, links and everything that is hidden follow one rule. What an open has found out about a file is stored with its copy, and the request that began later in the same generation counts. A late reply from a previous generation is discarded.

A versioned disk format has the private fields. The JSON used by the API omits `Listed`, `Mode`, `Stamp`, `Hash`, `Lost`, `Unseen`, `Dead`, `FollowsLinks` and `NoLoops` (`internal/wire/wire.go`). The records keep these fields, byte paths, unknown sizes and times, and whether this was one lookup or a full listing (`internal/copies/packed.go`). A test goes through the fields of `wire.Entry` and `wire.Listing`, so a new one stops it until somebody has put it into the records and given the format a new number. A record of another format, a cut one and one that does not fit to its print is no answer, and never an empty or a complete list.

**It is written down before a program gets it,** not some seconds later. After a successful commit a process crash leaves it there. Power loss can undo recent commits to `copies.db`. A failed write marks the folder as needing a refresh. An older snapshot cannot prove that a name is free. With `internal/copies`, on ext4, a list of 50 files needs 0.07 to 0.09 ms, one of 1,000 0.4 to 0.6 ms, and one of a million 0.3 seconds, of which the database needs a twentieth (*tried*). In `state.db` with `synchronous=FULL`, one of 50 was 2.5 ms. A file costs 18 bytes in a folder with a million. Reading that one back takes 0.3 seconds and 341 MB (*tried*). If the disk of the store stands still, the first program waits for two seconds and all others not at all, until it goes on. A list that is the same as the stored one is not written again, and one that nobody would keep today, because a step of ours was faster (`isFrom`), is not stored either.

**Our own steps.** While the store is enabled, a queue transaction that changes a name advances the connection's generation in `state.db` and records the affected places there, including both ends of a rename. Update or invalidate those lists and copies in `copies.db` in generation order. Store the last applied generation there in the same transaction. `changes.News` can come twice and after a later event. It wakes this work and cannot supply the order or prove that a move took place. On restart or a gap, replay the retained records or invalidate the affected snapshots before serving them. If the precise places are lost, invalidate that connection. A rollback of `copies.db` can cost offline access, never an acknowledged edit.

How the store does it (`Store.Follow`, `internal/copies/steps.go`):
- *What counts.* Each row has the generation at which its server was asked, and the connection the last step that the store has followed. An answer counts at a generation if the later one of the two is just that. So nothing is given out between a step and the moment in which the store hears of it, but for what was asked after the step.
- *A step is not written into the list.* A list can have a million names, and each save would write all of them anew. What a name has now is a row of its own, as if somebody had asked for this name alone, and `List` lays these rows over the list. A step costs 0.1 ms, whatever the size of the folder (*tried*). The next list takes the place of both. Such a row never goes before its list, or the list would show again what was there before the step.
- *What a step has to say:* `Moved` with both places, `Gone`, `Came` with the entry, and for a new time or other rights also `Same`. With only `Touched`, as in the news after a step of people, nobody knows what is there, and the list of the folder is lost until the next one. So that step should write down `Gone` and `Came` too.
- *The copy of a file that we have replaced goes,* also if the new one has the same size and time: after `cp -p` nobody could tell them apart, and the old content would be shown as the new version. `Take` brings the new one. What a person keeps stays until then, unless the two look the same.
- *A late answer from before a step counts all the same* if the step was somewhere else. Otherwise the list of a folder would never be stored while programs save in another one. The store remembers the last 1,000 steps of each connection for that.
- *A gap, or a `state.db` with an older generation:* the lists of the connection go, and its copies are in doubt: nobody gets one before a list has shown its version once more, and it is not firm then. The same doubt holds after a refusal and after a connection leads elsewhere (`Store.Forget`). *Rejected:* a fresh store for that. It would cost all other connections, and what is aside.
- *If an answer could not be stored,* what is there from before is not given out any more, as long as the engine runs.

**Without the server:**
- *A folder that was seen* has its last list with the same limits. Preserve `Lost` and `Unseen`. Linux can return entries then an error. On a Mac an incomplete list can mean an error on opening the folder. A list without `Complete`, even when FTP gives no error, proves no absence.
- *A folder that nobody has seen* is an error, "Host is down". It never looks empty.
- *A name missing from a complete stored list* was absent then. A new file there has no right to replace anything at replay. For a partial list or a lookup of one name, other names are unknown. Return an error for an unknown name unless it belongs to a new local folder with a known list.
- *A folder that allowed only individual lookups* can answer those lookups. Listing the folder still fails.
- *A current refusal or removal* invalidates access through the stored list, including names below the folder. A timeout never counts as a removal.
- *The way to a kept folder* is stored with it, up to the root of the connection. Otherwise it would be here and nobody could get to it.

**Programs that mirror.** `rsync -a --delete` was run on such a folder: three files that can be read, three of which only the names are here, and a folder that nobody has seen. It deleted nothing of the two last ones and ended with 23 (*tried*). `cp` and `tar` name each file that is missing. A careless program that ignores the errors of `os.walk` takes the third one for empty and deletes its copies (*tried*). Against that nothing helps, and `volumes.md` has accepted it for a server that is away.

*What is left is a list that is whole and old.* If this computer was away for three weeks, and another one has filled the disk to which somebody mirrors now, the files of these weeks are missing in the source, and `--delete` takes them away at the target (*tried*: a name that is missing in a stored list goes). An error at the end of each list would prevent it, as with `Lost`. But then Python and the file managers show nothing at all without a network, which is the thing that people want here. So it is accepted, and the manual says: do not mirror *from* a folder while its server is away. The jobs of filebridge never read a volume, and wait for the server.

## 5. What comes here, and what stays

**What programs open,** in a volume that keeps it. While a stream reads a file from its start on, its bytes go into a file of the store as well (`pull.read`). A seek, a gap or a retry from another version ends this attempt. Only a contiguous read from byte zero, with the expected length, a clean end and the final version check, can become whole. Sync the file before publishing it. Hold a reference while it is open. A disk that is too slow for that, or full, ends the copy and not the read: up to 8 MB of a file wait for it in memory, and 32 MB of all. The first 256 KiB stay there, so a program that only looks at files writes nothing.
- *A program that reads here and there,* such as one for PDFs, leaves a file with holes. If it has at most 100 MB and the program wanted more than its first part, the queue fetches it once the program has closed it. Otherwise what has come goes again. So a program that looks at the first bytes of 100,000 pictures brings nothing here but the pictures that are no larger than that.
- *A film* of more than a quarter of the limit is not written down while somebody watches it. Who wants it in the train keeps it.
- *What programs save* can become a copy after the upload was verified, if there is room. Failure to keep a copy never turns a successful upload into a failed one.
- *A search or a backup that reads everything* would push out what a person needs. So what was used in only one hour goes before what was used in several, see section 6.

**What a person keeps.** The keeper lists the folder with everything in it, stores the lists and gives the queue what is missing, the newest files first, because these are the ones on which somebody works. It leaves out what the volume does not show, and folders that lead back to one above them.
- *How often:* the next round begins ten minutes after the last one (M52), or after ten times as long as it took, whichever is later. A folder in which somebody works is looked at by the programs themselves. It asks with the same line as a comparison (`Reach`) and only if `Service.Busy` shows no active transfer step on that server, including those of the keeper itself.
- *Files that appear later* come with the next round. *A new version* is fetched beside the old one. The old copy is there until the new one is whole and nobody has the old one open.
- *A file that grows every day,* or each minute: after a fetch, the next one of the same file comes no sooner than ten times as long as the last one took. A log of 10 GB is then a tenth of the line at most, and the folder says "Changes all the time, last fetched at 14:10".
- *A million files, 2 TB:* the count comes before the yes. If it is more than there is room for, the button says so, and keeps nothing. If the folder grows beyond the room later, no file goes for that. The keeper stops, and the folder says "9,881 of 11,204 files are here. There is no room for the rest". An incomplete folder that looks complete is the worst thing for somebody in a train, so this is something that needs somebody.
- *A rename* moves the pin and copies only with a recorded source, target and proven result (section 4). Two separate `Gone` and `Came` events do not prove a rename. An external move leaves the pin at its old path with a warning. Missing copies go aside after a complete check.
- *Without a volume* a kept folder can be looked at nowhere, so the page offers to make one. A volume can be mounted while its server is away, as today.

**Copies set aside.** A fresh complete list, with all pages, no lost names and the expected parent disk, can show a file missing. Keep its copy outside the folder under “Here but not at the server”, with “Save a copy…”. A matching version stamp or verified content can bring it back. For an ordinary unpinned copy show a recovery period of up to seven days of reachable time. Warn that disk pressure can shorten it. A confirmed deletion through filebridge can release a copy once the previous version is safe in the trash and no open file or pin needs it.

A NAS can start without its disk, or come back from a backup that lacks a week's work. An older timestamp alone cannot establish a rollback. On a suspect rollback or an unexpectedly empty root, protect the affected copies from expiry and eviction and ask the user to check the server. A missing name alone never cancels a pin.

## 6. Room

| What | Goes when room is needed |
|---|---|
| unpinned copies still at the server, used in only one hour | first, the longest unused first |
| other unpinned copies still at the server, in the same order | then |
| unpinned copies set aside | then, the oldest first. Protect the entire tree while its parent disk or a rollback is in doubt |
| pins, their only usable versions, and copies held by open files | never while held. Without room, nothing more comes |
| what was not sent, and the steps that wait | never |

- **An hour** is another one if the last one that counts has begun at least an hour ago. With those of the clock, a program that reads something at 10:59 and at 11:01 would have used it in two.
- **A list** goes only after everything below its folder, because nothing there could be found without it.
- **The limit** is for what nobody keeps: 10 GB for all connections together. It can be changed. The per-bookmark limit of M45 remains open. *Rejected: a limit for each connection,* as Mountain Duck has it: five of them are five times the disk, and nobody knows which one is meant when it is full. *Rejected: the largest first.* That is the film that somebody has just opened.
- **The disk** reserves 5 GB for other work. This exceeds the 1 GB reserve of the spool so that saving takes priority. Count temporary copies, replacements alongside open versions and overlapping pins once per file. Reserve room before each fetch, recheck while writing and stop if the disk fills. Only a shortage on the same physical disk can be helped by freeing copies. An exhausted spool limit or a missing disk cannot. `FullError.Disk` says how much the disk lacks. (`OfDisk` is something else: the disk has refused although it should have the room.) `withRoom` asks `Store.Frees` for that much, tells the spool with `Freed`, and tries again if something has gone. If all that can go would not be enough, nothing goes.
- **The age** limit for unpinned copies is 30 days of disuse, seven for copies set aside. Count elapsed time per connection while it is known to be reachable, using a monotonic clock. Save that counter periodically. The store has no clock for that: whoever knows the gates says how much time has passed (`Store.Passed`), and what is too old goes in that call. Ignore time across restart, sleep, an outage or an unverified change of disk. Age alone never removes a pin or an unsent change. A wall clock that jumps to next year must not empty the store.
- **One click** takes away everything in the first two lines of the table, for all, for a connection or for a folder (M27). What is aside has a button of its own, because it is nowhere else. A file that a program has open is gone from the disk when it closes it. If a server is away at that moment, the question says so: "The server of these 300 files does not answer. You cannot open them before it does."
- **Another mode** of a volume: "412 files, 3.1 GB, go from this computer. 2 files that were not sent yet stay until they are" (M6, M50). If another volume over the same place keeps what it opens, only the limits decide.
- **A connection that leads elsewhere** (`policy.SaysWhere`, [connections.md](connections.md)): pins and copies are something that depends on it, so the change asks "Are the same files there?". With yes, no copy is firm until a list has shown it again, and until then it is not for a time without the server either, because nobody knows whose file it is. With no, show the affected pins and recovery copies before dropping them. A change of user, root or underlying connection also requires this check. While any step or unsent change depends on the old location, refuse the switch. *A new password* for the same identity keeps the copies. *A connection that is deleted* takes its lists, copies and pins along. Pending steps or edits block removal of the connection or the volume that owns them with `in_use`.

**The folder** is `kept` beside the spool in the state folder, with the mode 0700. Not the folder for caches: programs that tidy up empty that, and a kept folder would be gone in the morning of the journey. It can be another one (M48), on a disk of this computer. A disk that was pulled out is no error for a file at the server: an open reads from there. The folder is made once, when it is chosen, and has the random name of its database in it. If it is missing later, nothing is made in its place, nothing is kept, and a warning says which disk is missing. Refuse a mismatched store id. Hold an exclusive lock on the chosen directory, also during a move. Two homes can point to one disk. Require private permissions or their Windows equivalent, so a disk that keeps none is refused, and reject links into a mounted volume, the spool or another engine folder. The last one is for the engine, which knows these places: `Store.Folder` is the path without links. Register this location with the engine's own-file checks before it can hold data.

## 7. Work without a network

### What is a change, and what is a step

*Saving* can already work without a server for a pending file. To start an offline edit, require the bytes the program saw and the base from section 3. A full rewrite or truncate may start without those bytes, with `Unknown` if the old version cannot be proved. A new name always has to be free at replay. Use the last known rules for case, translated names, links and permissions only for that connection and root. Reject ambiguous names, unknown permissions and changes through a link. When facts are missing, refuse the operation. On return, check the facts again before sending. Only a volume that allows writing and a target that supports the operation can accept it, even offline.

*A folder, a rename and a deletion* of something that the server has are steps, and today a program waits for each of them. vim gives the old file another name before it writes the new one, and one `git commit` makes folders (*tried*), so without them neither could save. `sed -i` and most editors give a new file the old name, and that changes only a row.

**Steps in order, and then contents.** Record a step, its observations of source and destination and any change of place of pending edits in one transaction of `state.db` before saying yes. Assign a stable local number to each object, including a new folder. Reusing a name starts a new object. If an upload at either place has already begun, finish finding out its result first or return `in_use`. The queue sends contents at their last places only after the steps that can affect them have settled. Once an upload starts, a new overlapping step waits for its outcome. The earlier model compared the order of operations with a disk.

| | wrong |
|---|---|
| steps first, nobody else at the server: is it as it would be on a disk? | 0 of 60,000 (*tried*) |
| steps first, somebody else renames, saves and deletes before and during that: is something lost, ours or theirs? | 0 of 60,000 (*tried*) |
| contents first | 3,672 of 30,000 (*tried*) |

**Which steps wait.** Each step records which earlier steps supply its object, destination, parents or the absence of a name. Include both ends of each move and a replaced object. Scan in order per connection. A blocked step holds all its dependants, including later edits and moves out of its tree. Independent work can continue. A new step that overlaps work in the list joins the end, even when online. Use the rules of the server for case and compare whole path components. A later `b` can be unrelated to a former `b`.

**A small independent check** (*tried*). Start with `a` and `b` of equal size and time and with `c` free. Take every three moves or deletions, allowing a move over a file. All 72 sequences worked alone. Before any one step let a colleague write a distinct version at any name, move to a free name or delete. In 482 of 1,440 sequences a model checking only presence, size and time and continuing after a refusal would act on the wrong source or destination. With exact version checks and a wait on both names after a mismatch there were none. For example, move `a` to `c`, move `b` to `a`, delete `a`. If the colleague moves `c` back to `a` after the first step, the second is blocked. The third must wait too. This checks identity in a small model. It says nothing about lost replies, atomicity at a server or the implementation.

**What programs see** meanwhile is the list of the server, fresh or stored, with the steps laid over it: a view built from the affected parent lists, the saved entries of moved objects and the outstanding steps. A move between folders needs both parents. A locally created folder starts with a known empty list. For a moved folder read its original list and apply later steps under its new name. A missing underlying list is an error. In 20,000 random scripts, with a part of the steps done already, each folder was after each of them as a disk would have it (*tried*). So nobody has to know whether the network is there, and a pause in which steps wait can reveal changes at unrelated names. Show a collision in *Not sent*, even when only the local version can be shown under that name. Thousands of deletions are looked up by their path, or each `ls` after an `rm -r` would go through all of them.

### When a step goes

**Before replay**, check both parents, absence or identity at the target, and the source again. For a file require a reliable version stamp or matching content from the observed version. A digest of a newly read file alone proves nothing about a name that was only listed offline. An unproved destructive step waits. For a folder require the expected directory and check its children before moving it. Delete only an empty folder after its children's own steps. A partial listing, uncertain disk, link, new child or changed rights holds the step. If the service cannot make the operation conditional, a concurrent change between the check and the request is still possible. Do not replay an unattended destructive operation where that race could lose the other version. Offer a separate copy or a fresh decision.

**While the request is out**, link each step to one durable attempt before it can run. `VolumeSteps.MakeFolder` currently calls `files.MakeFolder` directly. It needs a recorded attempt too. `Move` and `Trash` already use queue items, but `followed` normally moves or removes the local changes. For a deferred step, settle its recorded result, release or redirect its dependants and update the pins in one transaction without applying those local changes twice. A lost answer keeps the attempt and both names reserved until the result is known. A later folder with the same name cannot prove which request made it.

| Step | The server says | What happens |
|---|---|---|
| a folder | already there before our first request | accept a real folder only after checking its parent, rights and identity. Check each child separately |
| | a file has the name | the folder gets the name of a conflict, and what belongs into it goes there |
| a rename | the file has another version by now | theirs stays. Offer the local edit under a free name. Hold dependent steps |
| | it is missing before the first request | leave it out, report it and hold dependants. Keep edits until a destination is safe |
| | somebody else has given the new name to something | ours gets the name of a conflict beside it |
| … over a file | the old one has another version by now | the same |
| … of a folder | the folder is missing or has changed | leave it alone. Hold the whole dependent chain and ask for a place for the edits |
| a deletion | another version, or something in the folder that nobody here has seen | it stays (M64) |
| | it is not there | good |
| | it is behind a link | it stays, as today. What is known of links is stored, and a program hears it at once then |
| each of them | no answer | reconcile the original attempt. If still ambiguous, ask. Never issue a second request on a guess |
| | refused, for example no right | it waits for a person, and so do the later steps at, above and below its places. All others go on |
| | parent disk cannot be confirmed | wait with `path_not_found`. Missing `Neighbours` is a warning. Even three matching names cannot prove a disk is the same. Confirmation applies to that parent and this attempt only |

If something ends under another name than it was meant, redirect only dependants of that object and its children in the same transaction. Never rewrite a later unrelated object that reused the path. Without that, 298 of 60,000 scripts with somebody else ended with an edited file in one place and its old version in another, and with it 235 (*tried*). In these, somebody else had given the very file another name, and nobody can know that: then there are two, ours with the new content and theirs with the old one.

**People** see the steps in the list of what was not sent: "Rename trip to trip 2026", "Delete 14 files in old". They can try again, say that the folder is the right one, or give a step up after reviewing its dependants. On confirmation cancel those steps too, and hold the saved contents in the list for recovery. A request already sent is reconciled before cancellation. The folder then shows what the server has. All of it is in the transfer of its hour, as every step of a program, so one button brings back what was deleted.

**Order with everybody else.** A step that waits counts as a change that was not sent: a transfer, or a step of a person on the screens, at, above or below its places is `in_use`, and the error says which one. Otherwise a person would delete in the window what a program has just renamed in the folder.

**Limits of this version.** `chmod` and `touch` for a file that only the server has are an error without it, as today. For what was made or saved meanwhile they go along. Into another connection, `EXDEV` as always. Locks are those of this computer.

**Two computers that keep the same folder** can both save without the network. On return, a second edit based on an old version goes to a conflict name. A deletion based on that version cannot remove a newer edit. If the other computer deleted first, keep the edit and ask where it belongs. Concurrent operations still face the limits above.

## 8. What is secret

**Plain copies** have mode 0600 inside a private folder or the equivalent account permissions on Windows. Other programs of the same user can read them even after an unmount. The dialog recommends disk encryption for a lost laptop.

**From an encrypted folder or a vault, nothing comes here before copies can be sealed** (slice 5). Then the copy is sealed, with the key of the folder and not with one of ours:
- The key is `HKDF-SHA256` of the key that opens the contents there, with the random name of the store. So it is never written down, neither on the disk nor in the keyring. It is there as long as the folder is open. **After a lock the copies are noise,** also if the passphrase is saved nowhere.
- Use numbered files. Check the existing sealed reader and writer against random reads, restart and interrupted copies before reusing them. Measure the whole path, including the final disk sync. A cipher alone sealed 3 GiB in a second on one core (*measured*, with XChaCha20-Poly1305).
- Seal lists, the per-file entries, their content hashes and any progress files. Index a folder and each name by separate keyed values. This hides the names in `copies.db`. Sizes, counts and times may still be visible. Apply this to underlying encrypted connections through aliases and combined folders too. If any part cannot be classified safely, keep nothing from it.
- *What is saved* waits in clear in the spool, as today. After sending, seal a copy directly into the store. No clear intermediate file may be created in `kept`. Release the version of the spool only after its last reader and the handover have ended.
- *A new passphrase of a vault* changes nothing, because its keys stay. *Another key* is another folder.

*Rejected: what the server has, as it is.* It needs no new key, and one copy would do for every connection that leads there. But what is opened and how old it may be is decided above the encryption, where such a copy has another name, another size and, in a vault, three files. And what programs save would have to be fetched again, because the engine seals it with a random number that it does not keep. *Rejected: a key of ours in the keyring for everything.* Every program of this user can ask for it, so it protects from nobody from whom the mode 0600 does not, and a lost keyring would cost 2 TB.

**M49, files in obfuscated form,** is no promise worth making. Obfuscated is not encrypted: it keeps away whoever looks by chance, and sounds like more. filebridge encrypts what a person has encrypted, and says of the rest that it is plain.

**Backups of this computer** get what was not sent and the steps, because nobody else has them. They need not get the copies (M163): the folder has a `CACHEDIR.TAG`, at which tar, restic and borg look if they are told to, and on a Mac the mark that `tmutil addexclusion` sets, which needs no administrator. On Windows only an administrator can say such a thing, so the page names the folder. None of the three was tried. Who backs up the spool of an encrypted folder backs up clear text, and that is so today.

**A vault that is locked** takes its volumes away first, as today. Stop its keeper and pending reads through every alias, wait for open handles and drop the usable keys before reporting success. A vault that only allows reading never accepts offline changes. The page says that pins wait for unlock. `state.db` can still show paths in pins, transfers and pending steps. The protection of the cache does not cover those paths or the spool.

## 9. What the systems put in between

| | Linux | macOS | Windows |
|---|---|---|---|
| Caches of the system | the kernel keeps the content of a version as long as it has room, with and without a copy. A copy has the same number and the same version, so nothing changes | the client for NFS keeps what it has read and asks for the attributes | Windows may keep pages in memory across a close. The drive must still flush or report an interrupted write as in `volumes.md` |
| Who reads by itself | the type `fuse.sshfs` keeps `updatedb` and thumbnails away, see `volumes.md` | Spotlight and Time Machine leave network disks alone by default; nobody has checked that here | Defender read nothing by itself (`volumes.md`, *tried*). The search of Windows leaves network drives alone by default; not checked |
| "Only online" in a file | no flag. *Rejected: a file with 0 blocks.* `du` would show what is here, but some programs take such a file for one with only zeros (*read*, `node_linux.go`) | the flag for that (`SF_DATALESS`) has no way through NFS, as far as is known | `FILE_ATTRIBUTE_OFFLINE` with `RECALL_ON_DATA_ACCESS`: made for this, and by the documentation searches and scanners leave such files alone. A front can set them (`attributesOf`). **Open:** whether the Explorer draws a mark for them on such a drive, and what Office and `robocopy` do |
| Mark for "here" and "kept" | an extension for each file manager (M41) | an extension in a signed app (M24) | an extension; the attributes for pinned files count only in folders of Cloud Files |

- *The attributes of Windows* are only in a volume that keeps something, and only for files that are not here. Everywhere else a file is as today, or the first version with this would change how programs treat every drive.
- *What a badge needs* is a question that asks no server and needs no list: for each name in a folder, whether it is only online, here, kept, on its way, not sent with its reason, or a name that stays here (`IsKept`), and an event when that changes. `GET /v1/marks` is that, and the page Files uses it first.
- *Programs that wait for the engine* in the kernel are not new. A copy is read in the same call, and a disk of this computer that stands still is the one of the system.
- *The three fronts* need tests with cold and warm system caches before a claim that the core alone suffices. In particular, a read that started online must not finish with bytes from an older offline copy. A change of version requires a new handle or a read error.

## 10. What can break

| The engine ends, or the power | What is there | What the next one does |
|---|---|---|
| after a list was committed, before a program has it | the list, possibly older than `state.db` | reconcile the generation before serving it |
| the power fails | recent commits in `copies.db` may be missing | invalidate mismatches with `state.db` and reject missing or truncated data. Never trust a stored list for deletion |
| while a copy comes | a part of a file without a row | deletes it. What the queue fetches has its state there, and goes on (slice 2) |
| after the last byte, before the row says `whole` | the same | deletes it: a file counts only when it was synced before the row |
| while a sent version is copied from the spool | its source is held and the destination can be partial | discard the incomplete destination or finish from the held version |
| while a copy is thrown away: first the row, then the file | a file without a row | deletes it. After a failure of the power it can be the other way: a row without a file is no copy |
| after the server has got what a program has saved, before the store knows | a durable handover in `state.db` holds that version | try the handover once more or release the hold and report the missing offline copy |
| after a step was written down, before the program has its yes | the step, and the places of the changes, in one transaction of `state.db` | does it. The program has had an error, as with every crash |
| during a step at the server | the durable attempt of `later`, and the linked queue item if one is used | reconcile it before any dependent step. Keep an ambiguous result for a person |
| between a step and its later ones | the later ones, written anew if that was needed | goes on |
| the database of the store is damaged, missing or that of another store | pins and steps survive in `state.db` | set aside first the files and then the database, warn about both at each start until somebody has deleted them, and begin anew. Do not erase the only local copy on a guess |
| the disk has changed or lost something of a copy | the file, and a checksum for each 64 KiB in the database | nobody gets a byte of such a part. The copy goes, unless it is aside |
| `state.db` is damaged | no pins and no steps | as today: a warning, and the files of the spool go to a folder. The copies stay for whoever is asked for them |

- **Two engines** of one home folder do not exist (the lock). Two with two home folders have two stores, and are two computers for each other.
- **A clock that jumps** changes displayed times. Counters order local changes and count age. A restart loses the elapsed time of a freshness check, so a new one is needed.
- **A server that was put back** can show the same paths and timestamps as before. Stop a suspected rollback for review. Never use that list to expire pins or to authorize replay.
- **Three weeks of sleep:** the lists in memory go, as today. The first five seconds wait for the network. The keeper begins a round, and what was open goes on with its version.
- **A disk that is pulled out** during a read ends it with an error unless the server can prove it has the exact version and the stream can continue at the correct offset.
- **The network comes and goes each minute.** Reserve each outstanding attempt across changes of connectivity. Each new outage can cost a fresh wait of five seconds.
- **Everything is paused.** Programs may read and keep what they read. Background fetches, deferred steps and uploads wait. The queue exempts live program calls from some pause checks. A pending step has no waiting program, so it must observe the pause before dispatch, even if it uses the same server operation. Reconcile an outstanding response without starting a new write.
- **An engine of an older version** does not know the table `later`, and does not start with a newer database, as today. Bump the schema version in the same migration that introduces pins, holds and pending steps.
- **Mirrors into the folder** without its server (`rsync --delete` from this computer to it) can record thousands of deletions. A stored listing alone can authorize none of them. Report what is waiting for proof before the user goes online.

## 11. In the database and on the disk

In `state.db`, the next free version:

```sql
-- What a person wants to have on this computer, see docs/design/offline.md.
CREATE TABLE pins (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	connection        TEXT NOT NULL,
	path              TEXT NOT NULL,
	kind              TEXT NOT NULL, -- file or folder
	error             TEXT, -- JSON; why not all of it is here
	created_at        INTEGER NOT NULL,
	UNIQUE (connection, path)
) STRICT;

-- A generation advances in the same transaction as a local change of the server view.
CREATE TABLE copy_generation (
	connection        TEXT PRIMARY KEY,
	generation        INTEGER NOT NULL
) STRICT;

-- Hold a spool version until it can be copied. A row in sent alone cannot do that.
CREATE TABLE copy_handover (
	version           INTEGER PRIMARY KEY,
	connection        TEXT NOT NULL,
	generation        INTEGER NOT NULL,
	fact              BLOB NOT NULL -- the observed version and its place
) STRICT;

-- New folders, renames and deletions of programs that the server has not done yet, in their order.
CREATE TABLE later (
	n                 INTEGER PRIMARY KEY AUTOINCREMENT,
	id                TEXT NOT NULL UNIQUE,
	volume            TEXT NOT NULL,
	connection        TEXT NOT NULL,
	step              TEXT NOT NULL CHECK (step IN ('make', 'move', 'trash', 'trash_folder')),
	path              TEXT NOT NULL, -- as it is when all steps before this one are done
	target            TEXT NOT NULL DEFAULT '', -- of a move
	object            TEXT NOT NULL, -- local identity, stable across moves and restarts
	depends           TEXT NOT NULL, -- JSON array of earlier step ids still needed
	parents           BLOB NOT NULL, -- both parents, disk facts, name rules and any proof of absence
	attempt           TEXT UNIQUE, -- linked to the queue before dispatch, retained until resolved
	seen              BLOB NOT NULL, -- expected source or absence, kind, stamp, base and any folder evidence
	over              BLOB, -- expected target or proven absence for a move
	mode              TEXT, -- of a new folder
	neighbours        TEXT NOT NULL DEFAULT '[]',
	forced            INTEGER NOT NULL DEFAULT 0,
	error             TEXT, -- JSON; it waits for a person then
	created_at        INTEGER NOT NULL
) STRICT;
CREATE INDEX later_by_connection ON later (connection, n);

-- nothing or opened, see Volume.Keeps.
ALTER TABLE volumes ADD COLUMN keeps TEXT NOT NULL DEFAULT 'nothing';
```

In the folder `kept`: files with numbers, as in the spool, `CACHEDIR.TAG`, a lock, the random name in the file `database`, and `copies.db` with `synchronous=NORMAL`. Its tables are in `internal/copies/database.go`:

| Table | What is in it |
|---|---|
| `lists` | what was said about a folder, or about one name in it: the generation, which request it was (the session of the store and the time in it), a print, the size, and when it was used |
| `records` | the answer itself, packed and compressed. It is apart, because most lists that come are the same as before, and then only the row in `lists` changes |
| `copies` | the place, `whole` or `aside`, the generation, which look was the last one, the version (`Listed` and `Now`), size, SHA-256, firm, in doubt, kept, and when it was used |
| `sums` | a CRC-32C for each 64 KiB of a copy |
| `facts` | of a connection: the last step that the store has followed, and for how long its server was reachable |
| `pins` | the places that the store knows as kept, to see what has changed since the last engine. The truth is in `state.db` |
| `store` | the random name once more, and how often it was opened |

Slice 2 adds the state of what the queue is fetching, slice 3 the rules for names, and slice 5 the sealed records. Each gives the database a new version.

*Why two databases.* `state.db` holds what cannot be reconstructed. `copies.db` can be rebuilt. Recover in that order. An engine may invalidate a whole connection when its generation differs, so a durable log of name changes is optional. The name of the store and its folder are in `state.db` too. If the folder does not have that name, its disk is missing or another one is there, and nothing is opened or made. A generation ahead of `state.db` costs only that connection, see section 4. A held version counts as live for `drop`, the start-up list for `Tidy` and open handles. The `sent` table is a bounded history of names. `Sent` can prune its rows and release file data in the same transaction. Install the handover before that, and release it in `state.db` after the destination is durable or the cache attempt is abandoned. A failed handover must never retry the upload.

*Lists count for the limit* too, and go in the same order, but those of a kept folder and the way to it stay.

## 12. Who does what

| Package | What is new |
|---|---|
| `internal/copies` (new) | the store: lists, copies, facts, the order in which they go, `Tidy` at the start. It knows places and entries, and neither servers nor programs |
| `internal/spool` | `Bring` takes in a file of another spool, which whoever calls it holds open. The store compares the content with the hash of the version and syncs it. `FullError.Disk` and `Freed` are for room that somebody else makes, and `Config.IsMade` is for a folder that is never made anew |
| `internal/keep` (new) | pins, rounds, outstanding reservations, progress, expiration and age. Expose why a round waits |
| `internal/volume` | `away.go` decides when a volume is away. `list.go` checks a generation before publishing `Saw`. Perform disk I/O outside the lock held by `arrives`, then recheck the generation. `read.go` and `writable.go` use verified copies. `later.go` projects and dispatches steps. `withRoom` can ask for space. `deletes` already receives discarded file numbers, too late to claim a handover |
| `internal/changes` | keep pins, steps, generation and handover holds in the caller's transaction. `Sent` creates a hold if needed. A replay result redirects the affected object once |
| `internal/queue` | introduce a distinct `keep:` origin and a private `wire.KeptID` target. `AddPart`, `isPart`, scheduling, `Checks`, results and recovery are tied to `wire.RunOrigin` today. Give the keeper its own checks of source identity and a fresh target. Reject moves, overwrites and deletes through this target. Deferred steps need the attempt and pause rules of section 7 |
| `internal/rcl`, `internal/engine` | the connection `KeptID`, which `ownFiles` lets nobody else use; the wiring; `Changed`, `Forget` and the lock of a vault; for slice 5 the key |
| the fronts | verify each system's handling of version changes and incomplete lists before release. Try the two Windows attributes separately in slice 6 |

```go
// What internal/copies has. The core gets an interface with what it needs, and nil if nothing is kept. No call asks a server.
func Make(folder string) (id string, isNew bool, err error) // once, when somebody chooses the folder
func Open(cfg Config) (s *Store, warnings []string, err error)

// Those that programs wait for give up after two seconds if the disk stands still.
func (s *Store) Saw(at wire.Location, only string, l wire.Listing, began time.Time, generation int64) error
func (s *Store) List(at wire.Location, only string, generation int64) (l wire.Listing, began time.Time, ok bool)
func (s *Store) Find(at wire.Location, generation int64) (Copy, bool)         // asks the database once, 0.01 ms
func (s *Store) Here(folder wire.Location, generation int64) map[string]Copy  // all copies in a folder, for a list without the server
func (s *Store) Open(n, generation int64) (*Reader, error)                    // holds the copy until Close
func (s *Store) Catch(c Caught) *Catch                                        // Add, and then Whole or End. nil is right too
func (s *Store) Forget(at wire.Location) error                                // refused, gone, or the connection leads elsewhere
func (s *Store) ForgetList(at wire.Location) error                            // only this list was refused
func (s *Store) Frees(missing int64) int64

// The engine, the queue and the keeper.
func (s *Store) Follow(connection string, generation int64, steps []Step) error
func (s *Store) Take(ctx context.Context, from spool.File, sent Sent) error
func (s *Store) Keep(all []wire.Location) error
func (s *Store) Passed(connection string, reachable time.Duration) error
func (s *Store) Aside(n int64) error // and Back, Asides, Remove
func (s *Store) Free(at wire.Location) (int64, error)
func (s *Store) Erase(at wire.Location) error // also what is kept and aside
func (s *Store) Sums(at wire.Location) (Sums, error)
func (s *Store) SetLimits(limits Limits)      // and Folder, Generation, Connections, Problem, Close
```

`Config.IsPlain` has to say yes for each place before anything of it is stored, and before anything that is stored is given out. So a place that turns out to be in an encrypted folder is shut at once, and `Erase` takes away what was there. After that, no file of the store has its names any more (*tried*).

## 13. The API, the commands, the screens

| Route | Result |
|---|---|
| `POST`, `PATCH /v1/volumes` | also `keeps`: `nothing` or `opened`. For `PATCH`, 409 `in_use` with the numbers of what goes, unless `free` is true |
| `GET /v1/volumes` | also `away`: null, or `{since, files, older, steps}`. `state` is `on` then, because programs can use the folder; `waiting` is for a volume of which nothing is here |
| `GET /v1/pins`, `POST /v1/pins` `{connection, path}`, `DELETE /v1/pins/{id}?free=` | each with `{files, here, bytes, bytes_here, older, fetched_at, reason}`; 201 after counting and reserving room. Files arrive later. An incomplete count cannot promise a complete pin. 507 `no_room` with both numbers |
| `GET /v1/kept` | `{used, most, leave, days, folder, can_go, aside, connections}` |
| `PUT /v1/kept` `{most, days, folder}` | 200. A new folder is filled from the old one, in the background |
| `POST /v1/kept/free` `{connection, path, aside}` | 200 `{freed}` |
| `GET /v1/marks?connection=&path=` | for each name in a folder: `online`, `here`, `kept`, `coming`, `unsent`, `failed` or `local` |
| `GET /v1/changes` | also steps, with `kind`: `file`, `make`, `move` or `delete`, and `target`. `retry` and `DELETE` as for a file |
| events | `kept`, `pin`, `pin_removed`, at most one in a second |

```
filebridge mount ID[:PATH] [FOLDER] --keep-opened
filebridge keep ID:PATH                 “docs” stays on this computer: 4,210 files, 31 GB. They are coming now.
filebridge keep list                    NAS:docs   4,210 files, 31 GB   all here, as of 14:10
filebridge keep rm ID:PATH [--free]
filebridge free [ID[:PATH]] [--yes]     8.2 GB can go from this computer. 31 GB stay, because you keep them.
filebridge mounts                       NAS   …   away since 18:04, 1,204 files are here, 3 steps and 2 files wait
```

`unsent`, `unmount`, `engine stop` and `status` count the steps with the files. *Screens:* the question in `VolumeDialog`, the marks and the two entries in the menu of the page Files, a part "On this computer" in Settings, the row of a connection that is away, and the steps in `ui/src/screens/unsent`. The pages of filebridge themselves go on asking the server: who deletes or copies there does it at the server, and has to see what is there.

## 14. What it costs whoever wants none of it

When nobody has opted in, `Copies` is nil. No cache directory, database or keeper is needed. Count the files in the home folder and the requests of one script before and after. Pending saves still use the spool under today's rules. After the last pin or volume goes, apply the choice to remove or age out unpinned copies, finish pending handovers and keep recovery copies visible until released. Only then can the store close.

## 15. The slices

Each can go into the main branch alone, in this order. Lines are of code and of tests, estimated by what the packages beside it have.

1. **What was seen and opened stays** (M2 in part, M5, M6, M27, M42, M43, M45 in part, M46 to M48, M50, M162, M163). The store, lists, copies beside a stream and out of the spool, away, room, the settings. Plain connections only. Without the server, programs can read, and save where they can today. *About 2,800 and 3,200.* The store is there, with about 4,300 and 4,800 lines, more than that whole estimate: the order of our own steps, and everything that a disk can do in between, were the larger half of it. What is left is the core, the generation and the handover in `state.db`, the queue, the engine, the API and the screens.
   *Tests:* `core_away_test.go` with the server and the clock of the core tests: each cell of the table in section 3, and nobody waits twice. A model that saves, renames and replaces at a server with whole seconds, minutes or no times and a wrong clock, with one question after each read: is it what the server had at most five seconds ago, or was it away? A crash between any two lines of section 10, with the disk of the spool tests that forgets. `rsync --delete`, `cp`, `tar`, `git status` and Python on a folder whose server is gone, after an engine that was killed, compared with the list of before. A program that reads everything does not push out what was used in two hours. A full disk: what is saved goes before copies. Section 14. Round-trip all private listing fields. Drop, delay and duplicate `News` and verify that no earlier snapshot reappears after a restart. Interrupt a handover with a file open and after `sent` has been pruned.
2. **Keep on this computer** (M26, M44, M52, the marks for M24). Pins, rounds, parts of the queue, aside. *About 1,900 and 2,300.*
   *Tests:* a folder in which files come, grow, change their names and go while the keeper works; a server that shows an empty folder for an hour; one that is put back to last week: pins survive, no suspect list triggers expiry and uncertain versions are fetched again. A copy of 2 GB over a line that breaks and an engine that is killed. Too little room before and after the yes. A file that is open while three newer versions come. A million names in memory of a test server: how long one round takes, and what it keeps in memory.
3. **Save without the server** (M2). New files, edits of what is here, the facts about names. *About 600 and 1,300.*
   *Tests:* each line of "When a change is sent", with a base from a copy and one from a stored list. LibreOffice, `sed -i`, two shells and a build, without a network from the start of the engine on. `TestVolumeModel` with a server that is away for half of the steps.
4. **Folders, renames and deletions without the server** (M31). The table `later`, the function that lays the steps over a list, each line of the table in section 7, the list for people. *About 1,700 and 2,800.*
   *Tests:* the two models that were written for this paper, in Go and against the real queue: a disk in memory, somebody else who works at the server, a crash at every request and answers that are lost. vim, `git commit`, `git checkout`, `tar`, `mv` of a folder. 10,000 deletions, and then `ls` takes as long as before. A server without its disk: nothing is made on the one below. Everything paused: no step goes. Repeat the three-name case above against the real queue, with identical sizes and times. Drop each reply once. No request of uncertain outcome is sent a second time.
5. **Encrypted folders and vaults** (what M49 is for). *About 500 and 900.*
   *Tests:* no name and no byte of a test folder is in `kept` or in `copies.db`, after each slice's own tests have run through an encrypted folder and a vault; after a lock nothing can be opened, with the passphrase saved or not.
6. **Marks in the file managers,** with the two attributes of Windows, after somebody has looked at them with the Explorer. It needs a design of its own.

Slice 2 before 3 and 4, because most people want to read in the train. But vim cannot save without the server before slice 4, and the dialog has to say until then: "Without the server you can open files, and save what waits already."

## 16. What was wrong in this paper first

The first modelling pass led to these changes.

- *A volume stayed away until the last step was done.* After a flight with everything paused, a person would have worked for hours on old lists beside a healthy server. So the steps are laid over every list, and there is no second kind of "away".
- *Steps went on in the pause for everything,* as renames do today. Nobody could have stopped the deletion of the wrong folder.
- *A copy went when the list did not have its file any more.* A NAS that starts without its disk would have emptied every laptop that keeps its folders.
- *The steps did not ask whether the folder is the right one.* `mkdir` would have made the folders of the whole journey on the disk below a missing one. Files have had that question for long.
- *The three seconds of today* said whether a copy can be trusted, by our clock. For a copy that lives for weeks it was not enough, see section 3.
- *No network counted at once.* Right after the lid is opened that is always so, and the first editor had the version of three weeks ago.
- *Each program waited for five seconds,* so ten files were 50 seconds. Now it is the connection that is silent.
- *Lists were written down some seconds later,* to spare the disk. After a crash in between and without a network, a mirror would have missed what a program had seen already. With a database that does not wait, it costs nothing to do it before.
- *Thirty days by the clock on the wall.* One wrong clock, and everything is too old.
- *A stored list knew nothing of our own steps.* They are only in memory for some minutes (`writes.own`), so after a restart without a network the file that somebody had saved last was missing in its folder, and a mirror would have deleted its copy.
- *Thirty days counted for a server that is away too.* After six weeks without it, everything that nobody has asked to keep would have been gone, one day after the other.
- *What is aside went first when room was needed,* because nobody uses it. It is the only thing of all copies that nobody can fetch again.

The store has shown these when it was built, most of them in a random test that compares each answer with a model in memory:

- *Our own steps were to be written into the stored lists.* For a folder with 100,000 names, that is a tenth of a second for each save.
- *What corrects a list went like every other row when room was needed,* and the list showed again what had been there before the save. It looked like a fresh answer.
- *A copy of a file that we have replaced stayed if the new one had its size and time.* It had the old content under the version of the new one.
- *A generation ahead of `state.db` was to cost the whole store,* with the copies aside of all connections.
- *Two looks at what we have sent were to make it firm.* They show the version of a colleague as well.
- *`FullError.OfDisk` was to say that copies can help.* It is false in the usual case, in which the disk has less than the spool leaves free.
- *A file had a row `coming` before it was there.* A file without a row says the same, and costs no transaction.
- *A kept place was a property of the copy.* After a rename, what had been kept would have been so at its new place for ever, and what came to a kept place would not.

## 17. Open

**Accepted:**
- A mirror from a folder that is away sees an old state that looks whole (section 4).
- A program can see stale bytes when another version has the same size and time. Any deferred replacement still needs the stronger check of section 7.
- Through two connections to one place there are two copies, and steps that wait in one are not seen in the other, as with changes ([lenses.md](lenses.md)).
- An online call can fail while its outcome is uncertain. The program gets an error. A step accepted offline already received its acknowledgement and any later problem appears in *Not sent*.
- Copies are deleted as every file is. Who has the disk can perhaps find them again.

**Questions for the owner,** with what this paper assumes:
1. *The default:* nothing stays, also for new volumes. The alternative is a default in Settings, as Mountain Duck has it, or to ask without a choice made.
2. *The older version* without the server, when the newer one is known and not here (section 3): show it, and count such files. The alternative is an error.
3. *10 GB, 5 GB free, 30 days.*
4. *Plain copies* of connections without encryption, and no promise M49.
5. *Encrypted folders* keep nothing until slice 5. The alternative is plain copies after a question.
6. *A folder with more than there is room for* is refused before anything comes. The alternative is to fetch what fits.
7. *Sign-in required.* Allow plain copies for the same local account during a password prompt? Block access on a lock, a changed server identity or explicit denial in either case.
8. *A complete but stale folder.* Keep it browsable offline with the warning in section 4, or require an explicit choice before exposing it to programs that can mirror deletions?

**Not known yet:**
1. What the Explorer, Office and `robocopy` do with the two attributes on a drive of WinFsp.
2. How much a folder with a million files costs a server each ten minutes or more. By its documentation, Nextcloud has an ETag for a folder with all that is in it, and a few backends of rclone say what has changed (`ChangeNotify`). Both would save most of a round.
3. Whether five seconds are right for a NAS whose disks sleep. They need longer to wake up, so the first program gets what is here. It is not wrong, and the next look has the truth.
4. A network that costs money by the megabyte: Windows and GNOME say so, and the keeper should wait there.
5. Parts of a large file in place of all of it, such as the beginning of a film.
6. LibreOffice and the office programs of Microsoft were not tried without a network. If they give the old file another name when they save, as vim does, they need slice 4.
7. Whether Time Machine takes the mark that the store puts on its folder (`backup_darwin.go`), and whether `home.Close` shuts a folder on a second disk of a Mac as it should. Nobody has run the store on a Mac or on Windows.
8. A store with a million files. With 100,000 it opens in 0.6 seconds and needs 37 MB, most of it in the spool, which has every file in memory (*tried*). Ten times as much is too long for the start of the engine, so slice 2 has to open it behind everybody, or the spool has to know its files only when somebody asks.
