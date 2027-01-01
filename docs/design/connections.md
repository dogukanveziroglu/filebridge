# Saved connections: bringing them in, finding them, changing them

This belongs to `engine.md`, sections 5 (connections), 6 (server keys) and 7 (API). Of the slices in section 7, three are built, and parts of two more: the first one with names, notes, groups, the two folders, search, the orders and duplicates, the second one, "Change where it leads", and the third one with addresses. Of the fourth and the fifth one, the files of FileZilla, Cyberduck, Mountain Duck and WinSCP can be taken over, and connections can be exported. Lists of addresses, dropped files and passwords that are entered later (`later`, `ask`) are not built, and neither are the last two slices. *Read* means that it is in the source or the documentation that is named, *tried* that a small program or a run on Linux has shown it. rclone is v1.76.1. No real account and no file of a real user was used. The makers of FileZilla, Cyberduck and WinSCP do not describe their files. What is known of them comes from the pages that are named below, and from the programs themselves: each of them has written files for the tests.

**The rules:**
1. A saved password goes only to the server for which it was entered. Whoever changes the server enters it again, unless the server proves that it is the same one.
2. What waits for a connection, such as a transfer or something in its trash, never ends up at another server without a question.
3. An address, a file of another program and an exported file can come from a stranger. Reading one never contacts a server, never saves anything and never shows a secret.
4. A file that leaves filebridge has no secret in it.
5. If a proxy is set, nothing goes around it without a word.

## 1. What a person sees

Above the list of connections is one field. Type a few letters, and the list shows what fits; type or drop an address such as `sftp://anna@nas.example/photos`, and filebridge opens it, or fills in the form for a new connection. A connection can have a note, groups, a folder where it starts and a folder for downloads, and all of that can be changed at any time. "Change…" also takes a new address, and asks whether the same files are there. "Duplicate" makes a second one with the same sign-in. "Import" finds the sites of FileZilla and the bookmarks of Cyberduck, Mountain Duck and the file manager of GNOME, and takes files of WinSCP. "Export…" writes a file for another person or another computer, without passwords. filebridge follows the proxy of the computer, or one that you enter. A password can be used without saving it; filebridge then asks after each start.

## 2. The rows

Cost: S is up to 500 lines with tests, M up to 1,500, L more.

| Row | Decision | Cost | Why, and what it needs |
|---|---|---|---|
| M77 change, duplicate | now, slices 1 and 2 | M, L | needed by everybody; today not even the name can be changed |
| M80 search, M81 sorting, M79 groups, M82 size of the list | now, 1 | M | needed from about ten connections on. Sorting by hand is left out: groups and "last used" do the same with less work |
| T105 notes, download folder; M83 start folder | now, 1 | S | |
| T107 recent servers | now, 1 | S | every server that somebody opens is a saved connection, so this is the order "last used" and no second list |
| T106 quick connect, T136 addresses in commands | now, 3 | M | needed every week |
| T101 FileZilla, T100 Cyberduck and Mountain Duck | now, 4 | M | the reason why people try filebridge at all |
| T102 WinSCP | now, 5 | S | only from a file, because the program runs only on Windows |
| T102 GNOME Files, or a list of addresses | now, 5 | S | the way out for every program that is not named here |
| T102 Transmit 5 | later | S | a plist as in Cyberduck; nobody here has a file for a test |
| T102 all others | left out | - | about ten formats with few users each; a list of addresses does it |
| T103 export | now, 5 | S | |
| T104 same bookmarks on several computers | by hand, 5 | - | export, and import again on the other computer: what is there is not taken twice. Left out: one store in a synced folder. Two engines would replace each other's renewed sign-ins |
| T112 proxy | now, 6 | L | needed in offices. Left out: NTLM and the Windows account (phase 6), and SMB over a proxy, because rclone's SMB backend has no place for one (*read*, `backend/smb/connpool.go`, `dial`) |
| T113 PAC file | now on Linux, 6; later on macOS | S | GNOME's portal reads the file for us (*tried*) |
| T114 time limit | now, 7 | S | |
| T114 prefer IPv6 | left out | - | Go tries the family that the system names first, and the other one 300 ms later (*read*, `net.Dialer.FallbackDelay`; rclone changes nothing there) |
| T123 sign-in from options, "do not save"; M84 | now, 3 and 7 | M | connection profiles are a row of their own |
| T135 settings from the environment | now, 6 | S | |
| M85 one list for folders and transfers | there | - | volumes and transfers use the same connections |
| M86 settings without a screen | now, 2 and 6 | - | every option of a connection with `-o`, every setting with `filebridge settings` |
| M83 read-only connection | later | M | every method of `queue.Files` that writes has to refuse. It belongs into `internal/rcl/safety` (`engine.md`, section 8), with a design of its own |
| M83 mode, cache, versions | not here | - | `volumes.md` |

## 3. The rules for each thing

### What belongs to a connection

- *Words* are the label, the note, the groups, the start folder and the download folder. They can change at any time, also while transfers run. No server is asked and nothing is closed. A way over another SSH server stays the same one under a new name, or that server would get a refused password once more.
- They are in the sealed file, and not in the database: people write secrets into notes, and the database can be made anew. Search is done by the client, over label, server, user, type, groups and note.
- *Note:* up to 10,000 characters, line breaks allowed. It is never logged. When a note is changed or the connection is deleted, the backup copy of the store loses the old note, because people take passwords out of notes. The option `description`, which every provider of rclone has, is a note too: an import moves it there, and so does whoever adds a connection with it. The engine does the same with one that an engine without notes has saved.
- *Groups:* up to 10 names of up to 50 characters. A group exists as long as a connection names it. Two names that differ only in case are the same group, and the spelling that is there stays, unless nobody else is in the group. `ı`, `i`, `I` and `İ` count as one letter, because Turkish pairs them in another way than English.
- *Start folder:* relative to the root, and unlike the root no border. If it is gone, Files shows the root and says so.
- *Download folder:* an absolute path on this computer: a slash, and the path as the built-in connection has it, so that a client can open it as it is. "Open" shows it in the left pane. If it cannot be read, the pane says so and offers the home folder. `filebridge cp NAS:report.pdf` without a target copies into it. Only a file at its usual place can bring one along: otherwise a stranger could choose a folder from which this computer starts programs.
- *Last used:* set when a client lists a folder there, when a transfer with it is made and when it is mounted, at most once a minute. A call that fails does not count, and neither does a mount at the start of the engine. It is in the database, because losing it costs nothing.
- *Duplicate:* a new id with the same options, secrets included. They stay in the engine. If only one program can hold the sign-in (`policy.OneHolder`: Box, Jottacloud), the copy has none, and the answer says so. It has no accepted certificate either, because a yes to one is for one connection (`engine.md`, section 6). Another root can be given with it, and then the copy has no start folder, because that is below the old root. Volumes and jobs do not come along. A connection that is built on another one keeps its reference.

