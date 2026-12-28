package rcl

import "github.com/dogukanveziroglu/filebridge/internal/wire"

// isSpool reports whether an id is that of the files that programs have written in volumes and that were not sent yet. The store does not
// know this connection, so whoever asks it first, as every route does, never comes here. Only the engine can use it, see its ownFiles.
func (r *Runtime) isSpool(id string) bool { return id == wire.SpoolID && r.spool != "" }
