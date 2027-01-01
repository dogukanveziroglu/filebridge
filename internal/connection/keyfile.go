package connection

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// This file reads the private key of an SSH connection as rclone does, to find out whether a passphrase opens it before
// anything is saved. internal/imports does the same with its entries.

const (
	maxKeyFile = 1 << 20
	// keyLimit is how long the disk with a key file may take. A server has as much time for a call.
	keyLimit = 30 * time.Second
)

var (
	// ErrTooLarge and ErrUnusual are errors of ReadUsual.
	ErrTooLarge = errors.New("the file is too large")
	ErrUnusual  = errors.New("this is no usual file")

	// ErrPassphrase and errKeyForm are the errors of OpenKey.
	ErrPassphrase = wire.Errorf(wire.CodeOptionInvalid, "this passphrase does not open the key").WithField("key_file_pass")
	errKeyForm    = wire.Errorf(wire.CodeOptionInvalid, "the key of this connection is in a form that cannot be used here; ssh-keygen -p -f FILE writes it in the usual one").
			WithField("key_file_pass")
	errPuTTYKey = wire.Errorf(wire.CodeOptionInvalid, "the key of this connection is in the form of PuTTY. %s", FromPuTTY(runtime.GOOS)).
			WithField("key_file_pass")
)

// FromPuTTY says how somebody makes a usual key out of one of PuTTY. For Windows, its program has only a window.
func FromPuTTY(system string) string {
	if system == "windows" {
		return "To make one in the usual form, load it in PuTTYgen, and choose Conversions, Export OpenSSH key"
	}
	return "This makes one in the usual form: puttygen FILE -O private-openssh -o NEWFILE"
}

// ReadUsual reads a usual file with at most so many bytes. A pipe or a device could hold it up for ever.
func ReadUsual(path string, most int64) ([]byte, fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, ErrUnusual
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && int64(len(data)) > most {
		err = ErrTooLarge
	}
	return data, info, err
}

// ExpandPath returns a path as rclone uses it (lib/env/env.go of rclone 1.76.1).
func ExpandPath(path, home string, getenv func(string) string) string {
	if rest, ok := strings.CutPrefix(path, "~"); ok && (rest == "" || os.IsPathSeparator(rest[0])) {
		path = home + rest
	}
	return os.Expand(path, getenv)
}

// readKeyFile reads a key file of a saved connection.
func (s *Service) readKeyFile(path string) ([]byte, error) {
	home := os.Getenv("HOME") // rclone asks for it on every system
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	path = ExpandPath(path, home, os.Getenv)
	if s.MayOpen != nil {
		if err := s.MayOpen(path); err != nil {
			return nil, err
		}
	}
	data, _, err := ReadUsual(path, maxKeyFile)
	return data, err
}

// PrivateKey returns the private key of an SSH connection, which can still be locked. read reads its key file.
func PrivateKey(options map[string]string, read func(path string) ([]byte, error)) ([]byte, error) {
	if pem := options["key_pem"]; pem != "" {
		return PEM(pem), nil
	}
	file := options["key_file"]
	key, err := read(file)
	switch bad, _ := errors.AsType[*fs.PathError](err); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("the key file %s is not there", file)
	case bad != nil:
		err = bad.Err // without the path, which would be there twice
	}
	if err != nil {
		return nil, fmt.Errorf("filebridge cannot read the key file %s: %w", file, err)
	}
	return key, nil
}

// PEM returns the key that stands in the option key_pem, where rclone writes line breaks as \n.
func PEM(value string) []byte {
	if plain, err := strconv.Unquote(`"` + value + `"`); err == nil {
		value = plain
	}
	return []byte(value)
}

// isOpen reports whether a private key can be used without a passphrase.
func isOpen(key []byte) bool {
	_, err := ssh.ParsePrivateKey(key)
	return err == nil
}

// OpenKey opens a locked private key and returns its public half. It fails if the passphrase is not the one of the key.
func OpenKey(key []byte, passphrase string) (ssh.PublicKey, error) {
	if bytes.HasPrefix(key, []byte("PuTTY-User-Key-File")) {
		return nil, errPuTTYKey
	}
	if _, err := ssh.ParsePrivateKey(key); !errors.As(err, new(*ssh.PassphraseMissingError)) {
		return nil, errKeyForm // no passphrase opens it, such as one of openssl with "BEGIN ENCRYPTED PRIVATE KEY"
	}
	signer, err := ssh.ParsePrivateKeyWithPassphrase(key, []byte(passphrase))
	if err != nil && strings.HasPrefix(err.Error(), "ssh: unknown cipher") { // as from ssh-keygen -Z
		return nil, errKeyForm
	}
	if err != nil {
		return nil, ErrPassphrase // the reason would only confuse: for one of 256 wrong ones, it is another
	}
	return signer.PublicKey(), nil
}

// isPublicHalf reports whether a file has only the public half of a key. Some people keep both halves in one.
func isPublicHalf(file []byte) bool {
	if block, _ := pem.Decode(file); block != nil {
		return false
	}
	_, _, _, _, err := ssh.ParseAuthorizedKey(file)
	return err == nil
}