### Changing where a connection leads

| What changes | Examples | Rule |
|---|---|---|
| how it works | `concurrency`, `disable_mlsd`; all that `policy.SaysWhere` leaves out, but not `encoding` | always; open backends are closed |
| who can read what is uploaded | `acl` and `bucket_acl` of S3, `object_acl` and `bucket_acl` of Google Cloud Storage, `public_access` of Azure, with any value that is not known to be private (`policy.MakesPublic`, a reviewed list) | only with `make_public`; otherwise `option_denied` with `details.make_public` |
| how it signs in | other secrets, `key_file`, `pubkey_file`, `key_use_agent`, a `client_id` of a service with a sign-in in the browser | always, as today for secrets; a key has to open with its passphrase |
| where it leads | root, user, `encoding`, and all else that `policy.SaysWhere` names | `in_use` as long as something depends on it, unless the request says `same_files` |
| the server | `host`, `port`, `url`, `endpoint`, `region`, `provider` of S3, `socks_proxy`, `http_proxy`; also the secrets with an address in them, `sas_url`, `connection_string` and `access_grant`, unless only the signature in them is new; the `vendor` of WebDAV if it is SharePoint, because rclone sends the password to Microsoft then (`policy.MovesServer`) | the same, and the secrets again: `secrets_required` with their names. Not a private key and its passphrase, which never leave this computer |
| never | type, `jump` | `option_denied`, as today |

- *Which row an option belongs to* is in `internal/policy/testdata/effects.txt`, for every option of every provider. An address on the same server with another path or user leads to other files, and one with another password only signs in anew. A new `api_key` or `passphrase` of Storj leads elsewhere too, because rclone makes another `access_grant` of it.
- *A session ends with its account.* What rclone writes by itself for a session goes when the user or the server is another one, also what it has saved while the change was on its way. Mega, for example, would go on with the old account. FileFabric and Shade name their user only by a secret, `permanent_token` and `api_key`, so another one counts as another user. The token of a page goes with the server too, if the connection signs in in another way: rclone would send it to the new one as soon as that way is taken out. So does the one that a program has got with its `client_credentials`, if another client or tenant takes its place. And neither that of a page nor that of a program stays when `client_credentials` is switched on or off. `configVersion` of Jottacloud stays: it says how the token was made, and a new sign-in brings the same value. And a `client_secret` goes with its `client_id`.
- *A new `key_file`* takes the place of a pasted key, because rclone reads no file as long as it has one.
- *An address with a password in it* names the server for that password, so it needs no question of its own. Only another `unix_socket` leads the same address to another server, and then `secrets_required` names the address. Clients see the address without the password. If one comes back like that, with a user and no password, it is `option_invalid`: the password would be gone without a word.
- *What is asked:* only a new user, secret or server goes through `Runtime.Prepare`. All else is checked with `Catalog.Validate` and saved, because a provider with a sign-in would begin to ask for it, also for the size of a part (*tried*).
- *Services with a sign-in in the browser* need a new one for another server or `client_id`, and when `client_credentials` is switched off and nothing else signs in. The answer is `setup_required`, the page says "Sign in again", and the draft takes these options and saves them together with the token. `secrets_required` never names a token, because nobody can type one. Nor does it name an `access_grant` of Storj that rclone has made from the other two secrets.
- *The question of `make_public`* is "Everybody on the internet can then read what you upload here." It is asked for a new connection too. An import leaves such an option out, also one from a file of rclone, with the note `would_be_public`.
- *What depends on it:* a transfer that has not ended or can be tried again, what is left of another one, something in the trash, a file that a program has saved in a volume and that was not sent yet, also one that it has deleted before that and that can be put back, a link that still works, a file that is open in a program, whose next save would go to the new place, a volume, a job, a connection that is built on it or reached through it. All of them name places relative to the root, so with the same files at another address or below another root each place stays right, and a mounted volume simply goes on. That keeps rule 5 of `lenses.md`. Its `in_use` for a new user, which is not built yet, is this rule, and `same_files` answers it too.
- *If somebody says "the same files" and is wrong,* nothing is overwritten: a transfer looks at its target and at its original before each step, and something from the trash is looked for under the name of its operation. What does not fit fails with `path_not_found` or `changed`. But a transfer that has not begun goes on at the wrong place if its folders are there too, such as an upload.
- *The proof by the key.* For `sftp` and `ssh`, if only `host` and `port` change, the engine first reads the key at the new address, without signing in. If it is the one that the user trusts at the old address, this is the same server: the password stays, and the key is trusted there too. The same save writes the keys of the servers behind it under their new addresses (`inner:22 via gate:22`), so that none of them asks again. A key that was read less than 30 seconds ago counts, as today. With another key, or without an answer in 15 seconds, the secrets are needed again, and the usual question about the key follows.
- *Order:* check the values; read the key; take the lock `using` of `internal/engine` alone, then `saving`; compare `where`; look at what depends on it; save once; let go; close what is open; tell the queue (`signsInAnew`). New transfers, restores and volumes hold `using` for reading, so none of them begins between the look and the save, and no server is asked under it. A draft is saved in the same way. A crash before the save has changed nothing. After it, the next start reads the new options, and nothing else has to be repaired. After a lost answer the same request can be sent again: it changes nothing any more, so it asks for nothing. It still closes what is open, and what waits tries again, because somebody can have repaired the account at the server. Only one with a new server or user and a secret is then `changed`, and the client reads the connection, which has them already.
- *Two windows:* a request has only the fields that somebody has changed, and the last one wins for each field. But a secret never comes alone, or a password that was typed for the old server would go to the new one (*tried*). A connection has a field `where`, a checksum of all options that `SaysWhere` or `MovesServer` names, without those that rclone writes by itself, without passwords in addresses, and without the `client_id` of a service with a sign-in in the browser: each sign-in brings the one with which it was made. Its key is made at each start of the engine, so it tells nothing about a password. A change with a secret brings the `where` that the client has shown, or it is `bad_request`; a draft and the proof by the key keep the one of their beginning. If it is another one at the save, nothing is saved: `changed`, "This connection leads to another server or user now. Look at it again."
- *A backend from before the change* gets nothing new. One that is just being opened reads each option as it was, so the old server never gets the new password. A token that it renews is saved only as long as the change has left the sign-in alone, as with another size of a part: then it is the only one that still works at some services, and the old and the new backend share it. So is one that the store has not accepted yet: it goes into the same save. After a new sign-in, or with another server, it is refused, as today.
- *A link that is just being made* is in no list yet, so nobody is asked about it. If the connection leads somewhere else when it is ready, nobody gets it: `changed`.
- An empty value takes an option away. That is refused for a secret, for which the answer is another way to sign in.

