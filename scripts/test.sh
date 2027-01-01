#!/usr/bin/env bash
# The tests of the engine, in parts:
#
#	scripts/test.sh               all of them at the same time, for a computer with many cores
#	scripts/test.sh queue rcl     only these; in the CI, every part has a computer of its own
#	scripts/test.sh queue-2-of-6  the share of the second one of six computers; "programs" and "rcl-files" have shares too
#
# RACE= switches the race detector off, which makes SQLite many times slower. The logs go to $LOGS.
#
# On Linux, each part has a network and a disk in memory of its own and leaves no program and no temporary
# file behind, see scripts/alone.sh. Where that is not possible, and in the CI, the files of the tests go
# to $TEST_TMPDIR. It should be in memory and have a short path: every copied file waits several times
# until it is on the disk, and sockets are below it.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
RACE=${RACE--race}
LOGS=${LOGS:-$(mktemp -d)}
mkdir -p "$LOGS" && LOGS=$(cd "$LOGS" && pwd) || exit 1

export FILEBRIDGE_TRAY=off # no engine of a test brings an icon to the desktop of whoever runs it

linux() { [ "$(uname)" = Linux ]; }
windows() { [[ $(uname) == MINGW* || $(uname) == MSYS* ]]; } # in Git Bash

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

# -count=1 because Go does not notice when a test that runs other programs has to run again. world is for the build too, see mounts.
packages() { ${world:-} go test $RACE -count=1 -timeout 40m -v ${wrapper:+-exec "$wrapper"} "$@"; }

# How long the longest tests need, in seconds: those of the queue at GitHub with -race, beside three others. All
# others count as one or two. This only decides who gets which test: if it is wrong, one computer is done later than the others.
seconds='
internal/queue:
TestPartCrashAtEveryPoint 896 TestUnmountAtEveryPoint 876 TestMoveAwayCrashAtEveryPoint 727
TestReplaceWithoutTheDisk 643 TestStoreCrashAtEveryPoint 620 TestEraseBesideAFileThatIsGoneAtEveryPoint 572
TestReplaceCrashAtEveryPoint 530 TestCrashAtEveryPoint 500 TestDoubtModel 480 TestPartModel 476
TestSendModelThroughLenses 463 TestSendModel 450 TestRealBackend 445 TestMoveCrashAtEveryPoint 410
TestDoubtModelThroughLenses 390 TestMoveModel 365 TestVaultModel 332 TestVolumeModelEncrypted 320
TestServerAtWorkHoldsUpNobody 300 TestVolumeModelCombined 293 TestMoveModelThroughLenses 287
TestVolumeReplacesNothingThatPeopleHaveBrought 274 TestEraseCancelAtEveryPoint 265 TestVolumeModel 265
TestDeleteManyFiles 230 TestVolumesAtRandom 229 TestModel 215 TestStoreModel 205 TestVolumesSwapWhatIsKnown 198
TestGiveUpAtEveryPoint 196 TestWhatWaitsHoldsUpNobody 196 TestReplaceModel 180 TestStoreCancelAtEveryPoint 170
TestModelWithPauses 145 TestManyDoubts 139 TestStopAtEveryPointOfTheSecondHalf 137 TestOriginalsModelThroughLenses 127
TestCopyWithoutItsNameIsLost 122 TestSameCopySeveralTimes 121 TestPartInAStore 115 TestVolumeTogether 115
TestLostAnswer 104 TestTwoDeletesWithoutAnAnswer 103 TestEraseLostAnswerAtEveryPoint 97 TestEraseCrashAtEveryPoint 95
TestOriginalsModel 90 TestEditModel 90 TestInTheWay 64 TestVisitModel 64 TestManyFilesOfOneFolder 59 TestManySaves 59
TestMoveAwayInTheWay 56 TestEraseVeryMany 50 TestNoConnectionLeftBesideALens 45 TestPauseAndCancelMoves 45
TestSendCrash 42 TestManyInTheWay 36 TestMoveWithoutTheDatabase 36 TestProgramCrash 36 TestPartWithoutItsDisk 34
TestPauseWithPrograms 32 TestReasonBetweenTwoTries 31 TestDamagedList 28 TestUnmountBeforeTheRename 28

