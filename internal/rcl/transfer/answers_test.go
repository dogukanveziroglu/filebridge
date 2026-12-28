package transfer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf16"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/net/webdav"
)

// serve lets the server of a test do what a request asks for, and throws its answer away.
func serve(root string, r *http.Request) {
	handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
	handler.ServeHTTP(httptest.NewRecorder(), r)
}

// What a WebDAV server answers to a MOVE, and what that proves.
func TestMoveOnWebDAV(t *testing.T) {
	t.Parallel()
	const inDoubt = "" // the error has to say that nobody knows
	for status, want := range map[int]wire.Code{
		http.StatusBadRequest: wire.CodeRemoteError, http.StatusUnauthorized: wire.CodeRemoteAuthFailed,
		http.StatusForbidden: wire.CodeRemoteDenied, http.StatusConflict: wire.CodeRemoteError,
		http.StatusUnsupportedMediaType: wire.CodeRemoteError,
		http.StatusMethodNotAllowed:     wire.CodeCannotMove, http.StatusNotImplemented: wire.CodeCannotMove,
		http.StatusMovedPermanently: wire.CodeRemoteError, http.StatusFound: wire.CodeRemoteError,
		http.StatusMultiStatus: inDoubt, http.StatusLocked: inDoubt, http.StatusTooEarly: inDoubt,
		http.StatusTooManyRequests: inDoubt, http.StatusInternalServerError: inDoubt, http.StatusBadGateway: inDoubt,
		http.StatusServiceUnavailable: inDoubt, http.StatusGatewayTimeout: inDoubt, http.StatusInsufficientStorage: inDoubt,
	} {
		for from, kind := range map[string]wire.EntryKind{"file": wire.File, "folder": wire.Folder} {
			t.Run(fmt.Sprintf("%d %s", status, from), func(t *testing.T) {
				t.Parallel()
				var moves atomic.Int32
				var works atomic.Bool
				to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
					if r.Method != "MOVE" || works.Load() {
						return false
					}
					if r.Header.Get("Overwrite") != "F" {
						t.Errorf("the server may replace what is there")
					}
					moves.Add(1)
					if status/100 == 3 {
						w.Header().Set("Location", "/file") // where a GET gets an answer
					}
					w.WriteHeader(status)
					return true
				})
				to.write("file", "F")
				to.write("folder/x", "X")
				before := tree(t, to.root)
				files := longStarted(to)
				m := newMove(to, from, "new", kind)
				err := files.Move(t.Context(), m)
				switch want {
				case inDoubt:
					wantUnclear(t, err)
				case wire.CodeCannotMove:
					if !errors.Is(err, queue.ErrCannotMove) {
						t.Errorf("got error %v, want ErrCannotMove", err)
					}
				default:
					wantRefused(t, err, want)
				}
				if n := moves.Load(); n != 1 {
					t.Errorf("%d requests were sent", n)
				}
				wantTree(t, to.root, before)
				m.Again = true
				wantUnclear(t, files.Move(t.Context(), m)) // the first one can still be at work
				works.Store(true)
				if err := files.Move(t.Context(), m); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// A server that replaces things in spite of the header deletes the new name first. A second MOVE would
// delete what the first one has moved, and then find nothing to move.
func TestMoveIsSentOnce(t *testing.T) {
	t.Parallel()
	for from, kind := range map[string]wire.EntryKind{"file": wire.File, "folder": wire.Folder} {
		var moves atomic.Int32
		to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "MOVE" {
				return false
			}
			moves.Add(1)
			r.Header.Set("Overwrite", "T")
			serve(root, r)
			panic(http.ErrAbortHandler)
		})
		to.write("file", "F")
		to.write("folder/x", "X")
		folder(t, to.root, "new")
		files := New(runtime)
		m := newMove(to, from, "new/"+from, kind)
		wantUnclear(t, files.Move(t.Context(), m))
		m.Again = true
		if err := files.Move(t.Context(), m); err != nil {
			t.Error(err)
		}
		if n := moves.Load(); n != 1 {
			t.Errorf("%d requests were sent", n)
		}
		if got := tree(t, to.root); got["new/file"] != "F" && got["new/folder/x"] != "X" {
			t.Errorf("%q", got)
		}
	}
}

// Without the header, only the look before protects what is there. With it, the server also sees what
// has come in the last moment.
func TestMoveKeepsWhatIsThere(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for from, kind := range map[string]wire.EntryKind{"file": wire.File, "folder": wire.Folder} {
		ignores := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method == "MOVE" {
				r.Header.Set("Overwrite", "T")
			}
			return false
		})
		late := webDAV(t, func(root string, _ http.ResponseWriter, r *http.Request) bool {
			if r.Method == "MOVE" {
				_ = os.WriteFile(filepath.Join(root, "new"), []byte("other"), 0o600)
			}
			return false
		})
		for name, to := range map[string]*target{"ignores": ignores, "late": late} {
			to.write("file", "F")
			to.write("folder/x", "X")
			if name == "ignores" {
				to.write("new", "other")
			}
			if err := files.Move(t.Context(), newMove(to, from, "new", kind)); err != queue.ErrExists {
				t.Errorf("%s, %s: got error %v, want ErrExists", name, from, err)
			}
			wantTree(t, to.root, map[string]string{"file": "F", "folder/": "", "folder/x": "X", "new": "other"})
		}
	}
}

