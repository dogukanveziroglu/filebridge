# Coverage checklist

This file defines what "covers everything" means for filebridge.
It follows the five headings of the coverage section in `PLAN.md`: providers, Mountain Duck features, transfer client features, features neither product has, and platforms.
Releases are measured against it.

The column Status says what works today, and [coverage-tests.md](coverage-tests.md) names the tests behind it.

## How to read this file

Each row has an ID (`P` providers, `M` Mountain Duck, `T` transfer client, `N` neither, `L` platforms). IDs do not change. New rows get new numbers and stand where they belong, so the numbers are not always in order.

**Mountain Duck** and **Cyberduck** columns say what their documentation says, with a link. "(changelog)" means the item is only in the changelog. `-` means the documentation does not mention it or it does not apply.

**What rclone gives** refers to rclone v1.76.1, the version pinned in `go.mod`. Paths such as `vfs/rc.go:467` are relative to the rclone source tree.

- **full**: an rclone call, option or backend does the job; we add the screen, the safety rules and the tests.
- **part**: a building block exists; the cell says what is missing.
- **nothing**: we write it.

**Phase** is the phase in `PLAN.md`. A plain number means the plan puts the item in that phase. A number with `?` means the plan gives no phase for it, or does not mention it at all, and this file proposes one. `none` means it is not planned, with the reason.

### What turns a "no" into "yes"

| Status | Evidence needed |
|---|---|
| yes | Tests that run in the CI and cover all of the row, or a check by hand with its date, the steps, the operating system, the server or service and the result. |
| partial: what is missing | The same for a part of the row. |
| form | Only for a provider: the program has a form for it, and nothing else was tested. `TestCriterion7EveryProviderHasAForm` looks at all forms. |
| no | Anything else. Code without a test or a recorded check is still "no". |

A few words can follow each status, as in `no: why`. A status such as `yes: see P1` belongs to a row that says the same as another one.

- **The proof** stands in [coverage-tests.md](coverage-tests.md): each row that is `yes` or `partial`, with its tests or its check by hand. The tests do not name the rows. A test in `internal/policy` compares both files.
- **The whole program.** The row has to work through a command or a screen. A test that uses only a part of the program makes it `partial` at most, except where the row is about the screens alone.
- **Mounted folders.** A copy is no proof for what happens in a mounted folder. Such a row is `partial` at most. So is one about the menu of the file manager if only filebridge itself can do it.
- **Platforms.** Linux and macOS are enough until phase 6, which is Windows as a whole. A row about Windows needs tests that the CI runs there, or a check by hand. A test that needs a real server can run on Linux alone if the program has no code of its own for macOS there.
- **Providers.** A row needs a round trip through filebridge: add the connection, list, upload, download, compare the hash, delete a test file. It has to be a real server or a real account. A server or a service that was made for the tests makes it `partial` at most. That rclone has a feature is no proof.
- **Interruptions.** A row that writes, renames or deletes also needs a test that breaks the connection halfway and shows that no data was lost. If it only writes files of filebridge itself, a save that is broken off is enough.
- **Other ways.** Some things filebridge does otherwise on purpose: it puts the old version of a file into the trash and overwrites nothing, and it refuses to send a password without encryption. That is a `yes` if the user gets what the row is for, and the cell says so. Whoever has a server without encryption does not get it, so P3 and P5 are `partial`, and P179 is `yes`.

### Size of the work

| Heading | Rows | rclone: full | part | nothing | other | Status: yes | partial | form |
|---|---|---|---|---|---|---|---|---|
| 1. Providers | 179 | 125 | 27 | 26 | 1 | 12 | 70 | 37 |
| 2. Mountain Duck features | 181 | 23 | 33 | 117 | 8 | 18 | 60 | 0 |
| 3. Transfer client features (Cyberduck) | 139 | 40 | 39 | 57 | 3 | 29 | 54 | 0 |
| 4. Features neither product has | 25 | 11 | 9 | 4 | 1 | 5 | 7 | 0 |
| 5. Platforms | 25 | 5 | 1 | 18 | 1 | 5 | 9 | 0 |
| Total | 549 | 204 | 109 | 222 | 14 | 69 | 200 | 37 |

"Other" means the cell points to another row or is marked unverified. All other rows are `no`.

## 1. Providers

rclone v1.76.1 compiles in 70 backend packages (`backend/all/all.go`). They register 71 names, because `tardigrade` is a hidden old name for `storj`. The connection form is built from the list of providers and options in rclone (`internal/rcl/catalog`), so a backend added by rclone gets one without new code, as soon as its options were reviewed.

### 1.1 Mountain Duck and Cyberduck protocols

This is the full protocol list from [protocols] and [features]. Both products support the same protocols.

| Protocol | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P1 Local disk | yes ([protocols]) | yes | full: `local` | yes | 1 |
| P2 SFTP | yes ([sftp]) | yes | full for files: `sftp`. Sign-in gaps are in 1.4 | yes | 1 |
| P3 FTP and FTPS (explicit TLS) | yes ([ftp]) | yes | full for files: `ftp`, `explicit_tls` (`backend/ftp/ftp.go:80`). It also has implicit TLS, which they do not support. Gaps are in 1.4 | partial: without encryption only to this computer | 1 |
| P4 SMB | yes, tested by them with dialects 3.0.2 and 3.1.1 ([smb]) | yes | full: `smb` | yes | 1 |
| P5 WebDAV over HTTP and HTTPS | yes ([webdav]) | yes | full for files: `webdav`. Gaps are in 1.4 | partial: without encryption only to this computer | 1 |
| P6 Nextcloud | yes ([nextcloud]) | yes | part: `webdav` with vendor `nextcloud` gives files and chunked upload (`backend/webdav/webdav.go:155`). Nothing for sharing, versions or locks | partial: no real Nextcloud; deleting for good, old versions and the times of files were only tried at a model of it that was made for the tests | 1 |
| P7 ownCloud Server | yes ([nextcloud]) | yes | part: `webdav` with vendor `owncloud`. Same gaps as Nextcloud | no | 1 |
| P8 ownCloud Infinite Scale and OpenCloud | yes ([nextcloud]) | yes | part: `webdav` with vendor `infinitescale` (`backend/webdav/webdav.go:91`) gives files and resumable-protocol (TUS) upload. No browser sign-in, no Spaces folders. rclone does not mention OpenCloud | no | 1 |
| P9 Amazon S3 | yes ([s3]) | yes | full for files: `s3`, provider `AWS`. rclone renames a folder file by file, without a way back, so that part is ours | partial: no account at Amazon; files cannot be replaced, or moved to another bucket or another connection. For what a copy loses, see below | 1 |
| P10 S3-compatible services | yes ([s3-providers]) | yes | full for files: `s3` has 58 provider presets including `Other`. See 1.3 | partial: only MinIO and Versity, which people run themselves, and none of the services; the rest as for P9 | 1 |
| P11 Google Cloud Storage | yes ([gcs]) | yes | full for files: `google cloud storage` | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P12 OpenStack Swift | yes ([swift]) | yes | full for files: `swift` | form | 1 |
| P13 Azure Blob Storage, including Data Lake Gen2 | yes ([azure]); Gen2 since 5.3.2 (changelog), while the page says version 6 | yes; Gen2 since 9.5.4 (changelog) | full for files: `azureblob`, with hierarchical namespace option `hns` (`backend/azureblob/azureblob.go:373`) | form | 1 |
| P14 Backblaze B2 | yes ([b2]) | yes | full: `b2` | form | 1 |
| P15 Spectra BlackPearl | yes ([spectra]) | yes | part: `s3` preset `SpectraLogic` (`backend/s3/provider/SpectraLogic.yaml`). Mountain Duck has a separate `spectra://` protocol; whether the S3 route handles files that must first be staged from tape is unverified | no | 1 |
| P16 OneDrive Personal and Business | yes ([onedrive]) | yes | full: `onedrive` | partial: no real account; only a sign-in, a list and a download were tried, at a stand-in for the service | 1 |
| P17 SharePoint Online, all sites and groups in one connection | yes ([sharepoint]) | yes | part: `onedrive` holds one document library per remote, picked during setup (`backend/onedrive/onedrive.go:702-762`). A tree of all sites and groups is missing | partial: no tree of all sites and groups, a connection has one library; no real account | 1 |
| P18 SharePoint Server (on premises) | yes, over WebDAV with NTLM ([sharepoint]) | yes | full: `webdav` with vendor `sharepoint-ntlm` (`backend/webdav/webdav.go:97`) | no | 1 |
| P19 Microsoft 365 China | yes, profile ([onedrive]) | yes | full: `onedrive` region `cn` (`backend/onedrive/onedrive.go:74`). It also has the US government region, which they do not support | no | 1 |
| P20 Google Drive | yes ([gdrive]) | yes | full: `drive` | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P21 Dropbox | yes ([dropbox]) | yes | full: `dropbox` | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P22 Box | yes ([box]) | yes | full: `box` | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P23 Files.com | yes ([filescom]) | yes | full: `filescom` | form | 1 |
| P24 **DRACOON** (gap), with browser sign-in or user and password | yes ([dracoon]) | yes | nothing: the source contains no DRACOON code | no | 4 |
| P25 DRACOON encrypted data rooms (Triple-Crypt) | yes, upload to encrypted rooms ([dracoon]) | yes | nothing | no | 4 |
| P26 **iRODS** 4.3.2 or later (gap) | yes, with a hand-made profile ([irods]) | yes | nothing: the source contains no iRODS code | no | 4 |
| P27 iRODS options: native and PAM sign-in, zone, target resource, encrypted connection, parallel upload, trash on or off | yes ([irods]) | yes | nothing | no | 4 |
| P163 One SharePoint site that the full tree does not list, by its address | yes, profile ([sharepoint]) | yes | full: the `onedrive` setup asks for a site address, a search or a site ID (`backend/onedrive/onedrive.go:684-695`) | partial: only the search for a site was tried and not its address, at a stand-in for the service | 1 |
| P28 **Cryptomator vaults** (gap) | yes ([cryptomator]) | yes | nothing: `crypt` is a different format. Rows in 2.10 | partial: format 8 creation and changes on supported storage. Vaults in object stores are read-only. See 2.10 | 4 |

**What a file in S3 loses when it is renamed, moved, or deleted and put back.** S3 has no rename, so the service makes a copy, and the original goes. The copy has the content, the type, the metadata, the tags and the storage class of the original. It does not have its access list, its lock, its website redirect, its place in the time of the bucket (the time of the last change is that of the copy, except for programs that keep the time in the metadata, as filebridge and rclone do) and its earlier versions, which stay under the old name. An encryption key of its own becomes that of the connection or the bucket. So does a storage class that the S3 library does not know, such as `NEARLINE` and `COLDLINE` of Google or `WARM` of Huawei; that can cost more each month, and a service can charge for the early end of the old one. Copies of more than about 5 GB also lose the annotations of S3. Nothing of that is lost if the bucket keeps versions and a file is only deleted and put back. Archived files stay where they are, with a reason. The question before many files are copied says the part about keys, rights and classes.

**Provider gaps.** At the level of protocols the plan is right: DRACOON, iRODS and Cryptomator are the only ones missing. Below that level there are more gaps: SharePoint as one tree, ownCloud Spaces, everything Nextcloud and ownCloud offer beyond plain files, and the sign-in methods marked "nothing" in 1.4. CDN management (3.6) is not a protocol but is also missing from rclone.

### 1.2 Every backend compiled into rclone v1.76.1

One row per backend package. Tier is rclone's own rating: 1 core, 2 stable, 3 supported, 4 experimental, 5 deprecated (`docs/content/tiers.md`). The other facts say whether the backend implements the call in its source: "quota" is `operations/about`, "links" is `operations/publiclink`, "change polling" means the backend can report remote changes to a mount. "No hash" means rclone's data file lists none for its test remote, so a copy can only be checked by size.

Phase 1 means the user can add the connection and use it for files. Four backends are rated 5, deprecated: `cache`, `googlephotos`, `linkbox` and `sharefile`. The app should show this rating before the user adds one.

#### File protocols

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P29 SSH file transfer | yes | yes | full: `sftp`; tier 1; md5 or sha1 through a shell command on the server; quota | yes: see P2 | 1 |
| P30 FTP and FTPS | yes | yes | full: `ftp`; tier 1; no hash | partial: see P3 | 1 |
| P31 WebDAV | yes | yes | full: `webdav`; tier 1; hash only with some servers (ownCloud, Nextcloud, Fastmail); quota | partial: see P5 | 1 |
| P32 SMB / CIFS | yes | yes | full: `smb`; tier 2; no hash; quota | yes: see P4 | 1 |
| P33 Read-only web folder | no | no | full: `http`; tier 3; no hash; read only | partial: only tried at small servers made for tests, and without the whole program; without encryption only to this computer | 1 |
| P34 Hadoop file system | no | no | full: `hdfs`; tier 2; no hash; quota | form | 1 |

#### Object storage

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P35 Amazon S3 and compatible | yes | yes | full: `s3`; tier 1; md5; links | partial: see P10 | 1 |
| P36 Google Cloud Storage | yes | yes | full: `google cloud storage`; tier 1; md5 | partial: see P11 | 1 |
| P37 Azure Blob Storage | yes | yes | full: `azureblob`; tier 1; md5 | form: see P13 | 1 |
| P38 Azure Files | through SMB ([smb]) | same | full: `azurefiles`; tier 2; md5; quota | form | 1 |
| P39 Backblaze B2 | yes | yes | full: `b2`; tier 1; sha1; links | form: see P14 | 1 |
| P40 OpenStack Swift | yes | yes | full: `swift`; tier 1; md5; quota | form: see P12 | 1 |
| P41 Oracle Cloud object storage | through S3 ([oracle]) | same | full: `oracleobjectstorage`; tier 1; md5 | form | 1 |
| P42 Storj | through S3 ([storj]) | same | full: `storj`; tier 1; no hash; links | form | 1 |
| P43 QingCloud object storage | no | no | full: `qingstor`; tier 3; md5 | form | 1 |
| P44 Akamai NetStorage | no | no | full: `netstorage`; tier 1; md5 | form | 1 |
| P45 Sia | no | no | full: `sia`; tier 4; no hash | form | 1 |

#### Cloud drives

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P46 Google Drive | yes | yes | full: `drive`; tier 1; md5, sha1, sha256; quota; links; change polling | partial: see P20 | 1 |
| P47 OneDrive and SharePoint | yes | yes | full: `onedrive`; tier 1; quickxor; quota; links; change polling | partial: see P16 | 1 |
| P48 Dropbox | yes | yes | full: `dropbox`; tier 1; dropbox; quota; links; change polling | partial: see P21 | 1 |
| P49 Box | yes | yes | full: `box`; tier 1; sha1; quota; links; change polling | partial: see P22 | 1 |
| P50 pCloud | through WebDAV, paid plans ([pcloud]) | same | full: `pcloud`; tier 1; sha1, sha256; quota; links; change polling | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P51 Infomaniak kDrive | through WebDAV ([kdrive]) | same | full: `kdrive`; tier 2; xxh3; quota; links | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P52 Seafile | through WebDAV ([seafile]) | same | full: `seafile`; tier 3; no hash; quota; links | partial: no real server; only the sign-in was tried, at a stand-in for the service | 1 |
| P53 MEGA cloud drive | no; only MEGA S4 object storage ([mega]) | same | full: `mega`; tier 2; no hash; quota; links | form | 1 |
| P54 iCloud Drive and Photos | no | no | full: `iclouddrive`; tier 4; no hash (`backend/iclouddrive/iclouddrive.go:145`); change polling for Photos only | partial: no real account; only the sign-in was tried, at a stand-in for the service. Nothing of the photos | 1 |
| P55 Proton Drive | no | no | full: `protondrive`; tier 4; sha1; quota | form: only one account can be used until the engine starts again | 1 |
| P56 Koofr, Digi Storage | no | no | full: `koofr`; tier 2; md5; quota; links | form | 1 |
| P57 Jottacloud | no | no | full: `jottacloud`; tier 2; md5; quota; links | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P58 HiDrive | no | no | full: `hidrive`; tier 1; hidrive | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P59 Yandex Disk | profile only ([profiles-repo]) | same | full: `yandex`; tier 1; md5; quota; links | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P60 Mail.ru Cloud | no | no | full: `mailru`; tier 1; mailru; quota; links | form | 1 |
| P61 Zoho WorkDrive | no | no | full: `zoho`; tier 3; no hash; quota | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P62 OpenDrive | no | no | full: `opendrive`; tier 1; md5; quota | form | 1 |
| P63 SugarSync | no | no | full: `sugarsync`; tier 3; no hash; links | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P64 Filen | no | no | full: `filen`; tier 1; blake3; quota | form | 1 |
| P65 Internxt Drive | no | no | full: `internxt`; tier 2; no hash; quota | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P66 Drime | no | no | full: `drime`; tier 1; no hash; quota | form | 1 |
| P67 Huawei Drive | no | no | full: `huaweidrive`; tier 3; sha256; quota; change polling | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P68 PikPak | no | no | full: `pikpak`; tier 1; md5; quota; links | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P69 Put.io | no | no | full: `putio`; tier 2; crc32; quota | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P70 premiumize.me | no | no | full: `premiumizeme`; tier 3; no hash; quota; links | partial: no real account; only the sign-in was tried, at a stand-in for the service | 1 |
| P71 1Fichier | no | no | full: `fichier`; tier 3; whirlpool; quota; links | form | 1 |
| P72 FileLu | no | no | full: `filelu`; tier 1; no hash; quota | form | 1 |
| P73 Gofile | no | no | full: `gofile`; tier 1; md5; quota; links | form | 1 |
| P74 Linkbox | no | no | full: `linkbox`; tier 5; no hash | form: nothing says that rclone calls it deprecated | 1 |
| P75 Pixeldrain | no | no | full: `pixeldrain`; tier 1; sha256; quota; links; change polling | form | 1 |
| P76 Uloz.to | no | no | full: `ulozto`; tier 3; md5, sha256; quota | form | 1 |
| P77 dosya.dev | profile only ([profiles-repo]) | same | full: `dosya`; tier 1; sha256; quota; links | form | 1 |
| P78 Shade FS | no | no | full: `shade`; tier 1; no hash | form | 1 |

