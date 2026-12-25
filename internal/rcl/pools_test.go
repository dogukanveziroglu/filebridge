package rcl

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
)

// The tests with a server are in internal/rcl/transfer. These also fail without one if rclone
// gives the fields other names.
func TestConnectionsOfSMB(t *testing.T) {
	pool, ok := reflect.TypeFor[smb.Fs]().FieldByName("pool")
	if !ok {
		t.Fatal("rclone has no pool any more")
	}
	theirs, ours := pool.Type.Elem().Elem(), reflect.TypeFor[smbConn]()
	if theirs.NumField() != ours.NumField() {
		t.Fatalf("%v has other fields than %v", theirs, ours)
	}
	for i := range ours.NumField() {
		if a, b := theirs.Field(i), ours.Field(i); a.Name != b.Name || a.Type != b.Type || a.Offset != b.Offset {
			t.Errorf("%v is not %v", a, b)
		}
	}
}

func TestConnectionsOfSFTP(t *testing.T) {
	backend := reflect.TypeFor[sftp.Fs]()
	want := func(in reflect.Type, name string, kind reflect.Type) {
		t.Helper()
		if field, ok := in.FieldByName(name); !ok || kind != nil && field.Type != kind {
			t.Fatalf("%s of %s is %v", name, in, field.Type)
		}
	}
	want(backend, "absRoot", reflect.TypeFor[string]())
	want(backend, "poolMu", reflect.TypeFor[sync.Mutex]())
	want(backend, "sessions", reflect.TypeFor[atomic.Int32]())
	want(backend, "pool", nil)
	pool, _ := backend.FieldByName("pool")
	want(pool.Type.Elem().Elem(), "sftpClient", reflect.TypeFor[*pkgsftp.Client]())
	if client := openClient(&sftp.Fs{}); client != nil {
		t.Error("there is a client without a connection")
	}
}
