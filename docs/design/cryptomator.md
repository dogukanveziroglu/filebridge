# Vaults of Cryptomator

This design extends [lenses.md](lenses.md). The engine opens existing vaults, creates format 8 vaults and supports writes on storage with the required rename semantics. Object stores and vaults inside other vaults remain read-only.

A vault is a folder on any server that Cryptomator, Mountain Duck and Cyberduck open too, also on a phone. For filebridge it becomes a connection that is built on another one: the server below has the sign-in, the gate and the disk. Three things are different, and most of this text is about them:
- **Where a folder is, only the server knows.** The tree is flat there. Each folder has a random id, and its content is in a place that follows from the id. In the folder around it there is an entry with its name, and in that a small file with the id. So a path costs one question for each folder on it, and somebody else can give a folder another name while we work in it.
- **One step of ours is several at the server,** and others can see what is between them.
- **Other programs write into the same vault,** and they delete for good.

**The rules,** beside those of `lenses.md`:
1. After each single request to the server, a thing is there under exactly one name, the old or the new one. Never under two: the apps delete a folder with everything in it, and then it is gone under the other name too. Only a file that is being replaced can be without a name for a moment, as on every server.
2. No id that was read before counts when something is changed. It is read again right before that.
3. What was deleted through filebridge is never at a place that the apps delete along with something else.
4. Nothing at the server is changed because somebody has looked at it.

## What the server has

| Path in the folder of the vault | What it is |
|---|---|
| `vault.cryptomator` | which format, which cipher, how long names can be. Signed with the keys. Format 7 has none |
| `masterkey.cryptomator` | the two keys, wrapped with the passphrase |
| `d/XX/YYY…` | the place of a folder. `XXYYY…` is a hash of its encrypted id. The root has the empty id |
| `d/XX/YYY…/dirid.c9r` | the id of the same folder once more, encrypted. Only to repair a vault |
| `d/XX/YYY…/NAME.c9r` | a file. Or a folder with `dir.c9r` in it (a folder, with its id in plain letters) or `symlink.c9r` (a link) |
| `d/XX/YYY…/HASH.c9s/` | anything with a name of more than 146 bytes: `name.c9s` has the long name, beside `contents.c9r`, `dir.c9r` or `symlink.c9r` |
| `.filebridge-trash/ID/` | ours, see "The trash" |
| `d/XX/YYY…/fb-ID.partial` | ours: something that is not complete. The apps do not show it (*tried*) |

**What the description leaves open,** and what the program does (*tried*):
- `dirid.c9r` has the id of the folder in which it is, not of the one around it. In the root it is a head with an empty part behind it. No other file has such a part: the program then says that the file is empty, also if there are 32 KiB in front of it. For us that is damage.
- The names of the copies `….bkup` are the first four bytes of the SHA-256 of the file.
- The MAC in `masterkey.cryptomator` over the version is made with the second key. In format 8 the program does not check it, and neither do we. In format 7 it counts, because nothing else says which format it is.
- The command line takes a passphrase as it was typed. The apps bring it to the form NFC (*said*). So we try both.
- Names are only shown if they are in the form NFC, and shortened if they are too long. We call the others foreign too.

**Not public,** and so not built: the recovery key in words. The documentation says what it is, a form of the two keys, and somebody of the project has said in the forum how long it is, but nobody how words are made of bytes. The list of words is only in the source of the app, which nobody has read here. Asking the authors is the way. Until then see "The passphrase".

## The package

`internal/cryptomator` gets bytes, and an interface with four calls for small files. It knows no server, no queue and no rclone.
- *Contents.* `NewSeal` gives a file a key of its own, and its `Reader` gives the head and the parts. A `Content` only exists after the head was opened, and gives a part on after its tag was right. So nobody can write a part without a head, or get bytes that were not checked.
- *The random number of a part* is made of the content of the part, its place and the key of the file, with HMAC-SHA256. An upload has to give the same bytes each time that it is read (`lenses.md`, "The source of an upload"), and here each part has a number of its own at the server. With a list of random numbers, a source that changes between two readings would give two contents one number. With GCM that is worse than with rclone's cipher: it also gives away the key with which tags are made. This way, another content has another number, and to everybody without the key it looks random, so the apps notice nothing (*tried*). *Against it:* it is our own idea, although a known one (as in AES-GCM-SIV), and it costs a hash over the content.
- *So a lost answer costs nothing:* `SealLike` takes the head of a file at the server and gives the same file again if the content is the same. That is what `takeUp` needs, with `Turn.Head` 68. For a file of the apps it never fits, and then the copy is read back.
- *Not noticed,* because the format has no place for it: a file that was cut at the end of a part, if the server says the shorter size too; an older version of a whole file; another whole file or folder of the same vault under this name. That is so in every program for this format. If the size is another one than in the list, it is an error, and so is a part from anywhere else.
- *What the server still sees:* how many files and folders there are, their sizes and times, how long names are in steps of three bytes, and who asks for what after what. Not that two files in different folders have the same name, which it does see with rclone's cipher. Whoever has the two key files can try passphrases for as long as he likes, about 30 in a second with each processor of a PC (*tried*).