internal/acceptance:
TestUploadsBreakOffOnGuardedServers 40 TestRoundTripOnGuardedServers 21 TestServersWithFewConnections 16
TestKilledWhileFilesAreReplaced 400 TestDeleteForGoodWhatNeverGotThere 160 TestAnswerAboutAReplacedFileIsLost 180
TestKilledBetweenTheTwoRenames 75 TestFileIsSavedAllTheTime 60 TestKilledDuringAnErase 55 TestKilledWhileOldVersionsComeBack 50
TestKilledDuringAMove 620 TestKilledDuringACopy 380 TestPutBackAfterACancelledRestore 180 TestAnswerToARenameIsLost 180
TestPutBackLater 160 TestMoveRenameDeleteAndPutBack 150 TestCopyInAllDirections 150 TestCutConnectionDuringACopy 110
TestNoSpaceOnTheDisk 75 TestMoveToADiskThatIsNotMounted 60 TestTransfersInEachOthersWay 55 TestNoSpaceOnTheServer 50
TestCorruptedUploads 50 TestTransfersAfterARestart 40
TestMoveBetweenConnections 90 TestMovesBetweenConnectionsInTheWay 50 TestExitCodesOfMovesBetweenConnections 30
TestWrittenIntoAnOriginalInTheTrash 30 TestOriginalsThatChangeMeanwhileStay 30 TestCopyIsGoneBeforeItsOriginal 20
TestMoveOfAFolderWithATrash 20 TestMoveToANameThatIsTakenElsewhere 20
TestAnswerAboutAnOriginalIsLost 218 TestSourceIsEditedDuringAMove 140 TestKilledDuringAMoveToAnotherConnection 111
TestAllTroubleAtOnceDuringAMove 105 TestConnectionBreaksAtTheSameRequest 83 TestFrozenTargetWhileTheOriginalsGo 66
TestNoSpaceAtTheTargetOfAMove 38 TestCutConnectionsDuringAMoveBetweenServers 30
TestTroubleInAnObjectStore 1200 TestSilentObjectStore 500 TestKilledInAnObjectStore 350 TestCancelledInAnObjectStore 110
TestKilledOnRealServers 250 TestObjectStoreOnRealServers 60 TestLockedFilesOnRealServers 5 TestRealObjectStoresAndAnotherConnection 10
TestKilledInAnEncryptedFolder 120 TestEncryptedFolder 25 TestSettingsOfRcloneWithEverythingInThem 10
TestFindThroughAnOutage 45 TestFindWithManyRequests 20 TestFindVeryMany 10
TestDropWithAFailure 40 TestKilledDuringADrop 20
TestEditKilled 60 TestEditAnswerCommand 40 TestEditCommandBesideAWindow 30 TestEditOverSFTP 30 TestEditAtATerminal 15 TestEditWithManySaves 20 TestEditWhilePeopleMoveTheFile 15
TestManyFilesInAnObjectStore 90 TestObjectStoreIsAway 60 TestPauseAndCancelInAnObjectStore 50 TestCancelledDuringTheTryOut 20

internal/rcl/transfer:
TestRelocateWhileTheSignInEnds 200 TestRelocateInTrouble 130 TestUploadWritesOnlyIntoItsFile 85 TestReplaceWithOthers 50
TestEraseWaitsBehindAnError 50 TestReplaceThatCannotReadTheName 35 TestReplaceFromEveryState 35 TestEraseWaitsForASlowAnswerOnSMB 30
TestCommitWhileTheServerIsAway 30 TestEraseLosesTheConnection 30 TestUploadToDiskWritesOnlyIntoItsFile 30 TestEraseOnFTPWithDisks 25
TestReplaceWithAFault 25 TestTryOutLeavesNothingAfterAFault 25 TestReplaceWhenTheDiskComesBack 25
TestEraseOnFTPTellsOfLinksThatCannotBeOpened 25 TestEraseOnFTPWithAClosedFolderOnTheWay 25 TestReadBackOfPartsWhileTheServerIsAway 25
TestEraseOnFTPFollowsNoLinkToTheTrash 20 TestTidyOnFTPGoesOn 20 TestEraseOnFTPWhileTheTrashBecomesALink 20 TestReplaceOnASlowServer 20
'

# share prints the tests of a folder that are for one of several computers, the longest first. Each test goes to
# the computer that has the least to do so far. So every one goes somewhere, also if nobody has named it here. The
# programs with volumes are in the part "mounts", and those that compare folders in the part "jobs".
share() { # FOLDER NUMBER OF
	local files others='TestMain'
	[ "$1" != internal/acceptance ] || others='TestMain|TestVolume.*|TestJobs.*'
	files=$(go list -f '{{join .TestGoFiles " "}} {{join .XTestGoFiles " "}}' "./$1") || return 1
	(cd "$1" && grep -hoE '^func Test([^a-z(][^(]*)?[(]' $files) | cut -c6- | tr -d '(' | grep -vxE "$others" |
		SECONDS_OF=$seconds awk -v folder="$1:" '
			BEGIN {
				n = split(ENVIRON["SECONDS_OF"], word)
				for (i = 1; i <= n; i++) if (word[i] ~ /:$/) isHere = word[i] == folder; else if (isHere) { known[word[i]] = word[i + 1]; i++ }
			}
			{ print ($1 in known ? known[$1] : 1.5), $1 }' | sort -k1,1nr -k2,2 |
		awk -v number="$2" -v of="$3" -v elsewhere="$LOGS/elsewhere" '
			{ least = 1; for (i = 2; i <= of; i++) if (sum[i] < sum[least]) least = i
			  sum[least] += $1; if (least == number) print $2; else print $2 >>elsewhere }'
}

# somewhere fails if the workflow has a part on no computer with this system. Nobody would miss its tests.
somewhere() { # PART
	local system=macos-latest race=
	if linux; then system=ubuntu-latest race='race: -race'; elif windows; then system=windows-latest; fi
	grep -qE "^ *- [{] os: $system, parts: [^,}]*$1[ ,].*$race" .github/workflows/ci.yml || { echo "no computer has $1" >&2 && exit 2; }
}

all_shares() { # NAME NUMBER OF
	local number
	[ "$2" -le "$3" ] || { echo "there is no $1-$2-of-$3" >&2 && exit 2; }
	for number in $(seq "$3"); do somewhere "$1-$number-of-$3"; done
}

