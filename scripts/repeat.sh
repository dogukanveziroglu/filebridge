#!/usr/bin/env bash
# Repeats tests for some minutes, to find those that fail by chance:
#
#	scripts/repeat.sh 20 ./internal/tray ./internal/edits
#	RUN='^TestHalf' scripts/repeat.sh 5 ./internal/queue
#
# In each round, the tests of a package come in another order, and on one, two or four processors. At the end there is a list of those that have failed, with how
# often, and what each one has said the first time. Tests that need twenty seconds and more by the list in test.sh are left out, unless RUN has something.
# MOUNTS=1 is for tests that mount something on Linux, and RACE= switches the race detector off. The CI does this for whole groups of packages:
#
#	gh workflow run ci.yml --ref BRANCH -f repeat=35
#
# and for those that you name, on all three systems, which is the fastest way to hear whether something new works there:
#
#	gh workflow run ci.yml --ref BRANCH -f repeat=5 -f packages="./internal/spool ./internal/state"
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
[ $# -ge 2 ] || { echo "use: scripts/repeat.sh MINUTES PACKAGE..." >&2 && exit 2; }
minutes=$1
shift
LOGS=${LOGS:-$(mktemp -d)}
mkdir -p "$LOGS" && LOGS=$(cd "$LOGS" && pwd) || exit 1
export FILEBRIDGE_TRAY=off # as in test.sh

exe=
case $(uname) in MINGW* | MSYS*) exe=.exe ;; esac
wrapper=(env)
if [ "$(uname)" = Linux ] && [ -z "${GITHUB_ACTIONS:-}" ]; then
	wrapper=("$PWD/scripts/alone.sh")
elif [ -n "${TEST_TMPDIR:-}" ]; then
	wrapper=(env "TMPDIR=$TEST_TMPDIR" "GOTMPDIR=$TEST_TMPDIR")
fi
[ -z "${MOUNTS:-}" ] || wrapper+=(unshare -Urm)

# long prints what the list in test.sh calls long in a folder, as a pattern.
long() { # FOLDER
	sed -n "/^seconds='/,/^'/p" scripts/test.sh | awk -v folder="$1:" '
		{ for (i = 1; i <= NF; i++) if ($i ~ /:$/) isHere = $i == folder; else if (isHere && $i ~ /^Test/ && $(i + 1) >= 20) all = all "|" $i }
		END { print "^(" substr(all, 2) ")$" }'
}

folders=() name=
for folder in $(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' "$@"); do
	folder=${folder//\\//} # as Git Bash wants it
	folders+=("$folder")
	go test -c ${RACE--race} -o "$LOGS/$(basename "$folder")-${#folders[@]}.test$exe" "$folder" || exit 1
done
[ ${#folders[@]} -gt 0 ] || { echo "there are no tests in $*" >&2 && exit 2; }

end=$((SECONDS + 60 * minutes)) round=0
while [ $SECONDS -lt $end ]; do
	round=$((round + 1)) number=0
	for folder in "${folders[@]}"; do
		number=$((number + 1)) left=$((end - SECONDS)) place=()
		[ $left -gt 0 ] || break
		name=$(basename "$folder")-$number skip='^$'
		# The disk of the system is slow on a Windows at GitHub, and the queue waits for it all the time. On the other one, everybody may rename and delete.
		if [ -n "${FAST_TMPDIR:-}" ] && [[ $folder == */internal/queue ]]; then place=("TEMP=$FAST_TMPDIR" "TMP=$FAST_TMPDIR"); fi
		[ -n "${RUN:-}" ] || skip=$(long "internal/${folder##*/internal/}")
		(cd "$folder" && GOMAXPROCS=$((round % 3 ? round % 3 : 4)) "${wrapper[@]}" ${place[@]+"${place[@]}"} "$LOGS/$name.test$exe" -test.v -test.shuffle=on -test.run "${RUN:-.}" -test.skip "$skip" \
			-test.timeout "$((left + 30))s") >"$LOGS/$name.$round.out" 2>&1
	done
done

awk '
	/^ *--- (PASS|FAIL): / { runs[$3]++; if ($2 == "FAIL:") { failed[$3]++; if (!($3 in first)) first[$3] = FILENAME } }
	END { for (test in failed) print failed[test], runs[test], test, first[test] }' "$LOGS"/*.[0-9]*.out | sort -k1,1nr -k3,3 >"$LOGS/failed"
echo "$round rounds of ${#folders[@]} packages in $minutes minutes, $(wc -l <"$LOGS/failed" | tr -d ' ') tests have failed"
while read -r times runs test file; do
	echo
	echo "$times of $runs: $test ($(basename "$file"), $(grep -m1 -o 'test.shuffle [0-9]*' "$file"))"
	awk -v test="$test" '
		/^=== (RUN|NAME|CONT|PAUSE) / { now = $3; next }
		/^ *--- (PASS|FAIL|SKIP): / { next }
		now == test && ++n <= 40' "$file"
done <"$LOGS/failed"
[ ! -s "$LOGS/failed" ]