## The layer

A vault is no lens, although `lenses.md` had left room for one. A lens is a calculation: whoever asks it for the place of a path gets an answer without a server, seven places in the engine ask without a context, and what comes back has the same number of names as what went in. Here nothing of that is so. So **the lenses end at a vault as they end at a server**, and a layer of its own has its files: `inVaults` in `internal/engine/vaults.go`, at the same place as `onDrives`, behind `through` and `ownFiles`. It finds out where a thing is, and asks for that through `through` again:

```
queue, volumes, walks → through → ownFiles → inVaults → onDrives → rclone
                           ↑                    │ the place at the server
                           └────────────────────┘
```

- *What comes out of that by itself:* a vault in an encrypted folder, a vault in a vault (M174, for reading), an `alias` on a folder of a vault, a vault as a part of a `combine`, a vault on this computer (M131), and that the places of the engine and the folders of volumes stay out of reach. A test reads the same things in each of these places.
- *What is refused:* a `crypt` in a vault, because opening one means trying to write there one day, and `union`, `chunker` and `compress`, because rclone opens these itself.
- *What the lenses still know,* because it needs no server: `Depends` goes on below the vault, `Covers` is in "The queue", and `Past` knows the folder of a vault as it knows that of an encrypted one.
- All changes go through the unlocked vault connection. `through.readOnly` protects the underlying folder from direct writes. Its exception carries the id of the vault doing the work. `inVaults` checks storage capabilities. `Below` exposes reads and `Writes` supplies the narrowly scoped operations on the underlying storage.
- `internal/rcl/vaults` holds the open vaults, resolves names and coordinates operations with the queue. All three mounted-folder implementations use this layer.

## What came after this design

Previews, comparing, jobs, half files and the mounted folders of a Mac and of Windows were built later. The table below describes the read-only case. A writable vault can also receive files from a saved copy job (TestVaultAsJobTarget). The test checks that an existing file stays intact and a second comparison schedules no work.

| What | The answer |
|---|---|
| a preview, the details, a checksum | `Open` from any place: the head comes with the first bytes and is remembered for the last 32 files, and a part is given on after its tag was right. `Info` says `encrypted`, without what the server says about its own bytes, such as its hashes and its type |
| "Edit" on the screens | needs a place to save, so it is `cannot_write` before the file is opened |
| comparing two folders, a job | a vault can be the original. `Facts` says that nothing can be changed there, so it is never the side that changes. `Detail` gives the stamp of the stored file, which changes with every save, and no hash |
| a job that deletes at the other side | only what a complete list lacks. See "What a list proves" for what makes one incomplete |
| going on with a half file | begins anew, as from an encrypted folder: `Turn` opens a file from its beginning. Each part here opens by itself, so a later `Turn` could begin in the middle |
| a mounted folder on Linux, a Mac and Windows | is for reading, with `cannot_write` as the reason in `read_only`. All three fronts ask the same layer. What systems put into every folder, such as `.DS_Store` and `Thumbs.db`, is refused by the front as every other new file |
| names on a Mac and on Windows | names of a vault are in the form NFC, two that differ only in case are two, and a `:` or a `?` is allowed. The fronts do with them what they do with such names of a server |
| two mounted folders of one vault, or of its server | share the ids of the vault, so a folder costs its questions once |
| links to a file, old versions | `not_supported`: what the service has is not what the user sees |
| exports, a copy of the connection | an export has the folder and no passphrase. A copy of the connection has the same saved passphrase and key files |

## Where a folder is

`walk` goes from the root and reads one `dir.c9r` for each folder on the way. It keeps what it has read for each vault, with the time of the answer. That is only in memory, and never in the database, which has the paths that the user knows, as for every connection. The names in it are the encrypted ones, and all of it takes 32 MiB at most, which is enough for 100,000 folders: then it begins anew. So it does when a connection leads somewhere else.

