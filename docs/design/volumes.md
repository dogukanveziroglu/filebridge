# A connection as a folder of this computer

This belongs to `engine.md`: sections 7 (lists), 8 (gates, trash, replacing), 9 (what a volume is) and 11 (risks). Part 1 is built, for Linux, and nothing of part 2. *Tried* means that a trial on Linux has shown it, with kernel 7.0, go-fuse 2.11.0 and `fusermount3` 3.18, and *read* that it is in the source or the documentation. What nobody has checked is called open.

Every program can then open, search and copy the files of a server, as if they were on this computer. The kernel asks, and the engine answers. A program that waits for the kernel can often not even be ended, so the first rule is about time.

**The rules:**
1. Nothing on this computer hangs because of a server. If a server is silent, every call has an answer after 30 seconds, and a program that is ended is gone at once. Section 8 names the cases in which the kernel does not allow that.
2. A folder that was read only in part is never shown as if it were whole. A program that mirrors a volume would delete its copy of the rest.
3. No program gets a file that is half old and half new, or shorter than it is, without an error.
4. One table of names, one gate for each server. A volume asks through the same functions as the queue, so every rule about names, passwords, links and places of the engine holds without being written again.
5. What a program has saved is not lost: it is at the server, or in a list of the engine that says why not. (Part 2.)

**In the first release:** reading, on Linux. **Not yet:** writing (part 2), macOS and Windows (section 12), a cache on the disk, files without a server.

*Rejected:* the cache of rclone (`vfs`). After a crash it sent a mix of two files, it replaced a file that somebody else had changed, and a program that waited could not be ended (*tried*). It also needs an `fs.Fs`, and an encrypted folder of filebridge will have none.

# Part 1: reading, on Linux

## 1. What a person sees

A connection has the button "Use as a folder…". The engine makes the folder `~/filebridge/NAS`, and every program finds the files of the server there. Files are fetched when a program reads them, and nothing of them stays on the disk. The folder can only be read so far, and says so. It can come back by itself whenever filebridge starts. If the server is away, programs get an error at once, the folder stays, and it works again as soon as the server is back. If the server wants something, such as a new password, the row of the connection says so. If the package `fuse3` is missing, the dialog says how to install it. "Unmount" takes the files away, and nobody can look into a folder that the engine has made until the next mount; if a program still uses it, the engine says which one. After a crash of the engine everything comes back with it.

## 2. The model

A **volume** is a connection, a folder in it (`path`), a name, a place on this computer, and `at_start`. It is what section 9 of `engine.md` calls a volume with the mode `online`. Several volumes can show the same connection.

| State | Meaning | Who changes it |
|---|---|---|
| `off` | nothing is mounted; `reason` says why, if it was not the user | the start value; `unmount`; a mount that has failed; another program that has unmounted it; an engine that ends in order |
| `starting` | it is being mounted | `mount`; the start of the engine |
| `on` | programs can use the folder, and something has answered since the mount or since the user has changed a connection | the front, when it is mounted. The server is not asked for that, so a volume can also be mounted while its server is away or the store is locked. Right after it, the engine asks for the folder of the volume once, by itself |
| `waiting` | it is mounted, but the gate of the server is shut; `reason` is that of the gate, with the challenge if there is one, or that the store is locked. Without a reason, that first question has no answer yet | the gate. This state is only looked up and never stored |
| `stopping` | it is going, until the table of mounts does not have it any more | `unmount` |

**In the database** is what the user has chosen, and one fact: `mounted` is 1 from before the mount until after the unmount. So after a crash, every row with 1 can have left a dead folder, and gets a new one. If the volume cannot come back then, for example without `fuse3`, the row stays at 1 for the next start, until the user turns the volume off. If only the disk with its place does not answer in time, as it can be right after a sign-in, the engine tries it again for about nine minutes, unless the user has done something with the volume meanwhile. Nothing about files is stored.

**The name** is for people and for the folder. It has 1 to 100 characters, no `/`, no control characters and no dot in front. If the user gives none, it is the last name of `path`, or the label of the connection, with a hyphen for each character that cannot be there. No other volume has the same one, also not in another case; a name that the engine chooses becomes `NAS 2` then.

**The place** is `~/filebridge/<name>` if the user names none. All of this is checked when the volume is made and before each mount, for at most three seconds, because the disk can be one that does not answer. The disks with the places of other volumes that are off are asked before that, all at the same time and for at most three seconds too, and one that has not answered is left alone for 30 seconds: it keeps no volume on another disk from being mounted (*tried*).
- It is an absolute path. Links on the way to it are followed, and the path without links is stored, so that it can be compared with the table of mounts.
- It belongs to nobody else: not a place of the engine, not in one, not in or above the place of another volume.
- If it does not exist, the folder above it must, and the engine makes it when the volume is made. `~/filebridge` is made too, with the mode 0700, and stays. If a file has this name, the error says so: whoever has put the program into the home folder has one.
- If it exists, it is an empty folder of this user. Otherwise the files in it would be hidden: `bad_request`, "There are files in … already, which are on this computer and not at the server. Choose an empty folder."

**The folder below the mount.** One that the engine has made stays as long as the volume exists, empty and with the mode 0 whenever nothing is mounted there. A program that knows the path, such as a backup, a player or a `cp`, then gets "Permission denied" while the volume is off (*tried*). If it could write there, it would believe that the files are at the server, and they would be in the way of the next mount. If it could only look, it would find an empty folder, and `rsync -a --delete` would delete its copies without an error (*tried* with 0500). The folder has 0300 only from right before a mount, because `fusermount3` goes into it and asks for the right to write (*read*), until right after it: the engine has a handle for it before, which needs no right to read, and sets the mode through that (*tried*, also as a normal user). So nobody can list it in between. But a name in it is "No such file or directory" for these few milliseconds, and a mirror that knows the names from the mount before would delete its copies of them (*tried*, with a mount right after each unmount). So the folder stays closed for half a second after an unmount: whoever goes through it meets that error first, and one is enough for `rsync` to delete nothing. To see whether it is empty, the engine opens it for a moment with 0400. What a crash has left open is closed by the next start. When the volume is removed or gets another place, the folder goes with `rmdir`, which never takes a file along. If its disk does not answer, it stays there, and nobody has to keep the volume because of that. A folder that existed before is not changed and stays, so it is an empty folder while the volume is off. For root the closed one is that too, because the mode says nothing to root: a mirror has to look first whether something is mounted there.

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

- **Links are shown as what they lead to, and never as links.** The target of a link comes from the server. Shown as a link, it would lead to a file of *this* computer, such as a key of the user, and a program that copies "the server" would take it along.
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
| the space | 1 minute |
| what the kernel remembers of names and attributes | 1 second; nothing about missing names |
| content | in the engine only what the streams keep, see below. The kernel keeps what it has room for |

