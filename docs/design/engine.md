# Engine design

The engine is the Go program behind every filebridge app. It embeds rclone, owns all connections and state, and serves a private HTTP API to the command line tool, the web screens, and the macOS and Windows shells. `PLAN.md` holds the product decisions, `docs/coverage.md` the feature checklist.

Built are the first skeleton, except for the File Provider trial (section 13), and the web screens (section 7); later parts are contracts to build against. Written in December 2026 for Go 1.27.5 and rclone v1.76.1; source references such as `fs/newfs.go:87` are relative to that rclone tree. "Tested" means a throwaway program confirmed it on Linux while this document was written. "Unverified" means nobody has confirmed it yet.

## 1. Goals and non-goals

Goals, in this order:
1. No silent data loss. An unverified file is never reported as done, and a place that could not be read is never reported as empty.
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
- **Crash marker (phase 1).** Before the engine opens a connection or runs a queued file on its own initiative, it records the id on disk, and removes the record afterwards. After two crashes on the same id it starts without that item: the file goes to `needs_decision`, the connection waits for the user. Otherwise one bad item would crash every restart until the service manager gives up.

Start order: clean the environment (section 4), take the locks, delete a runtime file left by a crash, open the store (it waits half a second for the vault, the rest goes on in the background), start rclone, listen, write the runtime file. Stop order: refuse new requests, end event streams, stop transfers at a safe point, unmount, close all backends and call rclone's `atexit.Run()`, close the store and the databases (last, because a renewed token can arrive until then), delete the runtime file, release the locks. Running calls end with `engine_stopping`. Ending the requests and closing the backends may each take 10 seconds, so a frozen server cannot keep the engine alive. The engine calls `atexit.IgnoreSignals()` at start and handles SIGINT and SIGTERM itself; a second one ends the process at once. SIGHUP, which a terminal sends when its window is closed, also ends it in order. It often comes several times, so a repeated one does nothing, and after `nohup` it stays ignored. Otherwise rclone installs its own handler on first use and calls `os.Exit` in the middle of our shutdown (`lib/atexit/atexit.go`). Exit codes: 0 stopped on request, 1 error, 2 wrong usage, 3 already running.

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
| `internal/engine` | lock, start and stop order | 0 |
| `internal/store` | store interface, sealed connection file | 0 |
| `internal/vault` | the places for the key of that file: vaults of the systems, key files | 0 |
| `internal/policy` | option classes and rules; does not import rclone | 0 |
| `internal/connection` | create, check, delete, trust; joins store, policy and rcl | 0 |
| `internal/rcl` | rclone start-up, backend guard, config adapter, `Do`, open backends, listing, SSH key probe | 0 |
| `internal/rcl/catalog` | provider registry to form schema | 0 |
| `internal/redact` | log handler and error filter that remove known secrets | 0 |
| `internal/api`, `internal/client` | HTTP server and Go client; neither imports rclone | 0 |
| `internal/webui` | serves the built web screens, which are embedded in the program | 1 |
| `internal/testssh`, `internal/acceptance`, `internal/licences` | tests only: SSH server, acceptance criteria with the real program, licence list | 0 |
| `internal/state`, `internal/queue`, `internal/rcl/transfer` | SQLite, queue, copy and verify | 1 |
| `internal/rcl/safety` | our own layer around a backend: read-only, append-only, recorded listing errors | 1 |
| `internal/rcl/mount` | mount drivers | 2 |
| `internal/items`, `internal/watch`, `internal/content` | item ids, change detection, verified local copies | 3 |
| `ui/` | the web screens in TypeScript and React; `ui/README.md` describes them | 1 |
| `apple/`, `windows/` | Swift (0 trial, 3), Windows shell (6) | |

**Import rule, checked by a test:** only `internal/rcl` and packages below it import `github.com/rclone/...`. An rclone upgrade then touches one folder.

## 4. How rclone is embedded, and its limits

**Go packages, not the JSON interface.** We call `fs`, `fs/config`, `fs/accounting` and `fs/rc/jobs` directly, and `fs/operations` from phase 1. The rc copy call returns only an error, while verification needs the resulting object and the hash type used (`fs/operations/operations.go`, `CheckHashes`). *Rejected:* routing everything through `rc.Calls` to keep a cheap fallback to a child `rclone rcd`; the fallback is hypothetical and typed errors are needed now. rclone's Go API carries no stability promise, so its version is pinned and upgrades are separate changes that run the full test set.

**rclone's rc interface is never exposed**, not even behind our key. It can define inline remotes that run programs, dump the config and end the process. Three critical advisories in 2026 came from it: CVE-2026-41176, CVE-2026-41179 and CVE-2026-49980, the last a bypass of an earlier fix. Every feature gets its own typed route.

**Environment.** Variables outrank the config file (`fs/configmap.go`), so a user's `RCLONE_*` settings could switch off our checks. `internal/rcenv` removes every `RCLONE_*` and `_RCLONE_*` variable in its `init()`, and `GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES`, which lets a Google credential file run a program. It sets `RCLONE_CONFIG` to the null device, because rclone otherwise creates `~/.config/rclone` when it is imported (`fs/config/config.go:216`). The engine unsets it afterwards. This works because Go initialises ready packages in import path order and `github.com/dogukanveziroglu` sorts before `github.com/rclone`. A subprocess test protects it. *Tested.* If the module path ever sorts later, the engine must restart itself with a clean environment instead.