- **To look at something,** an answer is good for 10 seconds, as with the look for a password. A volume keeps lists longer, by its own rules, and asks the layer when it asks at all.
- **To change something,** all ids on the way are read again, all at the same time. The old ones say what to ask for, so that costs one round trip and not one for each folder. If one of them is another one now, the walk begins there anew. Copies side by side into one folder share an answer that is less than 2 seconds old.
- **Somebody has given a folder another name.** Then the old path is `path_not_found`, as everywhere. If that happens between the answer and the request, a file gets into the folder under its new name. The apps do the same, for as long as they are open (*tried*: 11 seconds later still). Nothing is lost.
- **Never make an entry from an id that was remembered.** The program does that: folder `a` was renamed to `c` at the server, somebody made a new folder `a` in the app, and its entry had the old id. From then on, `a` and `c` were one folder (*tried*). If there is a `dirid.c9r` in the place, it stops at that, says that `a` exists, and leaves an empty entry `a` that it cannot delete (*tried*). So each place of ours has that file, although the documentation calls it optional. And a new folder of ours always has a new id.
- **An id that comes back on the way** is a circle, which only a broken or hostile server can make: `remote_error`, "“a” leads back to a folder around it". An entry is not signed, so everybody who can write at the server can let it lead to any folder, without the passphrase. Ten folders in each other with ten entries each, all of which lead to the next one, have no circle and 10,000,000,000 paths. So a way may go through one folder that has another entry too, and not through two (*tried:* 12 such levels are 6,000 lists for a search, and it ends). Which entry was there first is asked again after 10 seconds: a folder that somebody has given another name is no such thing. If two entries of one list have the same id, both are shown, with the warning "“a” and “c” are the same folder. What you delete in one is gone in the other. Copy what you need, and remove one of them with filebridge": we only take the entry away.
- **The first path of a vault costs what it costs:** five folders deep on a line with 20 ms, that is 0.4 s once over SFTP, and 0.16 s when the ids have to be asked for once more (*tried*). An id needs three ways to the server and back there: open, read, close.

*Against it:* a change reads small files that nearly always say the same. *Rejected:* to keep the ids and to look only at errors. There is no error: the place of a folder stays where it is when somebody renames it, and we would go on writing into the wrong one without a word.

## Several steps at the server

These are for servers that can give a file and a folder another name in one request: this computer, SFTP, FTP, SMB, WebDAV. `internal/cryptomator/steps_test.go` has each of them, with short and long names, and stops after each request: 42 operations at 185 places. Those that an app can see were also looked at with the program, and it shows what we show (*tried*).

"Long" is a name that is shortened. `T` is `fb-ID.partial`. **Bold** is the request after which the new state counts.

| What | Requests | Between them |
|---|---|---|
| new file, short | write `T`, **rename `T` to its name** | nothing to see |
| new file, long | make the folder `T`, write `name.c9s`, write `contents.c9r`, **rename `T`** | nothing to see |
| new folder | make its place, write `dirid.c9r` there; make `T` with `dir.c9r`, and `name.c9s` if long; **rename `T`** | a place to which nothing leads |
| rename or move, both names short | **rename the entry** | – |
| folder or link, short to long | bring `name.c9s` into the entry, **rename it** | one file more in an entry, which disturbs nobody |
| folder or link, long to short | **rename the entry**, delete `name.c9s` in it | the same |
| file, short to long | make `T` with `name.c9s`, rename it to the new entry, **rename the file into it** | an empty name, see below |
| file, long to short | **rename `contents.c9r` to the new name**, delete the old entry | an empty name |
| anything, long to long | the new entry with `name.c9s` as above, **rename the inner file into it**, delete the old entry | an empty name |
| replace a file, short | write `T`; old file into the trash, **`T` gets the name** | no file for a moment, as with every server. Where one rename can replace, that is one step |
| replace a file, long | the same inside of its folder `.c9s` | an empty name for a moment |
| delete | make the folder in the trash, with a `dirid.c9r`, **rename the entry into it** | – |
| put back | **rename the entry back**, or as "move" if its name is taken | as there |
| delete a folder for good | see "The trash" | – |

