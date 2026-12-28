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

## 10. Where it is, and the tests

| What | Where | Tests that prove the rules |
|---|---|---|
| streams, `Room`, space, `Lost` | `internal/rcl/transfer/{open,stream,space}.go`, `internal/rcl/{reading,listing,parts,sftp,lost}.go` | `open_test.go`, `lists_test.go`, `space_test.go`: every backend of the tests, also through wrappers, with random reads against the file; servers that ignore ranges, end early, send too much or freeze; files that change between two parts; what is left at the server afterwards. `open_dead_test.go`: dead disks of healthy servers, also behind lenses, and a stream beside a transfer with two connections |