**Config adapter.** We implement rclone's `config.Storage` interface on top of our store and install it with `config.SetConfigPath` and `config.SetData`. The path is a fixed name inside our config folder; the file is never created. An empty path, the null device or a name like `notfound` makes `SetData` do nothing without an error (`fs/config/config.go:331`), so the engine checks that `config.Data()` returns our adapter and otherwise refuses to start.
- `Load` never fails. A load error would end the process (`fs/config/config.go:389`). `Save` returns nil to rclone but records a failure, raises an engine warning and retries. rclone would only log the error, after sleeping between retries (`fs/config/config.go:397`).
- Refreshed tokens and detected values such as sftp's `shell_type` come back through this adapter and are sealed like everything else. Drafts (section 5) are never saved, and a late write to a deleted section is dropped. If the store cannot be read at that moment, the write is kept and saved later.

**Backend guard.** At start, `internal/rcl` replaces the exported `NewFs` field of every entry in `fs.Registry` with a wrapper that runs before the original. Every route to a backend passes through this field, including wrappers and inline remotes. *Tested:* with an untrusted SSH server, sftp opened directly, through alias, archive, cache, chunker, combine, compress, crypt, hasher and union, and as an inline remote with `known_hosts_file=none` was refused with zero login attempts, and `errors.As` still found our error type. Without the guard, crypt over sftp sent the password. *Rejected:* a changed registry default for `known_hosts_file` or `host_keys`. It covers wrappers too, but a connection's own option overrides it, and it cannot enforce any other rule. The guard:
- refuses exec, weakens and managed options that policy does not allow, and every `global.*` and `override.*` key, looked up for each entry of `fs.ConfigOptionsInfo`. Such keys also work inside an inline remote: `override.no_check_certificate` there sent a password to a server with an untrusted certificate. rclone has applied them to the context by then (`fs/newfs.go:87`), but nothing connects before `NewFs`;
- opens the backend in an rclone job of its own (see `Do` below);
- sets managed values: the host key options (section 6), `ask_password=false` for sftp and ftp, which would otherwise read the engine's own standard input, `crypt.strict_names=true` (section 7), the separators in the option `encoding` of ftp and smb, without which a path can leave the root (section 7), and `db_path` and `chunk_path` of the cache backend, whose defaults point to `~/.cache/rclone` whatever cache folder we set (`backend/cache/cache.go:149`);
- knows which connection a nested backend belongs to. Each opening gets its own config object in the context, and rclone hands it on to every nested opening (`fs/config.go:829`). *Tested* for all nine wrappers. This drives the key probe, the capability flags, and closing the backends that rclone opens only to see whether a path is a file;
- puts a check below webdav and s3 that sees the lists of the server first (section 7, "No list" and "Lost entries"). rclone has no hook for that, so the guard replaces the transport in a private field of the backend. If a field has moved after an upgrade, the backend does not open, and a test fails.

**`Do`: how rclone work is run.** All rclone calls go through `rcl.Do(ctx, fn)`, which uses `jobs.NewJobWithoutOptions` in its own goroutine, with its own statistics group. The group is deleted at the end of the job, and the limit for groups is raised to 100,000: rclone drops the oldest of more than 1000 groups, even one in use, and the errors that a backend has recorded there are lost (*tested*).
- Inside a job, `global.*` options do not reach process settings (`fs/newfs.go:135`), and `fs.Fatalf` becomes an error instead of ending the process (`fs/log.go:250`). *Tested* with a missing CA file. The second protection looks at the call stack, so it does not cover goroutines started by a backend. Union and combine always open their members that way, so an unreadable CA file in a member would end the engine every time. The guard therefore opens every backend in an rclone job of its own, inside the goroutine of the wrapper, and a fatal error or a panic there becomes an error too (*tested* with union and combine). The certificate files that rclone gives up on are named only by its global settings (`fs/fshttp/http.go`), so by `global.*` and `override.*` options, which are refused. The crash marker (section 2) covers the rest: goroutines that a backend starts later.
- `Do` returns when `ctx` ends, even if rclone or our probe for a server key has not. The limit for API calls is 30 seconds without progress, and `internal/rcl` enforces it, not the API; a listing that arrives in parts starts the clock again with each part. Only an answer of the server counts as progress. An opening does not, because some backends open without one.

**Open backends.** rclone's shared backend cache is switched off (`FsCacheExpireDuration=0`, set before first use). It holds one lock while it shuts a backend down, and closing an SFTP connection waits for the server, so one frozen server blocks every connection. *Tested:* during `cache.Clear` with a frozen server and an 8 second idle timeout, opening an unrelated local folder took 7.8 seconds; with the cache off it took none. Clearing also ignores pins and would shut down backends in use by other transfers. With the cache off, each wrapper owns its base and closes it on shutdown; the price is that two connections to one server do not share SSH sessions.

