# The icon in the menu bar and in the tray

This belongs to `engine.md`: sections 2 (processes), 7 (API) and 10 (the start), and to the rows M67, M74, M135, M136, T128 and L17 of `docs/coverage.md`. *Tried* means that a program of ours has shown it, *read* that it is in a source or a manual. What nobody has checked is called open.

An engine works where nobody sees it. The icon says that it is there, whether something is still on its way, and when it needs somebody. Its menu opens the folders and leads to the screens, which do everything else.

**The rules:**
1. Nothing in the menu deletes, overwrites or gives anything up, and nothing there asks a question that such a click would need.
2. What could not be sent is never hidden, whatever else there is to say.
3. A fault in the icon harms no transfer. Without it, everything works as before.
4. What the icon says is said in words too: as its tip, its name for a screen reader, and as the first lines of the menu.

## 1. Which process

**A command of its own, `filebridge tray`.** It talks to the engine through the API, as every other client does, so rule 3 holds by itself: a crash in the window code of a system ends the icon and nothing else. *Rejected: a part of the engine.* On Linux the engine is a service of systemd, which begins before there is a screen and knows nothing about it. On a Mac, windows need the first thread of a process and an endless loop there.

| | |
|---|---|
| At a terminal | `filebridge tray` starts it in the background, waits until it is there, and says so, or says why it cannot be. |
| `filebridge engine start` | brings it if there is a screen, and says nothing about it if there is none. |
| At the sign-in, on Windows and on Linux without systemd | the line that is there already runs `engine start --unattended`, which brings both. |
| At the sign-in, on Linux with systemd | a file `filebridge-tray.desktop` in `~/.config/autostart`. The unit of the engine cannot do it: it runs before the desktop and has none of its variables. |
| At the sign-in, on a Mac | the engine that launchd has started brings it, as a process with a session of its own. A second agent would be a second message of macOS about "background items". |
| Who ends it | *Quit* in its menu, the end of the session, or the end of the engine, see below. |

- **Only where somebody can see it.** Over SSH, in a session without a screen and without a bus nothing is started, and nobody hears of it unless he has typed `filebridge tray` himself. `FILEBRIDGE_TRAY=off` keeps it away for good, also from the desktop of whoever runs the tests. The start at the sign-in has it too if it was set where that was switched on, but not on Windows, whose line has no room for a variable. `engine run` brings none: it is for a terminal.
- **Two of them.** The first one has a lock on `tray.lock` in the state folder. The second one waits for 15 seconds, because the first can be about to end, and then ends without a word. If somebody has hidden the first one meanwhile, the second one does not come either. Each home folder has an icon of its own.
- **Hidden** is written down in `tray.json` in the state folder. After *Hide this icon*, neither `engine start` nor a sign-in brings it, until somebody types `filebridge tray`. What a crash of the icon says is in `tray.log` beside it.
- **The engine ends in good order,** which means that its runtime file is gone: somebody has stopped it. The icon says "not running" and looks for another engine for 10 seconds, or 2 on Windows, where nobody can replace a program that runs. Then it goes too. So `engine stop` ends everything, `engine start` brings everything, and an engine that is only started anew keeps its icon. An icon that has come with an engine (`--beside-engine`) goes in the same way if that engine has ended before the icon has seen it, as in a script. *Rejected: a signal from `engine stop`,* because Windows has none and systemd stops engines too.
- **The engine is killed or crashes:** its runtime file stays, and so does the icon. It says that filebridge is not running, and has a line to start it. If the system starts it again, the icon goes on with the new one.
- **No engine yet,** as at a sign-in: the icon says that filebridge is starting for as long as that is likely, one minute, and then that it is not running.
- **An engine that stands still** keeps its connections open and says nothing. After 50 seconds without the sign of life of the events, the icon says that filebridge does not answer.
- **A list that the engine cannot give,** such as with a damaged database, is something that needs you, and not a day without unsent files. Opening the menu asks again.
- **An engine with another version of the API** cannot be asked. The icon says so with an exclamation mark, and offers only to end the icon. Fields that it does not know mean nothing to it, as for all clients.