- Everybody who asks for the same folder at the same time gets the same list.
- A list goes on when nobody waits for it any more, for up to two and a half minutes (`Unhurried`). So a folder that needs a minute gives an error once, and is there at the next try.
- All volumes together remember at most 200,000 names, and the oldest lists go first. The list that was used last stays, whatever its size, and so do those of all folders above and below it: otherwise each look at a name in a larger folder would fetch all of it again, because the way to the name goes through the lists above it (*tried*: with 210,000 names each look took seconds). A look must be cheap: for one `ls -l` of a large folder, the kernel asks for each name up to four times (*tried*).
- All lists are forgotten when a connection has changed, except for the names, which only show later that something has gone. What is asked before that and answered after it is for the programs that wait for it, and not for the new lists. What is silent at another connection stays so. After sleep they are forgotten too, because the clock that says how old they are has stood still. When the gate opens again, only the errors of folders are: lists end by themselves, and a dead folder of a healthy server stays silent, or every program would wait for it again.

### Versions

The version of a file is a text made of its size and time. The core promises: two nodes with one path and one version have the same content.
- It is **weak** if the time is unknown (plain WebDAV), or not older than 3 seconds, because many servers know only full seconds and somebody can save twice in one. A time of a full minute has to be more than a day old, and one of a full day more than two: many lists over FTP have nothing better, and in the time of a server that can be hours behind. It is also weak if the time is one that programs give all files of a package, whatever is in them: everything before March 1980, which has the beginning of 1970 (Nix) and the first days of a ZIP file, and 26 October 1985, 8:15 (npm). Then nothing of the content may be kept, also not for later, when the same version is not weak any more: pages from a mapping could have come from the moment in which nobody could tell.
- **Opening a file begins to read it,** if a place for a stream is free. For a file that is empty in the list, it waits for one: nobody reads such a file, so nobody would hear that it has a content by now. The core compares the file with the list before the program uses it. Even a file that fits in the first part is checked again after reading, which can cost an extra request. If the file changed, the answer is `changed`, and the core puts what the server has said into the place of that line. The kernel then looks and opens once more by itself, and the program notices nothing: `cat` showed the new end of a file that had grown right after the list (*tried*).
- What an open has found out about a file is shown for as long as the list says the same as before. Over FTP many lists have only minutes, and without this rule a file would be another one after each list. An answer that comes after a newer list counts only if that still says what the program was shown, or a file that was away for a moment would be missing in it. If only the size was another one, a newer list with the old size counts, because the old file can be back. If an open then finds out the same once more, it is a list that is always wrong, such as that of an FTP server for a link, and what was found out stays. If it was found out so soon after the file was saved that it is weak, an open that finds the same later ends that.
- **The time of a list.** S3 and many FTP servers say the time of a file only to those who ask for this file alone. Programs then see what the list has (`Entry.Listed`): when the store has got the object, or the minute of the last change, and for files that are older than half a year only the day. Without a time, `rsync -a` took each changed file of the same size for the one that it had (*tried*). This time makes a version like every other one, and an open compares it. For a store it says more than the time of the file, which the next upload can have too. *Not seen:* after an upload in parts, an object of S3 has the time at which that began (from the documentation of Amazon), so two of the same size that began in the same second are one version. A minute of a list stands for all times in it, but once an open has heard the exact time, the other streams of the same reader need that. If an FTP server lists in a time zone of its own, the first open of each file says `changed`, and the next one works.
- **A file that changes while it is open.** The reader keeps what the server has said about the file at its first open, which can be more than the list has, and every new stream compares the file with that. If it is another one, this read and all later ones fail with `changed`. A program that has the old version open never gets bytes of the new one (*tried*). The beginning of 1970 counts as a time here, also if a list takes it for "unknown". `chunker` and `compress` ask for each part of a file by its name, and only when somebody has read what is before it. So the stream looks at the file once more for each part, or a disk image could have the first half of the old file and the second one of the new file (*tried*). Over SFTP, where a program can write into the file that is open, the stream looks at it once more before it gives out the first part, and before the last bytes. That is one more round trip for a small file, and without it a copy could be a mix of both versions (*tried*).
- **A log into which somebody writes all the time** is another file at every look. With ten lines a second and 25 ms to the server, no program could open one (*tried*). So over SFTP, after an open has said `changed`, the file stays open for 2 seconds for the next open, which asks for just this version, or for that of a list that is newer. The open file is certainly the same one, also if another one has got its name since then; that is seen, and then the new one is opened. If it has only become longer, it is read to the end that the program was told. The same holds in the middle of a stream, but there the first part is read once more: if it is another one by now, the file was written anew, and the read is an error. *Rejected:* to take every longer file for the same one. A program would get the beginning of a new file as the whole one. A new stream still says `changed`, so a program that stops for more than 2 seconds in a growing log can get an error.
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
| read | 30 seconds in which the server says nothing: no answer to the request for the file, and no byte of it | "Input/output error" |
| each of them, in the line for a place | as long as others get the places of calls that had an answer; 30 seconds if nobody does | the same. Nothing was sent, so nothing is remembered as silent |
| space (`df`) | 2 seconds | the last known value, if the connection was not changed since |
| the folder of the volume itself | never asks | so `ls ~/filebridge` always works |

The first program that meets a frozen server waits 30 seconds. All after it get their error at once (*tried*, with a gate that shuts and does not try again: 30.0 s, and then 5 ms for `ls` and `cat` together), or after one second if a new try has just begun.

**What programs print:**

| What happened | Error | Text |
|---|---|---|
| `path_not_found` | `ENOENT` | No such file or directory |
| `not_a_folder` | `ENOTDIR` | Not a directory |
| `remote_denied`, `bad_request`; `remote_auth_failed`, `trust_required`, every `store_*` | `EACCES` | Permission denied |
| `remote_unreachable` | `EHOSTDOWN` | Host is down |
| `remote_timeout` | `ETIMEDOUT` | Connection timed out |
| `changed` | `ESTALE` | the kernel tries once more, then: Stale file handle |
| `ErrLeadsBack`; `ErrTooLarge` | `ELOOP`; `EFBIG` | Too many levels of symbolic links; File too large |
| `engine_stopping` | `ENOTCONN` | Transport endpoint is not connected |
| everything else | `EIO` | Input/output error |

This holds for look, list and open. *A read is always "Input/output error"*, because the kernel does not pass the reason on when it fills its cache (*tried*). That is one more reason to ask the server at the open. A program that has mapped a file into its memory is ended with "Bus error" (*tried*), as with every disk that fails.

