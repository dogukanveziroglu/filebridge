package rcl

import (
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what all ways to delete for good have in common. The walk for the disks of this computer is in
// erase_unix.go, and in erase_windows.go.

// Remains is what cannot be deleted of one thing. The zero value is empty, and several goroutines can use it.
type Remains struct {
	mu    sync.Mutex
	count int64
	first *wire.Error
}

// Why something stays, if it is no error of the system or of the server.
var (
	// ErrDisk is for a folder that is on another disk than the one around it.
	ErrDisk = errors.New("another disk is mounted there")
	// ErrNotEmpty is for a folder that has something in it again and again, or something that nobody sees.
	ErrNotEmpty = errors.New("it does not become empty; perhaps a program still uses it")
	// ErrMoved is for a folder that somebody takes away while it is being emptied.
	ErrMoved = errors.New("somebody has moved it meanwhile")
	// ErrOpen and ErrReadOnly are only for Windows. The second one is for a disk that does not know how to delete such a file as it is.
	ErrOpen     = errors.New("a program has it open; close that and try again")
	ErrReadOnly = errors.New("it is marked as read-only, and has one more name, which would lose that mark too; take it away yourself and try again")
)

// Add notes that something stays. path is what the user knows it by.
func (r *Remains) Add(path string, err error) {
	code := errorCode(err)
	switch {
	case errors.Is(err, ErrDisk), errors.Is(err, ErrNotEmpty), errors.Is(err, ErrOpen), errors.Is(err, syscall.EBUSY):
		code = wire.CodeInUse
	case errors.Is(err, ErrReadOnly):
		code = wire.CodeRemoteDenied
	case errors.Is(err, ErrMoved):
		code = wire.CodeChanged
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count++; r.first == nil {
		r.first = wire.Errorf(code, "%q cannot be deleted: %w", path, err)
	}
}

// Err returns the first reason and the number of all that stay, or nil if nothing does.
func (r *Remains) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.count {
	case 0:
		return nil
	case 1:
		return r.first
	}
	return wire.Errorf(r.first.Code, "%d files and folders cannot be deleted, the first one for this reason: %s", r.count, r.first.Message)
}

// IsRest reports whether a name is one that NFS and FUSE give to a file that was deleted and is still open. If
// that is deleted too, it gets such a name again, so a folder can stay full for ever although every
// deletion works.
func IsRest(name string) bool {
	return strings.HasPrefix(name, ".nfs") || strings.HasPrefix(name, ".fuse_hidden")
}

// targetOfJunction returns where a junction of Windows leads to, from what the disk keeps for it: a head of 8 bytes, the place and the length of
// the target and of its text for people, and then both. It is empty if that cannot be right.
// https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntifs/ns-ntifs-_reparse_data_buffer
func targetOfJunction(data []byte) string {
	const head, places = 8, 8
	if len(data) < head+places {
		return ""
	}
	from, size := int(binary.LittleEndian.Uint16(data[head:])), int(binary.LittleEndian.Uint16(data[head+2:]))
	text := data[head+places:]
	if from+size > len(text) {
		return ""
	}
	var target []uint16
	for text = text[from : from+size]; len(text) >= 2; text = text[2:] {
		target = append(target, binary.LittleEndian.Uint16(text))
	}
	return string(utf16.Decode(target))
}

// isWholeDisk reports whether the target of a junction is not a folder. One that says nothing is no link that somebody has made, so it counts as a
// disk: then nothing around it is deleted.
func isWholeDisk(target string) bool {
	rest, isPath := strings.CutPrefix(target, `\??\`)
	if !isPath {
		return true
	}
	rest = strings.TrimSuffix(rest, `\`)
	return strings.HasPrefix(strings.ToLower(rest), "volume{") && strings.HasSuffix(rest, "}")
}
