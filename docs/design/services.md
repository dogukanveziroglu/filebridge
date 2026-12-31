# What only some services can do

This belongs to `engine.md`, sections 7, 8 and 11, and to `objects.md`. Built are slice 1, links to files in S3, and slice 4a, the list of old versions and saving them. Everything else is not. Sections 9 and 10 say what they have of the contract in section 6. *Tried* means that a small program has shown it, *read* that it is in the source of rclone v1.76.1, whose paths are named here, or in the documents of the service. No real service was asked. What nobody has checked is called open.

**The rules:**
1. Nothing becomes public by itself, and nothing costs money without a question that says so. A link that comes out less safe than it was asked for is taken back at once.
2. We offer a link only where we can also take it back, or where the service itself cannot do that. Then the question says so. "Taken back" is said only after a look at the thing.
3. No address of a link is in the database, a log or an error. Who has the address has the file.
4. An old version is put back only where the service keeps what is there now.
5. A change of properties never touches content, name or place. It can begin again after any interruption, only by looking.

## 1. What a person sees

A right click on a file has three more lines: "Share…", "Old versions…", and "Permissions…" or "Headers and storage class…", by the kind of the connection. "Share…" says in one sentence who will be able to open the file and until when, makes the link after a click on "Make link", and has "Take back" in the same place. A page "Shared" lists every link that filebridge has made, on all connections. "Old versions…" shows what the service has kept, and what filebridge itself has replaced, in one list; each one can be saved to this computer, and most can be put back. The third line opens the window "Details" (`browser.md`) at its part, where these can be changed, also for many files and for everything in a folder. Such a change stands in the list of transfers, can be stopped, and permissions and headers can be given back as they were. A bucket has "Bucket settings…": whether it keeps old versions, and unfinished uploads that cost money. What a connection cannot do is not in its menu.

## 2. The rows

*Cost:* small is up to 500 lines with tests, medium up to 1,500, large more. Links come first, and of those the two that we can try against a server of our own.

| Rows | What | When | Cost, and what it needs |
|---|---|---|---|
| M107 | link to a file in S3, up to 7 days; the page "Shared" | slice 1 | large; a new table |
| M118, M120 (Nextcloud, ownCloud), M122 | link with password and end; link with which others put files into a folder; taking links back | slice 2 | medium. Later: for one user with an email, which needs a search for people, and M120 at Dropbox |
| M113, M114; M115, M116 | Google Drive, OneDrive and SharePoint; Dropbox, Box | slices 3a, 3b | large: requests of our own, see section 4 |
| M112 | Backblaze B2 | slice 3c | small |
| M117, M121 | the other services for which rclone can make a link | later, one by one | each needs a request of its own that reads the links of a thing, see section 4 |
| M96, M103, M105 | old versions: S3, Nextcloud, and what filebridge itself has replaced | slices 4a, 4b | large. ownCloud later: its address is another one |
| M99, M100, M102 | old versions: OneDrive and SharePoint, Dropbox | slice 5 | medium |
| T74 | permissions, also for everything in a folder: SFTP and this computer; FTP | slices 6, 7 | large; brings the operation `change` into the queue |
| T78, T82 | headers, metadata and storage class in S3 | slice 8 | large; needs slice 6 |
| T91, M108 | restoring from an archive; "everybody can read this"; S3 | slice 9 | medium |
| T85, T93, T81 | S3: keep old versions or not; unfinished uploads; a new bucket with its region | slice 10 | medium |
| T20, M123 | copy the web address of a file on a web server | slice 11 | small; needs `connections` |
| T90, T133, T132 | the requester pays; Object Lock; access list of new files | there | the form has the options; only a test against a real server is missing |
| M97, M98, M101, M109, M110, M111, T16, T77, and T78 to T88 for other stores than S3 | B2, Google Cloud, Azure, Swift: versions, links, headers, settings; versions at Google Drive; deleted files in a list | later | large; with the protocols that `objects.md` has not built yet. Google Drive cannot put a version back. Slice 4a finds a deleted file by its path |
| M106 | keep only the last 5 own versions | later | small; see the questions in section 8 |
| T87 | lifecycle rules | shown in slice 10, not changed | to change one rule, all rules are written anew, and nobody can say "only if they are still the same" |
| T75, T79; M104, M119 | owner and group, default headers of uploads; DRACOON | later | small; few can change an owner, the headers belong to `transfers`, and there is no connection to DRACOON yet |
| T76, T83, T84, T86, T88, T89, T92 | access lists for single users, blob types, list of KMS keys, MFA delete, access logs, transfer acceleration, website settings | left out | a few administrators need each of them once, and the console of the service has it. An encryption key and the accelerated address can be set in the form of the connection |

## 3. The rules for each thing

### Links
**Making one, in order.** One at a time for one thing, so a second client sees the link of the first.
1. The engine looks whether the thing is there and what links it has. If the service has such a list and it fails, no link is made. Everything here has 30 seconds, as a list. The dialog shows the links, also those that were made elsewhere, and those of the folders above, because they open the thing too.
2. The client shows the sentence and gets a yes. `opens` has no default in the API, so nobody publishes by leaving something out.
3. A row goes into the table `links`, with `unclear` = 1. Its column `asked` has the wish, with `true` in place of a password, and the ids of the links that are there. Only then the request goes out, once. rclone would repeat it after a lost answer, and a second link would be on nobody's list.
4. The answer is compared with what was asked for. If it has no end, no password or a wider audience than asked, the engine takes the link back at once, and the error is `not_supported`. A narrower audience, as in a company that allows no public links, is a warning. An answer that nobody can read counts as a lost one.
5. The row gets what is needed to take the link back (`ref`), `asked` is emptied, and the client gets the address. To see it again, the engine asks the service; S3 keeps none, there the user makes a new one.

| When | What happens |
|---|---|
| The service refuses (4xx) | nothing was shared; the row goes; the text of the service is shown |
| Crash, lost answer or 30 seconds of silence after step 3 | the engine lists the links of the thing and compares them with `asked`. If exactly one is new, it is ours, and step 4 follows. If several are new, the user says which one it is, because the others belong to somebody else. If there is none, or the list fails, the row stays `unclear`, and the page says "Perhaps shared" with "Look again". A late request can arrive for two minutes, so before that nobody says that there is none, and an engine that finds such a row at its start looks after two minutes by itself. For S3 and B2 an unclear row goes, because nobody has got its address yet |
| Step 4 fails to take it back | the row stays, and the error says where to end the link by hand |
| The thing can have only one link, and has one | step 1 has shown it. Other wishes mean: take it back, then make a new one. The question says that the old address ends |

**Taking one back.** The request goes out, and then the engine looks at the thing itself. The row goes only if that shows the thing without the link, with the sign-in that has made it (`account`). "Not found", "no right" and another user prove nothing: the row stays with `The service does not find this link with the sign-in of now, so it may still work. End it on the page of the service.` and the button "Take it off the list". What filebridge has deleted for good takes its rows along. After a lost answer the same can be asked again. If a folder above has a link too, the answer names it: the file is still open.

