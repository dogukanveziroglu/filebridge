package connection

import (
	"archive/zip"
	"bytes"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// vaultRecovery backs up the files that last opened this vault. They stay useful even if the vault is locked or the server has lost them.
func vaultRecovery(v store.Vault) (wire.Recovery, error) {
	if len(v.Pending) != 0 {
		return wire.Recovery{}, wire.Errorf(wire.CodeLocked, "Finish creating the vault before backing up its key files.")
	}
	if v.Mark == "" {
		return wire.Recovery{}, wire.Errorf(wire.CodeLocked, "Unlock the vault once before backing up its key files.")
	}
	files := cryptomator.KeyFiles{Key: v.Key, Config: v.Config}
	info, err := files.Look()
	if err != nil {
		return wire.Recovery{}, wire.Errorf(wire.CodeFileInvalid, "The saved key files are missing or damaged. Unlock the vault again to refresh them.")
	}

	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name string, data []byte) error {
		header := &zip.FileHeader{Name: name, Method: zip.Store}
		header.SetMode(0o600)
		w, err := z.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	if err = add(cryptomator.KeyFile, files.Key); err == nil && info.Format == 8 {
		err = add(cryptomator.ConfigFile, files.Config)
	}
	if err == nil {
		err = z.Close()
	}
	if err != nil {
		return wire.Recovery{}, wire.Errorf(wire.CodeInternal, "cannot write the backup of the vault key files: %w", err)
	}
	return wire.Recovery{VaultBackup: buf.Bytes()}, nil
}
