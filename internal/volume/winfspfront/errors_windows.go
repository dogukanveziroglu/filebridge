package winfspfront

import (
	"context"
	"errors"
	"io"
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
	case err == io.EOF: // and nothing that has it in itself: a line that has broken over SFTP does, and this would be a whole file for the program
		return windows.STATUS_END_OF_FILE
	case errors.Is(err, errNoFile):
		return windows.STATUS_INVALID_DEVICE_REQUEST
	case errors.Is(err, errNoFolder):
		return windows.STATUS_OBJECT_PATH_NOT_FOUND
	case errors.Is(err, errLeaves):
		return windows.STATUS_DELETE_PENDING
	case errors.Is(err, errBusy):
		return windows.STATUS_SHARING_VIOLATION
	case errors.Is(err, volume.ErrFull):
		return windows.STATUS_DISK_FULL
	case errors.Is(err, volume.ErrNotEmpty):
		return windows.STATUS_DIRECTORY_NOT_EMPTY
	case errors.Is(err, volume.ErrElsewhere): // then programs copy
		return windows.STATUS_NOT_SAME_DEVICE
	case errors.Is(err, volume.ErrName), errors.Is(err, volume.ErrLink):
		return windows.STATUS_ACCESS_DENIED
	case errors.Is(err, errors.ErrUnsupported):
		return windows.STATUS_NOT_SUPPORTED
	}
	switch wire.CodeOf(err) {
	case wire.CodePathNotFound:
		return windows.STATUS_OBJECT_NAME_NOT_FOUND
	case wire.CodeNotAFolder:
		return windows.STATUS_NOT_A_DIRECTORY
	case wire.CodeExists:
		return windows.STATUS_OBJECT_NAME_COLLISION
	case wire.CodeInUse:
		return windows.STATUS_SHARING_VIOLATION
	case wire.CodeCannotWrite:
		return windows.STATUS_MEDIA_WRITE_PROTECTED
	case wire.CodeRemoteDenied, wire.CodeCannotMove, wire.CodeBadRequest, wire.CodeRemoteAuthFailed, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired, wire.CodeCodeRequired,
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
