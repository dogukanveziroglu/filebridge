package main

import ourNames "github.com/dogukanveziroglu/filebridge/internal/names"

// This file has the help of the commands about volumes. On Windows a volume is a drive, and most of what has to be said about a folder does not hold there.

type volumeHelp struct{ mount, mountExample, remove, unmount string }

func helpAboutVolumes() volumeHelp {
	if ourNames.HasDrives {
		return drivesHelp
	}
	return foldersHelp
}

var foldersHelp = volumeHelp{
	mount: `Show a connection, or a folder of it, as a folder of this computer. Every program can then open and
search the files as if they were here. With --write, they can also save, rename and delete them.

FOLDER must be empty. If it does not exist, it is made. On a Mac it must not exist yet, because filebridge has
to make it itself. Without FOLDER, it is ~/filebridge/NAME, and NAME is that of the folder at the server or of
the connection.

Nothing is downloaded before a program reads it. So a program that goes through your whole home folder,
such as a backup, also reads everything at the server. Leave the folder out there by its name:
  rsync -a --exclude=/filebridge ~/ BACKUP/
  tar --exclude=./filebridge -C ~ -cf BACKUP.tar .
"rsync -x" and "tar --one-file-system" are not enough. A backup that runs as root cannot even look at the
folder while it is mounted, and one of your own cannot look into it while it is not. Both report an error then.

If the server does not answer, programs get an error after about 30 seconds, and the folder works again
as soon as the server does.

What a program saves is safe on this computer as soon as the program has closed the file, and it is sent a
moment later. If the server is away, it waits: "filebridge unsent" lists what is not there yet. The files for
an encrypted connection wait there without encryption. The version before it goes to the trash of the
connection, and so does what programs delete. If somebody else has changed the file meanwhile, both are kept,
and yours gets another name. A program that is killed while it saves leaves its file in that list, and not at
the server. At most 10 GiB can wait, and 1 GiB of the disk of this computer stays free: after that, programs
hear that no space is left on the device. Where filebridge cannot keep the old version of a file, such as in
object stores, programs can only read. --write=false ends that programs can save. On a Mac, tags and other
attributes of a file stay on this computer, and are gone when you remove the folder from the list.

Programs see a symbolic link at the server as what it leads to, but they cannot delete what is behind a link to
a folder. WebDAV and a few other servers do not say what is a link. Look for links there before you let a
program delete a large folder.

While nothing is mounted, your programs cannot look into a folder that filebridge has made, so one that mirrors
it does not delete its copies. A folder that was there before is only empty then. Before a program mirrors
such a one, let it check: mountpoint -q FOLDER
On a Mac, programs do not always say it when filebridge was killed or stopped while they had a file open in the
folder. Save such a file once more after that. The version before is still at the server.

A Mac shows the folder below the server again when the engine was killed. So filebridge takes no folder there
that was there before. To check all the same: mount | grep -qF " on FOLDER (" with the full path

With --at-start, the folder is there whenever the engine starts. --at-start=false ends that. With both, the
command also mounts it now.

The command asks the server once whether it lets you in and has the folder. If it does not let you in, the
exit code is 1, but the folder is there all the same. If it does not have the folder, nothing is made.`,
	mountExample: `  filebridge mount c_abcdefghijkl:
  filebridge mount c_abcdefghijkl:documents --write
  filebridge mount c_abcdefghijkl:photos/2026 ~/pictures-of-the-nas --at-start`,
	remove: `Remove a folder from the list, after "filebridge unmount". The files at the server and the connection
are not touched. If the engine has made the folder on this computer, it is deleted. It is empty.`,
	unmount: `Take away a folder that shows a connection. The files at the server are not touched. The folder stays in
the list, and "filebridge mount" with the same connection brings it back.

If programs use the folder, they are named, nothing happens, and the exit code is 1. A terminal counts too,
as long as it is in the folder. With --force, it is unmounted at once, and a program keeps the files that it
has open until it closes them. On a Mac, it gets errors for them.

Until the next mount, your programs cannot look into a folder that filebridge has made, and one that was there
before is empty.`,
}

var drivesHelp = volumeHelp{
	mount: `Show a connection, or a folder of it, as a drive of this computer. Every program can then open and search
the files as if they were here. With --write, they can also save, rename and delete them.

Windows needs WinFsp for that, a free driver. An administrator has to install it once, from https://winfsp.dev.
filebridge never does that by itself. It finds WinFsp without a new start.

DRIVE is a letter that nothing has yet, such as S:. Without it, the drive gets the last free letter: Z:, or the
one before it. It keeps this letter, also when the engine starts again. If something else has the letter by then,
filebridge says so and shows nothing there. A folder in the place of a letter is refused: it would go away
together with the engine, and a program that mirrors the folder above it would delete its copies.

A program that was started as an administrator does not see the drive. It finds the same files at
\\filebridge\NAME, with the name of the drive in "filebridge mounts".

Nothing is downloaded before a program reads it. So a backup or a search that goes through all drives also reads
everything at the server. Leave the drive out there. It counts as a drive of the network, and many programs leave
those out by themselves.

The drive is only there while the engine runs. Without it, programs hear that there is no such path, so one that
mirrors the drive deletes nothing. But a stick or a disk can get the letter meanwhile, so let such a program use
\\filebridge\NAME, which no disk ever gets. If the server does not answer, programs get an error after about 30
seconds, and the drive works again as soon as the server does.

What a program saves is safe on this computer as soon as the program has closed the file, and it is sent a
moment later. If the server is away, it waits: "filebridge unsent" lists what is not there yet. The files for
an encrypted connection wait there without encryption. The version before it goes to the trash of the
connection, and so does what programs delete. If somebody else has changed the file meanwhile, both are kept,
and yours gets another name. A program that is killed while it saves leaves its file in that list, and not at
the server. At most 10 GiB can wait, and 1 GiB of the disk of this computer stays free: after that, programs
hear that the disk is full. Where filebridge cannot keep the old version of a file, such as in object stores,
programs can only read. --write=false ends that programs can save.

Windows does not let a program hear it if filebridge was killed while the program had a file open there, and
only closes it after that. Save such a file once more. The version before is still at the server.

Programs see a symbolic link at the server as what it leads to, but they cannot delete what is behind a link to
a folder. WebDAV and a few other servers do not say what is a link. Look for links there before you let a
program delete a large folder.

For Windows, names that differ only in case are one. If a folder at the server has both a.txt and A.TXT, one of
them is shown as "a (2).txt". A character that Windows cannot have in a name is shown as one that looks like it.

With --at-start, the drive is there whenever the engine starts. --at-start=false ends that. With both, the
command also mounts it now.

The command asks the server once whether it lets you in and has the folder. If it does not let you in, the
exit code is 1, but the drive is there all the same. If it does not have the folder, nothing is made.

The drives come from WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos,
https://github.com/winfsp/winfsp`,
	mountExample: `  filebridge mount c_abcdefghijkl:
  filebridge mount c_abcdefghijkl:documents S: --write
  filebridge mount c_abcdefghijkl:photos/2026 P: --at-start`,
	remove: `Remove a drive from the list, after "filebridge unmount". The files at the server and the connection are not
touched.`,
	unmount: `Take away a drive that shows a connection. The files at the server are not touched. The drive stays in the
list with its letter, and "filebridge mount" with the same connection brings it back.

If programs use the drive, they are named, nothing happens, and the exit code is 1. A terminal counts too, as
long as it is on the drive, and so does a window of the Explorer that shows it. With --force, it is unmounted
after two seconds at most, in which programs can end what they are saving. After that, they get errors for the
files that they have open.`,
}
