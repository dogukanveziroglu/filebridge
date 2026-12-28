package rcloneconf

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"strings"

	"golang.org/x/crypto/nacl/secretbox"
	"golang.org/x/text/unicode/norm"
)

const (
	anyEncryption = "RCLONE_ENCRYPT_V"
	encryption    = anyEncryption + "0:"
	nonceSize     = 24
)

// IsEncrypted reports whether a file needs a password.
func IsEncrypted(data []byte) bool {
	kind, _ := encrypted(data)
	return kind == encryption
}

// encrypted returns the line that says how a file is encrypted, and what comes after it. Only comments can stand before it.
func encrypted(data []byte) (kind string, rest []byte) {
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte("\n"))
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' || line[0] == ';' {
			continue
		}
		if bytes.HasPrefix(line, []byte(anyEncryption)) {
			return string(line), data
		}
		break
	}
	return "", nil
}

// decrypt returns the content of a file. rclone's own function keeps the key in a variable of the whole program, takes a
// password from the environment, and can start a program that knows it.
func decrypt(data []byte, password string) ([]byte, error) {
	kind, rest := encrypted(data)
	if kind == "" {
		return data, nil
	}
	if kind != encryption {
		return nil, ErrNewer
	}
	box, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(rest)))
	if err != nil || len(box) < nonceSize+secretbox.Overhead {
		return nil, ErrInvalid
	}
	nonce := [nonceSize]byte(box[:nonceSize])
	// rclone takes the password as it is. Older versions have cut off the spaces around it.
	for _, p := range []string{password, strings.TrimSpace(password)} {
		if p == "" {
			continue
		}
		key := sha256.Sum256([]byte("[" + norm.NFKC.String(p) + "][rclone-config]"))
		if plain, ok := secretbox.Open(nil, box[nonceSize:], &nonce, &key); ok {
			return plain, nil
		}
	}
	return nil, ErrPassword
}
