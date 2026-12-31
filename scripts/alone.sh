#!/bin/sh
# Runs a command on Linux with its own network, list of processes and disk in memory, without root:
#
#	go test -exec "$PWD/scripts/alone.sh" ./internal/rcl/...
#
# Whatever ends the command, also a time limit or a crash, takes all of that with it: no program that it
# has started goes on, and none of its temporary files stays. And tests that run at the same time do not
# take each other's ports. Each connection keeps one for a minute after its end, and a fast run of internal/rcl
# has used up the 28,000 that a network has by itself. So this one gets more.
#
# Nothing leads out of that network. What the tests build with Go has to be downloaded before, see download
# in test.sh.
#
# Nothing leads into the session of the user either: not to the vault with the passwords, not to the SSH agent,
# and not to the screen. The sockets of all of them are in one folder, which is empty here. Neither does anything
# lead to the system bus: an engine with a volume would hold up the sleep of this computer.
#
# And nothing changes what is on the disks of this computer or on those that it has mounted from others, whatever a test gets
# by mistake: a test has once given "/" to a function that encrypts all files of a folder where they are. All of that can only
# be read, but for the folders for temporary files and caches, the modules of Go and this working copy. ALONE_WRITES can
# name more folders, with a colon between them.

# An empty folder for all runs of this user, in which only the command sees its disk. The path is short, because
# sockets are below it. If it belonged to somebody else, they could put another folder in its place while the
# tests build and run programs there.
disk=/tmp/fb-$(id -u)
mkdir -p -m 700 "$disk"
if [ -L "$disk" ] || [ ! -d "$disk" ] || [ ! -O "$disk" ]; then
	echo "$0: $disk is no folder of this user" >&2
	exit 1
fi
# If somebody removes this folder, all tests that run at that moment lose their disks, although each of them has it in a world of its own.
# With something in it, rmdir leaves it alone, and so does what tidies up /tmp, as long as that is new.
touch "$disk/in-use"
session=/run/user/$(id -u)
writes=/tmp:/dev/shm:$HOME/.cache:${GOMODCACHE:-${GOPATH:-$HOME/go}/pkg/mod}:$(cd "$(dirname "$0")/.." && pwd)${ALONE_WRITES:+:$ALONE_WRITES}
umask 022 # as in the CI, so that tests which depend on it do not fail only there
exec unshare --user --map-current-user --keep-caps --net --mount-proc --pid --fork --kill-child sh -c '
	disk=$1 session=$2 writes=$3
	shift 3
	while read -r _ _ _ _ at rest; do
		case $rest in *" - autofs "* | *" - proc "* | *" - fusectl "*) continue ;; esac # tests of mounts end a dead one with the last of them
		at=$(printf %b "$at")
		mount -o remount,bind,ro "$at" 2>/dev/null || [ ! -w "$at" ] || echo "alone.sh: $at can still be written" >&2
	done </proc/self/mountinfo
	IFS=:
	for folder in $writes; do
		[ ! -d "$folder" ] || { mount --rbind "$folder" "$folder" && mount -o remount,bind,rw "$folder"; } || exit 1
	done
	unset IFS
	ip link set lo up &&
	echo 15000 65535 >/proc/sys/net/ipv4/ip_local_port_range &&
	mount -t tmpfs -o size=8g,mode=1777 tmpfs "$disk" &&
	{ [ ! -d "$session" ] || mount -t tmpfs -o mode=700 tmpfs "$session"; } &&
	unset DISPLAY WAYLAND_DISPLAY SSH_AUTH_SOCK XDG_RUNTIME_DIR &&
	DBUS_SESSION_BUS_ADDRESS=disabled: DBUS_SYSTEM_BUS_ADDRESS=disabled: TMPDIR=$disk GOTMPDIR=$disk setpriv --inh-caps=-all --ambient-caps=-all "$@"
	exit $? # The shell has to stay, because it collects the programs that nobody waits for.
' sh "$disk" "$session" "$writes" "$@"