- *First the place, then the entry.* The apps do it the other way round. If they end in between, there is an entry that leads nowhere. They do not show it, say "exists" to a new folder with this name, and cannot delete it (*tried*).
- *An empty name* is a folder `.c9s` with only a `name.c9s`. The apps show the name and say "Input/output error" for it, also when somebody wants to delete it (*tried*). It is the price for rule 1. The other ways are worse: with a second entry for a moment, a folder is there twice after a crash, and whoever tidies up deletes both. If `name.c9s` is changed in place, the folder is not to be seen. So the empty name is there for one request, the queue has a row for it before it begins, and the next start removes it. We never remove one that no row of ours names, because an app can be making a file there: it makes the empty folder first too. An app that finds an empty name takes it for none and can make something with it. So after each rename into such an entry, also that of a new version, the layer looks whether something else is there as well. Then ours goes back, and the answer is that the name is taken: in one entry, nobody would find either of them. The same can happen to the entry that we leave behind. So it goes into the trash under a name that says where it was, and whoever deletes that folder, also the next engine after a crash, looks into it first and brings back what is not ours. Only the row of the queue leads to that folder. So a step is not over while nobody knows what is in it: without an answer about that, the queue asks once more, although the thing has its new name already.
- *The form of an entry depends on what it is.* A file with a short name is a file at the server, and everything else there is a folder. If an app puts something of another kind in the place of a thing right before our rename, no app could open that in the new form. So after a rename from a short name to a long one or back, the layer looks at the entry, and if it is not what was to be moved, it goes back.
- *Nothing unfinished is ever in an entry.* `name.c9s` and the content of an empty file are made in `.filebridge-trash/steps/ITEM/`, beside the new entry, and one rename brings each of them into it. Half of a file in the entry itself would stay there, and then the entry never again counts as one with only a name, which a later rename takes away.
- *After a crash* a retry reads the parent ids again. Before reusing a shortened entry, it needs a complete listing and an exact match for `name.c9s`. Only the name by itself permits a new rename. If the expected payload is already present, the layer asks the server where the previous rename ended. Once that is certain, what was prepared for the move goes, also if the queue only asks: it forgets the move after that answer. An unexpected file, a different name or an incomplete list stops the operation.
- *A folder never goes into itself.* The server stores the directories side by side, so it could accept a rename that loses the only path to a folder and everything inside it. Two names can refer to the same folder. Every attempt that can send a rename checks the folder id against the full chain of destination parents, including retries after an interruption. Another program can put the destination into the folder after that check. Then neither of them can be reached any more. So the layer reads the way to the new place again after the rename, and takes its own rename back if it no longer leads there or goes through the folder. Of two engines that do this to each other, the one that renames last sees it. An engine that ends between its rename and that look leaves it as it is. So does an app that moves the destination after the look, but the apps show the folder at its new place by then.
- *Nothing is replaced.* A rename to an entry that is there fails at the server: such a folder is never empty. For a file with a short name the rules are those of the server, as today.
- *No request in `d` names a folder of ours that another program can have open,* except for the entries themselves. Windows refuses to rename an entry in which a program has a file open. That is `in_use`, as today.

**Object stores** have no renames. In the first slice for writing they stay read-only: `cannot_write`, "filebridge does not write into a vault in an object store yet". New files and folders would be easy. But to rename a folder there, its `dir.c9r` has to be copied and then deleted, and that breaks rule 1 for a moment. `Relocate` writes down what it does, so it is possible, and has to be thought through on its own.

## The trash

It is one for the whole vault: `.filebridge-trash/ID/` beside `d`. *Not* in the place of each folder, as on every other connection. When an app deletes a folder, it deletes everything in the place of that folder, whatever it is, and with it a trash of ours (*tried*). `TrashFolder` answers with this folder for every folder of the vault. In each one there is also a `dirid.c9r` with the id of the folder from which the things come. Their names are sealed with that id, so `Below` needs it to find them. It also means that they can be opened as long as the vault can be, without our database.

