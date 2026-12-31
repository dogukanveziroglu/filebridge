package nfsfront

import (
	"context"
	"errors"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// NFS has no numbers for these. The client of macOS gives every number below 10001 to the program as it comes, and these are its own (sys/errno.h), so a
// program says "Host is down" and not "Input/output error". Nothing may be 60, "Operation timed out": the client takes that for its own limit, and goes on
// with what it remembers.
const (
	notConnected nfs3.Status = 57
	tooManyLinks nfs3.Status = 62
	hostDown     nfs3.Status = 64
)

// statusOf is what the client gets for an error of the core. The texts that programs print for it are in section 4 of the design.
func statusOf(err error) error {
	if err == nil {
		return nil
	}
	if s, ok := errors.AsType[nfs3.Status](err); ok {
		return s
	}
	switch {
	case errors.Is(err, volume.ErrLeadsBack):
		return tooManyLinks
	case errors.Is(err, volume.ErrTooLarge):
		return nfs3.ErrFBig
	case errors.Is(err, volume.ErrMissing):
		return nfs3.ErrIO
	case errors.Is(err, volume.ErrFull):
		return nfs3.ErrNoSpc
	case errors.Is(err, volume.ErrName), errors.Is(err, volume.ErrLink):
		return nfs3.ErrPerm
	case errors.Is(err, volume.ErrNotEmpty):
		return nfs3.ErrNotEmpty
	case errors.Is(err, volume.ErrElsewhere):
		return nfs3.ErrXDev
	case errors.Is(err, errors.ErrUnsupported):
		return notSupported
	case errors.Is(err, context.Canceled): // only after Close
		return notConnected
	case errors.Is(err, syscall.ENAMETOOLONG): // as in fusefront: in an encrypted folder nothing can have this name
		return nfs3.ErrNameTooLong
	}
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound:
		return nfs3.ErrNoEnt
	case wire.CodeNotAFolder:
		return nfs3.ErrNotDir
	case wire.CodeRemoteDenied, wire.CodeBadRequest, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired, wire.CodeCodeRequired,
		wire.CodeStoreUninitialised, wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged, wire.CodeStoreSaveFailed:
		return nfs3.ErrAcces
	case wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout:
		return hostDown
	case wire.CodeChanged:
		return nfs3.ErrStale
	case wire.CodeInUse:
		return busy
	case wire.CodeExists:
		return nfs3.ErrExist
	case wire.CodeCannotWrite:
		return nfs3.ErrROFS
	case wire.CodeEngineStopping:
		return notConnected
	}
	return nfs3.ErrIO
}
