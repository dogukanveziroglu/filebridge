#!/usr/bin/env bash
# The tests of the engine, in parts:
#
#	scripts/test.sh               all of them at the same time, for a computer with many cores
#	scripts/test.sh queue rcl     only these; in the CI, every part has a computer of its own
#
# RACE= switches the race detector off, which makes SQLite many times slower. The logs go to $LOGS.
#
# On Linux, each part has a network and a disk in memory of its own and leaves nothing behind, see
# scripts/alone.sh. Where that is not possible, and in the CI, the files of the tests go to
# $TEST_TMPDIR. It should be in memory and have a short path: every copied file waits several times
# until it is on the disk, and sockets are below it.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
RACE=${RACE--race}
LOGS=${LOGS:-$(mktemp -d)}
mkdir -p "$LOGS" && LOGS=$(cd "$LOGS" && pwd) || exit 1

linux() { [ "$(uname)" = Linux ]; }

# download gets all modules that the tests need when they call Go themselves: they look at the program for every
# system, and build all of rclone.
download() {
	local rclone
	go mod download && rclone=$(go list -m -f '{{.Dir}}' github.com/rclone/rclone) &&
		(cd "$rclone" && go list -buildvcs=false -deps . >/dev/null)
}

wrapper=
if linux && [ -z "${GITHUB_ACTIONS:-}" ] && scripts/alone.sh true 2>/dev/null; then
	wrapper=$PWD/scripts/alone.sh
	download || exit 1
elif [ -n "${TEST_TMPDIR:-}" ]; then
	# Only for the tests. What Go builds is too large for it.
	wrapper=$LOGS/with-tmpdir
	printf '#!/bin/sh\nTMPDIR="%s" GOTMPDIR="%s" exec "$@"\n' "$TEST_TMPDIR" "$TEST_TMPDIR" >"$wrapper"
	chmod +x "$wrapper"
fi

names=() pids=() needed=()
start() { # NAME COMMAND...
	local name=$1
	shift
	"$@" >"$LOGS/$name.out" 2>&1 &
	names+=("$name")
	pids+=($!)
}

# need names a test that must have run. A test that is skipped passes, and so does one whose parts
# are all skipped. On other computers than those of the CI, some of them are skipped for a reason.
need() { # NAME TEST...
	local name=$1 test
	shift
	for test; do needed+=("$name $test"); done
}

# -count=1 because Go does not notice when a test that runs other programs has to run again.
packages() { go test $RACE -count=1 -timeout 25m -v ${wrapper:+-exec "$wrapper"} "$@"; }

queue_tests() { # PATTERN SKIPPED
	cd internal/queue && $wrapper "$LOGS/queue.test" -test.v -test.count=1 -test.timeout=25m "-test.run=$1" "-test.skip=$2"
}

# The tests of the queue do not run side by side by themselves, so several processes share them.
queue() { # NUMBER...
	local number
	go test -c $RACE -o "$LOGS/queue.test" ./internal/queue || exit 1
	for number; do
		case $number in
		1) start queue-1 queue_tests '^TestRealBackend$' '^$' ;;
		2) start queue-2 queue_tests '^Test[A-L]' '^$' ;;
		3) start queue-3 queue_tests '^Test[M-R]' '^TestRealBackend$' ;;
		4) start queue-4 queue_tests '^TestS' '^$' ;;
		5) start queue-5 queue_tests '^Test[^A-S]' '^$' ;;
		esac
	done
}

state() { start state packages ./internal/state; }

programs() {
	start programs packages ./internal/acceptance ./cmd/filebridge
	if linux; then
		need programs TestUnmountedDisk TestNoSpaceOnTheDisk TestCopyWaitsForTheVault TestFirstStartOnADesktop TestVaultThatDoesNotAnswer \
			TestFolderWithAMountedDiskStays TestMoveToADiskThatIsNotMounted
	fi
}

rcl() {
	start rcl packages ./internal/rcl/...
	if linux; then
		need rcl TestNoServerIsNoSuccess TestMoveOnSMB TestMoveRefusedByOpenSSH TestLookAtLinksOnSMB TestMoveWithDisks \
			TestMoveWithADiskThatHasAnotherPath TestEraseLeavesDisksAlone TestEraseWithoutStatx TestEraseWhereNobodyKnowsTheDisks \
			TestEraseBelowADisk TestEraseWithDisks TestEraseWithADiskThatHasAnotherPath TestEraseWhileDisksAreMounted \
			TestEraseWhenADiskComesAlong TestEraseOnAFullDisk TestEraseOnSMB TestEraseWithADiskOnSMB \
			TestEraseOnAFullDiskOverSMB TestEraseWithDisksOnWebDAV TestEraseOnRealApache \
			TestEraseOnFTP/real_vsftpd TestEraseOnFTP/real_proftpd
	fi
}

# others is everything that is in no other part, so a new package cannot be forgotten. That
# includes the licence list (internal/licences).
others() {
	local all
	all=$(go list ./... | grep -v -E '/(internal/(queue|state|acceptance|rcl)|cmd/filebridge)(/|$)') || exit 1
	start others packages $all
	if linux; then
		need others TestGnomeKeyring TestUnlock TestPlacesInTheWorldOfAnotherProgram TestPlacesThatAreMountedTwice
	elif [ -n "${FILEBRIDGE_TEST_KEYCHAIN:-}" ]; then
		need others TestKeychain
		# The program is built without cgo, the race detector needs it, and the calls into the
		# system take another way with each.
		RACE='' CGO_ENABLED=0 start vault packages ./internal/vault
		need vault TestKeychain
	fi
}

[ $# -gt 0 ] || set -- queue state programs rcl others
for part; do
	case $part in
	queue) queue 1 2 3 4 5 ;;
	queue-[1-5]) queue "${part#queue-}" ;;
	state | programs | rcl | others) $part ;;
	*) echo "there is no part $part" >&2 && exit 2 ;;
	esac
done

failed=0
for i in "${!pids[@]}"; do
	name=${names[$i]}
	if wait "${pids[$i]}"; then
		echo "ok    $name"
	else
		failed=1
		echo "FAIL  $name, see $LOGS/$name.out"
		# Some of the names in the tests are not UTF-8, and on macOS cut would stop there.
		LC_ALL=C grep -aE '^(FAIL|panic:|--- FAIL)|^ +--- FAIL|_test\.go:[0-9]+:|WARNING: DATA RACE' "$LOGS/$name.out" | LC_ALL=C cut -c1-400
	fi
done
if [ "${CI:-}" = true ]; then
	for entry in "${needed[@]+"${needed[@]}"}"; do
		log=$LOGS/${entry% *}.out test=${entry#* }
		if ! grep -q "^ *--- PASS: $test " "$log" || grep -qE -e "--- SKIP: $test[/ ]" "$log"; then
			failed=1
			echo "FAIL  $test did not run or was skipped, at least in part"
		fi
	done
fi
echo "after $SECONDS seconds"
exit $failed