# The tests of the queue do not run side by side by themselves. So each one is a process of its own, and as many
# run at the same time as there are processors. On Windows a process needs a second or more to start, so eight of them
# share the tests there. The log says which ones took longest, for the list above.
queue_tests() { # NUMBER OF
	local results=$LOGS/queue-$1-of-$2 tests result=0 groups='{ print $1, $1 }'
	if windows; then groups='{ all[NR % 8] = all[NR % 8] "|" $1 } END { for (i in all) print "group-" i, substr(all[i], 2) }'; fi
	tests=$(share internal/queue "$1" "$2") && mkdir -p "$results" && cd internal/queue || return 1
	echo "$tests" | awk "$groups" | xargs -P "$(nproc 2>/dev/null || getconf _NPROCESSORS_ONLN)" -n 2 sh -c \
		'begun=$(date +%s); $1 "$2" -test.v -test.count=1 -test.timeout=25m "-test.run=^($5)\$" >"$3/$4.out" 2>&1; result=$?
		echo "$4 $(($(date +%s) - begun))" >>"$3/seconds"; exit $result' \
		sh "$wrapper" "$LOGS/queue.test" "$results" || result=1
	cat "$results"/*.out
	return $result
}

queue() { # NUMBER OF
	# Windows wants the .exe, and leaves it out when it looks for the program.
	go test -c $RACE -o "$LOGS/queue.test$(if windows; then echo .exe; fi)" ./internal/queue || exit 1
	start "queue-$1-of-$2" queue_tests "$1" "$2"
}

state() { start state packages ./internal/state; }

tests_of() { # FOLDER NUMBER OF
	local tests
	tests=$(share "$1" "$2" "$3") && packages -run "^($(echo $tests | tr ' ' '|'))\$" "./$1"
}

programs() { # NUMBER OF
	start "programs-$1-of-$2" tests_of internal/acceptance "$1" "$2"
	[ "$1" != "$2" ] || start commands packages ./cmd/filebridge
	need programs TestCertificatesThatTheSystemChecks TestOnlyTheSystemSaysWhoIsTrusted # and on Windows in the part drives
	if linux; then
		need programs TestServerBehindABastion TestBastionThatLeadsSomewhereElse TestServerBehindTwoOthers \
			TestServerOnTheWayWithATransferOfItsOwn TestKilledServerOnTheWay TestFrozenServerOnTheWay TestKilledServerOnTheWayDuringARename \
			TestLinksAreNotReplacedOnRealServers TestLinksAreDeletedAsLinksOnRealServers \
			TestRoundTripOnGuardedServers TestUploadsBreakOffOnGuardedServers TestGuardsOfRealServers TestOwnCertificatesOfRealServers TestOwnCertificateOfMinIO \
			TestServersWithFewConnections TestListAfterARestartOfTheServer \
			TestUnmountedDisk TestNoSpaceOnTheDisk TestCopyWaitsForTheVault TestFirstStartOnADesktop TestVaultThatDoesNotAnswer \
			TestFolderWithAMountedDiskStays TestMoveToADiskThatIsNotMounted TestDiskInTheTrashStays TestDiskThatWasInTheTrash \
			TestDiskThatIsMountedMeanwhile TestTrashOnADiskThatIsNotMounted TestTrashOnADiskThatCannotBeWritten \
			TestPartThatCannotBeDeletedOnThisComputer TestPartThatCannotBeDeleted TestAccessListOfAReplacedFile \
			TestMoveBetweenConnections TestNothingIsCopiedOfWhatCannotGo TestCopyIsGoneBeforeItsOriginal TestExitCodesOfMovesBetweenConnections \
			TestEmptyTheTrashOfOneMove TestWrittenIntoAnOriginalInTheTrash TestMovesBetweenConnectionsInTheWay \
			TestOriginalsThatChangeMeanwhileStay TestMoveBetweenTwoWaysToOneFolder TestLinksOnAServerGoWithoutWhatTheyLeadTo \
			TestMoveBetweenConnectionsWithAMountedDisk TestQuestionBeforeManyCopiesInAnObjectStore TestQuestionWithoutASizeInAnObjectStore \
			TestMoveFromRealServers TestMoveToRealServers TestFindAndSizeOnRealServers TestDropsOnAFullDisk TestEditOnRealServers TestEditAtATerminal \
			TestEncryptedFolder TestEncryptedFolderOnRealServers TestEncryptedFolderInAnObjectStore TestKilledInAnEncryptedFolder TestEncryptedFolderWithAWrongPassword TestPasswordOfAnEncryptedFolderStays TestSeveralVaults \
			TestFolderThatOthersNeedStays TestMoveIntoAnEncryptedFolder TestMoveBetweenFoldersSideBySide TestSettingsOfRcloneWithEverythingInThem
		local server
		for server in MinIO Versity; do
			need programs TestObjectStoreOnRealServers/$server TestKilledOnRealServers/$server TestRealObjectStoresAndAnotherConnection/$server \
				TestLockedFilesOnRealServers/$server
		done
	fi
}

# jobs has the programs that compare two folders, over every kind of server. They wait most of the time, so each of their random worlds is played twice.
jobs() {
	FILEBRIDGE_ACCEPTANCE_KILLS=${FILEBRIDGE_ACCEPTANCE_KILLS:-20} start jobs packages -run '^TestJobs' -skip 'InBrowser$' ./internal/acceptance
	if linux; then
		need jobs TestJobsBetweenAllKindsOfSides TestJobsOfAKilledEngine TestJobsPausedAndCancelled TestJobsWithServersInTrouble TestJobsWithCommands TestJobsWithACode TestJobsWithACertificate TestJobsWithALimit \
			TestJobsWithADiskThatComesAndGoes TestJobsWhenADiskIsGone TestJobsWhenADiskOfAServerIsGone
	fi
}

# compare has the packages for that. With the race detector, their random worlds would keep the part others beyond its time.
compare() {
	start compare packages ./internal/compare ./internal/jobs
	need compare TestMeet TestMeetCases TestServiceModel
}

# lens runs the tests about files once more, through a connection that is built on another one: an alias, or an encrypted folder with
# hidden or with readable names. See lensVariable in internal/acceptance/places_test.go. The race detector knows only the tests and not the program, so it says nothing new here.
lens() { # KIND
	local files tests
	files=$(cd internal/acceptance && grep -lE 'onThisComputer|overSFTP|atEveryPlace|overEverySFTP|onEveryRoad' *_test.go) &&
		tests=$(cd internal/acceptance && grep -hoE '^func Test([^a-z(][^(]*)?[(]' $files | cut -c6- | tr -d '(' | grep -vE '^TestMain$|^TestVolume|^TestJobs|InBrowser$') || exit 1
	RACE='' FILEBRIDGE_LENS=$1 start "lens-$1" packages -run "^($(echo $tests | tr ' ' '|'))\$" ./internal/acceptance
	if linux; then
		need "lens-$1" TestMoveRenameDeleteAndPutBack TestDeleteForGood TestReplaceAFolder TestMoveBetweenConnections TestKilledDuringAMove \
			TestKilledWhileFilesAreReplaced TestKilledDuringAMoveToAnotherConnection TestAnswerToARenameIsLost
	fi
}

# rcl has two halves, which a slow computer does not run at the same time: what filebridge makes of rclone, and
# the work with files on the disk and on servers.
rcl_rest() {
	start rcl-rest packages $(go list ./internal/rcl/... | grep -v '/transfer$')
	if linux; then
		need rcl-rest TestCertificateAtOpenSSH TestOpenSSHOnTheWay TestOpenSSHWithoutFiles TestOpenSSHEndsOnTheWay \
			TestOpenSSHFreezesBehindAnother TestNoServerIsNoSuccess TestEraseLeavesDisksAlone TestEraseWithoutStatx \
			TestEraseWhereNobodyKnowsTheDisks TestEraseBelowADisk TestDeadNames
	elif windows; then
		need rcl-rest TestDrivesOfWindows TestLongPathsOfWindows TestJunctions TestShortNamesOfWindows TestAccessOfAReplacedFile TestAccessOfFilesThatAreNotFinished \
			TestEraseEndsAnywhere TestEraseJunctions TestEraseInATrashThatIsAJunction TestEraseLeavesAMountedDiskAlone TestEraseByAShortName \
			TestEraseNamesThatWindowsChanges TestEraseVeryDeepOnWindows TestEraseWhatIsReadOnly TestEraseWhatAProgramHasOpen TestEraseOneNameOfAReadOnlyFile TestEraseARepository \
			TestEraseAProgramThatRuns TestEraseHoldsItsFolders TestEraseWhatNobodyMayDelete TestEraseNothingOfAnotherComputer
	fi
}

rcl_files() { # NUMBER OF
	start "rcl-files-$1-of-$2" tests_of internal/rcl/transfer "$1" "$2"
	if linux; then
		need rcl-files TestUploadToFTPWithTLS TestMoveOnSMB TestIsLinkOnSMB TestMoveRefusedByOpenSSH TestLookAtLinksOnSMB TestMoveWithDisks \
			TestMoveWithADiskThatHasAnotherPath TestEraseWithDisks TestEraseWithADiskThatHasAnotherPath TestEraseWhileDisksAreMounted \
			TestEraseWhenADiskComesAlong TestEraseOnAFullDisk TestEraseOnSMB TestEraseWithADiskOnSMB \
			TestEraseOnAFullDiskOverSMB TestEraseWithDisksOnWebDAV TestEraseOnRealApache \
			TestEraseOnFTP/real_vsftpd TestEraseOnFTP/real_proftpd \
			TestReplaceWithAFault TestReplaceAnOpenFile TestReplaceKeepsTheAccessList TestReplaceOnProFTPDOverSFTP \
			TestReadEverywhere/smb TestReadEverywhere/real_vsftpd TestReadWhileOthersReplace/smb \
			TestReadWhileOthersReplace/vsftpd TestNoFileStaysOpen/smb TestNoFileStaysOpen/vsftpd
		local server
		for server in openssh samba apache vsftpd proftpd; do
			need rcl-files TestOriginalsLookTheSameInTheTrash/$server TestTrashOnlyToFindOut/$server TestTrashInAClosedFolder/$server
		done
	elif windows; then
		need rcl-files TestErase/local TestEraseALink/local TestEraseTellsOfLinks/local TestEraseEndsWhatItHasNotBegunWith/local \
			TestEraseOnlyWhatWasPutThere/local TestEraseInAnotherFolder/local TestEraseReadOnlyFolders/local TestEraseSettles TestEraseBesideWhatIsAboutToGo \
			TestShortNamesWhereSomethingHasGone TestFilesWithNamesOfDevices TestMoveAFolderWithAnOpenFile TestVerdictAboutADiskOfWindows \
			TestOwnShortNameAsANewOne
	fi
}

# tests_of_mounts must have run in each of the next two parts.
tests_of_mounts='
TestFilesAndFolders TestNameOfAVolumeIsNoOption TestErrorsThatProgramsSee TestWhatTheKernelKeeps TestFolderOfWhichSomethingIsMissing
TestEndedProgramIsGone TestProgramThatIsOnlyDisturbed TestProgramsThatCatchTheSignal TestProgramEndsWhileTheEngineIsStopped
TestDeadEngine TestKilledWhileItMounts TestEngineThatAsksApart TestEngineStartsProgramsWithItsOwnFileOpen TestContentIsTheSame
TestNobodyCanSayWhatIsMounted TestUnmountWhileProgramsUseTheFolder TestFolderBelowTheMount TestSomebodyElseUnmounts
TestWeakFileWhileAnotherProgramReadsIt TestGitStartsNothing TestFolderWhileTheServerIsAway
TestVolume TestVolumeFollowsTheServer TestVolumeOfAServerInTrouble TestVolumeOfAKilledEngine TestVolumeOfAnEngineKilledWhileItMounts
TestVolumeWithANewPassword TestVolumeAsksAboutACertificate TestVolumeOfAServerThatWasTrusted TestVolumeWithACode TestVolumeOfADeletedConnection TestVolumeAtStart TestVolumeInAMirror
TestVolumeInABackup TestVolumeWithAMistakeInItsPath TestVolumeUnmountedFromInside TestVolumeBesideAnEdit
TestWhichCallComesWhen TestWritingIsAsOnADisk TestTwoVolumesAppend TestReadAfterAWrite TestReadAfterAWriteElsewhere
TestMappedFilesAreWritten
TestHalfAFileIsNotWhole TestErrorsOfWriting TestChangedReachesTheProgram TestEndedWriterIsGone TestFilesOfAMountThatHasGone
TestUnmountRightAfterASave TestWriterOfADeadEngine TestFileKeepsItsNumber TestFilesBelowARenamedFolder
TestFoldersThatChangePlaces TestOpenFolderBelowARenamedOne TestOpenWhileAnotherProgramReads TestReadWhileAFileIsCut TestWriteWhileAnotherProgramReads
TestProgramsThatSave TestManyProgramsAtOnce TestRightsThatProgramsSee
TestVolumeWithProgramsThatSave TestVolumeIsLikeADisk TestVolumeOfAnEngineKilledWhileProgramsSave
TestVolumeWithSomebodyElseAndAnOutage TestVolumeWithOutagesWhileProgramsSave TestVolumeWithAProgramThatGoesOn TestVolumeWithAKilledProgram
TestVolumeStopsAtLinks TestVolumeWithLinks TestVolumeOfAVault
TestEndedSaverIsGone TestLockedWhileTheDiskIsBusy TestCreateOfWhatIsThere TestNamesThatAreTooLong TestRoomToSave TestVolumeWithALargeFile
TestVolumeKeepsRights TestVolumeWithoutRights TestVolumeWithASlashInAName TestVolumeOnAnFTPServer TestVolumeOfAServerThatMoves TestVolumeWithDamagedFiles TestVolumeWhereFilesChangePlaces TestVolumesOverOnePlace TestVolumesWhereFilesChangePlaces
'

# mounts_on_a_mac is mounts for macOS. A user may mount there without more rights, and there is no world of its own, so on the Mac of a person they
# run only if somebody wants that: what they mount is there for all programs, for some seconds, and Finder shows it.
#
# The first half has the front by itself, and the second one the whole program. Without a number, one half begins when the other one has ended: a computer of the
# CI has three processors, and with both side by side programs wait so long that they hear "Host is down".
mounts_on_a_mac() { # [1 | 2]
	if [ -z "${GITHUB_ACTIONS:-}${FILEBRIDGE_TEST_MOUNTS:-}" ]; then
		echo "the tests that mount something are left out; if you want them, set FILEBRIDGE_TEST_MOUNTS=1"
		return
	fi
	FILEBRIDGE_TEST_MOUNTS=1 start mounts halves_on_a_mac ${1:-1 2}
	[ "${1:-1}" != 1 ] || need mounts TestMacReads TestMacUnmountWhileInUse TestMacSomebodyElseUnmounts TestMacDeadEngine TestMacSlowServer \
		TestMacFolderAboveIsRenamed TestMacNamesInTwoForms TestMacRefusesAPlace TestMacTellsEverybodyTheHandle TestMacConnectsAgain \
		TestMacFolderWithoutAList TestMacWhileAnotherProgramWaits TestMacWhileSomebodyUnmounts TestMacOtherVolumeIsSilent TestMacManyWaitForASilentServer TestMacEngineThatStandsStill TestMacProgramsHearOfIt \
		TestMacSaveWhileAnUnmountComes TestMacSaveWhileAProgramHasNoAnswer TestMacErrorIsToldOnce TestMacProgramIsKilledWhileItWaits \
		TestMacKilledProgramHasGoneBeforeItsFiles TestMacWhoChangesWhat TestClientOfMacOS
	[ "${1:-2}" != 2 ] || need mounts TestVolume TestVolumeFollowsTheServer TestVolumeOfAServerInTrouble TestVolumeOfAKilledEngine \
		TestVolumeOfAnEngineKilledWhileItMounts TestVolumeWithANewPassword TestVolumeOfADeletedConnection TestVolumeAtStart TestVolumeInAMirror \
		TestVolumeInABackup TestVolumeWithAMistakeInItsPath TestVolumeUnmountedFromInside TestVolumeOfAHiddenFolder TestVolumeOfAServerThatIsBack \
		TestVolumeWithANewStore TestVolumeNeedsItsOwnFolder TestVolumeOnAnotherDisk TestVolumesOverOnePlace \
		TestVolumeWithProgramsThatSave TestVolumeWithProgramsOfMacOS TestVolumeInFinder TestVolumeWithAProgramThatThinks TestVolumeWithAKilledProgram \
		TestVolumeOfAnEngineKilledWhileProgramsSave TestVolumeOfAKilledEngineWithOpenFiles TestVolumeGuard TestVolumeWithOutagesWhileProgramsSave \
		TestVolumeOfAnEngineThatStandsStill TestVolumeOfAnEngineStoppedWhileProgramsSave TestVolumeWithAProgramOfRoot \
		TestVolumeWithSomebodyElseAndAnOutage TestVolumeWithProgramsThatTakeTurns TestVolumeIsLikeADisk TestVolumeWithDamagedFiles \
		TestVolumeStopsAtLinks TestVolumeWhereFilesChangePlaces TestVolumesWhereFilesChangePlaces TestVolumeWithAProgramThatGoesOn TestVolumeOfAVault TestVolumeBesideAnEdit
}

# The last ones have a server that stands still: as long as one on the Mac does not answer, nobody can look into a program that has something open there, and others
# want to know that.
halves_on_a_mac() { # 1 | 2 | 1 2
	local half result=0
	for half; do
		if [ "$half" = 1 ]; then
			packages -skip '^(TestMacEngineThatStandsStill|TestMacManyWaitForASilentServer|TestMacSaveWhileAProgramHasNoAnswer)$' ./internal/volume/nfsfront ./internal/volume/fusefront ./internal/nfs3/... || result=1
			packages -run '^(TestMacEngineThatStandsStill|TestMacManyWaitForASilentServer|TestMacSaveWhileAProgramHasNoAnswer)$' ./internal/volume/nfsfront || result=1
		else
			# Each writable mount asks the system about open files in other processes. With 32 groups on a Mac
			# even the next engine can miss its startup deadline. Keep all the cases and the same time limits.
			packages -parallel 8 -run '^TestVolume' ./internal/acceptance || result=1
		fi
	done
	return $result
}

# mounts has the tests that show a connection as a folder, first alone and then with the whole program. They mount only
# where nobody else sees it: in a namespace of their own, in which they may do that without root and which leaves nothing
# behind.
mounts() {
	local alone= world=
	if linux && unshare -Urm true 2>/dev/null; then alone="unshare -Urm"; fi
	if [ -n "${GITHUB_ACTIONS:-}" ]; then
		# A world of its own begins with copies of all mounts, and as long as it has one, the mount does not end elsewhere. So these begin right
		# now, before the tests of people mount anything if they are on the same computer, and not when Go has built them.
		world=$alone alone=
	elif [ -n "$alone" ]; then
		alone=${wrapper:+$wrapper }$alone
	fi
	if [ "$(uname)" = Darwin ]; then
		mounts_on_a_mac
		return
	fi
	wrapper=$alone start mounts packages ./internal/volume/fusefront
	linux || return 0
	wrapper=$alone start mounts-programs packages -run '^TestVolume' ./internal/acceptance
	wrapper=$alone start mounts-spool packages -run '^TestFullDiskOfTheSystem$' ./internal/spool
	need mounts $tests_of_mounts TestSomethingElseOnTop TestFolderOfAVolumeElsewhere TestAbortLeavesOthersAlone TestCleanUpLeavesOthersAlone \
		TestContainerHasACopyOfTheMount TestSomethingElseAtThePlace TestCleanUpBelowAnotherMount TestProgramUsesTheVolumeAtItsSecondPlace TestFullDiskOfTheSystem
}

# people runs them a second time without a namespace, because only there fusermount3 is a program with more rights, as for people. That is
# only for the CI, because these mounts are those of the user. AppArmor lets it mount below /tmp and not at every other place, so TEST_TMPDIR is
# not for them.
people() {
	[ -n "${GITHUB_ACTIONS:-}" ] || { echo "the part people is only for the CI" >&2 && exit 2; }
	wrapper='' FILEBRIDGE_TEST_MOUNTS=1 start people packages ./internal/volume/fusefront
	wrapper='' FILEBRIDGE_TEST_MOUNTS=1 start people-programs packages -run '^TestVolume' ./internal/acceptance
	need people $tests_of_mounts TestGitStartsNothingWherePeopleWrite # not in a namespace with one user
}

# drives has the tests that show a server as a drive of Windows. They have a computer for themselves: other tests ask all drives there are, and a
# drive whose engine stands still lets everybody wait. So they run one after the other. The first one installs WinFsp, if FILEBRIDGE_TEST_WINFSP names
# the installers; without that it has to be there.
drives() {
	windows || { echo "the part drives is only for Windows" >&2 && exit 2; }
	start drives drives_in_order
	if [ -n "${FILEBRIDGE_TEST_WINFSP:-}" ]; then need drives TestDriveAfterTheInstallation; fi
	need drives TestDrive TestDriveOfAServerInTrouble TestDriveOfAKilledEngine TestDriveOfAnEngineKilledWhileItMounts \
		TestDrivesOfOtherConnections TestDriveWithAWrongPassword TestDriveWithManyNames TestDriveWithOddNames \
		TestDriveIsNeverAskedByItsEngine TestDriveLettersThatWindowsKeeps TestDriveKeepsItsLetter TestDriveOfAVault TestDriveComparedWithAServer TestCertificatesThatTheSystemChecks TestOnlyTheSystemSaysWhoIsTrusted
	need drives TestServiceLetters TestServiceFromAnotherSystem TestDrivesEnter TestCoreModel
	need drives TestReadThroughADrive TestNobodyCanChangeAnything TestNoFolderLooksEmptyWhileTheServerIsAway TestNoFolderLooksEmptyAfterAKill \
		TestKilledAtAnyMoment TestEngineThatStandsStill TestEngineNeverWaitsForItself TestAnotherUser TestEngineOfAnotherUser TestLetterThatWasLeftBehind \
		TestNewVersionWhileTheOldOneIsOpen TestProgramThatWantsAllItCanGet TestPlacesOnTheNetworkStay \
		TestHowProgramsEnd TestProgramsThatAreEndedWithZero TestMemoryThatOutlivesTheFile TestKilledWhileAFileIsInItsMemory TestUnmountWhileAFileIsInTheMemory \
		TestTemporaryFileWithANameThatIsTaken TestErrorsOfProgramsThatSave TestWhatADriveDoesNotKeep TestAnotherUserSavesNothing TestHalfOfAKilledProgram TestDelete TestRename
}

# drives_saving has the tests in which programs save on such a drive, on a computer of their own for the same reasons.
drives_saving() {
	windows || { echo "the part drives-saving is only for Windows" >&2 && exit 2; }
	start drives-saving saving_in_order
	need drives-saving TestSavingOnADrive TestSavingOnADriveIsLikeADisk TestSavingOnADriveWhileEnginesAreKilled TestSavingOnADriveWithAKilledProgram \
		TestSavingOnADriveWithSomebodyElseAndAnOutage TestSavingOnTheDrivesOfTwoComputers TestSavingOnADriveDuringOutages TestSavingOnADriveThatGoesByForce \
		TestSavingOnADriveAtTheEndOfASession TestSavingOnADriveUnderOddNames TestSavingOnADriveWithoutRoom TestWriteModel TestTimesAndDeletionsOnTheRealDisk
}

saving_in_order() {
	if [ -n "${FILEBRIDGE_TEST_WINFSP:-}" ]; then packages -run 'TestDriveAfterTheInstallation$' ./internal/acceptance || return 1; fi
	FILEBRIDGE_TEST_WINFSP='' FILEBRIDGE_TEST_DRIVES=1 packages -run '^TestSavingOn' ./internal/acceptance
	local ended=$?
	packages -run '^TestWrite' ./internal/volume || ended=1
	packages ./internal/spool || ended=1
	return $ended
}

drives_in_order() {
	if [ -n "${FILEBRIDGE_TEST_WINFSP:-}" ]; then packages -run 'TestDriveAfterTheInstallation$' ./internal/acceptance || return 1; fi
	FILEBRIDGE_TEST_WINFSP='' FILEBRIDGE_TEST_DRIVES=1 FRONT_TEST_NEEDS_WINFSP=1 packages -run '^(TestDrive.*|TestCertificatesThatTheSystemChecks|TestOnlyTheSystemSaysWhoIsTrusted)$' -skip TestDriveAfterTheInstallation ./internal/acceptance
	local ended=$?
	packages -skip '^TestWrite' ./internal/volume || ended=1 # which are in drives-saving
	FRONT_TEST_NEEDS_WINFSP=1 packages ./internal/volume/winfspfront || ended=1
	return $ended
}

# sign_in switches the start at the sign-in on and off for the user of the tests, or for one that it makes on Linux, and signs that one in and out.
# Nobody would want that on a computer of his own.
sign_in() {
	[ -n "${GITHUB_ACTIONS:-}" ] || { echo "the part sign-in is only for the CI" >&2 && exit 2; }
	wrapper='' FILEBRIDGE_TEST_SIGN_IN=1 start sign-in packages -run '^TestReal' ./internal/autostart
	need sign-in TestRealSignIn TestRealSignInWithOddPaths
	if windows; then need sign-in TestRealSignInOpensNoWindow; fi
}

# engine is for Linux. With the race detector its tests take 20 minutes and more beside the others, because they run one after the other.
engine() {
	linux || { echo "the part engine is only for Linux" >&2 && exit 2; }
	start engine packages ./internal/engine/...
	need engine TestLogind TestPlacesInTheWorldOfAnotherProgram TestPlacesThatAreMountedTwice TestAnotherDiskAtThePlaceOfAVolume TestEmptyTheTrashOnAFullDisk
}

# icon shows the icon on the desktop of this computer and clicks there, so on Windows and on a Mac it is only for the CI. On Linux the desktop is one of our
# own on a bus of its own, and the folders of servers are in a world of their own. At GitHub, that world begins right now, see mounts: a test of people has waited
# in vain for the end of its mount, because this one had begun in the two seconds in which it was there, and had a copy of it for minutes.
icon() {
	local pictures=$LOGS/pictures alone= world=
	linux || [ -n "${GITHUB_ACTIONS:-}" ] || { echo "the part icon clicks on the desktop of this computer, so it is only for the CI" >&2 && exit 2; }
	mkdir -p "$pictures"
	if windows; then pictures=$(cygpath -w "$pictures"); fi
	if linux && [ -n "${GITHUB_ACTIONS:-}" ]; then
		world="unshare -Urm" # and no wrapper: nothing may be mounted below TEST_TMPDIR, see people
	elif linux; then
		alone="${wrapper:+$wrapper }unshare -Urm"
	fi
	RACE='' FILEBRIDGE_TEST_DESKTOP=$pictures wrapper=$alone start icon packages -run '^(TestIconOnTheDesktop|TestNoticeOnTheDesktop)$' ./internal/tray
	need icon TestIconOnTheDesktop
	if windows; then need icon TestNoticeOnTheDesktop; fi
}

# others is everything that is in no other part, so a new package cannot be forgotten. That
# includes the licence list (internal/licences).
others() {
	local all unformatted
	somewhere sign-in
	somewhere icon
	somewhere compare
	if windows; then
		somewhere drives
		somewhere drives-saving
	elif [ "$(uname)" = Darwin ]; then
		all_shares mounts 1 2 && somewhere jobs
	else
		somewhere mounts && somewhere jobs
	fi
	if linux; then somewhere people && somewhere engine; fi
	unformatted=$(gofmt -l cmd internal) || exit 1
	[ -z "$unformatted" ] || { echo "gofmt would change these files:" "$unformatted" >&2 && exit 1; }
	all=$(go list ./... | grep -v -E '/(internal/(queue|state|acceptance|rcl|volume/fusefront|compare|jobs)|cmd/filebridge)(/|$)') || exit 1
	if windows; then
		# The parts drives and drives-saving have the volumes and the spool. And the commands would be with the programs, of which only those about drives run
		# there yet.
		start others packages $(echo "$all" | grep -v -E '/internal/(spool|volume)(/|$)') ./cmd/filebridge
		# They are skipped where there is only one drive, where a disk makes no short names, or where a user may not do something.
		need others TestDrivesAreListed TestTransfersOnDrives TestWhatIsOnNoDrive TestOwnFilesOnDrives TestNamesFromAnotherSystem TestOwnFilesOnWindows \
			TestShortNamesOnDrives TestThroughLensesOnDrives TestSourceOnADriveInAnError TestPartsOnTwoDrives TestUnionOnTwoDrives TestAliasOfDrives \
			TestOwnFilesThroughLensesOnDrives TestEncryptedFolderOnADriveIsKnown TestBuiltBehindALinkToAnotherDrive TestRestOfDrivesThroughLenses \
			TestPlaceOfAFileThatWaits TestNamesOfWindowsInEncryptedFolders TestEncryptedFolderBehindAShortName \
			TestEncryptedFolderOnADriveThatStandsForAFolder TestAnswersOfDrives TestFileThatOthersCanUseOnWindows TestFoldersThatOthersCanUseOnWindows \
			TestPlacesThatOthersCanExchange TestUsualPlaceOnWindows \
			TestHomeFolderBehindALinkWithoutADrive TestJunctionWithASlash TestConnectionWithTheNameOfADrive \
			TestEraseWhereSomethingOfAnotherKindIs TestEraseLeavesWhatIsOfOthers TestEraseLooksBehindNoLink \
			TestVaultOfWindows TestDamagedDataProtection
		return
	fi
	# The front for a Mac and its server run in the part mounts there, if that mounts anything.
	if [ "$(uname)" = Darwin ] && [ -n "${GITHUB_ACTIONS:-}${FILEBRIDGE_TEST_MOUNTS:-}" ]; then
		all=$(echo "$all" | grep -v -E '/internal/(volume/nfsfront|nfs3)(/|$)')
	fi
	if linux; then
		all=$(echo "$all" | grep -v -E '/internal/engine(/|$)')
	fi
	start others packages $all
	if linux; then
		need others TestGnomeKeyring TestUnlock
	elif [ -n "${FILEBRIDGE_TEST_KEYCHAIN:-}" ]; then
		need others TestKeychain
		# The program is built without cgo, the race detector needs it, and the calls into the
		# system take another way with each.
		RACE='' CGO_ENABLED=0 start vault packages ./internal/vault
		need vault TestKeychain
	fi
}

[ $# -gt 0 ] || set -- queue state programs jobs compare lens-alias lens-crypt lens-readable rcl others mounts $(if linux; then echo engine; fi)
for part; do
	case $part in
	queue | programs | rcl-files) "${part/-/_}" 1 1 ;;
	queue-[1-9]-of-[1-9] | programs-[1-9]-of-[1-9] | rcl-files-[1-9]-of-[1-9])
		name=${part%-?-of-?} of=${part##*-}
		number=${part%-of-?} number=${number##*-}
		all_shares "$name" "$number" "$of"
		"${name/-/_}" "$number" "$of"
		;;
	mounts-[12]-of-2)
		[ "$(uname)" = Darwin ] || { echo "only macOS needs two halves" >&2 && exit 2; }
		all_shares mounts 1 2
		number=${part%-of-2}
		mounts_on_a_mac "${number##*-}"
		;;
	lens-alias | lens-crypt | lens-readable) lens "${part#lens-}" ;;
	rcl) rcl_rest && rcl_files 1 1 ;;
	state | jobs | compare | engine | rcl-rest | others | mounts | people | drives | drives-saving | sign-in | icon) "${part/-/_}" ;;
	*) echo "there is no part $part" >&2 && exit 2 ;;
	esac
done

failed=0
for i in "${!pids[@]}"; do
	name=${names[$i]}
	if wait "${pids[$i]}"; then
		echo "ok    $name"
		if [ -e "$LOGS/$name/seconds" ]; then echo "      the longest: $(sort -k2,2nr "$LOGS/$name/seconds" | head -6 | tr '\n' ' ')"; fi
	else
		failed=1
		echo "FAIL  $name, see $LOGS/$name.out"
		# Some of the names in the tests are not UTF-8, and on macOS cut would stop there.
		LC_ALL=C grep -aE '^(FAIL|panic:|--- FAIL)|^ +--- FAIL|_test\.go:[0-9]+:|WARNING: DATA RACE' "$LOGS/$name.out" | LC_ALL=C cut -c1-400
	fi
done
# What macOS does and how long it takes is worth reading also if all is well.
if [ "${CI:-}" = true ] && [ "$(uname)" = Darwin ] && [ -e "$LOGS/mounts.out" ]; then
	LC_ALL=C grep -aE '^ *(--- |[a-z_]*darwin_test\.go|\()|^ +' "$LOGS/mounts.out" | LC_ALL=C cut -c1-300
fi
if [ "${CI:-}" = true ]; then
	for entry in "${needed[@]+"${needed[@]}"}"; do
		test=${entry#* }
		# Another computer can have it.
		if [ -e "$LOGS/elsewhere" ] && grep -qx "${test%%/*}" "$LOGS/elsewhere"; then continue; fi
		if ! grep -q "^ *--- PASS: $test " "$LOGS/${entry% *}"*.out || grep -qE -e "--- SKIP: $test[/ ]" "$LOGS/${entry% *}"*.out; then
			failed=1
			echo "FAIL  $test did not run or was skipped, at least in part"
		fi
	done
fi
echo "after $SECONDS seconds"
exit $failed