### Addresses

| Typed | Meaning |
|---|---|
| `sftp://anna@nas.example/srv/x`, also `ssh://` | SFTP, from the root of the server |
| `sftp://anna@nas.example/~/x`, `anna@nas.example:x` | SFTP, from the home folder |
| `anna@nas.example`, `nas.example`, `nas.example:2222` | SFTP, the home folder; not in a command, see below |
| `ftps://`, `ftpes://`, `ftp://` | FTP. TLS from the first byte with port 990 (`tls`), otherwise `explicit_tls` |
| `davs://`, `webdavs://`, `https://` | WebDAV at exactly this address; for `https://` the form also offers a web page with a list of files |
| `dav://`, `http://` | the same without encryption, so only to this computer |
| `smb://anna@nas.example/share/x`, `smb://CORP;anna@…`, `\\nas.example\share\x` | SMB |
| `s3://bucket/x`, `s3:/bucket/x`; `s3://host:443/bucket/x`, `s3://KEYID@host/bucket/x` | S3. With a user or a port the first part is a server, otherwise a bucket |
| `NAS:x`, `c_abcdefghijkl:x` | a saved connection by its name or its id |
| `file:///x`, `/x`, `~/x` | this computer |

- *Our own reader.* `url.Parse` refuses `100% done` and `anna@nas.example:x`, and its error repeats a part of the password (*tried*). `%41` is decoded; a `%` that begins no such code stays. Without a scheme nothing is decoded, because SSH and Windows do not do that either. Except for `http` and `https`, `?` and `#` belong to the path. There, what follows is left out, and a note says so. A command refuses such an address, because `what?.txt` would mean the file `what`. It also refuses one with a space at an end, which pasted text can have without a meaning. `rm`, `mv` and `rename` refuse one that ends with a dot or a slash, also if that is written as `%2e` or `%2f`. An IPv6 address needs brackets. `..` is refused: behind a link, that is another folder than people expect. So are empty names in the path of S3, where they are names of their own.
- *A number behind the colon* is the port, also in `anna@nas.example:2222`, where SSH means a folder. A note says how to write the folder.
- *A password in an address* is left out, and the answer says so: "The password in the address was not taken over. Enter it below." On a command line it is refused, because other users can read that. The key id of an `s3://` address is treated in the same way, because some services use it as a part of the secret. If nobody can tell where the password ends (an `@` behind a `/`, `?` or `#`), the address is `option_invalid`, and no text repeats it.
- *The port of FTP decides,* also against the scheme: 990 is TLS from the first byte, and any other one `explicit_tls`. `ftps://` without a port is 990.
- *`ftp://` means encrypted here,* with the note: "filebridge encrypts this connection. If the server cannot do that, it will not work." `ftps://` means the first byte to some programs and `AUTH TLS` to others (FileZilla and Cyberduck differ, *read*). So the note names the other way if no port is given.
- *A saved connection fits* if type, server and port are the same, for WebDAV and web pages also whether the address begins with `https`, the user too if the address names one (a key id does not count), and the path lies in its root. If the address does not say whether it means the home folder, as in `sftp://nas.example`, it does. The two kinds of path never fit each other, because nobody knows where the home folder is before the server was asked. A user that a connection does not name is the one that rclone takes. Of those that sign in as the same user (with S3: that have the same key id), the longest root wins in the window. A command asks for the shortest one (`highest`): otherwise `cp`, `mv` and `rm` of the same address would do something else as soon as somebody adds a connection that begins at this folder. If only such a one is there, `cp` refuses the address, because the folder itself would not be copied. Two users can see two places under one path. A connection to a part of Amazon with buckets of its own, such as China, fits no `s3://bucket`. If several are left, the client asks which one. If only the root does not fit, the client offers "Add a connection to the same server that starts at the top": a duplicate with another root, so nobody types the password again.
- *A new one* gets the root `/` for a path from the root of the server and none for the home folder, and the rest becomes the start folder. SMB and S3 have no such difference. For SMB the root is empty. For S3 it is the bucket, because many keys can open only one, and a check of all buckets would say that the key is refused. For WebDAV the whole address is the root, because nobody can see where the service begins.
- *Over another server or a proxy,* the same name can be another server. Such a connection fits in the window, where people see which one opens. A command takes one that goes there directly, or else names it and does nothing. It has no address of its own.
- An address never adds a connection by itself, and a command never does so on the way: `filebridge ls sftp://…` for an unknown server ends with the command that adds it. A name with other letters is saved and shown in its `xn--` form, and a note has both.
- *Names in commands:* what stands before the first colon is always a connection, by its id or by a label that fits exactly. A server needs its scheme there, `sftp://…`: otherwise `nas.example:2222` would be another place as soon as somebody renames a connection. Without a scheme, an address is only for the field in the window, and for `connections add`, where a word that is a type stays one. In the field a saved name goes first, but the number in `nas.example:2222` is the port if a connection leads there, because new connections are called like their server. `anna:x@nas.example` is refused if a connection is called `anna`: the password would be on the screen and go to its server as the name of a folder. If two connections have the label, or a label with a colon in it could be meant too, nothing is done and the error lists the ids. A file of this computer with such a name is refused as today (`parsePlace`). On Windows, one letter is a drive: `D:/docs` is always on this computer, and `D:docs`, which is in the folder in which the drive was left, is refused if a connection has the name D.

### Taking over from other programs

All of `engine.md`, "Taking connections over", holds: a preview, one save for everything, a file that others can write to does not count.

| From | Where | Its own rules |
|---|---|---|
| FileZilla | `sitemanager.xml` in `$XDG_CONFIG_HOME/filezilla`, `~/.config/filezilla`, `~/.filezilla`, as a Flatpak in `~/.var/app/org.filezillaproject.Filezilla/config/filezilla`, and on Windows in `%APPDATA%\FileZilla`; also what it exports | Each folder becomes a group. Passwords come along: they are only in base64, and in plain text before version 3.13. With a master password (`encoding="crypt"`), see below. `RemoteDir` has the length before each name, counted in characters on Linux (*tried*) and in UTF-16 units on Windows, so the reader tries both |
| Cyberduck, Mountain Duck | `Bookmarks/*.duck` below `~/Library/Group Containers/G69SCX94XU.duck/Library/Application Support/duck`, `~/Library/Application Support/Cyberduck` or `~/.duck`, and on Windows below `%APPDATA%\Cyberduck` or the folder of the version from the store | One XML plist per bookmark. `Labels` become groups, `Comment` the note, `Path` the start folder. The passwords are in the key store of the system, and filebridge does not look there |
| WinSCP | an exported `WinSCP.ini`, or `%APPDATA%\WinSCP.ini`. An installed WinSCP uses the registry, and filebridge does not look there | `Sessions\folder/name`, with `%XX`; UTF-8 if the whole begins with that mark, otherwise each code is a letter of Windows-1252, also where the bytes would make sense as UTF-8 (*tried*). Passwords come along, but not with a master password. The server of `Tunnel=1` becomes a connection of its own |
| GNOME Files, or any list | `~/.config/gtk-3.0/bookmarks`; one address in each line, and a name behind a space | Folders of this computer are skipped. A password in an address does not come |
| filebridge | an exported file | see "Export" |

