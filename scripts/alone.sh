#!/bin/sh
# Runs a command on Linux with its own network, list of processes and disk in memory, without root:
#
#	go test -exec "$PWD/scripts/alone.sh" ./internal/rcl/...
#
# Whatever ends the command, also a time limit or a crash, takes all of that with it: no program that it
# has started goes on, and none of its temporary files stays. And tests that run at the same time do not
# take each other's ports. One run of internal/rcl leaves 18,000 connections that wait for a minute, of the
# 28,000 that one network can have.
#
# Nothing leads out of that network. What the tests build with Go has to be downloaded before, see download
# in test.sh.

# An empty folder for all runs of this user, in which only the command sees its disk. The path is short, because
# sockets are below it. If it belonged to somebody else, they could put another folder in its place while the
# tests build and run programs there.
disk=/tmp/fb-$(id -u)
mkdir -p -m 700 "$disk"
if [ -L "$disk" ] || [ ! -d "$disk" ] || [ ! -O "$disk" ]; then
	echo "$0: $disk is no folder of this user" >&2
	exit 1
fi
umask 022 # as in the CI, so that tests which depend on it do not fail only there
exec unshare --user --map-current-user --keep-caps --net --mount-proc --pid --fork --kill-child sh -c '
	disk=$1
	shift
	ip link set lo up &&
	mount -t tmpfs -o size=8g,mode=1777 tmpfs "$disk" &&
	TMPDIR=$disk GOTMPDIR=$disk setpriv --inh-caps=-all --ambient-caps=-all "$@"
	exit $? # The shell has to stay, because it collects the programs that nobody waits for.
' sh "$disk" "$@"
