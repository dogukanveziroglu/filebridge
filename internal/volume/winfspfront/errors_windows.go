package winfspfront

import (
	"context"
	"errors"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// statusOf is what a program gets for an error. The texts that Windows has for these are in section 13 of the design.
func statusOf(err error) windows.NTStatus {
	switch {
	case err == nil:
		return windows.STATUS_SUCCESS
	case errors.Is(err, volume.ErrLeadsBack):
		return windows.STATUS_REPARSE_POINT_NOT_RESOLVED
	case errors.Is(err, volume.ErrTooLarge):
		return windows.STATUS_FILE_TOO_LARGE
	case errors.Is(err, context.DeadlineExceeded):
		return windows.STATUS_IO_TIMEOUT
	case errors.Is(err, context.Canceled): // the volume ends
		return gone
	case errors.Is(err, syscall.ENAMETOOLONG): // see lens.Place.Error
		return windows.STATUS_NAME_TOO_LONG
	}
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound:
		return windows.STATUS_OBJECT_NAME_NOT_FOUND
	case wire.CodeNotAFolder:
		return windows.STATUS_NOT_A_DIRECTORY
	case wire.CodeRemoteDenied, wire.CodeBadRequest, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeTrustRequired, wire.CodeCodeRequired,
		wire.CodeStoreUninitialised, wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged, wire.CodeStoreSaveFailed:
		return windows.STATUS_ACCESS_DENIED
	case wire.CodeRemoteUnreachable:
		return windows.STATUS_HOST_UNREACHABLE
	case wire.CodeRemoteTimeout:
		return windows.STATUS_IO_TIMEOUT
	case wire.CodeChanged:
		return windows.STATUS_FILE_INVALID
	case wire.CodeEngineStopping:
		return windows.STATUS_DEVICE_NOT_CONNECTED
	}
	return windows.STATUS_IO_DEVICE_ERROR
}