**Each service.** `Offer` has what is possible, and the screens show only that. It is one table in `internal/rcl/share`, reviewed by hand.

| Service | End | Password | One per thing | Take back | Besides |
|---|---|---|---|---|---|
| S3 | needed, up to 7 days | no | no | nobody can | made on this computer, without a request. It is for the name: who opens it later gets what has the name then (*tried*). With temporary keys it ends with them (*read*): `Longest` is the rest of their life, or if nobody knows that, the sentence says so. Without keys there is none (*tried*) |
| Nextcloud, ownCloud | a day | yes | no | yes | the server can demand a password or an end, and says so |
| Google Drive | no: only for people with an account (*read*) | no | yes | yes | administrators can forbid it |
| OneDrive, SharePoint | yes | personal accounts (*read*) | yes: a second request gets the first link (*read*) | yes | also "People in my organization" |
| Dropbox | paid plans | paid plans | yes | yes | |
| Box | paid plans (*read*) | yes | yes | yes | what counts is `effective_access` |
| B2 | 7 days, or the option `download_auth_duration` | no | no | nobody can | see below. In a public bucket it is a plain address without an end |

- *B2 opens more than one file.* The token is for all names that begin with the one of the file (*read*): with the link of `a.pdf`, `a.pdf.old` can be read too. So `Offer` lists the folder and names such files, and the question says: `This link also opens every other file whose name begins with "a.pdf", also later ones. Now there are 2: …`
- *S3 is tried once.* The engine reads one byte through the finished link, without its keys. If the service refuses that, nobody gets the link. If the host is `localhost` or an address of this computer: `This link only works on this computer.` If it is a private address (also one of 100.64.0.0/10, as Tailscale has them), a name without a dot, or one that ends with `.local`, `.lan`, `.internal` or `.home.arpa`: `This link only works inside of your network.` With `http://` to another computer, which no connection can have so far: `Everybody on the way can read the file.` A password is never sent there.
- *Things that move.* At most services the link belongs to the thing and not to its name. At Google, a new name and the trash of filebridge are both a rename of the same file (*read*, `drive.go`, `Move`), so **everybody with the link could still open a deleted file**. We take that for true everywhere but in object stores (`follows`). So `links.path` changes in the transaction in which something gets a new place, for everything at and below it, also into the trash and back, and for the old version of a replaced file. Otherwise a deletion after a rename would not find the link.
- *Before a deletion or a move to another connection,* both clients ask our own list for links at, below and above the chosen things. For those at and below that can be taken back, the question has the tick "Also take back its link", and it is set. If taking back fails, nothing is deleted.
- *In a shared folder* our trash is shared too, because it is beside the thing. If a folder above has a link, the question says: `"Holiday" is shared. Everybody with its link can still open what you delete, in the hidden folder ".filebridge-trash", until you delete it for good.` A copy or a move into such a folder says: `"Holiday" is shared. Everybody with its link can open what you put there, and the old versions of what you replace.` Before a folder is shared, the engine counts what our table `trash` has in it: `3 deleted things are in this folder. Everybody with the link can open them too.`, with "Show them".
- *A folder* is shared with "everything in it, also what is added later". *Refused:* a link to a whole connection, to a folder in S3 or B2, to something in a trash, to a file on this computer or in an archive, to files with a key of the customer (`sse_customer_*`), and through a connection that is built on another one: at an encrypted one it would lead to noise (*read*, `crypt.go:878`).

### Old versions
The list has the newest first, at most 1,000: those of the service, and the entries of our trash that have `replaced` and the same path. One of ours has only "Save beside", which is the "Put back" of the trash: it gives the old file another name as long as the new one is there. After a rename, the versions of before stand under the old name, in S3 and in our trash.

**Save to this computer…** is there for each version of each service, first in its row, because time and size do not tell which one is good. It goes as a stream into the download folder of the connection (`connections.md`), or else that of this computer, with the time in its name as for "Save beside". A name in use gets a number. Until the last byte it is hidden, as `.fb-<id>.partial`. The id follows from the version, so after a crash the next try uses the same file, and two at once wait for each other. If the user stops, or nothing comes for 30 seconds, the half is deleted. An archived version has to be restored first.

**Put back** makes an old version the current one, and what was there becomes an old version. filebridge removes nothing by that; a service can thin out its versions by rules of its own.
- *S3.* The engine asks for the versioning of the bucket right before. Only `Enabled` counts, for 15 minutes after filebridge has switched it on not even that, and no exception of MinIO may be about the key. With `Suspended` the copy replaces the current content for good (*tried*): `not_supported`. The version is copied to its own name, on the condition that the current one is still the one that the user has seen (`If-Match`; 412 is `changed`). Where a server ignores that, nothing is lost either, because the bucket keeps versions. A list afterwards decides whether it has worked. Slice 8 uses the same function. Content, headers, metadata and tags are those of the old version, access list and lock those of the current one: a file that was public once must not become public again. Class and encryption are as in `objects.md`, "Every request".
- *Larger than one request can copy* (mostly 4.6 GiB): `not_supported` until slice 9, which does it in the queue, in parts. *A deleted file:* the version is copied with `If-None-Match: *` and its own lock, but private, and the marker stays below it.
- *Nextcloud:* one `MOVE` of the version to `…/dav/versions/<user>/restore/target`. Nextcloud first keeps the current content as a version, unless it has one of the same second already, and gives the file the time of the old one (*read*, `files_versions/lib/Storage.php`, `rollback`). If the list has an entry with the time of the current file and another size, the content of now would be lost: `not_supported`, and "Save to this computer" helps. The engine compares size and time afterwards. The address of the connection needs `/remote.php/dav/files/<user>/`; with another one there is no list. *OneDrive* (`restoreVersion`) keeps all versions (*read*). At *Dropbox* (`files/restore`) that is the first thing to find out.

**Save beside** makes a copy with the time in its name, `report (2026-12-01 10.30.15).txt`, where the server can copy by itself: S3, and Nextcloud if a `COPY` out of its versions works (open). It replaces nothing, also nothing hidden, by the rule for new names in `objects.md`.

*Through a connection that is built on another one* the versions are those at the place below. In an encrypted folder there are none, because nobody would open them: `not_supported`. What filebridge has replaced there is in its trash and can be put back.

**What can go wrong.** After a crash or a lost answer the next list shows how it has ended, and once more is harmless: one version more. A version that the rules of the service have deleted is `path_not_found`, and a missing right to list versions `remote_denied` with its name. If the service keeps none, the list is empty and says why: `This bucket keeps no old versions.` Slice 10 adds: `You can switch that on in "Bucket settings…".` Deleting a single version is not built: it would be for good, and a rule of the bucket does it better.

