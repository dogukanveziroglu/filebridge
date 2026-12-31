package fusefront

import (
	"errors"
	"strings"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// errno is what a program gets for an error of everything but a read. The texts that programs print for it are in section 4 of the
// design.
func errno(err error) syscall.Errno {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, volume.ErrLeadsBack):
		return syscall.ELOOP
	case errors.Is(err, volume.ErrTooLarge):
		return syscall.EFBIG
	case errors.Is(err, volume.ErrMissing):
		return syscall.EIO
	case errors.Is(err, volume.ErrFull):
		return syscall.ENOSPC
	case errors.Is(err, volume.ErrName), errors.Is(err, volume.ErrLink):
		return syscall.EPERM
	case errors.Is(err, volume.ErrNotEmpty):
		return syscall.ENOTEMPTY
	case errors.Is(err, volume.ErrElsewhere):
		return syscall.EXDEV
	case errors.Is(err, errors.ErrUnsupported):
		return syscall.EOPNOTSUPP
	case errors.Is(err, syscall.ENAMETOOLONG): // see lens.Place.Error
		return syscall.ENAMETOOLONG
	}
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound:
		return syscall.ENOENT
	case wire.CodeNotAFolder:
		return syscall.ENOTDIR
	case wire.CodeRemoteDenied, wire.CodeBadRequest, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired, wire.CodeCodeRequired,
		wire.CodeStoreUninitialised, wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged, wire.CodeStoreSaveFailed:
		return syscall.EACCES
	case wire.CodeRemoteUnreachable:
		return syscall.EHOSTDOWN
	case wire.CodeRemoteTimeout:
		return syscall.ETIMEDOUT
	case wire.CodeChanged:
		return syscall.ESTALE
	case wire.CodeInUse:
		return syscall.EBUSY
	case wire.CodeExists:
		return syscall.EEXIST
	case wire.CodeCannotWrite:
		return syscall.EROFS
	case wire.CodeEngineStopping:
		return syscall.ENOTCONN
	}
	return syscall.EIO
}

// textOf is what errors say to people. The code in front of some is for programs.
func textOf(all ...error) string {
	var texts []string
	for _, err := range all {
		if e, ok := errors.AsType[*wire.Error](err); ok {
			texts = append(texts, e.Message)
		} else if err != nil {
			texts = append(texts, err.Error())
		}
	}
	return strings.Join(texts, "; ")
}