The engine keeps its own table instead: connection id, generation, backend, number of users.
- Backends are opened with `fs.NewFs` and a context that outlives the request, because many keep it for token refreshes. An opening cannot be cancelled: a server that accepts and stays silent held one for two minutes (*tested*), and it can last the full idle timeout several times.
- Requests that arrive together share one opening. When one of them reaches its time limit, the engine forgets that attempt, so the next request starts a new one and a short hiccup does not last for minutes. But every attempt gets at least 15 seconds, or requests that keep coming would end each other's attempts. After three abandoned attempts still running for one connection, requests get `remote_timeout` at once.
- A backend that does not answer is replaced. If one of its calls has been waiting for 30 seconds, whether its caller is still there or not, or has ended after that time without an answer, and no other call got an answer meanwhile, the next request opens a new backend. The old one can wait for a lost connection until the idle timeout, and with the option `connections=1` every other call would wait too.
- At most two replaced backends of a connection may still be busy. The next one stays in use, because the reason can also be a single folder of a healthy server, such as a dead mount, and then the other folders still work. For the same reason, the backend of the local disk is never replaced. At most 500 calls can use one backend at a time.
- A delete, an edit or a trust change raises the generation of that connection and of every connection that refers to it. New work opens a new backend. The old one is shut down in the background after its last user has finished, as are backends unused for 5 minutes.

**Global settings, set once at start:** `AskPassword=false`, `MaxStatsGroups=100000`, `ConnectTimeout=15s`, `LowLevelRetries=3`, `DefaultTime` empty (section 7), cache folder under ours, log handler ours. The idle `Timeout` stays at 5 minutes because remote hash commands can be silent for that long. With the default 10 retries, one design trial measured almost 4 minutes before S3 reported a closed port.

**Known limits of rclone** that shape later sections: some failed listings look like empty folders (section 7); an interrupted file restarts from zero; a missing common hash counts as success (`fs/operations/operations.go:65`); local symlinks and special files are left out of listings with only a log line; zoho and pcloud keep the addresses of a region in global variables, so two connections of one provider can disturb each other; there is no general API for versions, trash or locks. DRACOON, iRODS and Cryptomator are missing and will be our own `fs.Register` backends below `internal/rcl`, so forms and queue work unchanged.

## 5. Connections, configuration and secrets

A connection has an `id`, a `label` for people, a provider `type`, a `root` path and options. An empty root means the provider's default, which is the home folder on SFTP; `/srv` is absolute. A `local` connection with an empty or relative root also starts in the user's home folder, because rclone would take the folder the engine happens to run in. A label has 1 to 100 characters without control characters and need not be unique. The id is `c_` plus 12 random lower-case base32 characters. It is the rclone remote name and never changes, because rclone builds cache paths from the name. `local` is a built-in id for the user's own disk.

**No rclone strings in the API.** Clients send a connection id and a path. A raw `remote:path`, a connection string or an inline remote is refused everywhere. From phase 1, wrapper options (`remote`, `upstreams`) take `{"connection": "c_...", "path": "..."}`, and the engine writes the rclone form. References must exist and must not form a cycle, and a connection in use cannot be deleted. For union, a path ending in `:ro`, `:nc` or `:writeback` is refused because rclone reads it as a setting.

### Option classes

`internal/policy` gives every option one class. Two CI tests compare the build with reviewed lists in `internal/policy/testdata`, so an rclone upgrade cannot add something unnoticed:
- `options.txt` has all options whose name or help text suggests a program, a local file, a password in an address or weaker encryption, all with a special class, and all sensitive ones that people may see.
- `exec_packages.txt` has every package in the build that imports `os/exec` (21 today on Linux and macOS, 20 on Windows), with a note on how it can be reached. Names alone are not enough: `env_auth` looks harmless and runs programs.

| Class | Examples | Rule |
|---|---|---|
| plain | `port`, `user` | stored and returned |
| secret | all `IsPassword` options; all `Sensitive` ones except a reviewed list such as `host` and `user` | write-only; the API returns `{"set": true}` |
| url | `http.url`, `sftp.socks_proxy`, `ftp.http_proxy` | may contain `user:password@`; the password is treated as a secret and left out of answers |
| reference | `crypt.remote`, `union.upstreams` | connection id plus path only; refused until phase 1 |
| file | `sftp.key_file` | allowed; marked in the form as reading a local file |
| exec | `sftp.ssh`, `webdav.bearer_token_command`, `use_az` and `env_auth` of azureblob and azurefiles, `env_auth`, `profile` and `shared_credentials_file` of s3 | can run a local program; refused, see below |
| weakens | `ftp.no_check_certificate`, `sftp.use_insecure_cipher`, `sftp.ciphers`, `key_exchange` and `macs` (they can name broken algorithms), `webdav.auth_redirect`, any unencrypted connection (section 6) | needs explicit acceptance per connection (phase 1); refused until then |
| managed | `sftp.host_keys`, `known_hosts_file`, `pin_host_key`, `host_key_algorithms`, `ask_password`, `crypt.strict_names` | set only by the engine |
| denied | `global.*`, `override.*` | always refused |

