package winfspfront

import (
	"io"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The library for SFTP says "connection lost: EOF" of a line that has broken. A program that gets the end of the file for that believes that it has all of it.
func TestLostLineIsNoEnd(t *testing.T) {
	lost := wire.Errorf(wire.CodeRemoteUnreachable, "connection lost: %w", io.EOF)
	if got := statusOf(lost); got != windows.STATUS_HOST_UNREACHABLE {
		t.Errorf("a program gets %v", got)
	}
	if got := statusOf(io.EOF); got != windows.STATUS_END_OF_FILE {
		t.Errorf("at the end of a file, a program gets %v", got)
	}
}
