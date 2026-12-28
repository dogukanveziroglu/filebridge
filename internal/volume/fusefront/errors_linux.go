package fusefront

import (
	"errors"
	"strings"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// errno is what a program gets for an error of a look, a list or an open. The texts that programs print for it are in section 4 of the
// design.
func errno(err error) syscall.Errno {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, volume.ErrLeadsBack):
		return syscall.ELOOP
	case errors.Is(err, volume.ErrTooLarge):
		return syscall.EFBIG
	}
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound:
		return syscall.ENOENT
	case wire.CodeNotAFolder:
		return syscall.ENOTDIR
	case wire.CodeRemoteDenied, wire.CodeBadRequest, wire.CodeRemoteAuthFailed, wire.CodeTrustRequired,
		wire.CodeStoreUninitialised, wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged, wire.CodeStoreSaveFailed:
		return syscall.EACCES
	case wire.CodeRemoteUnreachable:
		return syscall.EHOSTDOWN
	case wire.CodeRemoteTimeout:
		return syscall.ETIMEDOUT
	case wire.CodeChanged:
		return syscall.ESTALE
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