- *One mapping.* A reader only knows its file. `internal/imports/site` says for all of them what becomes of a kind of server, a port, a user, a password and a folder. A path from the top gets the root `/` and the rest as the start folder, as for an address; with S3, B2, Azure and Google the bucket is the root; for WebDAV the whole address is `url`, and only for Nextcloud and ownCloud filebridge knows where the files begin.
- *How a password travels.* The reader puts it into `found.Connection.Typed`, as somebody has typed it. Before any text about the file is made, `Runtime.ObscureFor` turns it into the form of rclone, and only the redactor of this preview learns it, in both forms. From there on it goes the way of a password from `rclone.conf`: it is in no answer, it ends with the preview, and `Store.AddAll` saves it in the sealed file if the user takes the entry. Only then the redactor of the engine learns it. A password that cannot be typed, with a line break in it, is asked for.
- *The master password of FileZilla.* `POST /v1/imports` answers `password_required` with `details.source`, and a client can go on `without_password`. The way from it to a password was described by the makers (PBKDF2, X25519, AES-256); in which order the parts go in was found by trying, with a password that their library had locked. A file can have two such keys if it was changed halfway. At most four are tried, because each try takes long on purpose.
- *The passwords of WinSCP* are not encrypted, only turned around, as its makers say themselves. Several people have published how. With the user and the server in front, a text that does not fit is recognised and never sent.
- *What is not in the file* is in `found.Connection.Lacks`, with the reason. Only the name of an option that the provider has counts, so a file cannot ask for something else.
- *Keys.* A key file that is missing, or in the form of PuTTY, is left out with a note, and the entry asks for a password. For rclone and ssh it blocks the entry, because their settings say exactly how to sign in. The agent can stand in for the password of every server with SSH.
- *Who is it?* A connection that lacks its user is the same as a saved one only if that has the same name, and never the same as another one in the file: two people have two folders at one server, and what is built on one of them must not end up in the other. One that lacks its address is the same as none.
- *Ways.* A file of filebridge can name anything as the way to a server. What `AddAll` would refuse is blocked in the preview, or it would keep all others from being saved.
- *Line breaks.* No value of `rclone.conf` can have one, but XML and JSON can. One in a user name would be a second command for an FTP server, so it blocks the entry (*tried*).
- *On a Mac*, the system asks the user before a program looks into the folder of another one. So the list of programs only looks whether that folder exists, and the question comes when somebody wants the bookmarks (not tried on a Mac).
- *Passwords that do not come:* the entry `needs` them. Not built: with `later` it is saved without them. The connection then has them in `ask`. The engine does not even try to sign in without them, because a server counts each wrong try. The row shows "Enter the password".
- *Without encryption:* plain FTP (`Protocol` 0 and 6 in FileZilla, `ftp` in Cyberduck, `Ftps=0` in WinSCP) comes with `explicit_tls`, and the note `encrypted_now` says that the server has to be able to do that. The password never goes out without TLS. `dav` stays blocked as today, because there is no way to ask such a server for encryption.
- *Servers of Amazon* come as a region only if their name has one and nothing else that counts. Any other, such as the one of a private network (`vpce`), comes as an `endpoint`, because rclone would build another name out of the region.
- *Services with a sign-in in the browser* come with the note `sign_in_later`. Types that filebridge does not have (iRODS, DRACOON and others) and a Cyberduck bookmark that lacks what its connection profile knows (`Provider`, for example for Swift) are blocked with that reason.
- *Left out with a note:* active FTP, other character sets, time zones, commands after the sign-in, the FTP account (`Logontype` 4), client certificates, `.ppk` keys, the limit of connections and the bookmarks inside of a site of FileZilla, the command with which WinSCP starts SFTP, the only key that WinSCP takes for the server of a tunnel (`TunnelHostKey`, which the note shows, so that people can compare it at the first contact), the settings `Custom` of Cyberduck, and the folder for downloads if the file is not at its usual place. A bookmark that Mountain Duck only reads gets the note `read_only`, because filebridge can write there. Colours, the upload folder, synchronized browsing and the public web address change nothing and get none.
- *Blocked:* sites that WinSCP encrypts itself (`EncryptKey`), because an upload would not be encrypted; a proxy that filebridge does not have, also one for FTP (`FtpProxyLogonType`); a tunnel for anything but SFTP.
- *Limits:* 1 MiB for a file, 4 MiB for all files of a request, 64 KiB for a bookmark and 1,000 of them, 20 levels of folders, 1,000 bytes for the address of an SSH server or its proxy. Each entry keeps the servers on its way, so a file of 600 KB with a long one had taken 1 GB of memory. Go's XML reader knows no entities of the file (*tried*). A broken `.duck` costs only itself, with a warning.
- *Which program?* A file that somebody chooses needs no source: each reader says whether it is one of its own.
- *What the programs themselves have written:* FileZilla 3.69.6 on Linux, with and without a master password; the library of Cyberduck 9.7.0, a bookmark for each of its 32 protocols; WinSCP 6.5.5 in Wine, with long passwords, a tunnel, a proxy and other letters. That has corrected three mistakes: FileZilla leaves the `=` at the end of its public key out, WinSCP reads letters without a mark as above, and three names of protocols were missing. Not tried: the kinds that only FileZilla Pro has (its numbers from 7 on are from other sources), Mountain Duck, and files from Windows and a Mac.

### Export