**A program that is ended.** The kernel tells the front that a signal has come, and waits for the answer to the request. But the signal can also be harmless: a timer, a child that has ended, a new size of the window. If the front gives up then, the program gets "Input/output error" out of nothing (*tried*). So the front looks into `/proc/<thread>/status`: the program is ending if a signal is pending that it does not catch, ignore or block, and that does not only stop it or do nothing by default (`STOP`, `TSTP`, `TTIN`, `TTOU`, `CONT`, `CHLD`, `URG`, `WINCH`). Then the answer is `EINTR`. `INT`, `QUIT` and `TERM` also count if the program catches them, as soon as the call has waited for one second: Python, `rsync` and shells have a handler for them, which can only run when the call has returned (*tried*: 10 seconds with a limit of 10, and less than one with this rule). If not, the front looks again every 100 ms, because it is told only once. So a program was gone at once after `TERM`, `KILL` and `QUIT`, also if it had been stopped before, and one that was only stopped or had a timer read its file to the end (*tried*). The stream goes on for the next one who asks.

**What is left of a dead server:** goroutines of the engine, up to the 500 calls of a backend, and nothing in other programs.

## 5. The front

`internal/volume/fusefront`, with `github.com/hanwen/go-fuse/v2` 2.11.0 (BSD; the version that rclone's own module file names).

| Option | Why |
|---|---|
| type `fuse.sshfs`, source `filebridge:<name>` | GLib then calls it remote (*tried*), and file managers make no thumbnails, which would download every picture. `updatedb` leaves it out too (*read*, `/etc/updatedb.conf`). It is a small lie with a real use. A comma or a backslash in the name gets a backslash in front, as in go-fuse: `fusermount3` takes what follows a comma for an option, and a folder with the name `docs,allow_other` would be open to all users (*tried*) |
| `ro`, `nosuid`, `nodev`, `noexec`, `default_permissions` | the kernel refuses every change with "Read-only file system" without asking us. Without `noexec`, the loader of the system would start a program from there although no file has the right for that (*tried*) |
| no `allow_other`, and no setting for it | only this user can look in |
| `SyncRead` | reads of one file come one after the other. Otherwise 12 of 800 were out of order (*tried*), and each of them would be a jump. And the kernel tells us about a signal only for such reads (*tried*) |
| `FOPEN_KEEP_CACHE` for each open, except for a weak version: `FOPEN_DIRECT_IO` | without the first one, the kernel empties its cache at each open and waits for reads that are on their way: `kill -9` did nothing for 6 seconds (*tried*). With the second one nothing is kept. But the kernel then empties the cache at each open and at each mapping, and waits for the page that another program is just reading, for up to 30 seconds and also after `kill -9` (*tried*). So each look at a file with a weak version gives the kernel a file of its own, with the same number for programs, and that name counts only for this look |
| `DisableXAttrs`, `DisableSplice` | there are none; and splice only writes errors into the log (*tried*) |
| names and attributes for 1 second, missing names not at all | as in section 3 |
| no `READDIRPLUS` | with it, the kernel enters all names of a list. If another program waits for the answer about one of them, `ls` waits too, and `kill -9` does nothing (*tried*) |

- **The number of a file** (inode) is made from the id of the volume and `Node.File`, with SHA-256. For a file that is only read, `File` stands for the path and the version: a new version is a new file for the kernel, so the old one and the new one do not share a cache, and nothing has to be emptied (*tried*: the old handle went on reading the old bytes). A folder has the same number for ever, or a shell that stands in it could not say where it is (*tried*). A server cannot choose numbers, because it does not know the id.
- **A folder while the server is away.** After an error of a look, the kernel takes a folder out of its tree, and a program that stands in it could not say where it is, also when the server is back (*tried*). So if nobody can say whether a folder that the kernel knows is still there, the look is answered with what it was, but the kernel may not keep that. Then it asks for the attributes before a program can see, open or enter the folder (*read*, 4.18 to 7.0), and gets the error (*tried*, 7.0: `test`, `cd`, `ls`, `find`, `cp`, `tar`, `rsync`, `git`, Python). Only who asks for no more than the kernel remembers, as with `stat --cached=always`, still hears what the folder was. The error has to reach every program: a script that mirrors the volume often asks first whether its source is there, and with a yes it would delete its copies of all that it does not find. After a second the front looks once more, because a program that stands in the folder does not look at its path. If the folder is certainly gone, the look itself is the error.
- **What is shown:** files 0600 of this user, because `cp -r` and `rsync -a` give their copy the same rights, and nobody could change or delete one without the right to write. Folders belong to nobody (65534), with the group of this user and the mode 0750: git starts programs that the settings of a repository name, and refuses that only if its folder belongs to somebody else (*tried*). Copies belong to whoever makes them, but root also copies the owner of the folders. One link, and the time of the server for all three times. An unknown time is 1 January 1970: the current time would make every program believe that the file has changed. Nothing can be started from a volume, because no file has the right for that, and because of `noexec`.
- **`df`** shows what the server says. If it says nothing, 1 PiB, all of it free.
- **The mount** is our own call of `fusermount3`, about 60 lines, and go-fuse gets the open file as `/dev/fd/<n>` (*tried*). go-fuse's own call sends the text that says why it was refused to the standard error of the engine (*read*, `mount_linux.go`), and the user needs it. The open file must never reach another program that the engine starts (`MSG_CMSG_CLOEXEC`): that program would keep the mount alive after a crash, and everybody who touches the folder would hang. A mount has 10 seconds.
- **The first file.** Before anybody else uses the mount, the front opens a file in it that is only for this, polls it once and closes it. It answers the poll and the `FLUSH` of the close with `ENOSYS`, and the kernel never asks for either again. *The poll:* otherwise a Go program that serves a mount and opens a file in it can wait for itself, and nothing ends it: with one processor every time, with two or four now and then (*tried*; go-fuse does the same if it mounts by itself). *The close:* no signal ends a program that waits for this answer, not even `KILL`, and each program that ends closes its files; so with an engine that is stopped they all stay (*tried*). Part 2 needs the close of writers, and then only the files of readers can leave it out (`FOPEN_NOFLUSH`). The front asks all of this in a thread with a table of open files of its own, or an engine that is killed in that moment could not end.
- **Names that the kernel remembers** cost about 470 bytes each in go-fuse, and the kernel gives them back only when memory is short. With more than 200,000, the front tells it to forget files (`NotifyEntry`), the oldest first: 142 MiB became 51 in a second (*tried*). Only files, or a shell could lose the folder in which it stands; only in folders about which nobody has asked for a minute, and never inside a request, because the kernel locks the folder for that (*read*).
- **What can be missing** (`mount_unavailable`): `/dev/fuse`, or `fusermount3` in `PATH`, `/usr/bin` and `/bin`. Or the system refuses the place: the AppArmor profile of Ubuntu allows only the home folder, `/mnt`, `/media`, `/run/user/<id>` and `/tmp` (*read*). The text of `fusermount3` is passed on.
- *Programs that look for changes* (inotify) hear nothing of the server. A window has to be loaded again. The manual says so. A program that has a folder open, or stands in it, and asks only for its time gets a new one when somebody has looked at the folder by its path.

## 6. The life of a volume

**Start of the engine.** `CleanUp` comes after the database is open and before the queue begins: for each volume, the front looks at the place, or wherever the table of mounts has the number that the dead engine has left for this volume (see below), for at most three seconds. Also for one that was off: if the system was slow, its mount can have come after the engine had given it up. `statfs` says `ENOTCONN` for the mount of a dead engine (*tried*); then `fusermount3 -uz`, because `-u` says that it is busy if a program stands in it (*tried*). If the mount is alive, it belongs to another engine and stays; the volume is `off` with `in_use`. A dead one that the number finds elsewhere is taken away all the same. Nothing else in the table of mounts is ever touched, also not what somebody has mounted on top of a dead folder, or on a folder above it: the path leads there then, and says nothing about the dead one. What stays is a warning of the engine until it is away. `mount`, `unmount`, a removal and a new place try it once more, with the same number, and are an error if it still stays, or if nobody can read the table of mounts: the engine never says that a folder is unmounted if it does not know that. When the queue is there, in the background and independent of each other, all volumes with `mounted` or `at_start` are mounted. One that fails is `off` with its reason, and a warning of the engine.

**The engine never asks its own mounts.** If it ends while one of its threads waits there, only this engine could answer, so the thread, the mount, every program in it and the lock of the engine stay for ever, also after `kill -9` (*tried*). So every path of this computer, also one that is only looked at, is followed link by link, and compared with the places of the volumes before the system is asked for the next step (`Service.Behind`). At a place or below it:
- The page Files gets the list from the server, with the paths of this computer.
- A transfer is turned or refused, see below.
- Everything else is `bad_request`: a connection of the type `local` or a lens whose folder is there, and a key file of a connection. Some providers read their file before the connection is saved, so it is looked at before that too.

Four questions are left. The front asks for its first file, and answers that by itself. When rclone lists a folder of this computer, it looks at everything in it: at the folder of a volume, for which the front needs no server, and at what a link leads to. If that is in a volume, such a list can wait for its server, for 30 seconds at most. And if root has bound only a folder of a volume to another place (`mount --bind`), the engine does not know that this is one.

**An engine that cannot end** because of that is freed by the next one. The engine keeps its process and, for each front, the volume and the number of its FUSE connection (the second number of the device in the table of mounts) in the file `mounts.json` in the runtime folder, until that front has ended. If the next start finds the lock taken, and a thread of that process has `KILL` pending (`SigPnd` in `/proc/<pid>/task/<thread>/status`), it writes 1 into `/sys/fs/fuse/connections/<number>/abort` for each number for which somebody waits (`waiting` beside it), and tries the lock again for three seconds. The numbers are the same for the whole computer and are given again, also to mounts that this table does not show, such as the disk of a container. Then the old engine and all programs were gone at once (*tried*). An engine that lives has no such thread, so it is never touched.

**The engine knows its mounts by their number,** and not by their path. Right after a mount, the front reads the number of the device from the table of mounts. If somebody gives a folder above the place another name, the mount goes along (*tried*). So the place of a volume is wherever the table has this number, for `unmount`, for the end of the engine and for `Behind`. If that is not the place that was chosen, the volume has a warning. The table is read again for each of these questions, which asks no file system.

**End of the engine, in order:** refuse new requests; end the event streams; **take the volumes away; stop the transfers**; close the backends, the database and the store. Part 2 needs this order, because the last changes have to be written down while the queue still works. Taking away is `-uz` for all at once, 10 seconds at most, and `mounted` becomes 0. A program that has a file open gets an error for its next read. Nothing can be lost by that. The same happens at the end of the session, with the end of the user unit or the closing of the terminal.

**A killed engine.** Programs that wait get an error at once, and the folder says "Transport endpoint is not connected" (*tried*) until the service manager has started the engine again. A shell that stands in it has to go in again.

**`unmount`** calls `fusermount3 -u`. If something else is mounted on top of the volume or on a folder above it, that would hit another mount, so the answer is `in_use`, also with `force`. If it is busy, the answer is `in_use` with the programs, found by the links in `/proc/<pid>/cwd`, `root` and `fd` of this user, and by `maps`, because a program can map a file and close it (*tried*). If there is no such program, it is tried again for a second: a program that starts another one from a second thread has its files open twice, until the new one is itself (*tried*). That asks no file system, so it also works while the server is frozen (*tried*). With `force`, `-uz`: the folder is closed at once, and a program keeps what it has open until it closes it (*tried*).

**Somebody else unmounts it** (`umount`, "Eject"): the front looks every 5 seconds whether the table of mounts still has its number, because an unmount with `-z` does not end the front while a file is open (*tried*). The volume is `off`, "Another program has unmounted this folder.", and comes back only when the user wants it or, with `at_start`, with the next start.

**Files that are still open** after an unmount do not count: the volume is `off` as soon as the table does not have it any more. The old front goes on until the last program has closed its files, and the next mount gets a front of its own. Otherwise a container that was started with the home folder in it, and has a copy of the mount, would keep the volume from everything for days, and nobody could say who it is (*tried*).

**The computer goes to sleep.** Before that the kernel stops all programs, and gives up after 20 seconds if one of them waits for an engine that is stopped already (*read*, and *tried* with the same steps). The computer would stay awake, also with a healthy server. So the engine holds a delay lock of logind for sleep. When logind announces it, every call that waits, and every new one that needs the server, gets `remote_unreachable` at once, and then the lock is given back. A read of what a stream has in store needs no server and goes on. No gate is shut by that. Only a signal from the owner of the name `org.freedesktop.login1` counts: every program of every user can send one to the engine alone, and the bus delivers it (*tried*). After sleep, calls go through again: each backend is opened anew at its next use (`Runtime.Invalidate`), because its connection is mostly dead without saying so, and the gates that open by themselves are tried at once (`Awake`). The same if the announcement was a minute ago and the computer is still awake.

**The connection** is changed, signs in again, or gets a new server key: `Service.Changed` forgets the lists of all volumes, because one connection can be built on another, and the gate opens as for transfers. Running streams end as they are. They go on over a connection from before, so what comes there says nothing about a new password or a new server key and opens no gate; the same holds for every call and step that began before the change. Otherwise all programs would send a wrong password at the same time (*tried*). *Deleted:* `in_use` with `details.volumes` as long as a volume of it is not `off`, also with `force`; volumes that are off go with it, and one that the start of the engine has brought back in just that moment too. `POST /v1/volumes` and `mount` hold the lock `using` for this, as `transfers.Create` does. The deletion only tries it again and again: if it waited there, every new transfer would wait behind it, until the last mount is done. A connection on which another one is built has to be protected in the same way as soon as there are such connections.

**The folder at the server is gone:** the volume stays and is not empty but an error, "Input/output error". Most likely a disk is missing there, and a program that mirrors the volume would take "No such file or directory" for deleted, and delete its copies (*tried*). The disk can also go while such a program is in a folder below, or it is another one, to which a link in the volume leads: then the server says "not there" about everything behind the link. So this answer never goes to a program by itself, whatever was asked, also about a file. The engine looks for the folders above it, up to the one of the volume, until one is there, and then for the thing once more, because the disk can have come back in between (`topped` in `internal/volume`). If no folder is there, or one is a link that leads nowhere, or an answer is missing, the program gets that error. That holds until the front has ended, also after the volume was removed: a container can still have its copy of the mount. The price is two or more requests for each file that was really deleted since the last list.

**A copy of the home folder does not download the servers in it.** `ownFiles.check` asks `Behind` first, and refuses the place of a volume and what is below it, as it does for the places of the engine. So the planner skips the folder with the reason: "“NAS” is a server that filebridge shows here. Copy it from its connection." The closed folder of a volume that is off is skipped too: "This is the folder of “NAS”, which is not mounted. Mount it, or use its connection." Every other step there is refused with the same text, and so is moving or deleting a folder above it: nobody could delete a closed folder out of the trash. If the trash is emptied and a link in it leads into a volume, that link stays, and what is beside it goes.

**A transfer out of a volume or into it** never goes through the kernel. `transfers.Create` asks `Behind` for each path of this computer, before all other checks:
- *A source of a copy* that is in a volume becomes its place at the server. So `cp ~/filebridge/NAS/a.txt ~/` has the proof, the gates and the speed of a copy from the connection.
- *The folder of the volume itself* as such a source is `bad_request`: "This is all of “NAS”. Choose what you need in it." At the server it can be the root of the connection, which has no name, and then everything in it would be poured into the target, between the files that are there (*tried*).
- *Everything else* is `bad_request`: "This folder shows “NAS”, and can only be read. Choose the connection “NAS” instead." That is a target, and the source of a move, a rename or a deletion.

## 7. The API, the commands, the screens

| Route | Result |
|---|---|
| `GET /v1/volumes`, `GET /v1/volumes/{id}` | all, by name; one |
| `POST /v1/volumes` `{connection, path, name, place, read_only, at_start}` | 201, and it is `off`. 404 for an unknown connection; 422 `cannot_write` if `read_only` is not true, so that no client believes that it can write, and later nobody can write by surprise; 409 `exists` with the field `name` or `place`; 400 with the field `place` or `connection`, see section 2 |
| `PATCH /v1/volumes/{id}` `{name, place, at_start}` | 200; 409 `in_use` for name and place while it is not `off` |
| `DELETE /v1/volumes/{id}` | 204; 409 `in_use` while it is not `off` |
| `POST /v1/volumes/{id}/mount` | 200 when it is mounted, also if it was; 503 `mount_unavailable`, 400 or 409 as for `POST` |
| `POST /v1/volumes/{id}/unmount` `{force}` | 200, also if it was off; 409 `in_use` with `details.programs` |
| `GET /v1/engine` | new: `volumes`, with `problem` and `folder` |
| events | `volume`, `volume_removed`; at most four per second for one volume |

New in `details`: `missing` (`fuse3`, `/dev/fuse`), `programs` (`[{pid, name}]`), `volumes` (ids).

**Commands**

```
filebridge mount ID[:PATH] [FOLDER] [--name NAME] [--at-start]
  “NAS” is in /home/ada/filebridge/NAS. Programs can read there, but not write yet.
filebridge mounts [list]
  NAME   FROM         FOLDER                      STATE
  NAS    c_…:         /home/ada/filebridge/NAS    on, at each start
  work   c_…:docs     /home/ada/filebridge/work   waiting: the server does not answer
filebridge mounts rm NAME
filebridge unmount NAME|FOLDER [--force]
```

- `mount` makes the volume, or takes the one with the same connection, path and place, and mounts it. `--at-start=false` takes back what `--at-start` has chosen, and mounts it all the same; without the option, that stays as it is. Then it checks the connection, and lists the folder if that is not all of it, through the API: so a question about a server key or a wrong password is asked at the terminal, as by `ls`, and the gate knows of it before a program does. The server is asked whatever reason the engine has for a volume that waits, because that can be over. If the server has just refused the password, the engine does not send it once more, see section 4. If that fails, it says why, and that it is mounted all the same; exit code 1.
- *A mistake in the path.* If the server says that there is no such folder, or that it is a file, and this command has made the volume, it takes it away again and gives only the error. The same if the mount fails. Otherwise the volume would be in the way of the corrected command. One that was in the list before stays, because the disk of a server can be missing for a while; then the command says how to remove it.
- *A name that begins with a hyphen,* such as `-config` for the folder `.config`, has `--` in front of it in every command that is printed: `filebridge unmount -- -config`.
- `connections rm` names the folders that go off the list with the connection.
- `mounts` also says what helps, once for each server that somebody waits for: the command for a new password, or the question about a key.
- `unmount` keeps the volume in the list. If it is in use, it names the programs and ends with 1. It leaves its own folder before it asks the engine: a shell that stands in the volume starts it there, and it would name itself.
- *Texts:* "This computer cannot show servers as folders yet. Install the package fuse3, for example with: sudo apt install fuse3" / "This computer has no /dev/fuse. In a container, it has to be passed on." / "LibreOffice (4711) uses this folder. Close it, or use --force: then the folder is unmounted at once, and the program keeps the files that it has open. A terminal counts too, as long as it is in this folder." / If nobody is found: "Something uses this folder, and nobody can say what. Close the programs that have shown it. If that does not help, use --force."

**Screens,** all in `ui/src/screens/connections`:
1. *In the row of a connection:* "Use as a folder…". If it has volumes, a line for each: its folder, "On", "Waiting: the server does not answer" or "Off: …", and the buttons "Unmount" or "Mount", "Copy the path" and "Remove". A page in the browser cannot open a file manager. Folders whose connection is gone, for example with a lost key of the store, are above the list, so that somebody can remove them.
2. *The dialog:* "Which part?" with "Everything" or a folder to choose; "Name"; "Place", filled in; the box "Mount it whenever filebridge starts". Below: "Programs can open these files as if they were on this computer. They can only read so far. Nothing of them stays on this computer." And: "A backup or a search that goes through this folder downloads everything in it. If the folder is inside of one that you back up, leave it out there." The button: "Use as a folder".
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
| The store of the engine, through a lens on this computer | nobody can make a lens yet. Before that, `ownFiles` has to look through them |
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
	Number() uint32           // of its FUSE connection, for Abort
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
	Number  uint32 // of its FUSE connection, or 0. If a folder above it has another name by now, only this finds it.
}
// CleanUp takes away what a crash has left, before the queue begins, and returns what stays, by the id of the volume.
func CleanUp(ctx context.Context, db *state.DB, mounts string, front Front) (stays map[string]Leftover, err error)
// OpenOwn opens a folder that the engine has made. The path leads to that folder until done is called, whatever is mounted there meanwhile. A
// link is an error, and so is something that is mounted there already.
func OpenOwn(place string) (path string, done func(), err error)
// Open mounts in the background what was mounted at the crash, and what shall be there at each start.
func Open(ctx context.Context, cfg Config) (*Service, error)
func (s *Service) Close(ctx context.Context) error // takes everything away, and ends all reading
func (s *Service) Changed(connection string)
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
	Name    *string `json:"name"`
	Place   *string `json:"place"`
	AtStart *bool   `json:"at_start"`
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
	Problem *ErrorPayload `json:"problem"`
	Folder  string        `json:"folder"`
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
| the service, the engine, the API | `internal/volume/{service,mount,place,rows,dead,events}.go`, `internal/engine/{volumes,sleep,own}.go`, `internal/api/volumes.go` | a front in memory: every state, a crash between any two steps, each check of a place, `Behind`; sleep with a logind of the test |
| the screens | `ui/src/screens/connections`, `ui/src/fake/volumes.ts` | `volumes.test.tsx`, `ui/e2e/fake.volumes.spec.ts` |
| all together | | `internal/acceptance/volumes_test.go` with the built program and the usual programs of the system, and `ui/e2e/volumes.spec.ts` in a browser. `engine.md`, section 13, has the list |

