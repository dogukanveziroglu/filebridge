# Going on with half a file

This belongs to `engine.md`, section 8, and to the rows T35 and T36 of `docs/coverage.md`. A copy that was broken off goes on where it was: after a lost line, a pause, a stop of the engine, a crash and a restart of the computer. Section 3 says which ways are built. *Read* means that it is in the source of rclone v1.76.1 or of the library, *tried* that a test has shown it.

**The rules:**
1. A file gets its name only after the whole of it was proven, in the same way as a file that came in one piece. That a half was good is never a reason to look less at the end.
2. A half is only what the queue has written down. It is written down after the target has said that it is on its disk, and never before, so the row can say too little but not too much.
3. In every doubt the file begins anew, under a new name for the half. A file that is copied twice is no fault, a mixed one is the worst that we can do.
4. A half is of use only to the transfer that has made it. Nobody else waits for it, and it keeps nobody from a name.

## 1. What is remembered

The row of the upload in `uploads` stays when a try ends, and gets two columns: `half`, a small JSON, and `goes_on`, which says that the next try may use it. The next try has the same row, so the same id, and so the same temporary name `fb-<id>.partial`. A half has:

- *How much is there for certain*, and the state of SHA-256 after exactly these bytes (`encoding.BinaryMarshaler` of Go; its hash is what the half is compared with).
- *Which file it was:* what the server has said about the source when the first try began. Its size, its time as exactly as it is known, and what there is of these: an id, a hash that the service has made, the ETag of S3, the time of the last change of anything over SMB, which no program sets.
- For S3, the id of the upload in parts. For a file that will replace another one, the permissions that it gets at the end.
- For a file that is encrypted, at either side: the random number in its first bytes, see section 3.

*When it is written down.* While a file is written, the content stops every 10 seconds until the target has said that all of it is on its disk: `fsync` here, `fsync@openssh.com` over SFTP, `Flush` over SMB. Then the row is written. On this computer that also happens once more when a try ends with an error, so a pause loses nothing. In S3, each part that the store has confirmed is safe. *So what takes less than ten seconds has no half,* and no size decides: 100 MB are nothing in a network at home and an hour over a phone. *Rejected:* a row for each megabyte, because each one waits for the disk of this computer.

*A server that knows no such request* (some SFTP servers) gets no other rule. Its half counts too, because the end of it is read before anything goes on, and all of it at the end. If the server has started again and has lost some of it, the file is copied twice. The same is so for a disk or a file system that has no such call. If a server knows the request and refuses it, nobody claims a half from then on, and the file is sent to its end like before: a refusal must not end a copy that would be good.

## 2. What proves that the two halves belong together

Nothing is sent before all of this is so. Otherwise the half is deleted and the file begins anew, which costs no attempt.

| | The source is on this computer | The source is at a server |
|---|---|---|
| It is the same file | what the system says is unchanged, **and all that the half has is read again and has the hash of the half** | what the server says is unchanged, **and the last megabyte before the place is fetched again and is the same as in the half**. If only its size and its time say that it is the same, so are the first 64 KiB and 14 places of 64 KiB in between, chosen at random each time (over FTP three, because each one costs a connection there) |
| **The target is on this computer** | all of the half is read and has the hash | all of the half is read and has the hash |
| **The target is at a server** | the half has at least its size, and its last megabyte is read back and is the same | as on the left, and the state of the hash goes on |

