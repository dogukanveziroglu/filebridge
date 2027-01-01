package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	system "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// lensOn saves a connection that is built on places of others.
func (s *fakeStore) lensOn(id, typ string, on ...wire.Reference) string {
	_ = s.Add(store.Connection{ID: id, Label: id, Type: typ, BuildsOn: on})
	return id
}

// The files of a connection that is built on another one come from there, with a root of its own in between.
func TestListThroughLenses(t *testing.T) {
	r, s := testRuntime(t, nil)
	root := t.TempDir()
	if err := errors.Join(os.MkdirAll(filepath.Join(root, "work", "docs", "deep"), 0o700), os.WriteFile(filepath.Join(root, "work", "docs", "a.txt"), []byte("abc"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(store.Connection{ID: "c_disk", Label: "disk", Type: "local", Root: filepath.Join(root, "work")}); err != nil {
		t.Fatal(err)
	}
	server := trustedServer(t, s, "c_nas", testssh.Config{Dir: root})
	s.lensOn("c_docs", "alias", wire.Reference{Connection: "c_disk", Path: "docs"})
	s.lensOn("c_all", "combine", wire.Reference{Connection: "c_docs", Name: "here"}, wire.Reference{Connection: "c_nas", Path: "work", Name: "there"})
	for place, want := range map[string]string{
		"c_docs:": "a.txt deep", "c_all:": "here there", "c_all:here": "here/a.txt here/deep", "c_all:there/docs": "there/docs/a.txt there/docs/deep",
	} {
		id, path, _ := strings.Cut(place, ":")
		listing, err := r.List(t.Context(), id, path)
		var got []string
		for _, e := range listing.Entries {
			got = append(got, e.Path)
		}
		slices.Sort(got)
		if err != nil || !listing.Complete || strings.Join(got, " ") != want {
			t.Errorf("%s: %q, %v", place, got, err)
		}
	}
	for place, want := range map[string]wire.EntryKind{"c_docs:a.txt": wire.File, "c_docs:": wire.Folder, "c_all:there/docs/deep": wire.Folder, "c_all:here": wire.Folder, "c_all:": wire.Folder} {
		id, path, _ := strings.Cut(place, ":")
		if e, err := r.Stat(t.Context(), id, path); err != nil || e.Kind != want || e.Path != path || e.Name != path[strings.LastIndex(path, "/")+1:] {
			t.Errorf("%s: got %+v, %v", place, e, err)
		}
	}
	_, err := r.Stat(t.Context(), "c_docs", "gone")
	if e := wantCode(t, err, wire.CodePathNotFound); strings.Contains(e.Message, "docs/gone") {
		t.Errorf("got %v", e)
	}
	_, err = r.List(t.Context(), "c_docs", "../docs")
	wantCode(t, err, wire.CodeBadRequest)
	_, err = r.List(t.Context(), "c_all", "nowhere")
	wantCode(t, err, wire.CodePathNotFound)

	// Without its server, a part says so, and which connection that is. The others can be listed.
	server.Close()
	r.Invalidate("c_nas")
	_, err = r.List(t.Context(), "c_all", "there")
	if e := wantCode(t, err, wire.CodeRemoteUnreachable); e.Details == nil || e.Details.Connection != "c_nas" {
		t.Errorf("got %v with %+v", e, e.Details)
	}
	if _, err := r.List(t.Context(), "c_all", "here"); err != nil {
		t.Error(err)
	}
}

// Whoever has forgotten that a connection is built on another one gets an error, and never the files at a wrong place.
func TestNobodyOpensALens(t *testing.T) {
	r, s := testRuntime(t, nil)
	below := wire.Reference{Connection: wire.LocalID, Path: inBuiltIn(t.TempDir())}
	for _, typ := range []string{"alias", "combine", "hasher", "crypt"} {
		s.lensOn("c_"+typ, typ, below)
		err := openOnly(r, "c_"+typ)
		if e := wantCode(t, err, wire.CodeInternal); !strings.Contains(e.Message, "is built on another connection") {
			t.Errorf("%s: got %v", typ, e)
		}
	}
	if err := r.MayChange(t.Context(), wire.Location{Connection: "c_alias", Path: "a"}, true); err != nil {
		t.Error(err)
	}
}

// What rclone opens itself still reads its own options, and what stands on it finds its servers.
func TestBuiltOnByReference(t *testing.T) {
	r, s := testRuntime(t, nil)
	if err := s.Add(store.Connection{ID: "c_s3", Label: "s3", Type: "s3", Root: "bucket"}); err != nil {
		t.Fatal(err)
	}
	s.lensOn("c_docs", "alias", wire.Reference{Connection: "c_s3", Path: "docs"})
	s.lensOn("c_all", "combine", wire.Reference{Connection: "c_docs", Name: "a"}, wire.Reference{Connection: wire.LocalID, Path: "home", Name: "b"})
	s.add("c_old", "crypt", map[string]string{"remote": "c_docs:x", "password": obscure.MustObscure("x")})
	for from, want := range map[string]string{"c_docs:x": "c_s3:bucket/docs/x", "c_all:": "c_docs: local:home", "c_all:a/y": "c_docs:y", "c_all:none": "", "c_old:": "c_docs:x"} {
		id, path, _ := strings.Cut(from, ":")
		_, places, err := r.BuiltOn(wire.Location{Connection: id, Path: path}, false)
		var got []string
		for _, at := range places {
			got = append(got, at.Connection+":"+at.Path)
		}
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s: %q, %v; want %q", from, got, err, want)
		}
	}
}

func on(connection, path string) wire.Reference {
	return wire.Reference{Connection: connection, Path: path}
}

// addVault saves an encrypted folder in vault of c_nas, or in another one, with a password.
func (s *fakeStore) addVault(id, password string, on wire.Reference, settings ...string) string {
	options := map[string]string{"password": obscure.MustObscure(password)}
	for i := 0; i < len(settings); i += 2 {
		options[settings[i]] = settings[i+1]
	}
	_ = s.Add(store.Connection{ID: id, Label: "Vault", Type: "crypt", Options: options, BuildsOn: []wire.Reference{on}})
	return id
}

// onServer has a server with an encrypted folder in it, which counts what it is asked for.
type onServer struct {
	*testssh.Server
	r            *Runtime
	s            *fakeStore
	lists, reads atomic.Int64
	isBroken     atomic.Bool // no file can be read
	v            vault
	made         map[string]bool
}

// folder makes a folder, with those above it, unless it is there.
func (o *onServer) folder(path string) {
	if path == "" || o.made[path] {
		return
	}
	o.folder(path[:strings.LastIndexByte(path, '/')])
	o.Mkdir(path)
	o.made[path] = true
}

var inVault = on("c_nas", "vault")

func newOnServer(t *testing.T, onList func(path string)) *onServer {
	t.Helper()
	o := &onServer{made: map[string]bool{}}
	o.r, o.s = testRuntime(t, func(l *limits) { l.growing = 10 * time.Millisecond })
	o.Server = trustedServer(t, o.s, "c_nas", testssh.Config{
		OnList: func(path string) {
			o.lists.Add(1)
			if onList != nil {
				onList(path)
			}
		},
		OnRead: func(string, int64) error {
			if o.reads.Add(1); o.isBroken.Load() {
				return errors.New("input/output error")
			}
			return nil
		},
	})
	o.folder("/vault")
	o.v = newVault(t, "/vault", "right")
	return o
}

// seal writes a file of rclone to the server.
func (o *onServer) seal(t *testing.T, v vault, path, content string) {
	t.Helper()
	in, err := v.cipher.EncryptData(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := io.ReadAll(in)
	if err != nil {
		t.Fatal(err)
	}
	at := v.dir + "/" + v.cipher.EncryptFileName(path)
	o.folder(at[:strings.LastIndexByte(at, '/')])
	o.WriteFile(at, string(stored))
}

func (o *onServer) isSettled(t *testing.T, id string) bool {
	t.Helper()
	c, err := o.s.Connection(id)
	if err != nil {
		t.Fatal(err)
	}
	return c.Settled
}

func mayChange(t *testing.T, r *Runtime, id string, seals bool) error {
	t.Helper()
	return r.MayChange(t.Context(), wire.Location{Connection: id, Path: "new.txt"}, seals)
}

// With a password that fits, the engine looks once. With another one, nothing is written until somebody enters the right one.
func TestMayChange(t *testing.T) {
	o := newOnServer(t, nil)
	o.seal(t, o.v, "letter.txt", "hello")
	o.s.addVault("c_vault", "wrong", inVault)
	o.s.lensOn("c_docs", "alias", wire.Reference{Connection: "c_vault", Path: "docs"})
	for _, seals := range []bool{true, false} {
		err := mayChange(t, o.r, "c_vault", seals)
		if e := wantCode(t, err, wire.CodeWrongPassword); !strings.Contains(e.Message, "not the password of “Vault”") || e.Details != nil {
			t.Errorf("got %v with %+v", e, e.Details)
		}
		if e := wantCode(t, mayChange(t, o.r, "c_docs", seals), wire.CodeWrongPassword); e.Details == nil || e.Details.Connection != "c_vault" {
			t.Errorf("got %v with %+v", e, e.Details)
		}
	}
	if o.isSettled(t, "c_vault") {
		t.Error("the wrong password stays")
	}
	if err := o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("right")})); err != nil {
		t.Fatal(err)
	}
	if err := mayChange(t, o.r, "c_docs", true); err != nil || !o.isSettled(t, "c_vault") {
		t.Fatalf("got %v", err)
	}
	asked := o.lists.Load() + o.reads.Load()
	for range 5 {
		if err := errors.Join(mayChange(t, o.r, "c_vault", true), mayChange(t, o.r, "c_docs", false)); err != nil {
			t.Fatal(err)
		}
	}
	if now := o.lists.Load() + o.reads.Load(); now != asked {
		t.Errorf("the server was asked %d times more", now-asked)
	}

	// Once the connection below has changed, nobody knows whether the same files are there. A password that is settled stays, but nothing new
	// is written where it opens nothing. What is there can still be moved and deleted.
	if err := o.r.Edit("c_nas", nil, func(c *store.Connection) error { c.Root = "other"; return nil }); err != nil {
		t.Fatal(err)
	}
	o.seal(t, newVault(t, "/other/vault", "another one"), "letter.txt", "hello")
	if e := wantCode(t, mayChange(t, o.r, "c_docs", true), wire.CodeCannotWrite); e.Details == nil || e.Details.Connection != "c_vault" || !strings.Contains(e.Message, "opens with its password any more") {
		t.Errorf("got %v", e)
	}
	asked = o.lists.Load() + o.reads.Load()
	wantCode(t, mayChange(t, o.r, "c_docs", true), wire.CodeCannotWrite)
	if err := mayChange(t, o.r, "c_docs", false); err != nil {
		t.Error(err)
	}
	if now := o.lists.Load() + o.reads.Load(); now != asked {
		t.Errorf("for the next file of a transfer, the server was asked %d times", now-asked)
	}
	if l, err := o.r.List(t.Context(), "c_vault", ""); err != nil || len(l.Entries) != 1 || l.Entries[0].Kind != wire.Foreign { // the files of somebody else
		t.Errorf("got %+v, %v", l, err)
	}
}