### Permissions
A change is a transfer with the operation `change`, also for one file. Files and folders have bits of their own ("files 644, folders 755"), and each bit is set, taken away or left as it is.
- *Links are left alone.* A request with a name changes what a link leads to, also outside of the folder: over SFTP a private file became readable for all that way (*tried* with OpenSSH). So the engine looks first, opens a file before it changes it, and compares it, as `rights.go` does today. A folder can be opened like a file for that; a file that nobody may open (mode 000) can only be changed by its name (both *tried*). On this computer no link is followed: `fchmodat` with `AT_SYMLINK_NOFOLLOW`, and on kernels before 6.6 an open with `O_PATH` and a change through `/proc/self/fd` (both *tried*). macOS is open.
- *Bits for programs* (set-user-ID and the like) are lost if a request does not name them (*tried*). So it always has the ones that are there. The screens show them and never change them.
- *Order.* A folder gets new bits before its content and loses bits after it. Otherwise the engine shuts itself out: in a folder without `x` every change was refused (*tried*). Who changes everything in a folder cannot take `r`, `w` or `x` from the owner of folders: `bad_request`.
- *Left out:* links, special files, everything below a trash, and the places of the engine. The home folder as a whole is refused, as for a deletion.
- *A server that says yes and does nothing,* as with disks that know no permissions: each folder is listed once more, and what is still different has `failed`. So has each file of somebody else. The rest goes on.
- *What has failed* in a folder gets a row of its own in `items`, below the chosen thing, up to 1,000; for the rest the error of the chosen thing has a number. That one has failed then too. "Try again" takes these rows away, as `original.go` does with others, and begins from the front, not at the point that was reached.
- *FTP:* `SITE CHMOD`. The bits come from `unix.mode` or from the lines of the list. If the server shows none, a change has to say all nine bits. What can be a link stays, as in `erase.md`.
- *Giving back.* Before the first request for a thing, its old permissions are in the table `was`. The queue gives each part the next free number, so a try after a crash replaces nothing. "Put back" on the transfer, or Ctrl+Z, makes a new change that goes through the parts from the first one, so the oldest state of a thing counts (*tried*). It changes only what still has what we have given it, or, for a folder, the old and the new bits together: after a cancellation in the middle it has those, and would stay open to more people than before.
- *As long as the old permissions are known,* neither "Clear" nor the tidying of `transfers.md` takes the transfer off the list. Who removes it is told: `Then nobody can put the old permissions back.` While its "Put back" has not ended, removing it is `in_use`. A "Put back" cannot be put back itself.
- *What can go wrong.* After a crash, an outage or a lost answer the item is queued again and walks from the beginning; what is right already costs only the lists. After a pause or a cancellation up to 16 requests end, and the transfer says how many things are changed. Another transfer at the same place is `in_use`, as for a deletion.

### Headers, storage class, public files in S3
S3 cannot change an object. A change is a copy onto itself, in the same operation `change`.
- *Nothing gets lost on the way.* Whoever sends only the new type loses all other headers, the metadata with the time of the file, and the class (*tried*). So the engine asks with `HeadObject` and sends all of it again with what is new: headers, metadata, class, encryption, website redirect, and the lock (until when, if that is still to come, or a legal hold). Tags stay by themselves (*tried*). A copy also loses its access list (*read*), so a public file would silently become private: the engine reads that list before and sends it along. If it may not read it, there is a warning.
- *A lock* that the key may not set again makes the service refuse the copy, so that file has `failed` and stays as it is. `HeadObject` leaves a lock out without a word if the key may not see it (*read*). So if the bucket has Object Lock, the engine asks for the lock of the first object by itself, and a refusal ends the change with `remote_denied` before anything has happened. If the key may not ask that of the bucket, the question says that locks can be lost.
- *Conditions:* the original and the target both have the ETag that was looked at. If not, the engine looks again, five times, then `changed`. The try-out of `objects.md` gets one more step: a copy onto itself with a wrong `If-Match`. If the server ignores that, as the one of rclone does (*tried*), and the bucket keeps no versions, what another program saves meanwhile can be lost. So nothing is changed until somebody has said "Do it anyway" (`unprotected`) to this: `This server does not protect files that somebody writes meanwhile, and this bucket keeps no old versions. Do not write to "site" until this is done.` A look at properties writes nothing, so there may have been no try-out yet. Then the change begins with it, and ends with `not_supported` before the first file, with the same button.
- *Above 5 GB* the copy goes in parts, with our own code, whose id is saved first. rclone's `SetTier` loses the type, the headers and the tags there (*tried*).
- *How far it is* is the last name in the order of the lists, saved after each 1,000 objects, because no list shows the headers. In a bucket that keeps versions the question says: `The bucket keeps the old state of each file too, and that takes up space.` Archived objects cannot be copied and have `failed`.
- *The class.* The names come from rclone's list for the provider. For an archive: `Nobody can open these 120 files any more before they are restored, and that can take up to two days. The service charges for the move, for a minimum time, and for every restore.` For every other class: `The service charges for the move, and in some classes for a minimum time.` The number of requests is shown, and never money.
- *Restoring* (`RestoreObject`) asks for days and speed: `The service charges for this, and more if it has to be fast.` It is done when the service has accepted it; the properties show "Being restored", and later until when. A repeat is harmless: 409, or the days count anew (*read*).
- *Public.* `Everybody in the world can read these files, without an end, until you take that back here.` It is `PutObjectAcl` with `public-read` or `private`. After `private`, the engine reads one byte without the keys: if a rule of the bucket still opens the file to everybody, it has `failed` with that reason. Most new buckets know no access lists: `this bucket has no access lists, so single files cannot be public; share a link instead`. If the list names single users, the change is refused, because it would drop them. "Put back" works for headers and metadata as for permissions. Not for the class, because that would cost again.

### Bucket settings, and the web address
- *Keep old versions.* On: `From now on this bucket keeps every old version, and the service charges for them until you delete them. You can stop this later, but the bucket never becomes one without versions again.` AWS asks to wait 15 minutes after that, because the change is not everywhere at once (`objects.md`). So the time goes into the table `buckets` before the request goes out, for each connection to this bucket. Until then our deletions go on by copy, a change of headers takes the bucket for one without versions, and "Put back" says: `This bucket keeps old versions only since 14:05. Try again after 14:20.` Off: refused with `in_use` as long as the trash of any connection to this bucket has something that only a version keeps, because a new file with the same name would destroy it.
- *Unfinished uploads.* Number, size, age. "Delete them" asks for the age, 7 days unless the user chooses 1 or 30. Only those go that the user has seen, and whose newest part (`ListParts`) is older than that too, because the list has only the time of the beginning, and a backup can run for days. The question says: `Uploads of other programs that stand still for 7 days are deleted too, and begin again.` Those whose name is in our table `uploads` stay. Afterwards the engine lists again, because parts that are on their way can stay (*read*): up to three rounds.
- *A new bucket* gets a name, and at AWS a region. It is private, and all else is what the service gives. Its rules, and whether it is public, are only shown.
- *The web address.* A connection to FTP, SFTP or WebDAV can have an address under which its root is on the web. "Copy web address" joins it with the path, and says that nobody has asked whether the file can be read there. Only `https://` and `http://` count, and none with a user or password in it.

