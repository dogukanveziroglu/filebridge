# filebridge

filebridge is a client for remote storage: cloud drives, object stores, and SFTP, SMB,
WebDAV and FTP servers. It is meant to become a desktop app for macOS, Linux and Windows
that shows remote files next to local ones. The storage providers come from
[rclone](https://rclone.org), which is built in.

## Status

Early development, not ready for real use. This repository holds the engine, a Go program
that the later apps will talk to, and two clients for it: screens in the browser and a
command line.

What it can do now:

- list the folders of this computer and of servers, two of them side by side in the browser,
- look for names in all folders below one, and work out how much is in a folder,
- copy files and whole folders between this computer and servers, and from one server to
  another,
- copy files and folders that you drop into the browser from other programs, paste there, or choose
  with *Upload…*, also if the browser is on another computer,
- go on with a copy by itself after a lost connection or a restart; pause, resume, cancel
  and try again what has failed,
- limit the speed, for everything together, for some hours of the day, or for one transfer,
- verify every copy before it counts as done, and name everything that was not copied, with
  the reason,
- replace files that exist already at the target, or only those that were changed since; the old
  versions go to the trash,
- look into a picture or a text without copying it, and see what is known about a file,
- open a file of a server in its usual program, or in the editor of your terminal, and send each save by itself,
- compare two folders, on this computer or on any two servers, show what is new, changed, renamed or deleted before
  anything happens, and then make the second one like the first; keep that as a job, for a backup,
- rename and duplicate things, make folders and empty files, and delete things into a trash, from which
  they can be put back at any time, also in object stores that speak S3,
- move things to another folder, also of another connection: then everything is copied and verified,
  and the originals go to the trash,
- delete for good what is in the trash, on this computer, over SFTP and SMB and in S3, and in part over
  FTP and WebDAV,
- show a server or a service as a folder of this computer, or as a drive with a letter on Windows, so that every program can
  read what is there, and also save there if you want that,
- start by itself when you sign in to the computer, with these folders,
- show with an icon in the menu bar or in the tray whether something is still on its way or needs you, open these
  folders from its menu, and say with a notification when something is done or needs you,
- make everything wait with one click, for an hour, until the morning or until you go on,
- make a link with which others can open a file in S3, for up to 7 days,
- list the old versions of a file, which S3 or Nextcloud has kept or filebridge itself has replaced, and save each
  of them to this computer,
- sign in to online services such as OneDrive, Dropbox and Google Drive in the browser, also if the
  browser is on another computer,
- keep files in an encrypted folder on this computer or on a server, where nobody can read them or their names, and
  open the folders that rclone has encrypted,
- create or open a Cryptomator vault, back up its key files, save changes on supported servers and lock it again,
- show a folder as a connection of its own, or several folders of different servers side by side in one,
- keep connections, their passwords and sign-ins in an encrypted file, with notes, groups and a folder
  for downloads,
- take over connections that rclone and SSH know already, also what rclone builds on others, such as `crypt`,
  and open an address such as `sftp://nas.example.com/photos`,
- ask before it trusts an SSH server, and stop when the key of the server has changed,
- ask about the certificate of a server at home that your computer does not trust, for FTP, WebDAV, S3 and Swift,
- reach a server through one or more other SSH servers, as with `ProxyJump` in SSH,
- sign in to SSH servers that want a one-time code or a yes on your phone, once for everything.

Nothing is replaced unless you ask for it, and then the old version goes to the trash. Nothing is
deleted for good before you ask for that there. The few cases in which a server or a disk does not
let us keep that are listed in the [engine design](docs/design/engine.md), section 11.

What it cannot do yet:

- carry changes between two folders in both directions, and begin a job by itself at a certain time or after a change,
- delete anything for good at an online service, folders over WebDAV, and anything on FTP and WebDAV
  servers that it does not know: there, what is in the trash still takes up space,
- rename or delete in other object stores than S3, such as Azure or Google Cloud Storage; and in S3,
  replace files or move something into another bucket or to another connection,
- reach FTP, WebDAV, S3 and SMB servers through an SSH server,
- open a file in another program than the usual one, or show a PDF or a film on the screens,
- share a file at another service than S3, share a folder, or take back a link,
- put an old version that S3 or Nextcloud has kept back in its place, or list those of another service,
- let programs save in the folder of an object store,
- change the server through which a connection is reached: remove it and add it again, after its
  transfers have ended or were cancelled,
- write to what rclone keeps in several places (`union`, `chunker` and `compress`),
- write a Cryptomator vault inside another vault or in an object store,
- copy permissions, or symbolic links of this computer, which are skipped and named,
- connect without encryption (plain FTP, `http://`), except to this computer.

What is built for Windows has not been tried there by people yet.
The tests run on Linux and macOS, and most of them on Windows, with servers that are made for them and with real ones:
OpenSSH, Samba, Apache, vsftpd and ProFTPD. Folders that show a server were tried with command line programs.
The screens are tested in Chromium and in WebKit, the engine of Safari. Nobody has worked with them in Safari itself or in Firefox yet.
On a Mac, Finder has also copied, renamed and deleted files and folders there, and a small program has saved documents as those of
macOS do. On Windows, a script has worked with the Explorer and Notepad. On Linux, no file manager and no desktop
program was tried yet. Nothing has been tried with real cloud services yet: the sign-in and S3 are tested with programs that stand for them. Try S3 with files first
that you can lose.

## Build

You need Go 1.27.5 or later, and Node.js 20.19 or later for the screens. The first build
takes a few minutes, because it includes every rclone provider.

```
cd ui && npm ci --ignore-scripts && npm run build && cd ..
go generate ./internal/webui
go build ./cmd/filebridge
```

Without the first two lines you get a program without the screens; the command line works
all the same.

## Packages

There is no release yet, because filebridge has no licence. This makes everything that a release will have, on Linux
and in a few minutes: archives for macOS, Linux and Windows, DEB, RPM, and files for Homebrew and Scoop. See
[how a release is made](docs/release.md).

```
scripts/release.sh 0.1.0 OUT
sudo apt install ./OUT/filebridge-0.1.0-linux-amd64.deb       # Debian and Ubuntu
sudo dnf install ./OUT/filebridge-0.1.0-linux-amd64.rpm       # Fedora
```

A package puts `filebridge` into the menu of your desktop, and completions for your shell and `man filebridge` beside
it. It starts nothing by itself: choose *filebridge* in the menu, or run `filebridge ui --start`, which starts the engine
if none runs and opens the screens.

- **After an update,** an engine that runs goes on with the old version, also with your folders and transfers, and the
  screens and `filebridge status` say so. Close what programs have open in folders of filebridge, and run
  `filebridge engine stop` and then `filebridge engine start`. Transfers go on where they were. Folders that you have not
  mounted with `--at-start` have to be mounted again. On Windows, the engine has to stop before the program can be
  replaced. On a Mac, a window asks once for the password of your keychain when the new engine starts, because filebridge
  is not signed: choose *Always Allow*. Until then, connections cannot be used.
- **Before you remove it,** look at `filebridge unsent`, and run `filebridge engine at-sign-in off` and `filebridge engine
  stop`. Your connections, their key, and what was not sent to a server yet stay on this computer, and a later
  installation finds them again. To delete them too, delete the folder that is named under "Where connections are kept",
  and on Linux also `~/.local/state/filebridge`.
- `filebridge version` says what you have, and `filebridge licences` shows the software of others in it, with its terms.

## First steps

Start the engine. It does all the work, in the background, until `./filebridge engine stop`:

```
./filebridge engine start
```

`./filebridge engine run` does the same in the terminal, and shows there what it says, until you press Ctrl+C.

On a desktop, the first start puts a key for the saved connections into your keyring, and on Windows
into a file that only your account can open. On a server without a desktop, run
`./filebridge init --key-file ~/filebridge.key` once before it (see "Where connections are kept").

Then open the screens in your browser. Over SSH, the command prints an address and a code
instead. With `--start` it starts the engine too, so that is all you need the next time:

```
./filebridge ui
```

1. **Add a server.** Under *Connections*, choose *Add connection* and then *SFTP*. Give it a
   name, enter the server, your user name and the password, and press *Save and check*.
   If a server can only be reached through another one, choose that one under *Reach it through*.
   *Another server…* adds it without leaving the form. A server that only leads to others, such as a
   bastion, needs no files for that.
2. **Approve its key.** The first time, filebridge shows the fingerprint of the server's key
   and sends nothing before you have answered. Compare it with the one that the
   administrator of the server gives you, then press *Trust this key*. If the key is another
   one later, everything stops with a warning.
   A server with WebDAV, S3 or FTP shows a certificate in place of a key, and your computer usually
   knows whether it is right. If it does not, filebridge asks you, see "Servers with a certificate of
   their own".
3. **Copy a folder.** Press *Open* next to the connection. On the left is this computer,
   beginning in your home folder, on the right the server. Open the folder at the target,
   click a folder on the other side and press *Copy to ...*, or drag it over.
   Cut, copy and paste work too, with the usual keys or a right click. That menu also has *Duplicate*,
   *New file*, and the list as text for other programs.
4. **See how it goes.** The line below the panes shows the copy, *Show details* every file.
   You can close the page: the engine does the work. Only files from another program have to
   be handed over first, and the page says when that is over. After a restart of the engine, open the
   screens again with `./filebridge ui`. A new window begins with the two folders in which you were.

If a name exists already at the target, the copy gets a new one, such as `name (2).ext`. At
the bottom right you can choose something else: skip such files, replace them, or replace them
only if the new one is newer. The old version of a replaced file goes to the trash. The choice to
replace holds for the folder that is open on the other side. If you make it before you have selected
anything, it holds for both open folders until the first copy. In another folder, filebridge keeps
both again until you choose it there.

Files from another program, such as the file manager of your desktop, can be dropped into a pane or on a
folder in it, or pasted with Ctrl+V. *Upload…* below each pane does the same without a mouse. If names
are in use there, you are asked what shall happen before anything is sent. The browser hands the files to
filebridge, which keeps them on the computer that it runs on until they are copied, so there has to be room for
them, and 1 GB more. If the target is on the same disk, they need twice their room until the copy has ended.
Leave the page open until everything is handed over. Browsers leave out links, and hand over 100,000 files at a
time at most. To copy a folder exactly, open it in a pane.

To find something in the folders below, type a part of its name into *Filter* and press *Search all
folders below*, or Shift+Enter. With `*` or `?` in it, as in `*.pdf`, the text has to fit the whole name.
You can copy, cut, move, duplicate and delete what was found, from many folders at once. To paste
something, go back to a folder first. A right click on a folder has *Work out the size*. If a folder
could not be read, both say that there can be more. In a bucket, each folder is a request for which the
service can charge: after 10,000 of them you are asked.

If a copy makes everything else on your line slow, limit its speed, see below.

To see what is in a file, double-click it, or select it and press F3, or the space bar on a Mac. filebridge shows pictures (PNG, JPEG, GIF and WebP, up to 20 MB) and the
beginning of a text, and says of everything else what it is. A picture is read as a whole and of a text only the beginning, and
nothing is saved on this computer.
The arrow keys go to the next file. *Keep it beside the lists* gives the preview a column of its own, which follows what you
select. Alt+Enter shows the details, and so does Cmd+I on a Mac: the whole path, the size, the times, whose the file is, and what else the server says;
what it does not say is named there too. A web page or a drawing (SVG) is shown as its text, because it can have a script in
it. Copies and programs in mounted folders go first: if the server allows only a few connections, a preview waits for them.

If a password is changed at the server, a copy waits. Enter the new one with *Change the
sign-in* next to the connection, and the copy goes on.

filebridge never copies its own folders and its key file, also not when they are inside of a
folder that you copy. They are named as skipped. It does not move or delete them either, nor a
folder that they are in, nor your home folder.

### Editing a file of a server

Select a file and press F4, or choose *Edit* in the menu of a right click. filebridge fetches a copy and opens it in the
usual program for such a file, and each save goes to the server by itself. A line below the panes says how it is: whether
the last save is at the server, on its way, or still only on this computer, and why. The version before each save goes to the trash of
the connection. *Open to read* opens a copy that is never sent. What a double-click does can be chosen in the settings at the top right.

- **If somebody else has changed the file** since you have opened it, nothing is replaced. You are asked, with both versions, their
  sizes and times: *Keep both* (yours gets a name such as `letter (conflict 2026-12-26 18.04).odt`), *Use mine* (theirs goes to
  the trash of the connection) or *Use theirs* (yours can be put back for seven days, under *Not sent*). You are also asked if the
  file is not there any more, if it is suddenly empty, or if the server refuses it.
- **While the server is away,** you can go on working and saving. What was saved waits, also after a restart of the
  computer, and is sent when the server is back. *Keep it only here…* puts the copy into a folder of yours instead.
- **What is saved without a change is not sent.** Filebridge waits for two seconds without a change, or ten seconds if it sees that
  a program still has the file open for writing. On a Mac it can see only programs of your account that the system lets it inspect.
  If a program pauses longer than the wait in the middle of a save, the first part can reach the server before the whole file.
- **When you are done,** close the file in its program and press the cross in its line. That deletes the copy. If the last save is
  not at the server, nothing is deleted. The copies are in `~/filebridge/Open files`, where only you can read them, and they are
  as readable as every file on your disk, also if the server has the file only in an encrypted form. If you forget to end one, it
  goes away a week after its last use, as soon as the computer was started again.
- **No program is ever started,** whatever a file is called and whatever is in it. Web pages, drawings (SVG) and scripts open in the
  text editor. On a Mac, TextEdit would change a web page when it saves it, so use `filebridge edit` for those.
- The screens can open a program only if you sit in front of the computer on which filebridge runs, and have opened them there with `filebridge
  ui`. Over SSH, use `filebridge edit`.
- It works wherever files can be replaced: over SFTP, SMB, FTP and WebDAV, and in encrypted folders there. In object stores and in
  read-only Cryptomator vaults, files can only be opened to read.

### Servers with a certificate of their own

A server with WebDAV, S3 or FTP shows a certificate to say who it is. A NAS or a server at home has often made its
certificate itself, or the one that it has is for another name or has run out. Then your computer does not trust it,
and filebridge sends nothing there: no password and no file. It shows you the certificate and says in plain words what
is wrong with it.

1. Compare the *SHA-256* with that of the certificate in the settings of the server itself, often under *Security*. Many
   servers do not show it there, but let you download the certificate. This command says it then:
   `openssl x509 -noout -fingerprint -sha256 -in FILE`.
2. If it is the same, press *Trust this certificate*. Enter alone is never a yes.

If your computer has trusted the server until now, filebridge says so and wants you to type `replace`. Do not do that before
you know what has changed: in a hotel, a café or an office, the network can answer in place of your server, and after a yes it
would get your password. Try it in another network first, for example with the internet of your phone. Only if the certificate
of before has run out, and nothing else is wrong with it, is a button enough.

Your answer counts for exactly this certificate, for this one connection and this address. Another connection to the same
server asks again. If the server shows another certificate later, everything that uses the connection waits, and
filebridge asks once more. That is usual about once a year, when servers get a new one, but it can also be somebody
between you and the server. You are not asked if your computer trusts the new one. The *Settings* of a connection show
what you have accepted, and *Take it back* makes filebridge ask again.

There is no such question for online services and for Seafile, for a server to which another one sends filebridge on,
and if the way goes over a proxy that `HTTPS_PROXY` names. The error says so, and what helps. If you have an authority
of your own, add its certificate to those that your computer trusts, and nobody asks you.

### SSH servers that want a code

Many servers of universities and companies want more than a password or a key: a code from an app, or a yes on your phone.
filebridge asks you then, in the words of the server. Press *Sign in*, enter what the server wants, and press Enter. The
code goes to that server and nowhere else, and filebridge does not save it. If you have saved your password with the
connection, filebridge sends it by itself, but only to a question that is certainly about the password.

One code is enough for everything: copies, lists, the folder of a server on this computer, a search, the trash. All of
that goes over the one connection that you have signed in to. It stays open until the server or the network ends it, the
engine stops, or nobody has used it for 12 hours. A short break of the network or a short sleep of the computer does not
end it, a longer one can. Then everything waits and shows *Sign in*. After the next code it goes on where it was. Nobody
signs in while you are not there, so a copy at night waits for you in the morning.

- **Duo.** The server shows a menu, such as `1. Duo Push to XXX-XXX-1234`. Enter `1`, say yes on your phone, and wait: the
  page goes on by itself. A code from the app or from a text message works too. If the server is set to send the push by
  itself (`autopush`), you get one more at the very first contact, because filebridge does not know yet that it does so.
- **A wrong code** goes to the server once. filebridge never tries again by itself, because some servers lock an account
  after a few wrong ones.
- **Without a saved password**, begin with `filebridge connections sign-in ID` at a terminal, and the server asks for the
  password too.
- **Two connections to one server** need a code each. If you want another folder of the same server as a connection of its
  own, choose the type *Folder of a connection*: it uses the same sign-in.
- **Servers on the way** to another one can ask too. The question names the server that asks.

### Limiting the speed

Choose *Limit the speed...* in the menu *Settings*. There is one limit for what goes out to servers and one for
what comes from them. Each holds for everything together, however many files and connections there are:
copies, what is read back to prove them, old versions, and what programs open and save in the folders of
"A server as a folder of this computer". A limit holds at once, also for what is on its way, and after a
restart.

- *Add hours* gives some hours of the day other limits, such as 2 MB/s up from 08:00 to 23:00 and none
  at night. They go by the clock of the computer with the engine.
- As long as there is a limit, *Transfers* says which one holds. *No limit for an hour* turns all of them off
  for that long, and *No limit* until you turn them on again. What you have set stays.
- One transfer can have a limit of its own, also while it runs: open it, and press *Limit the speed...*.
- A file that a program opens, and one that it saves, goes before the copies, and gets most of the speed as long as both
  want something. The copies go on beside it. Lists of folders and sign-ins do not wait at all.
- A copy within this computer has no limit, also not to a disk that the system has mounted from a network, and
  neither has what a server does by itself. What goes from one server to another comes through this
  computer, so it counts for both limits.
- The lowest limit is 10 kB/s out and 50 kB/s in. With less, a program would take a slow file for a broken disk.

An object store other than S3, such as Backblaze B2 or Azure, gets a large file in parts of many megabytes, each of
them as fast as the line can. There the limit holds over time, and not in each second.

### Pausing everything

In a train with a bad line, in a hotel that counts megabytes, or when you see that the wrong folder is just being deleted: press the two bars
at the bottom of the screens, or choose *Pause everything* in the menu of the icon. It lasts for an hour, until the morning (08:00), or until
you press *Go on*, which is then on each page and in the menu. At a terminal it is `filebridge pause`, also with `--for 2h` or
`--until 06:30`, and `filebridge resume`.

- **What waits:** every copy, move and deletion, every comparison, and what programs save in the folders of "A server as a folder of this
  computer". Nothing of it is lost and nothing counts as failed. A large file goes on where it was, as after every pause; what a program has
  saved is sent from its beginning.
- **What goes on:** lists, previews and downloads that you ask for yourself, and **what programs open, rename and delete in these folders**. A
  program that had to wait for hours would stand still, and your desktop with it. So if a file manager is just deleting the wrong folder there,
  stop it in the file manager. If you want nothing at all on the line, unmount the folders.
- **It lasts over a restart** of the engine and of the computer. So do not forget it: the icon has two bars, each page says it, and after a
  day a notification does too.
- **Programs go on saving,** and their files stay on this computer. Their room is limited ("Saving in such a folder"). When four fifths of it
  are used, filebridge says so.
- What you have paused by itself before stays paused afterwards.
- **A script** does not wait for the end of a pause: `cp`, `mv`, `run` and the others end at once with the exit code 6. What they have
  begun stays in the list and goes on by itself.

### In the background, and when you sign in

`engine run` needs its terminal. This starts the engine in the background, says when it is ready or why it is not, and lets
you close the terminal:

```
./filebridge engine start
```

And this starts it whenever you sign in to the computer. The same switch is on the screens, in the menu
*Settings* at the top right:

```
./filebridge engine at-sign-in on
./filebridge engine at-sign-in        # says how it is
./filebridge engine at-sign-in off
```

It is only about you, needs no administrator, and starts or ends nothing at that moment. Folders of servers that you have
mounted with `--at-start` are there again after each sign-in, as soon as the engine and the server are.

- **Put the program into its place first.** The system starts it from where it is now. If you move it, switch this on once
  more there; `at-sign-in` says when the program is missing or is another one. A new version at the same place is started
  the next time. With `--home`, each folder has a switch of its own.
- **To put a new version in its place,** run `engine stop` first. On Windows, the file is in use until then. On a Mac, a program that was
  written over with `cp` or `scp` while it ran is damaged for the system, which ends each start with nothing but "killed". Then
  delete the file and copy it once more.
- **Before you delete the program**, run `engine at-sign-in off` and `engine stop`. Then nothing is left that starts.
- **`engine stop`** ends the engine until your next sign-in. If it crashes, systemd starts it again, and so does macOS while this
  is switched on, but not more than five times within a few minutes. `filebridge status` says why the last one has failed.
- **Your keyring** on Linux can still be closed at that moment. The engine waits for 20 seconds, and then your system asks for its
  password. If you say no there, everything goes on as soon as the keyring is opened for another program.
- **A folder for `--home` on another disk** can come later. The engine waits for it, and makes no new one in its place.
- **On Linux**, it is a service of systemd (`systemctl --user status filebridge`). It ends when you have signed out
  everywhere, and programs get the time to finish what they save. On a server you may want it to run from the start of the
  computer on: `loginctl enable-linger` does that for your account. If that is refused, an administrator can do it, with your
  name behind it. Without systemd, your desktop starts it.
- **On a Mac**, it is an agent of yours for launchd. macOS may tell you that something was added that can run in the background,
  and lets you switch that off in the System Settings, under *Login Items*. It also asks once whether filebridge may find devices in
  your own network, such as a NAS. Without a yes, such a server "cannot be reached", although other programs reach it: the switch
  is under *Privacy & Security*, *Local Network*. An engine that you start in the Terminal of macOS does not need it.
- **On Windows**, it is an entry in the registry that starts it without a window. Windows starts it only at the desktop, and not over
  SSH. If it crashes, it comes back at the next sign-in or with `engine start`.

A proxy that is only set in your terminal is not known at the sign-in, and `at-sign-in on` tells you so. If you or another
program change the file in which the start is written, filebridge leaves it alone from then on, and says where it is.

### The icon in the menu bar or in the tray

On a desktop, `engine start` also brings a small icon at the edge of the screen: in the menu bar of a Mac, and in the tray of
Windows and Linux. It comes at the sign-in too, if the engine does, and goes when you stop the engine. Its picture, a bridge, says
how things are, with a mark and not with a colour:

- **no mark:** nothing is on its way,
- **an arrow:** something is still copied, sent or compared, so do not turn the computer off yet,
- **two bars:** you have paused everything, or all that is left,
- **an exclamation mark:** something needs you, such as a file that could not be sent or a server that wants you to sign in,
- **crossed out:** filebridge does not run.

A click opens the menu. It says the same in words, and each of these lines leads to its place on the screens. Then come the
folders of your servers: a click opens one, *Mount* makes a folder of another server, in which programs can only read, and *Unmount*
takes one away, but never while a program uses it. Nothing in this menu deletes or overwrites anything.

- ***Quit*** ends the engine too, and says first what that means: which folders go, and that files which were not sent yet stay on
  this computer until filebridge runs again. *Hide this icon* ends only the icon, and it stays away until you call it:

  ```
  ./filebridge tray
  ```
- **GNOME shows no such icons** by itself. It does with the extension "AppIndicator and KStatusNotifierItem Support", which Ubuntu
  has already. Where there is no place for the icon, `filebridge tray` says so, and everything else works without it.
- **Windows 11** puts each new icon behind the small arrow beside the clock. Drag it out from there if you want to see it all the time.
- **Over SSH and on a computer without a screen**, no icon comes. If you never want one, set the variable `FILEBRIDGE_TRAY=off`,
  on Linux and macOS also where you use `engine at-sign-in on`, and on Windows for your user.
- ***Pause everything*** makes all transfers, comparisons and saved files wait, see "Pausing everything".

#### Notifications

While no page of filebridge is in front of you, the icon tells with a notification:

- what needs you, such as a sign-in, files that could not be sent, or a pause that has lasted for a day,
- that something is done which took longer than a minute, but not a comparison that a script has begun,
- that the server of a mounted folder has not answered for five minutes, and when it is back.

They are few: what comes at the same time is one notification, and nothing is said twice. **They never have the name of a file.** Those of
servers and jobs are only in them if you switch that on, because everybody who sees your screen can read them. A click opens the right
page. Under *Settings*, *Notifications...* you choose between everything, only what needs you, and nothing; at a terminal that is
`filebridge notify`.

On a Mac there are none yet: macOS takes them only from an app that is signed. And because they come from the icon, a GNOME that shows no
icon has none either.

### A server as a folder of this computer

Every program can read the files of a server as if they were here. On Linux that needs the
package `fuse3`, for example with `sudo apt install fuse3`. A Mac needs nothing for it, see
[On a Mac](#on-a-mac). On Windows the server is a drive with a letter, which needs a driver, see
[On Windows](#on-windows). Press *Use as a folder…* next to the connection and
choose everything or one folder, or use the command line:

```
./filebridge mount c_abcdefghijkl:                         # all of it, in ~/filebridge and the name
./filebridge mount c_abcdefghijkl:photos ~/pictures        # one folder, at a place of your choice
./filebridge mount c_abcdefghijkl: --at-start              # and whenever filebridge starts
./filebridge mount c_abcdefghijkl: --at-start=false        # now, but not at the next start any more
./filebridge mount c_abcdefghijkl:documents --write        # programs can also save there, see below
./filebridge mounts                                        # all of them, and what they wait for
./filebridge unmount NAME                                  # takes it away, and keeps it in the list
./filebridge mounts rm NAME                                # takes it off the list
```

If `~/filebridge` is something else already, such as the program itself or its source, name another place.

**Leave these folders out of your backup, by their name.** A program that goes through your whole home
folder also reads everything at the server, and downloads it for that. Tell it what to skip, also the places
that you have chosen yourself:

```
rsync -a --exclude=/filebridge ~/ BACKUP/
tar --exclude=./filebridge -C ~ -cf BACKUP.tar .
```

`rsync -x` and `tar --one-file-system` are not enough. A backup that runs as root cannot even look at a folder
that is mounted, and one of your own cannot look into it while it is unmounted. Both report an error then, and
`rsync` does not delete old files any more. If you copy your home folder with filebridge, it leaves them out by
itself.

- **Programs can only read there,** unless you allow more, as described below.
- **Permissions and owners of the server are not shown** where programs can only read: all files are yours, and
  a copy of a program cannot be started. Where programs can save, and the server keeps permissions, as most
  with SFTP do, the folder shows who can use a file at the server, and a copy of a program can be started on
  your disk. In the folder itself, nothing can be started. The folders belong to nobody. Otherwise `git` would
  start programs that somebody has written into the settings of a repository at the server. If you trust a
  repository there, tell git so with `git config --global --add safe.directory FOLDER`.
- **Nothing is downloaded before a program reads it,** and nothing of it stays on your disk. So without the
  server there are no files.
- **If the server does not answer,** a program gets an error after about 30 seconds, and the next ones get
  theirs at once. The folder stays, and works again by itself as soon as the server does. If the server
  wants something, such as a new password or an answer about its key, *Connections* and
  `./filebridge mounts` say so.
- **What somebody changes at the server** is there a few seconds later, and in a very large or slow folder
  after two minutes at most. Nobody tells the programs of it, so load a window of your file manager again. If
  a file is replaced while a program reads it, the program gets an error in place of a mixture of both. A file
  into which somebody is just writing can be half old and half new, as on every shared disk, or end with an
  error.
- **If filebridge does not know when a file was changed,** as on some WebDAV servers and web pages, programs
  see 1 January 1970, and many FTP servers say only the minute. `rsync` can miss a change that keeps the size
  then. Use `rsync --checksum` there.
- **If something is missing in the list of a folder,** for example because a name cannot be used here,
  programs see the rest and then an error. So a program that mirrors the folder does not delete its copies
  of what is missing. FTP servers and web pages do not say when something is missing, so do not let a program
  delete copies because of a folder from there.
- **If a disk is missing at the server,** and it was mounted somewhere inside of the folder, there is only an
  empty folder in its place, as on this computer, and nobody can tell. A mirror would delete its copies of
  what was on it. Only if the folder itself has gone with the disk, programs get an error.
- **A symbolic link at the server** is shown as what it leads to. A link that leads nowhere is left out. If
  filebridge has seen it lead somewhere before, programs get the error about something that is missing too.
  Over FTP only links to files work. All others can be shown as small files that cannot be opened.
- **If a program uses the folder,** `unmount` says which one, and does nothing. A terminal counts too, as long
  as it is in the folder. With `--force` the folder is unmounted at once, and the program keeps the files
  that it has open.
- **While a folder that filebridge has made is unmounted,** your programs cannot look into it:
  "Permission denied". So nothing stays on your disk that you believe to be at the server, and a program that
  mirrors the folder does not delete its copies. A folder that was there before is only empty then, and so is
  every one for programs of root. For a mirror, let filebridge make the folder, or check first:
  `mountpoint -q FOLDER && rsync -a --delete FOLDER/ COPY/`
- You can copy from the folder with filebridge too. It takes the files from the connection then, so the copy
  does not have what programs have saved and what was not sent yet. To copy something into it with filebridge,
  choose the connection as the target.

Only you can look into the folder, but every program that you start can. After a restart of the computer, the
folders with `--at-start` come back as soon as the engine runs. That is at your next sign-in if you have switched
`engine at-sign-in` on, see above, and otherwise when you start the engine yourself. If the engine was killed, all
folders come back that were there. Until then, programs say "Transport endpoint is not connected".

#### On a Mac

macOS shows the folder with its own client for NFS, and filebridge is the server, for this Mac alone. You
need no driver and no password of an administrator. The folder is in `~/filebridge`, and Finder also shows it
beside the disks. Most of the above holds there too. This is different:

- **Saving** works as described [below](#saving-in-such-a-folder), with some differences that are named there.
- **macOS can ask for each program** whether it may look at files on a network volume. That is this folder. If you
  have said no, change it in *System Settings*, *Privacy & Security*, *Files & Folders*.
- **With `--force`, or with *Eject* in Finder,** a program gets an error for the files that it has open there. On
  Linux it could go on reading them. A program that stands in the folder, such as a terminal, hears "No such file
  or directory" about everything in it. With `--force`, and when filebridge ends, programs have two seconds to finish
  what they are saving. Finder does not wait, so close your documents before you press *Eject*.
- **Finder can say that something is deleted at once and for good,** because no disk of the network has a Trash. It goes to the trash
  of the connection all the same, and you can put it back there.
- **If the engine was killed,** programs that save there get an error at once, and those that read stand still for
  some seconds first. A second process sees to that: `filebridge engine guard`, which runs as long as there is a
  folder in which programs can save. It knows no password and no server. After 12 seconds at most, the folder has
  gone, and the next engine shows it again.
- **If the engine stands still,** for example because you have stopped it with Ctrl+Z, programs wait for it. If one
  of them is saving, it gets an error after about 15 seconds, and the folder goes. *Connections* says so, and you can
  turn the folder on again as soon as the engine goes on. If nobody saves, but a program wants to read, macOS takes
  the folder away after half a minute to a minute.
- **filebridge makes the folder itself.** A folder that is there already is refused, also an empty one, and nothing
  of it is changed: choose another name, or delete the empty folder first. If the engine was killed, macOS takes the
  volume away, and programs see the folder below it. One that filebridge has made is closed then. In your own,
  `rsync --delete` would find nothing and delete all copies. If you open the folder with `chmod` while it is not
  mounted, it counts as yours too. A disk that cannot close a folder, such as one with exFAT, is refused as well, and so
  is a place where an access list lets programs look into every new folder.
- **If a folder has no complete list,** because the server does not answer or something is missing in it, programs
  get an error when they open it, and see nothing of it. They can still open a file in it by its name. For a minute
  or two after an outage has begun, they can see the last list that was complete, but read nothing new. Then the error
  can be "Permission denied" at first, although it has nothing to do with rights.
- **`ls -la` in the folder itself** says "..: Permission denied". That does no harm.
- **An error says less.** NFS knows only a few of them, so a program can say "Input/output error" where it would name
  the reason on Linux. *Connections* and `./filebridge mounts` say what is wrong.
- **You cannot choose a place in `/Volumes`,** because only macOS itself makes folders there.
- To find out in a script whether something is mounted: `mount | grep -qF " on $HOME/filebridge/NAS ("`

#### On Windows

There a server is a drive with a letter, such as `S:`, and not a folder. Windows needs the free driver WinFsp for that:

1. Get it from [winfsp.dev](https://winfsp.dev), version 2.2 or newer, and install it. That needs an administrator, once,
   and no restart of the computer. filebridge never downloads or installs it by itself.
2. Press *Use as a drive…* next to the connection and choose a letter, or use the command line. If filebridge runs
   already, it finds WinFsp without a new start.

```
filebridge mount c_abcdefghijkl:                  # all of it, at the last free letter
filebridge mount c_abcdefghijkl:photos S:         # one folder, at a letter of your choice
filebridge mount c_abcdefghijkl: --at-start       # and whenever filebridge starts
filebridge mounts                                 # all of them, and what they wait for
filebridge unmount S:                             # takes it away, and keeps it and its letter in the list
```

What is said above about servers that do not answer, about changes at the server and about links holds here too. This is
different:

- **Programs can only read there,** unless you mount it with `--write` or with the box *Programs can save, rename and delete
  there*. Otherwise every change ends with "The media is write protected". Saving works as described
  [below](#saving-in-such-a-folder), with some differences that are named there.
- **The drive keeps its letter.** If you name none, it gets the last one that is free, from `Z:` on, because Windows gives the
  first free one to a disk or a stick. A letter that Windows keeps for a shared folder is refused, also if that is not
  connected. If something else has the letter when filebridge starts, the drive stays off, and *Connections* and
  `filebridge mounts` say why. It never moves to another letter by itself.
- **A folder is refused in the place of a letter.** It would go away together with filebridge, and a program that mirrors the
  folder above it would delete its copy of everything in it.
- **The drive is only there while filebridge runs.** Without it, programs hear that there is no such path, so
  `robocopy /MIR S:\ COPY` deletes nothing in the copy. But if a stick or a disk has got the letter meanwhile, the program takes
  that for the server. No disk ever gets the second path, so let a script mirror `\\filebridge\NAS` and not `S:\`.
- **A program that was started as an administrator does not see the letter.** It finds the same files at a second path, such
  as `\\filebridge\NAS`. If you start filebridge itself as an administrator, only such programs see the drive.
- **The Explorer asks whether you want to delete something "permanently",** because no drive of the network has a Recycle Bin. It goes
  to the trash of the connection all the same, and you can put it back there.
- **A backup or a search that goes through all drives** also reads everything at the server, and downloads it for that. Leave
  the drive out there. For Windows it is a drive of the network, and many programs leave those out by themselves.
- **Names.** For Windows, names that differ only in case are one. If a folder at the server has `README` and `readme`, the second one
  is shown as `readme (2)`. A character that Windows cannot have is shown as one that looks like it, such as `a：b` for `a:b`,
  and a name that is too long is cut. filebridge finds the right file for each of these names, also if you copy it from the
  drive. On Windows 10, most programs cannot open names such as `aux` or `con.txt`.
- **A file that has changed at the server** while a program has it open: that program gets an error at its next read, and until it
  closes the file, others hear that it is used by another process.
- **With `unmount --force`,** and when filebridge ends, programs have two seconds to finish what they are saving, and then they get
  an error for the files that they have open. What they had not finished waits in *Not sent*. A terminal on the drive counts as a
  program that uses it, and so does a window of the Explorer that shows it.
- **Only you can use the drive,** and nothing can be started from it. An administrator of the computer can read it with a program
  for backups, as he can read your disk. `git` does not trust a repository there until you name it in
  `safe.directory`.

The drive was tried on Windows Server 2025, which has the kernel of Windows 11, with programs of the command line, and with a
script that lets the Explorer copy, rename and delete. Notepad has saved a text there, and Paint has shown a picture. Nobody has tried it by hand yet, nor with an office program, Windows 10
or an ordinary Windows 11.

The drives come from WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos,
<https://github.com/winfsp/winfsp>. It is free software of its own, under the GPL 3 with an exception for free software, and
no part of it is in filebridge.

### Saving in such a folder

With the box *Programs can save, rename and delete there*, or with `--write`, a program can use the folder
like one on your disk. To change that later, unmount the folder first.

- **What a program has saved is safe on this computer as soon as it has closed the file.** A moment later it
  is sent and verified, as every copy. If filebridge or the computer stops before that, it is sent after the
  next start. If a program had the file open at that moment, it waits in *Not sent* until you say yes.
- **While the server is away,** programs can go on with the files that they have open, and with those that were
  not sent yet. To make a new file, or to save in any other one, they need the server, and get an error without
  it. Many editors make a new file for each save. What was saved waits, also after the folder was unmounted, and
  is sent as soon as the server is back. *Not sent* on the screens and `./filebridge unsent` show what waits,
  and why. As long as it waits, only this computer has it, so look there before you turn it off for long.
  `unmount`, `engine stop` and `status` say it too.
- **The version before goes to the trash of the connection,** and so does what programs delete. The page
  *Transfers* has one entry for each hour in a folder, from which everything can be put back.
- **What was deleted before it was sent** is in no trash. It stays on this computer, and *Not sent* can put it
  back. After seven days it is deleted for good, or earlier if the room is needed. Only a new file that was
  deleted while a program still wrote it, or within two seconds after that, is gone at once, as the temporary
  files of many programs are.
- **If somebody else has changed a file** since your program has opened it, both are kept. Yours is called
  `letter (conflict 2026-12-26 18.04).odt` at the server. *Transfers* says so, and `./filebridge transfers`
  counts them as *under a new name*. After a crash, filebridge does not know what your programs have opened
  before. So the first save of a program that was open all the time can get such a name although nobody else
  has changed the file.
- **Half a file never takes the place of a good one.** If a program is killed while it saves, or if your
  disk is full, what it has written stays in the list. There you can save a copy and look at it, try again, or
  give it up.
- **A program that never closes its file,** such as a database, keeps it from being sent. *Send now* in the
  list sends a copy.
- **Up to 10 GB can wait on this computer,** as long as 1 GB of your disk stays free. After that, programs get
  "No space left on device", also if your disk has some room, and the folder has a warning under *Connections*
  and in `./filebridge mounts`. So file managers and `df` show no more free space than that, also for a large
  server that is nearly empty. The files are in the folder `spool` beside the database of filebridge, which can
  be a link to a larger disk. Make a folder there that belongs only to you: filebridge closes it for others,
  and does not start if they can change it all the same. If that disk is missing when filebridge starts, connect
  it and start filebridge again; what has waited is sent then. What programs save meanwhile is in the folder that
  the disk covers, so wait until that was sent before you connect it. The files for an encrypted connection are
  there without encryption until they are sent.
- **A private file stays private** on SFTP servers. The folder shows who can use a file at the server, and `chmod`
  changes that. So the file that `ssh-keygen` makes, or an editor saves, is not open to other accounts there, not
  even while it is sent. Over WebDAV, SMB and FTP, and at the few SFTP servers that keep no permissions, nobody can
  say or change that: whoever can read other new files there can read these too, and `chmod` does nothing.
- **The lock files of office programs,** `.~lock.*#` and `~$*`, stay on this computer, so colleagues do not see
  that you have a document open.
- **What is behind a symbolic link at the server stays there.** Programs see a folder in the place of a link to
  one, so `rm -r`, `rsync --delete` or a file manager would empty the folder to which it leads. They get
  "Operation not permitted" for everything behind the link, and nothing there is deleted, moved away or gets
  other permissions. Only what a program has just made there itself can go, such as the temporary files of an
  editor. To save in a file that is a link itself gives the same error: change the file to which it leads.
  Whoever wants to delete a link does that with filebridge, at its connection. If you work behind a link all the
  time, mount it by itself, as in `./filebridge mount c_abcdefghijkl:site/current --write`: in that folder,
  programs can delete.
- **Some servers do not say what is a link:** those with WebDAV, Samba with the setting `wide links`, a few FTP
  servers, and online services with shortcuts to folders. There, a program that deletes a folder also deletes
  what is behind a link in it. All of that goes to the trash and can be put back, until you empty it. So look
  for links before you let a program delete a large folder there.
- **What does not work:** to make links. Owners are accepted and change nothing. `cp -a` and `cp -p` into a folder
  that is there already copy everything, and end with exit code 1 all the same, because the folder belongs to
  nobody. git needs `safe.directory` there also for your own repositories. Many FTP servers do not show names that
  start with a dot. If something is there already with such a name, what you save waits in the list.
- **The time of a file** can be set as on a disk, also when the server has the file already: over SFTP and SMB,
  on this computer, over FTP if the server knows the command `MFMT`, and on Nextcloud and ownCloud. On every
  other server that is "Operation not supported" once it has the file, so use `rsync -r --checksum` there. The
  time of a folder is accepted and changes nothing.
- **In some folders programs can only read,** because filebridge could not keep the old versions: object
  stores such as S3, connections of the types union, chunker and compress, and the folder at the server that
  belongs to an encrypted one. The encrypted folder itself can be a folder of this computer too.

*On a Mac:*

- **Tags, comments and other attributes of a file stay on this Mac.** So does how Finder shows a folder. macOS
  keeps them in files such as `._letter.odt` and `.DS_Store`, and others would find those at the server. If you
  remove the folder from the list, the attributes are gone. A folder can have no tags there.
- **macOS keeps no resource fork there.** Only few files have one, such as old fonts and files with an icon of their
  own. `cp` and `ditto` end with an error for such a file, but `mv` from a disk only says *unable to move extended
  attributes*, and deletes the original.
- **`cp -p` from there to a disk** leaves out the right to start a file, because nothing starts from such a folder.
  `cp -R`, `ditto` and `rsync -a` keep it.
- **An error can come late.** macOS sends what a program has written when the program closes the file, or a few
  seconds later. If your disk is full, or the server does not let you save there, a program hears that when it
  closes the file. Some do not look, such as `echo` in a shell, `vim`, and `sed -i` after its rename. And once in a
  while macOS keeps such an error for itself, and no program hears it. If your disk is full, *Not sent* shows what is
  missing. If the server refuses the file, only the program can tell you.
- **`mv` from another disk can delete its original although the copy is not whole,** if filebridge crashes or your disk
  becomes full just at its end. It only says *set times: Input/output error*. If you have a file only once, use `cp`,
  and delete the original after that.
- **macOS does not say which program saves.** If somebody else has changed a file since any program here has read
  it, or you have in the window of filebridge, what is saved there gets the name of a conflict, also if that program
  has never seen the file. A program that gives such a file another name, or another file its name, can hear
  "Resource busy" once, and the next try works.
- **If filebridge is killed or stands still,** what programs have saved in the second before that waits in *Not sent*,
  until you say that it is whole. A program that had a file open gets an error. But not every program tells you about
  it, and one that closes its file more than ten seconds later can hear nothing. So save once more what was open at
  that moment, also if no program has complained. The version before is still at the server.
- **A program that is killed right after it has begun with a file** can leave a half at the server: filebridge needs
  a moment to see which program writes. So can one that you have started with `sudo`, if it is killed or pauses for
  longer than a minute. The version before is in the trash.
- **What a program with `sudo` has saved can be sent up to a minute later,** because filebridge cannot see whether such
  a program still has the file open.
- **To change a part of a large file,** filebridge fetches all of it first, and a program waits for that for up to 44
  seconds. After that it gets "Host is down", and nothing has changed. Try it again a little later: the file is
  here then. To save all of a file anew takes no such time. While the server is away, a program can go on only with
  files into which it has written before. After about a minute, programs find nothing in the folder until the server
  is back, also not what was not sent yet. *Not sent* still has that.

*On Windows:*

- **Windows tells no program that a file could not be closed well.** So filebridge says it as soon as a program writes: if your disk
  is full, or the server does not let you save there. But if filebridge itself is killed in the middle of a save, a program that
  only closes its file after that hears nothing. What it had written waits in *Not sent*, until you say that it is whole, and the
  version before is still at the server.
- **A program that is killed while it saves,** or that ends by itself with an error and has not closed the file, leaves it in *Not
  sent*, and not at the server. filebridge knows that from the way in which Windows ends a program. If a command such as
  `make > log` is killed, the terminal has the file open, and what was written until then counts as whole.
- **A deletion is an error for the program if the server refuses it,** and so is a rename. Only a new file that a program wants to
  have deleted when it closes it goes without an answer.
- **Attributes stay as they are:** read-only, hidden and the like are accepted and change nothing, because no server knows them. So
  are the time at which a file was made and the last read. Access lists are "The request is not supported". So do not use `/COPYALL`
  or `/SEC` with `robocopy`: it says this error, copies nothing into a folder that it has just made, and can end with 0 all the
  same.
- **What Windows keeps beside a file,** such as the mark that it comes from the internet, is not saved. Programs that copy leave it out
  without a word.
- **`Thumbs.db` and `desktop.ini` stay on this computer,** as the lock files of office programs do. The Explorer makes them for
  itself, and people at the server would find them in each folder.
- **Who can use a file at the server** is nothing that programs on Windows see or change. What you save in the place of another file
  keeps its rights, so a private file stays private. A new file gets what every new file has there.
- **To change a part of a large file,** filebridge fetches all of it first. If that takes longer than ten seconds, the program has the
  file open and waits with its first write, for up to 45 seconds. After that it gets an error, and nothing has changed. Try it again
  a little later: the file is here then. To save all of a file anew takes no such time.
- **While a program renames or deletes something and the server is slow,** other programs wait too when they open a file on this drive.

### Moving to another connection

Open a folder of another connection on the other side, choose something, and press *Move to ...*.
filebridge copies everything, verifies each copy, and then puts the originals into its trash, beside
their old place. A folder goes only when all of it has arrived. If something in it was changed
meanwhile, it stays where it is, and the line below the panes says why. Dragging copies. If you hold
Shift when you let go, it moves, after a question.

- This frees no space by itself. Look at the copies, and then press *Delete the originals...*, or use
  `./filebridge trash empty --transfer ID`. Do that also where filebridge cannot delete for good, such as
  folders on a WebDAV server and everything at an online service. It looks at the originals once more, and
  then says what to delete on the server itself. If a program has written into one since, that is said too.
- *Put the originals back* (Ctrl+Z) brings them back to their old place. The copies stay.
- A folder on this computer with symbolic links in it, a folder on an FTP server and everything in object
  stores can only be copied. filebridge says so before it copies anything. An SFTP server shows a link as
  what it leads to, so there the content is copied, and only a link that leads nowhere stops the folder.
- If a program goes on writing into an original in the trash, *Empty the trash* leaves that one. The list
  says why, and you can put it back or delete it by itself. End the program first. Otherwise filebridge
  refuses that once more, and only the next try deletes it with whatever is in it by then.
- Permissions, owners and other attributes are not copied. Only the original has them.

### Replacing files

`filebridge cp --replace` and `cp --update` replace files at the target.

- The old version goes to the trash first, and then the new one gets its name. The old one is never
  overwritten. If a server cannot do that, the old file stays, and the new one is not copied.
- An update looks at the time and the size of both files. Many
  servers keep the time of a file. If one does not, filebridge finds that out before the first
  file, and leaves the files there as they are. A change that leaves both the time and the size as
  they were is not found. If the target has a file with the name of a folder, that whole folder is
  left out, and the list says so.
- If a server has damaged a copy, it is named as failed and stays there. Delete it before the next
  update: it can have the size and the time of a good one, and would count as unchanged.
- What only the target has stays there: this is a copy, and not a mirror. For that, see the next section.
- *Trash* lists old versions apart from what you have deleted. If its name is taken when it comes back,
  an old version gets another one, such as `report (2).pdf`. They take up space until you delete them
  for good, so a copy that runs every night needs a `trash empty --replaced --older-than 30d` now and
  then.
- On this computer and over SFTP, the new file gets the permissions of the old one. Access lists on
  an SFTP server cannot be seen, and are not kept.
- For a moment, no file has the name. Over FTP and on some SFTP servers, a file that another program
  saves under it just then is lost. If the connection breaks in that moment, filebridge waits up to
  two and a half minutes until it is certain what the server has done.

### Comparing two folders

Open the original on one side and its copy on the other, and press *Compare…*. If you have selected one folder, that
one is meant, and filebridge offers to compare it with the folder of the same name on the other side, or to make it
there. Say which one is the original, and whether the other one only gets what is new and changed, or becomes the same.
filebridge reads both and changes nothing. Then it shows what would happen, in groups: new files, changed ones, those
with another name, and those that only the copy has. Open a group to look at each file, and take the tick away from what
shall stay as it is. The button says what it will do, such as "Copy 214 files to NAS and delete 12 there", or "End
without changes" if nothing is left: filebridge only remembers at the end what shall stay. The same with commands:

```
./filebridge compare ~/Pictures c_abcdefghijkl:backup/Pictures                 # only looks, and says what differs
./filebridge compare ~/Pictures c_abcdefghijkl:backup/Pictures --delete-extra  # the second one becomes like the first
./filebridge runs show r_abcdefghijkl                    # every file of that plan
./filebridge runs start r_abcdefghijkl                   # does what it says
./filebridge jobs add Photos ~/Pictures c_abcdefghijkl:backup/Pictures --delete-extra --leave-out "*.tmp"
./filebridge run Photos                                  # looks again; at a terminal it asks whether to begin
./filebridge run Photos --yes                            # for a script: only what nobody has to decide
./filebridge runs Photos                                 # what each run has done
```

- What is deleted or replaced goes to the trash of that side, also in S3. The report has a button that puts the
  deleted files back there, a link to the old versions of the replaced ones. `./filebridge trash --run r_abcdefghijkl`
  lists everything, and `./filebridge trash restore --run r_abcdefghijkl` does what the button does. If you have deleted something in the original by mistake, *Get files back from …* brings it there
  from the copy, also before a run has deleted it in the copy.
- Changes go in one direction. If two computers both have changes, compare a second time with the other one as the
  original, both times without deleting. The first time, the newer one of two different files wins, and the older one goes
  to the trash. After that, a file that was changed on both stays as it is on both, and each report names it.
- `cp` puts a folder into the target, and `compare` looks at the two folders themselves: after
  `cp ~/Pictures NAS:backup`, compare with `NAS:backup/Pictures`.
- Right before each deletion filebridge asks the original once more for this one name, and looks whether its disk is
  still the same one. If a file was changed since the plan, it stays, and the report says so.
- If a plan looks like an accident, it waits for a second answer: the original is empty, a disk is missing or is
  another one, or much more than usual would be deleted or replaced. No script can answer that in advance. New files
  are copied all the same.
- A comparison remembers what both sides had. So the next one finds what was renamed and does not send it again, and
  sees what somebody has changed in the copy. `run --yes` leaves alone what is not as it was at the last run. Its exit
  code is 4 if something waits for you or if the original has no file at all, and 1 if something has failed. If you
  have decided something in a plan and not begun it yet, `run --yes` does nothing for a day, and says how to begin or to
  end that plan.
- A run goes on after a crash, and can be paused. It waits for a server that is away, wants a code from you, or shows a
  certificate that you have not accepted. The page *Jobs* has all runs and says which ones need you. A command without
  a terminal ends then with the code 1 and says what to do, and the run goes on by itself after that.
- A run keeps the limits for the speed. `transfers limit` is not for a part of a run: set the limits for everything.
- An FTP server and an online service cannot prove that a file is gone. With one of them as the original, new and
  changed files are copied, and nothing is deleted.
- What is not copied is named: links and special files of this computer, names that the other side cannot have, and
  folders that could not be read. A folder with something like that in it is not deleted. Files that a computer makes
  by itself, such as `.DS_Store`, are left out, unless you want them.
- S3 shows no times in its lists, and some servers show none that count. There, a first comparison often cannot tell
  whether two files of one size are the same. The plan has them in a group of their own, and filebridge can read both.
- Old versions stay in the trash of the target until you delete them. For a backup, run
  `trash empty --older-than 30d` now and then.
- No job begins by itself yet. Let `cron` or a timer call it, while the engine runs. "A backup every night" has a script for that.

### Deleting and the trash

What you delete goes into a folder beside it, `.filebridge-trash`, or `filebridge-trash` where a
server does not allow or show names with a dot. So does the original of what you move to another
connection. The server only gives it another place, so this is quick, also for large folders. *Trash*
lists everything that is there, and puts it back.

- It takes up space until you delete it for good, with *Empty the trash* or for single things. A folder
  goes with everything in it, and a symbolic link as a link: what it leads to stays. Nobody can bring
  back what is deleted for good, so you are asked first, with the number of things and their size.
- Some servers delete what a link leads to, or a mounted disk with the folder around it, and say
  nothing about it. So filebridge deletes only what it can prove to be yours. That works on this
  computer and over SFTP and SMB, on the FTP servers vsftpd, ProFTPD and Pure-FTPd, and for single
  files over WebDAV on Apache and Nextcloud. Everything else stays, with the reason. Let filebridge try it
  first all the same: it looks at the originals of moves once more, and then says what to delete on the
  server itself. Delete exactly that: something else beside it can be the only version. Afterwards you can
  take it off the list, and so you can when filebridge has not found something that you have removed
  yourself. No file is touched by that. But if it is inside of a folder that is in the trash too, it goes for
  good with that folder. *Empty the trash* leaves the folder if there can be something new in it.
- A folder in which a disk is mounted stays completely. If only a part of a folder can be deleted, the
  rest of it stays in the list, with the reason, and cannot be put back any more.
- On Windows, a file stays that a program has open or that you may not delete, and with it the whole folder that
  you have deleted, so it can still be put back. The reason names the first one. Close the program and try again.
  What is on a drive that stands for a shared folder of another computer stays too.
- In S3 it is different, see the next part.
- If the folder belongs to somebody else, yours has a longer name: `.filebridge-trash-` and the time.
- When you copy a folder, what is in its trash is not copied with it.
- Whoever can read a file on a server can still read it in the trash. That includes a web server that
  shows the folder.
- If you remove a connection, filebridge forgets what is in its trash. The files stay on the server, so
  empty its trash first.

### Renaming and deleting in S3

S3 and the services that speak it have no folders and no way to rename. A new name is a copy and a deletion
for each file. The service does that by itself, so the files do not go through your computer, but a large
folder can take hours, and the service can charge for the requests. Only if nothing that the service says
proves a copy, filebridge reads both files and compares them.

- First all copies are made and proven, and only then the first original goes. Until then, *Cancel* takes the
  copies back. After that, filebridge finishes, and there is no *Cancel* any more. You can put everything back
  when it has ended.
- Before you rename, move or delete something in S3, the screens ask you if 1,000 files or more have to be
  copied for that, or if it takes 10,000 requests or more, and say both numbers. You are asked too if the
  service does not say how much it is. A command asks the same if its input is a terminal. If that is a file, a
  pipe or nothing, as for a scheduled job, and with `--json` or `--yes`, it begins without a question.
- Putting something back copies as much as deleting it did, and nobody asks you before that.
- A file that you choose by itself takes about 15 requests, and one in a folder about one. A very large one is
  copied in parts, and each part is one more. At a service that does not protect files (see below) a file in a
  folder takes about four, and the first question there says too few, because filebridge finds that out only
  when it begins.
- `filebridge mv` moves something into a folder that is there. For a new name, use `filebridge rename`.
- A folder goes with the last thing in it. Only one that was made as a folder stays when it is empty, for example
  with *New folder* or `filebridge mkdir`. So before you move something back into a folder that has gone, make it again.
- **If the bucket keeps versions,** deleting copies nothing. The files are only hidden, which takes a few
  requests, and *Trash* brings them back exactly as they were. The list says until when the rules of the bucket
  keep them. Deleting for good takes their earlier versions along, and the question says how many there are.
- **If it does not,** what you delete is copied into the folder `.filebridge-trash` beside it, as everywhere.
- While a folder is on its way, other programs see it at both places. What somebody adds or changes there
  meanwhile stays, and a warning says so.
- A copy does not keep everything: access rights and locks of single files, an encryption key of their own, and
  a storage class that filebridge does not know are lost. The
  [coverage list](docs/coverage.md#11-mountain-duck-and-cyberduck-protocols) names all of it.
  Archived files (Glacier) have to be restored first, with the console of the service.
- filebridge needs the rights to list, read, write and delete, and for buckets with versions also
  `s3:GetBucketVersioning`, `s3:ListBucketVersions` and `s3:DeleteObjectVersion`. Without one of the last two,
  it deletes nothing there and says which one is missing. Without the first one, it cannot know that the bucket
  keeps versions, so it copies what you delete, as in other buckets. A new name needs none of the three.
  *Check* next to the connection says how deleted things are kept.
- If a service does not answer to a deletion, that can still arrive. So filebridge waits for about two minutes
  before it goes on, and says so. Nothing is lost meanwhile.
- Some services do not protect a file that somebody writes in the same moment. filebridge finds that out before
  it begins, looks before each step, and warns you: do not write to the old or the new place meanwhile.

### Sharing a file in S3 with a link

With a link, everybody who has it can open one file, without an account and without a password. A right click on a
file in S3 has *Share…*. It says who can open the file and until when, and makes the link after a click on *Make link*.
Copy the address before you close the window. The page *Shared* lists the links that still work. In the command line:

```
./filebridge share c_abcdefghijkl:bucket/report.pdf               # for one day
./filebridge share c_abcdefghijkl:bucket/report.pdf --for 7d      # for as long as S3 allows
./filebridge links                                                # those that still work
```

- **Nobody can take a link back before its end.** It only ends earlier if you delete the access key of the
  connection at the service. So choose a short time.
- **A link is for the name.** Who opens it later gets the file that has the name by then, also a new one after you
  have replaced, renamed or deleted this one.
- filebridge does not keep the address, so nobody can show it again. If it is lost, make a new link.
- The command asks too, and then prints the address. In a script it wants `--yes`.
- filebridge tries each link out before you get it. If the service does not open the file with it, for example
  because of a rule of the bucket, you hear why, and nothing is shared.
- If you remove a connection, its links go on working until their end, and filebridge says until when.
- Folders cannot be shared in S3, and neither can files that are encrypted with a key of your own (`sse_customer_key`).

### Old versions of a file

Many buckets in S3 and most Nextclouds keep what a file had in it before. A right click on a file has *Old versions…*: the list
has these versions, and beside them what filebridge itself has replaced, which is in the trash. *Save to this computer* puts one
of them into the folder for downloads, or into another one that you choose, and *Preview* shows what is in it. The command line can
save them too:

```
./filebridge versions c_abcdefghijkl:docs/report.txt
./filebridge versions save c_abcdefghijkl:docs/report.txt VERSION            # into the folder for downloads
./filebridge versions save c_abcdefghijkl:docs/report.txt VERSION old.txt    # or to a place of your choice
```

- **Saving replaces nothing.** The file gets the time of the version in its name, such as
  `report (2026-12-01 10.30.15).txt`, and a number if something has the name already. Look into it, and then decide
  which one you need.
- Without a place of your choice, it goes into the folder for downloads of the connection, or else into that of this computer.
- In the web screens, keep the page open until a large version is there. If you close it or press *Stop* before, nothing is
  saved, unless the last byte was here already.
- The command also finds a file that is gone from S3, by its path, if the bucket still has its versions. The web screens only list
  files that are there. After a rename, the versions from before stand under the old name in S3, and under the new one at a
  Nextcloud.
- What filebridge has deleted, and not replaced, is under *Trash*, and not in this list.
- To get back a version that filebridge has replaced, you can also use `trash restore` with its `VERSION`, or *Put back* under
  *Trash*, *Replaced*. It comes back beside the new file.
- For Nextcloud, the address of the connection needs `/remote.php/dav/files/` and your user name in it. If filebridge itself has
  replaced a file there, the versions from before belong to the file in the trash, and the list of the new one begins anew.
- In S3, the list needs the right `s3:ListBucketVersions`, and saving a version `s3:GetObjectVersion`.
- A version in an archive of S3 has to be restored on the page of the service first.

### Taking over what other programs know already

If you use rclone, SSH, FileZilla, Cyberduck, Mountain Duck or WinSCP, you need not type your servers in again. *Import* under
*Connections* reads their files, and so does the command line:

```
./filebridge import                         # shows which of these files are there
./filebridge import rclone                  # shows what is in it, and asks what to take
./filebridge import ssh                     # ~/.ssh/config with the files that it includes
./filebridge import filezilla
./filebridge import cyberduck               # also the bookmarks of Mountain Duck
./filebridge import WinSCP.ini              # any other file, also one from another computer
./filebridge import ~/bookmarks             # a folder with bookmarks that end with .duck
```

Before anything is saved, you see where each connection leads, which files it reads, what is left out
and why. filebridge never changes these files, and later changes in them do not come over.

- **Passwords and sign-ins** of `rclone.conf` come over. If the file itself has a password, you are asked
  for it once. The sign-ins of Box and Jottacloud stay with rclone, because only one program can use
  them. Their connections come over all the same, and you sign in to them once more afterwards.
- **FileZilla:** the folders of the sites become groups, a comment becomes the note, and the passwords come over. If you have a
  master password, you are asked for it once. Without it, you enter the passwords one by one.
- **Cyberduck and Mountain Duck** keep their passwords in the key store of the system, where filebridge does not look, so you
  enter them. The labels of a bookmark become groups.
- **WinSCP** keeps its sites in the registry of Windows, where filebridge does not look either. Its login window writes them into
  a file with *Tools*, *Export/Backup Configuration*. The passwords in there come over, but not if you have a master password.
  A server behind a tunnel comes over together with the one on the way.
- **Without encryption:** FTP without TLS comes over as FTP with TLS, because filebridge sends no password that others can read.
  If the server cannot do that, the connection does not work. WebDAV and S3 over `http://` do not come over.
- **Keys of PuTTY** (`.ppk`), which FileZilla and WinSCP use, cannot be read. The preview says how `puttygen` makes a usual one.
- **Key files** stay where they are. If one has a passphrase, you enter it once for all servers that use
  it, or filebridge takes the key from the SSH agent. A key with a certificate needs its passphrase.
- **Keys of servers** that SSH knows are trusted by filebridge too, if you agree. You see their
  fingerprints first.
- **Servers behind another one** (`ProxyJump`, or a `ProxyCommand` with `ssh -W` or `nc`) come over
  together with the server that leads to them. If that one is saved already, filebridge uses it. If it
  needs a password, you are asked for it.
- **The description** that a connection has in rclone becomes its note.
- **Left out** are settings that make a connection less safe, such as `no_check_certificate`. If your computer
  does not trust the certificate of a server, filebridge asks you about it at the first contact. The same is so for
  `ca_cert`.
- **What is built on others** in rclone, such as `crypt`, `alias` and `union`, comes over together with what it is
  built on, and with its password. If its folder is written with a path from the top of an SFTP or FTP server, such as
  `nas:/srv/vault`, take over the server first and read the file again: only the server can say where that is.
- **A folder for downloads** comes over only from the file at its usual place. A file from somebody else cannot choose one.
- **Not possible yet:** services that filebridge does not have, such as DRACOON and iRODS, files that WinSCP encrypts itself,
  servers that SSH reaches through any other program, unencrypted servers, everything
  that starts a program on this computer, and the types `cache` and `archive` of rclone.

In a script, say what to take:

```
./filebridge import rclone --preview --json         # what is there, for a program
./filebridge import rclone --all                    # everything that needs nothing more
./filebridge import ssh --only nas --only backup    # these; the exit code is 1 if one cannot be taken
```

The script can run again. filebridge compares where connections lead, and not their names: what leads to
the same place as a saved connection is not taken a second time. If the address or the user name in the
file has changed, it is a new connection, and the old one stays.

If only the password in the file is another one, the saved connection stays as it is, and the command
shows how to give it the new one. If the file has a key now and the saved connection has only a password,
remove the connection and import it again. With `--only`, the exit code is 1 then. Another sign-in at a service is
only mentioned, because many services renew it all the time.

If other settings have changed in the file, such as `chunk_size`, `--all` names them and changes nothing.
`--all` also leaves out what makes no sense, such as the same server under a second name. `--only` takes
whatever you name. So it saves a server with other settings once more, as a second connection.

Passwords are read from standard input then. Each `--secret` says for whom one line of it is, and what, so a
password never goes to another server, whatever has changed in the file:

```
printf '%s\n' "$NAS" "$KEY" | ./filebridge import ssh --only nas --only web --secret nas:pass --secret web:key_file_pass
```

`pass` is the password of a server, and `key_file_pass` the passphrase of its key, which counts for all servers
with that key. An empty line takes the key from the SSH agent. If something is missing and has no `--secret`,
nothing is saved, and the command says which one to add. A connection that is there already, or lacks nothing any
more, does not use its line, so the same command works each time. If `rclone.conf` itself has a password, that is
the first line, and `--file-password` says so.

`--only` and `--all` also take over the server keys; `--no-server-keys` leaves them out.

### Giving connections to somebody else

*Export…* in the menu of a connection writes it into a file for another computer or another person, and so does:

```
./filebridge export NAS -f nas.json
./filebridge export --all --no-users -f servers.json
./filebridge import nas.json                          # on the other computer
```

There is no password in the file, no key and no sign-in: whoever takes the connections over enters their own. What a connection
needs to work comes along, such as the server that leads to it. User names are in the file, unless you add `--no-users`, and
notes are not, unless you add `--notes`. filebridge says what it has left out, and whether a folder or an address still has the
name of the user in it. A name in front of the server of an address, such as `https://name@files.example.com`, is left out if there is
no password behind it, because it can be a token. But if the address itself is the secret, as that of a folder that
somebody has shared with you, it is in the file.

## The same on the command line

```
./filebridge connections add sftp --label "My server" -o host=server.example.com -o user=me --secret pass
./filebridge connections                    # shows the id of the connection, such as c_abcdefghijkl
./filebridge ls c_abcdefghijkl              # the first time, asks about the key of the server
./filebridge cp ~/Pictures c_abcdefghijkl:backup
```

`backup` has to exist on the server: `cp` copies into a folder and never makes that folder
itself. It follows the copy to its end and prints what was not copied and why. The exit code is 0 if
everything was copied, 4 if something was only skipped, 5 if the time of `--give-up-after` was over
first, 6 if everything is paused, and 1 if something has failed. Ctrl+C pauses the copy.

A large file that was broken off goes on where it was: after a lost connection, a pause, a stop of the engine, a crash and a restart of
the computer. That works from this computer to SFTP and SMB servers and to S3, to this computer from these and from FTP, WebDAV and
most online services, and from one SFTP, SMB, FTP or WebDAV server to an SFTP or SMB server. Everywhere else such a file begins anew.
A copy into an encrypted folder goes on too, but not after a crash: nobody knows then how much of it was encrypted already, and two
contents must never be encrypted with the same random number. Before a file goes on, filebridge makes sure that the source is still the same and that what is at the target is
what was sent, and at the end all of it is verified like every other copy. If anything is in doubt, it begins anew, and the transfer says
why. Until then, the unfinished copy stays at the target as `fb-….partial`, also while a transfer is paused. In S3 it is in no list, and
costs as much as a file there. `transfers cancel` deletes it.

If you can reach a server only through another SSH server, add that one first: with the type `ssh` if it
only leads to others, or with `sftp` if you want its files too. Then name its ID:

```
./filebridge connections add ssh --label Gate -o host=gate.example.com -o user=me -o key_file=~/.ssh/id_ed25519
./filebridge connections add sftp --label Inner -o host=inner -o user=me --secret pass -o jump=c_abcdefghijkl
```

filebridge signs in there itself and starts no `ssh`. It asks for the key of each server on the way, one after
the other, and signs in to none before you have answered. The key of a server behind another one comes through
that one, so compare it with what the owner of the server itself says. A connection through which others lead
can only be removed after those. As soon as a connection leads through another one, an older version of
filebridge cannot open your connections any more: it says so and changes nothing.

If the server wants a one-time code or a yes on your phone, every command at a terminal asks you in the words of the server
and then goes on, see "SSH servers that want a code". `filebridge connections sign-in ID` only signs in, for example before
a long copy. A script cannot answer: there the command ends with exit code 1 and says what to do. A code is never an
argument, because other users of the computer could read it.

`ls` asks in the same way about a certificate that this computer does not trust, see "Servers with a certificate of their
own". Type `yes`, or `replace` if the server had another one before or your computer has trusted it until now. `filebridge connections certificates ID` shows what
you have accepted for a connection, and with `--forget` it asks again. As soon as you have accepted one, an older version
of filebridge cannot open your connections any more.

```
./filebridge cp c_abcdefghijkl:backup/report.pdf .
./filebridge cp --update ~/Pictures c_abcdefghijkl:backup      # again, but only what was changed since
./filebridge cp --replace ~/report.pdf c_abcdefghijkl:backup   # also if it looks unchanged
./filebridge mkdir c_abcdefghijkl:archive   # with -p also the folders above it
./filebridge touch c_abcdefghijkl:web/robots.txt     # an empty file; one that is there stays as it is
./filebridge cp c_abcdefghijkl:web/index.html c_abcdefghijkl:web   # a duplicate: index (2).html
./filebridge ui c_abcdefghijkl:web          # the web screens, with this folder on the left
./filebridge mv c_abcdefghijkl:backup/2025 c_abcdefghijkl:archive      # into a folder that exists
./filebridge mv ~/Videos/2025 c_abcdefghijkl:videos      # to another connection: the originals go to the trash
./filebridge rename c_abcdefghijkl:archive/2025 "year 2025"
./filebridge rm c_abcdefghijkl:backup/old.txt   # to the trash; says how to put it back
./filebridge trash                          # what is in there, with the ID of each thing
./filebridge trash restore ID
./filebridge trash restore --run r_abcdefghijkl  # all that this run of a comparison has deleted
./filebridge trash empty                    # deletes everything in there for good, after a question
./filebridge trash empty --older-than 30d --yes    # without a question, for example every night
./filebridge trash empty --replaced         # only the old versions of files that were replaced
./filebridge trash empty --transfer t_abcdefghijkl   # only the originals of this move
./filebridge trash empty --run r_abcdefghijkl   # only what this run of a comparison has deleted and replaced
./filebridge trash delete ID                # only this one
./filebridge trash forget ID                # takes off the list what you have deleted yourself
./filebridge trash forget --missing c_abcdefghijkl   # everything there that filebridge has looked for in vain
./filebridge transfers                      # everything that was asked for, the newest first
./filebridge transfers t_abcdefghijkl       # one of them, with what was not done and why
./filebridge transfers restore t_abcdefghijkl   # puts back what it has deleted, or moved to another connection
./filebridge transfers resume t_abcdefghijkl    # also: pause, cancel, retry, rm
./filebridge transfers clear                # takes those off the list that ended without a problem
./filebridge limit --up 2M                  # at most 2 MB/s to all servers together; without anything, what is set
./filebridge limit add --up 500k --from 08:00 --to 18:00 --days mon-fri    # other limits for some hours
./filebridge limit off --for 1h             # also: limit off, limit on
./filebridge pause --for 1h                 # everything waits; also: pause, pause --until 08:00, resume
./filebridge notify needs                   # the icon tells only what needs you; also: all, off, --names
./filebridge transfers limit t_abcdefghijkl 1M   # for this one alone; cp --limit does it from the start
./filebridge mount c_abcdefghijkl:photos    # as a folder of this computer; also: mounts, unmount NAME
./filebridge compare ~/Pictures c_abcdefghijkl:backup/Pictures   # what differs; also: run, runs, jobs
./filebridge share c_abcdefghijkl:bucket/report.pdf   # a link to a file in S3, with which others can open it; also: links
./filebridge versions c_abcdefghijkl:docs/report.txt  # its old versions; also: versions save ID:PATH VERSION [FILE]
./filebridge find c_abcdefghijkl:photos istanbul    # in all folders below; "*.jpg" fits a whole name
./filebridge find ~/Documents --files --larger 100M --newer 2026-12-01 --long
./filebridge size c_abcdefghijkl:photos     # everything below it, added up
./filebridge info c_abcdefghijkl:docs/report.txt    # what is known about it; with --hash also its SHA-256
./filebridge cat c_abcdefghijkl:docs/notes.txt      # what is in it, also for other programs: cat ... | grep error
./filebridge edit c_abcdefghijkl:docs/notes.txt     # in the editor of this terminal, $VISUAL or $EDITOR; each save is sent
./filebridge open c_abcdefghijkl:docs/letter.odt    # in its usual program; with --read only to read
./filebridge edits                          # what is open, and whether the last save is at the server; also: answer, keep, stop
./filebridge ls ~/Documents                 # a folder of this computer; "local:" is its root
./filebridge status
./filebridge providers                      # every type of server and service
./filebridge providers sftp                 # the options of one
./filebridge connections change c_abcdefghijkl --secret pass    # a new password; signs in again if that is needed
./filebridge connections change c_abcdefghijkl --label NAS --group Home --note "In the cellar"
./filebridge connections sign-in c_abcdefghijkl     # signs in again to an online service
./filebridge connections rm c_abcdefghijkl  # files on the server stay
```

`mv`, `rename`, `rm` and `restore` follow the work to its end like `cp`. `mv` has the same exit
codes, and ends with 1 also if everything was copied to another connection and an original has stayed.
After such a move it says how to delete the originals for good, and how to put them back. The others
end with 1 if anything was not done. So do `trash empty` and `trash delete`, but Ctrl+C ends them for
good. What the server is doing then may still be finished, and the rest stays in the trash. `trash empty`
ends with 4 if nothing has failed, but something stays because another transfer works with it, or because
somebody has to look at it first. To have nothing to delete is no error. Without a `/` at its end, the
name of a symbolic link means the link itself. `rm` and `mv` take no other form, so that they never touch
what it leads to.

`find` and `size` read every folder, so they can take a while in a large tree. They end with 1 if there can be
more than what they say, and name the first 100 folders that nobody could read. For FTP servers that is always
so, because these never say whether a list is complete. In a bucket, each folder is a request for which the
service can charge: after 10,000 of them you are asked, and `--yes` is the answer in a script.

`--secret NAME` asks for the value without showing it. When standard input is not a
terminal, it reads one line for each secret instead. `--json` prints the engine's answers
as they are, one in each line. `--help` explains every command.

### A backup every night

A script needs no more than the exit code. This one is silent if all is well, and otherwise says what is wrong, for the mail
that cron can send, and ends with 1:

```
#!/bin/sh
# Copies what is new or changed in ~/Documents into the folder "laptop" on the server NAS. The folder has to be there.
filebridge cp --update --give-up-after 4h ~/Documents NAS:laptop >~/backup.log 2>&1
code=$?
case $code in
0) ;; # everything is there, and was read back and compared
4) echo "The backup is there, but something was left out:"; grep '^skipped:' ~/backup.log ;;
5) echo "THE TIME WAS OVER, and something is missing:"; tail -n 20 ~/backup.log
   id=$(sed -n 's/^Give it up with: .* //p' ~/backup.log) # a paused copy would be in the way of the next one
   [ -z "$id" ] || filebridge transfers cancel "$id"
   exit 1 ;;
6) echo "EVERYTHING IS PAUSED, so the backup waits. It goes on by itself after \"filebridge resume\"."; exit 1 ;;
*) echo "THE BACKUP HAS FAILED ($code):"; tail -n 20 ~/backup.log; exit 1 ;;
esac
```

- **`--give-up-after` is needed.** If the server does not answer, `cp` waits until it does, also for days: that is right while
  you are there, and a script would never say that its backup is missing. After four hours, this one ends with 5, also if it is
  still copying. The transfer is paused then. Two copies with `--update` cannot work at the same place, also if one of them is
  paused, so the script cancels it. What it has copied stays, and the next night copies only what is missing. If the server was
  gone in the middle of a file, filebridge deletes the unfinished part of it within five minutes after the server is back. A copy
  that begins before that ends with 1, and says that another transfer still works there.
- **If the server wants something from you,** such as a new password or an answer about its key, `cp` ends with 1 at once.
- **4 is no failure.** Symbolic links are left out, for example, and named. Look at the list once, and decide.
- What the target has and you have deleted here stays there. The old versions of changed files are in the trash of the server, and
  `filebridge trash empty NAS --replaced --older-than 30d --yes` in the same script keeps those of a month.
- **The engine has to run already,** so switch `engine at-sign-in` on. If it does not run, the script says that. Commands from cron
  find it, although cron knows nothing of your session. On a desktop, the key for your connections is in your keyring, which is
  open from your sign-in on. An engine that something has started before that says so, and has your connections as soon as you
  have signed in. With a key file, as on a server, nobody has to sign in.
- **`cron` looks for programs only in `/usr/bin` and `/bin`,** and so does `launchd` on a Mac. Write the full path of filebridge into the
  script, and give it `--home` if your engine has a folder of its own: they do not know the variables of your terminal.
- **A Mac that sleeps at that hour** runs what is in `launchd` when it wakes up, but not what is in `cron`.
- **On Windows,** the Task Scheduler takes the command itself. *Last Run Result* shows its exit code. In the settings of the task, tick
  *Run task as soon as possible after a scheduled start is missed*:

```
schtasks /Create /TN "filebridge backup" /SC DAILY /ST 03:00 /TR "C:\Tools\filebridge.exe cp --update --give-up-after 4h C:\Users\Ada\Documents NAS:laptop"
```

`cp --update` never deletes anything and sends a file again that has another name now. A job, see "Comparing two folders", finds
renamed files, can make the copy like the original, and stops if something looks like an accident. Make it once, with the
folder for it, and look at its first plan yourself:

```
./filebridge mkdir NAS:laptop
./filebridge jobs add Documents ~/Documents NAS:laptop --delete-extra
./filebridge run Documents
```

Then this is the script:

```
#!/bin/sh
filebridge run Documents --yes --give-up-after 4h >~/backup.log 2>&1
code=$?
case $code in
0) ;; # the copy is like the original
4) echo "The backup has run, but something needs you:"; tail -n 20 ~/backup.log ;;
5) echo "THE TIME WAS OVER, and something is missing. The next night goes on with it:"; tail -n 20 ~/backup.log; exit 1 ;;
6) echo "EVERYTHING IS PAUSED, so the backup waits. It goes on by itself after \"filebridge resume\"."; exit 1 ;;
*) echo "THE BACKUP HAS FAILED ($code):"; tail -n 20 ~/backup.log; exit 1 ;;
esac
```

- **There is nothing to cancel after 5.** A comparison that was still reading has ended, and work that had begun is paused. The next
  `run --yes` goes on with that first, and then compares again, so that it also has what is new since.
- **1 also means that nothing was done, because the plan looks like an accident:** the original is empty, for example, because its
  disk is missing. A full disk at the NAS is 1 too. The last lines say which one it is, and which command shows the plan.
- **4 can come every night** as long as nobody decides. `filebridge run Documents` without `--yes` shows what it is about, and asks.

### Another server, user or folder

A connection can lead somewhere else and keep its ID, for example after a server got a new address:

```
./filebridge connections change NAS -o host=nas2.example                 # or port=2222, or user=anna
./filebridge connections change NAS --root /volume1/photos --same-files
./filebridge connections change NAS -o concurrency=4                     # every option of "providers sftp"
./filebridge connections copy NAS --label "NAS 2" -o host=other.example --secret pass
```

- **A saved password goes only to the server for which you have entered it.** For another one, enter it again.
  filebridge knows an SSH server by its key: if only the address is new, the password stays, and nobody asks
  about the key again, also not for the servers behind it.
- **What depends on a connection stays with its files.** As long as transfers, things in the trash or folders of
  this computer belong to it, filebridge asks whether the same files are at the new place. `--same-files` says
  yes, and everything goes on there. If other files are there, make a second connection with `copy`.
- **Nothing becomes public by accident.** An option such as `acl=public-read` lets everybody on the internet read
  what you upload. It needs `--make-public`, also in a new connection, and an import leaves it out.

On the screens, *More* (the three dots next to a connection) has *Change…*. Below the name and the notes are the
server, the folder and all other settings. If something belongs to the connection, such as a transfer, *Save* asks
whether the same files are at the new place. *Save as a new connection* in that question makes a second one with
everything that you have typed, and the first stays as it is. If nothing belongs to it, *Save* changes the connection
itself, so begin with *Duplicate…* if you want to keep both. A service where you sign in in the browser may ask you to
sign in again.

### Names and addresses in place of the ID

```
./filebridge connections add sftp://anna@nas.example.com/srv/photos --secret pass --label NAS
./filebridge ls NAS:srv/photos
./filebridge cp ~/Pictures sftp://nas.example.com/srv/photos
```

Wherever a command takes `ID:PATH`, it also takes the whole name of the connection, and the address of a place if a
connection leads there. What stands before the first colon is always a connection, so a server needs its
`sftp://`. Only on Windows, one letter is a drive, as in `D:/docs`. A command never adds a connection by itself: for a
server that is not known it says how to add it. If two connections have the name, nothing happens, and the command
names both. The same goes for an address to which connections of different users lead. Of those of one user, the command
takes the one that begins highest on the server.

| Address | Meaning |
|---|---|
| `sftp://anna@nas.example.com/srv/x`, `ssh://…` | SSH, from the top of the server |
| `sftp://anna@nas.example.com/~/x` | SSH, from the home folder there |
| `ftps://…`, `ftpes://…`, `ftp://…` | FTP, always encrypted: from the first byte at port 990, otherwise as soon as the server has answered |
| `https://…`, `davs://…` | WebDAV at exactly this address; `http://` and `dav://` only on this computer |
| `smb://anna@nas.example.com/share/x` | a shared folder of Windows, a NAS or Samba |
| `s3://bucket/x`, `s3://nas.example.com:443/bucket/x` | S3 at Amazon, and on a server of your own, which needs its port |
| `file:///home/me/x` | this computer |

Write no password into an address: other users of this computer can read it, so the command refuses it. Give it with
`--secret`. In a path, `%20` is a space, and `@` is better written as `%40`. For `connections add`,
`anna@nas.example.com` alone means SSH and the home folder there.

On the screens, type or paste an address into the field above the list of connections and choose *Connect*, or drop a
link anywhere on that page. If a connection leads there, the folder opens. Otherwise the form for a new one is filled
in, without the password, and nothing is saved before you say so. If a connection leads to the same server but begins
at another folder, you can add a second one with the same sign-in. *Copy address* in the menu *More* gives you the
address of a connection, without its password.

### Names, notes and groups

On the screens, *Change…* also has the name of a connection, a note, its groups and two folders: the one that is
shown first, and the one for downloads. *Open* shows both, side by side. *Duplicate…* makes a second connection to
the same server. Above the list are a search, which looks at the notes too, the groups, the order, such as *Last
used*, and *Short rows*.

The commands below `connections` take the whole name of a connection too, as long as only one has it:

```
./filebridge connections change NAS --group Home --group Backup    # exactly these groups; --no-groups for none
./filebridge connections change NAS --start photos/2026            # the folder that is shown first
./filebridge connections change NAS --download-to ~/Pictures       # for copies without a target:
./filebridge cp NAS:photos/2026/cat.jpg
./filebridge connections change NAS --note - < note.txt            # not as an argument, because other users can read those
./filebridge connections list --group home --sort used             # also: name, server, type
./filebridge connections copy NAS --label "NAS, music" --root /srv/music
```

Only `cp` asks the server here, and transfers go on. A group exists as long as a connection is in it. A second
connection has the same passwords and the same sign-in, except at Box and Jottacloud, where only one
connection can use a sign-in: sign in to the second one there.

As soon as a connection has a note, a group or one of the two folders, an older version of filebridge cannot
open your connections any more: it says so and changes nothing. Notes are in the encrypted file with the
passwords. The version before your last change, `connections.sealed.bak`, does not keep a text that you have
taken out of a note.

### An encrypted folder

An encrypted folder is a folder on any server, or on this computer, in which other programs see only noise:

```
./filebridge encrypt c_abcdefghijkl:backup/vault            # makes the folder, and shows its password
./filebridge encrypt c_abcdefghijkl:backup/vault --sheet ~/vault.txt    # also writes a recovery sheet
./filebridge encrypt c_abcdefghijkl:old                     # with files of rclone in it: asks for the password
./filebridge connections recovery Vault                     # shows the password and the sheet again
```

It becomes a connection of its own, with its own ID. What you copy into that is encrypted before it leaves this
computer, and what you copy out is plain again. The sign-in, the trash and the waiting are those of the server below.

- **The password is the only key.** filebridge makes one that nobody can guess, and asks for its end before it goes on,
  so write it down or save it in your password manager. If you lose it and the connection, the files are lost. The
  recovery sheet has the password and what the program [rclone](https://rclone.org) needs to read the files without
  filebridge. Whoever has the sheet and the files can read them.
- **A folder that somebody has encrypted already** is opened with its password. filebridge tries it first and shows
  some of the names. With a wrong one, nothing is written. What does not open with it stays as it is, and `ls` marks it
  with a `!`. If you delete a folder with such a file in it, it can be put back, but it is not deleted for good as long
  as that file is in it: perhaps it belongs to somebody else.
- **A new folder has to be empty,** also of things in a trash there, and of what filebridge has deleted there in a bucket
  that keeps old versions: everybody at the server could still read those. What other programs have deleted there is not
  noticed. Your own files are not encrypted where they are. Make a new encrypted folder beside them, and move them there.
- The server still sees how many files there are, how large they are, and when they change. With `--readable-names`, it
  sees their names too.
- An encrypted name is longer than yours. On most servers up to 143 letters fit, and fewer with letters such as “ş”. A
  longer name is refused.
- After a move into the folder, the originals are in the trash beside their old place, and not encrypted. The command
  says how to delete them for good.
- Past the encrypted folder, nothing is copied into the one below it: the files would be plain there. Nor does a folder
  get another name, or come back from the trash, if that would bring files in there. If you mean that, for example
  because they are encrypted already, add `--unencrypted` to `cp` or `mv`.
- A password with which something was written cannot become another one. For a new password, make a second encrypted
  folder and move everything into it.

### A vault of Cryptomator

**Creating and changing vaults is experimental.** Try it in a separate folder first. To make a format 8 vault, choose
*New encrypted folder…* and *Cryptomator, also on a phone*. Save the passphrase separately. Nobody can recover a forgotten
passphrase from the key files. The command line needs an existing empty folder and a passphrase of at least 12 characters.

```
./filebridge encrypt NAS:backup/NewLetters --new-vault --label NewLetters --backup ~/NewLetters-keys.zip
./filebridge connections recovery NewLetters --backup ~/NewLetters-another-copy.zip
```

Keep the ZIP outside the vault, separate from the passphrase. It contains `masterkey.cryptomator` and, for format 8,
`vault.cryptomator`. Back up the files in the vault too. Anyone with the ZIP and the passphrase from that day can read
a copy of the vault. The browser offers the ZIP when you create the vault. The command line can save the most recently
verified key files again, even when the server is offline. Choose a new file name for each backup.

If creation stops, look for *Creation interrupted* in *Connections*. Choose *Finish creating…* or run
`./filebridge unlock NewLetters --finish-new` with the original passphrase. Filebridge checks the files that reached the
server before continuing. If the server cannot show a complete list, or another file is in the way, creation stops.
Removing the unfinished connection leaves the files where they are and discards the information needed to resume.

A vault that an app of [Cryptomator](https://cryptomator.org) has made can be opened where it is, also if that is a
folder of this computer:

```
./filebridge encrypt c_abcdefghijkl:backup/Letters          # sees that it is a vault, and asks for its passphrase
./filebridge encrypt c_abcdefghijkl:backup/Letters --no-save    # the same, and does not save the passphrase
./filebridge ls Letters:                                    # what is in it, with the real names and sizes
./filebridge cp Letters:2026 ~/Documents
./filebridge lock Letters
./filebridge unlock Letters
```

On the screens, the folder says that it is a vault, with a button that opens it. The vault becomes a connection of its own,
with a padlock, and you can copy out of it, search, preview files, compare it with another folder, and show it as a folder
of this computer.

- Use the unlocked vault connection to
  change files on a local disk or over SFTP, SMB, WebDAV or FTP. The engine protects the encrypted files behind the
  vault against direct changes. Vaults in object stores and nested vaults remain read-only.
- If a server cannot provide a complete listing, as on FTP, filebridge refuses to create a vault or erase a vault folder permanently.
  The folder stays in the trash and can be restored. This prevents deleting content another entry may still need.
- A folder in the trash of a vault is only deleted for good if nothing in it has changed since. If an app on another computer
  still has it open and saves or moves something there, all of it stays in the trash, and you can put it back.
- **Its passphrase is saved** in the encrypted file with the other passwords, unless you say otherwise. Then you type it
  after each start of filebridge, and what needs the vault waits until then.
- **A locked vault stays locked,** also after a restart and with a saved passphrase, until you unlock it. A folder of this
  computer that shows it is unmounted first and comes back afterwards. If a transfer uses the vault or a program has a file
  open in the mounted folder, `lock` asks you to finish with it first. With `--anyway`, transfers wait for the next unlock.
- **Close local copies before locking.** Copies opened with *Edit* or *Open to read* stay readable on this computer.
  Close the program and finish the edit in *Open files* or with `filebridge edits stop ID`. If a change has not been sent,
  wait for it or keep a separate copy with `filebridge edits keep ID FOLDER`. Even `--anyway` cannot lock the vault
  while an edit is open. Locking cannot revoke copies you kept separately.
- You can lock and unlock it without a network too. filebridge keeps a copy of the two small files with which the
  passphrase opens it, in the same encrypted file.
- If another vault is suddenly in its place, nothing of that is shown. If somebody has given the vault a new passphrase,
  filebridge asks for that one when you unlock it the next time.
- A file in it that was damaged at the server, by a fault or by somebody, is not copied, and no program gets a part of it
  that is not right.
- Vaults of format 8 and 7 open, those with a key at a Cryptomator Hub do not. The app brings older ones to format 8.
- Symbolic links in a vault are shown and not followed, and no copy has them.

### A folder as a connection of its own

A folder that you need often can have a name of its own, and several folders of different servers can stand side by side
in one connection:

```
./filebridge connections add alias --label Photos --on c_abcdefghijkl:media/photos
./filebridge connections add combine --label Everything --on nas=c_abcdefghijkl: --on papers=~/Documents
```

Both use the sign-ins and the trash of the servers below. What rclone has written through a `union`, a `chunker` or a
`compress` can be added in the same way, with `--on` and the options that it had there, and filebridge only reads from
it. A file that is damaged there is not copied. A file of a `union` is that of its first folder that has it, and while a
folder before that one is gone, it is not copied either: it could be an older version.

`filebridge connections` shows below each connection what is built on it, and it can only be removed after those. As soon
as there is a connection of this kind, an encrypted folder or a vault, an older version of filebridge cannot open your
connections any more: it says so and changes nothing.

## Online services

These commands do the same as *Add connection* on the screens. `./filebridge providers` shows all
services, and `./filebridge connections add --help` explains the rest.

```
./filebridge connections add onedrive --label "Work files"
./filebridge connections add dropbox --label Dropbox
./filebridge connections add drive --label "Google Drive" -o client_id=ID --secret client_secret
```

The page of the service opens in your browser. Sign in there, and come back to the terminal when the
page says so. Dropbox asks nothing more. OneDrive asks which files you mean, for example your own or
those of a SharePoint site, and Google Drive whether you want a shared drive. The connection is saved
after the last answer, if filebridge is still open then. Ctrl+C gives everything up before that.

filebridge never sees the password that you enter there. It keeps what the service gives it in place
of one, encrypted like all passwords. You can withdraw that at any time in the settings of your account.

### A client ID of your own for Google

Google wants to know which program asks for your files, and calls that a client ID. All users of
rclone, and so of filebridge, share one, which is being switched off. So make your own. It costs
nothing and takes about ten minutes:

1. Open the [Google API Console](https://console.developers.google.com/) with any Google account,
   and create a project.
2. Under *Enable APIs and services*, search for "Drive" and enable the *Google Drive API*.
3. Under *Credentials*, choose *Configure consent screen*. Enter a name and your mail address, and
   choose *External*.
4. Under *Data access*, add the scope `https://www.googleapis.com/auth/drive`.
5. Under *Audience*, choose *Publish app*. If you leave it in testing, each sign-in ends after a week.
6. Under *Overview*, choose *Create OAuth client* and then *Desktop app*. Google shows the client ID
   and the client secret. The first one goes into the command above, and the command asks for the
   second one.

When you sign in, Google warns that it has not checked the app. The app is your own, so you can go
on. The [page of rclone](https://rclone.org/drive/#making-your-own-client-id) has more details, also
for the case that *Publish app* cannot be chosen. For Google Photos, see
[its page](https://rclone.org/googlephotos/#making-your-own-client-id).

If you leave out `client_id`, you are asked whether you want to use the shared one as long as it works.

A saved connection gets another client ID, or a new secret of the same one, with a new sign-in:

```
./filebridge connections sign-in c_abcdefghijkl -o client_id=ID --secret client_secret
```

If the new one has no secret, leave out `--secret`. The secret of the old one is dropped then.

### A server without a browser

Run the same command there, for example over SSH. It shows an address in place of opening a browser:

1. Open this address in a browser on any computer or phone, and sign in.
2. At the end, the browser says that it cannot open a page. That is right: the page is on the server.
3. Copy the address of this page. It begins with `http://localhost:53682/` or
   `http://127.0.0.1:53682/`. Paste it into the terminal in which the command waits.

Do it soon, because the address is only valid for a short time, and give it to nobody else: it opens your
account. If you have connected with `ssh -L 53682:127.0.0.1:53682 SERVER`, there is nothing to copy:
the browser finds its way back through SSH.

With `--no-browser` it works in the same way on a desktop. If you use the screens of the server through
SSH, the `ssh` line that `./filebridge ui` prints has this second `-L` already.

### When a service wants a new sign-in

A service can end a sign-in, for example after you have changed your password there. Then transfers
wait, and go on by themselves after *Sign in again* next to the connection, or after:

```
./filebridge connections sign-in c_abcdefghijkl
```

Use the same account as before. Most services do not tell filebridge which one it is, and what waits goes
to the account that you choose.

Transfers also wait while the SSH agent does not have the key of a server, and go on by themselves after
`ssh-add`.

If the key file of a server has another passphrase, enter it anew. If the key has none any more, leave
it empty, and filebridge forgets the old one:

```
./filebridge connections change c_abcdefghijkl --secret key_file_pass
```

If the service does not take the client ID any more, the button is called *Sign in with another client id*,
and the command that fails shows how to do the same. The connection stays, so nothing has to be added again.

### In scripts

Without a terminal and with `--json`, nobody is asked. `--answer` gives an answer before the question,
and `--secret` reads one from standard input, after the lines for options. If one is missing or wrong, the
command shows the question with its choices, ends with the exit code 1 and saves nothing:

```
./filebridge connections add onedrive --label Work --answer config_type=onedrive --answer config_driveid=ID
```

What a command prints is UTF-8. PowerShell takes the output of a program for the old character set of the terminal as soon as it goes
through a `|` or into a variable, and shows `├ñ` in place of `ä`. This line puts that right, also in your profile:
`[Console]::OutputEncoding = [Text.Encoding]::UTF8`. No shell of Windows replaces a word such as `*.jpg`, so `cp`, `mv` and `rm` do it there, for what is on this computer.
As with `del`, that is also `IMG_1.JPG`, and nothing that is hidden.

## Try it without a trace

`--home DIR` or the variable `FILEBRIDGE_HOME` keeps all files of the engine below one
folder. On Linux and macOS, the first start still puts a key into your keyring. If you do not want
that, make a key file first. It has to be outside of DIR. Folders that show a server are in
`~/filebridge` all the same, unless you name another place for them.

```
export FILEBRIDGE_HOME=~/filebridge-trial
./filebridge init --key-file ~/filebridge-trial.key
./filebridge engine run
```

Set the variable in every terminal that you use for this. Without it, the commands look for an
engine in the standard folders, and an engine that you start there puts a key into the
keyring.

## Where connections are kept

Connections, their passwords and the approved server keys are in one encrypted file,
`connections.sealed`. On Linux it is in `~/.config/filebridge`, on macOS in
`~/Library/Application Support/filebridge`, and on Windows in `%LOCALAPPDATA%\filebridge`. The key that
opens it is not in there:

- **On a desktop** it is in the keyring of the system: GNOME Keyring, KWallet, KeePassXC or
  the macOS keychain. The engine creates the file and the key when it starts for the first
  time. Of those on Linux, only GNOME Keyring is tested so far. On a Mac, a window asks for your password after
  each new version of filebridge, because the program has no signature of a known developer. Choose *Always Allow*: until
  you have answered, there are no connections.
- **On Windows** it is in a file beside it, `connections.….key`, which Windows encrypts for your account
  (DPAPI). The engine makes it when it starts for the first time, and you are never asked anything. The two
  files belong together, so move or copy both. Other users cannot open the key, and a copy of the folder on
  another computer opens nothing. Every program that you start can open it. If your account has no password,
  so can whoever has the disk.
  If you change your Windows password, all goes on. **If an administrator resets it, Windows does not open the
  key any more**, until the password has its old value again. A Windows that was installed anew never opens it,
  also not from a backup of the folder. If you want to be safe from that, begin with a key file, as on a server.
- **On a server without a keyring**, or wherever you like, you can keep it in a file of your own. Stop the engine
  and run `filebridge init --key-file PATH`. That file is not encrypted: whoever can read
  it and `connections.sealed` can read all passwords, and the engine reminds you of that at
  every start. Keep a copy in a safe place, but not together with `connections.sealed`.

If connections cannot be used, `filebridge status` says why and what helps. The engine never
changes a file that it cannot open. `connections.sealed.bak` is the version before your last
change, with the same key.

All of this is only for you, so filebridge does not work on a disk that keeps no permissions and is open to the other
users of the computer, such as many network shares and sticks. It says then which folder it is. Mount that disk so that
only you can use it (on a Mac, turn off *Ignore ownership on this volume* in Finder under *Get Info*).
If you need to move existing data, stop the engine first. With the default locations, move the affected
folder to a disk that preserves permissions and put a link to it at its original location.
If you already use `--home`, move that entire folder and pass its new path to `--home`. The layout
under `--home` has separate `config` and `state` folders, even on macOS and Windows.

The list of transfers and of the trash is a file of its own, `state.db`, on Linux in
`~/.local/state/filebridge`. It is not encrypted: it names files and servers, also those in encrypted folders, and says when you have
used each connection for the last time, but holds no passwords. Without it, filebridge cannot put
anything back, but the things are still in their folders.

Files that you hand over to the web screens are kept in `~/filebridge/.incoming` until they are copied,
or in `.incoming` in the folder that you have chosen with `--home`. What could not be copied stays there for
another try, and is deleted if you remove the transfer from the list. They are not encrypted there, so
filebridge takes no such files while `~/filebridge` itself is an encrypted folder.

Nobody can open the connections without their key. If the key is lost, stop the engine and
move `connections.sealed` and `connections.sealed.bak` to another folder. Then begin again
as above. Folders of this computer that have shown a server are still in the list, and keep their
names. Remove them under *Connections*, or with `./filebridge mounts rm NAME`.

## Tests

Run them with `go test ./...`, or with `scripts/test.sh`, which also looks for data races and
uses all cores (about a minute and a half with 32 of them). They use temporary folders and
servers on this computer only, and never your keyring. If Linux allows it, the script also gives
them a network and a disk in memory of their own, so no program and no temporary file stays,
whatever ends them, and they can only read what is on your disks ([scripts/alone.sh](scripts/alone.sh)). `-short` leaves out those that wait for real time limits. Those for
the Linux keyring need `dbus-daemon` and `gnome-keyring-daemon`, or they are skipped. The
tests of the screens, also those in a real browser, are described in
[ui/README.md](ui/README.md).

A test that fails only now and then shows itself when it runs again and again: `scripts/repeat.sh 20 ./internal/queue` does that for twenty minutes, each time in
another order, and says at the end what has failed and how often.

## Documentation

- [Engine design](docs/design/engine.md): how the engine works and why, its HTTP API and
  its threat model
- [Web screens](ui/README.md): how they are built and how to work on them
- [Coverage checklist](docs/coverage.md): the features we aim for, and the evidence each
  one needs before it counts as done. If you build one of them, change its status there and name its
  tests in [docs/coverage-tests.md](docs/coverage-tests.md); a test compares both files
- [Project plan](PLAN.md) (in Turkish)

## Licence

Not decided yet. Until a licence is added, no permission to use, change or redistribute
this code is granted.
