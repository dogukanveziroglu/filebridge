package rcl

import (
	"io"
	"net/textproto"
	"reflect"
	"sync"
	"testing"

	ftplib "github.com/jlaffaye/ftp"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/lib/pacer"
)

// See TestConnectionsOfSMB.
func TestConnectionsOfFTP(t *testing.T) {
	want := func(in reflect.Type, name string, kind reflect.Type) reflect.Type {
		t.Helper()
		field, ok := in.FieldByName(name)
		if !ok || kind != nil && field.Type != kind {
			t.Fatalf("%s of %s is %v", name, in, field.Type)
		}
		return field.Type
	}
	backend := reflect.TypeFor[ftp.Fs]()
	want(want(backend, "opt", nil), "Concurrency", reflect.TypeFor[int]())
	want(want(backend, "opt", nil), "ShutTimeout", reflect.TypeFor[fs.Duration]()) // for uploads, see internal/rcl/transfer
	want(want(backend, "tokens", reflect.TypeFor[*pacer.TokenDispenser]()).Elem(), "tokens", reflect.TypeFor[chan struct{}]())
	want(backend, "poolMu", reflect.TypeFor[sync.Mutex]())
	want(backend, "pool", reflect.TypeFor[[]*ftplib.ServerConn]())
	connection := reflect.TypeFor[ftplib.ServerConn]()
	want(connection, "conn", reflect.TypeFor[*textproto.Conn]())
	want(connection, "mlstSupported", reflect.TypeFor[bool]())
	want(connection, "features", reflect.TypeFor[map[string]string]())
	options := want(connection, "options", nil).Elem()
	want(options, "debugOutput", reflect.TypeFor[io.Writer]())
	want(options, "forceListHidden", reflect.TypeFor[bool]())
	want(reflect.TypeFor[ftp.Object](), "info", reflect.TypeFor[*ftp.FileInfo]()) // see listedTime
	if conn, _, err := takeFromPool(t.Context(), &ftp.Fs{}); conn != nil || err != nil {
		t.Errorf("there is a connection in an empty pool, or an error: %v", err)
	}
}

// A name with a line break would be a second command. These have to fail before anything is sent, which this
// connection could not do.
func TestFTPNamesAreNoCommands(t *testing.T) {
	c := &FTPConnection{ctx: t.Context()}
	for _, name := range []string{"a\nDELE b", "a\r\nDELE b", "a\r", "a\n", "a\x00b", "a\xffb"} {
		if _, err := c.Send("NOOP", "DELE "+name); err == nil {
			t.Errorf("%q was sent", name)
		}
	}
}