**How the tests run.** `scripts/test.sh mounts`, or `go test -exec "$PWD/scripts/alone.sh unshare -Urm" ./internal/volume/fusefront`: in a user and mount namespace the tests may mount without root, and nothing is left when they end. `alone.sh` alone is not enough, because it gives its rights away. A test that cannot mount is skipped, and `scripts/test.sh` lists those that must have run (`need`). In the CI they also run without the namespace, with the package `fuse3`: only there `fusermount3` is a program with more rights, as for people. A test never mounts outside of its own temporary folder.

# Part 2: writing

Nothing of this is in the first release. It is here so that part 1 does not stand in its way, and so that somebody can attack it.

## 11. The rules for writing

### The spool and its changes

A **change** is a file that programs have written and that is not at the server yet. Its content is in the **spool**, a folder in the state folder, in files with a number as their name and the mode 0600. A row in the database says to which place it belongs. There is one change for each place at a server, also if two volumes show it: two programs on this computer share a file, as on every disk.

**A version that was closed is never written to again.** So a change has up to two files: its last **whole** version, and the next one, which is being written. The first write after a close begins a new file. It is a copy of the whole one, for which many disks need no room, or empty if the program has emptied the file. The older file goes when it was sent, or when the next one is whole and no upload reads it any more. Otherwise a crash, a full disk or the end of an upload could take away a version whose `close` had succeeded (*tried*, as a search through every order of these steps).

