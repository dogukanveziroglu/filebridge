# A connection as a folder of this computer

This belongs to `engine.md`: sections 7 (lists), 8 (gates, trash, replacing), 9 (what a volume is) and 11 (risks). Both parts are built for Linux, macOS (section 12) and Windows (section 13). *Tried* means that a trial on Linux has shown it, with kernel 7.0, go-fuse 2.11.0 and `fusermount3` 3.18, and *read* that it is in the source or the documentation. What nobody has checked is called open.

Every program can then open, search and copy the files of a server, as if they were on this computer. The kernel asks, and the engine answers. A program that waits for the kernel can often not even be ended, so the first rule is about time.

**The rules:**
1. Nothing on this computer hangs because of a server. If a server is silent, every call has an answer after 30 seconds, and a program that is ended is gone at once. Section 8 names the cases in which the kernel does not allow that.
2. A folder that was read only in part is never shown as if it were whole. A program that mirrors a volume would delete its copy of the rest.
3. No program gets a file that is half old and half new, or shorter than it is, without an error.
4. One table of names, one gate for each server. A volume asks through the same functions as the queue, so every rule about names, passwords, links and places of the engine holds without being written again.
5. What a program has saved is not lost: it is at the server, or in a list of the engine that says why not. (Part 2.)

**Built:** reading and saving on Linux, macOS and Windows. **Not yet:** a cache on the disk, files without a server. [offline.md](offline.md) has the design for both.

*Rejected:* the cache of rclone (`vfs`). After a crash it sent a mix of two files, it replaced a file that somebody else had changed, and a program that waited could not be ended (*tried*). It also needs an `fs.Fs`, and an encrypted folder of filebridge will have none.

# Part 1: reading, on Linux

## 1. What a person sees

A connection has the button "Use as a folder…". The engine makes the folder `~/filebridge/NAS`, and every program finds the files of the server there. Files are fetched when a program reads them, and nothing of them stays on the disk. Programs can only read there, unless the user lets them save there too (part 2). It can come back by itself whenever filebridge starts. If the server is away, programs get an error at once, the folder stays, and it works again as soon as the server is back. If the server wants something, such as a new password, the row of the connection says so. If the package `fuse3` is missing, the dialog says how to install it. "Unmount" takes the files away, and nobody can look into a folder that the engine has made until the next mount; if a program still uses it, the engine says which one. After a crash of the engine everything comes back with it.

## 2. The model

A **volume** is a connection, a folder in it (`path`), a name, a place on this computer, `read_only` and `at_start`. It is what section 9 of `engine.md` calls a volume with the mode `online`. Several volumes can show the same connection.

| State | Meaning | Who changes it |
|---|---|---|
| `off` | nothing is mounted; `reason` says why, if it was not the user | the start value; `unmount`; a mount that has failed; another program that has unmounted it; an engine that ends in order |
| `starting` | it is being mounted | `mount`; the start of the engine |
| `on` | programs can use the folder, and something has answered since the mount or since the user has changed a connection | the front, when it is mounted. The server is not asked for that, so a volume can also be mounted while its server is away or the store is locked. Right after it, the engine asks for the folder of the volume once, by itself |
| `waiting` | it is mounted, but the gate of the server is shut; `reason` is that of the gate, with the challenge if there is one, or that the store is locked. Without a reason, that first question has no answer yet | the gate. This state is only looked up and never stored |
| `stopping` | it is going, until the table of mounts does not have it any more | `unmount` |

**In the database** is what the user has chosen, and one fact: `mounted` is 1 from before the mount until after the unmount. So after a crash, every row with 1 can have left a dead folder, and gets a new one. If the volume cannot come back then, for example without `fuse3`, the row stays at 1 for the next start, until the user turns the volume off. If only the disk with its place does not answer in time, as it can be right after a sign-in, or macOS mounts nothing in time, the engine tries it again for about nine minutes, unless the user has done something with the volume meanwhile. Nothing about files is stored there; what programs have written and seen is in the tables of section 11.

**The name** is for people and for the folder. It has 1 to 100 characters, no `/`, no control characters and no dot in front. If the user gives none, it is the last name of `path`, or the label of the connection, with a hyphen for each character that cannot be there. No other volume has the same one, also not in another case; a name that the engine chooses becomes `NAS 2` then.

**The place** is `~/filebridge/<name>` if the user names none. All of this is checked when the volume is made and before each mount, for at most three seconds, because the disk can be one that does not answer. The disks with the places of other volumes that are off are asked before that, all at the same time and for at most three seconds too, and one that has not answered is left alone for 30 seconds: it keeps no volume on another disk from being mounted (*tried*).
- It is an absolute path. Links on the way to it are followed, and the path without links is stored, so that it can be compared with the table of mounts.
- It belongs to nobody else: not a place of the engine, not in one, not in or above the place of another volume.
- If it does not exist, the folder above it must, and the engine makes it when the volume is made. `~/filebridge` is made too, with the mode 0700, and stays. If a file has this name, the error says so: whoever has put the program into the home folder has one.
- If it exists, it is an empty folder of this user. Otherwise the files in it would be hidden: `bad_request`, "There are files in … already, which are on this computer and not at the server. Choose an empty folder."
- *On Windows* it is no folder but a drive such as `S:`, and nothing of this list holds. See "The letter" in section 13.
- *On a Mac* it must not exist yet, unless the engine has made it: "… is there already, and on a Mac filebridge has to make this folder itself." macOS takes the mount of a dead engine away, and then the folder below it is there again, see section 12.

**The folder below the mount.** One that the engine has made stays as long as the volume exists, empty and with the mode 0 whenever nothing is mounted there. A program that knows the path, such as a backup, a player or a `cp`, then gets "Permission denied" while the volume is off (*tried*). If it could write there, it would believe that the files are at the server, and they would be in the way of the next mount. If it could only look, it would find an empty folder, and `rsync -a --delete` would delete its copies without an error (*tried* with 0500). The folder has 0300 only from right before a mount, because `fusermount3` goes into it and asks for the right to write (*read*), until right after it: the engine has a handle for it before, which needs no right to read, and sets the mode through that (*tried*, also as a normal user). So nobody can list it in between. But a name in it is "No such file or directory" for these few milliseconds, and a mirror that knows the names from the mount before would delete its copies of them (*tried*, with a mount right after each unmount). So the folder stays closed for half a second after an unmount: whoever goes through it meets that error first, and one is enough for `rsync` to delete nothing. To see whether it is empty, the engine opens it for a moment with 0400, but not on a Mac, see section 12. What a crash has left open is closed by the next start. When the volume is removed or gets another place, the folder goes with `rmdir`, which never takes a file along. If its disk does not answer, it stays there, and nobody has to keep the volume because of that. A folder that existed before is not changed and stays, so it is an empty folder while the volume is off. For root the closed one is that too, because the mode says nothing to root: a mirror has to look first whether something is mounted there.

**What the engine has not made, it leaves alone,** at a start, a mount, an unmount and a removal (`OpenOwn`, *tried*):
- *Something else is mounted there,* such as a disk, or a folder of a server of the user. A change of the rights would hit that one and not the folder below it, and a folder of a server would be closed there for everybody. So the engine opens the folder first, compares its mount with that of the folder above, and changes the rights only through this handle. The volume can be mounted when the other thing is away, or at another place.
- *A link in the place of the folder* leads to a folder of the user. The volume can be mounted there, and the folder keeps its rights. A link on the way to it can also lead to the folder of the engine, if somebody has moved the one above, for example to a larger disk. Only the mode 0, or one of the two for a moment, says for certain that it is this one. It is still the folder of its volume, under both paths.
- *Files in the folder.* If somebody has opened it and put something there, it stays open, also after a start, and the next mount says that there are files. An open folder with nothing in it is closed again.

**Which connections.** Everything that can be read, also `union`, `chunker`, `compress` and object stores. Not `local` and connections of the type `local`: "These files are on this computer already." Nor the type `ssh`, which has no files. A lens is a connection that shows the files of another one in another form, such as the type `crypt`. One that is built on this computer is allowed, because an encrypted folder is a good use for it. No volume may lie inside the folder that it shows, also through a lens: it would contain itself.

## 3. The core

`internal/volume` answers four questions of a front: look, list, open, space. It knows paths, versions and streams, and nothing of FUSE, inode numbers or permissions, so that NFS and Windows can use it too.

### Names

- **One truth: the list of the folder.** A look at `docs/a.txt` is a line of the list of `docs`. *Rejected:* asking for each name, which SFTP and WebDAV can do. `ls -l` would be one request for each file, a server that ignores case says yes to names that no list has, and other servers cannot do it.
- If nobody may list a folder (`remote_denied`), a look asks for the one name with `Look`. On many servers, `/home` cannot be listed, and `/home/ada` can.
- **Not shown,** and `path_not_found` for a look:

| What | Why |
|---|---|
| every trash of ours, `fb-<id>.partial` with or without a dot | backup programs and searches would go through deleted and half-written files |
| `.Trash` and `.Trash-<number>`, only directly in the folder of the volume | file managers would use them as a trash of their own, which our list does not know |
| links and special files of this computer; links that lead nowhere; `foreign` entries of an encrypted folder | nobody can read them, or no path leads to them |

- **Links are shown as what they lead to, and never as links.** The target of a link comes from the server. Shown as a link, it would lead to a file of *this* computer, such as a key of the user, and a program that copies "the server" would take it along. A folder in the place of a link is a danger for programs that delete, see "Links" in section 11.
- *Links that lead back.* A folder that has the same content as one above it is an error, "Too many levels of symbolic links". The rule is that of the planner (`leadsBack` in `internal/queue/plan.go`, moved to a place where both reach it). `find` and `grep -r` would go down until the path is too long, and with two such links nearly for ever. For this the core keeps a fingerprint of the last 10,000 lists.
- *Case and Unicode forms* are those of the server. On Linux two names that differ only in case are two names, and `README` does not find `readme`.
- *Names as programs see them* are the real ones, as `rcl.PathToDisk` writes them: ␊ becomes a line break again, and only a slash in a name stays ／. The way back goes by the list, because this ／ and a real one look alike: a name from the kernel belongs to the entry that is shown with it. If two entries would be shown with one name, both are left out. A name with `/` or NUL, `.` or `..`, or with more than 1,024 bytes is left out too, because the kernel ends the whole folder with an error after one of them (*tried* with `/`). All of these count as missing.

### Lists that are not complete

| The list | Programs get |
|---|---|
| an error and no entries | the error, never an empty folder |
| some entries are certainly missing (`Listing.Lost`: an error that the backend has recorded, names that cannot be used, several things with one path) | the entries that are there, and then the error of the folder |
| cannot be proven, as every list over FTP and HTTP; or only links that have never led anywhere are missing | the entries, without an error |

The second row is for programs that mirror. After such a list `rsync -a --delete` deleted nothing at its target and ended with 23, `ls` and `find` showed the entries and an error (*tried*). Without the error, `rsync` would delete the copies of what is missing. The price: Python's `os.listdir` gives only the error. The volume has a warning with the reason. *A link that leads nowhere any more* counts as an entry that is certainly missing, if the last list had a file or a folder with this name: its disk can be missing after a restart of the server, and `rsync` would delete the copies of everything behind the link. That lasts until the link works again or is deleted. The last list is only in the memory of the engine. So after a new start of it or a new mount, or if more names than below were read since, such a link is one that has never led anywhere: it is left out, and the volume has a warning. *A look at a single name* that is not in such a list is still "not there", or every shell and file manager that asks for names such as `.hidden` would stop. But if the last complete list had the name, or it is such a link, the look is an error too: `rsync` has read the folder above a moment ago, and takes "No such file or directory" for a folder in it for deleted. An open of a file that is a link by now which leads nowhere says `changed`, and the look after it gets that error. If the volume showed what the server says about the link, that would be an empty folder, and `rsync` put one into the place of its copy (*tried*).

### What is remembered

| What | How long |
|---|---|
| the list of a folder | 5 seconds, or ten times as long as it took, but no longer than 2 minutes. It counts from its end; otherwise a slow list would be out of date when it comes. If an open has found out that a file is gone, whoever lists the folder gets a new list; looks at the other names do not need one |
| that a name is not there | needs a list that is not older than one second, or than twice the time that it took, up to 2 minutes. Otherwise a new file would not be found for 5 seconds, although the user knows that it is there. With one second for every folder, a prompt that shows the branch of git would list four slow folders again at each Enter (*tried*) |
| the error of a folder | 2 seconds |
| a file or a folder that is silent, see section 4 | 30 seconds, also for everything in it: `remote_timeout` at once. If the gate is still shut 2 seconds after this has begun, it is the server that is silent, and this is forgotten |
| a folder in which a deletion, a rename or a new folder had no answer | the same, but only for the next ones of these in just this folder: its lists and files are read as before |
| the space | 1 minute |
| what the kernel remembers of names and attributes | 1 second; nothing about missing names |
| content | in the engine only what the streams keep, see below. The kernel keeps what it has room for |

- Everybody who asks for the same folder at the same time gets the same list.
- A list goes on when nobody waits for it any more, for up to two and a half minutes (`Unhurried`). So a folder that needs a minute gives an error once, and is there at the next try.
- All volumes together remember at most 200,000 names, and the oldest lists go first. The list that was used last stays, whatever its size, and so do those of all folders above and below it: otherwise each look at a name in a larger folder would fetch all of it again, because the way to the name goes through the lists above it (*tried*: with 210,000 names each look took seconds). A look must be cheap: for one `ls -l` of a large folder, the kernel asks for each name up to four times (*tried*).
- A change of connection clears cached lists. A late answer may still reach the programs that requested it, but cannot replace a later list or its fingerprint. The record of local changes remains available because the answer can predate those changes. Other connections keep their own errors. Sleep clears the lists because their clock stops during sleep. Reopening a gate clears folder errors. Successful lists expire on their own schedule.

### Versions

The version of a file is a text made of its size and time. The core promises: two nodes with one path and one version have the same content.
- It is **weak** if the time is unknown (plain WebDAV), or not older than 3 seconds, because many servers know only full seconds and somebody can save twice in one. A time of a full minute has to be more than a day old, and one of a full day more than two: many lists over FTP have nothing better, and in the time of a server that can be hours behind. It is also weak if the time is one that programs give all files of a package, whatever is in them: everything before March 1980, which has the beginning of 1970 (Nix) and the first days of a ZIP file, and 26 October 1985, 8:15 (npm). Then nothing of the content may be kept, also not for later, when the same version is not weak any more: pages from a mapping could have come from the moment in which nobody could tell.
- **Opening a file begins to read it,** if a place for a stream is free. For a file that is empty in the list, it waits for one: nobody reads such a file, so nobody would hear that it has a content by now. The core compares the file with the list before the program uses it. Even a file that fits in the first part is checked again after reading, which can cost an extra request. If the file changed, the answer is `changed`, and the core puts what the server has said into the place of that line. The kernel then looks and opens once more by itself, and the program notices nothing: `cat` showed the new end of a file that had grown right after the list (*tried*).
- What an open has found out about a file is shown for as long as the list says the same as before. Over FTP many lists have only minutes, and without this rule a file would be another one after each list. An answer that comes after a newer list counts only if that still says what the program was shown, or a file that was away for a moment would be missing in it. If only the size was another one, a newer list with the old size counts, because the old file can be back. If an open then finds out the same once more, it is a list that is always wrong, such as that of an FTP server for a link, and what was found out stays. If it was found out so soon after the file was saved that it is weak, an open that finds the same later ends that.
- **The time of a list.** S3 and many FTP servers say the time of a file only to those who ask for this file alone. Programs then see what the list has (`Entry.Listed`): when the store has got the object, or the minute of the last change, and for files that are older than half a year only the day. Without a time, `rsync -a` took each changed file of the same size for the one that it had (*tried*). This time makes a version like every other one, and an open compares it. For a store it says more than the time of the file, which the next upload can have too. *Not seen:* after an upload in parts, an object of S3 has the time at which that began (from the documentation of Amazon), so two of the same size that began in the same second are one version. A minute of a list stands for all times in it, but once an open has heard the exact time, the other streams of the same reader need that. If an FTP server lists in a time zone of its own, the first open of each file says `changed`, and the next one works.
- **A file that changes while it is open.** The reader keeps what the server has said about the file at its first open, which can be more than the list has, and every new stream compares the file with that. If it is another one, this read and all later ones fail with `changed`. A program that has the old version open never gets bytes of the new one (*tried*). The beginning of 1970 counts as a time here, also if a list takes it for "unknown". `chunker` and `compress` ask for each part of a file by its name, and only when somebody has read what is before it. So the stream looks at the file once more for each part, or a disk image could have the first half of the old file and the second one of the new file (*tried*). Over SFTP, where a program can write into the file that is open, the stream looks at it once more before it gives out the first part, and before the last bytes. That is one more round trip for a small file, and without it a copy could be a mix of both versions (*tried*). If the name is away for a moment and back again, because a program deletes the old file before it saves, that is `changed` too, and the list is read anew.
- **A log into which somebody writes all the time** is another file at every look. With ten lines a second and 25 ms to the server, no program could open one (*tried*). So over SFTP, after an open has said `changed`, the file stays open for 2 seconds for the next open, which asks for just this version, or for that of a list that is newer. The open file is certainly the same one, also if another one has got its name since then; that is seen, and then the new one is opened. *But many servers look for the name once more when they are asked about an open file,* such as all that are made with the library github.com/pkg/sftp. If somebody replaces the file in that moment, they describe the new one, and the open one is still the old one: a program got the old content for the new version, without an error, and it stayed in the cache (*tried*). So the file stays open only if the size that they say is another one than the program was shown, and the open file really ends there, or has become longer since. If both have the same size, nobody can tell, and the next open begins anew. If it has only become longer, it is read to the end that the program was told. The same holds in the middle of a stream, but there the first part is read once more: if it is another one by now, the file was written anew, and the read is an error. *Rejected:* to take every longer file for the same one. A program would get the beginning of a new file as the whole one. A new stream still says `changed`, so a program that stops for more than 2 seconds in a growing log can get an error.
- **A file of which nobody knows the size,** such as a document of Google. With the size 0, `rsync`, `tar` and one version of `cat` made an empty copy without any error (*tried*). So the first open reads the whole file, up to 64 MiB, and answers `changed`; the next look has the size. The content is kept for a minute, 128 MiB in all, or if the version is weak only for as long as a list: no open would hear of a change. A larger one is an error, "File too large", with a warning that `filebridge cp` can copy it.

### Streams

- **An open file holds nothing.** Programs open hundreds of files and read few, and a backend takes 500 calls (`internal/rcl/open.go`). 600 files were open with at most 7 streams (*tried*).
- **Streams belong to the volume, not to the open file.** A stream is one version of one file from a position on. A read takes the free stream whose position is at its own or up to 1 MiB before it, and reads over what is between. So a program with two positions, or two threads, has two streams.
- **At most eight at once over a connection,** four over FTP, and at most four lists, two over FTP. If an option allows only n connections, there are at most n-1 streams, and the lists get what is left, but both at least one (`Files.Room`). All volumes share these places if the same connection has their files, also behind lenses. The others wait in two lines, one for streams and one for lists, in the order in which they came.
- **A call that hangs does not hold up others.** One that nobody waits for any more does not count. One that has been silent for 5 seconds gives its place to the next in the line, and whoever wants something in the same folder gets only every second place while others wait. So 40 programs in a dead folder cost everybody else 5 seconds. *With an option for the number of connections* that is not possible, because such a call really keeps one of them, and the next one would hang behind it. There it counts until it has ended, for streams and lists together, and at least one connection is left for the transfers (`Room.Together`).
- **A stream never needs a second connection.** If their number is limited, it looks at the file before it asks for the content and again before the last bytes, and not while the content comes. If another file gets the name between that look and the request, a program hears it only at the end. With a second connection, a stream and a transfer would wait for each other (*tried* over FTP with two).
- **A dead disk of a healthy server costs one connection for a moment.** A server answers one connection in order, so everything that comes after a question about a dead disk waits too. So streams, lists and the question about free space have a connection for themselves, over SFTP looks too, and it is cut 5 seconds after nobody waits any more. That holds for the content of a file behind a lens as well. If an option allows only one connection over SFTP, others use it while a file is open there. Then it is cut as soon as the server has answered nobody on it for 20 seconds. What rclone asks with its own functions waits longer: a lens finds a file that way, for as long as the disk is dead, and over FTP it ends after five minutes, as does a look, or a stream at a server that knows neither `MLST` nor `SIZE`. Such a call keeps a connection that nobody else uses. If their number is limited over SFTP, the engine opens the connection anew after 30 seconds, at most twice, so for a while there can be more than the option says. Over FTP it does not, because servers refuse a sign-in too many with the words for a wrong password.
- **A stream gives its place away** if somebody waits, and nobody has used it for 200 ms, or it has had the place for 5 seconds; then after its next part. Otherwise eight large downloads would hold up everything else.
- **A stream rests** when nobody has taken anything for 2 seconds: it gives its connection back, and keeps up to 1 MiB for a minute. So a music player that pauses longer than that needs one request for each 256 KiB, and not one for each second. All streams without a place keep 32 MiB at most, for all volumes together, and the one that nobody has used for the longest time goes first. Without this limit, a program that looked into 2,000 files left 2.5 GiB in the engine (*tried*).
- **With a limit for the speed** (`engine.md`, section 8), what programs read and save goes before the copies, and lists do not wait. The first part of a stream is smaller then, so that an open does not take longer because of the limit than a program waits.
- **The first part of a stream has 256 KiB,** also after an open. It is asked for with its end, and the rest only when the program wants more than this part. Otherwise a search in an archive, or a program that looks at the beginning of each file, would fetch 1 MiB for each 4 KiB that it reads.
- **The end of a file is its size, and never what a stream says.** An SFTP server that goes away looks like the end of the file (`engine.md`, section 8). So does one that sends less than it was asked for, because the option `chunk_size` is more than it knows: OpenSSH sends at most 255 KiB, which is also the most that the engine asks for, and servers with the library github.com/pkg/sftp 32. On our side, that library goes on with the next part then, and a copy had the right size and another content (*tried*). So each part has to begin where the last one has ended. If it does not, the stream asks for one small part after the other. That is slower, and up to 64 answers have come in vain before, for each stream and each jump: 2 MiB with 32 KiB in each, which are 4 seconds on a line with 4 Mbit/s (*tried*). A stream that ends early is opened once more at the same position, with the same version; then the read is an error. Both together have the 30 seconds of one read.
- **A jump is proven.** The first part after it has to end exactly at its end before a program gets a byte. rclone's `http` backend does not notice a server that ignores ranges: it gave the bytes from the start of the file as those from the middle (*tried*). For such a server, the stream reads from the start and drops up to 64 MiB; after that the read is `remote_error`. The rest after the first part cannot be proven in this way before a program has it. A web server says with its status that it sends the whole file, which it may do at any time, for example if two servers have one address. A matching length alone cannot tell which part arrived. For HTTP 206 without a Content-Range, or HTTP 200 with one, the reader starts over from the beginning. It also checks that the response ended cleanly before handing out the last bytes. An FTP server can say yes to `REST` and ignore it. So before the first jump over a connection it is asked for the last byte of a file, and has to send no more than that.

## 4. A server that does not answer

**Every call that could wait goes through the gate.** `Gates.Ask` makes it, and learns from its result, as a step of the queue does. What one of them finds out, both know. The bytes of a stream come outside of these calls, so the core tells the gate of them with `Gates.Heard`, at most once per second.
- *The gate is open:* the call is made. If its connection was lost while somebody waits, and the user has not changed how it signs in since, it is made once more after 100 ms, because all these calls only read, and servers close connections that nobody has used for a while: over SFTP the first call after that was `remote_unreachable`, and the next one worked (*tried*). Without the pause, 150 of 200 busy programs had an error when all connections of the backend were lost at the same moment, and with it one or none (*tried*).
- *No answer after 30 seconds, or lost twice:* the program gets the error, and the folder or the file is remembered as silent. But not if the error is about the server alone, such as that it takes no more connections, or if somebody else has got an answer about it meanwhile. And what is open is read on while its folder is silent: a film must not end because a large folder needs a minute for its list. *The price:* if the disk of the folder is dead, whoever reads an open file waits for it once more. The call itself can go on, and its result still counts, unless something newer is known by then. If any other call, step or stream at this connection got something from the server in the same time, that is all: a large upload on a slow line, or a film that somebody copies out of the volume, must not stop itself because a list waits behind it. Otherwise the gate is shut, and at the same moment the queue asks for the root of the connection with `Folder`, which needs no list where the server has such a request. If that answers, the gate is open again after one round trip. So one dead mount on a healthy server stops the transfers for a moment at most, and a dead server costs only one program its 30 seconds. A stream that gets nothing for 30 seconds counts as such a call, or the next `ls` would wait 30 seconds once more.
- *The gate is shut and opens by itself some time:* if the last try, whoever has made it, began more than 5 seconds ago, the call begins one: the question about the root, which tells more than a folder that can be dead itself. If that has hung for 10 seconds, the next call is a try of its own, because the server can be back, or the list of the root hangs because of one dead folder in it. A step makes a try of its own beside one of a volume that is a second old, but if nobody has signed in since the start or since the user has changed how, also only after 10 seconds: two calls would send a wrong password twice. While a try is on its way, a call waits for it until the try is one second old. So the first `ls` after a server is back works, and a program that goes through 5,000 files of a frozen server is told so within a minute, and not one second for each. Otherwise it gets the reason at once, and nothing is sent. The pauses of the queue grow to 5 minutes, and nobody wants to look at an error for that long. If the try of a program fails, that renews the reason, but neither the pause nor the next try of the queue: a transfer must not sleep for longer because somebody looks into a folder (*tried*: 5 minutes in place of 14 seconds).
- *The queue tries by itself* for each volume that is on, also without a transfer (`Gates.Keep`): it asks for the root when the pause has ended, and at once after a new password, an answer about a server key or an opened store. Otherwise the row would go on asking for a password that the user has just typed, until some program looks (*tried*). A try can say nothing about the gate, for example because an upload has the last connection of the server. Then the next one comes after a pause, and these grow to 5 minutes too. A step does not wait for that, and a program that looks makes a try of its own, but not within 5 seconds after the last one.
- *The user has to act* (password, server key, store): the reason at once, and nobody tries before he has. A file manager that looks again every second would lock the account.
- *After a start of the engine and after a mount* the question about the root goes first at each connection, and the others wait for it. The password can have changed since the last one.
- *The server has no connection or no time for a step* while a program has just had something through a volume, or another step is at work there: only the steps wait, at a gate of their own (`roomAt` in `internal/queue/gate.go`), and that costs the item no attempt. The gate opens when a step ends, or after pauses that grow to 5 minutes. A film can have the last connection for hours: the copy failed after 42 seconds, or shut the gate for the programs with each try (*tried*).
- *Whoever checks a connection* goes past the gate, because the user wants to know how it is. But right after a mount or with a new password, the engine asks the same by itself, and also for a volume that is behind this server. So a check waits for that, for 10 seconds at most, and a refusal that is not older than 2 seconds is its answer too, also if it is that of another check, or if a server on the way has said it to another connection. Otherwise the server got each wrong password twice (*tried*). An older one can be over, because the user can have settled that at the server. A check that the user gives up says nothing about the server. One that hears that nobody may list the root opens no gate: a locked account can have the same error, so what waits goes on only after a folder could be read, see section 7. And a server on the way that lets nobody through says nothing about the sign-in behind it.

**How long a program waits:**

| Call | Longest wait | Then |
|---|---|---|
| look, list, open | until the list or the request that it needs is 30 seconds old, whoever has begun it | the error, as below. The list goes on |
| read | 30 seconds in which the server says nothing: no answer to the request for the file, and no byte of it. With a limit for the speed, a part of it comes several times in a second | "Input/output error" |
| each of them, in the line for a place | as long as others get the places of calls that had an answer; 30 seconds if nobody does | the same. Nothing was sent, so nothing is remembered as silent |
| space (`df`) | 2 seconds | the last known value, if the connection was not changed since |
| the folder of the volume itself | never asks | so `ls ~/filebridge` always works |
| a new file or folder, a deletion, a rename | 30 seconds for all that it needs together, because the kernel locks the folder. With the same lock it looks for the name before, so both can take twice as long (*tried*: 50 seconds, with a server that needs 20 for each answer). Nobody can end a write to the disk of this computer: if that stands still, a program waits for one second more, also one that is ended | the error, as below. What has begun can still happen |
| a new size for a file that the program has not open | the same, with the file locked. Only what stays of the file is fetched | the same, and nothing has happened |
| open to write | as long as something of the content comes; no lock is held | the same |
| a write | never for a server | |
| `close` and `fsync` | until the disk of this computer has all of it, with no lock and no other program behind them | "No space left on device" or "Input/output error" |

The first program that meets a frozen server waits 30 seconds. All after it get their error at once (*tried*, with a gate that shuts and does not try again: 30.0 s, and then 5 ms for `ls` and `cat` together), or after one second if a new try has just begun.

**What programs print:**

| What happened | Error | Text |
|---|---|---|
| `path_not_found` | `ENOENT` | No such file or directory |
| `not_a_folder` | `ENOTDIR` | Not a directory |
| `remote_denied`, `bad_request`; `remote_auth_failed`, `wrong_password`, `trust_required`, `code_required`, every `store_*` | `EACCES` | Permission denied |
| `remote_unreachable` | `EHOSTDOWN` | Host is down |
| `remote_timeout` | `ETIMEDOUT` | Connection timed out |
| `changed` | `ESTALE` | the kernel tries once more, then: Stale file handle |
| `ErrLeadsBack`; `ErrTooLarge` | `ELOOP`; `EFBIG` | Too many levels of symbolic links; File too large |
| `engine_stopping` | `ENOTCONN` | Transport endpoint is not connected |
| everything else | `EIO` | Input/output error. With `--debug`, the log of the engine says what it was |

For a new name of more than 255 bytes, "Input/output error" is "File name too long": each server says that in another way, and some programs make the name shorter then. A volume in which they can save tells them that 255 is the most, or in an encrypted folder what fits there ([lenses.md](lenses.md)).

This holds for look, list and open. *A read is always "Input/output error"*, because the kernel does not pass the reason on when it fills its cache (*tried*). That is one more reason to ask the server at the open. A program that has mapped a file into its memory is ended with "Bus error" (*tried*), as with every disk that fails.

**A program that is ended.** The kernel tells the front that a signal has come, and waits for the answer to the request. But the signal can also be harmless: a timer, a child that has ended, a new size of the window. If the front gives up then, the program gets "Input/output error" out of nothing (*tried*). So the front looks into `/proc/<thread>/status`: the program is ending if a signal is pending that it does not catch, ignore or block, and that does not only stop it or do nothing by default (`STOP`, `TSTP`, `TTIN`, `TTOU`, `CONT`, `CHLD`, `URG`, `WINCH`). Then the answer is `EINTR`. `INT`, `QUIT` and `TERM` also count if the program catches them, as soon as the call has waited for one second: Python, `rsync` and shells have a handler for them, which can only run when the call has returned (*tried*: 10 seconds with a limit of 10, and less than one with this rule). If not, the front looks again every 100 ms, because it is told only once. So a program was gone at once after `TERM`, `KILL` and `QUIT`, also if it had been stopped before, and one that was only stopped or had a timer read its file to the end (*tried*). The stream goes on for the next one who asks.

**What is left of a dead server:** goroutines of the engine, up to the 500 calls of a backend, and nothing in other programs.

## 5. The front