#### Business file sharing

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P79 Files.com | yes | yes | full: `filescom`; tier 1; md5, crc32; links | form: see P23 | 1 |
| P80 Citrix ShareFile | no | no | full: `sharefile`; tier 5; md5 | partial: no real account; only the sign-in was tried, at a stand-in for the service; nothing says that rclone calls it deprecated | 1 |
| P81 Quatrix by Maytech | no | no | full: `quatrix`; tier 3; no hash; quota | form | 1 |
| P82 Enterprise File Fabric | no | no | full: `filefabric`; tier 4; no hash | form | 1 |

#### Media libraries

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P83 Google Photos | no | no | full: `google photos`; tier 5; no hash | partial: no real account; only the sign-in was tried, at a stand-in for the service; nothing says that rclone calls it deprecated | 1 |
| P84 Cloudinary | no | no | full: `cloudinary`; tier 3; md5 | form | 1 |
| P85 ImageKit.io | no | no | full: `imagekit`; tier 1; no hash; links | form | 1 |

#### Research and archives

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P86 Internet Archive | no | no | full: `internetarchive`; tier 3; md5, sha1, crc32; quota; links | form: nothing can be listed without the name of an item | 1 |
| P87 DOI datasets (Zenodo, Dataverse, InvenioRDM), read only | no | no | full: `doi`; tier 2; md5 (`backend/doi/doi.go:364`) | form | 1 |

#### Local

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P88 Local disk | yes | yes | full: `local`; tier 1; all hash types; quota | yes: see P1 | 1 |
| P89 Storage in memory, for tests | no | no | full: `memory`; tier 1; md5; tests only: hide it in the app | no: it is still offered | none: for tests |

#### Wrappers

These do not connect to a service. They add a function to another remote, so they are also listed as features in section 4. A rule that checks a connection (for example the SFTP host key rule) must follow a wrapper to the remote behind it.

| Backend | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P90 Encrypt names and contents | no; they use Cryptomator | same | full: `crypt`; tier 1 | yes | 1 |
| P91 Merge several storages | no | no | full: `union`; tier 1 | partial: filebridge only reads there | 1 |
| P92 Several storages side by side in one tree | no | no | full: `combine`; tier 1 | partial: deleting, and a connection that breaks in the middle, were only tried without the whole program | 1 |
| P93 Short name for a path | bookmark with a path | same | full: `alias`; tier 1 | yes | 1 |
| P94 Split large files | no | no | full: `chunker`; tier 4 | partial: filebridge only reads there | 1 |
| P95 Compress files | no | no | full: `compress`; tier 4 | partial: filebridge only reads there | 1 |
| P96 Store hashes for storages without them | no | no | full: `hasher`; tier 4 | partial: the files can be used, but not what rclone remembers of their checksums | 1 |
| P97 Read ZIP and SquashFS files as folders | no | no | full: `archive`; tier 3 | no: there is a form, but filebridge refuses such a connection | 1 |
| P98 Old cache | no | no | full: `cache`; tier 5; deprecated: do not offer it | no: it is still offered, although filebridge refuses such a connection | none: deprecated |

### 1.3 Named third-party services

Mountain Duck and Cyberduck ship ready-made profiles so that the user does not type an endpoint. The matching thing in rclone is a provider preset.

| Service group | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P99 S3 services with an rclone preset: Alibaba, Cloudflare R2, DigitalOcean, DreamObjects, Fastly, Hetzner, IBM COS, Infomaniak, IONOS, Linode, MEGA S4, MinIO, Neon, Outscale, OVH, Scaleway, Seagate Lyve, Selectel, Storj, Synology C2, Wasabi | yes ([s3-providers], [infomaniak]) | yes | full: presets in `backend/s3/provider/` | partial: only MinIO was tried | 1 |
| P100 Oracle Cloud object storage, and the older Object Storage Classic | yes: S3 profile, and a Swift profile for Classic ([oracle]) | yes | full: `oracleobjectstorage`; Classic through `swift` is unverified | form: nothing for the older Object Storage Classic | 1 |
| P101 S3 services without an rclone preset: Aruba, Cloudian, connectria, Cynny, Dunkel, Eucalyptus, Exoscale, Filebase, Garage, NetApp StorageGRID, Pilvio, Polycloud, Seeweb, Storadera, Swisscom, Vitanium, Vultr, Z1 | yes ([s3-providers]) | yes | part: preset `Other` and a typed endpoint. Each one is unverified | partial: only Garage was tried, by hand | 1? |
| P102 Swift services: AURO, Cloud A, Cloud.ca, Enter Cloud Suite, FlexCloud, Infomaniak, Internap, Memset, Oktawave, OVH, Rackspace, SwiftStack, Zetta.IO | yes ([swift]) | yes | full for files: `swift` with the service's auth URL. Whether each service is still running is unverified | no | 1? |
| P103 WebDAV services: BigCommerce, GMX, iKeepinCloud, kDrive, pCloud, Seafile | yes ([webdav]) | yes | full: `webdav`; kDrive, pCloud and Seafile also have their own backends | no | 1 |
| P104 SFTP To Go | yes ([sftptogo]) | yes | full: `sftp`, `ftp` or `s3` | no | 1 |
| P105 Services that only have a profile in the public profiles repository, not a documentation page: ByteArk, Contabo, CoreWeave, Dinahosting, dosya.dev, Fornex, Impossible Cloud, Katapult, myQNAPcloud, Nipa Cloud, Psychz, Qumulo, RelAix, Strg, Tigris, Unitel, UpCloud, Yandex, ZERO-Z3 | yes ([profiles-repo]) | yes | full for dosya.dev (`dosya`), Yandex (`yandex`), Impossible Cloud, RelAix and ZERO-Z3 (S3 presets); part for the rest through preset `Other` | no | 1? |
| P164 Swift services that only have a profile in the public repository: Blomp, Catalyst Cloud, Internap XIPCloud | yes ([profiles-repo]) | yes | full for files: `swift` with the service's auth URL. Each one is unverified | no | 1? |
| P165 Azure Blob Storage through its SFTP address, with a local user or an Entra ID certificate | yes; certificate since 5.4.0 ([sftp-azure]) | yes; certificate since 9.6.0 | full: `sftp` with `pass`, `key_file` and `pubkey_file`. The certificate is valid for 65 minutes, so it must be fetched again | no | 1? |
| P166 Second way into a service: Backblaze B2 through S3, Box through FTP, Files.com through FTPS or WebDAV | yes ([b2], [box], [filescom]) | yes | full: `s3`, `ftp`, `webdav` | no | 1 |
| P106 Search and install connection profiles in the settings | yes ([md-prefs]) | yes ([cd-prefs]) | part: `config/providers` returns every type, option and preset; the searchable list is ours | partial: no profiles to install; most services with an S3 preset are not found by their name | 1 |
| P107 Own connection profile file for a company or service (fixed host, port, path, custom sign-in, own icon, own URL scheme) | yes, `.cyberduckprofile` ([profiles]) | yes | nothing | no | 4? |

### 1.4 Sign-in and connection options

A provider is only covered when its users can sign in the way they do today.

#### SFTP

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P108 Host key check: ask on first connection, refuse a changed key, use `~/.ssh/known_hosts` | yes ([sftp]) | yes | part: off by default (`backend/sftp/sftp.go`, `InsecureIgnoreHostKey`). `known_hosts_file` or `pin_host_key` turn it on; the question to the user is ours | partial: `known_hosts` counts only in an import, and not for a server that is added by hand | 1 |
| P109 Password | yes ([sftp]) | yes | full: `pass` | yes | 1 |
| P110 Private key file with passphrase, OpenSSH and PEM | yes ([sftp]) | yes | full: `key_file`, `key_file_pass`. rclone's docs say encrypted OpenSSH keys need an agent (`docs/content/sftp.md:170`), but the parser it calls (`backend/sftp/sftp.go:1477`) opened encrypted Ed25519 and RSA keys in a local test | partial: no sign-in with a PEM key was tried; encrypted keys in the PKCS#8 form are refused | 1 |
| P111 PuTTY key file (`.ppk`) | yes ([sftp]) | yes | nothing | no | 1? |
| P112 OpenSSH user certificate | yes ([sftp]) | yes | full: `pubkey_file` | partial: only tried without the whole program | 1? |
| P113 SSH agent, with the choice of one key | yes ([sftp]) | yes | full: `key_use_agent`. It finds the agent only through `SSH_AUTH_SOCK`; on Windows through Pageant or the OpenSSH agent's pipe | partial: only tried without the whole program, and not with the agent of OpenSSH | 1 |
| P114 Agent chosen per host (`IdentityAgent`): 1Password, Bitwarden, yubikey-agent, a named pipe on Windows | yes ([sftp]); the Bitwarden page warns that it does not work at the moment ([sftp-bitwarden]) | yes | nothing: no option for an agent path | no | 1? |
| P115 FIDO2 security key and Secure Enclave key (`sk-*`) | yes, documented for version 6 ([sftp-fido2]) | yes, 9.7 | part: through an SSH agent (unverified) | no | 4? |
| P116 Smartcard key through PKCS#11 | yes, documented for version 6 ([sftp-pkcs11]) | yes, 9.7 | nothing | no | 4? |
| P117 Kerberos (GSSAPI), with a realm per bookmark | yes, documented for version 6 ([sftp-kerberos]) | yes, 9.7 (see section 7) | nothing in the built-in SSH client | no | 4? |
| P118 One-time code as a second question (2FA) | yes ([sftp]) | yes | nothing usable: the built-in client answers every question with the same password (`backend/sftp/sftp.go:1532-1560`), and signs in again for each connection. So filebridge signs in itself, once, and rclone gets channels in that connection (`design/engine.md`, section 5) | partial: only tried with a server made for the tests, never with PAM, Duo, Synology or QNAP | 1? |
| P119 `~/.ssh/config`: `HostName`, `Port`, `User`, `IdentityFile`, `IdentitiesOnly`, `PreferredAuthentications`, `Include`, `Match`, tokens such as `%h`, `SecurityKeyProvider`, `PKCS11Provider` | yes ([sftp]); tokens since 5.5.0 (changelog) | yes; tokens since 9.7.0 (changelog) | nothing: the built-in client does not read the file | partial: read once, by the import (T98); no `SecurityKeyProvider` and `PKCS11Provider` | 1 |
| P120 `ProxyJump` and `ProxyCommand` (bastion hosts) | yes ([sftp]) | yes | part: `ssh` option runs the system `ssh`, which reads the user's config (`backend/sftp/sftp.go:558`); it cannot ask for a password. So filebridge goes there itself (`design/engine.md`, section 5) | partial: no FTP, WebDAV, S3 and SMB servers behind another one; of `ProxyCommand` only `ssh -W` and `nc`; the way to a saved connection cannot be changed | 1 |
| P121 Post-quantum key exchange, choice of algorithms | yes ([sftp]) | yes | full: `key_exchange`, `ciphers`, `macs`; the Go SSH library has `mlkem768x25519-sha256` | no | 1 |
| P167 Host certificates (`@cert-authority`) in `known_hosts` | yes, 4.8.0 (changelog) | yes, 8.0.0 (changelog) | full with `known_hosts_file`; `pin_host_key` refuses certificates (`backend/sftp/sftp.go:1146`) | no | 1 |
| P168 Try the usual keys in `~/.ssh` when none is chosen | expert setting ([sftp]) | expert setting | nothing: without a key or password rclone only asks the agent (`backend/sftp/sftp.go:1393`) | partial: only an import looks for them, and no sign-in with such a key was tried | 1? |
| P169 Servers that ask for two methods in a row, for example a key and then a password, code or Kerberos ticket | yes ([sftp-kerberos]); fix in 5.5.0 (changelog) | yes; fix in 9.7.0 (changelog) | part: key plus password can be set together and the Go SSH library goes on after a partial success (unverified); no code and no Kerberos, as in the rows above | partial: no Kerberos; a key or a password and then a code was only tried with a server made for the tests, and all but the password and the code without the whole program | 1? |
| P178 Set a new password when the SFTP server says that the old one has expired | not stated | 4.9.1 (changelog) | nothing: the Go SSH library has no answer to that request | no | 4? |
| P122 SSH compression | yes ([sftp]) | yes | nothing: the Go SSH library supports only "none" | no | none: rarely useful, revisit with speed work |

#### FTP

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P123 Passive mode | yes ([ftp]) | yes | full: EPSV, then PASV | partial: only tried with servers that know `EPSV`, and not with `PASV` | 1 |
| P124 Active mode (`PORT`) | yes ([ftp]) | yes | nothing: the FTP library has no active mode | no | 4? |
| P125 File name encoding other than UTF-8 (ISO-8859-1, Windows-1252) | yes ([ftp]) | yes | nothing: `encoding` in rclone replaces characters, it is not a character set | no | 4? |
| P126 Server time zone per bookmark | yes ([cd-bookmarks]) | yes | nothing | no | 4? |
| P127 Offer TLS when the server supports it | yes ([ftp]) | yes | nothing | no: filebridge demands TLS, except to this computer | 1? |
| P170 Reuse the TLS session for the data connection, which some servers demand | 5.4.0 for TLS 1.3 (changelog); [ftp] still asks to turn the demand off on the server | 9.6.0 for TLS 1.3 (changelog) | full: `tls_cache_size`, `disable_tls13` (`backend/ftp/ftp.go:172-181`) | yes | 1 |
| P128 Compatibility mode for servers with broken listing commands | yes ([ftp]) | yes | part: `disable_mlsd`, `disable_epsv`, `disable_utf8`, `force_list_hidden` | partial: `disable_epsv` and `disable_utf8` were not tried, the others only without the whole program | 1 |

#### HTTP, WebDAV and TLS

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P179 Warn before a password is sent without encryption (FTP, WebDAV over HTTP) | not stated | 3.6 (changelog) | nothing | yes: it refuses the connection in place of a warning, except to this computer | 1 |
| P129 Basic sign-in | yes ([webdav]) | yes | full | yes | 1 |
| P130 Digest sign-in | yes ([webdav]) | yes | nothing | no: filebridge only says that the server wants it | 1? |
| P131 NTLM and Integrated Windows Authentication | yes ([webdav]) | yes | part: NTLM with a typed password for vendor `sharepoint-ntlm`; no single sign-on with the Windows account | no | 6? |
| P132 Certificate warning: continue once, or always trust | yes ([webdav], [ftp]) | yes | part: `ca_cert` and `no_check_certificate` can be set per remote with the prefix `override.` (`fs/newfs.go:114`), but there is no choice per certificate. **Unsafe detail:** Swift, Azure, FTP and Proton Drive share one TLS setup in the process, made by the first remote that opens (`fs/fshttp/http.go:304`). An exception for one connection can therefore switch off the check for others (a local test showed that the setup is shared), so filebridge gives each connection its own | partial: for FTP, WebDAV, web pages, S3 and Swift. A yes is for one certificate at one address of one connection and counts until somebody takes it back, never only once. Real vsftpd, ProFTPD, Apache and MinIO; Swift only at a server made for the tests | 1 |
| P133 Client certificate (mutual TLS) for WebDAV and FTPS, chosen per bookmark or in a prompt that lists the certificates of the system | yes ([webdav], [ftp]) | yes | part: `client_cert` and `client_key` name two files. They work per remote for WebDAV (`override.`), but `ftp` takes them from the shared setup of the row above (`backend/ftp/ftp.go:728`). A bad file ends the whole process (`fs/fshttp/http.go:247-254`). No access to the system's certificate store | no | 4? |
| P171 Switches for servers with faulty HTTP: no `Expect: 100-continue`, no compressed answers, password sent as UTF-8 | expert settings ([webdav]) | expert settings | full: rclone's WebDAV backend never sends `Expect` and sends the password as UTF-8; `no_gzip_encoding` stops compressed answers | partial: only the password as UTF-8 was tried | 1? |
| P134 Client certificate on a smartcard | page names Cyberduck 9.7 only ([webdav]) | yes, 9.7 | nothing | no | 4? |
| P135 Browser sign-in for ownCloud Infinite Scale and OpenCloud (OpenID Connect) | yes ([nextcloud]) | yes | part: `bearer_token_command` runs a program that prints a token | no | 4? |
| P136 Storage Spaces folders for ownCloud Infinite Scale and OpenCloud | yes, documented for version 6 ([nextcloud]) | yes, 9.6 | nothing | no | 4? |

