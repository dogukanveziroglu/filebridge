# Engine design

The engine is the Go program behind every filebridge app. It embeds rclone, owns all connections and state, and serves a private HTTP API to the command line tool, the web screens, and the macOS and Windows shells. `PLAN.md` holds the product decisions, `docs/coverage.md` the feature checklist.

Built are the engine with its encrypted store, copying with its queue, the command line and the web screens, as listed in section 13; only the File Provider trial is missing there. Later parts are contracts to build against and say so. Written in December 2026 for Go 1.27.5 and rclone v1.76.1; source references such as `fs/newfs.go:87` are relative to that rclone tree. "Tested" means a throwaway program confirmed it on Linux while this document was written. "Unverified" means nobody has confirmed it yet.

## 1. Goals and non-goals

Goals, in this order:
1. No silent data loss. Copying never replaces a file at the target and never deletes one at the source. An unverified file is never reported as done, and a place that could not be read is never reported as empty. Section 11 names the few cases in which a server or a disk does not let us keep that.
2. Every rclone provider works without provider-specific code in filebridge, apart from small reviewed lists, and checks in `internal/rcl` for the few backends that would otherwise lose data or weaken security without a sign (sections 4 and 7).
3. One engine for macOS, Linux and Windows. Platform shells stay thin.
4. A contract that a File Provider extension, a Cloud Files provider and a mount can all use.

Non-goals for now: special speed work (plan phase 8), mobile apps, several users sharing one engine, and access to the API from other machines. The licence is undecided. New dependencies must be permissive (MIT, BSD, ISC, Apache-2.0), but full provider coverage already links four modules that are not: `github.com/cloudsoda/sddl` is LGPL-3.0 (through the smb backend), and hashicorp's `go-cleanhttp`, `go-retryablehttp` and `go-uuid` are MPL-2.0. Go links statically, so this matters for the choice (section 15). CI compares the licence of every linked module with a reviewed list.

## 2. Process model and lifetime

- One engine process per operating system user. It alone opens the connection store and the state database, and it alone calls rclone. rclone keeps its config, jobs and statistics in process globals, so two engines would overwrite each other's refreshed OAuth tokens. Lock files enforce this, one in the config folder and one in the runtime folder: the two can be chosen separately, and an engine would delete the runtime file of another one. A second engine prints the process id of the first and exits. It cannot know the id if the first one uses a different runtime folder; then it says so and names `XDG_RUNTIME_DIR`.
- There is one binary, `filebridge`. `filebridge engine run` is the engine; other commands are API clients. The exception is `filebridge init`, which creates the store while no engine runs.
- If no engine is running, the CLI says so and prints the command that starts it. *Rejected:* running the API handler inside the CLI process. It adds a second lifetime, and a long `ls` would hold the lock against the real engine.
- Mounts, transfers and pollers all run inside the engine. *Rejected:* one worker process per mount or backend. It isolates crashes, but splits rclone's global state and multiplies memory use.
- Service managers restart the engine after a crash, except after exit code 3. Durable work must therefore live on disk, never only in memory.
- **Crash marker.** Every step of the queue is counted in the database before it begins, and the count is reset when it ends in good order. After two crashes in the same step, the step waits for 5 seconds, doubling to 5 minutes, and everything else goes on first. Otherwise one bad file would crash every restart until the service manager gives up. The same is needed for connections that the engine opens on its own initiative (phase 3).

Start order: clean the environment (section 4), take the locks, delete a runtime file left by a crash, open the store (it waits half a second for the vault, the rest goes on in the background), start rclone, open the database and the queue, which goes on with its transfers at once, listen, write the runtime file. Stop order: refuse new requests, end event streams, stop the transfers, unmount (phase 2), close all backends and call rclone's `atexit.Run()`, close the database and the store (last, because a renewed token can arrive until then), delete the runtime file, release the locks. Running calls end with `engine_stopping`, and files that are being copied begin again after the next start. Ending the requests, stopping the transfers and closing the backends may each take 10 seconds, so a frozen server cannot keep the engine alive. The engine calls `atexit.IgnoreSignals()` at start and handles SIGINT and SIGTERM itself; a second one ends the process at once. SIGHUP, which a terminal sends when its window is closed, also ends it in order. It often comes several times, so a repeated one does nothing, and after `nohup` it stays ignored. Otherwise rclone installs its own handler on first use and calls `os.Exit` in the middle of our shutdown (`lib/atexit/atexit.go`). Exit codes: 0 stopped on request, 1 error, 2 wrong usage, 3 already running.

### Directories

| Role | Linux | macOS | Windows |
|---|---|---|---|
| config: `connections.sealed` and its copy `.bak`, `engine.lock` | `$XDG_CONFIG_HOME/filebridge` | `~/Library/Application Support/filebridge` | `%LOCALAPPDATA%\filebridge` |
| state: `state.db`, writes not uploaded yet | `$XDG_STATE_HOME/filebridge` | same folder | same folder |
| cache: anything that can be rebuilt | `$XDG_CACHE_HOME/filebridge` | `~/Library/Caches/filebridge` | `%LOCALAPPDATA%\filebridge\cache` |
| runtime: `engine.json`, `runtime.lock` | `$XDG_RUNTIME_DIR/filebridge` | config folder + `/run` | config folder + `\run` |

- Unset XDG variables fall back to their standard defaults. Without `XDG_RUNTIME_DIR` the runtime folder is `run` inside the config folder. `/tmp` is never used. `--home DIR` or `FILEBRIDGE_HOME` puts all four under one folder, for tests and portable setups.
- Folders are created with mode 0700, files with 0600. On Windows the default access rules of `%LOCALAPPDATA%` apply. The engine does not start if a folder above them can be changed by every user (without the sticky bit of `/tmp`), because its folders could be exchanged there. If the path contains symbolic links, this covers the folders above each link and above its target.

## 3. Package layout

| Package | Job | Phase |
|---|---|---|
| `cmd/filebridge` | commands, flags and signals; imports `internal/rcenv` | 0 |
| `internal/wire` | JSON types and error codes of the API; standard library only | 0 |
| `internal/home` | directories and runtime file, shared by engine and clients | 0 |
| `internal/rcenv` | removes rclone variables from the environment; standard library only | 0 |
| `internal/engine` | lock, start and stop order; keeps the files of the engine out of every copy | 0 |
| `internal/store` | store interface, sealed connection file | 0 |
| `internal/vault` | the places for the key of that file: vaults of the systems, key files | 0 |
| `internal/policy` | option classes and rules; does not import rclone | 0 |
| `internal/connection` | create, check, change, delete, trust; joins store, policy and rcl | 0 |
| `internal/rcl` | rclone start-up, backend guard, config adapter, `Do`, open backends, listing, how names are written, SSH key probe | 0 |
| `internal/rcl/catalog` | provider registry to form schema | 0 |
| `internal/redact` | log handler and error filter that remove known secrets | 0 |
| `internal/api`, `internal/client` | HTTP server and Go client; neither imports rclone | 0 |
| `internal/webui` | serves the built web screens, which are embedded in the program | 1 |
| `internal/testssh`, `internal/acceptance`, `internal/licences` | tests only: SSH server, acceptance criteria with the real program and a real browser, licence list | 0 |
| `internal/state` | the database `state.db`: tables, versions, damage | 1 |
| `internal/queue` | what was asked, what is done and what comes next; plans, schedules and retries; does not import rclone | 1 |
| `internal/rcl/transfer` | copies, proves, renames and discards one file | 1 |
| `internal/rcl/safety` | our own layer around a backend: read-only, append-only, recorded listing errors | 1 |
| `internal/rcl/mount` | mount drivers | 2 |
| `internal/items`, `internal/watch`, `internal/content` | item ids, change detection, verified local copies | 3 |
| `ui/` | the web screens in TypeScript and React; `ui/README.md` describes them | 1 |
| `apple/`, `windows/` | Swift (0 trial, 3), Windows shell (6) | |

`internal/rcl/safety` and everything of phase 2 and later do not exist yet.

**Import rule, checked by a test:** only `internal/rcl` and packages below it import `github.com/rclone/...`. An rclone upgrade then touches one folder.

## 4. How rclone is embedded, and its limits

**Go packages, not the JSON interface.** We call `fs`, `fs/config`, `fs/accounting`, `fs/operations` and `fs/rc/jobs` directly. The rc copy call returns only an error, while verification needs the resulting object and the hash type used (`fs/operations/operations.go`, `CheckHashes`). *Rejected:* routing everything through `rc.Calls` to keep a cheap fallback to a child `rclone rcd`; the fallback is hypothetical and typed errors are needed now. rclone's Go API carries no stability promise, so its version is pinned and upgrades are separate changes that run the full test set.

**rclone's rc interface is never exposed**, not even behind our key. It can define inline remotes that run programs, dump the config and end the process. Three critical advisories in 2026 came from it: CVE-2026-41176, CVE-2026-41179 and CVE-2026-49980, the last a bypass of an earlier fix. Every feature gets its own typed route.

**Environment.** Variables outrank the config file (`fs/configmap.go`), so a user's `RCLONE_*` settings could switch off our checks. `internal/rcenv` removes every `RCLONE_*` and `_RCLONE_*` variable in its `init()`, and `GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES`, which lets a Google credential file run a program. It sets `RCLONE_CONFIG` to the null device, because rclone otherwise creates `~/.config/rclone` when it is imported (`fs/config/config.go:216`). The engine unsets it afterwards. This works because Go initialises ready packages in import path order and `github.com/dogukanveziroglu` sorts before `github.com/rclone`. A subprocess test protects it. *Tested.* If the module path ever sorts later, the engine must restart itself with a clean environment instead.

**Config adapter.** We implement rclone's `config.Storage` interface on top of our store and install it with `config.SetConfigPath` and `config.SetData`. The path is a fixed name inside our config folder; the file is never created. An empty path, the null device or a name like `notfound` makes `SetData` do nothing without an error (`fs/config/config.go:331`), so the engine checks that `config.Data()` returns our adapter and otherwise refuses to start.
- `Load` never fails. A load error would end the process (`fs/config/config.go:389`). `Save` returns nil to rclone but records a failure, raises an engine warning and retries. rclone would only log the error, after sleeping between retries (`fs/config/config.go:397`).
- Refreshed tokens and detected values such as sftp's `shell_type` come back through this adapter and are sealed like everything else. Drafts (section 5) are never saved, and a late write to a deleted section is dropped. If the store cannot be read at that moment, the write is kept and saved later.

**Backend guard.** At start, `internal/rcl` replaces the exported `NewFs` field of every entry in `fs.Registry` with a wrapper that runs before the original. Every route to a backend passes through this field, including wrappers and inline remotes. *Tested:* with an untrusted SSH server, sftp opened directly, through alias, archive, cache, chunker, combine, compress, crypt, hasher and union, and as an inline remote with `known_hosts_file=none` was refused with zero login attempts, and `errors.As` still found our error type. Without the guard, crypt over sftp sent the password. *Rejected:* a changed registry default for `known_hosts_file` or `host_keys`. It covers wrappers too, but a connection's own option overrides it, and it cannot enforce any other rule. The guard:
- refuses exec, weakens and managed options that policy does not allow, and every `global.*` and `override.*` key, looked up for each entry of `fs.ConfigOptionsInfo`. Such keys also work inside an inline remote: `override.no_check_certificate` there sent a password to a server with an untrusted certificate. rclone has applied them to the context by then (`fs/newfs.go:87`), but nothing connects before `NewFs`;
- opens the backend in an rclone job of its own (see `Do` below);
- sets managed values: the host key options (section 6), `ask_password=false` for sftp and ftp, which would otherwise read the engine's own standard input, `crypt.strict_names=true` (section 7), the separators in the option `encoding` of ftp and smb, without which a path can leave the root (section 7), `encoding=Raw` for local and sftp (section 7), and `db_path` and `chunk_path` of the cache backend, whose defaults point to `~/.cache/rclone` whatever cache folder we set (`backend/cache/cache.go:149`). It switches off `tmp_upload_path` of cache, because files would seem to be on the server before they are, and `no_head` and `no_head_object` of s3 and azureblob (section 8, "Discard");
- knows which connection a nested backend belongs to. Each opening gets its own config object in the context, and rclone hands it on to every nested opening (`fs/config.go:829`). *Tested* for all nine wrappers. This drives the key probe, the capability flags, and closing the backends that rclone opens only to see whether a path is a file;
- puts a check below webdav and s3 that sees the lists of the server first (section 7, "No list" and "Lost entries"). rclone has no hook for that, so the guard replaces the transport in a private field of the backend. If a field has moved after an upgrade, the backend does not open, and a test fails. The same check turns `Overwrite: T` of WebDAV into `F`, because rclone asks the server to replace whatever has the name.

**`Do`: how rclone work is run.** All rclone calls go through `rcl.Do(ctx, fn)`, which uses `jobs.NewJobWithoutOptions` in its own goroutine, with its own statistics group. The group is deleted at the end of the job, and the limit for groups is raised to 100,000: rclone drops the oldest of more than 1000 groups, even one in use, and the errors that a backend has recorded there are lost (*tested*).
- Inside a job, `global.*` options do not reach process settings (`fs/newfs.go:135`), and `fs.Fatalf` becomes an error instead of ending the process (`fs/log.go:250`). *Tested* with a missing CA file. The second protection looks at the call stack, so it does not cover goroutines started by a backend. Union and combine always open their members that way, so an unreadable CA file in a member would end the engine every time. The guard therefore opens every backend in an rclone job of its own, inside the goroutine of the wrapper, and a fatal error or a panic there becomes an error too (*tested* with union and combine). The certificate files that rclone gives up on are named only by its global settings (`fs/fshttp/http.go`), so by `global.*` and `override.*` options, which are refused. The crash marker (section 2) covers the rest: goroutines that a backend starts later.
- `Runtime.Use` is `Do` with the open backends of one or two connections. It is the only way in which `internal/rcl/transfer` reaches them. Opening has the limit of an API call. After that, a copy may be silent for 10 minutes, longer than the 5 minutes after which rclone itself gives a connection up, and longer still while a server computes the hash of a large file.
- The text of every error and every warning that leaves `internal/rcl` passes the secret filter, because the queue writes them to its database.
- `Do` returns when `ctx` ends, even if rclone or our probe for a server key has not. The limit for API calls is 30 seconds without progress, and `internal/rcl` enforces it, not the API; a listing that arrives in parts starts the clock again with each part. Only an answer of the server counts as progress. An opening does not, because some backends open without one.

**Open backends.** rclone's shared backend cache is switched off (`FsCacheExpireDuration=0`, set before first use). It holds one lock while it shuts a backend down, and closing an SFTP connection waits for the server, so one frozen server blocks every connection. *Tested:* during `cache.Clear` with a frozen server and an 8 second idle timeout, opening an unrelated local folder took 7.8 seconds; with the cache off it took none. Clearing also ignores pins and would shut down backends in use by other transfers. With the cache off, each wrapper owns its base and closes it on shutdown; the price is that two connections to one server do not share SSH sessions.