- The file has the label, the type, the root, the start folder, the groups and the options of the chosen connections. User names are a choice (on), notes with `description` too (off: "Notes can contain passwords"). Without user names, the answer lists the connections whose folder or address still has the name in it, such as `/home/anna`.
- *The form* is JSON, `{"filebridge": "connections", "version": 1, "connections": […]}`, see `internal/imports/exported`. `asks` has the names of what the connection has and the file does not, so the import can ask for it. An address that had a password in it is there without it, and the import asks for the whole one.
- *Only what is known to be harmless goes in* (`internal/connection/export.go`): options of the class plain, addresses without their login and without what stands behind a `?`, and key files below the home folder. The variables of `set_env` stay here, because they can have any text in them. A test fills in every option of every provider.
- *Never in it:* options of the class secret, passwords in addresses, options that no form has, what belongs to a session (`Passing` in `policy.WrittenBack`), ids, server keys, the download folder. A key file is written as `~/…` if it is in the home folder, and otherwise left out. The answer lists what was left out.
- *What rclone has found out* (`Lasting`) comes along if it is no secret, because it says where the connection leads. OneDrive does not open without both `drive_id` and `drive_type`, and with the first one a new sign-in asks for neither (*read*, `isSignedInAgain`).
- `jump`, and the connection on which one is built, become the key of another connection in the file. If that one is not chosen, it comes along, and the answer names it in `added`: without it, nobody could use the others.
- An encrypted folder on this computer names a folder that is another one elsewhere. Its path is in the file, with `~` for the home folder, and the answer says so.
- The client writes the file. The command line gives it the mode 0600 and never replaces one without `--replace`.
- An import treats it like a file of a stranger. A newer format is `file_invalid` with the text that a newer version has made it.
- *Rejected:* writing `.duck`. It has no place for most options of rclone, and people would share it for programs in which nobody has tried it.
- "Copy address" gives the address of a connection, without the password, and reading it gives the same place again. A server of one's own with S3 always has its port in it, and never the key id. What no address can say, such as an `endpoint` with `http://`, has none, and the menu does not offer it.

### Proxy

| Setting | Meaning |
|---|---|
| "Like this computer" (`system`), the default | the variables `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY` of the engine if there are any; otherwise what the desktop says for each address |
| "Directly" (`direct`) | never a proxy, also with these variables |
| "This one" (`fixed`) | an address `http://`, `https://` or `socks5://`, and exceptions |

- *An option of the connection goes first* (`socks_proxy`, `http_proxy`), then its own "directly", then this setting. For a server behind others (`jump`), it is about the way to the first one.
- *How.* If a proxy can apply, the backend gets the address of a SOCKS server of the engine, the one of `internal/rcl/way`, with a password of its own. Behind it, the **outlet** decides for each server anew and connects. So one connection can reach two servers in two ways, and a change counts from the next connection on. If the answer for the main address is "directly", the backend connects by itself, as today. For services without an address in their options, the answer for `https://example.com/` counts; nothing is sent there.
- *Into rclone:* `sftp` and `ftp` take `socks_proxy`. All with `fshttp.NewClient(ctx)` take `HTTPProxy` from the settings of their opening, and give the name of the server to the proxy without looking it up (*tried* with `webdav`). `swift`, `azureblob`, `azurefiles` and `protondrive` share one transport, whose function `Proxy` the engine sets once, at the start (*tried*); so "directly" for one connection does not count for them, and the form does not offer it. `iclouddrive` ignores its opening and takes the settings of the process (*tried*). There the engine puts a user of the SOCKS server for everybody, at the start. So whatever a later rclone opens in a new way goes through the outlet too, and not past it.
- *The variables* are read once, at the start of the engine, and then taken out of its environment: rclone follows them wherever `HTTPProxy` is empty, also if the user has said "directly" (*tried*).
- *What cannot go through a proxy:* `smb`, `hdfs` and `storj`, which connect by themselves (*read*, `backend/hdfs/fs.go:94`, `backend/storj/fs.go:276`), and every backend that is not on the reviewed list of slice 6. With `fixed` it is refused, `option_denied` with the field `proxy`, unless the server is an exception. With `system` it goes directly, and the check says so.
- *Exceptions:* names, `*.corp.example`, address ranges. This computer always. "Servers in my own network" (on) are private and link-local addresses, `.local`, and names without a dot. Only what is written counts: a name is not looked up for that, because the question would go past the proxy.
- *Several answers of the system* are tried in their order. The next one counts only if the one before does not answer, also "directly" if the system names it.
- *A silent proxy* is `remote_unreachable` with its name: "The proxy proxy.example:3128 does not answer." One that refuses the sign-in is `remote_auth_failed` with `details.proxy`. The gate then waits for a person, because an office account can be locked after a few wrong tries. A refusal counts for all connections until the setting changes.
- *A password for the proxy* is a secret in the sealed file. It goes only to an `https://` proxy or to one on this computer, because `http://` and `socks5://` send it readable. The same holds for a login in an address from the environment or the desktop. Then no connection is made: `remote_auth_failed` with `details.proxy`, "This proxy wants a password, and would get it without encryption." Today such a proxy in `HTTPS_PROXY` works for services over HTTPS, so the owner decides before slice 6 (question 1). An address is shown and logged without its login.
- *Server keys* are asked and kept under the plain address, unlike with `socks_proxy`: a laptop that is in the office on one day and at home on the next would be asked twice for each server. If another server has the same private address there, that is a changed key, and nothing is sent.
- *A change* closes everything that is open and tells the queue. It is in the store, so a lost database does not send anything past a proxy. If the store is locked, no connection opens anyway.
- *On Linux* the desktop is asked through `org.freedesktop.portal.ProxyResolver` on the session bus. With GNOME it answered for `https`, `sftp` and `ftp`, followed exceptions and a change while running, and read a PAC file (*tried*). Without an answer in 5 seconds or without a portal, as on a server, only the variables count. *On macOS* it is `CFNetworkCopyProxiesForURL`, through `purego` as in `internal/vault` (not tried). If the Mac uses a PAC file, `system_problem` says that filebridge cannot read it and goes directly.
- *The environment:* `FILEBRIDGE_PROXY` for the engine is `system`, `direct` or an address, and wins over what is saved. A login in it is an error at the start. The setting then says where it comes from and cannot be changed. The same holds for later settings: `FILEBRIDGE_` and the name. Passwords have no variable, because each program that the engine starts would inherit them. A script writes `printenv NAS_PASSWORD | filebridge connections add … --secret pass`.

### Passwords that are not saved, and patience

- "Use it until filebridge stops" keeps a secret in memory only. The name is in `ask`, and no file has the value: a wrapper around the store takes it out before each save. If it was saved until now, it leaves the backup copy too: nothing else would write that copy soon (*tried*). Everything that rclone writes by itself and that is secret, such as a session, then stays in memory too.
- After a restart, or when the system ends the engine, all that needs the connection waits for the person: `remote_auth_failed` with the field, before any server is asked. The row, the transfers and the volumes say "This connection needs its password".
- The dialog has two buttons and no switch, so nobody saves a password by accident.
- Not for providers that ask something (`policy.SignInOf`): after a restart, a field for a password cannot answer a page or a code.
- *Patience* (`wait`): how long a call waits without a sign of the server, 10 to 300 seconds, 30 if nothing is said, for one connection. Making the connection may take half of it, and at least 15 seconds. It helps with disks that sleep. Copies keep their 10 minutes, and volumes their 30 seconds, because a program must not hang for longer.

## 4. What there is already