#### SMB

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P137 User, password and domain (NTLM) | yes ([smb]) | yes | full: `user`, `pass`, `domain`. rclone also has Kerberos, `use_kerberos` (`backend/smb/smb.go:93`), which they do not document | partial: no domain was tried | 1 |
| P138 List the shares of a server; ask for a share name when the server refuses | yes ([smb]) | yes | full for the list (`backend/smb/smb.go:482`); the question is ours | no | 1 |
| P139 Signed and encrypted connection, with a switch to turn it off | yes ([smb]) | yes | part: rclone's SMB library signs and encrypts only when the server demands it (`conn.go:377-393` and `conn.go:595-600` in `github.com/cloudsoda/go-smb2`), and rclone has no option for it. They do both whenever the server can | partial: only if the server demands it; no switch | 1? |

#### S3

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P140 Access key and secret; anonymous access to public buckets | yes ([s3]) | yes | full: empty keys mean anonymous | partial: no anonymous access and no real account were tried | 1 |
| P141 Connect to one bucket without the right to list all | yes ([s3]) | yes | full: a path in the remote | partial: only tried with servers made for tests | 1 |
| P142 Path-style addressing; old AWS2 signature; plain HTTP | yes ([s3]) | yes | full: `force_path_style`, `v2_auth`, endpoint with `http://` | partial: no AWS2 signature; plain HTTP only to this computer | 1 |
| P172 Endpoint with a path in front of the bucket name | yes, profile key `Context` ([s3], [profiles]) | yes | full: `endpoint` accepts a path (confirmed in a local test) | no | 1 |
| P143 GovCloud, China, FIPS and PrivateLink endpoints | yes ([s3], [profiles-repo]) | yes | full: `region` and `endpoint` | no | 1 |
| P144 Credentials from `~/.aws`, including `credential_process` | yes ([s3]; changelog 5.3.0) | yes | full: `env_auth`, `profile` (AWS SDK) | no: refused, because these settings can start a program | 1 |
| P145 AWS IAM Identity Center (single sign-on) in the app | yes, 5.3 ([s3]) | yes, 9.5 | part: the AWS SDK should pick up a sign-in made with the AWS command line tool (unverified); no sign-in from the app | no | 4? |
| P146 Assume a role with STS, with an MFA code | yes ([s3]) | yes | part: `role_arn` and `role_session_duration` (`backend/s3/s3.go:332-344`); no MFA question | no | 4? |
| P147 Session token with MFA | yes ([s3]) | yes | part: `session_token` typed by hand; no MFA question | no | 4? |
| P148 Web identity (OpenID Connect) with Google, Microsoft Entra ID or an own provider | yes ([aws-oidc]) | yes | part: only through AWS environment variables; no browser sign-in | no | 4? |
| P149 AWS Console sign-in | yes, documented for version 6 ([s3]) | yes, 9.6 | nothing | no | 4? |
| P150 Credentials from EC2 instance metadata | Cyberduck and CLI only ([s3]) | yes | full: `env_auth` | no: refused together with P144 | 1 |

#### Azure, Google, Backblaze, Swift

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P151 Azure account key and shared access signature | yes ([azure]) | yes | full: `key`, `sas_url` | no: a signature was sent, but no server has accepted one | 1 |
| P152 Azure with Microsoft Entra ID, browser sign-in | yes, documented for version 6 ([azure]) | yes, 9.6 | part: service principal, managed identity, or an existing `az` sign-in (`backend/azureblob/auth/auth.go`); no browser sign-in from the app | no | 4? |
| P153 Google Cloud Storage with OAuth, or through its S3 interface | yes ([gcs]) | yes | full | partial: no real account; only the sign-in was tried, at a stand-in for the service; nothing through the S3 interface | 1 |
| P154 Backblaze master key and application keys, including keys limited to some buckets | yes ([b2]; changelog 5.1.0) | yes | full: `account`, `key`. Keys limited to several buckets are unverified | no | 1 |
| P173 Swift services that give each user one container in a shared account | 5.5.0 (changelog) | 9.7.0 (changelog) | unverified; `storage_url` is the nearest option | no | 4? |
| P174 Files.com sign-in with a second factor | yes ([filescom]) | yes; browser sign-in since 9.7.0 (changelog) | part: `api_key`, or user and password (`backend/filescom/filescom.go:70-77`); no browser sign-in | no | 4? |
| P155 Swift: v1, Keystone 2 and Keystone 3, several regions | yes ([swift]) | yes | part: `auth_version`, `region`. One region per remote, while Mountain Duck shows all regions together | no | 1 |

#### OAuth services

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| P156 Browser sign-in | yes ([gdrive], [dropbox], [onedrive], [box]) | yes | full: `config/create` question and answer flow, `config/oauthstatus`, local page on `127.0.0.1:53682` (`lib/oauthutil/oauthutil.go:53`) | partial: never tried at a real service, only at stand-ins for them | 1 |
| P157 Several accounts of the same service | yes ([gdrive]) | yes | full: one remote per account | partial: two accounts were saved, but never used side by side; no real service | 1 |
| P158 Own OAuth client ID typed by the user | yes ([oauth-id]) | yes | full: `client_id`, `client_secret` | partial: never tried at a real service | 1 |
| P159 The app's own OAuth registrations | yes | yes | nothing: rclone's registrations are used at first | no | 4 |
| P160 Google Drive top folders: My Drive, shared drives, shared with me | yes, in one tree ([gdrive]) | yes | part: one remote per view with `team_drive` or `shared_with_me` | partial: a connection has only one of them, and "shared with me" is missing; no real account | 1? |
| P175 Dropbox team folders | yes, 3.4.0 (changelog) | yes ([cd-home]) | full: a path that starts with `/`, or `root_namespace` (`docs/content/dropbox.md:94-103`) | no | 1? |
| P176 Create and delete shared drives in Google Drive | 2.5.0 (changelog) | 6.6.0 (changelog) | nothing: the `drives` command only lists them | no | 5? |
| P177 Sign in again, or with another account, without a new connection | only by deleting the bookmark or the saved token ([gdrive], [onedrive], [dropbox]) | same | part: `config/update` runs the sign-in questions again | partial: another account was not tried; no real service | 1 |
| P161 Google Docs files shown as links to the browser | yes ([gdrive]) | yes | full: `export_formats` with a link type (`backend/drive/drive.go:129-131`); it can also export to Office formats | no | 1? |
| P162 Ask before downloading a file that Google flags as harmful | yes ([gdrive]) | yes | part: `acknowledge_abuse` is a fixed option; the question is ours | no | 5? |

## 2. Mountain Duck features

The Info window (permissions, metadata, bucket settings, CDN) is documented for both products. Its rows are in section 3.5 and 3.6, because the plan puts permission and metadata editing in phase 5.

### 2.1 Connect modes and mounting

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M1 Online mode: read on demand, upload when the program finishes saving, keep nothing after disconnect | yes ([md-online]) | - | part: `mount/mount` (`cmd/mountlib/rc.go:49`). With no cache rclone cannot open a file for reading and writing at once (`vfs/vfs.md`), so a small disk cache is needed and must be cleared on disconnect | partial: programs can save nowhere in an object store | 2 |
| M2 Smart Synchronization mode: local cache, offline use, background upload, on a network volume | yes ([md-sync]) | - | part: `vfs_cache_mode=full` with write-back. Folder listings are kept in memory only, there is no offline pin and no conflict handling | no | 4 |
| M3 Integrated mode on macOS (File Provider) | yes, version 5 ([md-integrated]) | - | nothing | no | 3 |
| M4 Integrated mode on Windows (Cloud Files) | yes, version 5 ([md-integrated]) | - | nothing | no | 6 |
| M5 Mode chosen per bookmark, with a default in the settings | yes ([md-ui]) | - | nothing | no | 4? |
| M6 Clear message when the mode is changed: cached files are deleted and the folder moves | yes ([md-integrated], [md-prefs]) | - | nothing | no | 4? |
| M7 Buffering switch: keep opened files until disconnect | yes ([md-prefs]) | - | full: `vfs_cache_mode` (`vfs/vfscommon/options.go:54`) | no | 2? |
| M8 Several volumes at the same time | yes ([md-ui]) | - | full: `mount/listmounts` | yes | 2 |
| M9 Choose the mount folder (not in Integrated mode) | yes ([md-prefs]) | - | full: `mountPoint` | yes: on a Mac, nothing may be there before, and on Windows it is a letter | 2 |
| M10 Volume named after the bookmark | yes ([md-ui]) | - | part: `volname`, Windows and macOS only (`cmd/mountlib/mount.go:132`); its effect on an NFS mount is unverified | partial: only tried without the whole program, and nobody has looked at what Finder and the Explorer show beside the disks | 2 |
| M160 Volume in the Finder sidebar, with an icon per service in Finder and Explorer | yes ([md-issues]); icons in 3.0.1 (changelog) | - | nothing | no | 2? |
| M161 Choosing a connected bookmark in the menu shows its volume | yes ([md-ui]) | - | nothing | no | 2? |
| M11 Fixed drive letter on Windows | yes ([md-ui]) | - | full: drive letter as mount point | yes: the CI has Windows Server 2025 for it | 6 |
| M12 Read-only volume | yes ([md-ui]) | - | full: `read_only` (`vfs/vfscommon/options.go:44`) | yes | 2 |
| M13 Reconnect volumes at sign-in (login item plus saved workspace) | yes ([md-prefs]) | - | nothing | partial: a folder that comes back after a sign-in was only tried by hand on Linux, over SSH; the two halves have tests | 2 |
| M14 Unmount or ask when the connection fails; option to stay mounted | yes ([md-online]) | - | nothing | partial: a folder always stays, says what it waits for, and works again by itself; nobody can choose that it goes | 2? |
| M162 Connect while the server cannot be reached and work with the cached files | yes ([md-compare]); fixes in 4.15.0 and 5.0.2 (changelog) | - | nothing: opening an `sftp` remote already needs the server (`backend/sftp/sftp.go:1638`), so the mount cannot start | partial: a folder can be there without its server, but no files are in it then | 3 |
| M15 Disconnect from the menu, from Finder or Explorer, or from the command line (`umount`, `net use`) | yes ([md-ui]) | - | part: `mount/unmount` covers our own menu; noticing an outside unmount is ours to test | partial: no menu; no file manager was tried, only `fusermount3`, `umount` and `diskutil` | 2 |
| M16 Connect by opening a bookmark file, also from a terminal | yes ([md-ui]) | yes | nothing | no | 5? |
| M17 Quota shown as free disk space (SFTP, SMB, WebDAV, Nextcloud, ownCloud, Swift, Dropbox, Google Drive, OneDrive, SharePoint, DRACOON) | yes, server dependent ([features]) | - | full except DRACOON: `operations/about` and `Statfs` (`vfs/vfs.go:705`). SFTP uses `statvfs@openssh.com` or a shell command; the `space-available` extension is not used | partial: only tried for SFTP and WebDAV, and without the whole program | 2 |
| M18 Turn quota display off | yes ([md-connect]) | - | part: `vfs_disk_space_total_size` sets a fixed size | no | 2? |
| M19 Warn and pause when less than 100 MB is free on the server | yes ([md-issues]) | - | nothing | no | 3? |
| M20 Symbolic links on the server shown as links when the target is inside the volume | partial ([sftp]) | - | part: `vfs_links` stores links as `.rclonelink` files; it does not show real server links | no: a link is shown as what it leads to | 4? |
| M21 Permission changes from Finder sent to the SFTP server, with an off switch | yes ([sftp]) | - | nothing: the `sftp` backend has no chmod | partial: with programs such as `chmod`, and Finder was not tried for it; it cannot be turned off | 5? |
| M22 Thumbnails from the server (ownCloud, Dropbox, Google Drive, OneDrive, SharePoint, Box) | yes ([features]) | no | nothing | no | 4? |
| M23 Computer stays awake during transfers | Windows (changelog 5.3.2) | Windows (changelog 9.5.4) | nothing | no | 6? |

### 2.2 File status and the Finder and Explorer menus

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M24 Badges for the seven states: online only, up to date, in sync (kept offline), in progress, error, paused, ignored | yes ([md-sync], [md-integrated]); Online mode has two of them ([md-online]) | - | nothing | no | 3 |
| M25 Progress on the file icon (Integrated) and in the copy window (other modes) | yes ([md-integrated]) | - | nothing | no: progress is only in filebridge itself, see T56 | 3 |
| M26 Keep offline, for files and whole folders, including files that appear later | yes ([md-sync]) | - | nothing: no pin in the cache | no | 3 |
| M27 Delete the local copy to free space | yes ([md-sync]) | - | nothing: `vfs/forget` clears folder listings, not file data | no | 3 |
| M28 macOS system items: Download Now, Remove Download | yes ([md-integrated]) | - | nothing | no | 3 |
| M29 Windows system items: Always keep on this device, Free up space | yes ([md-integrated]) | - | nothing | no | 6 |
| M30 macOS item "Do Not Sync" must not delete the server copy without asking | no: in Mountain Duck it deletes the file on the server ([md-integrated]) | - | nothing | no | 3 |
| M31 Retry after an error | yes ([md-sync]) | - | part: failed uploads are retried by themselves; `vfs/queue-set-expiry` can start one at once | partial: only in filebridge itself, for transfers (T57) and for what programs have saved in a folder, and not in the menu of the file manager | 3 |
| M32 Reload the folder | yes ([md-ui]) | - | full: `vfs/refresh`, `vfs/forget` (`vfs/rc.go:58,173`) | partial: only in the screens of filebridge, not in the menu of the file manager | 3 |
| M33 Share and Request files | yes ([md-ui]) | yes | see 2.9 | partial: only a link to one file in S3 (M107); nobody can be asked for files; not in the menu of the file manager | 4 |
| M34 Copy URL and Open URL | yes ([md-ui]) | yes | see 2.9 | partial: only a link to one file in S3 that ends (M107), and not in the menu of the file manager | 4 |
| M35 Versions | yes ([md-ui]) | yes | see 2.8 | partial: only S3, Nextcloud and what filebridge itself has replaced (2.8); a version can be looked at and saved to this computer, but not opened in a program; not in the menu of the file manager | 4 |
| M36 Info window | yes ([md-ui]) | yes | see 3.5 | partial: only in filebridge itself, not in the menu of the file manager; nothing can be changed there yet | 3 |
| M37 New bookmark for the current folder | yes ([md-ui]) | yes | part: `config/create` | partial: only in the screens of filebridge, not in the menu of the file manager | 3? |
| M38 Open an SSH terminal in the current folder | yes, SFTP ([md-ui]) | yes ([sftp]) | nothing | no | 3 |
| M39 New vault, lock vault, unlock vault | yes ([md-ui]) | yes | nothing | partial: creation, lock and unlock in filebridge. The Finder and Explorer menus are missing | 4 |
| M40 Search file contents with Spotlight and Windows Search in Integrated mode | yes ([md-issues]; changelog 5.0.0) | - | nothing; the system indexes downloaded files | no | 3? |
| M41 The same menu in Linux file managers | - | - | nothing | no | 4? |