// After a power failure, a disk has the name of a file and not all of its content, and the engine looks anew. If something was written with the
// password already, a name that opens is enough to say that it is right, and an update can replace the file. Names that everybody can read say nothing.
func TestMayChangeWhereAllFilesAreDamaged(t *testing.T) {
	const denied, wrong = wire.CodeCannotWrite, wire.CodeWrongPassword
	for what, test := range map[string]struct {
		damage          func(stored string) string
		readable, typed wire.Code // what a folder with readable names says, and a password with which nothing was written yet
	}{
		"cut in its first block": {func(stored string) string { return stored[:60_000] }, denied, wrong},
		"only zeros are left":    {func(stored string) string { return strings.Repeat("\x00", len(stored)) }, "", wrong},
		"nothing is left":        {func(string) string { return "" }, "", ""},
	} {
		t.Run(what, func(t *testing.T) {
			o := newOnServer(t, nil)
			o.folder("/readable")
			readable := newVault(t, "/readable", "right", "filename_encryption", "off")
			o.s.addVault("c_vault", "right", inVault)
			o.s.addVault("c_readable", "right", on("c_nas", "readable"), "filename_encryption", "off")
			for _, v := range []vault{o.v, readable} {
				o.seal(t, v, "film", strings.Repeat("a part of it", 10_000))
			}
			if err := errors.Join(mayChange(t, o.r, "c_vault", true), mayChange(t, o.r, "c_readable", true)); err != nil {
				t.Fatal(err)
			}
			for _, v := range []vault{o.v, readable} {
				at := v.dir + "/" + v.cipher.EncryptFileName("film")
				stored, _ := o.ReadFile(at)
				o.WriteFile(at, test.damage(stored))
			}
			o.r.Invalidate("c_nas")
			o.s.addVault("c_typed", "right", inVault)
			for id, want := range map[string]wire.Code{"c_vault": "", "c_readable": test.readable, "c_typed": test.typed} {
				err := mayChange(t, o.r, id, true)
				if (err != nil || want != "") && wire.CodeOf(err) != want {
					t.Errorf("%s: got %v, want %q", id, err, want)
				}
				if want == denied && !strings.Contains(err.Error(), "If its files are damaged, delete them") {
					t.Errorf("%s: nobody says what helps: %v", id, err)
				}
			}
			if state, err := o.r.Encryption(t.Context(), "c_vault"); state != wire.LookFits || err != nil {
				t.Errorf("the check says %q, %v", state, err)
			}
		})
	}
}