`internal/volume/fusefront`, with `github.com/hanwen/go-fuse/v2` 2.11.0 (BSD; the version that rclone's own module file names).

| Option | Why |
|---|---|
| type `fuse.sshfs`, source `filebridge:<name>` | GLib then calls it remote (*tried*), and file managers make no thumbnails, which would download every picture. `updatedb` leaves it out too (*read*, `/etc/updatedb.conf`). It is a small lie with a real use. A comma or a backslash in the name gets a backslash in front, as in go-fuse: `fusermount3` takes what follows a comma for an option, and a folder with the name `docs,allow_other` would be open to all users (*tried*) |
| `ro`, `nosuid`, `nodev`, `noexec`, `default_permissions` | the kernel refuses every change with "Read-only file system" without asking us. A volume in which programs can write has neither `ro` nor `default_permissions`: the folders belong to nobody, so with that one `cp -a`, `tar` and `rsync` end with an error when they set the time of a folder (*tried*). Without `allow_other`, the kernel lets only this user in all the same. Without `noexec`, the loader of the system would start a program from there although no file has the right for that (*tried*) |
| no `allow_other`, and no setting for it | only this user can look in |
| `SyncRead` | reads of one file come one after the other. Otherwise 12 of 800 were out of order (*tried*), and each of them would be a jump. And the kernel tells us about a signal only for such reads (*tried*) |
| `FOPEN_KEEP_CACHE` for each open, except for a weak version: `FOPEN_DIRECT_IO` | without the first one, the kernel empties its cache at each open and waits for reads that are on their way: `kill -9` did nothing for 6 seconds (*tried*). With the second one nothing is kept. But the kernel then empties the cache at each open and at each mapping, and waits for the page that another program is just reading, for up to 30 seconds and also after `kill -9` (*tried*). So each look at a file with a weak version gives the kernel a file of its own, with the same number for programs, and that name counts only for this look |
| `DisableXAttrs`, `DisableSplice` | there are none; and splice only writes errors into the log (*tried*) |
| names and attributes for 1 second, missing names not at all | as in section 3. But the kernel gives no program more of a file than the size that it knows. If somebody has just added a line through another volume, `sort -o list list` read the old end and saved the file without that line (*tried*). So where programs can write to the same files through another volume (`Writable.IsShared`), the kernel asks for the attributes of files each time. That costs no question to the server, but every read waits for the engine, also one from the cache |
| no `READDIRPLUS` | with it, the kernel enters all names of a list. If another program waits for the answer about one of them, `ls` waits too, and `kill -9` does nothing (*tried*) |

- **The number of a file** (inode) is made from the id of the volume and `Node.File`, with SHA-256. For a file that is only read, `File` stands for the path and the version, and for the steps of ours at that path (`internal/volume/numbers.go`): a new version is a new file for the kernel, so the old one and the new one do not share a cache, and nothing has to be emptied (*tried*: the old handle went on reading the old bytes). A folder has the same number for ever, or a shell that stands in it could not say where it is (*tried*). A server cannot choose numbers, because it does not know the id.
- **A folder while the server is away.** After an error of a look, the kernel takes a folder out of its tree, and a program that stands in it could not say where it is, also when the server is back (*tried*). So if nobody can say whether a folder that the kernel knows is still there, the look is answered with what it was, but the kernel may not keep that. Then it asks for the attributes before a program can see, open or enter the folder (*read*, 4.18 to 7.0), and gets the error (*tried*, 7.0: `test`, `cd`, `ls`, `find`, `cp`, `tar`, `rsync`, `git`, Python). Only who asks for no more than the kernel remembers, as with `stat --cached=always`, still hears what the folder was. The error has to reach every program: a script that mirrors the volume often asks first whether its source is there, and with a yes it would delete its copies of all that it does not find. After a second the front looks once more, because a program that stands in the folder does not look at its path. If the folder is certainly gone, the look itself is the error.
- **What is shown:** files 0600 of this user, because `cp -r` and `rsync -a` give their copy the same rights, and nobody could change or delete one without the right to write. Folders belong to nobody (65534), with the group of this user and the mode 0750: git starts programs that the settings of a repository name, and refuses that only if its folder belongs to somebody else (*tried*). Copies belong to whoever makes them, but root also copies the owner of the folders. One link, and the time of the server for all three times. An unknown time is 1 January 1970: the current time would make every program believe that the file has changed. Nothing can be started from a volume, because no file has the right for that, and because of `noexec`. *Where programs can write,* they see who can use a file at the server, see "Rights" in section 11, and only `noexec` keeps them from starting one.
- **`df`** shows what the server says. If it says nothing, 1 PiB, all of it free. Where programs can write, "available" is not more than the spool can take, because programs that ask before they copy believe it. How much is used stays what the server says. But `df` works out its percentage from these two, so a server that is half empty shows nearly 100%.
- **The mount** is our own call of `fusermount3`, about 60 lines, and go-fuse gets the open file as `/dev/fd/<n>` (*tried*). go-fuse's own call sends the text that says why it was refused to the standard error of the engine (*read*, `mount_linux.go`), and the user needs it. The open file must never reach another program that the engine starts (`MSG_CMSG_CLOEXEC`): that program would keep the mount alive after a crash, and everybody who touches the folder would hang. A mount has 10 seconds.
- **The first file.** Before anybody else uses the mount, the front opens a file in it that is only for this, polls it once and closes it. It answers the poll and the `FLUSH` of the close with `ENOSYS`, and the kernel never asks for either again. *The poll:* otherwise a Go program that serves a mount and opens a file in it can wait for itself, and nothing ends it: with one processor every time, with two or four now and then (*tried*; go-fuse does the same if it mounts by itself). *The close:* no signal ends a program that waits for this answer, not even `KILL`, and each program that ends closes its files; so with an engine that is stopped they all stay (*tried*). Part 2 needs the close of writers, and then only the files of readers can leave it out (`FOPEN_NOFLUSH`). The front asks all of this in a thread with a table of open files of its own, or an engine that is killed in that moment could not end.
- **Names that the kernel remembers** cost about 470 bytes each in go-fuse, and the kernel gives them back only when memory is short. With more than 200,000, the front tells it to forget files (`NotifyEntry`), the oldest first: 142 MiB became 51 in a second (*tried*). Only files, or a shell could lose the folder in which it stands; only in folders about which nobody has asked for a minute, and never inside a request, because the kernel locks the folder for that (*read*).
- **What can be missing** (`mount_unavailable`): `/dev/fuse`, or `fusermount3` in `PATH`, `/usr/bin` and `/bin`. Or the system refuses the place: the AppArmor profile of Ubuntu allows only the home folder, `/mnt`, `/media`, `/run/user/<id>` and `/tmp` (*read*). The text of `fusermount3` is passed on.
- *Programs that look for changes* (inotify) hear nothing of the server. A window has to be loaded again. The manual says so. A program that has a folder open, or stands in it, and asks only for its time gets a new one when somebody has looked at the folder by its path.

## 6. The life of a volume

**Start of the engine.** `CleanUp` comes after the database is open and before the queue begins: for each volume, the front looks at the place, or wherever the table of mounts has the number that the dead engine has left for this volume (see below), for at most three seconds. Also for one that was off: if the system was slow, its mount can have come after the engine had given it up. `statfs` says `ENOTCONN` for the mount of a dead engine (*tried*); then `fusermount3 -uz`, because `-u` says that it is busy if a program stands in it (*tried*). If the mount is alive, it belongs to another engine and stays; the volume is `off` with `in_use`. A dead one that the number finds elsewhere is taken away all the same. Nothing else in the table of mounts is ever touched, also not what somebody has mounted on top of a dead folder, or on a folder above it: the path leads there then, and says nothing about the dead one. What stays is a warning of the engine until it is away. `mount`, `unmount`, a removal and a new place try it once more, with the same number, and are an error if it still stays, or if nobody can read the table of mounts: the engine never says that a folder is unmounted if it does not know that. When the queue is there, in the background and independent of each other, all volumes with `mounted` or `at_start` are mounted. One that fails is `off` with its reason, and a warning of the engine. If the engine starts when the user signs in ([engine.md](engine.md), section 10), that is how the folders come back. The key of the store can still be locked then: they are mounted all the same, wait, and go on when it can be read.

**The engine never asks its own mounts.** If it ends while one of its threads waits there, only this engine could answer, so the thread, the mount, every program in it and the lock of the engine stay for ever, also after `kill -9` (*tried*). So every path of this computer, also one that is only looked at, is followed link by link, and compared with the places of the volumes before the system is asked for the next step (`Service.Behind`). At a place or below it:
- The page Files gets the list from the server, with the paths of this computer.
- A transfer is turned or refused, see below.
- Everything else is `bad_request`: a connection of the type `local` or a lens whose folder is there, and a key file of a connection. Some providers read their file before the connection is saved, so it is looked at before that too.

On Linux the built-in local connection reads the names in a mount's parent directory first. It gets the mounted children's names from the volume table and shows them as folders without asking for their attributes. It reads the other children's attributes without following links. An error while reading a sibling cannot establish that the parent disappeared. This also applies when a link leads to the parent.

The front still asks for its first file and answers that itself. Other local backends with their own rules for following links can still wait for a server. If root has bound only a folder of a volume to another place (`mount --bind`), the engine does not know that this is one.

**An engine that cannot end** because of that is freed by the next one. The engine keeps its process and, for each front, the volume and the number of its FUSE connection (the second number of the device in the table of mounts) in the file `mounts.json` in the runtime folder, until that front has ended. If the next start finds the lock taken, and a thread of that process has `KILL` pending (`SigPnd` in `/proc/<pid>/task/<thread>/status`), it writes 1 into `/sys/fs/fuse/connections/<number>/abort` for each number for which somebody waits (`waiting` beside it), and tries the lock again for three seconds. The numbers are the same for the whole computer and are given again, also to mounts that this table does not show, such as the disk of a container. Then the old engine and all programs were gone at once (*tried*). An engine that lives has no such thread, so it is never touched.

**The engine knows its mounts by their number,** and not by their path. Right after a mount, the front reads the number of the device from the table of mounts. If somebody gives a folder above the place another name, the mount goes along (*tried*). So the place of a volume is wherever the table has this number, for `unmount`, for the end of the engine and for `Behind`. If that is not the place that was chosen, the volume has a warning. The table is read again for each of these questions, which asks no file system.

**End of the engine, in order:** refuse new requests; end the event streams; **take the volumes away; stop the transfers**; close the backends, the database and the store. Part 2 needs this order, because the last changes have to be written down while the queue still works. Taking away is `-uz` for all at once, 10 seconds at most, and `mounted` becomes 0. A program that has a file open gets an error for its next read. Nothing can be lost by that. The same happens at the end of the session, with the end of the user unit or the closing of the terminal.

**A killed engine.** Programs that wait get an error at once, and the folder says "Transport endpoint is not connected" (*tried*) until the service manager has started the engine again. A shell that stands in it has to go in again.

**`unmount`** calls `fusermount3 -u`. If something else is mounted on top of the volume or on a folder above it, that would hit another mount, so the answer is `in_use`, also with `force`. If it is busy, the answer is `in_use` with the programs, found by the links in `/proc/<pid>/cwd`, `root` and `fd` of this user, and by `maps`, because a program can map a file and close it (*tried*). If there is no such program, it is tried again for a second: a program that starts another one from a second thread has its files open twice, until the new one is itself (*tried*). That asks no file system, so it also works while the server is frozen (*tried*). With `force`, `-uz`: the folder is closed at once, and a program keeps what it has open until it closes it (*tried*).

**Somebody else unmounts it** (`umount`, "Eject"): the front looks every 5 seconds whether the table of mounts still has its number, because an unmount with `-z` does not end the front while a file is open (*tried*). The volume is `off`, "Another program has unmounted this folder.", and comes back only when the user wants it or, with `at_start`, with the next start.

**Files that are still open** after an unmount do not count: the volume is `off` as soon as the table does not have it any more. The old front goes on until the last program has closed its files, and the next mount gets a front of its own. Otherwise a container that was started with the home folder in it, and has a copy of the mount, would keep the volume from everything for days, and nobody could say who it is (*tried*).

**The computer goes to sleep.** Before that the kernel stops all programs, and gives up after 20 seconds if one of them waits for an engine that is stopped already (*read*, and *tried* with the same steps). The computer would stay awake, also with a healthy server. So the engine holds a delay lock of logind for sleep. When logind announces it, every call that waits, and every new one that needs the server, gets `remote_unreachable` at once, and then the lock is given back. A read of what a stream has in store needs no server and goes on. A program that waits for a deletion, a rename or a new folder counts too, and so does one that waits for the disk of this computer in its `close` or `fsync`. That one has 2 more seconds, because mostly it needs less. Then it gets the error, and what it has written is still made whole. No gate is shut by that. Only a signal from the owner of the name `org.freedesktop.login1` counts: every program of every user can send one to the engine alone, and the bus delivers it (*tried*). After sleep, calls go through again: each backend is opened anew at its next use (`Runtime.Invalidate`), because its connection is mostly dead without saying so, and the gates that open by themselves are tried at once (`Awake`). The same if the announcement was a minute ago and the computer is still awake.

**The connection** is changed, signs in again, or gets a new server key: `Service.Changed` forgets the lists of all volumes, because one connection can be built on another, and the gate opens as for transfers. Running streams end as they are. They go on over a connection from before, so what comes there says nothing about a new password or a new server key and opens no gate; the same holds for every call and step that began before the change. Otherwise all programs would send a wrong password at the same time (*tried*). *Deleted:* `in_use` with `details.volumes` as long as a volume of it is not `off`, also with `force`; volumes that are off go with it, and one that the start of the engine has brought back in just that moment too. `POST /v1/volumes` and `mount` hold the lock `using` for this, as `transfers.Create` does. The deletion only tries it again and again: if it waited there, every new transfer would wait behind it, until the last mount is done. A connection on which another one is built has to be protected in the same way as soon as there are such connections.

**The folder at the server is gone:** the volume stays and is not empty but an error, "Input/output error". Most likely a disk is missing there, and a program that mirrors the volume would take "No such file or directory" for deleted, and delete its copies (*tried*). The disk can also go while such a program is in a folder below, or it is another one, to which a link in the volume leads: then the server says "not there" about everything behind the link. So this answer never goes to a program by itself, whatever was asked, also about a file. The engine looks for the folders above it, up to the one of the volume, until one is there, and then for the thing once more, because the disk can have come back in between (`topped` in `internal/volume`). If it is there again, the first question is asked anew, and that answer counts. This happens each time when a program saves a file in two steps and somebody asks in between: a server that is slow for a moment, and the second of two saves was "Device or resource busy" or "Stale file handle" for two seconds, because every error is remembered for so long (*tried*). A look at one of several folders side by side says "there" without asking its server, so that one is listed. If no folder is there, or one is a link that leads nowhere, or an answer is missing, the program gets that error. That holds until the front has ended, also after the volume was removed: a container can still have its copy of the mount. The price is two or more requests for each file that was really deleted since the last list.

**A copy of the home folder does not download the servers in it.** `ownFiles.check` asks `Behind` first, and refuses the place of a volume and what is below it, as it does for the places of the engine. So the planner skips the folder with the reason: "“NAS” is a server that filebridge shows here. Copy it from its connection." The closed folder of a volume that is off is skipped too: "This is the folder of “NAS”, which is not mounted. Mount it, or use its connection." Every other step there is refused with the same text, and so is moving or deleting a folder above it: nobody could delete a closed folder out of the trash. If the trash is emptied and a link in it leads into a volume, that link stays, and what is beside it goes.

**A transfer out of a volume or into it** never goes through the kernel. `transfers.Create` asks `Behind` for each path of this computer, before all other checks:
- *A source of a copy* that is in a volume becomes its place at the server. So `cp ~/filebridge/NAS/a.txt ~/` has the proof, the gates and the speed of a copy from the connection.
- *The folder of the volume itself* as such a source is `bad_request`: "This is all of “NAS”. Choose what you need in it." At the server it can be the root of the connection, which has no name, and then everything in it would be poured into the target, between the files that are there (*tried*).
- *Everything else* is `bad_request`: "This folder shows “NAS”. To change something there with filebridge, choose the connection “NAS” instead." That is a target, and the source of a move, a rename or a deletion.

## 7. The API, the commands, the screens

| Route | Result |
|---|---|
| `GET /v1/volumes`, `GET /v1/volumes/{id}` | all, by name; one |
| `POST /v1/volumes` `{connection, path, name, place, read_only, at_start}` | 201, and it is `off`. 404 for an unknown connection; without `read_only`, programs can save there, and 422 `cannot_write` says that this connection cannot keep old versions; 409 `exists` with the field `name` or `place`; 400 with the field `place` or `connection`, see section 2 |
| `PATCH /v1/volumes/{id}` `{name, place, read_only, at_start}` | 200; 409 `in_use` for all but `at_start` while it is not `off` |
| `DELETE /v1/volumes/{id}` | 204; 409 `in_use` while it is not `off` |
| `POST /v1/volumes/{id}/mount` | 200 when it is mounted, also if it was; 503 `mount_unavailable`, 400 or 409 as for `POST` |
| `POST /v1/volumes/{id}/unmount` `{force}` | 200, also if it was off; 409 `in_use` with `details.programs` |
| `GET /v1/engine` | new: `volumes`, with `problem` and `folder`; `only_read` is the sentence that says why programs can save in no folder of this computer, or empty, `closes_files` that an unmount with force ends what they have open there, and `makes_folders` that a place has to be one where nothing is yet. `drives` has the letters that a new volume can get where a volume is a drive, with the usual one first, and is null elsewhere |
| events | `volume`, `volume_removed`; at most four per second for one volume |

New in `details`: `missing` (`fuse3`, `/dev/fuse`, `/sbin/mount_nfs`, `winfsp`), `programs` (`[{pid, name}]`), `volumes` (ids).

*On Windows,* `place` is a drive such as `S:`, in the requests also `s:\`. A volume that is mounted has `network_path` too, such as `\\filebridge\NAS`, and in the list of the drives of this computer the entry of a drive that leads to a volume has its name as `volume`.

**Commands**

```
filebridge mount ID[:PATH] [FOLDER] [--name NAME] [--write] [--at-start]
  “NAS” is in /home/ada/filebridge/NAS. Programs can only read there.
filebridge mounts [list]
  NAME   FROM         FOLDER                      STATE
  NAS    c_…:         /home/ada/filebridge/NAS    on, programs can save, at each start
  work   c_…:docs     /home/ada/filebridge/work   waiting: the server does not answer
filebridge mounts rm NAME
filebridge unmount NAME|FOLDER [--force]
```

- `mount` makes the volume, or takes the one with the same connection, path and place, and mounts it. `--at-start=false` takes back what `--at-start` has chosen, and mounts it all the same; without the option, that stays as it is. The same for `--write`, but only while the folder is not mounted. Then it checks the connection, and lists the folder if that is not all of it, through the API: so a question about a server key or a wrong password is asked at the terminal, as by `ls`, and the gate knows of it before a program does. The server is asked whatever reason the engine has for a volume that waits, because that can be over. If the server has just refused the password, the engine does not send it once more, see section 4. If that fails, it says why, and that it is mounted all the same; exit code 1.
- *A mistake in the path.* If the server says that there is no such folder, or that it is a file, and this command has made the volume, it takes it away again and gives only the error. The same if the mount fails. Otherwise the volume would be in the way of the corrected command. One that was in the list before stays, because the disk of a server can be missing for a while; then the command says how to remove it.
- *A name that begins with a hyphen,* such as `-config` for the folder `.config`, has `--` in front of it in every command that is printed: `filebridge unmount -- -config`.
- `connections rm` names the folders that go off the list with the connection.
- `mounts` also says what helps, once for each server that somebody waits for: the command for a new password, or the question about a key.
- `unmount` keeps the volume in the list. If it is in use, it names the programs and ends with 1. It leaves its own folder before it asks the engine: a shell that stands in the volume starts it there, and it would name itself.
- *Texts:* "This computer cannot show servers as folders yet. Install the package fuse3, for example with: sudo apt install fuse3" / "This computer has no /dev/fuse. In a container, it has to be passed on." / "LibreOffice (4711) uses this folder. Close it, or use --force: then the folder is unmounted at once, and the program keeps the files that it has open. A terminal counts too, as long as it is in this folder." / If nobody is found: "Something uses this folder, and nobody can say what. Close the programs that have shown it. If that does not help, use --force."

*On Windows* the commands say "drive" for "folder", and have a help of their own: `filebridge mount ID[:PATH] [DRIVE]`, "“NAS” is the drive S:. Programs can only read there.", and "Programs that were started as an administrator find it at \\filebridge\NAS." `mounts` has that path in a column, and `unmount` takes it too. The dialog has a list of letters in place of the field for a folder, and the notice about WinFsp that its licence asks for.

**Screens,** all in `ui/src/screens/connections`:
1. *In the row of a connection:* "Use as a folder…". If it has volumes, a line for each: its folder, "On", "Waiting: the server does not answer" or "Off: …", and the buttons "Unmount" or "Mount", "Copy the path" and "Remove". A page in the browser cannot open a file manager. Folders whose connection is gone, for example with a lost key of the store, are above the list, so that somebody can remove them.
2. *The dialog:* "Which part?" with "Everything" or a folder to choose; "Name"; "Place", filled in; the boxes "Programs can save, rename and delete there" and "Mount it whenever filebridge starts". Below: "Programs can open these files as if they were on this computer, and only read them. Nothing of them stays on this computer." With the first box, it says instead that what programs save is sent a moment later and waits here as long as the server is away, in an encrypted folder "without encryption", and that old versions go to the trash. And: "A backup or a search that goes through this folder downloads everything in it. If the folder is inside of one that you back up, leave it out there." The button: "Use as a folder".
3. *If something is missing:* the text from above in place of the form, and "Try again".
4. *"Unmount" while it is in use:* "LibreOffice uses this folder. Close it and try again." with "Try again" and "Unmount all the same". If nobody is found, or something else is in the way, the text of the engine.
5. *`waiting` with something to do:* the same question or button as for a transfer that waits for this connection.
6. *After a mount* the page checks the connection, whatever the engine says about it, for the same reason as the command. The engine sends no password for that which the server has refused a moment ago: the check gives that answer then, and if the engine is just trying the sign-in, it waits for the end of that. After a refused sign-in, the dialog opens no other folder before the user tries again. If nobody may list its root, it is enough for every check that the folder of one of its volumes can be read, as for the command. That the root cannot be read does not prove that the server has let the user in: a locked account can have the same error. So what waits for a new password goes on only after the folder could be read.

## 8. Threats and accepted risks

| Threat | Defence |
|---|---|
| Another user of this computer | no `allow_other`; the kernel lets nobody else in |
| A hostile server: links to files of this computer | links are never shown as links |
| … names that leave the folder, or that break a list | left out, section 3 |
| … a name that becomes an option of the mount | escaped, section 5 |
| … endless folders, endless lists | the rule about links that lead back; a list ends with an error after 5 million names or 512 MiB of them, see section 7 of `engine.md` |
| … programs that start with more rights | `nosuid`, `nodev`, `noexec`, and no file can be started |
| … settings that name a program, such as `core.fsmonitor` in the `.git` of a shared folder: a shell that shows the state of git would start it | the folders belong to nobody, so git refuses the repository until the user names it in `safe.directory`. Programs that go by the owner of a file and not of its folder, such as vim with `exrc`, are not kept from it |
| Another program on the system bus says again and again that the computer goes to sleep | only the login manager counts, section 6 |
| The store of the engine, through a lens on this computer | every call goes through `through` first, which finds the place on this computer, and then `ownFiles` refuses it (*tested*), see [lenses.md](lenses.md) |
| A lock-out by a wrong password | one call goes first, and then the gate is shut |
| A web session | gets nothing new: it could copy the same files. But a volume stays mounted after its end, and `GET /v1/volumes` shows it |

Accepted:
- *Every program of this user can read the files of the server* while the volume is on, also one that could not reach the server. That is what a folder is.
- *Backup programs, search programs and some indexers* that go through the home folder read all of the server. They have to leave the folder out by its name (`rsync --exclude`, `tar --exclude`). The options for one file system are not enough: the kernel does not let root look at the mount of another user, not even to find out that it is one, so such a backup ended with an error every night, and `rsync` did not delete old files any more (*tried*). The manual, the help of `mount` and the dialog say so. See the open question about the place.
- *A server that lets a file be changed in place,* as SFTP: whoever reads in that moment can get a mix, as on every disk. A change after the last request, with the same size and within one step of the clock of the server, is not seen. If the clock of the server is wrong by hours, the rule about 3 seconds does not help. And if a program gives a file a time of its own choice, two versions with the same size and time are one for us: the kernel can go on showing the old content, for an hour at most. For the usual times of packages that does not happen, see section 3.
- *`cp` can say once that a file was replaced* while it was copied: the size of a document was found out, or the file was changed between two of its looks. It ends with an error and copies nothing, and the next try works (*tried*).
- *The kernel keeps the plain content* of an encrypted folder in its memory, and can write it into the swap space, as for every file that a program reads.
- *A connection that allows only one request at a time* (`concurrency=1`): while a program reads or a transfer runs, a list or an open waits for 30 seconds and is then an error.
- *A program that looks for a name for which another program is just asking* can only be ended when that one has its answer. The kernel lets it wait without telling us, and no signal reaches it there, not even `KILL` (*tried*). All other names in the folder are free meanwhile. But if the first program wants to make a file with that name, as a shell with `>` or an editor that saves, the kernel locks the folder, and everybody who opens something in it waits like that (*tried*). If the first one is ended, or after 30 seconds at the latest, all go on. That holds for each part of a path: behind another program, `cat docs/f` can wait once for `docs` and once more for `f` (*tried*: 58 seconds, with a server that stopped in the middle of each connection).
- *Programs that share one open file,* as in `(a & b) <file`, wait for each other in the same way. While one of them reads, the kernel holds the position of the file, and `KILL` does nothing to the others until that read has its answer, after 30 seconds at the latest (*tried*). Programs that open the file themselves do not.
- *A disk that is missing at the server, and nothing shows it.* If the disk is mounted into a folder in the volume, without a link, an empty folder is in its place, as if somebody had deleted everything. Apache as a WebDAV server, and Samba in some versions and settings, do not list a link that leads nowhere at all. Then the list has no error, and a program that mirrors deletes its copies, as it does with the same folder on a disk of this computer.
- *A frozen disk of a healthy server* costs a program 30 seconds for each file from which it reads.
- *A program that needs the server just when the computer goes to sleep* gets an error. Without logind, or if a program asks again and again without a pause, the computer can still refuse to sleep.
- *An engine that is stopped* (`kill -STOP`) answers nobody, and a program that waits for it cannot be ended before it goes on or is killed (*tried*). Ctrl+Z in its terminal does not stop it.
- *Links over FTP.* The lists describe a link itself, and not the size and the time of what it leads to. The first open of a link to a file finds these out, if the server has `SIZE` and `MDTM`. Without `MDTM`, nobody notices that the file has got another content of the same size. One to a folder is shown as a small file that cannot be opened, and so is one that leads nowhere on vsftpd and Pure-FTPd; ProFTPD leaves that one out (*tried* with all three).
- *Everybody on this computer can read in the table of mounts* what a volume is called and where it is, but not what is in it.
- *A program that ignores errors* takes a list for complete that is not. We cannot make it listen.
- *Programs that follow a growing file* see nothing new (*tried* with `tail -f` and `-F`): a new version is a new file, and nobody tells them of it.
- *A file with a weak version* cannot be mapped as shared memory, "No such device" (*tried*). Most programs map privately, and that works.
- *Reading much of a file at many places over SFTP* costs more than needed: rclone asks for up to 2 MiB in advance after each jump (*read*). So a stream fetches the first part with a request of its own, which was six times as fast (*tried*).

## 9. The contract

In `internal/volume`, which imports `state`, `wire` and `names`, and neither rclone nor the queue:

```go
// Files is what a volume needs from the servers. internal/rcl/transfer implements it, and each layer of internal/engine in front of
// that: ownFiles, and through for lenses. Errors are wire.Errors.
type Files interface {
	// List and Look are those of queue.Files.
	List(ctx context.Context, at wire.Location) (wire.Listing, error)
	Look(ctx context.Context, at wire.Location) (wire.Entry, error)
	// Open begins to read a file at a position, and returns when its first bytes are there. It asks for 256 KiB, and for the rest only
	// when somebody reads beyond them. seen is what somebody was shown of it, with its size, or the now of an Open before this one, if it is for
	// the same program. now is what the server says about it alone; also with changed, the error if that is another file than seen. ctx is only
	// for Open itself: afterwards the stream lives until Close.
	Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (s Stream, now wire.Entry, err error)
	// Whole reads a file of which nobody knows the size. The error is ErrTooLarge if it has more bytes than most.
	Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error)
	// Space says how much room there is, as far as the server says it.
	Space(ctx context.Context, at wire.Location) (wire.Space, error)
	// Room says over which connection a place is read, and what that allows. It asks nobody.
	Room(at wire.Location) Room
}
// Room is what all volumes share whose files come over one connection.
type Room struct {
	Connection     string // the one that has the files, behind all lenses
	Streams, Lists int    // how many of each at the same time, at least one
	// IsLimited says that an option allows only so many connections. Then a call that hangs keeps one from everybody until it has ended,
	// and Together is how many streams and lists there can be in all, so that one connection is left for the transfers. It becomes less, down
	// to 0, while there are calls that have ended for the volume and still keep their connection.
	IsLimited bool
	Together  int
	// Longest is how many bytes a name can have there on most servers, or 0 for LongestName. Only an encrypted folder says that, because it is
	// less there.
	Longest int
}
// Stream is a file that is being read. One call at a time, but Close and Rest can be called at any moment.
type Stream interface {
	// Read waits until a byte is there, for at most 30 seconds. io.EOF comes only after as many bytes as the size says; a file that ends
	// before is remote_error. ErrRests means that nothing is wrong: the next bytes need another Open.
	io.Reader
	// Rest gives the connection back. What was read can still be taken. A stream does that by itself at the end of the file, and when nobody
	// has taken anything for 2 seconds.
	Rest()
	// Rests is closed as soon as no connection is needed any more.
	Rests() <-chan struct{}
	// Close also ends a Read that waits. It does not wait for the server.
	io.Closer
}
var (
	ErrRests     = errors.New("the stream has given its connection back")
	ErrLeadsBack = errors.New("the folder has the content of one above it, so it must be a link that leads back")
	ErrTooLarge  = errors.New("nobody knows the size of the file, and it is too large to find out")
)

// Gates are those of the queue. internal/queue implements it.
type Gates interface {
	// Ask makes a call for a place, with the rules of section 4, and returns after 30 seconds at the latest. The call may only read: it can
	// be made twice, and it can go on when Ask has returned. ctx is that of the program, and does not reach the call.
	Ask(ctx context.Context, at wire.Location, call func(ctx context.Context) error) error
	// Heard tells of what happened outside of Ask, in a stream. nil: something came, so the server works, as after an answer
	// to a call. An outage counts like the end of a call without an answer. It does not wait.
	Heard(at wire.Location, err error)
	// Keep makes the queue try the gate of a place by itself, also without a transfer, until done is called.
	Keep(at wire.Location) (done func())
	// Shut returns why calls for a place are refused at the moment, or nil.
	Shut(at wire.Location) *wire.ErrorPayload
	// Watch calls changed after a gate was shut or opened, one call after the other, until the queue is closed.
	Watch(changed func())
}

// View is a volume as a front sees it. Every call ends soon after ctx, without waiting for the server, and what it has begun goes on for
// the next one who asks.
type View interface {
	Root() Node // asks nobody
	// Look finds something in a folder by the name that programs see. path_not_found: the list does not have it.
	// If nobody can say whether something is gone that an older list had, it is another error.
	Look(ctx context.Context, folder Node, name string) (Node, error)
	// List returns a folder. If something in it is certainly missing, it returns the rest and an error.
	List(ctx context.Context, folder Node) ([]Named, error)
	// Open begins to read a file. changed: it is another one by now, and whoever looks again gets that.
	Open(ctx context.Context, file Node) (Reader, error)
	// Space never waits longer than 2 seconds. What nobody knows is nil.
	Space(ctx context.Context) wire.Space
}

// Noter is a View that wants to hear which program has opened a file with Open.
type Noter interface {
	Opened(ctx context.Context, file Node, r Reader, by Program)
}
// Node is a file or a folder. No other kinds are shown.
type Node struct {
	Path string // as listings write it, relative to the folder of the volume; "" for that itself
	// File is a text for which file this is. Fronts make their numbers and handles from it. For a file that is only read it changes with
	// Version; that of a folder never does. A file that is being written keeps it, see section 11.
	File  string
	Kind  wire.EntryKind
	Size  int64      // 0 if nobody knows it yet, and then the first Open says changed
	MTime *time.Time // nil if nobody knows it
	// Version is a text that says nothing by itself. Two nodes at one path with the same one have the same content, unless one IsWeak:
	// then nobody can tell, and nothing of the content may be kept. That of a folder never changes.
	Version string
	IsWeak  bool
}
type Named struct {
	Name string // as programs see it
	Node
}
// Reader is an open file. Several calls can come at the same time.
type Reader interface {
	// ReadAt returns less than len(p) bytes only at the end of the file. changed: the file at the server is another one than at the Open.
	ReadAt(ctx context.Context, p []byte, off int64) (int, error)
	Close() error
}

// Front shows views in the file system.
type Front interface {
	Problem() error // why this computer cannot show any: mount_unavailable with details.missing, or nil
	// Mount shows a view at a place that exists and is empty. It asks no server.
	Mount(v View, m Mount) (Mounted, error)
	// CleanUp takes away what a dead engine has left at a place, or wherever the table of mounts has this number, if it is not 0. in_use:
	// another engine is still at work there, and everything dead is away.
	CleanUp(place string, number uint32) error
	// Abort ends the mounts of an engine that was killed and cannot end, by their numbers, as far as somebody waits for them. The caller has
	// made sure of that.
	Abort(numbers []uint32)
}
// Limited is a Front that cannot do all that the one for Linux does.
type Limited interface {
	// MayWrite returns why programs can save in none of its volumes, whatever the server allows, with cannot_write and in words for the user.
	MayWrite() error
	// ClosesFiles says that an unmount with force ends what programs have open there. Otherwise they keep it until they close it.
	ClosesFiles() bool
	// MakesFolders says that the engine has to make the folder of a volume itself, because the system takes the mount of a dead engine away. Then programs
	// see the folder below it again, and one that mirrors it takes a folder of the user for an empty one.
	MakesFolders() bool
}
type Mount struct {
	Volume, Name, Place string // Volume is the id
	IsOurs              bool   // the engine has made the folder, so it has the mode Closed while nothing is mounted there
}
type Mounted interface {
	// Places is where the table of mounts has it now, without links, but not where somebody has bound only a folder of it. It is read anew
	// each time.
	Places() []string
	// Unmount works wherever it is. in_use, only without force, says which programs are in the way, also in details.programs, as far as the
	// system shows them.
	Unmount(force bool) error
	Gone() <-chan struct{}    // closed when the table does not have it any more, whoever has done that
	Number() uint32           // the one that the system has for it, for CleanUp and Abort
	Ended() <-chan struct{}   // closed when also the last program has closed its files, and the number means nothing any more
}

type Config struct {
	DB     *state.DB
	Files  Files
	Gates  Gates
	Front  Front
	Logger *slog.Logger
	Folder string // in which places are made if the user names none
	Mounts string // the file mounts.json, see FreeDead
	Left   map[string]Leftover // by volume, see CleanUp
	Shown  func(name string) string // see NewView; internal/rcl has it
	Listed func(name string) string // the opposite, as far as there is one, for Behind
	Label  func(connection string) (string, error) // for the name of a volume
	MayUse func(ctx context.Context, place string) error // refuses a place of the engine
	// Shows returns not_found if there is certainly no such connection, bad_request if its files are on this computer already, and the
	// folder of this computer on which it is built, if it is a lens on one.
	Shows func(at wire.Location) (onDisk string, err error)
	// Locked returns why nobody can use a connection, or nil. It asks nobody for the key of the store.
	Locked func() error
}
// FreeDead ends the mounts of an engine that cannot end, if mounts.json names one, and says whether it has done that. Whoever finds the
// lock of the engine taken calls it, and then tries the lock again.
func FreeDead(mounts string, front Front) bool
// Leftover is what a crash has left of a volume, and what nobody could take away yet.
type Leftover struct {
	Warning string
	Number  uint32 // of the mount, or 0. If a folder above it has another name by now, only this finds it.
}
// CleanUp takes away what a crash has left, before the queue begins, and returns what stays, by the id of the volume.
func CleanUp(ctx context.Context, db *state.DB, mounts string, front Front) (stays map[string]Leftover, err error)
// OpenOwn opens a folder that the engine has made. What the result does is done to that folder, whatever is mounted there meanwhile. A link is an
// error, and so is something that is mounted there already. Own has Stat, Chmod, Open, Where (its path at the moment) and Close.
func OpenOwn(place string) (*Own, error)
// Open mounts in the background what was mounted at the crash, and what shall be there at each start.
func Open(ctx context.Context, cfg Config) (*Service, error)
func (s *Service) Close(ctx context.Context) error // takes everything away, and ends all reading
func (s *Service) Changed(connection string, behind ...string) // behind are those that need it
func (s *Service) StoreOpened() // asks the servers that nobody could ask before
// Sleep refuses with true everything that needs a server, and returns when nobody waits any more. With false, all goes on.
func (s *Service) Sleep(isAsleep bool)
func (s *Service) Of(connection string) (volumes []wire.Volume, err error) // for the deletion of a connection
func (s *Service) Forget(ctx context.Context, connection string) error     // those that are off, after it was deleted
// Behind returns a function for questions of one moment, or nil if there is no volume to ask about. It returns the place at a server for an
// absolute path of this computer, if that is the place of a volume, or below one. The volume can also be off, if its folder is closed. It
// follows links itself, and asks the system about nothing at or below a place at which something is mounted. As every look at a disk it can
// take long.
func (s *Service) Behind() func(path string) (v wire.Volume, at wire.Location, ok bool)
// Holds returns a volume that is mounted somewhere in a folder, or at it, or one that is off and has its closed folder there.
func (s *Service) Holds(folder string) (v wire.Volume, ok bool)

