# WORKLOG — filebridge

## 2026-12-22 21:00 — Project created, plan saved
- **Done:** created the project folder and initialised git (`main`, local identity set). Saved the reviewed plan as `PLAN.md`.
- **Decisions (user):** open source; built from scratch (Nimbus and similar projects are references only, no code taken); coverage first (all rclone providers, Mountain Duck feature parity, macOS + Linux + Windows), speed work last. The design targets a general audience, not the user's own hosts or keys.
- **Design so far:** engine in Go with rclone embedded; macOS shell and File Provider extension in Swift, with the engine in a separate process; shared screens in React + TypeScript.
- **Result:** no code yet. Nothing committed: the plan is still being shaped and goes in as one commit on a branch once it is settled.
- **Files:** `PLAN.md`, `WORKLOG.md`
- **Next / open issue:** user decisions on licence (Apache-2.0 suggested), Apple Developer Program membership, Mac development setup (Xcode; macOS version and CPU unknown), final project name. A Go-vs-OpenSSH SFTP speed test could not be run during planning; it is listed under phase 8.

## 2026-12-22 22:15 — Engine design and coverage list written
- **Done:** installed Go 1.27.5 in `~/sdk`; pinned rclone v1.76.1. A design workflow (3 independent designs, 1 merge, 2 critics, 1 final edit; 2 agents for the coverage list) produced the engine design and the checklist. All 46 critic findings were worked in.
- **Result:** all 71 rclone backends build into one binary for linux/amd64 (runs), darwin/arm64 and windows/amd64 (built only, not run). `docs/coverage.md` has 549 rows, all "no".
- **Key findings:** rclone checks no SSH host key by default and can report an unreadable folder as empty; the design closes both. Linked modules include one LGPL-3.0 (`cloudsoda/sddl`, via smb) and three MPL-2.0.
- **Decisions (user):** licence decided later; name stays `filebridge` for now.
- **Files:** `docs/design/engine.md`, `docs/coverage.md`, `PLAN.md`
- **Next / open issue:** first skeleton (design section 13). The sealed store waits for the user's answer on keeping secrets in an encrypted file with the key in the OS vault (design section 15, questions 1 and 2).

## 2026-12-23 01:26 — Engine skeleton working
- **Done:** wrote the engine skeleton of design section 13 in three workflow rounds (build and integrate, review and fix, independent check of the fixes). It embeds rclone, serves the local API, and has a CLI: `engine run/stop`, `status`, `providers`, `connections list/add/check/rm`, `ls`, `trust`.
- **Result:** all tests pass with `-race` on Linux; builds pass for linux and darwin (amd64, arm64) and windows/amd64. Nothing has run on macOS or Windows, and the CI workflow has never run on GitHub, so criterion 2 is only partly met. Criteria 4 to 6 wait for the sealed store, 18 for a Mac.
- **Lesson:** the independent check found that 9 of the first 25 fixes were incomplete or had caused a new problem. Fixes need a checker who did not write them.
- **Files removed:** `internal/deps_test.go` (temporary import list); copy on the backup share, `filebridge/2026-12-22_224746_deps_test`.
- **Open, small:** zoho and pcloud keep region addresses in global variables, so two connections of one provider can disturb each other; FTP listings are never complete until we read the server's lines ourselves; `cmd/filebridge/process_test.go` repeats part of `internal/acceptance`; local symlinks are missing from listings; Windows path check for encodings without BackSlash.
- **Next:** phase 1, first the sealed store (waits for the user's approval of design section 15, questions 1 and 2), then copying with a persistent queue.

## 2026-12-23 01:42 — Last check of the skeleton, two important fixes
- **Done:** fixed what the last checkers found: a lost HTTP/2 connection is replaced after a call without an answer (a laptop that slept could not reach a server again); an S3 address that already contains the bucket is an error and not an empty folder; a file the server refuses to describe is not an empty folder; a backslash counts as a separator in `..` checks.
- **Result:** each fix has a test that fails without it. All tests pass with `-race` on Linux, all five builds pass.
- **Left for later:** a refused WebDAV root is described as a file; the acceptance tests of criteria 10 and 13 cover two cases only below the API; zoho and pcloud share region addresses between connections (design section 4).

## 2026-12-23 02:24 — Phase 1 started, three branches
- **Done:** the user merged PR #1; the first CI run passed on Linux and macOS, which was the first run on macOS. Wrote the types and routes for transfers.
- **Decision (user):** connections and secrets in one encrypted file, its key in the operating system's vault; a plain key file with a permanent warning is allowed on headless servers.
- **Plan:** three branches side by side, each with its own PR: `feature/sealed-store` (persistent connections), `feature/transfers` (copying with a persistent queue, CLI), `feature/web-ui` (browser screens).

## 2026-12-23 04:03 — Connections survive a restart
- **Done:** encrypted store for connections and trusted server keys. Its key is in the Secret Service on Linux, in the login keychain on macOS, or in a key file (`filebridge init --key-file PATH`) on servers without a desktop, with a permanent warning. On a desktop the first start creates the store by itself.
- **Result:** criteria 4 to 6 have automated tests; all tests pass with `-race` on Linux, all five builds pass. The macOS keychain code runs for the first time in CI.
- **Found in review:** taking back an unanswered unlock question crashed GNOME Keyring 50.0, and a second question behind an unanswered one could block it. The engine now asks once and waits without a limit.
- **Open:** KWallet and KeePassXC are not tested; Windows has no key source before phase 6; an unsigned engine on macOS will probably ask again after each update.

## 2026-12-23 04:35 — Web screens
- **Done:** `filebridge ui` opens the screens in the browser: two-pane file browser, transfers, connections with forms for every provider, approval of server keys. The program contains the built screens; the page signs in with a one-time ticket and asks the engine for a proof of its identity after every break.
- **Result:** 434 unit tests, 6 browser tests with the fake engine, one browser test with the real program and an SFTP server. All Go tests pass.
- **Found in review:** a page left open trusted any program that took the engine's old port, and could be led to ask for a sign-in code there. Both are closed.
- **Open:** copying has only run against the fake engine until the transfer branch is merged; "This computer" starts at `/` and not in the home folder; texts of servers have no length limit in the engine; opening the browser is not tested on macOS and Windows.

## 2026-12-23 12:03 — Copying with a queue that survives restarts
- **Done:** files and folders can be copied between this computer and servers, and between two servers, from the command line (`filebridge cp`, `transfers`) and in the web screens. The queue is in `state.db` and goes on after a crash or a lost connection. Every file is verified; nothing at the target is replaced and nothing at the source is deleted. Also new: changing the sign-in of a connection, and "This computer" starts in the home folder.
- **Result:** all tests pass with `-race` on Linux, among them a copy of 2,000 files with random kills, vanishing disks and servers, full disks and names that are easy to mix up. All five builds pass.
- **Found in review:** three rounds were needed. The worst: files that went to the disk below an unmounted one and were reported as done; two names that differ in one invisible character and got the same content; a web session that could copy the engine's own key files to a server.
- **Open:** files can still go to the wrong disk if the disk of a server is lost before the first file (design section 11); FTP folders always end with a failed item, because no FTP list is complete; names that are not valid UTF-8 are left out by the screens; nothing was tested with real cloud services, vsftpd or SMB; the tests of `internal/queue` take over two minutes.
- **Next:** replacing and moving with a trash folder, sign-in for providers that need a browser, import of `~/.ssh/config` and `rclone.conf`.

## 2026-12-23 12:26 — CI in parts, five tests that depended on the speed of the computer
- **Done:** the first CI run of the copying branch failed in five tests: two of the screens, and three on macOS. None was a fault of copying. Four waited too short a time on a slow computer; one made a file name that the disks of macOS refuse. The Go tests now run in seven parts at the same time, and a new push ends the run before. The tests can also be started by hand.
- **Measured:** the tests of the queue take 5 minutes on two cores with the race detector and 1 minute without it, so macOS runs them without it.
- **Decision (user):** macOS tests stay in every pull request; the repository will become public later.

## 2026-12-23 12:43 — A wrong password is sent once; Linux tests in memory
- **Correction of the entry before:** not all failures came from slow computers. Splitting the tests showed two faults of the engine.
- **Fixed, passwords:** when the password of a connection changed during a copy, every file under way sent the wrong one once more (4 times measured, now once; two at the same moment are still possible). That could lock an account.
- **Fixed, Proton Drive:** rclone keeps the sign-in of this provider in package variables, so with two accounts the renewed sign-in of one could be saved in the connection of the other. The engine now refuses a second account until it is restarted. Not tested with a real account.
- **Found, for the speed phase:** a small file waits about four times for the disk (23,342 flushes for 6,075 files), half of them for the database of the queue. The same copy took 14 s in memory, 53 s on an NVMe disk and 3 minutes on a computer of GitHub.
- **CI:** the Linux tests write to memory, and builds with the race detector have their own cache.
- **Result:** all Go tests pass locally with the race detector; the new tests fail without the fix.

## 2026-12-23 13:02 — The Linux tests did not run in memory
- **Correction:** the setting of the entry before sent them to the disk. Go puts the folders of tests below `GOTMPDIR` if it is set. So nothing became faster, and the longer path broke the test of the GNOME keyring, whose socket did not fit.
- **Done:** only the tests get `/ram` as their folder, Go itself keeps the disk. The keyring test has a short folder of its own now, because it failed below any long `TMPDIR`.
- **Result:** reproduced and fixed locally. The files of the largest part need 1.4 GB of the 4 GB.

## 2026-12-23 13:52 — Two more tests that depended on the speed of the computer
- **Done:** the run of `main` after the merge of PR #4 failed in `TestKilledDuringSaves`: the computer was so slow that only 7 instead of 8 connections were saved between the kills. The test now goes on until it has enough. A test of the transfers screen waited a fixed time and failed in the same way; it now waits for what it needs.
- **How they were found:** all tests ran several times here with 40 to 60 % of one processor core (`systemd-run --user --scope -p CPUQuota=50%`), which is about as slow as the computers of GitHub. Before the correction the same two tests failed, after it none.
- **Files:** `internal/acceptance/store_test.go`, `ui/src/screens/transfers/transfers.test.tsx`, `ui/src/engine/store.test.ts`

## 2026-12-23 14:01 — The repository is public; a race between a test and rclone
- **Decision (user):** the repository is public now, so the computers of GitHub are free and the Linux ones have four cores instead of two. The whole history was searched before the next push: no keys, no addresses of computers, no private paths. There is still no licence.
- **Done:** the first run of this branch failed on macOS. rclone copies `http.DefaultTransport` for every new client, and a test server changed it at the same moment by using it for the first time. The test server has a transport of its own now.
- **Open:** a few providers (files.com, put.io, Oracle) use `http.DefaultTransport` themselves. Connections that are opened after that speak HTTP/1.1 instead of HTTP/2, without a word. Found by reading, not tested.
- **Files:** `internal/rcl/transfer/main_test.go`

## 2026-12-23 14:14 — The test without a network waits for its providers
- **Done:** `TestNoServerIsNoSuccess` failed once on a computer of GitHub: a time limit of one second ended the request to a provider before it was sent. The test now asks again until the server was asked. It also waits until rclone has ended an attempt that was given up, because two at a time change the same variable in the qingstor library.
- **Result:** with 15 % of one processor core the old test failed in four of four runs, the new one passed in six of six.
- **Files:** `internal/rcl/offline_linux_test.go`

## 2026-12-23 14:23 — The Linux tests use all cores; the main branch is protected
- **Question (user):** can the Linux side of the CI run on the computer of the developer? It is faster there (81 seconds instead of 5 to 7 minutes), but a computer that works for a public repository runs the code of everybody who opens a pull request. So the CI stays at GitHub, and the same tests run here before every push.
- **Done:** `scripts/test.sh` runs all tests of the engine side by side, here and in the CI. The tests of the queue do not run side by side by themselves and are shared by four processes. In the CI, a test that must not be skipped makes the run fail if it was.
- **Done (asked for by the user):** rules for `main` on GitHub: it cannot be deleted, its history cannot be changed, and changes come only through pull requests. When the new job `all checks` is in `main`, it becomes a condition for merging.
- **Files:** `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-23 15:12 — All tests without hurry, and a small fault of the screens
- **Done:** the run of `main` after PR #6 failed on macOS in one more test that depends on the speed of the computer. So all tests of the engine, except those of the queue, ran three times with an eighth of a processor core, and those of the screens with a third to a half of one. That found three tests of the engine and three of the screens. All of them now wait for what they need.
- **Fixed in the program:** when a new connection was saved in the moment in which the user went to another screen, the screens pulled them back to the list of connections. One of the slow runs showed it.
- **Result:** before, the three tests of the engine failed in 3 of 3, 3 of 3 and 2 of 3 slow runs; after it, no test failed, also in four runs of the screens with 30 % of a core.
- **Files:** `internal/rcl/door_test.go`, `internal/engine/engine_test.go`, `internal/acceptance/servers_test.go`, `ui/src/app/router.ts`, `ui/src/test/setup.ts`

## 2026-12-23 15:15 — Clients that lost HTTP/2
- **Found:** the second try of the failed run showed a race between rclone, which copies `http.DefaultTransport` for every new client, and the first use of that transport by somebody else. A few providers use it too (files.com, put.io, Oracle). It had a second effect: every connection that was opened after that spoke HTTP/1.1 instead of HTTP/2, without a word.
- **Done:** the engine uses that transport once at its start, before anything can copy it, and removes the map that keeps copies from HTTP/2. The stopgap in a test server is gone.
- **Result:** the new test fails without it (HTTP/1), and passes with it.
- **Files:** `internal/rcl/rcl.go`, `internal/rcl/guard_test.go`

## 2026-12-23 15:29 — Moving, deleting and the trash: the part of the servers
- **Done:** `internal/rcl` can give things another place within a connection and makes the folders of the trash, on this computer and over SFTP, SMB, WebDAV and FTP. Every answer of a server is either a proof or counts as unclear; WebDAV gets each `MOVE` only once.
- **Result:** tested against OpenSSH's sftp-server, Samba, and WebDAV and FTP servers in the tests, with lost answers, late renames, gateways that give up and mounted disks. All tests of the engine pass with the race detector on Linux.
- **Found:** `queue.IsTrash` never recognised a trash, because it compared capital with small letters. Samba renames a file onto a link that leads nowhere to the place the link names.
- **Open:** not tested on macOS (only compiled), with Windows servers, vsftpd, ProFTPD, Nextcloud or any cloud service.
- **Files:** `internal/rcl/transfer/move.go`, `verdict.go`, `trash.go`, `internal/rcl/lost.go`, `door.go`, `mount.go`

## 2026-12-23 15:44 — Three tests that raced with the queue
- **Found:** `TestRestThatCannotBeDeleted` failed twice in a row on GitHub, in a pull request that only adds a settings file. The test forbade the deletion of a rest after it had cancelled the transfer, and sometimes the queue was quicker. The queue itself was right.
- **Done:** the simulated server refuses from the beginning, and its other calls stay as slow as they were. To find more of the kind, all tests of the queue ran with a queue that does all it can before every answer, and before the test goes on. `TestSameCopyTwice` and `TestIncompleteListing` relied on being quicker too.
- **Result:** with four processors and five processes at the same time, two of the old tests failed in 4 of 39 series, the new ones in none of 30. With the queue always going first, all tests pass, and without the correction these three fail.
- **Files:** `internal/queue/service_test.go`, `internal/queue/copy_test.go`, `internal/queue/plan_test.go`

## 2026-12-23 16:31 — Moving, deleting and the trash: corrections after two reviews of the part of the servers
- **Done:** 23 findings checked, none of them was wrong. Corrected: two moves (or a move and a copy) to one name at once lost a file on FTP and SMB; a second link with the same name replaced the first one on OpenSSH; hidden names on FTP and names that differ only in case on some services were replaced; the clean-up of the trash could delete what another operation had put there; a disk below a second mount of the same disk went into the trash.
- **Contract:** `Move` has the new answer `queue.ErrNotShown`, for a thing that is at neither place after a rename that may have been sent. Before, it was "done" on some servers and "does not exist" on others.
- **Also found:** a copy to Samba with the name of a link that leads nowhere ended where the link leads to. Same cause, corrected too.
- **Result:** all tests of the engine pass with the race detector on Linux. Each correction was taken out once in a copy of the tree, and a test failed each time.
- **Open:** the CI has no Samba, so the SMB tests are skipped there. On SMB and WebDAV, empty folders of the trash stay. Not tested on macOS and Windows (only compiled), with Windows servers or any cloud service.
- **Files:** `internal/rcl/transfer/move.go`, `trash.go`, `files.go`, `upload.go`, `internal/rcl/smb.go`, `mounts_linux.go`, `listing.go`

## 2026-12-23 18:41 — Moving, deleting and the trash: all parts joined, reviewed and corrected
- **Done:** things can be renamed, moved within one connection, deleted into a trash beside them and put back, on the screens, with `mv`, `rename`, `rm`, `mkdir` and `trash`, and through the API. The queue writes down each step before it, so a crash, a lost answer or a pulled disk is sorted out later.
- **Reviews:** six of the joined state, each from another side, with 41 findings. All are corrected with a test, or named as limits in the design (section 11). The four critical ones: through `/proc/<pid>/root`, the engine's own files could be copied and moved (in `main` too); a WebDAV server that needs more than a minute for a folder could move it to the trash after a cancellation without any list having it; two folders whose names only look alike could swap their entries in the trash; a thing that was moved could be reported as "nothing was done".
- **Also changed for copies:** a folder may take 2.5 minutes to be listed, not 30 seconds. A folder with nothing but dead links is an empty, incomplete list and no error. A dead link on an SFTP server counts as a name that is taken.
- **Result:** all tests of the engine with the race detector, 568 tests of the screens, 12 browser tests with the fake engine and four in a real browser with the built program pass on Linux. The random model found nothing in 5,500 runs. Putting back 5,000 folders needs 12 instead of 64 seconds of processor time.
- **Open:** not tested with Windows servers, vsftpd, ProFTPD, Nextcloud or any online service; macOS and Windows only compiled here. Next slices: replacing files and emptying the trash, moves between two connections, object stores.
- **Files:** `internal/queue/move.go`, `trash.go`, `order.go`, `internal/rcl/transfer/move.go`, `internal/rcl/sftp.go`, `internal/engine/own.go`, `cmd/filebridge/mv.go`, `trash.go`, `ui/src/screens/trash`, `docs/design/engine.md`

## 2026-12-23 19:16 — What the CI has found in the moves
- **Found (macOS, one of two runs):** after a WebDAV server had dropped a request, the engine waited for more than five minutes before it asked again. It took a connection whose end was noticed late for a server that is still at work. The same would happen to a laptop that changes its network in the middle of a move.
- **Done:** after a lost connection the rename is sent again at once; only a gateway that has given up after more than 20 seconds makes the engine wait, counted from the request. A call that has to wait for an earlier one looks first whether the thing is at its new place already.
- **Also:** a test that pulls a disk in the middle of a move stops the engine meanwhile, because a computer of the CI was done with all 2,000 files before. On macOS, `scripts/test.sh` did not show the reason of a failure if a name in the log was not UTF-8.
- **Result:** the tests of the moves and of lost answers pass with the race detector on Linux. The case itself could not be repeated here, also not with a quarter of one processor core.
- **Files:** `internal/rcl/transfer/move.go`, `slow_test.go`, `internal/acceptance/movemounts_linux_test.go`, `transfers_test.go`, `scripts/test.sh`

## 2026-12-23 19:27 — Why connections did not end on macOS
- **Found:** two different tests failed on macOS in two runs, because a client did not notice that the server of the test had closed the connection. On macOS, Go accepts a connection first and says a moment later that programs must not inherit it. If another test starts an engine in between, the connection stays open in there.
- **Proof:** with an accept like that on Linux, and a gap of 20 ms, 117 connections of the tests were open in 42 other programs; with the correction, none. So the engine was not wrong in the runs of the entry before, but what was changed there helps with connections that really die without a word.
- **Done:** programs that the tests start inherit nothing on macOS (`testssh.InheritNothing`).
- **Review:** the second review bot of the pull request has found one thing, which is right: the list of the trash was read without the lock that keeps its connection from being deleted meanwhile.
- **Files:** `internal/testssh/inherit.go`, `internal/acceptance/engine_test.go`, `internal/engine/core.go`

## 2026-12-23 19:41 — The last test that was too quick, and shorter CI runs
- **Done:** the engine removes the empty folder of the trash right after a restore has ended, and on macOS a test looked in between. It waits now. The tests of the queue are shared by four computers in the CI instead of three, because the moves had made the longest part take 8 to 11 minutes.
- **Result:** all 80 tests of the built program passed in eight runs with three cores down to a third of one, with the accept of macOS from the entry before, one of them on a real disk.
- **Files:** `internal/acceptance/places_test.go`, `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-23 19:46 — A script that was still writing
- **Done:** on macOS, a test of `filebridge ui` failed because its fake browser still wrote a file while the test deleted the folder. The folder is deleted again until that works.
- **Result:** the tests of the command line passed twelve times with a whole processor core down to 15 % of one.
- **Files:** `cmd/filebridge/ui_test.go`

## 2026-12-23 19:47 — A gateway that says 503 has answered
- **Found (second review bot, right):** the correction for lost connections went by the code of the error, and a gateway that gives up with 503 or 429 has the same code as a lost connection. So a rename could be sent again while the server behind the gateway is still at it.
- **Done:** it goes by whether there was an answer at all (`Backend.WasLost`).
- **Files:** `internal/rcl/door.go`, `internal/rcl/transfer/move.go`, `internal/rcl/errors_test.go`

## 2026-12-25 04:39 — Two guards, a test that was too slow, and the settings of the second review bot
- **Found (CI of main, one job):** the test that pulls a disk in the middle of a move failed, because the engine had moved all 2,000 files before the test noticed that it had begun. The test moves them back now and begins again, until some are left.
- **Done:** a test keeps the tables of released versions as they are. If only a comment in them changed, every database would count as damaged, and the lists of transfers and of the trash would begin anew. Another test allows only those functions of rclone that somebody has read, because many of them replace or delete files by themselves.
- **Also:** `kodus-config.yml` and three rules for Kody, which reviews every push. CodeRabbit looks once at each pull request.
- **Result:** the corrected test passes, also if it is made to come too late three times in a row. Both new tests fail when they should.
- **Files:** `internal/acceptance/movemounts_linux_test.go`, `imports_test.go`, `internal/state/released_test.go`, `kodus-config.yml`, `.kody/rules/`

## 2026-12-25 04:48 — One try too many at a locked store
- **Found (CI, macOS):** a new transfer opens the closed gates of its connections for one try, but only after it was written down. If its first step had begun in that moment, there was a second try. So a wrong password could be sent twice, or a locked store could ask for its password twice.
- **Proof:** with a pause of one second at that place, the tests for wrong passwords and for unknown server keys fail each time. Without it, 720 runs here found nothing.
- **Done:** the gates are opened in the same transaction that writes the transfer, before anybody can see it. The same goes for resuming and trying again.
- **Also (CodeRabbit, right):** the test for the functions of rclone reads import paths in all their spellings.
- **Result:** all tests of the queue pass with the race detector, and those for the gates also with the pause.
- **Files:** `internal/queue/service.go`, `internal/acceptance/imports_test.go`

## 2026-12-25 04:52 — The disk test stops the engine in time
- **Found:** the test that pulls a disk failed a second time on `main`, for the same reason: it asked the engine how far it was, and by the time of the answer all files had been moved.
- **Done:** the test looks at the disk itself and stops the engine as soon as the first files have arrived. If all of them have been moved all the same, they go back and it begins again.
- **Result:** six runs here stopped the engine after 16 to 18 of 2,000 files. With a pause that makes the test come too late three times in a row, it passes too.
- **Files:** `internal/acceptance/movemounts_linux_test.go`

## 2026-12-25 04:58 — Two right answers after a cut connection
- **Found (CI):** the test that cuts the connection during a copy wants "the server cannot be reached" as the reason why the transfer waits. rclone opens connections one after the other, with pauses of up to two seconds after a failure, so on a slow computer the first step was out of time before it was its turn, and the reason was "no answer in time".
- **Done:** the test takes both. Both close the connection for a while and cost no attempt.
- **Files:** `internal/acceptance/faults_test.go`

## 2026-12-25 11:35 — Deleting for good on every kind of server
- **Done:** `queue.Files.Erase` deletes things in the trash for good, on this computer and over SFTP, SMB, WebDAV and FTP. Nothing asks for it yet: the queue, the commands and the screens come with the next two pull requests. How each server does it, and why, is in `docs/design/erase.md`.
- **Rule:** nobody can undo it, so what cannot be proven stays, with a reason. That is why WebDAV deletes only files, only on Apache and Nextcloud, and FTP works only with vsftpd, ProFTPD and Pure-FTPd.
- **Found on the way:** rclone took a refused deletion for a success over FTP and WebDAV, so a temporary file could stay for ever; a question about a link on SMB could wait for ever; over an SFTP server like ProFTPD, deleting a link moved the folder that it leads to. All three have a correction of their own.
- **Guards:** a test names every function that deletes or renames something, with the reason why that is safe there. CI runs the tests with real vsftpd, ProFTPD and Apache servers.
- **Result:** eight reviews tried to break it and reported 85 problems. Each one is corrected, was shown to be no fault, or is in the list of accepted risks (section 11 of the design). All parts of `scripts/test.sh` pass with the race detector, as in CI.
- **Open:** not tested with a real Nextcloud, a Mac disk or Windows. Pure-FTPd is not on CI, because its package needs root.
- **Files:** `internal/rcl/erase*.go`, `internal/rcl/transfer/erase*.go`, `internal/engine/own.go`, `internal/queue/files.go`

## 2026-12-25 11:30 — Emptying the trash: the queue, the API and the commands
- **Done:** `filebridge trash empty`, `trash delete` and `trash forget`, with the routes and the queue behind them. The question before an erase names the number and the size. What gets into the trash while somebody reads it stays.
- **Rules:** what another transfer works with stays. A folder of which a part may be gone can only be deleted, not put back; what an interrupted erase has not touched can still be put back. If a rename was given up without knowing its end, the new table `doubts` keeps both places until somebody finds out, and nothing around them is deleted before.
- **Found on the way (also in `main`):** when a restore was tried again whose thing had got another name, the engine looked at the first name and wrote down a wrong place. Corrected, with a test.
- **Found by the acceptance tests of the joined program:** the number of files that are gone stood still while the server was busy with a large one; a trash folder that was taken away in the middle gave the wrong reason over SFTP; 15 folders that nobody had touched could not be put back after a cancellation.
- **Result:** reviews of the queue, the API and the commands reported 30 problems, all corrected. All parts of `scripts/test.sh` pass with the race detector, and 350 random runs of the model of the queue.
- **Update:** the database gets a new version by itself. An older filebridge cannot open it any more.
- **Open:** the screens come with the next pull request.
- **Files:** `internal/queue/erase.go`, `doubts.go`, `internal/api/routes.go`, `internal/engine/core.go`, `cmd/filebridge/erase.go`, `internal/acceptance/erase*_test.go`

## 2026-12-25 11:34 — Emptying the trash from the web screens
- **Done:** the page "Trash" deletes the chosen entries for good, empties the trash of one connection or of all, and takes entries off the list that somebody else has deleted. The question before names how many things go, how large the files are, what is inside of them and goes too, and what stays. While something is being deleted, a line below the list says how far it is, and has a button "Stop".
- **Safe against a slip of the hand:** the focus is on "Keep it", and the button that deletes takes no click in the first half second. If the trash has changed since the question was asked, nothing is deleted and the question comes again with the new numbers.
- **Found on the way:** the browser test for moving and deleting was never run on CI, because its name was missing in a list. CI takes all of them now and fails if one is missing.
- **Result:** a review with a real browser reported 15 problems, all corrected. 649 tests of the screens, 17 in a browser with the fake engine and 5 with the program itself pass.
- **Next:** replacing files.
- **Files:** `ui/src/screens/trash/`, `ui/src/fake/trash.ts`, `ui/e2e/trash.spec.ts`, `internal/acceptance/browser_test.go`

## 2026-12-25 12:34 — A test that waited for ever, and a connection that was edited
- **Found (CI):** the part `programs` ended after 25 minutes without a result. A test holds back its server while disks are mounted. It counted them while the engine was still deleting beside them, a folder was gone in that moment, and the test ended with an error, but without letting the server go on. The end of the test then waited for the server.
- **Proof:** with a server that deletes slowly, the old test hangs in three of four runs, with 24 to 27 requests that wait (27 on CI). The new one passes in all four, and one that is made to fail ends by itself.
- **Done:** the count accepts what disappears meanwhile, and the server goes on when the test has ended. Three more tests wait for the disk now and not for luck: on a fast computer, two of them met the middle of a deletion in 17 of 182 tries, and in 30 of 36 now.
- **A real fault, found by a test that fails now and then:** after an edit of a connection, attempts with the old settings could go on counting, if the latest attempt had only just begun. Then the connection was refused, although the server answers.
- **Result:** the changed tests pass with the race detector, each at least twice.
- **Files:** `internal/acceptance/erasemounts_linux_test.go`, `erasefaults_test.go`, `internal/rcl/open.go`, `internal/testssh/testssh.go`

## 2026-12-25 12:46 — The temporary files of SQLite stay in memory
- **Found (CI, macOS):** a test kills the engine in the middle of a move, and afterwards a file of SQLite was in the folder of the system for temporary files. SQLite deletes such a file right after it has made it, but the kill came in between. It can hold parts of the tables, such as names of files.
- **Done:** the database keeps what it needs for a moment in memory (`temp_store`).
- **Also (CI, Linux):** the test with the disks, which had waited for ever, failed once more, now after 21 seconds and with the reason: it made its list while the server was still moving the first five folders. It waits for them now. With a server that is a little slow, the old test failed in five of nine runs, and the new one in none.
- **Open:** rclone makes an empty file there too, to measure how exactly the disk keeps times, and deletes it at once. The engine gets a folder of its own for such files with the next pull request.
- **Files:** `internal/state/state.go`, `internal/acceptance/erasemounts_linux_test.go`

## 2026-12-25 19:57 — Deleting for good, once more under the knife (#11, #12)
- **Found in #11 before the merge:** CI found a wrong answer to "is this folder closed?" through a link, which the permissions on the computer of the developer had hidden. Three more reviews and the two bots reported 22 problems. All are corrected, and 691 tests with files pass with real vsftpd, ProFTPD, Pure-FTPd, Apache and Samba.
- **Found in #12:** if a folder with a trash in it was moved and the answer got lost, the list could say afterwards that something in that trash is certainly at a place where it is not. An erase could then take it along without a word. Now each part of such a trash is remembered and asked for by itself, from the outside to the inside.
- **Proof:** a new random test (`TestDoubtModel`): a server that often gives no answer, and a user who goes on all the same. Its last fault was in 3 of 12,000 runs: a move that was tried again without an answer counted as the last one. After the correction, 12,000 new runs pass.
- **Accepted:** if a server moves a folder piece by piece and stops in the middle of a trash, the entry stays `unclear`. Nothing is deleted then.
- **Files:** `internal/queue/doubts*.go`, `erase.go`, `move.go`, `trash.go`, `internal/rcl/transfer/erase_*.go`

## 2026-12-25 19:57 — Tests that leave nothing behind, and a CI that is twice as fast (#14 to #17)
- **Found:** when a test ran into its time limit, the engines that it had started went on for hours, 22 of them at one time. On Linux they end with their test now, and `scripts/alone.sh` gives each part of the tests its own network, list of processes and disk in memory.
- **CI:** each test goes to the computer with the least to do, by how long the tests take; the packages of Ubuntu are kept between the runs. A run takes 8 minutes instead of 12.6, and all but one job are done after 5. The script fails if a share of the tests has no computer.
- **The slowest job (macOS):** the race detector was not the reason, as I had thought (402 seconds without it, 344 with it). It builds all of rclone for an S3 server each time, because no cache had that. It has one of its own now.
- **Tests that depended on luck:** ten tests gave a call only 300 milliseconds, wanted a pause of exactly 0, or took one of two answers that had both arrived. All of them wait for what they mean now. None of these was a fault of the engine.
- **Files:** `scripts/test.sh`, `alone.sh`, `ci-packages.sh`, `.github/workflows/ci.yml`, `internal/testssh/testssh.go`

## 2026-12-25 20:07 — Replacing a file on every kind of server
- **Done:** `queue.Files.Replace` gives an upload the name that a file has. The old file goes to the trash beside it first, and then the new one gets the name: two renames in one call, on this computer and over SFTP, SMB, FTP and WebDAV. Nothing asks for it yet.
- **Rule:** it looks at all three places before each step, so it goes on wherever the last call or the last engine has ended. Permissions and access lists of the old file go to the new one.
- **Tested, and not known before:** after the network is lost, the system goes on sending a rename for about 100 seconds, also after the engine has ended. If the same was sent again by then, the late one could put the new file into the place of the old one. So nothing is sent again until the server has answered for two minutes.
- **Samba:** version 4.20 and 4.21 move what a link leads to, and the library for SMB lets every rename replace a file. The engine sends its own rename now, asks for the path that the server has noted, and forbids it to replace anything.
- **Result:** two rounds of review found 13 problems in this part, all corrected. Real vsftpd, ProFTPD, Pure-FTPd, Apache, Samba and OpenSSH run in the tests.
- **Accepted:** servers with the library `github.com/pkg/sftp` look first and then rename. A file that another program makes in that moment is overwritten (section 11 of the design).
- **Files:** `internal/rcl/transfer/replace.go`, `files.go`, `waits.go`, `internal/rcl/smb_rename.go`, `rights*.go`, `internal/engine/own.go`

## 2026-12-25 20:07 — Copies that replace files: the queue, the API and the commands
- **Done:** `cp --replace` and `cp --update`, `on_conflict` with `replace` and `update`, and old versions as a list of their own in the trash (`trash --replaced`). An update copies what was changed later, or has another size at the same time, and finds out before the first file whether the target keeps times at all.
- **Rules:** only a file replaces a file. A row in the trash is written before the first rename, so the database names the place of both versions at every moment. If nothing certainly has the name, the complete copy stays, and the transfer waits.
- **Changed for scripts:** `cp` and `mv` end with 4 if something was only skipped. It was 1 before.
- **Found by reviews:** an erase of an old version could give its place to the entry of the new one; old versions that come back while the engine is killed could stay in doubt; a file that is saved twice in one second could be missed for ever. All 25 points are corrected.
- **Tests:** the engine is killed at every step and at random moments, answers are lost, and another program saves the same file all the time. With the real waiting times, twenty of these tests waited for two minutes each; the program for the tests waits for ten seconds.
- **Result:** 1,446 tests pass with the race detector and with real servers.
- **Update:** the database gets a new version by itself. An older filebridge cannot open it any more.
- **Files:** `internal/queue/replace.go`, `update.go`, `order.go`, `internal/state/schema.go`, `internal/api/`, `cmd/filebridge/`, `internal/acceptance/replace*_test.go`

## 2026-12-25 20:07 — Replacing files from the web screens
- **Done:** the choice beside the copy buttons has "replace it" and "replace it only if the new one is newer". It holds for the folder that is open on the other side, and not for the next one. The page "Trash" shows old versions apart from what was deleted, and empties one of the two lists.
- **Result:** 754 tests of the screens pass, and those in a real browser with the fake engine and with the program itself.
- **Next:** moving between two connections. The design is ready.
- **Files:** `ui/src/screens/files/`, `ui/src/screens/trash/`, `ui/src/fake/replace.ts`, `ui/e2e/replace.spec.ts`

## 2026-12-25 21:12 — What two reviews and the CI have found in deleting for good (#12)
- **A link on the way:** if the connection broke while a folder with a symbolic link was being deleted, an entry of the trash behind that link could fall out of the list, although its file was still there. The table `trash` keeps the place of the link now (`behind`), and what is behind it goes first if both are to go.
- **Half gone, although nothing was sent:** if another transfer found out just then that the password is wrong, a folder that nobody had touched could not be put back any more.
- **Only what the user has seen:** for things that are chosen one by one, the request says how many others go along (`holds`). If that turns out to be more while the question is open, nothing is deleted.
- **Found by the CI on macOS:** when something was deleted while the last thing of the same trash went for good, it could get a second trash beside the first one. Making and removing these folders wait for each other now.
- **Smaller ones:** the times of files come along from an older database; `forget` names what it has taken off; a list with 50,000 entries takes 1.3 seconds instead of 12.9.
- **Not changed, on purpose:** when a server cannot delete something for good, the command does not offer another try. The same try fails again, and the reason says what can be done.
- **Tests:** a fast run of `internal/rcl` needed more than the 28,000 ports of its network, and then a test server was nowhere to be found. It has 50,000 now, and says why it cannot listen.
- **Files:** `internal/queue/erase.go`, `trash.go`, `internal/rcl/transfer/trash.go`, `internal/state/schema.go`, `cmd/filebridge/erase.go`, `ui/src/screens/trash/`, `scripts/alone.sh`

## 2026-12-25 22:29 — Another try is no new choice (#12), and tests that failed at random
- **Another try of an erase** deletes only what somebody has chosen for exactly that. What an erase has found in the place of a deleted thing stays until it is chosen again, also if a second erase or a restore has asked for it meanwhile. As long as another transfer works there, the answer is `in_use`.
- **Races in the program:** the disk of a folder that goes just when somebody asks for it; two hashers that are shut down at once, because rclone looks into a table without a lock; and what a lost FTP connection still does while the trash is tidied up.
- **Tests:** six of them failed now and then, because they waited for luck, for a free port or for a client that the engine did not know yet. Each cause is known now, and each test was repeated 24 to 360 times after the correction.
- **Lesson:** a new test is repeated with the race detector before it is committed. The one about the disk passed without it, and failed most of the time with it.
- **Files:** `internal/queue/service.go`, `internal/rcl/mount.go`, `open.go`, `internal/rcl/transfer/erase_ftp.go`, `cmd/filebridge/process_test.go`

## 2026-12-25 23:47 — What cannot be taken away is said before the copy
- **Done:** a question for a move to another connection that goes the way of a rename and changes nothing. It says whether the server can give things another place, whether it would move what a link leads to, and whether a disk is mounted in the thing. Lists name the links that lead nowhere, and an FTP server says the time of a single file.
- **Tested** on OpenSSH, Samba, Apache, vsftpd, ProFTPD and Pure-FTPd: a file keeps its size and time when it goes to the trash, and a folder its names, kinds and sizes. The rest relies on that.
- **Files:** `internal/rcl/transfer/move.go`, `trash.go`, `internal/rcl/listing.go`, `ftp_connection.go`, `smb_rename.go`, `internal/engine/own.go`

## 2026-12-25 23:47 — Moving to another connection: the queue, the API and the commands
- **Done:** `mv` works between two connections. Everything is copied and verified, and then the originals go to the trash beside them, a folder as a whole or not at all. They stay there until somebody deletes them for good (`trash empty --transfer ID`), and until then `transfers restore ID` puts them back.
- **Rules:** three looks before an original goes and one after it. A rename without an answer is only asked about. An erase compares each original with what the last look has seen, and leaves what somebody has to look at, however often a script runs. Where filebridge cannot delete, it looks all the same before it tells anybody to delete by hand.
- **Found by two rounds of reviews and the random test:** more than 50 points. The worst ones let an erase take the only version of a file: a file in a chosen folder was not compared, a server hid something for one request, a list had no times, and a file that was about to be copied once more counted as copied. Two erases never ended. All of it has a test now, or is in the list of accepted risks.
- **Result:** 498 tests of the queue pass, and 9,900 random runs of the last version. With the built program: names of every kind, links, mounted disks, a full target, cut connections, an engine that is killed, and programs that write into the originals all the time.
- **Changed for scripts:** `trash empty` ends with 4 if nothing has failed, but something stays because another transfer works with it or somebody has to look at it.
- **Update:** the database gets a new version by itself. An older filebridge cannot open it any more.
- **Next / open issue:** over SFTP, a link in an original is looked at as what it leads to, so work in that place makes the original count as changed.
- **Files:** `internal/queue/original.go`, `erase.go`, `order.go`, `internal/state/schema.go`, `internal/api/`, `cmd/filebridge/mv.go`, `erase.go`, `internal/acceptance/between*_test.go`

## 2026-12-25 23:47 — Moving to another connection from the web screens
- **Done:** the button "Move to ..." works between two connections. The line below the panes says where the originals are, puts them back with one key, and deletes them for good after a question. If somebody has to look at one first, it leads to the trash instead. No text says that an original is where it was as long as nobody knows that.
- **Result:** 927 tests of the screens pass, 21 with the fake engine in a real browser, and one that goes through a whole move with the program itself.
- **Next:** signing in to online services, and importing connections from rclone and SSH.
- **Files:** `ui/src/screens/files/`, `transfers/`, `trash/`, `ui/src/fake/originals.ts`, `ui/e2e/between.spec.ts`

## 2026-12-26 19:38 — Design: object stores, S3 first
- **Done:** `docs/design/objects.md` says how S3 buckets get what connections with folders have: delete, put back, delete for good, rename, move, new folders. It has the contract for the queue, the tables (version 6), the errors, the tests and a plan for five parts that are built side by side.
- **Decisions:** where a bucket keeps versions, a deletion only hides, and copies nothing. Everywhere else each object is copied, and no original goes before all copies are proven. A list of the service decides what has happened, never an answer.
- **Result:** the types and the migration were built and run in a copy. Trials with a small server: the order of versions can be read, and 200,000 random rounds of hiding, putting back and erasing lost nothing.
- **Next / open issue:** nobody has asked a real service or MinIO yet, and the check of a connection cannot say beforehand whether a server keeps conditions.
- **Files:** `docs/design/objects.md`, `docs/design/engine.md`

## 2026-12-26 19:55 — A disk that goes in the first moment of a move
- **Found (a test that failed once in about twenty runs on a busy computer; also in `main`):** if the disk of the target went away while the first files of a move were at work, up to eight of them failed with "does not exist", and only the others waited for the disk.
- **Reason:** the place of the disk is written down when a move is made, but only for the built-in connection. For a connection that the user has made for a folder of this computer, which is the only kind on Windows, the first file wrote it down, and seven others had begun before.
- **Worse, and never seen:** if such a move had to wait, and its disk was unmounted meanwhile, the files would have gone to the empty folder below the mount point. A new test shows that.
- **Done:** the queue asks whether a connection leads to a disk of this computer, and not whether it is the built-in one. For servers, a step that finds no folder looks whether another one has seen it.
- **Result:** both new tests fail without the correction. 210 repeated runs of the old one pass on four processors, where it had failed in one of twenty.
- **Files:** `internal/queue/move.go`, `target.go`, `internal/rcl/open.go`

## 2026-12-26 20:02 — Design: object stores, corrected after three reviews
- **Done:** three reviews tried to break the design, and `docs/design/objects.md` has the corrections. Another try after the seal goes on with the same relocation, and a new one has a name of its own in the trash. After a deletion without an answer every server gets two minutes. Only copies that this engine has sent count as its own. Every bucket is tried out before the first change.
- **Decisions:** refused with a clear text: moves into another bucket, and deletions by versions if the key could not take a marker away again. Accepted and written down: a bucket whose versions are suspended later, and what a copy on the server loses.
- **Result:** a model of the corrected rules lost and hid nothing in 20,000 random rounds for each of four settings; without the wait, or with the old place in the trash, it does. The contract and the migration were built in a copy.
- **Next / open issue:** nobody has asked a real service or MinIO yet. Two computers that rename the same folder at once can still lose files if one of them ends at the wrong moment.
- **Files:** `docs/design/objects.md`

## 2026-12-26 22:27 — A file that grows right after it was sent
- **Found (a test that failed once under load; also in `main`):** if somebody wrote into a file just after its last byte was read, and the target was an object store, the upload ended with an error although the store had the whole old version. Nobody knew that it was there.
- **Reason:** the HTTP library looks for the end of the file once more after it has sent everything, and rclone reports a change that it sees then.
- **Done:** after its end, a file is not read again. The comparison at the end of each copy finds such a change anyway, and takes the old version away again.
- **Result:** the test failed in 7 to 21 of 2,400 runs on few processors, and in none of 2,345 with the correction. A new test needs no luck.
- **Files:** `internal/rcl/transfer/source.go`

## 2026-12-26 22:43 — A port that belongs to another test a moment later
- **Found (the CI of `main`, and once on this computer two days ago):** a test ended with "some connections did not close in time", 20 seconds after everything else was done.
- **Reason:** when the server of a test has closed, its client tries once more. If the system has given the port to the server of another test by then, and that one does not speak SSH, the two wait for each other for minutes. With a stranger who takes the port on purpose, the same test fails with the same words after the same 21.82 seconds.
- **Done:** the servers for SSH and FTP keep their port until the tests end, without listening there. The client is refused at once.
- **Lesson:** the program was right. But the first time, nobody could say why, and a test that fails without a reason is not finished.
- **Files:** `internal/testssh/port_unix.go`

## 2026-12-26 22:50 — An answer that nobody has heard
- **Found (the CI of #18):** a call to replace a file gives up while the server is silent, and its work goes on. If that came to its end before anybody asked again, the next call did not know the upload any more. It took it for one of the engine before this one, and waited up to two minutes for what that engine could have sent. Nothing went wrong, but it was in vain.
- **Done:** an upload whose last answer nobody has heard is remembered until the next call.
- **Result:** the test asks in both orders now, and the second one fails each time without the correction.
- **Files:** `internal/rcl/transfer/files.go`, `upload.go`

## 2026-12-26 23:03 — Object stores: deleting by versions, putting back, and deleting for good
- **Done:** where a bucket keeps versions, a deletion sets a marker on each object, and the way back takes it away or copies the version beside what is newer. Deleting for good works for both ways: for what markers hide, and for what was copied into the trash. The S3 server for the tests can behave like other servers: exceptions from the versions, missing rights, locks, archives, poor lists, and requests that hang or come late.
- **Decision:** other than the design says, a question about an erase waits until a request without an answer cannot arrive any more, two minutes at most after the server answers again. A version keeps its id when it is put back, so a late request would delete for good what the user has just got back.
- **Result:** a random test with faults, crashes and other writers. It and some attacks by hand have found five errors in the first version, which are corrected and have tests of their own.
- **Next / open issue:** it works on a stand-in for the bucket until the parts are joined. If another program brings a file back between the list and the request that deletes it for good, it goes all the same, because S3 has no condition for that. The S3 library can cut off the answer of a very fast server; the stand-in goes around that, and the real requests need the same.
- **Files:** `internal/rcl/transfer/hide.go`, `erase_store.go`, `erase.go`, `internal/s3test/`

## 2026-12-26 23:12 — What two reviewers have found in the replacing of files
- **Folders:** with strange `XDG` variables, the folder for temporary files could have the connections in it, and the engine empties that folder when it starts. It refuses to start now. Two engines with different settings could also share one state folder, with one list of transfers. That folder has a lock of its own.
- **Permissions over SFTP:** the new version of a private file was open for a moment before it was closed for others, and whoever opened it then could read what came later. It is made in a folder that only the user can enter now. Changes go to the open file and not to its name, because somebody could put a link there that leads to a private file. If a server says yes to a change of the group and does nothing, that is seen.
- **Answers:** a wait for the end of a lost deletion begins also if the server answers with a refusal; before, it never ended. A folder that nobody may look into does not say any more that a file has arrived there. A link on ProFTPD is not taken for a file if the server refuses the list. If the first rename has taken more than ten seconds, a small file is proven again before it gets the name.
- **SMB:** if a folder had `[` in its name, the search for a second spelling of a file could look into another folder.
- **Moves:** the question whether something may be moved could wait ten minutes for a dead network drive in the first part of this work (#18), because its limit of three seconds was only in the second one.
- **Not done:** one request in place of a list for each file over FTP. That is about speed, and in the plan.
- **Result:** each correction has a test that fails without it.
- **Files:** `internal/rcl/rights.go`, `replace.go`, `ftp_connection.go`, `internal/rcl/transfer/`, `internal/engine/engine.go`, `internal/home/home.go`

## 2026-12-26 23:21 — Object stores: another place by copying
- **Done:** `Relocate` renames, moves, deletes and puts back in S3 by copying each object, and `Store`, `Size`, `NewFolder` and `Conditions` answer. The requests are our own, go through the client of rclone, and each one is sent once. A try-out finds out before the first change what a server ignores and what the key may not do.
- **Found with the tests:** where versions are suspended, every new object has the id `null`, so a late deletion by that id could take the next copy. An old copy goes by its ETag there. And the id of a copy in parts was forgotten when the service had no time to end it.
- **Decisions:** a server that refuses a condition counts as one that ignores it. A round of copies ends after 32 requests in a row without an answer. A copy without an answer makes the call wait on every server that ignores conditions, also for the trash.
- **Result:** in thousands of random rounds, others wrote and deleted, requests were lost or late and the engine ended, and nothing was lost. The S3 server of rclone works too.
- **Next / open issue:** nobody has asked a real service or MinIO yet, and nothing has tried a bucket in another region. rclone ends a request after five minutes without an answer, so a copy cannot be silent for longer.
- **Files:** `internal/rcl/s3.go`, `internal/rcl/transfer/store.go`, `store_s3.go`, `relocate.go`

## 2026-12-26 23:26 — Four tests that knew only Linux
- **Found (the CI of #18, on macOS):** the port that a closed test server keeps refuses a client at once on Linux. On macOS it gives no answer at all, so the client waited for its whole time limit, and two tests failed. Two new tests needed a disk that tells `a.txt` and `A.TXT` apart, and a system where a file does not always have the group of its folder.
- **Done:** the port is kept only on Linux. Elsewhere, another test can get it again, which is rare. The two others know both habits.
- **Files:** `internal/testssh/port_linux.go`, `port_other.go`, `internal/rcl/transfer/replace_late_test.go`, `replace_rights_test.go`

## 2026-12-26 23:46 — The second round of the review: servers that are strict or say less
- **Found:** the way to keep the new version of a private file closed over SFTP asked more of a server than replacing does. Some refuse names that begin with a dot, and some let nobody delete anything. And whoever compares two answers about a file has to know that a server can leave the mode and the owner out of one of them.
- **Done:** the folder is called `fb-<id>.new.partial`. If the first file cannot be deleted, it goes into that folder and stays there. An open file is compared by its kind, its size and its time.
- **Also:** if the connection is lost while the engine asks whether a folder answers at all, the transfer waits, and that does not count as a refusal.
- **Result:** each correction has a test that fails without it.
- **Files:** `internal/rcl/rights.go`, `internal/rcl/transfer/move.go`, `internal/queue/order.go`

## 2026-12-27 00:10 — The third round of the review of #18: what a server does not say
- **Found:** a server can leave the mode and the owner out of its answer about a file. A missing group looked like a change that had failed, and a missing mode like a file that is open to nobody, so the new version could end closed for people who could read the old one. And after a cut upload, the clean-up went through a link that another account could have put in the place of its folder.
- **Done:** if one answer says less, the other one is asked for. What nobody knows is not copied to the new file. The clean-up follows no link, and the names in that folder have the id of the upload.
- **Result:** each correction has a test that fails without it. These corrections come with the next pull request.
- **Files:** `internal/rcl/rights.go`, `internal/testssh/testssh.go`

## 2026-12-27 01:44 — The last look of both reviewers at #18
- **Found:** the last three corrections for #18 were only in the next pull request, and one of them can be needed without it: the clean-up after a broken upload followed a link that somebody else had put there. The second reviewer had seen only the first version.
- **Done:** all of them are in #18 too, and both reviewers were asked again. An FTP server that knows facts about one file is asked for that file; before, the whole trash was listed twice for each replaced file, while its name was free.
- **Not changed:** what nobody can see over SFTP (access lists), and a second look at large files after a slow rename. The design says why.
- **Result:** the tests of the server code pass with the real FTP servers, Samba, Apache and OpenSSH, and the new ones fail without the corrections.
- **Files:** `internal/rcl/{ftp_connection,replace,rights}.go`, `internal/rcl/transfer/replace.go`, `docs/design/engine.md`

## 2026-12-27 01:52 — Real file servers with passwords, TLS and few connections
- **Done:** tests with the built program against eight servers: Samba signed and encrypted, Apache over HTTP and HTTPS, vsftpd and ProFTPD with explicit and implicit TLS. They copy, rename, delete, put back and delete for good, also when the server is killed in the middle of a file.
- **Found and corrected:** uploads over FTP with TLS 1.3 broke, because rclone closed the connection of a file before the server had read its end. A server that takes no more connections looked like a wrong password (ProFTPD) or like broken encryption (vsftpd), so transfers waited for the user. After a restart of an FTP or SMB server, the first four lists failed. A WebDAV server that takes only Digest is named now.
- **Open:** an SSH server that ends every session at once is sometimes called unreachable. vsftpd is tried without a password, because it needs root for one. A certificate that nobody has signed has to be trusted by the computer.
- **Files:** `internal/rcl/transfer/ftp_upload.go`, `internal/rcl/dead.go`, `internal/rcl/errors.go`, `internal/acceptance/guardedservers_linux_test.go`, `scripts/ci-packages.sh`

## 2026-12-27 03:23 — A long list that jumped under the pointer
- **Found:** a browser test failed now and then. While a copy puts old versions into the trash, their list was read again only as far as the row under the pointer. If that was the last one of a page, the list ended there and jumped, and a click hit another row.
- **Done:** the rows below it are read too, and so is a row that somebody points at only while the list is being read.
- **Result:** two tests fail without the correction, and the browser test passes 60 times in a row.
- **Files:** `ui/src/engine/pages.ts`, `ui/src/screens/transfers/items.test.ts`, `ui/e2e/fake.spec.ts`

## 2026-12-27 04:07 — The last rounds of the review of #18: permissions after a copy that ends otherwise
- **Found:** where a server does not say who could use the old file, nobody was told. A copy that replaced nothing in the end, because the old file had gone meanwhile, kept the permissions of that file. And if a change of the permissions stopped halfway, the engine could give back what was not true any more.
- **Done:** the transfer warns that more or fewer people can perhaps use the new file, and only if one was replaced. A copy that replaces nothing has the permissions of a new file. What the engine knows about them is forgotten before each change that can stop halfway.
- **Also:** if something else has the name of the new file, the transfer says only what is certain about it.
- **Result:** each correction has a test that fails without it. #18 is merged, and the CI of `main` passes with it.
- **Files:** `internal/rcl/rights.go`, `internal/rcl/ftp_connection.go`, `internal/rcl/transfer/replace.go`, `internal/queue/replace.go`

## 2026-12-27 04:59 — Three pull requests read line by line before the reviewers
- **Done:** five have read the pull requests for replacing files and for real servers side by side, and proved each finding with a test. Together with those of the two reviewers of #19, that were 33 things to correct.
- **Two could lose something:** an old version of which nobody knows whether it is in the trash went off the list when somebody deleted it while its disk was not mounted; and if the engine ended in the middle of a look at its database, the new copy of a cancelled replacement was deleted although the old file was in the trash.
- **Others in the queue:** a chosen file that cannot be read keeps its name free; after a retry, an update knows which of two sources has a name, and copies no folder into itself through a link; one bad answer about a disk does not leave out all files there; "resume" also ends the pause of a copy that waits for its name.
- **Also:** new names of folders are all listed by `filebridge transfers ID`, and some texts for people were not true in every case. The entries about the real servers and about the list that jumped belong to #20 and #21. They are here because three branches cannot all add to the end of this file.
- **Result:** each correction has a test that fails without it. All 422 tests of the queue pass with the race detector.
- **Files:** `internal/queue/`, `internal/api/routes.go`, `internal/rcl/transfer/replace.go`, `cmd/filebridge/transfers.go`, `docs/design/engine.md`

## 2026-12-27 05:33 — Five rare cases in the corrections of #19
- **Found (by the reviewer):** if somebody asks for another try while a whole connection is being read, its file could still take the name of the chosen one. Two folders whose names differ only in the case of a letter such as Ä were not seen as the same after an error. A local connection that follows links said that a link had changed. A whole connection was listed as if it had a new name, and that list had states that only the queue knows.
- **Also:** a test at the terminal failed once in the CI. The read of a password from the test before was still waiting, and it can take what is typed at the next terminal, because it knows only a number. That test waits for its end now.
- **Result:** each correction has a test that fails without it. All 424 tests of the queue pass with the race detector.
- **Files:** `internal/queue/plan.go`, `schedule.go`, `move.go`, `service.go`, `cmd/filebridge/transfers.go`, `cmd/filebridge/terminal_linux_test.go`

## 2026-12-27 12:55 — A test that hung for minutes, and folders with a slash in their name
- **Found (CI):** a test of an FTP server got no answer for 270 seconds. The tests looked for a free port for Apache, and let it go before Apache had started. In that moment the FTP server of another test got it, and gave a list to the client that was waiting for Apache. Done on purpose, that takes the same 270 seconds.
- **Done:** such a port stays taken until the tests end, and only the program that is told this port can use it. Tried with all other ports of a small network taken: the system gave none of 50 such ports to anybody else.
- **Found (by a reviewer):** two folders with a ／ in their name, which some servers write in another way, were not seen as the same after an update. So a file of the second one could take the place of an unchanged one of the first. Another finding was wrong, and has a test now that shows it.
- **Result:** the corrected rule has a test that fails without it. All 425 tests of the queue pass with the race detector.
- **Files:** `internal/testssh/port_linux.go`, `internal/rcl/transfer/erase_apache_test.go`, `internal/queue/schedule.go`

## 2026-12-27 13:12 — Uploads to MinIO that never ended
- **Found:** the built program was tried with five object stores that people run themselves. With MinIO, most uploads hung. It locks a name from the start of an upload with a condition until its end. Right before the last bytes, the engine looked once more whether the name was still free, and so each waited for the other.
- **Done (#20):** the upload goes on if there is no answer after two seconds, because the server keeps the condition for the name itself. After the first one that succeeds, the engine does not ask there any more.
- **Result:** a server that locks names in the same way makes the test fail without the correction. With a real MinIO, files of 12 MB and trees of 1,500 files arrive.
- **Files:** `internal/rcl/transfer/upload.go`, `internal/rcl/door.go`, `internal/rcl/transfer/upload_lock_test.go`

## 2026-12-27 13:27 — Signing in to services: the engine and the commands
- **Done:** `connections add`, `sign-in` and `change` sign in to Google Drive, OneDrive, Dropbox, Box and twelve more services in the browser, and ask what iCloud Drive, Internxt, PikPak, Seafile and SugarSync want to know. A connection is a draft until the last answer.
- **Rules:** nothing is saved before the end. Every server that would get the sign-in because an option names it is shown before a page opens. A sign-in that has ended lets transfers wait for the user; a service that is only busy or in trouble does not.
- **Found by reviews:** a service that gives the same token again lost the sign-in; a wrong passphrase was saved for an SSH connection that had worked; a page of a hotel or a proxy counted as a refusal.
- **Result:** two rounds of reviews of this and the import reported 106 problems, many of them twice, and all are corrected or were shown to be none. All parts of `scripts/test.sh` pass with the race detector (400 seconds).
- **Open:** never tried with a real service, because that needs accounts.
- **Files:** `internal/rcl/questions.go`, `internal/rcl/signin/`, `internal/rcl/oauth_errors.go`, `internal/connection/drafts.go`, `internal/testcloud/`, `cmd/filebridge/signin.go`

## 2026-12-27 13:27 — Signing in to services from the web screens
- **Done:** *Add connection* opens the page of the service, waits for the answer and asks its questions. *Sign in again* is next to a connection, in a transfer that waits and in a folder that cannot be opened, and also takes another client ID.
- **Rules:** a sign-in survives a reload, because its draft stands in the address. If the settings name another server for it, the button works only after a tick.
- **Result:** 1020 tests of the screens and 30 in a browser pass.
- **Files:** `ui/src/screens/connections/`, `ui/src/engine/signin.ts`, `ui/src/fake/drafts.ts`

## 2026-12-27 13:27 — Taking connections over from rclone and SSH: the engine and the commands
- **Done:** `filebridge import rclone` and `import ssh` show what is in `rclone.conf` and `~/.ssh/config`, where each entry leads and what is left out, and save the chosen ones, all or none. The files are only read.
- **Rules:** no program that a file names is ever started. What makes a connection less safe stays behind. What leads to the same place as a saved connection is not taken twice, so a script can run each week.
- **Result:** the reader of ssh gives the same as `ssh -G` for 21,000 random files, and that of rclone the same as rclone itself for 200,000.
- **Open:** servers behind a `ProxyJump` and connections that are built on others, such as `crypt`, are refused with a reason. Both come later.
- **Files:** `internal/imports/`, `internal/policy/imports.go`, `cmd/filebridge/import.go`

## 2026-12-27 13:27 — Taking connections over from the web screens
- **Done:** *Connections → Import* finds both files by itself or takes one from another computer, asks for a passphrase once for all servers that use the key, shows the keys of servers with their fingerprints, and checks the new connections at the end.
- **Result:** 1097 tests of the screens and 38 in a browser pass, also at 360 pixels and with the keyboard alone.
- **Next:** servers behind another SSH server; renaming and deleting in object stores.
- **Files:** `ui/src/screens/connections/Import.tsx`, `ImportPreview.tsx`, `imports.ts`, `ui/src/fake/imports.ts`

## 2026-12-27 13:30 — Moves between two connections, read line by line before their pull requests
- **Done:** four have read this part side by side and found 38 things, each with a proof. Four others have corrected them, each in a working copy of their own.
- **Three could lose something:** the numbers and the time of an original were those of an earlier try; whoever took an original off the list that may have the only version of a file could still delete the folder around it with "empty the trash"; and a question that was open deleted a thing of which something new had been found out meanwhile.
- **Others:** another try with something at both places led nowhere; many originals made each search slow (6.2 ms for 50,000, now 0.06); a list of the trash that failed once was not read again; one test would always have failed on macOS, because its disk refuses names that are no UTF-8.
- **New in the API:** `POST /v1/trash/erase` takes `problems`, which is what the user has read about the chosen things. If the engine knows something newer, nothing is deleted.
- **Result:** each correction has a test that fails without it. 1,200 random runs in which somebody also takes things off the list lose nothing; without the protection, four of them do.
- **Files:** `internal/queue/original.go`, `erase.go`, `trash.go`, `cmd/filebridge/`, `ui/src/screens/{files,transfers,trash}/`, `docs/design/engine.md`

## 2026-12-27 13:58 — Signing in to services, read line by line before its pull requests
- **Done:** three have read this part side by side and found 25 things, each with a proof. Three others have corrected them, each in a working copy of their own.
- **Two could give something away:** an option such as the `tenant` of OneDrive became a part of the address of the sign-in, so settings that somebody passes on could let a stranger's program in; and addresses that carry a key of their own, as for each upload to SharePoint, got into errors, the database and the log. Now no option can bring another server, path or parameter into such an address, and everything behind the question mark of an address is hidden.
- **Others:** a sign-in that somebody had cancelled could still count; of two windows, the token of one was saved with the client id of the other; ended sessions of iCloud, OpenDrive and Seafile begin again by themselves, once; services that are only busy let their files wait; a new key without a passphrase left the connection unusable.
- **Result:** each correction has a test that fails without it. 1,173 tests of the screens pass, and those of the engine with a made-up service. Never tried with a real one.
- **Files:** `internal/policy/transport.go`, `internal/redact/addresses.go`, `internal/rcl/sessions.go`, `internal/rcl/oauth_errors.go`, `internal/connection/drafts.go`, `ui/src/screens/connections/`

## 2026-12-27 16:13 — What the review of the real file servers found
- **Found (review):** the last look at a name could be given up at a server that is only slow, and one slow answer turned it off for all later uploads. A file that somebody else had just stored could be replaced, for certain with chunker, which gives the name with a copy that has no condition.
- **Done:** the engine goes on without that look only if the server answers about another name and not about this one, which is a lock. It believes that for good only if a late answer shows its own new file.
- **Also:** `shut_timeout` counts for the whole end of an FTP upload with TLS, also above five minutes and for `off`. A WebDAV server that takes only Digest is named as that also if the connection has a root. Three tests do not depend on the speed of the computer any more.
- **Result:** the tests of `internal/rcl` and `internal/rcl/transfer` with the race detector and those with real servers pass; the new ones fail with the old code.
- **Files:** `internal/rcl/transfer/upload.go`, `internal/rcl/transfer/ftp_upload.go`, `internal/rcl/dav_digest.go`, `internal/rcl/guard.go` | **PR:** #20

## 2026-12-27 16:26 — Taking connections over, read line by line before the pull requests
- **Done:** two have read this part and found 17 things, each with a proof; two others have corrected them.
- **Two could show a password:** the preview showed the password in an address that can be read in two ways, and the end of one import left the passwords of the next preview in the engine.
- **One doubled everything:** two windows or two scripts with the same file saved every connection twice. All chosen entries are compared with the store again right before the save, under one lock. Three imports of 300 servers at once give 300 connections.
- **Others:** a key file on a dead disk held the import up without a limit; the SSH agent was offered for keys that it does not have; the key of a server was offered although ssh or rclone would refuse it; a server that was left out was ticked again after a new look at the file.
- **Result:** each correction has a test that fails without it. All tests of the import, the commands and the screens pass.
- **Files:** `internal/imports/`, `internal/connection/`, `cmd/filebridge/import*.go`, `ui/src/screens/connections/`

## 2026-12-27 17:59 — Three tests that failed once on a very busy computer
- **One was a fault of the program:** if an FTP server deletes the folder of an operation in the trash and the connection is lost at that answer, the next try found the folder gone and gave up, so an empty `filebridge-trash` could stay. Now it looks at the trash around it too. The old program failed in 4 of 893 runs, the new one in none of 822.
- **Two were faults of the tests:** one moved the trash to a place that is less deep, so a link in it led out of the test; the other gave the short limit for calls that should time out also to those that should work.
- **Also:** the FTP server of the tests does the rest of what it has read before it closes a lost connection, as real ones do. 13 tests of slow servers do not depend on the speed of the computer any more.
- **Files:** `internal/rcl/transfer/erase_ftp.go`, `internal/rcl/open_test.go`, `internal/rcl/transfer/ftp_test.go`, `internal/acceptance/erasefaults_test.go`

## 2026-12-27 23:53 — Six tests that depended on the speed of the computer
- **Found** in complete runs with a load of up to 330, and each explained: none of them was a fault of the program.
- **Corrected:** the test that edits originals during a move has one that is edited exactly when its rename comes; the one about somebody else's file during an upload lets that file appear at once, also if the same request comes twice; the one of `filebridge ui` waits for what it says after it has started the browser; questions in the browser tests are answered with a key, and the fake engine stands still at a step that somebody wants to look at.
- **Files:** `internal/acceptance/betweenfaults_test.go`, `internal/rcl/transfer/direct_test.go`, `cmd/filebridge/terminal_linux_test.go`, `ui/e2e`

## 2026-12-27 23:53 — Object stores: a copy that comes when everything was taken back
- **Found** by a random run of `TestTroubleInAnObjectStore` (seed 11023983673819660248, 4 of 16 runs): if the answer to a copy was lost and the move was given up, the copy could still come, stayed as one more file, and nobody said so. No file was lost.
- **Now** a warning says it: `"new" can still get a copy of "z" in the next minutes, because the service has not answered.` (`TestUndoSaysWhatCanStillCome`, which fails without it.)
- **Also:** the acceptance test knows what a failed deletion has left in the trash and says so, and a slow computer may have counted only a part of a large folder after ten seconds.
- **Files:** `internal/rcl/transfer/relocate.go`, `internal/acceptance/objectfaults_test.go`, `docs/design/objects.md`

## 2026-12-28 04:59 — What the reviewers of #11 to #19 were still right about
- **Found:** every note on the merged pull requests that still looked open was checked again, and 17 of them are corrected here. The worst one: rclone sends a lost question again by itself, so a server that was away between the proof of a copy and its last rename only seemed to be slow. If it had lost a part of the file, the copy still counted as verified, on every kind of server.
- **Done for copies:** if more than ten seconds have passed since the proof when the last rename has ended, the file is read once more under its name. If it is not the copy any more, the item is `failed` with `changed`, and the file stays for the user to look at, whatever the rule is. Another try of an update or of a copy with `--skip-existing` leaves it as it is, because it would count as unchanged or as a file that exists already. The same is so if nobody can look whether the copy has its name, or read it there, or if the connection cannot be opened any more. If the server says that the copy has its name but does not show it, or only a part, nothing is copied a second time before the next look, and after the last one it is `changed` too.
- **Done for the trash:** whoever deletes a folder for good reads first what an erase has found to be new inside of it, or the engine refuses, except with `--yes`. Each time that an erase finds something new, the entry gets another short `mark`, and the clients send back the marks that the user has seen. So an older question does not count for a third version, and thousands of entries fit into one request. What was found has columns of its own in the database (migration 5) and stays until the entry is gone, also if nobody could look at the thing afterwards or a later restore has failed. The page Trash still sends only what was chosen. A retry takes no folder for a link. If the user can remove the reason of a refusal, the retry is offered. With `--home`, the folder that the engine empties at its start is called `filebridge-tmp`, because a `tmp` there can belong to somebody else.
- **Also:** "Stop" promises nothing about a deletion that has begun, a hidden title takes the focus from nobody, and the browser, the keyring and the FTP servers end with tests that are killed. README.md names a loss that only the design had named: over FTP and on some SFTP servers, what another program saves under the name of a file just while that is replaced.
- **Result:** each correction of the program has a test that fails without it. All tests of the queue pass with the race detector. Those of the servers, the programs and the screens pass too, also joined with #20 and #21.
- **Open:** over SFTP, a private new file and its folder are closed by their names, so a link that somebody puts there in that moment is followed. That waits for a branch that replaces this code.
- **Files:** `internal/rcl/transfer/{upload,verify,replace}.go`, `internal/queue/{copy,erase,replace,service,trash}.go`, `internal/state/schema.go`, `internal/home/home.go`, `cmd/filebridge/erase.go`, `ui/src/screens/trash/news.ts`, `ui/src/lib/focus.ts`

## 2026-12-28 13:20 — Connections that are built on another one: the contract, with alias and combine
- **Done:** one layer in the engine leads every call to the connection whose server has a place, and turns names, paths, sizes and errors back. Volumes, walks, old versions, new files and the queue all go through it. Folders of other connections, and several folders side by side, can be made with `POST /v1/connections`; encrypted folders cannot yet.
- **Decided:** what each thing that was built after the design does with such a connection, in `docs/design/lenses.md`, "What came after this design".
- **Found:** a hash of what the server has stored would have been compared with one of the plain file for everything that programs save, so a receipt has both; half a head of a new, empty encrypted file could never be opened, so such a file gets its name only when it is whole; and a copy on this computer must not wait for a locked store only to ask whether it goes past an encrypted folder.
- **Versions:** the file of the connections has 4, the database 11.
- **Result:** the whole suite in `internal/acceptance` passes through an alias and through a part of a combine (`FILEBRIDGE_LENS`), also with mounted folders.
- **Next:** five parts side by side: names and bytes, the layer, the queue, connections and commands, screens.
- **Files:** `internal/rcl/lens/`, `internal/rcl/look.go`, `internal/engine/{through,sealed}.go`, `internal/connection/bases.go`, `internal/queue/files.go`, `internal/{store,state,wire,policy,names}/`, `docs/design/lenses.md`

## 2026-12-28 14:45 — Servers behind another SSH server: the engine and the commands
- **Done:** an SSH connection can name another one in `jump`, as with `ProxyJump` in SSH, also several in a row. The engine signs in to each server on the way itself and gives rclone a SOCKS server on this computer. A server that only leads to others is of the new type `ssh`.
- **Rules:** the key of each server is asked for, from the outside in, and no server gets a password before. An error names the server that it is about. A server that others need cannot be deleted before them.
- **Safe with older versions:** as soon as a connection has a `jump`, the file of the connections has version 2, so an older engine cannot connect directly by mistake.
- **After a review:** nothing waits without an end for an SSH agent, a hanging disk or a frozen server, and nobody is asked twice. A server that wants a one-time code is named, and what it has refused is remembered for 30 seconds.
- **Result:** tested with real OpenSSH servers, also with one that is killed or frozen during a copy and during a rename.
- **Open:** one-time codes at a server on the way; FTP, WebDAV, S3 and SMB behind one.
- **Files:** `internal/rcl/way/`, `internal/rcl/jump.go`, `internal/connection/`, `internal/queue/gate.go`

## 2026-12-28 14:45 — Servers behind another SSH server: taking them over from `~/.ssh/config`
- **Done:** `ProxyJump`, and a `ProxyCommand` with `ssh -W` or `nc`, are read as ssh reads them. The servers on the way come over too, all or none, or a saved connection is used for them.
- **Rule:** a word that filebridge does not know blocks the entry and everything behind it. No program is started.
- **Result:** random files give the same ways as `ssh -G`.
- **Files:** `internal/imports/`, `internal/imports/sshconfig/jump.go`, `cmd/filebridge/import.go`

## 2026-12-28 14:45 — Servers behind another SSH server: the screens
- **Done:** the form has *Reach it through*, and can add the other server without being left. The keys on the way are asked for one after the other, and each question says which server it is about.
- **Also:** a password that is wrong at a server on the way is corrected there, and not at the connection that somebody has just opened.
- **Files:** `ui/src/screens/connections/Through.tsx`, `ui/src/engine/jump.ts`, `ui/e2e/fake.jump.spec.ts`

## 2026-12-28 14:50 — Encrypted folders: the layer, and uploads that are sealed on their way
- **Done:** a copy into an encrypted folder is sealed while it is read, and the backend of the target gets no hash, no type and no range of the plain file. After a lost answer from an object store, the copy that is there is found again. Volumes read an encrypted file from every position, also through two passwords, and a new empty file has its head.
- **Found:** between the look at a password and the first file somebody could enter another one, and the file was sealed with the one before; a name that can be read has two forms at the server, which sees no reason to refuse a file beside a folder with the same name; `Has` said that something is not there although the password was wrong.
- **Result:** programs that save in a volume of an encrypted folder, and transfers with the trash over SFTP and S3 in `internal/engine/sealed_front_test.go`. With a wrong password, nothing at the server changes.
- **Files:** `internal/engine/{through,sealed,volumes}.go`, `internal/rcl/transfer/{source,upload,newfile,writable}.go`, `docs/design/lenses.md`

## 2026-12-28 14:52 — Encrypted folders: making and opening them, their passwords and the commands
- **Done:** an encrypted folder is made with a password that filebridge makes and shows once, or opened with the one that belongs to its files. A look decides before anything is saved: a new one has to be empty, a wrong password is refused, and one with which something was written never becomes another one. There is a recovery sheet, which rclone takes as its configuration as it is. What rclone keeps in a `union`, a `chunker` or a `compress` can be added too, to read from it.
- **Commands:** `encrypt`, `connections recovery`, `connections add alias|combine --on`, `--unencrypted` for `cp` and `mv`. `connections` shows below each server what is built on it, and `connections rm` asks whether somebody has the password.
- **Decided:** a new encrypted folder in another one, or around it, is refused, because one of the two could not be written to; the web screens never get a password again; after an import whose folder has a name that rclone cannot write down, the password comes without a sheet.
- **Found:** the advice after `in_use` was to remove the connections that are named there. For things in the trash of an encrypted folder that would have taken its password away, so only `connections rm` gives this advice.
- **Result:** rclone itself reads a folder of ours with the sheet, also one in another encrypted folder (`TestRecoveryWithoutFilebridge`); with the layer in place, the built program has copied into such a folder, moved, deleted, lost the connection and opened it again.
- **Files:** `internal/connection/encrypted.go`, `internal/rcl/recovery.go`, `internal/api/routes.go`, `cmd/filebridge/encrypt.go`, `README.md`, `docs/design/lenses.md`

## 2026-12-28 15:21 — Encrypted folders and folders of other connections: the screens and their fake engine
- **Files:** the menu of a folder makes an encrypted one, opens one with its password, or adds it as a connection. The new password is shown once, must be saved before the dialog closes, and is in no storage of the browser. What is not encrypted is grey and cannot be chosen, a lock marks the folder at its server, and whoever copies plain files into it is asked.
- **Connections:** what is built on another one stands below it, with "Enter another password…", its own question before it is removed, and what a check has found about its password. "Several folders side by side" has a form.
- **Fake engine:** all four kinds, with names and sizes that are really sealed, so the same folder is noise at its server and readable through its connection.
- **One table** for the names that belong to filebridge itself, which the tests of the engine and of the screens read.
- **Tried together** in a copy with the engine parts that were ready: an encrypted folder was made at an SSH server, one of rclone's cipher was opened, and rclone read the files (`TestEncryptedInBrowser`, which is skipped as long as the engine cannot do it).
- **Next:** the same with the queue, and the CI has to name the new browser test.
- **Files:** `ui/src/screens/encrypted/`, `ui/src/engine/lens.ts`, `ui/src/fake/{lenses,sealed}.ts`, `ui/src/screens/{files,connections}/`, `ui/e2e/{encrypted,fake.encrypted}.spec.ts`, `internal/{names,acceptance}/`

## 2026-12-28 15:42 — What the reviewers of the screens for replacing files found
- **Found:** thirteen points of CodeRabbit and five of Kody on #21, all of them small. While a copy replaced files, the page Trash read both of its lists again every second. An old version that was selected went out of the list when more than a thousand new ones came between two readings. *Open the trash* could lead to the list that did not have what an erase had left.
- **Done:** each list is read again only for what concerns it, and a held row is looked for in the next 10,000. What an erase has left is looked for in both lists. An update whose folders were not all read is not called up to date. The same message is there once and keeps the focus, but two with different buttons are both there.
- **Left on purpose:** a choice to replace that was made with nothing selected holds in both open folders until the first copy. README.md says so now.
- **Result:** 781 tests of the screens and 22 in a real browser pass; each correction has a test that fails without it.
- **Files:** `ui/src/engine/pages.ts`, `ui/src/components/Toast.tsx`, `ui/src/app/router.ts`, `ui/src/screens/transfers/{Actions.tsx,words.ts,filters.ts}`, `ui/src/screens/trash/useTrash.ts`

## 2026-12-28 16:16 — Connections that are built on another one: the queue
- **Done:** gates, reservations of names, what is in the way of a request, the trash and the steps of volumes go by the places at the servers. A move renames or copies by where its two ends meet, and not by the ids of the connections. Each step is found by the server of its source, so a part that is off hides no other one.
- **Refused:** a folder does not go away with what others have deleted or built on in it, also not by a program or when a failed delete is tried again.
- **Found:** a locked store was asked for its password in every pass of the queue; a step with things of a plain and of an encrypted part on one server began again for ever; and, older than this work, each question about a rename whose transfer was taken off the list shut the gate of a healthy server for five seconds, which let a test fail now and then.
- **Result:** all 726 tests of the queue; its random models also through lenses, and a new one with an encrypted folder, with 400 to 800 seeds each; the tests in `internal/acceptance` about transfers through an alias and a combine. Of 29 rules, each was taken away once, and a test fails without it.
- **Open:** in a combine, things that wait for the password of an encrypted part can hide those of a plain part on the same server until it is entered.
- **Files:** `internal/queue/` (new: `ways.go`, `lens_test.go`, `lens_model_test.go`), `internal/rcl/lens/lens.go`, `docs/design/lenses.md`

## 2026-12-28 16:30 — Moves between two connections on top of the last corrections of the trash
- **Done:** the moves and the corrections of #22 answer the same question in two ways: what does somebody have to read before a thing goes for good? Now one place says it (`toRead` in `internal/queue/trash.go`): what an erase has found, an original that nobody has compared with its copy, and one that was taken off the list. Each of them has a mark, and the clients send the marks back. If something writes into an original once more, that is another mark, also if the words are the same.
- **Result:** all tests of the screens (999) and of the commands pass, and those of the queue about originals, marks and other tries.
- **Files:** `internal/queue/{erase,original,service,trash}.go`, `internal/state/schema.go`, `cmd/filebridge/{erase,trash}.go`, `ui/src/screens/trash/{index.tsx,words.ts}`, `ui/src/fake/trash.ts`

## 2026-12-28 18:35 — What the review of the moves between connections found
- **Found:** three small points of Kody on #23. A thing that was refused stayed in the number of the warnings that are not shown. If many files of an original were deleted meanwhile, each of them was looked for, and WebDAV reads the whole folder for one answer. The question about one original from this computer showed the warnings about the others too.
- **Why nobody saw the last one:** the fake engine of the screens wrote the paths of this computer without the slash in front. It writes them as the real one now.
- **Found by the tests on macOS:** when somebody pauses a transfer or stops the engine, each copy that was cut off stood in the log as an error. A second test only failed because temporary files are in `/var/folders` there.
- **Result:** each correction has a test that fails without it. All tests of the queue, the commands and the screens pass.
- **Also:** the free reviewer reads at most 100 files of a pull request, so it leaves out the tests from now on.
- **Files:** `internal/queue/{original,plan}.go`, `internal/engine/log.go`, `ui/src/screens/trash/words.ts`, `ui/src/fake/transfers.ts`, `.coderabbit.yaml`

## 2026-12-28 19:03 — What the second review of the moves between connections found
- **Found:** nine points of CodeRabbit on #23, all of them right. The heaviest: whoever deletes a folder for good that has the trash of a move in it did not hear the warnings of that move, and the command could tell somebody to delete a thing by hand although another erase had found something new in it since.
- **Also:** a mark that was not true any more ended the request with a crash. An original that has to be compared first was read too early if it was the last one of its folder. An FTP server that forgets how to say a time hid the file. If more than 500 originals had failed, the screens did not see all of them. Four long errors at once left no way to close the oldest one.
- **Result:** each correction has a test that fails without it. All tests of the screens, also in a real browser, and those of the queue and the commands about erases pass.
- **macOS:** the path of a socket has room for only 103 bytes there, so tests take a short one (`testssh.Socket`).
- **Files:** `internal/queue/{erase,original}.go`, `cmd/filebridge/erase.go`, `internal/rcl/ftp_connection.go`, `ui/src/engine/items.ts`, `ui/src/screens/{files/Lines.tsx,transfers/Actions.tsx,trash/words.ts}`, `ui/src/components/Toast.module.css`

## 2026-12-28 19:27 — New files are written only through the file that was made for them
- **Done:** on this computer and over SFTP, the content of a copy, its time and its permissions go only into the file that filebridge has made for it, and only that file counts as copied. Before, each step went by the name of the file, which can belong to something else by then if others may write into the folder.
- **After two attacks on the finished work:** thirteen points, twelve corrected. Four of them were copies that had worked before: on SFTP servers that refuse to describe an open file, on servers that let nobody delete, on disks that number their files anew, and beside a program that has a lease on the new file.
- **After the review of #25:** some servers give a file its permissions only when it is complete. There, the new version of a file was open to everybody while it arrived. Now nothing of it is written before. Three smaller points beside that.
- **Left:** a new version gets the permissions of the file that it replaces in that moment, see section 11 of the design.
- **Result:** all tests of the engine pass with real servers; each of the new tests fails without the change.
- **Files:** `internal/rcl/{newfile,rights,rights_unix}.go`, `internal/rcl/transfer/{newfiles,verify,replace,mark}.go`

## 2026-12-28 19:31 — What the review of the sign-in found
- **Found:** four points of Kody on #24. `connections change --secret client_secret` began a whole sign-in although the connection has no client ID that the secret could belong to. What somebody had begun to type at the prompt for the address became the beginning of the next answer when the browser came back by itself, and an Enter for it agreed to what the next question suggested. On Windows, each typed character of that address was shown twice.
- **Result:** the first three have tests that fail without the correction. The last one is for a system on which no test runs yet.
- **Files:** `cmd/filebridge/{signin,connections,trust,longlines_other}.go`

## 2026-12-28 19:31 — Encrypted folders and folders of others: the five parts joined, with the import and the whole program
- **Done:** all five parts are together, and the gate that waited for the queue is open. An `rclone.conf` brings `crypt`, `alias`, `combine`, `hasher`, `union`, `chunker` and `compress` along with what they are built on; for a path from the top of an SFTP or FTP server the engine asks where the connection begins, so that no second one shows the same files.
- **Tests:** everything in `internal/acceptance` about files also runs through an alias and through encrypted folders with hidden and with readable names (`FILEBRIDGE_LENS`, in the CI on Linux), and looks at the disk with rclone's own cipher. New ones follow an encrypted folder through its life on this computer, over SFTP, on Samba, two FTP servers, WebDAV and in a bucket, with kills at any moment, a wrong password, and programs that save in a mounted one.
- **Found and corrected:** a single file that was deleted in an encrypted folder of an object store could not be put back, because the queue kept its stored size; with readable names, an erase said that a thing had gone although somebody had put another one there, nothing worked over FTP, and a dead link could not get a name that was taken without a wrong reason; two file names came back as others; a file with a few connections of many folders each, one on the other, would have kept the engine at work for years.
- **Result:** all parts of `scripts/test.sh` with the race detector, the suite through `alias`, `combine`, `crypt` and `readable`, 116 browser tests with the fake engine and eleven with the real one, and 60 runs of the new test with kills. The parts for the lenses need five minutes on four processors.
- **Open:** Cryptomator, writing through `union`, `chunker` and `compress`, `cache` and `archive`; no real service was tried, and nothing by hand on macOS or Windows.
- **Files:** `internal/imports/lenses.go`, `internal/rcl/begins.go`, `internal/rcl/testvault/`, `internal/engine/through.go`, `internal/acceptance/{encrypted,vault}_test.go`, `scripts/test.sh`, `docs/design/`

## 2026-12-28 20:14 — A server that is still at work, and Ctrl+D after a sign-in
- **Found:** a test that failed in 3 of 138 runs was right. If a transfer was taken off the list while the server still moves a folder, the engine asks every 30 seconds how that has ended. The answer "still at it" was taken for an outage, so nothing new began at that connection for a moment, or for up to five seconds if nothing else was going on.
- **Done:** such an answer to a question says nothing about the connection, for every move and not only for those that were given up. The test looks at the gate of the connection itself now, so it does not depend on luck any more.
- **Also:** Ctrl+D was not heard at "Press Enter to go on." after a sign-in in the browser (last note of Kody on #24).
- **Files:** `internal/queue/move.go`, `cmd/filebridge/{longlines_unix,trust}.go`

## 2026-12-28 20:24 — What the review of the sign-in has found
- **Done:** thirteen of its fourteen points. Ctrl+C right after the browser has come back saves nothing any more: the command deletes the sign-in before anybody looks at it. If the engine does not know a sign-in any more, the command does not claim that nothing was saved. A sign-in lives as long as somebody looks at it. An empty answer of a token server is no refusal.
- **In the web screens:** a warning about a cancellation stays until the engine has heard all of them; going back to the settings gives up a sign-in that is just beginning; a deleted connection does not come back; an error in closed fields opens them; a move whose list was not read yet does not say that nothing was moved.
- **Not taken:** old backends still get the new sign-in of Seafile. Nobody can use it up, and without it they would send the password.
- **Files:** `cmd/filebridge/signin.go`, `internal/connection/drafts.go`, `internal/rcl/signin/refused.go`, `ui/src/screens/{connections,files}`, `ui/src/lib/paths.ts`

## 2026-12-28 23:08 — Encrypted folders: what five reviews have found that tried to break them
- **Safety:** through a `union`, a `chunker` or a `compress`, the engine reached its own files and its own mounted folders. References in a circle ended it, chains through these three were not counted, a program could rename a file out of an encrypted folder that refuses changes, and rclone opens no `union` of one folder.
- **Leaks:** each step asks again before it writes. A copy that is tried again, a file that a program has saved before, and what comes back from the trash got into a folder in plain that has become an encrypted one since.
- **Lost files:** thirty plain photos kept a look from the one file that says whether a password is right. An encrypted folder whose disk was away settled a password that nobody had tried. A damaged file in a bucket could not be deleted.
- **Names:** with `base32768` and with obfuscated names, some came as files of others, or a folder got a name that nobody finds again; the recovery sheet leaves the encoding of the server out for them.
- **People:** a folder with files of one's own was called encrypted already, and now the texts say what to do. A password that nothing can prove is typed twice; one that filebridge has made can be typed in small letters; whoever chooses the folder above the encrypted one is told which one it is; no way leads the recovery sheet into the folder that it opens. A folder with a file of somebody else in it stays in the trash.
- **Result:** each finding has a test that fails without its correction.
- **Open:** a link at a server and a second connection to it that is not built on the first one are not noticed; two computers that begin with two passwords in one empty folder at the same moment.
- **Files:** `internal/engine/{own,through,changes}.go`, `internal/rcl/{search,look,trypassword,recovery}.go`, `internal/rcl/lens/crypt.go`, `internal/connection/{bases,encrypted}.go`, `internal/queue/{ways,copy,move,relocate}.go`, `cmd/filebridge/encrypt.go`, `ui/src/screens/encrypted/`, `docs/design/lenses.md`

## 2026-12-28 23:57 — After the merge of the sign-in and of the new files
- **New files:** the last review of #25 is in too. A copy that has failed goes only if its name still belongs to it, and a version that gets another group than new files have there is open to nobody in that group.
- **A test that looked too early:** the empty folder of a refused deletion goes right after the end of the transfer. The test waits for it now; on a slow computer it had seen the folder.
- **Files:** `internal/rcl/transfer/newfiles.go`, `internal/queue/move_test.go`

## 2026-12-29 00:53 — What the reviews of the import found
- **Found:** Kody had 29 notes on #26 and CodeRabbit 14, five of them the same. The heaviest: if a script gave two passwords and one of the two connections was there already, the other one was saved with the wrong password, and its server would have got it at the next sign-in. A server key was offered although ssh refuses it, for example because a list revokes it or because ssh is told to look in other lists.
- **Done:** the lines of a script go by the order of `--only`, what is there already keeps its line, and one line too many or too few saves nothing. A key is offered only if the usual lists of ssh, also the old `known_hosts2`, say nothing against it, and that is asked once more right before the save. `Match canonical` counts as for ssh. A late answer does not bring a deleted connection back into the list, and nobody is checked twice with a wrong password.
- **After that,** one reader for each of the four corrections tried to break it, and found 16 more points. The first form of the correction for scripts still had two holes.
- **Left on purpose:** a sign-in that is given up while another request waits for it stays in memory for up to one more hour, closed; and an import without server keys lets waiting transfers try once more.
- **Result:** each correction has a test that fails without it. 1,223 tests of the screens pass, and those of the commands, the import and the server keys.
- **macOS:** the tests of the programs did not fit into the time of one computer there, so two share them.
- **Files:** `cmd/filebridge/import.go`, `internal/imports`, `internal/rcl/{hostkeys,guard,open}.go`, `ui/src/engine/store.ts`, `ui/src/screens/connections/{imports.ts,ImportPreview.tsx,ImportRow.tsx,Import.tsx,index.tsx}`

## 2026-12-29 01:11 — The second look of Kody at the import
- **Found:** six points in the corrections, five of them right. If a list of ssh could not be read, a key of another list was offered, although the unread one can revoke it. A server for which ssh looks only in `known_hosts` got a key from the old second list. An import that was given up still read all lists while others waited. If several answers needed a new list of the connections at once, each asked for its own, and one that got lost put its error beside a newer list.
- **Not taken:** to read standard input also if nothing is missing. A script whose input stays open, such as one over ssh, would wait for ever. The manual says now when the lines are not read.
- **Result:** each correction has a test that fails without it; 1,224 tests of the screens pass, and all of the import with the race detector.
- **Files:** `internal/imports/{keys,takeover}.go`, `internal/imports/sshconfig/sshconfig.go`, `ui/src/engine/store.ts`

## 2026-12-29 01:52 — Servers behind others, on top of the import as it was merged
- **Done:** the passwords of a script go by the names after `--only` here too. A server on the way that lacks one has to be named, because the file could lead over another server the next time, and that one would get the password.
- **Found by the tests on macOS:** a link on this computer was sometimes refused when the file that it leads to moved at the same moment. The engine looks twice where a path leads, and the file went in between. It says that both looks differ only if they do so each time.
- **Also:** a marker of a copy that goes while it is looked at counts as gone, and not as an error.
- **Result:** 1,264 tests of the screens pass, also 53 in a real browser, and those of the engine, the commands and the import. The test for the link fails without the correction.
- **Files:** `cmd/filebridge/import.go`, `internal/engine/own.go`, `internal/rcl/transfer/mark.go`

## 2026-12-29 02:57 — What the reviews of the servers behind others found
- **Found:** CodeRabbit had 14 notes on #27, and 13 of them were right. An own look at the joined parts found four more, and two readers of the corrections nine. The heaviest: the passwords of a script were told apart only by the number of lines, so with two changes in the file at once one could still go to another server. And a password typed on the import page stayed although the file led over another server by then, if a saved connection stood for the server on the way.
- **Done:** a script says for whom each line is (`--secret NAME:OPTION`, `--file-password`), so nothing goes by the order any more. Each entry of a preview says over which servers it is reached. Two names for a server on the way are one only if ssh does the same for both, and the full name of a server behind another one is looked for only as ssh does. A saved way has at most ten servers, as in an import.
- **In the web screens:** the question about a key names each server on the way with its address. A server without files counts as a working way only if somebody has got through it. A check that was on its way when the password changed is done again. A late answer leaves the focus where somebody types.
- **Not taken:** to call a server broken if it just ends the session for files. A bastion with `ForceCommand /bin/false` does exactly that.
- **At GitHub:** the disk of one computer stood still for 14 seconds in the middle of the browser tests, because the builds before them were written to it only then. They are written before the tests begin now.
- **Result:** each correction has a test that fails without it; 1,274 tests of the screens pass, 53 in a real browser, and those of the commands, the import, the connections and `internal/rcl`.
- **Files:** `cmd/filebridge/import.go`, `internal/imports`, `internal/connection/jump.go`, `internal/rcl/{jump,open,guard}.go`, `internal/rcl/way`, `ui/src/screens/connections`, `ui/src/components/TrustDialog.tsx`, `ui/src/engine/signin.ts`

## 2026-12-29 03:06 — The look of Kody at the servers behind others
- **Found:** one point, and it is right. A server on the way that has got the password can repeat it in its next question. The text of the error was filtered, but not the question beside it (`details.asked`), which clients show and the queue writes down.
- **Done:** the engine and the API filter that one too, and shorten it only afterwards, because half a password would not be found any more.
- **Files:** `internal/wire/error.go`, `internal/rcl/{do,jump}.go`, `internal/api/{server,routes}.go`

## 2026-12-29 04:06 — Encrypted folders: 62 points of ten more reviews, and what came of correcting them
- **Found:** ten reviews went through all of it line by line and found 62 points, each with a proof and each looked at a second time. The heaviest: through a `chunker` with changed settings, a client could copy the key file of the engine. One wrong byte in a file of a `compress` ended the whole engine. One plain folder of a NAS was enough for new folder names to be readable at the server without a question. A look that went on later settled a wrong password for good. Emptying the trash could delete a file that somebody was moving out of it through another connection. The dialog with the only password could vanish.
- **Done:** all of them are corrected, or it is written down why not. Then each of the eight groups of corrections had one more reader who tried to break it, and that found 38 more points, some of them new faults of the corrections. They are corrected too.
- **While joining:** settings in capital letters are saved in small ones, as rclone reads both; and three sentences were not true for a folder in which only the names are encrypted.
- **Left on purpose:** no limit of Samba for the names of folders is known exactly; a file in parts without a noted checksum on a `compress` is not compared; an encrypted folder whose only encrypted file has a name of somebody's own can still lead to a wrong proposal.
- **Result:** all parts of `scripts/test.sh` pass with real servers, also those in which every test about files goes through an encrypted folder; 1,807 tests of the screens and 128 in a browser. An encrypted folder in another one is refused by every path on this computer now, so three tests had to reach it as a user would.
- **Files:** `internal/rcl/{look,search,trypassword,overlay,door,names,guard}.go`, `internal/rcl/lens`, `internal/rcl/transfer/{hide,source,newfile,upload}.go`, `internal/queue`, `internal/engine/{own,through,drops,folder}.go`, `internal/volume`, `internal/connection/encrypted.go`, `internal/imports/lenses.go`, `cmd/filebridge/encrypt.go`, `ui/src/screens/encrypted`

## 2026-12-29 05:57 — The requests to an object store, read once more before the review
- **Found:** three readers went through this part line by line, and hostile ones through the corrections: 28 points and 15 doubts, most of them right. Five could lose files:
  - Another try of a failed deletion took the marker of a later one. Deleting the first entry for good then took what the second one had.
  - After a restart, the late deletion of an outdated copy could take the new copy, when the original had gone already (MinIO, Garage).
  - An erase could take a newer file that our marker had hidden and that nobody had seen.
  - Ceph up to version 18 and Swift do not encode the name for the next page, so a list left files out.
  - Where a `HeadObject` names no size, a new folder replaced a file, and good copies counted as wrong ones.
- **Also:** a sign-in that ends in the middle of a move is no refusal of a file any more, so everything goes on after it. After one refused list, everything can still be moved. Warnings go through the filter for secrets.
- **Left:** what needs a server that nobody knows, or two rare things at the same moment. The design says what remains under "Accepted risks".
- **At GitHub:** a test of 6,000 copies was cut off after eight minutes on a slow computer, while it still went on. It waits now as long as something happens.
- **Result:** each correction has a test that fails without it. `TestVersionsModel` and `TestRelocateModel` lose nothing in thousands of random rounds with all of them together.
- **Files:** `internal/rcl/{s3,kept_names}.go`, `internal/rcl/transfer/{hide,relocate,erase_store,store_s3,store_trial}.go`, `internal/s3test`, `docs/design/objects.md`

## 2026-12-29 18:36 — What the reviews of the requests to object stores found
- **Notes:** 16 of the two reviewers. 15 were right and are corrected. One was wrong: an answer that is no list never gets as far as the code that it was about, and a test says so now.
- **What could have lost files or said something untrue:**
  - A new folder replaced what somebody had just written under its name, on a server that refuses conditions.
  - A second deletion without an answer was not waited for, so it could have hit a later copy.
  - After a clean-up that was refused, the next call said "gone for good" of a file that was only hidden. The queue remembers that now.
  - An error about the sign-in counted as a refusal of each file, so an entry failed for good because of an expired token.
- **Found while the corrections were attacked,** and older than them:
  - If a bucket stops keeping versions while a folder is hidden in it, and the answer says so, the rest of the folder was deleted for good. Now the first such answer ends it.
  - If a list was late, files were hidden without being in any entry of the trash.
  - A file whose earlier version is locked went, and only the old version stayed. Now it stays as a whole.
  - An answer that only looks like an empty list of versions, for example from a gateway, counted as a proof that everything is gone. So the trash forgot files that were only hidden. Now the service is asked about one of these versions first.
  - An answer that proves nothing, such as the one about the marker of a folder on MinIO, let up to 1,000 files go with one request before anybody knew whether the bucket only hides them.
  - In a bucket that has stopped keeping versions, MinIO does not name the id of its marker (tried with a real one). So the marker stayed, and nobody could see the file any more.
- **Large folders:** where a service does not name its markers, 10,000 files need 188 pages of lists in place of 2,454. The versions and the reasons why something stays have a limit in memory.
- **Result:** each correction has a test that fails without it. All parts of `scripts/test.sh` pass with the race detector and real file servers, and so do 5,000 rounds of each of the two random tests. Deleting for good was also tried by hand on MinIO and Versity.
- **Files:** `internal/rcl/transfer/{hide,erase_store,relocate,store_s3,store,disk}.go`, `internal/rcl/s3.go`, `internal/queue/{erase,original}.go`, `docs/design/objects.md`

## 2026-12-29 18:47 — What is perhaps only hidden, when something else is wrong with it too
- **Found** by the review of the entry above: the note that a bucket has perhaps only hidden a file got lost as soon as something else was written about it, for example that it is missing in a folder that goes too. The next deletion took the empty list for a proof, said "gone for good", and the file left the trash although the bucket still has it.
- **Done:** every change of a problem keeps that note now, also in three other places that had the same fault. Before one file is deleted in a bucket with versions, filebridge says 7 requests and not 6, because the last correction has added a list.
- **Result:** `TestHiddenOriginalStaysHidden` and the longer `TestEraseWhatWasHiddenBeforeARefusal` fail without each part of it. `TestSizeCountsTheRequests` compares the number with what is really sent.
- **Files:** `internal/queue/{original,doubts}.go`, `internal/rcl/transfer/store.go`

## 2026-12-29 19:01 — What is perhaps only hidden is not missing
- **Found** by the review of the entry above: whoever takes everything off the list that is missing goes by the last problem alone. If a file that is perhaps only hidden ever got that problem, it would leave the list although the bucket still has it. No step writes that today.
- **Done:** such an entry stays, whatever its last problem says. `TestHiddenFileIsNotMissing` fails without that.
- **Files:** `internal/queue/erase.go`

## 2026-12-26 20:20 — Object stores: the contract and a server for the tests
- **Done:** everything that the five parts need that are built at the same time: the types for the queue, the API and the screens, the route `GET /v1/connections/{id}/size`, the database version 6, and the functions of the two ways in the files of those who fill them. What is not built yet returns `errors.ErrUnsupported`, and an object store is refused as before.
- **For the tests:** `internal/s3test` is an S3 server in memory, with versions, markers, all conditions, copies in parts, tags and pages of any length. It can ignore conditions, be busy, or lose an answer. The S3 client of the Go library and rclone both work with it.
- **Decision:** `size` answers for connections with folders too: the server renames, so nothing is counted, and if that certainly cannot work, the answer has the reason.
- **Update:** the database gets a new version by itself. An older filebridge cannot open it any more.
- **Result:** all tests of the packages that were touched pass, 933 of the screens, 22 in a browser with the fake engine, and a selection with the built program.
- **Next / open issue:** the queue, the requests to S3, the commands and the screens. Nobody has asked a real service or MinIO yet. `TestMoveToADiskThatGoesAway` can fail on a very busy computer, also without this change: the fake server answers "too late" in the moment of a crash, and that counts as an attempt.
- **Files:** `internal/queue/files.go`, `internal/wire/objects.go`, `internal/state/schema.go`, `internal/rcl/transfer/store*.go`, `relocate.go`, `hide.go`, `internal/s3test/`, `ui/src/engine/types.ts`

## 2026-12-26 22:34 — Object stores: the screens and their fake engine
- **Done:** before a deletion, a move or a new name in an object store, the screens ask the engine for the size, and from 1,000 files on the user has to agree. They show how far the files are, what a cancellation still does, what a bucket keeps and until when, and how many earlier versions go with a deletion for good. The check of a connection says how it keeps what is deleted. New folders work there too.
- **Fake engine:** it has a bucket with versions and one without, and does everything step by step, with cancellations before and after the last copy.
- **Decisions:** what cannot be done does not hold up the other things that were chosen; the transfer says why it has stayed. If nobody could count, nothing starts. What is put back is not asked about.
- **Result:** the unit tests and the browser tests with the fake engine pass. Nothing was tried with the real engine, because its part is built at the same time.
- **Next / open issue:** the screens know a cancelled transfer that still removes something by the words of its warnings, so the queue has to use those of `docs/design/objects.md`.
- **Files:** `ui/src/screens/files/sizes.ts`, `SizeQuestion.tsx`, `ui/src/screens/transfers/words.ts`, `ui/src/screens/trash/`, `ui/src/fake/objects.ts`

## 2026-12-26 23:22 — Object stores: the queue
- **Done:** rename, move, delete, put back and erase go through the queue for object stores too (`relocate.go`). One item stands for the chosen thing, and its row says how far it is. Before the seal everything can be taken back, afterwards it only goes on, also after a crash, a cancellation or with another try. Clients see how far the objects are.
- **Decisions:** a request that is still at work closes no gate, so nobody else waits for it. After the seal only the thing itself changes in the list of the trash, because something else can have been deleted at the old place meanwhile. An entry has only what was certainly hidden.
- **Result:** the tests of the queue pass. A random model with failures, crashes, pauses and cancellations lost nothing in 90 runs. A trial together with the unfinished requests for S3 renamed, deleted, brought back and erased in buckets with and without versions.
- **Next / open issue:** joining the parts. Two deletions of one folder, of which the service has refused a part of the first one, can both have the same versions in the list.
- **Files:** `internal/queue/relocate*.go`, `move.go`, `trash.go`, `erase.go`, `schedule.go`, `service.go`, `rows.go`, `copy.go`

## 2026-12-27 00:04 — Object stores: the documents, and the same words everywhere
- **Done:** `docs/design/objects.md` says what was built and no longer what somebody has to build, `engine.md`, `erase.md`, `coverage.md` and both READMEs say what works in S3 and what does not. Helpers that existed twice are one, and all errors about S3 have the form of the others.
- **Found on the way:** a file that came back beside a newer one was named wrongly in the warning; a pause between single deletions made the next call wait two minutes for nothing; a lost answer could hide behind another error, and then nobody waited for it; copies that could not be taken back were shown as still being removed; a lock was not named if the service says 400 for it.
- **Result:** tests of the engine, the queue, the commands and the screens pass, and each new rule has a test that fails without it.
- **Open:** no MinIO and no real service was asked. If the size of something cannot be read, the commands go on without a question, and the screens begin nothing.
- **Files:** `docs/`, `README.md`, `ui/README.md`, `internal/rcl/transfer/{store,store_s3,relocate,hide,erase_store}.go`, `internal/queue/relocate.go`

## 2026-12-27 00:36 — Object stores, used as a whole for the first time
- **Done:** tests with the built program and ten kinds of buckets (`internal/s3test`), and once with the S3 server of rclone. A new name, a move, a deletion, the way back, deleting for good and new folders, with the commands and with the API. The engine is killed at random requests, single requests fail, get lost, hang or are done late, the server is away, somebody pauses or cancels, several transfers want the same names, and another program writes at both places.
- **Found and corrected:** in a bucket with versions, an erase named a place in the trash where nothing is, and its command did not say how to take a missing thing off the list. After another try, an entry had only the number and size of the first one. A cancellation during the try-out left its empty files in the folder on servers without `DeleteObjects` or without conditions. While originals went, the total size was 0, and a finished transfer could still have a progress. `TestDeletingIsExplained` had failed since the parts were joined, because nobody had said in its table why the deletions in object stores are safe.
- **Measured:** 20,000 small files take 20,150 requests, 5 to 32 seconds on this computer (it was busy) and 45 MB more memory; with versions, a deletion takes 102 requests and 2 to 11 seconds.
- **Open:** a copy without an answer can stay at a visible place, with a warning. If somebody has taken the transfer off the list by then, nobody reads it. No test uses the web screens with a bucket, and no real service was asked.
- **Files:** `internal/acceptance/objects_test.go`, `objectfaults_test.go`, `objects_linux_test.go`, `internal/queue/`, `internal/rcl/transfer/relocate.go`, `store_s3.go`, `scripts/test.sh`

## 2026-12-27 05:05 — Object stores after two rounds of attacks
- **Done:** four reviews have looked for ways to lose files in object stores, and two more at the corrections. About sixty things were found, each with a proof, and all are corrected or named as an accepted risk in the design.
- **What could be lost:** old versions that a bucket only hides, if somebody switches its versions off in the middle of a move, or if the key may not ask whether the bucket keeps versions; an entry of the trash, if the same content had come to its place and was taken back; and originals, if the storage was full or the key ended at the wrong moment.
- **Rules:** the engine asks again before each request that takes something away. What it cannot know, it takes for the worse case. A service that only says that it has done something does not count as progress, so nothing repeats without an end.
- **What people see:** a folder without a marker goes with the last thing in it, and filebridge says so everywhere. Nothing offers a cancellation or a way back that does not work yet, and the numbers go on while things come back.
- **Result:** all tests pass with the race detector. A model with versions that are switched, missing rights, crashes and other programs lost nothing in 21,000 random runs; the code before the last round did in 14 of 300.
- **Open:** no real service and no MinIO was asked yet.
- **Files:** `internal/rcl/transfer/{relocate,store,store_s3,hide,erase_store}.go`, `internal/queue/relocate.go`, `internal/queue/room.go`, `internal/s3test/`, `docs/design/objects.md`

## 2026-12-27 17:22 — Object stores, read line by line before the pull requests
- **Done:** five reviews, side by side, went through this part line by line and found 33 things, each with a proof. All of them are corrected.
- **Several could lose a file:** after a request that a server refuses as a whole, nobody had tried whether the next kind of request keeps the condition, so a file that somebody had just written could be deleted; a large file could be copied half from another version, and the original was then deleted; a question about versions that was refused counted as "there are none"; and a deletion that was tried again took what a later one had hidden.
- **Others:** copies, parts and markers that the service does not let anybody take away are named; a name that cannot be sent is refused before anything happens; servers that lack single conditions can be used all the same; after a cancellation the page says what stays.
- **Rule for all of it:** a question that was refused, or that nobody has asked, proves nothing.
- **Result:** each correction has a test that fails without it. Never tried again with the real servers since.
- **Files:** `internal/rcl/transfer/store_s3.go`, `relocate.go`, `hide.go`, `erase_store.go`, `internal/queue/relocate.go`, `ui/src/screens/{files,transfers,trash}/`, `docs/design/objects.md`

## 2026-12-29 02:49 — Object stores: another password for the real servers, and a stand-in that was wrong about a crash
- **Done:** the servers that the acceptance tests start get another password each time, because some of them show everything that the user of the tests can see to whoever knows it. vsftpd asks for one now too, so the test of a wrong password covers it.
- **Found** at GitHub on macOS: `TestStoreCrashAtEveryPoint` failed once. The stand-in for the servers asked the queue something right after the crash of the engine, and took the error for a broken promise. With a pause at that point it failed six times, and with the correction never. The queue was right.
- **Files:** `internal/acceptance/{realservers,guardedservers_linux}_test.go`, `internal/queue/fake_store_test.go`

## 2026-12-29 05:07 — A server with few connections took files for broken
- **Found** at GitHub: a copy to an FTP server that lets one computer have two connections at a time ended with seven of eight files. The eighth had found no connection six times, while the others had them. Each second time that costs one of three attempts, as if the file were the reason.
- **Done:** an error that says nothing about the file, because nobody could reach the server or it had no connection or no time, costs no attempt while another step is at work there. If the step is alone, it counts, so that a transfer always ends.
- **Result:** with a stand-in that has two connections and slow files, 2 of 12 files were copied before, and all that can be now.
- **Files:** `internal/queue/gate.go`, `internal/rcl/errors.go`, `internal/wire/error.go`

## 2026-12-29 06:10 — Moving and deleting in object stores, read once more before the review
- **Found:** three readers went through the queue, the commands and the screens line by line, and hostile ones through the corrections. The heaviest:
  - `rm` and `mv` began with 100,000 copies without the question, if the time for counting was over before anything was counted.
  - A move waited for ever if an old answer came after the user had unlocked the store or given a new password.
  - After a pause or a restart at the last moment of a way back, what was inside of a folder came back before the folder itself, and a copy was left that no list had.
  - After a cancellation, the screens said that the originals were not touched while everything went to the trash.
  - While a large folder came back, everything that was deleted inside of it before was tried again each second.
- **Also:** what waits for a large folder says so, and why. The question before many copies counts nothing twice. If a folder is missing, the advice names the disk that is perhaps not mounted, or the retry could move the only copy below its place.
- **In the tests:** those with real servers ask again if a server has no time for their own look. Versity says 500 while files are deleted that it lists.
- **Result:** each correction has a test that fails without it, but two that only the time could show. 1,373 tests of the screens pass. The engine was killed again on MinIO and Versity, and nothing was lost.
- **Files:** `internal/queue/{relocate,move,copy,room}.go`, `cmd/filebridge/{size,erase,transfers}.go`, `internal/engine/folder.go`, `ui/src/screens/{transfers,files,trash}`

## 2026-12-29 08:25 — The tests of the queue need half the time
- **Found:** at GitHub, one test of the queue was cut off after 25 minutes on a slow computer. Half of its time went into making the tables of a new database for each of its 476 cases, and into comparing them with those of another new one. With each feature there are more tables.
- **Done:** a process makes the tables once, and each test gets a copy (`internal/teststate`). What a new database has is remembered too.
- **Result:** the tests from A to D need 190 seconds in place of 392, with the race detector on eight processors.
- **In the CI:** the files on servers have two shares, because on macOS they took 22 minutes, longer than everything else. The queue has four in place of six. Both shares together ran each of the 741 tests once.
- **Also found, for later:** the queue prepares each of its questions to the database anew, which is more than a third of its own time.
- **Files:** `internal/teststate`, `internal/state/state.go`, `internal/queue/*_test.go`, `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-29 14:08 — An empty folder that stayed in the trash
- **Found** by a test that failed once in some thousand runs: two steps that ended at the same moment had used the same folder in the trash. Each of them saw the other one at work there, and none took the empty folder away.
- **Done:** a step gives the folder up before it looks who else uses it, so the last one sees nobody. `TestTwoStepsLeaveAFolder` fails without that each time.
- **Files:** `internal/queue/trash.go`

## 2026-12-29 19:35 — What waits for room, after it was cancelled
- **Found** by the review: a large folder in an object store that waits until others have given their room in memory back, and is cancelled meanwhile, counted as waiting until the engine ended. Each one made the queue read one more item of every transfer, whenever it looked for work.
- **Done:** it is forgotten with the cancellation, and as soon as it gets its turn.
- **Left as it is:** before everything in the trash is deleted for good, the command reads the whole list, also with `--yes`, because what it has to say can be about the oldest entry. For 50,000 entries that took one second.
- **Result:** `TestStoreCancelWithoutRoom` fails without it.
- **Files:** `internal/queue/{room,schedule,service}.go`

## 2026-12-28 16:27 — Lists that say what they have lost, and connections that say nothing
- **Done:** `Listing.Lost` says why something is certainly missing in a list. Lists over SFTP, FTP and SMB come in parts and have a limit.
- **Done:** What is silent is given up earlier: a lost connection of a transfer after 30 seconds and not after 10 minutes, and a connection that waits for a dead folder of a healthy SFTP server a few seconds after its last user has gone.
- **Result:** All tests of `internal/rcl` pass with the race detector, with real servers.
- **Files:** `internal/rcl/{listing,parts,sftp,ftp_connection,door,do,open}.go`

## 2026-12-28 16:27 — Design: a connection as a folder of this computer
- **Done:** the design says how Linux shows a server as a folder: the model, the core, the front, a server that does not answer, the life of a mount, the API, commands and screens, the contract and the table. Its second part has the rules for writing, which comes later. `docs/design/volumes.md` begins with the rules and the streams, and grows with the code.
- **Decisions:** reading only at first. A new version of a file is a new file for the kernel. A list with a known gap ends with an error, so that `rsync --delete` deletes nothing. Streams belong to the volume and not to an open file. One gate for volumes and transfers.
- **Result:** a trial of the core and the front with the real kernel: 600 open files with 7 streams, and a frozen server costs only the first program its 30 seconds. rclone reads wrong bytes from web servers that ignore ranges, so each jump is proven.
- **Next / open issue:** where the folders are, because backups of the home folder would read every server; nothing was tried with `fusermount3` outside of a namespace.
- **Files:** `docs/design/volumes.md`

## 2026-12-28 16:27 — Design: a connection as a folder, corrected after three reviews
- **Done:** the design has the corrections. The engine never asks its own mounts, and the next start frees one that could not end. A mount is known by its number and not by its path. Streams and lists share their places by connection, and what resting streams keep has one limit. The queue tries the gate of a volume by itself. Programs that catch Ctrl-C end too.
- **Decisions:** the folder of a volume stays closed while it is off, so that nobody writes there by mistake. The folder of a volume itself is no source of a copy. The name stays in the table of mounts, with its commas escaped. For writing: a version that was closed is never written to again, the base is what the program has read, and what was deleted before it was sent can be put back.
- **Result:** the contract compiles beside the packages of today. Tried: a dying engine shows `KILL` as pending, and `fusermount3` takes escaped names.
- **Next / open issue:** a real sleep of the computer and the gate in the real queue were not tried.
- **Files:** `docs/design/volumes.md`

## 2026-12-28 16:27 — Volumes: streams, room and space
- **Done:** `Open`, `Whole`, `Room` and `Space` for all backends. A stream asks for 256 KiB first, proves each jump, compares the file with the one that was shown, and rests after 2 seconds. Over SFTP it has a connection for itself, and over FTP servers without `MLST` it needs no list of the folder.
- **Result:** All tests of `internal/rcl` pass with the race detector, with real servers and through each wrapper. 38 of 39 changes that break a rule on purpose made a test fail; the last one changes nothing that can be seen.
- **Files:** `internal/rcl/{reading,sftp,ftp_connection,lost,open}.go`, `internal/rcl/transfer/{open,stream,space}.go`
- **Next / open issue:** What a lens, such as `crypt`, asks about one dead file still keeps its connection. A lens over FTP still reads the list of the folder for each stream.

## 2026-12-28 16:27 — Volumes: the core and the gates
- **Done:** `internal/volume` answers looks, lists, opens, reads and the space for a front, with what the design says about names, lists that are not complete, versions, memory, lines and streams. `internal/queue/visit.go` lets it ask through the gates of the transfers, and the queue tries the gate of a mounted volume by itself.
- **Other than planned, and now in the design:** a try is the question about the root, also the first one after the start, and the call of a program only if that hangs. What was sent before an outage says nothing after it. A lost connection is tried again after 100 ms, because all of them can be lost at once. A time of a full minute is weak for a minute longer, because of FTP.
- **Result:** every rule was taken out once, and a test failed each time. 2,000 random runs of the core and 250 with the queue found nothing in the end. Together with the streams in front of the SSH server of the tests, with 1,000 programs: a frozen folder and a frozen server cost a program 30 seconds and its place in the line, and nothing was left behind.
- **Files:** `internal/volume/common.go`, `core.go`, `list.go`, `read.go`, `internal/queue/visit.go`, `gate.go`, `schedule.go`

## 2026-12-29 10:39 — Reading through a volume, read line by line once more
- **Found:** readers went through the streams, the core and the gates line by line, and hostile ones through the corrections. What could have cost files or their content:
  - With a large `chunk_size`, a program got wrong bytes from an SFTP server that sends less than it was asked for, and `cp` said nothing.
  - After two lists in a row that were not complete, names of the last complete one counted as deleted, so a mirror would delete its copies.
  - Over FTP, a link kept its old content after the file behind it had changed, if its path was as long as the file.
- **And what stopped programs or locked accounts:**
  - After a restart of an FTP or SMB server, no file could be opened for 5 to 20 seconds. A file in a slow folder ended with an error while it was being read.
  - After a new password, a new server key or a mount, a wrong password could go to the server several times. Now it goes once, whoever asks, and a check waits for that answer.
  - A film with the last connection of a server let a copy fail after 42 seconds. Now only the steps wait, and the programs do not notice.
- **Result:** each correction has a test that fails without it, and the random models know the new cases: late lists, lists that lack names, a second volume of an inner folder.
- **Files:** `internal/rcl/{sftp,reading,dead,errors}.go`, `internal/rcl/transfer/{open,space}.go`, `internal/volume/{list,read,common}.go`, `internal/queue/{gate,visit,schedule}.go`

## 2026-12-29 19:10 — A mounted folder that asked again and again
- **Found** by readers of the encrypted folders, which use the same gates:
  - If the server had another password by the time that somebody opened the store of the connections, and an answer from before said that the store is locked, the wrong password went to the server again and again without a pause. The test stopped at 100 times. Some servers lock an account after three.
  - As long as an upload had the last connection of a server, and nobody knew whether the server is well, a mounted folder asked it without a pause, 1,000 times in five minutes.
- **Done:** an answer about the store from before it was opened shuts nothing any more. A question that says nothing about the server is asked again only after a pause, and the pauses grow to 5 minutes. Whoever needs the server does not wait for that.
- **Result:** `TestRefusedAfterTheStoreIsOpen` and `TestVolumeBesideAnUploadToAFullServer` fail without it.
- **Files:** `internal/queue/{gate,visit}.go`, `docs/design/volumes.md`

## 2026-12-29 20:32 — A full server after a change of the connection
- **Found** when the encrypted folders were joined with these gates: somebody changes a connection while an upload has the last free connection of the server, and a program looks into a mounted folder. Then the server was asked without a pause, 134 times in 20 seconds in the test.
- **Done:** if a question has found out nothing, the next one for a waiting program comes after 5 seconds, also if nobody has signed in since the change.
- **Result:** `TestVisitOfAFullServerAfterAChange` fails without it. Before a mounted folder can be made, nothing uses this.
- **Files:** `internal/queue/visit.go`

## 2026-12-29 20:46 — Two things deleted at once over WebDAV
- **Found** at GitHub on macOS: of two things that were deleted together, one stayed with the error "423 Locked". Before each rename, rclone asks the server for the folder of the new name, and some servers lock it for a moment, so the second one is refused. It was tried again for 70 ms only.
- **Done:** a folder that is locked is asked for again for up to 2 seconds. Nothing has happened with this answer, so that is safe. It is so for renames, uploads and new folders.
- **Result:** `TestDeletedAtOnceOverWebDAV` fails without it, with the same message.
- **Files:** `internal/rcl/lost.go`

## 2026-12-29 21:04 — What counts as a sign of life of a server
- **Found** in the review of the reading of mounted folders. A server that is silent was taken for one that works, so its gate stayed open and every program waited for 30 seconds: if a step for two servers got its answers from the other one, or if a copy was found at its target, of which nobody asks the source.
- **Done:** a step says only that it goes on. Which server has answered is noted where it was asked. A copy that is being compared opens the gates of its target only, and if it was to go first at its source, somebody else does that.
- **An open that is answered late** left almost no time for the first byte: after 29 seconds, the program got an error one second later. The 30 seconds now begin with the last thing that the server has said.
- **Free space over SFTP:** numbers that are too large for the product were shown as a small disk. Now nothing is shown.
- **Result:** `TestVisitFrozenSourceOfACopy`, `TestVisitFrozenServerOfAStepAtTwo`, `TestVisitFoundCopyDoesNotHoldItsSource`, `TestCoreContentAfterASlowOpen` and `TestSpace` fail without it.
- **Files:** `internal/queue/copy.go`, `move.go`, `schedule.go`, `internal/volume/read.go`, `internal/rcl/transfer/space.go`

## 2026-12-29 22:06 — Checking a short read and the source of a copy
- **Found** during review of #30. A second file of the same size could be returned with the time of the first. Comparing a copy at the target also let another step try the source before it was clear who had answered.
- **Done** Check the file after a whole read as well. Report the successful lookup at the source even when the target already has the copy. Only that answer or actual copying can confirm the source sign-in. Verification still checks the source again at the end.
- **Result** The new cases failed before the corrections. All 39 tests of opening files passed. The focused queue, upload and WebDAV tests passed with the race detector. Go vet passed.
- **Files** `internal/queue/{copy,files,visit_test,fake_test}.go`, `internal/rcl/transfer/{open,open_test,upload,direct_test}.go`.
- **Next** Test the Linux mount with the updated queue and reader. A provider may need one more request to check a short file.

## 2026-12-29 23:04 — An error after a server was restarted
- **Found:** `TestReadAfterARestart/smb` failed once on a busy computer with "connection error: EOF". After a restart of a server, each of the connections that rclone keeps turns out to be dead with the next question. A question went on for as many times as there were connections at its beginning. But a stream that has just ended can put one more back after that, and then the user saw an error although the server was there.
- **Done:** the question goes on until it has opened a connection of its own, for at most 20 dead ones.
- **Result:** `TestAskAgain` has the case and fails without it. The test with the restart passes 8 times.
- **Files:** `internal/rcl/dead.go`

## 2026-12-29 23:07 — One more empty folder that stayed in the trash
- **Found:** `TestDeleteWhileTheTrashIsEmptied` failed once on a busy computer. For the user, a deletion is over as soon as that is written down, and its step is still on the list for a moment. If the thing was deleted for good just then, the empty folder was left to that step, which never looked again.
- **Done:** that step looks again at its end if somebody has left the folder to it.
- **Result:** `TestFolderOfAStepThatIsAboutToEnd` fails without it. All tests of the queue pass.
- **Files:** `internal/queue/{schedule,trash}.go`

## 2026-12-29 23:16 — Deleting for good over SFTP that stopped in the middle
- **Found:** `TestCancelledWhileTheServerIsDeleting` failed now and then. Before the engine deletes something for good over SFTP, it takes the rights of others away from the folder in the trash. If a look at that folder was on its way at this moment, its answer had the old rights and was taken for a folder that somebody had exchanged. The whole deletion stopped, and what it had not touched could not be put back.
- **Done:** an answer is compared only with what was known before the question.
- **Result:** `TestEraseLooksWhileTheTrashIsClosed` failed 5 of 5 times and passes 100 of 100 times. It also shows that a folder that is really exchanged at this moment is still found.
- **Files:** `internal/rcl/transfer/erase_sftp.go`

## 2026-12-29 23:35 — The look at the trash, once more
- **Found** in the review: with the correction above, a look that began before the trash was closed was compared with nothing. If somebody put another folder in its place in just that moment, a single file of the same name could be deleted there.
- **Done:** if the trash was closed during a look, the engine looks again.
- **Result:** `TestEraseLooksWhileTheTrashIsClosed` has this case too, and the file is lost without it.
- **Files:** `internal/rcl/transfer/erase_sftp.go`

## 2026-12-29 23:50 — The empty folder in the trash, once more
- **Found** in the review: a step to which the empty folder was left looked for it twice, if it had taken the folder away before its end. Between the two, the next step of the same transfer could have made the folder again, and then lost it.
- **Done:** a step looks once. And whoever gets a folder in the trash says that it uses the folder before the next one has its turn there. There was a moment in which nobody seemed to use it.
- **Result:** `TestFolderThatIsMadeAgain` and `TestFolderIsUsedBeforeTheNextTurn` fail without it. All tests of the queue pass.
- **Files:** `internal/queue/trash.go`
## 2026-12-28 16:27 — Connections as folders: the contract
- **Done:** `internal/volume` has the interfaces of `docs/design/volumes.md`, section 9, with a file for each part. The routes, the events and the types of the screens are there, the database has version 7 with the table `volumes`, and `go-fuse` 2.11.0 is a new dependency (BSD).
- **Shared rules:** the names that belong to filebridge, and the rule about links that lead back, are in `internal/names` now, because the queue and the volumes have to agree on them.
- **For the tests:** the SSH server can freeze one folder and says how many requests wait there. An HTTP server ignores ranges.
- **Files:** `internal/volume/`, `internal/names/`, `internal/wire/volume.go`, `internal/api/volumes.go`, `internal/engine/volumes.go`, `internal/queue/visit.go`, `internal/rcl/transfer/open.go`, `internal/testssh/frozen.go`, `ui/src/engine/types.ts`

## 2026-12-28 16:27 — Connections as folders of this computer: the service and the engine
- **Done:** the list of volumes with their places, mounting and unmounting, and what a crash leaves behind (`internal/volume`). The engine never asks the system about something in its own volumes: a copy out of one comes from the server, the page Files too, and everything else is refused, also for key files, connections of this computer and imports. Programs get their answers before the computer goes to sleep.
- **Result:** the tests of the touched packages pass with the race detector. In a copy with the FUSE front, an engine that was killed 85 times around a mount came back with the volume, or with nothing mounted.
- **Decided:** a folder with a mounted volume in it cannot be moved or deleted with filebridge, because the volume would go along into the trash.
- **Files:** `internal/volume/{service,mount,place,rows,dead,events}.go`, `internal/engine/{volumes,sleep,own}.go`, `internal/rcl/guard.go`

## 2026-12-28 16:27 — A connection as a folder: the screens
- **Done:** the row of a connection has *Use as a folder…*. The dialog chooses the part, the name and the place, or says what this computer is missing. The row shows each folder with its state, and has *Unmount*, *Copy the path* and *Remove*. A folder that waits for a key, a password or a sign-in has the same question there as a check that has failed.
- **Rules:** a mount that fails leaves nothing behind, so the form can be corrected and sent again. After a mount the connection is checked, because no program has asked the server yet. A connection is not deleted while a folder shows it.
- **Result:** the tests of the screens pass, also those in a browser, all with the fake engine. Tried once by hand with the engine: a real mount, a program in it, an unmount by another program, and eight names and places that the engine refuses.
- **Corrected:** two browser tests of moves that depended on the speed of the computer.
- **Files:** `ui/src/screens/connections/VolumeDialog.tsx`, `Volumes.tsx`, `FolderChoice.tsx`, `volumeWords.ts`, `ui/src/fake/volumes.ts`, `ui/src/engine/store.ts`, `ui/e2e/fake.volumes.spec.ts`

## 2026-12-28 16:27 — Connections as folders, read line by line before the pull requests
- **Done:** the first part (reading, on Linux) was read line by line. That found 40 things, each with a proof, and all are corrected.
- **Several could lose something:** when a disk was missing at the server, its files vanished from the folder without an error, and `rsync --delete` then deleted the copies; if something else was mounted at the place of a folder that was off, each start of the engine closed that disk (mode 0), and behind a link it closed a folder of the user.
- **Others:** a dead file or disk held connections that the transfers needed; a folder that the user had turned off came back after a crash; an open file could be half old and half new over `chunker` or if the new one had no time; a wrong new password was sent several times.
- **Rule for all of it:** what is not certainly complete is an error and never a shorter list, and the engine changes nothing that it has not made itself.
- **Result:** each correction has a test that fails without it. Tried with the real kernel, in a namespace of its own.
- **Files:** `internal/volume/`, `internal/rcl/transfer/open.go`, `internal/queue/visit.go`, `cmd/filebridge/mount.go`, `ui/src/screens/connections/`, `docs/design/volumes.md`

## 2026-12-29 03:07 — Mounted folders: one made-up list of processes for all tests on macOS
- **Found** at GitHub: on a system without `/proc`, each test of the volumes made a folder in its place and took it away at its end, also from the tests that ran beside it. So `TestWriteAfterACrash` failed now and then.
- **Done:** all tests share one, for as long as they run. On Linux with `/proc` out of sight, the old way failed in three of four runs, and the new one never.
- **Files:** `internal/volume/{dead,service}_test.go`

## 2026-12-29 07:56 — A folder that did not come back after the start
- **Found** at GitHub, on a computer that was very busy: after the engine was killed and started again, a mounted folder stayed away, because the disk with its place had not answered within three seconds. The same can happen right after a sign-in, and nobody would try it again.
- **Done:** the engine tries it again after 5 seconds, and then with longer pauses for about nine minutes, unless somebody has mounted, unmounted, changed or removed the volume meanwhile.
- **Result:** `TestServiceComesBackOnASlowDisk` fails without it.
- **Files:** `internal/volume/{service,mount}.go`, `docs/design/volumes.md`

## 2026-12-29 20:37 — What the second reviewer found in moving and deleting in object stores
- **Notes:** eight, and all were right. The ones that matter most:
  - If the answer of the engine broke off while it counted, a command took that for "nothing is copied" and began without the question.
  - The number of requests for the first file was taken for all others, although each part of a large file is a request: ten files of 512 GiB behind a small one counted as 165 requests and not as 10,455, so nobody was asked.
  - How long a bucket keeps something was counted from the end of a deletion. For a folder that takes two days, the trash showed a day that was two days too late. It counts from the first file now, and a rule with a fixed date is no longer rounded up.
  - If somebody cancelled at the moment of the last error, the reason was written nowhere.
- **The manual** says now who asks before many copies: the screens, and a command that can ask. A script gets no question, and neither does putting something back.
- **Left:** if a service says the sizes of some files and leaves out those of others, an empty file can still stand for one of those.
- **Result:** each correction of the program has a test that fails without it.
- **Files:** `cmd/filebridge/{size,mv}.go`, `internal/queue/{relocate,replace,plan,trash}.go`, `internal/rcl/transfer/store_s3.go`, `ui/src/screens/files/sizes.ts`, `README.md`

## 2026-12-29 22:10 — One first attempt after a connection changes
- **Done** Joined the sign-in corrections with the copy and move changes. Reserving a connection and recording its current sign-in now share a lock. Cancelled steps stop before the request. Late answers and listings belong to the old connection.
- **Result** Tests for cancelled calls and an old upload hiding a new timeout both failed before the fix. They passed with the focused password, retry, visit and folder tests under the race detector.
- **Files** `internal/queue`, `internal/volume/list.go`, `internal/connection/jump.go`, `internal/engine/size_test.go`, `docs/design/engine.md`.

## 2026-12-29 22:11 — Checking the offset, the last bytes and shared connections
- **Done** Joined the pending FTP, SFTP and stream changes with the short read and WebDAV lock fixes. A response of the requested length can still start at the wrong place. The reader starts over when the status and range disagree and propagates errors at the end of the response.
- **Done** A closed reader cannot cut a shared SFTP connection later. Only one outstanding check per shared connection can be waiting for the server.
- **Result** The new wrong-offset and broken-response cases failed before the fixes. The focused HTTP and stream tests passed. Both shared SFTP tests failed before and passed with the race detector in 30 repetitions after.
- **Files** `internal/rcl`, `internal/rcl/transfer`, `docs/design/volumes.md`.
## 2026-12-29 10:40 — Mounted folders, read line by line once more
- **Found** in the front, the places, the engine, the commands and the screens, among 50 points:
  - An unmount could take away another mount of the user, if something was mounted on a folder above the volume.
  - While a server was away, a folder looked as if it did not exist, so a mirror that checks its source first would have deleted its copies.
  - The engine could wait for its own mount for ever: through a link that led into a volume, through options with the path of a file, and in an import.
  - One link in the trash that led to a volume stopped the whole deletion.
  - With a silent disk, no folder of the computer could be moved, and a volume on a healthy disk could not be mounted.
  - A volume did not come back after a crash if the system refused the mount once, and "at each start" could not be switched off while it was being tried.
- **In the screens:** a click after typing was lost, a question came back after "Cancel", two folders of one connection were checked as one, and a folder that waits had no button. After a mount the page always checks the connection, because the engine sends no refused password twice.
- **Result:** each correction has a test that fails without it. All tests with real mounts pass, also in the namespace that the CI uses.
- **Files:** `internal/volume/{mount,place,service,dead,topped}.go`, `internal/volume/fusefront`, `internal/engine/{size,own,volumes}.go`, `internal/rcl/guard.go`, `internal/imports/files.go`, `ui/src/screens/connections`

## 2026-12-29 16:15 — Mounted folders: what was learned before a change of the connection
- **Found** by two readers who looked at how the corrections of this part, of saving and of connections work together:
  - Whoever typed a new password for a server on the way sent it twice if it was wrong: once for the mounted folder behind it, and once with the check of the page. The same happened the other way round.
  - An answer from before a new password opened the gate for a second try with the wrong one.
  - Programs heard of the free room of the old server for up to a minute.
- **Done:** a check waits for a try that is on its way at a server before or behind it, and takes its answer. What was asked before a change opens nothing any more.
- **Open:** if a server on the way and a server behind it both have a mounted folder, one mistake in the password is still sent twice.
- **Files:** `internal/queue/{gate,visit}.go`, `internal/engine/size.go`, `internal/volume/{common,core}.go`, `internal/connection/jump.go`

## 2026-12-29 22:18 — Linux read-only mount on the updated reader
- **Done** Integrated the Linux mount, commands and screens with the reviewed reader. A transfer with an old sign-in can occupy the last connection. A busy server is retried at the normal interval while that transfer runs, and a timeout with the new sign-in still counts.
- **Result** The full queue caught an early failure on a busy server. After the correction the queue and Go vet passed, as did five repetitions of the focused cases with the race detector.
- **Checks** Linux FUSE and acceptance tests passed, including a killed engine, wrong password and a mirror. The UI built, type checks and lint passed, 1,468 UI tests, 69 browser tests with the fake engine and nine with the built engine passed. The SMB restart case passed ten times with the race detector.
- **Platforms** Built for Linux and macOS on amd64 and arm64, and Windows on amd64. The mount was exercised on Linux only.
- **Files** `internal/queue/{gate,gate_test,visit}.go` and the Linux mount changes above.

## 2026-12-30 00:38 — Mounted folders: four small points of the review
- **A key file behind a link:** after a link, ".." leads to the folder above its target. The engine looked at the path as it is written, so such a path could lead it into a folder that it shows itself. It follows the path as the system does now.
- **A setup that takes a while:** the file with a key was only looked at when it was typed. If its folder is mounted before the next question, the engine would have read from itself. It looks each time now.
- **Not at each start any more:** for a folder that had not come back after a crash, this was written down in two steps. After an error in the second one, the engine and its database said different things. It is one step now.
- **An import** said "there is no such file" about a certificate in a mounted folder. It says now that filebridge uses no file from there.
- **Result:** `TestKeyFileBehindALink`, `TestSetupWithAFileInAVolume`, `TestServiceTurnedOffAfterACrash` and `TestCertificateFile` fail without it.
- **Files:** `internal/engine/volumes.go`, `internal/rcl/questions.go`, `internal/volume/{rows,service}.go`, `internal/imports/keys.go`
## 2026-12-27 13:08 — Writing in mounted folders: the contract
- **Done:** section 11 of the design has its interfaces, tables, routes and the division of the work into five parts. The tables and every step of their rows are built (`internal/changes`, database version 8); everything else returns "unsupported". No volume can be written to yet.
- **Corrected in the rules:** what a program has read is forgotten with the engine, so its next save counts as a conflict if the file was changed since; a database that begins anew must not delete the files of the old one; a file that is saved every second is sent once a minute; a program may save while a transfer only reads the file; a rename or a deletion is for the file that the program has seen.
- **Result:** a model with programs, the queue and crashes at random loses no version that was closed. Eight changes that break a rule on purpose each made a test fail.
- **Next:** the five parts side by side; then the option for writing.
- **Files:** `docs/design/volumes.md`, `internal/changes/`, `internal/spool/`, `internal/testspool/`, `internal/volume/writing.go`, `internal/state/changes.go`, `internal/api/changes.go`, `internal/wire/change.go`

## 2026-12-28 04:11 — Saving through folders: five corrections side by side, joined and tried as one
- **Done:** five reviews had attacked how programs save in a mounted folder and found 45 things. All of them are corrected, and all of it is together now.
- **The worst:** `rm -r` emptied the folder behind a link at the server; a program that outlived its engine replaced the version of somebody else; the copy of a conflict and what vim saves were open to all at the server; one write that never fits deleted everything that could still be put back; `rm` said yes, and an older version was there again.
- **Hangs:** nobody waits for the copy of a large file any more, and whatever holds a folder has 30 seconds. FTP folders take new files.
- **What the five did to each other:** a silent folder held up the deletion of files that no server has seen; a fetch that takes its room first lost its file if that was renamed in this moment; the index for what is due did not know "send now"; `chmod -R` went through links. Each has a test that fails without its correction.
- **Found by the attack on the whole:** if the server got a version in the moment in which its program went on, the next one was a conflict with nobody, and a `chmod 600` said yes and changed nothing. Both only when the core had not heard of it yet. In the same moment a file could be missing in the list of its folder for some tenths of a second, as also before all of these corrections.
- **Proof:** for each of the 45, its correction (or for the screens, the new file) was taken out of the joined code, and its test failed. The models know slow disks, cuts, permissions, links and a missing disk now, and ran with thousands of seeds. The built program was tried with every copy late and slow.
- **Open:** `chmod` on a file whose next version still waits closes only that one, and not yet the one at the server; a mix of two versions with the same size and time is not noticed; WebDAV, `wide links` and shortcuts of online services do not say what is a link; Use% in `df` is near 100%.
- **Files:** `internal/volume/`, `internal/changes/`, `internal/spool/`, `internal/queue/{away,send,volumes}.go`, `internal/rcl/`, `cmd/filebridge/unsent.go`, `ui/src/screens/{transfers,unsent}/`, `docs/design/volumes.md`

## 2026-12-28 18:51 — Saving in mounted folders, on top of the last corrections below
- **Done:** the layer for saving stands on the moves between connections, the marks of the trash and the later checks of a copy. The tables for it are the ninth version of the database now.
- **Joined:** if one of several tries says that a new version can have its name although nobody could read it there, the next answer does not take that back. Copies had that rule already, and what programs save has it too. The content is still on this computer then, whatever the server says.
- **Result:** the new rule has a test that fails without it (`TestSendOneOfTwoTriesCannotReadIt`). What an update of an old database has to take back in the tests is one more list there.
- **Files:** `internal/queue/send.go`, `internal/state/schema.go`, `internal/queue/doubts_test.go`

## 2026-12-29 10:55 — Saving in mounted folders, read line by line once more: the spool, the queue, the core and the front
- **Found:** six readers went through both parts line by line, and hostile ones through the corrections. The heaviest here:
  - If a disk could not say its free room, or said it late, every deleted file that could still be put back went, and the save failed all the same.
  - A deletion or a rename was done later although the program had got an error for it.
  - What a program had made private could be open to others at the server: with the mode 0, after a `chmod` beside a list that was on its way, or in the copy of a conflict.
  - On SMB, FTP and WebDAV, a file with `／` in its name was cut off after a save. With a list that was not complete, `rsync --delete` deleted the copies.
  - While a program was killed as it saved, others read half a file, and what they saved afterwards was never sent.
  - A file that is saved every second was never sent if each version was a new file with the same name, or if the program set its permissions each time.
  - When these corrections came together with those of reading: while a server was away, a folder in which programs can write said "No such file" where one that can only be read gave the error. The kernel does not ask for the folders on the way there, so the front does it now.
- **Also:** the user hears of a conflict if its first version never came to the server. A change remembers that in the new column `untold`, as long as these tables are not released.
- **Result:** each correction has a test that fails without it. A new random test has two folders, several writers at one file, renames and late news.
- **Files:** `internal/spool`, `internal/changes`, `internal/queue/{away,send,volumes}.go`, `internal/volume/{writable,writer,overlay}.go`, `internal/volume/fusefront/write_linux.go`

## 2026-12-29 15:08 — A renamed file with the size of its version before
- **Found** at GitHub by the test that lets programs do random things in a mounted folder: a file had 0 bytes for a moment, and 10 on the disk beside it. The program had renamed it while its new version was just getting its name at the server. The queue took the new version along, and the volume went on with what the program had seen before. The content was always right.
- **Done:** a rename waits for such a version and looks again. Late news of the queue no longer reach another folder that has got the old name, a file that was just deleted does not come back, and a renamed file can be opened also where the server does not say its size.
- **Why no test had seen it:** the tests of a volume have a queue that only says what the real one does, and here the two differed. It does the same now, and `TestVolumeRenamesWhatGetsItsName` has the real queue below the real volume.
- **Tests:** 36 random runs in a real mount, also on two slow processors. The model of the queue was wrong in one case, and `TestWhatWaitsHoldsUpNobody` no longer depends on how often the queue looks for work.
- **Files:** `internal/volume/{writable,writer,overlay,list}.go`, `internal/queue/{volume_core,send_model,many}_test.go`

## 2026-12-29 16:17 — Saving in mounted folders: a change of a connection hides nothing
- **Found** by the readers who looked at the parts together: a change of any connection, also of one that has nothing to do with it, made every mounted folder forget what programs had just saved, renamed or deleted there. If a list from before that was still on its way, a saved file was missing in it for a moment, and a program that mirrors the folder would have deleted its copy.
- **Done:** what our own steps have done stays known until a newer list has it. The random model of the writing programs changes connections at any moment now.
- **In the screens:** Files no longer says that a transfer is still at work with something that a program has saved and nobody has sent. It shows the file and what helps. The fake engine refuses what the real one refuses.
- **Files:** `internal/volume/{common,overlay}.go`, `ui/src/screens/files/useTasks.ts`, `ui/src/fake/changes.ts`

## 2026-12-29 03:03 — Saving in a mounted folder on a disk that stands still
- **Found** at GitHub, where a disk stood still for 14 seconds: the two seconds after which a saved file is sent were over before the program had the answer to its `close`. So the server had the file when `rsync` wanted to give it its time, and `rsync` ended with an error.
- **Done:** on a slow disk, the two seconds begin with the answer, and they stand still while a program waits to set the time (`Steps.Hold`). With seventeen `rsync` at once and a quarter of a second for each write to the database, 61 of them had failed, and none does now.
- **Found on the same slow disk:** the queue can tell of a sending when a program has long renamed or deleted the file. The old name came back into the folder then, for some seconds. Each of these news has a time now, and older ones do not hide newer ones.
- **Tested:** the random model of the volumes has such late news too, and looks for names that have gone after each of them. It finds the old fault in several of 100 rounds, and none in 400 now. Its stand-in for the queue was wrong in one case, which it found as well: a deletion left a file at the server that was sent in the same moment.
- **Files:** `internal/volume/{writer,writing,writable}.go`, `internal/queue/{away,send,volumes}.go`, `internal/changes/news.go`, `docs/design/volumes.md`

## 2026-12-29 10:55 — Saving in mounted folders, read line by line once more: the commands and the screens
- **Found:**
  - `connections rm` and `mounts rm` deleted the only copy of files that stay on this computer without a word. They name them first now, and remove nothing if nobody can say which ones there are.
  - "Another place…" with the place unchanged sent half a file over the good one, and "Send it all the same" was lost if the queue was just trying the file.
  - Late answers closed or replaced the question that was open by then. "Try all again" brought back what a program had deleted meanwhile.
  - The warning about a missing disk came only once, and nobody said where the files are that were saved meanwhile.
- **Result:** all tests pass, also with real mounts, and 76 in the browser with the fake engine.
- **Files:** `cmd/filebridge/{unsent,connections,mount}.go`, `internal/engine/{changes,spool}.go`, `internal/volume/unsent.go`, `ui/src/screens/{unsent,connections}`, `README.md`

## 2026-12-29 22:05 — Reading an open file after a rename
- **Found** in the volume model, seed 92184. A timeout at the new name reached the program as a missing file at the old name.
- **Done** The reader reports the error from the new name and can try again on the same open file. A late reply cannot replace a reader that has switched to a local edit.
- **Result** The new timeout and recovery test failed before the fix. It passed afterwards, as did the rename, deletion and concurrent writer tests with the race detector. Seed 92184 passed three times with the detector and three times without it.
- **Open** Seed 92870 still showed a different file number once in three runs without the race detector. All three runs with it passed.
- **Files** `internal/volume/writable.go`, `internal/volume/write_edge_test.go`

## 2026-12-29 22:14 — Keeping the original file number after a failed replacement
- **Found** Seed 92870 reproduced an intermittent wrong file number when an editor replaced a file, the previous upload was reported late and the local write failed.
- **Done** The sent file keeps its own number when another file inherits its base. The model compares a conflict at the precision of the server and repeats both observations when it sees a known concurrent rename.
- **Result** A deterministic regression failed three times before the fix and passed ten times afterwards. Seed 92870 passed 50 repeats. All 2,000 model runs from 91000 through 92999 passed, including 92184 and 92870. The volume and changes packages and Go vet for queue and volume passed.
- **Files** `internal/volume/{writer,write_away_test}.go`, `internal/queue/{volume_model_test,volume_visit_test}.go`.

## 2026-12-30 00:21 — Saving, step by step at random once more
- **Found** by the same random test when it ran in encrypted folders. These five can happen in every folder:
  - If a deletion or a rename got no answer, the next try could take away what somebody else had saved there meanwhile.
  - A program could be in conflict with itself: its file got the name of a conflict although nobody else had changed anything.
  - A file that a program had made private looked public again after another program had read it.
  - Two different files could have one number, and then programs take them for one file.
  - After a restart, a version that was sent already could stay on the disk of this computer until the next one.
- **Done:** each is corrected and has a small test of its own that fails without it.
- **Files:** `internal/queue/{move,volumes}.go`, `internal/volume/{list,overlay,writable,writer}.go`, `internal/rcl/sftp.go`

## 2026-12-30 01:23 — Two tests that depended on how fast the computer is
- **Found** at GitHub: `TestAnotherDiskAtThePlaceOfAVolume` was skipped once on Linux, because the pretended front said that a mount had gone before it had put the folder below it back. On macOS, a new test changed the level of the log for the whole process, while what an earlier test had left of a `cache` connection was reading it. The engine sets that level once, before there is a connection.
- **Done:** the folder comes first, as with a real mount, and all tests of `internal/rcl` start with the same level. Both old states fail when the computer is made slow at that point, and the new ones pass.
- **Files:** `internal/engine/volumes_front_test.go`, `internal/rcl/{helpers,spool,questions,oauth_errors}_test.go`

## 2026-12-30 02:12 — The room of the spool, and a copy that has just begun
- **Found** on macOS at GitHub: 403 of 1,600 writes were refused with "no room". Where nobody asks the disk for its room yet, it counted as the largest number there is, and became negative as soon as a file went.
- **Done:** a disk without a limit counts as half of that. From the review: a file with very many holes keeps its room, a write to a file that shares its room with a copy counts what the copy needs then, a file that is copied again and again does not keep all that were before it in memory, and a `Sync` waits for the content of a copy that has just been made.
- **Result:** 49 tests of the spool pass with the race detector. Each correction has a test that fails without it.
- **Files:** `internal/spool/`

## 2026-12-30 02:12 — What the reviews of saving have found
- **Rights:** a private file could be open to its group if the mode that was worked out for it was 0, or if a server takes over only a part of a mode. A folder that becomes a link in the last moment does not lead a `chmod` elsewhere. A `chmod` that has waited for the server does not reach a file that a transfer puts there meanwhile. A mode that a server leaves out stays unknown. The owner of a file on this computer can change its permissions also if he may not read it.
- **Links:** one on a server that does not tell its target counts as a link, so `rm -r` stops there. A program can take away an empty folder of its own behind a link.
- **Sending:** a version whose file is gone at the server is a new file in another folder, and does not wait there for a word of the user. A complete copy on a disk that goes away waits for the disk, and is not sent twice. A copy of an open file that fails leaves no row behind. After "put back", the answer says what is left.
- **After an unmount:** if what programs have seen cannot be written down, the next engine knows that it does not know it. A folder that somebody has open is found again after an outage, also if the one above it has another name.
- **Not changed:** two spellings of one name (a volume refuses the second one before), a deletion by a program whose view was lost (it goes to the trash, see the design), a missing disk for `Recover` (its caller says so), and the search for neighbours (1.3 ms for each deletion beside 10,000 files that wait). A folder that two computers make at once is a gap, and the design says so.
- **Result:** each correction has a test that fails without it. All tests of the changed packages and 3,592 new random scenarios pass, and the random test now also notices half a version at the server.
- **Files:** `internal/{changes,queue,volume}/`, `internal/rcl/{rights,rights_unix,sftp,erase_linux,erase_darwin}.go`, `docs/design/volumes.md`

## 2026-12-30 02:52 — What the second review and the random test of saving have found
- **From the random test:** a program opens a new file in the moment in which the disk fails for the one that has written it. Nobody noted what it had seen, so its next save took the place of what somebody else had put there. It is a conflict now, as in every other case. The test itself takes an open for seen now, as the design says, also if the file cannot be read then.
- **From the review:** `Follow` moves only the change, refuses a place that is taken, and leaves the list of what the server has alone. A cut of a file with several copies counts what these need, and a write looks for copies only if there are any. A folder that has another name now, or is gone, is no longer the own one of the program that has made it. `internal/rcl` builds on other systems with Unix again.
- **Result:** changes 40, volume 311, spool 49, queue 821 and fusefront 109 tests pass, and 10,000 new random scenarios. Each correction has a test that fails without it.
- **Files:** `internal/changes/queue.go`, `internal/spool/{content,folder}.go`, `internal/volume/{links,writable}.go`, `internal/rcl/erase_other.go`

## 2026-12-30 02:52 — More time for two tests and for an installation
- **Found** at GitHub: on a slow Mac, a call of 0.3 seconds had no time left to get to the SSH agent, so its error was another one. A server of Ubuntu said nothing for half an hour while the browser for the tests was installed.
- **Done:** these calls have a second, and the installation begins anew after five minutes, three times. The CI notices if the new test of an open folder is skipped.
- **Files:** `internal/rcl/jump_key_test.go`, `.github/workflows/ci.yml`, `scripts/test.sh`

## 2026-12-30 08:53 — A change that is deleted while its program renames it
- **Found** by the third review: `Follow` gave another place also to a change that had lost its own meanwhile, so people would have found a deleted file under a name that it never had.
- **Done:** it stays where it was, and the program looks once more what is there. The test fails without that. The other note, about a sleep in a test, does not apply: these tests run on a clock of their own.
- **Files:** `internal/changes/queue.go`, `internal/volume/writable.go`

## 2026-12-30 09:11 — A test of a held file on a slow computer
- **Found** on macOS at GitHub: `TestFileThatIsHeld` looks whether a file is still held after a new connection and a whole read. That took longer than the two seconds for which it is held.
- **Done:** how long a file is held is a value of `Files` now, as for how long a stream rests, and this part of the test has eight seconds. For programs, nothing changes.
- **Files:** `internal/rcl/transfer/{files,open}.go`, `internal/rcl/transfer/{open,open_dead}_test.go`

## 2026-12-30 10:58 — A file that gets its name between two looks
- **Found** on macOS at GitHub: after a move with cut connections, one file was at the target twice, the second time as `a (2).txt`. The answer to a rename was lost, and the server did it right after the engine had seen the temporary file and before it looked at the final name. So the engine took its own copy for the file of somebody else.
- **Worse, found by the new tests:** when a copy replaces a file and the second rename is refused, the old file goes back. If the answer to that was lost, and it happened between two looks or right before the next rename, a server that puts files over others lost the old version. No server and no user is known to have met this.
- **Done:** if a file seems to be at two places or at none, the first place is looked at once more. Where a server may replace files, the new file waits up to two minutes for an old one that can still be on its way back. For OpenSSH, which gives a file two names for a moment, nothing is deleted before the old name is gone.
- **Result:** new tests let the server do a lost rename right before each single request that follows, on five kinds of servers, with and without a new start of the engine. They fail without each of the corrections, and all 880 tests of the package pass. `Move` was right before.
- **Files:** `internal/rcl/transfer/{upload,replace,files}.go`, `internal/rcl/transfer/meanwhile_test.go`, `docs/design/engine.md`

## 2026-12-30 10:58 — What the first review of the second half of saving has found
- **Done:** if the disk fails right after a saved copy has got its name, the copy goes away again, and the answer names the size that was written. A folder with files such as `1.jpg` is not taken for the one of the spool. In the screens: a kept file that a program still writes is not announced as deleted, a list that could not be read again is no promise, the folder in a question can be looked at again and says why it is not complete, all files of a long list can be reached, and the focus stays when a link goes away. Three sentences of the README are more exact.
- **Not changed:** the name `database` in the folder of the spool stays allowed, or the engine would not start after a damage of its database. `engine stop` counts right before the end: what a program saves in that last moment is sent after the next start, and only the notice is missing.
- **Result:** each correction has a test that fails without it. 1,521 tests of the screens pass.
- **Files:** `internal/engine/{changes,own,spool}.go`, `internal/spool/folder.go`, `ui/src/{app,components}/`, `ui/src/screens/{unsent,connections,files}/`, `README.md`

## 2026-12-30 11:23 — A file that is opened while half of it goes aside
- **Found** at GitHub, on a slow computer with the race detector: `TestVolumeWithFilesThatStayOpen`. A program was killed while it wrote, and another one got "Input/output error" for the good file. It had opened that in the moment in which the engine writes down that the half is put aside.
- **Done:** whoever opens the file just then waits until the half has gone, and gets the good one. No content was ever wrong or lost.
- **Also:** the random test did not know in one of its branches that what is written to a file during its deletion stays (scenario 25334, a fault of the test).
- **Result:** a new test holds the database up in that moment, for reading, changing and appending, and fails without the correction. All 312 tests of the package pass, and 3,000 new random scenarios.
- **Files:** `internal/volume/{writable.go,write_together_test.go}`, `internal/queue/volume_full_test.go`, `docs/design/volumes.md`
## 2026-12-28 21:07 — Connections that can change
- **Done:** names, notes, groups and two folders for each connection, a search and four orders for the list, and second connections with the same sign-in; and another server, user, folder or key for one that is there.
- **Rules:** a saved password goes only to the server for which it was entered. What depends on a connection, such as a transfer or something in the trash, goes to no other place without a question. Nothing becomes public without a clear yes.
- **How:** both parts were built, read line by line twice, corrected, and joined.
- **Found by the first complete run:** "Try again" for a saved file went on if its request had just ended, and could send a file before all of it was on the disk (`internal/volume/unsent.go`). That correction is part of the work on saving through folders.
- **Result:** 1,475 tests of the screens and 84 browser tests pass, and so do all parts of `scripts/test.sh` but for two tests that depend on the speed of the computer (`TestVolumeOfAnEngineKilledWhileProgramsSave`, `TestRealBackend`), which pass alone.
- **Open:** the server on the way to another one cannot change yet. No real online service was asked.
- **Files:** `internal/{store,connection,policy}/`, `internal/rcl/hostkeys.go`, `cmd/filebridge/{details,change}.go`, `ui/src/screens/connections/`, `docs/design/connections.md`

## 2026-12-29 13:12 — Connections that can change, read line by line once more
- **Found:** six readers went through the three parts about connections and files, and hostile ones through the corrections. The heaviest about connections:
  - If a connection was led to another server while it was just being opened, the old server could get the new password. What is being opened reads all of its options as they were now.
  - A change of the root or of a part size threw away a sign-in that had been renewed, and a new sign-in at Jottacloud left a connection that could not be opened.
  - Nobody was asked about files that a program had deleted before they were sent, about a link that was just being made, and about files that a page was still handing over.
  - A password that somebody took out of an address stayed in the backup copy of the store.
  - While one change was being saved on a slow disk, no other connection could be opened.
- **In the screens:** a late answer took the focus, so that a note could end up in the field for the password, or led people back from another page. A sign-in that was seen elsewhere lost the note, groups and folders of the new connection. "Was not changed" was said although something was saved.
- **Result:** each correction has a test that fails without it.
- **Files:** `internal/rcl/{storage,guard}.go`, `internal/connection`, `internal/store`, `internal/volume/unsent.go`, `cmd/filebridge/change.go`, `ui/src/screens/connections`

## 2026-12-29 17:55 — Connections that can change, together with the mounted folders
- **Found** by two readers who looked at how the corrections of this part and of the mounted folders work together, and corrected:
  - The question about the key of a server could open late, over another dialog, and take letters out of the password that somebody was typing there. The damaged password was saved. It waits now until the other dialog is closed.
  - The questions about a file that was not sent, and the choice of a folder for a mounted one, went on showing the folders of the server to which the connection led before.
  - "Go to the connections" led to a list that could hide the connection with the problem. The address names it now (`?at=`), and the list shows it.
  - The question before a connection leads elsewhere said of deleted files that they go to the new place.
- **Left:** whoever types in the search of the list just when such a question comes can lose letters there.
- **Files:** `ui/src/screens/connections/`, `ui/src/screens/unsent/`, `internal/connection/change.go`

## 2026-12-30 11:48 — Two tests on a slow computer
- **Found** in the CI of the pull request before. `TestCancelledInAnObjectStore`: a copy to the trash whose answer was lost came half a second after the deletion was cancelled and removed, right before the test looked at the bucket. The engine warns of such a copy, and the original is at its place, but the check knew that only for a move and for putting back.
- `TestVolumeOfAnEngineKilledWhileProgramsSave`: a program needed half a second to start, and the engine had unmounted the folder by then. With all rights, as in this test, it saved in the empty folder below for ever. Everybody else gets "Permission denied" there.
- **Done:** the check allows one late copy in the trash, and the program ends if its folder is no mount. Both failures were made on purpose first, and are gone.
- **Files:** `internal/acceptance/{objectfaults,volumewriting}_test.go`

## 2026-12-30 14:22 — What the reviews of the changing connections have found
- **Connections:**
  - A new API key or passphrase of a Storj connection makes another access grant, and nobody was asked about what still waits there. The question comes now, as for a grant that somebody enters.
  - Whoever was just opening a connection while a change of it was being saved could get "the server did not answer in time". Now they open it once more, as it is by then.
  - The question before a connection leads elsewhere left out files that were deleted before they were sent, although people can put them back. An address with a password in it now needs the same `where` as a password.
  - A sign-in whose connection was only found by its name deletes nothing any more: it says that the old connection is still there.
- **In the screens:** a connection whose secret address changes counts as one that leads elsewhere. A dialog for another name closes then, and a question that is still open starts nothing at the new place.
- **Mounted folders:** right after a rename of a folder, a second program that opened a file there to write to it could get a file of its own, so the first one did not see what it wrote. That was one run in 200 of `TestVolumeOpenFiles`, and none in 1,400 now.
- **Tests:** in `TestProgramChangesTheModeOfAFileThatGoes`, the copy could be over before the program looked. It is on its way now for certain.
- **Result:** each correction has a test that fails without it.
- **Files:** `internal/connection/change.go`, `internal/rcl/{open,storage}.go`, `internal/engine/core.go`, `internal/volume/{writable,overlay}.go`, `cmd/filebridge/change.go`, `ui/src/screens/{connections,files}/`
## 2026-12-28 21:07 — More of what a file manager can do
- **Done:** new empty files, second copies, cut, copy and paste, folders that open during a drag, and lists as text; a search below a folder, and the sizes of folders; files of other programs that are dropped, pasted or uploaded.
- **Where they met:** a cut or a copy of what a search has found, and a search whose connection leads somewhere else by now, which is forgotten.
- **Found while joining:** files that a page was still handing over did not count among what depends on a connection. Whoever led it to another server meanwhile was not asked, and the files went there. Now they count (`TestDropWhileItsConnectionChanges`).
- **Result:** 1,627 tests of the screens, 101 browser tests and all parts of `scripts/test.sh` pass.
- **Open:** a real file manager, Firefox and Safari were not tried. Two volumes on one disk are not always recognised, so a full disk can still end a copy.
- **Files:** `internal/{walk,drops}/`, `internal/engine/{folder,walks,drops}.go`, `cmd/filebridge/walk.go`, `ui/src/screens/files/`, `ui/src/engine/handover.ts`, `docs/design/browser.md`

## 2026-12-29 13:12 — More of what a file manager can do, read line by line once more
- **Found** about searches and sizes:
  - Two links that lead back made a search, a count and a copy read without an end, where a server shows no times of folders, as web pages do.
  - At a server that had no connection left, folders that were fine were given up. Now a refusal counts against a folder only if the root of its server has an answer.
  - If the connection was led elsewhere meanwhile, one result mixed both places. The walk ends and says so.
- **About files that a page hands over:** what had failed was deleted if the home folder has two paths. On a full disk the page threw away all that it had handed over; now it waits. The room for the copy to the same disk was given away at the moment of sending.
- **In the screens:** "Replace", "Move to" and "Rename" that were answered for one server also held for the next one, also behind another jump server. "Replace" could take away a file that the question had not named, and "Cancel" did nothing while a disk was silent.
- **Result:** each correction has a test that fails without it.
- **Files:** `internal/walk`, `internal/names/loops.go`, `internal/drops`, `internal/queue/plan.go`, `ui/src/screens/files`, `ui/src/engine/handover.ts`

## 2026-12-29 17:55 — More of what a file manager can do, together with the mounted folders
- **Found** by the same readers, and corrected:
  - A search at a server that takes no more connections sent a new, wrong password five times. It asks the gate again now if the sign-in has changed meanwhile, and sends it once.
  - After the computer had slept, a search or a count gave up folders that were fine, because the mounted folder beside it had an answer already. A list that began before the sleep is asked for once more.
  - A new, empty file could take the name of a file that a program has saved and nobody has sent. It is refused now, as a new folder is.
  - An upload that waits for a file which needs a decision said that this goes on by itself. It says what helps, and leads there.
- **Files:** `internal/walk/walk.go`, `internal/engine/{folder,sleep}.go`, `ui/src/screens/files/useUploads.tsx`

## 2026-12-29 22:20 — File uploads with the volume and trash tests
- **Done** The test engine now has the upload service as soon as connection removal uses it. Restoring from the trash reports `no_room` when the database has no space. The list checks both the connection generation and whether the server follows links.
- **Result** Reproduced the missing service panic and the raw SQLite error on the upload commit. Both tests then passed three times with the race detector, together with selected connection and list checks. Go vet passed.
- **Files** `internal/engine/changes_test.go`, `internal/queue/trash.go`, `internal/volume/list.go`.

## 2026-12-30 15:41 — What the first review of working with files has found
- **In the engine:**
  - What was copied into `.incoming`, the folder for files that a page hands over, was deleted with them. It is refused as a target now, also through a link.
  - A piece that was handed over again after a failed write took its room twice, so another drop could get the room that this one still needed.
  - In a bucket whose key may not ask about single files, `size` of a file said 0 files. It counts the file now, and a search there says that it is no folder. Where nobody may look at all, the reason is said in place of a 0.
  - A search on this computer read the table of the mounts at each folder. It does that once a second now.
- **In the screens:**
  - If only a part of a cut had started, the next key began with that part again and got no further. What has started leaves the clipboard now.
  - Of two search hits with the same name, one in the target and one to replace it, the second copy could be one of the wrong file. The page refuses both together if they need two transfers. Within one, the engine leaves out the second one and says so.
  - Files that were dropped on a folder which was just being moved or deleted went into the folder around it.
  - A search that began before the list of transfers had come marked hits for old deletions, and something that was moved back into a new folder stayed marked with the old one.
  - After a lost answer, the end of a file was read twice, and a disk that was gone by then let the whole handing over fail. And an engine that said nothing more kept a cancelled one in the list for ever.
- **Result:** each correction has a test that fails without it.
- **Files:** `internal/{engine/volumes,engine/walks,drops/write,walk/folder}.go`, `ui/src/engine/handover.ts`, `ui/src/screens/files/{clipboard,requests,useSearch}.ts`, `ui/src/screens/files/Pane.tsx`
- **Files:** `internal/{engine/volumes,drops/write,walk/folder}.go`, `ui/src/engine/handover.ts`, `ui/src/screens/files/{clipboard,requests,useSearch}.ts`, `ui/src/screens/files/Pane.tsx`

## 2026-12-30 15:46 — What a server does later than anybody thinks, and two programs at one moment
- **Asked:** what happens if a server does something later than its caller thinks, or if two programs meet, at *every* moment and not only at those that somebody had thought of. Four readers looked, and two others tried to break their corrections.
- **Object stores that ignore conditions:**
  - A copy of an engine that was killed could still arrive after the next one had made its own, and replace the only copy in the trash with what somebody had saved under the old name since. The next copy waits now until the first one cannot come any more, two minutes at most.
  - In a bucket with versions, such a copy could cover a file that was saved after a way back. The same wait keeps it away.
  - After a cancellation, nobody said that a copy can still come if a second request had made it meanwhile, and one that came to the trash stayed there with a wrong reason.
- **Deleting for good over SFTP and FTP:** requests of a call whose connection was lost can come at any moment of the next one. It gave wrong reasons then, and once, on a full disk, it said that a folder was gone which was still in the trash. Now it begins again with that thing.
- **Mounted folders:**
  - With RENAME_NOREPLACE, a program could replace a file that somebody had just sent to that name from the list of unsent ones.
  - Whoever opened a file while another program was making, emptying, deleting or replacing it could get "Input/output error". It looks again now, as on a disk.
  - A file, a log line or a new folder could become a conflict although only programs of this computer were there, and a new file could wait for ever for a neighbour that had gone.
  - After `rm a` beside `mv b a`, the new file was missing from its folder until the next list.
  - What was saved right after another program had been killed counted as half a file, and stayed on this computer.
- **Tests** that depended on the speed of the computer wait now for what has to happen. Most of them were made to fail first; six limits were changed only from reading.
- **Result:** each correction has a test that fails without it, but for two rare forms in mounted folders (a rename that must replace nothing, and a time for a file that is just being made). The general tests let each request be late before each later one, at 56,000 moments in object stores. Random runs with up to five late requests found two more faults, which are corrected too.
- **Open:** a new way back within two minutes after a start of the engine, on a server without conditions (`docs/design/objects.md`, "Accepted risks"). SMB says "in use" as long as the server keeps a dead connection.
- **Files:** `internal/rcl/transfer/{relocate,hide,erase_sftp,erase_ftp,mark,files}.go`, `internal/volume/{writable,writer,overlay}.go`, `internal/volume/fusefront/write_linux.go`, `docs/design/{objects,erase,volumes}.md`
## 2026-12-28 21:07 — Links to files, old versions and addresses
- **Done:** links to files in S3 with a list of those that work; the old versions of a file in S3, in Nextcloud and of what filebridge itself has replaced, which can be saved to this computer; names and addresses such as `sftp://nas.example/photos` in place of ids, in every command and above the list of connections.
- **Rules:** the address of a link is kept nowhere. Reading an address asks no server, never adds a connection and never repeats a password. If several connections could be meant, nothing happens.
- **While joining:** `versions` and `versions save` take names and addresses too. The table of links comes last in the database, because whoever has used the state before it has the column for uploads already.
- **Also:** a deletion that only an option of the connection keeps back can be tried again, because options can change now.
- **Result:** 1,684 tests of the screens, 118 browser tests and all parts of `scripts/test.sh` pass. With the race detector on a busy computer, `TestSameSignInOnTheWay` needs more time than it has, as before this work.
- **Open:** no real Nextcloud and no bucket at Amazon was asked. Putting an old version back in its place comes later. A web address with `%2F` in a name does not fit its own connection afterwards.
- **Files:** `internal/{links,address}/`, `internal/rcl/share/`, `internal/rcl/transfer/versions.go`, `internal/engine/versions.go`, `cmd/filebridge/{share,versions,place}.go`, `ui/src/screens/{shared,files,connections}/`, `docs/design/{services,connections}.md`

## 2026-12-29 03:41 — Old versions: a test that was in a hurry
- **Found** at GitHub on macOS: `TestSavingAVersionIsBrokenOff` gave Ctrl+C 50 milliseconds to be heard. On a slow computer the file was saved by then, and nothing was broken off.
- **Done:** the test waits until the engine does not want the file any more. With a command that is held for 400 milliseconds, the old one fails and the new one passes.
- **Files:** `internal/acceptance/versions_test.go`

## 2026-12-29 13:12 — Links, old versions and addresses, read line by line once more
- **Found:**
  - What another program had written into a file in the trash was saved as the old version, with the name and the time of that one. Now the time is compared too, also with FTP servers that refuse to say a size.
  - "Replaced by filebridge" was said of files of which nobody knew that. They are left out until it is known.
  - A page for signing in counted as "the link opens the file". What the address opens has to have the ETag of the file, or its size and time if the service names none.
  - `versions` and `versions save` did not ask about a new server key, as the other commands do.
  - A cancelled transfer of which nothing was left still kept its connection from being led elsewhere.
- **Tests that failed now and then:** one that started a script which another program still had open for writing, one whose whole upload fitted into the buffers of the connection, and one that crashed the run if the engine was killed before its request had begun. The faults were in the tests.
- **Put together** with the corrections of mounted folders: a cancelled transfer counts by one rule, and a program that names a place for an unsent file can use names and addresses there too.
- **Result:** 1,825 tests of the screens, 121 browser tests with the fake engine and twelve with the real one, and all parts of `scripts/test.sh` pass, also with the real servers on this computer.
- **Files:** `internal/links`, `internal/rcl/share/s3.go`, `internal/rcl/transfer/versions.go`, `internal/queue/uses.go`, `cmd/filebridge/{versions,unsent}.go`

## 2026-12-29 22:25 — Checking the file and connection features together
- **Done** Carried the file actions, links, versions and connection addresses onto the updated volume code. A delayed listing now checks the connection generation before comparing folders on a server that follows links.
- **Result** All 16 selected Go packages passed, including queue, volume, engine and commands. The UI built and passed type checks, lint and 1,844 tests. Browser tests with the engine passed for browsing, uploading, changing the connection and mounting a folder.
- **Earlier layers** The integrated writable volume passed the 2,000 model runs again, 107 FUSE tests, 29 program tests and a full-disk test. The SMB restart error from an earlier branch did not recur in the focused repeats. Its original cause is unconfirmed.
- **Files** `internal/volume/list.go`, `internal/engine/changes_test.go`, `internal/queue/trash.go` and the feature commits above.

## 2026-12-30 17:45 — The tests on slow computers
- **Found:** one of the four computers at GitHub that share the tests of the queue needed 27 of the 30 minutes that it has. The division did not know the newest long tests, so they began last.
- **Done:** the long tests were measured, and six computers share them. The log of each names its longest tests, so the list can be kept right. They need 11 to 17 minutes now.
- **Also:** `TestTimes` counted on the kernel to tell of a closed file at once. It waits for that now. With a front that hears of it late, the old one fails and the new one passes.
- **Also:** the watcher of `TestVolumeKeepsRights` took the mode of an empty file, which is gone a moment later, for that of the private one with the same name. It looks at one open file now, first at its content and then at its mode. A program that is wrong is still found.
- **Files:** `scripts/test.sh`, `.github/workflows/ci.yml`, `internal/volume/fusefront/write_linux_test.go`, `internal/acceptance/volumerights_test.go`

## 2026-12-30 18:13 — The permissions of a folder into which something is on its way
- **Found** at GitHub on a slow computer: `tar` ended with "Cannot change mode: Device or resource busy" in a mounted folder. It sets the permissions of a folder last, and by then the files in it are just being sent. So everybody could see that who unpacks something large.
- **Corrected:** what goes into a folder or out of it is not in the way of its permissions any more, only what happens to the folder itself. Until everything has arrived, the owner keeps the right to write there: a folder that was made read-only refused what was still to come.
- **Also corrected:** the window with the old versions of a file showed those of the old place after its connection was led elsewhere. It says so now, and saves nothing.
- **Result:** each correction has a test that fails without it. The tests of the volumes, of the front with the real kernel and of programs in the queue pass.
- **Files:** `internal/queue/{volumes,order}.go`, `internal/volume/{writing,writable,patience}.go`, `ui/src/screens/files/VersionsDialog.tsx`

## 2026-12-30 18:25 — An upload into an object store that arrives late
- **Found:** the answer to an upload is lost, and the store does it while the next try sends the file. Its last look said "the name exists already" about our own copy, so a move kept both, as "b.txt" and "b (2).txt".
- **Corrected:** a file that has got the name since an upload has begun is compared by its content, as one that was there before. Each try has an id of its own, so the marker of the file cannot say that it is ours. A first correction asked for that, and did nothing in the program; a hostile reader has found it.
- **Result:** `TestUploadThatArrivesLate` goes through every moment, with and without conditions at the store and with a new start of the engine, and gives each try a new id as the queue does. Without the correction, eight of them fail.
- **Files:** `internal/rcl/transfer/upload.go`, `internal/rcl/transfer/meanwhile_store_test.go`

## 2026-12-30 19:39 — Saved right after another program was killed
- **Found** at GitHub on a slow computer (`TestVolumeWithFilesThatStayOpen`): two programs have a file open, one is killed, and the other one goes on and closes it. The file then stood in the list of what was not sent as "interrupted", until somebody sent it by hand. Nothing was lost.
- **Cause:** whether somebody goes on with what a killed program has left was decided before the wait for the disk. What was saved during that wait did not count.
- **Corrected:** the core asks that when the wait is over and it is the turn of the killed one (`Abandon` in `internal/volume/writing.go`).
- **Result:** `TestSavedAfterAnotherProgramWasKilled` has a slow disk too now, and three of its cases fail without the correction. So does `TestWriteOnDuringAnAbandonment`.
- **Files:** `internal/volume/{writable,writing}.go`, `internal/volume/fusefront/write_linux.go`

## 2026-12-30 20:09 — Files that take each other's places in a mounted folder
- **Found** by a hostile reader of the encrypted folders, and older than these: two files with one size and one time, as from an archive, swap their names (`mv p1 t; mv p2 p1; mv t p2`). What a program added to one of them was saved in the other. The search for more of it found three other ways: a swap in the window or with `filebridge rename`, a swap while one of the two was still on its way, and a new start of the engine. That one needs nothing unusual: a program changes a report and gives it another name, the computer starts anew, and somebody puts the old report back. Then what a program added to the old one was saved in the new one.
- **Cause:** for the system, two files with one number are one, and a number was made only of the path, the size and the time. What the core had begun to fetch was kept by these too.
- **Corrected:** each step of ours counts at its place, so what comes next there gets a number that nothing had (`internal/volume/numbers.go`, in the place of three older mechanisms). What a program renames takes its number along, so whoever has it open sees what others add to it afterwards, as on a disk. The queue also says what people have moved, deleted or replaced, and the folder shows that at once instead of after up to two minutes. Numbers in the tables hold in the next engine too.
- **Result:** `TestVolumeWhereFilesChangePlaces` compares random scripts with a real disk, with people, new starts and somebody else in between: 499 of 500 were the same, and in the last one the test itself had not waited long enough. On the main branch, 36 of 60 simpler ones differed. Each part has a test that fails without it (`internal/volume/numbers_test.go`). 2,400 random scenarios of saving pass, and so do all tests of the core and of the front with the real kernel.
- **Files:** `internal/volume/{numbers,overlay,read,list,common,writable,writer}.go`, `internal/queue/{move,replace,volumes}.go`, `internal/changes/{changes,news,queue}.go`, `internal/acceptance/volumewriting_test.go`

## 2026-12-30 20:47 — A dead disk behind the only connection, and a server that was just started again
- **Found** at GitHub on macOS (`TestDeadFileOverTheOnlyConnection`): if a server allows only one SFTP connection and the disk of an open file is dead, the connection is cut when the server has answered nobody for 20 seconds. The answers were counted only every 20 seconds. One that was still on its way when the file was closed made it 40, and whoever wanted another file got "the server did not answer in time" after 30.
- **Also:** right after a server was started again, a question could end with "connection error: EOF" although the server was there, because a dead connection came back between the look and the question.
- **Corrected:** the answers are counted every 2 seconds, and the silence begins with the last one. A question whose connection has ended without a word is asked once more.
- **Result:** each has a test that fails without it. All other tests that failed at GitHub in the last three days have their causes in the history already.
- **Files:** `internal/rcl/{dead,sftp}.go`

## 2026-12-30 21:46 — What the review of links, old versions and addresses has found
- **Found:** 16 of 17 notes were right. The worst: `rm sftp://nas.example/x/%2e` moved the folder `x` to the trash, although `x/.` is refused.
- **Corrected in the engine and the commands:** the end of an address counts as it is decoded. `https` never fits a connection without encryption. `file:///` works while the store is locked, and a password in it is refused. A link that shows nothing of a file that is not empty, or that has ended meanwhile, goes to nobody. A deleted connection takes its links along, also if its folders stay. An old version that the list has can be saved also if there are more than 1,000, and one of which a server only says that nobody may look at it is in the list.
- **Corrected in the screens:** they say what they do not know yet, an ended link does not count as one that works, and after a lost answer the panes of this computer look again.
- **Not changed:** an old version at a Nextcloud with the time and the size of the current file stays hidden, because its ETags cannot tell the two apart.
- **Result:** each correction has a test that fails without it. All 1,857 tests of the screens and the tests of these parts of the engine pass.
- **Files:** `cmd/filebridge/{mv,names,place,versions}.go`, `internal/{address,connection,links}`, `internal/engine/{versions,volumes}.go`, `internal/rcl/{dav_versions,share/s3,transfer/versions}.go`, `ui/src/screens/{connections,files}`

## 2026-12-30 22:03 — Numbers of files in a mounted folder, read by hostile readers
- **Found,** each with a run that shows it. The worst: if people put another file with the same size and time in the place of one that a program had open, had read or had saved, what the program saved next replaced it without a word, and only the trash had it. That also happened with a plain copy to a place that was free by then, right after a new start, and if the program wrote in the moment before the volume had heard of it. And if somebody put an old file back while a program had the changed one open, both had one number, and the open one heard the wrong size.
- **Also:** the deletion of a folder made memory forget what had happened in another one that was once inside it. An open right after a swap could name the wrong file. After 20,000 steps a number was given out again. Late news, and a file that stayed open while 10,000 others were sent, made conflicts with nobody. A name in another spelling was not heard. Each step of people cost a new list of the whole folder.
- **Corrected:** a number stands for what programs have here as soon as one writes, and is not given out again. After a step of people, the base of a change is in doubt, so the content decides. What comes back from the trash is not in doubt. Lists stay good for all names that nobody has touched. Every step costs the same, however many places memory knows, and it knows the last 20,000 places and 50,000 numbers.
- **Result:** each correction has a test that fails without it (`internal/volume/numbers_test.go`, `TestVolumeReplacesNothingThatPeopleHaveBrought`, one case with the real kernel). A new random test, `TestNumbersAtRandom`, has only files with one size and one time.
- **Open:** a connection that leads to another server, late news while the folder above gets another name, and servers that give a renamed file another time.
- **Files:** `internal/volume/{numbers,list,overlay,pairs,read,writable,writer}.go`, `internal/changes/{changes,news,queue}.go`, `internal/queue/{copy,move,replace,send,volumes}.go`, `docs/design/volumes.md`

## 2026-12-30 22:03 — Programs of one computer are in no conflict with each other any more
- **Found** by the random scripts that are compared with a disk: `echo 01 >b; rm b; mv c b; echo 09 >b; mv b free` in one shell ended with "Device or resource busy" and a file "b (conflict …)". Quite usual things did the same: two shells that write to one file in turn, and `sed -i`, `make` or `git checkout` between two saves of a shell. Nothing was lost.
- **Cause:** a program could replace only the version that it had seen itself, also if the newer one was from another program here.
- **Corrected:** what a program of this computer has put at a place, by a save or a rename, counts as seen by all others here (`brings` in `internal/volume/pairs.go`). The last one wins, as on a disk, and what it replaces at the server is in the trash. That holds also if a program empties a file that it had open before, and if the next engine sends what the last one has left. What somebody else has changed at the server stays a conflict, also after a rename away and back.
- **Result:** `TestWriteModel` refuses every conflict with a version that was saved here: 253 in 600 scenarios before, none in 2,000. `TestVolumeWithProgramsThatTakeTurns` lets a shell, `sed`, `make`, `git` and Python take turns, and all six cases fail without the correction.
- **Open:** a folder that gets the name of a deleted one, a rename without an answer, and a change that somebody gives up after a new start can still lead to such a conflict.
- **Files:** `internal/volume/{pairs,writer,writable}.go`, `internal/acceptance/volumewriting_test.go`, `docs/design/{volumes,engine}.md`

## 2026-12-30 22:22 — git in a mounted folder
- **Found** at GitHub on a slow computer: `git commit -a` ended with "unable to write new index file". It writes `index.lock` first, and gives it the name of the index at its end. If the server has both by then, that is a rename of a file over another one at the server, which does not work yet. With an editor for the message it happens every time.
- **Done:** the README says so and how to get around it, and `TestVolumeWithProgramsThatTakeTurns` uses `git add` and `git commit`.
- **Next:** let programs rename a file over another one that the server has.
- **Files:** `README.md`, `internal/acceptance/volumewriting_test.go`

## 2026-12-30 22:37 — a large copy beside a mounted folder
- **Done:** each file that people copy makes the volumes look whether programs know its place. That went through all lists and all pairs of program and file in memory, with the lock that every call of a program needs. Both are found by their places now, and open files are looked through without a copy.
- **Result:** with 20,000 lists and 10,000 pairs, 0.5 ms for each copied file before, 0.0001 ms now. Each test of the volumes checks at its end that both ways lead to the same. 1,740 random scenarios pass.
- **Files:** `internal/volume/pairs.go`, `internal/volume/list.go`, `internal/volume/numbers.go`
## 2026-12-29 22:56 — Encrypted folders on the newest state of all other work
- **Done:** the ten commits stand on the files, links, versions and mounted folders as they are now. Where both sides had changed the same logic: a step waits for its turn at every connection on the way to a place, and is the first one only at the servers. A copy opens the gates on the way to its source as soon as that has answered. A late answer about a file counts only if nothing on its way was changed since.
- **Corrected,** all found by reading the join:
  - A new password for one part of a joined connection sent the refused password of another part again, each time.
  - A check of an encrypted folder at the server on the way, or of a union right after its server, sent a wrong password a second time.
  - A mounted folder of one part waited 30 seconds again for a dead folder, and forgot how much room its server has, because another part was changed.
  - A search did not end if the folder on which a connection is built refused it while its server worked.
  - A check of an encrypted folder ended early and said nothing about the trash if its server was checked at the same time.
- **How:** the engine now tells three things apart: a connection was changed, another one needs that one, and somebody has seen that it works.
- **Result:** each correction has a test that fails without it. All tests of the queue, the volumes, the engine, the connections and the search pass.
- **Files:** `internal/queue/{gate,visit,copy}.go`, `internal/volume/{common,list,service}.go`, `internal/engine/{size,core}.go`, `internal/walk/walk.go`, `docs/design/lenses.md`

## 2026-12-29 23:01 — Encrypted folders in a bucket: a file and a folder with one name
- **Corrected:** a file that came back from the trash got the name of a folder that is there by now, if the server has the two under different names (readable names, or only the names of folders readable). Then one of the two could not be deleted. It comes back as "name (2)" with a warning now, as everywhere else. If only the server has the name twice, the warning says so.
- **Corrected:** a folder that was made with "New folder" lost its size in the trash and in the transfer when it was deleted or renamed in an encrypted folder.
- **Result:** `TestBackBesideANewFolderInAVault` and `TestSizeOfADeletedFolderInAVault` fail without it. All tests of the engine, the queue and the transfers pass.
- **Files:** `internal/rcl/transfer/hide.go`, `internal/engine/through.go`, `internal/rcl/lens/place.go`

## 2026-12-30 00:16 — Saving in encrypted folders, step by step at random
- **Done:** the random test of saving (`TestVolumeModel`) now also runs in an encrypted folder, and in a part of a joined connection whose other part is at another server. Somebody without the password leaves plain files there and damages others.
- **Found and corrected,** each with a small test of its own. All but the fourth can happen without an encrypted folder too:
  - If a deletion or a rename got no answer, the next try could take away what somebody else had saved there meanwhile.
  - A program could be in conflict with itself: its file got the name of a conflict although nobody else had changed anything.
  - A file that a program had made private looked public again after another program had read it.
  - One plain file in an encrypted folder could make the whole folder unreadable for programs.
  - Two different files could have one number, and then programs take them for one file.
  - After a restart, a version that was sent already could stay on the disk of this computer until the next one.
- **Result:** 2,016 new scenarios in an encrypted folder are clean, and 2,355 in a row in a joined connection. The 1,000 old ones are clean too, and all tests of the queue, the volumes and the engine pass.
- **Open:** in scenario 92583 (encrypted), what a program writes after a late deletion gets the name of a conflict; nothing is lost. In 110546 (joined), one row of a table stays until the next start.
- **Files:** `internal/queue/{move,volumes}.go`, `internal/volume/{list,overlay,writable,writer}.go`, `internal/rcl/sftp.go`, `internal/queue/volume_lens_test.go`

## 2026-12-30 17:18 — Encrypted folders on the newest state, once more
- **Done:** the branch stands on the file actions, links and addresses with all corrections of 30 December. Its fourteen commits are eleven now, because three only corrected others of the same branch. Each builds for Linux, macOS and Windows.
- **Corrected:** if the only file in an encrypted folder was damaged, as after a power failure, and the engine was started anew, an update could not replace it: "Nothing in the folder opens with its password any more". A name that opens is enough now to know that a settled password is right. Where the names are readable, the message says to delete the damaged files first.
- **Tests:** `TestUpdateReplacesADamagedFile` depended on how fast the computer is, and starts the engine anew each time now. One test of the way back in a bucket goes on as people do. The random test of saving took a file that a crash had cut off for one that was renamed.
- **Result:** 3,690 new random scenarios of saving pass, 2,450 of them in an encrypted folder or a part of a joined connection, and 750 of the queue through such connections.
- **Files:** `internal/rcl/{look,search}.go`, `internal/queue/volume_model_test.go`, `internal/acceptance/encrypted_test.go`, `internal/rcl/transfer/hide_test.go`

## 2026-12-30 23:10 — Encrypted folders on top of the corrections of saving
- **Done:** Moved the encrypted folders onto the last commits of the pull request below. A step is now told to every mounted folder that shows the place, through whichever connection, with everything that came new there: whether something is new or back from the trash, and which open files are in doubt.
- **Fixed:** With an encrypted folder and an alias of it mounted, what a shell added to its open file replaced the other one of two files that had swapped their names. It gets the name of a conflict now. A file waited for ever if people, or a program through another connection, had just taken away the only one beside it, or the file itself, or had replaced it.
- **Decided:** Programs that work through two connections to one place can still get a conflict with each other. Each connection has a change of its own, and nothing is lost. The design says so now.
- **Result:** internal/queue 909, internal/volume 354, internal/changes 41 and 28 acceptance tests with mounted folders pass. 600 new random scenarios each pass for a plain server, encrypted folders, a part of a combine, and programs in several connections at once.
- **Open:** a file can still wait if a program renames it while the file below it is being replaced through another connection.
- **Files:** `internal/queue/{volumes,move,copy,replace,send}.go`, `internal/changes/queue.go`, `internal/volume/overlay.go`

## 2026-12-30 23:14 — The random scenarios of saving that still failed
- **Found:** of 20 known scenarios, six still failed, and new ones showed more. In none of them was anything lost. Six faults were in the program:
  - During a rename, a file with an unsent version was missing under both names for a moment, if older news of the queue came right before that of the rename.
  - A version could get the name of an earlier conflict and hide that file, if another volume had moved the file out of the folder that its own volume shows.
  - After a rename, a file could show the permissions of a version that was never sent, and the old name had another number for a moment.
  - A rename or a deletion while one version gets its name and a newer one waits could end with "it is another file by now" or "not the same any more".
- **Corrected,** each with a test that fails without it. The random test was wrong in five other cases.
- **Result:** about 3,000 new scenarios pass, and 900 more on the joined state.
- **Files:** `internal/volume/{writer,writable,overlay}.go`, `internal/queue/away.go`, `internal/queue/volume_{model,visit,steps}_test.go`

## 2026-12-31 00:13 — A file that is replaced while it is opened
- **Found** by a random test of programs that read: many SFTP servers look for the name once more when they are asked about an open file. If somebody had replaced it in between, a program got the old content under the new version, without an error, and the cache of the system kept it. That is so on Linux in the main branch too.
- **Done:** whoever is told of another version than the one that was asked for looks whether the open file really has that size. A name that was away for a moment is "changed" and no input/output error.
- **Files:** `internal/rcl/transfer/open.go`, `internal/rcl/transfer/open_test.go`

## 2026-12-31 00:38 — What a slow computer shows in mounted folders
- **Found** in the CI: a new file, or a version with the name of a conflict, was missing for up to two minutes in a folder that shows the same place through another connection. A list that takes a second is good for ten, and news of new files did not count. A program that deleted or renamed its own file got "Input/output error" if a new version was just taking its place: the server said first that nothing is there, and then that it is.
- **Done:** such news makes the lists of the folder old. A look and an open ask up to three times. With `--debug`, the log says what became an input/output error, and of which step.
- **Tests:** git works without reflog and hooks, so its lock waits 0.4 to 0.9 s for its rename and not 2 to 5. Two tests looked before a call in the background had ended or the disk was open; both failures were made again and are gone. One test read a file that only root may read.
- **CI:** `others`, `mounts` and `people` are three jobs on Linux. The 168 required tests are the same.
- **Result:** rcl 403, volume 359, fusefront 111, queue 911 and 35 acceptance tests of mounted folders pass. 60 slow runs beside a disk had no input/output error, before it was 2 of 16.
- **Open:** a new folder made through another connection shows only with the next list.
- **Files:** `internal/volume/{numbers,list}.go`, `internal/rcl/door.go`, `internal/volume/fusefront/`, `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-31 00:56 — A new engine right after the last one was killed
- **Found** in the CI on macOS, once in 25 runs: the new engine said "another engine is already running", with the number of the process that had just been killed. The system can hold its locks for a moment longer.
- **Done:** if the process in the runtime file has certainly ended, the new engine waits for the locks for up to 3 seconds. Next to an engine that lives, it still says no at once.
- **Files:** `internal/engine/engine.go`, `internal/engine/engine_test.go`

## 2026-12-31 02:52 — Two tests that failed now and then
- **Found** in whole runs on macOS and here: `TestNoConnectionLeftBesideALens` looked in just the moment in which the copy tried again, so it was at work and did not wait. `TestSealedUploadThatArrivesLate` had a race of its own between requests that come at once. A fast computer with macOS had used up its 16,000 network ports.
- **Done:** the first one looks when nothing is happening any more (3 of 5 runs of a slowed test failed before, none after), the second one counts safely, and the CI gives macOS more ports.
- **Later (05:26):** `TestManyFilesInAnObjectStore` took three seconds more than its six minutes on a slow computer of the CI, with exactly as many requests as on a fast one. The requests decide now, the time limit only finds a wait that belongs to none, and through another connection 5,000 files do for 20,000.
- **Later (06:16):** on a Mac of the CI that stood still again and again (a test of 0.06 seconds took 2 to 3), `TestCheckOfWhatIsBuiltOnOneServer` saw a wrong password twice. The queue counts a refusal as news for two seconds, and more had passed between two checks: with a break of 2.1 seconds between them, it fails in the same way each time. A background sign-in as the cause was looked for and ruled out. These tests now say so if more than two seconds have passed.
- **Files:** `internal/queue/lens_test.go`, `internal/rcl/transfer/turned_test.go`, `internal/engine/{sealed,volumes}_front_test.go`, `internal/acceptance/{objects,transfers}_test.go`, `.github/workflows/ci.yml`

## 2026-12-31 14:10 — What a look has not seen, and passwords that were settled too early
- **Found** by a review of the encrypted folders, each shown with a test: a deleted folder was erased for good although its list had left out a file such as `..\notes`, or a dead link of somebody else. A password was settled for another server than the one on which it was tried, or for a new folder into which a copy had just gone. A file that people had put back no longer counted as a sign of its folder, so a save could go into the empty folder below a missing disk. `connections rm` removed an encrypted folder without a question if it could not find out what it was.
- **Done:** lists say whether something is there that no entry names (`Unseen`), and then the folder stays in the trash. A change of the password and a new folder remember where the look was, and answer `changed`. The password of a new folder is settled after one more look, when nothing can get past it any more. `CameBack` takes the mark away that `TookAway` sets.
- **Later (14:52):** a second review. A list of an encrypted folder with a wrong password was shown as noise without a word if the names are only disguised, if there are hundreds of them (one in 254 opens to noise), or if the names of its folders are readable. It says `wrong_password` now. In a damaged store with connections that are built on each other in a circle, `connections` and the page with the list left them out, `transfers` ended with a stack overflow, and so did the engine with a recovery sheet. A gateway that says 503 although the deletion was done was tried in a bucket and over WebDAV: nobody hears anything wrong, and tests hold that now. The look for uploads on their way to a place takes 0.5 % of the time of a copy of 20,000 files, and 1.5 % into an encrypted folder, so it stays as it is.
- **Later (15:05):** the recovery sheet of each new folder said that its password was not tried yet, because it was made before the look that settles it. The CI has found that. It is made once more after that now, and says so only if it is true.
- **Result:** each test fails without its correction. queue, rcl, connection, changes and the acceptance tests of encrypted folders pass, and 150 random scenarios.
- **Files:** `internal/engine/others.go`, `internal/rcl/{listing,look,recovery}.go`, `internal/rcl/lens/place.go`, `internal/connection/{change,connection,encrypted}.go`, `internal/changes/queue.go`, `internal/queue/move.go`, `cmd/filebridge/{connections,details,mv}.go`

## 2026-12-31 14:13 — The smaller notes of the same review
- **Done:** an import heeds `encoding` in paths, and answers `changed` if a connection below leads elsewhere since the preview. The head of a new encrypted file is read back where it gets its name with a rename. A thing of others with the path of one of ours stops no move. `links` also finds those below a `compress` or a `chunker`, and no recovery sheet is written if nobody knows the volumes. Screens: locks at parts of a `combine`, a form that waits for the list of connections, no word about originals that are perhaps not in the trash, and quick comparison of large imports.
- **Not changed:** names of conflicts in four encrypted folders in each other (only an import can bring them), the password dialog and uploads beside a grey file (both are so on purpose), and empty lists over FTP (a test with three real servers covers them).
- **Result:** the 1,977 tests of the screens pass, and those of imports, connection, rcl, queue and the command line. `TestLinksOfTheEngine` has a home folder of its own now; it made a folder in the real one.
- **Files:** `internal/imports/`, `internal/rcl/{begins,names}.go`, `internal/rcl/transfer/newfile.go`, `internal/queue/plan.go`, `cmd/filebridge/encrypt.go`, `ui/src/`

## 2026-12-31 14:54 — A file that somebody has just saved in a bucket
- **Done:** when a copy that is outdated or known to be bad is taken back from an S3 store, the store is asked to delete it only if it is still that object (`If-Match`). Before, a file that a program had saved under the same name right before the request was deleted for good, in a bucket without versions.
- **When it happened:** the source changes during its upload, and in the time of one request somebody saves the same name. Seen in 1 of 20 random worlds that change a file right before single requests; with the correction, 65 more worlds lost nothing.
- **Result:** `TestDiscardLeavesWhatSomebodyHasJustSaved` fails without it with "a does not exist". A gateway that shows another ETag than it compares still lets its own copy be deleted, after a second look.
- **Files:** `internal/rcl/transfer/{upload,store_s3}.go`, `docs/design/engine.md` ("Discard")

## 2026-12-31 01:17 — A program can rename a file over another one that the server has too
- **Done:** `git commit -a` with an editor, downloads, compilers and `mv new old` after a break ended with "File exists". Now the old file goes to the trash and the new one gets its name, with the rows and the call of a replacement (`Upload.Renames`), so a crash, a lost or late answer and a full disk are found out as for a copy. The file itself is in the place of the temporary copy: its size and time prove it, it keeps its permissions, and it is never sent again.
- **Decided:** until the end is known, all volumes show both files as they were (`Steps.Between`), also after a crash. Whoever has the old file open goes on with it from the trash (`Steps.Kept`). A file that somebody else has changed since the program has seen it is not replaced ("Device or resource busy"). Still "File exists": over folders, with `RENAME_NOREPLACE`, without a trash, and if the server says no sizes.
- **Found by a second reader, and corrected:** a rename over a file also counts if somebody else has used the old name again before the engine knew its end. There are tests for a version that was saved since, and for the two layers of the engine.
- **Result:** the tests with programs fail on the code before. Real vsftpd, ProFTPD and Apache were not there and were skipped.
- **Files:** `internal/{queue,volume,rcl/transfer}/over.go`, `docs/design/volumes.md` ("Rename over a file"), `README.md`

## 2026-12-31 01:02 — Programs set the time of a file that the server has already
- **Done:** `cp -p`, `rsync -t`, `tar`, `touch` and `make` work in a mounted folder also when the file was sent already: over SFTP, SMB, FTP with `MFMT`, on Nextcloud and ownCloud and on this computer, also through an encrypted folder. It is no change of the content: everything that knows the file by its size and time hears of the new one in one transaction (`changes.HasTime`), so nobody gets a conflict, and number and version stay. Programs see exactly the time that they have set, also on a server with whole seconds.
- **Decided:** not in object stores, because it is a copy of the whole object. If somebody else has changed the file since, nothing is set, and the program gets "Device or resource busy". After a lost answer, whoever comes to the file within five minutes asks the server first.
- **Found by a second reader, and corrected:** a file of somebody else that got the time of an older version was replaced without a conflict by whoever had seen only that one. One file that a Nextcloud refuses turned new times off for the whole connection.
- **Result:** the usual programs say on SFTP, Samba, ProFTPD and in an encrypted folder what they say on a disk; before, all six scripts failed over SFTP. Nextcloud was tried only against a server in the tests.
- **Files:** `internal/rcl/times.go`, `internal/rcl/transfer/times.go`, `internal/changes/times.go`, `internal/queue/times.go`, `internal/volume/times.go`, `docs/design/volumes.md`, `README.md`

## 2026-12-31 03:12 — Renames over a file and new times, together
- **Done:** both are on top of the encrypted folders. The random tests of the core, of the queue and beside a disk do both kinds of steps now, as `rsync -t` and `cp -p` do them, and so does the test of two programs at each moment.
- **Found and corrected,** each with a test that fails without it. In the worst ones, what somebody else had saved was replaced without a word, or a program read another file to its end:
  - After a new time, a file of somebody else counted as one of ours, so everybody here had seen it (`Base.IsOthers`).
  - Of files with one size and one time, a program that had one open could go on with another one, from the trash or at the old name.
  - A new time whose answer was lost did not go along with a rename, so the file looked as if somebody else had changed it. The same if the disk of this computer had refused to write it down.
  - Two programs at one moment: a file was missing in its folder, had the size of the one before, or was in conflict with nobody.
- **Also corrected:** a file of the server that is behind a change keeps its number if the change is given up or the disk refuses it (seeds 1592, 1406 and 5108). Disks have a first and a last time, and keep that one if a program sets one before or after it.
- **Tests:** git works in them again as it does for people. The random test of the queue was wrong in four cases.
- **Result:** with the last code, 3,000 random scenarios of the volume models, 1,000 of the core, 2,000 of the numbers and all pairs of two programs pass; more than twice as many ran on the way there. So do the packages changes 41, volume 389, queue 933, transfer 949, engine 221 and fusefront 111, and 38 acceptance tests of mounted folders. Beside a disk only 36 runs were made, because each takes a minute.
- **Open:** in scenario 51648 (encrypted), which failed before too, a rename without an answer and two files of somebody else leave the model in doubt; nothing is lost. A server that keeps another time than the one that was set, and not the end of what a disk can keep, still looks like somebody else.
- **Files:** `internal/volume/{over,times,numbers,overlay,writable,writer,pairs}.go`, `internal/changes/{times,ends}.go`, `internal/queue/{over,away}.go`, `internal/rcl/transfer/times.go`, `docs/design/volumes.md`

## 2026-12-31 15:25 — New times and renames over a file, read line by line
- **Found,** each with a run. In the worst ones a name had no file any more, or what somebody else had saved was replaced without a word:
  - If the list of transfers could not be read for a moment between the two renames, the rename was forgotten: the old file was in the trash, and nothing had its name.
  - A new time took away the doubt about a file that people had replaced with one that looks the same.
  - A server that refuses a new time counted as one that has not answered. For five minutes, a file of somebody else with this size and time was taken for ours. The same after a deletion or a step of people at that place.
  - After `touch`, somebody else can save as many bytes in the same second. Only the content tells the two apart.
  - A file of somebody else with a new time counted as sent by us when a program deleted a change that was gone already.
  - Conflicts with nobody: a time within two seconds of the old one, a lost answer before a busy moment, and SMB, which keeps steps of 100 nanoseconds.
  - Wrong words: a refusal over FTP was "Input/output error", and a link over SFTP was "Device or resource busy".
- **Done:** corrected, each with a test. A base that is weak or in doubt stays so, whatever time the file gets. If an FTP server refuses it for one file, only that folder is left alone for ten minutes. The random test of the queue knows more than one late time.
- **Result:** the packages changes, volume (393), queue (940), transfer (951) and fusefront (111) pass, and so do 2,100 random scenarios of the volume models. Real vsftpd, ProFTPD and Apache were not there and were skipped.
- **Open:** in scenario 820054 of `TestVolumesAtRandom`, which failed before too, a version has itself as its base and is never sent; it stays on this computer. In scenario 810012 of `TestVolumeModel` the model is wrong about a rename that was refused; nothing is lost.
- **Files:** `internal/changes/{times,ends}.go`, `internal/queue/{over,times,send,away}.go`, `internal/volume/{times,numbers,writer}.go`, `internal/rcl/times.go`, `internal/rcl/transfer/times.go`, `docs/design/volumes.md`

## 2026-12-31 03:47 — A copy that is read back while its server goes
- **Found** in the CI, twice in a night: over FTP, a server that goes looks like the end of the file. A copy that was just being read back seemed to be shorter than its original, so it was thrown away as damaged, the file was sent once more from the beginning, and one of its attempts was gone.
- **Done:** if less was read than the file has, the error of the close counts, and that is a lost connection. The copy stays, and is looked at again when the server is there.
- **Files:** `internal/rcl/transfer/verify.go`, `internal/rcl/transfer/ftp_upload_test.go`

## 2026-12-31 06:59 — Two saves in a row on a slow computer
- **Found** in the CI, in two jobs at the same step: a program saves a file twice within seconds by renaming a new one over it, and the second time is "Device or resource busy". Between the two renames with which the queue gives the first version its name, the server has nothing there. `topped` looked once more, found the file again and said that it had changed, and the core remembered that for two seconds, longer than all retries take. If somebody at another computer saved in that way, a save, a deletion and a rename had the same error. The random tests did not have `topped` in front of their servers, so they could not find it.
- **Done:** if something is there again, the question is asked anew, and that answer counts. What somebody else has saved and the program has not seen is still refused, or a conflict. The tests of the queue have the same files in front as the program now (`volume.Sure`).
- **Also:** `TestEncryptedFolderOnRealServers/vsftpd` saw `fb-empty.partial`, with which the engine tries an FTP server before it takes an empty folder away. A transfer can count as finished a moment before that is over. Nothing stays, so the test knows the name now.
- **Result:** the built program over a slow line had the error in 14 of 120 runs before, and in none of 200 since. Without the correction, 4 of 600 random scenarios find it. With it, 1,500 of the volume model, 1,500 of two programs at once, 600 in encrypted folders, 300 through several connections and 600 of the core pass, and so do the packages volume (390) and queue (934).
- **Open:** scenario 710408 of `TestVolumeModelCombined`, which failed before too: somebody else's file is moved away and back by two programs, and a third one whose own version is a conflict may not rename it. The rule in `pairs.go` says so, and the model does not know it. Nothing is lost.
- **Files:** `internal/volume/topped.go`, `internal/volume/topped_test.go`, `internal/queue/volume_{slow,core,model,places}_test.go`, `internal/acceptance/vault_test.go`, `docs/design/volumes.md`

## 2026-12-31 14:58 — A wrong password that seemed to go out twice
- **Found:** `TestCheckOfWhatIsBuiltOnOneServer` failed in 19 of 240 runs beside some load, with a wrong password that was sent twice. The second one was the old password: a mounted folder had asked before the password changed, and what is on its way ends with the password with which it began. So the program is right.
- **Done:** the server of the tests counts how many times each password comes, and the test looks only for the one that was typed. `TestSlowReader` reads what the engine has been asked with the lock of the other side.
- **Result:** 0 of 240 runs fail beside the same load, and 30 of `TestSlowReader` pass with the race detector.
- **Files:** `internal/testssh/testssh.go`, `internal/engine/{sealed,volumes}_front_test.go`, `cmd/filebridge/walk_test.go`

## 2026-12-31 16:03 — Files of somebody else after a new time
- **Found** by a review, each shown with a run: when a program had set the time of a file that somebody else had saved, another program that had seen only the version before could open it without emptying it and replace it, and nobody got a conflict. The same if both files were saved in one minute and the server lists only minutes, or if the new time was the one that the file had already. And a file of the same size that was saved right before the request got the time of the other one.
- **Done:** only what a program here has written counts as seen by everybody. The time of a list counts only for a base that has nothing better. The file is compared once more right before the request, on this computer by its exact time. A file that has the last time of some disks by chance gets the new one.
- **Price:** over FTP one more question for each new time. No base is weak that was not weak before, so no save reads more.
- **Open:** FTP, SMB and Nextcloud take only a name, so for the time of one request another file can still come there.
- **Files:** `internal/volume/{writer,times}.go`, `internal/changes/times.go`, `internal/rcl/times.go`, `internal/rcl/transfer/times.go`, `docs/design/volumes.md`

## 2026-12-31 16:52 — Smaller faults around new times and renames over a file
- **Found** by two reviews: if the end of a rename over a file could not be written down, programs took it for over; after a restart, whoever looked through another connection found the name free; of two renames to one name, chance decided which one counted; and a copy of the old file could begin while the rename waited. Of several reads at once of a replaced file, only one went on. Late news and lists of minutes showed a wrong time for a moment. The recovery sheet of a new encrypted folder had the old password if somebody corrected it during the last look.
- **Done:** corrected, each with a test. A path with the sign ‛ from the file of rclone leads to the folder that rclone opens. The design says that a bucket whose server does not know `If-Match` is asked without it.
- **Result:** the packages changes, volume, fusefront, queue, connection, imports, rcl, transfer and policy pass, and so do 700 random scenarios of the two volume models and 300 of several volumes.
- **Files:** `internal/queue/{over,move,order}.go`, `internal/volume/{times,writable}.go`, `internal/changes/times.go`, `internal/connection/encrypted.go`, `internal/rcl/begins.go`, `docs/design/engine.md`

## 2026-12-31 15:49 — A new file that waited for itself
- **Found** by a random scenario (seed 820054 of `TestVolumesAtRandom`), and it is in main: a saved version was never sent, and the list said for ever that the version before it was still to be sent. A program makes a file, another one opens it, and it gets another name before the server has it. Somebody else puts a file of the first name there, and ours gets that name back. What the program had seen under the name was our file itself, so that became its own base. Two files that swap their names in this way waited for each other. Nothing was lost: the content stayed on this computer.
- **Done:** a rename takes no version of the change itself as its base (`changes.Rename`). Before the queue waits for an earlier version, it looks whether that waits for this one in the end (`changes.IsCircle`). Both are a conflict then: the file of somebody else stays, and ours is sent beside it. What an older engine has written down gets free at the next start.
- **Also:** the random test of the queue took a refused rename for done if the file had got the name of a conflict meanwhile (seed 810012).
- **Result:** the new tests fail without the correction, also on main. The packages changes (43), volume (393), queue (942) and policy (15) pass, and so do 1,600 random scenarios of several volumes and 3,150 others.
- **Open:** in scenario 830280 of `TestVolumeModel`, which failed before too, the model is wrong about a crash between the two renames of a rename over a file. Nothing is lost.
- **Files:** `internal/changes/{changes,queue}.go`, `internal/queue/send.go`, `internal/queue/volume_{places,model}_test.go`, `internal/changes/changes_test.go`, `docs/design/volumes.md`

## 2026-12-31 15:50 — A file that was saved right before an unmount
- **Found:** `TestUnmountRightAfterASave` failed once on GitHub. A program had saved a file and closed it, and then the folder was unmounted. The file counted as one that was cut off while a program was writing it.
- **What that means for a person:** nothing is thrown away. The file stays on this computer, and the list of what was not sent shows it as "Cut off", with the time of the close and "nothing was written after that". But it is not sent by itself, so the server and the folder have the old version, or no file, until somebody says "try again".
- **Why:** after the end of a mount, the front looks in the table whether somebody has unmounted it, or whether only its connection was cut. It looked for the number of the mount, and the system gives that to the next one at once. So another volume was enough, of this engine or of another one, that was mounted in that moment. Other file systems do no harm.
- **Done:** the front asks whoever has the number now. A mount that was cut says at once that nobody is there. Any other one is not ours. If nobody can say it, such as with something mounted on top, the file stays here as before.
- **Result:** beside three others that mount and unmount all the time, 4 of 5 rounds of 40 saves failed, and now none of 25. `TestNumberGoesToTheNextMount` asks for it in each of its 50 rounds and fails in each without the change. `TestCleanUpBelowAnotherMount` holds the other direction. All tests about volumes passed 16 times on GitHub, on eight computers, outside of a namespace and with both packages at once, as in the job in which it had failed.
- **Also:** `TestNumberGoesToTheNextMount` failed once too, for another reason: its unmount can be busy for a moment, and it did not look. `TestVolumeOfAnEngineKilledWhileItMounts` failed in the same job. That did not happen again in 12 runs here beside others that mount, and the reason is not known.
- **Looked at, and right:** everything else that goes by the number of a mount (`entries`, `CleanUp`, `Abort`, the deletion of folders in `internal/rcl`), and the front for a Mac, which knows its mounts by a random name.
- **Files:** `internal/volume/fusefront/{mount,front}_linux.go`, `docs/design/volumes.md` (section 11)

## 2026-12-31 16:55 — Three more tests that failed now and then
- **Found** in the CI: `TestProgramRenamesOverAFileThatIsBeingSent` tried again at once, and a volume waits a moment before that, because the queue tells of a new version a moment later. `TestDiscardLeavesWhatSomebodyHasJustSaved` changed the source while it was still being read, so sometimes nothing got to the store. Two tests in a browser took the moving part of a bar without an end for something that is wider than the window.
- **Result:** the first failed within some hundred runs beside load, and passes 3,000 now. The second passes 20 of 20.
- **Files:** `internal/queue/over_test.go`, `internal/rcl/transfer/failure_test.go`, `internal/queue/volume_model_test.go`, `ui/e2e/fake.details.spec.ts`

## 2026-12-31 17:40 — A mount that nobody can ask
- **Found** by a review: after its connection was cut, a mount that did not answer within 3 seconds counted as one that somebody has unmounted. A dead one answers at once, but the folder in which it is can be on a server that is away. Then a file that a program was just writing counted as whole, and was sent.
- **Done:** if nobody answers, the mount counts as one that is still there, and the file stays on this computer until somebody decides (`isAway`).
- **Result:** `TestNobodyCanAskAMount` fails without it.
- **Files:** `internal/volume/fusefront/{front,mount}_linux.go`, `docs/design/volumes.md`

## 2026-12-30 22:45 — This computer and key files on Windows
- **Done:**
  - The built-in connection is there on Windows too. Its root is the list of the drives, and below it are usual paths such as `C:/Users/me`. For rclone each drive is a connection of its own inside of the engine, and the engine translates the places. A drive cannot be moved or deleted, nothing can be beside the drives, and the path of a shared folder is refused with a sentence that says what to do.
  - Key files count on Windows if nobody but the user, the administrators and the system has a right to them in the access list.
  - Names of devices (`CON`, `nul.txt`) are refused for everything new. Junctions count as links, also for the check that keeps the engine's own folders out of transfers, and a home folder that is one no longer stops the engine. A replaced file keeps its access list. A rename that Windows refuses has its reason.
  - The commands and the screens take and show paths with a drive.
- **Result:** the rules run on every system, and the engine was tried on Linux with two folders in place of drives. Nothing of it had run on Windows at this point.
- **Open:** deleting for good on Windows, and its vault. `TestReadAfterARestart/smb` fails now and then with EOF, also without these changes.
- **Files:** `internal/rcl/{drives,access,links,mount,door}*.go`, `internal/engine/{drives,own,request}.go`, `internal/names/{windows,real_windows}.go`, `internal/vault/{access,file_windows}.go`, `internal/rcl/transfer/{devices,verdict}.go`, `internal/connection/connection.go`, `cmd/filebridge/{cp,mv,details}.go`, `ui/src/screens/files/place.ts`, `docs/design/engine.md` (sections 5 and 7)

## 2026-12-31 01:00 — The tests pass on Windows, and the CI runs them there
- **Done:** a file from a server can no longer replace another one, or go into another folder, through a short name such as `LONGNA~1.TXT`. Lost connections are recognised on Windows. A file that may only be read can be replaced, a file that was just written has its time, and a replaced file may have a narrower access list than before. The commands print lines for cmd and PowerShell.
- **Result:** 2,563 passed, 0 failed, 162 skipped on Windows.
- **Open:** mounted folders, deleting for good and the vault on Windows.
- **Files:** `internal/names/short.go`, `internal/rcl/{short_windows,access,errors,door,newfile}.go`, `internal/queue/plan.go`, `internal/drops/write.go`, `cmd/filebridge/text.go`, `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-31 02:20 — Windows on top of the encrypted folders
- **Done:** the work for Windows stands on the links, old versions, addresses and encrypted folders now. A place on this computer goes through three layers there: what is built on another connection, the check of the engine's own folders, and the drive. Lists and errors come back the same way.
- **Found and corrected,** each with a test. On Linux two folders stand for drives, and in the CI the same tests run on real ones:
  - Nothing that is built on a folder of a drive worked: an alias, a `combine`, a `union` and an encrypted folder ended with an internal error, and so did old versions and recovery sheets.
  - Errors had the path without its drive, and of two drives with the same folders the wrong one. Windows writes `\\?\C:\Users\me` in its errors, and people see `C:/Users/me` now.
  - On the way to an encrypted folder there can be a short name, such as `C:/Users/ANNAMA~1`. The engine did not see that this is the same folder, so nobody was told that a plain file goes into an encrypted one.
  - With readable names, a file was not found if its name is the short one of a folder beside it. A name that is too long for an encrypted folder has its reason on Windows too.
  - What cannot be done with a whole drive is refused at once through an alias of all drives too. An encrypted folder over the list of the drives is refused with a sentence that says what to choose.
  - An import of rclone connections did not understand folders of Windows, nor a backslash in the path at a server. `C:\Users` typed as an address was taken for a connection with the name C.
  - A new engine did not wait for the locks of one that was killed, because Windows says in another way that a process has ended.
- **CI:** the macOS computers have more ports for the tests. A fast one had used up all 16,000.
- **Result:** the parts of the CI with the engine, the connections, the import, the commands and the backends pass on Windows. Of the newer tests, three that delete for good, four that replace or delete what a server on the same computer has open, and one with names that Windows cannot have are skipped there. `TestLateReplace` could cancel a copy before it had begun, on a slow disk (seen once in three runs there), and waits for its beginning now. `TestSealedUploadThatArrivesLate` had a data race of its own, seen on macOS.
- **Open:** mounted folders, deleting for good and the vault on Windows. `TestManyFilesInAnObjectStore` can take longer than its six minutes on a slow computer of the CI: the same 20,000 copies took 2 to 7 minutes in one run.
- **Files:** `internal/engine/{drives,through,own,request,versions,process_windows}.go`, `internal/rcl/{drives,recovery,search,open,do}.go`, `internal/rcl/lens/{lens,place}.go`, `internal/names/{windows,short}.go`, `internal/connection/{find,encrypted}.go`, `internal/imports/`, `docs/design/{lenses,engine}.md`

## 2026-12-31 03:11 — Windows, read by a hostile reader
- **Done:** short names of Windows are recognised with letters such as Ö too, and on a drive that stands for a shared folder. An old version is not saved under the name of a device. A sentence about a short name has the names that people see in an encrypted folder. The CI fails on Windows if its tests for drives are skipped.
- **Tried:** plain files into an encrypted folder, and the engine's own folder, the home folder and whole drives, by every way to write a path that came to mind: refused, or not found. 16 of 38 parts that no test noticed have one now.
- **Result:** all tests of the engine pass on Linux.
- **Files:** `internal/engine/{own,drives_answers_test}.go`, `internal/names/short.go`, `internal/rcl/lens/place.go`, `internal/rcl/transfer/versions.go`, `scripts/test.sh`

## 2026-12-31 04:49 — Windows: the vault, and deleting for good
- **Done:** without a key file, the key of the store is in a file beside it that Windows encrypts for the user (DPAPI). The trash of this computer can be emptied on Windows. A rename to a short name says which file has it.
- **Decided:** not the Credential Manager: after an administrator had reset the password, its entry was gone, also with the old password back, and our file opened again. If a program has something in a folder open, or the user may not delete it, all of the folder stays. The mark "read-only" keeps nothing in the trash, because every repository of git is full of it; a second name of such a file outside of the trash keeps its content and its mark.
- **Tried with the program** on GitHub's Windows: first start and restart, SSH with a key, a password that an administrator has reset, that is set back and that the user changes, a key file that is missing or damaged, and a trash with a repository of git and an open file. The tests of deleting passed once on FAT32, exFAT and ReFS too.
- **On top of the renames and new times:** short names and names of devices hold there without a change, now with tests. Three tests failed on Windows for reasons of their own and are corrected, and so is `TestProgramDeletesAChangeInTurn`, which failed in about a third of its runs on Linux too. The SSH server of the tests did not close files, so now and then Windows could not delete the folder of a test (`TestSetTimeThatTheDiskDoesNotHave`, in the CI).
- **Result on Windows,** the parts of the CI on this base: queue 5,473 and state 32 passed, transfers 2,842, rcl 837, others 1,936. Two of the three tests above failed in that run. One passed in the next one; the other is `TestSourceChanges`, which fails when the clock of Windows stands still after a write, and has waited for that only since then.
- **Open:** a domain, a service account, a power cut and files that are only in OneDrive were not tried. A store cannot move from this key to a key file.
- **Files:** `internal/vault/protected*.go`, `internal/rcl/erase{,_windows}.go`, `internal/store/sealed.go`, `internal/queue/move.go`, `docs/design/{engine,erase}.md`, `README.md`

## 2026-12-31 15:50 — Windows, read once more line by line
- **Found:** with `--home` outside of the home folder, every user of a Windows computer could read and change `engine.json`, and so had all rights at the engine. A home folder that is a link without a drive (`\Data\me`) could not be used, and its real place was not protected. A computer with a shared folder that does not answer counted as "the file does not exist". `D:docs` meant the drive also if a connection is called D. A folder with an open file in it only said "Access is denied". A junction with a slash at its end was not taken for a link. A file that was to get its own short name kept the long one, and the rename counted as done.
- **Done:** on Windows the engine closes its folders for all but the user, the administrators and the system, and does not start where a disk cannot keep that, such as FAT. The other faults are corrected where they were.
- **Result:** each correction has a test that passes on Windows Server and fails without it. There, a second account cannot read the runtime file any more. The parts `others`, `rcl-rest` and `rcl-files` of the CI passed on Windows; those of the queue were not run again. Not tried: `--home` on a drive of a NAS.
- **Files:** `internal/home/private_windows.go`, `internal/vault/file_windows.go`, `internal/engine/own.go`, `internal/rcl/errors.go`, `internal/rcl/transfer/{move,verdict}.go`, `internal/names/link.go`, `cmd/filebridge/place.go`, `docs/design/{engine,connections}.md`

## 2026-12-31 20:47 — Windows: nobody else can exchange the folders of the engine
- **Done:** The engine closes the folder of `--home` too, and looks at every folder and link on the way to its own, once more under the locks; a client does the same before it believes `engine.json`. The new version of a file is closed from its first moment and gets the old access list through its own handle. A file without an access list can be replaced.
- **Result:** Tried with a second account on Windows Server: before, it could exchange the folder of an engine directly on `C:`, and read a private file while that was replaced; now neither. Replacing files also works on FAT32 and over a share of the same computer.
- **Files:** `internal/home/private_windows.go`, `internal/vault/access.go`, `internal/rcl/access_windows.go`, `docs/design/engine.md` | **PR:** #40
- **Next / open issue:** `--home` below a folder that everybody can rename is refused now, with a sentence that says what helps. Not tried with a Samba share.

## 2026-12-31 20:47 — Smaller corrections from the review of #40
- **Done:** `D:link/.` and `C:.` follow a link; `~` is an error if there is no home folder on a disk here; a saved old version is synced before it is closed; the root of a drive is shown as `C:/`; a download folder that was put back is no change; `C:\` in the path field is changed only for this computer.
- **Result:** The tests for `~`, the sync and the screens fail without the corrections; the one for links passes on Windows. The note about `devices.go` was wrong: an upload makes no folder.
- **Files:** `cmd/filebridge/cp.go`, `internal/connection/find.go`, `internal/rcl/transfer/versions.go`, `ui/src/lib/paths.ts` | **PR:** #40

## 2026-12-31 21:22 — Windows: second review of the access lists and the flush
- **Done:** If the access list of a replaced file cannot be set, no empty file stays behind. A disk that has no call to flush counts as one without it, for uploads and for saved old versions (`rcl.Sync`). A new file that replaces none has the list of its folder. Two tests of the queue wait for what a folder and a busy database need a moment for.
- **Result:** All of `internal/rcl` and the tests for replacing, uploads and versions pass on Windows; each new test fails there without its correction. The note about plan9, js and wasip1 was wrong: rclone itself does not build there.
- **Files:** `internal/rcl/access_windows.go`, `internal/rcl/newfile.go`, `internal/rcl/door.go`, `internal/queue/{away,volume_core}_test.go` | **PR:** #40
- **Next / open issue:** When programs can save on a drive of Windows, somebody has to decide what a file that a program wants to be private gets there.

## 2026-12-31 20:58 — The engine starts only where the disk keeps its folders closed
- **Done:** after the engine has closed its folders for others, it looks whether they are closed. If the disk keeps no permissions, such as a share that is mounted with one mode for everything, FAT, or an external disk of a Mac that ignores who owns what, it does not start, and says which folder it is and what helps. A client believes no `engine.json` that others can read. A recovery sheet on such a disk is written, with a notice.
- **Result:** tried with the built program on a disk that says yes to every mode and keeps none: the engine does not start and changes nothing, and after the folder was moved, its connections are there. The standard folders on a usual disk were never concerned.
- **Files:** `internal/home`, `cmd/filebridge/encrypt.go`, `docs/design/engine.md`, `README.md`
- **Next / open issue:** the test for a Mac (`TestDiskThatIgnoresOwnership`) runs only in the CI. A stick that only one user can reach is refused too.

## 2026-12-31 21:52 — What the design promises about security, one promise at a time
- **Done:** No option of a connection names a file of the engine. The sign-in that this computer has at Google or Azure goes only to their servers. An import knows both marks of Windows in front of a path. `--json` writes control characters as codes. The engine starts only where the disk keeps its folders closed.
- **Result:** The new tests for the corrections fail without them. All of `internal/rcl` (415), policy, imports and connection pass. The parts for a Mac and for Windows wait for the CI.
- **Files:** `internal/rcl/guard.go`, `internal/engine/own.go`, `internal/policy/transport.go`, `internal/imports/files.go`, `internal/names/windows.go`, `cmd/filebridge/text.go`, `docs/design/engine.md`
- **Next / open issue:** a saved connection to Google with `env_auth` and an address of its own is refused now, and the message says what helps.

## 2027-01-01 02:25 — Two corrections for what is there already
- **Found:** a wrong password went to an SMB server three times with each command, and Windows and many a NAS lock an account after ten. And if the disk of a server was away for a moment, just while a try looked whether its rename had happened, a copy that was complete was made a second time or said to have failed.
- **Done:** each new connection over SMB is tried once by the library, and again by whoever has asked for the work, but not after a refusal. A complete copy is given up only after its disk was asked twice.
- **Result:** counted in the log of Samba, one refusal for each list and not three. With idle connections that were broken, and with one or two new ones lost, all commands do the same as before.
- **Files:** `internal/rcl/guard.go`, `internal/queue/copy.go`, `internal/acceptance/guardedservers_linux_test.go`, `docs/design/engine.md`

## 2027-01-01 16:05 — A line that breaks over SFTP is not the end of a file
- **Found:** The library for SFTP says "connection lost: EOF", and that error has `io.EOF` in it. So a download whose line broke said that its source had changed, and used up one of its attempts. A mounted folder said that the file was too short.
- **Done:** Whoever reads content compares with `io.EOF` itself. A test reads the code of all packages that talk to servers, and allows the other way only where somebody asks whether a connection has ended.
- **Result:** Both say that the server is away, and wait for it. The new tests fail without the correction.
- **Files:** `internal/rcl/transfer/{source,open,versions,writable}.go`, `internal/rcl/newfile.go`, `internal/rcl/lens/content.go`, `internal/volume/read.go`, `internal/policy/ends_test.go`

## 2026-12-31 00:13 — Servers as folders on a Mac: the first state
- **Done:** a server for NFS 3 of our own (`internal/nfs3`), a front that answers the client of macOS out of a volume (`internal/volume/nfsfront`), and the mount with `mount_nfs`, without a driver and without root. Programs can only read. A random test (`TestWholeModel`) runs all of it without a Mac: a client that behaves as the source of Apple's says, over the core and an SFTP server that is slow, silent or cut.
- **Found by it:** some SFTP servers look for the name again when they are asked about an open file. A program could get the old content of a file that had just been replaced, on Linux too.
- **Found on a real Mac,** in the CI: the kernel asks for the mount as root, and `retrans=1` counts as none. `find` and `rsync` of macOS do not look at an error at the end of a list, so `rsync --delete` emptied its mirror when the server lost its disk (settled at 03:10).
- **Files:** `internal/nfs3/`, `internal/volume/nfsfront/`, `internal/volume/{place,own,dead}_darwin.go`, `internal/engine/{front_darwin,naps}.go`, `docs/design/volumes.md` (section 12)

## 2026-12-31 00:40 — Servers as folders on a Mac: the first hostile reader
- **Found and corrected,** each with a test that fails without it: a weak file that somebody opened later was a mix of two versions; a second `ls -l` of 200,000 files asked for the whole list for each file, and every list stayed in memory for a minute; a list with a gap could end as if it were whole; a stranger who takes no answers had all the memory for reads.
- **Found, and settled at 03:10:** macOS tells every user the handle of a mount, so with a port everybody on the Mac could read the volume. While one call waits for a slow server, the client takes all that it remembers for true, however old it is.
- **Files:** `internal/volume/nfsfront/`, `internal/nfs3/server.go`

## 2026-12-31 03:10 — Servers as folders on a Mac: the empty mirror, the socket, slow servers
- **Decided:** the engine listens at a socket in a closed folder and not at a port, because another user could read the volume with the handle that macOS tells everybody. The error of a folder comes when a program opens it, and whoever has it open gets the last whole list with all its names: `find` and `rsync` do not look at the error of a list, and `getattrlistbulk` leaves out every name whose lookup fails. A call hears "ask again" only once, because macOS trusts its memory while a server is slow. A dead mount goes at once (`deadtimeout=1`).
- **Result:** the tests on a real Mac pass (run 52866585409).
- **Files:** `internal/volume/nfsfront/{front,socket,list,handler}.go`, `docs/design/volumes.md` (section 12)

## 2026-12-31 04:18 — Servers as folders on a Mac: the second hostile reader
- **Found and corrected:** names of a large folder were left out silently after 30 seconds of an outage: of 400,000 names, with the server gone after 5 seconds, 242,675 were missing without a word, and now none. A folder with more than 50,000 names drove out the list of one in which a program was. The sweep of dead sockets could delete the socket of a live engine through a link of another user.
- **Found, and settled below:** in an empty folder of the user, `rsync --delete` emptied a mirror and ended with 0, nine seconds after the engine was killed (runs 52869139910 and 52872415838).
- **Files:** `internal/volume/nfsfront/{list,socket}.go`

## 2026-12-31 05:12 — Servers as folders on a Mac, on top of everything else
- **Decided:** on a Mac filebridge makes the folder of a volume itself. One that is there already is refused, also an empty one, when a volume is made, gets another place or is mounted, and nothing of it is changed. A folder counts as one of the engine if its row, its path and its mode say so, so one that somebody has replaced or opened with `chmod` is his. Linux stays as it is, because there the dead mount stays and says an error.
- **Found and corrected,** each on a real Mac: an access list opens a closed folder, and a new one can get it from the folder above; on exFAT and FAT no folder can be closed; at each mount the closed folder could be read for a moment, and was empty then. The front also knows two newer errors: a wrong password of an encrypted folder, and a name that is too long for one.
- **Joined:** the branch stands on the encrypted folders, renames, times and Windows. People swap files of one server that is mounted in up to five ways (encrypted folders, an alias, a `combine`), and every folder on the Mac shows it.
- **Result:** the tests on a real Mac pass (run 52881783037): 996 of the core, 326 of the front and its server for NFS, and 47 with the whole program. The mirror that runs while an engine is killed keeps everything; macOS took the mount away after 9 seconds. On Linux the packages volume (392 tests) and fusefront (111) pass, and all 1,980 tests of the screens.
- **Whole CI** (run 52884565032): the job with mounted folders on macOS passes. Two rules of the repository had failed and are corrected since, without another run there: which packages start programs (`exec_packages.txt`), and that only `internal/rcl` imports rclone.
- **Later (07:03):** the whole CI once more on the newest state (run 52894354723). In one part, two tests of the front had taken a Mac that stood still for some seconds for a fault: the look for the programs that use a folder needed longer than the five seconds that it has, and an unmount that is tried again for a second got only two tries. Both know that now. The second rename over a file, which was busy in the run before, is explained and corrected above.
- **Open:** for programs of root a closed folder is an empty one, as on Linux. Saving, and what Finder does with many files that have no size.
- **Files:** `internal/volume/{place,own_darwin,mount,service}.go`, `internal/volume/nfsfront/{front,errors}.go`, `internal/acceptance/volumeown_darwin_test.go`, `cmd/filebridge/mount.go`, `ui/src/screens/connections/VolumeDialog.tsx`, `README.md`, `docs/design/volumes.md`, `docs/coverage.md`

## 2026-12-31 18:49 — Servers as folders on a Mac: every line read once more
- **Found:** if a list came with a gap while a program was in the folder, names such as `._x` and `.hidden` were left out without an error, and `rsync --delete` deleted its copies (seen on a real Mac, run 52984576059). The table of mounts is without a mount while somebody only tries to unmount it, and the front closed its server then. Parts of a weak file that were kept for a program that had given up could be mixed with a newer version. A folder that was forgotten because of 100,000 others could get an old handle or an old time.
- **Done:** all of that is corrected, each with a test. Three texts are true on a Mac now: who has unmounted a folder, where the error of an incomplete list comes, and why a place is not free yet. A place typed in other letters no longer counts as moved.
- **Result:** the front's tests pass on a real Mac (run 52992187601), and so do 2,000 random scenarios with gaps on Linux.
- **Files:** `internal/volume/nfsfront/{handler,handles,read,attr,mounted,front}.go`, `internal/volume/{mount,service,list,own_darwin,place_darwin}.go`, `docs/design/volumes.md` (section 12)
- **Next / open issue:** the sharper test for the unmount (`TestMacWhileSomebodyUnmounts`) has not run on a Mac yet. A command with a path in such a folder does not find a name whose accents the server writes in the other form.

## 2027-01-01 16:33 — Sizes and searches read a folder that only looks like one above it
- **Found:** Somebody who has copied a folder into itself, or has folders of one name in each other, got a size that was too small, and the answer said that it was all. Such a folder was taken for a link that leads back, also on this computer.
- **Done:** The server is asked whether the two are one folder: by the links on the way over SFTP, by the numbers of its files over SMB, and by `unique` over FTP. If they are, it is left out without a word. If not, it is read. Only where nobody can tell, such as over WebDAV, it is left out and named as not read.
- **Result:** A folder with two copies of itself has 4 of 4 files, and not 1. A link that leads back still changes nothing, also at a real Samba server. Not tried: Windows servers, and the real ProFTPD here.
- **Files:** `internal/rcl/same.go`, `internal/walk/`, `internal/engine/walks.go`, `docs/design/browser.md`

## 2027-01-01 16:43 — A wrong password that opens the only name by chance
- **Found:** `TestLifeOfAnEncryptedFolder` failed once in the CI of the main branch. With a wrong password, one name in 254 opens to signs that nobody can read. If it is the only name in the folder, the list showed it, and did not say that the password is wrong. Every change was refused all the same.
- **Done:** Such a name is a reason to look whether the password fits, like one that does not open. A real file with such a name is shown as before.
- **Result:** The new test fails without the correction.
- **Files:** `internal/rcl/look.go`, `internal/rcl/lens/place.go`, `docs/design/lenses.md`

## 2026-12-31 23:38 — The tests, shared out again
- **Found:** the parts of the queue took between 13 and 26 of their 30 minutes, and with new tests one was cut off. The list of how long each test takes was old, and some of the longest were not in it. The tests of the engine came near their 25 minutes beside those of other packages.
- **Done:** new numbers from four runs at GitHub, a computer of its own for the engine, and a limit of 45 minutes, because the same part takes twice as long on some of these computers.
- **Files:** `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-31 07:06 — Windows: which way a server is a folder, and the first front
- **Done:** tried on GitHub's Windows Server 2025 (the kernel of Windows 11 24H2) how Windows could show a server, wrote the decision into section 13 of the design, and built the smallest front for reading, `internal/volume/winfspfront`. Nothing uses it yet.
- **Decided:** a drive with a letter, through the driver WinFsp, which an administrator installs once. What decided is whether a program takes a folder for empty when the engine is gone. Cloud Files shows every folder that nobody has opened yet as empty and without an error, and with ProjFS `robocopy /MIR` took 25 of 27 files out of a mirror and called it a success. An SMB server of our own needs nothing installed, but only the newest Windows can use it, and it needs NTLM, which Microsoft wants to switch off.
- **Found on the way:** a folder of WinFsp in place of a letter copies nothing with `robocopy /MIR`, and ends with 0. Without an answer of the front, a deletion had no error and the file stayed. An engine that is killed while it waits for its own drive never ends, so the front never lets it wait. git started to trust the folders of the server until they belonged to nobody. For Windows, ı is no I.
- **Result:** the 20 tests of the front pass on GitHub's Windows in the new part `drives` of the CI (run 52898575026), with the real core over a server in memory. The server goes, the engine stands still or is killed at twelve moments, another user tries the drive, and `robocopy /MIR` never loses a file. The race detector found nothing in the first seven, and then the time was over.
- **Open:** the place is a folder everywhere else in the program; names with a colon; the Explorer with a person in front of it; Windows 10 and 11 themselves; saving. Section 13 has the list.
- **Files:** `internal/volume/winfspfront/`, `docs/design/volumes.md`, `scripts/test.sh`, `.github/workflows/ci.yml`

## 2026-12-31 08:35 — Windows: a server as a drive that people can use
- **Done:** a volume is a drive with a letter on Windows, in the service, the database, the API, the commands and the screens. The engine uses the front, says what WinFsp is and where it comes from if it is missing or older than 2.2, and finds it without a new start. Programs can only read so far.
- **Decided:** without a choice, a drive gets the last free letter, from `Z:` on. It keeps the letter, and if something else has it at the next start, the drive stays off and says so. A letter that Windows keeps for a shared folder is refused, and one that it keeps for a disk is only given to somebody who asks for it. A folder in the place of a letter is refused. A volume from the list of another computer gets the usual place of this system with its first mount.
- **Names:** `a:b` is shown as `a：b`, a name that is too long is cut, and of two names that differ only in case the second one gets a number. filebridge itself finds the right file for each of them, also when it copies from the drive.
- **The engine never asks its own drives:** a path is followed as Windows does it, through links, `subst`, short names and `\\filebridge\…`. rclone looks at a drive as soon as it opens it, so the names on a drive are found out without that.
- **Result:** on GitHub's Windows Server 2025, 12 tests with the whole program pass, and the 23 of the front (runs 52905198090, 52907471449, 52909724208 and 52911266712). `robocopy /MIR` ran 32 times while the engine was killed 15 times, and lost nothing; no program takes the drive for empty with a server that is slow, silent, away or without its disk. An engine that was running before the installation of WinFsp has shown a drive after it, also after an old version. On Linux, the volume, engine and command tests pass, and those of the screens.
- **Found on the way:** the front folded each name again for each comparison, 0.23 seconds for 50,000 names, and that once a second while programs open files there. It is 0.03 now. An administrator whose program uses the right for backups can read the drive of another user, as every file on a disk. Windows lets nobody take the letter away from a running engine, and makes no junction to the drive. `net use T: \\filebridge\NAS` ends with the error 64. `tar -C S:\ .` fails at the beginning of every drive, also of a disk.
- **Found in the last run** (52911875478), in which 6 of the 12 tests with the whole program failed for this one reason: an engine that is killed between two steps of WinFsp leaves its letter behind, with nothing there. The next one took it for the drive of another engine, and the letter was lost until the user signs out. No program found an empty drive. It is corrected (`isDead`, `TestLetterThatWasLeftBehind`), but **the correction has not run on Windows**, because the ten runs for this job were used up.
- **Open:** a run of the part `drives` with that correction; Windows 10 and 11 themselves, an ordinary user, and the Explorer; sleep; an engine that starts with the computer; saving. Section 13 of the design has the list.
- **Files:** `internal/volume/{letters,service,mount,place,volume}.go`, `internal/volume/winfspfront/`, `internal/engine/{front_windows,sleep_windows,own,volumes}.go`, `internal/rcl/{names,drives}.go`, `cmd/filebridge/{mount,mount_help}.go`, `ui/src/screens/connections/`, `internal/acceptance/{drive,drives}_windows_test.go`, `docs/design/volumes.md`, `README.md`, `docs/coverage.md`

## 2026-12-31 17:15 — Drives on Windows: read line by line before the review
- **Found:** a copy of a file that had changed at the server could be cut to its old size without an error while another program still had the old version open, and programs that map a file could find the old content. `\\filebridge\NAME` could lead to another server after a restart. In a list with a gap, a name could lead to the file that differs from it in case. Old versions were looked up under the typed name. The runtime file could stay when somebody read it, so `engine stop` waited 70 seconds for an engine that had ended. Programs that ask for every right could not read, and times before 1678 and after 2262 were wrong.
- **Done:** the driver keeps no size and no time of a file, and is told when a file has changed. Whoever opens the new version while a program holds the old one hears that it is in use. Names that Windows cannot have exactly always carry their number. The end of the engine waits up to 5 seconds for readers of its runtime file. Each correction has a test that fails without it.
- **Result:** the part `drives` is green on a real Windows. 2 GiB from a server in memory take 2 to 3.4 seconds.
- **Open:** times outside of 1678 to 2262 are still wrong for copies to a Windows disk.
- **Files:** `internal/volume/winfspfront`, `internal/engine/versions.go`, `internal/home/home.go`, `scripts/test.sh`, `docs/design/volumes.md`, `README.md`

## 2027-01-01 16:20 — Two servers of the tests never share a port
- **Found:** Samba takes a port that another server of the same user has already, without an error, and each of the two gets some of the connections. A test missed half of its folders until the other one ended.
- **Done:** Each server of the tests gets a port that no other one has had. A transfer that fails in a test of the engine says why.
- **Files:** `internal/acceptance/realservers_test.go`, `internal/engine/passphrase_test.go`

## 2026-12-31 08:32 — The engine starts in the background, and when the user signs in
- **Done:** `engine start` starts an engine in the background and says when it is ready or why it is not. `engine at-sign-in on | off` and a switch on the screens let the system start it at each sign-in, without an administrator: a unit of the user for systemd, a file for the autostart of the desktop where there is no systemd, an agent of launchd, and the key `Run` of Windows. Folders with `--at-start` are there again then.
- **Decided:** what filebridge has not made as it is, it never changes or deletes; a checksum in each file shows that. An engine that no person watches never makes its home folder, because the disk with it can come later, and it gives up after five crashes. On Windows it is the registry and not a task, because a task without a window has no keys for the store.
- **Found and corrected on the way:**
  - The keyring can open after the engine has started. Nobody but the next request noticed that, so folders and transfers waited. The engine looks by itself now, without a question to the user, and at a sign-in it waits a moment before it asks.
  - Without systemd, the runtime folder is deleted at the sign-out while the engine goes on, and nobody could find or stop it any more. It writes its file again now.
  - Windows ended the engine in the middle at the sign-out. It has a window now that nobody sees, and so it is asked.
  - `engine stop` could wait for more than a minute on Windows and then say that the engine still runs (seen once in the CI): the engine could not delete its runtime file while the command was just reading it. It tries again now.
- **Tried with real systems:** Linux with a new user who signs in and out over SSH, launchd on a Mac, Windows Server 2022 and 2025, and there a second user with a real sign-in over Remote Desktop. Paths with spaces, quotes, `%`, `$` and letters of other languages, a program that was moved, one that crashes at each start, an engine that was stopped by hand or killed. By hand in a container: a folder of a server that is there again after the sign-in, files that a program saves while the session ends, lingering with a new start of the computer, no systemd (GNOME's reader and `dex`).
- **Result:** the part `sign-in` of the CI passes on Linux, macOS and Windows (runs 52907641651 and 52909992886), and so do the parts `others`, `rcl-rest` and `people` beside it, with 1,983 tests of the screens. The run between them (52908783905) has the `engine stop` that waited. In the last run, three tests of narrow windows failed because of a second button at the top; the start is in one menu with the colours now, and all 47 tests of these files pass here, but that was not in the CI again.
- **Open:** a sign-in at the screen of a Mac or of a Linux desktop, and the switch for background programs in the settings of macOS. On Windows nothing starts the engine again after a crash.
- **Files:** `internal/autostart/`, `internal/engine/{found,atsignin}.go`, `internal/vault/patient.go`, `internal/store/sealed.go`, `cmd/filebridge/{start,atsignin,session_windows}.go`, `ui/src/app/Settings.tsx`, `docs/design/engine.md` (section 10), `README.md`

## 2026-12-31 09:52 — Drives of Windows and the start at the sign-in: the hostile reader
- **Found and corrected,** each with a test that fails without it:
  - On Windows and without systemd, nothing waited for a home folder on a disk that comes after the sign-in. An engine that ran made its lost home folder again, empty.
  - With systemd, a home folder with `${…}` or `$$` in its path became another one, and a start right after a failed one was refused. On a full disk, launchd would have tried it without an end.
  - `unmount` named programs that had ended long ago, because Windows keeps files that were in their memory. Another user could find out which names a server has. A volume with a dot at the end of its name was not found on the network. Old versions through the drive were looked for under the name as typed.
- **Texts:** a script that mirrors should use `\\filebridge\NAS`, because a stick can get the letter while the engine is away.
- **Result:** no way was found to lose a file or to make a drive look empty. On Windows Server 2025 the package of the front and 11 tests with the whole program pass (run 52917633155). The real sign-ins pass on Linux, macOS and Windows (run 52916252892).
- **Open:** another user can still cause requests to a server through the network path. Windows 10 and 11, the Explorer, sleep, and a drive after a real sign-in.
- **Files:** `internal/volume/winfspfront/`, `internal/autostart/system_linux.go`, `internal/engine/{found,versions}.go`, `cmd/filebridge/{start,mount_help}.go`, `README.md`, `docs/design/{volumes,engine}.md`

## 2026-12-31 08:58 — Taking over from FileZilla, Cyberduck, Mountain Duck and WinSCP, and giving connections away
- **Done:** the page and the commands take over the sites of FileZilla, the bookmarks of Cyberduck and Mountain Duck, and the sites in a file of WinSCP, with folders or labels as groups, comments, start folders and key files. Passwords in a file come along: from FileZilla also behind a master password, from WinSCP not. Those of Cyberduck are asked for. A connection can be exported as a file without a secret, and that file taken over again.
- **Decided:** a chosen file needs no name of its program. What a file from somebody else says about folders of this computer, keys of servers and commands stays out. FTP without encryption comes as FTP with TLS. A key of PuTTY is left out with the command that makes a usual one, and the server asks for a password. What an exported connection needs comes along, and the answer names it.
- **Tried with the programs themselves,** in namespaces of their own: FileZilla 3.69.6, the library of Cyberduck 9.7.0 and WinSCP 6.5.5 in Wine have written files for the tests. That corrected three mistakes: the public key of FileZilla has no `=` at its end, WinSCP reads letters without a mark in another way, and three names of protocols were missing.
- **Found while breaking it,** each with a test: a user name with a line break would have been a second command for an FTP server; half of a password could stay in a message that was cut; a Nextcloud of a user with a mail address was refused at a port of its own, and its address would have been cut in an export without user names; a file of 1 MiB with nothing but small texts took 1.5 seconds.
- **Result:** the packages of the engine that changed, the commands, and all 1,989 tests of the screens pass on Linux. Nothing was run on Windows or a Mac.
- **Open:** connections without their password (`later`), lists of addresses, dropping files on the page, the registry of WinSCP, and an alias of `~/.ssh/config` in a bookmark. No file of Mountain Duck or FileZilla Pro was tried.
- **Files:** `internal/imports/`, `internal/connection/export.go`, `cmd/filebridge/{import,export}.go`, `ui/src/screens/connections/{Import*,ExportDialog}.tsx`, `docs/design/connections.md`, `docs/coverage.md`

## 2026-12-31 09:36 — A hostile look at the imports, the exports and the vaults
- **Done:** the commits about imports, exports and the format of Cryptomator were read as by somebody who assumes a fault, with random and mutated files, and with rules taken away one by one.
- **Found and corrected, each with a run:** without user names, an encrypted folder of one person was built on the connection of another one at the same server; a file of 600 KB took 1 GB of memory; a file with only a server on the way ended the request; `set_env` was in an export, and so was a token in the place of a name in an address; an impossible way kept all others from being saved; a key file of a vault could ask for 640 MiB; a SOCKS user with a colon became part of the password; three sentences were not true, one of them about PuTTYgen on Windows.
- **Decided:** a connection that lacks its user is the same as a saved one only if that has the same name. The design of the vaults says two more things: the trash counts when a folder is erased, and a folder must not go into itself, because the server does not notice.
- **Result:** the packages that changed pass on Linux. 11 of 14 rules that no test noticed have one now.
- **Open:** an address that is itself a secret goes into an export; the README says so.
- **Files:** `internal/imports/`, `internal/connection/{export,imported,keyfile}.go`, `internal/policy/imports.go`, `internal/cryptomator/key.go`, `docs/design/{connections,cryptomator}.md`

## 2026-12-31 15:45 — Second look at the start at the sign-in and at the import
- **Found:** with the start switched on and the disk with the home folder away, `at-sign-in on` made an empty home in its place. The start could be switched on for a program that was moved while it runs. A unit that has to wait was taken for one that has ended, and a silent session bus held everything up. Of WinSCP, an FTP site behind a proxy for FTP came without the proxy, and the only key that a tunnel accepts was dropped without a word. A bookmark that is only read came with `--all`. Private servers of Amazon got a wrong region, ports of Azure and B2 were lost, an emptied folder of bookmarks ended the request with a panic, and very long folder names took 10 seconds.
- **Done:** each of them is corrected, with a test that fails without it. Guards that no test had noticed have one now, such as for a link of somebody else and for a state folder whose disk is away. The design says the new rules.
- **Result:** the tests of the changed parts pass on Linux, and everything builds for macOS and Windows. The question to Windows for the variables of a session is only compiled so far. The waiting unit was tried with a stand-in for systemd, and the proxy for FTP with a file made after the documentation of WinSCP.
- **Files:** `internal/autostart/`, `cmd/filebridge/atsignin.go`, `internal/imports/`, `internal/connection/details.go`, `ui/src/screens/connections/imports.ts`, `docs/design/engine.md`, `docs/design/connections.md`

## 2026-12-31 07:51 — Vaults of Cryptomator: the format and the design
- **Done:** `internal/cryptomator` reads and writes the format of Cryptomator's vaults: format 8 with both ciphers, and format 7. It has the two key files, names in both directions with the short ones, the places of folders, links, and contents from any place on. It makes new vaults and changes passphrases. Nothing uses it yet. It was written from the public documentation and the RFCs, and nobody has read the source of Cryptomator for it.
- **Decided:** `docs/design/cryptomator.md`. A thing never has two names in a vault, not even between two requests, because the apps delete a folder with everything in it. The trash is one for the whole vault and beside `d`, because the apps delete what is in the place of a folder, and a trash of ours with it. Ids of folders are read again before each change. The work is cut into reading, writing, new vaults, object stores.
- **Tried with cryptomator-cli 0.7.1** on GitHub (runs 52899707442, 52900354234, 52900865968, 52901571814, 52902619165). It opens and reads our vaults, with both ciphers and with short names from 50 characters on, writes into them, and opens them with a passphrase that we have changed. We read what it has made and changed. 42 operations were stopped after each request, and the program sees the old or the new state each time.
- **Found by that:** `dirid.c9r` has the id of its own folder, not of the one above, as the documentation can be read. The program renames files of sync conflicts as soon as it lists a folder. It makes a folder with an old id that it remembers, and then two names lead to one content. It does not check the version in the key file of format 8, and it takes a passphrase as it was typed.
- **Result:** the package passes with the race detector, and five fuzz tests ran for 90 seconds each on GitHub (last run). The only thing that failed in that run was a test that explores what the program does; it is not in the repository. Each of 35 deliberate mistakes in the code is noticed by a test. After the last run came a function for the ids in the trash and texts, which were only tried here.
- **Open:** the recovery key in words is not public, so it is not built. Format 7 has no public example to compare with. The apps for desktops and phones were not tried.
- **Files:** `internal/cryptomator/`, `docs/design/{cryptomator,lenses,engine}.md`

## 2026-12-31 10:27 — Servers with a certificate of their own
- **Done:** if this computer does not trust the certificate of a server, filebridge asks once, as about an SSH key: for exactly this certificate, one address and one connection. For FTP with TLS, WebDAV, web pages, S3 and Swift, in the commands and on the screens. A yes can be seen and taken back. An import leaves `ca_cert` and `no_check_certificate` out and says that filebridge will ask.
- **How:** FTP, Swift, Azure and Proton Drive shared one TLS setup in the process; each opening has its own now. WebDAV, HTTP and S3 are opened without a request, and then their transport is changed. One place replaces the check of the TLS library: it does the same check, and then compares every byte with the accepted certificate.
- **Decided:** no `ca_cert`, which would take everything that the accepted one has signed, for every address. No exception for Seafile, for a server to which another one sends us on, and over a proxy of the environment: the error says what helps. After a refusal the engine looks at the certificate once more, so somebody who shows another one for a moment causes no lasting question.
- **Found by the tests:** the library of AWS tries a refused certificate for ten seconds, and rclone took the root of a web page for a file then. A wrong passphrase of an SSH key also begins with "x509:".
- **Result:** rcl (with the race detector), engine, commands, store, API and all 1,982 tests of the screens pass; vsftpd, ProFTPD, Apache and MinIO work after one yes. Of 14 rules that were taken out one by one, each makes a test fail. Of rcl/transfer, `TestReadAfterARestart/ftp,_which_says_so` failed once with "broken pipe" and not in 450 more runs; it has no TLS, and its smb part has done that before.
- **Open:** macOS and Windows decide about certificates themselves, and only their CI will show whether the reasons have the same words there. Client certificates (P133). No real Swift.
- **Files:** `internal/certificate/`, `internal/rcl/{certificates,transports,guard}.go`, `internal/store/`, `cmd/filebridge/trust.go`, `ui/src/components/TrustDialog.tsx`, `docs/design/engine.md` (section 6)

## 2026-12-31 11:43 — A second look at servers with a certificate of their own
- **Done:** somebody who had not written it tried to break it, and corrected seven faults. The worst: FTP does not say whose certificate was refused, so with two servers in one step, of which one takes no more connections, the question could show the certificate of the other one, and the yes was saved for the wrong server. Names in a certificate could be whole sentences in the voice of filebridge, and push the SHA-256 and the warning out of sight. The other five were wrong words or addresses, such as a false alarm if a server writes about the certificate of another one.
- **New:** if this computer has trusted a server until now and does not any more, somebody else can answer there. The question says so, says what to try first, and wants the word "replace", on the screens, at the terminal, and from a transfer or a volume that waits. If the certificate has only run out and has the same key, a button is enough. A certificate that nobody can read has words of its own, comes without new tries, and makes no file of a web page. "And N more" names, all addresses when a yes is taken back, and words for `download_url`.
- **Decided:** the engine does not go by the last use of a connection, because a transfer that never reached its server counts there. It notes what the TLS library has accepted by itself, in a new table, with the address as a hash. An older engine can still open the connections.
- **Result:** no way was found to send something before the yes, or to use a yes for another connection. rcl, engine, store and all 2,000 tests of the screens pass, and real vsftpd, ProFTPD, Apache and MinIO work. Each of 17 new rules makes a test fail when it is taken out.
- **Open:** a new connection to a server that another one has trusted gets the usual question.
- **After the first run on GitHub (12:08):** the test of the guards of real servers shows now that nothing but the beginning of TLS goes to a server before the yes, also not in secret, and also for an encrypted folder. Who is trusted is still for the system to say, but what is wrong with a certificate is read from the certificate itself, because Windows calls nearly everything an unknown authority and a Mac names one reason at most. A test with the whole program asks the check of the system on all three systems, with seven certificates, one of them for 30 years as many NAS systems make them. On Windows and on a Mac, `SSL_CERT_FILE` in the environment does not take the place of the system: Go 1.27 does that, and other programs set it for themselves.
- **Files:** `internal/certificate/`, `internal/rcl/{certificates,transports,guard}.go`, `internal/engine/trusted.go`, `internal/state/schema.go`, `cmd/filebridge/trust.go`, `ui/src/components/TrustDialog.tsx`, `docs/design/engine.md` (section 6)

## 2026-12-31 17:05 — Read again: vaults of Cryptomator, and servers with a certificate of their own
- **Found:** 5 faults in the package for vaults and 12 around certificates, by asking at each changed line "and if not?". The worst: a source whose connection was lost could be sealed as a whole file, if its error had io.EOF in its chain or came with the last bytes. And if the answer to a new passphrase was lost, people heard that it had failed, while the old one opened nothing any more.
- **Done:** both corrected, and a new passphrase never makes scrypt easier. The question about a certificate no longer claims who has signed it, because anybody can write a name there, and it does not call a reason usual that is not. A web page that does not answer is no file. Errors no longer blame the wrong server if it was a proxy, a service in the same step, a redirect, or something that an FTP or SFTP server has only written about. After a lost answer, the screen does not claim that a certificate still counts.
- **Result:** no way was found to send something before the yes, or to use a yes for another connection, address or proxy. The packages cryptomator, certificate and rcl and all 2,005 tests of the screens pass, also the certificates in a browser and with two volumes. Real FTP servers, Apache, MinIO and cryptomator-cli were not run this time.
- **Open:** an accepted certificate also counts after it was called back; whoever hears of that takes the yes back. With Swift and a storage_url of its own, "trusted before" is mostly not noted for the server of the files.
- **Files:** `internal/cryptomator/{content,key,create}.go`, `internal/certificate/certificate.go`, `internal/rcl/{certificates,guard,lost}.go`, `ui/src/engine/store.ts`, `ui/src/screens/connections/ConnectionRow.tsx`, `docs/design/engine.md` (section 6)

## 2026-12-31 11:00 — A limit for the speed
- **Done:** a limit for what goes out and one for what comes in, for everything together; other ones for some hours and days of the week; one for a single transfer, also while it runs. All of them can be off for an hour, or until somebody turns them on. In the menu *Settings*, on the page *Transfers*, and with `filebridge limit`, `transfers limit` and `cp --limit`. A limit holds at once and after a restart.
- **Decided:** our own limiter (`internal/pace`), not that of rclone: there everybody waits in one line, nobody can leave it early, and a file counts for itself. Whoever waits for something (a program, what it has saved) gets four fifths beside the copies, and each file or stream has a fair share, however many connections it has. Only content counts; lists, sign-ins and other questions never wait. Content counts below every lens, and what is sent in the body of the requests. Object stores other than S3 are an exception, because their last look at a name has to come right before the end of a file goes. The lowest limits are 10 kB/s out and 50 kB/s in.
- **Found on the way, each with a test:** rclone fills up to 1 MiB before it hands anything on, so with 50 kB/s for four copies a server heard nothing until such a part was full, and a copy stood still for whoever looked. The engine reads ahead itself now. Uploads in parts were shown as sent when they were only read. Through a lens, the wait for a limit would have counted as a time without the server, and after three of these a proof fails. The first run on GitHub found two more. The search for the clients of a backend went into the store of all connections while others wrote there, so only named fields are read now. And after a pause in a download, rclone asked for the file again, which over FTP left a connection open for good.
- **Tried:** 26 rules were taken away one by one, and each time a test failed. Ten copies with 2 MB/s have 2.00 MB/s on the line over WebDAV, SFTP and S3 in parts; 300 kB that a program saves beside them take 0.2 seconds; a change to 0.5 MB/s holds within the first second; a pause takes a millisecond. In a mounted folder, a file of 30 kB opens in 0.7 seconds beside four downloads with 50 kB/s.
- **Result:** all tests of `internal/{rcl,rcl/transfer,queue,engine,api,policy}`, of the commands and of the screens pass on Linux, and 86 tests of the whole program about content, with mounted folders. Without a limit, a copy is as fast as before.
- **Open:** a Mac and Windows were only compiled. No online service was tried; a made-up OneDrive counts what comes in parts. To object stores other than S3, a part of a file goes out at once. Over FTP, what is on its way when a connection is closed in the middle does not count. Cutting a large file to a new size without opening it still gets 30 seconds, also with a slow limit.
- **Files:** `internal/{pace,speed}/`, `internal/rcl/pace.go`, `internal/rcl/transfer/{ahead,source,upload}.go`, `internal/api/speed.go`, `cmd/filebridge/limit.go`, `ui/src/app/{Speed.tsx,limits.ts}`, `docs/design/engine.md` ("A limit for the speed")

## 2026-12-31 17:20 — The speed limits, read line by line
- **Found:** seven faults. Limits that could not be saved held all the same until the next start. An upload to Jottacloud or Mail.ru of content that the service has already stood still at its end for the time of the whole file, and later files went out at full speed; a small `.json` at kDrive had that second effect too. The limit of one transfer did not hold for uploads to Koofr. A copy from an SMB server that is 100 to 250 ms away was several times slower than it can be, also without a limit. Over SMB, a limit for one way slowed the other. The warning about a damaged database did not say that the limits are gone. A move within a server took a limit that nothing keeps, and a tiny number meant "no limit".
- **Done:** all seven corrected, each with a test that fails without it. `TestQuestionsDoNotWait` asks only when somebody is in the line.
- **Result:** at 150 ms for a request, 64 MiB over SMB take less than 12 s instead of 77 s (with the clock of a test). 300 random scenarios of the limiter: nobody waits for ever, and no limit is exceeded. All tests of `speed`, `pace`, `state`, `rcl`, `rcl/transfer`, `queue` and the commands pass on Linux. No online service was tried.
- **Files:** `internal/speed/speed.go`, `internal/rcl/pace.go`, `internal/rcl/transfer/{ahead,newfiles,upload}.go`, `internal/queue/service.go`, `internal/state/state.go`, `cmd/filebridge/limit.go`, `docs/design/engine.md`

## 2026-12-31 13:40 — The limits for the speed, read by somebody who assumes that something is wrong
- **Done:** seven faults corrected, each with a test. Without a limit: downloads over SMB asked for 32 KiB at a time, so with 10 ms to the server they had a twentieth of their speed; a copy into an encrypted folder could not be renamed if its proof was older than ten seconds; a copy ended after ten minutes if its service collects a large part or takes the hash of the whole file first. With a limit: a large copy got almost nothing beside many small files; SMB stayed at 3 MB/s with every higher limit. The hours of the day stayed in the old time zone until a restart, and of two changes at the same moment one was lost.
- **Result:** 32 MB over SMB with 10 ms: 0.5 s, as before the limits (10 s in between). Without a limit, a large copy needs up to about 10 % more processor time than before and mostly less memory; 50 downloads at once need about a third more. Small files are the same. The entry of 11:00 says that a copy is as fast as before; for SMB that was wrong.
- **Open:** SMB files of about 500 kB are still 15 to 20 % slower with 10 ms. The time zone on Windows is only compiled.
- **Files:** `internal/pace/pace.go`, `internal/rcl/{pace,reading}.go`, `internal/rcl/transfer/{ahead,upload,source}.go`, `internal/queue/copy.go`, `internal/speed/`, `docs/design/engine.md`

## 2026-12-31 11:38 — A read right after a restart of the server
- **Done:** a server that is started again leaves dead connections behind, and whoever comes first does not hear of it. That held for the question about a file, but not for the request for its content right after it, and not if several streams gave back dead connections one after the other. Then a program heard "broken pipe" once, although the server was there. Both are asked again now.
- **How it was seen:** `TestReadAfterARestart` failed about once in 500 runs. With streams that end three milliseconds later it failed in every round.
- **Result:** `TestReadWhileStreamsEnd` gives six dead connections back at the two moments that count, and fails without each half of the correction. A server that says that it is full is still asked only once; one that ends each new connection without a word, four times in place of two.
- **Also:** vsftpd ends a connection with TLS by a text without TLS ("500 OOPS: ..."). That counted as an error of the server and cost a file one of its attempts; now the transfer waits, as after every lost connection. Seen once on GitHub (run 52932967036), and not again in 8 rounds here.
- **Files:** `internal/rcl/{dead,errors}.go`, `internal/rcl/transfer/open.go`

## 2026-12-31 13:15 — The tests can only read what is on this computer
- **Done:** `scripts/alone.sh` makes every disk of the computer, and those that it has mounted from others, readable only for the tests. What stays: the folders for temporary files, the caches, the modules of Go and the working copy. It costs 0.05 seconds for each package.
- **Why:** a new test gave "/" to the function of the tests that encrypts all files of a folder where they are. The rights of root stopped it at the first name, so nothing was changed.
- **Found by it at once:** `TestLinksOfTheEngine` made a folder for a volume in the real home folder. It has one of its own now.
- **Result:** `TestTestsOnlyReadThisComputer` names every place that a test could still write to, and fails with the script as it was. The small packages, the mounts and most of `internal/acceptance` pass. The CI does not use the script: there each part has a computer of its own.
- **Files:** `scripts/alone.sh`, `internal/policy/alone_linux_test.go`, `internal/engine/services_test.go`

## 2026-12-31 13:31 — A file with a time after the year 9999
- **Done:** one file with a time before the year 0 or after 9999 made the list of its whole folder fail with "internal error", because JSON has no such years. Such a time counts as unknown now, like the start of 1970, everywhere a time comes in.
- **Found by:** the hostile reader of the preview. A disk that is damaged can show such times, and so can the metadata of an object in S3.
- **Files:** `internal/rcl/listing.go` (`SaysTime`)

## 2026-12-31 12:18 — Preview and details of files
- **Done:** F3 shows a picture or the beginning of a text in the page, and Alt+Enter everything that is known about a file, in a window or in a column beside the lists that follows the selection. Old versions have a preview too. `filebridge info PATH [--hash]` and `filebridge cat PATH` do the same on the command line.
- **Decided:** the owner has agreed to pictures and texts of a server on the page. The engine decides by the bytes: PNG, JPEG, GIF and WebP are pictures, HTML, SVG and scripts are text, and everything else only says what it is. The design wanted pictures with an address (`blob:`). They are drawn instead, because such an address can be opened as a page that belongs to filebridge, and the policy of the page stays as it was. A web session gets previews and never a whole file. For the details there is a route of their own and no method of the queue.
- **What it costs:** 256 KiB of a large file, 192 KiB in an encrypted folder, and a picture up to 20 MiB, in one or two requests. Copies and programs in mounted folders go first where an option limits the connections.
- **Tried:** hostile files of each kind over SFTP, OpenSSH, FTP, SMB, WebDAV, S3 and in encrypted folders, with the bytes counted; a page of somebody else in Chromium, with the token and without each layer of protection; 23 rules taken away one after the other, and a test notices each. A JPEG with 2,000 passes in 315 kB keeps Chromium busy for six seconds, so there is a limit for that.
- **Found on the way:** `encryptFolder` of the acceptance tests encrypts whatever folder it gets. A new test had given it `/`, and only the rights of `/bin`, the first name there, have stopped it: nothing was changed. It takes only temporary folders now, and that test has another form. `TestCheckOfWhatIsBuiltOnOneServer` says in about 5 of 100 runs on a busy computer that a wrong password was sent twice, also without this work.
- **Result:** the packages `preview`, `api`, `engine` and `volume` pass, the tests of `transfer`, `queue` and the commands for what has changed, the previews with the built program, all 2,004 tests of the screens, and the browser tests of the file screens with the fake engine and of previews and browsing with the real one, on Linux.
- **Open:** two files side by side, progress of a checksum, a look on Windows and a Mac, Firefox and Safari. Nobody knows how many connections a server allows without an option for it, so there a preview can take one before a copy.
- **Files:** `internal/preview/`, `internal/engine/contents.go`, `internal/api/contents.go`, `internal/rcl/info.go`, `internal/volume/guest.go`, `cmd/filebridge/{info,cat}.go`, `ui/src/screens/files/{Look,useLook}.tsx`, `docs/design/browser.md`

## 2026-12-31 13:20 — The preview, read as somebody who means harm
- **Done:** tried with a real engine and a real browser to make a file act as a part of the page, to look into the files of the engine, and to hold up the page. Eight faults corrected: hidden passes of a JPEG, a WebP with 400,000 pictures, a text that turns around at each letter, large pictures unpacked at the same time, signs that nobody can see, metadata of a stranger that looked like ours in `info`, a wrong share of UTF-16 texts, and "Next" without a word for screen readers.
- **Result:** nothing in a file acts, and the page gets nothing of the engine's own files. What held up Chromium for 6 s to more than a minute is refused or takes less than half a second. The tests of the packages that changed and of the screens pass; vsftpd, ProFTPD, Firefox and WebKit were not tried here.
- **Open:** with one allowed connection and a slow server, a copy waits up to 10 s for what a preview has already asked for.
- **Files:** `internal/preview`, `internal/api/contents.go`, `cmd/filebridge/{info,text}.go`, `ui/src/lib/text.ts`, `ui/src/engine/preview.ts`, `ui/src/screens/files/Look.tsx`

## 2026-12-31 17:21 — The preview and the details, read line by line
- **Found:** three faults, all in the details. The page could not show those of a symbolic link, a pipe or a device. Through a chunker or a union of hashers over a disk or SFTP, the whole file was read for them, up to 13 times. A file with a time of reading outside the years 0 to 9999 had none.
- **Done:** all three corrected, each with a test that fails without it. The fake engine refuses the same kinds as the real one now.
- **Result:** nothing was found by which a file acts as a part of the page, or by which another file or version is shown. All tests of `rcl`, `api`, `engine`, `preview` and all 2,033 tests of the screens pass on Linux.
- **Open:** over a disk or SFTP, the hash that a chunker or a compress has noted itself is not shown any more; the button for the checksum is there.
- **Files:** `internal/rcl/info.go`, `internal/rcl/info_{unix,windows}.go`, `ui/src/engine/client.ts`, `ui/src/fake/engine.ts`

## 2026-12-31 12:55 — SSH servers that want a one-time code
- **Done:** a server that wants more than a password or a key, such as a one-time code or a yes on the phone (Duo), asks the user in its own words: on the page with *Sign in*, and at a terminal in every command, or with `connections sign-in ID`. One sign-in is enough for copies, lists, volumes, searches and the trash. Servers on the way to another one can ask too. A code goes only to the server that asks, and nobody keeps it.
- **How:** the engine signs in itself (`internal/rcl/way`), and rclone gets channels in that one connection, through an SSH server in this process. If the server allows no more sessions, an idle channel gives its place and gets another one with its next request. A connection with a code stays for 12 hours without a user, and through 90 seconds of silence.
- **Decided:** the saved password goes only to a question that is certainly about it, in about 35 languages, and every other question to a person. Only a person begins a sign-in. Everything else gets `code_required` at once, without a connection to the server, and waits. A wrong code is sent once, and nothing tries again by itself. SFTP connections are opened with `NewFsWithConnection` of rclone, because its `NewFs` answers each question with the password; a test compares what a server sees.
- **Counted at the server:** ten transfers, a list, a search and a deletion at the same time: one sign-in, at most 10 sessions at the same time. After the connection was lost, and in the next engine, all of them wait and the server hears nothing; after another code they go on, with no attempt used up.
- **Found on the way:** with the race detector, a walk through the fields of a backend for the speed limit read our own settings while others wrote them. It does not go there any more.
- **Result:** all tests of `internal/{rcl,rcl/way,rcl/transfer,engine,api,connection,policy,store,walk}`, of the commands and of the screens (2,014) pass on Linux, and those of the whole program about SSH servers, also in a browser and with the sshd of OpenSSH. Each of 26 rules that were taken away one by one is noticed by a test.
- **Open:** no real server with PAM, Duo, FreeIPA, privacyIDEA, Synology or QNAP was tried: the questions are from the source or the documentation of these. At the very first contact with a server that also takes a password alone, PAM can get the password as the code once. macOS and Windows were only compiled.
- **Files:** `internal/rcl/way/{question,person,inside,auth,way}.go`, `internal/rcl/{person,signins}.go`, `internal/wire/signin.go`, `internal/api/signins.go`, `cmd/filebridge/code.go`, `ui/src/components/CodeDialog.tsx`, `docs/design/engine.md` (section 5, "Servers that want a person")

## 2026-12-31 14:30 — SSH servers that want a code: read by somebody hostile
- **Done:** eleven findings about the sign-in with a code; ten are corrected in the program, and for one the design was wrong. The worst: with more than ten connections at once, everything on that connection hung for ever after a minute without use, because a channel without a place at the server could never be closed.
- **Also:** an idle channel goes over to the next request (0 new sessions for 70 requests in place of 70, 41 ms in place of 143 on a line of 40), and places are given in order. "Dynamic password" and similar questions do not get the saved password. A user name or "approved users" does not make a server want a code. A no before the question ends the sign-in. At a terminal, no code is lost or shown when a question ends while somebody types.
- **Result:** `internal/rcl/way` (45, with the race detector), `internal/rcl` (467), 90 tests of the command and both of the whole program about codes pass. Servers without a question see the same connections and attempts as before.
- **Open:** with `MaxSessions 1` or `2`, several copies within one server stand still for 20 seconds at a time. No real server with PAM or Duo was tried. The hidden input on macOS and Windows was only compiled.
- **Files:** `internal/rcl/way/{inside,question,auth,person}.go`, `internal/rcl/signins.go`, `cmd/filebridge/{code,longlines_*,hidetyping_*}.go`, `docs/design/engine.md`

## 2026-12-31 17:41 — SSH servers that want a code: read line by line
- **Found:** thirteen faults. The worst: the saved password went alone to "Password:" when only the text above asked for a token code too; after a code for a server on the way, what waited for it stood still if the sign-in at the next one was given up; an empty packet of a server let a request hang for ever; a server that rings a phone without a word had 15 seconds and not three minutes.
- **Done:** all are corrected. A sign-in that is cancelled before the engine has named it ends too, on the page and at the terminal. A server on the way to one with a code has as much time for a sign of life as that one. A sign-in over a connection that is still there asks for a sign of life first. A yes on a phone that has rung by itself lets everything go on. The page shows the address of the server that asks. Two texts said more than the program knew.
- **Result:** all tests of `internal/{rcl,rcl/way,api,queue,policy,engine}`, of the commands and of the screens (2,038) pass on Linux, and those of the whole program about a code for everything and a volume. Not run: the test in a browser, macOS and Windows (only compiled).
- **Open:** at the very first contact, with nobody there, a server that rings a phone without a word looks like a dead one, and each retry can ring again. With an SSH agent, each backend that is opened leaves a connection to the agent behind, as in rclone. No real server with PAM or Duo was tried.
- **Files:** `internal/rcl/way/{way,auth,person,question,inside}.go`, `internal/rcl/{jump,signins,errors}.go`, `internal/engine/core.go`, `cmd/filebridge/code.go`, `ui/src/components/CodeDialog.tsx`, `docs/design/engine.md`

## 2026-12-31 14:20 — What a program reads while another one appends
- **Found:** `TestReadAfterAWrite` failed once on GitHub: one read was not the beginning of the file. The test says now what was wrong: 14 zeros in place of the last two lines ("42712 bytes, and byte 42698 is another one", the size at that moment was 42712). A program that follows a log would have lost these lines, and nobody would have told it.
- **Why:** the last page that Linux has of a file is full of zeros behind the end. `filemap_read` (`mm/filemap.c`) takes the page and then the size. `fuse_change_attributes_i` (`fs/fuse/inode.c`) takes a new size first and forgets the page afterwards, so a second program that only looks at the file is enough. After an append past the cache (`fuse_direct_write_iter`) it is the other way round, and then a read has to be held up between its two steps. That is what the test had met. Our answers were right.
- **How often:** with the test alone, one of 1.4 million reads on GitHub (one of 394 rounds). With somebody who looks at the file all the time, up to 8 of 100 reads that bring something new, and every run of the test.
- **Done:** whoever opens a file to read it while it grows gets it without the cache of the kernel: none of 5 million such reads was wrong. What a program appends goes through the cache if no other volume can write there, which helps those who had the file open before: 4 of 1.1 million such reads were wrong in place of 1,900 of 765,000. With another volume, the answers about the size of such a file go out one after the other, with 2 ms for each: one of 24,000 in place of 2 of 100. The test has two programs now that look at the file, and fails every time without the change.
- **Costs:** 100,000 appended lines take one second as before, also beside a reader. Only those that read a growing file in pieces of 4 KiB notice something (about 25 µs for each). Other files are as fast as before.
- **Tried, and no good:** a write that waits for those who read (50 times slower), telling the kernel to forget the page, and answers that end at a page. The design says why.
- **Open:** zeros are still possible, but unlikely, for a program that had the file open before, for one that opens it to write too, through a mapping or `splice`, and with a kernel before 6.6. The front for a Mac cannot have this today, because a changed file is another file there. It can as soon as programs save there.
- **Also:** `TestVolumeWithALargeFile` failed in two of the runs on GitHub, and that had nothing to do with this: what it compares with was wrong, the plain disk. `tail` gives the pages of a file away without a copy. If the next program cuts the file before the test has taken them, the last bytes are zeros, on every disk and also without filebridge. The shell takes all of what `tail` says first now. And the test says which line is another one, what a program had asked for, and which bytes it has read. `TestNameOfAVolumeIsNoOption` looked at the table of mounts twice, and failed if another test had mounted or unmounted something in between.
- **Result:** all tests about volumes, 24 times on GitHub on twelve computers, in a namespace and outside of one: only that last test failed, once, before its correction.
- **Files:** `internal/volume/fusefront/{write,node}_linux.go`, `internal/volume/{volume,writable}.go` (`Node.IsHere`), `docs/design/volumes.md` (section 11, "Reading what grows")

## 2026-12-31 11:22 — Saving in a folder on a Mac
- **Done:** programs can save, rename and delete in a folder on a Mac, with the rules of Linux. The client for NFS says nothing of an open and a close, so the front asks the kernel which program has a file open. A second process, `filebridge engine guard`, answers with an error when the engine has crashed.
- **Learned on a real Mac and in the source of the client.** Six things decide the design:
  - A `COMMIT` is no close: the client also sends one by itself, after five seconds. So a version is whole when no program has the file open for writing any more.
  - The client tells nobody about an error of `COMMIT`, so every write waits for the disk of this computer.
  - "Not there" is a success for the client after a rename, so a rename never says that.
  - It tells the error of a write once, often only at the close. Setting the time of a file uses it up. `echo` in a shell, `vim`, `sed -i`, `rsync` of macOS and `mv` from another disk overlook some.
  - An unmount with force throws away what the client has, and a close after that says that all is well. So programs have two seconds before it, and whoever begins something new waits.
  - A crash of the engine is such an unmount too, after eight or nine seconds. Without the second process, a program that closed three files then heard one error, and that two were fine (run 52915495299).
- **Lost while engines were killed and ended all the time, found and corrected,** each with a test that fails without it:
  - A program closed its files after the dead mount had gone. That is what the second process is for.
  - A program emptied a file, and what it wrote came later than 0.3 seconds, or the engine ended just then: an empty file took the place of the good one.
  - A program had just asked to open a file when the engine ended, so nobody saw it, and the unmount with force came while it wrote.
  - The client gave up a write that had no answer for forty seconds, and its program heard an error. The file went to the server all the same, with zeros in place of what was missing.
  - Somebody else saw that the mount had gone before the one who had unmounted it, and a whole file counted as half.
- **Also corrected:** `mv` from another disk deleted its original on a full disk, so a new file is refused there at once. `ls` left out names without a word when the whole folder had just gone at the server.
- **Result on the real Mac** (runs 52925414676 and 52928264124): 15,914 saves while engines were killed and ended, none lost without an error, and six that `mv` and `vim` overlooked. The tests with folders are in two halves, of 13 to 14 and of 10 to 18 minutes. The first one has passed whole twice (runs 52923234248 and 52925414676). **The second one has not passed whole yet:** in each of three runs, two to four of its 43 tests failed, and only one of them twice (`TestVolumeIsLikeADisk`). The reasons are corrected, the last ones without another run there, except two: on a slow Mac a program can hear "Host is down", and see section 12, "What is open on macOS", point 11.
- **Without a Mac:** a client that writes as the source says, over a real connection that breaks: nothing was lost in any of the random scenarios.
- **Open:** if both processes are killed at the same moment, it is as without the second one. `mv` and `vim` lose what they save in the moments of a crash, because they overlook the error. Attributes such as tags stay on the Mac. A part of a large file cannot be changed if it takes more than 44 seconds to fetch all of it. If others unmount the folder with force, what the client has not sent is gone.
- **Files:** `internal/volume/nfsfront/{write,pen,guard,programs_darwin,mounted}.go`, `internal/volume/{writing,pairs,unsent,service}.go`, `internal/acceptance/{volumeguard,volumewriting,volumeprograms_darwin,volumeoutages}_test.go`, `scripts/test.sh`, `docs/design/volumes.md` (section 12), `README.md`, `docs/coverage.md`

## 2026-12-31 13:25 — Saving on a Mac, read by somebody who wants to break it
- **Done:** nine ways to lose, cut or mix a file corrected: the guard left before a program had heard its error; a slow look gave the old size, so a program read a part; a write that was given up let the rest into the good version; a disk or an engine that stands still, and a program of root, ended with a part at the server; a late disk error was told nobody; names were missing in a folder that had just gone.
- **Result:** 19,834 saves with killed engines on a real Mac, 0 lost without an error, 4 overlooked by `mv`. `mounts-1-of-2` passed twice. `mounts-2-of-2` passed whole once; its other copy showed the fault of the guard, whose correction has only run on Linux.
- **Files:** `internal/volume/nfsfront`, `internal/volume/overlay.go`, `docs/design/volumes.md` (section 12)
- **Next / open issue:** see the entry of 2026-12-31 18:39.

## 2026-12-31 18:39 — Saving on a Mac: engines that stand still, and empty folders
- **Done:** a folder that loses its list goes on for whoever is in it, and only new programs hear "Permission denied"; the last list never speaks for a version that is over; who uses a folder comes from the kernel and not from `lsof`; the guard takes over from an engine that stands still while programs save, holds nobody up when it hangs, and knows its version. An engine that goes on after that changes nothing any more.
- **Found on the way and corrected,** each with a test that needs no Mac: an engine that went on emptied a file that had just been saved (6 of 4,248 saves); the guard gave the error of a write to whoever asked for the attributes (two of three closes fine, 14 of 14 times; later 1 of 6,683 saves); after one write that was too late, every line of a log was an error; a file that was made while the folder went stayed open in the list for ever; the half of a program that was killed at once took the place of the good file when its end was told late.
- **Result:** on a real Mac (run 52985840038) `mounts-1-of-2` passed twice in a row, and 4,661 saves with killed, ended and stopped engines lost nothing. `mounts-2-of-2` passed twice in a row in the two rounds before (52966780275, 52977828887) and once in this one. Its other copy failed in two tests: one did not wait for the names of conflicts, and is corrected but has not run on a Mac since; in the other one, the folder was "busy" for a moment when the test deleted it.
- **Files:** `internal/volume/nfsfront` (`keeper.go`, `guard.go`, `list.go`), `docs/design/volumes.md` (section 12), `README.md`
- **Next / open issue:** why the folder can still be busy right after the end of an engine (once in about twelve runs). Both processes killed or stopped at the same moment, see section 12.

## 2026-12-31 20:40 — Saving on a Mac, read line by line
- **Found:** an empty file, one full of zeros or a half could take the place of a good one: after a program was killed or had heard an error while its file was being emptied (the client then puts the old size back), after a time that was refused, when the guard was faster than an unmount, and when the end of a killed program was told late or during a look. The same rename or `chmod` within 20 seconds after one that was given up did nothing and said that all was well. `COMMIT` said yes before the disk had a version that was just becoming whole. A rename over an open file could delete the good one while it waited. After one "Resource busy", later versions of somebody else were replaced without a word.
- **Done:** a file is whole only if nobody has given up a call for it, no write was refused, and no program that has perhaps written it was killed or lost. What a step has done is an answer only until something else happens at that name. A warning counts for one version. The guard is replaced if nothing reaches it. The made-up client puts the size back and ends programs as macOS does.
- **Result:** nearly every correction has a test that fails without it. Not shown by a run: that a program is remembered for longer than a minute, that a deletion or a rename is not tried again after the guard has taken over, and that a program which has become one of root has not ended. On a real Mac, the old code left 13 zeros in place of a good file (run 52996895290), and the new one keeps it, 3 of 3 times (run 53006512214). 1,776 saves with killed, ended and stopped engines, none lost without an error, one overlooked (run 53002369599). In the second half of `mounts`, 48 tests passed and one for reading failed (run 53006512214).
- **Files:** `internal/volume/nfsfront` (`pen.go`, `write.go`, `handler.go`, `keeper.go`, `mounted.go`, `programs_darwin.go`), `docs/design/volumes.md` (section 12), `README.md`, `scripts/test.sh`
- **Next / open issue:** a program that is killed before anybody has seen it here can still leave a half: within 50 ms, or five seconds if it changes a file without emptying it.

## 2026-12-31 22:18 — Saving on a Mac: times, slow mounts, and programs that end
- **Found:** A saved file had another time for a moment when the server got it, so editors said that somebody else had changed it, and vim in a script saved nothing. A mount that took longer than 12 seconds stayed off. An unmount gave up after one slow look at the programs. A place had only 3 seconds to answer. A whole file could be `interrupted` if its program ended slowly, or before anybody could ask how it ends. The disk here had no limit for what waits to be sent.
- **Done:** What programs have saved keeps its time. A mount and an unmount have 25 seconds, and a mount that takes longer comes back by itself. An unmount tries again after each look. A place has 21 seconds on a Mac. The front waits while a program closes its files. The room that is left on the disk is known. Tests with `tar`, another disk and many programs at once go by what a slow Mac does.
- **Result:** On a real Mac, 2 of 5 documents looked changed before and none after. With everything together, the first half of the tests with folders passed whole, and the second one in 2 of 3 runs (run 53020295998).
- **Files:** `internal/volume/{core,overlay,writer,place,mount,service}.go`, `internal/volume/nfsfront/{attr,front,mounted,pen,programs_darwin,programs_other}.go`, `internal/spool/free_darwin.go`, their tests, `docs/design/volumes.md`
- **Next / open issue:** Once, three closes 5.3 seconds after a crash said that all was well, and nothing was there. Once, `rm` right after a rename of its folder over WebDAV said "Stale NFS file handle". Why a Mac sometimes mounts nothing for more than ten seconds is not known.

## 2026-12-31 23:28 — Saving on a Mac: an error that the system took
- **Found:** `launchd` lets all disks write what they have every half minute, and takes the errors of files without telling anybody. After a crash of the engine, a program could close its file and hear that all is well, although nothing of it was there.
- **Done:** the second process refuses a write only after 0.3 seconds, when that has gone on. The test over WebDAV tries once more to delete a file whose handle is stale.
- **Result:** on real Macs, 2 of 3,000 closes after a crash were lost without a word before, and none of 3,000 after (53024185428, 53027856512). The second half of the tests with folders passed whole twice.
- **Files:** `internal/volume/nfsfront/guard.go`, `internal/acceptance/volumewriting_test.go`, `docs/design/volumes.md`
- **Next / open issue:** on a full disk, a program can still miss its error in that moment (34 of 2,400). Why a handle was stale once, right after a rename of its folder over WebDAV, is not known.

## 2027-01-01 17:04 — A saved file on a Mac no longer stays "open" because of another server
- **Done:** Each question to the kernel about a program has a limit (1 s, 3 s for all of them), with one pending question of a kind about each; the pause between two looks is 5 s at most. Programs that wait for a silent server no longer keep an unmount from naming the one in the way.
- **Result:** If a program with a file at a silent server starts another one while somebody asks about it, macOS says nothing about it until that server answers (run 53142337380). Saving beside that: 49.0 s before, 1.04 s now; the unmount: 10.03 s without a name before, 5.0 s with it now (run 53143931241). That this was the cause of the two open files in run 53057203817 follows from its times and was not seen again.
- **Files:** `internal/volume/nfsfront/{looks,pen,programs_darwin,mount_darwin}.go`, `docs/design/volumes.md` section 12, `scripts/test.sh`
- **Next / open issue:** `TestVolumeWithACode` failed once on a fast Mac (run 53143931241), probably because a list still counted.

## 2026-12-31 18:45 — The first hour of somebody who has just installed filebridge
- **Done:** Used the whole program as a person with a NAS and a laptop: screens, commands, mounted folder, encrypted folder, plug pulled, engine killed. Corrected what was small: the first step at the first start, plain words for errors of servers and for the fields of a server, a double click that shows a file, addresses in the path field, sentences that were not true, beginner's words in the commands, a tested script for a nightly backup in the README.
- **Result:** Nothing was lost in any step. One fault corrected: the search for the password of an encrypted folder kept a core busy for 30 seconds after it had found it. One open: an engine that cron starts on a desktop has no way to the keyring and stays without connections.
- **Files:** `internal/rcl/{search,plainly}.go`, `ui/src/screens/{files,connections}`, `cmd/filebridge`, `README.md`
- **Next / open issue:** `cp` waits without end if the server is away (an option to give up), the screens open at the first connection and not where the person was, a new port after each start of the engine.

## 2026-12-31 21:15 — Saving on the drive of a server on Windows
- **Done:** programs save, rename and delete on a drive with `--write`, by the rules of Linux. A version is whole when Windows has let go of the file, a killed program is known by its exit code, and a deletion happens while its program can still hear an error. What is saved in the place of a private file stays private.
- **Found on the way and corrected:** the spool had never been used on Windows (sent files could not be deleted, no room stayed free, a full disk was not recognized, a spool behind a link ended the start), and every program counted as still running. A new file went to the server empty if its program was killed before its first write.
- **Result:** on a real Windows, `drives-saving` passed whole twice (53009308289, 53012125203). 527 saves with killed and ended engines and 861 from two computers, none lost. In `drives`, two new tests failed at first. They are corrected and their package passed whole (53014336431), but the part has not run again as a whole.
- **Files:** `internal/volume/winfspfront/{programs,write}.go`, `internal/spool/disk_windows.go`, `internal/acceptance/{drivesaving,driveprograms}_windows_test.go`, `scripts/test.sh`, `docs/design/volumes.md` (section 13)
- **Next / open issue:** the Explorer by hand, Notepad, Word, Windows 10 and 11. On a Mac, the spool does not keep 1 GiB free (`internal/spool/disk_other.go`).

## 2026-12-31 23:10 — Saving on Windows, read line by line
- **Found:** half a file or one full of zeros could take the place of a good one: after a program was ended with 0 (Python in a virtual environment, what Node.js starts, every job that goes away), when the drive went while a program still had its closed file in its memory, and when a program was killed whose file was also in the memory of a reader. A temporary file stayed at the server if its name was taken, or was sent if the drive went. A deletion that ended with an error had happened. A private file could come back open to others. A flush of the drive said yes and did nothing. A file that a scanner had open counted in the spool until the next start. A test of the core never ended if the clock of Windows had not moved.
- **Done:** the front looks whether a program has ended itself, asks Windows for the memory of a file before it counts as whole, and keeps it as interrupted if that does not come. A deletion waits for the close of others. The spool tries again what could not go.
- **Result:** each correction has a test that fails without it, or was shown with the old code on a real Windows (53016834000). Both parts passed whole with the new code (53026770307): 224 saves with killed engines and 360 from two computers, none lost. 19 kinds of programs that end with 0 are all taken for done. The corrected test of the core has only run on Linux since.
- **Files:** `internal/volume/winfspfront`, `internal/spool/folder.go`, `internal/volume/write_away_test.go`, `docs/design/volumes.md` (section 13), `README.md`, `scripts/test.sh`
- **Next / open issue:** if two programs change one file in their memory and one is killed, what the other one closes counts as whole. Not tried: a state folder on a disk that Windows cannot name (RAM disks).

## 2026-12-31 20:20 — Seven things that a new user stumbles over
- **Done:** `--give-up-after 4h` for every command that waits for a transfer (paused, exit code 5). Commands from cron find the engine of the desktop, and an engine from before the sign-in gets its key as soon as somebody signs in. The list of a folder fills while a copy runs. A connection says "Works", "Does not answer now" or "Not used yet" from its last use. A new window begins in the folders of the last one, also after a crash. A new name with "keep both" is a note and no warning. Sizes have 1000 bytes in a kB everywhere.
- **Found on the way:** the script for a nightly backup in the README could not work on a desktop, because cron looked for the engine in another folder. And a paused copy with `--update` blocks the next one at the same place, so the script cancels it now.
- **Decided:** the last folders are kept by the engine (`shown.json`), because its port changes with each start and the browser then forgets everything. The room for what waits is 10 GB, with 1 GB left free (before: GiB). `find --larger 10M` still counts with 1024.
- **Result:** the tests of the screens (2,059), of the commands and of `internal/{engine,rcl,api,policy,volume,spool,drops,imports,vault,store}` pass. The README script was run with a server that was off, slow, and gone in the middle of a file.
- **Files:** `cmd/filebridge/wait.go`, `internal/usersession`, `internal/units`, `internal/engine/{contacts,shown}.go`, `internal/queue/plan.go`, `ui/src/screens/files/usePane.ts`, `ui/src/screens/connections/lastUse.ts`, `README.md`, `docs/design/engine.md`
- **Next / open issue:** `TestVolumeReplacesNothingThatPeopleHaveBrought` failed once in `internal/queue` and not again in 60 runs of that case; the cause is not known. macOS and Windows were only compiled.

## 2026-12-31 04:13 — The ground for comparing and syncing two folders
- **Done:** the design and the rules stand on the newest state. The tables (migration 16), types, routes, parts in the queue and three new questions to the servers are there, translated through all layers. What nobody has filled yet says so, and nobody can reach any of it (`hasJobs`).
- **Corrected in the rules:** a file of somebody else in an encrypted folder counted as one of ours, and a mirror would have deleted it. Nobody is offered to replace a folder in which something cannot go. Two empty files are the same.
- **Decided:** renames also in the modes that delete nothing; a file against a folder in `copy` needs somebody; a part is known by `transfers.origin`; two rounds of work, for five and for three people.
- **Result:** queue 937, engine 240 and 1,988 tests of the screens pass, and 300,000 new worlds of the model.
- **Files:** `docs/design/sync.md`, `internal/{compare,jobs,queue,engine,api,state,wire}`, `ui/src/engine/types.ts`

## 2026-12-31 18:58 — Comparing two folders: the rules, the servers and the parts, read line by line
- **Found:** six faults. On Linux, a stick or a share that ignores case, and an SFTP server that does, counted as one that tells `Docs` and `docs` apart: after a new name in another case, the second run put the whole folder at the target into the trash. A cancelled run whose target never came back stood at "working" for ever. A deletion that happened late was "done" although nobody could look at what had gone. Also a walk without an end over a damaged table, and two sentences that were not true for a bucket.
- **Done:** the folder itself is asked whether it ignores case. Ten minutes after a pause or a cancellation, the rest of an unfinished copy does not hold the run any more, and its notes say where that is. The table of the folders refuses a circle. Each correction has a test.
- **Result:** the packages `compare`, `state`, `policy`, `rcl` and `rcl/transfer` pass, and so do `queue` and `jobs`, whose last changes were run again only with their own tests. The tests of jobs in `engine` and four acceptance tests of jobs pass.
- **Files:** `internal/rcl/cases*.go`, `internal/rcl/transfer/facts.go`, `internal/queue/{part,plan,relocate}.go`, `internal/jobs/work.go`, `internal/state/schema.go`, `docs/design/sync.md`
- **Next / open issue:** a WebDAV server that ignores case is not asked. A cancelled run still waits for a rename without an answer, also if the server never comes back. The check that two sides are not one folder does not know such disks yet.

## 2026-12-31 05:50 — Comparing two folders, round one: five parts side by side
- **The look and the memory:** `look`, `remember` and `forgetLeft`. A look goes on wherever the engine has ended. It reads no folder through a link that leads back or by another way to the other side, follows disks that mount on access, and writes no line for a place on another disk. One million files in 20,000 folders: 5 to 13 s for the first look, at most 103 MiB (fakes, no network).
- **The parts in the queue:** `AddPart`, `TakePart`, `Reach` and the checks before and after something goes. A part goes exactly to the places of the plan. Whatever is not as planned fails once with `changed`, and nothing of a part goes on before `Use`. A random model found three faults on the way: a file saved while the run was looking went to the trash, a file in an object store was compared only by its size, and a deletion that the server did late said `done` although it had taken a newer version.
- **The servers:** `Facts`, `Disks` and `Detail`. Lists have stamps and hashes without one request more, `Receipt.Shown` says what the next list will show, and long lists say how far they are. A redirect to a sign-in page counted as "gone" at first; a test found it.
- **The service:** the loop that takes a run through its stages, all requests about jobs and runs, and the check of a new job. A run goes on after the engine has ended at any moment, waits for its turn beside a job that changes the same folder, and begins only with the plan that somebody has seen and with an answer to each brake.
- **The plan:** groups, steps, renames, links, folders that go as a whole, numbers and brakes, reading two files, and cleaning up after old runs. A choice settles the same rows again in its transaction. A million rows: 50 s to settle, 2.2 s for one choice.
- **Result:** the tests of each part pass, each with its own random model, and rules broken on purpose are noticed.
- **Open:** online services have no `Detail`, so mirrors from there never delete. What only runs on macOS and Windows, Apache and the real FTP servers have to be shown by the CI.
- **Files:** `internal/jobs/`, `internal/queue/part.go` and what it calls, `internal/rcl/{disks*,stamps,news,detail}.go`, `internal/rcl/transfer/{facts,disks,detail,upload}.go`

## 2026-12-31 07:58 — Comparing two folders: the five parts together
- **Done:** all parts are on one branch. `TestMeet` plays with everything that is real, and with a small stand-in for the work, which comes in round two: random edits at both sides, also during a run, lists that fail or hide names, a clock that is off, a crash before any transaction, pauses, and people who choose. The sides are folders of this computer, SFTP, WebDAV and an S3 server of the tests.
- **Found and corrected,** each with a test:
  - A brake that held deletions let the files go on that need the place of a held one, so each of them failed.
  - "Leave it" for a file against a folder, in the mode `copy`, ended with an internal error. A group that was left out did not come back with its folder.
  - Beside an object store, the plan did not say that the target has a folder of its own, and a folder with an empty one in it could never make room for a file.
  - A copy whose folder had become a file was tried for 35 s and then failed with a wrong reason.
  - A choice in a plan of a million rows took more than a minute, because SQLite went through all folders each time.
  - What a list lacks was told to nobody. A run without a person stopped each night because of a brake that was only left from an earlier run.
  - A file with a new name never reached a server that cannot rename it. On a server that does a rename as a copy, each run would have copied everything again.
  - A volume below a folder counted as another disk.
- **New in the answers:** how many names each pattern has left out, how many files of a system go along with a folder, and for how long a slow folder has been read.
- **Result:** 900 worlds pass in the final state and 600 right before the last tidying, after about 9,000 on the way. No content was lost in any of them. All tests of `compare` (28), `jobs` (108), `queue` (976), `rcl` (416), `rcl/transfer` (967) and `engine` (240) pass. With the stand-in in the place of the work, questions 1 to 8 of the join pass too. `TestProgramDeletesAChangeInTurn`, `TestNothingReadableGetsIntoAnEncryptedFolder` and `TestSendInTheWay` in `internal/queue` fail now and then on a busy computer. They did so before round one as well.
- **Open:** the work itself, the engine, the commands and the screens (round two). `TestMeet` has not run on macOS and Windows yet.
- **Files:** `internal/jobs/{paths,rows,meet_*}.go`, `internal/queue/part.go`, `internal/compare/patterns.go`, `internal/wire/jobs.go`, `docs/design/sync.md`

## 2026-12-31 09:31 — Comparing two folders, read by two hostile readers
- **Found in the plan and corrected:** eleven faults. The worst: if somebody worked in the original while both folders were read, a second connection to it was not recognised any more, and a mirror could plan to delete its own original. "Keep them for now" did not hold a folder whose name is not UTF-8, and nobody could hold more than about 1,000 emptied folders. A held brake was forgotten after one night in which the folders could not be read. In the mode `copy`, files were renamed out of a folder behind a link.
- **Found in the parts and the servers, and corrected:** seven faults. A part changed files behind a link that had come after the plan. After an outage, a long list or a large file that a run reads kept the server shut for everybody else. A store with empty pages, and a folder of this computer without an end, were read for ever. A link that leads nowhere was renamed and counted as the file.
- **Also:** a choice among many files with one size and time took minutes, a renamed large folder was settled slowly, and to open a folder in a large plan took half a minute.
- **Result:** no way to lose a content was found; where links came closest, the old files were in a trash in the wrong folder. The tests of jobs, queue, rcl, rcl/transfer and engine pass, and 250 worlds of `TestMeet`.
- **Open:** whether the row of a folder that stays is shown depends on how often the plan was settled. Where a server does not say what is a link (WebDAV, some FTP), a new link on the way is an accepted risk.
- **Files:** `internal/jobs/{look,requests,settle*}.go`, `internal/queue/{part,move,replace,service}.go`, `internal/rcl/{lost,news}.go`, `docs/design/sync.md`

## 2026-12-31 11:00 — Comparing two folders: the work itself
- **Done:** the work of a run (`work.go`) and the look right before and after each step (`checks.go`). The stand-in of the tests is gone. The design is corrected where the work does it otherwise.
- **Result:** questions 1 to 8 pass and always run now. About 1,800 random worlds pass with the real work, 300 of them on the final code. All tests of `internal/jobs` (141) and `internal/engine` (246) pass. With 19 rules broken one at a time, a test failed for each but one: that condition was not needed. A list made while the disk of the original was away was believed for a minute after the disk was back; corrected, with a test.
- **Files:** `internal/jobs/{work,checks}.go`, `internal/engine/jobs_work_test.go`
- **Next / open issue:** if a disk below the root of the target goes away during the copies, nobody notices it until the next run.

## 2026-12-31 19:18 — Comparing folders: the look, the plan and the requests read line by line
- **Found:** 22 faults. The two worst made the next start begin with an empty database: opening the report of an earlier run with a renamed file, and a choice in a page that is closed too early. A held brake let go in a night in which a disk was away, a list proved nothing or a server did not answer, and the next run deleted all of it without a question. Two sides on a disk without case could be one folder inside of the other. A run said "done" although a server had not said whether a folder is a link, and "needs you" although somebody had answered. A plan had steps that its target can never do. A script threw away a plan in which somebody had made choices.
- **Done:** All corrected, with tests. A run with `--yes` leaves a plan with choices alone for a day, and says how to begin or to end it. Of each job the newest 500 runs stay, those of the last 30 days, and the older ones that somebody or the next plan still asks for; the list says if others were there.
- **Result:** All tests of `internal/jobs`, `internal/state`, `internal/api`, `internal/policy` and the commands pass, and those of the engine and the screens about jobs. The built program compares folders between all kinds of servers, and goes on with the runs of the version before. Not tried: a real store that cannot replace, and a real Samba 4.17 to 4.19.
- **Files:** `internal/jobs`, `internal/state/schema.go`, `internal/wire/jobs.go`, `cmd/filebridge/{compare,runs}.go`, `ui/src/screens/jobs/{RunsDialog.tsx,words.ts}`, `docs/design/sync.md`, `README.md`
- **Next / open issue:** A cancelled run whose server never comes back has no end yet (`docs/design/sync.md`, "What is open").

## 2026-12-31 10:12 — Comparing two folders, round two: the engine and the commands
- **Done:** the engine says which folders no job can have and what no run reads, in whatever way the path is written, keeps the connection of a job from being deleted or led elsewhere, and shows the parts of a run without letting anybody touch them. New commands `compare`, `run`, `jobs` and `runs`, and `trash --run`.
- **Two dangerous faults corrected:** a mirror would have emptied an encrypted folder in its target file by file, and a target that is itself a link into the original was not refused.
- **Result:** engine 261, `cmd/filebridge` 357, jobs 116, api 72 and connection 116 tests pass. Question 9 passes with a stand-in for the work.
- **Files:** `internal/engine/jobs.go`, `internal/connection/`, `internal/api/routes.go`, `internal/jobs/{check,settle_ask,sides}.go`, `cmd/filebridge/{compare,jobs,runs}.go`

## 2026-12-31 10:28 — Comparing two folders: the screens and their fake engine
- **Done:** "Compare…" in Files, the page Jobs with the look, the plan, its questions and groups, the work and the report, the dialog of a job, and what a connection says that still has jobs. The fake engine compares two folders by the rules of the real one. The store no longer forgets a call for new lists that comes right after the last answer.
- **Result:** 2,063 tests of the screens and the types and linter pass; all 137 browser tests passed before the last small corrections, and those of jobs again after them. Also driven with the program itself: deletions, putting back, a pause, an end in the middle, and a server that refuses the password.
- **Files:** `ui/src/screens/jobs/`, `ui/src/fake/{jobs,compare,patterns}.ts`, `ui/src/engine/`, `ui/e2e/fake.jobs.spec.ts`
- **Next / open issue:** no route lists what somebody has left as it is; the totals of a run count what a brake holds.

## 2026-12-31 13:50 — Comparing two folders: all of it together, with the built program
- **Done:** the three parts of round two are one branch, and people can reach it: `hasJobs` is gone. `internal/acceptance/jobs_test.go` compares folders between this computer, OpenSSH, Samba, vsftpd, Apache, an object store and an encrypted folder, with random trees and edits, kills, pauses, cancels, networks that are cut or stand still, and disks that are pulled out; the same once in the browser and once with the commands. A part of its own in the CI. README, coverage list and engine design say what works now.
- **Found and corrected,** each with a test:
  - A file with an accent in its name never got its new version from an FTP server into an object store.
  - An old name stayed at the target, and nobody said why, although somebody had found out by reading that the new one was there already.
  - When the disk of the original went during the copies, each file that was left failed by itself. The run looks at its disks before each part now, and waits.
  - One broken connection of an FTP server ended a whole run, or left a folder out of it. A run asks once more now.
  - An encrypted folder that somebody sets up in the target after the plan is left alone.
  - A plan says the mode with which it was made, also if the job has another one by now. A wrong pattern is named without an error code in front of it.
- **Result:** all tests of `internal/{jobs,queue,engine,connection,api,client}` and `cmd/filebridge`, the 2,061 of the screens and all browser tests with the fake engine pass. Every pair of the seven kinds passes with kills, pauses and trouble, twice each; 250 worlds of `TestMeet` and 1,500 random plans pass. 10,000 small files over SFTP: 13 s, and 0.1 s for a look that finds nothing.
- **Next / open issue:** vsftpd ends some uploads of a megabyte over TLS with 426 in every try, also those of a plain copy; nobody knows why yet. Nothing of this has run on macOS and Windows. Then slice 2, both directions.
- **Files:** `internal/acceptance/jobs*_test.go`, `internal/jobs/{checks,work,settle_fold,requests}.go`, `internal/queue/part.go`, `internal/engine/jobs.go`, `scripts/test.sh`, `.github/workflows/ci.yml`, `docs/`, `README.md`

## 2026-12-31 14:35 — Comparing two folders, read by somebody who believes no sentence of it
- **Done:** twelve findings about what the plan, the waiting run and the report say, eleven corrected here. The worst: in the mode that everybody begins with, a full backup had "0 files", and 400 folders counted as 400 files; a comparison that never came to its end said "There is no difference"; "Put back the 2 deleted files" put old versions into a bucket beside the new files; the arrow keys gave the third answer to a question at once.
- **Also:** the most common mistake, one folder too high, is noticed in both modes. Files that nobody can tell apart are named before they are replaced. A run says which server it waits for.
- **Result:** the tests of jobs, API, commands and queue about this pass, all pairs of servers with two worlds each, and 2,066 tests of the screens. Nothing was deleted or replaced that the plan had not named, and no secret was shown.
- **Files:** `cmd/filebridge/{compare,runs}.go`, `internal/jobs/{settle,settle_brakes,service,work}.go`, `internal/queue/versions.go`, `ui/src/screens/jobs/`, `docs/design/sync.md`

## 2026-12-31 14:37 — Comparing two folders, read by somebody who wants to lose a file
- **Done:** a mirror no longer empties its own original through a second connection, also beside servers that show no times or hide names; if the target is a folder in the original, the run is stopped. A deletion asks for both Unicode forms of the last name alone. The one real loss was older than this work, in a bucket, and has an entry of its own.
- **Tried:** 16 worlds with a second program and kills over this computer, OpenSSH, Samba and Apache, 15 more with names that are one for one server and two for another, 28 with a database that was put back, four jobs at once, mounted folders at either side, exchanged disks, full disks, and a trash that nobody can write.
- **Open:** if another disk is mounted at the place of the target during the copies, unfinished copies stay on the first one. Not tried: a jump of the clock of this computer, a kill at each single step, an encrypted folder while a second program works in it.
- **Files:** `internal/jobs/{look,checks}.go`, `docs/design/sync.md`

## 2026-12-31 15:40 — Comparing two folders, on top of all other work
- **Done:** the ten commits stand behind certificates, one-time codes, limits for the speed, drives, renames over a file and the preview, and were tried with each of these.
- **Found and corrected,** each with a test:
  - A server that wants a code: `run` and `runs start` in a script waited for ever without a word, and the job did not say that it needs somebody. Now the command ends with what to do, the page has *Sign in*, and the run goes on after that.
  - While a part is at work, a run between two servers says for which one it waits.
  - `transfers limit` could give a limit to one part of a run, which was over with that part. It is refused, with the reason.
  - On Windows, a file whose folder had become a file since the plan failed with the words of the disk and not with "changed since the comparison". The same for its folder at the target.
  - A run into a bucket was stopped with "seems to be the folder" of the original, although only the name of one folder was the same, if the target did not let anybody read that. The folder is left alone now. Found by 1 of 400 random worlds.
  - A time after the year 9999 beside an object in S3 made that file the newer one. It counts as unknown, as everywhere.
- **CI:** the random worlds of `internal/jobs` kept the part `others` beyond its 30 minutes on Linux. They have a part of their own, `compare`, and the longest tests of the parts of a run are shared out by their time. On macOS, `rcl-rest` runs beside programs now, and without the race detector, because `others` was too long there too.
- **Decided:** `jobs rm` refuses a job whose run was paused in the middle of its work, as the page does. If the disk of this computer is full, requests and runs say so in the words of the queue.
- **Windows and macOS:** the feature ran there for the first time. But for the folder that had become a file, only tests were wrong: how a command is quoted, a disk that ignores case, and a folder that the tests with Apache have already. That was repeated here on such a disk in memory (`tmpfs` with `casefold`), with 60 worlds and all tests of jobs.
- **Held:** certificates of either side, also one that changes during the work; the limits for all transfers; a program that renames a file over one that a run wants to replace or to delete; lists with something that no entry names.
- **Result:** the whole packages `compare`, `jobs`, `queue`, `engine`, `rcl`, `rcl/transfer`, `api`, `connection`, `client` and the commands pass on Linux, all acceptance tests of jobs, 2,109 tests of the screens, the browser tests of jobs, and 600 new worlds of `TestMeet`. The CI ran on all three systems, and what failed there because of this work is corrected.
- **Open:** a real online service, a look at the page on a Mac and on Windows. Then slice 2, both directions, and slice 3, the schedule.
- **Files:** `internal/jobs/{look,service,requests,work}.go`, `internal/queue/{copy,schedule,service}.go`, `internal/engine/jobs.go`, `internal/rcl/transfer/detail.go`, `cmd/filebridge/compare.go`, `ui/src/screens/jobs/`, `internal/acceptance/jobs_waits_test.go`

## 2026-12-31 18:54 — Comparing folders: the engine, the commands and the page, read line by line
- **Found:** An answer such as "Leave it" was lost if nothing else was left to do in a plan, and the next run of a script deleted the file. A file that is missing at an object store after a failed copy, a pause or an early end was not named. "Nothing was different" was said although something was, and the notes of a run were not in its report. Questions held from an earlier run said things that are not true any more. A part of a run that was in the way was named by an id that no list has. Open panes and the trash kept old lists after a run.
- **Done:** A plan without work has an end ("End without changes"), and `runs choose` names the command for it. The page and the commands name what is missing at the target and how to put it back. The texts say only what is known. Errors name the run and not its part. Paths can be typed in both forms of a letter with an accent. A check in the acceptance tests that could never be true is one now.
- **Result:** All tests of the commands, the engine and the screens pass, and those that compare folders with the built program, also in a browser. Pairs with Apache and vsftpd, and macOS and Windows, are left to the CI.
- **Files:** `cmd/filebridge/{compare,runs}.go`, `internal/engine/{jobs,core}.go`, `ui/src/screens/{jobs,files,trash,unsent}`, `internal/acceptance/jobs_test.go`, `docs/design/sync.md`, `README.md`
- **Next / open issue:** "They are the same" still counts as something that needs somebody (`internal/jobs/service.go`). A run with `--yes` replaces a plan in which somebody is still choosing.

## 2026-12-31 20:10 — Comparing folders: a cancelled run whose server never comes back
- **Found:** A run that was cancelled while a server had not answered waited for ever, and neither its job nor the connection could go. A cancelled deletion in a bucket counted as done if its copies could not be taken back, although the originals were all there. A failed step offered to put something back from the trash of which nobody knew whether it was there. `compare --yes` changed the options of a comparison without a name before it was refused.
- **Done:** Somebody can end such a run without waiting, on the page ("End it without waiting") or with `runs cancel RUN --give-up` and `jobs rm NAME --give-up`. The question says which server is silent since when, and what can still happen there. Each such step has failed then, with where to look; an old version stays in the trash as unclear. Nothing that the server does later counts as ours. Nothing is given up by itself, and a script needs `--give-up --yes`. A script that is refused changes nothing. The title of a held question about replacements no longer says more than its text.
- **Result:** A server that goes away at every point of nine kinds of steps, answers that come after the end, an engine that ends in between, and the built program with a server that is stopped for good. The whole packages `queue`, `jobs`, `api`, `state` and the commands pass, the tests of the engine about jobs, and `npm run check` with 2,137 tests. Browser tests, macOS and Windows are left to the CI.
- **Files:** `internal/queue/{giveup,part,move,relocate}.go`, `internal/jobs/{requests,service,work}.go`, `internal/api/jobs.go`, `internal/state/schema.go`, `cmd/filebridge/{runs,jobs,compare}.go`, `ui/src/screens/jobs/`, `ui/src/fake/jobs.ts`, `docs/design/sync.md`
- **Next / open issue:** The note about an unfinished copy names a part of its file name, which is not right for a bucket: there the file is complete or not there at all.

## 2026-12-31 21:05 — Comparing folders, used by seven people
- **Done:** Went through Compare as seven people would, in the browser and at the terminal, and corrected what misled them. `run`, `compare` and `runs start` have `--give-up-after`; the next `--yes` goes on with what one night has left paused.
- **Result:** An empty NAS folder was the original by itself and the end said "Done"; now the original is the folder here, and an empty one is named (exit code 4). Buttons and reports say what is replaced and where files come back. Screen tests, commands, jobs and policy pass; the whole acceptance package has not run.
- **Files:** `ui/src/screens/jobs/`, `cmd/filebridge/{compare,runs,jobs,wait}.go`, `internal/wire/jobs.go` (`Run.pausing`), `docs/design/sync.md`, `README.md`
- **Next / open issue:** `needs_you` for an empty original in the engine; `trash restore --run`; files that are seconds old are missing in `look.equal`.

## 2026-12-31 23:36 — The night after a server that stood still
- **Done:** a run that goes on looks at once at what a server has not answered (`queue.TryAgain`), as a transfer does. `TestJobsEveryNight` goes by what has happened and not by the clock, and `TestJobsPausedAndCancelled` until something was paused. Two disk tests know the numbers of disks in memory.
- **Result:** the failures on Ubuntu and on a Mac were the test, which froze its network one night too late. The next night needs 0.9 s after a server that stood still, and not 31. The two minutes for a request that can still arrive stay.
- **Files:** `internal/queue/part.go`, `internal/jobs/requests.go`, `internal/acceptance/{jobs,jobs_waits}_test.go`, `internal/rcl/disks_linux_test.go`, `docs/design/sync.md`

## 2026-12-31 21:35 — Comparing folders: disks without a UUID, and what people asked for
- **Done:** A disk without a UUID is known by its own number, folder or address, or the run knows that nobody can tell it and asks. An empty original needs somebody, with one question. New: `trash restore --run`, Compare for the selected folder with "Make …", names in place of ids.
- **Result:** Before, a run without a person deleted three of five files in the copy, because another disk in memory had the same name; two disks each of three kinds stop now. Screens, commands, jobs and policy pass; macOS and Windows are only compiled.
- **Files:** `internal/rcl/disks*.go`, `internal/jobs/settle_brakes.go`, `internal/compare/brakes.go`, `cmd/filebridge/{trash,names,compare,jobs}.go`, `ui/src/screens/jobs/CompareDialog.tsx`, `docs/design/sync.md`
- **Next / open issue:** run the disk tests on a Mac and on Windows; real CIFS and NFS mounts; "Undo this run" in the next slice.

## 2026-12-31 21:52 — Security, the parts that came later
- **Done:** exports, the start at the sign-in and trusted keys write JSON for a terminal without control characters too. New tests: nothing leaves TLS after a redirect, and only this computer reaches the API. The design says what lies on this computer in plain text, and that other users of a Mac cannot look into a folder there.
- **Result:** both promises were kept; now a test would say if not.
- **Files:** `cmd/filebridge/{text,export,atsignin,trust}.go`, `internal/rcl`, `internal/engine`, `docs/design/{engine,volumes}.md`

## 2026-12-31 22:30 — Limits for what a server says
- **Done:** A list in XML ends with an error if there is more than 1 MiB about one name or more than 5 million entries, before it is read as a whole, also for the first question about the root of a WebDAV connection. rclone gets only the links of a web page. An S3 server says at most 8 MiB besides files and lists, and an FTP server 1 MiB before TLS begins, when we look at its certificate. The design says what has no limit yet, and that a server on this computer can show the files of the engine.
- **Result:** All 504 tests of `internal/rcl` pass; builds for Linux, macOS and Windows. Generated lists of 600,000 files in the form of Apache and Nextcloud come whole over WebDAV with about 1.7 GB; the web page of Apache needs 0.6 GB instead of 2.1.
- **Files:** `internal/rcl/{bounds,lost,transports,guard,parts,certificates}.go`, `docs/design/engine.md`
- **Next / open issue:** some answers are read as a whole by the libraries, and only they can change that.

## 2026-12-31 23:16 — What the first hours have changed, read line by line
- **Found:** a message about one argument too many repeated a password. New names were not cleaned of secrets any more since they are notes. A folder that nobody may read was called an empty original. `trash restore --run` ended with 0 although something could not come back. A row said "Works" after a refused sign-in, and a corrected connection got the failure of its old address. A NAS that is off, a computer without a network and a key of the SSH agent had sentences that blamed something else. An engine of another version was "no engine". Long names of servers did not wrap in the plan and its questions.
- **Done:** each has a correction and a test. A look says how many folders nobody could read. What began before a connection was changed says nothing about it any more. The first backup script of the README runs as a test, and the README says what happens after a break in the middle of a file. The test about giving up waits two hours instead of a day, and the CI knows how long it takes.
- **Result:** all tests of the changed packages and of the screens pass. Nothing of this has run on macOS and Windows yet.
- **Files:** `cmd/filebridge/{app,compare,info,names,trash}.go`, `internal/{api,client,engine,jobs,rcl,wire}`, `internal/acceptance/{nights,jobs_waits}_test.go`, `ui/src/engine/store.ts`, `ui/src/screens/{connections,jobs}`, `README.md`, `docs/design/engine.md`

## 2027-01-01 00:10 — All features together, on Linux, a Mac and Windows
- **Done:** the CI ran with everything that waits here (53032812738). What failed was corrected in the commit where it belongs: tests that still expected the old units or names, two that trusted the clock of a fast computer, one that did not know that the disk of a Mac ignores case, and a harmless race on the drive of Windows, which read a value that it did not use.
- **Result:** saving in folders on a Mac and on drives of Windows passed whole in it, and so did all tests of the queue.
- **Files:** `internal/volume/winfspfront/programs.go`, tests in `internal/{acceptance,engine,rcl/transfer,volume/winfspfront}`

## 2027-01-01 00:23 — An icon in the menu bar and in the tray
- **Done:** `filebridge tray`, a client of its own that shows whether something is on its way, is paused, needs somebody or does not run. Its menu opens, mounts and unmounts folders and leads to the screens. It comes with `engine start` and at the sign-in where there is a screen, and ends with the engine. Linux over the bus, Windows with `Shell_NotifyIcon`, macOS with `NSStatusItem`, without a toolkit, cgo or a new dependency. Nothing in the menu deletes, overwrites or gives anything up.
- **Result:** on a real Windows Server 2025 and a real macOS 26.7 the icon was there, each click did what it says, and it came back after the Explorer was ended. With the panel of Xfce the picture, the tip and the menu are right. The start at the sign-in still passes on all three systems.
- **Files:** `internal/tray/`, `internal/testdesktop/`, `internal/visible/`, `cmd/filebridge/tray.go`, `internal/autostart/`, `internal/client/client.go`, `docs/design/tray.md`, `scripts/test.sh` (part `icon`)
- **Next / open issue:** a pause for everything (the design says what it takes); notifications; KDE and GNOME were not tried.

## 2027-01-01 01:14 — The icon in the tray, read line by line
- **Found:** the icon could say that all is well when it was not: after a *Quit* that failed, with connections that could not be read, with a folder that waits for a person, and on Windows when the Explorer was busy. With a job and a paused transfer, its tip was invalid text, and a panel on Linux got no picture. Icons stayed behind after short scripts and after a sign-out, and a hidden one could come back. `filebridge tray` said that the icon is there when its lock could not be taken.
- **Done:** all of that is corrected. An icon that comes with an engine goes with it, also if it has never seen it (`--beside-engine`). Without a panel, it looks every five seconds whether its screen is still there. Once an hour it asks for everything, because a job that is late is no event. A click never uses force, also not for a folder that it has just made in vain. `FILEBRIDGE_TRAY=off` is written down for the sign-in on Linux and macOS.
- **Result:** the new tests fail without the corrections; the one for a Windows older than 1703 has none. The desktop test passes on Windows and on a Mac, there also with a program for Intel, and the real starts at the sign-in pass on all three systems.
- **Files:** `internal/tray`, `internal/client/client.go`, `internal/autostart`, `cmd/filebridge/{tray,mount}.go`, `docs/design/{tray,engine}.md`, `README.md`

## 2027-01-01 02:20 — All features together, with the icon
- **Found:** the CI with the icon in it (53047427923) found four things. Two were in the program: if somebody set the rights of a file on a Mac, gave up, set others and set the first ones again, the last step could be left out and said to be done; and an engine whose folders were taken away at just that moment made empty ones in their place. The others were in tests.
- **Done:** a step makes older ones old also while their answer is on its way. An engine that runs makes only its runtime folder again.
- **Files:** `internal/volume/nfsfront/{handler,write,pen}.go`, `internal/home/home.go`, `internal/engine/found.go`

## 2027-01-01 02:07 — The first hour on a real Mac and a real Windows
- **Done:** somebody used the program as a person would, on the computers of GitHub. Corrected: Finder copies and deletes whole folders and shows the name of the disk; a wrong SMB password goes out once and not three times; the keys of a Mac in the menus; `~` in path fields; commands that work as they are printed, and `*.jpg` on Windows; the build of the screens on a Mac and on Windows. The NFS server has one table of who may ask for what.
- **Result:** on a Mac, 18 commands of root in a mounted folder are refused, and Finder works (53052282923). The client names the user who has opened a file, not the program that writes. Safari could not be judged there: that computer shows every page empty. The WebKit of Playwright paints all screens.
- **Files:** `internal/volume/nfsfront/rights.go`, `internal/nfs3/server.go`, `internal/rcl/guard.go`, `ui/src/lib/keys.ts`, `cmd/filebridge/text.go`, `README.md`, `docs/design/volumes.md` (section 12)
- **Next / open issue:** the screens in a real Safari; a signature for both systems; WebKit in the CI; a mapped file and an fsync by root on a Mac were not tried.

## 2027-01-01 02:47 — The first hour on a Mac and on Windows, read line by line
- **Found:** On Windows, a pattern could take files of a drive in place of a connection with that letter, left out `IMG_1.JPG`, took hidden files, and said nothing about a folder that it could not read. Printed commands broke for a second download with `(1)` in its name and for names with braces. One test failed on every Mac. On a Mac, the space bar opened and closed the preview while it was held. Root can read the tags and comments of files in a mounted folder, which the design had denied.
- **Done:** Patterns follow the rules of `del`. Printed lines are quoted for bash, zsh, PowerShell and cmd, and the engine passes on one that works in every folder. The keys of the Finder work only on a Mac. The design says what root gets, and what was tried with files that are given to programs of others.
- **Result:** The tests of the commands pass on Linux, macOS and Windows, and all tests of the screens pass. A wrong password goes to SFTP, FTP, WebDAV and SMB servers once per command. Open: tags for folders on a Mac, and a tag that could not be set once.
- **Files:** `cmd/filebridge/{place,text,cp,mv,size,engine,hidden_*}.go`, `ui/src/components/VirtualList.tsx`, `ui/src/screens/files/`, `internal/volume/nfsfront/rights.go`, `docs/design/volumes.md`, `README.md`

## 2027-01-01 00:59 — A copy goes on with half a file
- **Done:** a large file that was broken off goes on where it was, after a lost line, a pause, a stop of the engine, a crash and a restart of the computer (T35, T36): to this computer from SFTP, SMB, FTP, WebDAV, S3 and services with hashes of their own; to SFTP and SMB from all of these; to S3 from this computer; out of and into an encrypted folder. The queue keeps the row of an upload between two tries (a new migration). "Goes on at 31.2 GB" on the page, in the commands and in the API.
- **Decided:** the proof at the end stays as it is. What is on this computer is read again as a whole, a source at a server is compared at up to 16 places, and any doubt means a new beginning with a note why. A half keeps nobody from a name. Into an encrypted folder nothing goes on after a crash, because no two contents may get one random number.
- **Found and corrected:** parts of an upload to S3 stayed in the bucket after a crash and cost money; a file failed after three short breaks although earlier tries had brought something; the bar went back to 0; a half was given up when another disk was at its place.
- **Result:** the tests of the queue, the connections, the engine, the commands and the screens; a model of 15 ways; OpenSSH, Samba, vsftpd, ProFTPD, MinIO and Versity with a broken line and `kill -9`.
- **Files:** `internal/queue/{half,copy,files}.go`, `internal/rcl/{half,newfile,kept_parts}.go`, `internal/rcl/transfer/{resume,source,upload,newfiles}.go`, `internal/state/schema.go`, `docs/design/resume.md`
- **Next / open issue:** uploads over FTP, to Nextcloud and other object stores, from a server to S3, and what programs save in volumes. No online service was tried.

## 2027-01-01 02:16 — Going on with half a file, read once more
- **Found:** after an earlier state was put back, or in a second copy within one call, a block could be encrypted twice with one random number. A source that keeps changing and a full disk kept a copy going for ever. Copies of more than ten seconds failed where a disk or a server does not flush. Parts stayed in S3 if the same file was there already or if their id could not be written down. A second copy waited for days for a half whose source was away. Older than this part: if a disk was away just while a try looked for its own rename, the file was copied twice or was said to have failed.
- **Done:** nothing goes on if the target has more than was ever encrypted, and a second copy has a number of its own. Each new beginning of a file counts as an attempt for good. A refused flush ends no copy. Parts that nobody needs are ended. A half makes way after ten minutes without its server. A half that cannot be used begins anew instead of failing. A complete copy is given up only after its disk was asked twice.
- **Result:** the whole packages of the queue, the connections, the jobs, the engine and the commands; 1,000 worlds of the model of the queue, 600 random copies on 15 ways; OpenSSH, Samba, MinIO and Versity with the built program.
- **Files:** `internal/queue/{copy,half,move,service}.go`, `internal/rcl/{half,kept_parts,newfile,access_windows}.go`, `internal/rcl/transfer/{resume,upload}.go`, `internal/jobs/work.go`, `docs/design/resume.md`
- **Next / open issue:** the check of access lists on Windows was only built. What a server has seen and not kept cannot be found after an earlier state was put back.

## 2027-01-01 00:50 — Files that people can install
- **Done:** `scripts/release.sh VERSION OUT` makes archives for six systems, DEB, RPM, a Homebrew formula and a Scoop manifest. New commands `version`, `licences`, `completion` and `ui --start`; the engine says when its program was updated or removed. A CI job `packages`, and a workflow *Release* that only makes a draft.
- **Result:** tried at GitHub on Ubuntu, Debian, Fedora, openSUSE, macOS and Windows (also ARM64) with update and removal. The checksums are the same on two computers. After each update on a Mac the keychain asks for its password, because nothing is signed. The *Release* workflow itself was not run.
- **Files:** `docs/release.md`, `packaging/`, `internal/licences`, `internal/release`, `scripts/release.sh`, `.github/workflows/release.yml`
- **Next / open issue:** the licence is not chosen (all but GPL 2 only and non-free ones fit), then certificates, a tap and a bucket. Nothing is published before that.

## 2027-01-01 02:18 — The files for an installation, read line by line
- **Found:** the completion for fish could run what is in the name of a file. Two clicks on the entry in the menu could give two error pages while the engine started well. The bytes of a release depended on the tags of the copy, on the settings of Go, and on where the files go. The workflow would have made a second draft, or one for a tag of another commit. Styles, fonts and notices of npm packages, and the Public Suffix List (MPL 2.0), were missing in the licences.
- **Done:** the release is built in a fresh copy of the commit. The second click waits for the first engine. The words for fish get their quotes back. The scripts in DEB and RPM never stop an installation. The workflow checks for a release, a draft and a tag first. The list of licences has what was missing.
- **Result:** the tests of the command, the engine, the licences and the release pass on Linux, and the script of the CI passed at GitHub. Not tried: the completion in a real fish, and dpkg and rpm with the new scripts beyond what the CI does.
- **Files:** `scripts/{release,try-packages}.sh`, `packaging/`, `.github/workflows/release.yml`, `cmd/filebridge/{about,start,ui,engine}.go`, `internal/engine/program.go`, `internal/licences/`, `ui/dev/licences.ts`, `docs/release.md`

## 2027-01-01 02:32 — Vaults of Cryptomator open, for reading
- **Done:** a vault in a folder of any server or of this computer becomes a connection: lists with real names, copies out, previews, search, jobs, mounted folders for reading, `lock` and `unlock`, also without a network. Every change is refused with a reason, through the vault and past it. A layer below the encrypted folders finds out where things are and has no call that changes anything.
- **Found:** folders of one name in each other were left out of copies, 1,000 folders took 18 s on a slow line (now 2.3 s), a refused lock left volumes unmounted, and a second unlock broke whoever was reading.
- **Result:** the vault of their program was read over a disk, SFTP, WebDAV, S3 and Samba, and nothing at the servers has changed. The tests of the queue, the volumes, the commands and the screens pass. Nothing of this has run on macOS and Windows yet.
- **Files:** `internal/rcl/vaults`, `internal/rcl/small.go`, `internal/engine/vaults.go`, `internal/connection/vault.go`, `internal/store`, `cmd/filebridge/vault.go`, `ui/src/screens/encrypted`, `docs/design/cryptomator.md`
- **Next / open issue:** writing in a vault; a CI job with `cryptomator-cli`.

## 2027-01-01 16:22 — Vaults of Cryptomator: read once more before the pull request
- **Found:** a lock during a copy could stop all copies of this computer; a mounted connection with the vault as one part still showed its names after the lock; a refused password was sent once for each folder; mounted folders did not come back after a restart; a broken line looked like a damaged vault.
- **Done:** the error of a locked vault names it; a lock takes every volume and search away that shows the vault, and the store remembers the volumes; a list ends with the first error about its server; damaged things and second versions have words of their own.
- **Result:** the tests of the engine, the jobs, the commands and the screens pass, and each commit builds on all three systems. Not run: the browser tests with the real engine, macOS, Windows.
- **Files:** `internal/engine/vaults.go`, `internal/rcl/vaults/`, `internal/rcl/small.go`, `internal/store/`, `internal/tray/`, `ui/src/screens/`, `docs/design/cryptomator.md`

## 2027-01-01 16:12 — The first run of all parts together
- **Found:** In the first run of the CI with the tray, halves that go on, packages and vaults, 33 of 44 jobs passed. Most failures were tests: one vault for four views, two servers of Samba at one port, a clock of Windows that stands still, limits that a slow computer cannot keep. Three were faults: a line that breaks over SFTP looked like the end of a file, a program on a drive of Windows heard the same, and after the lock of a vault the gate of another connection stayed shut.
- **Done:** Each is corrected in the commit where it came in. A copy into an encrypted folder does not begin anew any more because its line has broken.
- **Result:** The tests that failed pass here. The next whole run has to show the rest.
- **Next:** Files that stay open on a busy Mac.

## 2027-01-01 16:47 — A pause for everything, and notifications
- **Done:** One gate in the queue and one row in the database make all transfers, runs and saved files wait, for a time, until a time of the day, or until somebody goes on; in the icon, on each page, and as `filebridge pause` / `resume` (exit code 6 for commands that wait). The icon tells with notifications what needs somebody and what is done, on Linux and Windows, without names of files; `filebridge notify` and the settings choose.
- **Result:** All tests of the touched packages pass, and thousands of random scenarios with pauses. Found and corrected: a sent version given up during a pause, a new end without an event, the dialog of a job refused, and (from before) "in use" for a program that deletes right after a broken-off upload. The Windows balloon has only been checked with `go vet`; the CI part `icon` tries it.
- **Files:** `internal/queue/everything.go`, `internal/tray/notice*.go`, `internal/volume/room.go`, `docs/design/{engine,tray}.md`
- **Next / open issue:** no notifications on macOS (signed app) and on GNOME without the icon extension; no pause when a server is full (M66).

## 2027-01-01 17:27 — The screens in the engine of Safari
- **Found:** a text of 10 kB could freeze the preview in WebKit, and names of 150 kB a list in Chromium too. WebKit on Linux heard of news up to 15 seconds late. A damaged picture was an empty box. The file with the ticket was gone before a slow Safari had read it.
- **Done:** each has a correction, and all but the dots in the list of transfers and the times under *Shared* have a test. The browser tests run in WebKit too, in two jobs of the CI: all with the fake engine, and six with the real one, among them a new one with 2,000 files.
- **Result:** 156 of 157 pass in WebKit on Ubuntu, and one is left out, because no test can drop a folder there. On a Mac, the clipboard keys work and events come at once.
- **Files:** `ui/src/lib/text.ts`, `ui/src/screens/files/Look.tsx`, `internal/api/events.go`, `cmd/filebridge/ui.go`, `ui/e2e`, `ui/playwright.config.ts`, `.github/workflows/ci.yml`
- **Next / open issue:** nobody has used Safari itself: saved passwords, a folder from the Finder, the sign-in in a second tab, the back button. The cut for long Arabic words was not measured on a Mac.

## 2027-01-01 17:34 — Continue the desktop changes after the handover
- **Done**  Resumed validation from the interrupted build sequence. Combined the five pause commits with their eleven review fixes on the updated Mac and vault code, then applied all four WebKit commits.
- **Checked**  The pause tree matched before and after folding. Its only differences from the reviewed version were the recorded Mac changes and this log. Platform tests are still pending.
- **Files**  internal/queue, internal/tray, internal/api, cmd/filebridge, ui, .github/workflows/ci.yml

## 2027-01-01 17:46 — Edit files during a global pause
- **Done**  Integrated the four editor commits after the pause and browser changes. Kept the pause and notification migrations before the edit tables, made the tests undo them in reverse order and kept both sets of commands, routes and controls.
- **Checked**  The new queue regression restarts with an unsent edit during a pause. A resume sends the local change or waits for a decision when the server has changed. Both cases passed with the race detector, as did the migration regressions. The first integrated UI passed 2,203 tests, type checks, lint and a production build.
- **Review**  Included the fix for a marker left on a disconnected disk and the next occurrence of a repeated time in autumn from 4238cc433. The targeted speed, queue, API and policy tests passed.
- **Files**  internal/queue, internal/speed, internal/state, internal/edits, cmd/filebridge, ui

## 2027-01-01 17:46 — Full names on the clipboard and prompt browser events
- **Done**  Integrated the reviewed WebKit changes from bc59c40f5. Preserve the full value in clipboard actions, show both ends of long names, finish failed image previews and send the first keep-alive promptly after a resync.
- **Result**  Type checks, lint, 602 affected UI tests, the build and the API package passed. Three focused Chromium tests passed on the review branch. Local WebKit still requires two system libraries.
- **Files**  internal/api, ui/src, ui/e2e/fake.look.spec.ts

## 2027-01-01 17:49 — Bring the Mac folder review into the writable desktop build
- **Done**  Applied the reviewed changes through 6c1a128dd to the later writable front. Kept the write guard, file version in cached reads, cleanup on close and reconnection support. A regression retries a request on a new connection and cancels another without closing that connection.
- **Result**  The NFS packages passed with race checks. Focused volume, engine, policy, cloud configuration, front and save tests passed on Linux. The integrated editor and preview had passed in Chromium with SFTP, encrypted folders and the CLI. Both mount acceptance tests passed after enabling their isolated mount namespace.
- **Open**  The Mac and Windows desktop checks still need the full candidate in CI.

## 2027-01-01 17:50 — Offline reading and editing design
- **Done**  Brought in the six-part plan and its independent review from 9d7fb9170 and bbc9817bc. The design ties replacements to a specific version and waits for related operations before applying the next change.
- **Result**  The review covered 72 local sequences and 1,440 cases with a concurrent change. The metadata-only model chose a wrong version in 482 cases and the guarded model in none. This work changes documentation only.
- **Files**  docs/design/offline.md, docs/design/volumes.md, docs/design/engine.md, docs/coverage.md
- **Open**  Test the plan with the actual queue and lost replies. The first implementation step is to keep complete listings and copies of opened files.

## 2027-01-01 17:50 — ProFTPD folder identity in the desktop candidate
- **Done**  Carried 2b5866243 into the desktop build. A repeated link to an ancestor counts only when the dot entry identifies that same known ancestor.
- **Result**  The original failure from the Windows drive PR was reproduced on ProFTPD 1.3.9. All 14 cases passed on the fixed branch, along with targeted race checks.
- **Files**  internal/rcl/same.go, internal/rcl/same_test.go

## 2027-01-01 18:00 — Expire old folder handles on renewal
- **Found**  After a series of disconnections and successful reopens, the folder remembered handles long after their access and walks expired. A delayed renewal could also put an evicted folder back into the lookup table.
- **Done**  Remove inactive aliases when a folder gets a new handle. Retain its original id, full listing and active walks. A late lookup uses the current handle or the recoverable original id. A delayed access check cannot authorize a retired handle.
- **Result**  Both new regressions failed before the change. The expiry, eviction and active walk cases passed with the race detector in the read-only and writable builds. Go vet passed for the NFS front on Linux, Darwin and Windows.
- **Files**  internal/volume/nfsfront/handles.go, list.go and handles_renew_test.go

## 2027-01-01 18:17 — Guard vault locks when a local copy stays open
- **Found**  A local vault could take the plain local path. Copies from a vault opened through an alias, a combined connection or SFTP lacked the warning that a local file stays readable. A lock could leave that copy open. Two test clients were also missing the editor service.
- **Done**  Treat a vault copy as encrypted at its source. Serialize locking with opening a copy. Direct users to finish or keep their edit before locking, including with the force option. The CLI and browser explain when forcing a lock cannot help.
- **Checked**  Four end-to-end cases, including a restart and recovery of an edited read-only copy, passed. Tested the CLI and engine, the client package, 66 related UI tests and the vault and editor flows in Chromium.
- **Files**  internal/engine, internal/acceptance/vault_edit_test.go, cmd/filebridge/vault.go, ui/src/screens/encrypted and documentation

## 2027-01-01 18:18 — Exercise pause and desktop notifications in the combined build
- **Done**  Use the exact per-transfer Pause and Resume buttons in fake, real copy and multi-tab tests. Capture the Windows notification without opening the tray menu. Wait for the test HTTP server to close its file before the next rename. Establish both NFS connections before the parallel read test.
- **Checked**  The fake pause flows passed at two widths and the single-transfer action passed. Both real Chromium copy and multi-tab tests passed. NFS passed 40 repetitions and race checks. The HTTP case passed 15 repetitions and the folder identity tests passed all 14 cases. One additional Pure-FTPd variant was skipped.
- **Open**  Windows desktop and WebKit need a new CI run. The earlier Windows trace identified an unexpected menu action, without a conclusive application stack.
- **Files**  internal/nfs3, internal/testdesktop, internal/tray, internal/rcl/transfer and ui/e2e

## 2027-01-01 18:23 — Keep the SFTP handle until the last read
- **Found**  The asynchronous close could win the race against ReadAt on a small file. A test controlled that ordering and reproduced the closed-file error from Windows.
- **Done**  Start the asynchronous close after ReadAt returns, preserving both the size limit and broken-connection errors.
- **Result**  Three focused small-file tests passed on Linux with and without the race detector. Windows go vet passed.
- **Files**  internal/rcl/small.go and small_test.go

## 2027-01-01 18:23 — Start the Windows tray twice and check Windows file sharing
- **Done**  Unregister the Windows tray window class when the icon exits. Exercise two starts and report an early exit. Verify the notification history with the same owner and permission checks as the engine. Check extensionless names through the real validation path and cover replacing an open file as well as replacing it after the reader closes.
- **Result**  Focused race and normal checks passed on Linux. Windows package compilation and vet passed. The real Windows desktop still needs CI.
- **Files**  internal/tray, internal/desktop and internal/edits

## 2027-01-01 18:48 — Check the resumed backup and the actual open command on each desktop
- **Found**  The next backup could start while the engine still verified three.txt. On a Mac the test PATH left the real /usr/bin/open in use and the test expected an HTML page to open in TextEdit.
- **Done**  Check that two paused nights keep one transfer, wait for its completion, and compare the contents before the next copy. Give the Mac test binary a private opener in the build overlay. Check the arguments, the refusal of HTML on a Mac and the absence of a desktop over SSH.
- **Result**  TestCopyEveryNight and TestOpenCommand passed on Linux with the policy and import checks. The real Mac behavior still needs CI.
- **Files**  internal/acceptance/nights_test.go, engine_test.go and editsmore_test.go

## 2027-01-01 18:49 — Keep edits private and wait for a writer on the Mac
- **Found**  An editor could pause in the middle of a save for longer than the two second wait on a Mac. The Windows runner stored test copies in a directory another account could replace.
- **Done**  Match the device and inode against files open for writing by the current user, with bounded kernel calls. Keep the ten second wait for programs that hold the file open. Test a writer in another process, writable and read-only copies in a private directory, and real saves with both versions of sed.
- **Result**  Linux passed the editor tests and focused race checks including the four failing model seeds. Vet passed for the relevant Darwin and Windows packages. A protected Mac program can still be invisible. Native checks remain in CI.
- **Files**  internal/edits, internal/volume/nfsfront/programs_darwin.go, internal/queue/edits*_test.go, README.md and docs/design/browser.md

## 2027-01-01 18:49 — Handle many possible last copies in one pass
- **Found**  A single choice wrote each waiting row twice, read identical paths repeatedly and timed an unrelated SQLite checkpoint at commit.
- **Done**  Write each changed row once without touching the group and trace indexes. Reuse folder paths and reasons for the duration of the decision. Count writes in a test and time the choice inside the transaction with the same eightfold bound.
- **Result**  The write-count test failed on the old code and passed with the fix. The jobs package passed on Linux, including 39 settlement tests. Five focused race tests passed. One choice over 1,000 and 4,000 entries took 32 and 130 ms in a local run. Windows still needs CI.
- **Files**  internal/jobs/settle_fold.go and settle_test.go

## 2027-01-01 19:05 — Keep the Mac mount and sign-in fixes alongside writable folders
- **Done**  Carry the three fixes through ac8a7f1ee into the desktop build, preserving the guard process, outstanding writes, drive notifications and interactive SFTP sign-in.
- **Result**  The focused mount, unmount, handle renewal and sign-in tests passed with the race detector on Linux. Policy and acceptance import checks and Darwin arm64 vet passed.
- **Files**  internal/volume, internal/volume/nfsfront, internal/policy and internal/rcl

## 2027-01-01 19:05 — Keep notices through accessibility menu updates
- **Found**  Refresh requests from macOS could mark a notice as seen before the menu was opened and remove it three seconds later.
- **Done**  Refresh menu contents separately from opening the menu. Preserve unchanged items while an accessibility client reads them.
- **Result**  TestMenuUpdatesBeforeItOpens failed before the change and passed afterwards. Focused race tests passed on Linux. Darwin and Windows vet passed. The Mac desktop test still needs CI.
- **Files**  cmd/filebridge/tray.go and internal/tray

## 2027-01-01 19:09 — List the parent of a FUSE mount without a request to the mount
- **Found**  The killed engine test on Linux spent 38 minutes in cleanup after SIGKILL. Listing the parent asked the engine's own FUSE server for attributes. A test with a stand-in mount reproduced this lookup through the parent and through a symlink to it.
- **Done**  For the built-in Linux local connection, get direct mount names from the volume service and list the other children without following links. Reject an incomplete read. Bound the second wait for a killed test process and report the PID and round.
- **Result**  The new sibling and mount tests, listing tests, policy, import and race checks passed. In a private Linux mount namespace the tests of a killed engine, a kill during mount and a kill with open files all passed. The CI timeout supplied no kernel trace, so the original blocked system call could not be confirmed.
- **Files**  internal/engine, internal/rcl, internal/volume/place.go, internal/acceptance and docs/design/volumes.md

## 2027-01-01 18:19 — Change files in existing Cryptomator vaults
- **Done**  Brought the existing-vault work through 1dc0ba219 onto the desktop candidate. The engine advertises vault_write only for unlocked, supported storage. Direct changes to the underlying vault folder, nested vaults and object stores remain protected.
- **Recovery**  If another operation tidies its own trash folder during a scan, repeat all checks up to three times before changing anything. Refuse an incomplete listing, an unknown entry, a changed folder identity or a remaining reference. FTP folder erasure fails safely with a reason and a way to restore it.
- **Checks**  Six real-server and local acceptance cases passed, including ProFTPD, vsftpd, Samba and WebDAV. SFTP, capability, lock, queue and race checks passed. A deterministic concurrent tidy test covers eight cases. The recovery suite exercises 58 interruption points.
- **Files**  internal/engine, internal/rcl/vaults, internal/connection, internal/queue, internal/acceptance and related packages
- **Open**  New vault creation, key-file backup, full scheduled job coverage and interoperability against the external Cryptomator program still need work.

## 2027-01-01 18:19 — Show vault write access in the browser
- **Done**  Gate file actions, uploads, clipboard and volume controls on the capability reported by the engine. Keep the underlying encrypted folder protected. A missing capability keeps the earlier read-only behavior.
- **Checks**  Type checks, lint and the UI build passed. The focused UI cases and Chromium fake-server flow passed. The real SFTP-backed vault flow passed at both widths and color schemes after distinguishing the configuration file from its backup. Editing and opening through disk, alias, combine and SFTP were checked separately.
- **Files**  ui/src, ui/e2e, README.md, docs/design/cryptomator.md

## 2027-01-01 18:23 — Verify an existing vault as a copy job destination
- **Done**  A saved job writes a local document to an existing WebDAV-backed vault. It preserves an unrelated file there and the next comparison finds no work. Updated the checklist and references without promoting partial provider evidence.
- **Result**  The end-to-end job test passed normally and with the race detector on Linux. The coverage consistency check passed. Scheduled jobs and two-way synchronization remain outside this test.
- **Files**  internal/engine/vaults_write_test.go, docs/coverage.md, docs/coverage-tests.md, docs/design/cryptomator.md

## 2027-01-01 19:10 — Recheck existing vault entries before repeating a move
- **Found**  A changed parent could let a retry move a folder inside itself. A shortened name could belong to a different entry, leaving a folder and file in the same place.
- **Done**  Read the parent chain again. Verify the complete listing, entry type and exact stored name before using a prepared entry. A query makes no changes. A retry can finish the cleanup after a confirmed success. The trash also requires complete listings.
- **Result**  Both cases failed on the previous code. All 44 operations at 674 simulated interruption points, the vault package and the focused race tests passed. Acceptance passed for local files, WebDAV, two Samba configurations, vsftpd and ProFTPD. Engine race checks covered local, SFTP and WebDAV changes, interrupted transfers and jobs. The patch outside this log matched after moving these three unpublished commits to the new desktop base.
- **Files**  internal/rcl/vaults and docs/design/cryptomator.md

## 2027-01-01 19:37 — Keep the cross-platform test suite aligned with file operations
- **Found**  The Windows copy of sed used its checkout drive for a temporary file and could not rename it across drives. The list of content operations still referred to the previous SFTP function and lacked the directory open beside a Linux mount.
- **Done**  Run editors from the directory of the private copy and give them its base name. Describe the two reads in the content inventory. Carry the SFTP handle and content checks from the Mac review.
- **Result**  Five editor programs, six save methods, the focused SFTP and listing tests, policy checks and acceptance import checks passed. The Windows queue and Darwin transfer packages passed vet.
- **Files**  internal/queue/edits_test.go, internal/rcl/ways_test.go and internal/rcl/transfer/newfiles_test.go

## 2027-01-01 19:45 — Drain pending S3 requests before advancing the test clock
- **Found**  The S3 test could move its clock forward by two minutes while a second delete had reached the HTTP server but was still waiting to enter the handler. A controlled delay reproduced the missing object during restoration.
- **Done**  Wait for the old erase reservation and accepted connections before proceeding. Cover two concurrent deletes after a batch refusal.
- **Result**  All 64 erase scenarios and the additional regression passed on Linux, including with the race detector. The delayed 503 case passed separately. The service returned ErrAtWork as expected. Policy and acceptance imports and Darwin arm64 vet passed.
- **Files**  internal/rcl/transfer/meanwhile_store_test.go and store_front_test.go

## 2027-01-01 19:48 — Create a vault in an empty folder and finish it safely after an interruption
- **Done**  Require an explicit request for a new vault and a complete empty listing on storage that supports renames. Record the protected key files and encrypted root id before the first write. Read back each step before the next, with the configuration last. An ordinary unlock cannot write missing files.
- **Recovery**  Keep the pending plan and confirmed step in version 7 of the store only while needed. Reject a changed root, parent links, unknown files, incomplete listings, a second creation and a missing step. If the final reply was lost, check the published files without changing a vault that another client has already used. Keep pending connections locked and require confirmation to abandon them.
- **Backup**  Only a local client can ask again for a ZIP of the last verified key files. A new vault also offers the ZIP in its creation response. Neither the passphrase nor the connection details belong to it.
- **Result**  Eighteen interruption points, lost replies, a changed parent, a concurrent check, wrong passphrases and no-save mode passed. Linux tests covered local, WebDAV, SFTP, an encrypted parent and refusal in S3 and another vault. Both formats opened from backed-up key files. Focused race tests and the store and connection suites passed. The cross-connection move test also restored both originals, and editor tests covered writable SFTP and read-only object storage.
- **Files**  internal/api, internal/connection, internal/cryptomator, internal/engine, internal/rcl/vaults, internal/store and internal/wire

## 2027-01-01 19:48 — Offer vault creation, resumption and a key backup in the clients
- **Done**  Add encrypt --new-vault, unlock --finish-new and connections recovery --backup. Create private files outside protected folders without replacing existing files. Keep ZIP bytes out of terminal output. Require an explicit decision before removing an unfinished connection.
- **Screens**  Keep the rclone default, offer Cryptomator on supported storage and require a matching passphrase or confirmation that a generated one has been saved. Keep the ZIP only in the creation dialog. Show incomplete connections separately.
- **Result**  All 2,216 UI tests passed in four groups. Type checking, lint, build and Chromium with the real engine passed for both vaults and encrypted folders. The command package and CLI acceptance tests passed. Cross-compilation checks covered Windows amd64 and Darwin arm64.
- **Files**  cmd/filebridge, internal/engine/init.go, internal/acceptance/vault_create_cli_test.go, ui/src and ui/e2e

## 2027-01-01 19:48 — Verify the independent reader and record what the new vault flow covers
- **Found**  An external program that exited without mounting could pass a test without checking the files.
- **Done**  Require the mount before comparing files. Add a dedicated CI job for the pinned, checksum- and signature-verified Cryptomator CLI. Test short and long names in both directions, including changes after locking and unlocking. Keep that program separate from the product and all release artifacts.
- **Result**  The previous test accepted a no-op executable. The new tests correctly fail it. Locally the transfer, replacement and lock steps reached the expected missing-mount error. The coverage consistency check passed. A run with the actual external program is still pending.
- **Files**  .github/workflows/ci.yml, internal/acceptance/vault_interop_test.go, internal/cryptomator/testcli, internal/cryptomator/theirs_test.go, README.md and docs

## 2027-01-01 19:49 — Recognize a lost HTTP connection and check transfer progress after an interruption
- **Found**  S3 reported a closed idle connection during a part upload as a generic error. A transfer could already be waiting for the server while its last upload still showed a live byte count. A busy CI runner could spend most of the short network timeout processing an entire WebDAV response.
- **Done**  Recognize the exact HTTP transport error in a URL error. Keep unrelated server messages unchanged. Check the saved offset after the active upload releases its byte count. Test the 400 ms inactivity limit with a controlled clock and verify all 60,000 WebDAV entries separately. Bring in the S3 test server fix from 5b36a3b79.
- **Result**  The S3 regression reproduced the classification error and passed afterwards. Both directions of the interrupted S3 and OpenSSH transfers passed. The changed listing tests, 64 S3 deletion scenarios, the two-request regression, policy and import checks passed.
- **Files**  internal/rcl, internal/rcl/transfer and internal/acceptance/half_test.go

## 2027-01-01 19:49 — Keep both versions while a mounted writer holds the file
- **Found**  A mounted program can keep a file open after its last save has reached the server. The editor correctly refused a replacement but reported that the file had not been sent.
- **Done**  Explain when to close the file and try again. Check the refusal with an open row whose contents are already at the server. While the Mac still holds the file, check both copies on each refusal and keep the original server version for the answer.
- **Result**  The queue regression, edit tests with the race detector and the FUSE acceptance test passed on Linux. Native macOS still needs the full run.
- **Files**  internal/edits/answer.go, internal/queue/edits_test.go and internal/acceptance/editsmore_test.go

## 2027-01-01 20:27 — A busy engine file, a missed tray refresh and a moving button
- Retry a Windows sharing violation for at most five seconds. Recheck the directory, owner and permissions on each read. Leave other errors intact.
- Remember one request to refresh failed lists when the menu opens during the delay. Cancel it if a full refresh intervenes. The test that reopened the menu once used to time out.
- Hold the details action at the right edge as transfer rates and messages change. The regression test used to see an 88 pixel shift. Check pointer and keyboard activation and widths of 320, 720 and 1280 pixels.
- Linux isolated home and tray tests passed with the race detector. Type checks, lint, build and the copy flow with the real engine in Chromium passed. The Windows sharing test and WebKit still need the platform runs.

## 2027-01-01 20:31 — Wait for the server before checking a transfer
- Wait for the SSH server to record a successful key sign-in. Verify one sign-in with no code prompts and avoid opening a second session to probe it.
- Break a multipart upload on parts 2 and 5 so the stored bytes exceed the old read-ahead boundary. Require one restart from the beginning, the whole new content and no abandoned uploads.
- Let the test WebDAV server close range reads before simulating the gateway completing the rename. A delayed close reproduced a removal while the file was open. All errors, the exact count of moves and both restart paths remain checked.
- Linux sign-in, S3, SFTP and gateway regressions passed with the race detector. Windows vet passed for transfer. The native Windows run is pending.

## 2027-01-01 20:32 — Desktop and transfer fixes for the vault build
- Apply the same changes as desktop commits 02acef83e and c939f88b4. Retry a Windows sharing violation with new permission checks, preserve a request to refresh missing tray lists, and keep the transfer details action steady.
- Wait for the server when checking sign-in, resume from stale state and delayed WebDAV moves. Require a new complete copy with no stale upload left in the store.
- The ten files match the desktop change byte for byte. The Linux race tests passed there. Type checks, lint, build and the copy, encrypted folder and vault flows in Chromium passed here. Windows and WebKit still need their native runs.

## 2027-01-01 21:04 — No save is deleted or hidden by a question about the copy
- **Found**  "Get the last version back" and "Open it again" deleted what a program had saved right before the answer. If the copy was gone while its last save waited or was refused, the question about the copy hid that, and no answer helped. A copy that was opened again after a start of the computer went away a week after the first time, with its window open. "Edit" did nothing at all if the server had a newer version and a program held the old copy. For some seconds a copy that had come back was said to be at the server. A screen reader heard "saved" for a save that still waited.
- **Done**  An answer to a question that is over is refused. What becomes of a save comes before the question about the copy. Every opening counts as a use, also one by a command (`here` in `POST /v1/edits/{id}/open`). "Edit" says that the old version is still open. The screens say where the save before an empty one is.
- **Result**  Each new test fails without its correction. The tests of edits with the race detector, the API tests, and the type check, lint and tests of this screen passed.
- **Files**  internal/edits, internal/engine/edits.go, internal/wire/edit.go, internal/queue/edits_test.go, ui/src/screens/files, docs/design/browser.md

## 2027-01-01 21:04 — The edit commands say what has happened, and replace only what was seen
- **Found**  `filebridge edit` said "Nothing was changed." if the engine had sent the save before the editor ended. `filebridge edits answer ID mine` replaced whatever the server had at that moment, although the list had shown another version and the help promised the opposite.
- **Done**  The command compares the copy with what it was at the start. The list shows `mine` with `--seen` and a short name of that version. Without it, or with an old one, the command shows both versions again and replaces nothing.
- **Result**  Both tests with the built program and an SFTP server fail without the correction. The tests of the edit commands and of `open` passed.
- **Files**  cmd/filebridge/edit.go, internal/acceptance/edits_test.go

## 2027-01-01 21:04 — A name with a dollar sign reaches the program as it is
- **Found**  If systemd has started the engine, `systemd-run` of version 259 puts the values of variables into the name of the file. `cost ${HOME}.txt` and `100$$.txt` were not opened. Tried on a private bus with a stand-in for the user manager.
- **Done**  Pass `--expand-environment=no`, and go without it where the version does not know the option. Those before 254 never expand a scope.
- **Result**  The test with a stand-in for both versions fails without the correction. The other tests of the desktop passed.
- **Files**  internal/desktop/open_linux.go, internal/desktop/open_linux_test.go

## 2027-01-01 21:04 — A file that goes away beside a mount is no error of the folder
- **Found**  Since the folder above a mount is read without asking the mount, one file that was deleted between its name and its attributes failed the whole list. With a program that made and deleted lock files there, 190 of 300 lists failed, and none of an ordinary folder.
- **Done**  Leave out what has gone, as the local backend does. The check whether the folder itself is still there stays.
- **Result**  The new test fails without the correction. Both tests beside a mount passed.
- **Files**  internal/rcl/listing.go, internal/rcl/beside_volumes_linux_test.go

## 2027-01-01 21:05 — An old handle of a folder works for as long as somebody can have it
- **Done:** A folder on a Mac that loses its list gets another handle, and the old one went after two minutes without a question. So a shell that stood there was told "Stale NFS file handle" after the next outage, and a program that had copied a large file could miss the next name without an error. Now none goes because it is old: a folder keeps the first one and the last 32 others.
- **Result:** two new tests fail on the code before, and the one for the limit too, which had 70 handles; the whole package passes with the race detector on Linux.
- **Files:** `internal/volume/nfsfront/{handles,list}.go`, `handles_renew_test.go`, `docs/design/volumes.md` (section 12)
- **Next / open issue:** none.

## 2027-01-01 21:05 — A mount is over when the folder below it is gone too
- **Done:** After `umount NAS && rmdir NAS`, or when the disk with the folder is away, nobody can ask the folder any more whether something is mounted on it. That counted as "still mounted" for ever: the volume could neither be mounted nor unmounted until the engine was started again. Now these two errors say that nothing is there.
- **Result:** the new test fails on the code before, for both errors. That a deleted folder and a dead disk answer like this was read in the sources of HFS+ and of the kernel.
- **Files:** `internal/volume/nfsfront/mounted.go`, `front_test.go`, `internal/volume/place_darwin_test.go`, `docs/design/volumes.md` (section 12)
- **Next / open issue:** `TestCoverOfAFolderThatIsDeleted` has to run on a Mac: nobody has read what APFS says.

## 2027-01-01 21:05 — A program signs in to a Google endpoint of its own again
- **Done:** A connection with `client_credentials` and another `endpoint` was refused with "nobody has signed in", because the values that the guard fixes for the backend did not have that option. It never falls back to the account of this computer, so it may open, also beside an empty key file.
- **Result:** three new cases fail on the code before; `env_auth` beside it is still refused.
- **Files:** `internal/rcl/guard.go`, `gcloud_test.go`
- **Next / open issue:** none.

## 2027-01-01 21:05 — A late mount is about this computer and not about the server
- **Done:** While nobody knew whether a late mount was there, `filebridge mounts` and the screens said "Waiting: the server does not answer". They say now what macOS has not done. After the mount has gone, the reason does not say any more that it may still be there.
- **Result:** the new test fails on the code before, in both places.
- **Files:** `internal/volume/{service,mount}.go`, `service_test.go`
- **Next / open issue:** none.

## 2027-01-01 21:10 — A save that waits for the end of a pause says so
- **Found**  During a pause for everything, the line of an open file and `filebridge edits` said that a save was on its way to the server. The list of files that were not sent named the pause already.
- **Done**  An edit gives the pause as the reason before all others, as the volumes do. The times of the four entries above are corrected by up to four minutes.
- **Result**  A play-through with the built program showed the wrong words for as long as the pause lasted. The new test kills the engine during the pause and passes.
- **Files**  internal/engine/edits.go, internal/acceptance/edits_test.go

## 2027-01-01 21:13 — Find the temporary file of a small file again, and go on beside what is not ours
- **Done**  A new small file can get a temporary name that the next try knows. A complete one with exactly this content gets its name. Half of one, a file of somebody else, a folder or a link stays as it is, and the file gets a fresh name. So it does where a server cannot refuse a name that is taken: FTP, SFTP servers without the word for a new file, and WebDAV servers that refuse the condition. In an encrypted folder the complete file is opened first, because two encryptions of one content are never alike.
- **Found**  The draft stopped for good at half of a file, and made no file at all at servers without such a guard. Both were shown with tests before the correction.
- **Result**  The tests of new and planned files passed with the race detector on a disk, OpenSSH, Samba, FTP and WebDAV, also with a lost answer and a name taken in the last moment.
- **Files**  internal/queue/files.go, internal/rcl, internal/rcl/transfer, internal/engine/sealed.go and through.go
- **Next**  The steps of a vault use it.

## 2027-01-01 21:13 — Finish a new vault and every step in one after a cut in the middle of a small file
- **Found**  (1) If the engine or the line ended in the middle of a small file, a new vault could never be finished, and a deletion or a new file in a vault failed at every later try. That was only in the draft. (2) In the published steps, a proven copy was deleted from its preparation folder if somebody took its long name in the last moment, and the copy then failed with path_not_found. (3) Also published: after a crash during a rename to a long name, the next long name left an entry with only a name, which the apps show and can neither open nor delete.
- **Done**  Each file of a new vault has up to 32 temporary names that follow from its plan. A half stays and the next try goes on beside it. Unknown files, other content and a file whose turn has not come still stop the creation. The file with a long name and the content of an empty file are made beside the new entry and come into it with one rename, so nothing unfinished is ever in an entry.
- **Result**  The model ends the engine in the middle of each small file too, on a server that refuses a taken name and on one that does not, and gives everything another long name afterwards. A real engine was killed with nothing, half and all of each file of a new vault on WebDAV, and in an encrypted folder. Before the corrections 62 moments failed for good. The vault package and the engine tests about writing in vaults passed with the race detector.
- **Files**  internal/rcl/vaults, internal/acceptance/new_vault_shutdown_test.go and docs/design/cryptomator.md

## 2027-01-01 21:13 — Read the vault of a test through the layer that encrypts it
- **Found**  In the runs inside an encrypted folder, the vault tests made and read their vault past that folder. On a Mac, TestKilledInAVault read the trash while the engine was tidying it after a restore, and took the missing folder for a fault.
- **Done**  Make and read the vault through the adapter that knows the outer key. Only in the trash, and only while a transfer can still be tidying, something may be gone that was in the list right before. Check that the test has really opened its vault.
- **Result**  The reader fault was repeated with a folder that comes and goes, and is gone. TestVaultThroughItsWholeLife and TestKilledInAVault, on this computer and over SFTP, passed in an encrypted folder with hidden and with readable names.
- **Files**  internal/acceptance

## 2027-01-01 21:13 — Keep a lower limit for tests side by side on a Mac
- **Done**  TestMain sets its limit before it reads the flags, so a caller can set a lower one. The group with real mounts on a Mac uses 8.
- **Result**  Before, 8 was turned into 32. Whether that was why an engine missed its start on the Mac has to be seen in its next run.
- **Files**  internal/acceptance/engine_test.go and scripts/test.sh

## 2027-01-01 21:13 — Record what the external Cryptomator client has confirmed
- **Done**  M125 and M133 are complete after the round trip with Cryptomator CLI 0.7.1 in both directions. P28, M39 and M124 stay partial, with what is missing. The test references name the new restart and interruption tests.
- **Result**  The sums are 69 complete, 200 partial, 37 by form only and 243 missing. TestCoverage passed.
- **Files**  docs/coverage.md and docs/coverage-tests.md

## 2027-01-01 21:14 — The screens say it too when a Mac has not mounted a folder
- **Done:** A folder of which nobody knows whether it is mounted was "Waiting: this computer cannot show servers as folders" on the screens, beside others that work. Now they say that this computer has not mounted it as it should.
- **Result:** the new line in the test fails on the text before; typecheck, lint and all 1,984 tests of the screens pass.
- **Files:** `ui/src/screens/connections/volumeWords.ts`, `volumeWords.test.ts`
- **Next / open issue:** none.

## 2027-01-01 21:14 — A Mac test deletes the folder right after the unmount
- **Done:** `TestMacSomebodyElseUnmounts` has a third case, `umount` and `rmdir` in one command, which is what the front has to notice without the folder.
- **Result:** only vetted here, because it needs a Mac.
- **Files:** `internal/volume/nfsfront/front_darwin_test.go`
- **Next / open issue:** it runs with the mounts of the Mac job in the CI.

## 2027-01-01 21:18 — A mount that goes at once does not end the guard of the others
- **Done:** The engine sends the socket of each mount to its guard. If the mount had gone before its line was sent, the socket was closed, and the engine ended the guard: the raw access of Go to a closed file fails with an error that is not `os.ErrClosed`, so the exception for that never counted. Until the next guard was there, nobody would have answered for an engine that crashes. The error is now `os.ErrClosed` where it is made.
- **Result:** the new test fails on the code before, with another process as the guard. `TestGuard` could fail like that too, with "connection refused", because its end closes the sockets while lines are on their way.
- **Files:** `internal/volume/nfsfront/{guard_unix,keeper}.go`, `guard_test.go`
- **Next / open issue:** none.

## 2027-01-01 21:18 — Nobody hears that a mount is there when its folder was just let go
- **Done:** The raw access of Go to a closed file fails with an error that cannot be compared with `os.ErrClosed`. The folder below a mount now says `fs.ErrClosed` after its end, as on Linux, and the front takes that for a mount that has gone. Before, whoever looked in that moment heard that it is still there, and a mount was taken for done.
- **Result:** the new test fails on the code before. The two calls of macOS were only vetted here.
- **Files:** `internal/volume/own_darwin.go`, `place_darwin_test.go`, `internal/volume/nfsfront/mounted.go`, `front_test.go`
- **Next / open issue:** `TestOpenOwnOnAMac` has to run on a Mac.

## 2027-01-01 21:20 — A name on a Mac is free two seconds after its last program
- **Found**  NFS has no close, and the front kept each reader for ten minutes. For the core that was a program which still had the file open, so an edit could not send its next save there although everything had been sent. That happened after a read before the save, after a read in another folder of the same server, and after a read of what was just on its way.
- **Done**  The core tells the front when the content of an open file has come to this computer (`Access.Here`), and then an unused reader is closed after two seconds. Readers are closed beside the lock of the front, because that can have to wait for whoever writes the file, and the end of a mount waits for them. An answer about an edit waits up to five seconds for the folder.
- **Done**  The log says how long a program had to wait for an answer. Three programs on a busy Mac got none within 24 seconds while 32 groups of tests with real mounts ran side by side. Now it is eight, with the same cases and time limits.
- **Result**  The three tests with an NFS client, a server and the real queue fail without the change and pass with it. So do the waiting answer and the FUSE acceptance test, which takes no refusal any more on a Mac. Packages of the front, the core and the editor passed, those of the front with the race detector. The native run on a Mac is pending.
- **Files**  internal/volume/nfsfront, internal/volume/writer.go, internal/edits/answer.go, internal/acceptance/editsmore_test.go and scripts/test.sh

## 2027-01-01 21:23 — What is left of a sent save does not hold the place of the next one
- **Found**  Right after a start the queue can send a save before the volumes and the edits listen. Its row stayed until the next start. Every later save then asked about a change at the server that nobody had made, and "Use mine" answered for ever that the file was in use in a mounted folder. The random model found it with the queue alone at work for some seconds. In the engine that gap is a few milliseconds. The same words were shown if another copy of the file had the save.
- **Done**  The edits tell the volumes at their start of every save that was sent already. The message names the other copy too. The model also empties copies and takes them away, and answers right after another save.
- **Result**  The new test fails without the correction. Eight of 150 random scenarios failed with the code from before the first of these corrections. 600 others passed with all of them.
- **Files**  internal/changes/edits.go, internal/edits, internal/queue/edits_test.go, internal/queue/edits_model_test.go

## 2027-01-01 21:23 — Another program changes a vault at the same moment, or while the engine is gone
- **Found**  In the published steps: (1) If an app took a long name while a folder, a link or a file was on its way to it, both were in one entry, and nobody could open either. (2) If a move to a long name was interrupted and the queue only asked how it had ended, an entry with only the name stayed for good, and the next move found the name taken. The same was left when an app had moved the thing away. (3) An entry without a name kept the folder of its operation in the trash for ever.
- **Done**  After a rename into a prepared entry, look whether anything else is there. Then ours goes back and the name counts as taken. What was prepared for a move goes as soon as it is certain how that has ended.
- **Result**  All 44 steps of the model, with short and long names, met up to nine changes by an app at every question and request, and the same while the engine was gone: about 8,000 runs. No content was lost, doubled or out of reach, in the vault and in its trash. If an app also gives the folder another name after a crash, an entry with only a name can stay. filebridge shows it as broken and can delete it.
- **Files**  internal/rcl/vaults/move.go, trash.go, upload.go and meddling_test.go, docs/design/cryptomator.md

## 2027-01-01 21:24 — Delete nothing that an app saves while a folder is deleted for good
- **Found**  To delete a folder for good, filebridge first looks for everything that could keep it, and then brings its places into the trash. In a vault with 10,000 folders that takes half a minute. What an app saved there in the meantime, because it still had the folder open, was deleted without a word. This is in the published steps, and the model lost the file at 9 of 25 moments. Also, if the engine ended in between and the folder then had to stay, a part of it was left in the trash and led nowhere.
- **Done**  When all places are in the trash, where no app finds them, each is looked at once more before the first one is deleted. If there is anything new, saved anew or foreign, all of them go back, the outer ones first, and nothing was deleted. The next engine finds what is in a folder that is in the trash already.
- **Result**  An app saves eight kinds of files at each of 31 moments, and our engine ends at each request after that: nothing is lost and nothing leads nowhere. The whole life of a vault passed here on a disk, with both Sambas and over WebDAV. ProFTPD and vsftpd are not on this computer.
- **Files**  internal/rcl/vaults/erase.go and meddling_test.go, docs/design/cryptomator.md
- **Next**  It costs one more list for each folder and for each file with a long name. Measure that with a large vault on a slow line.

## 2027-01-01 21:26 — The list names what programs have left beside a copy
- **Found**  An editor can leave a backup that can be read beside the copy of an encrypted file. "Stop editing" named it. Nobody heard of it if the edit ended by itself, or because the server had a newer version or "Use theirs" was chosen.
- **Done**  `GET /v1/edits` has these files in `left`, and `filebridge edits` names them. Nothing of them is deleted.
- **Result**  The new test, the API tests and the type check passed.
- **Next**  The screens show neither these files nor the folders that no edit has.
- **Files**  internal/edits/edits.go, internal/wire/edit.go, cmd/filebridge/edit.go, ui/src/engine/types.ts

## 2027-01-01 21:30 — `filebridge edit` leaves the copy of another window alone
- **Found**  If a file was open in a program and somebody edited it at a terminal too, the command deleted the copy at its end, and the window had nothing to save into. If a program still held the copy, the command waited without a word, and its last line said that the save was being sent.
- **Done**  The command ends only an edit that was not there before. Otherwise it waits until the engine has looked again and the server has everything. It says what it waits for. `filebridge open` keeps an older copy too if no program starts.
- **Result**  A run with the built program showed both. The new test and the other tests of these commands pass.
- **Files**  cmd/filebridge/edit.go, internal/edits/edits.go, internal/acceptance/edits_test.go

## 2027-01-01 21:31 — Two engines in one vault
- **Found**  When two calls made the same new file with a long name, one of them took the preparation folder of the other away, and that failed with an inner path of ours. Two installations shared that folder too. Published: if a folder got its place between two questions about it, the answer was that it is damaged.
- **Done**  The folder belongs to one connection. A call that has lost it tries again, and says that the name is taken if it is by then. A folder is asked for its id once more before it counts as damaged.
- **Result**  Two engines with the same ids worked in 6,000 random orders with the same names, on a server that refuses a taken name and on one that does not. No content was lost or doubled. Two new vaults in one folder never mixed: in 60 orders, one or none got ready. If two engines take away the same thing with a long name at the same moment, an entry with only its name can stay in the trash.
- **Files**  internal/rcl/vaults/steps.go, folders.go and engines_test.go

## 2027-01-01 21:32 — A large write on a new connection holds up nobody else
- **Found**  After a few seconds without an answer, the NFS client of macOS comes with a new connection and sends everything again that is still open. If the first of that was a write of more than 64 KiB, the server read nothing behind it until that write was done. The other programs heard ETIMEDOUT. That fits what three of six programs saw on a busy Mac.
- **Done**  A right handle makes a connection known at once, and not only the first good answer. The handler says so without asking anybody. Calls with a wrong handle keep the limits of a stranger.
- **Result**  The new test had no answer to a look and a rename behind such a write, and has both now. The packages of the server and the handle tests of the front passed with the race detector. The native run on a Mac is pending.
- **Files**  internal/nfs3/server.go, internal/nfs3/proto.go and internal/volume/nfsfront/handles.go

## 2027-01-01 21:38 — "Not sent yet" does not say that the servers have everything while an open file waits
- **Found**  Saves of files that are open in a program are left out of the page "Not sent yet", because they are decided below the panes. If nothing else waited, the page said "The servers have everything" with a green sign. The icon in the tray and its notifications count these saves and lead to this page.
- **Done**  The page says how many of them are not at the server, and leads to the panes.
- **Result**  The new test fails without the correction. The tests of this page, the type check and lint passed.
- **Files**  ui/src/screens/unsent/index.tsx, ui/src/screens/unsent/unsent.test.tsx

## 2027-01-01 21:40 — A save that is only in its copy is in no list of sent files either
- **Found**  `filebridge unsent` and the page "Not sent yet" know only what was taken for sending. They said that the servers have everything while a save was only in the copy of an open file, because this computer had no room for it or the copy was only to read.
- **Done**  Both ask the edits too and name such files.
- **Result**  The test with the built program fails without the correction, and the tests of the page and of these commands passed.
- **Files**  cmd/filebridge/unsent.go, ui/src/screens/unsent/index.tsx, internal/acceptance/editsmore_test.go

## 2027-01-01 21:40 — Keep a proven copy when its long name is taken and the next one is short
- **Found**  Published: an upload gets its inner name before its long one. If somebody took the long name right then and the queue chose a short one, the copy counted as damaged, was left behind, and the whole file was sent again.
- **Done**  Look for the copy under both of its names, as a replacement does already. The list of tests names the new ones about other programs and two engines.
- **Result**  The test failed before and passes for a long and a short next name. The race tests of the vault package (205 s), of new files, of resuming and of sign-in passed, and so did the policy checks. Vet is clean for Linux, macOS and Windows.
- **Files**  internal/rcl/vaults/upload.go and trouble_test.go, docs/coverage-tests.md

## 2027-01-01 21:47 — A lock for the counters of a test with two requests at once
- **Found**  Two requests at once changed the counters of a test of sealed uploads, and the race detector stopped the tests beside it too. **Done**  A lock guards them.
- **Files**  internal/rcl/transfer/turned_test.go

## 2027-01-01 21:47 — Two tests that failed by chance
- **Found**  On Windows, a file could not be replaced because the web server of the test had not closed it yet, although the client had its last byte. On Linux, two requests at once changed the counters of a test of sealed uploads, and the race detector stopped the tests beside it too.
- **Done**  The test waits for its web server before it replaces the file, and a lock guards the counters.
- **Result**  Both passed several times with the race detector. Windows vet passed, and the native run there is pending.
- **Files**  internal/rcl/transfer/open_test.go and internal/rcl/transfer/turned_test.go

## 2027-01-01 21:51 — A new vault only in a folder that is really empty
- **Done**  The test about files of others also has a folder with only our trash in it, and one with only an unfinished copy. Both look empty in a list, and nothing in them could be put back or deleted once there is a vault.
- **Result**  Both were refused already, and nothing in them changes. All tests of the engine about vaults passed with the race detector (502 s). Vaults inside encrypted folders, on both Sambas, over WebDAV, in mounted folders and in an editor passed with the program itself.
- **Files**  internal/engine/newvault_test.go
- **Next**  The job with the external Cryptomator client, ProFTPD and vsftpd, macOS and Windows have to run again.

## 2027-01-01 21:54 — A copy that is still there is not called deleted
- **Found**  If nobody could delete the copy at the end of an edit, the screens and the command said that it was deleted, and named it among the other files. On Windows that is so for every program that shows the file and lets nobody delete it. A vault could be locked then, with its file still readable here.
- **Done**  On Windows such a program counts as one that has the file open: the edit does not end, and the vault is not locked. If the copy cannot be deleted for another reason, the answer names it in `copy`, and the words say that it is tried again.
- **Result**  The tests with a folder in which nothing can be deleted, and those of the screens, passed. `go vet` for Windows and macOS is clean.
- **Next**  The test of a file that another program holds (`TestIsHeld`) has to run on Windows.
- **Files**  internal/edits, internal/wire/edit.go, cmd/filebridge/edit.go, ui/src/screens/files/EditLines.tsx, scripts/test.sh

## 2027-01-01 21:56 — The Windows test of a busy engine file holds the file in another way
- **Found**  On its first native run, the test could read the file that it held for itself, so it never met the busy file that it is about. Why Windows allowed that is open. The program itself is as it was.
- **Done**  The test opens the file for reading and writing and lets nobody else in, as an older test does that passes there. It says now whether Windows still opens the file, and whether somebody else has closed its handle.
- **Result**  Windows vet passed. The native run is pending.
- **Files**  internal/home/home_windows_test.go

## 2027-01-01 22:07 — A program at work keeps its handle of a folder, also in a busy one
- **Found**  While somebody reads a file in a folder, all its old handles count as in use, because the client does not say with which one it asks. After 33 times without a list, the oldest went although a program was going from name to name with it. That program would have left the next names out.
- **Done**  The front notes when the client has last come with each handle. If all count as in use, the one goes that was used the longest time ago. There are still 32 at most, and the first one always stays.
- **Result**  The new test fails without the change. The tests of handles, lists and folders passed with the race detector.
- **Files**  internal/volume/nfsfront/handles.go, internal/volume/nfsfront/list.go and docs/design/volumes.md

## 2027-01-01 22:11 — A Mac saves while its server wants a code, and a folder that comes back in a test
- **Found**  In the run on a real Mac, an edit could save right after a program in the folder (14 seconds in place of more than 120), and six programs at once got all their answers. Two other tests failed. One let a program on a Mac only look at the folder while the server wanted a code, and the last list answered that, so nobody asked the server. In the other one, rclone made the folder of a file again over FTP in the moment in which its disk was away.
- **Done**  The program on a Mac saves there now, as on Linux. The other test takes such a folder away and says so.
- **Result**  Both passed on Linux. The native run is pending.
- **Next**  An upload should never make the folder again in which its file is meant to go.
- **Files**  internal/acceptance/codes_test.go and internal/queue/server_test.go

## 2027-01-01 22:17 — A test waits through the moment in which the server replaces a file
- **Found**  A program of a test looked whether a file is at the server and then read it. In between, the server had taken the old one away, and the new one had not its name yet. **Done**  It asks again then.
- **Files**  internal/acceptance/volumeopen_test.go

## 2027-01-01 22:22 — A reader that rests gives up the name of a file, and not its content
- **Found**  Since a name on a Mac is free two seconds after its last program, a reader was closed then, and its content went. A program that had read the first part of a file which had just been saved, and made a pause, got the rest from the server. If somebody else had saved as many bytes in the same second, it had a mix of two versions without an error: 12 KB of the one and 52 KB of the other. Without the server it got an error, and so it did when the file was deleted in the folder or replaced at the server. Before, the reader stayed for ten minutes.
- **Done**  The front tells the core that nobody has read for two seconds (`File.Rests`, in place of `Access.Here`). If all who read a file rest, and nothing of it is left to send, its row goes, and with that the name. The open files keep the content until they are closed. When a file is deleted, whoever has it open goes on with the same reader.
- **Done**  A reader that the client had given up before it was open was closed with the lock of the front. That can have to wait for whoever writes the file, and the whole folder waited with it. After the end of a mount, a late read opens nothing any more.
- **Result**  The new tests fail on the code before, and the three for a free name hold as they were. All of the core and of the front passed with the race detector. Four tests show what becomes of an answer that waits for a folder: given twice, given up, and with a save on either side meanwhile. They needed no change.
- **Files**  internal/volume/{writing,writable,writer}.go, internal/volume/nfsfront/{read,write}.go and docs/design/volumes.md
- **Next**  The mounts of the Mac job have to run on a Mac.

## 2027-01-01 22:23 — A program that does not answer holds up no edit and no vault on a Mac
- **Found**  On a Mac the engine asks every program of the user whether it has a copy open for writing, and one that did not answer counted as a yes. A program with a file at a silent server of another product does not answer for as long as that is so. Until then no edit could end and no vault could be locked, and the message said that a program still had the file open.
- **Done**  The question has a third answer: nobody can say it. Then the edit ends, and the copy stays in its place until all programs have answered. What such a program saves later is found, and the edit is back. The copy is named at the end and, after two minutes, in the list of what is left. A vault with such a copy asks before it is locked, and can be locked anyway. Linux and Windows ask about the file, so nothing is different there.
- **Result**  The new test with a program that does not answer fails with the old rule. The tests of edits, of the questions to programs and of a vault with an open copy passed on Linux, with the race detector where programs are asked. `go vet` is clean for the three systems.
- **Next**  On a real Mac, a program with a file at a server that is silent has to show it.
- **Files**  internal/volume/nfsfront/looks.go, internal/volume/nfsfront/programs_darwin.go, internal/edits, internal/engine/vaults.go, docs/design/browser.md

## 2027-01-01 22:23 — A connection stays while its files are open in programs
- **Found**  A connection could be deleted while one of its files was open in a program. The next save had nowhere to go, and the message had the bare id of the connection in it.
- **Done**  Such files hold the deletion up, also with force, as folders, jobs and unsent files do. The answer says how many there are, and the dialog leads to them. If an old window saves something after all that, its line says that the connection was deleted, and the only answer is to keep the file on this computer.
- **Result**  A run with the built program showed the fault, and the new test fails without the correction. The tests of the dialog passed.
- **Files**  internal/edits/edits.go, internal/engine/volumes.go, ui/src/screens/connections/index.tsx, docs/design/browser.md

## 2027-01-01 22:25 — Delete a folder of a vault for good only with a proof that it is still the same
- **Found**  An app on another computer that still has the folder open could lose files, also in the steps of today. (1) It takes a subfolder out to where it lives on, and its place was deleted, because only what was new kept a folder and not what was missing. (2) It makes a subfolder anew under the same name, and nothing led to that one afterwards. (3) With several folders in one erase, it moves an old file into a later one. (4) After a crash only times told what is new, and a file that is moved has an old one. (5) After a crash while places were deleted, half a folder could be taken back as if it were whole. (6) If a place could not go back, putting the folder back brought only its entry. (7) After an interruption, a folder that had to stay could never be put back, although nothing of it was gone.
- **Done**  Before the first place moves, a file beside the entry says what was in each of them. All places go out of reach, are read once more and compared, and the vault is searched again for other entries. Only then does one rename say that deleting has begun. Everything else goes back, and the queue hears that nothing is gone. Putting a folder back brings its places first.
- **Result**  An app does 13 things at any moment while up to two engines end at any request, and the folder is deleted or put back: nothing is lost. Before, 8 of 8 tried things lost something. A missing, cut or foreign record, a server without times or with new ones after each rename and a refused rename keep everything. The whole life of a vault passed on a disk, with both Sambas and over WebDAV.
- **Files**  internal/rcl/vaults/erase.go, erase_folders.go and erase_others_test.go, internal/queue/erase.go and files.go, docs/design/cryptomator.md
- **Next**  Each erase searches the vault twice. Measure that with a large vault on a slow line. A program on the server itself that still has a file open can write into it after the last look.

## 2027-01-01 22:31 — Keep what an app saves under a long name that something has just left
- **Found**  Published: when something with a long name goes elsewhere, its entry has only the name for a moment, and an app takes that for a free name. If it saved a new file there, and our engine ended right after that entry had gone into the trash, the next engine deleted it with the new file in it. Also, if an app took both the new and the old long name of a folder in the same moment, the answer was that the name is taken, and the next try would have moved what the app had made.
- **Done**  What goes away is called by where it was. Whoever deletes that folder in the trash, also after a crash, looks into it and brings back what is not ours. The second case is an error that says to look at both places.
- **Result**  The model lets an app act and our engine end up to eight requests later, in about 27,000 runs, and lets an app take old names too. Before, a new file was lost in 88 of them. In 6,000 orders of two engines, one of them also ends at a random moment in up to half: nothing is lost or doubled.
- **Files**  internal/rcl/vaults/steps.go, move.go, meddling_test.go, engines_test.go and trouble_test.go, docs/design/cryptomator.md

## 2027-01-01 22:32 — A new vault in a folder that Finder has opened
- **Done**  `.DS_Store`, `._…`, `Thumbs.db` and `desktop.ini` do not keep a vault from being made, and they stay where they are. They can also come while it is made. A folder or a link with such a name still does. Whatever is in the way is named in the answer.
- **Result**  Both new tests failed before. The tests of new vaults in the vault package and in the engine passed.
- **Files**  internal/rcl/vaults/create.go and create_test.go, internal/engine/newvault_test.go, docs/design/cryptomator.md, docs/coverage-tests.md

## 2027-01-01 22:37 — The icon counts a save that only an open copy has
- **Found**  The icon knew only of saves that the queue has. If a copy that was only to read was changed, if a copy was empty since its last save, or if this computer had no room for a save, the icon said that all is well. `filebridge unsent` also took a file that was not fetched yet for one with a save.
- **Done**  The icon asks for the open files and hears of their changes. Such a save is in the same number as the others, and its line leads to the same page. A save that the queue has too counts once. A copy that is gone is not in the number, because the server has all of it.
- **Result**  The new tests of the menu and of the events fail without the correction. A test with the real program and a desktop of its own changed a copy to read, and the icon said "1 file could not be sent".
- **Files**  internal/tray, internal/wire/edit.go, cmd/filebridge/tray_linux_test.go, docs/design/tray.md

## 2027-01-01 22:37 — The screens show what is still on this computer from files that are not open any more
- **Found**  Backups that programs have left beside a copy, and folders with copies of which nobody knows the place, were only named by `filebridge edits`.
- **Done**  They are below the open files, with their paths. If the engine has a desktop in front of the person, "Show in folder" opens the file manager there. The engine shows only what its own list names, and nothing is deleted from there. A copy that could not be deleted at the end is in the list until it goes, and the page hears of that.
- **Result**  All tests of the screens, the type check and lint passed. So did the pages with the fake engine in Chromium in two widths, and the whole way of an edit with the real engine: a backup was left, shown in its folder, and gone from the list after somebody had deleted it.
- **Files**  ui/src/screens/files/Leftovers.tsx, internal/engine/edits.go, internal/api/edits.go, internal/edits, docs/design/browser.md

## 2027-01-01 22:43 — The S3 server of the tests asks about one request after the other
- **Found**  37 functions of tests count or note the requests of this server without a lock, and two requests at once made the race detector stop a test and those beside it. Eight more do so at the SSH server.
- **Done**  `Fail` calls its function for one request after the other, and a function that a request before has ended is asked nothing more. `FailAtOnce` is for those that wait: for another request, for the body of their own, or to be a slow server. Eleven use it. Two of them wait for the body of an upload, whose last bytes come only after other requests, and they have a lock of their own now. So have four at the SSH server. The other four have one client that sends one request after the other.
- **Result**  Without the order, the new test counted 5 of 40 requests and had a race. The packages of both servers, all of the transfer tests that use them, the links and the engine passed with the race detector. So did the acceptance tests with a bucket, without it.
- **Files**  internal/s3test, internal/rcl/transfer, internal/rcl/look_test.go and internal/acceptance/objectfaults_test.go

## 2027-01-01 22:46 — A test says what holds a mount that does not end
- **Found**  At GitHub, a mount was not over 20 seconds after it had been unmounted, once, after 200 programs had waited in it. Here it ended in 24 of 24 runs, so the cause is open.
- **Done**  If that happens again, the test names the requests without an answer, the programs that still use something of the mount or have it in a table of their own, and what every part of the program does.
- **Files**  internal/volume/fusefront/memory_linux_test.go

## 2027-01-01 22:48 — The test of the icon gives Windows time for the next engine
- **Found**  The test let the icon wait 0.15 seconds for the next engine. On Windows, the file of that engine took longer once, and the icon went, as it should. With a pause of 0.2 seconds the same failure comes here too. The program itself waits two seconds there, and ten elsewhere.
- **Done**  On Windows the test waits a second. **Result**  The package passed with the race detector on Linux, and Windows vet passed. The busy file of the engine is held now in its native run.
- **Files**  internal/tray/core_test.go

## 2027-01-01 22:51 — A test waits until the queue has tried to delete the parts of a cancelled copy
- **Found**  The test looked for a warning right after the cancel, and the queue had sometimes not tried yet. It failed once on a Mac, and 6 times in some 160 runs here.
- **Done**  It waits for the first try. **Result**  No failure in 161 runs.
- **Files**  internal/queue/half_test.go

## 2027-01-01 22:51 — What readers keep makes room for what programs save
- **Found**  A reader that rests keeps the content of a file for ten minutes after the last read, and that counted as taken room of the spool. So on a Mac, files that had been sent and looked into could be a full disk for the next ones, as it was before a name became free after two seconds.
- **Done**  The server has such a content too. It does not count against the room that programs are told, and goes when there is none left, the one that has rested longest first. Whoever reads on there gets an error, and never the rest of another version. What is not at the server yet stays, and so does what was deleted and can be put back, as long as this is enough.
- **Result**  The new test had 2 bytes of room and a full disk before, and has 22 and a saved file now. All of the core passed, and 200 scenarios of its model with readers that rest and a full spool, with the race detector. The test that counts the files of a mount goes by their names now, because one of another test can go meanwhile.
- **Files**  internal/volume/{writer,writable,overlay}.go, write_rests_test.go, nfsfront/read_here_test.go and docs/design/volumes.md

## 2027-01-01 22:53 — An upload does not make its folder again when a disk has gone
- **Found**  Over FTP and WebDAV, rclone makes the folder of a file before it sends the file, and over FTP, SFTP and WebDAV once more before the file gets its name. If the disk of the server went away in that moment, the folder was made on the disk below, and was in the way when the disk came back.
- **Done**  Uploads leave that step out. Over FTP the file is sent and renamed with the calls that rclone makes after it. The WebDAV client answers that one request itself. SFTP gets the simple rename after a look at the new name. No code of rclone was copied. The test of a disk that goes away needs no exception any more.
- **Result**  The new test shows the folder made again on FTP and WebDAV without the correction, and passes with it on all three. With a longer moment without a disk, the test with the real queue found the folder made again in 2 of 48 runs before, over SFTP and FTP, and in none after. The tests of uploads and the real backends with the race detector passed.
- **Next**  Connections that rclone itself opens through others, such as `union` and `chunker`, and moves of whole folders still make the folder above. The native runs on a Mac and on Windows are pending.
- **Files**  internal/rcl/infolder.go, internal/rcl/lost.go, internal/rcl/transfer, internal/queue/server_test.go, docs/design/engine.md

## 2027-01-01 22:55 — Tests that fail by chance are looked for, and not waited for
- **Found**  In each of the last whole runs, two or three tests failed that had passed for days. Each of them was a moment in the test itself: a look before something had happened, or a limit that one slow computer needed longer for.
- **Done**  `scripts/repeat.sh` repeats the tests of packages for some minutes, in another order and on another number of processors each time, and lists what has failed, how often and with what words. In the CI the same runs by hand for 14 groups on the three systems (`-f repeat=35`), and nothing else runs then.
- **Result**  A test that fails one time in four was named with its words after 70 rounds. The first run at GitHub is pending.
- **Files**  scripts/repeat.sh, .github/workflows/ci.yml and README.md

## 2027-01-01 23:03 — Why a folder of a test did not go away at GitHub
- **Found**  "The front has ended" was not true within 20 seconds, once, in the part for people. The test of the icon runs beside it in a world of its own, and that began only when Go had built the test: by the times in the logs within the two seconds in which the other test had its folder mounted. A new world begins with copies of all mounts, and a mount ends only when its last copy does, here 153 seconds later.
- **Result**  Shown here: with another world that begins at that moment, the same test fails with the same words, and the list of whoever holds the mount names it. It is no fault of the program.
- **Done**  At GitHub, the world of the icon begins at once now, before anybody has mounted anything, as that of the part mounts does. The repeated tests have a group with mounts as people have them.
- **Files**  scripts/test.sh and .github/workflows/ci.yml

## 2027-01-01 23:03 — Empty the trash of a vault in one go, and the real queue in a vault that ends anywhere
- **Found**  Published: *Empty the trash* with folders of a vault that were deleted one after the other left many of them. Each has a step of its own, and while one searched the vault, another one took folders away that it had just found. Of eight folders, one to three stayed with an error in the published code, and two to six before this entry. Also, if two deleted folders lead to the same one and the first one had to stay, the shared one could go with the second.
- **Done**  In one vault, one step at a time deletes folders for good. A list that was not read to its end is asked for again, and if a folder has gone in between, the whole search begins anew. What a folder that stays leads to stays too. Places that an earlier version has taken away keep their folder.
- **Done**  The queue model itself cannot go through a vault: it follows the content of each file by its place at the server, and there every place is another one. So the real queue, with its database and the real layer, does everything that it can in a vault on a disk, and the engine ends at each of the 158 calls that change something. The next one goes on with what is in the database.
- **Result**  All 158 moments end like a run without an interruption. The empty folder of an operation can stay with its id, as on every server. In a normal run every 19th moment is tried, and all of them with FILEBRIDGE_MODEL_STEP=1, which takes a minute and a half.
- **Files**  internal/rcl/vaults/erase.go, erase_folders.go, vaults.go and their tests, internal/engine/vaults_ends_test.go and encrypted_test.go, docs/design/cryptomator.md, docs/coverage-tests.md
- **Next**  The job with the external Cryptomator client, ProFTPD and vsftpd, macOS and Windows have to run.

## 2027-01-01 23:19 — A new package is tried on all three systems in minutes
- **Done**  The repeated tests at GitHub take the names of packages, a pattern and whether something is mounted (`-f packages=`, `-f run=`, `-f mounts=true`), and run only these, on Linux, macOS and Windows. Until now, a whole run of two hours was the only way to hear whether something new works on a Mac or on Windows.
- **Files**  .github/workflows/ci.yml and scripts/repeat.sh

## 2027-01-01 23:25 — "Show in folder" finds a file whose name is not UTF-8
- **Found**  On Linux, a program can leave a file beside a copy whose name is not UTF-8. The list has another text for such a name, so "Show in folder" said for ever that the file is not there any more.
- **Done**  The engine compares with the text that its list has sent, and shows the real place. It still shows nothing else.
- **Result**  The test of an edit and its connection leaves such a file, and fails without the correction. The tests of the engine and the API passed, and `go vet` is clean for the three systems.
- **Files**  internal/engine/edits.go and internal/acceptance/edits_test.go

## 2027-01-01 23:25 — What is left does not hide the last action, and "Not sent yet" says only what it knows
- **Found**  The list of what is still on this computer stood above the line of the last action. With six files, or two in a narrow window, "Put back" was out of sight. "Not sent yet" said that the servers have everything while the open files could not be read, and while a folder was left that can have a save in it.
- **Done**  The list stands below the lines of the transfers. "Not sent yet" shows why it could not read the open files, and names such folders with a link to the files page. It says that the servers have everything only if it has read both lists and no such folder is left.
- **Result**  The new tests, two of them in Chromium in two widths, fail without the corrections. All tests of the screens, the type check and lint passed, and so did the whole way of an edit with the real engine in Chromium.
- **Files**  ui/src/screens/files/Lines.tsx, ui/src/screens/files/Leftovers.tsx, ui/src/screens/unsent/index.tsx, ui/src/engine/hooks.tsx, docs/design/browser.md

## 2027-01-01 23:33 — An open file counts when its connection leads elsewhere, and a readable copy is named without its alias
- **Found**  A connection with an open file could be led to another folder or server without a question. If a file with the same size and time was there, the next save replaced that one. And if a file of a vault was opened through an alias, its copy could not be deleted at the end, and the alias was deleted then, the vault was locked without a word about the copy.
- **Done**  Files that are open in programs are one more thing that such a change asks about, until somebody says that the same files are there. If the connection of a copy from an encrypted place is unknown, each lock of a vault names the copy, says that nobody knows where it is from, and goes on only with `--anyway`.
- **Result**  Both were shown with the built program before. The tests `TestWhatDependsOnAConnection` and `TestVaultCopyWithoutItsAlias` fail without the corrections.
- **Files**  internal/connection/change.go, internal/engine/core.go, internal/engine/vaults.go, internal/edits/edits.go, internal/wire/error.go, docs/design/connections.md, docs/design/browser.md

## 2027-01-01 23:34 — Every edit can be ended, and no save is lost beside a program that does not answer
- **Found**  If a change was only in a copy, and somebody deleted that, no answer worked any more: the edit, its connection and its vault stayed for ever. After the connection was deleted, a changed copy to read and an empty one offered answers that failed with the id of the connection. While a copy had its other name at the end, a lock did not know of it. If a second program saved the file in that moment, the next end deleted the first one unseen. And a copy that waited for a silent program was read as a whole every minute.
- **Done**  A change that nobody has any more becomes the question `missing`, which can be ended. If the copy comes back, its question does too. Without a connection, every save says so and can only be kept here, and an empty copy can also be ended. If a copy is empty, keeping it takes the save before that, as long as the server does not have it. Two files that have to stay both get names that people see. A copy is left alone as long as a program can write to it, and read again only when it looks different.
- **Result**  Each was shown by a run before, and the new tests fail without the corrections. The tests of edits with the race detector, the edits and vaults with the built program and all checks of the screens passed on Linux.
- **Next**  On a real Mac, a program with a file at a server that is silent has to show it.
- **Files**  internal/edits, internal/engine/edits.go, internal/queue/edits_test.go, ui/src/screens/files/EditLines.tsx, docs/design/browser.md

## 2027-01-01 23:38 — What half an hour of repeated tests has shown
- **Result**  15 groups on three systems ran again and again for 35 minutes. Five tests have failed, each for a reason in the test itself, and nothing in the program. The queue, the volumes, 21 smaller packages, the files on Windows and the queue there had none.
- **Found**  1. A wrong handle of a folder on a Mac was made with an "x" in front, and one in 256 true ones begins with that. 2. The log of the tests of the engine was read without its lock. 3. Two helpers took the strict transport that all share and left none, so the next test made one of its own. The program makes it at its start. 4. With one processor, all was deleted before the test had mounted a disk; the next part then said "a disk was emptied", and none was. 5. With one processor, the engine was done before the test had seen that it had begun, so nothing was ever paused.
- **Done**  All five, tried under what had made them fail: 300 times, in another order, or with one processor.
- **Also**  The tools for that put the tests onto the wrong disk twice: where something is mounted, and on Windows, where only the queue may have the second disk, because everybody may rename and delete there.
- **Files**  tests in internal/acceptance, internal/engine, internal/rcl, internal/rcl/transfer and internal/volume/nfsfront, scripts/repeat.sh and .github/workflows/ci.yml

## 2027-01-01 23:47 — A file without a size goes to WebDAV servers with its length again
- **Found**  Since uploads over WebDAV make no folder any more, a file of which nobody knows the size went out without a length to every kind of server. Nextcloud, SharePoint, Infinite Scale and unknown ones got that too, although rclone keeps such a file on this computer first for them. A server that wants the length answered 411, so the copy never worked.
- **Done**  The target for WebDAV streams only where rclone does.
- **Result**  `TestSources` copies such a file to a server that refuses it without its length. It failed with 411 before, and passes now. Real servers of these kinds were not tried.
- **Files**  internal/rcl/transfer/newfiles.go, internal/rcl/transfer/upload_test.go

## 2027-01-01 23:47 — No rename makes the folder again when its disk has gone
- **Found**  Only the last rename of an upload left the folder alone. A replacement over FTP and WebDAV made it again on the disk below, with the trash in it, and so did a marker that is written to its end over WebDAV, and a hidden file that is discarded over FTP. A move over FTP, SFTP and WebDAV even put the file or the folder there. Besides, the last rename over SFTP had begun to share its connection: as long as the server was slow with it, everybody else waited, and a lost connection stayed in use.
- **Done**  Moves and replacements send the plain rename after their own look at the new name, over WebDAV without the request for the folder. The marker and the hidden file go the way of uploads. A rename over SFTP has its connection for itself, as in rclone.
- **Result**  The new tests take the folder away before every single request of these steps, on all kinds of servers. Before, 10 of 13 steps and 9 moments of a replacement failed, and the look beside a slow rename got no answer. Now all pass, and so do all tests of moves, replacements, uploads, markers and the trash, and the real queue on real backends with the race detector.
- **Next**  Behind another connection, such as `crypt`, `union` or `chunker`, rclone still makes the folder. The native runs on a Mac and on Windows are pending.
- **Files**  internal/rcl/infolder.go, internal/rcl/replace.go, internal/rcl/transfer, internal/acceptance/imports_test.go, docs/design/engine.md

## 2027-01-01 23:48 — A folder on a Mac comes back although the second process is late
- **Found**  In the repeated tests on a Mac, the folder of one killed engine did not come back with the next one: the process that answers for a crashed engine had not started within ten seconds, because the computer had too much to do. That counted as "cannot be mounted", which nobody tries again, and not as "late", which is tried again at the start. At a sign-in every program is late, so this can happen to people.
- **Done**  It is late now, with "Try it again", and a volume that has to come back is tried again after 5, 10, 20 seconds and so on.
- **Result**  `TestFrontCannotStartTheGuard` has a second process that says nothing. All tests of the front and the guard passed with the race detector.
- **Next**  On Linux, a mount command that needs longer than its limit still counts as "cannot be mounted". It has not been seen, and a second try beside a late one needs more thought.
- **Files**  internal/volume/nfsfront/{front,keeper}.go and docs/design/volumes.md

## 2027-01-02 00:19 — What the newest tests took for granted, on a Mac and on Windows
- **Found**  In the whole run 53198179766 and in the trial after it, nine tests failed, most of them new or about code of this evening, and none because of the program. The test for things that are deleted together waited for a request that nobody sends any more. A line of the help was broken in the middle of a phrase that a test looks for. A test moved a copy aside to another disk, which Windows does not do. One used a server whose paths are not those of Windows. One took "waits for the server" for the end of the wait. At a real sign-in on Windows, a file was still in use for a moment. On Windows, a whole file can be on its way before anybody says that the rest is not wanted, and two saves of the same length within one step of its clock look the same. And a model of the queue wrote into a table that another goroutine was reading.
- **Done**  All nine. The test for things that are deleted together says now that nobody asks for their folder, and that two programs can make the same one.
- **Files**  tests in internal/rcl/transfer, internal/queue and internal/autostart, and the help in cmd/filebridge/connections.go

## 2027-01-02 00:40 — What an app does with a name of a vault while ours changes
- **Found**  Read by two people who had not written it, each with a run. (1) A move of something with a long name takes its empty entry away afterwards. If an app had saved a new file there and one request was lost then, the move said that all is well, and the file stayed in a hidden folder that nobody knew of. (2) Two programs put two folders into each other at the same moment. Both said yes, and nothing led to either of them any more. (3) A file with a long name was replaced, and an app had made a folder with that name in between: both were in one entry, which nobody can open. (4) The same if an app put something of another kind in the place of a thing right before it got a long name, or a short one. (5) After a refused rename or a lost copy, and a crash then, a file of an app stayed hidden in the same way. (6) A proven copy was sent again if the engine ended while it went where it could get a long name. (7) A copy that was given up could stay on the server if one question was lost.
- **Done**  A step is over only when it is known what is in the entry that it has left. Until then the queue asks once more, because only its row leads there. After a rename, the layer looks at the new entry, and for a folder also at the way to it, and takes its own rename back if something else is there. What an earlier call has taken away goes back before the same entry is made anew.
- **Result**  The model of an app beside our steps also makes folders, and loses one request or one answer: about 103,000 runs, and nothing was lost. In the code before, 687 of them lost something. Of two engines that put folders into each other in 600 orders, one or none could do it.
- **Files**  internal/rcl/vaults/move.go, steps.go, upload.go, names_late_test.go, meddling_test.go and steps_test.go, docs/design/cryptomator.md
- **Next**  If an engine ends between its rename and the look at the way, two folders that have gone into each other at that moment stay out of reach.

## 2027-01-02 00:40 — A folder of a vault that is not deleted for good after all comes back whole
- **Found**  (1) The server was asked for the time once, and what an app saved after that counted as a file of the future and was deleted. (2) When a folder had to stay, the one with its places was deleted after a look at a list. With an old list, or with a second engine that had just brought a place there, its files went with it, although the answer was that nothing is gone. (3) A file that an app moved over one with a long name was not noticed. (4) The rename that says that deleting begins could arrive late: the next engine said that nothing is gone, and the folder that was put back was empty. (5) An entry that got another name or another place during the search for other entries was in no list, and a folder that people can see lost its content. (6) Found here: over SFTP and SMB, the time of a deletion is that of this computer. If the clock of the server was behind, what was saved there afterwards looked older. (7) On a full disk the trash could not be emptied. (8) Without the empty folders in `d`, nothing could go back. (9) Two connections to one vault left files where nobody sees them.
- **Done**  The folder with the places gets a name that nobody else knows before the first one goes back, so either this has happened or deleting has begun. The layer asks for the time once everything was looked at, and goes by the clock of the server. Each search looks at the times of all folders once more and reads the changed ones again. Without room for the record of what was seen, the erase goes on without it, and an interruption brings everything back.
- **Result**  40,000 random runs with up to four acts of an app, engines that end, a late rename, a second engine and the way back: nothing that somebody has saved was lost, and every folder of which nothing was said to be gone came back whole. The code before failed within the first hundred. All new tests fail without the correction.
- **Files**  internal/rcl/vaults/erase.go, erase_folders.go, trash.go, vaults.go, move.go and their tests, internal/engine/vaults_full_linux_test.go, docs/design/cryptomator.md
- **Next**  Each deletion is a step of its own and searches the whole vault twice. 200 of them in a vault with 10,000 folders need hours. One call for several operations would need one pair of searches. Two filebridges that delete two entries for one folder in the same moment still leave its files in the vault, where nobody sees them.

## 2027-01-02 00:40 — Put back a folder of a vault after its erase was cancelled
- **Found**  Who cancelled "Empty the trash" could put back none of the folders that were out of reach by then, although nothing of them was gone. The only thing left was to delete them.
- **Done**  The queue asks after an interruption what is gone, and the answer can also be that nothing of a thing is. Then its entry and those inside of it can be put back, and putting it back brings its places first.
- **Result**  With the real engine, three folders were cancelled after all of them were out of reach, and came back whole. Before, all three could not be put back. An erase that ends at any request gives the same answer as the server shows.
- **Files**  internal/queue/erase.go, files.go and their tests, internal/rcl/vaults/erase.go, internal/engine/vaults_erase_test.go, docs/design/cryptomator.md