## 4. What there is already

**In rclone.** `PublicLink(ctx, remote, expire, unlink)` exists in 25 services and 5 wrappers (*read*). It is not enough:
- *`unlink` is looked at by only five of the services:* Jottacloud, Yandex, kDrive, Gofile, Pixeldrain. All others make a link: "take back" at Google Drive has published the file (*tried*, with a fake of the service). Four of the five return a link that is there as if it were new, and kDrive changes its end without a word (*read*, `kdrive.go:1155`). After a rename, taking back at Pixeldrain says "not found", and if the server does nothing, there is no error (*tried*).
- *`expire` is ignored without a word* by B2, Box, Drive and many others (*read*). At Dropbox, if the plan allows no end, the link has none, and nobody is told (*tried*). At S3, more than 7 days become 7 (*tried*).
- *An existing link comes back* with its old settings at Dropbox (*tried*), Box and Seafile (*read*).

So rclone's function is used only for B2, where it changes nothing at the service. The others get requests of our own, through the client that rclone has opened, as for S3 today. The libraries of Google and Dropbox send each of them once (*read*).

| Service | The client in rclone | Requests |
|---|---|---|
| S3 | `Backend.S3().Client` | `s3.NewPresignClient(client).PresignGetObject`. Against the S3 server of rclone, which checks signatures, the link has opened the file without keys, but no other file, and nothing after its end. Names with `ş`, `+`, `%`, `?` and `//` work (all *tried*) |
| Nextcloud, ownCloud | `callDAV` with `RootURL`, as `nextcloudVersion` does | `POST`, `GET`, `DELETE` of `/ocs/v2.php/apps/files_sharing/api/v1/shares`, with `OCS-APIRequest: true`, `shareType=3`, and `permissions` 1, or 4 for uploads (*read*) |
| Google Drive | field `svc`, `*drive.Service` | `Permissions.Create`, `List`, `Delete` |
| OneDrive | field `srv`, `*rest.Client` | `createLink`; `GET` and `DELETE` of `permissions`. 200 in place of 201 means that it is an old link (*read*) |
| Dropbox | fields `sharing` and `srv` | `CreateSharedLinkWithSettings`, `ListSharedLinks`, `RevokeSharedLink`; `ListRevisions`, `Restore` |
| Box | field `srv`, `*rest.Client` | `PUT` with `shared_link`, and with `null` to take it back (*read*) |

For versions, rclone can only show those of S3 and B2 as files with other names, for a whole connection (`versions`), and that option shuts out everything of `objects.md`. It cannot put one back. The content of a version is one `GET` at each service: `GetObject` with `VersionId`, the address of the version at Nextcloud, `versions/{id}/content` at OneDrive, `files/download` with `rev:` at Dropbox (*read*).

**In the engine** (*read*): `bucket.versions`, `head`, `copyOnce`, `copyInParts`, `keepsVersions`, `askVersioning`, `days`, `abort` and the try-out in `transfer/store_s3.go`; the copy of a version in `hide.go`; `Rights`, `open` and `openedOnSFTP` in `rcl/rights.go`, for files only; `FTPConnection.Send`, `CutFTPFacts`; walks without links in `erase_disk.go`, `erase_sftp.go` and `erase_ftp.go`; `Redactor.Add`; the trash with `replaced`; `Restore` for a whole transfer. `s3test` knows versions, tags and archives, but no `If-Match` for the target of a copy, no access lists, no list of unfinished uploads and no signature. `testcloud` stands for Google, OneDrive and others, and lets a test answer for a host (`Handle`).

## 5. The API, the commands, the screens

| Route | Result |
|---|---|
| `GET /v1/connections/{id}/links?path=&kind=` | `LinksAt` |
| `POST /v1/connections/{id}/links` `NewLink`; `POST …/links/remove` `{path, kind, link}` | 201 `SharedLink`; `LinksAt` afterwards |
| `GET /v1/links?connection=&path=` | our own list (`MadeLink`), asking no service; with a path, those at, below and above it |
| `POST /v1/links/{id}/look` `{link}`, `/remove`, `/forget` | asks the service about an unclear one, or says which `link` it is; takes one back, wherever its thing is now; takes the row off the list and touches no link |
| `GET /v1/connections/{id}/versions?path=` | `FileVersions` |
| `POST /v1/connections/{id}/versions/save` `{path, version, folder, name}` | 201 `{file}` after the last byte; `folder` and `name` can be left out. It stops if the client goes away |
| `POST /v1/connections/{id}/versions/restore` `{path, version, seen, beside}` | the entry as a list shows it. `seen` is the id of the current version that the user has seen |
| `GET /v1/connections/{id}/properties?path=&kind=` | `Properties` |
| `POST /v1/transfers` with `operation: change` and `change` | as for every transfer; `POST …/restore` gives the old properties back |
| `GET /v1/connections/{id}/bucket?path=`; `POST …/bucket/versions` `{path, keep}`, `…/bucket/unfinished/remove` `{path, days, seen}`, `…/buckets` `{name, region}` | `Bucket` afterwards |

| Command | What it does |
|---|---|
| `filebridge share ID:PATH [--for 1d \| --no-end] [--password] [--company] [--upload] [--yes]` | shows the sentence, asks, and prints the address. Without `--for` it is one day, and where no end is possible, it wants `--no-end`. `--password` asks for it at the terminal, or reads one line without one |
| `filebridge links [ID \| ID:PATH \| look LINK [OURS] \| forget LINK]`, `filebridge unshare ID:PATH [LINK]` | our list, or everything at one thing; takes back. If there are several and no `LINK`, it lists them and changes nothing |
| `filebridge versions ID:PATH`, `filebridge versions save ID:PATH VERSION [FILE]`, `filebridge versions restore ID:PATH VERSION [--beside]`; `filebridge chmod MODE ID:PATH… [-r] [--folders MODE]` | `MODE` is `644` or `u+x,go-w`. `filebridge info ID:PATH` of `browser.md` shows what is there |
| `filebridge set ID:PATH… [-r] [--type T] [--header "NAME: VALUE"] [--metadata K=V] [--class C] [--public yes\|no] [--unprotected]`, `filebridge thaw ID:PATH… [-r] --days 7 [--speed standard]`; `filebridge bucket ID:BUCKET [versions on\|off \| unfinished [--delete --older 7d]]`, `filebridge mkbucket ID:NAME [--region R]` | `set --unprotected` is "Do it anyway" |

Without a terminal, everything that makes something public or costs money needs `--yes`: a script must not publish by accident. The sentences are in both clients, and a test compares them.

