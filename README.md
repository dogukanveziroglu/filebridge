# filebridge

filebridge is a client for remote storage: cloud drives, object stores, and SFTP, SMB,
WebDAV and FTP servers. It is meant to become a desktop app for macOS, Linux and Windows
that shows remote files next to local ones. The storage providers come from
[rclone](https://rclone.org), which is built in.

## Status

Early skeleton, not ready for real use. This repository holds the engine, a Go program
that the later apps will talk to, and two clients for it: a small command line and screens
in the browser. Today it can:

- list the supported providers and their options,
- add, list, check and remove connections, and keep them in an encrypted file,
- list folders, on this computer and on servers,
- ask before it trusts an SSH server, and warn when the server's key has changed.

It cannot copy files, mount folders or sign in to providers that need a browser. The screens
for copying are there, but the engine has no part for them yet. Connections without
encryption (plain FTP, `http://`) are refused, except to this computer. The tests run on
Linux and macOS; on Windows it cannot save connections.

## Build and try it

You need Go 1.27.5 or later, and Node.js 20.19 or later for the screens. The first build
takes a few minutes, because it includes every rclone provider.

```
cd ui && npm ci --ignore-scripts && npm run build && cd ..
go generate ./internal/webui
go build ./cmd/filebridge
./filebridge engine run
```

Without the first two lines you get a program without the screens. On a server without a
desktop, run `./filebridge init --key-file ~/filebridge.key` once before the last line (see
"Where connections are kept").

The engine runs until you press Ctrl+C. In a second terminal:

```
./filebridge ui                  # opens the screens in the browser
./filebridge status
./filebridge ls local:etc
./filebridge providers
./filebridge providers sftp
./filebridge connections add sftp --label "My server" -o host=server.example -o user=me --secret pass
./filebridge connections
./filebridge ls c_...            # the id that the add command has printed
./filebridge ls c_...:some/folder
./filebridge connections rm c_...
./filebridge engine stop
```

`--secret NAME` asks for the value without showing it. When standard input is not a
terminal, it reads one line for each secret instead. `--json` prints the engine's answers
as they are.

`--home DIR` or the variable `FILEBRIDGE_HOME` keeps all files of the engine below one
folder, which is useful for a trial. On a desktop, the first start still puts a key into your
keyring. If you do not want that, run `filebridge --home DIR init --key-file PATH` first. The
key file has to be outside of DIR.

Run the tests with `go test ./...`. They use temporary folders and servers on this
computer only, and never your keyring. `-short` leaves out those that wait for real time
limits. Those for the Linux keyring need `dbus-daemon` and `gnome-keyring-daemon`, or they
are skipped. The tests of the screens are described in [ui/README.md](ui/README.md).

## Where connections are kept

Connections, their passwords and the approved server keys are in one encrypted file,
`connections.sealed`. On Linux it is in `~/.config/filebridge`, on macOS in
`~/Library/Application Support/filebridge`. The key that opens it is not in there:

- **On a desktop** it is in the keyring of the system: GNOME Keyring, KWallet, KeePassXC or
  the macOS keychain. The engine creates the file and the key when it starts for the first
  time. Only GNOME Keyring is tested so far.
- **On a server without a keyring** you can keep it in a file of your own. Stop the engine
  and run `filebridge init --key-file PATH`. That file is not encrypted: whoever can read
  it and `connections.sealed` can read all passwords, and the engine reminds you of that at
  every start. Keep a copy in a safe place, but not together with `connections.sealed`.

If connections cannot be used, `filebridge status` says why and what helps. The engine never
changes a file that it cannot open. `connections.sealed.bak` is the version before your last
change, with the same key.

Nobody can open the file without its key. If the key is lost, stop the engine and move
`connections.sealed` and `connections.sealed.bak` to another folder. Then begin again as
above.

## Documentation

- [Engine design](docs/design/engine.md): how the engine works and why, its HTTP API and
  its threat model
- [Web screens](ui/README.md): how they are built and how to work on them
- [Coverage checklist](docs/coverage.md): the features we aim for, and the evidence each
  one needs before it counts as done
- [Project plan](PLAN.md) (in Turkish)

## Licence

Not decided yet. Until a licence is added, no permission to use, change or redistribute
this code is granted.