**A writer** is an open file that has written to the change, or has emptied it, since its own opening. The next version is whole when its last writer has gone. The end of one `close` does not say that: a shell that starts a child closes the file once for each of them, and half a file would have taken the place of a good one (*tried*). And an open file that has not written holds nothing back: LibreOffice keeps a document open for writing all day, also right after each save (*tried*).

A change remembers its **base**, the only version that may be replaced: size, time and, if the content was read, its hash; or "nothing". When a change begins, that is the version that this program has last read at this place in the volume, or has saved there itself. If it has done neither, or opens the file to append to it, it is what the server has at that moment. Otherwise the edit that somebody else has made between reading and saving would be replaced without a word (*tried*). In a rename over a file, the program that renames counts. A program is a process and its start, and `View.Open` gets it in this part; the core remembers the last 10,000 pairs of program and file. When the kernel tries once more after `changed`, that changes no base.

| State | Meaning | Next |
|---|---|---|
| `open` | a program has it open for writing, and has written nothing yet or is a writer | the last writer goes: `settling`. The last one goes without having written: the row goes too, and nothing is sent |
| `settling` | whole for less than 2 seconds. Editors save in several steps, and a rename or a new write in this time costs no upload | `queued` |
| `queued`, `sending` | a step of the queue | gone, or `failed` |
| `failed` | the server has refused it for good | the user: try again, save a copy, give it up |
| `incomplete` | a write has failed here, for example on a full disk | the same; it is never sent by itself, because a part would replace a good file |
| `interrupted` | the engine has ended while it had a writer | the same |
| `deleted` | it was deleted, or another file was renamed over it, before it was sent | put back; or gone after 7 days, and earlier if the spool needs the room, the oldest first |
| `kept` | a name that stays on this computer | gone when it is deleted, or with the volume |