// An answer that comes after somebody has entered another password would shut a gate that nobody opens any more.
func TestOldAnswerAboutAPassword(t *testing.T) {
	o := newOnServer(t, nil)
	o.s.addVault("c_vault", "first", inVault)
	old, err := o.s.Connection("c_vault")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.r.wrongPassword(old, wire.Location{Connection: "c_vault"}); wire.CodeOf(err) != wire.CodeWrongPassword {
		t.Errorf("got %v", err)
	}
	o.s.addVault("c_vault", "second", inVault)
	asked := 0
	if err := o.r.withVault("c_vault", func(c store.Connection) error {
		if asked++; asked == 1 {
			return o.r.wrongPassword(old, wire.Location{Connection: "c_vault"})
		}
		return nil
	}); err != nil || asked != 2 {
		t.Errorf("got %v after %d times", err, asked)
	}
}

// logText is a log that somebody reads while others can still write to it.
type logText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// What rclone itself opens above an encrypted folder has the plain names. They stay out of the log, also those of damaged files, of files that a
// chunker or a compress has not written, and of folders from before v1.76: until then, rclone left the end of one alone if it looked like a version.
func TestPlainNamesAreNotInTheLog(t *testing.T) {
	for _, encryption := range []string{"standard", "obfuscate"} {
		t.Run(encryption, func(t *testing.T) {
			var log logText
			r, s := runtimeWithLog(t, &log, nil)
			root := t.TempDir()
			s.addDisk(t, "c_disk", root)
			s.addVault("c_vault", "right", on("c_disk", ""), "filename_encryption", encryption)
			s.addDisk(t, "c_plain", t.TempDir())
			s.lensOn("c_union", "union", on("c_vault", ""), on("c_plain", "")) // here rclone opens the names itself
			s.lensOn("c_side", "combine", wire.Reference{Connection: "c_vault", Name: "side"})
			s.addVault("c_inner", "another one", on("c_vault", ""), "filename_encryption", encryption)
			v := newVault(t, root, "right", "filename_encryption", encryption)
			old := v.cipher.EncryptFileName("private papers-v2026-01-02-030405-678") // as that of a file
			if err := os.Mkdir(filepath.Join(root, old), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"private.txt", "private folder/private.txt", "private.rclone_chunk.000", "private.rclone_chunk.002", "private.rclone_chunk._meta", "private.rclone_chunk.001..tmp_9999999999"} {
				v.write(name, 100)
			}
			writeFile(t, filepath.Join(root, v.cipher.EncryptFileName("private and damaged")), "x")
			l, err := r.List(t.Context(), "c_vault", "")
			if err != nil || !strings.Contains(listed(l), "file private and damaged, ") || !strings.Contains(listed(l), "foreign "+old) {
				t.Errorf("got %s, %v", listed(l), err)
			}
			for i, below := range []wire.Reference{on("c_vault", ""), on("c_vault", "private folder"), on("c_union", ""), on("c_side", "side"), on("c_inner", "")} {
				for _, kind := range []string{"union", "chunker", "compress"} {
					id := fmt.Sprint("c_", kind, i)
					if s.lensOn(id, kind, below); kind == "union" {
						s.lensOn(id, kind, below, on("c_plain", ""))
					}
					for _, folder := range []string{"", "private folder"} {
						if _, err := r.List(t.Context(), id, folder); err != nil {
							t.Logf("%s: %v", id, err)
						}
					}
					if kind != "compress" && below.Path == "" && below.Connection != "c_inner" && readThrough(t, r, id, "private folder/private.txt") == "" {
						t.Errorf("%s: nothing was read", id)
					}
				}
			}
			for line := range strings.Lines(log.String()) {
				if strings.Contains(line, "private") {
					t.Errorf("the log has %s", line)
				}
			}
			if log.String() == "" {
				t.Error("the log is empty")
			}
		})
	}
}

// listed returns the entries of a list as "kind path".
func listed(l wire.Listing) string {
	var all []string
	for _, e := range l.Entries {
		all = append(all, string(e.Kind)+" "+e.Path)
	}
	slices.Sort(all)
	return strings.Join(all, ", ")
}

// If nobody can read the store, nobody knows whether there is an encrypted folder on the way.
func TestMayChangeWithALockedStore(t *testing.T) {
	o := newOnServer(t, nil)
	o.s.addVault("c_vault", "right", inVault)
	o.s.lensOn("c_docs", "alias", on("c_vault", "docs"))
	for _, id := range []string{"c_vault", "c_docs"} {
		o.s.locked = 1 // somebody opens it right after that
		if err := mayChange(t, o.r, id, false); wire.CodeOf(err) != wire.CodeStoreLocked || err == nil {
			t.Errorf("%s: got %v", id, err)
		}
	}
}

// In an empty folder everything is allowed, and the password stays from then on. As long as nothing is there, the engine looks each time.
func TestMayChangeInAnEmptyFolder(t *testing.T) {
	o := newOnServer(t, nil)
	o.s.addVault("c_vault", "right", inVault)
	if err := mayChange(t, o.r, "c_vault", false); err != nil || !o.isSettled(t, "c_vault") {
		t.Fatalf("got %v", err)
	}
	if err := mayChange(t, o.r, "c_vault", true); err != nil {
		t.Fatal(err)
	}
	o.seal(t, newVault(t, "/vault", "of another computer"), "letter.txt", "hello") // which has begun at the same time
	if err := mayChange(t, o.r, "c_vault", true); wire.CodeOf(err) != wire.CodeCannotWrite {
		t.Errorf("got %v", err)
	}

	// If the store cannot note that the password stays, nothing is written.
	o.s.addVault("c_next", "right", wire.Reference{Connection: "c_nas", Path: "next"})
	o.folder("/next")
	broken := errors.New("broken")
	o.s.onSettle = func() error { return broken }
	if err := mayChange(t, o.r, "c_next", true); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
}

// If somebody enters another password while the engine looks, the answer is about the new one.
func TestPasswordChangesMeanwhile(t *testing.T) {
	var once sync.Once
	var change func()
	o := newOnServer(t, func(string) { once.Do(func() { change() }) })
	o.seal(t, newVault(t, "/vault", "second"), "letter.txt", "hello")
	o.s.addVault("c_vault", "first", inVault)
	change = func() {
		if err := o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("second")})); err != nil {
			t.Error(err)
		}
	}
	if err := mayChange(t, o.r, "c_vault", true); err != nil || !o.isSettled(t, "c_vault") {
		t.Errorf("got %v", err)
	}
}

