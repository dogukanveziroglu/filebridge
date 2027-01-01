package vault

import (
	"bytes"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// System returns the vault of this system, which has its files in a folder.
func System(folder string) Source { return protected{folder: folder, system: dataProtection{}} }

// dataProtection is the data protection of Windows for the user, not that for the whole computer:
// https://learn.microsoft.com/en-us/windows/win32/api/dpapi/nf-dpapi-cryptprotectdata
type dataProtection struct{}

func (dataProtection) protect(text []byte) ([]byte, error) {
	name, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return nil, err
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(blobOf(text), name, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return take(out), nil
}

func (dataProtection) unprotect(sealed []byte) ([]byte, error) {
	var out windows.DataBlob
	err := windows.CryptUnprotectData(blobOf(sealed), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	switch {
	case errors.Is(err, windows.ERROR_INVALID_DATA), errors.Is(err, windows.ERROR_INVALID_PARAMETER): // the second one if it is something else
		return nil, errDamaged
	case err != nil:
		return nil, err
	}
	return take(out), nil
}

func blobOf(b []byte) *windows.DataBlob {
	return &windows.DataBlob{Size: uint32(len(b)), Data: unsafe.SliceData(b)}
}

// take copies what the system has allocated, and gives it back.
func take(blob windows.DataBlob) []byte {
	if blob.Data == nil {
		return nil
	}
	b := unsafe.Slice(blob.Data, blob.Size)
	defer func() {
		clear(b) // it can be a key
		_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(blob.Data)))
	}()
	return bytes.Clone(b)
}