**What programs see.** At the place of a change they find its newest content, also in `failed`. A version that is `incomplete`, `interrupted` or `deleted` has left its place, as a change of its own: programs see what is there without it, which is the whole version before it, the file of the server or nothing. A new change can begin there, and the old one is only in the list for the user. Otherwise the next program would go on with half a file. For such a change, the place is only where it was: no rename and no deletion alters that, and "try again" looks for the folder first and asks for another one if it is gone.

**Opening for writing.** 1. The gate must be open and the server is asked what is there, as in section 3. 2. One transaction writes the row with the base. 3. Without `O_TRUNC` the whole file is fetched into the spool. 4. Only then the program has its file. So no byte of a program is ever taken before the engine knows what it will replace. Fetching only parts comes later.

**Writing** goes into the spool, and the front does not let the kernel hold writes back, because errors would come too late. Before the first write of a new version, the database says that its file is being written; so after a crash nobody takes a half-written file for a whole one. If a write fails, the program gets that error, and this version is `incomplete`; the whole one before it is sent as before.
- *Appending:* what comes through a file that was opened with `O_APPEND` goes to the end of the file in the spool, whatever position the kernel names. Each mount has its own idea of the end, and two programs that append through two volumes would write over each other's lines (*tried*).
- *Emptying:* the front asks the kernel to send that together with the open (`CAP_ATOMIC_O_TRUNC`, which go-fuse leaves out). Otherwise nobody can say which open file has done it (*tried*). A new size for a path that is not open is an open, a write and a close in one.

**`close` and `fsync` mean: safe on this computer.** Both wait until the file is on the disk, and a close also writes down when it was. So whoever has seen no error has lost nothing: the version is sent, or it is in the list, which can say "closed at 18:04, nothing was written after that". That it is whole is written down a moment later, when the kernel lets go of the writer (`RELEASE`), because no program waits for that. A file that is still mapped after its close has a writer until then.