- **Deleting a folder** takes only its entry away. What is in it stays in `d`, where nothing leads any more. That is one request for a folder of any size, and putting it back is one too. *Against it:* the check of the desktop app finds such places, and may offer to repair them. Then they come back under names of its own. Nothing is lost, but the user does not know why, so the README has to say it. *Rejected:* to move all places into the trash. That is one request for each folder, and after a crash half of them are away.
- **What an app deletes is gone** (*tried*), unless the system has a trash of its own. The README has to say that too.
- **Deleting for good.** A file goes as on every server. Of a folder, nothing goes before all of it is out of everybody's reach and proven to be what was there when the erase began: the same names, folder ids, sizes and times, with nothing missing and nothing new, and no other entry in the vault or its trash that leads to one of its places. Everything else is no reason to delete. Then all of it goes back, it stays in the trash and can be put back, and the answer says why. This is so because an app that had the folder open goes on working in it, and its user sees no error (*tried*). It saves files there, also with their old times, and takes folders out of it to where they live on.

  Besides the rules of [erase.md](erase.md), a folder has these states at the server. One request leads from each to the next one, so the next engine knows from the server alone what it may do:
  1. *Only its entry is in the folder of the operation.* The layer goes down through all places and looks for everything that keeps them: something saved after the deletion, by the clock of the server, a foreign file, a file without a time. It reads every `dir.c9r` in `d` and in the trash. An app can have made a second entry for one of the folders, see "Never make an entry". Then that place stays with what is below it, and only the rest goes.
  2. *`places-…` is beside the entry.* First comes the file `seen` in it, with a sum of what is in each place. Then the places come there, the deepest first, each with one rename. No app finds them any more. When all of them are there, the layer reads them once more and compares, and reads every `dir.c9r` of the vault again. Nothing was deleted yet. If `seen` is missing or of another version, nobody knows what was there, and that is a reason to keep everything. If the server has no room for it, the erase goes on without: the trash is mostly emptied because a disk is full. Only the next engine would need it, and keeps everything then.
  3. *The same folder is called `going-…`.* From this rename on, a part can be gone. The next engine deletes the rest without another look, and nothing goes back any more. Right before `going-…` is deleted, an empty second one comes beside it, which goes only after the entry. Otherwise nobody could say any more that deleting had begun, once only the entry is left.

  *The way back* begins with one rename too: `places-…` gets another name of this form, with random letters. So either this has happened or `going-…` is there, also if another engine works on the same folder, or a rename arrives late whose answer was lost. From then on, nobody brings another place there. What is brought back is what a list shows and what `seen` names, because a server can answer with an old list. The next engine, and whoever puts the folder back, finds such a folder by the letters, which belong to no entry. The answer that nothing is gone (`queue.Whole`) needs a look at the top folder after that, and does not go by what was seen before. Who cancels an erase can put the folder back as well: the queue asks the layer afterwards, and that answers `Whole` as long as `going-…` is not there. Until somebody does that or deletes the folder once more, its places stay out of reach, also for an app that has taken a folder out of it.

  *Two searches, each until nothing is new.* An entry can go from a folder that was not read yet into one that was, and would be in no list. So a search looks at the times of all folders once more in the end, and reads those again that have a new one. That are at most 1,024 questions more, because the places are in that many folders. An entry that has no id counts as a file only if it is still there under the same name.

  *The time* of a deletion is that of the `dirid.c9r` in the folder of the operation. Over SFTP and SMB that has the clock of this computer. So the layer asks the server what time it is, after the first look and before anything is decided, and if the server is behind, it goes by that. If the deletion is in the future by the clock of the server, somebody has set a clock back, and everything stays.

  What was deleted in one of the folders before goes along with it, and is looked at in the same way. To put a folder back brings its places back first, if an erase has ended in the second state. If a program has made one of these places anew meanwhile, and has put something into it, both stay where they are, and the answer says so.

  *What it costs:* the vault is searched twice for each erase, and each folder in it is read twice. 10,000 folders on a line with 20 ms, 16 questions at a time, take a minute and more. Folders that were deleted one by one have a step each, and each step does that, so 200 of them in such a vault need hours. That is open: one call for several operations would need one pair of searches. In one vault, only one step at a time does this, also if two connections lead there: another one would take away folders that it has just found, and that proves nothing. Two filebridges do not wait for each other. If both delete an entry for the same folder in the same moment, each finds the one of the other, and the files stay in `d` where nobody sees them. *Rejected:* to look only for what is new. A folder that an app has taken out is missing and not new, and its place would have been deleted. *Rejected:* to go by times after a crash. A file that somebody has moved there has an old one.

  *What it does not see:* a file that a program on the server itself still has open, and writes into after the second look. Something of the same size and time as before. And before the erase has begun, a file that was written over in its place and has no new time: because it got an old one again, or one of the future from a computer whose clock is ahead. Nor what was saved after the deletion if a clock that was ahead was set back in between, and the erase comes only when it has passed that time again. Two clocks that differ by less than two seconds count as the same. An entry that changes its folder twice while it is searched for, in a vault in which files are saved all the time. A server that gives everything a new time with each rename, or that has no times, keeps every folder in the trash.