**The screens.** *Share* is a dialog, `Share "report.pdf"`. The sentence comes first and changes with the choices: `Everybody who has this link can open the file, without signing in, until 4 January 2027, 10:30.` Then, where it is so: `Nobody can take this link back before that. It only ends earlier if you delete the key of this connection at the service.` `The link is for the name: who opens it gets the file that has this name by then, also a new one after you have replaced, renamed or deleted this one.` And: `The service can charge you for each download.`
- *Works for:* 1 hour, 1 day, 7 days, 30 days, "Until I take it back"; only what is possible. 1 day is chosen at first. Where no end is possible, nothing is chosen, and "Make link" waits for a click on "Until I take it back". *Who:* "Everybody with the link", "People in my organization". *Password.* For a folder: "Others can only put files in". "Make link", and then the address with "Copy link" and "Take back". The dialog says that closing it leaves the link as it is. Links that are there already stand above the choices, with their end.

*Shared* is a page beside the trash: name, folder, connection, until when, "Take back". What is unclear comes first, and a row whose link has ended goes by itself. A link that nobody can take back has no button. Before a connection is deleted, the question says how many of its links go on working; their rows go with it. A link whose thing was deleted has "In the trash" beside its name. *Old versions* is a dialog with time, size, "Current", "Replaced by filebridge", and in each row "Save to this computer…", "Put back", "Save beside". The question for "Put back": `The file gets the content of 1 December, 10:30. What is in it now becomes an old version.` *Details* gets the nine ticks of the permissions with the octal number beside them, or the headers as a table. For several things, a tick that differs is grey, and stays as it is unless somebody touches it. If `browser` has not built this window yet, slice 6 begins it.

**Errors,** in the form of `engine.md`. There is one new code, `not_supported` (422): the service or this connection cannot do it, and the same request never works.

| Code | Texts |
|---|---|
| `not_supported` | `Dropbox has made this link without an end, because your plan has none, so filebridge has taken it back; nothing is shared`<br>`this bucket does not keep all versions any more, so the content of now would be lost; use "Save to this computer"` |
| `remote_error` | `the link was made, but without a password, and filebridge could not take it back; end it on the page of the service, in the settings of "report.pdf"`<br>`nobody knows whether the link was made, because the service has not answered; look again in two minutes` |
| `remote_denied` | `the service does not open "report.pdf" through a link: the server says "…" (AccessDenied)`<br>`these files can be locked, and this key may not see that (s3:GetObjectRetention, s3:GetObjectLegalHold); give the key that right` |
| `changed`; `bad_request` | `somebody has saved "report.txt" since you have looked, so nothing was put back; look at the list again`<br>`without the right to open folders (x), nobody could get into them any more; leave it to the owner` |

## 6. The contract

New files: `internal/wire/services.go`; `internal/links` (the list and its rules, without rclone); `internal/rcl/share` (one file for each service); `versions.go`, `bucket.go`, `change.go` and one `change_….go` for each kind of server in `internal/rcl/transfer`; `internal/rcl/dav_versions.go`; `internal/queue/change.go` and `links.go`; `services.go` in `internal/engine` and `internal/api`.

**What changes in existing files,** and nothing else:
- `wire.Connection` gets `Can []string`, by type and options, without a question to anybody: `links`, `rights`, `object`, `bucket`. `api.Config` gets the field `Services`, and `New` its routes, as with `Volumes`.
- `wire.Operation` gets `change`. `NewTransfer` and `Transfer` get `Change *Change`, and `Transfer` also `Back`, the number of things that can get their old properties back. In the queue it is one more case in `Create`, `Restore`, `Retry`, `Remove`, `Items` (which must not say "moving") and `moveItem`, with `items.how` = `change`. `target_path` is the source again: an empty one is the root and would hold up everything. A folder is a `tree`: a `folder` is in no number of a transfer. In `order.go`, `use` and `openItems` take it for something that goes away, and it holds up others no more than a relocation.
- `moveTrash` and the end of a replacement in `replace.go` call `moveLinks` in `queue/links.go`, for rows with `follows`. Where `erase.go` takes an entry off the table, and in `connection.Service.Delete`, the rows go too.
- `transfer.Files` gets a field `Since func(ctx, connection, bucket string) (time.Time, error)`, which reads the table `buckets`; `way` in `store.go`, "Put back" and `Change` ask it. That comes with slice 10.
- `connections.md` gets "a link that filebridge has made" in its list of what depends on a connection, so another user is `in_use`.
- `queue.Files` stays as it is. The queue asks with a type assertion for `Changer`. A layer without it refuses the operation, so nothing gets past `ownFiles` unseen.

