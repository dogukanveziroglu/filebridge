# A connection as a folder of this computer

This belongs to `engine.md`: sections 7 (lists), 8 (gates, trash, replacing), 9 (what a volume is) and 11 (risks). Part 1 is being built, for Linux. This document grows with it: what is missing here comes with the code that it describes, also sections that are named already. *Tried* means that a trial on Linux has shown it, with kernel 7.0, go-fuse 2.11.0 and `fusermount3` 3.18, and *read* that it is in the source or the documentation. What nobody has checked is called open.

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
- All lists are forgotten when a connection has changed, except for the names, which only show later that something has gone. What is silent at another connection stays so. After sleep they are forgotten too, because the clock that says how old they are has stood still. When the gate opens again, only the errors of folders are: lists end by themselves, and a dead folder of a healthy server stays silent, or every program would wait for it again.

### Versions

The version of a file is a text made of its size and time. The core promises: two nodes with one path and one version have the same content.
- It is **weak** if the time is unknown (plain WebDAV), or not older than 3 seconds, because many servers know only full seconds and somebody can save twice in one. A time of a full minute has to be more than a day old, and one of a full day more than two: many lists over FTP have nothing better, and in the time of a server that can be hours behind. It is also weak if the time is one that programs give all files of a package, whatever is in them: everything before March 1980, which has the beginning of 1970 (Nix) and the first days of a ZIP file, and 26 October 1985, 8:15 (npm). Then nothing of the content may be kept, also not for later, when the same version is not weak any more: pages from a mapping could have come from the moment in which nobody could tell.
- **Opening a file begins to read it,** if a place for a stream is free. For a file that is empty in the list, it waits for one: nobody reads such a file, so nobody would hear that it has a content by now. So the server is asked once for each file, and the core learns before the program does whether the file is still the one of the list. If not, the answer is `changed`, and the core puts what the server has said into the place of that line. The kernel then looks and opens once more by itself, and the program notices nothing: `cat` showed the new end of a file that had grown right after the list (*tried*).
- What an open has found out about a file is shown for as long as the list says the same as before. Over FTP many lists have only minutes, and without this rule a file would be another one after each list. An answer that comes after a newer list counts only if that still says what the program was shown, or a file that was away for a moment would be missing in it. If only the size was another one, a newer list with the old size counts, because the old file can be back. If an open then finds out the same once more, it is a list that is always wrong, such as that of an FTP server for a link, and what was found out stays.
- **The time of a list.** S3 and many FTP servers say the time of a file only to those who ask for this file alone. Programs then see what the list has (`Entry.Listed`): when the store has got the object, or the minute of the last change, and for files that are older than half a year only the day. Without a time, `rsync -a` took each changed file of the same size for the one that it had (*tried*). This time makes a version like every other one, and an open compares it. For a store it says more than the time of the file, which the next upload can have too. *Not seen:* after an upload in parts, an object of S3 has the time at which that began (from the documentation of Amazon), so two of the same size that began in the same second are one version. A minute of a list stands for all times in it, but once an open has heard the exact time, the other streams of the same reader need that. If an FTP server lists in a time zone of its own, the first open of each file says `changed`, and the next one works.
- **A file that changes while it is open.** The reader keeps what the server has said about the file at its first open, which can be more than the list has, and every new stream compares the file with that. If it is another one, this read and all later ones fail with `changed`. A program that has the old version open never gets bytes of the new one (*tried*). The beginning of 1970 counts as a time here, also if a list takes it for "unknown". `chunker` and `compress` ask for each part of a file by its name, and only when somebody has read what is before it. So the stream looks at the file once more for each part, or a disk image could have the first half of the old file and the second one of the new file (*tried*).
- **A log into which somebody writes all the time** is another file at every look. With ten lines a second and 25 ms to the server, no program could open one (*tried*). So over SFTP, after an open has said `changed`, the file stays open for 2 seconds for the next open, which asks for just this version, or for that of a list that is newer. The open file is certainly the same one, also if another one has got its name since then; that is seen, and then the new one is opened. If it has only become longer, it is read to the end that the program was told. The same holds in the middle of a stream, but there the first part is read once more: if it is another one by now, the file was written anew, and the read is an error. *Rejected:* to take every longer file for the same one. A program would get the beginning of a new file as the whole one. A new stream still says `changed`, so a program that stops for more than 2 seconds in a growing log can get an error.
- **A file of which nobody knows the size,** such as a document of Google. With the size 0, `rsync`, `tar` and one version of `cat` made an empty copy without any error (*tried*). So the first open reads the whole file, up to 64 MiB, and answers `changed`; the next look has the size. The content is kept for a minute, 128 MiB in all, or if the version is weak only for as long as a list: no open would hear of a change. A larger one is an error, "File too large", with a warning that `filebridge cp` can copy it.

### Streams

