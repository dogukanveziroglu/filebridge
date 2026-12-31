package rcl

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"syscall"
)

// plainly gives the errors that people meet while they enter a server a text that says what to look at. rclone, Go and the libraries say
// "dial tcp 192.0.2.7:22: connect: connection refused" and "ssh: unable to authenticate, attempted methods [none password]", which only
// those understand who know how they are made. Every other error keeps its text, and all of them keep what they wrap.
func plainly(err error) error {
	if text := plainDial(err); text != "" {
		return reworded{err, text}
	}
	// At the first contact, the port of another server is the usual mistake. Later the same can happen to one that is right.
	if said(err, "cannot read the key of the server ") != "" && isHandshakeError(err) {
		var late net.Error
		switch {
		case errors.As(err, &late) && late.Timeout():
			return reworded{err, "something takes the connection there, but it does not answer as an SSH server does; check the port"}
		case errors.Is(err, io.EOF):
			return reworded{err, "the connection was closed before an SSH server has answered; check the port, and if it is right, try it again in a minute"}
		}
	}
	if said(err, "connection error: invalid transport format") != "" {
		return reworded{err, "what answers there is no server for SMB; check the port"}
	}
	tried := triedAtSSH(err)
	hasKey, hasPassword := strings.Contains(tried, "publickey"), triedPassword(err)
	var path *os.PathError
	switch {
	case hasKey && hasPassword:
		return reworded{err, "it takes neither this key nor this password for this user name"}
	case hasKey: // without a key and a password in the connection, these are all keys of the SSH agent, or none if it is empty
		return reworded{err, "it takes no key that it was offered for this user name; check the name and the key, and whether it wants a password"}
	case hasPassword, strings.Contains(said(err, "response error: "), smbRefusals[0]):
		return reworded{err, "it does not take this password for this user name; check both"}
	// The library asks for the list of the shares through this pipe. It is no file: a path in a share has the name of the share here.
	case errors.As(err, &path) && path.Path == "srvsvc" && errors.Is(err, os.ErrPermission):
		return reworded{err, "the server does not say which shares it has; enter the name of one as the folder of this connection"}
	}
	return err
}

// asksForNetwork is a variable for the tests.
var asksForNetwork = runtime.GOOS == "darwin"

// plainDial returns why there was no connection to a server, or "".
func plainDial(err error) string {
	if name := (*net.DNSError)(nil); errors.As(err, &name) {
		if name.IsNotFound {
			// macOS and Windows say this without a network too, and it can be the name of a service that nobody has typed.
			return fmt.Sprintf("no server with the name %q was found; check how it is written, and whether this computer is connected to the network, or enter its number, such as 192.0.2.10", name.Name)
		}
		return fmt.Sprintf("nobody could be asked where the server %q is; check whether this computer is connected to the network", name.Name)
	}
	op := (*net.OpError)(nil)
	if !errors.As(err, &op) || op.Op != "dial" || op.Addr == nil {
		return ""
	}
	host, port, splitErr := net.SplitHostPort(op.Addr.String())
	switch {
	case splitErr != nil:
		return ""
	case errors.Is(op, syscall.ECONNREFUSED), errors.Is(op, windowsConnRefused):
		return fmt.Sprintf("%s refuses connections at port %s; check the port, and whether the server runs", host, port)
	// In the network of this computer, nobody says where a server is that is off.
	case errors.Is(op, syscall.EHOSTUNREACH), errors.Is(op, syscall.EHOSTDOWN), errors.Is(op, windowsHostUnreachable), errors.Is(op, windowsHostDown):
		text := fmt.Sprintf("%s cannot be reached; check the address, whether the server is on, and whether this computer is connected to the network", host)
		// Since version 15, macOS asks for this once for each program that no terminal has started, and answers for the server if nobody has said yes.
		if ip, err := netip.ParseAddr(host); asksForNetwork && errors.Is(op, syscall.EHOSTUNREACH) && err == nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
			text += ". If other programs reach it, let filebridge do that too: System Settings, Privacy & Security, Local Network"
		}
		return text
	case errors.Is(op, syscall.ENETUNREACH), errors.Is(op, windowsNetUnreachable):
		return fmt.Sprintf("no way leads to %s from here; check the address, and whether this computer is connected to the network", host)
	case op.Timeout(), errors.Is(op, windowsConnTimedOut):
		return fmt.Sprintf("%s does not answer at port %s; check the address and the port, and whether the server is on", host, port)
	}
	return ""
}