// Nobody waits for the end of a look with a password that somebody has replaced: in a large folder that takes long.
func TestLookEndsWithItsPassword(t *testing.T) {
	var o *onServer
	o = newOnServer(t, func(string) {
		if o.lists.Load() != 3 {
			return
		}
		if err := o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("second")})); err != nil {
			t.Error(err)
		}
	})
	for i := range 100 {
		o.folder(fmt.Sprintf("/vault/%03d", i))
	}
	o.s.addVault("c_vault", "first", inVault)
	if err := mayChange(t, o.r, "c_vault", true); err != nil || o.lists.Load() > 101+5 {
		t.Errorf("got %v after %d lists", err, o.lists.Load())
	}
}

// Neither may the last word be about an old password, nor the first change.
func TestPasswordChangesBeforeItIsSettled(t *testing.T) {
	o := newOnServer(t, nil)
	o.s.addVault("c_vault", "first", inVault)
	settled := 0
	o.s.onSettle = func() error {
		if settled++; settled == 1 {
			o.seal(t, newVault(t, "/vault", "second"), "letter.txt", "hello")
			return o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("second")}))
		}
		return nil
	}
	if err := mayChange(t, o.r, "c_vault", true); err != nil || settled != 2 || !o.isSettled(t, "c_vault") {
		t.Errorf("got %v after %d times", err, settled)
	}
}

// If the connection below leads somewhere else while the engine looks, the answer is about the new place.
func TestPlaceChangesMeanwhile(t *testing.T) {
	var once sync.Once
	var change func()
	o := newOnServer(t, func(string) { once.Do(func() { change() }) })
	o.seal(t, o.v, "letter.txt", "hello")
	o.seal(t, newVault(t, "/other/vault", "another one"), "letter.txt", "hello")
	o.s.addVault("c_vault", "right", inVault)
	change = func() {
		if err := o.r.Edit("c_nas", nil, func(c *store.Connection) error { c.Root = "/other"; return nil }); err != nil {
			t.Error(err)
		}
	}
	if err := mayChange(t, o.r, "c_vault", true); wire.CodeOf(err) != wire.CodeWrongPassword || o.isSettled(t, "c_vault") {
		t.Errorf("got %v", err)
	}
}

// All who ask at the same time get the answer of one look, and whoever goes away does not end it for the others.
func TestOneLookAtATime(t *testing.T) {
	begun, goOn := make(chan struct{}, 100), make(chan struct{})
	o := newOnServer(t, func(string) { begun <- struct{}{}; <-goOn })
	o.seal(t, o.v, "letter.txt", "hello")
	o.s.addVault("c_vault", "right", inVault)
	running := func() *looking {
		o.r.looks.mu.Lock()
		defer o.r.looks.mu.Unlock()
		if last := o.r.looks.all["c_vault"]; last != nil {
			return last.running
		}
		return nil
	}
	left := make(chan error, 1)
	alone, cancel := context.WithCancel(t.Context())
	go func() { left <- o.r.MayChange(alone, wire.Location{Connection: "c_vault"}, true) }()
	<-begun
	only := running()
	cancel()
	if err := <-left; wire.CodeOf(err) != wire.CodeRemoteTimeout {
		t.Errorf("got %v", err)
	}
	o.r.looks.mu.Lock()
	if !only.isStale { // or the next one would get the error about the end of this one
		t.Error("whoever comes now takes the answer of a look that was given up")
	}
	o.r.looks.mu.Unlock()
	eventually(t, "the look has ended with the only one who wanted it", func() bool { return running() == nil })
	o.lists.Store(0)

	leaves, leave := context.WithCancel(t.Context())
	go func() { left <- o.r.MayChange(leaves, wire.Location{Connection: "c_vault"}, true) }()
	<-begun
	errs := make(chan error, 10)
	for range cap(errs) {
		go func() { errs <- mayChange(t, o.r, "c_vault", true) }()
	}
	eventually(t, "all of them wait", func() bool {
		now := running()
		o.r.looks.mu.Lock()
		defer o.r.looks.mu.Unlock()
		return now != nil && now.waiting == cap(errs)+1
	})
	leave()
	if err := <-left; wire.CodeOf(err) != wire.CodeRemoteTimeout {
		t.Errorf("got %v", err)
	}
	close(goOn)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if n := o.lists.Load(); n > 2 { // of the folder, and of the one above to find the file
		t.Errorf("%d lists", n)
	}
}

// As long as the first block of a file is not whole, the right password does not open it either.
func TestLookAtAFileThatIsBeingWritten(t *testing.T) {
	var o *onServer
	var name, stored string
	written := 0
	o = newOnServer(t, func(path string) {
		if written > 0 && path == "/vault" { // each time that somebody looks, there is a bit more of it
			written += 100
			o.WriteFile(name, stored[:written])
		}
	})
	o.seal(t, o.v, "film.mkv", strings.Repeat("x", 50_000))
	name = "/vault/" + o.v.cipher.EncryptFileName("film.mkv")
	stored, _ = o.ReadFile(name)
	written = 20_000
	o.s.addVault("c_vault", "right", inVault)
	if e := wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword); !strings.Contains(e.Message, "so far shows whether its password is right") {
		t.Errorf("got %v", e)
	}
	written = 0
	o.WriteFile(name, stored)
	if err := mayChange(t, o.r, "c_vault", true); err != nil {
		t.Errorf("got %v", err)
	}
}

// The folder of such a file can be deleted before the second list, or closed. That does not end the look.
func TestLookWhileAFolderGoesAway(t *testing.T) {
	if system.GOOS == "windows" {
		t.Skip("the server of this test is on this computer, where nobody can delete a folder that is open")
	}
	for what, change := range map[string]func(folder string) error{
		"deleted": os.RemoveAll,
		"a file":  func(folder string) error { return errors.Join(os.RemoveAll(folder), os.WriteFile(folder, nil, 0o600)) },
		"closed":  func(folder string) error { return os.Chmod(folder, 0) },
	} {
		t.Run(what, func(t *testing.T) {
			if what == "closed" && os.Getuid() == 0 {
				t.Skip("nobody can shut a folder here")
			}
			r, s := testRuntime(t, func(l *limits) { l.growing = 10 * time.Millisecond })
			root := t.TempDir()
			folder := filepath.Dir(newVault(t, root, "wrong").write("docs/letter.txt", 100))
			t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
			var mu sync.Mutex
			lists := 0
			trustedServer(t, s, "c_nas", testssh.Config{Dir: root, Links: testssh.Honest, OnList: func(path string) {
				mu.Lock()
				defer mu.Unlock()
				if inBuiltIn(strings.TrimSuffix(path, "/")) == inBuiltIn(folder) {
					if lists++; lists == 2 {
						if err := change(folder); err != nil {
							t.Error(err)
						}
					}
				}
			}})
			s.addVault("c_vault", "right", on("c_nas", inBuiltIn(root)))
			state, err := r.Encryption(t.Context(), "c_vault")
			if err != nil || state != wire.LookWrong { // because of the name of the folder
				t.Errorf("got %q, %v", state, err)
			}
			if lists != 2 {
				t.Errorf("%d lists", lists)
			}
		})
	}
}