// The server refuses in the middle, and leaves what it has copied.
func TestMoveRefusedInTheMiddle(t *testing.T) {
	t.Parallel()
	to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" {
			return false
		}
		_ = os.Mkdir(filepath.Join(root, "new"), 0o700)
		w.WriteHeader(http.StatusForbidden)
		return true
	})
	to.write("folder/x", "X")
	if err := New(runtime).Move(t.Context(), newMove(to, "folder", "new", wire.Folder)); err != queue.ErrPartly {
		t.Errorf("got error %v, want ErrPartly", err)
	}
}

// A gateway gives up while the server goes on: it copies everything and then deletes the old place.
func TestMoveBehindAGateway(t *testing.T) {
	t.Parallel()
	to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "MOVE" {
			w.WriteHeader(http.StatusGatewayTimeout)
			return true
		}
		return false
	})
	to.write("docs/x", "X")
	to.write("docs/y", "Y")
	files := New(runtime)
	m := newMove(to, "docs", "new", wire.Folder)
	wantUnclear(t, files.Move(t.Context(), m))
	m.Again = true
	to.write("new/x", "X")
	if err := files.Move(t.Context(), m); err != queue.ErrPartly {
		t.Errorf("half of it is there: got error %v, want ErrPartly", err)
	}
	to.write("new/y", "Y")
	if err := os.RemoveAll(filepath.Join(to.root, "docs")); err != nil {
		t.Fatal(err)
	}
	if err := files.Move(t.Context(), m); err != nil {
		t.Errorf("all of it is there: %v", err)
	}
}

func TestMoveBelievesNoLiarOnSMB(t *testing.T) {
	t.Parallel()
	to := smbShare(t, "data", &cutter{lies: true})
	to.write("a file", "A")
	wantUnclear(t, New(runtime).Move(t.Context(), newMove(to, "a file", "another name", wire.File)))
	wantTree(t, to.root, map[string]string{"a file": "A"})
}

// Servers that say yes and have not done it, or not all of it.
func TestMoveBelievesNoLiar(t *testing.T) {
	t.Parallel()
	sftp, _ := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Rename" {
			return nil
		}
		return do()
	}})
	half := false
	dav := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "MOVE" {
			return false
		}
		if half {
			_ = os.WriteFile(filepath.Join(root, "new"), []byte("A"), 0o600)
		}
		w.WriteHeader(http.StatusCreated)
		return true
	})
	files := New(runtime)
	for _, to := range []*target{sftp, dav} {
		to.write("a", "A")
		wantUnclear(t, files.Move(t.Context(), newMove(to, "a", "new", wire.File)))
	}
	half = true
	if err := files.Move(t.Context(), newMove(dav, "a", "new", wire.File)); err != queue.ErrPartly {
		t.Errorf("got error %v, want ErrPartly", err)
	}
}