### 2.3 Offline files and cache

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M42 Browse folders while offline | yes ([md-prefs]) | - | nothing that survives a restart: listings are in memory only | no | 3 |
| M43 Open files that were opened before while offline | yes ([md-sync]) | - | part: `full` cache keeps the parts of a file that were read, so a file may be incomplete | no | 3 |
| M44 Files kept offline are never removed by cache cleaning | yes ([md-prefs]) | - | nothing | no | 3 |
| M45 Cache size limit per bookmark (default 5 GiB) | yes, removes larger files first ([md-prefs]) | - | full: `vfs_cache_max_size`, removes the least recently used first (`vfs/vfs.md`) | no | 3 |
| M46 Cache age limit (default 30 days) | yes ([md-prefs]) | - | full: `vfs_cache_max_age`; rclone's default is 1 hour, so we must set our own | no | 3 |
| M47 Free space protection on the local disk | Integrated: the system may remove files ([md-prefs]) | - | full: `vfs_cache_min_free_space` | partial: there is no cache yet; what programs have saved, and what a page hands over, leaves 1 GB of the disk free | 3 |
| M48 Choose the cache folder (not in Integrated mode) | yes ([md-prefs]) | - | part: one cache folder for the whole process (`fs/config/config.go:821`) | no | 4 |
| M163 Cache left out of Time Machine backups | yes, 3.1.0 (changelog) | - | nothing | no | 3? |
| M49 Cached files stored in obfuscated form | yes ([md-sync]) | - | nothing: rclone stores plain files | no: what waits for its server is not encrypted on this computer | 4? |
| M50 Delete the cache with the bookmark or on a mode change, but never files that are not uploaded yet | yes; the second half is our rule ([md-sync]) | - | nothing | partial: there is no cache yet; a connection stays as long as something that programs have saved there was not sent | 3 |
| M51 Poll open folders for server changes about every minute, and check when a folder is opened | yes ([md-issues]) | - | part: `poll_interval` works only for backends with change polling (1.2). For SFTP, SMB, FTP, WebDAV and S3 we must list folders again | partial: whoever opens a folder sees what is new after some seconds, but a window that is open hears nothing | 3 |
| M52 Index Files: poll folders opened before every 10 minutes | yes ([md-prefs]) | - | nothing | no | 4 |
| M53 Do not upload temporary files (`.DS_Store`, `~$*`, `*.tmp`, `Thumbs.db` and others), with an editable list | yes ([md-issues]) | - | part: filters hide such files in a mounted folder (`cmd/mountlib/mount.md:467`), but nothing keeps them on the local disk | partial: the lock files of office programs, on a Mac also `.DS_Store` and `._*`, and what is deleted right after it was made; no list to change | 3 |
| M54 Files whose names are not allowed locally (`: / \ < > " \| ? *`) | hidden from the listing ([md-issues]) | - | full, and better: rclone replaces them with look-alike characters (`lib/encoder/encoder.go:70`) | partial: names with a slash, which only online services have, and with `\ < > \| *` were not tried | 3? |
| M164 Names with accents in both Unicode forms (NFC and NFD); names that differ only in upper and lower case | not described; an NFD bug was fixed in 5.5.0 (changelog) | - | part: `vfs_case_insensitive`, `vfs_block_norm_dupes` (`vfs/vfscommon/options.go:109-114`). The second one hides the duplicates, so the user must be told | partial: in a folder on a Mac, only the two forms were tried, and without the whole program | 2 |
| M55 Extended attributes (`._*` files): local only, with an option to upload | yes ([md-issues]) | - | part: `noappledouble` for FUSE on macOS; behaviour of an NFS mount is unverified | partial: on a Mac they stay on the computer; no option to upload them | 3? |

### 2.4 Background sync and conflicts

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M56 Upload in the background after saving | yes ([md-sync]) | - | full: write-back queue, `vfs/queue` (`vfs/rc.go:467`) | partial: not in object stores: programs cannot save there | 2 |
| M57 Waiting uploads survive a crash or restart | not stated | - | full, if the mount starts again with the same options (`vfs/vfs.md`) | yes | 2 |
| M58 Pause and resume by hand | yes ([md-sync]) | - | nothing | partial: only for single transfers (T34), not for all at once, and not for what programs have saved in a folder | 4 |
| M59 Pause by itself on network, sign-in or quota errors and resume when the server is back | yes ([md-sync]) | - | part: retries with growing waits up to 5 minutes (`vfs/vfscache/writeback/writeback.go:19`); no pause | partial: if the disk or the server is full, files fail and need another try; on a Mac only for transfers | 3 |
| M165 Pause when the computer goes to sleep, resume when it wakes up | macOS, 4.16.2 (changelog) | - | nothing | partial: no program waits for a folder when the computer goes to sleep, and after it all connections are new; only tried without a computer that sleeps | 3? |
| M60 Cancel one upload or download | yes; in Smart Synchronization only by pausing and deleting ([md-sync]), directly in the Activity panel ([md-ui]) | - | part: `job/stop` stops our own jobs, not a mount upload | partial: of a transfer only all of it and not one file; what a program has saved in a folder can be given up by itself | 4 |
| M61 Conflict: keep both versions, the existing server file gets a time stamp in its name | yes ([md-sync], [md-versions]) | - | **nothing, and the default is unsafe**: when the file changed on both sides the cache keeps the local change (`vfs/vfscache/item.go:900-931`) and uploads it over the server version without another check (`vfs/vfscache/item.go:642-657`) | partial: the new file gets the time in its name, and that of the server stays as it is | 3 |
| M166 Look for a newer version on the server when a document is opened | for Microsoft Office documents, 4.0.0 (changelog) | - | part: the cached copy is compared with the folder listing, and that can be 5 minutes old (`dir_cache_time`, `vfs/vfscommon/options.go:29`) | partial: a program can still get the version before for some seconds | 3 |
| M62 Conflict setting: rename or overwrite | yes ([md-versions]) | - | nothing. Overwrite must save the old version first | partial: only for copies (T38, T39); of what programs save in a folder, both files are always kept | 3? |
| M63 The 15 conflict cases in the Mountain Duck table, one test each | yes ([md-sync]) | - | nothing | no | 3 |
| M64 Case where we differ on purpose: a file deleted locally but changed on the server is kept on the server | no: it is deleted ([md-sync]) | - | nothing | partial: only in a folder on Linux: a program cannot delete a file that has changed since it has seen it; only tried without the whole program | 3 |
| M65 New empty files and "untitled folder" are not uploaded until named or filled | yes ([md-issues]) | - | nothing | no | 3? |
| M66 Error badge or pause depending on the kind of error | yes, table in [md-sync] | - | nothing | partial: in the list of transfers, at a folder under Connections, in the icon and as a notification; no badges in the file manager, and no pause when the server is full | 3 |

### 2.5 Activity, recent files, notifications

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M67 Menu bar or tray icon that shows activity and pause | yes ([md-sync]) | - | nothing | yes: on Linux too; *Pause everything* is for an hour, until the morning or until somebody goes on, see [design/engine.md](design/engine.md) | 4 |
| M68 Light per bookmark: not connected, connected and idle, working | yes ([md-ui]) | - | part: `vfs/stats` | no | 4 |
| M69 Sync list with speed, amount done, amount left and pending files | yes, 5 entries ([md-sync]) | - | part: `core/stats`, `vfs/queue` | partial: of a folder only what was not sent yet, without speed and progress | 4 |
| M70 Activity panel: running tasks, waiting tasks, pending mounts, with cancel | yes, version 5 ([md-ui]) | yes ([cd-browser]) | part: `job/list`, `job/stop`, `core/stats` | partial: in three places: transfers, files that were not sent, and folders that wait, under Connections | 4 |
| M71 Recent files: the last 20 changes, with kind (deleted, created, uploaded, downloaded, error) | yes ([md-sync]) | - | part: `core/transferred` keeps the last 100 finished transfers (`fs/accounting/stats_groups.go:159`), only in memory | partial: a list of transfers and not of files, with one entry for each hour in a folder; uploads and downloads look the same; nothing of what others change at the server | 4 |
| M72 Click a recent file to show it; clear the list | yes ([md-sync]) | - | nothing | partial: no click leads from the list to the folder of a file | 4 |
| M73 Program that changed the file | Windows only ([md-sync]) | - | nothing | no | 6? |
| M74 Notifications for mounted, unmounted, paused, resumed, file added, deleted, updated, removed from cache, download done, upload done, error, conflict | yes ([md-sync]) | - | nothing | partial: on Linux and Windows; only few on purpose: what needs somebody, what took longer than a minute and is done, and a folder that is away or back; never for a single file, and none on a Mac without a signed app, see [design/tray.md](design/tray.md) | 4 |
| M75 Notification when a file is locked by someone else | yes ([locking]) | - | nothing | no | 4 |
| M76 Choose which notifications to show | yes ([md-prefs]) | yes ([cd-notifications]) | nothing | no | 4 |

### 2.6 Bookmarks

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M77 Add, edit, duplicate, delete a bookmark | yes, duplicating not stated ([md-ui]) | yes ([cd-bookmarks]); duplicate in 3.6 (changelog) | part: `config/create`, `config/update`, `config/delete`. `config/create` replaces a section with the same name, and a failed save is only logged, so we must check both | yes: only the server on the way to another one cannot be changed (P120) | 1 |
| M78 Name of its own, free of rclone's naming rules | yes ([md-ui]) | yes | nothing; `description` can hold a comment | partial: names that rclone refuses, such as those with emoji or a colon, were only tried without the whole program | 1 |
| M79 Several labels per bookmark, grouped as folders in the menu | yes ([md-ui]) | macOS only ([cd-bookmarks]) | nothing | yes: the groups are above the list, because there is no menu yet | 4? |
| M80 Search field | yes ([md-ui]) | yes ([cd-bookmarks]) | nothing | yes | 4? |
| M81 Sort by hand, or by name, server or protocol; connected ones on top | connected on top is an expert setting ([md-ui]); sorting in 1.3.1 (changelog) | by hand ([cd-bookmarks]); by field in 4.1 (changelog) | nothing | partial: by name, server, type and last use, but not by hand, and connected ones are not on top | 4? |
| M82 Small, medium and large list | yes ([md-prefs]) | yes ([cd-prefs]) | nothing | partial: only two sizes | 4? |
| M83 Per-bookmark settings: mode, read-only, cache limits, versions, start path | yes ([md-ui], [md-versions]) | yes | part: rclone options per remote; the rest is ours | partial: only the start path, and for each folder whether programs can save there | 2 |
| M84 Passwords in the system key store (Keychain, Credential Manager), with a "do not save" choice | yes ([cd-connection]) | yes | nothing: rclone hides passwords with a reversible method, or encrypts the whole file with one password (`fs/config/crypt.go:277`) | partial: no choice "do not save"; the macOS keychain was only tried without the whole program. The key store has the key of one encrypted file with all passwords | 1 |
| M85 Same bookmarks in the mount app and the transfer app | yes ([md-ui]) | yes | nothing needed: filebridge is one app | yes | 1 |
| M86 Expert settings for the app, a profile or one bookmark, without a screen | yes ([hidden]) | yes | part: `options/get`, `options/set`, per-remote options | partial: only for one connection and not for the app or a profile; some options are refused | 4? |

### 2.7 File locking

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M87 Server lock while a document is open: WebDAV, ownCloud Server, ownCloud Infinite Scale, OpenCloud | yes ([locking]) | no ([webdav]) | nothing: no lock code in any backend | no | 4 |
| M88 Server lock: Nextcloud with the Files Lock app | yes ([locking]) | no | nothing | no | 4 |
| M89 Server lock: OneDrive Business and SharePoint | yes ([locking]) | no | nothing | no | 4 |
| M167 Check a SharePoint file out when it is locked, and in again afterwards | 4.4.0 (changelog) | no | nothing | no | 4? |
| M90 Server lock: Dropbox Professional and Business | yes ([locking]) | no | nothing | no | 4 |
| M91 Server lock: Files.com | yes in [features], not listed in [locking] | no | nothing | no | 4? |
| M92 Integrated mode: a file locked by someone else becomes read-only | yes ([locking]) | - | nothing | no | 4 |
| M93 Lock owner files on servers without locks (Microsoft Office, Access, LibreOffice, OpenOffice, Euro-Office); owner files stay hidden | yes ([locking]) | - | nothing | no: the lock files of office programs stay on this computer, so nobody else sees them | 4 |
| M94 Release our locks after a crash or a rename | bug fixes in changelog 5.4.1 | - | nothing | no | 4? |
| M95 Locking switch, off by default | yes ([md-prefs]) | - | nothing | no | 4 |
| M168 Locking off for one connection only | WebDAV, by a profile without locks ([profiles-repo]) | - | nothing | no | 4? |

### 2.8 Versions

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M96 List, open, restore and delete old versions: S3 | yes ([md-versions]) | yes | part: `versions` and `version_at` show old versions (`backend/s3/s3.go:613-618`), restore is a server-side copy we must build | partial: an old version can be saved to this computer, but not put back in its place or deleted by itself; no account at Amazon | 4 |
| M97 List, open, restore and delete old versions: Backblaze B2 | yes ([md-versions]) | yes | part: `versions` and `version_at` (`backend/b2/b2.go:117-122`); uploads are refused in that view | no | 4 |
| M98 List, open, restore and delete old versions: Google Cloud Storage | yes ([md-versions]) | yes | nothing | no | 4 |
| M99 List, open, restore: OneDrive | yes ([md-versions]) | yes | part: rclone only deletes old versions (`backend/onedrive/onedrive.go:2395`) | no | 4 |
| M100 List and open: SharePoint | yes, no restore ([md-versions]) | yes | nothing | no | 4 |
| M101 List, open and delete: Google Drive | yes, no restore ([md-versions]) | yes | nothing; `keep_revision_forever` only keeps them | no | 4 |
| M102 List, open, restore: Dropbox | yes ([md-versions]) | yes | nothing | no | 4 |
| M103 List, open, restore: Nextcloud and ownCloud | yes ([md-versions]) | yes | nothing | partial: a version can only be saved to this computer; not for ownCloud, and no real Nextcloud was tried | 4 |
| M104 List, restore and delete: DRACOON | yes, no preview ([md-versions]) | yes | nothing | no | 4 |
| M169 Go back to an old version: Spectra BlackPearl | yes, nothing more than that ([features]) | yes | unverified: `versions` with the S3 preset | no | 4? |
| M105 Own versions for servers without them (FTP, SFTP, WebDAV, SMB, Swift), in a folder next to the file | yes, `.duckversions` ([md-versions], [md-info]) | yes, 9.0 ([cd-edit]) | part: `backup_dir` and `suffix` save replaced files in copy and sync jobs (`fs/config.go:282-287`); nothing for a mount | partial: in the trash beside the file, and not for Swift | 4 |
| M106 Number of own versions (default 5), pattern of files to include, switch per bookmark | yes ([md-versions]) | yes ([cd-edit]) | nothing | no | 4 |

### 2.9 Sharing

Our menu item must say what the link does. For S3, "Share" in Mountain Duck makes the file public for good, while "Copy URL, Signed" makes a link that expires.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M107 S3 link that expires (pre-signed) | yes: 1 hour, 24 hours, 1 week, 1 month with the old signature ([presigned]) | yes | full, up to 7 days: `operations/publiclink` (`backend/s3/s3.go:3323`) | partial: for 7 days at most; never tried at a real service | 4 |
| M108 S3 public file through its access list | yes ([share]) | yes | nothing for an existing file; `acl` works at upload | no | 4 |
| M109 Azure link that expires (shared access signature) | yes, 24 hours ([azure]); several lifetimes in 4.13.6 (changelog) | yes | nothing: `azureblob` has no link call | no | 4 |
| M110 Swift link that expires (temporary URL) | yes ([share]) | yes | nothing | no | 4 |
| M111 Google Cloud Storage public link | yes in [features]; the page says signed links are not supported ([gcs]) | yes | nothing | no | 4 |
| M170 Google Cloud Storage address that works only for signed-in people who are on the access list | yes ([gcs]) | yes | nothing; the address follows a fixed pattern | no | 4? |
| M112 Backblaze B2 link, 7 days | yes ([share]) | yes | full (`backend/b2/b2.go:1680`) | no | 4 |
| M113 Google Drive link, file and folder | yes ([share]) | yes | full (`backend/drive/drive.go:3161`) | no | 4 |
| M114 OneDrive and SharePoint link, file and folder | yes ([share]) | yes | full, with password, scope and end date (`backend/onedrive/onedrive.go:319-346`) | no | 4 |
| M115 Dropbox link, file and folder, with password | yes, password on paid plans ([share], [dropbox]) | yes | part: link and end date, no password (`backend/dropbox/dropbox.go:1460`) | no | 4 |
| M116 Box link, file and folder, with password | yes ([share]) | yes | part: link only, no password or end date (`backend/box/box.go:1184`) | no | 4 |
| M117 Files.com link | yes ([features]) | yes | full, with end date (`backend/filescom/filescom.go:678`) | no | 4 |
| M118 Nextcloud and ownCloud link, public with a password, or for one user who gets an email | yes ([share]) | yes | nothing | no | 4 |
| M119 DRACOON link with password | yes ([share]) | yes | nothing | no | 4 |
| M120 Request files (upload link): Nextcloud, ownCloud, Dropbox, DRACOON | yes ([share]) | yes; [cd-home] also names Box, [share] and [features] do not | nothing | no | 4 |
| M121 Links for the other rclone backends that support them | no | no | full: `operations/publiclink`; backends are marked "links" in 1.2 | no | 4 |
| M122 Remove a link again | not documented as an action | - | part: `unlink`, only some backends honour it | no: a link to a file in S3 works until its end | 4? |
| M123 Web address of a file on an FTP, SFTP or WebDAV web server (Web URL in the bookmark) | yes, but only Cyberduck can edit it ([share]) | yes ([cd-bookmarks]) | nothing | no | 4 |

### 2.10 Cryptomator vaults