// An unfinished copy that nobody can read can be of another password. So the folder does not count as empty, which would settle this one.
func TestUnfinishedCopyThatCannotBeRead(t *testing.T) {
	o := newOnServer(t, nil)
	o.seal(t, newVault(t, "/vault", "wrong"), "x", strings.Repeat("x", 70_000))
	name := "/vault/" + newVault(t, "/vault", "wrong").cipher.EncryptFileName("x")
	content, _ := o.ReadFile(name)
	o.Remove(name)
	o.WriteFile("/vault/"+oneTemporary, content)
	o.isBroken.Store(true)
	o.s.addVault("c_vault", "right", inVault)
	if e := wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword); !strings.Contains(e.Message, "so far shows whether its password is right") || o.isSettled(t, "c_vault") {
		t.Errorf("got %v", e)
	}
}

// After twenty folders without a file nobody knows anything. The next look goes on from there.
func TestLookGoesOn(t *testing.T) {
	o := newOnServer(t, nil)
	for i := range 45 {
		o.folder(fmt.Sprintf("/vault/%03d", i))
	}
	o.r.limits.typed = 0
	o.v.dir = "/vault/044"
	o.seal(t, o.v, "letter.txt", "hello")
	o.s.addVault("c_vault", "right", inVault, "directory_name_encryption", "false")
	for i, want := range []wire.LookState{wire.LookUnknown, wire.LookUnknown, wire.LookFits} {
		if i == 1 {
			if e := wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword); !strings.Contains(e.Message, "so far shows whether its password is right") {
				t.Errorf("got %v", e)
			}
			continue
		}
		if state, err := o.r.Encryption(t.Context(), "c_vault"); err != nil || state != want {
			t.Errorf("look %d: got %q, %v", i, state, err)
		}
	}
	if err := mayChange(t, o.r, "c_vault", true); err != nil {
		t.Error(err)
	}
}

// Before each folder and each file, a look asks whether it may go there. Only a no is about what is there: if the disk says nothing, for example,
// the look has not ended, and the next one sees everything.
func TestLookThatCannotAskWhereItMayGo(t *testing.T) {
	for silent, file := range map[string]string{"vault": "vault/a.bin", "vault/000": "vault/000/a.bin", "vault/a.bin": "vault/a.bin"} {
		t.Run(silent, func(t *testing.T) {
			o := newOnServer(t, nil)
			for i := range 25 {
				o.folder(fmt.Sprintf("/vault/%03d", i))
			}
			in, err := o.v.cipher.EncryptData(strings.NewReader("hello"))
			if err != nil {
				t.Fatal(err)
			}
			stored, err := io.ReadAll(in)
			if err != nil {
				t.Fatal(err)
			}
			o.WriteFile("/"+file, string(stored))
			o.s.addVault("c_vault", "right", inVault, "filename_encryption", "off", "directory_name_encryption", "false")
			isAsked := false
			o.r.MayEnter = func(_ context.Context, at wire.Location) error {
				if at.Path != silent || isAsked {
					return nil
				}
				isAsked = true
				return wire.Errorf(wire.CodeRemoteTimeout, "the disk does not answer")
			}
			_, err = o.r.Encryption(t.Context(), "c_vault")
			wantCode(t, err, wire.CodeRemoteTimeout)
			if state, err := o.r.Encryption(t.Context(), "c_vault"); err != nil || state != wire.LookFits {
				t.Errorf("then got %q, %v", state, err)
			}
		})
	}
}

// What a look has seen some time ago can be another folder by now. So an empty folder is one only if one look has seen all of it.
func TestLookThatGoesOnMuchLater(t *testing.T) {
	o := newOnServer(t, nil)
	for i := range 25 {
		o.folder(fmt.Sprintf("/vault/%02d", i))
	}
	o.r.limits.typed = 0
	o.s.addVault("c_vault", "wrong", inVault)
	wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword)
	o.seal(t, o.v, "letter.txt", "hello") // by another computer
	if e := wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword); !strings.Contains(e.Message, "not the password") || o.isSettled(t, "c_vault") {
		t.Errorf("got %v", e)
	}

	o.Remove("/vault/" + o.v.cipher.EncryptFileName("letter.txt"))
	wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword)
	if err := mayChange(t, o.r, "c_vault", true); err != nil || !o.isSettled(t, "c_vault") {
		t.Errorf("nothing is there: got %v", err)
	}
}

// Whoever wants to change something waits until everything was seen, also behind somebody who only reads and does not wait for that. Or a check
// and a change in turn would each begin anew, and never get to the end.
func TestLookAtManyEmptyFolders(t *testing.T) {
	begun, goOn := make(chan struct{}, 100), make(chan struct{})
	o := newOnServer(t, func(string) { begun <- struct{}{}; <-goOn })
	for i := range 25 {
		o.folder(fmt.Sprintf("/vault/%02d", i))
	}
	o.s.addVault("c_vault", "right", inVault)
	reads, changes := make(chan error, 1), make(chan error, 1)
	go func() { reads <- o.r.fits(t.Context(), wire.Location{Connection: "c_vault"}) }()
	<-begun
	go func() { changes <- mayChange(t, o.r, "c_vault", true) }()
	eventually(t, "both wait", func() bool {
		o.r.looks.mu.Lock()
		defer o.r.looks.mu.Unlock()
		return o.r.looks.all["c_vault"].running.waiting == 2
	})
	close(goOn)
	if err := errors.Join(<-reads, <-changes); err != nil || !o.isSettled(t, "c_vault") {
		t.Errorf("got %v", err)
	}
}

// soon returns the error of a call that must not wait for the server.
func soon(t *testing.T, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("it waits for the end of the look")
		return nil
	}
}