- *All of it, or only its end?* What is on this computer is read as a whole: 30 GB take one to five minutes, and nothing goes over the line. What is at a server is not: to read 30 GB back takes as long as to send them, and the proof at the end reads them anyway. So a hole of zeros in the middle of a half costs a second copy, and never gets a name. The last megabyte finds what happens most, a server that has lost the end.
- *The source at a server is the only thing that nobody can prove for nothing.* Four things keep a mixed file away. **(a)** An ETag, a hash or an id of the store changes with the content, so for S3, Google, Dropbox, OneDrive, Box and B2 there is no doubt. **(b)** SFTP, SMB, FTP and WebDAV have the size and the time. A time of full seconds hides a change in the same second. So the first half counts only if the source was looked at more than two seconds before (a minute at an FTP server that does not know `MDTM` or `MLSD`, because its lists have times without seconds): whatever is changed after that has another time. No clock of ours is compared with one of the server for that. **(c)** Some programs change a file and put its time back, such as VeraCrypt with a container, whose size never changes either. If the server can hash (most SFTP servers with a shell), it hashes the source once at the end of a copy that has gone on, and that has to be the hash of what we have. Over SMB the time of the last change of anything shows it. **(d)** The 16 places, two megabytes in all, find every other file that is compressed or encrypted. Of a file that was changed here and there they find four of five if a tenth of it is different, and one of seven if it is a hundredth. If one of them differs, the transfer has a note that the source has changed although its time has not. What is left is in section 11 of `engine.md`: over FTP, WebDAV and SFTP without a shell, a small change between two tries that keeps size and time can stay unseen, and the proof at the end cannot find it, because it compares with what was read. Without a pause it is the same today, only for a shorter time.
- *An old request.* The connection of the last try can still be alive at the server, and write what was on its way. It writes the same bytes at the same places, because it is the same file. That is why a half that is given up never lends its name to the next one.
- *The last byte.* If only the proof was missing when the line broke, the half is the whole file, and only the proof is done again.
- *Two hashes.* If this computer has read all of the source, the hash that the server makes counts as always (`hash:md5` over SFTP). From one server to another there is only the state of SHA-256, so the copy is read back.

## 3. The ways

| Target | How it goes on | |
|---|---|---|
| This computer | the file is opened without making or emptying it, has to be a regular one, and is written from the place on | yes |
| SFTP | the same. It is opened once to read and once to write, because servers with the library `github.com/pkg/sftp` know no mode for both. After that its size counts once more: some servers empty every file that is opened to write | yes |
| SMB | the same | yes |
| S3 | the parts that the store has. rclone sends the upload as always, and we answer in the place of the store (`internal/rcl/kept_parts.go`): to the request for a new upload with the id of the old one, and to a part with the ETag of the one that is there, **if that is the MD5 of these very bytes**. So no part of another content can get in, whatever has changed. If the store does not have the upload any more, or does not say which parts it has, the file begins anew. The condition for the name, the last look and the proof stay as they are | yes, from this computer |
| FTP | `REST` before `STOR`, or `APPE`. Servers differ in what they do with the rest of a file, and none says when something is on its disk | later |
| WebDAV | the protocol has no word for it. Apache takes a `PUT` with `Content-Range`, others then make a file of only these bytes, and some say nothing about it. Nextcloud has parts of its own | later, for Nextcloud |
| Google, Dropbox, OneDrive, Box, B2, Azure, Swift | each has a protocol of its own | later |
| A target behind `chunker`, `compress`, `union` | nobody can say what of it is there | no |

A *source* needs to give a file from a place on: this computer, SFTP, SMB, FTP, WebDAV, S3, B2, Google, Dropbox, OneDrive and Box. A server that ignores the place is found by the megabyte that is compared. A source without a size, as a document of Google, begins anew.