## 2. What the icon says

The sign of the screens, a bridge with two towers, in one colour, with a mark in its lower right corner. The marks have different shapes, so that nobody needs colours. They are cut out of the bridge with a gap around them, because at 16 points nothing else separates them.

| State | Picture | When |
|---|---|---|
| well | the bridge | nothing is on its way, and nobody has to do anything |
| at work | with an arrow | something is copied, sent or compared, or waits for a server that comes back by itself. Whoever turns the computer off now does it too early |
| paused | with two bars | everything is paused, whatever else waits, or all that is not done was paused by somebody |
| needs you | with an exclamation mark | something waits until somebody does something. It stands above the other two, and then the first lines of the menu say that everything is paused too |
| no engine | a line through the bridge | filebridge does not run, does not answer, or is starting |

`internal/tray/picture.go` draws them for each size from the same few lines, so there are no files and nothing to scale. It does not move: a picture that turns would wake the computer many times in each second. A Mac gets a template image and colours it itself. On Windows the ink is white on a dark taskbar and black on a light one (`SystemUsesLightTheme`), and changes with it. On Linux nobody says which colour the panel has. There the bridge is white on the tile that it has in the tab of a browser, which can be read on both; without an engine the tile is grey. *Rejected: a light picture with a dark edge.* At 16 and 22 points it was a blur.

## 3. What is in the menu

```
“NAS” wants you to sign in                    only if there is something: leads to where it is solved
2 files could not be sent
3 files on their way, 42 %, 2 minutes left    or "Nothing is on its way"; leads to the transfers
─────
NAS                                           opens the folder
Photos (the server does not answer)
Mount ▸  Backup, Work, …                      folders that are off, and connections that have none
Unmount ▸  NAS, Photos
─────
Pause everything ▸   For an hour
                     Until the morning (08:00)
                     Until I go on
                     ─────
                     Programs can still open, rename and delete in your folders
Open filebridge
✓ Start filebridge when I sign in
Quit ▸   2 folders go away. Programs that use them get errors.
         3 files stay on this computer.
         ─────
         Quit filebridge
         Hide this icon, filebridge goes on
```

- **The order.** A day on which nothing is wrong has one line in front of the folders. What needs somebody stands above that, because then the icon has an exclamation mark, and whoever sees it opens the menu to read why. At most five such lines, or four and one with the number of the others.
- **What needs somebody** is what the screens say with "needs you", by the same rules: transfers whose reason does not go away by itself, files that were not sent (`failed`, `incomplete`, `interrupted`, or without their folder; also a save that only the copy of an open file has, because this computer has no room for it, the copy was only to read, or it is empty since then), files that have failed in transfers, jobs with `needs`, volumes that wait for something that does not come by itself, such as a password, or could not be mounted at the start, and the store. Texts of servers are not repeated there. The kind of the reason is, in our own words.
- **A folder** opens in the file manager. If its server does not answer, it opens all the same: that is how a server is asked again. If it waits for a person, the line leads to the connection.
- **Mount** takes one click, and then the folder opens. A connection without a folder gets one with the usual name and place, and programs can only read there, as with `filebridge mount`. It stays in the list only if the mount has worked. If the server wants something from a person, such as a code, the screens open at the connection instead: in a file manager that would only be an error.
- **Unmount** never uses force. If a program is in the way, the folder stays, and the first line of the menu says which one it is: "“NAS” stays, because it is used by LibreOffice". The icon has the exclamation mark until somebody has opened the menu again or five minutes are over. The same place says why anything else that was clicked did not work, in up to five lines: the end of such a text often says what helps. *Rejected: a window with the error.* It would need one of the toolkits of a desktop on Linux.
- **Quit** ends the engine too, as people expect of the last sign that they see. A submenu says before the click what that means. Nothing is lost by it: what programs have saved waits on this computer, transfers go on after the next start, and folders come back if they are mounted at each start. *Rejected: only the icon goes, without a word.* Whoever quits a program believes that it has ended.
- **What is left out:** progress of single transfers, the last files, search, settings. The screens have them, one click away.
- **A line has a number, and the number always means the same.** It belongs to what the line does ("open v_…"), and is never given to another one. So a click on a menu that is older than the state does what the line has said, or nothing if that line is gone. While something of a line is still at work, another click on it does nothing.

