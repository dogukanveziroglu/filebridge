---
title: "An error code is no proof of what a server has done"
scope: "file"
path: ["internal/{engine,queue,rcl}/**/!(*_test).go"]
severity_min: "high"
---

## Instructions
`remote_unreachable`, `remote_timeout` and `remote_error` never say whether a server has done what it was asked for. `remote_unreachable` is a lost connection, but also HTTP 429 or 503 from a gateway while the server behind it is still at work.

Report a changed line that takes one of these codes as a proof that a rename, an upload or a deletion has or has not happened, or that it can be sent again without a look at both places. Name the other cause that has the same code.

Do not report waiting, counting attempts, closing a gate, choosing a text, or requests that change nothing. `queue.ErrExists`, `queue.ErrCannotMove`, `queue.ErrNotMoved` and `queue.Refused` are certain.

### Bad example
```go
return took >= slowAfter && code != wire.CodeRemoteUnreachable
```

### Good example
```go
if code != wire.CodeRemoteUnreachable {
	attempts++
}
```
