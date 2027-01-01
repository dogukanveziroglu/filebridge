//go:build !unix

package nfsfront

import (
	"errors"
	"net"
	"os"
	"os/exec"
)

func guardCommand() (*exec.Cmd, error) { return nil, errors.ErrUnsupported }

func pairOfSockets() (*net.UnixConn, *os.File, error) { return nil, nil, errors.ErrUnsupported }

func sendsWith(*net.UnixConn, []byte, *os.File) error { return errors.ErrUnsupported }

func receives(*net.UnixConn) ([]byte, []*os.File, error) { return nil, nil, errors.ErrUnsupported }

func hasWord(*net.UnixConn) bool { return false }

func hangsUp(*os.File) {}