All rows need our own code. rclone's `crypt` backend is a different format and is listed in 1.2.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M124 Open vaults of format 7 and 8 made by the Cryptomator apps | yes ([cryptomator]) | yes | nothing | partial: format 8 verified with Cryptomator CLI. The format 7 fixture was generated locally | 4 |
| M125 Create a vault (format 8) that the Cryptomator apps can open | yes ([cryptomator]) | yes | nothing | yes: the engine creates a vault and exchanges files with Cryptomator CLI 0.7.1 in both directions | 4 |
| M126 Find a vault when its folder is opened and ask for the passphrase, with an off switch | yes ([cryptomator]) | yes | nothing | yes: the folder says that it is a vault, with a button that opens it and one after which it says nothing any more. Nobody is asked for the passphrase before that | 4 |
| M127 Lock and unlock by hand | yes ([cryptomator]) | yes | nothing | yes: also with `lock` and `unlock`. What waits for the vault goes on after the unlock | 4 |
| M128 Save the passphrase in the system key store | yes ([cryptomator]) | yes | nothing | partial: the macOS keychain was only tried without the whole program, see M84. The key store has the key of one encrypted file with all passwords. There is a choice not to save the passphrase | 4 |
| M129 Several open vaults on one connection | yes ([cryptomator]) | yes | nothing | yes: each vault is a connection of its own, with its own lock | 4 |
| M130 Move files into and out of a vault | yes ([cryptomator]) | yes | nothing | partial: move in both directions between a local folder and an SFTP vault, with restoration from each trash. A folder in the trash goes for good only while nothing in it changes, and never over FTP | 4 |
| M131 Vaults on the local disk, for example in another sync client's folder | yes ([vault-local]) | yes | nothing | partial: local reads and writes tested without another sync client | 4 |
| M132 Keep a backup of the master key file | yes ([cryptomator]) | yes | nothing | yes: save a ZIP at creation or export the last verified key files from the local command line | 4 |
| M171 Rename a vault without decrypting its contents | a locked vault only ([cryptomator]); fix for unlocked ones in 5.5.0 (changelog) | same, fix in 9.7.0 (changelog) | nothing | no | 4 |
| M172 Delete a whole vault | only while it is locked ([cryptomator]) | same | nothing | no | 4 |
| M173 Lock and unlock without a network connection | no ([cryptomator]) | - | nothing | yes: the encrypted file with the passwords has a copy of the two key files of the vault | 4? |
| M174 Vault inside a vault | not stated | no ([cryptomator]) | nothing | partial: only reading, and only tried without the whole program | 4? |
| M175 Padlock mark on names that were decrypted | not stated | yes ([cryptomator]) | nothing | yes: a vault is a connection of its own, so all names of a list were decrypted or none, and the padlock is above the list | 4? |
| M133 Name shortening above 146 UTF-8 bytes with the usual limit | no ([cryptomator]) | no | nothing | yes: short and long names survive changes by both filebridge and Cryptomator CLI | 4? |
| M134 Change the vault passphrase | no ([cryptomator]) | no | nothing | no | 4? |

### 2.11 App, updates and support

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M135 Menu bar app on macOS, tray app on Windows; Dock icon as an option | yes ([md-ui]); the Dock icon is an expert setting ([md-issues]) | - | nothing | partial: an icon with a menu, on Linux too, which opens the folders and the screens; no icon in the Dock, and it is no app that somebody can install | 4 |
| M136 Start at sign-in | yes ([md-prefs]) | - | nothing | partial: nobody has tried a sign-in at the screen of a Mac; there, launchd reads the file as at a sign-in | 2 |
| M137 Update check and self-update, with release, beta and snapshot channels | yes ([md-prefs]) | yes ([cd-prefs]) | nothing usable: `selfupdate` replaces the rclone program | no | 5? |
| M138 User interface in many languages | 22 languages ([md-home]), Norwegian since 5.1.0 (changelog) | thirty languages ([cd-prefs]) | nothing | no | 5? |
| M139 Log file with rotation, debug switch, "show log" button, record of requests and answers | yes, without the record of requests ([md-support]) | yes ([cd-support]) | full: `log_file`, `log_file_max_size`, `log_file_max_backups` (`fs/log/log.go:21-41`), log level, `dump` for requests. `dump` can write passwords, so it needs a warning | partial: only a debug switch; no log file, no button, no record of requests | 0? |
| M140 Error record and crash reports the user can attach; nothing is sent by itself | files on disk ([md-support]); a crash report can also be sent, and the IP address is then stored ([md-privacy]) | same ([cd-support], [cd-privacy]) | nothing | no | 5? |

### 2.12 Installation and company rollout

The plan lists company packages as a feature but gives them no phase. Apple, Homebrew and Linux packages are listed in the open source section of the plan, also without a phase.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M141 Install without administrator rights | yes ([md-install]) | not stated | nothing | no | 3? |
| M142 macOS package for device management (PKG) | yes ([md-install]) | yes, download in the changelog | nothing | no | 4? |
| M143 Windows package for all users, silent install (MSIX, Intune, Group Policy) | yes ([md-install]) | MSI ([cd-install]) | nothing | no | 6? |
| M144 Bookmarks, profiles and default settings placed on the computer by an administrator | yes ([md-install]); profiles for all users on Windows since 5.4.0 (changelog) | yes ([hidden]) | nothing | no | 4? |
| M145 Mac App Store and Windows Store versions | yes, with fewer functions ([md-install], [md-ui]) | yes ([cd-faq]) | nothing | no | none: no decision in the plan |
| M146 Windows Server 2022 and 2025, Remote Desktop, Citrix desktops | yes ([md-winserver]) | - | nothing | partial: only Windows Server 2025, and only as far as L19 | 6? |
| M147 Integrated mode without a file system driver | yes ([md-winserver]) | - | nothing | no | 6 |
| M176 Company rule that allows only the Online mode, so that no files stay on the computer | in the white-label version ([md-enterprise]) | - | nothing | no | 4? |
| M177 Settings that follow the user on a Windows roaming profile | yes ([md-winserver], [md-compare]) | - | nothing | no | 6? |
| M178 White-label version with its own name, icon and profiles | yes, for large customers ([md-enterprise]) | - | nothing | no | none: not in the plan |
| M148 Complete uninstall, including cache and saved passwords, with a warning for files not uploaded yet | manual steps, no warning ([md-install]) | manual steps ([cd-install]) | nothing | no | 5? |

Not counted as features: licence keys, trial licences and per-user licensing ([md-licensing]). filebridge is open source and does not need them.

### 2.13 Known limits of Mountain Duck to test or do better

These rows are limits and not features. "Yes" means that a test shows what filebridge does better, or that it does not have the limit.

| Limit | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| M149 Two versions on the server when Windows Explorer writes an empty file first | happens in Online mode ([md-issues]) | - | full: write-back uploads the finished file | no | 6 |
| M179 Explorer deletes a file before it writes the new one | happens; on S3 it leaves a delete marker ([s3]) | - | **nothing, and a risk**: a delete in the mount goes to the server at once (`vfs/file.go:682`). If the upload that follows fails, the server has neither version | no | 2 |
| M150 Servers that need the file size before the upload starts (kDrive, PHP behind FastCGI) | fails in Online mode ([kdrive], [fastcgi]) | - | full: with the disk cache the size is known | no | 2 |
| M151 File owner is lost when an editor saves through a temporary file | happens over SFTP ([sftp]) | - | nothing; same problem expected | no | 3? |
| M152 Windows paths longer than 260 characters | files are missing unless long paths are enabled ([md-issues]) | - | unverified | partial: on this computer only in lists and for single steps, without the whole program; on the drive of a server with all of it | 6 |
| M153 Files starting with a dot hidden on Windows | only with an expert setting ([md-issues]) | - | unverified | no | 6? |
| M154 Quick Look only for downloaded files | yes, a limit ([md-issues]) | - | nothing | no | 3? |
| M155 Drag in Integrated mode moves instead of copies | macOS behaviour ([md-ui]) | - | nothing; needs a warning when it removes the source | no | 3? |
| M156 Previews, thumbnails and virus scanners download whole files | the page advises to turn previews off ([md-issues]) | - | part: `vfs_cache_mode=full` reads only the parts that are asked for | no | 2? |
| M157 Programs with known trouble on a mounted volume: Adobe Acrobat and Premiere, Preview, Sublime Text, VLC, `rsync`; security programs from Kaspersky, ESET, Bitdefender and Sophos | listed with workarounds ([md-issues]) | - | unverified; use the list as a manual test plan | partial: only `rsync` was tried | 2? |
| M158 Servers that store times in whole seconds make copy tools send files again | the page advises an option of `robocopy` ([md-issues]) | - | full for our own jobs: `modify_window`; a mount is unverified | partial: in a folder in which programs save, only on Linux, and only if the server sets the time of a file | 2? |
| M180 Badges missing because other programs add their own (Finder extensions, limit on Windows overlay icons) | happens outside Integrated mode ([md-issues]) | - | nothing | no | 4? |
| M181 Volume as a target for Time Machine or Windows Backup | no ([md-issues]) | - | nothing | no | none: these programs do not accept such volumes |
| M159 Volume usable by background services and other users on Windows | no ([md-issues]) | - | part: `allow_other` on Linux and macOS, unsupported on Windows | no | none: per-user sign-in is the safer default |

## 3. Transfer client features (Cyberduck)

Mountain Duck has no browser window and no transfer window, so its column is mostly `-` here.

### 3.1 Browser

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T1 Two panels, local or remote on either side | - | no: two windows side by side ([cd-browser]) | part: `operations/list` for both sides | yes | 1 |
| T2 List view and outline view with expandable folders | - | yes ([cd-browser]) | part: `operations/list` | partial: no folders that open in place | 1 |
| T129 Path field with a button for one level up, back and forward, "Go to folder" | - | yes ([cd-browser]); the last two in 2.8.2 and 2.1 (changelog) | nothing | yes | 1 |
| T3 Tabs or several windows | - | tabs on macOS ([cd-browser]) | nothing | yes: as tabs of the browser | 1? |
| T4 Sort by column, choose columns, including kind, region, checksum and storage class | - | yes ([cd-browser], [swift]); checksum in 8.0.0 and storage class in 7.5.0 (changelog) | nothing | partial: only by name, size and time; no choice of columns | 1 |
| T5 Filter the current folder | - | yes ([cd-browser]) | nothing | yes | 1 |
| T6 Search in all subfolders, with `*` and `?` | - | yes ([cd-browser]) | full: `operations/list` with `recurse` and a filter | yes | 5? |
| T7 Search with the server's own index | - | yes: Google Drive, Dropbox, S3, Backblaze B2, OneDrive ([cd-browser]). [features] gives a different list | part: `drive` has a `query` command (`backend/drive/drive.go:3958`); nothing for the others | no | 5? |
| T8 Browse the local disk | - | yes ([cd-browser]) | full: `local`, `core/disks` | yes | 1 |
| T9 New folder, new empty file | yes, in Finder | yes ([cd-browser]) | part: `operations/mkdir`; an empty file needs an upload | partial: in object stores other than S3, neither was tried | 1 |
| T10 Rename, move, duplicate; cut, copy and paste | yes, in Finder | yes ([cd-browser]) | full: `operations/movefile`, `operations/copyfile`, `sync/move` | partial: nothing can be renamed or moved in object stores other than S3, nor from S3 to another bucket or connection | 1 |
| T11 Ask before renaming or moving; name pattern for duplicates | - | expert settings ([cd-browser]) | nothing | partial: only before a move with the mouse; a duplicate is always called `name (2)` | 5? |
| T12 Delete to the service's trash | - | Google Drive ([cd-browser]); iRODS by its own setting ([irods]) | full where the service has a trash; the default differs per backend, for example `use_trash` (`backend/drive/drive.go:370`) and `hard_delete` (`backend/onedrive/onedrive.go:308`) | no: things go to a trash of filebridge itself, see N11 | 1 |
| T13 Folder delete, move and copy with one request where the server can | yes, table in [features] | yes | part: `operations/purge` and server-side folder move where the backend has them; a folder copy goes file by file | partial: a folder is copied file by file | 1 |
| T14 Create a symbolic link | SFTP, 1.0 (changelog) | SFTP, some FTP servers ([cd-browser]) | nothing for `sftp`; `netstorage` has a `symlink` command | no | 5? |
| T15 Show hidden files | - | yes ([cd-browser]) | nothing needed: rclone lists them | yes | 1 |
| T16 Show old versions and unfinished uploads in the list | - | yes ([cd-browser], [s3], [b2]) | part: `versions` option; `list-multipart-uploads` for S3 (`backend/s3/s3.go:3490`) | partial: only old versions, in a window of their own for one file | 5? |
| T17 Folder badges: no access, read-only, upload-only | - | yes ([cd-browser]) | nothing | no | 5? |
| T18 Folder size | yes ([md-info]) | yes ([md-info]) | full: `operations/size` | yes | 1 |
| T130 One Info window that follows the selection, or several to compare files | not stated for Finder and Explorer | yes ([cd-browser]) | nothing | partial: it follows the selection; two files are not shown side by side | 5? |
| T19 Quick Look preview with the space bar | downloaded files ([md-issues]) | macOS ([cd-browser]) | part: `operations/getfile` returns up to 2 MiB; larger files need a download | partial: pictures (PNG, JPEG, GIF, WebP) and the beginning of a text, with F3; no PDF, sound or film | 5? |
| T20 Open or copy the web address, also for several files | yes ([md-ui]) | yes ([cd-browser]) | see 2.9 | partial: see M34 | 4 |
| T21 Open a terminal in the current folder: Terminal, iTerm2, OpenSSH, WSL, PuTTY | yes, SFTP ([md-ui]) | yes ([sftp]) | nothing | no: see M38 | 5? |
| T22 Send a command to the server (SSH, FTP) | - | yes ([sftp], [ftp]) | nothing | no | 5? |
| T23 Make and unpack ZIP and TAR on the server (SSH) | - | yes ([sftp]) | part: `archive create` and `archive extract` run on this computer, only as commands, not in the API | no | 5? |
| T24 Print the folder listing, save it as PDF or copy it as text | - | yes ([cd-browser]); as text in 3.6 (changelog) | nothing | partial: only as text | 5? |
| T25 Drag and drop: from and to the file manager, from and to other programs | yes, in Finder | yes ([cd-browser], [cd-upload]); to other programs on macOS since 9.7.0 (changelog) | nothing. A browser page has limits here that need a check | partial: only from other programs into filebridge | 1? |
| T26 Folders open by themselves while dragging | - | yes ([cd-browser]) | nothing | yes | 5? |
| T27 Drop files on a bookmark or on the Dock icon to upload | - | yes ([cd-upload]) | nothing | no | 5? |
| T28 Upload from the Finder "Services" menu | - | macOS ([cd-upload]) | nothing | no | 5? |
| T29 Reopen windows and connections after a restart | yes, volumes ([md-prefs]) | yes ([cd-browser]) | nothing | partial: only the folders of this computer that show a server (M13) | 5? |
| T30 Double-click action, Return key action, start with a chosen bookmark | - | yes ([cd-browser], [cd-bookmarks]) | nothing | yes: preview, details, edit or read; both keys do the same; the start is `filebridge ui ID:PATH` | 5? |
| T31 Change the toolbar, list font size | - | yes ([cd-browser], [cd-download]) | nothing | no | 5? |
| T32 Ask before listing very large folders | - | yes ([cd-browser]) | nothing | partial: nobody is asked, but a list that takes long can be stopped | 1? |

