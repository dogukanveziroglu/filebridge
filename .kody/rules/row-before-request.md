---
title: "The row in the database comes before the request to the server"
scope: "file"
path: ["internal/queue/**/!(*_test).go"]
severity_min: "critical"
---

## Instructions
After a crash, the tables `uploads` and `trash` are all that anybody knows about a request that was sent.

Report a changed line that
- calls `Upload`, `Commit`, `Mark` or `Move` of `queue.Files` before the row in `uploads` was written without an error; a move to the trash needs its row in `trash` too;
- deletes such a row after a time limit, a lost connection or `ErrAtWork`, when nobody knows how the request has ended;
- writes the result of an item and deletes its row in two transactions.

Do not report `MakeFolder`, `TrashFolder`, `Tidy`, calls that only look, a row deleted before anything was sent, an ignored error of `Discard`, or the end after the last try, when the item fails or a warning says where to look (`unclear`, `discarded`).

### Bad example
```go
err := s.files.Move(s.ctx, m)
_ = s.beginMove(r, t, &it, &u)
```

### Good example
```go
err := s.beginMove(r, t, &it, &u)
if err == nil {
	err = s.files.Move(s.ctx, m)
}
```
