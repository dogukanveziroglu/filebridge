package rcl

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/cloudsoda/go-smb2"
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
	if mu, _ := reflect.TypeFor[smb.Fs]().FieldByName("poolMu"); mu.Type != reflect.TypeFor[sync.Mutex]() {
		t.Errorf("poolMu is %v", mu.Type)
	}
	wantFields(t, pool.Type.Elem().Elem(), reflect.TypeFor[smbConn]())
	if field, _ := reflect.TypeFor[smb2.File]().FieldByName("fileStat"); field.Type != reflect.TypeFor[*smb2.FileStat]() {
		t.Errorf("the description of an open file is %v", field.Type)
	}
	// The number of requests, see SMBShare.Sent.
	in := reflect.TypeFor[smb2.Share]()
	for _, name := range []string{"treeConn", "session", "conn"} {
		field, _ := in.FieldByName(name)
		if field.Type == nil || field.Type.Kind() != reflect.Pointer {
			t.Fatalf("%s of %s is %v", name, in, field.Type)
		}
		in = field.Type.Elem()
	}
	if field, _ := in.FieldByName("sequenceWindow"); field.Type != reflect.TypeFor[uint64]() {
		t.Errorf("sequenceWindow of %s is %v", in, field.Type)
	}
	if field, _ := in.FieldByName("m"); field.Type != reflect.TypeFor[sync.Mutex]() {
		t.Errorf("m of %s is %v", in, field.Type)
	}
}

// wantFields fails unless a type of rclone has the same fields as ours.
func wantFields(t *testing.T, theirs, ours reflect.Type) {
	t.Helper()
	if theirs.NumField() != ours.NumField() || theirs.Size() != ours.Size() {
		t.Fatalf("%v has other fields than %v", theirs, ours)
	}
	for i := range ours.NumField() {
		a, b := theirs.Field(i), ours.Field(i)
		isInterface := a.Type.Kind() == reflect.Interface && a.Type.Size() == b.Type.Size() // one that is not looked at
		if a.Name != b.Name || a.Type != b.Type && !isInterface || a.Offset != b.Offset {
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
	wantFields(t, pool.Type.Elem().Elem(), reflect.TypeFor[sftpConn]())
	opt, _ := backend.FieldByName("opt")
	want(opt.Type, "Connections", reflect.TypeFor[int]())
	client := reflect.TypeFor[pkgsftp.Client]()
	want(client, "nextid", reflect.TypeFor[uint32]())
	want(client, "clientConn", nil)
	conn, _ := client.FieldByName("clientConn")
	want(conn.Type, "Mutex", reflect.TypeFor[sync.Mutex]())
	if inflight, _ := conn.Type.FieldByName("inflight"); inflight.Type == nil || inflight.Type.Kind() != reflect.Map {
		t.Errorf("the requests that wait are %v", inflight.Type)
	}
	if client := openClient(&sftp.Fs{}); client != nil {
		t.Error("there is a client without a connection")
	}
}

// The requests in smb_rename.go have to look in memory like those of the library, and it has them only inside. So only its
// source can say whether it has changed them.
func TestRequestsOfSMB(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/cloudsoda/go-smb2").Output()
	if err != nil {
		t.Fatal(err)
	}
	inside := strings.TrimSpace(string(out))
	shown := func(files *token.FileSet, node any) string {
		var text strings.Builder
		if err := printer.Fprint(&text, files, node); err != nil {
			t.Fatal(err)
		}
		return text.String()
	}
	fields, functions := map[string][]string{}, map[string]string{}
	for _, name := range []string{"internal/smb2/packet.go", "internal/smb2/request.go", "client.go"} {
		files := token.NewFileSet()
		source, err := parser.ParseFile(files, filepath.Join(inside, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(source, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				if is, ok := n.Type.(*ast.StructType); ok {
					for _, field := range is.Fields.List {
						for range max(len(field.Names), 1) {
							fields[n.Name.Name] = append(fields[n.Name.Name], shown(files, field.Type))
						}
					}
				}
			case *ast.FuncDecl:
				functions[n.Name.Name] = shown(files, n.Type)
			}
			return true
		})
	}

	kinds := map[string]reflect.Type{
		"uint8": reflect.TypeFor[uint8](), "uint16": reflect.TypeFor[uint16](), "uint32": reflect.TypeFor[uint32](), "uint64": reflect.TypeFor[uint64](),
		"string": reflect.TypeFor[string](), "utf16le.MapChars": reflect.TypeFor[int](), "*FileId": reflect.TypeFor[unsafe.Pointer](),
		"Encoder": reflect.TypeFor[smbInput](), "[]Encoder": reflect.TypeFor[[]smbInput](), "PacketHeader": reflect.TypeFor[smbHeader](),
	}
	header := make([]reflect.StructField, len(fields["PacketHeader"]))
	for i, kind := range fields["PacketHeader"] {
		header[i] = reflect.StructField{Name: fmt.Sprintf("F%d", i), Type: kinds[kind]}
	}
	if len(header) == 0 || reflect.StructOf(header).Size() != reflect.TypeFor[smbHeader]().Size() {
		t.Errorf("the header has other fields: %q", fields["PacketHeader"])
	}
	for name, ours := range map[string]reflect.Type{
		"CreateRequest": reflect.TypeFor[smbCreate](), "QueryInfoRequest": reflect.TypeFor[smbQuery](), "SetInfoRequest": reflect.TypeFor[smbSet](),
	} {
		theirs := fields[name]
		if len(theirs) != ours.NumField() {
			t.Errorf("%s has other fields: %q", name, theirs)
			continue
		}
		for i, kind := range theirs {
			if kinds[kind] != ours.Field(i).Type {
				t.Errorf("field %d of %s is %s, and here %v", i, name, kind, ours.Field(i).Type)
			}
		}
	}
	for name, want := range map[string]string{
		"createFile": "func(name string, req *smb2.CreateRequest, followSymlinks bool) (f *File, err error)",
		"queryInfo":  "func(req *smb2.QueryInfoRequest) (infoBytes []byte, err error)",
		"setInfo":    "func(req *smb2.SetInfoRequest) (err error)",
	} {
		if functions[name] != want {
			t.Errorf("%s is %q", name, functions[name])
		}
	}
	// The library uses the same memory again and again.
	name, text := smbNewName("ğ"), [40]byte{0: 1, 15: 1}
	if name.Encode(text[:]); name.Size() != 22 || text != [40]byte{16: 2, 20: 0x1f, 21: 0x01} {
		t.Errorf("a new name is %x", text)
	}
}