**The limit.** The spool has at most 10 GiB (a setting) and leaves 1 GiB of the disk free. After that a write is "No space left on device". What waits is never deleted to make room, only what is `deleted`.

**An encrypted folder** has its files in the spool as they are, without encryption, until they were sent. The question about writing there says so. *Open:* whether the spool is encrypted for such a connection.

### What a crash leaves

| The engine ends | The next one finds | and does |
|---|---|---|
| after the row, before the first write | a row without a version of its own | deletes it and what was fetched: no program has written anything |
| while there is a writer | a file that is being written, and perhaps a whole one | the first is `interrupted`, because it can be half-written; the whole one is sent |
| in every other state | the same state | goes on, or waits for the user |
| during the upload, or between it and its name | a row in `uploads`, as for every copy | the rules of the queue: discard, or finish by looking |
| after the file has its name, before the database knows | the same row | the look finds it; then one transaction ends the row and the version that it has sent, and no newer one |
| during a rename or a deletion | a row in `uploads`, as for every move | the look finds out; the places of the changes go along in the transaction that ends it |
| before the file in the spool is deleted | a file without a row | deletes it |
| *power failure* | the same, because each close waits for the disk | the same |

### Sending

A step of the queue sends the whole version of a change when 2 seconds have passed and nobody has begun to write the next one, at the same time as copies and by the same rules: `Upload` with proof, then `Commit` if the base was "nothing", else `TrashFolder` and `Replace` with `Old.Seen` = base. So the version before is in the trash, and nothing is overwritten. An outage shuts the gate and costs no attempt.
- *The source* is no path of "This computer", because `ownFiles` refuses the folders of the engine. It is a connection of its own for the spool, which no client can name and `ownFiles` allows only for this step.
- *Somebody writes while it is sent.* That goes into another file, so the copy is no mix, and what is `queued` or `sending` goes on. The number of the file is the **revision** of the change, and it is also in the row in `uploads`. So an upload ends only the version that it has sent. If the change has a newer one then, or somebody has it open, the row stays, and its base is our file as the server has shown it before it got its name; a look afterwards could already show the file of somebody else. The same holds for another change that was renamed to this place meanwhile. Without this, the last line was lost three times out of three (*tried*).
- *The folder can be another one.* After a restart of a server, a disk can be missing, and an empty folder is in its place. So a change remembers up to three other names that the last list of its folder had, without those that were deleted through the volume. If its base is not there, or is "nothing", it is only sent if one of these names still is, or if a new file had no others beside it. If not, it waits with `path_not_found`, and the user can say "send it all the same". The step never makes a folder.
- *A weak base* (only a size): the content at the server is compared with the hash of the base first. If there is no hash, because the program has emptied the file, the same size counts as the same file; the old one is in the trash anyway.
- *A program that never closes,* such as a database: nothing is sent, and the list says since when. "Send it now" sends a copy of the spool file.

**Conflicts.** `Replace` says `changed`, or `Commit` says that the name is taken: the change goes to `name (conflict 2026-12-26 18.04).ext`, as a new file, and the user is told. A second one in the same minute gets a number behind the time. If the program saves again under the old name, its base is what it has saved before. So it replaces the file of the conflict, and that of the other one stays. If the base was deleted by somebody, the change gets the name again, because it is newer.

**Times, versions and numbers.** A server can keep less exact times than a program has set. As long as the server has exactly what we have sent, the volume shows the time of the program and the same version. Otherwise editors say after each save that somebody else has changed the file. A change also keeps the `Node.File` of the file with which it has begun, while it is written, in a rename and after it was sent; a new one comes only with a version that we have not sent. Its `Version` is another one after each write, and a front that sees one that did not come from its own writes lets the kernel forget the content. If the number came from the version, two programs that append to one log would lose lines, and SQLite would stop with "attempt to write a readonly database" (*tried*).

**What stays on this computer** (`kept`): the lock files of office programs, `.~lock.*#` and `~$*`. They are shown in the volume, and those with content are named before a volume is removed. The price: colleagues do not see who has a document open. Each rename decides anew. From such a name to another one, the change is `settling`, with the base of its new place. From another name to such a one is `EXDEV`, and programs copy. So the list has only names that no program uses on the way to a real one: `rsync` first writes `_config.yml` as `._config.yml.XXXXXX`, and with `._*` in the list it was never sent (*tried*).

### Names

- **Which names are refused:** every name of section 3 that is not shown, with "Operation not permitted". A file manager then offers to delete for good, and that goes to our trash. If the server ignores case, a name that differs from an existing one only in case is "File exists".
- **Make a folder:** at once, with `MakeFolder`.
- **Delete.** A file at the server goes to the trash of the connection with one rename, by the queue, and the program waits for the answer, 30 seconds at most. If nobody knows how it has ended, the program gets an error, and the row stays as for every move. A change of the file, or one that the server has never seen, becomes `deleted`, and is an item of the same deletion; "put back" makes it a change again. Otherwise somebody who has moved 500 pictures into the volume, and deletes the folder by mistake, gets back only those that were sent. If it is just being sent, the copy is discarded. Only what is still `settling` or `kept` is gone at once, such as the temporary files of an editor. A file that is deleted while a program has it open loses its name, and what is written into it afterwards goes with the last close.
- **`rm -r`** deletes the files first, each into the trash beside it, and then the folder, in which this trash is. So `rmdir` is allowed if a complete list shows nothing but names of ours, and no change is open there. Then the folder goes to the trash of the one above, and the places of what is in it change in the same transaction. Putting a file back needs the folder first; the button for the whole hour does both.
- **Rename.** *A change that the server has never seen:* only its row changes. If a file has the new name, the base is the version of that one, by the rule above. If another change has it, the base of that one is taken over, and that one is `deleted`, or gone if it was still `settling`. This is how most editors save, and the temporary name never gets to the server (*tried*). *A file at the server:* `Move` by the queue; a change of it gets the new place in the same transaction. *A folder:* the same for all changes below it. *One that is being sent:* the rename waits for that, 30 seconds at most, then "Device or resource busy". *Over a file that exists:* "File exists" at first, because replacing in a move is not built. *Into another volume:* `EXDEV`, and programs copy and delete by themselves.
- **Times** can be set on a change; for a file at the server that is "Operation not supported" at first. Permissions and owners are accepted and do nothing, because `tar` and `cp -p` would fail otherwise. Links, devices and extended attributes are "Operation not supported".

**One transfer for each hour and volume,** with the operation `volume`: "In the folder NAS: 212 deleted, 3 sent". Otherwise `rm -r` would fill the list. Its deletions are one operation in the trash, so one button brings them back. It reserves nothing as a whole; each item reserves its place only from its beginning to its end, or a copy into the same folder would wait for an hour.

