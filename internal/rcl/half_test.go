package rcl

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/cloudsoda/go-smb2"
	pkgsftp "github.com/pkg/sftp"
)

// Nobody hears of a part of a file before the target has said that it is on its disk. A part that it could not write is never told.
func TestFlushedIsToldAfterTheFlush(t *testing.T) {
	was := FlushEvery
	defer func() { FlushEvery = was }()
	FlushEvery = 0 // the clock of Windows can stand still for a while
	for _, isFull := range []bool{false, true} {
		var said []string
		n := NewFile{Size: 12, From: &Begun{At: 2}, Flushed: func(size int64, _ fs.FileMode) { said = append(said, fmt.Sprint("told ", size)) }}
		in := &sized{Reader: fiveByFive{strings.NewReader("0123456789")}, size: n.rest()}
		full := errors.New("no space left on device")
		last, err := n.writeFlushed(t.Context(), in, 0, func(in io.Reader) error {
			all, err := io.ReadAll(in)
			said = append(said, "write "+string(all))
			return err
		}, func() error {
			said = append(said, "flush")
			if isFull && len(said) > 4 {
				return full
			}
			return nil
		})
		want, wantErr, wantLast := []string{"write 01234", "flush", "told 7", "write 56789", "flush", "told 12", "write ", "flush", "told 12"}, error(nil), int64(12)
		if isFull {
			want, wantErr, wantLast = want[:5], full, 7
		}
		if !slices.Equal(said, want) || err != wantErr || last != wantLast {
			t.Errorf("full %t: %q, %d, %v", isFull, said, last, err)
		}
	}
}

// A server that refuses to bring a file to its disk gets the whole file all the same, and nobody hears of a half after that.
func TestServersThatDoNotFlush(t *testing.T) {
	was := FlushEvery
	defer func() { FlushEvery = was }()
	FlushEvery = 0 // the clock of Windows can stand still for a while
	said, written, asked := []int64{}, "", 0
	n := NewFile{Size: 15, Flushed: func(size int64, _ fs.FileMode) { said = append(said, size) }}
	last, err := n.writeFlushed(t.Context(), &sized{Reader: fiveByFive{strings.NewReader("0123456789abcde")}, size: 15}, 0, func(in io.Reader) error {
		all, err := io.ReadAll(in)
		written += string(all)
		return err
	}, func() error {
		if asked++; asked > 1 {
			return errNotFlushed
		}
		return nil
	})
	if err != nil || last != 5 || written != "0123456789abcde" || !slices.Equal(said, []int64{5}) || asked != 2 {
		t.Errorf("%d, %v, %q was written, and %d told after %d questions", last, err, written, said, asked)
	}

	gone := io.ErrUnexpectedEOF
	for _, test := range []struct{ answer, want error }{
		{nil, nil}, {gone, gone},
		{&pkgsftp.StatusError{Code: uint32(pkgsftp.ErrSSHFxOpUnsupported)}, nil},
		{&pkgsftp.StatusError{Code: uint32(pkgsftp.ErrSSHFxBadMessage)}, nil},
		{&pkgsftp.StatusError{Code: uint32(pkgsftp.ErrSSHFxFailure)}, errNotFlushed},
		{&pkgsftp.StatusError{Code: uint32(pkgsftp.ErrSSHFxConnectionLost)}, &pkgsftp.StatusError{Code: uint32(pkgsftp.ErrSSHFxConnectionLost)}},
	} {
		if got := flushedOnSFTP(test.answer); fmt.Sprint(got) != fmt.Sprint(test.want) {
			t.Errorf("SFTP: %v became %v, want %v", test.answer, got, test.want)
		}
	}
	for _, test := range []struct{ answer, want error }{
		{nil, nil}, {gone, gone}, {&smb2.ResponseError{Code: smbNotSupported}, nil}, {&smb2.ResponseError{Code: 0xC0000022}, errNotFlushed},
	} {
		if got := flushedOnSMB(test.answer); fmt.Sprint(got) != fmt.Sprint(test.want) {
			t.Errorf("SMB: %v became %v, want %v", test.answer, got, test.want)
		}
	}
}

// fiveByFive gives five bytes at a time.
type fiveByFive struct{ io.Reader }

func (r fiveByFive) Read(p []byte) (int, error) { return r.Reader.Read(p[:min(len(p), 5)]) }