### 3.2 Transfers

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T33 Transfer list that survives a restart | - | yes ([cd-transfer]) | nothing: rclone jobs live in memory | yes | 1 |
| T34 Start, stop, restart one transfer; add one for later | - | yes ([cd-transfer], [cd-download]) | part: `job/stop`, `_async` | partial: none can be added for later, and one that has ended well cannot start again | 1 |
| T35 **Resume a half-finished upload** (FTP, SFTP, WebDAV, S3, Backblaze B2, Swift, ownCloud Infinite Scale; SMB and SabreDAV since 9.7) | yes, large files (changelog 5.0.0, 5.5.0) | yes ([cd-transfer]) | nothing: the file starts again from zero | partial: SFTP, SMB and S3; over FTP and WebDAV and to other object stores and services it begins again | 5? |
| T36 **Resume a half-finished download** | - | yes: FTP, SFTP, WebDAV, S3 and Swift ([cd-transfer]); every protocol except Spectra BlackPearl, with limits for FTP and DRACOON ([features]) | nothing for a stopped job; reads can start at an offset, so we can build it | partial: from all of these but Swift, and also from SMB; from B2, Google, Dropbox, OneDrive and Box too, but none of these services was asked | 5? |
| T37 Existing file: ask | - | yes ([cd-transfer]) | nothing | partial: only for files from another program; for all others it is chosen before the copy, see T38 | 1 |
| T38 Existing file: overwrite, compare, skip | - | yes ([cd-transfer]) | full: `ignore_times`, `checksum`, `ignore_existing` | partial: nothing can be replaced in object stores; files are compared by time and size, not by checksum. The old version goes to the trash | 1 |
| T39 Existing file: rename the new one, or rename the existing one, with a time stamp | - | yes ([cd-transfer]) | part: `suffix` and `backup_dir` rename the existing one | partial: only the new file gets another name, and none has a time stamp | 1 |
| T40 Replaced local files go to the trash | - | yes ([cd-transfer]) | nothing | yes: into the trash of filebridge, not into that of the system | 1 |
| T41 Untick single files before the transfer starts | - | yes ([cd-transfer]) | full: `files_from` filter per job (`fs/filter/filter.go:39`) | no | 5? |
| T42 Speed limit for everything | - | yes ([cd-transfer]) | full: `core/bwlimit`; also limits by time of day | yes: our own limiter, for programs in volumes too; to object stores other than S3, whole parts of a file go out at once | 1? |
| T43 Speed limit for one transfer | - | yes ([cd-transfer]) | part: `bwlimit_file` in the job's own settings limits each file, not the whole transfer | yes: for the whole transfer, also while it runs | 5? |
| T44 Limit the number of connections, per app and per bookmark | - | yes ([cd-transfer]) | full: `transfers`, `max_connections`, `connections` for SFTP | partial: only as a setting of an FTP or SFTP connection, and only tried without the whole program | 1 |
| T45 Use a single connection for servers that allow only one | - | yes ([cd-transfer]) | part: `concurrency` for FTP can deadlock when set too low, as its own help text says (`backend/ftp/ftp.go:88`) | partial: only reading was tried, without the whole program | 1? |
| T46 Large downloads in several parts at once | - | yes, over 100 MB ([cd-download]) | full: `multi_thread_streams`, from 256 MiB (`fs/config.go:469`) | no | 1 |
| T47 Large uploads in several parts at once | yes, table in [features] | yes | full: part upload in S3, B2, Azure and others; also `sftp` option `multithread_upload` | no: large files go to S3 in parts, but no test says that several are on their way at once | 1 |
| T48 Part size for large uploads | expert setting ([s3], [swift]) | yes | full: `chunk_size` per backend | no: there is a setting for S3, but no test looks at the parts | 5? |
| T49 Start copying while folders are still being listed | - | yes, 9.7 ([cd-transfer]) | full: default behaviour; `check_first` turns it off | no: all folders are read first | 1 |
| T50 Upload under a temporary name, rename when complete | - | yes ([cd-upload]) | full: `partial_suffix`, on by default where the backend can rename | yes: in object stores, a file appears only when it is complete | 1 |
| T51 Skip files by pattern (regular expressions) | - | yes ([cd-transfer]) | full: filters accept `{{regexp}}` | no | 1? |
| T52 Send some files first by pattern | - | expert setting ([cd-transfer]) | part: `order_by` sorts by name, size or time only | no | 5? |
| T53 Keep modification dates of files and folders | yes, table in [features] | yes ([cd-transfer]) | full where the server allows it. On S3 both use the `mtime` metadata field, so dates written by one can be read by the other ([s3]) | partial: not the dates of folders | 1 |
| T131 Set the creation date of uploaded files (Backblaze B2, Box, Google Drive) | 4.15.0 (changelog) | 8.7.0 (changelog) | part: metadata field `btime` for new files on Google Drive (`docs/content/drive.md:1555`); nothing for B2 and Box | no | 5? |
| T54 Set permissions on uploaded and downloaded files | - | yes ([cd-transfer]) | nothing for SFTP and FTP uploads; `metadata` keeps them for local files | no: a new version only gets the permissions of the file that it replaces | 5? |
| T55 Check the hash after upload and download | yes, a setting for uploads ([features]) | yes, a setting for uploads ([features]); downloads too for some services ([cd-home]) | full where both sides have a common hash. **If there is none, rclone accepts the file by size alone** (`fs/operations/copy.go:290-302`) | partial: a download is compared with what has arrived, not with the checksum that the server has | 1 |
| T56 Speed, amount and time left; progress on the Dock or taskbar icon | yes ([md-sync]) | yes ([cd-transfer]) | part: `core/stats` | partial: no progress on the icon in the Dock or taskbar | 1 |
| T57 Retry failed network requests, with a count and a wait | yes ([gdrive]) | yes ([cd-connection]) | full: `retries`, `retries_sleep`, `low_level_retries` | partial: nobody can set the number of tries and the wait | 1 |
| T137 Download into another folder or under another name | - | 2.7 and 2.3 (changelog) | full: `operations/copyfile` takes any target | partial: not under another name | 1 |
| T138 When one file of many fails: ask whether to go on or to stop | - | 4.4 (changelog) | part: rclone goes on with the other files and reports the error at the end; the question is ours | no: it always goes on, and names what has failed at the end | 1? |
| T139 Warn before quitting while transfers are running | - | 2.4 (changelog) | nothing | partial: only as long as a page hands files over, or something that programs have saved was not sent; all other transfers go on after the next start | 1? |
| T58 Download from a typed web address | - | yes ([cd-download]) | full: `operations/copyurl` | no | 1? |
| T59 Open the file, or show it in the file manager, when done | - | yes ([cd-transfer]) | nothing | no | 5? |
| T60 Remember the source address of a download; macOS quarantine flag | flag on files in the cache, 3.3.0 (changelog) | macOS ([cd-download]) | nothing | no | 5? |
| T61 Remove finished transfers from the list by itself | - | yes ([cd-transfer]) | nothing | no | 1? |

### 3.3 Compare, synchronize, copy between servers

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T62 Compare two folders and show the difference | - | yes, before a synchronization ([cd-sync]) | full: `operations/check` with a combined report (`fs/operations/rc.go:751`) | yes | 5 |
| T63 Synchronize: download only | - | yes ([cd-sync]) | full: `sync/copy` | partial: from an FTP server or an online service, nothing that is gone there is deleted here; never tried with a real online service | 5 |
| T64 Synchronize: upload only | - | yes ([cd-sync]) | full: `sync/copy` | partial: never tried with a real online service | 5 |
| T65 Synchronize: both directions, newer file wins, nothing deleted | - | yes, "mirror" ([cd-sync]) | part: two `sync/copy` runs with `update`. `sync/bisync` also deletes and is called an advanced command by rclone | no: only one direction at a time, see T63 and T64 | 5 |
| T66 Untick single files in the preview | - | yes ([cd-sync]) | part: `files_from` | yes | 5 |
| T67 Copy between two different servers | - | yes, through this computer ([cd-copy]) | full: `sync/copy`, `operations/copyfile`, through this computer | yes | 1 |
| T68 Copy on the server without downloading | yes, table in [features] | yes ([cd-copy]) | part: most backends. Missing in rclone but present in Cyberduck: SMB, SFTP servers with the copy extension (rclone offers hard links instead, `backend/sftp/sftp.go:613`), DRACOON, iRODS | no: only renames and moves in S3 are copied by the service | 1 |

### 3.4 Editing remote files

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T69 Open in a local editor, upload on every save | - | yes ([cd-edit]) | part: `operations/copyfile`; watching the file is ours | yes: in the usual program or in the editor of a terminal; not tried by people on a Mac and on Windows yet | 5 |
| T70 No upload when the content did not change | - | yes ([cd-edit]) | full: compare by hash | yes | 5 |
| T71 Editor by file type, always the same editor, or another one for this file | - | yes ([cd-edit]) | nothing | partial: only the usual one of the system by file type, and `$EDITOR` in a terminal | 5 |
| T72 Refuse to overwrite when the server file changed while editing | not documented | not documented | part: fingerprint of size, time and hash; the rule is ours | yes: nothing is replaced, and a person is asked; in a mounted folder both versions are kept (M61) | 5 |
| T73 Keep edited copies after a crash | - | not documented | nothing | yes: what was saved is sent after the next start, also if it was saved while nothing ran | 5? |

### 3.5 Permissions, metadata and bucket settings

Both products show these in the Info window ([md-info], [cd-info]); the two pages are identical.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T74 UNIX permissions with checkboxes or octal number, for several files, with subfolders (SFTP, FTP, local) | yes ([md-info]) | yes | nothing for `sftp` and `ftp`; `local` has `mode` as metadata | partial: only with `chmod` in a folder on Linux, over SFTP | 5 |
| T75 Change owner or group | - | through a command only ([sftp]) | nothing | no | 5? |
| T76 Access list: S3 and Google Cloud Storage per user and group | yes ([md-info], [s3], [gcs]) | yes | part: fixed access list at upload; nothing for existing files | no | 5 |
| T132 Default access list for new files and buckets; new buckets with access lists turned off | yes ([s3], [gcs]) | yes | part: `acl` and `bucket_acl` for S3, `object_acl`, `bucket_acl` and `bucket_policy_only` for Google Cloud Storage; a new S3 bucket gets the owner setting of the service | no | 5? |
| T77 Access: public or private bucket or container on Backblaze B2 and Azure | yes ([b2], [azure]) | yes | part: `public_access` when a container is made on Azure | no | 5? |
| T78 Read and edit metadata and HTTP headers, also for several files: S3, Google Cloud Storage, Azure, Backblaze B2, Swift, Google Drive, Box, WebDAV | yes, table in [features] | yes | part: `operations/list` and `operations/stat` read metadata for S3, Azure and Google Drive; changing it in place works for Google Drive but not for S3 and Azure, where the file must be written again. Nothing for B2, Swift, Google Cloud Storage, Box, WebDAV | no | 5 |
| T79 Default headers for uploads, including Cache-Control (S3, Azure, Swift) | expert setting ([s3], [azure], [cloudfiles]) | yes | full where metadata can be written: `metadata_set` (`fs/config.go:685`) | no | 5? |
| T80 Content type set on upload | yes, table in [features] | yes | full where the backend can store it | partial: only in S3, and only tried without the whole program | 1 |
| T81 Region when creating a bucket (S3, Google Cloud Storage, Swift, Backblaze B2) | yes, asks ([s3]); services in [features] | yes, from settings | part: `region` and `location_constraint` for S3, `location` for Google Cloud Storage, `region` for Swift, fixed per remote. Nothing for B2 | no | 5? |
| T82 Storage class: default and per file or folder (S3, Google Cloud Storage) | yes ([md-info]) | yes | full for S3: `operations/settier`, `operations/settierfile`; part for Google Cloud Storage: `storage_class` at upload only. rclone can also change the tier on Azure | partial: only for new files in S3, as a setting of the connection, and only tried without the whole program | 5? |
| T83 Blob type for uploads (Azure): block, page or append | expert setting ([azure]) | yes | part: block blobs only | no | none: rarely useful |
| T84 Encryption on the server: S3 keys, KMS keys with a list to choose from | yes ([s3]) | yes | part: `server_side_encryption`, `sse_kms_key_id` at upload; no key list, no change for existing files | no | 5? |
| T85 Turn bucket versioning on or off (S3, Google Cloud Storage, B2, Spectra BlackPearl) | yes ([md-info]) | yes | part: S3 command `versioning` through `backend/command` (`backend/s3/s3.go:3563`); nothing for the others | no | 5? |
| T86 MFA delete (S3) | yes ([md-info]) | yes | nothing | no | 5? |
| T87 Lifecycle rules (S3, Google Cloud Storage, B2) | yes, table in [features] | yes | part: B2 command `lifecycle` (`backend/b2/b2.go:2437`); nothing for the other two | no | 5? |
| T88 Access logging (S3, Google Cloud Storage, Azure) | yes ([md-info]) | yes | nothing | no | 5? |
| T89 Transfer acceleration (S3) | yes ([s3]) | yes | part: `use_accelerate_endpoint` uses it; it cannot turn it on for a bucket | no | 5? |
| T90 Buckets where the requester pays | yes, by default ([s3]) | yes | full: `requester_pays`, off by default | partial: only tried without the whole program, at servers made for tests | 1? |
| T133 Upload into buckets with Object Lock | yes ([features]; changelog 4.15.4) | yes | full: `object_lock_mode` and related options (`backend/s3/s3.go:853`) | no | 1? |
| T91 Restore from Glacier, with speed and number of days | no ([s3]) | yes ([s3]) | full: S3 command `restore` and `restore-status` (`backend/s3/s3.go:3386`) | no | 5? |
| T92 Static website settings of a bucket (S3, Google Cloud Storage) | yes ([s3], [gcs]) | yes | nothing | no | 5? |
| T93 Clean up unfinished multipart uploads | - | shows them; delete by hand ([s3]) | full: `operations/cleanup` or command `cleanup` | no | 5? |

### 3.6 Content delivery networks

The plan does not mention CDN management. It is documented in both products, so it must stay on this list until the user decides.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T94 Amazon CloudFront: create and edit a distribution for a bucket or a web server, own domain names, index file, logging, status, addresses in the "Copy URL" menu | yes ([cloudfront], [md-info]) | yes | nothing | no | none: not in the plan, needs a decision |
| T95 CloudFront: remove files from the edge cache | yes ([md-info]) | yes; CLI `--purge` ([cli]) | nothing | no | none: needs a decision |
| T96 Akamai for Rackspace Cloud Files | yes ([akamai]) | yes | nothing | no | none: needs a decision |
| T134 Read an S3 bucket through its CloudFront address | yes ([cloudfront]) | yes | part: `download_url` for downloads (`backend/s3/s3.go:557`); folder listing through that address is unverified | no | none: needs a decision |
| T97 KeyCDN push zone | yes, plain FTPS ([keycdn]) | yes | full: `ftp` | no | 1 |

CloudFront streaming (RTMP) is still described in the documentation but Amazon ended it on 2020-12-31 ([cloudfront]), so it is not a row.

### 3.7 Bookmarks and connecting

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T98 Import from `~/.ssh/config` | reads it live ([sftp]) | reads it live | nothing: a reader of our own (`design/engine.md`, section 5) | yes: once, and later changes of the file do not come along | 1 |
| T99 Import from `rclone.conf`, also when it is encrypted | - | no | full: rclone reads its own file; `config/unlock` for an encrypted one. Import a copy, never edit the user's file. A reader of our own does it (`design/engine.md`, section 5). What is built on others comes along (`TestSettingsOfRcloneWithEverythingInThem`), but for `cache` and `archive` | partial: not the types `cache` and `archive`; an encrypted file was only tried without the whole program | 1 |
| T100 Import from Cyberduck and Mountain Duck (`.duck`) | shared folder ([md-ui]) | drag the file in ([cd-bookmarks]) | nothing: a reader of our own (`design/connections.md`, section 3) | partial: no file of Mountain Duck and no Mac was tried. The passwords are asked for, because both programs keep them in the key store of the system | 5 |
| T101 Import from FileZilla | - | yes ([cd-bookmarks]) | nothing: a reader of our own | partial: with the passwords, also behind a master password, but Storj and Swift do not come, and the other kinds of servers that only FileZilla Pro has were not tried with a file of it | 5 |
| T102 Import from WinSCP, Transmit, ExpanDrive, CloudMounter, CrossFTP, Total Commander, SmartFTP, FlashFXP, WS_FTP, Fetch, Flow, Interarchy, FireFTP, CloudBerry Explorer | Transmit 5 and CloudMounter 3.3.4, NetDrive 2 on Windows 1.6.0 (changelog) | yes ([cd-bookmarks]) | nothing: a reader of our own for WinSCP | partial: only WinSCP, from an exported file or `WinSCP.ini`, and not from the registry | 5? |
| T103 Export and share a bookmark as a file, without the password | - | yes ([cd-bookmarks]) | nothing | yes: in a form of our own, which only filebridge reads | 5? |
| T104 Same bookmarks on several computers through a synced folder | with a symbolic link ([cd-bookmarks]) | yes | nothing | no | 5? |
| T105 Notes per bookmark, download folder per bookmark | - | yes ([cd-bookmarks]; notes editor in changelog 9.7.0) | part: `description` | yes | 5? |
| T106 Quick connect with `user@host`, a full address, or an address dropped from another program | - | yes ([cd-connection]) | part: connection strings such as `:sftp,host=example.com:`; parsing a normal address is ours. The API must refuse options that weaken security | yes: a server that is not known becomes a connection first | 1? |
| T107 History of recent servers | - | yes ([cd-connection]) | nothing | yes: the list of connections, sorted by last use | 5? |
| T108 Find servers on the local network (Bonjour: SFTP, FTP, WebDAV) | - | yes ([cd-connection]) | nothing | no | 5? |
| T109 Be the default program for `sftp://` and `ftp://` addresses and address files | own schemes from profiles ([profiles]); `sftp`, `ftp`, `ftps`, `dav`, `davs` and `s3` on Windows since 2.0.0 (changelog) | yes ([cd-connection]) | nothing | no | 5? |
| T110 Warning sign when a server cannot be reached; network diagnostics | - | yes ([cd-bookmarks]) | nothing | partial: only after a check by hand, and at a folder of this computer that shows the server; no network diagnostics | 5? |
| T111 Search bookmarks with Spotlight and launchers | - | macOS ([cd-spotlight], [cd-connection]) | nothing | no | 5? |
| T112 Proxy from the system settings: SOCKS and HTTP CONNECT, exceptions, sign-in at the proxy (also with the Windows account), changes while running | yes (changelog 5.4.0) | yes ([cd-connection]) | part: `HTTP_PROXY` variables or `http_proxy` for HTTP; `socks_proxy` and `http_proxy` for SFTP and FTP; it does not read the system settings | no: only a proxy that is entered for one FTP or SFTP connection | 1? |
| T113 Automatic proxy file (PAC) | changelog 5.5.0 fixes it | "currently ignored" ([cd-connection]), but the changelog has it for macOS since 4.6 | nothing | no | 5? |
| T114 Connection timeout; prefer IPv6 | yes | yes ([cd-connection]) | part: `contimeout`, `timeout`; `--bind` can force IPv4 or IPv6 for outgoing connections (`docs/content/docs.md:1054`), but there is no preference | partial: the time limits are fixed; no preference for IPv6 | 1? |

