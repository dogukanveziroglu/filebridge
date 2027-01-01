#!/bin/sh
# DEB calls this with "remove", and with other words for an update, RPM with the number of versions that are left.
case "$1" in
remove | 0)
	( # what cannot be printed is no reason to stop a removal in the middle
		echo "filebridge was removed. What belongs to the users of this computer is still there, in the home folder"
		echo "of each: the connections in .config/filebridge, transfers and what was not sent to a server yet in"
		echo ".local/state/filebridge, and the key in the keyring. An engine that runs goes on until its user signs"
		echo "out. Each user ends it, and what starts it at the sign-in, like this:"
		echo "  systemctl --user disable --now filebridge; systemctl --user stop 'filebridge*'"
	) || true
	;;
esac