On FTP, a list can omit entries even when the server reports success. The engine cannot prove that no other entry still needs a folder's files, so it refuses to empty that folder from the vault's trash (`cannot_erase`). The folder and earlier versions can be put back. A file stored as a single file can still be deleted for good on [supported FTP servers](erase.md#ftp). An operation's encrypted folder id stays on the server when the engine cannot prove that the operation folder is empty.

## Others at the same time

| What happens | What we do |
|---|---|
| an app writes a file while we list | the size is no size of a file, or does not fit: shown with the size `null`. A copy of it is `remote_error` and is tried again |
| an app has a file open, and we replace it | on a disk it goes on in the old one, which is in the trash then (*tried*). Since version 1.20 the apps notice it and refuse to save (*said*) |
| two write the same new name | the second rename fails, and that is `exists` |
| two make the same new folder | two places, and one entry wins. The place of the other one is empty but for `dirid.c9r`. We remove ours |
| somebody deletes the folder into which we write | the place is gone: `path_not_found`. No step ever makes the place of a folder anew that was there before |
| a sync program has two versions: `NAME (Created by Alice).c9r` | a grey entry with the tip "Another version of “report.txt”, added by another program: “ (Created by Alice)”". The apps give such a file another name **as soon as they list the folder** (*tried*), and if no file has the plain name, that one. We do that only when somebody chooses "Keep both", see rule 4 |
| `vault.cryptomator` or `masterkey.cryptomator` has another version of itself | we read only the usual name |
| the vault is another one now | `Vault.Mark` is noted when the connection is made, and compared with each unlock. While it is open, nobody asks each time: names and contents of another vault do not open with these keys, so nothing of it can be shown by mistake. As soon as a folder is missing, or nothing in one opens, the signature of `vault.cryptomator` is looked at once more. If it is of another vault, or there is none, that is `wrong_vault`, and the gate closes |
| somebody has changed the passphrase | `wrong_password` with the next unlock. Until then the keys are right, because they stay the same |

Two filebridges in one vault are two such programs. They never remove each other's `fb-ID.partial` or trash, because the ids are in no row of theirs.

## What a list proves

A list of a place has the names, and for files the sizes. It does not say whether `NAME.c9r/` is a folder or a link, and for `HASH.c9s/` not even the name. So the layer reads `dir.c9r` for each such entry, which is also the id for the next click, and only if it is missing it looks for the others. For `.c9s` it lists the entry and reads `name.c9s`. What an entry is never changes, so that is remembered by its name and time.

- **Costs:** nothing for a file, one question for each folder in it, and two for each long name. On a line with 20 ms over SFTP, a folder with 5,000 files takes 1 second, as without a vault, and one with 1,000 folders 2.3 seconds, and 0.2 the next time (*tried*). For that, the ids are read together over one connection, 32 at a time, without asking before and after each what kind of file it is (`rcl.Backend.SmallFiles`). One after the other, eight at a time, it was 18 seconds. WebDAV has 16 at a time with one request each. Everywhere else, eight careful questions are on their way. The page says how long it has been waiting, and has nothing to show before the list is there. *Rejected:* to call everything a folder until somebody opens it. A link that is shown as a folder gets copied with everything behind it.
- **It is complete** if the place was read to its end and each of these questions had an answer. A missing `dir.c9r` is an answer. If one of them had none, `complete` is `false`, so an update or a mirror deletes nothing. So it is if something in it is broken, or if a file is there only with what a sync program has added to its name: a mirror would take it for deleted. If the server goes away in the middle, there is no list.
- **No folder leads back.** Elsewhere four folders of one name in each other, with the same names and times in them, are taken for a link that leads back. Here each has an id that was compared, so `Listing.NoLoops` switches that off.
- **The size in clear** follows from the stored one without a question. The time is that of `NAME.c9r`, or of `contents.c9r`.
- **What is broken** is not left out, as the apps do (*tried*: no word about an entry that leads nowhere). It is grey, with the name if that opens, and with the reason: "its folder is missing on the server", "its long name is missing". A new thing cannot have its name, and `exists` says that something broken has it. People can delete it, which the apps refuse (*tried*): it goes into the trash.
- **Foreign** is everything else, as in `lenses.md`. In the folder of the vault itself nobody sees anything through the vault, only through the connection below.

**Past the vault,** through the connection below, everything in its folder can be read, because people make backups of it. Nothing there can be changed, not even encrypted files: `cannot_write`, "This folder belongs to “Photos”, a vault of Cryptomator. A change in it past the vault could damage it, so filebridge only reads there." The whole vault can be renamed or deleted once no connection is built on it (M171, M172).

## The queue

Reading needs only the gates below. Writing needs no change for a vault, but for one thing: `Files.Move`, `Replace`, `MakeFolder`, `TrashFolder` and `Erase` are answered by the layer, with the steps above, and what they promise stays word for word. The row in `uploads` that is written before each of them is enough.

- **`Covers` is not the whole vault,** as `lenses.md` had it. Then two copies into one vault would wait for each other, and a delete would refuse everything else. It is `<vault>/vault.cryptomator/<plain path>`, in the connection below. No thing can be below a file, so this is no real place, and it lies in the folder of the vault. So paths in the vault are compared with each other as they are, also through two connections to it, and a step past the vault that takes its folder away meets all of them. It asks nobody. The names are compared in the form NFC.
- **`SeenAt`** and **`Meet`** work with the same paths. `Meet` ends at the connection of the vault, because only the layer knows the steps.
- **`Names`:** case counts, and the two forms of a letter do not. `Longest` is 255, because no server ever sees a long name as a name. A name with a `:` or a `?` is allowed, as at every server that takes it, also if an app on Windows can perhaps not show it.
- **`Turn`** has all that an upload needs: `Open`, `NewSeal` with `SealLike`, 68 bytes for `Head` (88 with the older cipher), and `Size`.
- **The proof of a copy** is about the stored bytes, as in every encrypted folder.
- **The new gate** is that of the vault. It closes with `locked` and `wrong_vault`, as with `wrong_password`: whatever needs the vault waits, without costing an attempt, and goes on after it was unlocked. The gate of the server stays open. Programs in a mounted folder hear "Permission denied" meanwhile. The error of a locked vault names it (`Details.Connection`): otherwise the queue would ask the two servers of a copy, find that both work, and take one of them for locked.

## The passphrase

- *It proves itself.* Either it opens `masterkey.cryptomator`, and the keys have signed `vault.cryptomator`, or it is wrong. So the look for a wrong password, `settled` and 20 lists are not needed, and nothing can be written with a wrong one. `encryption/look` says `vault` as soon as the two files say so, and tries no passphrase: making the connection does that.
- *In the store or not.* "Remember the passphrase" is on, as for every other connection. If it is off, the engine has only the keys, in memory, until somebody locks the vault or the engine ends. After a restart the transfers of this vault wait at the gate. *Against it:* the apps do not save it by default. But a mounted folder or a job at night would then stand still after each restart, and people who want it the other way have the box.
- *Lock* (`filebridge lock ID`, and in the menu) throws away the keys, the ids and the names that were read. Its volumes are taken away first, and come back with the next unlock, also in the next engine: `Vault.Unmounted` in the store has their ids. So does one of a `combine` of which the vault is only a part. The lists that were read for volumes go too, and the searches in the vault end, because what they have found are names. A vault that somebody has locked stays locked, also in the next engine and if its passphrase is saved: `Vault.Locked` in the store says so. If a transfer is at work, or a program has a file open, it is `in_use` with their names, and "Lock anyway" lets them wait. What programs have saved and what is not at the server yet is on this computer in clear, so the question says how many files that are.
- *Local copies in programs.* A lock cannot revoke a copy downloaded for an editor, including read-only copies and those reached through an alias. The engine refuses a lock while a copy is open, even with `anyway`. The response is `in_use` with `details.field` set to `anyway`, so clients show the reason instead of offering another force attempt. A copy kept separately remains on disk.
- *Without a network* (M173), the last verified key files let the user unlock a vault and prepare work. If the server answers, its files take precedence, including a passphrase change by another client.
- *Changing the passphrase* (M134) remains open. Changing it on the server does not protect a copy of the old key file from someone who knows the old passphrase.
- *For a new vault,* the rules are those of a new encrypted folder: made by filebridge, or typed twice with 12 characters or more.
- *Hub:* a vault whose key is at a Cryptomator Hub says so: "Its key is at a Cryptomator Hub, and filebridge cannot ask one yet".

## Creating and backing up a vault

Only an explicit `new_vault` request creates a format 8 vault. A normal connection request only opens an existing vault. The engine checks that the location supports renames, that the server can prove the folder empty and that no transfer or other vault has reserved it. It checks the connection root and name encoding again before saving. The browser can generate a passphrase and requires the user to confirm saving it before creation.

The store temporarily uses version 7 while a creation is pending. Its encrypted payload keeps the protected key file, configuration, root directory id backup and the number of confirmed steps. A pending connection is locked. Nothing about it is published as writable. The server receives the directories first, then the root id backup, then the key file and finally the configuration. Every step requires a read back. If an older confirmed step is missing, a link is in the way, or a listing is incomplete, the operation stops. It never cleans up an unfamiliar file.

An ordinary unlock cannot resume a write. `unlock --finish-new` requires the original passphrase and explicit authorization to finish. When another application has already opened the published vault, the engine verifies the original files and leaves the added files alone. After completion the store no longer needs the pending fields. As with all other store versions, it chooses the oldest format that can represent every remaining connection.

The temporary names of the files follow from the plan, so the next engine knows which unfinished files are its own. A complete one gets its name after all of its bytes were compared. One that ended in the middle stays as it is, and the next try has another name, up to 32 for each file. Anything else in the folder stops the creation and stays too: an unknown name, one of these names with other content, or a file whose turn has not come. Only what a system puts into every folder that somebody opens, such as `.DS_Store`, is in nobody's way. It stays where it is, before and after the creation. In an encrypted folder around the vault, a complete file is opened first and its content compared, and then exactly its bytes get the name. On a local disk the file and its folder are flushed. The restart test kills the engine before and after the rename of each of the three files, and with nothing or half of each at the server.

**Small files in a vault that is there** are made in the same way: `dirid.c9r`, `dir.c9r`, `name.c9s` and an empty file have a temporary name that the next try finds again. Two encryptions of one id or of nothing differ, so a complete one is used if it opens to the same. If something else has the temporary name, it stays there, and the file gets a fresh name. Nobody takes such a half away from the place of a folder that lives: no app shows it, it has a few hundred bytes at most, and only its name says whose it is. It goes with the folder around it.

A temporary name that is given more than once needs a server that refuses a name that is taken: a flag on a disk, over SFTP and over SMB, and the condition `If-None-Match` over WebDAV. Where the server does not know it, and always over FTP, each try has a fresh name. A WebDAV server that ignores the condition writes over what has got the name since the look right before, and that can only be an earlier try of the same file. FTP cannot prove a folder empty, so no new vault can be made there.

Creation offers a ZIP with the original password-protected key files. Later recovery is available only to a local client. The ZIP includes `masterkey.cryptomator` and the format 8 configuration when present. The passphrase, connection settings and user files stay out. The browser discards the ZIP when its dialog closes.

## What people see

The engine advertises `vault_write` in the vault connection's `can` list only while it is unlocked and the underlying storage supports the rename operations. Clients without that flag offer read-only access. This never permits a change directly in the underlying vault folder, and the engine checks each operation again.

- *A folder with `vault.cryptomator` in its list* has a line above the names: "This is a vault of Cryptomator. Open it…". It costs nothing, because the name is in the list already. "Do not ask again" is a setting of this browser (M126); "Open as encrypted folder…" in the menu finds the vault all the same. On the command line, `filebridge encrypt ID:PATH` finds it and asks for the passphrase.
- *Open:* one field, the box "Remember the passphrase", and then the connection stands below its server with a lock, which is open or closed (M175, M127). Several vaults on one server are several connections (M129).
- *New vault.* The dialog asks “Which programs should open it?” The default is “filebridge and rclone”. Where the location supports vaults, the second option is “Cryptomator, also on a phone”, with the hint “Opening folders may take longer.”
- *File actions* depend on `vault_write`. Changes through the underlying connection stay disabled. An interrupted creation offers a separate confirmation to resume.
- *What stays on this computer:* a preview and the details keep nothing. A copy is plain where it goes, and its names are in the list of transfers, as for every connection. A mounted folder keeps what the system keeps of it in memory. No plain name of a vault gets into the log, except where a copy makes a folder with it.
- *A vault in an encrypted folder.* The usual encrypted name limit is 220 bytes. If the parent supports fewer, filebridge sets the limit to the smaller of 140 and the available length. Fewer than 32 bytes prevent creation. Existing vaults inside another Cryptomator vault are read-only (M174).
- *Before the first change in a vault:* "The apps of Cryptomator delete for good. What you delete here goes into the trash of filebridge, which they do not show."

A `cryptomator` connection has `builds_on`, a `password` option and a `remember` choice. `POST /v1/connections` creates a new vault only with `new_vault` set. `POST /v1/connections/{id}/unlock` accepts `password`, `remember` and the optional `finish_new`. The lock endpoint takes `anyway`. The connection reports `vault.locked`, `vault.remembered` and, for an interrupted creation, `vault.pending`. Requests can fail with `locked` or `wrong_vault` (422). A successful creation returns a ZIP in `recovery.vault_backup`. A local client can later request the backup with `POST /v1/connections/{id}/recovery`.

## How the work is cut

1. **Read** (M124, M126 to M129, M131, M173, M175). The table, lists, reading from any place, search, mounted folders, lock and unlock work on read-only storage too. `TestNothingIsWrittenInAVault` checks that rejected changes send no write requests. The tests also cover the reference vault on disk, SFTP and WebDAV, interrupted listings and a concurrent rename.
2. **Write** (M130). On servers with renames, `TestStepsEndAnywhere` interrupts changes before and after each request. `TestQueueEndsAnywhereInAVault` does it with the real queue and its database. `TestEveryStep/theirs` compares the layouts after interrupted steps with Cryptomator CLI. `TestKilledInAVault` stops a real engine during a transfer. `TestMoveThroughAVault` moves files between a local folder and an SFTP vault and checks both trash folders.
3. **New vaults and key backups** (M125 and M132) have CLI, browser, restart and interruption tests. `TestVaultWithCryptomatorCLI` checks a complete round trip with the external program. Changing a passphrase (M134) remains separate.
4. **Object stores,** with a text of its own before that.

The first slice stands alone, and is worth having alone: people can get at their vaults on Linux and in a browser. It also shows what lists cost with real servers before anything can be written.

The dedicated interoperability job downloads a fixed Cryptomator CLI build, checks its SHA256 and signature, and runs it separately on the CI runner. It never goes into a Filebridge package. [Run 53169157854](https://github.com/dogukanveziroglu/filebridge/actions/runs/53169157854/job/164647204434) confirmed the two-way round trip with CLI 0.7.1, including short and long names.

## Open

- What the desktop app does with our trash and with places to which nothing leads, when it checks a vault. The command line has no such check.
- The apps for phones. They have code of their own, and only their documentation was read.
- What sync programs do to `.c9s` folders with two versions. The program shows both under one name (*tried*).
- Format 7 was only built from the description. No example is public, and `cryptomator-cli` opens only format 8.
- Whether a service minds thousands of tiny files, and what they cost there.