// Common is what all volumes of an engine share: the lines for streams and lists, and the limits for names and for what streams keep.
type Common struct{ /* … */ }
func NewCommon(files Files, gates Gates) *Common
func (c *Common) Forget(changed ...string) // all lists of all volumes, because these connections have changed, or if there are none, any
func (c *Common) Sleep(isAsleep bool) // as Service.Sleep
func (c *Common) Close()              // ends all reading; every call that needs a server is an error from then on
// NewView is the core of a volume. shown says how this system writes a name of a listing. The tests of the fronts use it too.
func NewView(c *Common, at wire.Location, shown func(name string) string, warn func(text string)) View
```

In `internal/wire`:

```go
type Volume struct {
	ID         string        `json:"id"` // "v_" and 12 characters, like that of a connection
	Connection string        `json:"connection"`
	Path       string        `json:"path"`
	Name       string        `json:"name"`
	Place      string        `json:"place"`
	ReadOnly   bool          `json:"read_only"`
	AtStart    bool          `json:"at_start"`
	State      VolumeState   `json:"state"`
	Reason     *ErrorPayload `json:"reason"`
	Warnings   []string      `json:"warnings"` // the last 20 different ones since the mount
	Space      *Space        `json:"space"`    // null as long as nobody has asked
	CreatedAt  time.Time     `json:"created_at"`
}
type VolumeState string // off, starting, on, waiting, stopping
type NewVolume struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
	Name       string `json:"name"`
	Place      string `json:"place"`
	ReadOnly   bool   `json:"read_only"`
	AtStart    bool   `json:"at_start"`
}
type VolumeChange struct { // what is null stays
	Name     *string `json:"name"`
	Place    *string `json:"place"`
	ReadOnly *bool   `json:"read_only"`
	AtStart  *bool   `json:"at_start"`
}
type Unmount struct {
	Force bool `json:"force"`
}
type RemovedVolume struct {
	ID string `json:"id"`
}
type Space struct {
	Total *int64 `json:"total"`
	Free  *int64 `json:"free"`
}
type Program struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}
type VolumeSupport struct {
	Problem      *ErrorPayload `json:"problem"`
	Folder       string        `json:"folder"`
	OnlyRead     string        `json:"only_read"`
	ClosesFiles  bool          `json:"closes_files"`
	MakesFolders bool          `json:"makes_folders"`
}
const (
	EventVolume, EventVolumeRemoved = "volume", "volume_removed"
	CodeMountUnavailable Code = "mount_unavailable" // 503, not retryable
)
```

`Listing` gets `Lost string` with `json:"-"`: why something that could be shown is missing, or "". `Entry` gets `Listed *time.Time` with `json:"-"`: the time that a list has if `MTime` needs a question of its own, see section 3. `Engine` gets `Volumes VolumeSupport`. `Details` gets `Missing []string`, `Programs []Program` and `Volumes []string`. `CodeCannotWrite` is new, and so is the package `internal/names` with `IsTrash` and `IsTemporary`; encrypted folders will need both too.

In `internal/api`: `Volumes` with `List`, `Get`, `Create`, `Change`, `Remove`, `Mount`, `Unmount(ctx, id, force)` and `Subscribe`, in the form of `Transfers`. In `internal/queue`: `Service` implements `Gates`; `Ask` uses a `run` of the new kind `visiting`, which no transfer owns, so that `shut`, `works` and `closed` do the rest; as a try, it is the `prober` of the gate like a step, and the gate remembers when its last try began. It goes only through the gates of its connections and of the store. That of the database is not for it: a volume can also be read while the disk of this computer is full. `Awake()` tries all gates at once that open by themselves. If one connection is built on another, the connections of a run are both.

In `internal/rcl`: `Config` gets `MayOpen func(path string) error`. The guard asks it for the folder of each backend on this computer and for each option of the kind `File`, before it opens a connection. The engine answers with `Behind`.

**What has to be the same in two places:** the limits of 30 seconds (`rcl.limits.call`, the core); the table of errors (the front, the texts above); `isSame` in `transfer`, which also compares sources of copies; the rule about links that lead back (planner, core).

**What a lens has to know:** `Open` gets a position. For `crypt`, the layer opens the head of the file and then the block in which the position lies, turns `seen` and `now` as for `Look`, and the bytes one after the other. A block that does not open is `remote_error` before one byte of it is given on. `Room` and `Space` are those below.

**The table,** the next free version of the database:

```sql
-- The folders of connections that this computer shows, see docs/design/volumes.md.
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
```

## 10. Where it is, and the tests

| What | Where | Tests that prove the rules |
|---|---|---|
| streams, `Room`, space, `Lost` | `internal/rcl/transfer/{open,stream,space}.go`, `internal/rcl/{reading,listing,parts,sftp,lost}.go` | `open_test.go`, `lists_test.go`, `space_test.go`: every backend of the tests, also through wrappers, with random reads against the file; servers that ignore ranges, end early, send too much or freeze; files that change between two parts; what is left at the server afterwards. `open_dead_test.go`: dead disks of healthy servers, also behind lenses, and a stream beside a transfer with two connections. `volume_test.go`: the same servers through the core and the gates |
| the core | `internal/volume/{common,core,list,read}.go` | `core_*_test.go`: a server in memory with a clock of its own, for every row of the tables in sections 3 and 4, and a model that changes files, breaks off and freezes at random, with one question: is each answer right, or an error? |
| the gates | `internal/queue/{visit,gate}.go` | `visit_test.go`: a wrong password for 50 programs is sent once, also beside a film, a list and a copy from before; dead folders and frozen servers beside transfers, and a model with both |
| the front, the commands | `internal/volume/fusefront`, `cmd/filebridge/mount.go` | the real kernel with a view in memory: errors, signals, numbers and versions of files, mounts that are killed, cut, moved, covered or unmounted by somebody else |
| the front for macOS | `internal/volume/nfsfront`, `internal/nfs3`, `internal/engine/{front,naps,sleep}*.go` | see "The tests" in section 12 |
| the service, the engine, the API | `internal/volume/{service,mount,place,rows,dead,events}.go`, `internal/engine/{volumes,sleep,own}.go`, `internal/api/volumes.go` | a front in memory: every state, a crash between any two steps, each check of a place, `Behind`; sleep with a logind of the test |
| the screens | `ui/src/screens/connections`, `ui/src/fake/volumes.ts` | `volumes.test.tsx`, `ui/e2e/fake.volumes.spec.ts` |
| all together | | `internal/acceptance/volumes_test.go` with the built program and the usual programs of the system, and `ui/e2e/volumes.spec.ts` in a browser. `engine.md`, section 13, has the list |

**How the tests run.** `scripts/test.sh mounts`, or `go test -exec "$PWD/scripts/alone.sh unshare -Urm" ./internal/volume/fusefront`: in a user and mount namespace the tests may mount without root, and nothing is left when they end. `alone.sh` alone is not enough, because it gives its rights away. A test that cannot mount is skipped, and `scripts/test.sh` lists those that must have run (`need`). In the CI they also run without the namespace, as the part `people` on a computer of its own, with the package `fuse3`: only there `fusermount3` is a program with more rights, as for people. A test never mounts outside of its own temporary folder.

# Part 2: writing

Built on Linux. The rules come first, and then the contract. The choice is made for each volume (`read_only`), because a program that deletes or replaces the wrong thing does that at the server, and nobody shall be surprised by it.

## 11. The rules for writing

### The spool and its changes

A **change** is a file that programs have written and that is not at the server yet. Its content is in the **spool**, a folder in the state folder, in files with a number as their name and the mode 0600. Whatever is there is sent in the name of the user. So the engine closes the folder at each start (0700), and does not start if it belongs to somebody else, or if others can change it or put another one in its place: it can be a link to a disk with a folder for everybody. A folder that is open to others and has other files in it is refused too, and stays as it is. A file that belongs to another user counts as missing. If the disk keeps no permissions, so that others can only read there, a warning says so. A row in the database says to which place it belongs. There is one change for each place at a server, also if two volumes show it: two programs on this computer share a file, as on every disk. A place is the exact path. If the server ignores case, or nobody knows whether it does, no second change can have the same path in another spelling. The user can change that rule at the connection while files wait: a change from before is found by its exact path then.

**A version that was closed is never written to again.** So a change has up to two files: its last **whole** version, and the next one, which is being written. The first write after a close begins a new file. It is a copy of the whole one, for which many disks need no room, or empty if the program has emptied the file. The older file goes when it was sent, or when the next one is whole and no upload reads it any more. Otherwise a crash, a full disk or the end of an upload could take away a version whose `close` had succeeded (*tried*, as a search through every order of these steps). The price: on a disk that cannot share blocks, such as ext4, one more line at the end of a file copies all of it.

**Nobody waits for the copy of a large file.** The kernel locks a file while a program writes to it. Whoever deletes the file waits for that and has its folder locked, and everybody who wants something in the folder waits behind him, where not even `kill -9` helps: with 3 GiB on a slow disk that were 31 seconds (*tried*). So from 8 MiB on, the first write only makes a file of the right size, and the content comes behind the program, in pieces of 1 MiB. What somebody reads and is not there yet is copied first, and what a program has written is not copied any more. All of it is there before a `close` or an `fsync` says yes; their wait holds up nobody, and it ends when the program is ended. If the disk fails or is full before the end, the version is `incomplete`. *Rejected:* to copy when the file is opened. A program that has it open all day and never writes would cost a copy, and one that writes after somebody else has saved would wait all the same. *If the engine ends in the middle,* nobody could tell the file from a whole one, because it has its size and zeros in it. So an empty file with the name `<number>.late` is beside it, from before it is made until all of it is on the disk, and no `fsync` says yes before that has gone for good. The next start deletes both. It is as if nobody had written: no program was told that anything is safe, and the whole version before it is sent. *If somebody tries an `incomplete` version again,* that waits for the rest, because the queue reads the file from the disk. If the rest never comes, nobody can send it.

**A writer** is an open file that has written to the change, or has emptied it, since its own opening. The next version is whole when its last writer has gone. The end of one `close` does not say that: a shell that starts a child closes the file once for each of them, and half a file would have taken the place of a good one (*tried*). And an open file that has not written holds nothing back: LibreOffice keeps a document open for writing all day, also right after each save (*tried*). Whoever has only made a new file is a writer who has closed it: it is whole as it is, empty.
- *The kernel lets go of a writer a moment after its `close` has returned.* If another open file begins to write in that moment, or empties the file, and each writer has closed at least once since its last write, the version is whole at once and a new one begins. Otherwise a program that empties the file would take away what the one before it had just saved.
- *If a program is killed while it writes,* its version is `interrupted`, unless another writer goes on: one that has not closed the file since its own last write, or that writes once more before the last one has gone. SQLite does that, also after it has started a child, which closes the file (*tried*). Such a writer says when all of it is whole. The kernel lets go of the file of a killed program only some time after its end, and by then another one can have saved. So the end counts and not that moment: the version is whole too if such a writer has written since the end or has only closed the file since, and if anybody has emptied it. Whoever opens the file in between and only adds something does not make the half whole. Everybody else who has the file open goes along with the half, and gets an error when he reads or writes, a second later at the latest. Whoever opens the file while that is written down waits for it, and gets the good one. It is the same for everybody who still waits for a file that he opens: if it is deleted or gets another name meanwhile, he looks again, because he has nothing of it yet. So does whoever opens it to empty or to cut it, while the half still waits for another writer that has closed it. Whoever goes along with the half hears how long the half is, as long as nobody has looked what has its name by now: at the end that he knows, the kernel would tell him that the file is over (*tried*). The kernel has one cache for all open files, so with the half in it, a program would read a mix of both and could save that (*tried*).
- *If the kernel goes away* (an unmount with force does not do that, but `abort` does), nobody knows whether a writer was done. Its version is `interrupted`. The front tells the two apart by the table: a mount that was cut stays there. But when a mount has gone, the system gives its number to the next one at once, and that can be a volume too, also of another engine. With only the number, a file that was saved right before an unmount counted as `interrupted` then: it stayed on this computer and was not sent before somebody said so (seen once in the CI; here in 4 of 5 rounds of 40 saves beside three others that mount all the time). So the front asks whoever has the number now: a mount that was cut says `ENOTCONN` at once, and any other one that answers is not ours (`isAway`). If nobody answers, a folder above it can be on a server that is away, and then the mount counts as one that is still there. A number that is never used again (`STATX_MNT_ID_UNIQUE`) needs Linux 6.8.

A change remembers its **base**, the only version that may be replaced: size, time and, if the content was read, its hash; or "nothing". When a program begins to write, that is the version that it has last opened for reading at this place in the volume, or has saved there itself. If it has done neither, or opens the file to append to it, it is what the server has at that moment. Otherwise the edit that somebody else has made between reading and saving would be replaced without a word (*tried*). In a rename over a file, the program that renames counts.
- *A conflict is only for what somebody else has changed.* Among the programs of this computer the last one wins, as on a disk, and what it replaces at the server is in the trash. (If they work through two connections that lead to one place, it is a conflict all the same, see "Volumes" in `lenses.md`.) So as soon as the server has what one of them has saved, or one of them has given another file the name, everybody here who has seen something at this place has seen that too. Otherwise it would be a conflict with nobody if two shells write to one file in turn, or if `sed -i`, `make` or `git checkout` change what a shell has written and will write again, and the next `mv` or `rm` would be "Device or resource busy" (*tried*). A deletion does not do that: what is at the place next can be of somebody else, and then nobody here has seen it. And if one of them has only read what somebody else has saved, that says nothing about the others, and neither does it if one of them gives that another name and then its own again.
- *The open counts and not the read,* because the kernel answers reads from its cache and tells nobody. If a program reads through the same open file before it writes, what it has read counts, unless it appends, or a program here has saved the file since: a shell opens a log for one program, and another one adds its lines meanwhile. If it has seen a newer version of somebody else through another open file than the one that it writes to, that does not count: the open file still has the older content, so what is saved there would take the newer one away.
- *A program* is a process and its start. The core remembers the last 10,000 pairs of program and place, in memory. Each time a folder is unmounted, they are written down (`seen`), because a program can go on when the next engine is there. A pair goes along when the program renames the file, and stays when the queue gives the change the name of a conflict: the program knows nothing of that. When the kernel tries once more after `changed`, that changes no pair. After a save that has failed, the program goes by what it has seen before.
- *The queue can be a moment faster than the core.* When a program begins the next version, or changes the permissions of one, the server can just have got the version before it, and the core hears of it only afterwards. The transaction sees that: our own version is the base then (`IsSentSince`), and permissions go to the file at the server. Otherwise the save would be a conflict with nobody, and `chmod 600` would say yes and change nothing (*tried*). For the same reason the core notes what the server has as soon as it reads that in the table, and not only when the queue tells of it: the last list does not have a new file, so that would be missing in its folder for a moment (*tried*). Who can use it there is in the table for that reason too (`Base.Mode`), if the queue has looked.
- *What was forgotten* is worse than what was never there. A program can have read a file before the engine was started again, and save it afterwards. So if nobody can say whether a program has opened the file, and the server has something that we have not sent, the base is **unknown**: everything at the server counts as another version. The time of the file says nothing about that, because `cp -p` and `rsync -t` give a new file an old one (*tried*). That is so in these cases:
  - *The engine did not end in order,* for every program that was started before the next one, in the folders that were mounted (`unseen`). If the computer was started again too, these programs have ended. The price: after a crash, the first save of a program that goes on is a conflict, also if nobody else has changed the file.
  - *The pair of this place had to go.* Of 100,000 of them, the place is still known. With more than that, the programs that have ended are forgotten, and for those that run, every file counts as one that they can have opened. So one program that replaces more than 100,000 files that are there already gets conflicts for the rest.
- *An editor that gives the old file another name,* and deletes it after its save, could take a version away that it has never seen. If nobody can say what it has seen of the file, the deletion is "Device or resource busy" the first time, so the old file stays under the other name. All other renames and deletions of such a program work as if it had seen nothing, or a file manager would have an error for each file after a crash.
- *In a volume in which programs can only read,* the core notes what they open too (`Noter`). Otherwise an editor that has a document open there, whose user then allows writing, would replace what somebody else has saved meanwhile (*tried*).
- *A gap that stays:* in `sort a > b; mv b a`, one program has read and another one renames. What `mv` replaces is what the server has then, also if somebody has saved it since `sort` has read. That version is in the trash.
- *Another gap:* a program has saved in a folder, the folder is deleted, and another folder gets its name. Nobody knows which files are in that, so what the program saves there next can still get the name of a conflict.
- *A program that nobody can name,* such as one in some containers: the version with which the kernel has asked for the open counts.

| State | Meaning | Next |
|---|---|---|
| `open` | a program has it open for writing, and no whole version waits | the last writer goes: `settling`. The last one goes without having written: the row goes too, and nothing is sent |
| `settling` | whole for less than 2 seconds. Editors save in several steps, and a rename or a new write in this time costs no upload. But a file that is saved every second is sent once a minute all the same, also if each version is a new file that gets the name of the one before | `queued` |
| `queued` | a step of the queue. While one is at work, people see `sending`, which is only looked up and never stored | gone, `open` if a program has it open, or `failed` |
| `failed` | the server has refused it for good | the user: try again, save a copy, give it up |
| `incomplete` | a write has failed here, for example on a full disk | the same; it is never sent by itself, because a part would replace a good file |
| `interrupted` | the engine has ended while it had a writer, or that was killed. The reason says it of a program, and without a reason, it was the engine | the same |
| `deleted` | it was deleted, or another file was renamed over it, before it was sent | put back; or gone after 7 days, and earlier if the spool needs the room, the oldest first. The list and the README say so, because no trash has it |
| `kept` | a name that stays on this computer | gone when it is deleted, or with the last volume that shows it, or with the connection |

**What programs see.** At the place of a change they find its newest content, also in `failed` and while the server is away. A change of which nothing is left to send is no change for them: they see what the server has. A file that was opened before goes on with its own content. If it is written to then, and something else has its place by now, that begins a new change under the name of a conflict, and the user is told, as of every other one: the program knows nothing of that name. A version that is `incomplete`, `interrupted` or `deleted` has left its place, as a change of its own: programs see what is there without it, which is the whole version before it, the file of the server or nothing. A new change can begin there, and the old one is only in the list for the user. Otherwise the next program would go on with half a file. That is also so while a program deletes the file: the file of the server is there once more until the server has answered, as in every deletion. The size and the time of what was never whole are written down with the step that makes it `incomplete` or `interrupted`: people decide by the size whether they delete it for good, and the queue compares it with the file before it sends. For such a change, the place is only where it was: no rename and no deletion alters that, and "try again" looks for the folder first and asks for another one if it is gone.

**Opening for writing.** Where a change waits to be sent or is being written, it is joined, and nobody is asked. Otherwise: 1. The gate must be open and the server is asked what is there, as in section 3. 2. One transaction writes the row with the base. 3. Without `O_TRUNC` the whole file is fetched into the spool, for as long as something comes; with it, the new version begins at once. After the last byte, the server is asked once more: if the file has another size or time by then, somebody has written into it meanwhile, and what has come can be half of each version (*tried*). That is `changed`, and the kernel opens the file once more. With the same size and the same time, as within one second on many servers, nobody can tell. 4. Only then the program has its file. So no byte of a program is ever taken before the engine knows what it will replace. Fetching only parts comes later.

**Writing** goes into the spool, and the front does not let the kernel hold writes back, because errors would come too late. Before the first write of a new version, the database says that its file is being written; so after a crash nobody takes a half-written file for a whole one. If a write fails, or if the disk does not take it at the close, the program gets that error, and so does everybody who writes to this version. It is `incomplete` then, and the whole one before it is sent as before.
- *Appending:* what a program writes with `O_APPEND` goes to the end of the file in the spool, whatever position the kernel names. The kernel says that with each write, because a program can change it, and because what comes out of a mapping goes to its place through any open file. Each mount has its own idea of the end, and two programs that append through two volumes would write over each other's lines (*tried*).
- *Reading what grows:* behind the end of a file, the last page that the kernel has of it is full of zeros. A read takes the page first, and then the size up to which the program gets it (`filemap_read`). But when somebody only looks at the file, the kernel takes the new size first and forgets the page a moment later (`fuse_change_attributes_i`). After a write past the cache it is the other way round (`fuse_direct_io`, `fuse_write_update_attr`), and then a read has to be held up between its two steps. In both cases a program that follows a log gets zeros in place of the last lines. Nobody tells it, and it never reads them again. While four programs appended through two volumes, that was one of 1.4 million reads, and if another program looked at the file all the time, between one of 3,000 and 8 of 100 of those that brought something new (*tried* on the computers of GitHub, Linux 7.0). So whoever opens a file to read it while it grows gets it without the cache: while a program has it open to append and for a minute after that, and with another volume over the same place as long as its content is on this computer (`Node.IsHere`). There were none in 5 million such reads after that. Each read of such a file waits for the engine then, about 25 µs, which only programs notice that read a large one in small pieces. All other files are as fast as before. What is only at the server stays in the cache, or each program that opens it would fetch it again.
- *Whoever had it open before* goes on with the cache. If there is no other volume, what a program appends goes through the cache too, so it is in the page before the size is another one: zeros were in 4 of 1.1 million such reads, and in 1,900 of 765,000 before; and with the real `tail -f` and `tail -F` beside `ls`, `grep` and `rsync` on a busy computer in none of 144 tries, and in 19 of 120 before. In 2 of them `tail -F` printed the file once more: while a program writes, the kernel can name a smaller size than a moment ago. That was so before too, and more often. With another volume that would show the line at a wrong place. So there the answers about the size of the file go out one after the other, with two milliseconds for each (`takesTurn`): zeros were in one of 24,000 such reads, and in 2 of 100 before. Nobody but those who look at such a file waits for that.
- *What remains* are zeros that are unlikely and not impossible, as in a file that is cut while somebody reads it: for a program that had the file open before others began to write to it, one that opens it to write as well, one that reads it through a mapping or lets the kernel do it (`splice`, as `cat` into a pipe), and with a kernel before 6.6 for everybody, because there a program could not map a file that goes without the cache.
- *What was tried for that and is no good:* a write that waits until whoever has just read must be done made 100,000 lines take 50 seconds in place of one. If the kernel is told to forget the page (`NotifyContent`), it does not take the size for which somebody is just asking. And an answer that ends where a page ends does not help, because it is the kernel that fills the page with zeros.
- *Emptying:* the front asks the kernel to send that together with the open (`CAP_ATOMIC_O_TRUNC`, in `ExtraCapabilities` of go-fuse). Otherwise nobody can say which open file has done it (*tried*). A new size for a path that is not open is an open, a write and a close in one. The kernel has the file locked for all of that, so only the part that stays is fetched, for 30 seconds at most, and the program waits only one second for the disk. If it has given up by the time the content is there, nothing is cut; if others wait for the same file, they get all of it.

**`close` and `fsync` mean: safe on this computer.** Both wait until the file is on the disk, and a close also writes down when it was. So whoever has seen no error has lost nothing: the version is sent, or it is in the list, which can say "closed at 18:04, nothing was written after that". That it is whole is written down a moment later, when the kernel lets go of the writer (`RELEASE`), because no program waits for that. A file that is still mapped after its close has a writer until then. A close never waits for a server. If the program is ended while it waits for the disk, or is just ending anyway, it is gone at once, and the work goes on without it.

**The limit.** The spool has at most 10 GB and leaves 1 GB of the disk free. After that a write is "No space left on device". What waits is never deleted to make room, only what is `deleted`: the oldest first, no more than is needed, and nothing if all of it together is not enough, because this computer has the only copy. The spool says how much is missing (`FullError`). If the disk itself refuses, as with a limit for the user, only as much goes as the call needs. A file that is fetched gets all of its room before the server is asked for its first byte. The disk does not know of room where nothing was written yet, as in such a file or in a copy that comes behind its program, so the spool counts that itself, and nobody else gets it. If a file has more than 1,000 such parts, as the image of a disk can, each two of them are joined, and it counts for a little too much. Some disks say only half a minute later that a deleted file has made room, such as btrfs (*read*), and whoever believed them would delete one more, and another one. So for 40 seconds after each deletion, and after each cut of a file, the spool counts by itself what the disk gets back: the blocks that the file had, and not its size, because it can have holes. After a restart only the disk knows which blocks a file from before shares with others. btrfs and XFS say it (*read*). Of a disk that does not, nothing is counted ahead, so there more can go than is needed if it is late too. If the disk cannot say anything for a moment, what was known goes on to count, and if nothing was ever known, nothing is written and nothing deleted. A version that shares its room with the one before it counts only for what was written since. The folder can be a link to a larger disk, and no transfer gets to its real place either. `df` shows no more available room than the spool has, see section 5. All that a program hears is that no space is left, also if the disk has some, so `ErrFull` says the two limits to people. And as long as the spool can take nothing, each volume in which programs can save has a warning, unless something `deleted` can go for them. The clients hear of it with the next step of any change; if somebody makes room in another way, the warning can stay until then. When four fifths are used, somebody hears it, also while everything is paused (`internal/volume/room.go`, [engine.md](engine.md), "A pause for everything").

**An encrypted folder** has its files in the spool as they are, without encryption, until they were sent. The question about writing there says so. *Open:* whether the spool is encrypted for such a connection.

### What a crash leaves

| The engine ends | The next one finds | and does |
|---|---|---|
| after the row, before the first write | a row without a version of its own | deletes it and what was fetched: no program has written anything |
| while a large file is still copied for the next version | a file with a mark beside it | deletes both, also if the database is another one by then, and goes on as above. Its number still shows that the database is an older one, see below. A whole version is sent |
| while there is a writer, or before the kernel has let go of it | a file that is being written, and perhaps a whole one | the first is `interrupted`, because it can be half-written, and is synced, so that it stays; the whole one is sent |
| in every other state | the same state | goes on, or waits for the user |
| during the upload, or between it and its name | a row in `uploads`, as for every copy | the rules of the queue: discard, or finish by looking |
| after the file has its name, before the database knows | the same row | the look finds it; then one transaction ends the row and the version that it has sent, and no newer one |
| during a rename or a deletion | a row in `uploads`, as for every move | the look finds out; the places of the changes go along in the transaction that ends it. A version that was written after the step had begun does not: its program has got an error for the rename, and has saved again under the old name. But what is in a folder with another name goes along in any case: nobody can begin with a file there during the step, and at the old place it would wait for a folder that has gone |
| before the file in the spool is deleted | a file without a row | deletes it |
| before a file has got the time that a program has set | the time in the row | sets it |
| while a folder is mounted, or without being able to write down what programs have seen there when it went | its row with `mounted` = 1 | knows nothing of what the programs that go on have opened there, see "What was forgotten" |
| (something else has deleted a file of the spool) | a row without its file | says so at the change, and forgets nothing that was closed |
| (the disk with the spool is missing at one start) | an empty folder in its place, or a link that leads nowhere | an empty folder: as above, a warning says that the disk can be missing, and nothing is forgotten, also not what was being written. The warning comes at each start at which nothing is there of all that waits. As soon as a start finds the files, what waited to be sent waits again, by itself. What programs have saved meanwhile is in the folder that the disk covers, so the warning says to wait until that was sent. A link that leads nowhere: the engine does not start, and says why |
| the database is damaged or an older one, so it begins anew (`internal/state`) | files that this database has never heard of | deletes no whole file: they go to a folder in the spool (`old-<time>`), because nobody else has to allow that, and beside it can be another disk. A warning says where they are, at each start until somebody has deleted that folder. The spool and the database have the same random name in them for that, and no number is given twice. An older database shows itself only by a number that it has never given. So before the first file is moved, the file `database.older` says it, and stays until all of them are at their new place for good. *Open:* if there is no such number, an older database can know a file only as fetched, although a program has saved in it since. Nobody can tell, and it is deleted |
| *power failure* | the same, because each close waits for the disk | the same |

### Sending

A step of the queue sends the whole version of a change when 2 seconds have passed and nobody has begun to write the next one, or after a minute all the same, at the same time as copies and by the same rules: `Upload` with proof, then `Commit` if the base was "nothing", else `TrashFolder` and `Replace` with `Old.Seen` = base. So the version before is in the trash, and nothing is overwritten. An outage shuts the gate and costs no attempt. On a slow disk, the 2 seconds begin when the program has the answer to its `close` (`Steps.Hold`), and they stand still while it waits to give the file its time, its permissions or its last name, because many others can be in front of it. Otherwise the server can have the file before that, and then it is an error for `rsync` (*seen*). The minute stands still for nobody: a program that saves a file every second and gives it its permissions each time would hold it back for ever.
- *The source* is no path of "This computer", because `ownFiles` refuses the folders of the engine. It is a connection of its own for the spool, `wire.SpoolID`, which no client can name and `ownFiles` allows only as the source of an upload. Of the file, only the size is compared with its row: nobody writes to it any more, and not every disk takes every time that a program sets.
- *Somebody writes while it is sent.* That goes into another file, so the copy is no mix, and what is `queued` or `sending` goes on. The number of the file is the **revision** of the change, and it is also in the row in `uploads`. So an upload ends only the version that it has sent. If the change has a newer one then, or somebody has it open, the row stays, and its base is our file as the server has shown it under its temporary name; a look afterwards could already show the file of somebody else. The same holds for another change that was renamed to this place meanwhile. Without this, the last line was lost three times out of three (*tried*).
- *The folder can be another one.* After a restart of a server, a disk can be missing, and an empty folder is in its place. So a change remembers up to three other names that the last list of its folder had. If programs or people here have taken one of them away, before or after the change has begun and through whichever connection, it says nothing any more that this one is missing: otherwise a new letter was never sent if somebody had just deleted the only one beside it in the window (*tried*). But if it is there again, the folder is the right one (`changes.WasTaken`). The same is so for the file itself: a program goes on to write a log that somebody has just deleted in the window, and it was the only file there (`Base.WasTaken`, *tried*). If its base is not there, or is "nothing", it is only sent if one of these names still is, or if a new file had no others beside it. If not, it waits with `path_not_found`, and the user can say "send it all the same". The step never makes a folder.
- *A weak base* (no time, or one that was too new when the program has read the file, see section 3), or the same size with another time, as from a server that changes the time with a rename: the content at the server is compared with the hash of the base first. If there is no hash, because the program has emptied the file, the same size counts as the same file, and another time as another one; the old one is in the trash anyway. The time of a file that we have sent is not weak: otherwise each save would read the one before it from the server. So somebody who saves right after us, in the same second and with the same size, is not seen.
- *Another transfer works at the place:* the step waits until that has ended. The change is safe here, and its reason names the transfer.
- *A program that never closes,* such as a database: nothing is sent, and the list says since when. "Send it now" sends a copy of the spool file, at once: `due` is 0 then, and such a version does not wait for the next one that is being written.
- *Since when:* people compare this time with that of the file at the server. So it is when the first version came that was not sent, or as long as there is none, when the one began that is being written; and not when the program has opened the file, or when the engine was started. If a version that is being written is cut off, and a whole one is there too, it is the last close of that one, which has everything until then.

**Conflicts.** `Replace` or `Commit` says `changed`, or `Commit` says that the name is taken: the change goes to `name (conflict 2026-12-26 18.04).ext`, as a new file, and the user is told. A second one in the same minute gets a number behind the time, and so does a conflict about the file of a conflict: no name has two of these notes. Before it takes such a name, the queue looks whether the server has it already, or programs would find this version there for a moment, and not the file that has the name. The transfer says it once, when the version has its last name, and names the file that somebody else has changed. What was saved in a file that is open in a program without a mounted folder is an exception: there somebody is asked, and nothing gets another name before the answer (`Change.Edit`, see [browser.md](browser.md), section 3). If the program saves again under the old name, its base is what it has saved before. So it replaces the file of the conflict, and that of the other one stays. If the base was deleted by somebody, the change gets the name again, because it is newer. A base that is unknown is a conflict with everything but nothing. If the server has the same size and hash as the copy when that is to get its name, the copy goes, and there is no conflict. If a program has only put the file aside under another name, as a backup, no later version goes there.

*A version never waits for itself.* If the base is a version of ours that is still on its way, the step waits for that. A program can make a file, another one looks at it, and it gets another name before the server has it. If somebody else puts a file of the first name there and ours gets that name again, then what programs have seen under it is ours, and not theirs. So `changes.Rename` takes no version of the change itself as its base: it is unknown, and that is a conflict. Two files that swap their names in this way have each other as their base, and nobody can see that in one of them. So the queue looks through the whole row before it waits (`changes.IsCircle`), and a change that would wait for itself in the end is a conflict too. Before that, such a version was never sent, and the list said for ever that the one before it was still to be sent (*tried*). The rows of an older engine end in the same way.

**Times, versions and numbers.** A server can keep less exact times than a program has set. As long as the server has exactly what we have sent, the volume shows the time of the program and the same version. Otherwise editors say after each save that somebody else has changed the file. A change also keeps the `Node.File` of the file with which it has begun, while it is written, in a rename and after it was sent; a new one comes only with a version that we have not sent. Its `Version` is another one after each write, and a front that sees one that did not come from its own writes lets the kernel forget the content. If the number came from the version, two programs that append to one log would lose lines, and SQLite would stop with "attempt to write a readonly database" (*tried*). For the same reason the number of such a file does not depend on `IsWeak`: while the version is weak, the front opens it without the cache.

**A time for a file that the server has.** `cp -p`, `rsync -t` and `tar` set the time right after they have written a file, and on a slow computer it was sent by then; `touch` does it with an old one (*tried*: all of them ended with an error, and the next `rsync` copied everything again). So `Files.SetTime` changes it at the server: with the open file on this computer and over SFTP, with `MFMT` over FTP, with `PROPPATCH` on Nextcloud and ownCloud, and over SMB. It looks at the file right before and right after that.

- *It is no change of the content.* Somebody else is known only by the size and the time of a file, so everything that knows it by them hears of the new time in one transaction (`changes.HasTime`): the row in `sent`, the base of a change that has begun with the file, and in memory what programs have seen, have open and are reading. So nobody gets a conflict, and the number and the version stay. What somebody else has written gets a row in `sent` too, with a number of its own and without a hash. That is why programs see exactly the time that they have set on a server with whole or even seconds: without it, `rsync -t` would copy such a file each time. It is still a file of somebody else (`Base.IsOthers`) for a program that has seen only the one before, or of which nobody knows what it has seen: with the number alone it looked like one of ours, and those count as seen by everybody here. Then the version of somebody else was replaced or deleted without a word (*tried*). So it was if a program that had seen only the one before opened the file without emptying it, or if both were saved in the same minute and the server lists only that (*tried*): the time of a list counts only for a base that has nothing better, and such a one is weak already.
- *Somebody else has changed it since:* nothing is set, or his version would look old. Right before the request, the file is compared once more with what the look has said, on the disk of this computer by its exact time. Most servers take only a name, so for the time of that one request another file can still come there. The program gets "Device or resource busy". After "Stale file handle", the kernel would try once more, with the new file.
- *It gets the time of an older version,* as after `touch -r` and `rsync --size-only`: with the same size, it looks like that one now. So the number decides who has seen it. What else goes by the size and the time, such as the base of a change, is in doubt from then on, or what somebody else has saved would be replaced without a word (*tried*). If the server has the new time before anybody has asked for it, somebody else has saved the file in that second, and that is `changed`.
- *It gets the time of this moment,* as after `touch`: somebody else can save as many bytes in the same second, and then the size and the time are the same (*tried*: his version was replaced without a word). So for whoever has read the content by then, the base is weak from then on, and the content decides, see "A weak base". A base that is weak or in doubt already stays so, whatever time the file gets.
- *While it is on its way,* the server can show the new time and nobody here knows why. Until the tables know it, lists show the file as before, and whoever looks at it, opens it or deletes it waits. A change at the place is not sent meanwhile, and the time is not set while something is sent or copied there (`in_use`). If the answer is late, the tables hear of it all the same. If it is lost, the program gets the error, and for five minutes everybody who comes to the file asks the server first whether it has happened (`Steps.HasTime`). If the new time is less than two seconds from the old one, only exactly the new one counts as an answer. A server that refuses it has answered: if that counted as lost, a file of the same size that somebody else saves in that moment looked like the one with the new time, and was replaced without a word (*tried*, with `touch`). The same if the disk of this computer refuses to write it down. If a program gives the file another name meanwhile, as `rsync -t` does it, that goes along, because the server can set the time of the open file. It ends when the file goes to the trash or another one comes to the place, also by a step of people: that one can have just this time, as from the same archive, and whoever had seen only the first file replaced it without a word (*tried*). Only after a crash in that moment, the file looks as if somebody else had changed it: nothing is lost, and what a program has read before is a conflict.
- *Through another connection* the same file has another size, and perhaps another name. Its rows there get the new time too, so nobody has a conflict there. But a file of somebody else has another number there from then on, as after a change.
- *Where a server cannot do it,* it is "Operation not supported", without a request: other WebDAV servers, FTP servers without `MFMT`, a connection with the option not to set times, and a file whose size the server does not say. A server that says yes and does nothing is asked again after ten minutes. If a Nextcloud or an FTP server refuses it for one file, only the folder of that file is left alone for so long, because it can be one that somebody has shared only to read, or it belongs to somebody else. In an object store the time is a note at the object, and to change that is a copy of the whole object: it can cost money and hours, makes one more version, and could take away what somebody else has just put there. So no. In a mounted folder nobody can write there anyway.
- *Every disk has a first and a last time,* such as FAT the beginning of 1980, and keeps that one if a program sets one before or after it. The core knows these (`changes.IsEnd`), and programs see the time that they have set. A file can have such a time by chance, so the server is asked all the same. If a server keeps still another time than the one that was set, nobody can tell that from a save by somebody else in that moment: the program gets "Device or resource busy", nothing is lost, and what whoever has read the file saves next gets the name of a conflict.
- *Whoever has it open* and has to ask the server for more asks for the new time. If the file has been replaced by then, it is looked for in the trash with that time. If another program has begun to write to it, he goes on with that.
- *Behind a link* the same rule counts as for permissions.

**Rights.** What a program has made private is never open to others at the server, not for a moment. A change remembers who may use its file (`changes.Mode`), and that says one of three things:

| From | What it means |
|---|---|
| the program, with `chmod` (`set`) | the file gets exactly these bits |
| the program, when it has made the file (`made`) | whoever could not read it with these bits gets nothing. All others get what they have with every new file at the server: the settings of this computer (`umask`) say nothing about the people there, and a folder for a group stays one. Who could start it with these bits can do that there too, if he can read it. The mode 0 counts as 0600, and as 0700 for a folder, because 0 means here that nobody knows it |
| the file at the server, when a program has begun to change it (`base`) | a version that takes its place gets its permissions anyway, by the rules of a replacement ([engine.md](engine.md), section 8). But if somebody has deleted the file, or if the version gets the name of a conflict, nobody can read it who could not read the old one, also if a program gives it the place of a third file afterwards. A `chmod` of a file that somebody else has put there never opens the old one, which a program can still have open. The new file can belong to another group, so the group gets no more than all others. If the server says 0, as for a list of passwords that only root reads, that counts as 0600 too, and as 0700 for a folder. A server that leaves the mode out has said nothing |

- *If somebody is shut out,* the copy is closed from its first byte, and gets its last permissions right before its name. If the old file has an access list, its bits change together with the list, so the old ones open nothing for a moment. That is so after a retry and after a restart too, because the change has it in the database. If the server refuses to close it, nothing is sent: the change has `failed`, and the text says that `chmod a+r` lets it go. A server that says yes and changes nothing, such as `rclone serve sftp`, or a disk without permissions, keeps none, and is as WebDAV: every file is as open there, and nobody can alter that. One that says yes and takes over only a part, so that a group can still read the file, keeps some, and that counts as a refusal.
- *What programs see* is what the server has: the lists of an SFTP server say it, and after a file was sent, they are those of its change until the next list. If it is not for everybody, the queue looks once more, because some servers keep none. It must be right, because vim and others give the new file the permissions that they have seen at the old one. If nobody knows them, as over WebDAV, SMB and FTP (`KnowsModes`), files are shown as 0644 and folders as open to others, whatever a program has said: nobody must believe that something is private there. Then `chmod` does nothing and is no error, or `tar` and `cp -p` would fail.
- *For a file at the server and for a folder,* `chmod` waits for the server (`Steps.SetMode`). If that refuses, it is an error if somebody can read the thing who should not. If a transfer puts another file at that place meanwhile, nothing changes, and the program gets an error. Otherwise nothing is lost by it, `tar` and `rsync` go on, and the folder shows what is so. What is on its way into a folder or out of it is no reason to refuse: `tar` and `cp -a` set the permissions of a folder last, when it has everything on a disk, and here some of it is just being sent. Until all of it has arrived, the owner keeps the right to write there, or the server would refuse the rest. A folder that a program makes private is closed before `mkdir` returns. The folder of the volume itself stays as it is: it can be the home folder at the server, and with some permissions nobody can log in there any more.
- *A gap: the group.* Nobody sees to which group a file belongs, so a program that makes it anew keeps the bits and not the group. And every folder shows a group that can do everything, because programs look at that before they try. So if a program says 7 for the group of a folder, that means what the group has, or as much as all others get.
- *A gap: a folder that somebody else makes in the same moment.* `MakeFolder` says yes to one that is there already. So if two computers with one account make the same folder at once, and a program here wants it to be private, it closes that of the other one. Only one more question for each folder could tell the two apart, and not on every server.
- *A gap: a file with a version that was not sent yet.* `chmod` goes along with that version, and the one before it at the server stays as it is until then. If the new one is never sent, because its program was killed or the user gives it up, the old one is as open as before.
- *A gap: a new folder* is open for a moment before it is closed, and empty.
- *A gap: a folder that nobody may write into,* as with `chmod 555`. If something is still on its way into it, it stays writable for its owner, also afterwards, and shows that. Whoever sets it once more gets it.

**What stays on this computer** (`kept`): the lock files of office programs, `.~lock.*#` and `~$*`. They are shown in the volume, and those with content are named before a volume or its connection is removed. The price: colleagues do not see who has a document open. Each rename decides anew. From such a name to another one, the change is `settling`, with the base of its new place. From another name to such a one is `EXDEV`, and programs copy. So the list has only names that no program uses on the way to a real one: `rsync` first writes `_config.yml` as `._config.yml.XXXXXX`, and with `._*` in the list it was never sent (*tried*).