### 3.8 Command line tool

Cyberduck's `duck` is a separate download. It runs on macOS, Windows and Linux ([cli]). rclone's own command line shows that each function exists, but filebridge must offer it with its own connections, rules and passwords.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T115 List, with details | - | `--list`, `--longlist` ([cli]) | full: `operations/list` | yes | 0 |
| T116 Download and upload, with wildcards | - | `--download`, `--upload` ([cli]) | full: `operations/copyfile`, `sync/copy` | partial: no wildcards for names on a server | 0? |
| T117 Synchronize | - | `--synchronize` ([cli]) | see 3.3 | partial: one direction at a time; never tried with a real online service | 5 |
| T118 Copy and move, also between servers | - | `--copy`, `--move` ([cli]) | full: `operations/copyfile`, `operations/movefile`, `sync/copy`, `sync/move` | partial: nothing can be moved in object stores other than S3, out of an S3 bucket, or as a folder from an FTP server to another connection | 1? |
| T119 Delete, make folder, make empty file | - | `--delete`, `--mkdir`, `--touch` ([cli]) | part: as in 3.1 | partial: nothing is deleted in object stores other than S3 | 1? |
| T120 Edit | - | `--edit` ([cli]) | see 3.4 | no | 5 |
| T121 Open a vault | - | `--vault` ([cli]) | nothing | partial: `encrypt` opens existing vaults. Object stores and nested vaults remain read-only | 4 |
| T122 Choose what happens with existing files; retry; speed limit; parallel transfers | - | `--existing`, `--retry`, `--throttle`, `--parallel` ([cli]) | full: options per job | partial: no number of tries and no number of files at a time | 1? |
| T123 Sign-in from options: user, password, key file, connection profile, "do not save" | - | `--username`, `--password`, `--identity`, `--profile`, `--nokeychain` ([cli]) | part: rclone options; a password on the command line is visible to other programs, so prefer a prompt or standard input | partial: every connection is saved; no connection profiles. A password is asked for or read from standard input | 1? |
| T135 Settings from environment variables | - | yes ([cli]) | part: rclone reads `RCLONE_*`. Our own names are needed, because those must not change a connection (4.2) | partial: only the folder of the engine (`FILEBRIDGE_HOME`) | 1? |
| T136 Addresses such as `sftp://user@host/~/folder/` or `s3:/bucket/file`, with `~` for the home folder | - | yes ([cli]) | nothing: rclone uses `remote:path` | partial: `~` was only tried without the whole program | 1? |
| T124 Quiet, verbose and debug output; machine-readable output | - | first three ([cli], [cli-support]) | full: JSON from the API | partial: no quiet and no verbose output of the commands | 0? |
| T125 Mount, unmount, status | opens bookmark files, `umount` ([md-ui]) | - | full: `mount/*` | yes | 2? |
| T126 Passwords on Linux in a key store, not in plain text | - | no: plain text ([cli]) | nothing | partial: see L16 | 1 |
| T127 Homebrew, Chocolatey, RPM, DEB, Docker image, GitHub Action | - | yes ([cli]) | nothing | partial: a formula for Homebrew, a DEB and an RPM are made and were tried, and none is published before filebridge has a licence; no package for Chocolatey, no Docker image, no GitHub Action | 5? |

### 3.9 Notifications

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| T128 Transfer complete, incomplete, queued; download or upload failed; connection opened or failed | see 2.5 | yes ([cd-notifications]) | nothing | partial: a transfer that is done or has files that failed, and a server that wants somebody; not that it is queued or a connection was opened, see M74 | 4 |

## 4. Features neither product has

### 4.1 From the plan

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| N1 Desktop app on Linux | no: macOS and Windows only ([md-install]) | no; only the command line tool runs on Linux ([cli]) | full engine: `mount` and `mount2` | partial: it runs in the browser, without a window of its own and an entry in the menu | 1 |
| N2 Scheduled synchronization | no | no: its page suggests `cron` with the command line tool ([cd-sync]) | nothing: no scheduler | no: a script can call `run NAME --yes`, but filebridge starts nothing by itself | 5 |
| N3 Scheduled backup that keeps old versions | no | no | part: `backup_dir`, `suffix` | no: a job keeps what it deletes and replaces in the trash, but filebridge starts nothing by itself, and no old version goes by itself | 5 |
| N4 Preview of every copy, overwrite and delete before a job runs | - | partial: preview for a manual synchronization ([cd-sync]) | full: `dry_run`, `operations/check` | partial: only for a comparison of two folders; for a copy or a move of chosen things, only S3 says before how much it will be | 5 |
| N5 Direct copy between two servers, without passing through this computer | - | no: files pass through this computer unless one server can do it alone ([cd-copy]) | part: server-side copy inside one service. Between two different servers nothing: one of them must run a program | no | 7 |
| N6 Transfer between computers that run filebridge | no | no | part: `serve/start` with `sftp` or `webdav`; finding and pairing computers is ours | no | 7 |
| N7 State of my other computers: online, free space, last seen | no | no | part: `core/disks`, `core/stats` on each one | no | 7 |
| N8 Share a mounted storage in the local network | no: "not possible" ([md-issues]) | - | full: `serve/start` for WebDAV, SFTP, FTP, HTTP, NFS, S3, DLNA and restic (`cmd/serve/rc.go:70`). We must require a password and must not listen on the network by default | no | 7 |
| N9 Drop folders: a file placed there is sent on | no | no: its page shows a script with `fswatch` ([cli]) | nothing: rclone does not watch local folders | no | 7 |

### 4.2 Data safety rules from the plan

These are defaults for the whole app, not options that the user has to find.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| N10 Every copy is checked by hash; a file that could not be checked is not shown as done | no: a setting, and only for some services ([features]) | no: same | part: see the row on hash checks in 3.2. FTP and SMB have no hash and WebDAV has one only with some servers, so we need a second read or a clear "not verified" state | yes | 1 |
| N11 Deleted files go to a trash first, on servers without one too | no | no: only where the service has one (Google Drive, iRODS) | part: `backup_dir` | partial: in object stores only S3, where files cannot be replaced; never tried at an online service | 1? |
| N12 Append-only mode per bookmark: add files, never change or delete | no | no | part: `immutable` refuses changed files in copy jobs; it does not cover deletes or mounts | no | 2? |
| N13 When the state is unclear, nothing is deleted on the server | no: see the "Do Not Sync" and the changed-file rows in 2.2 and 2.4 | - | part: `max_delete` limits, `bisync` safety checks | partial: a WebDAV server does not say what is a link, so a file behind one can go to the trash there; both directions do not exist yet | 3 |
| N14 Rules also apply behind wrapper backends and connection strings | - | - | nothing: rclone checks each remote on its own | partial: the question about the key of an unknown server was only tried there without the whole program | 1? |
| N15 User's `RCLONE_*` environment variables cannot change a connection | - | - | nothing: they override the config file (`fs/configmap.go`) | yes | 0? |
| N16 Local interface only on `127.0.0.1` and only with a key | - | - | part: rclone's server supports a user and password; ours is separate | yes | 0 |
| N17 No usage data collected | the page speaks only of crash reports: the IP address is stored ([md-privacy]) | "no user data is collected or shared"; same rule for crash reports ([cd-privacy]) | unverified: needs a test that records network traffic | no: nothing like that is built, but no test looks at what filebridge sends | 0 |

### 4.3 Extra functions that come with rclone

They cost little because the engine already has them. "No" here means that the documentation of the two products does not mention the function. The plan names none of them, so each phase is a proposal. The connection itself comes with phase 1 (1.2); the phase here is for a screen that guides the user.

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| N18 Several storages as one folder | no | no | full: `union`, `combine` | partial: side by side (P92), and a `union` only for reading (P91) | 7? |
| N19 Encrypt any storage in rclone's own format | no, Cryptomator only | no, Cryptomator only | full: `crypt` | yes: see P90 | 5? |
| N20 Compress, split large files, add missing hashes | no | no | full: `compress` (tier 4), `chunker` (tier 4), `hasher` (tier 4) | partial: as for P94 to P96 | 7? |
| N21 Open a ZIP or SquashFS file on a server as a folder | no | no | full, read only: `archive` | no: see P97 | 7? |
| N22 Two-way sync with deletes and renames | no | no | full: `sync/bisync`; rclone calls it advanced and warns about data loss, so it needs extra checks | no: only one direction at a time, see T63 and T64 | 5? |
| N23 Check a folder against a list of hashes, make such a list | no | no | full: `operations/check`, `operations/hashsum` | no | 5? |
| N24 Speed limits by time of day | no | no | full: `bwlimit` timetable | yes: also by the day of the week, and off for an hour | 5? |
| N25 Fetch a web address straight into a storage | no | no | full: `operations/copyurl` | no: see T58 | 5? |

## 5. Platforms

The engine is the same Go code everywhere. What differs is the shell around it.

### 5.1 macOS

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| L1 Engine builds and runs, Apple silicon and Intel | yes | yes | full: Go builds for both | partial: for Intel it is only built, never run | 0 |
| L2 Oldest supported macOS decided and tested | macOS 13 for version 5 ([md-install]) | macOS 11 for 9.6 ([cd-install]) | nothing | no | 0? |
| L3 Online mode without a kernel extension | yes; its driver is not documented | - | part: `mount/mount` with `mountType=nfsmount`, marked experimental, and never picked automatically (`cmd/mountlib/rc.go:23`). Without a disk cache an NFS mount on macOS is read-only (`cmd/mountlib/mount.md`) | partial: only tried on macOS 26 | 2 |
| L4 File Provider extension in Swift that talks to the engine process | yes ([md-integrated]) | - | nothing. Apple's replicated extension needs macOS 11 or later ([apple-fp]) | no: see M3 | 3 |
| L5 Badges and menu for network volumes (Finder Sync extension) | yes ([md-install]) | - | nothing ([apple-findersync]) | no | 4 |
| L6 Passwords in Keychain | yes ([cd-connection]) | yes | nothing | partial: only tried without the whole program. The keychain has the key of one encrypted file with all passwords | 1 |
| L7 Permission for the local network, with a stable signature | not documented | not documented | nothing ([apple-tn3179]) | no | 1? |
| L8 Help the user turn on the extension and the background item | documentation only ([md-install]) | - | nothing | no | 3? |
| L9 Signed and notarized DMG; Homebrew | app bundle, PKG and Mac App Store ([md-install]) | yes; `duck` on Homebrew ([cli]) | nothing | partial: the formula for Homebrew works, but no tap has it; nothing is signed, and there is no DMG | 3? |

### 5.2 Linux

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| L10 Engine builds and runs, x86-64 and ARM64 | no | command line tool ([cli]) | full | yes | 0 |
| L11 Browser and transfer screens | no | no | nothing | yes | 1 |
| L12 Mount with FUSE | no | no | full: `mount/mount` with `mount` or `mount2` | yes | 2 |
| L13 Smart Synchronization mode | no | no | as in 2.1 | no: see M2 | 4 |
| L14 Integrated mode | no | no | nothing. Linux has no system function like File Provider that all desktops share; this file proposes to count Smart Synchronization as the answer on Linux | no | none: needs a decision |
| L15 Badges and menu in GNOME Files, Dolphin and others | no | no | nothing | no | 4? |
| L16 Passwords in the desktop key store (Secret Service, KWallet), and a safe way for servers without a desktop | no | plain text file ([cli]) | nothing | partial: only tried with GNOME Keyring, not with KWallet and KeePassXC. The key store has the key of one encrypted file with all passwords; without a desktop, a key file does the same | 1 |
| L17 Start at sign-in (systemd user service) | no | no | nothing | partial: with real sign-ins over SSH, and not at a desktop | 2 |
| L18 Packages: DEB, RPM, others | no | DEB and RPM for `duck` ([cli]) | nothing | partial: DEB and RPM were tried on Ubuntu, Debian, Fedora and openSUSE, and are not published before filebridge has a licence | 1? |

### 5.3 Windows

| Feature | Mountain Duck | Cyberduck | What rclone gives | Status | Phase |
|---|---|---|---|---|---|
| L19 Engine builds and runs, x64 and ARM64 | yes, ARM64 since 5.3.0 (changelog) | yes; ARM64 not stated | full | partial: for ARM64 no tests run in the CI; for x64, the CI runs the tests of its parts, and the whole program only with drives | 0? |
| L20 Oldest supported Windows decided and tested | Windows 10 1809 for version 5 ([md-install]) | page is old: Windows 7 for 7.1 ([cd-install]) | nothing. The Cloud Files API needs Windows 10 1709 ([ms-cfapi]) | no | 6? |
| L21 Drive letter mount | yes, with a driver ([md-install]) | - | full: `cmount` with WinFsp; needs a build with the `cmount` tag (`cmd/cmount/mount.go:1`). WinFsp is GPLv3 with an exception for open source software ([winfsp]); the plan checks the details in this phase | yes: see M11 | 6 |
| L22 Integrated mode with Cloud Files | yes ([md-integrated]) | - | nothing | no: see M4 | 6 |
| L23 Explorer badges and menu | yes ([md-ui]) | - | nothing | no | 6 |
| L24 Passwords in Credential Manager | yes ([cd-connection]) | yes | nothing | yes: in a file that Windows encrypts for the account, and not in the Credential Manager. It has the key of one encrypted file with all passwords | 6 |
| L25 Installer, signed | MSIX, EXE, Windows Store ([md-install]) | EXE, MSI, Chocolatey ([cd-install]) | nothing | partial: a ZIP and a file for Scoop, which makes the entry in the start menu; no installer, and nothing is signed | 6 |

## 6. Points to settle

1. **Resume of half-finished files.** Cyberduck documents it (3.2), so phase 5 cannot reach "no rows left at no" without it. The plan mentions it only in phase 8, as part of a helper program on the server.
2. **End of phase 4.** The plan says no row under providers and Mountain Duck features may be "no" after phase 4. Some of those rows are Windows only (phase 6), some depend on phase 5 (permissions and metadata from Finder), and company packages have no phase. The rule needs the words "except Windows and rows with a later phase".
3. **Rows with `?`.** The plan gives no phase for these items, or does not mention them. The proposed phases need a yes or no.
4. **CDN management** (3.6). Documented in both products, not in the plan and not in rclone. Build it, or write down that it is out of scope.
5. **Sign-in methods** (1.4). Kerberos, smartcards, FIDO2, FTP active mode and old character sets are missing from rclone's libraries. Decide which ones block a release.
6. **Accounts for provider tests.** A "yes" for a cloud service needs a real account. Without one the row stays "partial" or "form".
7. **Integrated mode on Linux** (5.2). Agree that Smart Synchronization counts as the equivalent.
8. **Store versions** (2.12). Both products are in the Mac App Store and the Windows Store. The plan does not say.
9. **Three rclone defaults that can do harm** are settled. An exception for one certificate can apply to other connections in the same process (1.4): in filebridge, every connection has a TLS setup of its own, and an exception is for one certificate at one server of it (P132). Two others can lose data: filebridge does not use the mounts of rclone. In its own, what somebody else has changed meanwhile stays beside the new version (2.4), and what a program deletes or replaces goes to the trash (2.8).

## 7. What could not be confirmed

- Nothing was tested in the products themselves. The two columns repeat their documentation, read on 2026-12-22.
- The documentation is ahead of the released Mountain Duck. Azure sign-in with Entra ID, AWS Console sign-in and Spaces folders are described as "Mountain Duck 6 or later". The same note stands on native locks for Nextcloud and ownCloud, on Azure Data Lake Gen2, and in the tutorials for FIDO2 keys, smartcards and Kerberos. The newest release in the changelog is 5.5.0 of 2026-12-17. The changelog already lists Data Lake Gen2 for 5.3.2 and Nextcloud locks for 5.4.0.
- The documentation contradicts itself in places. [features] and [cd-browser] list different services for server search. [features] lists Files.com for locks, [locking] does not. [features] says Google Cloud Storage has share links, [gcs] says signed links are not supported. [azure] says uploads are append blobs by default, the changelog of 5.4.0 says block blobs. [azure] offers links for 24 hours only, the changelog of 4.13.6 names several lifetimes. [sftp] says Kerberos came with Cyberduck 9.6.0; the changelog and [sftp-kerberos] say 9.7.0, so this file uses 9.7. [cryptomator] says that renaming an open vault turns it into a normal folder, while the changelog of 5.5.0 lists that as a fixed bug. [cd-home] and the changelog of 8.4.0 name Box for upload links, [share] and [features] do not.
- The `irods` page asks for Cyberduck 9.4.0 and does not name a Mountain Duck version. [protocols] says all protocols are available in Mountain Duck.
- The file system driver that Mountain Duck uses on macOS is not named in the documentation.
- Whether the smaller services in 1.3 still run, and whether they work through rclone's `Other` preset or the `swift` backend, was not tested.
- rclone facts come from reading the source and from a small program that listed the registered calls and backends on Linux. No connection was made to any service. Three points were tried locally in a second pass: encrypted OpenSSH keys can be read, an S3 endpoint can contain a path, and the TLS setup is shared between some backends. SMB signing and encryption were settled by reading the library, not by a test. FIDO2 keys through an agent, AWS single sign-on through the SDK, sign-in with two methods, long Windows paths, and `volname` and `._*` files on an NFS mount need tests.
- The tier and hash notes in 1.2 come from rclone's data files, which describe rclone's own test remotes; for iCloud Drive and DOI, where the data files list no hash, the note comes from the source. A real server can differ. The quota, links and change polling notes come from the source; some depend on the account or server.