// The first change that nothing has allowed yet does not wait longer than a program in a volume, but the look goes on to its end without it.
// What that has found counts for whoever asks right after it, and later ones look at everything once more, or nobody could ever write there.
func TestChangeDoesNotWaitForALongLook(t *testing.T) {
	goOn := make(chan struct{})
	o := newOnServer(t, func(string) { <-goOn })
	release := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(release)
	for i := range 45 {
		o.folder(fmt.Sprintf("/vault/%02d", i))
	}
	o.s.addVault("c_vault", "right", inVault)
	o.r.limits.changes = time.Millisecond
	wantCode(t, soon(t, func() error { return mayChange(t, o.r, "c_vault", true) }), wire.CodeWrongPassword)
	o.r.limits.changes = time.Hour
	release()
	last := func(took time.Duration) (state wire.LookState) {
		eventually(t, "the look has ended", func() bool {
			o.r.looks.mu.Lock()
			defer o.r.looks.mu.Unlock()
			l := o.r.looks.all["c_vault"]
			l.took, state = took, l.state
			return l.running == nil
		})
		return state
	}
	if state := last(time.Hour); state != wire.LookEmpty {
		t.Fatalf("got %q", state)
	}
	asked := o.lists.Load()
	if err := mayChange(t, o.r, "c_vault", true); err != nil || !o.isSettled(t, "c_vault") || o.lists.Load() != asked {
		t.Errorf("got %v after %d lists more", err, o.lists.Load()-asked)
	}

	// Without the time to see everything at once, a check gets there step by step, and the next change begins with all of it.
	o.r.Invalidate("c_vault")
	o.s.addVault("c_vault", "right", inVault)
	o.r.limits.typed = 0
	for _, want := range []wire.LookState{wire.LookUnknown, wire.LookUnknown, wire.LookEmpty} {
		if state, err := o.r.Encryption(t.Context(), "c_vault"); err != nil || state != want {
			t.Errorf("got %q, %v; want %q", state, err, want)
		}
	}
	last(0)
	if err := mayChange(t, o.r, "c_vault", true); err != nil || !o.isSettled(t, "c_vault") {
		t.Errorf("got %v", err)
	}
}

// Whoever only reads waits for 20 lists at most, also if a check is looking already, but until then for what that finds.
func TestReaderBesideACheck(t *testing.T) {
	for _, isWrong := range []bool{false, true} {
		t.Run(fmt.Sprint("wrong ", isWrong), func(t *testing.T) {
			var lists atomic.Int64
			stop, goOn := int64(mostLists+2), make(chan struct{})
			if isWrong {
				stop = 1
			}
			o := newOnServer(t, func(string) {
				if lists.Add(1) >= stop {
					<-goOn
				}
			})
			release := sync.OnceFunc(func() { close(goOn) })
			t.Cleanup(release)
			for i := range 45 {
				o.folder(fmt.Sprintf("/vault/%02d", i))
			}
			if isWrong {
				o.seal(t, newVault(t, "/vault", "another one"), "letter.txt", "hello")
			}
			o.s.addVault("c_vault", "right", inVault)
			checks, reads := make(chan error, 1), make(chan error, 1)
			read := func() error { return o.r.fits(t.Context(), wire.Location{Connection: "c_vault"}) }
			go func() { _, err := o.r.Encryption(t.Context(), "c_vault"); checks <- err }()
			eventually(t, "the check waits for a list", func() bool { return lists.Load() == stop })
			if isWrong {
				go func() { reads <- read() }()
				eventually(t, "both wait", func() bool {
					o.r.looks.mu.Lock()
					defer o.r.looks.mu.Unlock()
					return o.r.looks.all["c_vault"].running.waiting == 2
				})
				release()
				wantCode(t, <-reads, wire.CodeWrongPassword)
			} else {
				if err := soon(t, read); err != nil {
					t.Error(err)
				}
				release()
			}
			if err := <-checks; err != nil {
				t.Error(err)
			}
		})
	}
}

// Once a check has said that a password fits, the recovery sheet does not call it untried. Nothing else that a check finds settles one.
func TestCheckOfAPassword(t *testing.T) {
	o := newOnServer(t, nil)
	check := func(want wire.LookState, isSettled bool) {
		t.Helper()
		if state, err := o.r.Encryption(t.Context(), "c_vault"); err != nil || state != want || o.isSettled(t, "c_vault") != isSettled {
			t.Errorf("got %q, %v; want %q, and settled %t", state, err, want, isSettled)
		}
	}
	o.s.addVault("c_vault", "wrong", inVault)
	check(wire.LookEmpty, false)
	o.seal(t, o.v, "letter.txt", "hello")
	check(wire.LookWrong, false)
	o.s.addVault("c_vault", "right", inVault)
	o.s.onSettle = func() error { return wire.Errorf(wire.CodeStoreSaveFailed, "the disk is full") }
	check(wire.LookFits, false)
	o.s.onSettle = func() error { // somebody enters another password at this moment
		o.s.onSettle = nil
		return o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("wrong")}))
	}
	check(wire.LookWrong, false)
	o.s.addVault("c_vault", "right", inVault)
	check(wire.LookFits, true)
}

// With a wrong password nothing opens and nothing is found. That is the error, and never an empty folder, a folder of others or a damaged file.
func TestReadingWithAWrongPassword(t *testing.T) {
	o := newOnServer(t, nil)
	o.seal(t, o.v, "docs/letter.txt", "hello")
	o.s.addVault("c_vault", "wrong", inVault)
	o.s.lensOn("c_docs", "alias", wire.Reference{Connection: "c_vault", Path: "docs"})
	ask := func(id string) map[string]error {
		_, list := o.r.List(t.Context(), id, "")
		_, below := o.r.List(t.Context(), id, "docs")
		_, stat := o.r.Stat(t.Context(), id, "letter.txt")
		place, err := o.r.Lenses().Below(t.Context(), wire.Location{Connection: id, Path: "letter.txt"}, wire.File)
		if err != nil {
			t.Fatal(err)
		}
		_, damaged := place.Open(strings.NewReader("no head"))
		return map[string]error{"a list": list, "a folder in it": below, "a file": stat, "a block": o.r.ErrorAt(t.Context(), damaged, place)}
	}
	first := ask("c_vault")
	asked := o.reads.Load()
	for what, err := range ask("c_vault") { // a program that looks for a hundred names does not cost a hundred looks
		wantCode(t, err, wire.CodeWrongPassword)
		if o.reads.Load() != asked {
			t.Errorf("%s: the engine has looked once more", what)
		}
	}
	for what, err := range first {
		if e := wantCode(t, err, wire.CodeWrongPassword); e.Details != nil && e.Details.Connection != "" {
			t.Errorf("%s: got %+v", what, e.Details)
		}
	}
	for what, err := range ask("c_docs") {
		if e := wantCode(t, err, wire.CodeWrongPassword); e.Details == nil || e.Details.Connection != "c_vault" {
			t.Errorf("%s: got %+v", what, e.Details)
		}
	}
	if err := o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("right")})); err != nil {
		t.Fatal(err)
	}
	for what, err := range ask("c_vault") {
		want := map[string]wire.Code{"a file": wire.CodePathNotFound, "a block": wire.CodeRemoteError}[what]
		if (err != nil) != (want != "") || err != nil && wire.CodeOf(err) != want {
			t.Errorf("%s: got %v, want %q", what, err, want)
		}
	}
	if o.isSettled(t, "c_vault") {
		t.Error("reading has settled the password")
	}
	// A folder in which nothing opens, beside others that do, belongs to somebody else.
	o.seal(t, newVault(t, "/vault/"+o.v.cipher.EncryptDirName("strange"), "wrong"), "letter.txt", "hello")
	l, err := o.r.List(t.Context(), "c_vault", "strange")
	if err != nil || len(l.Entries) != 1 || l.Entries[0].Kind != wire.Foreign || !l.Complete {
		t.Errorf("got %+v, %v", l, err)
	}

	// Without the server, that is the error, with its connection.
	o.r.Invalidate("c_vault")
	o.Close()
	o.r.Invalidate("c_nas")
	if e := wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeRemoteUnreachable); e.Details == nil || e.Details.Connection != "c_nas" {
		t.Errorf("got %v with %+v", e, e.Details)
	}
}