- The guard enforces exec, managed, weakens and denied again when a connection opens, so imported data cannot skip them.
- An empty value is the same as none, as in rclone. An exec or weakens option passes if it is empty or a switch that is off. Managed, reference and denied options are always refused.
- **Addresses.** It must be clear which part of an address is the password. Otherwise answers and logs would show a piece of it, or a wrong server. So an `@` after the server name is `option_invalid` if there is a `:` anywhere between the scheme and it. In a path it is written `%40`; this concerns a Nextcloud server on its own port whose user names are e-mail addresses. In a user name or password, `/ ? # @` are written `%2F %3F %23 %40`. `socks_proxy` has rclone's form `user:password@host:port`, without a scheme, and allows only one `@`, because rclone ends the login at the first one and decodes nothing.
- Options that no form mentions, such as session keys that a backend stores by itself, are treated as secret.
- **Exec.** The s3 and Azure options are in this class because with `env_auth` the AWS library runs the `credential_process` command of the named file (*tested*; `backend/s3/s3.go:1492`), and the Azure library runs `az`, `azd` and PowerShell (`backend/azureblob/auth/auth.go:347`). Phase 1 adds a local setting that allows exec options. No API route can write it. External `ssh` is needed for ProxyJump hosts, so this must arrive together with the `~/.ssh/config` import.
- When an edit changes where a connection points (host, URL, endpoint, proxy), the client must send the secrets again (`secrets_required`). Otherwise an API client could redirect a stored password to its own server.

### Creating a connection

1. Validate type, option names, classes and value formats. Parse each value with `configstruct.StringToInterface`, as rclone does when it opens a backend, because `Option.Set` changes the registry. A required option without a default must be present if it applies to the chosen provider (`fs.MatchProvider`). Then make sure that the store can be read, because the next step can use up a one-time code.
2. Put the options in a draft section that exists only in memory, and call `config.CreateRemote` with `NonInteractive` and `Obscure`. A draft has its own id, so the call's habit of deleting a section of the same name does no harm. Forcing `Obscure` matters: otherwise a typed password that happens to look obscured is stored wrongly.
3. If rclone returns a question, the provider needs a sign-in flow. The skeleton answers `setup_required` and drops the draft. *Tested* with empty options: 16 of 71 backends ask at once, 14 of them for OAuth, and none of those used the network.
4. Save the store. Only after a successful save does the connection exist. A failed save is an error to the caller and leaves nothing behind.

Creating does not test the server; `POST /v1/connections/{id}/check` does. A few providers (internxt, pikpak, iclouddrive, seafile with two-factor login, storj with a new access grant) sign in during step 2, so that step runs in `Do` with its time limit. *Rejected:* a check during every creation, because offline users could not add connections and the trust question would block saving.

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