The engine keeps its own table instead: connection id, generation, backend, number of users.
- Backends are opened with `fs.NewFs` and a context that outlives the request, because many keep it for token refreshes. An opening cannot be cancelled: a server that accepts and stays silent held one for two minutes (*tested*), and it can last the full idle timeout several times.
- Requests that arrive together share one opening. When one of them reaches its time limit, the engine forgets that attempt, so the next request starts a new one and a short hiccup does not last for minutes. But every attempt gets at least 15 seconds, or requests that keep coming would end each other's attempts. After three abandoned attempts still running for one connection, requests get `remote_timeout` at once.
- A backend that does not answer is replaced. If one of its calls has been waiting for 30 seconds, whether its caller is still there or not, or has ended after that time without an answer, and no other call got an answer meanwhile, the next request opens a new backend. The old one can wait for a lost connection until the idle timeout, and with the option `connections=1` every other call would wait too.
- At most two replaced backends of a connection may still be busy. The next one stays in use, because the reason can also be a single folder of a healthy server, such as a dead mount, and then the other folders still work. For the same reason, the backend of the local disk is never replaced. At most 500 calls can use one backend at a time.
- A delete, an edit or a trust change raises the generation of that connection and of every connection that refers to it. New work opens a new backend. The old one is shut down in the background after its last user has finished, as are backends unused for 5 minutes.

**Global settings, set once at start:** `AskPassword=false`, `MaxStatsGroups=100000`, `ConnectTimeout=15s`, `LowLevelRetries=3`, `DefaultTime` empty (section 7), cache folder under ours, log handler ours. The idle `Timeout` stays at 5 minutes because remote hash commands can be silent for that long. Without `--debug`, `internal/engine` passes on what rclone logs only from the level "notice" upwards: one below, each copied file has a line of its own. It also drops the line about each symbolic link, which names an rclone option; the listing has the link anyway. With the default 10 retries, one design trial measured almost 4 minutes before S3 reported a closed port.

**Known limits of rclone** that shape later sections: some failed listings look like empty folders (section 7); an interrupted file restarts from zero; a missing common hash counts as success (`fs/operations/operations.go:65`); local symlinks and special files are left out of listings with only a log line; zoho and pcloud keep the addresses of a region in global variables, so two connections of one provider can disturb each other; protondrive keeps its whole sign-in in them, so the engine uses only one Proton Drive account until it is restarted; there is no general API for versions, trash or locks. DRACOON, iRODS and Cryptomator are missing and will be our own `fs.Register` backends below `internal/rcl`, so forms and queue work unchanged.

## 5. Connections, configuration and secrets

A connection has an `id`, a `label` for people, a provider `type`, a `root` path and options. An empty root means the provider's default, which is the home folder on SFTP; `/srv` is absolute. A `local` connection with an empty or relative root also starts in the user's home folder, because rclone would take the folder the engine happens to run in. A label has 1 to 100 characters without control characters and need not be unique. The id is `c_` plus 12 random lower-case base32 characters. It is the rclone remote name and never changes, because rclone builds cache paths from the name. `local` is a built-in id for the user's own disk. Its root is `/`, because other disks and shared folders are outside of the home folder. Its field `home` has the path of the home folder, and the web screens begin there; `filebridge ls local:` shows the root.

**No rclone strings in the API.** Clients send a connection id and a path. A raw `remote:path`, a connection string or an inline remote is refused everywhere. From phase 1, wrapper options (`remote`, `upstreams`) take `{"connection": "c_...", "path": "..."}`, and the engine writes the rclone form. References must exist and must not form a cycle, and a connection in use cannot be deleted. For union, a path ending in `:ro`, `:nc` or `:writeback` is refused because rclone reads it as a setting.

### Option classes

`internal/policy` gives every option one class. Two CI tests compare the build with reviewed lists in `internal/policy/testdata`, so an rclone upgrade cannot add something unnoticed:
- `options.txt` has all options whose name or help text suggests a program, a local file, a password in an address or weaker encryption, all with a special class, and all sensitive ones that people may see.
- `exec_packages.txt` has every package in the build that imports `os/exec` (22 today on Linux and macOS, 21 on Windows), with a note on how it can be reached. Names alone are not enough: `env_auth` looks harmless and runs programs.

| Class | Examples | Rule |
|---|---|---|
| plain | `port`, `user` | stored and returned |
| secret | all `IsPassword` options; all `Sensitive` ones except a reviewed list such as `host` and `user` | write-only; the API returns `{"set": true}` |
| url | `http.url`, `sftp.socks_proxy`, `ftp.http_proxy` | may contain `user:password@`; the password is treated as a secret and left out of answers |
| reference | `crypt.remote`, `union.upstreams` | connection id plus path only; refused until phase 1 |
| file | `sftp.key_file` | allowed; marked in the form as reading a local file |
| exec | `sftp.ssh`, `webdav.bearer_token_command`, `use_az` and `env_auth` of azureblob and azurefiles, `env_auth`, `profile` and `shared_credentials_file` of s3 | can run a local program; refused, see below |
| weakens | `ftp.no_check_certificate`, `sftp.use_insecure_cipher`, `sftp.ciphers`, `key_exchange` and `macs` (they can name broken algorithms), `webdav.auth_redirect`, any unencrypted connection (section 6) | needs explicit acceptance per connection (phase 1); refused until then |
| managed | `sftp.host_keys`, `known_hosts_file`, `pin_host_key`, `host_key_algorithms`, `ask_password`, `crypt.strict_names`, `cache.tmp_upload_path`, `s3.no_head` | set only by the engine |
| denied | `global.*`, `override.*` | always refused |

- The guard enforces exec, managed, weakens and denied again when a connection opens, so imported data cannot skip them.
- An empty value is the same as none, as in rclone. An exec or weakens option passes if it is empty or a switch that is off. Managed, reference and denied options are always refused.
- **Addresses.** It must be clear which part of an address is the password. Otherwise answers and logs would show a piece of it, or a wrong server. So an `@` after the server name is `option_invalid` if there is a `:` anywhere between the scheme and it. In a path it is written `%40`; this concerns a Nextcloud server on its own port whose user names are e-mail addresses. In a user name or password, `/ ? # @` are written `%2F %3F %23 %40`. `socks_proxy` has rclone's form `user:password@host:port`, without a scheme, and allows only one `@`, because rclone ends the login at the first one and decodes nothing.
- Options that no form mentions, such as session keys that a backend stores by itself, are treated as secret.
- **Exec.** The s3 and Azure options are in this class because with `env_auth` the AWS library runs the `credential_process` command of the named file (*tested*; `backend/s3/s3.go:1492`), and the Azure library runs `az`, `azd` and PowerShell (`backend/azureblob/auth/auth.go:347`). Phase 1 adds a local setting that allows exec options. No API route can write it. External `ssh` is needed for ProxyJump hosts, so this must arrive together with the `~/.ssh/config` import.
- An edit must never send a stored password to another server. So today only the user name and secrets can change (see "Changing a connection"). When other options can change too, an edit of where a connection points (host, URL, endpoint, proxy) will need the secrets again (`secrets_required`).

### Creating a connection

1. Validate type, option names, classes and value formats. Parse each value with `configstruct.StringToInterface`, as rclone does when it opens a backend, because `Option.Set` changes the registry. A required option without a default must be present if it applies to the chosen provider (`fs.MatchProvider`). Then make sure that the store can be read, because the next step can use up a one-time code.
2. Put the options in a draft section that exists only in memory, and call `config.CreateRemote` with `NonInteractive` and `Obscure`. A draft has its own id, so the call's habit of deleting a section of the same name does no harm. Forcing `Obscure` matters: otherwise a typed password that happens to look obscured is stored wrongly.
3. If rclone returns a question, the provider needs a sign-in flow. The skeleton answers `setup_required` and drops the draft. *Tested* with empty options: 16 of 71 backends ask at once, 14 of them for OAuth, and none of those used the network.
4. Save the store. Only after a successful save does the connection exist. A failed save is an error to the caller and leaves nothing behind.

Creating does not test the server; `POST /v1/connections/{id}/check` does. A few providers (internxt, pikpak, iclouddrive, seafile with two-factor login, storj with a new access grant) sign in during step 2, so that step runs in `Do` with its time limit. *Rejected:* a check during every creation, because offline users could not add connections and the trust question would block saving.

### Changing a connection

A password that was changed at the server can be entered again, and the connection keeps its id, so transfers that wait for it can go on. `PATCH` takes new values for `user`, `username`, `email`, the `account` of B2, which is the id of its key, and all options of the class secret. Every other option is `option_denied`: it says where the connection leads. The new values go through the validation and the draft of a new connection, together with the options that are no secrets. The saved secrets stay out of the draft, because they are obscured already. Providers that would sign in with a question answer `setup_required` here too. Afterwards the open backend is closed, and the queue tries the connection again with one step (section 8).

Phase 1 turns drafts into an API resource: the client answers rclone's questions one by one, and OAuth uses rclone's own flow with `oauthutil.OpenURL` replaced so that the client opens the browser. Only one sign-in can run at a time, because rclone uses one fixed port, 53682.

### Secrets at rest

Connections, options, tokens and trusted server keys live in one file, `connections.sealed`, encrypted as a whole. The key that opens it is somewhere else: in the operating system's vault, or in a file that the user has named.

- Line 1 is a JSON header: format name, version, nonce and a list of key slots. The rest is the JSON payload sealed with XChaCha20-Poly1305 (`golang.org/x/crypto`), with line 1 as authenticated data.
- A random 32-byte data key encrypts the payload. Each slot names a key source and a key in it, and stores the data key wrapped by that key, plus a short id derived from that key. Adding a recovery passphrase or moving to another vault changes a slot, not the data format. Today there is one slot.
- Writes go to a temporary file in the same folder, then sync, rename and folder sync. Tests end the engine with SIGKILL in the middle of saves; a power cut is not tested. A change exists only after it is saved. If that fails, the caller gets `store_save_failed` and everything stays as it was. If the disk does not even allow the way back, the message says that the change may be there after a restart, and the next save that works puts it right. If another program has changed the file, the engine does not replace it, and the save fails.
- A change made by the user first copies the old version to `connections.sealed.bak`; token refreshes do not, or they would replace the useful copy within an hour. Deleting a connection also removes its secrets from the copy, which keeps only the options that the API shows. So an accidental delete can be undone by entering the password again.
- If a slot neither opens with the key nor carries its id, the store is `wrong_key` and the user is asked for the right key. Every other fault of the file is `damaged`, also if it is missing while the copy is there. The message then says how to restore the copy, which the user does by hand. The one exception is a changed byte in the name of the key or of its source: it looks like a key that is missing, so the store is `locked`. In every case the engine keeps running and never overwrites the file.
- A file with a newer version, or with a field that this version does not know, is `damaged` too, because the next save would lose what it does not know. For a newer version, the message says so and does not offer the copy.

**The first start.** If there is neither a store nor a copy, the engine makes a key in the vault of the system, reads it back and writes an empty store. With an open vault the user notices nothing of that. If there is no vault, the store is `uninitialised`, and the message names the command `filebridge init --key-file PATH`. That command runs without an engine and takes its locks. It uses the key in the named file or makes a new one, and refuses a place inside the engine's folders or the folder named with `--home`, also through a link, because a copy of the folder would then hold the key too.

**When the key is not available** (vault locked or not running, key file missing), the engine starts with `store: "locked"`, and routes that need the store answer 423. There is no silent fallback to a weaker source.
- Each request that needs the store asks the key source again, so nothing has to be restarted after the vault was unlocked. Requests that arrive together share one question.
- The question to the user has no time limit, and there is never a second one behind it: with GNOME Keyring 50.0 the refusal of the first could then block the keyring for every program. Requests wait for 3 seconds and then get `store_locked`, so that a client can tell the user about the question. An engine that is stopped and started while its question is open does ask a second time; that is a known limit.
- If the user refuses, the next request asks again. So while the store is not `ready`, a client must not poll a route that needs it. `GET /v1/engine` and the listings of `local` never ask.
- Transfers that need a connection wait too. The queue asks once for all of them, and again only when the user resumes one or starts another. As soon as the store is open, they go on by themselves (section 8).

