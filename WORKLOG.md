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
