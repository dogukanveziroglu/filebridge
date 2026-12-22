# filebridge

filebridge is a client for remote storage: cloud drives, object stores, and SFTP, SMB,
WebDAV and FTP servers. It is meant to become a desktop app for macOS, Linux and Windows
that shows remote files next to local ones. The storage providers come from
[rclone](https://rclone.org), which is built in.

## Status

Early skeleton, not ready for real use. This repository holds the engine, a Go program
that the later apps will talk to, and a small command line client for it. Today it can:

- list the supported providers and their options,
- add, list, check and remove connections,
- list folders, on this computer and on servers,
- ask before it trusts an SSH server, and warn when the server's key has changed.

It cannot copy files, mount folders or sign in to providers that need a browser, and there
is no graphical app. **Connections are kept in memory only: they are gone when the engine
stops.** Connections without encryption (plain FTP, `http://`) are refused, except to
this computer.

## Build and try it

You need Go 1.27.5 or later. The first build takes a few minutes, because it includes
every rclone provider.

```
go build ./cmd/filebridge
./filebridge engine run
```

The engine runs until you press Ctrl+C. In a second terminal:

```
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
folder, which is useful for a trial.

Run the tests with `go test ./...`. They use temporary folders and servers on this
computer only. `-short` leaves out those that wait for real time limits.

## Documentation

- [Engine design](docs/design/engine.md): how the engine works and why, its HTTP API and
  its threat model
- [Coverage checklist](docs/coverage.md): the features we aim for, and the evidence each
  one needs before it counts as done
- [Project plan](PLAN.md) (in Turkish)

## Licence

Not decided yet. Until a licence is added, no permission to use, change or redistribute
this code is granted.