Why not one vault item per secret: Windows limits an item to 2560 bytes ([CREDENTIALW](https://learn.microsoft.com/en-us/windows/win32/api/wincred/ns-wincred-credentialw)), tokens change at every refresh, and rclone's `Sensitive` flag is a hint (230 options carry it without being passwords, including host names). *Rejected:* rclone's own encrypted config file. It has no room for labels, trust records or a second key. *Rejected:* a table in the state database. Connections are small and precious, the database is large and partly rebuildable, and a user must be able to delete one without losing the other.

| Key source | Used for | State |
|---|---|---|
| `secret-service`: the Secret Service over D-Bus, such as GNOME Keyring, KWallet or KeePassXC | Linux desktops | built, tested with GNOME Keyring |
| `keychain`: the classic keychain through the Security framework | macOS | built, tested in CI |
| `file`: a file outside of the engine's folders | servers without a vault, if the user asks for it; permanent warning in `GET /v1/engine` | built, except on Windows |
| systemd credential; passphrase (Argon2id) entered after each start | headless servers | phase 1 |
| DPAPI-protected file | Windows | phase 6 |

- Every source keeps the key as 64 hexadecimal digits, because some vaults change binary data, and because a person can then move a key. In a vault, the entry is called "filebridge: key of the saved connections".
- **Secret Service.** The engine connects for each use and never starts a bus of its own. The session is encrypted if the service can do that. A service has 10 seconds to answer a call. When the engine stops, it takes a question for a new keyring off the screen, but not one for unlocking, because GNOME Keyring (seen with 50.0) crashes then and closes every keyring of the user. A password that is typed in later still opens the keyring.
- **macOS.** The calls go through `github.com/ebitengine/purego`, so no cgo is needed. Only one runs at a time, so there is never more than one question. The classic keychain ties an entry to the program that made it, so until the engine is signed, it will probably ask again after each update (unverified). The data protection keychain needs a provisioning profile inside an app-like bundle ([TN3137](https://developer.apple.com/documentation/technotes/tn3137-on-mac-keychains)). *Rejected:* `zalando/go-keyring`. It runs `/usr/bin/security` ([source](https://github.com/zalando/go-keyring/blob/master/keyring_darwin.go)), so the keychain sees that tool and not our signed program.
- **Key files.** The engine uses one only if it belongs to the user and nobody else has access to it (mode 0600). On Windows the mode says nothing about that, so key files are refused there, and until phase 6 no connection can be saved.

## 6. SSH host keys and TLS

**SSH.** rclone checks no host key by default (`backend/sftp/sftp.go:1364`), and its `pin_host_key` accepts the first key without asking. filebridge does this instead:
1. Trusted keys are stored per `host:port` in the sealed file, so approving a server once covers every connection to it. With a proxy, the address is `host:port via <proxy host:port>`, because the same private address behind another proxy is another server.
2. When any route opens sftp, the guard looks up the effective address. Without a trusted key it returns `trust_required` before the backend runs, so no login is attempted.
3. The engine's own probe reads the server key during the handshake and stops before authentication. It dials like the backend does, including `socks_proxy` and `http_proxy` (`backend/sftp/ssh_internal.go`, `lib/proxy`), with a 15 second limit.
4. The answer carries a challenge: address, key type, SHA256 fingerprint and, for a changed key, the old fingerprint. Accepting it stores exactly the key that was shown. A challenge lives 10 minutes in memory and works once. While it is open, the same challenge is returned without connecting at all, and an address is probed at most once in 30 seconds: OpenSSH can block clients that connect and leave without logging in (`man sshd_config`, `PerSourcePenalties`). Two things allow a new probe at once: an answer to the challenge, and a probe that got no answer from the server, so that a short hiccup stays short.
5. On opening, the guard passes `host_keys=<trusted key>`, an empty `known_hosts_file`, an empty `host_key_algorithms` and `pin_host_key=false`. A user's own algorithm list would switch off rclone's narrowing to the trusted key type (`backend/sftp/sftp.go:1316`) and could lock the user out.
6. A key can also change while a connection is open. rclone then returns a plain text error from a listing or a transfer (`backend/sftp/sftp.go:1162`). So the common error path of `Do`, for every operation, reacts to a failed SSH handshake: it probes the SSH servers this connection uses, offering the trusted key's algorithm first. (A first probe offers ed25519, then ECDSA, then RSA, and the weak `ssh-rsa` last.) A different key becomes a new challenge that only `"replace"` can answer. A changed key is never accepted automatically. While its challenge is open, the connection stays closed, even if the server shows the old key again.

*Rejected:* handing rclone a `known_hosts` file. rclone then does not narrow the offered key types to the trusted one (`backend/sftp/sftp.go:1318`), so a server with several keys can look changed. A generated file returns later for SSH host certificates, which cannot be pinned (`backend/sftp/sftp.go:1146`). *Rejected:* keys inside each connection, because the same server would need approval many times.

**TLS.** Where TLS is used, certificates are always checked. TLS itself is not a given: ftp uses none unless `tls` or `explicit_tls` is set (`backend/ftp/ftp.go:71`), and WebDAV, HTTP and S3 accept `http://` addresses and then send the password or the files in clear text (*tested* with WebDAV).
- An unencrypted connection to anything but loopback is a `weakens` case: the user must accept it for that connection, and until phase 1 it is refused. The FTP form of the web screens begins with explicit TLS switched on. Besides FTP and `http://` addresses this covers HDFS without Kerberos "privacy", NetStorage with `protocol=http`, SAS addresses and connection strings of Azure, Swift with `env_auth`, whose address cannot be seen, and a Google service account key that names an `http://` address for the sign-in (a key in a file is checked when the connection opens; with `env_auth` the key belongs to the user's own Google settings and is not checked). An address with an empty port, such as `https://http://host`, is invalid, because qingstor would read it as `http://host`. SMB passes: it never sends the password, but only the server decides whether files are encrypted. Addresses that a server hands out after the sign-in (Swift's storage address, Seafile's transfer links) are not checked.
- FTP, Swift, Azure and Proton Drive share one process-wide transport that keeps the settings of whoever asks first (`fs/fshttp/http.go:304`). The engine creates it at start with strict settings, so one connection cannot weaken the others. *Tested.*
- Phase 1 adds accepting the certificate of a self-signed server. The engine writes the approved PEM to a private file, and the guard passes the backend a context whose `CaCert` names it. *Tested* directly and through alias, crypt and compress. The option `override.ca_cert` would not reach a server below compress, which skips that step (`backend/compress/compress.go:219`). The four backends above ignore the setting and need a separate solution.

## 7. Local API

HTTP/1.1 with JSON on `127.0.0.1`, at a port chosen by the system. There is no option to listen elsewhere. The server is a plain `http.Handler`, so another listener can be added later. *Rejected for now:* a Unix socket for native clients. Apple supports it between a sandboxed extension and an unsandboxed program in one app group ([docs](https://developer.apple.com/documentation/bundleresources/entitlements/com.apple.security.application-groups)), and it would keep other local users out. But the plan asks for loopback with a key, browsers need TCP anyway, and URLSession has no documented support for it (unverified), so it would double the test matrix. It is the fallback if the File Provider trial fails over TCP.

**Credentials.** Each client has an id and two independent random 32-byte values: a `token` that it sends, and a `proof_key` that it never sends. The engine keeps a hash of the token and the proof key itself. The `owner` client gets new values at every start. Long-lived clients such as the File Provider extension get their own id with fewer rights in phase 3; their token hash and proof key live in the sealed store, and from then on the engine reuses its port across restarts. *Rejected:* one permanent key for everyone, because it ends up in backups. The **runtime file** `engine.json` hands the owner's values to local clients. It is written atomically with mode 0600: `{"api": 1, "url": "http://127.0.0.1:41733", "client": "owner", "token": "fbk_...", "proof_key": "...", "pid": 1234, "engine_version": "0.1.0", "started_at": "..."}`. Clients refuse it if the file or its folder belongs to another user or can be changed by others, because whoever writes the file can pose as the engine.

**Proof of identity.** After a crash the file can point to a port that another local user has taken. Before sending its token, a client calls `GET /v1/hello?client=<id>&nonce=<32 random bytes, hex>` and checks that `proof` equals HMAC-SHA256(`proof_key`, `"filebridge-hello-v1\n" + nonce + "\n" + "127.0.0.1:<port it dialled>"`). The engine uses its real listening address, so another program cannot relay the question to the real engine on a different port. Our own client asks on every new TCP connection and sends its token only on that connection, because the port can change hands between two requests.

**Checks, in this order.** `hello` and `POST /v1/ui/session` skip check 4. A `GET` or `HEAD` outside of `/v1` is for the files of the web screens and skips 3 and 4: they hold no secrets, and the browser comes to them from a file or a link, which counts as another page.
1. 5 seconds to receive the headers, and 5 more for the body, which is read before the request is handled; JSON bodies up to 1 MiB. In the other direction, a client has 30 seconds to take each part (64 KiB) of an answer, or its connection is closed.
2. The `Host` name must be `127.0.0.1` or `localhost`, else 421 `bad_host`. This stops DNS rebinding. Any port passes, so the web screens work through SSH port forwarding. Native clients check the proof, so for them both ends of a forward must use the same port number.
3. `Origin`, if present, must equal `http://` plus `Host`, and `Sec-Fetch-Site`, if present, must be `same-origin` or `none`, else 403 `bad_origin`. CORS headers are never sent.
4. `Authorization: Bearer <token>`, compared in constant time, else 401. The token never appears in a URL, cookie, argument, environment variable or log.
5. A request body must be `application/json`. Unknown, repeated and wrongly cased fields, text that is not UTF-8, unknown or repeated query parameters, and a body that a route does not take are refused, so that a mistake is not taken for something else. An unknown route or method is `bad_request`, because `not_found` means that a connection is gone. Answers carry `Cache-Control: no-store`, `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.

**Web sign-in.** The web screens exchange a one-time ticket from the URL fragment for a session token.
- `filebridge ui` asks the engine for a ticket. The ticket must not appear on a command line, where other users can read it, so the CLI writes a 0600 HTML file into the runtime folder that redirects to `/#ticket=...`, opens this file with `xdg-open`, `open` or `rundll32`, and deletes it once the engine has seen the browser or the ticket is too old. If the command is killed, the next `filebridge ui` that opens a browser deletes the file.
- Over SSH, without a desktop, when the opener fails and when the user presses Enter, the CLI prints the address, an `ssh -L` line and a code for the sign-in page. The code is a ticket too. At a terminal it appears only after Enter, because it does not live long. This also covers a browser in a snap or flatpak that cannot read the file (unverified) and a system that opens HTML files in an editor.
- The page takes the ticket out of the address first. The browser's list of visited pages can keep it, so the page remembers a hash of each ticket and never sends one again. It sends the ticket once, and keeps the session token in `sessionStorage`. A closed tab cannot use it any more, but that does not end the session, and Chromium leaves the token in its profile folder on the disk, also after it was closed (*tested*).
- A ticket lives for 15 seconds and works once. Nobody can say which of two users was the right one, so a second use, however late, ends the session that the first one has opened, with its running requests, and leaves a warning in `GET /v1/engine`.
- Tickets and sessions are kept in memory only and end with the engine. A session also ends when it has had no request for an hour, so that a token left on the disk is soon worthless. A running request, such as the event stream, counts for as long as it lasts, and a page without one asks at least every ten minutes. An open page therefore stays signed in, unless the browser has put it to sleep for that long. There is no route to sign out. After a restart the engine has another port, so an open page cannot come back by itself. It says so, and `filebridge ui` opens a new one. For the browser that is another site, so what it keeps for the page, such as the colours, begins anew. After a session has ended, the page offers no field for a code: it cannot tell who has answered, and the code would go to that program. A session has the rights of the owner, but it cannot make tickets: sessions made from a stolen one would survive the rule above. For the same reason no copy reads the runtime file, whose token could make them (section 8, "The places of the engine").

- With the token, a session gets a `client` id and a `proof_key`. After every break the page asks `GET /v1/hello` for a proof before it sends its token again, so a program that has taken the port of an ended engine learns nothing. For sessions the proof covers the address that the page has used, because behind an SSH port forwarding it knows no other; no other engine knows the session. Two risks remain: the moment between the proof and the request, because a page cannot choose its connection, and a page that is loaded anew from a foreign program on the old port.

*Rejected:* a session cookie, because cookies are shared between all ports of a host.

**Web files.** `go generate ./internal/webui` copies the result of `npm run build` into the package, and the next `go build` embeds it. A program that was built without them answers every page with status 503 and the steps to add them. The Content-Security-Policy allows only the page's own files and the engine: no inline scripts or styles, no `data:` addresses, no frames. Files below `/assets/` have a hash in their name and never expire, the others are asked for again each time. Every other path without a file extension answers with `index.html`, so addresses inside the screens have no extension, and names of remote files stand behind the `?`.

### Routes

| Route | Result |
|---|---|
| `GET /v1/hello?client=&nonce=` | `{product, api, proof}`; no token needed |
| `GET /v1/engine` | versions, start time, `store` (`uninitialised`, `ready`, `locked`, `wrong_key`, `damaged`), `warnings` |
| `POST /v1/engine/stop` | 202 |
| `GET /v1/providers` | type and title of every visible backend |
| `GET /v1/providers/{type}` | the form schema |
| `GET /v1/connections` | list, never with secrets |
| `POST /v1/connections` `{label, type, root, options}` | 201 with the new connection |
| `GET`, `DELETE /v1/connections/{id}` | one connection |
| `PATCH /v1/connections/{id}` `{options}` | 200 with the connection; new values for the user name and secrets, nothing else (section 5) |
| `POST /v1/connections/{id}/check` | opens it and lists its root; 200 with `{complete, warnings}`, or an error such as `trust_required` |
| `POST /v1/trust/{challenge}` `{"decision": "accept" or "replace"}` | 204; `accept` for a changed key answers 409 `trust_required` again |
| `GET /v1/connections/{id}/files?path=&cursor=` | one folder, see below |

`DELETE` answers 409 `in_use` while a transfer that has not ended uses the connection. It does the same while the engine still has to delete an unfinished copy there, because nobody could do that without the connection, and while something of the connection is in its trash, because nobody could find it again. With `?force=true` the unfinished copy and what is in the trash stay at the server, and the engine forgets them. If a transfer is in the way, `details.transfer` names it. The routes for transfers, the trash and new folders are in section 8.

### Routes for the web sign-in

| Route | Result |
|---|---|
| `POST /v1/ui/tickets` | 201 `{id, ticket, expires_at, used}`; a web session gets `bad_request` |
| `GET /v1/ui/tickets/{id}` | the same without `ticket`; the id is a hash of the ticket and no secret |
| `POST /v1/ui/session` `{ticket}` | 201 `{token, client, proof_key}`; no token needed; a wrong, old or used ticket answers 401 `unauthorized` |

Later in phase 1, `check` also returns the capabilities (section 8). Reserved for later phases: `/v1/drafts`, `/v1/import`, `/v1/volumes`, `/v1/clients`.

**Form schema.** Each field has `name`, `kind` (text, password, bool, int, float, size, duration, time, tristate, list, choice, multi_choice, encoding, connection_ref), help, default, `required`, `advanced`, `class`, `choices`, `only_choices` and `provider` (rclone's filter, including the `!A,B` form). An unknown type becomes `text`. Fields are a list, not a map: `koofr.password` exists three times with different provider filters. Hidden backends are left out. Options that rclone hides from its own form are included as `advanced`, so that clients know the class of everything that can be stored.

**Paths** are relative to the connection's root. Refused with `bad_request`: a leading `/`, a `.` or `..` segment, NUL, and empty segments, including a trailing slash. A backslash counts as a slash here, because servers on Windows take it for one. The look-alikes `．．` and `／` count as dots and slashes, because rclone turns them back with some values of the option `encoding`, and the path would leave the root (*tested* with sftp); rclone writes a real name of that kind with a quote sign. For ftp and smb the guard adds the separators that are missing in `encoding`, because there a slash at the start leads to the root of the server, and smb also separates at a backslash. rclone answers `sub/` and `sub//deep` with an empty list and no error (*tested*). Only where the backend reports `DoubleSlash` (S3 for most services, and azureblob) are empty segments allowed, because such keys can exist there. `BucketBased` is not enough: SMB reports it too, and B2, Swift and others clean the path and would answer for a different folder. Everything else reaches the backend, for local and sftp in the way in which their listings write it. If a name is not valid UTF-8, its entry also carries `path_b64` (base64url of the raw bytes, without padding), because JSON would silently damage it; requests accept `path_b64` from phase 1.

**How names are written.** In a path, rclone writes a symbol for what cannot be there: ␊ (U+240A) for a line break, ／ for a slash in a name. If a name really has such a symbol, a quote sign (‛, U+201B) comes before it. Clients send paths back as they got them, and only the command line translates, for paths on this computer.
- With rclone's usual option `encoding`, two names can become one path: `a‛b` and `a‛‛b` are both `a‛‛b`, which leads to the second one, and a copy of the first would have the wrong content (*tested*). So the guard sets `encoding=Raw` for `local`, except on Windows, and for `sftp`, unless the user has chosen another one: then every name on the disk has a path of its own.
- What is left are backends below a wrapper, other servers, and services in which a folder can have several files of one name, such as Google Drive. There, entries that share a path are all left out, with `complete: false`, because the path leads to only one of them.
- The root of a connection is typed as it is on the server.
- A disk of a Mac refuses names that are not valid UTF-8. A copy there gets a quote sign and two digits for each byte that is wrong.

**File entry:** `{"name", "path", "kind", "size", "mtime"}`. `kind` is `file`, `folder`, `link` (a symbolic link that is not followed) or `special` (a pipe, a socket or a device). The last two can neither be read nor copied, have no size and no time, and appear only for the local disk; the engine adds them, because rclone leaves them out with no more than a log line. `size` is null for folders and when unknown, such as Google documents. `mtime` is null when the backend needs an extra request per file to read it (`SlowModTime`: S3, Swift and others) or has none. For folders without a time rclone returns its `DefaultTime` (`fs/dir.go:90`), normally 1 January 2000; the engine sets that to the zero time and returns null. It does the same for the start of 1970 and for the current time, which some backends make up. Names are not normalised.

**Listing:** `{"entries", "complete", "warnings", "next"}`. `next` is a cursor or null, and clients must follow it. The skeleton always sends the whole folder with `next: null`; from phase 1 the engine keeps reading a very large folder after the request ends and serves it in pages.

`complete` is part of the contract because rclone returns some failed listings as success. Only a complete listing may prove that something was deleted or drive a sync. After each listing the engine checks:
- **Recorded errors.** `local` answers an unreadable folder with an empty list and no error, and only counts the error in the statistics (`backend/local/local.go:722`). An error recorded in the call's statistics group therefore gives `remote_denied` or `remote_error` if there are no entries, and `complete: false` with warnings if there are some.
- **Not found.** `local` calls every failed lookup "not found", also a missing permission above the folder (`backend/local/local.go:714`). So the engine confirms it by listing the parent, and further up if needed. Only a complete parent listing without that name gives `path_not_found`. `local` says "not found" for a link whose target cannot be opened, so there the engine also looks at the disk itself: a name that exists gives `remote_error` or `remote_denied`. If the name is there as a file, the answer is `not_a_folder`. Everything else, including a missing root, is an error, because an unmounted disk looks the same.
- **Files.** Some backends, such as WebDAV, show a file as an empty folder. If a listing is empty or fails for an unclear reason, the engine asks whether the path is a file and confirms it through the parent. If the backend says so but the parent does not confirm it, the answer is `remote_error`.
- **Folders that go away.** `local` reads the names first and then looks at each file, and takes what is gone for deleted (`backend/local/local.go:756`). If the folder is moved or its disk is detached meanwhile, the rest would be missing without an error. So the engine looks at the folder before and after, and answers `remote_error` if it is not the same one any more (*tested* with a rename).
- **Links on SFTP.** rclone shows a link whose target it cannot open as a small file, although it can be a folder. These links, and special files such as pipes, are left out, with `complete: false`. If nothing else is in the folder, the list is empty and not complete, and that is no error.
- **No list.** webdav takes any web page for an empty list, and s3 any page in correct XML and an empty answer. That happens when the sign-in at a proxy has expired, or when the address is wrong. The guard's check below them returns an error if the answer is not a list, and also if a WebDAV list does not even have the folder itself. azureblob and qingstor do the same with the list of all containers or buckets. Their requests cannot be watched, so there an empty list is not complete. A test lists every provider in a process whose network has no way out, first without a server and then with one that answers everything with such a page. It accepts an error, and for the page also an incomplete list. Only wrappers, `local`, `memory` and the fixed folders of Google Photos are left out of it.
- **Lost entries.** The webdav backend drops an entry whose properties have an error status, or whose address is outside of the folder. If the server gives the error status to the whole entry, it shows an empty file instead. The s3 backend drops a name that it cannot decode, because the server has ignored how it should be encoded, and changes one that contains `+` or `%`. At most, they write a log line (`backend/webdav/webdav.go:928`, `:946`, `backend/s3/s3.go:2560`, `:2592`). The guard's check counts these entries, takes out those that would become empty files, and records an error, so the first rule applies (*tested*).
- **HTTP.** rclone asks about every file in an index page and drops those it gets no answer for, all of them if the server refuses `HEAD` (*tested*). Listings of `http` are therefore never complete.
- **FTP** listings are never complete either. The library skips every line that it cannot read (`ftp.go`, `ServerConn.List`), and some servers send an empty list with a success code for a folder they cannot open (*tested* with our own small server; that vsftpd does this is unverified). So an FTP connection never answers `path_not_found`. Phase 1 needs its own view of the lines before FTP can drive a sync.
- **Options that hide entries.** With `one_file_system=true`, `local` leaves out a folder as soon as a disk is mounted on it, and with `skip_links=true`, sftp leaves out links and special files, both without a log line. drive, dropbox, quatrix and webdav have such switches too. While one is on, listings of the connection are never complete.
- **Internet Archive.** rclone lists the root above the items as empty without asking the server. The engine answers `remote_error`; a connection needs an item as its root, or in the path.
- **S3 regions.** If the root is above the buckets, rclone ends the listing of a bucket in another region and only logs the reason (`backend/s3/s3.go:2542`). The guard's check records an error for such an answer (status 301), so the first rule applies.
- **Unusable names.** An entry whose name could not be used in a path (`..`, NUL, not in the folder) is left out, with `complete: false`.
- **Unreadable names.** With a wrong password, crypt skips every name and returns an empty folder. `strict_names=true` turns this into `remote_error` with the number of names (*tested*). Showing the readable names with `complete: false` comes in phase 1.
- **Union** reports an error only if every member failed (`backend/union/union.go:700`). It stays refused until `internal/rcl/safety` wraps each member and records its errors in the statistics group.
- **Object stores.** Folders are only name prefixes, and a missing one lists as empty and complete. `check` reports this as `folders_are_virtual` in phase 1. There an empty listing does not say whether the folder exists; the parent listing does.
- **Known gaps:** below a wrapper such as crypt, the links and special files of the local disk, the look at the disk ("Not found"), the rules for local folders that go away and for links on SFTP, and the rule for empty Azure and QingStor roots are missing; they come with `internal/rcl/safety`. With an endpoint of its own, google cloud storage, oracleobjectstorage, sharefile and internetarchive take any JSON object for an empty list. If the root of a WebDAV connection is refused in the form of a list entry, the answer says that the root is a file. Other backends also drop items with only a log line: drive when Google says that a search was incomplete (`backend/drive/drive.go:1151`), and netstorage, premiumizeme, filefabric and sharefile for kinds of items they do not know. Each needs a rule before its listings drive a sync.

**Errors:** `{"error": {"code", "message", "retryable", "details"}}`. Clients act on `code` only. Messages and warnings pass the secret filter. After it, a text of more than 2000 bytes loses its middle, because a server can answer with a whole web page, and an event about a transfer is sent again and again. The same is done before an error gets into the database. The text of an unexpected error goes only to the log, and the client gets a general `internal` message.

| Status | Codes |
|---|---|
| 400, 401, 403, 421 | `bad_request`; `unauthorized`; `bad_origin`; `bad_host` |
| 404 | `not_found` (connection, provider, challenge, client), `path_not_found` |
| 409 | `trust_required` (with `details.challenge`), `not_a_folder`, `store_uninitialised`, `in_use` (with `details.transfer` if a transfer is in the way), `exists`, `changed` |
| 422 | `option_invalid` (with `details.field`), `option_denied`, `setup_required`, `cannot_move` |
| 423, 500 | `store_locked`, `store_wrong_key`; `store_damaged`, `store_save_failed`, `internal` |
| 502, 503, 504 | `remote_auth_failed`, `remote_denied`, `remote_error`; `remote_unreachable`, `engine_stopping`; `remote_timeout` |

A connection that ended before the answer, and the HTTP statuses 429 and 503, are `remote_unreachable`: the same request can work later. 502 and 504 are `remote_error`, because a gateway can give up on the same large file each time. Anything unclear is `remote_error`, never `path_not_found`. This matters: when a File Provider extension reports "no such item", macOS tries to delete the local copy ([fetchContents](https://developer.apple.com/documentation/fileprovider/nsfileproviderreplicatedextension/fetchcontents(for:version:request:completionhandler:))).

**Streaming.** `GET /v1/events` sends server-sent events, read with `fetch` so the token stays in a header, and a comment every 15 seconds as a sign of life. Events have increasing ids and are hints; the `GET` routes are the truth. The engine keeps only the newest event of each of the last 1000 transfers, so a client that reads slowly skips steps and always gets the newest state. If a client resumes with `Last-Event-ID` from an id that is no longer known or belongs to an earlier engine, it gets `resync` and reloads. A browser opens at most six connections to one address, for all of its tabs together, so six tabs with a stream would lock out every request. The web screens therefore keep at most three streams in one browser (Web Locks), give up that of a tab which nobody has looked at for 10 seconds, and read the lists every two seconds in a tab without one (not the connections while the store is locked, see section 5). File content (later in phase 1) is streamed with `Range` and always sent as an attachment. If a stream breaks, the engine closes the connection before `Content-Length` is reached, so the client sees an error and not a short file.

**Versioning.** The path starts with `/v1`. Within v1 we only add fields, routes and codes, and clients ignore what they do not know. A client that finds another `api` number in `engine.json` stops with a clear message.

## 8. Transfers and queue

Our own SQLite queue is the only truth. rclone jobs live in memory, are renumbered at restart and expire, so they are used only as the wrapper in `Do`.

This part copies, gives things another place in their own connection (another folder, another name, or the trash and back), and deletes for good what is in the trash. Nothing at a target is ever replaced. Replacing and moving between two connections come later in phase 1 (end of this section).

### Routes

The JSON types are in `internal/wire/transfer.go`. The command line and the web screens use the same routes. The screens rely on lists that are never null, and on `resume` for a waiting transfer: the user has approved a server key or solved another problem, and the transfer tries again at once.

| Route | Result |
|---|---|
| `POST /v1/transfers` `{operation, sources, target, name, on_conflict, …}` | 201 with the transfer; the folders are read afterwards; 404 `not_found` for an unknown connection; 400 `bad_request` with the field `sources`, `target` or `name` for a path that is wrong for every server (section 7, "Paths"); 409 `in_use` with `details.transfer`, see "Moving, deleting and the trash" |
| `GET /v1/transfers`, `GET /v1/transfers/{id}` | newest first; one transfer |
| `GET /v1/transfers/{id}/items?state=&cursor=` | one page of files |
| `POST /v1/transfers/{id}/pause`, `/resume`, `/cancel` | 200 with the transfer; asking twice is no error; `resume` also ends the wait of a waiting transfer |
| `POST /v1/transfers/{id}/retry` | failed items go back into the queue; a folder is read again, and what is new in it is added; 409 `changed` if somebody has to look at the trash first and choose again what is to be deleted for good |
| `DELETE /v1/transfers/{id}` | removes a finished or cancelled transfer from the list, never a file |
| `POST /v1/transfers/clear` | 200 `{removed}`; removes all transfers that have finished without a failed file and without a warning |
| `POST /v1/transfers/{id}/restore` | 201 with a new transfer that brings back what this one has put into the trash, as far as it is complete and not on its way yet; 409 `in_use` if all of it is on its way, 400 if there is nothing |
| `GET /v1/trash?connection=&before=&cursor=` | one page of what is in the trash, the newest first, and on the first page the totals of all that matches; 404 `not_found` for an unknown connection |
| `POST /v1/trash/restore` `{ids}` | 201 with a transfer that brings these back; 409 `in_use` if one of them is on its way back already, or is being deleted for good; 409 `changed` for one that is `incomplete` |
| `POST /v1/trash/erase` `{ids, holds}` or `{all: {connection, before, seen}}` | 201 with a transfer that deletes these for good; 404 for an unknown id or connection; 409 `in_use` if another transfer works with one of `ids`, or with everything that matches; 409 `changed` if more matches by now than the user has seen, or if more entries go along with one of `ids` than `holds` has for it; 400 if nothing matches |
| `POST /v1/trash/forget` `{ids}` or `{missing, connection}` | 200 `{removed, entries}`; takes entries off the list and touches no file. This answer is the last that says where the things are; 400 for one that has no `problem`, 409 `in_use` for one that is on its way |
| `POST /v1/connections/{id}/folders` `{path, parents}` | 201 with the new folder as an entry; 409 `exists` |
| `GET /v1/events` | server-sent events `transfer`, `transfer_removed`, `resync`; at most four per second for one transfer |

A target is a folder that exists. Whether a path exists, and whether it may have empty names such as in `a//b`, turns out later, because the server has to be asked: then the item fails. A source is a file, a folder or, with an empty path, everything in a connection, whose content then goes right into the target. `cp` in the command line does the same (section 13).

### Planner

The planner turns a request into one row per file and folder. It writes each folder in one transaction, so after an interruption the folder was either read or not.

- **Order.** First all folders are read, then all folders are made at the target, then files are copied. If the target lies inside of its source by a way that nobody can see, such as a second connection to the same server, the copy would otherwise find itself and never end. The price is a later first byte for very large trees.
- **What the user has chosen** is looked up in the listing of the folder above it, which is read once for all of them, because a shell can name thousands of files of one folder.
- **Names** are decided once, when a folder is read. They are compared in NFC form, and without case where the target ignores case. For FTP that is always so, because nobody can ask the server. A ／ in a name is written as the target writes it (section 7). `keep_both`, the default, gives a file the name `name (2).ext`; a whole folder whose name is taken becomes `name (2)`. `skip` goes into the existing folder and leaves out only the files whose names exist there. If something that the user has chosen gets another name, the transfer has a warning with it, for the first ten of them; for the rest, and for what is inside of a folder, the item has the new name in its target.
- **What cannot be copied** is an item in the state `skipped` with the reason: links and special files of the local disk (section 7), names that the target refuses, and files that exist, with `skip`. If a folder could not be read completely, its files are copied and the folder itself is a `failed` item.
- **The places of the engine**, which are its four folders (section 2) and the key file, are never a source or a target, for no client. Whoever has them can open the store, and has a token that can do more than a web session. They would also leave the computer when somebody copies a home folder. The check (`internal/engine/own.go`) is in front of every list, new folder and upload on the local disk, follows links, and compares folders and not names, so it also covers other connections to the disk. A path at which the system finds something else than its names say is refused: `/proc/<pid>/root` leads into the world of another program, such as a container, where the same folder can have another path. Inside of a larger folder they are `skipped`. To choose one of them gives `failed`.
- **Links on servers.** SFTP, WebDAV and other servers follow symbolic links and mostly do not tell, so a folder behind a link is copied like any other. A link that leads back to a folder above it would be read deeper and deeper, and with two of them that would never end. So a folder is skipped if it has exactly the names of a folder above it, among them the way down to itself with the same time, and if all its files have the same size and time as those there, or if three folders above it have these names. On the local disk, links are seen as what they are.
- **The target folder** has to be seen before the first file goes there, also after a restart: its disk may not be mounted, and the files would end up below the empty mount point. The engine looks again before and after each new folder and each file. For the same reason nobody makes the missing root of a connection, except for a bucket. If the folder has been there before, the transfer waits until it is back, with `path_not_found` as the reason.
  - *On the local disk* the engine remembers where the disk of the target was mounted, and compares.
  - *A marker* covers what the mount point cannot show: a server, and another disk at the same place. rclone makes missing folders by itself, so the target folder can be there again, on the disk below, perhaps with the same files from an earlier copy. So before anything else a transfer puts a small file `fb-<id>.partial` into the target folder, and deletes it at the end. It looks for the marker before and after each step, also after a file has got its name and after it has read which names the target has. If the marker is gone, the transfer waits. The user may have deleted it on purpose, and says so with a pause and `resume`; then the engine does not look again. If a target takes no marker, some of the copied files have to do. Object stores have no disk that could go away, so they get none.

### Executor

Four files are copied side by side, shared evenly between the transfers. A transfer that would have none of them gets one more, up to eight files in all, because the files of the others can take hours. A file that has made no progress for 10 seconds counts only for its own transfer. Otherwise four files for one frozen server would hold up every other transfer until rclone gives the connection up, which takes minutes.

The states of an item are `queued`, `copying`, `verifying`, `committing`, `done`, `skipped`, `failed` and `cancelled`. Each step is written to the database before it is done, so every interruption has one next action: an upload that was verified gets its final name, any other is discarded and begins again. The table `uploads` holds every upload that has begun and is not done. It is the complete list of what the engine may delete without being asked, and its unique key keeps two uploads from going to one name.

Pause and cancel take effect at once. An upload that is complete still gets its name, because nobody could say whether that has already happened. A cancelled transfer keeps the files that are done and deletes what is half-copied, as soon as the server answers. As long as something of it can still be there, the transfer has a warning that says so, and if it cannot be deleted, one with the name. A transfer keeps 50 warnings and counts the rest.

**Upload method**, chosen from the features of the backend, never from the name of a provider:
- Object stores, where a file appears only when it is complete, and targets that cannot rename get the file directly under its final name.
- All others get it as `fb-<id>.partial` in the target folder. It is verified there and then renamed. The id is random and new for every attempt. The name has no dot in front, because some FTP servers hide such files, unless the final name has one too; and it does not end in `.part`, which Nextcloud refuses. Where nobody knows whether a half-written file is visible, as on WebDAV, this method is used too.
- rclone's own temporary names and checks are off, because they delete the target when they fail.
- A copy within one connection goes through the engine as well. Otherwise nobody would read the source for the proof.

**Nothing is replaced.** Before the upload and before the rename the engine looks whether the name is free. If it was taken meanwhile, the copy gets another name, or is skipped. Where a target can refuse at the last moment, it is asked to: the local disk gets a system call that fails for a name in use; SFTP is renamed through `DirMove`, whose plain rename must not replace a file by the protocol, unlike the rename in rclone's `Move`; WebDAV gets `Overwrite: F`; S3 gets `If-None-Match: *`. Every object store is also asked for the name once more before the last bytes are sent: only S3 knows the condition, not every S3 server does, and rclone's chunker does not send it with the object that gets the name. A connection of type compress is refused on top of one that uploads directly, because rclone deletes the object under the final name if the upload fails, also when it is somebody else's. For what is left see section 11.

**Verification.** No file is `done` before its content was proven, and `verified` says how:
- `hash:<type>` counts only if the server has computed the hash from what it has stored. That is a reviewed list in `internal/rcl/transfer/verify.go`: sftp, s3, google cloud storage, drive, dropbox, onedrive and box. Many others return what the client has sent: hasher keeps its own (*tested:* a server that corrupted uploads still passed), and large B2 and Azure files have it in their metadata. S3 does too for uploads in parts (`backend/s3/s3.go:4237`), so there the hash of the source is kept from rclone and only the ETag is left.
- `readback` is the answer everywhere else, and also if a hash does not match: the file is read back and compared by SHA-256 with what was read from the source.
- The source is compared with its listing before the copy, and with itself afterwards. If it has changed, the copy is discarded and the new version is copied. A change that leaves both size and time as they were cannot be seen; times on SFTP are full seconds.
- On the local disk, the file, its folder and new folders are flushed to the disk before the item is done. rclone never waits for the disk, so a power failure could otherwise leave an empty file that the queue calls done. What a server does with its disk is not in our hands.
- If the final name comes more than 10 seconds after the proof, or after a restart of the engine, the temporary file is read back once more before it. A server that has restarted meanwhile can have lost what it had not yet written. If the file is not what was proven any more, or gone, it is copied again, which costs an attempt.
- `size_only`, as a choice for a connection that shows as "copied, not verified", comes later (section 15, question 4).

**Discard** deletes the temporary file of an upload. A file under its final name it deletes only if the same process has uploaded it, if it still looks as it did then, and if it is known to be bad or its source is still there. The id of the upload in its metadata (`filebridgeitem`, on S3, Azure and others that keep such entries) is not enough, because many programs keep that entry when they change a file. So after a restart a complete file may stay; the next attempt compares it with the source and takes it for the copy if it is the same. If a copy stays that is known to be bad, the transfer has a warning. To recognise its own files, the engine needs what the server says about them, so the options with which rclone does not ask (`no_head`, `no_head_object`) are managed.

### When something fails

- **A connection has a gate.** `remote_unreachable` and `remote_timeout` close it without using up an attempt. One step then tries again after 5 seconds, doubling to 5 minutes, and everything goes on when it succeeds. The transfer is `waiting` with the reason. If a connection of an upload could not be opened, the error says which one, so a wrong password is not sent again. Other errors of an upload do not say it, and then the queue lists the root of both.
- **After a start of the engine**, one step goes first at each connection. The password can have become wrong meanwhile, and eight steps with a wrong one could lock an account.
- **Only the user can help** with sign-in errors, server keys and a locked store. The gate then stays closed until the user has acted, because trying again could lock an account. Files that are under way do not ask again either, so a wrong password is sent once and not once for each file. The store has one gate for all connections, because every question for its key can be a window that asks for a password (section 5). An answered question about a server key opens it at once, and so does a new password. When such a question expires, the server is asked once more, so that there is a new one to answer.
- **Everything else** costs the item an attempt. It is tried again after 5 and 30 seconds, and after the third failure it is `failed`, which does not stop the others. A transfer in which nothing else is left to do meanwhile is `waiting` with that error, and the error is `retryable`, because nobody has to do anything. Errors that would come again, such as a missing file, fail at once. If a step gets no answer or loses its connection twice, although the rest of the connection works, that costs an attempt too: the reason can be a single file, and the transfer would never end.
- **Known gap:** if an SFTP server goes away in the middle of a download, the error has the same mark as the end of a file. The copy is then taken for one whose source has changed, which is the reason that the user sees, and it can cost an attempt. The file is copied again all the same.
- **Slow folders.** A step for one thing has the time limit of an API call, 30 seconds without a sign of life, and a rename has 60. A folder that has to be listed for it gets two minutes more, because OpenSSH sends 50,000 names in 500 answers and rclone says nothing before the last one. FTP always gets them: rclone lists a folder there for every question about something in it. On SFTP nothing is listed for a move.
- `resume` and `retry` try a waiting transfer again at once.

### Moving, deleting and the trash

`operation` says what a transfer does: `copy` (the default), `move`, `delete`, or `restore`, which only its own routes make. The last three have one item for everything that the user has chosen. The server gives it its new place as a whole, a folder too, with one rename. They read no folders, need no marker, and use none of the four places for copies: up to eight such steps run beside them.

**The trash** is a folder beside the thing: `<folder>/.filebridge-trash/<operation>/<name>`, on this computer too. `<operation>` is the UTC time of the transfer and its id, such as `2026-12-23_140322_k3v9qx2m7abc`. So the path says by itself where the thing came from and when, also to another program and after our database is lost.
- *Why there:* a rename within one folder is possible wherever deleting is, with few exceptions, and nobody can see more than before. A trash at the root of the connection is often on another disk of the server (each data set of a NAS is one) or in a place where the user may not write, and it can show a file to people who could not open its folder. We cannot set permissions over SFTP or SMB. The price is a hidden folder in every folder where something was deleted.
- *Other names.* If the folder exists but nobody else may write into it, as in a folder that several accounts share, it is `.filebridge-trash-<operation>/<name>`. If the server refuses the dot, the names begin without it. On FTP they always do, because some servers do not show names with a dot.
- *The table `trash`* has a row for each thing, from before its rename until it is back. The rows stay when the transfer is removed from the list. If a folder with a trash in it is moved, deleted or brought back, the places of these rows change in the same transaction.
- A copy leaves out every trash that it finds in a folder. Whoever chooses the trash itself, or something in it, gets it copied.
- When the last thing of an operation is back, its empty folder is removed, and an empty trash folder too, where that is safe (see "Deleting for good").
- *Not yet:* the trash of the system on this computer (freedesktop.org, `NSFileManager`), and the trash of the service, such as that of Google Drive. *Rejected:* a copy beside the file with the time in its name, because web servers, `conf.d` folders and media libraries would use it.

**The chosen thing** is named by its path, and a transfer can wait for hours. So a client can send what it has shown of it: kind, size and time. The engine looks right before the rename, and if that is something else now, the item is `failed` with `changed` and nothing happens. The lists of servers show a link as what it leads to. If that has gone, perhaps a moment ago with the same transfer, the link goes along all the same.

**Order.** Copies that replace nothing can be done in any order; moves and deletes cannot. So `POST` answers 409 `in_use` if something that shall go away is the same as, above or below something that a transfer which has not ended reads, writes or takes away, and the other way round. The answer names that transfer. Names are compared without case here, which can refuse too much but never too little. A transfer that waits for a server for days therefore blocks a second wish for the same thing until it is cancelled. The same place through two connections is not noticed.

**Moving** needs sources and a target in one connection, a connection that can rename, and a target folder that exists. With `name`, the only source gets a new name; that is also how something is renamed. If the name is taken:
- `keep_both`, the default: `name (2).ext`, as for a copy;
- `skip`: it stays where it is;
- `fail`, the default with `name`: the item is `failed` with `exists`. Folders are never joined.

If source and new place are the same path, the item is `done` as soon as the thing was seen, on this computer also if one of the paths goes through a link. If they differ only in the case or the Unicode form of the last name, the thing itself does not count as somebody who has the name; where the server ignores case, it goes there in two steps, over a name `fb-<id>.partial`.

**The target folder** can be the empty one below a disk that is not mounted. For a copy the original stays; a move would hide the only one. So:
- the folder has to be there right before the rename, and no step ever makes it;
- on this computer the engine writes down where its disk is mounted when the request is accepted, and compares before and after each rename;
- a client can send `target_has`, the name of something that it has seen in the folder. If that is gone, the transfer waits with `path_not_found`, like a copy whose marker is gone, until it is back or the user has paused and resumed the transfer.
A thing that stays in its folder, and a way into the trash or back, need none of this: the thing itself proves the disk.

**Putting back.** Each thing goes to where it was. Its folder is made again if it is gone, but only after the thing was seen in the trash. If the name is taken, it is called `name (2).ext`. A row of the table `trash` is removed when its thing is back, not when somebody asks for it, so a restore that was cancelled can be asked for again. If nobody could say how a deletion has ended, and the thing is not in the trash, the server is asked first whether it is still at it; until then the restore waits. If the thing is still at its old place then, the row is removed too, with a warning.

**What is refused**, already in the answer to `POST` where that is possible: the root of a connection; a bucket or a share; something in a trash, for `delete`; a trash, or a folder in one, as a target; a new name that is no single name, or that of a trash or of a temporary file. A backslash and ／ count as a slash here, as in section 7. `name` is only for a move. On this computer also the home folder and every folder above it, the places of the engine (see "The places of the engine" above), every folder that contains one of them, by its real path, by the path in the settings, or by any other path at which its disk is mounted, and a folder in which a disk is mounted: the disk would go to the trash with it, and whoever empties that would delete what is on it. The check runs for both places of every rename, looks at links on the way to a place too, and remembers a place of the engine that was moved while it ran. A folder that contains such a place can still be a target: the home folder is one.

**Which connections.** Everything with real folders that can rename files and folders. Not yet: object stores, which would have to copy and delete each object, and `union`, `chunker`, `compress`, `cache` and `archive`, which rename one file in several steps and can lose it in between (*tested*). `combine` only within one of its parts: between two, rclone renames a file on the wrong server (*tested*). Files on a wrapper over the local disk, SFTP, SMB or FTP are refused too, because rclone's rename replaces files there; folders work. There, `POST` succeeds, and the items are `failed` with `cannot_move`. Over FTP a new name with a dot in front is refused if the server may hide such names, because nobody could see that it is taken. The engine never turns a refused rename into a copy by itself; a copy of a whole disk would be a surprise.

**One rename and its answer.** A step writes its row in `uploads`, with `step` as `move` or `trash`, before its first request, and removes it with the result.
- *Certainly nothing has happened* (the server has refused, which includes the HTTP status 501): the item is `failed`, or tried again if somebody has the file open. *Done:* the item is `done`, `verified` is `moved`.
- *Everything else is unclear:* a lost answer, a time limit, the HTTP statuses 207, 423, 429 and 5xx. The server can still be at it. So the row stays, and the next attempt looks at both places first: only the old one means again, only the new one means done, both mean waiting and looking again, and at the end `failed` with both places in the text. Neither of the two, after a rename was sent, counts as done with a warning: a relative link leads nowhere in the trash, and then most servers do not show it.
- *Something else has the old name by then:* it is left alone. The item is `failed` with `changed` if the thing would have to be in the trash and certainly is not. Otherwise nobody knows, because a program that waits for new files can have taken it away from its new place. The time of a folder counts for this where the server shows one.
- *Trying again* what has failed like that goes on with the same rename. Only if there is still something at both places, or something else at the old one, is it a new one. The same holds for a deletion if its thing is already being deleted for good, or if nobody knows where that place in the trash is itself.
- The next call for the same thing waits until the last one has ended, also if nobody waits for its answer any more, and that costs no attempt. A rename goes on after its caller has given up, over WebDAV for five minutes, and on FTP and SMB it replaces what has the name by then. Only if the thing is at its new place alone, the next call need not wait: the connection has died, and the answer with it. For the same reason, moves and copies of one connection that want the same name wait for each other, from the last look until the rename has ended.
- WebDAV servers and the online services can go on without their connection, or behind a gateway that has given up. So for five minutes after a request without an answer, the thing at its old place is no proof for somebody who has cancelled or paused, or who puts it back: the step waits. If a gateway has given up after more than 20 seconds, nobody sends the same again during that time either. After a lost connection it is sent again, because then the request itself may be lost.
- rclone would send a WebDAV `MOVE` again by itself; the engine lets it through once. Only the last step of a copy, whose original is still there, is sent up to three times, each time after a look.
- A step that has begun is finished after a pause or a cancellation, unless a look shows that the thing is still at its old place.

### Deleting for good

An erase deletes things for good that are in the list of the trash. A client names entries, or everything that matches a filter; it never sends a path. Nothing else can be deleted for good, also not from the page "Files". Nobody can undo an erase, so every doubt ends with a thing that stays.

**What is chosen.** `{ids}`, or `{all}` with the filters of the list and `seen` from its totals. With `all`:
- What the user has not seen counted stays: `seen` stands for exactly the entries that were counted and those inside of them, and never for one of another connection in between. If something would go that is not one of them, the answer is 409 `changed`, and the user sees the new numbers. If fewer are left by now, nobody has to ask again.
- What another transfer works with stays too, and what is `unclear`. The totals say how many these are (`left`).

An entry inside of a chosen folder goes with that folder, also if it does not match or was not chosen. The list and the totals say how many there are (`holds`). If one of them is on its way, the folder is. If the folder holds one that was not there when it was chosen, it stays, once, with `changed`; that the number is the same is not enough.

An entry can also only seem to be inside, because the list has shown a link as the folder that it leads to. So before anything of a thing is touched, the engine looks at every folder on the way to the entries inside of it. What is behind a link is in the trash of another folder: it stays there and in the list. Its row keeps the place of the link (`behind`), because after an interruption the link can be gone, and then no server says it once more. If one transfer deletes both, what is behind the link goes first: without the link, the engine would not find it any more.

**The transfer** has one item for each entry, and shows at most the first 100 of them in `sources`. One step takes all its things that are side by side in one folder of an operation: some servers delete them only together. Up to four such steps run at a time, beside the copies and the moves, and a transfer that would have none gets one more, up to eight in all. The first thing that is gone opens the gates of the connection, as the first bytes of an upload do.
- Before a step, a row in `uploads` says that somebody may be at work in this folder. To delete again what is half deleted is always right, so it is not there for that. But a server can go on after a cancellation or a crash, and deletes a thing also after it was put back (*tested* with WebDAV). So the row stays until the engine knows that the last request has ended, and until then everything else there is `in_use`. A cancelled transfer says that the server may still be deleting.
- Before a step, the rows of its folders in `trash` get the mark `erased`, and so do the rows of everything inside of them. The entry is `incomplete` from then on. It cannot be put back any more, because a part can be gone, and the rest need not be where it was; it can only be deleted. If certainly nothing has happened, the mark goes again: also after a pause, a cancellation or a lost connection, for everything that the step had not begun with.
- The result of a thing and the end of its row are one transaction. The rows of what was in a trash inside of it go as well, but only those whose place has exactly the spelling of the path: on a server that tells `Foo` from `foo`, these are two things.
- A pause and a cancellation send nothing more. What is gone by then has no entry any more.
- *Nothing is at the place.* That counts as gone only if the folder of the operation was seen afterwards. If this folder is not there either, its disk may not be mounted, or a folder above it has another name: the item is `failed` with `path_not_found`.
- *A part cannot be deleted,* because somebody else owns it, for example. The rest goes. The item is `failed` with the reason of the first of these paths, such as `remote_denied`, and their number, and nothing tries again by itself. A lost connection costs an attempt only if nothing was deleted since the last one.
- *Something else is at the place,* by the evidence below: `failed` with `changed`, once. A program can have gone on writing into a deleted file. So the row then takes what is there, the list shows it with the time at which it was found, and whoever chooses it again deletes it. `retry` of the transfer is no such choice: it leaves these things out, and is refused with `changed` if nothing else has failed, or if one of the others is not what was chosen any more, or has entries inside of it that were not there when it was last chosen. As long as another transfer works there, the answer is `in_use`. Somebody who deletes everything and has seen only the old one leaves it.
- *An entry is `unclear`* if a rename into the trash or out of it was given up without knowing its end, and so is everything that was in a trash inside of such a thing, and whatever can hold one of these, because nobody knows where the thing is, or whether all of it is there. The table `doubts` has both places of each such rename, and of each folder of an operation inside of the thing: its name is random, so wherever it is found, it is the right one, also if both places have other folders by then. A row stays until somebody finds out, or until no entry depends on it any more. Two things can find out: the next try of the same rename, and an erase of an entry that was chosen by its id. That one asks the server first, about the folders around a thing before the thing itself. If the thing is only at its old place, the item is `skipped` with that reason, and the row goes; what was in a trash inside of it gets its new place in the list. If something is at both places, or at neither of them, the item is `failed` with `changed`. But if both places are in the trash, each has an entry of its own, and nobody is in doubt about them.
- An entry whose last restore or erase has failed has the reason in `problem`. Only such an entry can be taken off the list without touching a file (`forget`); otherwise things would stay where no list has them.

**The evidence.** Before the first deletion, the engine makes sure that this is the thing which was put there:
1. The folder of the operation is directly in a trash, or is one, and has the time and the id of the transfer in the row. Another folder at the same path, on another disk or after the connection has got another user, does not have it.
2. None of the folders of the trash is a symbolic link. In a folder that several accounts share, another one could lead the engine somewhere else.
3. The kind is that of the row, and for a file the size and the time too. vsftpd does not say the time exactly, so there only the kind and the size count. A link on a server counts as the thing whatever the row says, because the list had shown it as what it leads to.
4. On this computer, the thing is no place of the engine and has none inside, at any path at which its disk is mounted (see "The places of the engine" above). The engine looks at everything in the thing right before. A folder of the user that nobody may read keeps the whole thing; one of somebody else does not, because the engine cannot delete anything in there either.

**How each kind of connection deletes** is in [erase.md](erase.md). In short:
- *This computer:* a walk that opens each folder from the one above it, without links, and compares the numbers of the mounts. If a disk is mounted anywhere inside, all of it stays.
- *SFTP:* each folder is moved into a folder of our own in the trash, and emptied there. A server refuses that move for a mounted disk, and nobody can exchange the folder for a link afterwards.
- *SMB:* no Samba says for certain what is a link, and some versions delete what it leads to. So the engine asks with renames that cannot happen, and deletes only what that has proven.
- *WebDAV:* only files, and only on Apache and Nextcloud. Folders stay, because nobody can see from outside whether a disk or a link is in them.
- *FTP:* only on vsftpd, ProFTPD and Pure-FTPd, which prove what they do. On others everything stays.
- *Everything else* is `cannot_erase`.

**Order.** An erase takes its things away, and works in the folder of their operation. So it is refused with `in_use`, and refuses others, by the rules of a delete, with one exception: a copy leaves out every trash, so the two are in the way of each other only if something that the copy has chosen is itself in a trash. What a transfer that has not ended has put into the trash stays until it has, and a delete that is tried again counts with the folder in the trash that it uses. No two rows of `trash` stay with the same place: nothing is there at the moment of a rename into the trash, so an older row with this place goes as soon as the rename is done or given up.

**Afterwards** the empty folder of the operation is removed, and an empty trash folder too, on this computer, over SFTP, and on the FTP servers that have just shown that they refuse it for a folder with something in it. Over SMB and WebDAV it stays: these servers can delete a folder together with what they do not show. While the engine removes these folders, no other operation makes its own in the same trash.

### The database

`state.db` comes from `modernc.org/sqlite`, which needs no cgo, in WAL mode with `synchronous=FULL`: what is written survives a power failure. Small changes that wait at the same time share one transaction, because each one has to wait for the disk. Its tables have a version. A file from a newer version keeps the engine from starting and is not changed. Every start checks the whole file. A damaged one is renamed to `state.db.damaged-<time>`, an empty one takes its place, and the engine warns until the user deletes the old file. The check compares the text of the tables too, with their comments, so a migration that is in the branch main never changes (`TestReleasedMigrationsStay`). Damage that is found later leaves the mark `state.db.is-damaged` for the next start. If the database cannot be written, for example on a full disk, all transfers wait with that reason. *Rejected:* bbolt. It is already in the module graph, but we would maintain the indexes by hand.

### Later in phase 1

- **Capabilities**, returned by `check`: `{hashes, move, copy, share_link, quota, case_insensitive, uploads_visible, slow_mtime, folders_are_virtual}`. They come from rclone's `Features`, except `uploads_visible`, which is true if *any* backend below the connection has `PartialUploads`. rclone's own flag is false for chunker and cache over sftp, and for a union of sftp and an object store, although a half-written file is visible there.
- **Deleting for good at the online services,** and folders over WebDAV if somebody vouches for the server.
- **Replacing** (`replace` and `update` for `on_conflict`): the old file goes to the trash right before the new one gets its name, and gets back if that fails. It comes after deleting for good because old versions fill a disk. A file keeps its permissions where that is possible, and the time without a file of that name is as short as the server allows.
- **Moving between two connections:** a copy, and then the original goes to the trash, a chosen folder as a whole and only if everything in it was copied and nothing has changed since. One more look afterwards finds two connections that lead to the same place. No folder list of FTP is complete, so from FTP a folder can only be copied.
- **Object stores:** moving and deleting as a server-side copy, a check, and a delete of each object, never onto a place in the trash that is taken.
- **Read-only and append-only** are properties of a connection, enforced in one place, `internal/rcl/safety`, and they apply to every wrapper above it.
- Previews, schedules and folder sync are further planners on the same tables.

## 9. Items and state for the platform shells (phase 3 contract)

rclone's VFS cannot serve this layer. Its inode numbers are a process counter (`vfs/vfs.go:515`), and its change notifications start at "now" and carry only a path.

- **Volume:** a connection, a root and a mode (`online`, `smart`, `integrated`). One volume maps to one File Provider domain, one mount or one Cloud Files root.
- **Item id:** `<generation>.<n>`. `n` is a never reused row number; the generation is random per volume and changes if the database is lost. An id from another generation gives its own code, `generation_changed`. A shell must never turn that into "no such item", which would delete local copies. The macOS extension returns a transient error and calls [reimportItems](https://developer.apple.com/documentation/fileprovider/nsfileprovidermanager/reimportitems(below:completionhandler:)), which Apple provides for lost identifiers.
- **Matching a new listing to known rows:** (name, backend id), then (name, kind), then the backend id anywhere in the volume, which is a move. Backend ids are only hints; on B2 they change with every upload. Renames are never guessed from size and time.
- **Deletions** need a complete listing (section 7), and large ones need the user. An unmounted disk on the server lists as an empty folder every time, at the root or below it, so asking again proves nothing. If one poll would remove more than a quarter of the volume, or everything in a folder that held 10 or more items, the engine pauses the volume, keeps all local copies and asks. The two limits are settings.
- **Anchor:** `<generation>:<seq>`. Every changed row gets its own `seq`, never one shared by a batch, or a page boundary would lose changes. An anchor that is too old gives `anchor_expired`.
- **Versions:** separate content and metadata tokens. Apple limits the content version to 128 bytes ([contentVersion](https://developer.apple.com/documentation/fileprovider/nsfileprovideritemversion/contentversion)). A content token is built from what a listing already carries: size, plus a hash, a version id, a modification time, or the server's own time. rclone's fast fingerprint is not enough: on plain WebDAV it is only the size (*tested*; `fs/fingerprint.go`), and on S3 it can cost an extra request per file (`backend/s3/s3.go:4133`), so there we use the listing's server time (`UseServerModTime`) and never call `Hash()`. Server times come from a reviewed list, because several backends return the current time when they have none. A token made only of the size cannot show an edit of the same size: the API marks it `weak`, the connection shows the limitation, and before replacing such a file the engine compares its content with the base copy, or keeps both versions.
- **Change detection:** folders that were listed before are listed again at start and polled afterwards. `ChangeNotify` only makes a poll happen earlier.
- **Writes** carry `If-Match` with the base version and an `Idempotency-Key`. On a mismatch both versions are kept. Success is reported only after verification. Content is streamed through the API; file paths are never exchanged with a sandboxed extension.

## 10. Platform notes

**macOS**
- The engine runs as a launchd agent registered with `SMAppService` (macOS 13 or later, [docs](https://developer.apple.com/documentation/servicemanagement/smappservice)), not as a child of the menu bar app, because the system can start the extension while the app is closed.
- Agents need the user's Local Network permission, which is tied to the code signature. A process that exits right after a failed connection may never trigger the prompt ([TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy)). The engine must stay alive and retry.
- The Swift app puts the API address into the app group container, and the extension's token and proof key into a shared keychain access group ([docs](https://developer.apple.com/documentation/security/sharing-access-to-keychain-items-among-a-collection-of-apps)), not into a file. The engine needs neither.
- The extension needs the sandbox entitlement `com.apple.security.network.client`, also for a server on the same machine ([docs](https://developer.apple.com/documentation/bundleresources/entitlements/com.apple.security.network.client)). From macOS 14, connections to IP addresses need an App Transport Security exception for `127.0.0.1` ([docs](https://developer.apple.com/documentation/bundleresources/information-property-list/nsapptransportsecurity/nsallowslocalnetworking)).
- Mounts use local NFS. rclone's NFS server has no login (`cmd/serve/nfs/nfs.go`), and `nfsmount` keeps one global unmount callback for all mounts (`cmd/nfsmount/nfsmount.go:129`), so phase 2 needs its own small driver.

**Linux.** A systemd user unit with `Restart=on-failure` and `RestartPreventExitStatus=3`. It must not use `PrivateMounts=`, `ProtectSystem=` or similar options, because mounts made inside such a unit are invisible to the rest of the system (`man systemd.exec`). Mounts left over from a crash are removed at start, using paths recorded in the database.

**Windows.** A normal process started at logon, not a service, because drive letters and Explorer integration belong to the user's session. Whether Go can call the Cloud Files API without cgo is unverified and is the first task of phase 6. Until then Windows only has to compile.

## 11. Threat model

| Threat | Defence |
|---|---|
| Another local user | loopback plus token, 0600 files, identity proof, a check who can change the runtime file, no secrets on command lines |
| A web page in the user's browser | token in a header, Host and Origin checks, no CORS; the web screens cannot be put into a frame |
| Somebody who sees a sign-in code | it lives for 15 seconds and works once; a second use ends the session and warns the user |
| A fake or changed server | host key approval; certificates always checked; unencrypted connections only after explicit acceptance |
| A hostile server | names that leave the folder are left out, and the listing is then not complete (section 7, "Unusable names"); links and metadata are off by default; remote files are never rendered by the web screens; the CLI escapes control characters and text direction marks in names, labels and messages |
| A copied config folder | sealed file, key kept elsewhere |
| A stolen web session | ends when its code is used a second time and after an hour without a request; it cannot make tickets, and copying refuses the files of the engine. Until then it is worth as much as a login, see below |
| An imported config | exec, managed, weakens and denied options are checked on every open |
| Secrets in logs | our log handler replaces rclone's and removes every known secret of 4 or more characters, in plain, obscured, quoted, JSON, HTML and URL-encoded form; also the parts that are sent by themselves (OAuth tokens, values of custom headers, signatures and keys in Azure addresses) and names with passwords in the base64 form of HTTP |

Accepted risks:
- Programs running as the same user, and root, can use the engine, as with ssh-agent, and can ask an open vault for the key of the store.
- A web session can read and write as much as the user: it can copy every file of the user to a server of its own, except those of the engine, and it can put a new file where the system starts programs from, such as `~/.config/autostart`. It can also move files, put them into the trash, except the home folder, the places of the engine and what contains them, and delete for good what is in the trash. So it can destroy what the user could destroy, on every server with a saved connection. Copying never replaces a file, but a new one is enough for the rest. So whoever has the token of a session, for example from the profile folder of the browser, has as much as the login of the user, and the rule about codes that are used twice limits only the time. Limiting sessions to chosen folders would be the way out.
- About 200 Go modules share memory with the secrets. Full provider coverage requires them; quick upgrades and `govulncheck` in CI are the answer.
- With a key file, anyone who can read that file and the config folder can read all secrets. Restoring an old copy of the sealed file is not detected.
- On targets other than the local disk, SFTP, WebDAV and S3, a file that somebody else writes under the same name in the moment between our last check and the rename is replaced: rclone offers no rename there that fails when the target exists. That concerns FTP, SMB, Azure Files, pCloud and wrappers such as crypt. In object stores other than S3, the moment lasts as long as the last bytes are on their way. The few other targets that cannot rename are only checked before the upload.
- The same moment exists on SFTP servers that break the protocol and replace a file with a plain rename, and on local file systems that lack the system call, such as NFS.
- If the disk of a server goes away between the first look at the target folder and the marker, nobody notices it, and the files go to the disk below the mount point. The marker is written only after all source folders have been read, so for a server this can last as long as the reading, and names that are on the disk below can then decide what is skipped. The same is so for a transfer whose first look comes when the disk is already gone, also on this computer. On this computer, a folder that is mounted on another one of the same disk is not told apart.
- An edit of a source file during the copy that leaves both its size and its time as they were is not seen.
- After a crash, a complete copy that was not proven yet can stay in an object store under its final name, without a warning if the transfer is cancelled then. If the source has changed meanwhile, the new version gets another name beside it.
- `state.db` is the only list of what is half-copied and of what is in the trash. If it is deleted, or damaged and moved aside, unfinished copies stay at the targets; they are called `fb-<id>.partial`.
- Whoever puts back an old copy of `state.db` also gets back the transfers that were waiting then. An erase that was cancelled later goes on.
- The trash folders of another engine, or of a second connection to the same server, go with the folder in which they are. Whoever deletes such a folder and then empties the trash also deletes what the other list still shows.
- If the disk of a target folder on a server is not mounted when a move looks at it, and no client has said what was in the folder, the thing goes to the disk below the mount point and is hidden when the disk is back. For a move, unlike a copy, that is the only one.
- A thing that somebody replaces in the moment between our look and the rename goes to its new place, or to the trash, in place of the one that was meant. Over FTP and SMB, a thing that gets the new name in that moment is replaced. The engine's own moves and copies wait for each other, but not those through a second connection or another path to the same folder.
- Whoever can read a file on a server can still read it in the trash beside it. That includes a web server that shows the folder. In a folder that several accounts share, another one can make the trash folder before we do, on a server other than SFTP also as a link, and then decides where the things go; the list still puts them back.
- On a server nobody tells us that a folder has two paths, because one of them goes through a link. A file that is moved to where it already is gets the name `name (2)` there.
- What was deleted through a link is in the list of the trash with the path through that link, on this computer too. If somebody then deletes the link, or gives the folder that it leads to another name, the engine cannot put these things back. They stay in the trash of that folder.
- If nobody finds out how the move of a folder has ended, the list of the trash keeps the old places of what is in the trash of that folder. Trying the move again corrects that. After a cancellation nobody can, and only a warning is left.
- If the answer to the move of a folder is lost, and somebody makes a new folder with its old name before the next look, a server that shows no times for folders gets the new one moved as well.
- A WebDAV server that goes on for more than five minutes after its connection was lost can still move a thing to the trash after a cancellation, and then no list has it.
- A folder that is deleted keeps its identity. A program that has it open, or a container in which it is mounted, goes on writing into the trash, and an erase deletes that as well. The engine cannot see it.
- Between the last look and the deletion, another account that may write into a deleted folder can exchange a folder for a link. On this computer that is noticed; over SFTP the moment is one request long, and concerns only the folder of the operation itself. Over FTP it concerns only that folder and the trash around it too, but the moment can be as long as the deletion of 100 chosen things, or of a tenth of very many. Some servers say yes to a change of permissions and do nothing, and the permissions do not show the users of an access list: there, such an account can still do it.
- Over SFTP, a folder without rights for its owner gets the mode 0700 before it is moved. If it was exchanged for a link in that moment, or is a mounted folder, what the link or the mount leads to has this mode then. The reason of the item says so. Over FTP, the same can happen to a folder that a link leads to which somebody puts in the place of the folder of the operation in just that moment.
- A disk or a server that is an exact copy of another one has the same names in its trash. If it stands at the place of the original, the things in the copy are deleted, and the list forgets those of the original.
- Over SMB, another account that may write into a deleted folder, and can make links on the disk of the server, can exchange a folder for a link between the last look and the deletion. The moment lasts as long as the files of this folder take. A read-only file in a deleted folder can be exchanged for a link too, in the time of one request, and then the file that the link leads to loses its content. On Samba 4.20 and 4.21 the moment lasts as long as the whole erase, and there the same is true for every file.
- If another program takes a thing away right before the engine deletes it over SMB, and something beside it has a name that differs only in the case, Samba deletes that instead. For a read-only file the engine notices it, and the other one stays, but its name can then have the spelling of the chosen one. A file that gets the name of a chosen one between the last look and the deletion, about one request, is deleted in its place.
- What a link on an SMB server is follows from how Samba and its system answer two renames. A server that gives the same answers and still follows links in another way would be taken for Samba. No such server is known.
- If an SMB server has refused to close a file, the library asks again by itself at a moment that nobody knows. Two such requests in the same few milliseconds in which another program opens a folder can make a link that leads out of it look like a part of it, and Samba 4.20 and 4.21 then delete the file that it leads to.
- If a folder on XFS stays as a whole over SMB, because a disk is mounted in it, the links in it can be called `fb-<operation>-…` afterwards on a share with wide links, and nobody knows their old names. The engine says that a part of the folder can be gone.
- If the network goes away while files are deleted over SMB, the server can still delete up to 16 of them later, when it notices that. For five minutes the engine says so about chosen files, and not about those inside of a chosen folder.
- If somebody has changed Samba 4.20 or 4.21 so that it shows its times as 4.23 does, the engine does not notice that a trash folder was exchanged for a link to another one with the same operation. What is in it is proven as always.
- A link that leads nowhere cannot be deleted over SMB, and neither can a folder with one in it. An entry like that stays in the list with its reason until the user takes it off.
- A single file that is mounted by itself is noticed only when it shall be deleted. It stays, but the rest of the thing is gone by then.
- A share with `vfs_recycle` keeps what is deleted for good in a bin of its own, and there also an empty file of the engine, `fb-<operation>-…`, for each folder.
- What a WebDAV server is, only the server itself says. One that calls itself Apache or Nextcloud and follows links deletes the file that a chosen link leads to. The same is so if the disk of the server is itself a share of Samba: that one follows links, and the server does not see it.
- If the engine ends while a WebDAV server has not answered a deletion, the next engine does not know of it. If the server then does not say what it is, or refuses the file, the user hears at once that the file stays, and the server can still delete it. The same is so for a server that goes on for more than five minutes after its answer was lost.
- A link to a file that leads nowhere from the trash, as many relative links do, is not shown by every Nextcloud. The list says that it is gone, but it stays in the folder of the operation. It has no content.
- A server can keep older versions or copies of its own. Nobody sees that from outside.
- Between the question whose a file is and its deletion, another account that may write into the folder can exchange the file for something else. The moment is one request long. The folders of the trash themselves are looked at only after up to 500 files.
- On an FTP server other than vsftpd, ProFTPD and Pure-FTPd, nothing in the trash can be deleted for good. The same is true if the server lets nobody make a folder, for example because the disk or the quota is full: the proof needs one.
- If another account has put a link in the place of the folder of an operation, and the server hides that (ProFTPD with `ShowSymlinks off`, Pure-FTPd with `-b` and a virtual chroot), an empty folder is made behind the link and removed again. The same is so for a link with the name `fb-empty.partial` in that folder, and an empty folder that already has this name behind it is removed too. Nothing else happens there.
- Over FTP, a chosen file is compared with a list that can be 100 deletions old, or a tenth of more than 1,000. A file that gets its name in that time is deleted in its place. Whoever may write in the trash folder can also put a link in the place of the folder of the operation in that time, and then a file with the same name behind the link is lost. For folders, the server proves right before each one that this has not happened.
- If an FTP server lets nobody change permissions, as vsftpd for anonymous users, and others may write in the folders of the trash or around them, folders with something in them cannot be deleted for good there. The engine believes the permissions that the server shows.
- ProFTPD with `ShowSymlinks off` never shows a link that leads nowhere. Such a link in the trash stays. A folder that has one stays in part, and so does a folder with links from one folder in it to another, as in `node_modules/.bin`: while it is being deleted, these come to lead nowhere. The reason names the place.
- If the connection to an FTP or SFTP server is lost during an erase, the server can still carry out up to 32 requests that it already has. Each names one place in the trash, so nothing else can be hit, but a thing that somebody puts back in that moment can be gone.
- Over FTP, a disk that is mounted deep inside of a deleted folder is noticed only when the engine gets there. What is on it stays, but what was beside it is gone.
- If an account may make folders and not delete them, or the connection is lost at the wrong moment, the empty `fb-empty.partial` or the empty trash folder itself can stay.
- With the option `concurrency` at 1, everything else on that FTP server waits as long as an erase lasts.
- Copies do not keep permission bits, so a private file of the local disk becomes readable as the umask allows.
- If the engine crashes during an S3 upload in parts, the parts stay on the server, invisible, and can cost money. rclone's clean-up would also delete unfinished uploads of other programs, so it is not used.
- Logs and `state.db` contain host and file names. On macOS, other local users can reach a mounted volume through NFS until phase 2 finds a better way.

The engine sends no telemetry and no crash reports, and never updates itself.

## 12. Testing

1. **Unit tests** with rclone's `memory` and `local` backends and a fake backend for which a test chooses the listing, the errors, the features and the precision of times. The queue has its own fake of `queue.Files`, with which it is stopped at every single point, and a model that makes random requests, errors and crashes (`FILEBRIDGE_MODEL_RUNS` sets how many).
2. **In-process servers on 127.0.0.1**, on Linux and macOS, and on Windows from phase 6. The SSH server is built from `golang.org/x/crypto/ssh` and `github.com/pkg/sftp`, can freeze, change its key or do something else with the files, and counts login attempts, which is how "no password was sent" is proven. WebDAV, FTP and S3 servers exist for `internal/rcl/transfer`; the S3 server is the pinned rclone program itself.
3. **Web screens.** `npm run check` in `ui/` has the unit tests, with a fake engine in the browser that is as strict as this document, and compares the TypeScript types with `internal/wire`. The other tests use a real Chromium. `npm run e2e` copies with the fake engine. Five tests in `internal/acceptance` use the built program and an SFTP server, and run only with `FILEBRIDGE_BROWSER=1`, as in CI:
   - `TestWebScreensInBrowser` goes from `filebridge ui` through the sign-in, a new server, its key, an incomplete listing, a copy, a changed key and a copy that waits for the answer about it.
   - `TestCopyInBrowser` copies files and folders in both directions between the home folder and a slow server. It loads the page again in the middle, pauses, resumes and cancels, sees a skipped and a failed file and tries the latter again, answers a question about a changed key inside of a transfer, and restarts the engine in the middle. In the end it compares every file on both sides.
   - `TestMovesInBrowser` renames, moves, makes a folder, deletes, and puts back with one key and from the page of the trash, on this computer and at the server.
   - `TestTrashInBrowser` deletes one entry for good, empties the trash of the server while something else gets into it, and then the whole trash.
   - `TestManyTabsInBrowser` opens seven tabs during a copy, pauses it in the first one and resumes it in the last.
4. **Real servers on Linux.** The `sftp-server` of OpenSSH, Samba, Apache, vsftpd and ProFTPD run without root in the tests of `internal/rcl/transfer`, where they are installed, and CI fails if one of them was skipped. Pure-FTPd of the packages needs root, so CI knows its habits only from the FTP server of the tests; `realFTP` runs one that was built with `--with-nonroot`. Later in phase 1, in Docker: OpenSSH without a shell, Nextcloud and an S3 server. The MinIO repository named in the plan is archived, so a replacement must be chosen.
5. **Chaos tests** with the real program (section 13, "Copying"). Afterwards every `done` file matches its hash, nothing older is lost and no temporary file remains. Some need a disk or a vault of their own and are skipped where the system does not allow that; CI makes sure that they run on Linux.
6. **Isolation:** tests use temporary folders only. `internal/acceptance` also fails if the engine leaves anything in the user's home folder, the folder for temporary files or its current folder. Tests never touch `~/.ssh`, the desktop keyring, `~/.config/rclone` or any host but loopback. Those of the Secret Service run on a private D-Bus, with a fake service and with GNOME Keyring. The test of the macOS keychain uses the real one, under a name of its own, and runs only if `FILEBRIDGE_TEST_KEYCHAIN=1` is set, as in CI.
7. **What stays:** tests that reach their time limit or panic clean nothing up. On Linux, the system ends their engines with them (`testssh.EndWithTests`). And if it allows that without root, `scripts/test.sh` runs each part with its own network, list of processes and disk in memory (`scripts/alone.sh`), so that all of its programs and temporary files are gone with it. Not in the CI, where each part has a computer of its own, and not on macOS.

## 13. First skeleton and copying

**Status:** everything below is built except the File Provider trial. CI runs the tests on Linux and macOS and only builds for Windows. The tests of copying have not run on macOS yet.

**File Provider trial, started first on a Mac.** A sandboxed Swift extension lists a folder from a very small Go server in its own launchd process, over loopback TCP. It needs nothing below. If it fails, only the listener changes (section 7), so the other items need not wait for it.

1. **`internal/rcenv`** as in section 4.
2. **`internal/engine`:** directories, locks (`github.com/gofrs/flock`), start and stop order, `engine.json`, core dumps off on Unix. Signals reach it as the end of a context, from `cmd/filebridge`.
3. **`internal/store` and `internal/vault`:** the sealed file with atomic writes and the copy, and the key sources `file`, `secret-service` and `keychain`. Payload: connections and trusted SSH keys.
4. **`internal/policy`:** the class table, the reviewed lists and their CI test.
5. **`internal/rcl`:** `backend/all`, global settings, strict shared transport, config adapter with drafts, guard, `Do`, the table of open backends, the listing rules of section 7, SSH key probe.
6. **`internal/rcl/catalog`:** the form schema for every visible backend.
7. **`internal/connection`:** create, list, get, delete, check, challenges. Options of class `reference` answer `option_denied`; wrappers are tested inside `internal/rcl`.
8. **`internal/api` and `internal/client`:** all checks and routes of section 7. Built-in `local` has root `/` and names the home folder; on Windows it is left out for now.
9. **`internal/redact`** for logs and API errors.
10. **CI** (GitHub Actions, pinned by commit): the web screens are built first and go into every program; their tests, also in a real browser with the fake and with the real engine; `go vet` and the tests of `scripts/test.sh` on Linux and macOS, which include the licence list and the import rule, in parts that run at the same time, with the race detector except for the parts that use SQLite most on macOS; `CGO_ENABLED=0` builds for linux/amd64, linux/arm64, darwin/arm64, darwin/amd64 and windows/amd64; `govulncheck`. The rules of the main branch ask for a pull request whose job `all checks` has succeeded.
11. **CLI**, built with `github.com/spf13/cobra`. `--json` prints the API answer unchanged. An error is printed as its JSON body too, built again from the fields this client knows, and as text on standard error; other output escapes control characters. Secrets are read from the terminal or standard input, never from arguments; `-o` refuses secret options and addresses with a password. An incomplete listing prints its warnings and exits with 1; `connections check` prints them and succeeds, because FTP servers and web pages never give a complete list.

```
filebridge init --key-file PATH          create a store with its key in a file; a desktop does not need this
filebridge engine run [--debug] | stop   also: filebridge status
filebridge ui                            open the web screens and sign the browser in
filebridge providers [TYPE]
filebridge connections [list] | check ID | rm ID [--force]
filebridge connections add TYPE --label NAME [--root PATH] [-o name=value]... [--secret NAME]...
filebridge connections change ID [-o user=NAME] [--secret NAME]...
filebridge ls ID[:PATH]                  shows a challenge and asks before trusting a server
filebridge trust CHALLENGE [--replace]   the same for scripts
filebridge cp SOURCE... TARGET           copies into the folder TARGET; [--skip-existing] [--detach]
filebridge mv SOURCE... TARGET           moves into the folder TARGET, within one connection; [--skip-existing] [--detach]
filebridge rename PATH NAME              gives a file or a folder another name; [--detach]
filebridge rm PATH...                    puts things into the trash beside them; [--detach]
filebridge mkdir PATH... [-p]            makes folders
filebridge trash [CONNECTION]            what is in the trash; also: restore ID... [--detach]
filebridge transfers [ID]                also: pause ID | resume ID | cancel ID | retry ID | restore ID [--detach] | rm ID | clear
```

A place in `cp`, `mv`, `rename`, `rm` and `mkdir` is `ID:PATH` or a path on this computer. With a `/` after the name of a symbolic link, what it leads to is copied. `mv`, `rename` and `rm` refuse that form, and `.` and `..`, so that they never touch something that nobody has named. `cp` follows the transfer to its end by asking for its state, prints what was not copied and why, and exits with 1 if anything was not copied, also if it was skipped. Ctrl+C pauses the transfer and says how to go on. A question about a server key is asked at the terminal, and the transfer goes on after the answer.

`connections check` shows challenges too. At a terminal a new key needs the answer `yes`, a changed one the word `replace`.

**Not built yet:** file content through the API, replacing, moving between connections and in object stores, deleting for good, editing connections beyond the sign-in, wrapper connections through the API, capabilities, accepting unencrypted servers, sign-in flows of providers, mounts and imports.

### Acceptance criteria (automated tests unless stated otherwise)

`internal/acceptance` checks them with the built program, in tests named after the criterion. Some parts are tested in `internal/rcl`, most of them because the API cannot reach them yet: the cache connection of 1, the wrappers and inline remotes of 9, changing a connection in 13, crypt, FTP and S3 in 14 and `fs.Fatalf` in 17 (the built program is shown to survive a panic of a backend instead). The CI builds and `internal/licences` cover the rest of 2.

1. The built binary, started with `RCLONE_TRANSFERS`, `RCLONE_NO_CHECK_CERTIFICATE`, `RCLONE_SFTP_HOST` and `RCLONE_CONFIG_X_TYPE` set and an empty `HOME`, ignores all four and creates no `rclone` folder. Opening a cache connection writes nothing outside `FILEBRIDGE_HOME`.
2. All CI builds pass, only `internal/rcl/...` imports `github.com/rclone/...`, and a module with an unreviewed licence fails CI.
3. A second engine on the same home exits with code 3. SIGTERM exits with 0 and removes `engine.json`.
4. Connections and approved server keys survive a stop and a SIGKILL, also in the middle of saves, and nothing that was confirmed is lost. No plain or obscured secret, host name or label appears in any file under the home folder, except for the names of files and servers in the list of transfers (section 11). On a Linux desktop the engine creates the store by itself, also if the vault comes up after the engine, and opens it after a restart without a question.
5. The key of another store gives `wrong_key`. A changed byte (except in the name of the key, section 5), a truncated file and a newer version give `damaged`. A missing key file, one that others can read or that holds no key, and a vault that is locked or missing give `locked`. The engine starts in each case, `local` works, and the file stays byte for byte unchanged. Doing what the message says helps without a restart. After a delete, the copy no longer holds that connection's secrets.
6. A failed save (a read-only folder, a full disk) returns `store_save_failed`. A new connection does not exist afterwards, a deleted one still does, and an approved server is not trusted, also after a restart.
7. Every visible backend converts to a schema in which each field has a known kind.
8. Creating is refused for an unknown type, an unknown option, a badly formatted value, a missing required option, any reference, exec, weakens, managed, `global.*` or `override.*` option, and an unencrypted connection (FTP without TLS, `http://`, also as a second scheme in an address or inside a Google key) to anything but loopback. `drive` answers `setup_required` and leaves nothing behind.
9. The guard refuses an unknown SSH server with the right fingerprint and zero login attempts, directly and through all nine wrappers and an inline remote. It also refuses `override.no_check_certificate` through an alias over an inline remote, and an s3 credentials file with `credential_process`, whose program must not run.
10. After approval, listing works, also when the server offers a second key type. After the server key changes, both a new opening and a listing on an open, idle connection give a challenge with the old fingerprint and zero login attempts (a request that meets the connection in the moment it breaks may get `remote_unreachable`, which is retryable); `accept` is refused and `replace` works. Ten requests in a row cause one probe.
11. Listing an SFTP server that keeps its files in memory (`sftp.InMemHandler`, because macOS file systems merge or refuse such names) returns Turkish names, NFC and NFD forms of one name as two entries, and a name containing `,` and `:`. A name that is not valid UTF-8 carries `path_b64`.
12. A closed port gives `remote_unreachable` within 20 seconds for sftp, ftp, webdav, http, smb and s3; Azure's library keeps retrying and gives `remote_timeout`. A server that accepts and stays silent gives `remote_timeout` or `remote_unreachable` within 35 seconds. If only its first connection is silent, the next request succeeds.
13. With one SFTP server frozen, changing or deleting its connection does not delay a listing on another connection by more than a second.
14. A missing folder gives `path_not_found` on backends with real folders whose listings can be complete. A local link whose target is gone gives `remote_error`, also for a path below it. Entries that a WebDAV server refuses to describe make the listing incomplete, or `remote_denied` if there are no others. An unreadable local folder gives `remote_denied`, and a folder below it does not give `path_not_found`. A crypt remote with a wrong password, a backend that fails while listing and a missing root give an error, never an empty folder. `sub/` and `sub//deep` give `bad_request`.
15. A missing or wrong token, a token in the URL, a foreign `Host` and a foreign `Origin` are refused. The hello proof fails for a different port.
16. No API answer and no log line at debug level contains a stored password, also when it is part of a URL or the server's error text repeats it; the same holds for the value of a custom header, the signature in an Azure address and the base64 form of a login. A file name with terminal control codes is printed escaped.
17. A fatal error inside an rclone call returns an API error, and the engine stays up.
18. *Manual, on a Mac, closes plan phase 0:* the trial extension lists a folder with `GET /v1/connections/{id}/files` from the real engine, using the address and credentials its app hands over. Paths may serve as item ids. Record the result in `WORKLOG.md`.

### Moving, deleting and the trash (automated, `internal/acceptance`)

With the built program and a key file. 10 runs in a real browser.

1. Files, folders with content, links and names of every kind (as in 14 below) are renamed, moved to another folder, deleted and put back, on this computer and over SFTP, and arrive with the same content, size and time. Nothing else changes.
2. The engine is killed at random moments of moves, deletes and restores (`FILEBRIDGE_ACCEPTANCE_KILLS` sets how often). When it runs again, each thing is at exactly one place, and the engine can name it.
3. The answer to a rename is lost, or comes after the time limit. The engine finds out what has happened and reports it.
4. A link in a chosen folder, and a chosen link, are moved as links. What they lead to stays as it is.
5. A deleted thing can be put back after its transfer was removed from the list, after a restore was cancelled, and after the folder above it was renamed or deleted.
6. A name that is taken is never replaced: `mv` gives another name, `rename` is refused.
7. If something else has the name by the time the transfer begins, it stays, with `changed`.
8. A second transfer for something that is being taken away is refused with `in_use` and the id of the first one, in both orders.
9. The home folder, the root of a connection, the places of the engine, a folder that contains one of them and a folder with a mounted disk in it are refused, through a link and through a second connection too.
10. The web screens rename, move, delete, undo and make folders, and show a page of the trash.
11. A move to a folder whose disk is not mounted waits, on this computer always and on a server if the client has said what was in the folder.

### Deleting for good (automated, `internal/acceptance`)

With the built program and a key file, on this computer and over SFTP. 8 runs in a real browser.

1. Files, folders with content, links and names of every kind are deleted for good from the trash, one by one, several at a time and all at once. Nothing else changes, and the empty folders of the trash are gone.
2. A link, chosen or inside of a folder, absolute or relative, to a file, a folder, nothing or a folder above it, is deleted as a link. What it leads to stays as it is, also if a folder of the trash itself was exchanged for a link.
3. A folder with a mounted disk in it stays completely, with `in_use`, on this computer also if the disk is a folder of the same one. What is on the disk stays.
4. The engine is killed, paused and cancelled at random moments of an erase of a large folder. When it goes on, everything that was chosen is gone in the end. After a cancellation the rest is in the list: what the erase had not begun with can be put back, and everything can be deleted for good.
5. A part that cannot be deleted stays, the rest goes, and the reason names it. The next try goes on.
6. With "all", nothing goes that the user has not seen counted, nothing that another transfer works with, and nothing of another connection than the chosen one.
7. An entry whose place is missing stays in the list until the user has it taken off. An entry without a problem cannot be taken off.
8. The web screens delete one entry and empty the trash, after a question with the right numbers (section 12, `TestTrashInBrowser`).
9. A copy to the same folders goes on while the trash there is emptied. A move of these folders, a restore of the same things and a copy out of the trash are refused with `in_use`, in both orders.
10. Something that has got into the place of a deleted thing meanwhile stays.

### Copying (automated, `internal/acceptance`)

All with the built program and a key file. 12 runs in a real browser.

1. A tree arrives as it was, compared by hash, size and time: 2,000 small files, one of 300 MB, empty files and folders, Turkish names, NFC and NFD forms of one name, names that differ only in case, and names with line breaks, quotes or spaces at the end. From the disk to a server, from a server to the disk and between two servers, at the same time.
2. The engine is killed ten times at random moments (`FILEBRIDGE_ACCEPTANCE_KILLS` sets more). Each time the next one finishes the copy, with every file once and nothing else at the target.
3. A frozen server holds up neither other transfers nor `pause`. After a cut connection during an upload the transfer waits, and goes on by itself without a lost attempt. A changed server key stops it with a question and zero login attempts, and it goes on after `replace`.
4. A corrupted upload is made again. One that stays corrupted is `failed`, and nothing of it is left at the target.
5. If the source changes during the copy, the copy has the new version, never a mix.
6. On a full target, a server or a real disk, what fits arrives, the rest fails with that reason and leaves nothing behind, and `retry` copies it when there is room.
7. A cancelled transfer leaves only whole files, also if the server is frozen or the engine is killed at that moment.
8. A file of somebody else that appears at the target during the copy, or right before the rename, keeps its content. The copy gets another name, or is skipped.
9. Links, pipes and links that lead back are named as skipped, and `cp` exits with 1.
10. A password that a server repeats in its error text does not get into `state.db`, and neither does more than 2000 bytes of such a text.
11. After a restart with a vault that waits for the password of the user (GNOME Keyring), a copy to a server waits, without a lost attempt and without a login attempt, while one on this computer goes on. When the vault opens, the copy goes on without a request of a client.
12. The web screens copy in both directions and keep up with what happens meanwhile (section 12, `TestCopyInBrowser`).
13. If the disk of a target on this computer is unmounted during a copy, the transfer waits, and nothing stays on the disk below, also if the target is the mount point itself.
14. Every name that a disk can have arrives as it was, also with characters that rclone writes in another way (section 7, "How names are written").
15. A path that is wrong for every server is refused with its field, and leaves no transfer in the list.
16. A web session cannot copy the runtime file, the store, the key file or `state.db` to a server, one by one, through a link, through another connection or with the folder above them, and it cannot put anything into the folders of the engine.
17. A transfer whose password has become wrong waits without more sign-ins, and goes on by itself when the new one was entered.

A disk that goes away on a server is tested in `internal/queue`, with a real SFTP server (`TestDiskOfRealServer`). Not covered: real Nextcloud, vsftpd, Samba and cloud services, a power failure, and Windows.

## 14. Decisions deferred to later phases

- **Phase 1:** more error texts that mean "sign-in failed" (rclone has no common type for it; SSH, FTP, SMB, WebDAV and HTTP are recognised, a wrong S3 key gives `remote_denied`); certificate acceptance for FTP, Swift, Azure and Proton Drive; complete listings for FTP, and rules for the other backends that only log what they leave out (section 7); import rules for `rclone.conf` and `~/.ssh/config`, including inline remotes and commands.
- **Phase 2:** conflict protection for mounts, because rclone's VFS uploads local changes over a changed remote file (`vfs/vfscache/item.go:894`), so a layer around the backend must compare versions first; a macOS mount that other local users cannot reach (FSKit, macFUSE or a warning); hiding engine memory from other processes on Linux, whose effect on FUSE is untested.
- **Phase 3:** rights of the extension's token; how change signals arrive while the app is closed.
- **Phase 4:** our own OAuth registrations, except Google (section 15).
- **Phase 5 or 8:** resuming half-finished files, which Cyberduck can do and rclone cannot.

## 15. Open questions

For the project owner:
1. *Answered 2026-12-23:* the secrets live in an encrypted file and only its key in the operating system's vault.
2. *Answered 2026-12-23:* a headless server may use a plain key file if the user chooses it explicitly and sees a permanent warning.
3. rclone is retiring its shared Google sign-in; its source announces heavy limits from 1 April 2027 and an end "during 2026" (`lib/oauthutil/oauthutil.go:551`, `:567`). Should our own Google registration move from phase 4 to phase 1, or should Google users enter their own client id at first?
4. Reading files back for verification doubles the traffic wherever the server computes no common hash, including SMB and FTP. Should it stay the default everywhere, or be off for metered cloud storage with a clear "not verified" label?
5. Full coverage links one LGPL-3.0 and three MPL-2.0 modules (section 1). Accept them and their conditions when the licence is chosen, or replace the LGPL module below the smb backend? This list comes from a scan of licence files and is not legal advice.
6. SMB signs in safely, but the server decides whether files travel encrypted, and rclone does not say. Is a connection without further question right, or does it need the same explicit acceptance as FTP without TLS?

To be answered by experiments:

7. Can a sandboxed File Provider extension reach `127.0.0.1` reliably, and does the trial need a paid Apple membership?
8. Can the engine, started by launchd from a signed bundle, use the data protection keychain? Does the classic one, which it uses today, ask again after each update of a signed program?
9. Is a working set made of every item we have ever listed enough? Apple asks for all remote items unless materialised ones are tracked ([docs](https://developer.apple.com/documentation/fileprovider/synchronizing-the-file-provider-extension)).