### Names

- **Which names are refused:** every name of section 3 that is not shown, with "Operation not permitted". A file manager then offers to delete for good, and that goes to our trash. If the server ignores case, or nobody knows whether it does, a name that differs from an existing one only in case is "File exists".
- **A new name** is looked for at the server right before. An FTP server never says for certain that something is missing: that it answers and does not show the name has to do, or nobody could make anything there. If something is there all the same, such as a name with a dot in front that many of them hide, the queue finds out before it takes its place, and the change waits in the list. *If a file is there by now* that a list from before did not have, the answer is `changed`. The kernel looks again then, and opens the file without a lock on the folder: to fetch it can take minutes, and everybody else in the folder would wait (*tried*). *A ／ in it* is written as the server does it (`Steps.Slash`), as in a copy. For a name that is there, the list, a change or our last step says how: with the other way of writing, the server would get a second file that looks the same on this computer (*tried*). The front gives a folder or a file that a program has renamed the name as it is written there, and not the one from the kernel: in an encrypted folder these are two names, and right after `mv a 1／a` nothing in it was found (*tried*).
- **What a program has seen counts.** A rename or a deletion is only for the file that the program has last opened or saved. If the server has another one, that is an error, "Device or resource busy". vim gives the old file another name, writes the new one and deletes the old one: without this rule, that would be the version of somebody else. A deletion has this error only once for each file, because a file manager opens files to show them, and what is deleted can come back. That counts for the deletion alone: a save of the same program still replaces nothing that it has not seen. For a program that has seen nothing, the file of the list counts, and if that is out of date, the core looks and tries once more. If it has saved a file with an unknown base and that was not sent yet, whatever the server has there is another file.
- **Make a folder:** at once, with `MakeFolder`. It is no item.
- **Delete.** A file at the server goes to the trash of the connection with one rename, by the queue, and the program waits for the answer, 30 seconds at most. If nobody knows how it has ended, the program gets an error, and the row stays as for every move. A change of the file, or one that the server has never seen, becomes `deleted`, and is an item of the same deletion; "put back" makes it a change again. Otherwise somebody who has moved 500 pictures into the volume, and deletes the folder by mistake, gets back only those that were sent. If it is just being sent, that is given up first, and if the copy is about to get its name, the program waits for that. Only what is still `settling` or `kept`, or was never whole, is gone at once, such as the temporary files of an editor. A version that has waited behind a large one is as old as its close. If a version before it gets its name while the program waits, the server has the file by then, and both go: with the last one alone, the first one would be there again. A file that is deleted while a program has it open loses its name, and what is written into it afterwards goes with the last close.
- **Links.** A program sees a folder where the server has a link to one. `rm -r`, `mv` to a disk, `rsync --delete`, `git clean` and file managers go into it, and would empty the folder to which it leads, also one outside of the volume (*tried*). On a disk only the link goes. So *what is behind a link stays there*: before a file or a folder is deleted, or gets a place in another folder, the server is asked about each folder between it and the top of the volume. If one is a link, that is "Operation not permitted", with a warning that names the link, and `rm -r` ends with an error.
  - *Names can change behind a link,* also from one folder there to another, as long as the nearest link above both is the same. Nothing leaves then. `rsync --delete --backup` gives files there other names.
  - *What a program has made there itself, or has given its name,* it can delete: vim has a file for a crash, and gives the old version another name at each save. That ends as soon as it reads the list of this folder, and with the engine. A file manager can have put the files there an hour ago, and nobody deletes a folder without its list. So a shell script cannot delete the temporary file that it has made with another program there.
  - *What the server has never seen* can go also while that is away and cannot be asked, because it can be put back. A silent server has 15 seconds to say it, and a folder that was silent a moment ago holds up nothing: the kernel locks the folder, so there has to be time left for the deletion itself. If the server says that this is a link, it stays too. Names that stay on this computer (`kept`) can always go.
  - *Permissions* stay as they are behind a link too. Whoever changes them for all of a folder (`chmod -R`) does not follow a link on a disk. What a program has made there itself, it can also open or close, and that holds for folders too: `tar` gives those of an archive their permissions when all is in them.
  - *The link itself* can get another name. It can be deleted if the folder behind it is empty, with `rmdir` or `rm -r`; then the link goes to the trash, and the folder stays. Otherwise the user deletes it with filebridge at its connection.
  - *The folder of the volume itself* does not count, although it can be a link: the user has chosen it. So whoever works behind a link all the time mounts that link by itself, and everything can be deleted there.
  - *A program that saves in a file that is a link* gets "Operation not permitted" at the open, before it writes, and also when it renames a new file over the link. The link would have to go, or else each save would be a conflict with nobody (*tried*). That counts too for a link that leads nowhere: programs do not see it, but it has the name. To give the link another name and write a new file, as editors do it, works as on a disk.
  - *An answer counts for as long as a list,* and is forgotten when a program renames or deletes a folder there. So somebody who puts a link into the place of a folder in the last seconds is not seen; then a file is only deleted if one with the same size and time is behind the link.
  - *Who tells:* SFTP servers. FTP servers in their lists, or as ProFTPD does it: it says "folder", but with the size and the mode of the link. SMB servers by the path of what they have opened, and Samba 4.17 to 4.19 only by the path of something in the folder. If an SMB server refuses to say it, nothing is deleted there; it is the same with every rename.
  - *What is left:* WebDAV, Samba with `wide links`, FTP servers that show a link as what it leads to and say nothing else, and shortcuts to folders at online services such as Google Drive (*read*, `drive.go` of rclone). Nobody can see there what is a link, and to refuse every deletion in a folder would leave nothing of the volume. So programs still go through it, and what they delete is in the trash of the folder behind it. The README says so.
  - *Rejected:* to show such a link as an empty folder, or not at all. Whoever mirrors the volume would delete the copies of everything behind it. To ask only `rm` or its like: a program is no name, and `find -exec rm` is two of them.
- **Rename over a file, if the server has both.** That is how `git commit -a` saves its index when somebody writes the message in an editor, and whatever else writes a new file for longer than two seconds: compilers, downloads, `rsync --delay-updates`. It works as on a disk (*tried*, with `git` and an editor that needs four seconds).
  - *What happens:* the replacement of the queue ([engine.md](engine.md), section 8), with the file itself in the place of the temporary copy (`Upload.Renames`, `internal/queue/over.go`, `internal/rcl/transfer/over.go`). The old file goes to the trash beside it, right after that the new one gets the name, and one call does both. The rows are the same as for a copy: one in `uploads`, with the step `move`, and one in `trash` with its number. So the database names the place of both files at every moment. If the second rename is refused, the old file gets its name back.
  - *What is different from a copy:* the file is the only one there is. It is never deleted, and never sent once more. Nobody has read it, so its size and its time prove it. It keeps its own permissions: it has been at the server with these already, and on a disk it is the same. A server that was ended between the two names of one file (OpenSSH), or in the middle of a copy (WebDAV), leaves it twice. Then the old name goes, but only after both were read and are the same. If anything else is at the old name by then, somebody has used that again, as with `index.lock`: the rename has happened, and their file stays.
  - *What counts is what the program has seen,* for both files, as for a deletion. If somebody else has changed one of them, that is "Device or resource busy", and nothing has happened. A program that has seen nothing of the old file, such as `mv`, means what is there, and that is in the trash.
  - *Changes:* a change of the new file goes along. That of the old one goes with the old file, in the transaction that ends the step: it is `deleted`, or gone. What is just being sent is stopped before, or waited for, in both places. If the server has only the new file, and the old one is only a change, that is a plain `Move`, and the change goes all the same.
  - *Between the two renames* the server has nothing at the name. No program finds that. Until the step is over, all volumes show both files as they were: the core as long as its program waits, and after that the queue says so (`Steps.Between`), also after a crash and for as long as the server is silent. Whoever opens one of the two, sets its permissions or its time, or gives the name to one more file waits for the end, for 30 seconds at most. Otherwise the new file had the size of the old one until the next list, or what an editor saved then was in conflict with nobody (*tried*). Through another connection nobody knows the old size. There, a list waits for two seconds, and a look at the name is "Device or resource busy" and not "No such file".
  - *Whoever has the old file open goes on with it.* If the server has to be asked for more of it, the core finds its place in the trash (`Steps.Kept`), and opens it there. It has to be the same version, and the first one that was replaced there since the file has got that name. By the version alone, a program read another file from the same archive to its end, if that had had the name before or after its own (*tried*). A deletion, or a step of people, ends that. What a program writes to the old file afterwards gets the name of a conflict, as after every other rename over a file.
  - *If the program does not wait any more,* what has begun is finished or taken back. If it had not begun, it does not begin.
  - *Refused as before* ("File exists"): over a folder, with `RENAME_NOREPLACE`, in a folder in which there can be no trash, if the server does not say how large the files are, and if somebody else has taken the new file away at the server, so that only a change of it is left.
- **`rm -r`** deletes the files first, each into the trash beside it, and then the folder, in which this trash is. So `rmdir` is allowed if a new list has nothing but names of ours, nothing is known to be missing in it (`Lost`), and no change has its place there. A list over FTP is never proven, but the folder is only renamed, so what nobody has seen comes back with it. Then the folder goes to the trash of the one above, and the places of what is in it change in the same transaction. Putting a file back needs the folder first; the button for the whole hour does both.
- **Rename.** *A change that the server has never seen:* only its row changes. If a file has the new name, the base is the version of that one, by the rule above. If another change has it, the base of that one is taken over, and that one is `deleted`, or gone if it was still `settling`. This is how most editors save, and the temporary name never gets to the server (*tried*). *A change whose file at the server is gone:* only its row changes too. In another folder it is a new file then, because nothing of it was ever there that could be missing; in its own one, it waits for one of its neighbours as before. *A file at the server:* `Move` by the queue; a change of it gets the new place in the same transaction. *A folder:* the same for all changes below it, and for open files that have lost their place in it. What begins there before the queue has the step, which can wait for a sending, goes along too, or keeps the folder from being deleted. After that, nobody can begin a file there, also if the folder is deleted: it is "Device or resource busy" until the step is over (`Thing.Leaves`). On a slow disk, the core hears of the end later. Until then, whoever begins a file waits, and if the folder has gone, has to look again (`changed`). So does whoever begins something at the new place, or with the name of a folder that is just being made: his file would get the name of a conflict, although nobody else has one there. If two steps go one after the other at the same place, such as `rm a` and `mv b a`, the second program has its answer only when the core knows the end of the first one. Otherwise the first one could take the new file out of the folder again, until the next list. *One that is being sent:* as for a deletion, 30 seconds at most, then "Device or resource busy". A version whose copy is complete gets its name first. Then the core looks once more, or the new name would have the size of the version before, which can be 0 (*tried*). The next version waits until the core knows of the rename. *One that is still being written:* its row changes like any other, and its writers go on. *To a name that a program still has open,* although its file is gone at the server: that file loses its place first, or the change would stay under the old name. *Over a file that exists,* if the server has both: see above. *Two names against each other* (`RENAME_EXCHANGE`): "Invalid argument". *Into another volume,* or into another part of a `combine` that is at another server or has another key: `EXDEV`, and programs copy and delete by themselves.
- **Times** can be set on a file that is being written, on a change until it is being sent, and on a file at the server, see "A time for a file that the server has" above. Those of a folder, and owners, are accepted and do nothing, because `tar` and `cp -p` would fail otherwise. One thing is left: for a folder that is there already and belongs to somebody else, `cp -p` first takes the rights of all others away, with an access list. Only the owner may set one, and the kernel refuses it without asking us. So `cp -a` copies everything into such a folder and ends with 1, without a word (*tried*). If the folders belonged to the user, git would start what somebody at the server has written into a repository. For permissions see "Rights" above. Links, devices and extended attributes are "Operation not supported".
- **Locks** stay in the kernel, which has its own for each mount. So two programs that use one file through two volumes do not see each other's.

**One transfer for each hour and volume,** with the operation `volume`: "In the folder NAS: 212 deleted, 3 sent". Otherwise `rm -r` would fill the list. Its deletions are one operation in the trash, so one button brings them back. It reserves nothing as a whole; each item reserves its place only from its beginning to its end, or a copy into the same folder would wait for an hour. It is `finished` whenever none of its items is open, and `active` again with the next one of the same hour. One file that waits for its folder can keep it open for days, so what was deleted in it can come back also before its end. Nobody can pause, cancel or repeat it: a program waits for each rename and each deletion, and what was not sent has a list of its own. So an item that was refused, or that nobody waits for any more before it has begun, goes without a trace, and an upload that has failed for good leaves only its change.

**Order with everybody else.** A rename, a deletion or a copy that is asked for elsewhere is `in_use` if a change that was not sent is at, below or above its place. Names that stay here (`kept`) and what has left its place do not count. A program that deletes or renames something with which a transfer works, or that writes where one takes something away or puts something, gets "Device or resource busy". It may write to a file that a transfer only reads: otherwise nobody could save while a large folder is copied from the server.

**The end.** *Unmount:* what waits is sent also without the folder. *The engine:* no new opens for writing, up to 5 seconds for programs to close, then the volumes go; what still has a writer is `interrupted` at the next start. So this step of the end has 15 seconds. *Whoever turns the computer off* has to know what is only there: `unmount`, `engine stop` and `status` say how many files that are, and so does the log of the engine at its end. If nobody can count them in time, they say that. *A volume or a connection with changes* cannot be deleted, also not with `force`: only the user gives a change up, one by one, with a question. What is `deleted` counts as what is in the trash of the connection.

**Which connections can be written to:** those for which `Replace` works. Object stores, `union`, `chunker` and `compress` stay read-only, with the reason. An encrypted folder and every other lens can be written to wherever the server below can: the engine seals and renames there itself, and not rclone. Past the lens, in the folder of an encrypted one, programs can only read ([lenses.md](lenses.md)).

**Later:** of the versions that we have sent ourselves within one hour, and that nobody else has touched, only the first stays in the trash.

### The contract for writing

**What was decided, and why:**
1. *The front says who writes:* it turns the thread of a request into a process and its start (`Program`), because only the kernel knows, and a number alone is used again. A **writer** is an open file, and not a program, because only an open file has an end that the kernel tells. `FLUSH` is `File.Flush`, `FSYNC` is `File.Sync`, and `RELEASE` is `File.Close`.
2. *`internal/spool` has the files and nothing else,* so its crashes can be tried without servers and without a mount. *`internal/changes` has the tables and every step of a row* as functions for a transaction, because the core and the queue both change these rows, and two texts of one rule would differ some day. Nobody else writes into these tables. It is built already, and not only written down, because a fake of it would be the same work.
3. *The core shows the changes from its memory,* laid over the lists of the server, because the kernel asks for each name up to four times. The database is the truth: after each step the core reads the rows again that it is told of. The queue tells it (`Steps.Tell`), because only the queue knows when a step has ended.
4. *The queue finds the work in the table `changes` itself,* so that nothing has to be told twice after a crash. A sending is an item with `how = 'copy'`, a deletion one with `'trash'`, a rename one with `'move'`, all in the transfer of this hour and volume. `Old.Seen` is what the queue has just seen at the server, after it was compared with the base. `uploads.version` is the number of the file, and the transaction that takes that row away ends the version (`changes.Sent`). For a deletion or a rename, the program waits for the end of its item.
5. *`in_use` is decided inside of the transactions that write:* `Steps.Busy` in those of the core, and `changes.Unsent` in those of the queue. The database lets one writer in after the other, so neither can miss the other.
6. *The spool is the connection `wire.SpoolID`.* `rcl` knows its folder from its `Config`, the store does not know it, and so every route says `not_found`. `ownFiles` lets it through only as `Upload.Source`, and only if the path is a number.

**In every function below:** nobody holds the lock of the core or of the queue during a transaction or a call of `Steps`. After an error of `internal/changes`, the caller undoes the transaction. `not_found` there means that the queue was faster: the change was sent or is gone, so the core reads the place again and begins anew. The numbers in `gone` are files of the spool without a row: whoever has made the transaction deletes them after it, and the queue leaves that to the core (`News.Files`). If the engine ends before that, the next start does it.

```go
// In internal/spool. It knows numbers, and neither servers nor programs. They come from the table versions, whose row is written before
// the file is made, so none is ever used again.

// Config says where a spool is and how large it can be.
type Config struct {
	Folder string
	// Database is the random name of the database whose numbers these are, see changes.Database.
	Database string
	// Most is how many bytes the spool can have, and Leave how many stay free on the disk.
	Most, Leave int64
}

// FullError is ErrFull for whoever can make room.
type FullError struct {
	// Missing is how many bytes have to go before the same call can work.
	Missing int64
	// OfDisk says that the disk has refused although it should have the room, as with a limit for the user. Then Missing is all that the
	// call needs, and if it is refused once more after so much has gone, it is of no use to make more room.
	OfDisk bool
}

// Spool is a folder with files. All calls can come at the same time.
type Spool interface {
	// Make makes an empty file. If there is one with this number already, something is wrong with the database: that is an error, and
	// the file stays as it is.
	Make(n int64) (File, error)
	// Copy makes a file with the content, the size and the time that another one has at this moment. Where the disk can share it, that
	// needs no room. After an error, also that of ctx, nothing is left of the new file.
	//
	// It does not wait for the content of a large file: that comes behind whoever uses the copy. It looks as if all of it was there, only
	// Sync takes as long as the rest needs. If something goes wrong with that, the copy is broken as after a write that has failed.
	Copy(ctx context.Context, n, from int64) (File, error)
	// Open returns a file that is there. All who have opened one number share it. The error is fs.ErrNotExist if it is gone.
	Open(n int64) (File, error)
	// Delete takes a file away. It is no error if it is gone. Whoever has it open goes on, as on every disk.
	Delete(n int64) error
	// Room is how much the spool can still take. It asks the disk at most once a second.
	Room() int64
	// Frees is how much more room there is after Delete. It is 0 if the file is not there, or as long as somebody has it open.
	Frees(n int64) int64
	// Tidy is for the start, when nobody has a file open. It deletes those that have no row. If a number is above last, the database is
	// older than the spool, and nobody can say what has no row for a good reason: then all of these go to a folder in the spool, which is
	// aside then, and nothing is deleted.
	Tidy(rows []int64, last int64) (aside string, err error)
}

// File is a file of a spool. Several calls can come at the same time, and none sees half of another one.
type File interface {
	io.ReaderAt
	// WriteAt, Append and Truncate return ErrFull if there is no room. The file is as long as before then, and whoever has made room can do
	// the same once more. Otherwise, and after every other error, nobody knows what the file has: whoever writes says that the version is
	// incomplete, and never that it is whole.
	WriteAt(p []byte, off int64) (int, error)
	// Append writes at the end and says where that was.
	Append(p []byte) (off int64, err error)
	Truncate(size int64) error
	Size() int64
	// Time is the one that the copy at the server will have: that of the last write, or what SetTime has said after it.
	Time() time.Time
	SetTime(at time.Time) error // an error takes nothing away
	// Sync returns when the content, the size, the time and the name of the file are on the disk. That can take long, and nobody else has
	// to wait for it. After it has failed once, it always fails: the system says it only once, and a second try would look like a success.
	Sync() error
	// Close has to be called once for each Make, Copy and Open.
	Close() error
}

// Open returns the spool in a folder, and makes that if it is missing. If the files there belong to another database, they go to a folder in
// it, which is aside then, and none is deleted.
func Open(cfg Config) (s Spool, aside string, err error)

// IsThere reports whether a folder is the spool of a database. If it is not, although the database knows of files in it, its disk can be
// missing: then an empty folder is in its place.
func IsThere(cfg Config) bool
```

```go
// Package changes has the tables changes, versions, sent, seen and unseen, and every step of their rows. The caller brings the transaction. The types
// Change, Base, Version, SentFile, New and Beginning, and what each function does in every case, are in the package: it is built.
var (
	ErrSending error // a step of the queue sends a version of it: Steps.Stop, and then once more
	ErrSeen    error // the server has a file at its place, so the tables alone are not enough
)
func Database(tx *sql.Tx) (id string, err error) // the random name that this database has for the spool
func Recover(tx *sql.Tx, look func(n int64) (size int64, at time.Time, ok bool), now time.Time) (rows []int64, last int64, err error)

// For the core.
func Begin(tx *sql.Tx, n New) (Change, error)                                  // before the first open for writing at a place
func Next(tx *sql.Tx, change int64, how Beginning, now time.Time) (Begun, error) // before the first byte of a version
func NotBegun(tx *sql.Tx, change, version int64) (gone []int64, err error)     // its file could not be made
func Closed(tx *sql.Tx, change int64, v Version) error                         // a close, when all is on the disk
func Written(tx *sql.Tx, change int64) error                                   // before the next byte after a close
func Whole(tx *sql.Tx, change int64, v Version, now time.Time) (gone []int64, err error) // the last writer has gone
func Broken(tx *sql.Tx, change int64, as wire.ChangeState, why *wire.ErrorPayload, now time.Time) (left Change, gone []int64, err error)
func Ended(tx *sql.Tx, version, size int64, at time.Time) error                // after Broken: what there is of it
func Left(tx *sql.Tx, change int64) (gone []int64, err error)                  // no program has it open any more
func Rename(tx *sql.Tx, change int64, to New, now time.Time) (gone []int64, err error) // the server has never seen it
func SetTime(tx *sql.Tx, change int64, at time.Time) error                     // before it is sent
func SetMode(tx *sql.Tx, change int64, mode *Mode) error
func NewMode(bits fs.FileMode, from ModeFrom) *Mode                            // nil if the bits say nothing
func SaveSeen(tx *sql.Tx, all []Seen) error                                    // what programs have seen, when a folder was unmounted
func SaveUnseen(tx *sql.Tx, until time.Time, folders ...wire.Location) error   // nobody knows what programs have opened there until then
func ReadSeen(tx *sql.Tx) (all []Seen, unseen map[wire.Location]time.Time, err error)

// For the queue.
func Due(tx *sql.Tx, now time.Time) (some []Change, next time.Time, err error)
func Take(tx *sql.Tx, change, version int64, now time.Time) (bool, error)      // with the item, in one transaction
func Stopped(tx *sql.Tx, change int64, now time.Time) error                    // its item and its upload are gone
func Discarded(tx *sql.Tx, version int64) (gone []int64, err error)            // an upload has ended without Sent and Failed
func Sent(tx *sql.Tx, change, version int64, is Base, now time.Time) (gone []int64, err error)
func Failed(tx *sql.Tx, change, version int64, why *wire.ErrorPayload) (gone []int64, err error)
func Diverted(tx *sql.Tx, change int64, to wire.Location, base *Base) error    // the name of a conflict
func Remove(tx *sql.Tx, change, item int64, now time.Time) (gone []int64, isKept bool, err error)
func Moved(tx *sql.Tx, from, to wire.Location, ignoreCase bool, last int64, now time.Time) error
func Removed(tx *sql.Tx, at wire.Location, ignoreCase bool, last, item int64, now time.Time) (gone []int64, err error)
func HasTime(tx *sql.Tx, t *Timed, ignoreCase bool) (touched []int64, err error) // a file at the server has got another time from a program
func Last(tx *sql.Tx) (int64, error)                                           // for uploads.version when a rename or a deletion begins
func Unsent(tx *sql.Tx) ([]Change, error)                                      // for in_use
func SentAs(tx *sql.Tx, version int64) (SentFile, bool, error)
func ConflictName(name string, at time.Time, number int) string
func IsConflict(name, of string) bool

// For people.
func Retry(tx *sql.Tx, change int64, to *wire.Location, ignoreCase, isForced bool, now time.Time) error // also for what was deleted
func Hurry(tx *sql.Tx, change int64) error
func Reserve(tx *sql.Tx) (n int64, err error)                                  // a number for a copy of what is being written, and
func Copied(tx *sql.Tx, change int64, v Version, now time.Time) error          // when the copy is there
func GiveUp(tx *sql.Tx, change, version int64) (gone []int64, err error)
func Expired(tx *sql.Tx, before time.Time) (gone []int64, err error)
func Oldest(tx *sql.Tx, missing int64, frees func(n int64) int64) (gone []int64, err error) // for room; frees is Spool.Frees
func HasDeleted(tx *sql.Tx, frees func(n int64) int64) (bool, error)                        // whether Oldest has something to forget
func StepOf(tx *sql.Tx, c Change) (Step, error)                                // what the queue does with it

func Get, ByID, At, Below, All, VersionOf, SentIn                              // look, and change nothing
```

