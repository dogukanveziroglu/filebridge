package rcl

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cloudsoda/go-smb2"
	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
)

// The tests with a server are in internal/rcl/transfer. These also fail without one if rclone
// gives the fields other names.
func TestConnectionsOfSMB(t *testing.T) {
	backend := reflect.TypeFor[smb.Fs]()
	want := func(in reflect.Type, name string, kind reflect.Type) {
		t.Helper()
		if field, ok := in.FieldByName(name); !ok || kind != nil && field.Type != kind {
			t.Fatalf("%s of %s is %v", name, in, field.Type)
		}
	}
	want(backend, "poolMu", reflect.TypeFor[sync.Mutex]())
	want(backend, "pool", nil)
	pool, _ := backend.FieldByName("pool")
	connection := pool.Type.Elem().Elem()
	want(connection, "shareName", reflect.TypeFor[string]())
	want(connection, "smbShare", reflect.TypeFor[*smb2.Share]())
	if share := openShare(&smb.Fs{}, "share"); share != nil {
		t.Error("there is a share without a connection")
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