// Some lists show less clearly that nothing opens: disguised names do not look encrypted, with a wrong password one name in 254 opens to noise, and
// names of folders can be readable for everybody.
func TestListsThatHideAWrongPassword(t *testing.T) {
	for name, test := range map[string]struct {
		settings []string
		paths    func(n int) string
		files    int
	}{
		"disguised names":  {[]string{"filename_encryption", "obfuscate"}, func(n int) string { return fmt.Sprintf("letter %d.txt", n) }, 5},
		"many names":       {nil, func(n int) string { return fmt.Sprintf("letter %d.txt", n) }, 1500},
		"readable folders": {[]string{"directory_name_encryption", "false"}, func(n int) string { return [...]string{"letter.txt", "docs/letter.txt"}[n] }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOnServer(t, nil)
			v := newVault(t, "/vault", "right", test.settings...)
			for n := range test.files {
				o.seal(t, v, test.paths(n), "hello")
			}
			o.WriteFile("/vault/1. of somebody else.doc", "plain")
			for password, want := range map[string]wire.Code{"wrong": wire.CodeWrongPassword, "right": ""} {
				l, err := o.r.List(t.Context(), o.s.addVault("c_"+password, password, inVault, test.settings...), "")
				if want != "" {
					wantCode(t, err, want)
				} else if err != nil || !slices.ContainsFunc(l.Entries, func(e wire.Entry) bool { return e.Kind == wire.Foreign }) {
					t.Errorf("with the right one: %d entries, %v", len(l.Entries), err)
				}
			}
		})
	}
}

// The only name in a folder is the one in 254 that opens to noise with a wrong password. A list would show that noise. A file of the user can have such a name too.
func TestOnlyNameThatOpensToNoise(t *testing.T) {
	o := newOnServer(t, nil)
	v, other := newVault(t, "/vault", "right"), newVault(t, "/other", "right")
	wrong, err := lens.NewKey(map[string]string{"password": obscure.MustObscure("wrong")})
	if err != nil {
		t.Fatal(err)
	}
	name := ""
	for n := 0; name == "" && n < 10_000; n++ {
		if _, isOpen := wrong.Opens("", v.cipher.EncryptFileName(fmt.Sprintf("letter %d.txt", n)), wire.File); isOpen {
			name = fmt.Sprintf("letter %d.txt", n)
		}
	}
	o.seal(t, v, name, "hello")
	_, err = o.r.List(t.Context(), o.s.addVault("c_wrong", "wrong", inVault), "")
	wantCode(t, err, wire.CodeWrongPassword)

	o.seal(t, other, "a bell \a.txt", "hello")
	l, err := o.r.List(t.Context(), o.s.addVault("c_right", "right", on("c_nas", "other")), "")
	if err != nil || len(l.Entries) != 1 || l.Entries[0].Name != "a bell \a.txt" {
		t.Errorf("with the right one: %+v, %v", l.Entries, err)
	}
}

