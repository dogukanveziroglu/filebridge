---
title: "rclone must not replace or delete anything of the user"
scope: "file"
path: ["internal/rcl/**/!(*_test).go"]
severity_min: "critical"
---

## Instructions
Nothing of the user is overwritten, and only code for emptying a trash deletes it. Many functions of rclone do both by themselves.

Report a changed line that calls
- `Features().Move` for a file on SFTP: it replaces what has the name, `DirMove` does not;
- `Rmdir` where `removesOnlyEmpty` was not asked: WebDAV deletes the folder with all that is in it;
- `Remove` on a file under its final name where `ownerOf` has not said `ours`.

Do not report the removal of a temporary file `fb-<id>.partial`, `os.Remove` and `os.Rename` on files of the engine itself, or code that deletes for good what is in a trash, because the user has asked for that.

### Bad example
```go
return b.Fs.Rmdir(ctx, path)
```

### Good example
```go
if !removesOnlyEmpty(b) {
	return nil
}
return b.Fs.Rmdir(ctx, path)
```
