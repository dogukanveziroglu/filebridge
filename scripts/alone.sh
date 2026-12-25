#!/bin/sh
# Runs a command on Linux with its own network, list of processes and disk in memory, without root:
#
#	go test -exec "$PWD/scripts/alone.sh" ./internal/rcl/...
#
# Whatever ends the command, also a time limit or a crash, takes all of that with it: no program that it has
# started goes on, and no file of it stays. And tests that run at the same time do not take each other's
# ports. One run of internal/rcl leaves 18,000 connections that wait for a minute, of the 28,000 that one
# network can have.
#
# The disk stands in front of /mnt, but only for the command. What is really there is out of its reach.
exec unshare --user --map-current-user --keep-caps --net --mount-proc --pid --fork --kill-child sh -c '
	ip link set lo up &&
	mount -t tmpfs -o size=8g,mode=1777 tmpfs /mnt &&
	TMPDIR=/mnt GOTMPDIR=/mnt setpriv --inh-caps=-all --ambient-caps=-all "$@"
	exit $? # The shell has to stay, because it collects the programs that nobody waits for.
' sh "$@"