```go
// In internal/volume.

// Program is one that asks: a process and its start, because the system uses numbers again. The zero value is one that nobody can name.
type Program struct {
	PID   int // of the process, and not of the thread that has asked
	Start time.Time
}

// Everybody stands for all programs since the start of this computer. It is for a front whose system does not say which of them asks, see section 12.
func Everybody(booted time.Time) Program

// Access is how a program opens a file.
type Access struct {
	Write  bool
	Append bool // it only adds to the file, so what it replaces is what the server has, whatever it has read before; see AtEnd
	Empty  bool // the file is empty from the moment on in which it is open, and that counts as a write
	IsNew  bool // for Create: exists if something has the name
	// Mode is for Create: the bits with which the program makes the file, or 0. Whoever may not read it with them never gets to read it at
	// the server either.
	Mode fs.FileMode
	// Size is for a program that only gives a file another size: it has that from the moment on in which it is open, which counts as a write.
	// The kernel locks the file for that, so it has 30 seconds, and only what stays is fetched. 0 is the same as Empty.
	Size *int64
}

// LongestName is how many bytes a name can have on most disks. Those of a server can be longer, but a new one is mostly refused.
const LongestName = 255

// Writable is the View of a volume that is not read-only. The rules of View hold: each call ends soon after ctx.
//
// After nil, what a call says is on the disk of this computer, and for MakeFolder, Remove, RemoveFolder and the Rename of what is at the
// server, it is there. If one of these four ends with an outage or with the end of ctx, it can have happened or still happen, and
// whoever looks again sees what has become of it. After every other error, nothing has happened. in_use is for something with
// which a transfer works.
//
// The kernel locks a folder during Create, MakeFolder, Remove, RemoveFolder and Rename. So all that one of them waits for has 30 seconds
// together, and then the error is remote_timeout.
type Writable interface {
	View
	// OpenFor is Open for a program. Every open file of such a volume comes from here or from Create. To write, it needs the server,
	// unless a change is there already, and fetches the whole file, for as long as something comes. changed as for Open. ErrLink: the file
	// is a link, and nobody could give the new content its name without taking that away.
	OpenFor(ctx context.Context, file Node, how Access, by Program) (File, error)
	// Create makes a file that is only on this computer until it is sent. changed: a file has the name by now, and OpenFor opens that,
	// which can take long. exists: the same with IsNew, and for a folder, or a name that is there in another spelling. ErrName.
	Create(ctx context.Context, folder Node, name string, how Access, by Program) (File, error)
	// MakeFolder makes a folder at the server. exists, ErrName. mode is as Access.Mode. If the server does not close the folder for others,
	// that is an error, and the folder is there all the same, and empty.
	MakeFolder(ctx context.Context, folder Node, name string, mode fs.FileMode, by Program) (Node, error)
	// Lists says that a program is about to read the list of a folder, see ErrLink. It asks nobody.
	Lists(folder Node, by Program)
	// Remove puts a file into the trash. Whoever has it open goes on with a file that has no name. changed: the program has opened or
	// saved another one there. This error comes once, and then whoever insists deletes what is there. A front must not say it with
	// ESTALE, or the kernel insists by itself. ErrLink: the way to the file leads through a link in this volume, and the program has not
	// made the file itself, or has read the list of its folder since. On a disk, whoever deletes a folder deletes only the link.
	Remove(ctx context.Context, folder Node, name string, by Program) error
	// RemoveFolder puts a folder into the trash that has nothing but the trash of filebridge in it. ErrNotEmpty. ErrLink as for Remove. If
	// the folder is a link itself, only that goes.
	RemoveFolder(ctx context.Context, folder Node, name string) error
	// Rename gives something another name in this volume. A file that has the name goes to the trash. exists: with isNew, or for a folder; ErrElsewhere:
	// the new name stays on this computer, or is at another server; changed: as for Remove, but each time. A file that a program has written
	// keeps its Node.File, and so does a folder. The front has to change the paths of its nodes. ErrLink: it would take something away from
	// behind a link, or replace one.
	Rename(ctx context.Context, folder Node, name string, to Node, newName string, isNew bool, by Program) error
	// SetTime gives a file another time that this program has not open for writing. If it is at the server already, that changes it there, and has 30
	// seconds. It is no change of the content: Node.File and Node.Version stay. errors.ErrUnsupported: the server cannot do it. changed: somebody else has
	// saved the file since, and with this time it would look old, so a front must not say it with ESTALE, see Remove. ErrLink as for SetMode.
	SetTime(ctx context.Context, file Node, at time.Time, by Program) error
	// SetMode changes who can use a file or a folder at the server, to exactly these bits. For what is not there yet, they go along with it.
	// If the server does not change them, that is only an error if somebody can read it who should not. Node.Mode has what is so. ErrLink: it
	// is behind a link, and the program has not made it itself, or has read the list of its folder since. A file that has lost its name has no
	// path here. changed: there is another file or folder by now.
	SetMode(ctx context.Context, what Node, mode fs.FileMode, by Program) error
	// Now is how a file looks at this moment, by its Node.File. It asks nobody. For what no program has written, it returns the node, with the
	// permissions that the server has by now. If its Version has become incomplete or interrupted, Now says how much of it there is.
	Now(file Node) Node
	// IsShared reports whether programs can write to the same files through another volume. Then a front must not go by what it has known of
	// the size of a file a moment ago.
	IsShared() bool
	// Room is how much programs can still save here before something was sent. Space says only what the server has.
	Room() int64
	// Longest is how many bytes a name can have in a folder on most servers. It asks nobody, and only the server refuses a name.
	Longest(folder Node) int
	// Written is how the server writes a name that programs see in a folder. It asks nobody. false: nobody has seen that yet, but what a step has
	// just brought there or taken away is known.
	Written(folder Node, name string) (written string, ok bool)
	// Here finds a file by its name that programs of this computer have saved and that was not sent yet, or stays here. It asks nobody. It is for names for
	// which a system looks all the time.
	Here(folder Node, name string) (Node, bool)
}

// File is an open file of a Writable. All with the same Node.File have the same content at every moment, through each volume.
//
// Its Close is the end of the open file, after which its writer has gone. It can take as long as a copy in the spool, but nobody waits
// for it. It never fails for the caller: what cannot be written down is tried again until it works.
type File interface {
	Reader
	// Node is as Writable.Now. If the version has become incomplete or interrupted, this is another file, and weak: nobody can write to it.
	Node() Node
	// Write says where it has written. off is AtEnd for what a program appends: the end that the caller knows can be an old one. ErrFull.
	// After one error, every later Write, Truncate, Flush and Sync has the same one: this version is incomplete, and is never sent by
	// itself.
	Write(ctx context.Context, p []byte, off int64) (n int, at int64, err error)
	Truncate(ctx context.Context, size int64) error
	// SetTime is for a file that this program has written to. Otherwise the error is errors.ErrUnsupported.
	SetTime(ctx context.Context, at time.Time) error
	// Made is Access.Mode for a front that hears of it only after Create.
	Made(mode fs.FileMode) error
	// Flush is one close of a program, and there can be several. Sync is fsync. They wait for the disk of this computer, and never for
	// a server. After nil, no crash takes away what was written before. If nothing was written through this open file, Flush does nothing.
	// Sync is for all of the file, because what a program writes into a mapping comes through any open file.
	// For a large file they can take long, and nobody else waits for them. A front does not have to wait for the end either: the work goes
	// on, also after Close.
	Flush() error
	Sync() error
	// Rests says that nobody has read for a while. It is for a front that hears of no close, and only for an open file that is not for writing. As long as a program
	// has a file open that another one has written here, nobody else on this computer can save there, also after all was sent. One that rests does not count for
	// that until somebody reads on, and that one gets the same version, whatever has come there since, or changed if programs have needed its room meanwhile.
	Rests()
	// Abandon is Close if the kernel has gone away, or if a program was ended while it wrote. Nobody knows whether it was done, so its version is
	// interrupted. If isLeft is not nil, it is asked last, after the wait for the disk: another program can have gone on with the file by then, and
	// says itself when all of it is whole.
	Abandon(isLeft func() bool)
}

// AtEnd is the position of a Write that goes to the end of the file, wherever that is at this moment.
const AtEnd = -1

// These errors are for a front, beside those of View. in_use is EBUSY there, exists EEXIST, cannot_write EROFS, and errors.ErrUnsupported
// EOPNOTSUPP.
var (
	ErrFull      = spool.ErrFull                                                          // ENOSPC
	ErrMissing   = spool.ErrMissing                                                       // EIO, also if the reason was a full disk: more room brings nothing back
	ErrName      = errors.New("filebridge keeps names like this for itself")              // EPERM
	ErrLink      = errors.New("this is a link at the server, or behind one")              // EPERM
	ErrNotEmpty  = errors.New("the folder is not empty")                                  // ENOTEMPTY
	ErrElsewhere = errors.New("one rename cannot bring it there, so it has to be copied") // EXDEV
)

// Writing is what the volumes of an engine need so that programs can write. Without it, all of them are read-only.
type Writing struct {
	DB    *state.DB // with the tables of internal/changes; a Service takes its own, and so for Listed
	Spool spool.Spool
	Steps Steps
	// MayWrite returns cannot_write, with a reason, if the files of a connection cannot be replaced. It asks no server.
	MayWrite func(at wire.Location) error
	// KnowsModes reports whether the server of a place says and keeps who can use a file. Otherwise nobody sees anything else either. It asks
	// no server.
	KnowsModes func(at wire.Location) bool
	IsKept   func(name string) bool // whether a name stays on this computer; the front knows them
	// Listed is how a server writes a name that programs see, see Config. Without it, both are the same.
	Listed func(name string) string
}

// Steps is what the queue does for programs that write. internal/queue implements it.
//
// MakeFolder, Trash and Move return nil only if the server has done it. They return at once if the gate is shut, and otherwise after 30
// seconds at the latest. If ctx or this time ends before a step has begun, the step is taken back. If it has begun, the error is
// remote_timeout or that of ctx: it is found out later, also by the next engine, and told. After exists, changed, path_not_found and
// in_use, nothing has happened. Nobody may call them with a lock or in a transaction.
type Steps interface {
	// IgnoresCase says whether the server takes two spellings of a name for one. It is also true if nobody can tell. The server is
	// asked at most once.
	IgnoresCase(ctx context.Context, at wire.Location) (bool, error)
	// Slash returns how the server writes the character ／ in a new name: as it is, or with a quote sign in front. "" if nobody knows. The
	// server is asked at most once.
	Slash(ctx context.Context, at wire.Location) (string, error)
	// IsLink reports whether something is a link at the server, as far as that says it. child is the name of something in it, or empty:
	// some servers tell only by that. path_not_found: one of the two is not there.
	IsLink(ctx context.Context, at wire.Location, child string) (bool, error)
	// Busy returns in_use if a transfer or another step works at a place, above or below it. isWrite is for a program that only
	// begins to write a file there: then those do not count that only read, nor the sending of the change at exactly this place. It
	// belongs into the transaction that writes down what the program wants.
	Busy(tx *sql.Tx, at wire.Location, isWrite bool) error
	// Wake says that something can be sent soon. Without it, the queue sees that within a minute.
	Wake()
	// MakeFolder makes one folder. path_not_found: the one above is not there, and is not made. It is no error if the folder exists, so
	// this can be called twice, and whoever wants a new one looks before.
	MakeFolder(ctx context.Context, at wire.Location) error
	// SetMode changes who can use a file or a folder at the server, and returns the bits that it has then. errors.ErrUnsupported: the server
	// knows no permissions. A refusal is only an error if somebody can read it who should not. It can be called twice. As long as something
	// is on its way into a folder, the owner can write there whatever the mode says, and the bits say so too.
	SetMode(ctx context.Context, at wire.Location, kind wire.EntryKind, mode changes.Mode) (now fs.FileMode, err error)
	// SetsTimes returns errors.ErrUnsupported if SetTime cannot work at a place. It asks no server that has answered once.
	SetsTimes(ctx context.Context, at wire.Location) error
	// SetTime gives a file at the server another time. seen is what the core knows of it there, and file its Node.File. The news are those that Tell brings
	// too: if the server does it only when ctx has ended, they come there. The errors are changed, if the server has another file, path_not_found, in_use,
	// if a transfer or a sending is at work there, remote_denied, and errors.ErrUnsupported. After every other error, nobody knows whether the server has
	// done it or still does. HasTime finds that out, and changes nothing there: without news, it has not happened yet.
	SetTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (news changes.News, err error)
	HasTime(ctx context.Context, at wire.Location, seen wire.Entry, file string, to time.Time) (news changes.News, err error)
	// Trash deletes a file with its change, only its change, or a folder with nothing in it. A sending is given up before.
	Trash(ctx context.Context, volume string, what changes.Thing) error
	// Move is for everything that the server has. With what.Over, a file gets the name of another one, which goes to the trash with its change. changed
	// is for both of them. The changes at the place and below it go along. So does a version that is just getting its
	// name there, and Move does not say so: whoever has to know that calls Hold and Stop before.
	Move(ctx context.Context, volume string, what changes.Thing, to wire.Location) error
	// Between returns the names in a folder at which such a rename over a file has begun, if nobody knows yet how it has ended, also for the last engine.
	// Until then all counts as before, whatever the server shows. It asks nobody, and can be called with a lock.
	Between(folder wire.Location) map[string]changes.Between
	// Kept is where the file is in the trash that a place had at some time, if the queue has replaced it since then and not after until, which can be zero.
	// It is empty if that has none.
	Kept(ctx context.Context, at wire.Location, since, until time.Time) (wire.Location, error)
	// Stop gives up the sending of a change, unless its copy is proven already: then it waits until that has its name. The queue does
	// not begin again for changes.Settle. in_use after 30 seconds.
	Stop(ctx context.Context, change int64) error
	// Hold keeps the queue from beginning with a change until changes.Settle after free, or for 30 seconds: a program waits for its turn there,
	// or had to wait for the answer to its last step, and its next one belongs to the same file. Several can hold one. What has waited for
	// changes.Longest is sent as soon as nobody holds it.
	Hold(change int64) (free func())
	// Tell calls told after each transaction with which a step has ended, one call after the other, until the queue is closed. Whoever
	// comes later reads the tables.
	Tell(told func(changes.News))
}
```

**Who calls what:**

| The kernel | The front | The core | The queue |
|---|---|---|---|
| `OPEN` to read | `OpenFor`, or `Open` and `Opened` where programs can only read | notes program and version; the spool if a change is shown, else `Files.Open` | |
| `OPEN` to write, `CREATE` | `OpenFor`, `Create`, with `O_TRUNC` as `Empty` | `Files.Look`; `Steps.IsLink` for what is there; one transaction: `Steps.Busy(writes)`, `changes.Begin`; then `Spool.Make`, or a stream into the fetched file. If the file has just gone that the kernel has seen, `OPEN` is `ESTALE` and not `ENOENT`: the kernel looks again, and makes a new one for whoever wants that | |
| the first `WRITE` of an open file | `File.Write` | `changes.Next`, or `Written` after a close; `Spool.Copy` or `Make`, and `NotBegun` if that fails; then the bytes. After `ErrFull`, `changes.Oldest` with what is missing, and once more | |
| `WRITE` | `File.Write`, with `AtEnd` if the program appends. If there is another volume over the same place, a file that was opened to append goes without the cache of the kernel, because that would show the line at the end that it knows. The kernel is not told to forget anything (`NotifyContent`): it would not take the answer to its own question about the size then, and a third of the reads were wrong (*tried*) | `spool.File.WriteAt` or `Append` | |
| `GETATTR` | `File.Node` of an open file with the content to which programs can write, or `Now`. In a file that grows, with another volume over the same place, one answer goes out after the other. The kernel has one size for all open files of a file and does not say for which one it asks. If it got that of a weak version, or the old one of a file that has lost its name, a program that goes to the end would write over what is there (*tried*) | what is written, or what the server has | |
| `READ` | `File.ReadAt` of the same open file. A file that grows was opened without the cache, see "Reading what grows". Only for a mapping of a weak version, the kernel puts what it gets into the cache for everybody, and takes a short answer for the end of the file. Then it gets the content that `GETATTR` is about, as on a disk, and an error if nobody has that open any more. With the older content, a program would write over what another one has just saved (*tried*) | what is written, or what the server has | |
| `SETATTR` with a size | with an open file `Truncate`; without, `OpenFor` with `Size`, then `Flush` and `Close`, for which the program waits a second at most | as a write | |
| `SETATTR` with a time | `File.SetTime` or `Writable.SetTime`. The kernel sets none by itself: it writes through, and what comes out of a mapping brings no time (*tried*). One that the file has already is not set again, and for a file that has lost its name nobody is asked | `changes.SetTime`, unless it is still being written, then the file. For what the server has, `Steps.SetsTimes`, `Steps.IsLink` for the folders on the way, and `Steps.SetTime` | `Files.SetTime` through the gate, then `changes.HasTime`, and tells |
| `SETATTR` with a mode | `Writable.SetMode`. The kernel does not say whether a program means a path or its open file. So for a file that has lost its name there is no path, or something else that has it by now would be opened to others (*tried*) | `changes.SetMode`; `ErrSending`: `Steps.Stop`, and once more. For what the server has, and folders, `Steps.IsLink` for the folders on the way, and `Steps.SetMode` | `Files.SetMode` through the gate |
| `FLUSH`, `FSYNC` | `Flush`, `Sync`, in the background, until they end or the program does. The `FLUSH` of a program that a signal ends is none, and its version is `interrupted`, unless it has only appended. `RELEASE` does not say who asks | `spool.File.Sync`, and for a close `changes.Closed` | |
| `RELEASE` | `Close` | after the last writer `spool.File.Sync` and `changes.Whole`, again each second until it works, then `Steps.Wake`; after the last open file `changes.Left` | finds it with `changes.Due`, writes the item with `Take`, uploads, `Sent`, `Diverted` or `Failed`, tells |
| `MKDIR` | `MakeFolder` | a look, `Steps.MakeFolder`, `Steps.SetMode` if it is not for everybody, puts it into the list | `Files.MakeFolder` through the gate |
| `OPENDIR` | `Lists`, then `List` | the program can delete nothing behind a link any more that it has made in this folder | |
| `UNLINK` | `Remove` | `Steps.IsLink` for the folders on the way, `Steps.Trash` with what the program has seen, takes it out of the list | `Stop` if it is being sent. Never seen by the server: `changes.Remove`, with an item that is `done` if it can come back. Otherwise the item, then `changes.Removed` |
| `RMDIR` | `RemoveFolder` | `Steps.IsLink` for the folders on the way, a new list, `Steps.Trash` | the item, `changes.Removed` |
| `RENAME` | `Rename`, then the new paths in its nodes | `changes.Rename`; `ErrSending`: `Steps.Stop`, and once more; `ErrSeen`: `Steps.Move`, with `Thing.Over` for a file that has the name | the item, then `changes.Moved`, and before that `changes.Removed` for what was replaced. If only the change is left, and nothing at the server, only that |
| `STATFS` | `Space`, and `Room` for what is available | what the server says; `Spool.Room` | |
| gone | after an unmount, the kernel has closed all files: `Close`. If the connection was cut (`abort`), `Abandon` for each open file | `changes.Broken` | |

- *The identity of a file* (`Node.File`) comes from its place at the server and not from the path in the volume, so two volumes that show one folder in another one share its files.
- *A rename or a deletion in the core* puts its result into the lists that are known, and a list that was on its way does not count. Otherwise `rm -r` would read a folder once for each file in it. After a deletion nothing is there, also if the program has only deleted a change: it can have been sent a moment before, and the queue tells of that later. Otherwise `rm a; echo new >a` found the old file, and could not open it (*tried*).
- *After a rename of a folder,* the core goes on to show it with the `Node.File` of before, because a shell can stand in it. A new folder at the place of one that was removed or has another name gets another `Node.File`: as long as a shell stands in the old one, the kernel lets nobody make anything in a folder with the same number (*tried*).
- *Two files with one size and one time,* as those from an archive have them, look like one: nothing at the server tells them apart. For the kernel, two files with one number are one, so it shows what it has kept of the wrong one, and what a program saves goes there. It happened when two files swapped their names, by a program or in the window, and when an old report was put back after the new one had got another name and the engine had started anew (*tried*, all of it: what a program added to the old report was saved in the new one). So a number is made of the place and the version, and each step of ours counts there (`internal/volume/numbers.go`):
  - What comes next to a place from which a step has taken something, or where it has put something else, gets a number that nothing had there. For steps of people the queue says where that was (`News.Touched`), and what programs have saved there counts as a file of ours no more. The same is so for a step of a program in the volume of another connection that leads to the same place, see "Volumes" in `lenses.md`. Whoever asks for that name next, or for all of the folder, looks at the server. The list stays good for every other name: people can delete thousands of files one by one, and each look of a file manager would wait for a whole list otherwise. People can write a name in another way than a server that ignores case, so if the list has the name only in another spelling, that one counts too. A copy to a place where nothing was gets another number only if a program has seen or has open what somebody else has deleted there (`News.IsNew`): a large copy would push all other places out of memory. But whoever wants all of its folder looks at the server then too. A list that takes a second is good for ten, and so long nobody saw in one volume what a program had saved as a new file in that of another connection, such as the version that has got the name of a conflict (*tried*).
  - What a program renames takes its number along, a folder with everything in it. So whoever has a file open sees what others add to it under its new name, as on a disk. Without that, the first one to write had the file, and what the others wrote got the name of a conflict.
  - As soon as a program writes to a file, its number stands for what programs have here, and never again for what the server had before. Otherwise the two were one if the user gave the change up, or if somebody put the old file back while a program had the changed one open: that one heard the size of the old file, and would have written over its own end (*tried*). A change that gets the name of a conflict takes its number along, and nobody else gets that. The tables have the numbers of changes and of what was sent, so this holds in the next engine too. The number of a file that nobody has touched is the same there: programs such as Git read a file again if it is another one.
  - If a program gives a new file the name of one that the server has, as editors do, that one is still there behind the change. If the disk refuses the new one or the user gives it up, it is back under its number, because it is the same file, and a program can have it open. As soon as the new one is sent, that number is over at this place.
  - A new time makes a new number for whoever can only read there, because his numbers are made of the place, the size and the time, and an earlier file can have had that time.
  - Whoever has begun to read before such a step goes on with the file of before, wherever it is by now, and nobody else gets what was in store for him (`anotherAt`). What a program changes is always fetched anew (`opensPlace`), because somebody at another computer can have done the same, and of that nobody hears.
  - For a second, the kernel still believes in the old name. If a program opens it then, the core says `changed`, so the kernel looks again. Otherwise it would keep what is there now as the content of the other file.
  - A program that has a file open, or has read or saved it, also in the last engine, and people put another one with the same size and time in its place: what it saves does not replace that without a word. The base of a change gets in doubt (`Base.InDoubt`), so the content decides, and if nobody knows that, because the program has only read the file, it is a conflict. If people have only moved a file of ours, or one that is open to write, away and back, the content is the same, and there is none. What people put back from the trash is the file from before (`News.IsBack`), so nothing is in doubt.
  - The core remembers the last 20,000 places, and longest those from which something has taken its number along. A number that was taken along, or whose file programs have changed or had open when it was deleted, is never given out again (`writes.taken`).
- *The number of a file* is also in the answer to `SETATTR`. go-fuse leaves it out there, and programs see the number 0 for a second (*tried*: `find` took a folder for a loop).
- *Files that were sent:* the core compares each line of a list with `changes.SentIn`. Same size and time as the server had: the time, the `File` and the version are those of the program.
- *An open file with nothing to send* does not hold its place. If the server has another file there when somebody opens it to write, `changes.Left` takes the row away, and the new program begins its own. The old open file goes on without a row, and its first write begins a change under `ConflictName`, whose base is nothing.
- *Rights:* a mount without `ro`, and folders that belong to nobody with the group of the user (section 5) need 0770 and not 0750, because programs look at the mode before they try. What all others can do is that of the server. No other user of this computer gets in, because there is no `allow_other`.
- *Thousands of files that wait* must not make each new one slower. So the queue reads only those changes that are due (`changes_to_send`), and what a program begins to write is compared only with the deletions and renames of others, and not with everything that waits to be sent. The tests look at the plans of SQLite and count the rows that are read, and use no clock.
- *After seven days* the engine forgets what was deleted (`changes.Expired`), at the start and once in an hour.
- *The first file of a mount* (section 5) must not answer `FLUSH` with `ENOSYS` if the volume is writable. Its readers get `FOPEN_NOFLUSH`.

**The tables,** the next free version of the database. `items` gets `change`, `uploads` gets `version`, and `transfers` gets `volume`:

```sql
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
```

**The API**

| Route | Result |
|---|---|
| `GET /v1/changes`, `GET /v1/changes/{id}` | what was not sent, the oldest first, also `deleted` and `kept`, but nothing that no program has written to; one |
| `POST /v1/changes/{id}/retry` `{path, force}` | 200: it waits to be sent, for everything but `open` and `kept`. `path` is another place in the same connection, or empty. 409 `exists` if another change is there. It asks no server: if the folder is gone or can be another one, `reason` has `path_not_found` soon, and `force` is for the second case. A step that has begun without `force` is given up for it, unless its copy is complete at the server: that only waits for its name, and nobody can stop it |
| `POST /v1/changes/{id}/send` | 200: sends a copy of what is being written, or does not wait for the 2 seconds |
| `POST /v1/changes/{id}/save` `{connection, path}` | 201 with the new entry: a copy in a folder of this computer, under a free name. It replaces nothing, and the change stays |
| `DELETE /v1/changes/{id}?version=N` | 204: gives it up. The version is 0 as long as no program has closed the file. 409 `changed` if a program has saved again since the client has read version N; 409 `in_use` while a program writes to it |
| `POST /v1/volumes`, `PATCH /v1/volumes/{id}` with `read_only: false` | 422 `cannot_write` for connections that cannot replace files |
| `DELETE` of a volume or a connection with changes | 409 `in_use` with `details.changes`, also with `force`. `kept` and `deleted` do not count |
| events | `change`, `change_removed`; at most four per second for one change |

```go
type Change struct {
	ID         string        `json:"id"`
	Volume     string        `json:"volume"`     // the id; the volume can be gone, if the change is deleted
	Connection string        `json:"connection"`
	Path       string        `json:"path"`       // its place, or where it was
	State      ChangeState   `json:"state"`      // open, settling, queued, sending, failed, incomplete, interrupted, deleted, kept
	Version    int64         `json:"version"`    // for DELETE
	Size       int64         `json:"size"`
	IsNew      bool          `json:"is_new"`     // the server has had nothing there
	IsWritten  bool          `json:"is_written"` // a program is writing the next version, or has not closed it
	Since      time.Time     `json:"since"`      // when the first version came that was not sent, or when the one began that is being written
	ClosedAt   *time.Time    `json:"closed_at"`  // when the content was last closed; null if something was written since
	Transfer   string        `json:"transfer"`   // that of the step, or ""
	Reason     *ErrorPayload `json:"reason"`     // why it was not sent, or what it waits for
}
type RetryChange struct {
	Path  string `json:"path"`
	Force bool   `json:"force"`
}
type RemovedChange struct {
	ID string `json:"id"`
}
type VolumeWork struct { // Transfer.Volume, for the operation "volume"
	ID   string `json:"id"`
	Name string `json:"name"`
	Sent, Deleted, Moved, Conflicts int64 // each with a name in JSON
}
```

In `internal/api`: `Changes` with `List`, `Get`, `Retry`, `Send`, `Save`, `GiveUp` and `Subscribe`. *Commands:* `filebridge unsent [list]`, `retry ID [PATH] [--force]`, `send ID`, `save ID FOLDER`, `give-up ID`; the last one asks first. *Screens:* the status bar says "2 files not sent yet" and leads to the list, with the buttons "Try again", "Send now", "Save a copy…" and "Give up…". It counts everything but `deleted` and `kept`.

**Where it is, and the tests:**

| What | Where | Tests that prove the rules |
|---|---|---|
| who may use a file at the server | `internal/changes/mode.go`, `internal/rcl/rights.go`, `internal/rcl/transfer/{upload,replace}.go`, `tree.mode` in `internal/volume/fusefront` | `mode_test.go` in each of these packages; `TestVolumeKeepsRights` with the built program and two SFTP servers, while somebody else looks at the server all the time; `TestVolumeWithoutRights` with WebDAV and a server that keeps none |
| the spool; the rows after a crash, and room | `internal/spool`, `internal/changes`, `internal/rcl/spool.go`, `internal/engine/spool.go` | a file system that fails and forgets at every call: is each version whose `Sync` was nil there, and whole (`TestNothingIsLost`)? A model of all functions of `changes` with a crash between any two (`TestTogether`): every version that was closed is sent, in a row, or was given up by its own program. A database that begins anew, a spool that is full, a program that is killed while it saves. Large files with several copies on their way while programs write to all of them (`TestLargeCopiesTogether`) |
| the core: opens, writers, versions, pairs, what is shown, lists after our own steps, the end of the engine | `internal/volume/{writable,writer,pairs,overlay,links,patience}.go` | `write_*_test.go` and `links_test.go` with a server, a spool and a queue in memory: every row of the tables of this section; `TestWriteModel` with programs, a second computer, an engine that ends and servers that are away, with three questions: is each save that has succeeded at the server or in the list, whole, was no version of somebody else replaced, and has nobody a conflict with nobody? `TestWriteCrowd`: nobody hangs; `TestWriteLines`: programs that write to one file at once lose no line; `TestWriteAtEachMoment`: one program stands still at each of its moments while a second one does all of its step, and the end is one of the orders in which a disk could do both; `write_wait_test.go`: how long whoever has the lock of the kernel can wait, and for what |
| the front: programs, flags of the mount, opens, writes, append, cut, close, rename, delete, times | `internal/volume/fusefront/{write,program}_linux.go`, `kept.go` | the real kernel with a core in memory (`write_linux_test.go`): a shell with children, two mounts that append, mapped files, `cp -p`, `tar`, `rsync`, `git`, SQLite, vim; which call comes when; no program that cannot be ended |
| the queue: finding work, sending, conflicts, deletions, renames, folders, order, late ends; which connections can write | `internal/queue/{volumes,send,away}.go`, `internal/rcl/transfer/writable.go` | `send_*_test.go`, `away_test.go`: each row of the table of conflicts; a crash at every request; lost answers; another transfer in both orders; `TestSendModel` with a second computer that saves, deletes and renames |
| the core over the real queue | | `internal/queue/volume_*_test.go`: `TestVolumeModel` does random steps of programs in two folders, and compares what they find after each one with a disk in memory, while requests take long or have no answer, somebody else saves, the server is away, and the engine ends or crashes. At the end the server has what that disk has, and its trash every version that it has ever had. `TestVolumeModelEncrypted` does the same in an encrypted folder, in which somebody without the password leaves plain files and damages others, and `TestVolumeModelCombined` in a part of a `combine` whose other part is at another server. `TestVolumesAtRandom` has programs that work with the same files through several connections at once: nothing that they have saved may be lost, and all volumes show the same at the end. In the other ones, no program begins with a file with which another one is not done yet. `TestVolumeTogether` has that: two or three of them do something with the same few files, each of them at a chosen request of the one before. The other tests are the cases that these have found. A test of only one of the two finds nothing where they differ |
| routes, commands, screens, what people can do with a change, deleting volumes and connections | `internal/volume/unsent*.go`, `internal/api/changes.go`, `internal/engine/changes.go`, `cmd/filebridge/unsent.go`, `ui/src/screens/unsent` | `changes_test.go`, `unsent_test.go`, `unsent.test.tsx`, `ui/e2e/fake.unsent.spec.ts` |
| all together, with the built program, the real kernel and an SSH server | | `internal/acceptance/volumeseen_test.go`: a program that goes on while the engine ends or crashes, or while saving is allowed. `volumeopen_test.go`: files that stay open while others write to them, replace them or are killed. `volumelinks_test.go`: programs that delete a folder with a link in it, and compare what is behind it. `volumewriting_test.go`: the usual programs, also with the SFTP server of OpenSSH; random things compared with a disk; somebody else who saves too, and an outage; an engine that is killed, or ends in good order, while programs save; a program that is killed, and whose file is sent afterwards |

The engine opens the spool (`openSpool`) after the database and before the queue. If that fails, it does not start, as without its database: the queue would take every change for one whose content is gone.

**When a change is sent:** what decides is a look at the server right before the upload, and `Replace` compares once more.

| Base | At the server | What happens |
|---|---|---|
| nothing | nothing | `Commit`, if the folder is the right one |
| nothing | something | conflict |
| a version, or unknown | nothing | the same as for nothing |
| a version | the same size and time, and the base is not weak | `Replace` with `Old.Seen` = this look |
| | the same size, and another time, or none, or a weak base | the content is read and compared with the hash: the same, `Replace`; another one, conflict. Without a hash: another time is a conflict, and everything else is `Replace` |
| | another size, a folder or a link | conflict |
| unknown | something | conflict |
| one of ours (`Base.Version`) that `changes.SentAs` has at another place, because it was a conflict (`IsConflict`), or because a program has renamed the file that the change still means (`File`), such as that of an interrupted version | that version is still there | `Diverted` to that place, and `Replace` there. `ErrSending`: it is on its way there, and the step waits, unless `IsCircle` |

If `SentAs` knows a base of ours, its size, time and hash count, and not those of the row: a version that was interrupted has only the number of the one before it.

A folder can be another one, unless the user has said no (`IsForced`), if it is empty, or has none of the names in `Neighbours`, although there were some. `Commit` that finds the name taken, and both of them if they say `changed`, are conflicts too: then what has the name can also be our own copy, if the server has damaged it since. Nobody can tell, so it stays, and the version is sent once more, and so is every later one: `Diverted`, and `Commit` with the new name. A folder that is another one or not there is no failure: the item is tried again, with `path_not_found` as its reason. If the connection cannot do it (`cannot_move`, `Refused`), the change has `failed`.

- *A conflict gets its name last,* when the copy is complete, and in one transaction with its change. If the server has the same content by then, there is no conflict, although nobody knew the hash before.
- *A sending takes the old file away,* so it waits for a transfer that only reads the file as well. A program may save meanwhile. What waits for its folder is tried again after 30 seconds, and later every 5 minutes.
- *An answer that was lost is no reason to give up.* A version that is complete at the server can have its name although three answers in a row did not come through. If it was given up then, a program that deletes the file would find it there again. So before that, the queue looks what has the name: exactly this content counts as sent, and as long as the server does not answer, the version waits. The same for a rename and a deletion: what programs have saved there has to hear of it, or it would wait for a folder or a file that has gone. So nobody gives them up as long as the server says nothing about both places, or shows the thing at the new one.
- *What nobody waits for is not done.* If a program has got an error for a deletion or a rename, the queue only finds out how it has ended. If the thing has stayed, it stays. If the server was not asked yet, also because the disk of this computer stands still, nobody asks it any more.
- *While a rename waits for its answer,* a program that asks for the old name finds nothing there as soon as the server has done it, and at the new name there is nothing before the answer has come (but see "Rename over a file"): on a server that answers late, the file can be at neither place for that time, and after an answer that was lost, at both. A program that wants to write to it, delete it or give it another name meanwhile gets "Device or resource busy". Only the answer says which of the two is right.
- *The last moment:* no server compares and renames in one step. If somebody saves in between, their version is in the trash. Over FTP, and on the SFTP servers that replace files or look first and then rename, what they save while the name is free is overwritten, as with every replacement ([engine.md](engine.md), "Accepted risks"). If its size is another one, the transfer has a warning with its place; if only the time is, nobody can tell, because some servers change that with a rename.
- *An erase in the trash of this hour* gets its folders for itself: the next step belongs to a new transfer.

## 12. The front for macOS

macOS has no door for file systems without a driver that people have to allow, but it has a client for NFS. So the engine is a server for NFS 3 on this computer, and `mount_nfs` shows a volume as a folder, without root (*tried*, 0.1 seconds). Programs can read and save there.

*Tried* means in this section: on macOS 26.7.3, with `rclone serve nfs` or with ours. *Read:* in the source of the client that Apple publishes (`apple-oss-distributions/NFS`, 343.100.5) or in its manual. *Tested:* on Linux, with a client in the tests that remembers, forgets and asks as that source does. In the CI, our volumes were mounted on a real Mac, listed, read, unmounted, and taken away after a dead engine.