// rclone asks for the file at its new place after the MOVE. An error of that question, such as for a
// link that leads nowhere from there, does not mean that the MOVE was refused.
func TestMoveToWhereNobodyCanLook(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		var isMoved atomic.Bool
		to := webDAV(t, func(root string, w http.ResponseWriter, r *http.Request) bool {
			if r.Method == "MOVE" {
				isMoved.Store(true)
			} else if isMoved.Load() && strings.HasSuffix(r.URL.Path, "/new") {
				w.WriteHeader(status)
				return true
			}
			return false
		})
		to.write("a", "A")
		if err := New(runtime).Move(t.Context(), newMove(to, "a", "new", wire.File)); err != nil {
			t.Errorf("%d: %v", status, err)
		}
		wantTree(t, to.root, map[string]string{"new": "A"})
	}
}

func TestMoveOnFTP(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string]string{
		"550 no": "cannot", "502 unknown command": "cannot", "504 not like this": "cannot", "553 not this name": "refused", "450 busy": "busy",
		"421 going away": "unclear", "426 connection closed": "unclear", "200 is this the right code?": "unclear",
	} {
		to := ftpServer(t, ftpConfig{onRename: func(func() error) string { return answer }})
		to.write("a", "A")
		err := New(runtime).Move(t.Context(), newMove(to, "a", "b", wire.File))
		switch want {
		case "cannot":
			if !errors.Is(err, queue.ErrCannotMove) {
				t.Errorf("%s: got error %v, want ErrCannotMove", answer, err)
			}
		case "refused":
			wantRefused(t, err, wire.CodeRemoteError)
		case "busy":
			wantRefused(t, err, wire.CodeInUse)
		case "unclear":
			wantUnclear(t, err)
		}
		wantTree(t, to.root, map[string]string{"a": "A"})
	}
	// The disk of the server may ignore case, and then the rename would replace the other file.
	to := ftpServer(t, ftpConfig{})
	to.write("a", "A")
	to.write("new/B.txt", "B")
	if err := New(runtime).Move(t.Context(), newMove(to, "a", "new/b.txt", wire.File)); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
}

// A server can hide a link that leads nowhere or out of the share. It can be moved and deleted all the
// same, so the look has to find it.
func TestLookAtLinksOnSMB(t *testing.T) {
	t.Parallel()
	to := smbShare(t, "data", nil)
	outside := t.TempDir()
	for name, target := range map[string]string{"out": outside, "nowhere": "gone", "loop": "loop", "far": outside + "/gone"} {
		link(t, to.root, name, target)
	}
	folder(t, to.root, "new")
	files := New(runtime)
	for _, name := range []string{"out", "nowhere", "loop", "far"} {
		entry, err := files.Look(t.Context(), to.at(name))
		if err != nil || entry.Kind != wire.Link || entry.Path != name || entry.Name != name {
			t.Errorf("%s: %+v, %v", name, entry, err)
		}
		m := newMove(to, name, "new/"+name, wire.Link)
		for _, m.Again = range []bool{false, true} {
			if err := files.Move(t.Context(), m); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if _, err := files.Look(t.Context(), to.at("none")); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Error(err)
	}
	wantTree(t, to.root, map[string]string{
		"new/": "", "new/out": "-> " + outside, "new/nowhere": "-> gone", "new/loop": "-> loop", "new/far": "-> " + outside + "/gone",
	})
}

// Who may put something into a folder need not be allowed to read it.
func TestMoveIntoAFolderThatCannotBeRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed for root")
	}
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil)} {
		to.write("from/a", "A")
		folder(t, to.root, "new")
		for _, folder := range []string{"from", "new"} {
			at := filepath.Join(to.root, folder)
			if err := os.Chmod(at, 0o300); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(at, 0o700) })
		}
		if err := New(runtime).Move(t.Context(), newMove(to, "from/a", "new/a", wire.File)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		to.wantFile(t, "new/a", "A")
	}
}