### Pause for everything (M67)

What it means, what goes on meanwhile and how long it lasts is in [engine.md](engine.md), "A pause for everything". In the menu it is the only line that changes something at the transfers, so it is a menu of its own and no click that somebody makes by mistake. While it holds, the first lines are

```
Everything is paused until 08:00
Go on now
```

in front of what waits, and what waits is counted as one: "3 transfers, 2 saved files and 1 comparison wait". The two bars are the picture. The exclamation mark still stands above them, because what could not be sent before the pause needs somebody all the same. What a server wants from a person is asked again after the end.

## 4. What is dangerous

- **Other programs of the user can click too,** on Linux over the bus, on Windows with messages. They could open or close a folder, open the screens, and end the engine. All of that they can do anyway, with the runtime file of the engine or by ending the process. What they do not get is the ticket for the screens: it is in a file that the browser alone is given ([engine.md](engine.md), "Web sign-in"). A program in a sandbox that may reach the menus of others, as some snaps may, does not have the runtime file, and there rule 1 is what protects the user.
- **The names of servers** can be read by everybody who looks at the screen while the menu is open, and on Linux by every program on the bus. The tip has only numbers and no names.
- **A program that calls the icon without an end** gets the same answers without an end. Each line does its work once at a time, so nothing piles up.
- **Foreign texts.** Names of connections, folders and jobs can come from a file of somebody else. `internal/visible` makes what cannot be seen visible, as for the commands, which includes marks for the other direction of writing, and `internal/tray/text.go` cuts a name after 40 characters and a line after 120. Each system then takes care of its own signs for keys: `&` on Windows, `_` on Linux. Nothing is read as markup.
- **A folder of a server can look like a program.** On a Mac, a folder with the name `x.app` is started when it is opened. So the icon asks the system whether it takes the folder for one thing (`isFilePackageAtPath`), and shows such a one only in the folder around it (`open -R`).
- **Links into the screens** are made of our own ids, never of names or texts.

## 5. The systems

All of them get the same from the core: a picture, a tip, and a list of lines. They give back the number of a line. The core (`internal/tray`) knows none of them.

**Linux.** `org.kde.StatusNotifierItem` with `com.canonical.dbusmenu` over the bus of the session, with `godbus`, which the vault needs already. No toolkit. *Tried* with the panel of Xfce: the picture, the tip, the menu, and a panel that was ended and started again. By their manuals KDE, Cinnamon, LXQt, Budgie and most bars for wlroots show it too (*read*).
- *GNOME shows none without an extension* ("AppIndicator and KStatusNotifierItem Support", which Ubuntu has). A desktop without `org.kde.StatusNotifierWatcher` is found at once. `filebridge tray` says it. `engine start` says it once for each home folder, and never again. At a sign-in, the icon waits two minutes for the watcher, because the extension comes after the programs, and then ends. So nothing stays in memory for nothing.
- *The watcher goes,* because the panel was started anew: the icon waits for it, without looking (`NameOwnerChanged`), and shows itself again.
- *The bus goes:* that is the end of the session, and of the icon.
- *The user signs out and in again.* The bus of a user, and programs without a window, can outlive the desktop. The old icon would come back in the new one, and open its folders on a screen that is gone. So when a watcher comes back, the icon looks whether the socket of the screen is still the one with which it has begun, and ends if not. Without a watcher it looks every five seconds, so that nothing of ours stays behind after the end of a session, and the next icon does not wait for it in vain. The new session brings its own.
- *The menu* is read anew when it opens (`AboutToShow`). Other lines are told at once (`LayoutUpdated`). That only a number in a line is another one is told at once while the menu is open, and otherwise at most every ten seconds.