**Order with everybody else.** A rename, a deletion or a copy that is asked for elsewhere is `in_use` if a change that was not sent is at, below or above its place. A program that touches something with which a transfer works gets "Device or resource busy".

**The end.** *Unmount:* what waits is sent also without the folder. *The engine:* no new opens for writing, up to 5 seconds for programs to close, then the volumes go; what still has a writer is `interrupted`. *A volume or a connection with changes* cannot be deleted, also not with `force`: only the user gives a change up, one by one, with a question. What is `deleted` counts as what is in the trash of the connection.

**Which connections can be written to:** those for which `Replace` works. Object stores, `union`, `chunker` and `compress` stay read-only, with the reason.

**Tables:** `changes` with number, place, place without case, base, hash of the base, `File`, the numbers of its whole file and of the one that is being written, state, size, time, time of the last close, up to three other names of its folder, error, times. The place is unique among those that have not left it (a partial index over `state`). `uploads` gets the number of the file that it sends, `items` the kind of a step. `sent` has what the server still has from us: the place, size and time at the server, and the time of the program and `File`, for the last 10,000 files.

**The routes** for people: the list of what was not sent, with state and reason; try again, save a copy, give up, send now. The status bar says "2 files not sent yet".

**Later:** of the versions that we have sent ourselves within one hour, and that nobody else has touched, only the first stays in the trash.

## 12. What macOS and Windows need from the core

- **macOS** gets a second front: an NFS server on `127.0.0.1` with `mount_nfs`. *NFS has no open and no close.* So a front may open a reader for each request, and streams that belong to the volume and not to an open file are made for that. In part 2 a version is whole after 10 seconds without a write, and `COMMIT` is what `fsync` is here. NFS does not say which program asks; the version that was shown with the handle is the base there.
- *Handles* are 32 random bytes for a path and a `Node.File`, because NFS has no login, and the path to mount works once (*tried* with a client in Go). `changed` is `NFS3ERR_STALE`, for which the client looks again.
- *Answers that take long:* Finder is said to give a server up. The front calls with a time limit of 10 seconds and then answers "try again" (`JUKEBOX`); the core goes on with the work, as for a program that was ended. That is why no call of `View` may depend on its `ctx` to be useful.
- *Files of the system,* such as `.DS_Store`, `._*`, `.Spotlight-V100`, `.Trashes`, `.fseventsd`, `.TemporaryItems` and `.apdisk`, are `kept` there. So the list of such names belongs to the front.
- *Names:* Finder can ask in another Unicode form than the server has. `shown` gives one form there, and the front turns each question into the same one. On Linux both forms are two names.
- **Windows:** `Node` has no permissions and no numbers, and paths have `/`. `shown` has to change names that Windows refuses, and the core gets a second function that compares names without case; of two names that differ only in case, one is shown with another name. Whether Cloud Files or a drive letter comes first is for phase 6; both can be built on `View`.

# At the end

## What was tried, and what was not

*Tried,* with programs outside of the repository, in a namespace of their own, on kernel 7.0:
- A core and a front of 500 lines over the SFTP backend and the SSH server of our tests, with streams as in section 3: 600 files open with 7 streams; 20 programs that read 4 MiB each at the same time, right, with 8 streams; a file that grew after the list; a frozen server: `kill -9` after 1 second, the first program after 30 seconds, the next two in 5 ms.
- For the kernel alone, with a file system in memory: which error a program sees at an open and at a read, also mapped; one retry after `ESTALE`, not two; numbers of files and folders; old and new version open at once; order of reads with and without `SyncRead`; opens while another program waits; signals of six kinds; an error at the end of a list, with `ls`, `find`, `cp`, `rsync`, `gio`, Python and a shell; names with `/` and with 300 bytes; `ls -l` of 20,000 names; files without a size, with `cat`, `cp`, `rsync`, `tar` and Python.
- Our own call of `fusermount3`; a closed folder below the mount; an unmount while a file is open, with and without `-z`; an engine that was killed; finding programs while a read waits.
- An engine that asks its own mount and is killed, or ends by itself: what stays, how the next one can see it, and what `abort` does; a program with one processor that opens a file of its own mount; `INT` and `TERM` for `cat`, Python, `rsync` and bash; two programs that look for one name; a folder above a mount that gets another name; a copy of the mounts in a container; mapped files; what 300,000 names cost, and how to get it back; the stops before sleep, with the engine stopped first.
- The rules of section 11, in front of the real kernel with a server in memory: shells and their children, LibreOffice, vim, Python, `rsync`, SQLite, two programs that append, and a second computer that saves between reading and saving.
- rclone's `http` backend with a server that ignores ranges; jumps over SFTP with rclone's reader and with a request of our own; connections that are lost before a list, before an open and in the middle of a file.
- The contract as Go code and the table as SQLite.

Everything of part 1 also has tests, see section 10.

*Not tried:* what root sees outside of a namespace; a real sleep of the computer, and the real logind; a real desktop with Nautilus, Dolphin or a search program; kernels before 7.0, on which a read may name its reason; the check for harmless signals with programs in a container; every service on the internet; macOS and Windows; everything of part 2 that is not called *tried*.

## What is open

1. **The place.** In the home folder, every backup of the home folder without an exception downloads the servers. `/run/user/<id>/filebridge/<name>`, with a link in `~/filebridge`, would prevent that, because these programs do not follow links. But file managers may not show it at their side, and it is gone after the session. A question for the owner, before the first release: a place is hard to change later.
2. **Times of S3 and of FTP in lists** are only those of the last upload, or of the minute or day, see "The time of a list" in section 3. Is that good enough for programs that sort by time, or does a program that asks for the details of one file need the exact one?
3. **A file that grows all the time,** such as a log: if it changes between each look and the open after it, a program gets "Stale file handle" each time. Is it enough to compare only the beginning of its life, or should such a file be shown as weak?
4. **Baloo of KDE** and other programs that index the home folder: does the type keep them out?
5. *Settled:* **the CI** has a `/dev/fuse` that works. All tests of the front run there in a namespace, and once more as a normal user outside of one, with the `fusermount3` of the system.
6. **FTP servers without `MLST`:** a question about one file is a list of its whole folder there (*read*). A stream asks for `SIZE` and `MDTM` instead, on its own connection, as it asks for `MLST` where the server has that. A server that does not know these either, and a lens over FTP, still send the list for each new stream. In a large folder that can be too slow for music.
7. **Two crashes shortly after each other:** if a volume is the reason, the engine crashes after each start, and no transfer goes on either. Shall the volumes stay off after the second one, with a warning?
8. **Writing:** files that belong together, such as a database of SQLite and its journal, are `interrupted` and tried again one by one; lock files that a program makes with `O_EXCL` exist only on this computer until they are sent; how long a program that writes over NFS may pause.