// Thousands of things can go to the trash, so nobody reads its folder for each of them.
func TestMoveIntoTheTrashReadsNoFolder(t *testing.T) {
	t.Parallel()
	var lists []string
	var mu sync.Mutex
	to, server := sftpServer(t, testssh.Config{OnList: func(path string) {
		mu.Lock()
		defer mu.Unlock()
		lists = append(lists, path)
	}})
	server.WriteFile("/a", "A")
	files := New(runtime)
	trash, err := files.TrashFolder(t.Context(), to.at(""), "op1")
	if err != nil {
		t.Fatal(err)
	}
	lists = nil
	if err := files.Move(t.Context(), newMove(to, "a", trash+"/a", wire.File)); err != nil {
		t.Error(err)
	}
	if len(lists) != 0 {
		t.Errorf("read %q", lists)
	}
}

// OpenSSH says for most refusals no more than "Failure".
func TestMoveRefusedByOpenSSH(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("no folder is closed for root")
	}
	to := openSSH(t, nil)
	to.write("closed/a", "A")
	folder(t, to.root, "new")
	if err := os.Chmod(filepath.Join(to.root, "closed"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(to.root, "closed"), 0o700) })
	files := longStarted(to)
	before := tree(t, to.root)
	m := newMove(to, "closed/a", "new/a", wire.File)
	wantRefused(t, files.Move(t.Context(), m), wire.CodeRemoteDenied)
	m.Again = true
	wantRefused(t, files.Move(t.Context(), m), wire.CodeRemoteDenied)
	m = newMove(to, "new", strings.Repeat("n", 300), wire.Folder)
	wantRefused(t, files.Move(t.Context(), m), wire.CodeRemoteError)
	wantTree(t, to.root, before)
}

