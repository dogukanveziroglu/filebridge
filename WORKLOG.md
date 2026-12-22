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