## 8. Sources

Read on 2026-12-22. `docs.cyberduck.io` and `docs.mountainduck.io` serve the same pages; four pages were compared and were identical. All pages of the site were fetched and read, in two passes by different readers. From both changelogs all entries marked "Feature" were read. Entries marked "Bugfix" were read for Mountain Duck since 2024 and otherwise only searched by keyword. An old changelog entry does not prove that the function still exists.

**Mountain Duck**

- overview: <https://docs.mountainduck.io/mountainduck/>
- connect modes compared: <https://docs.mountainduck.io/mountainduck/connect/>
- Online mode: <https://docs.mountainduck.io/mountainduck/connect/online/>
- Smart Synchronization mode: <https://docs.mountainduck.io/mountainduck/connect/sync/>
- Integrated mode: <https://docs.mountainduck.io/mountainduck/connect/integrated/>
- user interface: <https://docs.mountainduck.io/mountainduck/interface/>
- preferences: <https://docs.mountainduck.io/mountainduck/preferences/>
- known issues: <https://docs.mountainduck.io/mountainduck/issues/>
- zero-byte files with FastCGI: <https://docs.mountainduck.io/mountainduck/issues/fastcgi/>
- file locking: <https://docs.mountainduck.io/mountainduck/locking/>
- file versions: <https://docs.mountainduck.io/mountainduck/versions/>
- sharing (same page for Cyberduck): <https://docs.mountainduck.io/mountainduck/share/>
- Info window: <https://docs.mountainduck.io/mountainduck/info/>
- installation: <https://docs.mountainduck.io/mountainduck/installation/>
- Windows Server and Citrix: <https://docs.mountainduck.io/mountainduck/installation/windowsserver/>
- support and logs: <https://docs.mountainduck.io/mountainduck/support/>
- licensing: <https://docs.mountainduck.io/mountainduck/support/licensing/>
- changelog: <https://mountainduck.io/changelog/>
- home page: <https://mountainduck.io/>
- comparison with other products (written for version 3): <https://mountainduck.io/comparison/>
- company version: <https://mountainduck.io/buy/enterprise/>
- privacy: <https://mountainduck.io/privacy/>

**Cyberduck**

- overview: <https://docs.cyberduck.io/cyberduck/>
- opening connections: <https://docs.cyberduck.io/cyberduck/connection/>
- bookmarks: <https://docs.cyberduck.io/cyberduck/bookmarks/>
- browser: <https://docs.cyberduck.io/cyberduck/browser/>
- transfers: <https://docs.cyberduck.io/cyberduck/transfer/>
- downloads: <https://docs.cyberduck.io/cyberduck/download/>
- uploads: <https://docs.cyberduck.io/cyberduck/upload/>
- synchronize: <https://docs.cyberduck.io/cyberduck/sync/>
- copy between servers: <https://docs.cyberduck.io/cyberduck/copy/>
- editing files: <https://docs.cyberduck.io/cyberduck/edit/>
- Info window: <https://docs.cyberduck.io/cyberduck/info/>
- notifications: <https://docs.cyberduck.io/cyberduck/notifications/>
- Spotlight: <https://docs.cyberduck.io/cyberduck/spotlight/>
- preferences: <https://docs.cyberduck.io/cyberduck/preferences/>
- installation: <https://docs.cyberduck.io/cyberduck/installation/>
- support and logs: <https://docs.cyberduck.io/cyberduck/support/>
- questions and answers: <https://docs.cyberduck.io/cyberduck/faq/>
- command line tool: <https://docs.cyberduck.io/cli/>
- command line tool, logs: <https://docs.cyberduck.io/cli/support/>
- changelog: <https://cyberduck.io/changelog/>
- home page: <https://cyberduck.io/>
- privacy: <https://cyberduck.io/privacy/>

**Protocols and vaults**

- protocol list: <https://docs.mountainduck.io/protocols/>
- feature table per protocol: <https://docs.mountainduck.io/protocols/features/>
- connection profiles: <https://docs.mountainduck.io/protocols/profiles/>
- AWS profiles with OpenID Connect: <https://docs.mountainduck.io/protocols/profiles/aws_oidc/>
- own Google client ID: <https://docs.mountainduck.io/protocols/profiles/google_client_id/>
- SFTP: <https://docs.mountainduck.io/protocols/sftp/>
- SFTP To Go: <https://docs.mountainduck.io/protocols/sftp/sftptogo/>
- SFTP with a FIDO2 key: <https://docs.mountainduck.io/tutorials/sftp_publickeyauth_securitykey/>
- SFTP with a smartcard: <https://docs.mountainduck.io/tutorials/sftp_publickeyauth_pkcs11/>
- SFTP with Kerberos: <https://docs.mountainduck.io/tutorials/sftp_kerberos/>
- SFTP with the Bitwarden agent: <https://docs.mountainduck.io/tutorials/sftp_publickeyauth_bitwarden/>
- SFTP to Azure Blob Storage: <https://docs.mountainduck.io/tutorials/sftp_azure_blob_storage/>
- FTP: <https://docs.mountainduck.io/protocols/ftp/>
- SMB: <https://docs.mountainduck.io/protocols/smb/>
- WebDAV: <https://docs.mountainduck.io/protocols/webdav/>
- Nextcloud, ownCloud, OpenCloud: <https://docs.mountainduck.io/protocols/webdav/nextcloud/>
- kDrive: <https://docs.mountainduck.io/protocols/webdav/kdrive/>
- pCloud: <https://docs.mountainduck.io/protocols/webdav/pcloud/>
- Seafile: <https://docs.mountainduck.io/protocols/webdav/seafile/>
- Amazon S3: <https://docs.mountainduck.io/protocols/s3/>
- S3 services: <https://docs.mountainduck.io/protocols/s3/providers/>
- MEGA S4: <https://docs.mountainduck.io/protocols/s3/mega/>
- Oracle Cloud: <https://docs.mountainduck.io/protocols/s3/oraclecloud/>
- Storj: <https://docs.mountainduck.io/protocols/s3/storjdcs/>
- Google Cloud Storage: <https://docs.mountainduck.io/protocols/googlecloudstorage/>
- Azure Blob Storage: <https://docs.mountainduck.io/protocols/azure/>
- Backblaze B2: <https://docs.mountainduck.io/protocols/b2/>
- OpenStack Swift: <https://docs.mountainduck.io/protocols/openstack/>
- Infomaniak: <https://docs.mountainduck.io/protocols/openstack/infomaniak/>
- Rackspace Cloud Files: <https://docs.mountainduck.io/protocols/openstack/cloudfiles/>
- Spectra BlackPearl: <https://docs.mountainduck.io/protocols/spectra/>
- Google Drive: <https://docs.mountainduck.io/protocols/googledrive/>
- OneDrive: <https://docs.mountainduck.io/protocols/onedrive/>
- SharePoint: <https://docs.mountainduck.io/protocols/sharepoint/>
- Dropbox: <https://docs.mountainduck.io/protocols/dropbox/>
- Box: <https://docs.mountainduck.io/protocols/box/>
- Files.com: <https://docs.mountainduck.io/protocols/files.com/>
- DRACOON: <https://docs.mountainduck.io/protocols/dracoon/>
- iRODS: <https://docs.mountainduck.io/protocols/irods/>
- content delivery networks: <https://docs.mountainduck.io/protocols/cdn/>
- CloudFront: <https://docs.mountainduck.io/protocols/cdn/cloudfront/>
- Akamai: <https://docs.mountainduck.io/protocols/cdn/akamai/>
- KeyCDN: <https://docs.mountainduck.io/protocols/cdn/keycdn/>
- Cryptomator vaults: <https://docs.mountainduck.io/cryptomator/>
- vault encryption: <https://docs.mountainduck.io/cryptomator/architecture/>
- vaults on the local disk: <https://docs.mountainduck.io/tutorials/vault_localdisk/>
- pre-signed links: <https://docs.mountainduck.io/tutorials/s3_presigned_url/>
- hidden settings: <https://docs.mountainduck.io/tutorials/hidden_properties/>
- published connection profiles (310 files): <https://github.com/iterate-ch/profiles>

**Platforms**

- Apple, replicated File Provider extension: <https://developer.apple.com/documentation/fileprovider/nsfileproviderreplicatedextension>
- Apple, Finder Sync: <https://developer.apple.com/documentation/findersync>
- Apple TN3179, local network privacy: <https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy>
- Microsoft, Cloud Files API: <https://learn.microsoft.com/en-us/windows/win32/cfapi/build-a-cloud-file-sync-engine>
- WinFsp licence: <https://winfsp.dev/com/>

**rclone**: source tree v1.76.1, as pinned in `go.mod`; files are named in the rows.

[mountainduck]: https://docs.mountainduck.io/mountainduck/
[md-connect]: https://docs.mountainduck.io/mountainduck/connect/
[md-online]: https://docs.mountainduck.io/mountainduck/connect/online/
[md-sync]: https://docs.mountainduck.io/mountainduck/connect/sync/
[md-integrated]: https://docs.mountainduck.io/mountainduck/connect/integrated/
[md-ui]: https://docs.mountainduck.io/mountainduck/interface/
[md-prefs]: https://docs.mountainduck.io/mountainduck/preferences/
[md-issues]: https://docs.mountainduck.io/mountainduck/issues/
[fastcgi]: https://docs.mountainduck.io/mountainduck/issues/fastcgi/
[locking]: https://docs.mountainduck.io/mountainduck/locking/
[md-versions]: https://docs.mountainduck.io/mountainduck/versions/
[share]: https://docs.mountainduck.io/mountainduck/share/
[md-info]: https://docs.mountainduck.io/mountainduck/info/
[md-install]: https://docs.mountainduck.io/mountainduck/installation/
[md-winserver]: https://docs.mountainduck.io/mountainduck/installation/windowsserver/
[md-support]: https://docs.mountainduck.io/mountainduck/support/
[md-licensing]: https://docs.mountainduck.io/mountainduck/support/licensing/
[md-changelog]: https://mountainduck.io/changelog/
[md-home]: https://mountainduck.io/
[md-compare]: https://mountainduck.io/comparison/
[md-enterprise]: https://mountainduck.io/buy/enterprise/
[md-privacy]: https://mountainduck.io/privacy/
[cyberduck]: https://docs.cyberduck.io/cyberduck/
[cd-connection]: https://docs.cyberduck.io/cyberduck/connection/
[cd-bookmarks]: https://docs.cyberduck.io/cyberduck/bookmarks/
[cd-browser]: https://docs.cyberduck.io/cyberduck/browser/
[cd-transfer]: https://docs.cyberduck.io/cyberduck/transfer/
[cd-download]: https://docs.cyberduck.io/cyberduck/download/
[cd-upload]: https://docs.cyberduck.io/cyberduck/upload/
[cd-sync]: https://docs.cyberduck.io/cyberduck/sync/
[cd-copy]: https://docs.cyberduck.io/cyberduck/copy/
[cd-edit]: https://docs.cyberduck.io/cyberduck/edit/
[cd-info]: https://docs.cyberduck.io/cyberduck/info/
[cd-notifications]: https://docs.cyberduck.io/cyberduck/notifications/
[cd-spotlight]: https://docs.cyberduck.io/cyberduck/spotlight/
[cd-prefs]: https://docs.cyberduck.io/cyberduck/preferences/
[cd-install]: https://docs.cyberduck.io/cyberduck/installation/
[cd-support]: https://docs.cyberduck.io/cyberduck/support/
[cd-faq]: https://docs.cyberduck.io/cyberduck/faq/
[cli]: https://docs.cyberduck.io/cli/
[cli-support]: https://docs.cyberduck.io/cli/support/
[cd-changelog]: https://cyberduck.io/changelog/
[cd-home]: https://cyberduck.io/
[cd-privacy]: https://cyberduck.io/privacy/
[protocols]: https://docs.mountainduck.io/protocols/
[features]: https://docs.mountainduck.io/protocols/features/
[profiles]: https://docs.mountainduck.io/protocols/profiles/
[aws-oidc]: https://docs.mountainduck.io/protocols/profiles/aws_oidc/
[oauth-id]: https://docs.mountainduck.io/protocols/profiles/google_client_id/
[sftp]: https://docs.mountainduck.io/protocols/sftp/
[sftptogo]: https://docs.mountainduck.io/protocols/sftp/sftptogo/
[sftp-fido2]: https://docs.mountainduck.io/tutorials/sftp_publickeyauth_securitykey/
[sftp-pkcs11]: https://docs.mountainduck.io/tutorials/sftp_publickeyauth_pkcs11/
[sftp-kerberos]: https://docs.mountainduck.io/tutorials/sftp_kerberos/
[sftp-bitwarden]: https://docs.mountainduck.io/tutorials/sftp_publickeyauth_bitwarden/
[sftp-azure]: https://docs.mountainduck.io/tutorials/sftp_azure_blob_storage/
[ftp]: https://docs.mountainduck.io/protocols/ftp/
[smb]: https://docs.mountainduck.io/protocols/smb/
[webdav]: https://docs.mountainduck.io/protocols/webdav/
[nextcloud]: https://docs.mountainduck.io/protocols/webdav/nextcloud/
[kdrive]: https://docs.mountainduck.io/protocols/webdav/kdrive/
[pcloud]: https://docs.mountainduck.io/protocols/webdav/pcloud/
[seafile]: https://docs.mountainduck.io/protocols/webdav/seafile/
[s3]: https://docs.mountainduck.io/protocols/s3/
[s3-providers]: https://docs.mountainduck.io/protocols/s3/providers/
[mega]: https://docs.mountainduck.io/protocols/s3/mega/
[oracle]: https://docs.mountainduck.io/protocols/s3/oraclecloud/
[storj]: https://docs.mountainduck.io/protocols/s3/storjdcs/
[gcs]: https://docs.mountainduck.io/protocols/googlecloudstorage/
[azure]: https://docs.mountainduck.io/protocols/azure/
[b2]: https://docs.mountainduck.io/protocols/b2/
[swift]: https://docs.mountainduck.io/protocols/openstack/
[infomaniak]: https://docs.mountainduck.io/protocols/openstack/infomaniak/
[cloudfiles]: https://docs.mountainduck.io/protocols/openstack/cloudfiles/
[spectra]: https://docs.mountainduck.io/protocols/spectra/
[gdrive]: https://docs.mountainduck.io/protocols/googledrive/
[onedrive]: https://docs.mountainduck.io/protocols/onedrive/
[sharepoint]: https://docs.mountainduck.io/protocols/sharepoint/
[dropbox]: https://docs.mountainduck.io/protocols/dropbox/
[box]: https://docs.mountainduck.io/protocols/box/
[filescom]: https://docs.mountainduck.io/protocols/files.com/
[dracoon]: https://docs.mountainduck.io/protocols/dracoon/
[irods]: https://docs.mountainduck.io/protocols/irods/
[cdn]: https://docs.mountainduck.io/protocols/cdn/
[cloudfront]: https://docs.mountainduck.io/protocols/cdn/cloudfront/
[akamai]: https://docs.mountainduck.io/protocols/cdn/akamai/
[keycdn]: https://docs.mountainduck.io/protocols/cdn/keycdn/
[cryptomator]: https://docs.mountainduck.io/cryptomator/
[vault-arch]: https://docs.mountainduck.io/cryptomator/architecture/
[vault-local]: https://docs.mountainduck.io/tutorials/vault_localdisk/
[presigned]: https://docs.mountainduck.io/tutorials/s3_presigned_url/
[hidden]: https://docs.mountainduck.io/tutorials/hidden_properties/
[profiles-repo]: https://github.com/iterate-ch/profiles
[apple-fp]: https://developer.apple.com/documentation/fileprovider/nsfileproviderreplicatedextension
[apple-findersync]: https://developer.apple.com/documentation/findersync
[apple-tn3179]: https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy
[ms-cfapi]: https://learn.microsoft.com/en-us/windows/win32/cfapi/build-a-cloud-file-sync-engine
[winfsp]: https://winfsp.dev/com/