Why not one vault item per secret: Windows limits an item to 2560 bytes ([CREDENTIALW](https://learn.microsoft.com/en-us/windows/win32/api/wincred/ns-wincred-credentialw)), tokens change at every refresh, and rclone's `Sensitive` flag is a hint (230 options carry it without being passwords, including host names). *Rejected:* rclone's own encrypted config file. It has no room for labels, trust records or a second key. *Rejected:* a table in the state database. Connections are small and precious, the database is large and partly rebuildable, and a user must be able to delete one without losing the other.

| Key source | Used for | State |
|---|---|---|
| `secret-service`: the Secret Service over D-Bus, such as GNOME Keyring, KWallet or KeePassXC | Linux desktops | built, tested with GNOME Keyring |
| `keychain`: the classic keychain through the Security framework | macOS | built, has not run on a Mac yet |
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
- Tickets and sessions are kept in memory only and end with the engine. A session also ends when it has had no request for an hour, so that a token left on the disk is soon worthless. A running request, such as the event stream, counts for as long as it lasts. An open page therefore stays signed in, unless the browser has put it to sleep for that long. There is no route to sign out. After a session has ended, the page offers no field for a code: it cannot tell who has answered, and the code would go to that program. A session has the rights of the owner, but it cannot make tickets: sessions made from a stolen one would survive the rule above.

- With the token, a session gets a `client` id and a `proof_key`. After every break the page asks `GET /v1/hello` for a proof before it sends its token again, so a program that has taken the port of an ended engine learns nothing. For sessions the proof covers the address that the page has used, because behind an SSH port forwarding it knows no other; no other engine knows the session. Two risks remain: the moment between the proof and the request, because a page cannot choose its connection, and a page that is loaded anew from a foreign program on the old port.

*Rejected:* a session cookie, because cookies are shared between all ports of a host.

**Web files.** `go generate ./internal/webui` copies the result of `npm run build` into the package, and the next `go build` embeds it. A program that was built without them answers every page with status 503 and the steps to add them. The Content-Security-Policy allows only the page's own files and the engine: no inline scripts or styles, no `data:` addresses, no frames. Files below `/assets/` have a hash in their name and never expire, the others are asked for again each time. Every other path without a file extension answers with `index.html`, so addresses inside the screens have no extension, and names of remote files stand behind the `?`.

### Routes in the skeleton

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
| `POST /v1/connections/{id}/check` | opens it and lists its root; 200 with `{complete, warnings}`, or an error such as `trust_required` |
| `POST /v1/trust/{challenge}` `{"decision": "accept" or "replace"}` | 204; `accept` for a changed key answers 409 `trust_required` again |
| `GET /v1/connections/{id}/files?path=&cursor=` | one folder, see below |

### Routes for the web sign-in

| Route | Result |
|---|---|
| `POST /v1/ui/tickets` | 201 `{id, ticket, expires_at, used}`; a web session gets `bad_request` |
| `GET /v1/ui/tickets/{id}` | the same without `ticket`; the id is a hash of the ticket and no secret |
| `POST /v1/ui/session` `{ticket}` | 201 `{token}`; no token needed; a wrong, old or used ticket answers 401 `unauthorized` |

Phase 1 adds capabilities to `check` (section 8) and 409 `in_use` to deletes. Reserved for later phases: `/v1/drafts`, `/v1/import`, `/v1/transfers`, `/v1/events`, `/v1/volumes`, `/v1/clients`.

**Form schema.** Each field has `name`, `kind` (text, password, bool, int, float, size, duration, time, tristate, list, choice, multi_choice, encoding, connection_ref), help, default, `required`, `advanced`, `class`, `choices`, `only_choices` and `provider` (rclone's filter, including the `!A,B` form). An unknown type becomes `text`. Fields are a list, not a map: `koofr.password` exists three times with different provider filters. Hidden backends are left out. Options that rclone hides from its own form are included as `advanced`, so that clients know the class of everything that can be stored.

**Paths** are relative to the connection's root. Refused with `bad_request`: a leading `/`, a `.` or `..` segment, NUL, and empty segments, including a trailing slash. A backslash counts as a slash here, because servers on Windows take it for one. The look-alikes `．．` and `／` count as dots and slashes, because rclone turns them back with some values of the option `encoding`, and the path would leave the root (*tested* with sftp); rclone writes a real name of that kind with a quote sign. For ftp and smb the guard adds the separators that are missing in `encoding`, because there a slash at the start leads to the root of the server, and smb also separates at a backslash. rclone answers `sub/` and `sub//deep` with an empty list and no error (*tested*). Only where the backend reports `DoubleSlash` (S3 for most services, and azureblob) are empty segments allowed, because such keys can exist there. `BucketBased` is not enough: SMB reports it too, and B2, Swift and others clean the path and would answer for a different folder. Everything else reaches the backend unchanged. If a name is not valid UTF-8, its entry also carries `path_b64` (base64url of the raw bytes, without padding), because JSON would silently damage it; requests accept `path_b64` from phase 1.

**File entry:** `{"name", "path", "kind": "file" or "folder", "size", "mtime"}`. `size` is null for folders and when unknown, such as Google documents. `mtime` is null when the backend needs an extra request per file to read it (`SlowModTime`: S3, Swift and others) or has none. For folders without a time rclone returns its `DefaultTime` (`fs/dir.go:90`), normally 1 January 2000; the engine sets that to the zero time and returns null. It does the same for the start of 1970 and for the current time, which some backends make up. Names are not normalised. rclone shows control characters as visible symbols (U+241B for ESC) and translates them back in paths that clients send.

**Listing:** `{"entries", "complete", "warnings", "next"}`. `next` is a cursor or null, and clients must follow it. The skeleton always sends the whole folder with `next: null`; from phase 1 the engine keeps reading a very large folder after the request ends and serves it in pages.

`complete` is part of the contract because rclone returns some failed listings as success. Only a complete listing may prove that something was deleted or drive a sync. After each listing the engine checks:
- **Recorded errors.** `local` answers an unreadable folder with an empty list and no error, and only counts the error in the statistics (`backend/local/local.go:722`). An error recorded in the call's statistics group therefore gives `remote_denied` or `remote_error` if there are no entries, and `complete: false` with warnings if there are some.
- **Not found.** `local` calls every failed lookup "not found", also a missing permission above the folder (`backend/local/local.go:714`). So the engine confirms it by listing the parent, and further up if needed. Only a complete parent listing without that name gives `path_not_found`. `local` leaves symbolic links and special files out of a listing and says "not found" for a link whose target cannot be opened, so there the engine also looks at the disk itself: a name that exists gives `remote_error` or `remote_denied`. If the name is there as a file, the answer is `not_a_folder`. Everything else, including a missing root, is an error, because an unmounted disk looks the same.
- **Files.** Some backends, such as WebDAV, show a file as an empty folder. If a listing is empty or fails for an unclear reason, the engine asks whether the path is a file and confirms it through the parent. If the backend says so but the parent does not confirm it, the answer is `remote_error`.
- **Folders that go away.** `local` reads the names first and then looks at each file, and takes what is gone for deleted (`backend/local/local.go:756`). If the folder is moved or its disk is detached meanwhile, the rest would be missing without an error. So the engine looks at the folder before and after, and answers `remote_error` if it is not the same one any more (*tested* with a rename).
- **Links on SFTP.** rclone shows a link whose target it cannot open as a small file, although it can be a folder. These links, and special files such as pipes, are left out, with `complete: false`.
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
- **Known gaps:** the symlinks and special files that `local` leaves out do not make a listing incomplete yet. Phase 1 must show them before anything uses a local listing as proof of a deletion. Below a wrapper such as crypt, the look at the disk ("Not found"), the rules for local folders that go away and for links on SFTP, and the rule for empty Azure and QingStor roots are missing; they come with `internal/rcl/safety`. With an endpoint of its own, google cloud storage, oracleobjectstorage, sharefile and internetarchive take any JSON object for an empty list. If the root of a WebDAV connection is refused in the form of a list entry, the answer says that the root is a file. Other backends also drop items with only a log line: drive when Google says that a search was incomplete (`backend/drive/drive.go:1151`), and netstorage, premiumizeme, filefabric and sharefile for kinds of items they do not know. Each needs a rule before its listings drive a sync.

**Errors:** `{"error": {"code", "message", "retryable", "details"}}`. Clients act on `code` only. Messages pass the secret filter. The text of an unexpected error goes only to the log, and the client gets a general `internal` message.

| Status | Codes |
|---|---|
| 400, 401, 403, 421 | `bad_request`; `unauthorized`; `bad_origin`; `bad_host` |
| 404 | `not_found` (connection, provider, challenge, client), `path_not_found` |
| 409 | `trust_required` (with `details.challenge`), `not_a_folder`, `store_uninitialised` |
| 422 | `option_invalid` (with `details.field`), `option_denied`, `setup_required` |
| 423, 500 | `store_locked`, `store_wrong_key`; `store_damaged`, `store_save_failed`, `internal` |
| 502, 503, 504 | `remote_auth_failed`, `remote_denied`, `remote_error`; `remote_unreachable`, `engine_stopping`; `remote_timeout` |

Anything unclear is `remote_error`, never `path_not_found`. This matters: when a File Provider extension reports "no such item", macOS tries to delete the local copy ([fetchContents](https://developer.apple.com/documentation/fileprovider/nsfileproviderreplicatedextension/fetchcontents(for:version:request:completionhandler:))).

**Streaming (phase 1).** `GET /v1/events` sends server-sent events, read with `fetch` so the token stays in a header. Events have increasing ids and are hints; the `GET` routes are the truth. If a client resumes from an id the engine no longer has, it gets `resync` and reloads. File content is streamed with `Range` and always sent as an attachment. If a stream breaks, the engine closes the connection before `Content-Length` is reached, so the client sees an error and not a short file.

**Versioning.** The path starts with `/v1`. Within v1 we only add fields, routes and codes, and clients ignore what they do not know. A client that finds another `api` number in `engine.json` stops with a clear message.

## 8. Transfers and queue (phase 1)

Our own SQLite queue is the only truth. rclone jobs live in memory, are renumbered at restart and expire, so they are used only as the wrapper in `Do`. A statistics group per attempt gives live byte counts.

- **Shape.** A *planner* turns a request into one row per file; an *executor* runs rows. The planner writes one folder per database transaction, so a restart continues the scan. Previews, schedules and folder sync are later planners on the same tables.
- **Item states:** `queued`, `copying`, `verifying`, `committing`, `done`, `skipped`, `needs_decision`, `failed`, `cancelled`. Each step is written to the database before it is done, so every interruption has one next action. Recovery only ever deletes files whose exact name is recorded.
- **Capabilities**, returned by `check`: `{hashes, move, copy, share_link, quota, case_insensitive, uploads_visible, slow_mtime, folders_are_virtual}`. They come from rclone's `Features`, except `uploads_visible`, which is true if *any* backend below the connection has `PartialUploads`. rclone's own flag is false for chunker and cache over sftp, and for a union of sftp and an object store, although a half-written file is visible there.
- **Upload method**, chosen from capabilities, never from a provider name:
  - If a half-written file would be visible, or this is unclear, and `Move` exists: upload to `.fb-<item id>.part`, verify, check the target again, move an old file to trash, rename.
  - Otherwise upload directly. An old file is first copied to trash on the server. If neither copy nor move exists, replacing needs explicit consent.
  - Both run with `Inplace=true`, so rclone adds no temporary name of its own. On SFTP servers without `posix-rename`, rclone deletes the target before renaming (`backend/sftp/sftp.go:1980`), so our move to trash must come first. A file that someone else writes between our last check and the rename is still lost (section 11).
- **Verification.** We call `CheckHashes` ourselves and record `hash:<type>`, `readback` or `size_only`. `hash` counts only if the server computed the value. Some values are just what the client sent: hasher keeps its own (*tested:* a server that corrupted uploads still passed), and S3 multipart uploads and large B2 files return one from metadata (`backend/s3/s3.go:4237`, `backend/b2/b2.go:1782`). A reviewed table says which hashes to trust per backend; the default is to read the file back, as when there is no common hash. `size_only` is a choice per connection and shows as "copied, not verified". A move deletes its source only after `hash` or `readback`.
- **Conflicts.** The default is to keep both: `name (2).ext`. Names are compared in NFC form, and without case where the target ignores case. Skipped symlinks and special files appear as skipped items, not as silence.
- **Trash.** The provider's own where it exists, otherwise `.filebridge-trash/<date>/<operation>/<path>` on the same connection. If the connection's root is above the buckets, the trash folder goes inside the bucket of the affected file, because `.filebridge-trash` is not a valid bucket name ([S3 rules](https://docs.aws.amazon.com/AmazonS3/latest/userguide/bucketnamingrules.html)).
- **Offline targets.** Each connection has a gate: online, offline, throttled or blocked. A network error closes it without using up an attempt, and one queued file then acts as the probe, after 5 seconds and doubling to 5 minutes. Sign-in and host key errors block until the user acts.
- **Read-only and append-only** are properties of a connection, enforced in one place, `internal/rcl/safety`, and they apply to every wrapper above it.
- **Database.** SQLite comes from `modernc.org/sqlite`, which needs no cgo, in WAL mode. *Rejected:* bbolt. It is already in the module graph, but we would maintain the indexes by hand.

### Transfer routes (first part of phase 1)

The JSON types are in `internal/wire/transfer.go`. This part copies only: nothing at the target is replaced, nothing at the source is deleted, so it needs no trash. The web screens are built against these routes. They rely on lists that are never null, and on `resume` for a waiting transfer: the user has approved a server key or solved another problem, and the transfer tries again at once.

| Route | Result |
|---|---|
| `POST /v1/transfers` `{sources, target, on_conflict}` | 201 with the transfer; the folders are read afterwards |
| `GET /v1/transfers`, `GET /v1/transfers/{id}` | newest first; one transfer |
| `GET /v1/transfers/{id}/items?state=&cursor=` | one page of files |
| `POST /v1/transfers/{id}/pause`, `/resume`, `/cancel` | 200 with the transfer; asking twice is no error; `resume` also ends the wait of a waiting transfer |
| `POST /v1/transfers/{id}/retry` | failed items go back into the queue |
| `DELETE /v1/transfers/{id}` | removes a finished or cancelled transfer from the list, never a file |
| `GET /v1/events` | server-sent events `transfer`, `transfer_removed`, `resync`; at most four per second for one transfer |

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
| An imported config | exec, managed, weakens and denied options are checked on every open |
| Secrets in logs | our log handler replaces rclone's and removes every known secret of 4 or more characters, in plain, obscured, quoted, JSON, HTML and URL-encoded form; also the parts that are sent by themselves (OAuth tokens, values of custom headers, signatures and keys in Azure addresses) and names with passwords in the base64 form of HTTP |

Accepted risks:
- Programs running as the same user, and root, can use the engine, as with ssh-agent, and can ask an open vault for the key of the store.
- About 200 Go modules share memory with the secrets. Full provider coverage requires them; quick upgrades and `govulncheck` in CI are the answer.
- With a key file, anyone who can read that file and the config folder can read all secrets. Restoring an old copy of the sealed file is not detected.
- A file written by someone else in the moment between our last check and the rename is replaced without a trash copy. rclone has no rename that fails when the target exists.
- Logs contain host and file names. On macOS, other local users can reach a mounted volume through NFS until phase 2 finds a better way.

The engine sends no telemetry and no crash reports, and never updates itself.

## 12. Testing

1. **Unit tests** with rclone's `memory` and `local` backends and a fake backend for which a test chooses the listing, the errors, the features and the precision of times. Phase 1 adds switches for copying: no hash, no move, ignores case, fails after N bytes, corrupts what it stores.
2. **In-process servers on 127.0.0.1**, on Linux and macOS, and on Windows from phase 6. The SSH server is built from `golang.org/x/crypto/ssh` and `github.com/pkg/sftp`, can freeze or change its key, and counts login attempts, which is how "no password was sent" is proven.
3. **Web screens.** `npm run check` in `ui/` has the unit tests, with a fake engine in the browser that is as strict as this document, and compares the TypeScript types with `internal/wire`. Two tests use a real Chromium: `npm run e2e` copies with the fake engine, and `TestWebScreensInBrowser` in `internal/acceptance` goes from `filebridge ui` through the sign-in, a new SFTP server, its key, an incomplete listing and a changed key with the built program.
4. **Real servers in Docker on Linux CI** (phase 1): OpenSSH with and without a shell, Samba, vsftpd, Apache WebDAV and an S3 server. The MinIO repository named in the plan is archived, so a replacement must be chosen.
5. **Chaos tests** (phase 1): a proxy that refuses, stalls or resets, a server that corrupts uploads, and SIGKILL at random moments. Afterwards every `done` file matches its hash, nothing older is lost and no temporary file remains.
6. **Isolation:** tests use temporary folders only. `internal/acceptance` also fails if the engine leaves anything in the user's home folder, the folder for temporary files or its current folder. Tests never touch `~/.ssh`, the desktop keyring, `~/.config/rclone` or any host but loopback. Those of the Secret Service run on a private D-Bus, with a fake service and with GNOME Keyring. The test of the macOS keychain uses the real one, under a name of its own, and runs only if `FILEBRIDGE_TEST_KEYCHAIN=1` is set, as in CI.

## 13. First skeleton

**Status:** everything below is built except the File Provider trial. Criterion 2 is met only in part: the CI workflow has not run on GitHub yet, so no test has run on macOS, and the code for the macOS keychain has never run.

**File Provider trial, started first on a Mac.** A sandboxed Swift extension lists a folder from a very small Go server in its own launchd process, over loopback TCP. It needs nothing below. If it fails, only the listener changes (section 7), so the other items need not wait for it.

1. **`internal/rcenv`** as in section 4.
2. **`internal/engine`:** directories, locks (`github.com/gofrs/flock`), start and stop order, `engine.json`, core dumps off on Unix. Signals reach it as the end of a context, from `cmd/filebridge`.
3. **`internal/store` and `internal/vault`:** the sealed file with atomic writes and the copy, and the key sources `file`, `secret-service` and `keychain`. Payload: connections and trusted SSH keys.
4. **`internal/policy`:** the class table, the reviewed lists and their CI test.
5. **`internal/rcl`:** `backend/all`, global settings, strict shared transport, config adapter with drafts, guard, `Do`, the table of open backends, the listing rules of section 7, SSH key probe.
6. **`internal/rcl/catalog`:** the form schema for every visible backend.
7. **`internal/connection`:** create, list, get, delete, check, challenges. Options of class `reference` answer `option_denied`; wrappers are tested inside `internal/rcl`.
8. **`internal/api` and `internal/client`:** all checks and routes of section 7 marked as skeleton. Built-in `local` has root `/`; on Windows it is left out for now.
9. **`internal/redact`** for logs and API errors.
10. **CI** (GitHub Actions, pinned by commit): the web screens are built first and go into every program; their tests; `go vet` and `go test -race` on Linux and macOS, which include the licence list and the import rule; `CGO_ENABLED=0` builds for linux/amd64, linux/arm64, darwin/arm64, darwin/amd64 and windows/amd64; `govulncheck`.
11. **CLI**, built with `github.com/spf13/cobra`. `--json` prints the API answer unchanged. An error is printed as its JSON body too, built again from the fields this client knows, and as text on standard error; other output escapes control characters. Secrets are read from the terminal or standard input, never from arguments; `-o` refuses secret options and addresses with a password. An incomplete listing prints its warnings and exits with 1; `connections check` prints them and succeeds, because FTP servers and web pages never give a complete list.

```
filebridge init --key-file PATH          create a store with its key in a file; a desktop does not need this
filebridge engine run [--debug] | stop   also: filebridge status
filebridge ui                            open the web screens and sign the browser in
filebridge providers [TYPE]
filebridge connections [list] | check ID | rm ID
filebridge connections add TYPE --label NAME [--root PATH] [-o name=value]... [--secret NAME]...
filebridge ls ID[:PATH]                  shows a challenge and asks before trusting a server
filebridge trust CHALLENGE [--replace]   the same for scripts
```

`connections check` shows challenges too. At a terminal a new key needs the answer `yes`, a changed one the word `replace`.

**Not in the skeleton:** file content, copying, editing connections, wrapper connections through the API, capabilities, accepting unencrypted servers, sign-in flows of providers, events, SQLite, mounts and imports.

### Acceptance criteria (automated tests unless stated otherwise)

`internal/acceptance` checks them with the built program, in tests named after the criterion. Some parts are tested in `internal/rcl`, most of them because the API cannot reach them yet: the cache connection of 1, the wrappers and inline remotes of 9, changing a connection in 13, crypt, FTP and S3 in 14 and `fs.Fatalf` in 17 (the built program is shown to survive a panic of a backend instead). The CI builds and `internal/licences` cover the rest of 2.

1. The built binary, started with `RCLONE_TRANSFERS`, `RCLONE_NO_CHECK_CERTIFICATE`, `RCLONE_SFTP_HOST` and `RCLONE_CONFIG_X_TYPE` set and an empty `HOME`, ignores all four and creates no `rclone` folder. Opening a cache connection writes nothing outside `FILEBRIDGE_HOME`.
2. All CI builds pass, only `internal/rcl/...` imports `github.com/rclone/...`, and a module with an unreviewed licence fails CI.
3. A second engine on the same home exits with code 3. SIGTERM exits with 0 and removes `engine.json`.
4. Connections and approved server keys survive a stop and a SIGKILL, also in the middle of saves, and nothing that was confirmed is lost. No plain or obscured secret, host name or label appears in any file under the home folder. On a Linux desktop the engine creates the store by itself, also if the vault comes up after the engine, and opens it after a restart without a question.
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

## 14. Decisions deferred to later phases

- **Phase 1:** more error texts that mean "sign-in failed" (rclone has no common type for it; SSH, FTP, SMB, WebDAV and HTTP are recognised, a wrong S3 key gives `remote_denied`); certificate acceptance for FTP, Swift, Azure and Proton Drive; how skipped symlinks and special files appear in a listing (section 7); complete listings for FTP, and rules for the other backends that only log what they leave out (section 7); import rules for `rclone.conf` and `~/.ssh/config`, including inline remotes and commands.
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