func TestMoveOnSMB(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	to := smbShare(t, "data", nil)
	to.write("open.txt", "A")
	to.write("folder/open.txt", "B")
	to.write("closed.txt", "C")
	before := tree(t, to.root)
	address, _ := startSMB(t)
	other := smbClient(t, address)
	var handles []*smb2.File
	for _, name := range []string{`open.txt`, `folder\open.txt`} {
		f, err := other.Open(filepath.Base(to.root) + `\` + name)
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, f)
	}
	wantRefused(t, files.Move(t.Context(), newMove(to, "open.txt", "new.txt", wire.File)), wire.CodeInUse)
	err := files.Move(t.Context(), newMove(to, "folder", "new", wire.Folder))
	wantRefused(t, err, wire.CodeRemoteDenied) // the server says no more, so the text has to
	if !strings.Contains(err.Error(), "something in it is open") {
		t.Error(err)
	}
	wantTree(t, to.root, before)
	for _, f := range handles {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}
	for from, kind := range map[string]wire.EntryKind{"open.txt": wire.File, "folder": wire.Folder} {
		if err := files.Move(t.Context(), newMove(to, from, "new-"+from, kind)); err != nil {
			t.Errorf("%s after it was closed: %v", from, err)
		}
	}
}

// The name was taken all along, and the connection is lost while somebody looks. No rename was sent, so
// nobody may think later that the server has moved a part.
func TestMoveOnSMBLosesTheLook(t *testing.T) {
	t.Parallel()
	var isArmed atomic.Bool
	var name []byte
	for _, c := range utf16.Encode([]rune(`new\b`)) {
		name = binary.LittleEndian.AppendUint16(name, c)
	}
	to := smbShare(t, "data", &cutter{cut: func(packet []byte) bool {
		return bytes.Contains(packet, name) && isArmed.CompareAndSwap(true, false)
	}})
	to.write("a", "A")
	to.write("new/b", "other")
	files := New(runtime)
	if _, err := files.Look(t.Context(), to.at("a")); err != nil {
		t.Fatal(err)
	}
	isArmed.Store(true)
	m := newMove(to, "a", "new/b", wire.File)
	wantRefused(t, files.Move(t.Context(), m), wire.CodeRemoteUnreachable)
	if isArmed.Load() {
		t.Error("nobody has looked")
	}
	if err := files.Move(t.Context(), m); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
	wantTree(t, to.root, map[string]string{"a": "A", "new/": "", "new/b": "other"})
}

// Without a share as its root, the first names of an SMB connection are shares.
func TestMoveOfAShare(t *testing.T) {
	t.Parallel()
	inside := smbShare(t, "data", nil)
	inside.write("a", "A")
	address, _ := startSMB(t)
	all := &target{id: connect(t, "smb", "", smbOptions(address))}
	files, base := New(runtime), "data/"+filepath.Base(inside.root)
	wantRefused(t, files.Move(t.Context(), newMove(all, "data", "new", wire.Folder)), wire.CodeBadRequest)
	wantRefused(t, files.CanMove(t.Context(), all.at("data"), wire.Folder), wire.CodeBadRequest)
	wantRefused(t, files.Move(t.Context(), newMove(all, base+"/a", "new", wire.File)), wire.CodeBadRequest)
	if err := files.Move(t.Context(), newMove(all, base+"/a", "veto/a", wire.File)); !errors.Is(err, queue.ErrCannotMove) {
		t.Errorf("to another share: got error %v, want ErrCannotMove", err)
	}
	_, err := files.TrashFolder(t.Context(), all.at(""), "op1")
	wantCode(t, err, wire.CodeBadRequest)
	wantCode(t, files.MakeFolder(t.Context(), all.at("new")), wire.CodeBadRequest)
	if err := files.MakeFolder(t.Context(), all.at("data")); err != nil {
		t.Errorf("a share that is there: %v", err)
	}
	if err := files.Move(t.Context(), newMove(all, base+"/a", base+"/b", wire.File)); err != nil {
		t.Error(err)
	}
	wantTree(t, inside.root, map[string]string{"b": "A"})
}

func smbClient(t testing.TB, address string) *smb2.Share {
	t.Helper()
	session, err := smbSession(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Logoff() })
	share, err := session.Mount("data")
	if err != nil {
		t.Fatal(err)
	}
	return share
}

func TestMoveIsNotPossibleEverywhere(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	mem := memory(t)
	mem.write("a", "A")
	disk := localDisk(t)
	under := disk.id + ":" + disk.root
	password := map[string]string{"remote": under, "password": obscure.MustObscure("crypt-pass-1")}
	for name, id := range map[string]string{
		"memory":            mem.id,
		"s3":                s3Bucket(t, nil, nil).id,
		"union":             connect(t, "union", "", map[string]string{"upstreams": under + " " + under + "/other"}),
		"chunker":           connect(t, "chunker", "", map[string]string{"remote": under}),
		"compress":          connect(t, "compress", "", map[string]string{"remote": under}),
		"crypt over memory": connect(t, "crypt", "", map[string]string{"remote": mem.id + ":x", "password": password["password"]}),
		// Its Move for files is the one of the disk, which replaces what is there.
		"crypt over a disk": connect(t, "crypt", "", map[string]string{"remote": under, "password": password["password"], "filename_encryption": "off", "suffix": "none"}),
	} {
		at := throughRclone(t, id)
		if name == "crypt over a disk" {
			at.write("a", "A") // others would not be shown
		}
		if err := files.Move(t.Context(), newMove(at, "a", "b", wire.File)); !errors.Is(err, queue.ErrCannotMove) || wire.CodeOf(err) != wire.CodeCannotMove {
			t.Errorf("%s: got error %v, want ErrCannotMove", name, err)
		}
		if err := files.CanMove(t.Context(), at.at("a"), wire.File); !errors.Is(err, queue.ErrCannotMove) || wire.CodeOf(err) != wire.CodeCannotMove {
			t.Errorf("%s: before: got error %v, want ErrCannotMove", name, err)
		}
		if _, err := files.TrashFolder(t.Context(), at.at(""), "op1"); name != "crypt over a disk" && !errors.Is(err, queue.ErrCannotMove) {
			t.Errorf("%s: a trash: got error %v, want ErrCannotMove", name, err)
		}
	}
	mem.wantFile(t, "a", "A")
}

// rclone gives the wrong server the order if the two places are in two parts of a combine.
func TestMoveInACombine(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	a, b := webDAV(t, nil), webDAV(t, nil)
	a.write("report.txt", "report of A")
	b.write("report.txt", "report of B")
	both := &target{id: connect(t, "combine", "", map[string]string{"upstreams": "a=" + a.id + ": b=" + b.id + ":"})}
	if err := files.Move(t.Context(), newMove(both, "a/report.txt", "b/moved.txt", wire.File)); !errors.Is(err, queue.ErrCannotMove) {
		t.Errorf("got error %v, want ErrCannotMove", err)
	}
	wantRefused(t, files.Move(t.Context(), newMove(both, "a", "c", wire.Folder)), wire.CodeBadRequest)
	wantRefused(t, files.CanMove(t.Context(), both.at("a"), wire.Folder), wire.CodeBadRequest)
	if err := files.CanMove(t.Context(), both.at("b/report.txt"), wire.File); err != nil {
		t.Error(err)
	}
	if err := files.Move(t.Context(), newMove(both, "b/report.txt", "b/moved.txt", wire.File)); err != nil {
		t.Error(err)
	}
	wantTree(t, a.root, map[string]string{"report.txt": "report of A"})
	wantTree(t, b.root, map[string]string{"moved.txt": "report of B"})
}

// For files, a wrapper calls the Move of the backend below, which replaces what has the new name. Over
// SMB and FTP, that can also be a file whose name differs only in case.
func TestMoveThroughAWrapperReplacesNothing(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	for name, below := range map[string]*target{
		"smb": smbShare(t, "data", nil), "ftp": ftpServer(t, ftpConfig{ignoresCase: true}),
		"sftp": openSSH(t, nil), "local": localDisk(t),
	} {
		below.write("docs/photo.jpg", "the only photo")
		below.write("docs/other.jpg", "another")
		before := tree(t, below.root)
		c, err := connections.Connection(below.id)
		if err != nil {
			t.Fatal(err)
		}
		all := &target{id: connect(t, "combine", "", map[string]string{"upstreams": "x=" + below.id + ":" + c.Root})}
		for _, place := range []string{"x/docs/PHOTO.JPG", "x/docs/photo.jpg", "x/docs/new.jpg"} {
			if err := files.Move(t.Context(), newMove(all, "x/docs/other.jpg", place, wire.File)); !errors.Is(err, queue.ErrCannotMove) && err != queue.ErrExists {
				t.Errorf("%s to %s: got error %v, want ErrCannotMove", name, place, err)
			}
		}
		wantTree(t, below.root, before)
		if err := files.Move(t.Context(), newMove(all, "x/docs", "x/new", wire.Folder)); err != nil {
			t.Errorf("%s: a folder: %v", name, err)
		}
		wantTree(t, below.root, map[string]string{"new/": "", "new/photo.jpg": "the only photo", "new/other.jpg": "another"})
	}
}

// A server that lets nobody look into a folder says the same about each name in it. That does not mean that a thing has
// arrived there, also if nobody knows whether a MOVE was sent, and the thing is not at its old place.
func TestMoveAgainToAClosedFolder(t *testing.T) {
	t.Parallel()
	for _, isShown := range []bool{true, false} {
		to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
			isClosed := strings.HasPrefix(r.URL.Path, "/closed/") && (!isShown || strings.TrimPrefix(r.URL.Path, "/closed/") != "")
			if isClosed && r.Method != "MOVE" {
				w.WriteHeader(http.StatusForbidden)
			}
			return isClosed && r.Method != "MOVE"
		})
		to.write("closed/x", "X")
		m := newMove(to, "a", "closed/new", wire.File)
		m.Again = true
		if err := New(runtime).Move(t.Context(), m); err == nil || errors.Is(err, queue.ErrPartly) {
			t.Errorf("shown %v: got error %v", isShown, err)
		}
		m.Ask = true
		if err := New(runtime).Move(t.Context(), m); err == nil || errors.Is(err, queue.ErrPartly) {
			t.Errorf("shown %v, only asked: got error %v", isShown, err)
		}
	}
	// If the connection is lost before anybody knows that, the server has refused nothing.
	to := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/"+nobody) {
			panic(http.ErrAbortHandler)
		}
		isNew := r.URL.Path == "/new"
		if isNew {
			w.WriteHeader(http.StatusForbidden)
		}
		return isNew
	})
	m := newMove(to, "a", "new", wire.File)
	m.Again = true
	if err := New(runtime).Move(t.Context(), m); !wire.CodeOf(err).Retryable() {
		t.Errorf("a lost connection: got error %v", err)
	}
}