```go
// ---- package links ----

// Servers is what the list needs from the services. internal/rcl/share implements it. Every request is sent once. The errors are
// wire.Errors; errors.ErrUnsupported means that the connection has no links.
type Servers interface {
	// Offer says what a link can be. It asks the service only where that has rules of its own.
	Offer(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.LinkOffer, error)
	// Find lists the links of a thing and those of the folders above. known is false if the service has no such list.
	Find(ctx context.Context, at wire.Location, kind wire.EntryKind) (own, above []Found, known bool, err error)
	// Make returns what the service has made of a wish, which can be less safe. sent: a request can have arrived in spite of err.
	Make(ctx context.Context, at wire.Location, n wire.NewLink) (made Found, sent bool, err error)
	// Remove takes a link back. at is where the thing is now. nil: a look afterwards has shown the thing without the link.
	// path_not_found: the thing or the link was not found, and nobody knows whether the link still works.
	Remove(ctx context.Context, at wire.Location, kind wire.EntryKind, ref string) error
	// Account names the one who is signed in: the user name, or the id that the service gives.
	Account(ctx context.Context, connection string) (string, error)
}

// Found is a link as the service shows it. Ref is what Remove needs, such as the ids of the file and of the permission at Google.
// It never has the address: for Dropbox it is the id of the file and a hash of the address, and Remove lists the links again.
type Found struct {
	wire.SharedLink
	Ref string
}

// ---- package queue ----

// Changer is what a connection needs for the operation change.
type Changer interface {
	// Change gives one thing, or everything in a folder, other properties. It follows no link, and leaves everything below a trash
	// alone. What has the properties already gets no request, so it can be called again after it has ended at any point. nil means
	// that a last look has found nothing that is different, except for what on.Failed has named. errors.ErrUnsupported: this
	// connection has no such properties. path_not_found: the thing is gone. A Refused error: nothing has happened, and the next try
	// gets the same answer. Every other error: a part can be done.
	Change(ctx context.Context, c Change, on Changing) error
}
type Change struct {
	At    wire.Location
	Kind  wire.EntryKind
	To    wire.Change
	After string                        // from Reached; everything up to there is done
	Back  func(part int) ([]Was, error) // if set, things get back what Was has, where they still have what is in To, or a folder both
}

// Changing gets the news, one call at a time. If a function returns an error, Change sends nothing more and ends with it.
type Changing struct {
	Was     func(list []Was) error       // what up to 1,000 things have, before the first of them changes; the queue numbers the parts
	Reached func(after string) error     // only where the lists of the server have a fixed order
	Moved   func(p wire.ObjectProgress)  // how many there are and how many are done; also a sign that the server answers
	Failed  func(path string, err error) // one thing that the server refuses; the others go on
	Parts   func(key, id string) error   // before the first part of a copy in parts, and with "" after its end
	Warn    func(text string)
}
type Was struct {
	Name, Mode        string // the name counts from the chosen thing
	Headers, Metadata map[string]string
}

// ---- package wire, for the API and the screens. In JSON each field has its name in small letters, with _ between words ----

type LinksAt struct {
	Offer        LinkOffer
	Links, Above []SharedLink
	Known        bool // false: the service has no list, and Links has only ours
	Deleted      int  // what our trash has inside of a folder; a link would open that too
}
type LinkOffer struct {
	Refused                        *ErrorPayload // why there can be none, or null
	Opens, Also                    []string      // anyone, company; up to ten other files that it opens too
	Longest, More                  int64         // seconds, 0 for no limit; how many files there are besides Also
	MayEnd, MustEnd, WholeDays     bool
	Password, MustPassword, Upload bool // Upload: others can put files into the folder and see nothing
	Removable, OneEach, Pays       bool // it can be taken back; a new one ends the old one; each download can cost money
}
type NewLink struct {
	Path, Opens, Password string // Opens has no default
	Kind                  EntryKind
	Ends                  *time.Time // has to be there; null for none
	Upload                bool
}
type SharedLink struct {
	ID, Address, Path, Opens string // the address is "" where the service does not show it again
	Ends                     *time.Time
	Password, Upload         bool
	Warnings                 []string
}
type FileVersion struct {
	ID, Trash        string // Trash is the entry in our trash; that one comes back with POST /v1/trash/restore
	Size             *int64
	Time             *time.Time
	Current, Deleted bool // Deleted: the file was deleted then, so there is no content
}
type FileVersions struct {
	Versions        []FileVersion
	Complete        bool
	Kept            string        // yes, no, or "" if nobody knows
	Days            *int          // after how many the rules delete one; 0 for never, null if nobody knows
	PutBack, Beside *ErrorPayload // why that is not possible, or null
}
type Change struct { // Rights, or Object, or Thaw, or Version
	Inside bool                            // also everything in the folders
	Rights *struct{ Files, Folders *Bits } // null leaves the one kind as it is
	Object *ObjectChange

	Thaw        int    // restores archived files for so many days; 0 for no
	Speed       string // of that: expedited, standard or bulk
	Version     string // slice 9: this old version of one file becomes the current one, in parts
	Unprotected bool   // somebody has said "Do it anyway" to what can be lost
}
type Bits struct{ Set, Clear string } // octal; 644 is {"644", "133"}
type ObjectChange struct {
	Headers, Metadata map[string]string // only what changes; an empty value takes one away
	Class             string
	Public            *bool
}
```

`MadeLink` has `id`, `connection`, `path`, `kind`, `ends`, `created_at`, `unclear`, `removable`, `problem` and `in_trash`, as in the table below. `Properties` has `rights` (`mode`, `owner`, `group`, `has_list`) and `object` (`headers`, `metadata`, `class`, `classes`, `archived`, `thawing`, `until`, `public`, `locked`, `versions`, and `unsafe`: the sentences about what can be lost, for the question). `Bucket` has `name`, `region`, `versions` (`on`, `off`, `never` or empty), `since`, `rules`, `public` and `unfinished` (`count`, `bytes`, `complete`, `oldest`, `ours`, `seen`).

```sql
-- Slice 1. Every link that filebridge has made. The addresses are in no table.
CREATE TABLE links (
	n INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
	connection TEXT NOT NULL, account TEXT NOT NULL, -- who was signed in; '' if nobody can take it back
	path TEXT NOT NULL, kind TEXT NOT NULL, -- where the thing is now, also in the trash
	follows INTEGER NOT NULL, -- 1 if the link belongs to the thing, 0 if to the name, as in object stores
	ref TEXT NOT NULL DEFAULT '', removable INTEGER NOT NULL, -- see links.Found
	ends INTEGER, created_at INTEGER NOT NULL, -- NULL for never
	unclear INTEGER NOT NULL DEFAULT 1, -- until the service has said how it has ended
	asked TEXT NOT NULL DEFAULT '', -- as long as it is unclear: JSON with the wish, without a password, and the refs that were there
	problem TEXT -- JSON; why the last try to take it back has not ended
) STRICT;
CREATE INDEX links_by_place ON links (connection, path);
-- Slice 6. wire.Change as JSON; the transfer whose old properties this one gives back, or 0; and what things had before, 1,000 in a
-- part, packed with gzip. items.seen gets a field for how far a change is.
ALTER TABLE transfers ADD COLUMN change TEXT;
ALTER TABLE transfers ADD COLUMN gives_back INTEGER NOT NULL DEFAULT 0;
CREATE TABLE was (item INTEGER NOT NULL, part INTEGER NOT NULL, list BLOB NOT NULL, UNIQUE (item, part)) STRICT;
CREATE TRIGGER items_gone AFTER DELETE ON items BEGIN DELETE FROM was WHERE item = old.n; END;
-- Slice 10. When filebridge has switched the versions of a bucket on. The place is the address of the server and the name.
CREATE TABLE buckets (place TEXT PRIMARY KEY, versions_since INTEGER NOT NULL) STRICT;
```

## 7. Slices

Each one is useful without the next. 4a, 6, 10 and 11 need nothing of the ones before.

| | What | Files, lines | The tests that prove it |
|---|---|---|---|
| 1 | Links to S3: table, page, dialog, commands | 45, 2,500 | the engine ends before and after each step. No address in the database, the log and the errors, after a run with `--debug`. With the S3 server of rclone: opens without keys, not after its end, and a refused one is not handed out |
| 2 | Nextcloud and ownCloud; taking back; rows that follow; the questions at a deletion, a copy into a shared folder and for a folder with a trash | 35, 2,200 | every request fails, loses its answer or arrives late, and the engine ends after each: the server has no link that the list does not have, and none of somebody else is gone. Two new links. A server that forgets the end or the password. Rename, delete, put back, with crashes: the list has the right place. Another user signs in: no row goes. Shared, then deleted inside: the question says it. Nextcloud in a container |
| 3a | Links: Google Drive, OneDrive and SharePoint | 14, 1,200 | the same with `testcloud`: an old link comes back, taking back does nothing |
| 3b | Links: Dropbox, Box | 12, 1,000 | the same; the plan has no end |
| 3c | Links: B2 | 8, 500 | names that begin the same. A list of every `PublicLink` of rclone, so that an upgrade cannot add one unseen |
| 4a | Old versions: the list, "Save to this computer"; S3, Nextcloud, our own | 30, 1,700 | the bytes are those of the version, also of a deleted file. Broken off at every point: no half has a real name, and none is left after the next try |
| 4b | "Put back", "Save beside", with a copy that keeps everything | 20, 1,500 | somebody saves, or switches the versions off, between any two requests: with versions on, no content is ever gone. Lost answers. A deleted file. A version that was public once. Two contents of one second at Nextcloud |
| 5 | Old versions: OneDrive, SharePoint, Dropbox | 12, 900 | the same with `testcloud` |
| 6 | The operation `change`; permissions over SFTP and on this computer; putting them back | 45, 2,900 | killed at every request and begun again, then put back: the tree of the beginning. The same after a cancellation inside of a folder that gets and loses bits. A link to a private file outside stays. 100,000 files. One that cannot be changed, and "Try again". Put back after somebody has changed one; removed meanwhile |
| 7 | Permissions over FTP | 10, 700 | vsftpd, ProFTPD, Pure-FTPd; one that shows no bits; links |
| 8 | Headers, metadata, class | 30, 2,400 | all that an object has is compared before and after, also in parts, public or locked, and with a key that may not see locks. Somebody writes between look and copy. A server without conditions: nothing changes before the yes. Killed in the middle of 10,000 objects |
| 9 | Archive, public files, large versions | 20, 1,400 | asked twice; no access lists; `private` where a rule of the bucket opens the file; an id of parts that a crash has left |
| 10 | Bucket settings | 25, 1,900 | an upload of ours stays, and an old one of somebody else with a new part. Versions stay on while the trash of a second connection needs them. For 15 minutes nothing relies on them, also after a restart |
| 11 | The web address | 12, 500 | names with every kind of character; an address with a password is refused |