- *Imports* (*read*): `internal/imports` turns a `found.Connection` into an entry, compares it with what is saved and saves everything at once (`Store.AddAll`). A reader needs only to fill in that struct; `Folder` is there and not used yet. `Runtime.Obscure` hides typed passwords.
- *Rules* (*read*): `policy.SaysWhere`, `NamesServer`, `OneHolder`, `WrittenBack`, `ImportOption`, `CheckTransport`, `SplitURL`. `connection.Service.Update` changes the user and secrets, and nothing else.
- *Server keys* (*read*): `hostKeys` reads a key without signing in. `sshServer.dial` is the only place where the engine itself connects, and `signin/oauth.go` has a client of its own.
- *SOCKS* (*read*): `way/socks.go` serves several ways at one port and remembers why a target was not reached (`Way.note`), so that `failureOnTheWay` can say it.
- *rclone:* `fshttp.NewTransportCustom` takes `ConfigInfo.HTTPProxy`, and otherwise `http.ProxyFromEnvironment`. So today HTTP services follow `HTTPS_PROXY` of the engine, and SFTP and FTP do not. `ConfigInfo.ConnectTimeout` counts for each opening (*tried*). A proxy in `HTTPProxy` is used for this computer too (*tried*), so the outlet has to leave that out.
- *Formats* (*read*, no code taken over): `HostDictionary.java` and `Host.java` of Cyberduck; `server.h`, `site_manager.cpp`, `xml_file.cpp` and `serverpath.cpp` of FileZilla 3.68.1; `SessionData.h` and `SessionData.cpp` of WinSCP; `gtkbookmarksmanager.c` of GTK. A sample of each of the first two was read with Go's XML reader (*tried*).
- *Exceptions:* `golang.org/x/net/http/httpproxy` is in the module already.

## 5. The API, the commands, the screens

| Route | Result |
|---|---|
| `PATCH /v1/connections/{id}` | also words, root, all options, `where`, `same_files`, `make_public`, `ask`; 200 with the connection |
| `POST /v1/connections/{id}/copies` | `{label, root}`, and from slice 2 all that a change can have, under the same rules, but nothing depends on a copy; 201 `{connection, notes}` |
| `POST /v1/addresses` `{address, highest}` | 200 with a `wire.Address`; no server is asked. Commands set `highest`, see section 3 |
| `POST /v1/exports` `{connections, users, notes}` | 200 `{file, names, added, left_out, still_named}`; `file` is the text |
| `POST /v1/imports` | `source` can be empty, `files` takes several, and `without_password` goes on without the master password of FileZilla |
| `GET`, `PATCH /v1/settings` | all settings, now only `proxy`; a part that is missing stays. The limits for transfers belong here too: whoever comes first makes the route and the page |

New codes: `secrets_required` (422, `details.fields`). `in_use` of a change has `uses`, `volumes` and `connections` in its `details`, and `same_files` is true there if that would be enough.

```
filebridge connections add sftp://anna@nas.example/srv/photos --secret pass [--label NAS] [--do-not-save pass]   (the last one from slice 7, also for change)
filebridge connections change NAS [--label …] [--note TEXT|-] [--group …]... [--no-groups] [--start PATH] [--download-to FOLDER]
                                  [--root PATH] [-o name=value]... [--secret name]... [--same-files] [--make-public] [--wait SECONDS] [--proxy direct|default]
filebridge connections copy NAS --label "NAS, music" [--root /srv/music]   and from slice 2 all that change has
filebridge connections list [--group NAME] [--sort name|server|type|used]
filebridge ls|cp|mv|rm|mkdir|mount …   NAS:x, c_abcdefghijkl:x or an address, wherever ID:PATH was possible
filebridge import filezilla|cyberduck|winscp|filebridge [FILE...]        not built: addresses, --later
filebridge import FILE...                               which program it is from, the engine sees
filebridge export NAS... | --all  -f FILE [--no-users] [--notes] [--replace]
filebridge settings [proxy system|direct|URL [--except LIST] [--secret proxy_password]]
```

- *Connections:* the field has the text "Search, or enter an address". For an address, a button "Connect" appears below it. Beside it are "Group" and "Sort by: Name, Server, Kind, Last used", and a switch "Short rows". The page takes dropped links and files. The browser keeps the order, as it keeps the colours.
- *A row* shows its groups and the first line of the note. Its new menu "More" has "Change…", "Duplicate…", "Copy address", "Export…" and "Delete…".
- *An address that is not clear* opens a question: which of several connections is meant, or, if only the root does not fit, whether to open one as it is, to add a second one like it, or to fill in the form. The answer about an address is dropped if the user has typed something else or has left the page meanwhile. The field is empty as soon as the address is used, because a password can be in it.
- *The page "Change":* "Name and notes", "Server" and "More settings", with the fields of the form. After a new server, the empty password field says: "This is another server, or another way to it. Enter the password again, so that it does not go to a stranger." What was typed stays until the page is left, so a typing mistake in the address costs no second password. Only if another window has changed the server or the user meanwhile, the typed passwords go. After a new start of the engine, `where` is another one too, so the page compares what it has shown before it alarms anybody. A new folder and a new sign-in cannot be saved together, because transfers would go on in the new folder of the old server: the page says so at the folder, and the command at `--root`.
- *The question:* "Are the same files there?" with "3 transfers and 12 things in the trash belong to this connection. If other files are there, these transfers will fail or go on at the wrong place and what is in the trash cannot be put back until you change this back." The buttons are "Yes, the same files", "Save as a new connection" and "Cancel". The second one makes a copy with everything that was typed, the password too, because it was typed for this server. It is called "NAS 2" until somebody changes that, and the old connection stays as it is. At a service that asks something first, such as a sign-in in the browser, it opens the form of a new connection with everything filled in but the saved secrets, which the engine never gives back. For a new key of an account and a new sign-in, the page only says "Use the same account as before.", as today.
- *Import:* one row for each program, "Choose a file…", which takes several, and for FileZilla the question about its master password with "Go on without it". Not built: "I will enter the passwords later" in the preview.
- *Export:* "Only this one" or all, "With user names", "With notes", "Save file", and then: "Passwords are not in it. Also left out: …". With the notes it adds "except for what people have written into the notes", because nobody has looked through them.
- *Settings* is a new page with "Network": "Like this computer", "Directly", "This proxy", the exceptions and "Servers in my own network". It says what the computer uses now: "At the moment: proxy.example:3128".
- *The password dialog* has "Save the password" and "Use it until filebridge stops".

## 6. The contract

In `internal/store/details.go`; `Connection` gets it embedded, so each field stands beside `label` in the file. A field is declared only in the slice that obeys it: 1 has the first four, 4 `Ask`, 6 `Direct` and `Proxy`, 7 `Wait`.

