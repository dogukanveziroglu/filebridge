# How a release is made

```
scripts/release.sh 1.2.3 OUT
```

makes all files on Linux, in a few minutes: archives for macOS (Apple silicon and Intel), Linux and Windows (x86-64 and ARM64), DEB and RPM, a formula for Homebrew, a manifest for Scoop, `SHA256SUMS`, and `notes.md` for the page of the release. It needs Go, Node, `curl` and a commit without changes beside it. It builds in a copy of that commit, so nothing else can get in, and the same commit gives the same bytes on every computer.

At GitHub, the workflow *Release* does the same, by hand (*Run workflow*, with the version) or for a tag such as `v1.2.3`. It ends with a **draft** that only those see who may write to the repository. Look at it, install one of its files, and press *Publish*. GitHub makes the tag then, if there is none. The workflow stops if there is a release or a draft of that version already, or a tag of that name at another commit. If it has failed while it sent the files, delete its draft: some of them are missing there.

## What is missing before the first one

1. **A licence.** Until there is one, nobody may hand the program on, and the packages say so. It has one place: put the text into `LICENSE` and its [SPDX name](https://spdx.org/licenses/), such as `Apache-2.0`, into `packaging/licence`. Every package, the formulas and `filebridge licences` have it then. What the choice depends on is below.
2. **A certificate of Apple** (a [membership](https://developer.apple.com/programs/whats-included/), 99 US dollars a year). Without it, the check of macOS rejects the program (`spctl`, *tried*), so a Mac can refuse to start it if a browser has downloaded it, until somebody removes the mark of that download. On the Mac of GitHub it started from a script all the same, and nobody has tried it in the Finder. Homebrew sets no such mark. After each update, a window also asks for the password of the keychain, because an unsigned program is another one for macOS each time (*tried*), and until somebody answers, no connection can be used.
3. **A signature for Windows.** Without it, Windows warns when somebody starts a program that a browser has downloaded; Scoop sets no mark for that. An installer (MSI) and winget are of little use before. A certificate costs money each year, but the [SignPath Foundation](https://signpath.org/terms.html) signs free software for nothing, if everything in it has a licence that the OSI approves and it was released before.
4. **A place for the formula and the manifest.** Homebrew takes formulas only from a repository with the name `homebrew-…`, and Scoop from any one with a folder `bucket`. A release fills in both files, and somebody has to put them there. The main lists of both have conditions of their own, and Homebrew builds everything there from the source.
5. **An address for questions** about the packages. Now it is the one of the owner at GitHub that hides the real one (`packaging/nfpm.yaml`).

## The licences of others

`internal/licences/reviewed.txt` has every module that is linked into the program, with its licence. A new one, or one whose text has changed, stops the tests and the release until somebody has read it. The packages of npm in the screens are checked when these are built (`ui/dev/licences.ts`). The texts of all of them are in each archive and package, and `filebridge licences` shows them.

Nearly all are MIT, BSD, ISC or Apache-2.0. They want their text to come along, and nothing else. These are the others:

| What | Licence | What it asks for |
|---|---|---|
| `cloudsoda/sddl`, through the connections to SMB servers | LGPL 3.0 | Its text and that of the GPL (both are there). And whoever has the program must be able to build it with a changed version of this module. With the source of filebridge open, everybody can. |
| `go-cleanhttp`, `go-retryablehttp` and `go-uuid` of HashiCorp, through S3 and SMB | MPL 2.0 | That one can get their source (the addresses are there), and that changed files of theirs stay under the MPL. filebridge has changed none. |
| `golang.org/x/net`, which has the [Public Suffix List](https://publicsuffix.org) in it, for the cookies of rclone | BSD, and MPL 2.0 for that list | The same as for HashiCorp. The module does not name the licence of the list. |
| `modernc.org/libc`, below the database, and on Windows also `modernc.org/sqlite` | BSD, with definitions of the C library of GNU (LGPL 2.1) and of GCC | Nothing more, as a reader understands it: section 5 of the LGPL leaves free what is only numbers and the layout of data, and the files of GCC have an exception for programs. The authors of the module do not name these files in their list of the works of others. |
| WinFsp, on Windows, which is not in the program | GPL 3 with an exception for free software | filebridge may use it as long as its own licence is a free one, and has to name it and its author. It does that at each drive, in the help, and beside the program. |

So the choice for filebridge itself is this. It is what a reader of the texts understands, and no advice of a lawyer.

| Licence | Possible | What it means |
|---|---|---|
| MIT, BSD | yes | Everybody may do everything with filebridge, also sell a closed version, if they name the author. |
| Apache 2.0 | yes | The same, and everybody who contributes also gives a right to use their patents. |
| MPL 2.0 | yes | Others may build closed programs around it, but have to publish what they change in its files. |
| GPL 3.0 | yes | Whoever hands on a changed version has to give its source under the same licence. |
| AGPL 3.0 | yes | As the GPL, and also for those who only let others use it over a network. |
| GPL 2.0 only | **no** | It does not go together with Apache 2.0 and LGPL 3.0, and much in the program has these. |
| None, "source available", "not for business" | **not as it is** | The exception of WinFsp does not hold, so drives on Windows need another licence from its author. The LGPL still wants that everybody can build the program anew, or its module has to go. |

Only the author can choose, as long as nobody else has contributed. Later, everybody who has would have to agree to a change.

## How it is tried

The CI makes the files for one system at each pull request, twice, compares the bytes, and installs the DEB and the formula (`scripts/try-packages.sh`). On 2026-12-31 and 2027-01-01, all of it was tried by hand at GitHub: a connection to a WebDAV server, a mounted folder, a copy that runs and a file that is not sent yet, then an update to a second version, the change to the new engine, the removal, and a new installation. DEB on Ubuntu 26.04 and 24.04 (that one for ARM64) and Debian 13, RPM on Fedora 45 and openSUSE Tumbleweed, the formula on macOS, and the ZIP and Scoop on Windows Server 2025 and Windows 11 for ARM64 (there without the copy, the file that waits, and the second installation). The program for Intel Macs was only started, under Rosetta. A computer of GitHub and another one gave the same checksums for all files.

`lintian` and `rpmlint` say that the program is linked statically, as every program of Go without C is, and `rpmlint` that it has no licence. What else they say is about packages in the lists of Debian and Fedora themselves.

## What a package does, and what it does not

- It has the program, an entry for the menu of the desktop with an icon, the page for `man filebridge`, and completions for bash, zsh and fish. On Windows, Scoop makes the entry in the start menu. `fuse3` is a recommendation, because everything but the folders works without it.
- It starts nothing and stops nothing, for nobody. Each user starts the engine for himself, with the entry in the menu or `filebridge ui --start`.
- **At an update,** an engine that runs goes on with the old program, and so do its folders and transfers. The package says that, and from then on so do `filebridge status` and a line on the screens. `engine stop` and `engine start` change to the new one. Windows does not let a running program be replaced, so there the engine has to stop first; Scoop says so and changes nothing.
- **At a removal,** the connections, the key, and what was not sent to a server yet stay with each user, and a new installation finds them again. DEB, RPM and the notes of Homebrew and Scoop say where, and how to end an engine that still runs. It is better to end it before: Fedora removes `fuse3` together with filebridge, and without that an engine needs 15 seconds to end and leaves its folders behind, dead until the next start of the computer or of an engine with `fuse3` (*tried*). Scoop takes back the start at the sign-in by itself, because it belongs to one user, as filebridge does.

DEB and RPM come from [nfpm](https://nfpm.goreleaser.com). It is under the MIT licence, has been there since 2018, and is kept by the makers of GoReleaser. The script takes one version of it and checks its checksum, and nothing of it gets into the program or a package. *Rejected:* some hundred lines of our own. A DEB would be easy, but an RPM has a format of its own with headers that each distribution reads a little differently, and later both need signatures.