## 8. Risks and open questions

**Accepted risks**
- *S3 and B2:* a link that is out stays out until its end. Who replaces the file shows the new content to everybody with the link.
- *A file that a copy of filebridge replaces:* where the link belongs to the thing, it goes on opening the old version. A new link helps.
- *Our list has only our links,* and knows only what filebridge has moved. So a deletion does not know of a link that was made on the page of the service, or whose thing another program has renamed. Programs that delete in a mounted folder ask nobody.
- *Permissions over SFTP by name,* for files that cannot be opened: somebody can put a link in their place in the moment between the look and the request.
- *A late copy onto itself* can bring headers back that another change has replaced within two minutes. The content is the same, because the condition has its ETag.
- *Two contents of one second and one size at Nextcloud:* nobody can see that "Put back" loses the newer one.
- *Versions that somebody else has switched on:* nobody knows since when, so the 15 minutes count only for filebridge.

**To find out first**
1. Dropbox: rclone asks for `sharing.write` at the sign-in, and the list of links needs `sharing.read` (*read*). rclone itself uses that list, so it may be allowed. Without it, Dropbox cannot be offered.
2. Do links at Dropbox, Box, OneDrive and Nextcloud survive a rename?
3. ownCloud: its address for versions, and whether its newest product still has these requests for links. MinIO, Ceph, R2: `If-Match` for the target of a copy, and a copy onto itself with `REPLACE`.

**For the owner**
1. Slices 3a, 3b and 5 are built against a fake. Who has accounts at Google, Microsoft, Dropbox and Box for a try by hand?
2. 1 day as the first choice, or 7 days? Shorter is safer where nobody can take a link back.
3. May a deletion take back the links of a thing without a tick, only with a sentence? It would be safer, but putting the file back does not bring the link back.
4. Shall filebridge keep only the last 5 replaced versions of a file, as Mountain Duck does? It would be the first time that something is deleted without a question.
5. Is it right to leave out access lists for single users, access logs, MFA delete, website settings and the change of lifecycle rules, and to leave the links of Jottacloud, Yandex, kDrive, Gofile and Pixeldrain for later?

## 9. What slice 1 has

`filebridge share` makes a link to a file in S3, and `filebridge links` lists those that still work. Of the types, the interface and the routes in sections 5 and 6 there is what S3 needs, and the next slice adds its part:
- *Types:* `LinksAt` without `above` and `deleted`; `LinkOffer` without what only other services have (`also`, `more`, `may_end`, `whole_days`, `password`, `must_password`, `upload`, `one_each`); `NewLink` and `SharedLink` without `password` and `upload`; `MadeLink` without `unclear`, `problem` and `in_trash`. The API refuses a field that it does not know, so nobody believes in a password that no link has.
- *New:* `LinkOffer.key_ends`, for a key that ends at a time that nobody knows. The library knows the end of a key that it has got itself for a role, and then `longest` is the rest of its life.
- *`links.Servers`* has `Offer` and `Make`. S3 has no list of links and cannot take one back, so `Find`, `Remove` and `Account` come with the first service that can. `Make` needs no `sent`: after an error, nobody has the address.
- *Routes:* `GET` and `POST /v1/connections/{id}/links`, and `GET /v1/links`. *Commands:* `share` with `--for` and `--yes`, and `links`.
- *The table* `links` is the whole one. A row is there with `unclear` = 1 before the link is tried out, and gets 0 before anybody gets the address. No list has it until then, and an engine that finds such a row at its start deletes it. But it counts for whoever leads the connection somewhere else, because the address can be one of the old place, and none begins between that look and the change (`Count` and `saving`). If the client goes in the moment of the answer, the list has a link that nobody has got, until its end. **The next slice has to change that** for links that a service makes itself: `alive` in `internal/links/links.go`.
- *Two at a time for one thing* do not wait for each other. In S3 they do not know of each other either.

**Making one.** The engine asks for the file (`HeadObject`), signs the address, and reads the first byte through it with a request that has nothing but the address. What the service answers to that decides, and a yes without the byte is none. An empty file has no first byte, so 416 is a yes too, but only if the service says that nothing is in the file. A yes with another `ETag` than the file has is a page of somebody else, such as the one for signing in to which a proxy leads everybody without the key. If neither has an `ETag`, the size and the time of the last change have to be the same. If the connection asks for a bucket where the requester pays (`requester_pays`), the address says so. The end of the link is read from the address itself.
- *The end is never later than asked for,* and up to three seconds earlier, because a signature counts whole seconds. If it is up to ten minutes later than what is possible, the link gets the last end that is possible: a browser on another computer can have a clock that is a bit wrong, and a key that was good for one hour is good for 59 minutes a moment later. Everything later is refused.
- *The same link twice.* Two links to one file that are made in the same second and end at the same time have the same address (*tried*). The list has both.

**Refused** (`not_supported`), before the service is asked: everything but S3, a connection without an access key, a whole connection, a bucket, a folder, something in a trash, and a connection with one of the options `sse_customer_key`, `versions`, `version_at`, `version_deleted` and `directory_bucket`. If nobody has said whether a name is that of a file, the engine finds out.

**The sentences** before the question are the same in both clients: `ui/src/lib/links.cases.json` has them for the tests of both.

**The screens.** "Share…" is in the menu of a file if `can` of its connection has `links`. Of the lengths there are 1 hour, 1 day and 7 days; if a temporary key ends before that, its last end takes the place of the longer ones. What a link into the own network means is said when it is made, because only the finished link shows it. Who closes the dialog before the answer gets no link. The page "Shared" has no filter and no buttons, because nobody can take a link to S3 back. It reads the list every five seconds.