### The mount

`internal/volume/nfsfront`: `front.go`, `socket.go`, `mounted.go` and `table.go` for every system, and what only macOS has in `mount_darwin.go` and `table_darwin.go`. For each volume the engine listens at a socket of its own and calls `/sbin/mount_nfs`. The command and its retries share a 25-second deadline. If it expires, the engine tries to unmount any volume the command has already mounted. If that fails, the server keeps answering until the volume is gone. Volumes that should reconnect are retried a little later. A busy Mac once delayed all mounts by more than 12 seconds, leaving three folders offline under the former deadline (run 52996888153). An unmount also has 25 seconds.

**The socket** is a file, `/private/tmp/filebridge-<process>-<random>/nfs`, in a folder that only this user can enter. A port of `127.0.0.1` would be open for everybody on the Mac, see "Another user of the same Mac". The manual of `mount_nfs` does not name this way, but the program and the kernel have it (*tried*): `mount_nfs -o proto=ticotsord,port=SOCKET,mountport=SOCKET "<SOCKET>:/WORD/NAME" FOLDER`. The word is random and says which mount it is. Finder takes the last part of the path for the name of the disk (*tried*: it showed the word), so the name of the volume stands behind it, with other signs in the place of those that `mount_nfs` takes for an end. If a connection ends, the client comes to the same socket again (*tried*). The path of a socket can have only 103 bytes, so it is not in the folder of the user, which can have a long name. macOS deletes old things in `/private/tmp` each night, but only files and empty folders, and no sockets (*read*, `/usr/libexec/tmp_cleaner`). The folder goes with the mount. If the engine was killed, the next one deletes it, and nothing else that is there. It leaves a folder of another user alone, whatever its name is: he can put a link in its place at any moment, and the sweep deleted the socket of a live engine like that (*tested*).

| Option | Why |
|---|---|
| `rdonly`, unless programs may save there | the kernel refuses every change with "Read-only file system" without asking us |
| `nosuid`, `nodev`, `noexec` | nothing starts from there |
| `vers=3`, `proto=ticotsord`, `port`, `mountport` | both programs are at our socket. Otherwise macOS asks the portmapper, which does not run |
| `retrycnt=0` | one try with 8 seconds, in place of two with 30 (*read*) |
| `soft`, `intr`, `deadtimeout=1` | without `soft`, a program waits for ever for a dead engine (*tried*). `KILL` ends a program that waits, `INT` does not (*tried*). As soon as the client takes a server for dead, it goes by what it remembers: it opens folders that it knows, and then there is no list for them, which most programs take for an empty folder. So the mount has to go at once. It was gone 9 seconds after the engine was killed, and 28 to 46 seconds after it began to stand still. An engine that went on after 25 seconds had kept its mount, one that went on after 29 had lost it, and with 27 it was once this and once that. Until then `find` waited, and then it heard an error, also if a new one came every 100 ms (*tried*) |
| `dumbtimer`, `timeo=240`, `retrans=2` | how long a call may have no answer, in tenths of a second. Without `dumbtimer`, the client goes by how fast the last answers were: after many fast ones, a call is an error after 0.6 seconds, and a slow server looks like a dead engine (*read*, `NFS_RTO`, `nfs_request_timer`). A few calls that have no answer by then shorten the time for all others, so it has to be more than the 20 seconds after which the front always says something, see "A slow server". The kernel takes `retrans=1` for no number at all, and then it is 10 (*tried*) |
| `mutejukebox` | "ask again" is the answer while a server far away is slow. Without this option it counts as "does not answer": macOS would show a window about it, and take the mount away after `deadtimeout` (*read*, `nfs_down`). It does not keep the client from trusting what it remembers meanwhile, see "A slow server" |
| `nocallumnt` | an unmount would tell the server of it, and wait up to 6 seconds if that says nothing (*read*). The table says the same. It has no effect: the kernel sets `callumnt` after its own call for the mount (*read*, `nfs_connect`), and `nfsstat` shows that (*tried*) |
| `locallocks`, `noquota` | locks and quotas have servers of their own, which are not there. Locks work between the programs of this Mac |
| `actimeo=1`, `nonegnamecache` | names and attributes count for a second, and missing names not at all, as on Linux. By itself it is up to a minute |
| `rsize=131072`, `wsize=131072`, `readahead=8`, `dsize=65536` | 128 KiB at once, and 1 MiB in advance, as much as a stream has in store. With 1 MiB at once, a line with 25 KB/s could not bring one part before the client gives up. Lists in parts of 64 KiB and not of 8 |
| no `nobrowse` | people look for the disk in Finder |
| no `nfc` | the handler has to see what a program has asked for, because a server can have both forms of a name |

An option that `mount_nfs` does not know is only a warning (*tried*).

**The table of mounts** (`getfsstat` with `MNT_NOWAIT`) asks no file system. The source of a mount is `</private/tmp/filebridge-<process>-<random>/nfs>:/<word>/<name>`. The engine finds its own there by what comes before the name, because the system can write that in another form of Unicode. The source tells the mounts of filebridge from those of other servers on this Mac, and says which engine serves them. Mounts of other users are left alone. The number of a volume is the first half of its `fsid`.

**A dead engine** is recognized by its process and its socket, and its mount is never asked for anything: that could stand still for most of a minute. If the process is gone, or nobody listens at the socket, the mount is taken away with `MNT_FORCE`, and programs that wait there get an error. The next engine leaves the mount of one that only stands still, because the system goes on taking connections for it. macOS itself takes it away after 28 to 46 seconds (*tried*). A forced unmount of a dead mount took 5 seconds with `hard` (*tried*), and the start of an engine waits for 3. If it takes longer, the volume has a warning for a moment and comes back with the next try. Without a new engine, macOS takes the mount away by itself, and the folder below it is there again, see the next point. While it does that, nothing is at the path any more, but the table still has it, and an unmount is "Invalid argument" (*tried*). So the next engine tries it again for 5 seconds. Whoever looks at the place waits until the system is done. So before a mount, the service looks there once, and if that takes longer than 21 seconds, the reason is that the system still takes something away, and not that a disk is silent. That is seven times as long as a disk may take elsewhere, because a Mac with much to do has said nothing about a folder for six seconds, and then the mount said that its disk does not answer (*tried*, run 53006512214). A volume that comes back with the engine tries it again by itself.

**The engine makes every folder itself** (`Limited.MakesFolders`). In an empty folder of the user, `rsync --delete` emptied a mirror and ended with 0, 8.5 seconds after an engine was killed (*tried*). On Linux the dead mount stays there and says an error. So a folder that is there already is refused, also an empty one, whenever a volume is made, gets another place or is mounted, and nobody looks into it or changes it. *Which folder is one of the engine:* the row of the volume says so, the path is the same, and it has a mode that only the engine gives (0, 0300 or 0400). What somebody has put in its place, or has opened with `chmod`, is his from then on: it is never closed, and it stays when the volume is removed. A new one in `~/filebridge` can also have the mode 0 without a row, because that is what a lost list leaves behind. The row is written before the folder is made, so a crash between the two leaves nothing that nobody knows. A volume from the list of another computer gets a folder of its own at the first mount, if nothing is at its place. *The front looks once more* at the folder that it has opened for the mount. *Another disk* is fine if it can close a folder. On exFAT and FAT every folder is open for everybody, and an access list, which a new folder can get from the one above it, counts before the mode. So the engine tries to look into the folder before each mount, and if it can, it refuses the place, and takes a new folder away again. For root a closed folder is an empty one, as on Linux.

*Nobody finds the folder empty for a moment either.* macOS opens no folder without a right to it, and for that it had the mode 0400 for an instant, twice in each mount. Whoever looked just then found an empty folder: a quarter of the looks of a program that did nothing else (*tried*). Now it has 0300, as during the mount, and is opened with `O_SEARCH`, so nobody can read it. Whether something is in it, the disk says without a look: on APFS and HFS+, a folder has two links and one more for each thing in it (*tried*). Only if it has more, the engine looks, because Finder can have written `.DS_Store`.

**An engine that cannot end** is hardly possible, because `KILL` also ends a thread that waits for a mount. `mounts.json` is written all the same, with `kern.bootsessionuuid` and the begin of the process, and `Abort` unmounts by force.

**Unmount** is `unmount(2)`. "Resource busy" becomes `in_use` with the programs that use the mount: they stand in it, have a file of it open or in their memory. The kernel says that of each program (`proc_info`, without cgo), and several are asked side by side. `lsof` does the same one after the other, and as long as another server on the Mac does not answer, neither that nor `fuser` ends (*tried*). Here that holds up only the look at the program that has something open there, and after 5 seconds the answer has the others, however many wait (`looks.go`). When each of them kept its place among the eight that are asked side by side, sixteen programs with a file open at a silent server kept everybody from asking about the others: an unmount of another folder took 10 seconds and named nobody, and the service had given up by then (*tried*, run 53142337380). If nobody can say what it is, it is tried again for a second, because the system looks into each new disk, and once more after each look: beside the folder of a dead engine that one takes the whole 5 seconds, and the error was about something that had long gone (*tried*, run 52996888153). With `force`, a program gets an error for what it has open, and does not keep it as on Linux. One that stands in the folder hears "No such file or directory" about every name then, also after "Eject", and "Device not configured" if the engine was killed (*tried*). Something that was mounted later at the same path or above it is on top, and then the answer is `in_use`, also with `force`. *Somebody else unmounts it* (`umount`, "Eject"): the kernel tells whoever asks for it of each change of the table (`EVFILT_FS`), and without that the front looks every 5 seconds. The server is closed only after the mount has gone: as long as the system has it, everybody who touches it would wait.

**The table alone does not say that a mount has gone.** It is without one from the moment on in which somebody begins to unmount it, and has it again if a program is in the way (*read*, `dounmount` and `getfsstat` in xnu). So the front also asks its open folder below the mount whether something is mounted on it (`ATTR_DIR_MOUNTSTATUS`). Before, a look at the wrong moment closed the server although the system still had the mount. Then everybody waits who looks at the place. Once, a volume counted as unmounted at once, and the next mount said after six seconds that the disk does not answer (run 52982758859). If nobody can say it, the mount is still there. But if the folder below it is gone too, as after `umount NAS && rmdir NAS`, nothing can be mounted on it (*tested*, but not yet on a Mac).

**A folder above gets another name.** The table is expected to go on saying the old path. So the folder below the mount stays open (`Own`), and `F_GETPATH` says where it is, without asking the volume.

**Places.** `~/filebridge` as on Linux. In `/Volumes` only macOS itself makes folders ("Operation not permitted", *tried*). A place in iCloud Drive or in another folder that is kept the same as one on the internet is refused, because everything at the server could be copied there. Two paths count as one if they differ only in the form of a letter with an accent, by `/System/Volumes/Data`, or in case, if the disk ignores that. `.DS_Store` and `.localized` do not make a folder full.

**Sleep.** Nothing has to be prevented before it. Afterwards the engine finds out with two clocks how long the Mac has slept. After more than 30 seconds, all calls that wait end with `remote_unreachable`, and each backend is opened anew. *When the user logs out,* the engine gets `TERM` or `HUP` and takes its mounts away by force. If it is killed, the system does it.

**A start right after a crash.** The mount of the dead engine can have left the table while the system is not done with it, and then a new one at the same place is "Resource busy" (*tried*). So the front tries that again, for as long as a mount may take.

### The server (`internal/nfs3`)

It has version 3 of NFS and the program MOUNT at one address. The package knows the protocol and nothing of volumes; a `Handler` answers. macOS says goodbye with version 1 of MOUNT (*tried*), so that is there too. There is no NFS 4, no Kerberos and no lock manager.

- **What comes from the wire is not believed.** Every program of this user can connect. A size counts only after it was checked, and memory is taken for what has come, not for what is said to come. A name with `/` or a zero byte, an empty one, and a place in a file that does not fit into 63 bits never reach the handler.
- **Nobody holds up the others.** Each call is answered by itself, in any order. At most 1024 run at once, with 128 MiB for what they read and write; one more hears "ask again" (`JUKEBOX`) at once, and the server never waits for room. As soon as the answer is known, only its size counts: otherwise four connections of a stranger who asks for much and takes no answers had all of it (*tested*). A connection belongs to a stranger until somebody has shown a right handle there, or until something has gone well: it has 32 calls of its own, only one large record of it is in memory, and if there are more than 32 connections, the oldest stranger goes. *The handle counts before the answer* (`Knower`): if the server says nothing for a few seconds, the client comes with a new connection and sends everything at once that has no answer yet. When the first of that was a large write that had to wait, nobody read the calls behind it, and after 24 seconds the programs of all of them had an error (*tested*; on a busy Mac it was `ETIMEDOUT` for three of six, run 53168618015). A client that does not take its answers is cut after a minute.
- **The end of a file.** If a read says "that is the end" before the size that the client knows, or gives nothing, macOS fills the rest with zeros and calls it a success (*read*, `nfs_buf_read_rpc_finish`). No program would notice. So an answer with the end needs the attributes, with a size that is reached. If a handler says anything else, the program gets an error, and the log a line.
- **A change that comes twice** gets the first answer again, also over a new connection, and also if the first one is still at work. The last 4096 answers are kept for 5 minutes. "Ask again" is not kept, because nothing has happened then. *The answer to a mount is not kept:* the table of mounts shows the path to all users, and macOS counts its calls up by one for the whole computer, so where another user can connect, he could repeat the call and get the handle. The handler is asked each time, and says who may have it.
- **Lists** are cut where the client has no room, with `.` and `..` in front. An answer without room for one entry is `TOOSMALL`. An entry that cannot be right makes the whole call an error, because macOS leaves out names with `/` without a word.

### What the client gets (`internal/volume/nfsfront/{handler,handles,list,read,attr,errors}.go`)

NFS has no open and no close, and the client decides by itself what it keeps. So the question for each answer is what the client does with it, and some of its habits are dangerous:
- After "end of the file" before the size that it knows, it fills the rest with zeros. So a read behind the end is an error too.
- For a cookie that the server calls bad, it ends the folder without an error (*read*, `nfs_vnop_readdir`), and a program that mirrors it would delete the rest of its copy. So the server never says that.
- It never asks for the content of a file with the size 0. So whoever opens a file that seems to be empty makes the front open it first.
- It gives the error of a list to the program, and most programs of macOS do not look at it. See "Folders without a list".
- While it waits for a server that it takes for slow or dead, everything that it remembers counts, however old it is. See "A slow server".

**Handles.** 32 bytes, worked out from the folder, the path and `Node.File` with a key that only this mount has. Nobody can guess one, and a file has the same one as long as the mount lives. The table has 100,000 files and as many folders, about 600 bytes each, and the ones that nobody has used for the longest time go first. If the client comes back with a forgotten one, the list of its folder says which file it is, and no program notices. One list is enough for all of them, up to two minutes old, because a handle means one version. (With a list for each, a second `ls -l` of 200,000 files needed 0.15 seconds for each file and kept 20 MB for a minute each time, *tested*.) Only if the folder is forgotten too, it is `STALE`, until somebody has been in there again.

**A file that has changed** is another file, as on Linux, and its old handle is `STALE`. If no program has it open, the client looks for the name again by itself, and the program that is just opening it notices nothing (*read*, `nfs_refresh_fh`). A program that has it open gets the error, and never bytes of the new version (*tested*). Three differences to Linux: the client asks only once a second; for 10 seconds after a read, the front takes a file for one that is being read and does not look whether it has changed; and if the list of the core was still the old one at the open, the first read is "Stale NFS file handle". The next try works. `ACCESS` never says that a file has changed, because there the client would give the error to the program.

**Files without a size,** such as documents of Google. A list shows 0. A look at the name, and the question whether somebody may read, fetch the content first (up to 64 MiB) and say its size. *The price:* a program that only looks at such a file by its name waits for its content, and Finder perhaps fetches all of them in a folder that it shows. A file that is empty in the list is asked for once more before it is opened.

**What the client keeps.** Only the time of a change makes it forget the content of a file or the names in a folder (*read*). So the front uses the part of a second in it:
- A weak file gets another one when nobody has read it for 5 seconds, and at the latest after a minute. When it is not weak any more, it gets its real time, so nothing from before stays. Its reader is closed at the same moment, because the core keeps up to 1 MiB for it: whoever opened the file half a minute later got the beginning of the new version and the rest of the old one (*tested*). The parts that are kept for somebody who was told to ask again go with the reader, if he has not come for 5 seconds (*tested*). As long as somebody goes on reading, the reader and the changing time stay.
- What programs have saved here keeps its time, also if the version is weak because the server has it only for a moment, see "Times, versions and numbers" in section 11. Before, the time was another one for about a second when the server got the file within three seconds, as it often does: a document of Cocoa looked as if somebody else had changed it (*tried*, two of five documents, run 53010015564), and vim, which asks a person then, saved nothing in a script and ended with 0 (*tried*, run 52996888153). *The price:* if somebody else saves as many bytes in the same second, the client goes on showing what it has. The next save here notices it, because the base is weak.
- A folder gets another one when its list is another one than the client was told, or when nobody can say it. Many servers never change the time of a folder, and the client keeps parts of lists that nobody has read to their end. Finder asks for the time of each folder in its windows every 5 seconds (*read*), so a window shows what is new. The price is a list as often as the core forgets it, and one each minute if nobody has listed the folder for ten. If the front has forgotten a folder, it does not know any more what the client has of it, so that gets a new time too, and never a handle that the client has had before (*tested*).

**Lists.** The place where a list goes on comes out of the name, and not out of its position. So a list can change or be forgotten in the middle: every name that was there all the time comes once (*tested*). The order is by chance, as on APFS. Whoever goes on with a list gets the last one that was whole, also if the server has gone since. Lists that somebody goes on with stay in memory up to a million names, and so do those of folders that a program can just have opened: otherwise a program that lists a folder with more than 50,000 names drives out the list of a folder in which another one is, and that has nothing left if the server goes at that moment (*tested*).

**Folders without a list.** `find`, `cp -R`, `rsync` of macOS and everything else that uses `fts(3)` does not look at an error of a list: the folder is empty for it, or ends there (*read*, `fts_build`; *tried*). When a server had lost its disk, `rsync --delete` emptied a mirror like that. The client remembers nothing wrong: it forgets what it has of the folder and gives the error to each program (*read*, `nfs_vnop_readdir`). All programs look at the error of the *open*, and `rsync` deletes nothing then ("IO error encountered -- skipping file deletion", *tried* with both kinds of it). So that is where the error comes, for a list that cannot be had, and for one of which something is certainly missing:
- *`ACCESS`* comes before the first open of a folder, and a yes to it counts for a minute (*read*, `nfs_vnop_access`). The answer needs the list. If that is an error, so is the answer. If the list has a gap, or nobody may read it, the answer is that the folder may be entered but not read: programs that know a name get the file, and whoever wants the list hears "Permission denied". On Linux they get the entries and then the error. The answer is the same for a folder that has lost its list while a program can be going through it, see the next point but one.
- *`GETATTR`* comes before every open, but attributes count until the next full second. As long as a program could open the folder without `ACCESS`, its attributes need the list too. A list of the folder above leaves them out then, so that the client asks for them.
- *The client also asks for attributes when a program that has opened the folder begins with the list,* and before each name in it (*read*, `nfs_vnop_readdir`, `nfs_vnop_lookup`). Nobody can tell that from an open, and an error is too late there: `readdirattr` leaves out all names from then on, and `find` ends with 0. No moment is good for the first error either. If programs come all the time, one of them always is between its open and its last name. So the two questions have two tasks (*tested*, `TestFolderLosesItsListWhileProgramsAreInIt`):
  - `GETATTR` and `READDIR` are no error as long as the client goes by a yes, and for a minute after the last question about something in the folder. Until then the last list that was whole counts, with each of its names.
  - Only `ACCESS` keeps others out: without the right to read, every open is an error that all programs look at. It is no error itself while somebody can be in the folder, because the client asks with it for each name too. When nobody is there, it says the reason.
  - A folder with more names than a program gets at once is an exception: for each further part, the system asks whether the program may read it (*read*, `getattrlistbulk`). So as long as somebody goes through it, everybody may.

  Before, whoever came within 1.25 seconds after the last attributes got some again, for 30 seconds at most. A program that was in the folder when these were over found it empty and heard nothing (*tried*, run 52936131322: `find` did, once in 8,847 looks of five programs; in a test with the clock of `synctest` it is so every time).
- *Each name counts too.* `find` and `rsync` read a folder with `getattrlistbulk`, and that looks for every name and leaves out those for which the look is an error, without a word (*read*, `readdirattr` in xnu; *tried*: `ls` showed nothing at all). So as long as a program can have the folder open, a look that fails is answered from the last list, and the program hears the error when it opens the file. The attributes have another time each time, so that the client does not go on with what it has of the content. A look can also say "not there" because the whole folder has just gone, while the list here is from a moment before that. If that list still has the name, it counts. (`TestLooksInAFolderThatHasJustGone`; *tried*, run 52923234248: `ls` showed one of four names.) The client asks for the attributes of a name that it knows already without a look for it, so the same holds for `GETATTR`, for files and for folders that nobody has opened (`isOnlyListed`; *tried*, run 52931698833: `ls` showed three of four names, and said nothing). *What a program has saved since that list is known all the same* (`Now`). Without that, the client got the size from before when a look took longer than 0.3 seconds, and a program read 5 of 16 bytes and heard of no error (*tested*); on a Mac, the time from before was seen (runs 52925414676, 52928264124, 52931698833).
- *A folder that has no list any more gets another handle* when a program looks for its name. An error for the name would leave it out of the folder above. The client knows nothing of the new handle, so it asks with `ACCESS`, and the program hears the reason at the open. Whoever has the old one goes on with it, also a shell that has stood there for hours (*tested*). The front keeps the first handle of a folder and the last 32 others, and lets go of those first with which nobody can be at work. If all of them count as in use, because somebody reads a file there all the time, the one goes with which the client has not come for the longest time: if a program at work lost its handle, it would leave the next names out (*tested*).
- *A file whose size cannot be found out* has the size 1 when a program looks for its name, and each read of it is an error. With an error for the name it would be left out, and with the size 0 it would look empty.
- *While the server says nothing,* the last list counts for 40 seconds, and nobody waits for the attributes. It can be nearly two minutes old then, so names can be missing in it that came since. No program here has seen those through the volume, because each look at one asks for the list too (*tested*). `lsof` asks for those of everything that is mounted. When it had to wait, nobody could say which program used the folder of another volume (*tried*).

The model in the tests counts each folder that was opened and then had no list, or not all of its names: none in 12,000 scenarios of 20 minutes. *The price:* for a minute or two after a folder has lost its list, programs can still see the last one, and then "Permission denied" for as long as somebody is in it. And a list can still have a name of which another program has already heard that it is gone, and a file can still be the version of that list. So a mirror that runs in that time is one of the last list. *What stays:* an engine that is killed while a program is between the open and the end of a list; a program that has a folder open and asks nothing about it for more than a minute, before it goes on; and lists with more than a million names in ten seconds, of which the oldest are forgotten.

**Reading.** One reader for all who read a file. It is closed when nobody has asked for 10 minutes, for a weak version for 5 seconds, or if there are more than 1,000. For the core such a reader is a program that still has the file open, and as long as one does, an edit (`POST /v1/edits`) cannot send its next save there, also after everything was sent. So 2 seconds after the last read, the front says that the reader rests (`File.Rests`). If all who have read the file rest, and all was sent, its name is free. The reader can be one from before the save, one in another folder of the same server, or one that has read what was just on its way (*tested*, all three). It keeps its content until it is closed, or until somebody writes the file again. When it was closed after the 2 seconds, a program that had read the first part of a file and made a pause got the rest from the server: if somebody else had saved as many bytes in the same second, that was a mix of two versions, and without the server it was an error (*tested*, `TestReadOnAfterAPause`, `TestReadOnWithoutTheServer`). The server has that content too, so it does not count as taken room, and goes when programs save more than there is room for, the one that has rested longest first. Otherwise a few large files that Finder has looked into would be "No space left on device" for the next ones. Whoever reads on after that gets "Stale NFS file handle" (*tested*, `TestRoomBesideAReaderThatRests`), and so does the first read of a program that has just opened the file, once: NFS has no open, so the front cannot tell the two apart, and an error is better than a mix. If the file is deleted meanwhile, whoever has it open goes on with the same reader. The answer to a question of an edit waits for up to 5 seconds for that. The parts that the client asks for at once come in any order. Those that follow each other wait for each other, so a film is one request at the server and not one for each part (*tested*). Up to four places in a file are read at the same time. While somebody reads, nobody asks for the list of the folder, and a film does not end because that list fails.

**A slow server.** After 20 seconds the client is told to ask again (`JUKEBOX`), and does so 4 seconds later (*tried*). It is told so only once. Then it gets an answer within 20 seconds more, or "Host is down". A second time would make it wait for 8 seconds, and a server that lets it wait for longer than 5 (`nfs.client.initialdowndelay`, *tried*) is one that does not answer: until that call ends, all attributes and all rights that it remembers count for all programs, however old they are (*read*, `nfs_request_finish`, `nfs_down`, `nfs_use_cache`). With several times, a program got a content that was over for hours, and could open folders without a list (*tested*). Nobody can tell a call that comes again from that of another program that asks the same at that moment, so that one can hear the error too. The work goes on, and what comes of it is kept for the next question: parts of files for 20 seconds and up to 64 MiB, and errors, or no program would ever hear the reason. *What a step has done,* such as a rename, is an answer for the call that comes again, but only until something else has happened at that name (`outdates`). If a program is ended while it waits, nobody comes for the answer. An editor that saved once more within 20 seconds heard that its rename had worked, and nothing had happened (*tested*, `TestSaveOnceMoreAfterARenameThatWasGivenUp`). So a program waits for up to 44 seconds, and the core gives up after 30. With 12 seconds for each answer of the server, no program got an error (*tested*).

**Errors.** As in section 4, with these differences: NFS has no number for "Host is down" and "Too many levels of symbolic links", but the client gives the numbers of the system to the program as they are (*read*, `nfs_maperr`). An unreachable server and one that does not answer are both "Host is down". As on Linux, a wrong password of an encrypted folder is "Permission denied", and a name that is too long for one is "File name too long". "Operation timed out" is never sent, because the client takes that for its own limit.

**Rights and names.** Where programs can only read: files 0600 of this user, folders 0750 of nobody, for the reasons in section 5. The right to write is there although every change is "Read-only file system", because a copy gets the same rights. Names are in one form (NFC) for the core, and each question of a program gets the same form (`Shown`). Nobody asks the server for `.DS_Store`, `._*`, `.Spotlight-V100`, `.Trashes`, `.fseventsd`, `.TemporaryItems`, `.apdisk`, `.hidden`, `.metadata_never_index*` and a few more: they are there if the last list of the folder had them, or the last one that was whole, or if a program of this computer has made them (`Writable.Here`). (With the last one alone, a program that was in the folder when a list came with a gap did not see them: `rsync --delete` deleted its copies and ended with 0, *tried*.) So a program that goes to a file without listing its folder does not see the attributes that macOS keeps in `._name`.

### Programs that save (`internal/volume/nfsfront/{write,pen,programs_darwin}.go`)

The rules are those of section 11, and the core and the queue are the same. What is different is how much the client says. There is no open and no close, nobody says which program asks, and some of what the client does with an answer would hide an error.

**What the client sends** (*tried*: `cp`, `mv`, `rsync`, `git`, `sqlite3`, `vim`, `ed`, Python, `ditto`, `unzip`, `tar`, documents of Cocoa, Finder):
- What a program writes stays in the client until a block of 128 KiB is full, the program closes or syncs the file, or five seconds have passed. Then all of it is written, several parts side by side and in any order. So a program hears an error at its next write, or at the `fsync` or the `close`, and not always at the write that it was about. A shell does not look at the error of its `close`: `echo more >>file` ends with 0 on a full disk.
- `COMMIT` comes at a close, at an `fsync`, and also by itself. It says nothing about whether the program is done.
- A file that must be new (`O_EXCL`) is made without permissions, and the client says them right after that (`File.Made`).
- *An error of `COMMIT` is told nobody.* `fsync` and `close` say that all is well, and the client does not write the part again either: it has marked it as one with nothing left (*tried*; *read*, `nfs_buf_write_finish`). So each `WRITE` is answered only when the disk of this computer has it, and only the error of a write is one that a program hears. Writes that come at the same time share one sync. Only a large file whose content is still being copied for its next version can take longer than ten seconds. Then the client hears that this part is not safe yet, and `COMMIT` waits for it. If the disk refuses it after all, the answer to `COMMIT` is a yes with another verifier: then the client sends all of it once more, and hears the error of those writes (*tested*). `COMMIT` also waits for a version that is just becoming whole, because nobody has the file open any more while it waits: before, it said yes then, although the disk had not (*tested*, `TestSaveOnADiskThatFailsAfterTheEnd`).
- After an error, every later write to the file has the same one, until no program has the file open any more or one empties it. The parts come side by side, so those behind the refused one could otherwise land in the good version.
- *The client tells an error once,* to whoever closes or syncs the file first, also if that one only reads it (*read*, `nfs_vnop_close`). Then the program that has written hears nothing at its close. vim asks for a full sync (`F_FULLFSYNC`), and if that is an error, for an `fsync`. The second one is fine, so vim ends with 0 on a full disk (*tried*, `TestMacErrorIsToldOnce`; `cp` and `tar` end with 1). If the write came as far as the spool, the version is in the list, with the reason. If nobody could fetch what was in the file before, there is none, and only the program can say it.
- *Setting the time of a file uses that error up too* (*read*, `nfs_vnop_setattr`: it sends what is left of the file, forgets how that went, and sets the time). So that has an error of ours as well. `cp` and `tar` end with 1 then. `mv` from another disk only says "set times: No space left on device", ends with 0 and deletes its original (*read*, `fastcopy` in `mv.c`). So a new file is refused at once if the spool has no room for a single byte (`MakesRoom`), and then `mv` keeps the original (`TestMacErrorIsToldOnce`). *What stays:* the disk becomes full, or the engine crashes, in the moments between the last write of `mv` and its end. No server can tell it that.
- *"Not there" is a success for the client* after a rename and a deletion, because the answer to the first call can have been lost. So a rename never says that. It says "Resource busy".

**When is a version whole?** When no program has the file open for writing any more. The front asks the kernel (`proc_info`), which takes 4 to 24 ms for 265 programs with 2,120 open files (*tried*). *Rejected:* a time without a write. `make > log` opens the file, empties it and thinks, and the client says nothing about that; after ten seconds, an empty file would have the place of the good one.
- The first look is 50 ms after the first write. It counts only if nothing was written for 0.3 seconds: while a program opens a file and empties it, the kernel does not show it there yet. After that, the program that was found is asked every half second, and after each pause of it at once. That costs next to nothing. The pause between two looks at all programs is ten times as long as such a look, but at most 5 seconds.
- *Each question to the kernel has a limit.* A program has a file open at another server that does not answer, somebody asks the kernel about that file, and the program starts another one in its place (`exec`): then every question about this program waits until that server answers or its folder has gone, also whether it is there, a signal 0, a kqueue for its end and the list of all programs (*tried*, run 53142337380). Such a question held up each open for writing. And without that limit of 5 seconds, a look that stood still for 18 seconds was followed by a pause of three minutes, in which nobody saw that a file was closed: most probably that is why two files stayed `open` for so long in run 53057203817. So whoever asks waits for a second, or three for a look at all of them, and as long as a question has no answer there is no second one of its kind about the same program: nobody can end it, and it holds a thread. Without an answer, a program is there and still has open what it had open.
- *A file that somebody has emptied,* and into which nobody has written since, is whole only after ten seconds. A program opens it and empties it with that, but the client sends what it writes only at the close, and for the kernel nobody has it open any more by then. If that took longer than 0.3 seconds, or the engine ended just then, an empty file took the place of the good one (*tried*, run 52920459884: 2 of 7,406 saves). At the end of the engine it is `interrupted`.
- *A write that the client has given up,* because it has heard an error instead of "ask again", is not in the file. So its version is never whole (`misses`). Before that, a file with ten zeros in place of its content went to the server (*tried*, run 52925414676, on a Mac whose disk did not answer for forty seconds). The client goes on with the other parts of the file. They may not begin a new version either: that would be the good one with some of the changes. So each of them has the same error, until the client has sent nothing for two seconds and no program has the file open (`missed`). After five seconds a pause of 0.3 seconds is enough. Otherwise it never ended for a file into which somebody wrote every second: on a slow Mac one write was too late, and then every line of a log was an error, for as long as somebody added more (*tried*, run 52977828887; 90 lines in a minute in `TestSaveAgainAndAgainAfterALostWrite`). That is also so if the content which the program wants to change comes only after the first part was given up: when a server needed longer for that than the 44 seconds, its file became such a mix (*tested*).
- *A refused write makes half a file,* whoever knows the reason: also if the core has said no to something else before, such as a time, and the later writes only hear the same error (`isShort`; *tested*).
- *A file that is emptied or cut in a call that nobody waits for any more,* because its program was ended or has heard an error, is no version either. The core can do it a moment later all the same. Before, an empty file took the place of the good one (*tested*, `TestSaveAfterACutThatWasGivenUp`). So what is there counts as whole only if the call goes on, and it has ten seconds for that. *After an error the client gives the file the size again that it knows,* also if its program was killed, and tells nobody how that went (*read*, `nfs_vnop_setattr`: "make every effort to resync file size"). When the file was empty by then, that made a file full of zeros, and it took the place of the good one (*tried*, run 52996895290: 13 zeros after a program was killed while it opened a file). So the next call with another size is an error and does nothing, while the first one runs or for ten seconds after its error (`cutsAgain`). The client sends no two such calls at once, so if a second one comes, nobody waits for the first one any more.
- *A write that waits for the disk of this computer* is not over, and neither is one whose client was told to ask again. When the disk stood still for a third of a second while the client sent a file that was closed already, the server got the first part for all of it (*tested*).
- *The engine has stood still,* because somebody has stopped it or the computer was too busy. What the client has sent meanwhile still waits, so that time is no pause of a program (`awake`). And right before a version is whole, the front looks whether the system still has the mount. When it had taken that away by force, two empty files were on their way to the server (*tried*, run 52934292161).
- *A program into which nobody can look.* With `sudo tar cf - / >backup`, a shell of this user opens the file, and the program that writes is one of root. The kernel tells nothing about its files, and after a third of a second without a write the server had a half (*tried*, run 52934292161). So a file is whole only after a minute in which nobody has written, if a program of somebody else runs that comes from one of this user, and that was started not longer than ten seconds before the file was opened (`hidden`). *What stays:* if it is killed, a half counts as whole after that; and one whose shell has ended before it is not seen.
- A program can close a file that it has mapped into its memory, and write on there. If it was seen with the file, its memory is looked at too.
- *Before a program empties a file or cuts it,* the front looks once more. If nobody has it open, what was written before is a version of its own. If nobody can say it, because another mount does not answer, the program waits for up to ten seconds. Otherwise it would be gone if this program is killed, although another one was just told that it is saved. (`TestWholeWritingModel` has found that.)
- *A killed program.* The kernel tells whoever could end a program how it has ended (`EVFILT_PROC` with `NOTE_EXITSTATUS`), and it does so after it has closed its files (*tried*). If it was seen with the file, the version is `interrupted`. If it was only seen with other files here, however long ago, and nobody has looked since the last write to this one, it was perhaps that program, and the version is `interrupted` too: a version too many in the list costs a click, and half a file costs the good one. (For a file that was just made there is no good one. So there it does not count if somebody has begun with another file since, or each `cp -r` that is ended would leave many in the list.) A program that has never written here does not count, because macOS ends its own helpers with a signal all the time.
- *After a doubt,* only a program that was seen with the file since can make it whole. What the system still brings of the first one does not, nor somebody who is too quick to be seen (`doubts`; `TestSaveOfAKilledProgramAndWhatComesThen`). Whoever empties the file begins with nothing of it.
- *After a crash of the engine,* nobody can say of what was written in the last moments whether it is whole, also if the program has closed it: the next engine finds a version of which nobody has said that. It waits in the list, `interrupted`, with all of its content, as on Linux. There it is what programs had open at that moment. Here it is about what was saved in the last second too, because that is how long it takes until the front knows.
- *An end can be told late,* if the computer stands still for a moment just then: the files of the program are closed already. So if a program that writes in the volume is not there any more, and nobody has told how it has ended, a file of which nobody has seen the writer waits for that, for five seconds at most. After that it is `interrupted`, because nobody knows whether it is whole. Before, the half of a killed program took the place of the good file (*tried*, run 52966780275; *tested*, `TestSaveOfAKilledProgramThatIsToldLate`). The front goes by what the kernel says: from the first moment of its end on, a program is not there any more, and its files are closed after that (`TestMacKilledProgramHasGoneBeforeItsFiles`). And it hears of the end only of programs that somebody has met, so it meets all of them before each look. An end that is told during a look counts for what that finds (`TestSaveOfAProgramThatEndsDuringALook`). Without that, whole files of other programs waited for five seconds, or were `interrupted` (*tried*, run 53002369599). The five seconds begin only when the program has closed its files, which can take long if the Mac has much to do (`TestSaveOfAProgramThatEndsSlowly`). And one that was started after the front had met all, and has ended before the next time, as the small programs of a shell do, counts as one that has ended well: nobody would ever hear how, and what it had saved was `interrupted` although all of it was there (`TestSaveOfAProgramThatNobodyHasMet`; it was probably that in run 53014600596).
- *What stays unknown:* a program that is killed within the first 50 ms, before anybody has seen it with this or another file, or in the very look that finds it for the first time; what it has written counts as whole then. If it changes a file without emptying it first, that can be five seconds, because the client says nothing of it until then (*tried*, the same run). One that writes through a mapping and was never seen with the file. If a program has something open at another server that does not answer, nobody can look into it. Then a file is whole after a minute in which nobody has written, if none of the others has it open. And a large file whose close takes long: the client sends it then, and for the kernel nobody has it open any more. If that stands still for more than 0.3 seconds, what has come so far counts as whole until the rest comes. If the engine is killed in just that moment, the server gets a part, and the list has the rest.