// An encrypted folder in another one: the password of the outer one comes first, because without it nobody can say anything about the inner one.
func TestVaultInAVault(t *testing.T) {
	o := newOnServer(t, nil)
	inner := newVault(t, "", "inner")
	in, err := inner.cipher.EncryptData(strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(in)
	o.seal(t, o.v, "deep/"+inner.cipher.EncryptFileName("letter.txt"), string(content))
	o.s.addVault("c_vault", "wrong", inVault)
	o.s.addVault("c_deep", "wrong", wire.Reference{Connection: "c_vault", Path: "deep"})
	for _, test := range []struct{ change, password, about string }{{"", "", "c_vault"}, {"c_vault", "right", ""}, {"c_deep", "inner", "-"}} {
		if test.change != "" {
			if err := o.r.Edit(test.change, nil, withOptions(map[string]string{"password": obscure.MustObscure(test.password)})); err != nil {
				t.Fatal(err)
			}
		}
		l, listErr := o.r.List(t.Context(), "c_deep", "")
		err := mayChange(t, o.r, "c_deep", true)
		if test.about == "-" {
			if err != nil || listErr != nil || len(l.Entries) != 1 || l.Entries[0].Path != "letter.txt" || *l.Entries[0].Size != 5 {
				t.Errorf("got %v and %+v, %v", err, l, listErr)
			}
			continue
		}
		for _, err := range []error{err, listErr} {
			e := wantCode(t, err, wire.CodeWrongPassword)
			if about := e.Details; (about == nil && test.about != "") || about != nil && about.Connection != test.about {
				t.Errorf("after %s: got %v with %+v", test.change, e, about)
			}
		}
	}
	if !o.isSettled(t, "c_vault") || !o.isSettled(t, "c_deep") {
		t.Error("not both passwords stay")
	}
}

// In an object store, where a folder is only a part of a name, a look is the same, and it reads no more than the first block of a file.
func TestLookInABucket(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := s3test.Start(t)
	if err := s.Add(store.Connection{ID: "c_s3", Label: "s3", Type: "s3", Root: s3test.Bucket, Options: server.Options()}); err != nil {
		t.Fatal(err)
	}
	s.addVault("c_vault", "right", on("c_s3", "vault"))
	if err := mayChange(t, r, "c_vault", true); err != nil { // there is no folder, and none is needed
		t.Fatal(err)
	}
	v := newVault(t, t.TempDir(), "right")
	for _, name := range []string{"small", "photos/large"} {
		stored, err := os.ReadFile(v.write(name, 300_000*(len(name)-5)))
		if err != nil {
			t.Fatal(err)
		}
		server.Put("vault/"+v.cipher.EncryptFileName(name), string(stored))
	}
	l, err := r.List(t.Context(), "c_vault", "")
	if err != nil || listed(l) != "file small, folder photos" {
		t.Errorf("got %s, %v", listed(l), err)
	}
	if e, err := r.Stat(t.Context(), "c_vault", "photos/large"); err != nil || *e.Size != 300_000*7 {
		t.Errorf("got %+v, %v", e, err)
	}
	for password, want := range map[string]wire.LookState{"right": wire.LookFits, "wrong": wire.LookWrong, "": wire.LookEncrypted} {
		if look, err := r.TryPassword(t.Context(), wire.NewLook{Connection: "c_s3", Path: "vault", Password: password}); err != nil || look.State != want {
			t.Errorf("with %q: got %+v, %v", password, look, err)
		}
	}
	if err := mayChange(t, r, "c_vault", true); err != nil {
		t.Error(err)
	}
}

// What nobody could read says nothing about a password, and neither do plain files that are read first. So a wrong password does not stay, and
// nothing is written with it.
func TestPasswordThatNothingHasTried(t *testing.T) {
	isWrong := func(t *testing.T, r *Runtime, s *fakeStore, code wire.Code) {
		t.Helper()
		wantCode(t, r.MayChange(t.Context(), wire.Location{Connection: "c_vault", Path: "new.txt"}, true), code)
		if c, err := s.Connection("c_vault"); err != nil || c.Settled {
			t.Errorf("the wrong password stays: %v", err)
		}
	}
	for _, names := range []string{"off", "obfuscate"} {
		settings := []string{"filename_encryption", names}
		t.Run("the files cannot be read, names "+names, func(t *testing.T) {
			o := newOnServer(t, nil)
			for i := range 5 {
				o.seal(t, newVault(t, "/vault", "right", settings...), fmt.Sprintf("photo %d.jpg", i), strings.Repeat("x", 1000))
			}
			o.s.addVault("c_vault", "wrong", inVault, settings...)
			o.isBroken.Store(true)
			isWrong(t, o.r, o.s, wire.CodeWrongPassword)
			o.isBroken.Store(false)
			isWrong(t, o.r, o.s, wire.CodeWrongPassword)
		})
	}
	readable := []string{"filename_encryption", "off"}
	t.Run("many plain files come first", func(t *testing.T) {
		o := newOnServer(t, nil)
		for i := range 6 {
			o.folder(fmt.Sprintf("/vault/a%d", i))
			for j := range 12 {
				o.WriteFile(fmt.Sprintf("/vault/a%d/%02d.txt", i, j), strings.Repeat(plainText, 3))
			}
		}
		o.seal(t, newVault(t, "/vault", "right", readable...), "photos/photo.jpg", strings.Repeat("x", 1000))
		o.s.addVault("c_vault", "wrong", inVault, readable...)
		isWrong(t, o.r, o.s, wire.CodeWrongPassword)
		if n := o.reads.Load(); n > 2*mostFiles+2 {
			t.Errorf("%d files were read", n)
		}
	})
	t.Run("everything is plain", func(t *testing.T) { // the files of the user, who thinks that they become encrypted
		o := newOnServer(t, nil)
		for i := range 3 {
			o.folder(fmt.Sprintf("/vault/album %d", i))
			o.WriteFile(fmt.Sprintf("/vault/album %d/beach.jpg", i), strings.Repeat(plainText, 3))
		}
		o.s.addVault("c_vault", "wrong", inVault)
		if e := wantCode(t, mayChange(t, o.r, "c_vault", true), wire.CodeWrongPassword); !strings.Contains(e.Message, "none of them is encrypted") {
			t.Errorf("got %v", e)
		}
		isWrong(t, o.r, o.s, wire.CodeWrongPassword)
	})
	t.Run("the folder is not there", func(t *testing.T) { // such as that of a disk that is not mounted
		o := newOnServer(t, nil)
		o.s.addVault("c_vault", "wrong", on("c_nas", "disk/vault"))
		isWrong(t, o.r, o.s, wire.CodePathNotFound)
		o.seal(t, newVault(t, "/disk/vault", "right"), "letter.txt", "hello")
		isWrong(t, o.r, o.s, wire.CodeWrongPassword)
		if err := o.r.Edit("c_vault", nil, withOptions(map[string]string{"password": obscure.MustObscure("right")})); err != nil {
			t.Fatal(err)
		}
		if err := mayChange(t, o.r, "c_vault", true); err != nil {
			t.Error(err)
		}
	})
	t.Run("a link in it leads nowhere", func(t *testing.T) { // such as one to a disk that is not mounted
		r, s := testRuntime(t, func(l *limits) { l.growing = 10 * time.Millisecond })
		root, disk := t.TempDir(), filepath.Join(t.TempDir(), "disk")
		if err := os.Symlink(disk, filepath.Join(root, "photos")); err != nil {
			t.Skip(err)
		}
		trustedServer(t, s, "c_nas", testssh.Config{Dir: root})
		s.addVault("c_vault", "wrong", on("c_nas", ""), readable...)
		isWrong(t, r, s, wire.CodeWrongPassword)
		newVault(t, disk, "right", readable...).write("a.jpg", 1000)
		isWrong(t, r, s, wire.CodeWrongPassword)
	})
	t.Run("a folder in it cannot be read", func(t *testing.T) {
		if system.GOOS == "windows" || os.Getuid() == 0 {
			t.Skip("nobody can shut a folder here")
		}
		r, s := testRuntime(t, func(l *limits) { l.growing = 10 * time.Millisecond })
		root := t.TempDir()
		s.addDisk(t, "c_disk", root)
		newVault(t, root, "right", readable...).write("photos/a.jpg", 1000)
		writeFile(t, filepath.Join(root, "README.txt"), plainText)
		s.addVault("c_vault", "wrong", on("c_disk", ""), readable...)
		photos := filepath.Join(root, "photos")
		if err := os.Chmod(photos, 0); err != nil {
			t.Fatal(err)
		}
		isWrong(t, r, s, wire.CodeWrongPassword)
		if err := os.Chmod(photos, 0o700); err != nil {
			t.Fatal(err)
		}
		isWrong(t, r, s, wire.CodeWrongPassword)
	})
}

// If only names are encrypted that everybody can read, nothing can say that the password is wrong, and nobody asks the server.
func TestNothingToTry(t *testing.T) {
	o := newOnServer(t, nil)
	o.WriteFile("/vault/letter.txt.bin", plainText)
	o.s.addVault("c_vault", "right", inVault, "filename_encryption", "off", "no_data_encryption", "true")
	state, err := o.r.Encryption(t.Context(), "c_vault")
	if err != nil || state != wire.LookPlain || mayChange(t, o.r, "c_vault", true) != nil || o.lists.Load()+o.reads.Load() > 0 {
		t.Errorf("got %q, %v after %d lists", state, err, o.lists.Load())
	}
	if state, err := o.r.Encryption(t.Context(), "c_nas"); err != nil || state != "" {
		t.Errorf("got %q, %v", state, err)
	}
	if state, err := o.r.Encryption(t.Context(), wire.LocalID); err != nil || state != "" {
		t.Errorf("got %q, %v", state, err)
	}
}