**Encrypted folders.** A file there has blocks of 64 KiB and one random number, and each block is sealed with that number and its place.
- *From an encrypted folder.* The random number is new with each writing of a file, so the head of the file is the best stamp there is: if it is the same, no block of another version fits, and each block proves itself. The source is read from the border of a block on.
- *Into one.* The rest has to be sealed with the number of the half. **If a block goes out twice with one number and two contents, whoever has both can find out what is in them.** So it is not enough that the half is the same: all that was ever sealed has to be, also what was on its way and is not in the half. The try writes down how far it has sealed and the hash of all of that when it ends (`reach`). The next one seals the source once more as far as that, sends nothing of it, and goes on only if the hash is the same. The source can still change after that, so each megabyte is compared once more right before it goes out. Before the first byte goes out it takes the word back, and ends if that cannot be written. So after a crash nobody knows how far it was, and the file begins anew. After a lost line, a pause and an ordered stop it goes on. *An older state* (a backup of the state folder, a virtual machine that goes back) knows a `reach` that is not true any more. So nothing goes on if the target has more than was ever encrypted as far as the queue knows. What a server has seen and not kept, such as a part that a store has refused, nobody can find that way: that is the risk that is left, if in addition the source was changed since with its size and its time as before. *A second copy in the same call*, for a store that refuses the condition for the name only at the end, gets a number and an upload of its own, because the source can have changed since the first one. The source has to be on this computer. *Rejected:* to go on after a crash and to trust the time of the source: that is a guess, and here a wrong one gives away what is in a file.
- *With two passwords,* from one encrypted folder into another one, or with one encrypted folder in another, a file begins anew.

## 4. What else can happen

| | |
|---|---|
| The source has changed | the half is deleted, and the new version is copied from its start |
| Another disk is at the place of the target | the marker of the transfer says so. It waits, and the half stays for the right disk |
| The half is gone, shorter, longer than the file, or something else has its name | begins anew. What has the name is deleted only if it is a file with our name |
| Something has the name of the copy now | as for every copy: another name, the trash or `skipped`. The half is given up |
| The disk is full, or another error | the half stays for the three attempts, and goes when the file has failed. If a try has brought something, the attempts are counted from the start: a line that breaks every hour does not end a copy. But each time that the file has begun anew counts for good, as long as the engine runs. Otherwise a source that changes all the time and a disk that is full would keep it going for ever |
| Pause | the half stays as long as the pause, and the file says where it goes on. In S3 its parts cost as much as a file. A run of a job is another thing: its pause cancels its parts ([sync.md](sync.md)) |
| Cancel, or the transfer is removed | the half is deleted, `AbortMultipartUpload` in S3 |
| Another transfer wants the name while this one is paused | it gets it at once, and the half is given up. The transfer has a note that this file began anew, and why |
| A program in a volume wants it | it hears that the file is in use, as for every transfer that has not ended, with or without a half |
| It wants the name while this one waits for a server or a disk | it waits too, and says so. After ten minutes without a word from the half it gets the name. A line that is broken for a minute is no reason to give up 50 GB |
| Somebody else has put the same file there | the copy is done, and the half goes. In S3 that is the last moment at which anybody knows its parts |
| Nobody may open the half any more, or more people may than the file whose place it will take | begins anew |
| Crash of the engine or the computer | what was written down last goes on |
| A newer version of filebridge | goes on, or begins anew if it does not know the state of the hash |
| The database is lost | the halves stay at the targets, as today |
| Begin anew on purpose | cancel, and copy again |

*Parts of a crash in S3.* The id is in the database before the first part goes out, so whatever is left has an owner who ends it. Before, the parts of a crash stayed in the bucket, and cost money until somebody looked for them. That is so now for every upload in parts, also for those that cannot go on.

*What a list shows.* A `fb-<id>.partial` in the folder, as during every copy, and nothing in S3.

## 5. What people see

"goes on at 31.2 GB": `resumed_at` of an item. It counts for how far the file and the transfer are, and not for the speed and the time that is left: these are only about what is sent. While a file waits, what it has counts for the transfer, so its bar does not go back.

## 6. What this version leaves out

- Uploads over FTP and WebDAV, to object stores other than S3, and from a server to S3: there the parts prove themselves only to somebody who reads the source, and that would come over the line once more.
- The proof at the end begins anew if the line breaks for more than ten seconds in it, up to three times in one try, as before. To go on there, the server would have to say that it has not started again meanwhile. Over SFTP with a shell the server hashes, and nothing comes back over the line.
- What programs save in a volume is sent as a whole. The file is on this computer, so nothing is lost. If the engine crashes while it sends a large one to S3, the parts stay there, as before.
- A half never goes to another name, folder or transfer, and nobody looks for halves of other programs.