**An unmount with force** also comes when the engine ends. *The client throws away what it has not sent yet, and says to a program that closes its file after that that all is well* (*read*: `dounmount` sends nothing first, `vclean` closes the file for the program and gets the error, and a file system that is gone accepts every close; *tried*, `TestMacSaveWhileAnUnmountComes`: the program heard that its close went well, and the server had nothing). So the front does it in steps:
1. Whoever begins with something new waits: a new file, one that is emptied, a folder, a rename, a deletion. So he does not write into the client what nobody would get.
2. Whoever has a file open has up to two seconds to end that. The front asks the kernel who that is. While a program opens a file, the kernel does not show it yet, so nobody may have written for 0.3 seconds either.
3. An unmount without force: that sends all that the client has, before it looks whether somebody is in the way. If nobody is, that was it.
4. The front looks once more which files a program has open. If somebody has begun meanwhile, and there is time left, it goes back to 2. What nobody has open is whole, and the rest is `interrupted`, with all that was written.
5. The unmount with force. Whoever has waited gets an error. If the unmount fails, they go on.

The system tells everybody that a mount has gone before the one who has unmounted it hears that it worked. So the front notes before 3 that all files were closed if the mount goes now. Otherwise a whole file could be `interrupted` (*tried*, run 52918281239).

If the server says nothing while the client sends what it has (3), nobody waits for longer than two seconds. What cannot be kept then is lost, and the client tells the error only the unmount (*read*, `nfs_sync_callout`). The log names the file.

At the end of the engine the core takes what programs write until the last mount has gone, and refuses it only then (`Service.Close`). On Linux it refuses whatever is new at once. Here the first write of an open file would be new too, and vim overlooks that error, see above.

A file that the core is just making or opening while the mount goes ends as soon as the core has it. Before, it was in the list as open for as long as the engine ran, and nobody could do anything with it (*tried*, run 52966780275; `TestCreateThatEndsAfterTheMount`).

What stays is a program that writes between 3 and 5 and closes the file after that. If somebody else unmounts with force ("Eject" in Finder), the front hears of it only afterwards: then all that was written in the last moments is `interrupted`, and what the client had is gone.

**A crash of the engine** (`guard.go`, and `keeper.go` for the side of the engine). macOS gives the mounts of a dead engine up after eight or nine seconds, and that is an unmount with force too. A program that has written something and closes its file after that heard that all is well (*tried*, run 52915495299: a program had three files open, and closed them a second after its engine was killed. The first close took seven seconds and was an error, the other two were fine, and nothing of these files was anywhere). On Linux it hears an error. So the engine has a second process, `filebridge engine guard`, from the first mount in which programs can write to the end of the last one.
- *It holds the sockets from the start* and takes no connection. It gets them through a pair of sockets without a name, so nobody else can give it one, and nobody else has a use for it. When the engine ends, however that is, the system closes the other end of that pair. The connections of the client are open in both processes (see "An engine that stands still"), so the guard ends them itself: the end of the engine alone does not do that any more (*tested*, `TestGuardTakesTheConnections`).
- *Then it answers.* The client connects again by the same path at once, and sends all once more that has had no answer. Every write and every change is an error, "Input/output error", so a program hears it at its next write, sync or close. The file is in the list with what the engine had, `interrupted`. What the engine had done and not answered yet is an error too, so a program can hear one although its file is there.
- *`COMMIT` gets a yes with another verifier.* Its error would be told nobody. With another verifier the client writes all once more that was not on the disk, and those writes are errors.
- *Whoever only looks or reads gets no answer,* as from the dead engine, until the mount has gone. An error would be dangerous: `find` and `rsync` leave out a name whose look fails, and a mirror would delete its copy of it.
- *But for a file that programs are writing* there are attributes, or an error if the engine had not told them. At the end of each close, the system asks for them, for those who watch the disk (*read*, `add_fsevent` in `vn_close`). Without an answer a program stood still in the close of its first file until the mount had gone, and then the close of its second one was fine (*tried*, run 52915495299).
- *After a write that was refused, the attributes are an error too,* and in the first second nobody gets any before the writes are there that were on their way. The client goes by the attributes that the file has changed, flushes it, and gives the error of that to whoever has asked for them (*read*, `nfs_getattr_internal`: `V_SAVE` without `V_IGNORE_WRITEERR`). The program that writes closes its file after that and hears nothing. It happened each time when an engine had stood still while the client sent files by itself after five seconds: of three files, the closes of two were fine, and nothing of them was in the list (*tried*, run 52962307827, 14 of 14 times; `TestGuardSaysNothingOfAFileBeforeItsWrites`).
- *What the guard says of a file is what the client has heard last,* and not how the file was at the beginning. The engine tells it each new time and size, before the client hears them. For NFS 3, a file has changed if its time has (*read*, `NFS_CHANGED`). With the old time, a question from another program in the wrong moment used up the error as above: a program had added something to a file that it had just saved, and one of 6,683 saves was lost (*tried*, run 52977828887; `TestGuardKnowsWhatTheClientHasHeard`).
- *An error waits for 0.3 seconds* (`errorTakes`). `launchd` calls `sync(2)` each half minute (*tried*, run 53024185428). That starts every write that the client still has, on all disks, waits for none of them, and takes the error of each file that has one by then, without a word to anybody (*read*, `nfs_vfs_sync`, `nfs_flush`). When the guard refused a write at once, a program that closed its file after that heard now and then that all is well: 2 of 3,000 closes five seconds after a crash, both after a `sync`, and none of 3,000 since the error waits (*tried*, runs 53024185428, 53026000846 and 53027856512). On a very slow Mac it was once all three files of a program (run 53020295998). For the engine itself this helps nothing: on a full disk, and with a `sync` at that moment, 34 of 2,400 closes heard no error if that came at once, and 40 if it waited (*tried*, run 53027856512; why is not known). There the list has the version with the reason, see "The client tells an error once" above.
- *Then it takes the mounts away with force:* after two seconds at least, when nobody has written for one and a half, and no program that the engine has seen has a file open for writing any more. If the engine knew of a file that is being written, and had no time to find out who has that one open, the guard goes on until somebody has heard an error for it (*tried*, run 52925414676: on a very slow Mac, a program closed its files after five seconds, and all was fine). After ten seconds in any case. It also asks the system who has a file open there for writing. The client sends by itself what is five seconds old, and hears the error, but the program hears it only at its next step: when the engine had not seen the program, the mount had gone by then, and three closes were fine (*tried*, run 52945379649; the correction is only *tested*).
- *The next engine* leaves such a mount to the guard, and has one of its own. Its sockets are elsewhere.
- *The guard is late:* a new mount waits for ten seconds until it has its socket. After that the volume is off and says "Try it again", and one that has to come back with the engine is tried again by itself, as after a mount that takes too long. At a sign-in every program is late. Before, such a volume stayed off (*tried*, run 53191242505, on a Mac with three processors and many programs; *tested*, `TestFrontCannotStartTheGuard`).
- *The guard is killed:* the engine starts it again after a second. `TERM` does nothing to it, because whoever ends all processes with this name means the engine. It has a group of its own, so Ctrl+C and Ctrl+Z in a terminal do not reach it.
- *Nothing reaches the guard any more,* although it is there: it is killed, and the next one comes. It would take the engine for one that stands still (*tested*).
- *The guard stands still:* it answers each beat of the engine, and after two without an answer, six to nine seconds, it is killed, and the next one gets all there is. Nobody waits for that but a new mount. Before, everything that programs did in all folders waited with it, for 9.8 seconds (*tried*; *tested*, `TestGuardStandsStill`).
- *Another version:* after an update, an engine that still runs starts the guard of the next one. The first line has a number (`guardSpeaks`), and if both do not have the same, nobody can save in new folders, and the error says why: "filebridge was replaced by another version while its engine ran" (`TestGuardOfAnotherVersion`).
- *What it knows:* no server, no password, no name and no content. Of the files that programs are writing at the moment, it has the handle and the attributes. It asks nobody but the kernel. It needs about 50 MB, because it is the same program.

*Tried* (runs 52925414676 and 52928264124): programs saved 15,914 times while engines were killed and ended all the time, and none lost something without an error. Six times `mv` and vim overlooked one, see "The client tells an error once". `TestVolumeOfAKilledEngineWithOpenFiles` has programs that close, sync, write on or set a time, at once or up to twelve seconds after the crash.

What stays: both processes are killed at the same moment (`killall -9 filebridge`). Then it is as without a guard. A program has written its last part, says nothing for more than ten seconds, and closes the file only after the mount has gone. And a program that nobody has seen with the file does that after more than three: one that has opened a file which was there, without emptying it, and has written into it in the last five seconds, because the client says nothing of that until then.

**An engine that stands still** (a debugger, Ctrl+Z, `kill -STOP`) is as bad as a dead one. After 28 seconds or more macOS takes the mount away by force. Of three files that a program had open, one close was an error then, and two were fine although nothing of them was sent (*tried*, run 52934292161). So the guard takes over before that:
- *A beat.* The engine says every three seconds that it goes on. If nothing has come in five looks of the guard, 15 seconds, and a program saves, the guard takes over: the engine knew of a file that is being written, or the system says that somebody has one open there for writing. If nobody saves, the engine may stand still for as long as it likes, and programs wait for it as before.
- *Looks and not a clock.* When the computer sleeps, or the guard itself gets no time, that is one look, however long it was. So after a sleep the engine has its 15 seconds too, whoever of the two is first (`TestGuardLeavesAnEngineAlone`).
- *One word first.* The guard has a second line to the engine, and says one word on it before it does anything else. The engine can look at any moment whether it is there, and waits for nothing. When it goes on, a file counts as whole only if that word is not there *after* the engine has seen that nobody has the file open. So the guard has refused nothing of it. All other files are `interrupted`, and the good versions stay.
- *Then the connections.* The guard has them too, because the engine hands each one on, and ends them. The client comes again by the same path, and sends once more what has had no answer. An engine that goes on finds the word when it reads, and takes nothing more from such a connection, nor a new one. Otherwise a program could hear from it that all is well, a moment after the guard has refused its file (`TestGuardTakesTheConnections`: 50 connections right after it goes on).
- *Nothing of what was asked happens later.* When the engine goes on, calls can wait in it that the guard has refused by then. So it looks for the word right before each change too, also before each new try (`isTaken` of the handler), and an unmount of its own that was on its way makes no file whole then. Without that it emptied a file that a program had just saved and was about to save anew: the program had heard that this had failed, and neither version was anywhere (*tried*, run 52956820477: 6 of 4,248 saves, all with an engine that was stopped; `TestSaveBeforeTheGuardTakesOver`).
- *After that* it is as after a crash, and *Connections* says why the folder has gone. The engine goes on with everything else, and the folder can be turned on again.

*Tried* (run 52966780275): of 36 closes of files that programs had open while the engine was stopped, 33 were an error, after 14 to 18 seconds, and for the other three all of the content was in the list (`TestVolumeOfAnEngineThatStandsStill`). While engines were stopped 16 times, programs saved 813 times, and nothing was lost (`TestVolumeOfAnEngineStoppedWhileProgramsSave`). With killed, ended and stopped engines together, and all that this section says, it was 4,661 times, and none was lost either (run 52985840038). Both tests run alone on a Mac: while one engine stands still there, `mount_nfs` waits for all others too, for more than ten seconds.

*Weighed:* the guard could kill the engine instead. That needs no second line and no connections, but it also ends all transfers, and whoever looks at the engine in a debugger loses it.

What stays: both processes stand still at the same time (`killall -STOP filebridge`). A connection that the client has made in the last milliseconds before the engine stops is not known to the guard yet. In both cases it is as it was without a guard. An engine that goes on in the very moment in which the guard takes over can still begin a change that the guard refuses. And an engine that still says that it goes on, but answers nothing any more, because of a fault in it, is not found.

*Weighed:* a new engine that goes on with the mount of the dead one, as NFS was made for. No program would notice a crash. It needs somebody who starts the engine again within seconds, and the handles: their key, and which file each of them means, on the disk of this computer. Names in a handle would need no list, but 64 bytes have no room for a path. *Not now:* the guard is needed for that as well, for the seconds in between and if no engine comes.

**Files that are open and lose their name.** The client gives such a file a name of its own, `.nfs.20051025.07ae`, and deletes that when the last program has closed it (`nfs_sillyrename`). No list shows it, and the server never hears of it.
- *A deletion* is one for the core at that moment, and its error reaches the program. Whoever has the file open goes on with it: the front has opened it before, for writing too if a program has it open like that.
- *A rename over an open file* comes in two steps, and the front makes one of them: it only notes the first one, and the second one is a rename over a file (section 11). So the name never has nothing, and if the second step fails, the first one has not happened either.
- *What the second step waits for* does not count: as soon as it has come, the first one is no deletion any more. Before, the good file was deleted while the rename waited for the end of an unmount (*tested*, `TestSaveOverAnOpenFileWhileOthersWait`).
- *Which of the two is it?* Before a deletion the client looks for the file once more, and before a rename for `._NAME` of its source (*tried*; *read*, `nfs_vnop_remove`). If somebody else asks for one of these at the same moment, the front can be wrong. A rename that is taken for a deletion works all the same, only in two steps. If nothing comes after a "rename" for three seconds, or the last program closes the file, it was a deletion, and it is made then.

**Handles.** A file and a folder keep theirs when a program gives them another name or another folder. The number of a folder in the handles of what is in it comes out of its `Node.File`, and no longer out of its path. If a program has renamed a file through another volume, the front looks for its `Node.File` in the list of the folder. The client sends what a program has written at any time, also while another program gives the file a new name. The first write of a file waits for that, for up to five seconds. With one second, a rename that took longer at the server was an error for whoever had the file open (*tried*, the same run; `TestSaveWhileARenameTakesLong`).

**What a program has seen** (`Everybody`). Nobody knows which program asks, so for the core they are all one, from the start of the Mac on. What one of them has read, all have seen. That is what an editor needs: somebody else saves the letter that is open here, and what is saved here gets the name of a conflict. The differences to Linux:
- A program that has never read the file, such as `cp`, gets a conflict too if another one had read the version before. A conflict too many costs nobody an edit. If another program has read the new version meanwhile, there is none; what was replaced is in the trash.
- *A rename over a file* that somebody else has changed since is refused once, "Resource busy". So is one that gives such a file another name in the same folder, because some editors do that with the old version before they save. Whoever does the same again within ten minutes means what is there, unless somebody else has saved it once more since: of that version nobody has heard (*tested*). A move to another folder means it at once.
- *People do something in the window* or with a command. On Linux, only programs that have read the file before and still run are in doubt about it. Here everybody is, until somebody has read what is there by then: a rename means what is there, and what is saved over it is a conflict (`pairs.drops`).
- *A deletion* means what is there, as `rm` does it on Linux.
- *After a crash of the engine,* nobody knows what programs have read. On Linux, every program from before gets a conflict then. Here that would be every file that anybody saves anew, for as long as the Mac runs. So it counts only for files that somebody has changed since a day before the crash.
- A program that opens a file to empty it, within the second in which somebody else has saved it, hears nothing of that on Linux, because the kernel looks once more. Here the front does it.

**What stays on this computer** (`IsKept`): besides the lock files of section 11, `._NAME` and `.DS_Store`. For NFS 3, macOS keeps the attributes of a file (tags, comments, where it was downloaded from) in a file `._NAME` beside it, and Finder writes `.DS_Store` into each folder that it shows. At the server, people would find one beside each of their files. Refused, `cp` and Finder would show errors. So programs find them, also after a restart, they get another name and go with their file, and the server never sees one. One that another Mac has put at the server is shown as it is. `rsync` writes `_a` as `._a.XXXXXX` first; with its last name that is sent. *The price:* tags are only on this Mac, and they go when the volume is removed. The question before that names them, but not the `.DS_Store`.

**Rights** are those of section 11, "Rights": programs see what the server has, and `chmod` changes it there. `cp` of macOS sets the permissions of each copy, with those of this Mac, where that of Linux leaves them to the server. Somebody else on this Mac may do nothing. Root may go through folders by name and ask what something is, and neither list a folder nor open, change or delete anything. The tags and comments of a file he gets as well (`getxattr`, `ls -l@`; *tried*): macOS gives them to whoever can come to the file, and its client asks the server for no right first (*read*, `nfs_vnop_access`). They come out of `._NAME`, mostly from what the client still has, so a server that refuses root this name would only help for some files. Root needs the way through the folders, because before Finder copies a folder into another one or out of the volume, or deletes one, `filecoordinationd` looks at its path, and that runs as root. When it was refused, so was Finder, with "you don't have the necessary permission" (*tried*; with the NFS server of macOS and `maproot` as it comes, it was not). Who may ask for which procedure is one table, see "Another user of the same Mac". Access lists and flags such as "hidden" are "Operation not supported" (*tried*), and so are links.

**Limits.** To change a part of a file, all of it is fetched first, as on Linux. There the open waits for that, for as long as something comes. Here nobody hears of an open, so the first write waits, and the client gives up after 44 seconds. The program gets "Host is down" at its close, the file at the server stays as it is, and the next try works, because the content is here by then. So a program that has opened a file, and has not written yet when the server goes, cannot save there until that is back. On Linux it can. To write all of a file anew needs none of it. Two programs that add lines to one file through two volumes can write over each other's: the client works out where the end is, and does not say that it means the end. If a program renames a file through the folder of another connection to the same place, the file has another number there, and a program that has it open here gets an error when it writes.

### Another user of the same Mac

NFS has no login. The user in a call is only what the client says, and what counts is the handle. That is no secret: macOS tells every user the handle of each folder that is mounted. `nfsstat -m -v` prints it, and the sysctl behind it, `NFS_MOUNTINFO`, asks for no right (*read*, `nfs_vfs_sysctl`). With a port of `127.0.0.1`, which is in the table of mounts, another user read the files with it (*tried*). So nobody else may come to the server, and it listens at a socket in a folder with the mode 0700. The kernel asks for the mount as root, whoever has called `mount_nfs`, and for everything else as the user whose program asks (*tried*). So the call for the mount may come from this user or from root, and all others only from this user.

| What he can do | What comes of it |
|---|---|
| connect to the socket | "Permission denied" from macOS (*tried*). Programs of this user can connect, and they can read the files anyway |
| read the handle, the path and the word | nothing comes of it without the socket |
| wait until the engine was killed, and listen in its place | he cannot make anything in the folder of the socket. With a port, he could have given the programs of this user any content |
| go into the folder | the system names him honestly, and he may do nothing. Root may go through it by name, see "Rights", and reads no file |

**Who may ask for what** is one table over all procedures of NFS 3 (`rights.go`). The server looks there before it asks the handler and before it looks for an earlier answer, so no method can forget it, and a procedure that is not in the table is for nobody. It is needed, because the client asks for no right before root deletes or renames something: `sudo rm` worked as soon as root could go through a folder (*tried*).

| Procedures | For whom |
|---|---|
| `LOOKUP` | this user and root |
| `GETATTR`, `ACCESS`, `FSSTAT`, `FSINFO`, `PATHCONF`, `READ`, `WRITE`, `COMMIT` | every user that has a name |
| all others: they list a folder, read a link, or make, change, rename or delete something | only this user |
| a call without a name (`AUTH_NONE`) | nothing but `NULL` |

`READ`, `WRITE` and `COMMIT` are open because this user can give a file that he has opened to a program of somebody else, as in `sudo dmesg >log`. When root and `nobody` wrote into such files, each `WRITE` named the user who had opened the file, also with an `fsync`, and only `GETATTR` and `ACCESS` named the others (*tried*). If such a program maps the file or cuts it (`ftruncate`), it gets "Permission denied" (*tried*), and nothing is lost without a word. What comes through a mapped file has the name of the first program that has mapped it, also for all later ones (*read*, `ubc_setcred`), so a refusal could lose what this user writes, and it would keep nobody out who can come so far. What keeps others out is before that: the folder of the socket, `LOOKUP`, and `ACCESS`, which tells everybody else that he may do nothing, and root that he may go through a folder. Whoever has both the socket and a handle can read and write with them. That is this user or root, and root can read the memory of the engine as well. After a crash, the guard changes nothing and shows no content to anybody, and it says of nothing that it is not there.

*Accepted:* a program that has mapped a file and closed it can get pages of a new version, because the client then counts the file as not open (*read*). A new file with the same size and the same time as the old one is the same one for the client, for as long as it keeps the content; on Linux that is an hour. A file that is weak because its server says no time can be a mix of two versions of the same size, as on Linux.

### The tests

- `internal/nfs3`: the client in `nfs3test` has a coding of its own, and was tried against another server in Go. libnfs, a client in C that somebody else has written, reads and writes through the server. A fuzz test sends whatever it likes.
- `TestModel`: programs read through the client that behaves as the source of macOS says, over the real core and a server in memory. The time is that of `synctest`.
- `TestWholeModel`: the same client over a real connection, with the front, its server, the gates of the queue, rclone and an SFTP server; only macOS and its table of mounts are of the test. Others change files, the server is slow, silent or cut, connections break, and people unmount and mount again. Each program has to get one version from its start to its end, or an error; each list has to be whole; and every call has to end. It has found the fault with files that are replaced while they are opened, see "Versions" in section 3.
- `TestServiceMakesEveryFolder` has every way to a place that somebody else has made, on every system. On a real Mac, `TestVolumeNeedsItsOwnFolder` lets `rsync --delete` run all the time while an engine is killed and macOS takes its mount away, `TestVolumeOnAnotherDisk` has disks with four file systems, and `TestVolumesOverOnePlace` shows one server through encrypted folders, an alias and a `combine` while people swap files there.
- *Programs that save:* `TestWritingModel` does random things through the client that writes as the source says, and in a folder on a disk, and compares after each step. `TestWholeWritingModel` has two volumes that show the same files, a real connection that breaks, a server that is slow, silent or cut, somebody else who saves at the server, and programs that are killed. What a program was told is saved has to be at the server or in the list, what somebody else has saved has to be there or in the trash, and the server may never have half of a file. `TestSave…` has each rule above by itself.
- *The guard:* `TestGuard...` starts it as another process, without a Mac: what it answers, when it goes, and what happens when somebody kills or stops it.
- On a Mac, `scripts/test.sh mounts`, in the CI in two halves: `TestMac...` in `nfsfront` mounts a view in memory, `TestClientOfMacOS` writes down what macOS sends, and those of `TestVolume...` use the whole program: the same ones as on Linux, and `TestVolumeWithProgramsOfMacOS`, `TestVolumeInFinder`, `TestVolumeWithAProgramThatThinks` and `TestVolumeGuard` with what only a Mac has. In the CI, the log also says how long things take.

### What is open on macOS

1. **`ls -la` in the folder of a volume** says "..: Permission denied" and ends with an error (*tried*): for `..`, macOS asks the folder below the mount, and that has the mode 0. With the right to go through it, "No such file or directory" would be the answer for every file while the volume is off, and also after a crash. Programs would take that for certain. So it stays as it is.
2. **A file that has changed** is "Stale NFS file handle" for the first program that reads it, if the core still has the old list at the open. The front hears of it only with the first read, and then the program has the attributes of the old version.
3. **Finder:** does it ask for the rights of every file in a window? Then it fetches all documents without a size. `TestMacProgramsHearOfIt` writes down the calls.
4. **An engine that has stood still for half a minute** has lost its mounts when it goes on. For it, that looks as if somebody had unmounted them, so the volumes stay off until somebody turns them on again, and their reason names both. After a crash they come back.
5. **More than 1024 calls at once,** or reads of more than 128 MiB: then the server itself says "ask again", and does not know whether a call hears that for the second time, see "A slow server". Nobody has seen macOS ask for so much.
6. **Extended attributes** stay on this Mac. Shall a volume be able to send the `._NAME` files too, for people who only have Macs?
7. **Files that programs write by a mapping alone,** and one that is killed right at its start, see "What stays unknown".
8. **A long outage.** When the last list of a folder no longer counts, see "A slow server", programs find no name in it, also not that of a file which they have saved here and which was not sent yet. On Linux they do.
9. **Programs that overlook an error** lose what they save in the moments in which the engine crashes: vim (see "The client tells an error once") and `mv` from another disk. `TestVolumeOfAnEngineKilledWhileProgramsSave` counts them apart, and only if they have ended after the engine.
10. **A connection that comes for less than four seconds at a time** can be no use. rclone waits up to two seconds between two tries to connect, and on a busy Mac the sign-in took one to three seconds more (run 52908216225: in 75 seconds five connections, each for less than a second, and every program heard an error).
11. **"Host is down" while the server is there.** A program hears it when one call has needed longer than 44 seconds: 20 until the client is told to ask again, 4 until it does, and 20 more. The server need not be slow for that. A Mac whose disk or processor stands still for as long does the same (*tried*, run 52925414676). Nothing of the file counts as whole then, and the next try works.
12. **Two engines of one user on one Mac,** which only tests have: while the mount of a dead one gives no answer, for up to ten seconds, the kernel does not say who has a file open, and the other engine takes a program that was killed for one that has closed its file. After a crash the next engine is in the same place for that time. And whatever was saved meanwhile is whole only after a minute, see `unsureFor`. A folder of another server that does not answer does the same, if a program has a file open there: then every save in a folder of filebridge waits for a minute until it is sent.
13. **What macOS itself does not do in a folder of NFS** (*tried*, runs 52936131322 and 52937554359; for none of the three a call says why). *A resource fork* is "Invalid argument" before anybody asks us, so `cp` and `ditto` end with an error, `mv` from a disk ends with 0 and deletes its original, and what is written to `NAME/..namedfork/rsrc` is fine and gone. *An attribute of a folder* is "Operation not permitted", after macOS has made and deleted `._NAME`: perhaps because the folder belongs to nobody and that file to the user. *`cp -p` to a disk* takes the right to start a file away, because of `noexec`: without that option it stayed.

## 13. Windows

A server is a drive there, such as `S:`, through the driver WinFsp, which an administrator has to install once. This section says what was tried before that was decided, how it works and what is missing.

*Tried* means in this section: on Windows Server 2025 of GitHub (build 26100, which is also that of Windows 11 24H2), on NTFS, by an administrator. *Read* means: in the documentation or the source, with the addresses at the end of the section. Nobody has tried Windows 10 or 11 themselves, the edition Home, ARM, or the Explorer with a person in front of it.

### The ways

The question that decides is rule 2: does any program take a folder for empty because the engine or the server is gone? So programs mirrored a volume into a copy that had everything already: `robocopy /MIR`, and a careless one in Python that prints the errors of `os.walk` and goes on.

| | Cloud Files | ProjFS | **WinFsp** | SMB |
|---|---|---|---|---|
| What it is | placeholders on NTFS that fill when somebody reads them, as with OneDrive | the same, but the program is asked for each list | a file system in the program | a server in the engine, for the client of Windows |
| An administrator | no (*read*) | once, to switch it on | once, for the installer | no (*tried* as a user without rights) |
| A driver; a restart | that of Windows; no | that of Windows; no (*tried*, 8 seconds) | its own, signed; no (*tried*, 2 seconds) | none; no |
| Which Windows | 10 since 1709, only NTFS (*read*) | 10 since 1809 (*read*); whether Home has it, nobody says | 7 to 11, also on ARM (*read*) | only 11 since 24H2, because older ones know no other port than 445 (*read*), and that one is taken (*tried*) |
| The engine was killed. A folder that nobody had opened before | **empty and no error,** for Python, Go and `dir`. Only `robocopy` hears one (*tried*) | an error (*tried*) | the drive is gone: an error for everybody (*tried*) | an error for everybody, the first one after 6 seconds (*tried*) |
| … a folder that somebody had opened | the names from then. A file that nobody has read is an error (*tried*) | **only what is on the disk by chance, and no error. `robocopy /MIR` took 25 of 27 files out of the mirror and ended with 2, which means that all is well** (*tried*) | the same as above (*tried*) | the same as above (*tried*) |
| The server is away, and the engine says so | **empty and no error,** as above (*tried*) | an error (*tried*) | an error (*tried*) | not tried; it can be an error |
| The engine stands still | after one minute an error for `robocopy`, and for Python after two an **empty folder** (*tried*) | programs wait (*tried*, 4 minutes) | programs wait until it goes on or is killed, and nothing ends them before (*tried*, *read*) | after 3 to 5 minutes an error, or what the client remembers (*tried*) |
| What the engine can refuse | deletions and renames. Of new files and of changes it only hears later (*tried*) | also changes, but no new files (*tried*) | everything (*tried*) | everything |
| A change at the server | a folder that is whole is never asked for again. If the engine never says that it is whole, Windows asks at each look and for each name: 50,000 names needed 287 seconds, and git and a mapped file ended with an error (*tried*) | the next list has it, but a file that somebody has read stays the old one (*tried*) | the next look has it (*tried*) | not tried |
| 1 MiB from the middle of 2 GiB | that MiB, and the disk keeps it (*tried*) | **all 2 GiB, and the disk keeps them** (*tried*) | that MiB in 3 ms, and nothing is kept (*tried*) | that MiB in 0.1 seconds (*tried*) |
| 50,000 names | 10.7 seconds, and 0.1 the second time (*tried*) | 0.1 seconds (*tried*) | 0.4 seconds, and 0.05 the second time (*tried*) | 1.1 seconds (*tried*) |
| `git status`; a mapped file | not tried on whole folders; right | right, with a warning; right (*tried*) | right; right (*tried*) | not tried; right (*tried*) |
| What stays after a kill | the folder with its placeholders and all that was read, also after a restart (*tried*, but no restart) | the same | nothing (*tried*) | the letter, "Disconnected". It leads nowhere, also when the next engine is there (*tried*) |
| Another user of the computer | what NTFS allows | what NTFS allows | "Access is denied" (*tried*) | needs the password |