**Windows** (*tried* on Server 2025, at its real desktop: the mouse, a light and a dark taskbar, an Explorer that was ended, and the line of the sign-in). `Shell_NotifyIcon` with a window that nobody sees, on a thread of its own, and a menu of the system. `TaskbarCreated` comes when the Explorer has crashed or comes later than we do, and puts the icon back. The process says that it knows the scale of each screen, and draws the icon in the size that Windows names (`SM_CXSMICON` for that scale), again when it changes. The program is one for a terminal, so it is started without a window like the engine. `WM_ENDSESSION` ends it. An Explorer that is too busy to take the icon, or what is new about it, is asked again every two seconds. Windows 11 shows a new icon only behind the small arrow, until somebody drags it out, and no program may change that.

**macOS** (*tried* on 26.7, at its real desktop: the picture, the menu, all clicks, Finder and Safari, and the start by launchd). `NSStatusItem` through the Objective-C of `purego`, without cgo. The process is an accessory: no icon in the Dock, no menu at the top. AppKit wants the first thread, so for this command alone `main` is bound to it before anything else runs. News from the engine get there with `performSelectorOnMainThread`. Without a session at the screen (`CGSessionCopyCurrentDictionary`), as over SSH, AppKit would end the process, so the command looks first.

**On Windows and on a Mac, a menu that is open keeps its lines,** so that nobody clicks on another one than he has aimed at. What is new is in the next one; on a Mac, the texts of the same lines change. Before a menu opens it waits for up to 0.12 seconds for the names of new servers, which no event tells.

## 6. How it stays small

- **It listens, and does not ask.** The stream of events wakes it when something has changed, and every 15 seconds with a sign of life. Only once an hour it asks for everything: that a job is late is no event, because nothing has happened. Several events within a second become one picture. Nothing is drawn or sent if it says the same as before.
- **Without an engine** it reads the runtime file every five seconds, which is one small file, and at once when somebody opens the menu.
- **It keeps numbers, not lists:** of each transfer, file and job only what the lines need. Those that have ended without a fault are forgotten.
- *Measured* with the built program on Linux, a minute after the start and with nothing to do: 14 MB of its own, and 52 MB of the program file, which it shares with the engine. In that minute its threads were woken 29 times, and it has used less than a hundredth of a second of a processor. On Windows it takes 49 MB in memory, and on a Mac 95 MB, with AppKit in it.

*Open:* KDE and GNOME with its extension, a Mac with a dark menu bar, a screen with a larger scale, and what a screen reader says.

## 7. Notifications (M74, T128)

A word when something is done or needs somebody, while no window is open. **Few, or people switch them off.** Nothing is said that somebody has not to know now, and nothing twice.

| Said | When | Not said |
|---|---|---|
| something needs you | a line of the menu that needs somebody, by the same keys, once it has been there for ten seconds: a sign-in, a key of a server, files that could not be sent, files that have failed, a job, a folder that could not be mounted, the room for unsent files, a pause that has lasted for a day | that a list could not be read for a moment |
| something is done | a transfer, or a run that a person has begun on the screens, that took longer than a minute, with nothing that has failed. With faults, it is the line above | what programs do in folders, a run that a script has begun, and what the icon has not seen at work, such as after its own start |
| a folder is away, or back | its server has not answered for five minutes, and when it does again | shorter gaps, and the end of a gap of which nobody has heard |