- **An open file holds nothing.** Programs open hundreds of files and read few, and a backend takes 500 calls (`internal/rcl/open.go`). 600 files were open with at most 7 streams (*tried*).
- **Streams belong to the volume, not to the open file.** A stream is one version of one file from a position on. A read takes the free stream whose position is at its own or up to 1 MiB before it, and reads over what is between. So a program with two positions, or two threads, has two streams.
- **At most eight at once over a connection,** four over FTP, and at most four lists, two over FTP. If an option allows only n connections, there are at most n-1 streams, and the lists get what is left, but both at least one (`Files.Room`). All volumes share these places if the same connection has their files, also behind lenses. The others wait in two lines, one for streams and one for lists, in the order in which they came.
- **A call that hangs does not hold up others.** One that nobody waits for any more does not count. One that has been silent for 5 seconds gives its place to the next in the line, and whoever wants something in the same folder gets only every second place while others wait. So 40 programs in a dead folder cost everybody else 5 seconds. *With an option for the number of connections* that is not possible, because such a call really keeps one of them, and the next one would hang behind it. There it counts until it has ended, for streams and lists together, and at least one connection is left for the transfers (`Room.Together`).
- **A stream never needs a second connection.** If their number is limited, it looks at the file before it asks for the content and again before the last bytes, and not while the content comes. If another file gets the name between that look and the request, a program hears it only at the end. With a second connection, a stream and a transfer would wait for each other (*tried* over FTP with two).
- **A dead disk of a healthy server costs one connection for a moment.** A server answers one connection in order, so everything that comes after a question about a dead disk waits too. So streams, lists and the question about free space have a connection for themselves, over SFTP looks too, and it is cut 5 seconds after nobody waits any more. That holds for the content of a file behind a lens as well. What rclone asks with its own functions waits longer: a lens finds a file that way, for as long as the disk is dead, and over FTP it ends after five minutes, as does a look, or a stream at a server that knows neither `MLST` nor `SIZE`. Such a call keeps a connection that nobody else uses. If their number is limited over SFTP, the engine opens the connection anew after 30 seconds, at most twice, so for a while there can be more than the option says. Over FTP it does not, because servers refuse a sign-in too many with the words for a wrong password.
- **A stream gives its place away** if somebody waits, and nobody has used it for 200 ms, or it has had the place for 5 seconds; then after its next part. Otherwise eight large downloads would hold up everything else.
- **A stream rests** when nobody has taken anything for 2 seconds: it gives its connection back, and keeps up to 1 MiB for a minute. So a music player that pauses longer than that needs one request for each 256 KiB, and not one for each second. All streams without a place keep 32 MiB at most, for all volumes together, and the one that nobody has used for the longest time goes first. Without this limit, a program that looked into 2,000 files left 2.5 GiB in the engine (*tried*).
- **The first part of a stream has 256 KiB,** also after an open. It is asked for with its end, and the rest only when the program wants more than this part. Otherwise a search in an archive, or a program that looks at the beginning of each file, would fetch 1 MiB for each 4 KiB that it reads.
- **The end of a file is its size, and never what a stream says.** An SFTP server that goes away looks like the end of the file (`engine.md`, section 8). A stream that ends early is opened once more at the same position, with the same version; then the read is an error. Both together have the 30 seconds of one read.
- **A jump is proven.** The first part after it has to end exactly at its end before a program gets a byte. rclone's `http` backend does not notice a server that ignores ranges: it gave the bytes from the start of the file as those from the middle (*tried*). For such a server, the stream reads from the start and drops up to 64 MiB; after that the read is `remote_error`. The rest after the first part cannot be proven in this way before a program has it. A web server says with its status that it sends the whole file, which it may do at any time, for example if two servers have one address. An FTP server can say yes to `REST` and ignore it. So before the first jump over a connection it is asked for the last byte of a file, and has to send no more than that.

## 4. A server that does not answer