Paths of 443 characters worked on the first three, also with `robocopy`, and so did names such as `aux` and `con.txt`. A name with a dot or a space at its end can only be opened with `\\?\` in front (*tried*).

- **Cloud Files** is made for a list that is always whole on the disk, and as far as is known OneDrive uses it like that. Then an engine that is gone leaves all names, and a file that nobody has read is an error. That can become a second kind of volume, one that keeps the names of a server here and the files that somebody has opened. It needs no administrator, and it would also work without the server. But until every folder has its names, one without them looks empty as soon as the engine is gone, so nobody may see it before that, and a server with millions of files needs hours for it. A program that asks for a folder itself does not help: a developer found that only programs in the folder of Windows made it fill (*read*), and here others did too, but they heard no error (*tried*).
- **ProjFS** is out. It was made for the source code of large projects, where a missing file stops a build and deletes nothing.
- **SMB** is the nicest one for people: nothing to install, and Windows treats it as what it is. Against it: only the newest Windows has it. The client needs a password, and without Kerberos, for which a server on this computer has nobody who gives tickets, it takes NTLM for that. Microsoft wants to switch NTLM off in the next large version of Windows (*read*), and with it switched off the drive could not be made (*tried*). A second engine at the same address is refused, because all shares of a server need one port (*tried*). And we would have to write the server: the one in Go that was tried is under the AGPL and has 7,000 lines without its messages. If the client learns to use a server of the same computer without NTLM, it is worth another look.
- **The NFS client of Windows** has to be switched on by an administrator, with a restart on this Windows (*tried*). It knows version 3, and `mount` has no option for a port (*read*), so it asks the portmapper at 111. **Its WebDAV client** was given up in November 2023, and is not started by itself (*read*). On this Windows it needs a restart too (*tried*), and it takes no file of more than 50,000,000 bytes without a change in the registry (*read*, only the title of the article of Microsoft).

**What speaks against WinFsp:** a person has to install something as an administrator, and a company can forbid that. It is a driver, so a fault in it is one of the whole system: with versions before 2.2 of November 2026, a program of any user could get the rights of the system (CVE-2026-3006, *read*). The front refuses those. Behind it is one person, although rclone, Cryptomator and others stand on it too.

**Its licence** is the GPL 3 with an exception for free software (*read*, `License.txt`): a program may use the library, and may hand out the unchanged installer, if its own licence is free by the definition of the FSF or the OSI, if it names WinFsp and its author with a link in its screens and its manual, and if nothing proprietary is linked with it. MIT, Apache 2.0, GPL and AGPL are all free by both, so each of them would do. The difference is for others: whoever makes a proprietary program out of an MIT or Apache version of filebridge has to leave this front out, or buy a licence from its author. With GPL or AGPL nobody could do that anyway. This is what a reader understands, and no advice of a lawyer. There is no file of WinFsp in filebridge: it loads the library from where its installer has put it.

### The front

`internal/volume/winfspfront`: `names.go`, `programs.go` and `write.go` are for every system, the rest for Windows. It calls the library itself, without cgo and without a new dependency.

- **A letter and not a folder.** WinFsp can show a volume in a folder too, but that goes away together with the engine, and whoever mirrors the folder above it loses the copy of everything in it. For `robocopy /MIR` such a folder was a link: it copied nothing and ended with 0. And git could not find its own files there (*tried*, all of it with a trial program). A letter has nothing above it. *The price:* the letter can belong to something else later, such as a USB stick.
- **A drive of the network,** so that Windows and its programs know that it is far away (`WinFsp.Net`). It has a second name, `\\filebridge\NAS`, for programs that do not see the letter. If somebody has a share with this name already, such as another user of the computer, the number of the volume comes behind it. Dots and spaces at the end of the name are left out, because Windows takes them away from a path and finds nothing then (*tried*). A volume whose name Windows cannot have there always gets its number too: `a:b` would be `a-b`, and if another volume has that name, the one that comes first after a restart would have the place of the other one. A script that mirrors it would delete its copy (*tried*).
- **The error of a list is one of the open.** When a program opens a folder to read it, the front takes the list and gives out the names from that. If something is certainly missing in it, the open is an error too, as on macOS, because many programs do not look at an error at the end. So a list never changes in its middle, and never ends early because the server or the engine is gone.
- **Names.** What Windows cannot have in a name is shown as rclone and the rest of filebridge write it on a disk, such as `a：b` for `a:b`, and leads back to the same file (`rcl.NameToDisk`). That is about one name: as a path, `a:b` would be the b on a drive `a:`. For Windows, `a.txt` and `A.TXT` are one file. If a server has both, the one whose bytes come first keeps its name, and the other one is shown as `a (2).txt`. Otherwise a program would open the wrong one. One of more than 255 letters is cut, and gets a number too. filebridge itself finds the right file for such a name (`volume.Finder`), and its lists show it as programs see it. Only the list of the server can say that, so a copy from the drive is an error while the server does not answer, and does not wait for it as one from the connection does. The front compares names with the table of Windows and not with that of Unicode, for which `ı` is an `I`. It also says how a name is really written, or a program that asks for the path of an open file gets it in capital letters, as git did (*tried*). If a name has got past all that, it is certainly missing, so its folder has an error and no list. While something is missing in the list of a folder, a name that only differs in case from one in it can be the missing one. So the core is asked for exactly this name first.
- **Versions.** If a file has changed since the list, the open looks once more and gets the new one. A program that has it open hears an error at its next read, and never gets bytes of the new one. Windows keeps nothing of a file, because it only does that for file systems of which it may remember size and time for ever. But all that have one path open have one file for the driver, and share two things as long as one of them has it open (*tried*):
  - *Its size and time.* A program that copied the new version got the size of the old one, from another program that still had that open: `robocopy` made a file of 1,000 bytes out of one of 9,000, and said that all is well. So the driver may keep neither, not even for a second (`remembered`).
  - *Its memory,* if a program maps the file, also for some time after it has given that back. Whoever mapped the new version found the old content, without an error. So before a new version is opened, the front tells the driver that the file has changed, and that gives back what nobody uses any more. If a program still has the old version open or in its memory, the new one cannot be opened: "The process cannot access the file because it is being used by another process." Nobody can see whether it is in its memory or only open.

  *The price:* each read and each look at an open file is a question to the engine, which was still 2 GiB in 2 to 3.4 seconds (*tried*, with a server in memory).
- **Where programs can only read, nobody can change anything.** The driver refuses only new files. Without an answer of the front, a deletion had no error, and the file stayed (*tried*). So the front refuses every change, and also each open with the right to write or to delete: a program that writes into its memory of a file would hear nothing later. A program that asks for every right that it can get (`MAXIMUM_ALLOWED`) gets those to read: it can open the file, and its memory of that cannot be changed (*tried*).
- **Rights.** Only this user may do anything, also through the second name and past the letter (*tried*). An administrator whose program uses the right for backups can read there as well, as he can read every file on a disk of this computer (*tried*). Another user hears "Access is denied" for every name, also for one that is not there, or he could find out which files a server has (*tried*). Files cannot be started. Folders belong to nobody, for the reason in section 5, and git refuses them until the user names them in `safe.directory` (*tried*).
- **Waiting.** What the driver has given to the front, it cannot take back (*read*, `FSP_IOQ_PROCESS_NO_CANCEL`). So nothing ends a program that waits, and each call has an answer after 45 seconds at the latest; mostly the core gives up after 30. 64 calls can wait at the same time. A call for which no thread is free ends after a minute.
- **Unmount** says which programs have something open or in their memory, because the driver tells the front who asks. With `force` they get an error for it. Windows keeps the memory of a file for long after the end of the program that has had it there, as `findstr`, `fc`, `certutil` and Python do (*tried*). So the driver is told to give that back when the last program closes the file, and a program that has ended does not count any more. One that lives and has closed the file before it gave the memory back still counts, sometimes for longer than it uses it. Not seen is one that has got an open file from a program that has ended since.
- **After a kill** a program that waits gets an error at once, and mostly there is nothing to clean up. WinFsp makes the letter first, and ties it to the process of the engine right after that (*read*, `src/dll/mount.c`). An engine that was killed in between has left a letter with nothing behind it (*tried*, once in 40 kills during a mount), and that would stay until the user signs out. For every program it is a path that does not exist, and never an empty drive.
- **The engine never asks its own drive,** as in section 6, and here that is worse: an engine that was killed while it waited for itself had not ended after 30 seconds, and its drive was still there, with nobody behind it (*tried*). Nothing like `abort` on Linux is known. See "The engine and its own drives". If it asks all the same, the front answers its process at once with "Access is denied", and the log has an error. Most tests are one process with the drive that they use, so if one of them crashes, that process can stay until the computer is thrown away.

| What happened | What programs print |
|---|---|
| the server cannot be reached | The network location cannot be reached |
| it does not answer | The semaphore timeout period has expired |
| a wrong password, a closed store, no right | Access is denied |
| the file has changed while it was open | The volume for a file has been externally altered so that the opened file is no longer valid |
| something should be changed where programs can only read | The media is write protected |
| a program that has it open does not allow it, a transfer works with it, or somebody else has changed the file that is to be deleted or replaced | The process cannot access the file because it is being used by another process |
| this computer has no room for what waits to be sent | There is not enough space on the disk |
| what is behind a link, or a name of filebridge | Access is denied |
| the engine was killed | The system cannot find the path specified |
| everything else, also a list with a gap | The request could not be performed because of an I/O device error |

`dir` does not print the first of these: it says "File Not Found" and ends with 1 (*tried*).

**The tests** in `front_windows_test.go` mount the real core over a server in memory, and need WinFsp 2.2: without it they are skipped, or fail if `FRONT_TEST_NEEDS_WINFSP` is set. In the CI they are the part `drives`, on a computer of their own. They use `dir`, `type`, `copy`, `robocopy`, PowerShell, git and Python. They let the server go, make an engine stand still, kill one while somebody lists its folders, at twelve moments, and try the drive as another user.

`internal/acceptance/drives_windows_test.go` does the same with the whole program and the SSH server of the tests: the way from a Windows without WinFsp to a drive; the usual programs; a server that is slow, silent, away or without its disk; an engine that is killed again and again while `robocopy /MIR` runs; encrypted folders, an alias and a `combine` at the same time; a wrong password; 50,000 names; names that Windows cannot have; every way to a drive that the engine could take by mistake; and what happens to a letter. After each of them, the log of the engine must not say that it has asked its own drive. What does not need Windows is in `letters_test.go` of `internal/volume` and `internal/engine`, with a front in memory.

*Programs that save* (in the CI the part `drives-saving`, on one more computer): `TestSavingOnADrive` runs each of the programs above on the drive and on a disk, and compares what they say, their exit codes, the files and the times, also at the server and for an encrypted folder. `TestSavingOnADriveIsLikeADisk` does random things on both, with the same errors. In the other ones of `TestSavingOn…`, engines are killed and ended while programs save, two computers change the same files, a mirror and git go on while the server comes and goes, the drive goes by force, a session ends, and the disk of this computer is full. In `internal/volume/winfspfront`, `TestWritingModel` does random things with the driver in memory, `TestWholeWritingModel` lets programs save on two drives while the server is slow, silent or cut, programs are killed, somebody else saves and a drive goes, and each rule above has a test of its own.

### Programs that save (`internal/volume/winfspfront/{programs,write}.go`)

The rules are those of section 11, and the core and the queue are the same. Windows says more than macOS: which program opens a file, each open and each last close. What it does not say is an error of a close: `CloseHandle` is always fine. The two files know nothing of Windows itself, so their rules are tried on every system, with a driver in memory that asks what the real one asks (`driver_test.go`).

**What the driver asks** (*tried*, with `front.heard`, which writes down every call: `copy`, `move`, `ren`, `del`, `rmdir /s`, `echo >>`, `xcopy`, `robocopy /MIR`, PowerShell, .NET, `Shell.Application` as the Explorer uses it, Python, git, `tar`, 7-Zip, SQLite and `ReplaceFile`; *read*, `src/sys` and `src/dll/fsop.c` of WinFsp 2.2):

| What happens | What comes | So |
|---|---|---|
| a file that is there is opened to be emptied (`CREATE_ALWAYS`) | an open, and then a call of its own to empty it. In between, the driver looks whether another program has locked the file | the open fetches nothing and empties nothing |
| a file is opened to be changed | an open that can wait for as long as it wants, but as long as it does, nobody can give anything on the drive another name, and behind whoever wants to, everybody waits who opens something | all of the file is fetched, as on Linux, but the open waits only ten seconds for that. After that the content comes behind the program, and its first write waits for it, up to 45 seconds. A program that can only write, and not read, gets the file after 0.3 seconds: `copy` opens every file like that before it replaces it, and closes it again |
| a write | each one by itself, at once and in order, because Windows keeps nothing of these files | its error is one of the write |
| the size is set before the content comes, as `copy` does it | the size, or only a wish for so much room | if the spool has less room, that is an error, before the program has copied most of it |
| the last handle is closed | `Cleanup`, for which the program waits. Nobody hears an error of it. If the program has set all times and attributes, the driver leaves it out, unless the volume asks for it each time | everything is brought to the disk here, as at a close on Linux. If that fails, the version is `incomplete`, and the list says why |
| nobody has the file in his memory any more | `Close`, a moment later or much later | only now a version is whole |
| `DeleteFile` | an open for that, `SetDelete`, and a `Cleanup` that says that the file is to go | the deletion happens at `SetDelete`, whose error the program hears |
| `del` | an open that wants the file to go at its close, whatever happens. Only if that is an error, the way above | the deletion happens at the open, unless another program has said that nobody may delete the file. The program goes on with a file without a name |
| a rename | one call, also over a file | its error reaches the program |
| `FlushFileBuffers` | one for a file, or one without a file for all of the drive | it is no error only if everything that was written there is on the disk |
| an access list | only `ReplaceFile`, `icacls` and `robocopy /COPYALL` set one | see "Rights and attributes" |

**When is a version whole?** When Windows has let go of every open file with which somebody has written.
- *A program that was killed* has its files closed by Windows, and that looks like a close of its own. But Windows knows the number with which a program ends before it closes what it had open, and says that it has ended only after that (*tried*, `TestHowProgramsEnd`: `taskkill`, `TerminateProcess`, a crash, `ExitProcess` with 0 and with 3). So the front has a handle to each program from its open on, and asks at the `Cleanup`: if the program is just ending, and has not said so itself, what it has written is `interrupted`, by the rules of Linux, also if that is a new file into which it has written nothing yet: not if it has only added something to what was there, and not if another program goes on with the file or begins anew.
- *A program that ends with 0* has not always said that it is done. All programs of a job end like that if the job goes away. Node.js puts each program that it starts into one, and so does the `python.exe` of a virtual environment, which only starts the real one: after `taskkill` for that, half a file was whole (*tried*, `TestProgramsThatAreEndedWithZero`). So the front looks into the memory of such a program, where Windows notes that it ends itself (`wasEnded`). Microsoft does not describe that place. If the front may not look there, the program counts as one that is done.
- *A program that ends with an error by itself,* and has not closed its file, looks the same. A version too many in the list costs a click, and half a file costs the good one.
- *What stays unknown:* who has got a file from another program. With `make > log`, `cmd` has the file open, and `make` writes. If `make` is killed, `cmd` closes the file as if all was well, and what is there counts as whole. If two programs have changed one file in their memory and one of them is killed, Windows does not say whose change it sends: what the other one closes counts as whole. And if a program goes on to change its memory of a closed file that another one had in his memory before, that comes some minutes later, as a version of its own, also if the program was killed.
- *A program can close a file and go on to change it in its memory.* Windows sends these changes only when the memory is given back, and even then only some minutes later. Nobody hears an error of that. So the front asks for them (`givesBack`, a call that WinFsp has for files that have changed): 0.1 seconds after the close, and then once a second until Windows has let go of the file. Until then there is no whole version (*tried*, `TestMemoryThatOutlivesTheFile`). If the program is killed in that time, its version is `interrupted`. Windows sends such a change through whichever open file it likes, also through one of a program that can only read. The front looks for one with which somebody writes. If somebody else has the file in his memory too, Windows can let go of the file for this program first, and send its change after that. So the front asks for it, and there is no whole version until nothing has come for half a second (`waitsForMemory`, `TestKilledWhileAFileIsInItsMemory`).

**What a deletion says.** On a disk, a file goes when its last handle is closed, and nobody hears whether that has worked. So here it goes earlier, see the table. The differences for programs (`TestDelete`, `TestNewFileThatGoes`):
- *The name is free at once* for the core, and for Windows as soon as the program that has deleted the file has closed it. Until then, a new file with this name is "Access is denied", as on a disk. Windows says only that it has let go of the last handle, and gives the name free a moment after that. So whoever makes a new file in this moment waits for up to 0.1 seconds.
- *A program can take a deletion back* until it closes the file. Compilers do that: they mark a new file as deleted, so that it goes if they crash. So a file that a program has just made goes at its close. It is only on this computer then, and no server can refuse that. For all others, "take it back" is an error.
- *A file that is emptied and goes at its close,* as a temporary one with a name that is taken: the old one goes at the open, and the new one at its close (`TestTemporaryFileWithANameThatIsTaken`).
- *While a close waits for the disk here,* Windows still counts its program. If that lets nobody delete the file, an open that wants the file to go is an error, and so the front deletes nothing (`TestDeletionDuringAClose`).
- *What nobody hears:* a new file that is to go at its close, and that was sent meanwhile because somebody has pressed "Send now". A folder that was opened with the wish to go. The log says it if they stay.

**Renames.** The driver knows each open file by its path, so the front gives each of them its new one. The rest is the rename of the core. With open files in it, a folder gets no other name, as on a disk: the driver says that by itself. WinFsp can delete and replace files that others have open, if they allow it, as NTFS does since Windows 10 (`SupportsPosixUnlinkRename`), and they go on with the old content. *While one rename waits for the server,* everybody waits who opens something on the same drive, for up to 30 seconds. That is a lock of the driver.

**Names.** A name that differs only in case from one at the server means that one, also if the program believes that it makes a new file: `Report.TXT` replaces `report.txt`, and keeps its spelling. To give a file only another spelling works. A name that only the front has made (`a (2).txt`, one that was cut) leads to its file, and `a：b` is written as `a:b` (`rcl.NameFromDisk`). A dot or a space at the end is one that a program means (`\\?\S:\a.`), and gets to the server too. Streams beside a file (`a.txt:Zone.Identifier`) are "The filename, directory name, or volume label syntax is incorrect", and programs that copy leave them out.

**What stays on this computer** (`IsKept`): the lock files of section 11, and `Thumbs.db`, `ehthumbs.db` and `desktop.ini`, in any spelling. The Explorer writes them for itself into folders that it shows: small pictures, and how a folder looks. The second one works only together with attributes that no server has. No program uses one of these names on the way to a real one. One that is at the server already is shown as it is.

**Rights and attributes.**
- No program sees who can use a file at the server, so none can give these rights to the file that it puts in the place of another one, as editors do it on Linux. Without more, a letter that only its owner could read there would be open to everybody after it was saved here. So a file that programs have made here gets the rights of the one whose place it takes, also if that has been renamed or deleted up to 15 seconds before, as Word does it (`rightsFor`; Windows does the same with other things, and calls it tunneling). *A gap:* until the new file has its last name, it has the rights of every new file there. That is so if a program needs more than two seconds from the first close to the rename.
- Read-only, hidden and the like, the time of the creation and that of the last read are accepted and stay as they are. With an error, every copy would end with one.
- An access list is only accepted if it says what is so already, as when `ReplaceFile` gives the new file the list of the old one. Every other one is "The request is not supported": nobody shall believe that something is private at the server because of a list that only Windows knows. With that error, `robocopy /COPYALL` leaves a folder empty that it has just made, and ends with 0. In a folder that is there, the files come whole, and it ends with 8 (*tried*, `TestWhatADriveDoesNotKeep`). So the README names it.

**The spool on Windows.** It was never used there before. Six things were wrong, and each of them is tried on a real disk now (`TestTimesAndDeletionsOnTheRealDisk`):
- A file that is open could not be deleted. So nothing that was sent went away, and all of it counted until the next start: after 10 GiB, nobody could have saved anything any more.
- A scanner or a backup can have a file open so that nobody can delete it (*tried*). It counted until the next start, and now it is tried again with the next ones that go (`TestFileThatSomebodyHasOpen`).
- Nobody asked the disk how much room it has, and "the disk is full" was an error like every other one. So 1 GiB did not stay free, and programs heard of a broken device.
- Go reads no time after 2262 from a disk of Windows, and takes it for one of the 19th century. So a later one becomes the last one that it can read.
- The spool can be a link to a folder on a larger disk. The link got the access list, and not the folder, so the engine did not start with such a one (`TestCloseBehindALinkOnWindows`).
- Nobody could say which programs still run. So all of those that had ever saved something counted, see "What was forgotten" in section 11 (`isRunning`).

**An unmount with force** and the end of the engine give programs two seconds to end what they write, because a close after that says nothing of an error. Whatever is new is refused meanwhile, and Windows is asked for what programs have changed in their memory. After that, what programs have closed is whole, and the rest is `interrupted`, also what they have closed and still have in their memory: programs in Java do that, and their file can have nothing but zeros then (*tried*, `TestUnmountWhileAFileIsInTheMemory`). When the user signs out or turns the computer off, Windows asks the engine and waits for up to five seconds (`cmd/filebridge/session_windows.go`), so it is the same (*tried*, `TestSavingOnADriveAtTheEndOfASession`, with the messages that Windows sends then, and without a person who signs out).

**A crash of the engine.** The driver takes the drive away at once. A program that writes after that gets an error, and one that only closes its file hears nothing. What it had written is in the list, `interrupted`, with all of its content, because each write was in the spool before its answer. The good version is still at the server. On Linux such a program hears an error of its close, and on a Mac a second process sees to that. Here nobody can say it.

*What stays:* what a program has changed in its memory of a file and not sent with `FlushViewOfFile`, if the engine crashes before Windows was asked for it.

### The letter

`Lettered` is a front whose places are drives (`internal/volume/letters.go`, which asks the system nothing, so its tests run everywhere). Nothing is made, opened or closed on a disk for such a volume.

- **The place is a drive,** written as `S:`. Everything else is refused, with the reason: "… is not the letter of a drive, such as S:. On Windows, filebridge shows a server only as a drive: a folder would go away together with the engine, and a program that mirrors the folder above it would delete its copy of everything in it."
- **Without a choice** it is the last free letter, from `Z:` to `D:`. Windows gives the first free one to a disk or a stick, and Microsoft tells programs to begin at the other end (*read*). Free means: no drive has it, no other volume has it, also none that is off, Windows keeps it for nothing, and no place of the engine is there, such as a key file on a stick that is not connected.
- **What Windows keeps a letter for.** *A shared folder* that it connects again when the user signs in (`HKCU\Network`), also if its server is away now: refused, because Windows could give the letter back at any moment. *A disk that was connected before* (`HKLM\SYSTEM\MountedDevices`): nobody gets such a letter unless he asks for it, because most people have a few of them, and only an administrator can take one away. Then the volume has a warning: if the disk comes back, the server hides it, because a drive of this user goes before one of the whole computer (*read*).
- **It keeps its letter,** and the letter stays in the list while the volume is off. If something else has it when the volume is mounted, also at the start of the engine, the volume is `off` with that reason and a warning of the engine: "“NAS” did not come back as the drive S:. S: is a disk of this computer. Choose another letter." It never gets another one by itself: a script that knows the letter would do its work with the wrong drive.
- **The session.** Windows has the letters apart for each session, also those of one user with and without the rights of an administrator (*read*). So another user can have the same letter (*tried*), and a program that was started as an administrator sees none of ours: it uses `\\filebridge\NAS`. If the engine itself runs like that, only such programs see the drive, and the volume has a warning.
- **A list from another computer.** A folder of Linux or a Mac means nothing here, and `S:` nothing there. So such a volume gets the usual place of this system with its first mount, and keeps it.

### The engine and its own drives

A path of this computer is followed link by link before the system is asked for the next step, as in section 6, but as Windows does it (`drives.enter`): `.` and `..` go before any link is looked at, and it always begins at a drive or a shared folder. At one of these beginnings, the path is at a volume or not, and nobody asks the disk for that:

- `S:\docs`, in any case, with slashes of both kinds, and with `\\?\` or `\\.\` in front;
- `\\filebridge\NAS\docs`, also as `\\?\UNC\…` and as a path of the kernel with that in it;
- a drive that stands for one of these: after `subst T: S:\docs` or `subst T: \\filebridge\NAS`, or one with the same volume behind it. `QueryDosDevice` says that, and asks nobody. `net use T: \\filebridge\NAS` ends with the error 64 (*tried*), but a path of that kind would be known too;
- a link, a junction or a short name on the way, which can lead to any of these. Windows makes no junction to a drive of the network (*tried*).

Then all rules of section 6 hold: a copy is one of its connection, everything that would change something is refused, and nothing is built there. Two things are different:

- **rclone looks at a drive as soon as it opens it,** because each one is a connection of its own there, see `rcl.Runtime.OnDrive`. So `ownFiles` finds out the names on a drive without opening it.
- **The list of the drives** comes from `GetLogicalDrives` and shows ours as what they are, "shows NAS", without a look at them.

A link to the drive on a disk that is shared and connected again (`net use W: \\localhost\C$`) is found too (*tried*). *What is left:* a program that the engine starts could ask a drive, but none does.

### Installing WinFsp

The engine looks for WinFsp in the registry each time somebody asks whether volumes can be shown, and loads its library from there. So nobody has to start it again after the installation (*tried*, with an engine that ran before, during and after it). A version before 2.2 is refused, and its library is given back at once: otherwise the engine would hold the file, and the installer of the new version would need a restart. filebridge downloads and installs nothing.

### Sleep, signing out, other engines

- **Sleep.** Nothing has to be prevented before it, because Windows does not wait for programs. Afterwards two clocks say for how long the computer has slept, as on a Mac. After more than 30 seconds, all calls that wait end with "cannot be reached", and each backend is opened anew. No sleep was tried: no computer of the CI can do that.
- **The end of the engine.** Ctrl+C, Ctrl+Break, `engine stop` and the end of its window end it in good order: Windows tells Go of the last one, and waits for five seconds (*read*). When the user signs out or turns the computer off, Windows asks the window that the engine has for that, and it ends in good order too, see "Programs that save".
- **After a crash** there is no `mounts.json`, because at most a letter is left, see "After a kill" above. The front recognizes it (`isDead`): what is behind the letter of an engine that lives has a name in the kernel, and that name goes with the engine. It looks for the name without asking anybody, and takes only such a letter away, at the start of the engine and before each mount (*tried*, `TestLetterThatWasLeftBehind`). The next engine brings back what was there.
- **A second engine of the same user** finds the letter taken: "S: is a drive that another engine of filebridge shows." Its volume with the same name gets a number behind the name on the network.
- **Another user** can have the same letter for a drive of his own engine, and gets "Access is denied" at `\\filebridge\NAS` (*tried*, but see "Rights" above for an administrator). If both volumes have one name, the second one has a number behind it on the network.

### What a person has to be told

1. WinFsp has to be installed once, by an administrator, from winfsp.dev. If that is forbidden, there is no drive.
2. The drive is only there while filebridge runs. A backup of the drive ends with an error then and deletes nothing, unless something else has got the letter. No disk ever gets `\\filebridge\NAS`, so that is the path for a script that mirrors. (Another user of the computer who has WinFsp too could show an empty share with this name while the engine is not there. Whoever does not trust the others there uses the letter.)
3. A program that was started as an administrator does not see the letter (*read*). `\\filebridge\NAS` is for that.
4. A search or a backup that goes through all drives reads the whole server. Those that leave out drives of the network leave this one out.
5. On Windows 10, most programs are said to be unable to open files with names such as `aux` or `con.txt`.

### What is open on Windows

1. **Windows 10 and 11 themselves,** and an ordinary user without the rights of an administrator, with the Explorer in front of him. Does the Explorer fetch every picture for its small images? A drive that is mounted while it runs should show up there, because WinFsp tells it (*read*, `src/dll/mount.c`).
2. **A drive after a real sign-in.** The engine can start by itself then, see section 10 of [engine.md](engine.md), and drives come back with the engine, but nobody has seen both together on Windows.
3. **A click into the window of the engine,** if it was started with `engine run`. While somebody selects text there, Windows lets a program wait that writes into the window (*read*). An engine that has something to say then could stand still, and the programs on its drives with it.
4. **Sleep.** Nobody has seen an engine wake up on Windows. In the sleep in which newer laptops stay connected, the clock that should stand still can go on.
5. **Scanners and the search.** Defender read nothing of a drive by itself: with its settings as they are here, neither a scan of the drive and of one folder, nor its watching while a list, a read and a copy went on, asked for a file (*tried*). Its settings on other computers can be different. Nobody has tried the search of Windows, which this Windows does not have, or another scanner.

*Read:* Cloud Files: [the overview](https://learn.microsoft.com/en-us/windows/win32/cfapi/build-a-cloud-file-sync-engine), [the registration](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/nf-cfapi-cfregistersyncroot), [what it asks](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/ne-cfapi-cf_callback_type), [whole folders](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/ne-cfapi-cf_operation_transfer_placeholders_flags), [who makes a folder fill](https://learn.microsoft.com/en-us/answers/questions/5644572/how-can-i-enable-my-software-to-trigger-cloud-filt). ProjFS: [how to switch it on](https://learn.microsoft.com/en-us/windows/win32/projfs/enabling-windows-projected-file-system), [its versions](https://learn.microsoft.com/en-us/windows/win32/api/projectedfslib/nf-projectedfslib-prjstartvirtualizing). [WinFsp](https://github.com/winfsp/winfsp): `License.txt`, `inc/winfsp`, `src/dll/mount.c`, `src/sys/ioq.c`, [its questions and answers](https://winfsp.dev/doc/Frequently-Asked-Questions/), [the hole](https://www.tenable.com/cve/CVE-2026-3006). Windows: [the letters of a session](https://learn.microsoft.com/en-us/windows/win32/fileio/defining-an-ms-dos-device-name), [what a program hears at its end](https://learn.microsoft.com/en-us/windows/console/handlerroutine), [the clock that stands still in sleep](https://learn.microsoft.com/en-us/windows/win32/api/realtimeapiset/nf-realtimeapiset-queryunbiasedinterrupttime). SMB: [other ports](https://learn.microsoft.com/en-us/windows-server/storage/file-server/smb-ports), [the end of NTLM](https://techcommunity.microsoft.com/blog/windows-itpro-blog/advancing-windows-security-disabling-ntlm-by-default/4489526). NFS: [its versions](https://learn.microsoft.com/en-us/windows-server/storage/nfs/nfs-overview), [`mount`](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/mount). WebDAV: [what Windows gives up](https://learn.microsoft.com/en-us/windows/whats-new/deprecated-features).

# At the end

## What was tried, and what was not

*Tried,* with programs outside of the repository, in a namespace of their own, on kernel 7.0:
- A core and a front of 500 lines over the SFTP backend and the SSH server of our tests, with streams as in section 3: 600 files open with 7 streams; 20 programs that read 4 MiB each at the same time, right, with 8 streams; a file that grew after the list; a frozen server: `kill -9` after 1 second, the first program after 30 seconds, the next two in 5 ms.
- For the kernel alone, with a file system in memory: which error a program sees at an open and at a read, also mapped; one retry after `ESTALE`, not two; numbers of files and folders; old and new version open at once; order of reads with and without `SyncRead`; opens while another program waits; signals of six kinds; an error at the end of a list, with `ls`, `find`, `cp`, `rsync`, `gio`, Python and a shell; names with `/` and with 300 bytes; `ls -l` of 20,000 names; files without a size, with `cat`, `cp`, `rsync`, `tar` and Python.
- Our own call of `fusermount3`; a closed folder below the mount; an unmount while a file is open, with and without `-z`; an engine that was killed; finding programs while a read waits.
- An engine that asks its own mount and is killed, or ends by itself: what stays, how the next one can see it, and what `abort` does; a program with one processor that opens a file of its own mount; `INT` and `TERM` for `cat`, Python, `rsync` and bash; two programs that look for one name; a folder above a mount that gets another name; a copy of the mounts in a container; mapped files; what 300,000 names cost, and how to get it back; the stops before sleep, with the engine stopped first.
- The rules of section 11, in front of the real kernel with a server in memory: shells and their children, LibreOffice, vim, Python, `rsync`, SQLite, two programs that append, and a second computer that saves between reading and saving.
- rclone's `http` backend with a server that ignores ranges; jumps over SFTP with rclone's reader and with a request of our own; connections that are lost before a list, before an open and in the middle of a file.
- The built program, whose engine was killed or ended in good order while others saved: LibreOffice, of which every document that it had saved was whole, and SQLite, of which every commit was in the copies from the list. nano, by hand.
- A disk that copies 100 MiB in a second, made slow for that, and one more line at the end of 3 GiB: `cat`, a new file and `rm` in the same folder, a second line, and a close, all of them at once, also killed. And the built program with a copy that comes late for every file, in pieces of 5 kB: the usual programs, random things compared with a disk, and engines that were killed while programs saved.
- The contracts as Go code and the tables as SQLite. The rules of `internal/changes` have a model with programs, a queue and crashes at random.

Everything of part 1 also has tests, see section 10.

*Not tried:* what root sees outside of a namespace; a real sleep of the computer, and the real logind; a real desktop with Nautilus, Dolphin or a search program; kernels before 7.0, on which a read may name its reason; the check for harmless signals with programs in a container; every service on the internet; our front on a real Mac, see section 12, and Windows. Of part 2: a real failure of the power (only a disk in memory that forgets), a disk that shares blocks, servers of other kinds than SFTP and FTP with the whole program, and how fast it is with a hard disk.

## What is open

1. **The place.** In the home folder, every backup of the home folder without an exception downloads the servers. `/run/user/<id>/filebridge/<name>`, with a link in `~/filebridge`, would prevent that, because these programs do not follow links. But file managers may not show it at their side, and it is gone after the session. A question for the owner, before the first release: a place is hard to change later.
2. **Times of S3 and of FTP in lists** are only those of the last upload, or of the minute or day, see "The time of a list" in section 3. Is that good enough for programs that sort by time, or does a program that asks for the details of one file need the exact one?
3. **A file that grows all the time,** such as a log: if it changes between each look and the open after it, a program gets "Stale file handle" each time. So does one that wants to add a line to it through the folder, because it could get half of two versions. Is it enough to compare only the beginning of its life, or should such a file be shown as weak?
4. **Baloo of KDE** and other programs that index the home folder: does the type keep them out?
5. *Settled:* **the CI** has a `/dev/fuse` that works. All tests of the front run there in a namespace, and once more as a normal user outside of one, with the `fusermount3` of the system.
6. **FTP servers without `MLST`:** a question about one file is a list of its whole folder there (*read*). A stream asks for `SIZE` and `MDTM` instead, on its own connection, as it asks for `MLST` where the server has that. A server that does not know these either, and a lens over FTP, still send the list for each new stream. In a large folder that can be too slow for music.
7. **Two crashes shortly after each other:** if a volume is the reason, the engine crashes after each start, and no transfer goes on either. Shall the volumes stay off after the second one, with a warning?
8. **Writing:** files that belong together, such as a database of SQLite and its journal, are `interrupted` and tried again one by one; lock files that a program makes with `O_EXCL` exist only on this computer until they are sent; how long a program that writes over NFS may pause. A file at the server that has just got another name, by itself or with its folder, has its old number for a second, and another one as soon as a program opens it to write (*tried*): vim says that the file was changed then, and does not save. When a version gets the name of a conflict, the folder has the file of somebody else at the old name only with its next list, some seconds later.
   - *A program that is killed while it writes into a mapped file* that it has closed already is not seen: the kernel names nobody at the `RELEASE`. So half of it can be sent, and the good file is in the trash.
   - *A setting* for the 10 GiB of the spool.