```go
// Details is what a person has chosen for a connection, beside its options.
type Details struct {
	Note       string   `json:"note,omitzero"`
	Groups     []string `json:"groups,omitzero"`
	Start      string   `json:"start,omitzero"`       // a folder, relative to the root
	DownloadTo string   `json:"download_to,omitzero"` // an absolute path on this computer
	Ask        []string `json:"ask,omitzero"`         // names of secrets that the file does not have
	Wait       int      `json:"wait,omitzero"`        // seconds; 0 for 30
	Direct     bool     `json:"direct,omitzero"`      // no proxy, whatever the settings say
}

// Proxy is a field of the payload. nil means that nobody has chosen: the proxy of the computer.
type Proxy struct {
	Mode     string   `json:"mode"` // "system", "direct" or "fixed"
	Address  string   `json:"address,omitzero"` // without a password
	Password string   `json:"password,omitzero"`
	Except   []string `json:"except,omitzero"`
	OwnNet   bool     `json:"own_net,omitzero"`
}

// In Store, each one save:
// Edit changes a connection as change says, and trusts the keys, unless their address has one. The id stays. The old file goes to the
// backup first. If change takes a secret or the text of a note away, this connection is there as Delete leaves it: without its secrets and
// its note. SetProxy does the same with a password that is taken away.
Edit(id string, keys []TrustedKey, change func(*Connection) error) error
Proxy() (*Proxy, error); SetProxy(*Proxy) error

// WithMemory keeps the secrets that Ask names, and what isSecret says of names that rclone writes then, out of the file. Readers
// find them among the options, as long as the engine runs.
func WithMemory(s Store, isSecret func(typ, option string) bool) Store
```

*The version of the file.* Each slice with a new field takes the next free number when it is merged, and so does `lenses.md`. A file has the highest number that its content needs. An engine that does not know it says that a newer version has written the file, and changes nothing. One number for all would not do: an engine with slice 1 would call a file with a proxy damaged, or go past the proxy (*tried*). The database gets one migration, also with the next free number:

```sql
-- When somebody has last used a connection. Nothing depends on it.
CREATE TABLE connection_uses (
	connection TEXT PRIMARY KEY,
	used_at    INTEGER NOT NULL
) STRICT;
```

```go
// Package address reads what people type or drop, and writes addresses. It imports only the standard library, x/net/idna and wire.
package address

type Place struct {
	Types       []string          // of providers, the most likely first; none for a name or an id of a saved connection
	Connection  string            // that name or id, or wire.LocalID for this computer
	Options     map[string]string // never with a secret
	Root, Path  string            // Path is relative to Root
	FromHome    bool              // the path begins in the home folder of the user
	LeftOut     []string          // "password", "access_key_id": the form asks for them
	Notes       []wire.ImportNote // encrypted_now, two_ways, other_letters, rest_left_out
}
func Read(text string) (Place, error)                                            // option_invalid; never repeats the text
func Write(typ, root, start string, options map[string]string) (string, bool)    // false if an address could not say everything
func (p Place) Fit(typ, root string, options map[string]string) Fit              // how a saved connection fits a place
func (p Place) Name() string                                                     // for a new connection: the server or the bucket

// In internal/policy: whether another value makes the requests go to another server or over another proxy. With "" for old, whether
// it can. Of sas_url only what stands before the ? counts, of connection_string all but its keys, and access_grant always counts.
// MakesPublic says whether everybody can read what is uploaded with this value.
func MovesServer(class Class, provider, name, old, value string) bool
func MakesPublic(provider, name, value string) bool

// In found.Connection, new: Typed has passwords as somebody has typed them, Lacks what the file does not have, with the reason.
Typed map[string]string; Lacks []Note; Note, Start, DownloadTo string
// Each new reader, in internal/imports/{filezilla,cyberduck,winscp,exported}, also takes what only it needs, such as the master password:
func Is(data []byte) bool
func Read(data []byte, …) (all []found.Connection, warnings []string, err error)

// Package outlet, in internal/rcl/outlet, knows no rclone.
type Rule struct { Mode string; Proxy *url.URL; Except []string; OwnNet bool }
// System says what this computer uses for an address, in its order. "direct://" is no proxy.
type System interface { Lookup(ctx context.Context, target *url.URL) ([]*url.URL, error) }
func New(rule Rule, system System, dial func(ctx context.Context, address string) (net.Conn, error)) *Outlet
func (o *Outlet) Applies(ctx context.Context, target *url.URL) (bool, error)          // whether a proxy could be used
func (o *Outlet) Dial(ctx context.Context, scheme, address string) (net.Conn, error)  // *Error names the proxy
func (o *Outlet) Set(Rule)

// In internal/rcl/way: the address of the SOCKS server for one user of an outlet, until close.
func (w *Ways) Through(dial func(ctx context.Context, address string) (net.Conn, error)) (address string, close func(), err error)
```

In `internal/wire`, new in `address.go`, `export.go` and `settings.go`:

```go
type Address struct {
	Matches     []Match           `json:"matches"`    // saved connections that have the place
	OtherRoot   []string          `json:"other_root"` // ids: the same server and user, but the place is not in the root
	Types       []string          `json:"types"`      // for a new one
	Label       string            `json:"label"`
	Root        string            `json:"root"`
	Start       string            `json:"start"`
	Options     map[string]string `json:"options"`
	LeftOut     []string          `json:"left_out"`
	Notes       []ImportNote      `json:"notes"`
}
type Match struct { Connection string `json:"connection"`; Path string `json:"path"` }
type ProxySettings struct {
	Mode, Address string; Except []string; OwnNet, PasswordSet bool // json: mode, address, except, own_net, password_set
	From          string // "saved" or "environment"
	Now           string // what this computer uses for a server in the internet, or ""
	SystemProblem string
}
```

Names in `Place` are those of the server. rclone writes some of them in another way, so `connection.Service` has a field `Names`, which the engine sets, and `Match.Path` and `Address.Start` are paths of the engine. The body of `POST /v1/addresses` is a `wire.TypedAddress`.

`Connection` gets `note`, `groups`, `start`, `download_to`, `ask`, `wait`, `direct`, `used_at`, `address` and `where`. `ConnectionChange` gets pointers to `label`, `root` and the first seven without `ask`, and `where`, `same_files`, `make_public` and `ask`: the names of those of its secrets that are not to be saved; one that is not named is saved. `NewConnection` and `NewDraft` get `start`, `ask` and `make_public`, and a draft for a connection that exists also `where` and `same_files`. `ImportEntry` has `groups`, `note`, `start` and `download_to`, and `NewImport` `files` and `without_password`; `later` is not built; `Details` gets `fields`, `same_files`, `make_public`, `proxy` and `uses` (`{transfers, unfinished, in_trash, unsent, links, edits}`, numbers). `ui/src/engine/types.ts` has the same names.