**Every call that could wait goes through the gate.** `Gates.Ask` makes it, and learns from its result, as a step of the queue does. What one of them finds out, both know. The bytes of a stream come outside of these calls, so the core tells the gate of them with `Gates.Heard`, at most once per second.
- *The gate is open:* the call is made. If its connection was lost, it is made once more after 100 ms, because all these calls only read, and servers close connections that nobody has used for a while: over SFTP the first call after that was `remote_unreachable`, and the next one worked (*tried*). Without the pause, 150 of 200 busy programs had an error when all connections of the backend were lost at the same moment, and with it one or none (*tried*).
- *No answer after 30 seconds, or lost twice:* the program gets the error, and the folder or the file is remembered as silent. The call itself can go on, and its result still counts. If any other call, step or stream at this connection got something from the server in the same time, that is all: a large upload on a slow line, or a film that somebody copies out of the volume, must not stop itself because a list waits behind it. Otherwise the gate is shut, and at the same moment the queue asks for the root of the connection with `Folder`, which needs no list where the server has such a request. If that answers, the gate is open again after one round trip. So one dead mount on a healthy server stops the transfers for a moment at most, and a dead server costs only one program its 30 seconds. A stream that gets nothing for 30 seconds counts as such a call, or the next `ls` would wait 30 seconds once more.
- *The gate is shut and opens by itself some time:* if the last try, whoever has made it, began more than 5 seconds ago, the call begins one: the question about the root, which tells more than a folder that can be dead itself. If that has hung for 10 seconds, the next call is a try of its own, because the server can be back, or the list of the root hangs because of one dead folder in it. While a try is on its way, a call waits for it until the try is one second old. So the first `ls` after a server is back works, and a program that goes through 5,000 files of a frozen server is told so within a minute, and not one second for each. Otherwise it gets the reason at once, and nothing is sent. The pauses of the queue grow to 5 minutes, and nobody wants to look at an error for that long. If the try of a program fails, that renews the reason, but neither the pause nor the next try of the queue: a transfer must not sleep for longer because somebody looks into a folder (*tried*: 5 minutes in place of 14 seconds).
- *The queue tries by itself* for each volume that is on, also without a transfer (`Gates.Keep`): it asks for the root when the pause has ended, and at once after a new password, an answer about a server key or an opened store. Otherwise the row would go on asking for a password that the user has just typed, until some program looks (*tried*). A try can say nothing about the gate, for example because an upload has the last connection of the server. Then the next one comes after a pause, and these grow to 5 minutes too. A step does not wait for that, and a program that looks makes a try of its own, but not within 5 seconds after the last one.
- *The user has to act* (password, server key, store): the reason at once, and nobody tries before he has. A file manager that looks again every second would lock the account.
- *After a start of the engine* the question about the root goes first at each connection, and the others wait for it.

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
| `remote_denied`, `bad_request`; `remote_auth_failed`, `trust_required`, `wrong_password`, every `store_*` | `EACCES` | Permission denied |
| `remote_unreachable` | `EHOSTDOWN` | Host is down |
| `remote_timeout` | `ETIMEDOUT` | Connection timed out |
| `changed` | `ESTALE` | the kernel tries once more, then: Stale file handle |
| `ErrLeadsBack`; `ErrTooLarge` | `ELOOP`; `EFBIG` | Too many levels of symbolic links; File too large |
| `engine_stopping` | `ENOTCONN` | Transport endpoint is not connected |
| everything else | `EIO` | Input/output error |

This holds for look, list and open. *A read is always "Input/output error"*, because the kernel does not pass the reason on when it fills its cache (*tried*). That is one more reason to ask the server at the open. A program that has mapped a file into its memory is ended with "Bus error" (*tried*), as with every disk that fails.

**A program that is ended.** The kernel tells the front that a signal has come, and waits for the answer to the request. But the signal can also be harmless: a timer, a child that has ended, a new size of the window. If the front gives up then, the program gets "Input/output error" out of nothing (*tried*). So the front looks into `/proc/<thread>/status`: the program is ending if a signal is pending that it does not catch, ignore or block, and that does not only stop it or do nothing by default (`STOP`, `TSTP`, `TTIN`, `TTOU`, `CONT`, `CHLD`, `URG`, `WINCH`). Then the answer is `EINTR`. `INT`, `QUIT` and `TERM` also count if the program catches them, as soon as the call has waited for one second: Python, `rsync` and shells have a handler for them, which can only run when the call has returned (*tried*: 10 seconds with a limit of 10, and less than one with this rule). If not, the front looks again every 100 ms, because it is told only once. So a program was gone at once after `TERM`, `KILL` and `QUIT`, also if it had been stopped before, and one that was only stopped or had a timer read its file to the end (*tried*). The stream goes on for the next one who asks.

**What is left of a dead server:** goroutines of the engine, up to the 500 calls of a backend, and nothing in other programs.

## 10. Where it is, and the tests

| What | Where | Tests that prove the rules |
|---|---|---|
| streams, `Room`, space, `Lost` | `internal/rcl/transfer/{open,stream,space}.go`, `internal/rcl/{reading,listing,parts,sftp,lost}.go` | `open_test.go`, `lists_test.go`, `space_test.go`: every backend of the tests, also through wrappers, with random reads against the file; servers that ignore ranges, end early, send too much or freeze; files that change between two parts; what is left at the server afterwards. `open_dead_test.go`: dead disks of healthy servers, also behind lenses, and a stream beside a transfer with two connections. `volume_test.go`: the same servers through the core and the gates |
| the core | `internal/volume/{common,core,list,read}.go` | `core_*_test.go`: a server in memory with a clock of its own, for every row of the tables in sections 3 and 4 |
| the gates | `internal/queue/{visit,gate}.go` | `visit_test.go`: a wrong password for 50 programs is sent once, also beside a film, a list and a copy from before; dead folders and frozen servers beside transfers, and a model with both |