- **If a page of ours is in front, nothing is said.** Whoever looks at it sees all that. A page says `PUT /v1/front` when it is visible and has the keyboard, and again every 30 seconds, and with `false` when that ends. The engine forgets it after 45 seconds, so a browser that was killed keeps nothing quiet. The icon asks for it only when it has something to say. What was not said for this reason is not said later either.
- **Many at once are one.** What comes within five seconds is one notification: "4 things need you", with the first three as its lines. After one of them there is none for the next minute, and then one for all that has come meanwhile. So 500 files that fail one after the other are at most one each minute in the first minutes, and then one each ten minutes, because a line with a number is only said again if its number has grown and ten minutes have passed.
- **Never the same twice.** What was said is in `notices.json` in the state folder, by its key, before it is shown, so also a new icon does not say it once more. A key that has gone is remembered for an hour after that, and if it comes back before, it has to stay until that hour is over: a server that comes and goes every ten seconds is said once. That it has gone is written down at once too, so passwords that are locked again each morning are said each morning. An icon that starts says nothing about what needs somebody already if that was said before, and says it if not.
- **No names, unless somebody asks for them.** A screen can be locked, or a beamer shows it. GNOME shows on a locked screen that a program has said something, and not what, until the user switches that on for it (*read*: `details-in-lock-screen` is false in its schema). Mountain Duck lets people choose the kinds of its notifications, and its manual does not say whether they name files (*read*). What Windows, KDE and other clients do is not checked. So a notification of ours says what has happened and how many, and never the name of a file or a folder. The names of connections and jobs come with a switch of their own, which is off at first. Texts of servers never come.
- **A click opens the right screen,** the one of the line in the menu, or the start page if several things are meant. Nothing in a notification changes anything: no button "Try again", because a notification can be older than what it says.
- **Three choices** in the settings of the screens: everything, only what needs you, nothing. They are in the database, as the limits for the speed are (`GET`, `PUT /v1/notices`, event `notices`), and hold for the icon at once. `filebridge notify` shows and changes them. What is there while they are off counts as said, so nobody is flooded who turns them on.
- **Foreign texts** are names of connections and jobs only. They go through `internal/visible` and are cut as in the menu.

**Linux.** `org.freedesktop.Notifications` on the bus that the icon has. A server says what it can (`GetCapabilities`), and each one is different: with `body-markup`, `&`, `<` and `>` in the body are escaped, because it would read them as markup, and without it they are not, because it would show them as they are. Without `body` everything is in the title, and without `actions` there is no click. The icon keeps the number of its last notification and replaces it, so there is one of ours at most. What is closed or clicked is a signal with that number, and only signals of the owner of that name count: every program on the bus can send some. No server, or one that does not answer within five seconds, is no error, and costs nothing but this notification. *GNOME without the extension for icons has no icon of ours, so no notifications either;* that is open.

**Windows.** The balloon of our icon (`NIF_INFO`), which Windows 10 and 11 show as a notification. A click on it comes to the window of the icon (`NIN_BALLOONUSERCLICK`). It is silent (`NIIF_NOSOUND`), and it does not come in the first hour of somebody who is new to this Windows (`NIIF_RESPECT_QUIET_TIME`). What Windows does while somebody gives a talk or plays is up to its own settings. The title has 63 characters and the text 255.

**macOS** shows notifications only of an app with a bundle and a signature, and filebridge is none yet. The settings say so in place of the switch, and the icon shows its exclamation mark as before.

## 8. Tests

- `internal/tray`: every state with its lines, foreign texts, numbers that stay, clicks on lines that are gone, two clicks, and each picture at each size.
- Linux: a desktop side of our own (`internal/testdesktop`) over a private `dbus-daemon`, which reads the menu and clicks: the watcher comes late, goes and comes back, a menu is open while it changes, and calls that make no sense.
- Notifications: the rules with a clock of the test, a storm, a new start, and a server of our own on a private bus, with and without markup and actions.
- `cmd/filebridge`: the program with a real engine, over such a bus: the engine crashes and is started again by a click, ends in good order, two icons, hidden, no screen; and what each click asks the engine for.
- `TestIconOnTheDesktop` (part `icon` of `scripts/test.sh`): the built program, a server as a folder, and the desktop of the computer. On Windows and on a Mac that is the real one, so it only runs in the CI: it finds the icon as the system knows it, clicks with the mouse on Windows and through the accessibility of macOS, mounts, opens, is refused an unmount, ends the Explorer, kills the engine and starts it again, and quits.