**Existing interfaces that change:** `store.Store` (3 methods, in `Memory` and `Sealed`; `Edit` takes the place of `SetOptions`), `connection.Runtime` (`Edit(id, keys, change)` in place of `Replace`, so that one save has everything and open backends cannot write over it; `KeysAt(ctx, connection, options) []store.TrustedKey`, which compares the key with the one that is trusted at the old address, and returns it for the new one, with those of the servers behind it; `KeysAdded(addresses)`, because a copy is saved without `Edit`), `connection.Queue` (`Uses(ctx, connection) (wire.Uses, error)`: everything that names a place there), `connection.Service` (a field `Alone func(id string, save func(volumes []string) error) error`, which `internal/engine` sets like `MayOpen`: it takes `using`, asks for the volumes and calls `save`; `Update`, for all but words, and `drafts.save` go through it), `imports.computer.places` and `Service.read` (a table of readers in place of two cases), and the guard (`Ask`, `HTTPProxy`, `ConnectTimeout` in the settings of an opening). `queue.Files`, the tables of the queue and `internal/volume` stay as they are.

## 7. The slices

Each one passes all tests and is useful alone. The numbers are files and lines, with tests.

1. **Names, notes, groups, search, duplicate** (35, 2,600). `store/{details,box,memory,sealed}.go`, `connection/{details,copies}.go`, `imports/entries.go`, `state/schema.go`, `api`, `cmd/filebridge/{connections,names}.go`, `ui/src/screens/connections/{Toolbar,DetailsPage,order.ts}`. *Tests:* SIGKILL in the middle of `Edit` leaves the old or the new file (`store/kill_test.go`); the engine before it says "newer" and changes nothing, as in every slice with a new field; an old note is not in the backup copy; a label changes while a transfer runs, and that goes on; a duplicate of Box has no sign-in; no answer and no log has a secret of the duplicate.
2. **Change where it leads** (30, 2,600). `connection/change.go`, `policy/{moves,public}.go`, `queue/uses.go` (new, only reads), `rcl/hostkeys.go`, the page "Change". *Tests:* with a second server that writes down every sign-in: a new host without a password is `secrets_required`, and that server has seen nothing; the same key keeps the password, another one does not; `in_use` for each thing that depends on it, and with `same_files` a transfer goes on at the new address with every byte; the engine is killed right before and right after the save; a password from a window, and a sign-in, that began before the server changed are both `changed`, and neither server sees them; a transfer that is made during the save; a gate that has moved with three servers behind it; `acl=public-read` in a change, a new connection and a file of rclone; for every option of every provider, a list for review says to which row of the table it belongs, and whether it needs a new sign-in.
3. **Addresses** (25, 1,900). `internal/address`, `connection/find.go`, `api/addresses.go`, `cmd/filebridge/place.go`, the field and dropping. *Tests:* a table of 100 addresses; reading what `Write` has written gives the same place, for random connections; no error and no log repeats a password; no connection is opened by reading; `cp` with an address, a name and an id copies the same file; two connections with one name, one called `nas.example`, and one with a colon.
4. **FileZilla and Cyberduck** (30, 2,400; built but for `later` and `ask`). Both readers, `imports/sources.go`, `later` and `ask` with the guard, the import page. *Tests:* files written after the sources of both programs, also broken ones, 1,000 bookmarks and names in UTF-16 lengths; random bytes never crash a reader; a server that counts sign-ins sees none without a password; plain FTP never sends one; the file changes between preview and save; a download folder from a stranger does not come.
5. **Export, WinSCP, lists of addresses** (25, 1,800; built but for the lists). `connection/export.go`, three readers, `cmd/filebridge/export.go`. *Tests:* every provider with every option filled in with a marked text: no secret mark is in the file, no name of a user if that was chosen, or it is listed, and an import gives the same place, also for OneDrive and Jottacloud; a file is never replaced; a full disk leaves no half file.
6. **Proxy, on Linux and macOS** (40, 2,900). `rcl/outlet`, `outlet/system_{linux,darwin,other}.go`, `way/through.go`, `rcl/guard.go`, `internal/settings`, the page "Settings". *Tests:* in a network without a way out, an SFTP, an FTP, a WebDAV, an S3 and a Swift server are reached only through a proxy that counts, and with `fixed` no packet goes anywhere else; the proxy goes silent, comes back, refuses, and ends in the middle of a copy, which then goes on; a change while a copy runs; "directly" with variables set; every backend is on a reviewed list as "by its opening", "shared", "of the process" or "not at all", and one of the last kind is refused with `fixed`; a login in `HTTPS_PROXY` reaches no `http://` proxy; the portal on a bus of its own. If it grows beyond the limit, macOS becomes a slice of its own.
7. **Passwords that are not saved, patience** (20, 1,300). `store/unsaved.go`, `rcl/do.go`, the dialog. *Tests:* after each save neither the opened file nor its backup copy has the secret, also one that was saved before, and also after a token was renewed; after a restart a transfer waits, and goes on once the password is entered; a server that answers after 40 seconds works with `wait` 60 and not without.

Slices 2, 3, 4 and 6 need only slice 1. 5 comes after 4, for the table of readers and `files`, and so does 7, for `ask`. 2 comes early, because a server with a new address is the most common reason to change a connection.

## 8. Risks and open questions

- **Two engines, one file.** A copy of the store on an older version is refused as soon as a connection has a note, a group, a start folder or a download folder. The way back is to empty all four in every connection, or the backup copy of before.
- **Other programs change their formats.** The readers take only names that they know, and say what they have left out.
- **macOS can ask or refuse** when a program reads the folder of another one in `Group Containers` (not tried). The read has a limit of 10 seconds, and "Choose a file…" always works.
- **Cloned machines** can show the same server key. Whoever moves a connection from one to the other sends the saved password there without a question.
- **The outlet copies every byte once more** within this computer. That costs only those who have a proxy, and iCloud always.
- **Not tried:** KDE and its proxy settings; the Mac; a real proxy with a sign-in; files from the real programs on Windows and a Mac.
- **An alias of `~/.ssh/config`** can be the server of a bookmark, because Cyberduck reads that file too. filebridge takes it for a name of the network and does not find it. The import of ssh has the right address.

For the owner:
1. Most office proxies with a password speak only `http://`, where everybody on the way can read it. This design refuses that, after the rule that no password travels without encryption. It also stops offices where such a proxy in `HTTPS_PROXY` works today, so this has to be decided before slice 6. Shall there be an exception, with a clear question? Today `socks_proxy` of a connection already allows it, and that would have to be decided in the same way.
2. A typed `ftp://` address of a public server without TLS does not work, although no password is at stake. Shall `anonymous` be allowed without encryption?
3. The export is a format of our own. Is a `.duck` file for colleagues with Cyberduck wanted all the same?
4. Is it right that `system` is the default? For people with a proxy on their desktop, SFTP then goes through it for the first time.