**Removing a connection** takes its rows along. `filebridge connections rm` and the question of the screens say how many links go on working, and until when. Nobody has to wait with that until a silent service has answered: a link that is just being made finds its row gone, and nobody gets it. Nobody gets it either if the connection leads somewhere else by then: `changed`, because its path means another file there.

| Test | What it proves |
|---|---|
| `internal/acceptance/links_test.go` | with the program and the S3 server of rclone, which checks signatures: the link opens the file without a key, no other file, and nothing after its end. A refused one is not handed out. The engine is killed at each request and after the answer: the next engine lists every link that somebody has got, and none that was never answered. No signature is in the database, the log of `--debug`, an error or an answer after the first |
| `internal/links` | the engine ends while the service is asked, the client goes, somebody removes the connection, the database is full, the service makes less than was asked for: nobody gets the address, and nothing is left |
| `internal/rcl/share` | names with every kind of character; the service refuses, fails, is silent, closes the connection or repeats the address in its answer; temporary keys |
| `ui/src/screens/files/share.test.tsx`, `shared/shared.test.tsx`, `ui/e2e/fake.share.spec.ts` | nothing is shared before the sentence and a click that was meant for it; the address is not lost while the dialog is open, and is in no list; a lost answer; a list that is old says so |
| `internal/engine`, `internal/api`, `cmd/filebridge` | what is refused, and with which reason; the routes; the question, and that nothing is shared without a yes |

## 10. What slice 4a has

`filebridge versions` lists what S3 or a Nextcloud has kept of a file, and what filebridge itself has replaced. `filebridge versions save` puts one of them into a folder of this computer. The dialog "Old versions…" of the screens does both.
- *Types:* `FileVersions` without `put_back` and `beside`, which come with slice 4b. New is `refused`: why the list has only what filebridge itself has replaced. The service is another one, the server has no such list, the connection has one of the options `sse_customer_key`, `versions`, `version_at`, `version_deleted` and `directory_bucket`, or the address of a Nextcloud has no `/remote.php/dav/files/<user>/`. A server that cannot have a list is not asked at all, so what was replaced on it can be seen while it is off. For WebDAV, the address says that: that of a Nextcloud has `/remote.php/` in it. A file in the folder of a volume is looked for at its server.
- *`Connection.Can` has no word for versions,* because every connection can have a file that filebridge has replaced.
- *Ids.* In S3 that of the version. What was written while the bucket kept no versions has the id `null` there, and what comes later takes its place, so ours is `null-` and the ETag. At Nextcloud the one that it gives, and for the content of now the ETag. So an id always means one content, and slice 4b can use it as `seen`. For what filebridge has replaced, it is that of the entry in the trash.
- *The order:* the content of now, or the deletion if that is the last thing that has happened, and then the newest first. S3 says the order itself. What filebridge has replaced is mixed with the rest by its time. An entry of the trash of which nobody knows whether the file has got there is left out: the file can still have its name. So is one in whose place an erase has found something else, because from then on the trash shows that.
- *`kept`* is what the bucket says for this name, also with the exceptions of MinIO. If one with a `*` or `?` can be about it, that is not known. Nextcloud keeps versions unless that part of it is switched off. `days` comes from the rules for old versions of this name in S3, for which the list waits for five seconds at most. It is not known at Nextcloud, which thins them out by rules of its own.
- *No such file* is `path_not_found` in S3 and at Nextcloud, unless filebridge has replaced one there. At Nextcloud a deleted file is in the trash of the server together with its versions, and is not found.

**Saving.** The answer comes after the last byte. The request ends if the client goes, and then nothing stays. Only a file that has got its name a moment before stays, and it is complete.
- *The right bytes.* An answer of S3 has to name the version that was asked for, or the ETag of one without an id: a server that does not look at the version sends the content of now. At Nextcloud the size has to be the one in the list, which is read once more before. What is in the trash must have the size and the time that it had when it got there, because a program can still have it open and write into it, and is looked at once more after the last byte. An FTP server that has only lists for people, and no command for the time, says too little about it, so there only the size counts. If nothing is there while nobody knows how a move of the folder around it has ended, the error says that, and not that the version is gone. An error says what is wrong: the connection, the content, or the folder on this computer, which leads to the choice of another one.
- *The temporary file* is made anew by each try. One that a crash has left goes first, also if the version is gone by now, and nobody follows a link that has its name. Two for the same version wait for each other, also for different folders.
- *The name* loses characters at its end, before the time, if it would have more than 255 bytes. The time is that of this computer, and the file gets it too.
- *The folder* is `folder`, or `download_to` of the connection that was asked, or `XDG_DOWNLOAD_DIR` in `user-dirs.dirs`, or `Downloads` in the home folder. If it is not there, nobody makes it. A folder of the engine and one that shows a connection are refused, as for a copy.

**The dialog** is in the menu of every file. It saves one version at a time, at once and without a question, because nothing is replaced. The engine says no progress, and the save ends with the request. So the dialog cannot be closed meanwhile, only the save stopped, and the back button of the browser leaves it on its way. Saving can be the first request that meets a new key of the server, so the dialog asks about it, and saves the version after the answer. If the folder is not there, or nothing can be written into it, the error leads to the choice of another one, which holds until the dialog is closed. A file that was deleted has no row on the screens, so only the command finds its versions.

**The sentences** about a list are the same in both clients: `ui/src/lib/versions.cases.json` has them for the tests of both.

| Test | What it proves |
|---|---|
| `internal/acceptance/versions_test.go` | with the program: the engine or the command is ended before, in the middle and at the end of the content. No half has a real name, and after the next try nothing else is left. The versions of a deleted file. MinIO and Versity, with versions, without and suspended: the list is that of another client, and each version has its bytes |
| `internal/rcl/transfer/versions_test.go` | pages, orders, exceptions, rules and missing rights in S3. A server that sends another version, ends in the middle, or sends nothing more. A half and a link in the place of the temporary file, and four at once. Content that is damaged. A stand-in for Nextcloud, made after what we know of it and not compared with its sources: two contents of one second, the page of a proxy, the part for versions switched off, an ownCloud. What is in the trash, on this computer and over SFTP, FTP and WebDAV |
| `internal/engine/versions_test.go` | both kinds in one list; a file in a volume; the folder for downloads; what is refused, with the field that it is about |
| `ui/src/screens/files/versions.test.tsx`, `ui/e2e/fake.versions.spec.ts` | the version of the row and no other one is saved; one at a time; stopped, a lost answer, a version that is gone, a folder that is not there, a server with another key; the keys alone, also one that is held down; four widths; 1,000 versions |
| `ui/e2e/replace.spec.ts` | with the program: a file that a copy has replaced at an SSH server is saved here, and has its bytes |

No real Nextcloud was asked, and no bucket at Amazon.
