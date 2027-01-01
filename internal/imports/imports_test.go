package imports

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/rcloneconf"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func TestSources(t *testing.T) {
	w := newWorld(t)
	home := w.computer.home
	sources := func() []wire.ImportSource {
		t.Helper()
		all, err := w.ImportSources(t.Context())
		if err != nil || len(all) != 2 || all[0].Source != wire.ImportRclone || all[1].Source != wire.ImportSSH {
			t.Fatalf("got %+v, %v", all, err)
		}
		return all
	}
	all := sources()
	if all[0].Found || all[0].Path != filepath.Join(home, ".config", "rclone", "rclone.conf") || all[1].Found || all[1].Path != filepath.Join(home, ".ssh", "config") {
		t.Errorf("without files: %+v", all)
	}
	// The order of rclone.
	for _, name := range []string{".rclone.conf", ".config/rclone/rclone.conf", "xdg/rclone/rclone.conf"} {
		w.env["XDG_CONFIG_HOME"] = filepath.Join(home, "xdg")
		if path := w.write(name, "x"); sources()[0] != (wire.ImportSource{Source: wire.ImportRclone, Path: path, Found: true}) {
			t.Errorf("with %s: %+v", name, sources()[0])
		}
	}
	if path := w.write(".ssh/config", "x"); sources()[1] != (wire.ImportSource{Source: wire.ImportSSH, Path: path, Found: true}) {
		t.Errorf("ssh: %+v", sources()[1])
	}
	w.computer.home = ""
	if _, err := w.ImportSources(t.Context()); wire.CodeOf(err) != wire.CodeInternal {
		t.Errorf("without a home folder: %v", err)
	}
}

func TestFilesThatAreNotRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("another system has other rules")
	}
	w := newWorld(t)
	path := w.write(".ssh/config", "")
	ask := func() error {
		_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
		return err
	}
	if err := ask(); err != nil {
		t.Errorf("a file in good order: %v", err)
	}
	for _, mode := range []os.FileMode{0o620, 0o602} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		err := ask()
		wantError(t, err, wire.CodeFileInvalid, wire.Details{})
		if !strings.Contains(err.Error(), "chmod go-w '"+path+"'") {
			t.Errorf("%v does not say what to do", err)
		}
	}
	replace := func(with func() error) {
		t.Helper()
		if err := errors.Join(os.Remove(path), with()); err != nil {
			t.Fatal(err)
		}
	}
	replace(func() error { return os.WriteFile(path, make([]byte, maxFile+1), 0o600) })
	wantError(t, ask(), wire.CodeFileInvalid, wire.Details{})
	replace(func() error { return os.Mkdir(path, 0o700) })
	wantError(t, ask(), wire.CodeFileInvalid, wire.Details{})
	// Many people have their settings somewhere else and a link to them.
	other := w.write("dotfiles/ssh", "")
	replace(func() error { return os.Symlink(other, path) })
	if err := ask(); err != nil {
		t.Errorf("a link: %v", err)
	}
}

// rclone moves the old file away before it moves the new one in.
func TestFileThatIsJustReplaced(t *testing.T) {
	w := newWorld(t)
	waited := 0
	w.computer.pause = func(context.Context) error {
		if waited++; waited == 3 {
			w.write(".config/rclone/rclone.conf", "x")
		}
		return nil
	}
	if _, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone}); err != nil || waited != 3 {
		t.Errorf("got %v after %d times", err, waited)
	}

	// An old file at another place does not count meanwhile.
	w.write(".rclone.conf", "bad")
	path := filepath.Join(w.computer.home, ".config", "rclone", "rclone.conf")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waited = 0
	if i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone}); err != nil || i.Path != path {
		t.Errorf("got %q, %v", i.Path, err)
	}

	// Nor does it if the file in use is at the second place, whenever that one is away.
	w.env["XDG_CONFIG_HOME"] = filepath.Join(w.computer.home, "settings")
	for away := range 4 { // the look that finds nothing
		w.write(".config/rclone/rclone.conf", "x")
		look := 0
		move := func() {
			from, to := path, path+".old"
			if look == away+1 {
				from, to = to, from
			}
			if look == away || look == away+1 {
				if err := os.Rename(from, to); err != nil {
					t.Error(err)
				}
			}
		}
		w.computer.pause = func(context.Context) error { look++; move(); return nil }
		move()
		if i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone}); err != nil || i.Path != path {
			t.Errorf("away at look %d: got %q, %v", away, i.Path, err)
		}
	}
	// If it is seen only once and gone before anybody can read it, the old one does not count either.
	w.write(".config/rclone/rclone.conf", "x")
	w.computer.pause = func(context.Context) error { return nil }
	usual := readFile
	readFile = func(name string, most int64) ([]byte, fs.FileInfo, error) {
		if name == path {
			_ = os.Remove(path)
		}
		return usual(name, most)
	}
	_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone})
	readFile = usual
	wantError(t, err, wire.CodePathNotFound, wire.Details{})

	w = &world{Service: w.Service, t: t}
	w.computer.home = t.TempDir()
	w.computer.pause = func(context.Context) error { return nil }
	_, err = w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone})
	wantError(t, err, wire.CodePathNotFound, wire.Details{})
	for _, place := range []string{filepath.Join(".config", "rclone", "rclone.conf"), ".rclone.conf"} {
		if !strings.Contains(err.Error(), filepath.Join(w.computer.home, place)) {
			t.Errorf("%v does not name %s", err, place)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.computer.pause = pause
	if _, err := w.NewImport(ctx, wire.NewImport{Source: wire.ImportRclone}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestContentFromAClient(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/config", "x")
	w.found = []found.Connection{one("sftp", nas)}
	send := func(source, data string) (wire.Import, error) {
		return w.NewImport(t.Context(), wire.NewImport{Source: source, Data: &data})
	}
	i, err := send(wire.ImportSSH, base64.StdEncoding.EncodeToString([]byte("Host x")))
	if err != nil || i.Path != "" || len(i.Entries) != 1 {
		t.Errorf("got %+v, %v", i, err)
	}
	if w.asked.Include != nil {
		t.Error("a file from somewhere else can name files of this computer")
	}
	if w.asked.Exists == nil || w.asked.Home != w.computer.home || w.asked.User != "me" || w.asked.HostName != "here" {
		t.Errorf("asked with %+v", w.asked)
	}
	if i, err := send(wire.ImportSSH, ""); err != nil || i.Path != "" || w.asked.Include != nil {
		t.Errorf("an empty file: got %+v, %v", i, err)
	}
	_, err = send(wire.ImportSSH, "no base64!")
	wantError(t, err, wire.CodeBadRequest, wire.Details{Field: "data"})
	_, err = send(wire.ImportRclone, base64.StdEncoding.EncodeToString(make([]byte, maxFile+1)))
	wantError(t, err, wire.CodeFileInvalid, wire.Details{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.NewImport(ctx, wire.NewImport{Source: wire.ImportSSH, Data: new("eA==")}); !errors.Is(err, context.Canceled) {
		t.Errorf("after the client has gone: %v", err)
	}
	_, err = send("putty", "")
	wantError(t, err, wire.CodeBadRequest, wire.Details{Field: "source"})
}

func TestErrorsOfTheReaders(t *testing.T) {
	w := newWorld(t)
	w.write(".config/rclone/rclone.conf", "x")
	w.write(".ssh/config", "bad")
	var answer error
	var got string
	w.Service.rclone = func(_ []byte, password string) ([]found.Connection, []string, error) {
		got = password
		return nil, nil, answer
	}
	ask := func(password string) error {
		_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone, Password: password})
		return err
	}
	answer = rcloneconf.ErrPassword
	first := ask("")
	wantError(t, first, wire.CodePasswordRequired, wire.Details{Field: "password"})
	second := ask(" password-of-the-file ")
	wantError(t, second, wire.CodePasswordRequired, wire.Details{Field: "password"})
	if first.Error() == second.Error() || got != " password-of-the-file " {
		t.Errorf("%v and %v, with %q", first, second, got)
	}
	if strings.Contains(second.Error()+w.log.String(), "password-of-the-file") {
		t.Errorf("the password of the file is in an error or in the log: %v", second)
	}
	// The clients say that filebridge does not keep it.
	if text := w.Redactor.String("password-of-the-file"); text != "password-of-the-file" {
		t.Errorf("the engine keeps the password of the file")
	}
	answer = rcloneconf.LineError{Line: 7}
	wantError(t, ask(""), wire.CodeFileInvalid, wire.Details{Line: 7})
	w.Service.ssh = func([]byte, sshconfig.Config) ([]found.Connection, []string, error) {
		return nil, nil, sshconfig.LineError{Line: 3}
	}
	_, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	wantError(t, err, wire.CodeFileInvalid, wire.Details{Line: 3})
	if !strings.Contains(err.Error(), "ssh: line 3") {
		t.Errorf("got %v", err)
	}
	answer = rcloneconf.ErrInvalid
	wantError(t, ask(""), wire.CodeFileInvalid, wire.Details{})
	// An error that nobody has thought of can have a line of the file in it.
	w.Service.ssh = func(data []byte, _ sshconfig.Config) ([]found.Connection, []string, error) { return w.read(data) }
	_, err = w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	wantError(t, err, wire.CodeFileInvalid, wire.Details{})
	if strings.Contains(err.Error(), "TOPSECRET") {
		t.Errorf("got %v", err)
	}
	// Nobody types a password for nothing.
	w.store.readErr = wire.Errorf(wire.CodeStoreLocked, "locked")
	got = "not asked"
	if err := ask("password"); wire.CodeOf(err) != wire.CodeStoreLocked || got != "not asked" {
		t.Errorf("got %v, and the file was read with %q", err, got)
	}
}

func TestInclude(t *testing.T) {
	w := newWorld(t)
	b := w.write(".ssh/conf.d/b.conf", "B")
	a := w.write(".ssh/conf.d/a.conf", "A")
	w.write("other/c.conf", "C")
	for _, pattern := range []string{"conf.d/*.conf", "~/.ssh/conf.d/*.conf", filepath.Join(w.computer.home, ".ssh", "conf.d", "*.conf")} {
		files, order, err := w.computer.include(pattern)
		if err != nil || !slices.Equal(order, []string{a, b}) || string(files[a]) != "A" || string(files[b]) != "B" {
			t.Errorf("%s: %v, %v", pattern, order, err)
		}
	}
	if files, order, err := w.computer.include("nothing/*"); len(files) != 0 || len(order) != 0 || err != nil {
		t.Errorf("nothing: %v, %v", order, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(a, 0o666); err != nil {
			t.Fatal(err)
		}
		if files, order, err := w.computer.include("conf.d/*"); err == nil || files[a] != nil || !slices.Equal(order, []string{b}) {
			t.Errorf("a file that others can change: %v, %v", order, err)
		}
	}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		w.write(".ssh/closed/a.conf", "A")
		closed := filepath.Join(w.computer.home, ".ssh", "closed")
		if err := os.Chmod(closed, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		for _, pattern := range []string{"closed/*.conf", "closed/a.conf"} {
			if _, order, err := w.computer.include(pattern); err == nil || len(order) != 0 {
				t.Errorf("%s in a folder that is closed: %v, %v", pattern, order, err)
			}
		}
	}
	for i := range maxIncluded + 1 {
		w.write(filepath.Join(".ssh", "many", strings.Repeat("x", i+1)), "")
	}
	if _, order, err := w.computer.include("many/*"); err == nil || len(order) != 0 {
		t.Errorf("too many: %d, %v", len(order), err)
	}
}

func TestPreviewsEnd(t *testing.T) {
	w := newWorld(t)
	var ids []string
	for range maxPreviews + 1 {
		ids = append(ids, w.preview(wire.ImportSSH, one("sftp", nas)).ID)
	}
	if _, err := w.Import(ids[0]); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("the oldest is still there: %v", err)
	}
	for _, id := range ids[1:] {
		if i, err := w.Import(id); err != nil || i.ID != id || len(i.Entries) != 1 {
			t.Errorf("got %+v, %v", i, err)
		}
	}
	if err := w.DeleteImport(ids[1]); err != nil {
		t.Error(err)
	}
	for _, err := range []error{w.DeleteImport(ids[1]), w.DeleteImport("i_unknown")} {
		wantError(t, err, wire.CodeNotFound, wire.Details{})
	}
	_, err := w.TakeOver(t.Context(), ids[1], wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}})
	wantError(t, err, wire.CodeNotFound, wire.Details{})
}

func TestPreviewsExpire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Service{}
		p := &preview{view: wire.Import{ID: "i_1", ExpiresAt: time.Now().Add(lifetime)}}
		s.keep(p)
		time.Sleep(lifetime - time.Second)
		if _, err := s.Import("i_1"); err != nil {
			t.Error(err)
		}
		time.Sleep(2 * time.Second)
		if _, err := s.Import("i_1"); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("got %v", err)
		}
		synctest.Wait()
		if len(s.previews) != 0 {
			t.Error("its secrets are still in memory")
		}
		// Making a preview can have taken a while.
		s.keep(&preview{view: wire.Import{ID: "i_3", ExpiresAt: time.Now().Add(time.Minute)}})
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(s.previews) != 0 {
			t.Error("the secrets of a preview that took long are still in memory")
		}
		// After a sleep of the computer, the timer can be late.
		s.keep(&preview{view: wire.Import{ID: "i_2", ExpiresAt: time.Now().Add(-time.Second)}})
		if _, err := s.Import("i_2"); wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("got %v", err)
		}
		_ = s.DeleteImport("i_2")
	})
}

// choose takes over entries of a new preview.
func (w *world) choose(source string, all []found.Connection, chosen ...wire.ChosenEntry) (wire.Import, wire.Imported, error) {
	w.t.Helper()
	i := w.preview(source, all...)
	done, err := w.TakeOver(w.t.Context(), i.ID, wire.ImportChoice{Entries: chosen})
	return i, done, err
}

func TestTakeOver(t *testing.T) {
	w := newWorld(t)
	server := newKey(t, "")
	w.write(".ssh/known_hosts", "nas.example "+server.text())
	hidden := w.hidden("password-of-nas")
	first := one("sftp", nas, map[string]string{"pass": hidden, "known_hosts_file": "none"})
	second := one("ftp", files, map[string]string{"pass": "typed-by-hand"})
	second.Key, second.Name = "two", "two"
	left := one("local", nil)
	left.Key = "three"

	i, done, err := w.choose(wire.ImportRclone, []found.Connection{first, second, left},
		wire.ChosenEntry{Key: "two", Secrets: map[string]string{"pass": "password-of-ftp"}},
		wire.ChosenEntry{Key: "one", Label: "  My NAS ", Trust: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(done.Connections) != 2 || done.Connections[0].Label != "two" || done.Connections[1].Label != "My NAS" {
		t.Fatalf("got %+v", done)
	}
	all := w.stored()
	if len(all) != 2 {
		t.Fatalf("stored %+v", all)
	}
	myNAS, two := all[0], all[1]
	if myNAS.ID != done.Connections[1].ID || !strings.HasPrefix(myNAS.ID, "c_") || myNAS.CreatedAt.IsZero() {
		t.Errorf("stored %+v", myNAS)
	}
	// As it stands in the file, or rclone could not read it.
	if o := myNAS.Options; o["pass"] != hidden || o["host"] != "nas.example" || o["known_hosts_file"] != "" {
		t.Errorf("options %v", o)
	}
	if len(w.runtime.OtherSecrets("ftp", two.Options, map[string]string{"pass": w.hidden("password-of-ftp")})) > 0 || two.Options["pass"] == "password-of-ftp" {
		t.Errorf("options %v", two.Options)
	}
	if key, ok, _ := w.store.TrustedKey("nas.example:22"); !ok || key.Type+" "+key.Key != server.text() || key.ApprovedAt.IsZero() {
		t.Errorf("the key is %+v, %v", key, ok)
	}
	if text, _ := json.Marshal(done); strings.Contains(string(text), "password-of") || strings.Contains(string(text), hidden) {
		t.Errorf("the answer has a secret: %s", text)
	}
	if _, err := w.Import(i.ID); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("the preview is still there: %v", err)
	}
	// A lost answer is seen in the second try.
	again := w.preview(wire.ImportRclone, first, second, left)
	for n, want := range []wire.ImportState{wire.ImportKnown, wire.ImportKnown, wire.ImportReady} {
		if again.Entries[n].State != want {
			t.Errorf("entry %d: %+v", n, again.Entries[n])
		}
	}
	// And what is known can still be taken, for example for a copy with another folder.
	if _, err := w.TakeOver(t.Context(), again.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}); err != nil || len(w.stored()) != 3 {
		t.Errorf("got %v", err)
	}
}

// Without the box, the user is asked when the server is used.
func TestServerKeyIsOnlyTakenIfTheUserWants(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/known_hosts", "nas.example "+newKey(t, "").text())
	i, _, err := w.choose(wire.ImportSSH, []found.Connection{one("sftp", nas, map[string]string{"pass": w.hidden("x")})}, wire.ChosenEntry{Key: "one"})
	if err != nil || i.Entries[0].ServerKey == nil {
		t.Fatalf("%v, %+v", err, i.Entries[0])
	}
	if _, ok, _ := w.store.TrustedKey("nas.example:22"); ok {
		t.Error("the key is trusted")
	}
}

func TestTakeOverIsAllOrNothing(t *testing.T) {
	w := newWorld(t)
	locked := lockedKey(t)
	path := w.write(".ssh/id", locked.private)
	good := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
	needs := one("sftp", nas, map[string]string{"key_file": path})
	needs.Key, needs.Name = "needs", "needs"
	pinned := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
	pinned.Key, pinned.HostKey = "pinned", newKey(t, "").text()
	blocked := one("sftp", map[string]string{"ssh": "x"})
	blocked.Key = "blocked"
	all := []found.Connection{good, needs, pinned, blocked}

	ready := wire.ChosenEntry{Key: "one", Trust: true}
	secrets := func(name, value string) map[string]string { return map[string]string{name: value} }
	for name, tt := range map[string]struct {
		chosen  []wire.ChosenEntry
		code    wire.Code
		details wire.Details
	}{
		"nothing":            {nil, wire.CodeBadRequest, wire.Details{Field: "entries"}},
		"no such entry":      {[]wire.ChosenEntry{ready, {Key: "?"}}, wire.CodeBadRequest, wire.Details{Field: "key", Entry: "?"}},
		"twice":              {[]wire.ChosenEntry{ready, ready}, wire.CodeBadRequest, wire.Details{Field: "key", Entry: "one"}},
		"blocked":            {[]wire.ChosenEntry{ready, {Key: "blocked"}}, wire.CodeOptionDenied, wire.Details{Entry: "blocked"}},
		"something missing":  {[]wire.ChosenEntry{ready, {Key: "needs"}}, wire.CodeOptionInvalid, wire.Details{Field: "key_file_pass", Entry: "needs"}},
		"a wrong passphrase": {[]wire.ChosenEntry{ready, {Key: "needs", Secrets: secrets("key_file_pass", "wrong-passphrase")}}, wire.CodeOptionInvalid, wire.Details{Field: "key_file_pass", Entry: "needs"}},
		"two lines":          {[]wire.ChosenEntry{ready, {Key: "needs", Secrets: secrets("key_file_pass", "a\nb")}}, wire.CodeOptionInvalid, wire.Details{Field: "key_file_pass", Entry: "needs"}},
		// Otherwise a client could change where a connection leads.
		"something else": {[]wire.ChosenEntry{ready, {Key: "needs", Secrets: secrets("host", "evil.example")}}, wire.CodeOptionInvalid, wire.Details{Field: "host", Entry: "needs"}},
		"no agent":       {[]wire.ChosenEntry{ready, {Key: "needs", UseAgent: true}}, wire.CodeOptionInvalid, wire.Details{Field: "use_agent", Entry: "needs"}},
		"a wrong name":   {[]wire.ChosenEntry{ready, {Key: "pinned", Label: strings.Repeat("x", 101)}}, wire.CodeBadRequest, wire.Details{Field: "label", Entry: "pinned"}},
	} {
		t.Run(name, func(t *testing.T) {
			i, _, err := w.choose(wire.ImportRclone, all, tt.chosen...)
			wantError(t, err, tt.code, tt.details)
			if strings.Contains(err.Error(), "wrong-passphrase") {
				t.Errorf("%v repeats what was typed", err)
			}
			if n := len(w.stored()); n != 0 {
				t.Errorf("%d connections were saved", n)
			}
			if _, err := w.Import(i.ID); err != nil {
				t.Errorf("the user cannot correct it: %v", err)
			}
		})
	}

	w.store.err = wire.Errorf(wire.CodeStoreSaveFailed, "the disk is full")
	i, _, err := w.choose(wire.ImportRclone, all, wire.ChosenEntry{Key: "pinned", Trust: true})
	wantError(t, err, wire.CodeStoreSaveFailed, wire.Details{})
	w.store.err = nil
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "pinned"}}}); err != nil {
		t.Errorf("a second try: %v", err)
	}
}

func TestFileHasChanged(t *testing.T) {
	w := newWorld(t)
	i := w.preview(wire.ImportRclone, one("local", nil))
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}
	w.write(".config/rclone/rclone.conf", "a renewed sign-in")
	_, err := w.TakeOver(t.Context(), i.ID, choice)
	wantError(t, err, wire.CodeChanged, wire.Details{})
	if err := os.Remove(i.Path); err != nil {
		t.Fatal(err)
	}
	_, err = w.TakeOver(t.Context(), i.ID, choice)
	wantError(t, err, wire.CodeChanged, wire.Details{})
	w.write(".config/rclone/rclone.conf", "content")
	if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil {
		t.Errorf("the same file again: %v", err)
	}
}

// What the preview has shown can stand in a file that the first one includes.
func TestIncludedFileHasChanged(t *testing.T) {
	w := newWorld(t)
	w.Service.ssh = sshconfig.Read
	w.write(".ssh/config", "Include more/*.conf\n")
	w.write(".ssh/more/a.conf", "Host nas\n  HostName old.example\n  User me\n")
	i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH})
	if err != nil {
		t.Fatal(err)
	}
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "nas", Secrets: map[string]string{"pass": "x"}}}}
	for name, files := range map[string][2]string{
		"another address":                       {"Host nas\n  HostName new.example\n  User me\n", ""},
		"one file more":                         {"Host nas\n  HostName old.example\n  User me\n", "Host other\n"},
		"a line that has moved to another file": {"Host nas\n  HostName old.example\n", "  User me\n"},
	} {
		w.write(".ssh/more/a.conf", files[0])
		second := w.write(".ssh/more/b.conf", files[1])
		if _, err := w.TakeOver(t.Context(), i.ID, choice); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("%s: got %v", name, err)
		}
		if err := os.Remove(second); err != nil {
			t.Fatal(err)
		}
	}
	w.write(".ssh/more/a.conf", "Host nas\n  HostName old.example\n  User me\n")
	if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil || w.stored()[0].Options["host"] != "old.example" {
		t.Errorf("the same files again: %v, %+v", err, w.stored())
	}

	// Two lines name the same file, and it changes between them. The first value counts, and the file has the second one.
	w.write(".ssh/config", "Include more/*.conf\nInclude more/*.conf\n")
	w.write(".ssh/more/a.conf", "Host nas\n  HostName first.example\n  User me\n")
	w.Service.ssh = func(data []byte, c sshconfig.Config) ([]found.Connection, []string, error) {
		include := c.Include
		c.Include = func(pattern string) (map[string][]byte, []string, error) {
			defer w.write(".ssh/more/a.conf", "Host nas\n  HostName second.example\n  User me\n")
			return include(pattern)
		}
		return sshconfig.Read(data, c)
	}
	if i, err = w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportSSH}); err != nil || i.Entries[0].Options["host"].Value != "first.example" {
		t.Fatalf("got %+v, %v", i, err)
	}
	if _, err := w.TakeOver(t.Context(), i.ID, choice); wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("a file that has changed while it was read: %v", err)
	}
}

// The lists of ssh can say something else about a server than at the time of the preview, for example that its key is revoked.
func TestServerKeyHasChanged(t *testing.T) {
	w := newWorld(t)
	listed, pinned, other := newECDSAKey(t), newECDSAKey(t), newECDSAKey(t)
	better := newKey(t, "") // of the type that is offered first
	c := one("sftp", nas, map[string]string{"pass": w.hidden("x")})
	c.HostKey = pinned.text()
	c.Key, c.Options["host"] = "pinned", "other.example"
	usual := "nas.example " + listed.text() + "\n"
	for _, tt := range []struct {
		name, user, all string // the lists
		entry           string
		fails           bool
	}{
		{"nothing", usual, "", "one", false},
		{"nothing, for a pinned key", usual, "", "pinned", false},
		{"another server", usual + "new.example " + other.text() + "\n", "", "one", false},
		{"revoked", usual, "@revoked * " + listed.text() + "\n", "one", true},
		{"a pinned key is revoked", usual, "@revoked * " + pinned.text() + "\n", "pinned", true},
		{"another key", "nas.example " + other.text() + "\n", "", "one", true},
		{"one more", usual + "nas.example " + other.text() + "\n", "", "one", true},
		{"one of another type", usual + "nas.example " + better.text() + "\n", "", "one", false},
		{"only one of another type", "nas.example " + better.text() + "\n", "", "one", true},
		{"a pinned key and one of another type", usual + "other.example " + pinned.text() + "\nother.example " + better.text() + "\n", "", "pinned", false},
		{"only one of another type than the pinned one", usual + "other.example " + better.text() + "\n", "", "pinned", true},
		{"another key than the pinned one", usual + "other.example " + other.text() + "\n", "", "pinned", true},
		{"no key", "", "", "one", true},
	} {
		w.store.Memory = store.NewMemory()
		w.write(".ssh/known_hosts", usual)
		w.write("etc/ssh_known_hosts", "")
		i := w.preview(wire.ImportRclone, one("sftp", nas, map[string]string{"pass": w.hidden("x")}), c)
		w.write(".ssh/known_hosts", tt.user)
		w.write("etc/ssh_known_hosts", tt.all)
		choice := wire.ChosenEntry{Key: tt.entry, Trust: true}
		_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{choice}})
		if !tt.fails {
			host := map[string]string{"one": "nas.example", "pinned": "other.example"}[tt.entry]
			if key, _, _ := w.store.TrustedKey(host + ":22"); err != nil || key.Type != listed.signer.PublicKey().Type() {
				t.Errorf("%s: %v, trusts %+v", tt.name, err, key)
			}
			continue
		}
		if wire.CodeOf(err) != wire.CodeChanged || len(w.stored()) > 0 {
			t.Errorf("%s: %v, saved %+v", tt.name, err, w.stored())
		}
		// Who does not trust the key hears of it when the server shows its own.
		choice.Trust = false
		if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{choice}}); err != nil {
			t.Errorf("%s, without the key: %v", tt.name, err)
		}
	}
}

// Between the choice and the save, somebody else can hold up the import: a key that takes long to open, or another import.
func TestServerKeyIsRevokedDuringTheSave(t *testing.T) {
	w := newWorld(t)
	k := newKey(t, "")
	w.write("keys/id", lockedKey(t).private)
	w.write(".ssh/known_hosts", "nas.example "+k.text()+"\n")
	late := one("sftp", map[string]string{"host": "late.example", "key_file": "$KEYS/id"})
	late.Key = "late"
	opens := make(chan struct{}, 100)
	w.computer.getenv = func(name string) string {
		if name != "KEYS" {
			return ""
		}
		opens <- struct{}{}
		return filepath.Join(w.computer.home, "keys")
	}
	i := w.preview(wire.ImportRclone, one("sftp", nas, map[string]string{"pass": w.hidden("x")}), late)
	for len(opens) > 0 {
		<-opens
	}
	w.saving.Lock() // another import saves
	done := make(chan error, 1)
	go func() {
		_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{
			{Key: "one", Trust: true}, {Key: "late", Secrets: map[string]string{"key_file_pass": "open sesame"}},
		}})
		done <- err
	}()
	<-opens
	w.write("etc/ssh_known_hosts", "@revoked * "+k.text()+"\n")
	w.saving.Unlock()
	wantError(t, <-done, wire.CodeChanged, wire.Details{Entry: "one"})
	if _, ok, _ := w.store.TrustedKey("nas.example:22"); ok || len(w.stored()) > 0 {
		t.Errorf("trusted: %v, saved %+v", ok, w.stored())
	}
}

// The lists of ssh can lie on a slow disk, and all other imports wait as long as one of them saves.
func TestNobodyReadsTheListsForAnImportThatWasGivenUp(t *testing.T) {
	w := newWorld(t)
	w.write("keys/id", lockedKey(t).private)
	w.write(".ssh/known_hosts", "nas.example "+newKey(t, "").text()+"\n")
	opens := make(chan struct{}, 100)
	w.computer.getenv = func(name string) string {
		if name != "KEYS" {
			return ""
		}
		opens <- struct{}{}
		return filepath.Join(w.computer.home, "keys")
	}
	i := w.preview(wire.ImportRclone, one("sftp", nas, map[string]string{"key_file": "$KEYS/id"}))
	for len(opens) > 0 {
		<-opens
	}
	var reads atomic.Int32
	old := readFile
	readFile = func(path string, most int64) ([]byte, fs.FileInfo, error) {
		if strings.Contains(path, "known_hosts") {
			reads.Add(1)
		}
		return old(path, most)
	}
	t.Cleanup(func() { readFile = old })
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Trust: true, Secrets: map[string]string{"key_file_pass": "open sesame"}}}}
	w.saving.Lock() // another import saves
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := w.TakeOver(ctx, i.ID, choice)
		done <- err
	}()
	<-opens // after this, only the save asks whether somebody still waits
	cancel()
	w.saving.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) || reads.Load() > 0 {
		t.Errorf("%v after %d lists", err, reads.Load())
	}
	if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil || reads.Load() == 0 {
		t.Errorf("the next one: %v after %d lists", err, reads.Load())
	}
}

// A preview is only a look. The redactor of the engine never forgets, and with every password of a file in it, ordinary
// words would disappear from messages.
func TestTheEngineLearnsOnlyWhatIsTaken(t *testing.T) {
	w := newWorld(t)
	// The words "photos" and "home" as rclone writes them. The runtime of the test would teach them to the redactor.
	taken := one("sftp", nas, map[string]string{"pass": "V7xCeImEXwsN17CE0vQVVGAfAs6tQA"})
	left := one("sftp", map[string]string{"host": "other.example"}, map[string]string{"pass": "dtjF2SIvsQDx73XItfSFahHR_Sk"})
	left.Key, left.Name = "two", "two"
	const text = "the folder /home/me/photos is not there"
	i := w.preview(wire.ImportRclone, taken, left)
	if got := w.Redactor.String(text); got != text {
		t.Errorf("after a preview: %s", got)
	}
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}); err != nil {
		t.Fatal(err)
	}
	if got := w.Redactor.String(text); got != "the folder /home/me/[redacted] is not there" {
		t.Errorf("after an import: %s", got)
	}
}

// No text of a preview has a secret of any entry, also not the half of one.
func TestTextsHaveNoSecrets(t *testing.T) {
	w := newWorld(t)
	const secret = "correct-horse-battery-staple-0123456789"
	last := one("sftp", nas, map[string]string{"pass": "p9ty-bS3mVcrLqYeMH968U_syo6tM4lPAOeE4tzxOMjlYv5MJJJEdDMiB-docJrDIaPy_hyOQQ"}) // the same in the form of rclone
	last.Key = "last"
	w.warnings = []string{"a warning with " + secret}
	for before := 1200; before < 1700; before += 7 {
		first := one("sftp", nas, map[string]string{"server_command": strings.Repeat("x", before) + secret + strings.Repeat("y", 3000)})
		first.Notes = []found.Note{{Code: found.NotDecided, Message: "a note with " + secret}}
		i := w.preview(wire.ImportRclone, first, last)
		if text, _ := json.Marshal(i); strings.Contains(string(text), secret[:8]) {
			t.Fatalf("with %d characters before the secret: %s", before, text)
		}
	}
}

// In https://me:a/b@host, nobody can tell where the password ends. So such an address is not shown, also if the entry is blocked
// for another reason, and the preview does not keep it.
func TestAddressWithAnUnclearPassword(t *testing.T) {
	w := newWorld(t)
	w.Service.rclone = rcloneconf.Read
	for _, tt := range []struct{ typ, field, before, after, more string }{
		{"webdav", "url", "https://me:", "@dav.example/x", ""},
		{"webdav", "url", "https://me:", "@dav.example/x", "bearer_token_command = echo x\n"},
		{"http", "url", "https://me:", "@files.example", ""},
		{"sftp", "http_proxy", "http://me:", "@proxy.example:1080", "host = nas.example\n"},
		{"sftp", "http_proxy", "http://me:", "@proxy.example:1080", "host = nas.example\nssh = ssh nas\n"},
		{"sftp", "socks_proxy", "socks5://me:", "@proxy.example:1080", "host = nas.example\n"},
		{"onedrive", "auth_url", "https://me:", "@login.example", "drive_id = d\n"},
	} {
		for _, password := range []string{"TOP/SECRET", "TOP#SECRET", "TOP?SECRET", "TOP/SEC@RET"} {
			w.write(".config/rclone/rclone.conf", "[one]\ntype = "+tt.typ+"\n"+tt.field+" = "+tt.before+password+tt.after+"\n"+tt.more)
			i, err := w.NewImport(t.Context(), wire.NewImport{Source: wire.ImportRclone})
			if err != nil {
				t.Fatal(err)
			}
			e := i.Entries[0]
			wantState(t, tt.typ, e, wire.ImportBlocked)
			if text, _ := json.Marshal(i); strings.Contains(string(text), "TOP") || strings.Contains(string(text), "RET") || !e.Options[tt.field].Set {
				t.Errorf("%s %s with %q: %s", tt.typ, tt.field, password, text)
			}
			if p, err := w.find(i.ID); err != nil || p.entries["one"].options != nil {
				t.Errorf("%s: the preview keeps the options of an entry that cannot come: %v", tt.typ, err)
			}
		}
	}
}

func TestAgentAndWhatWasTyped(t *testing.T) {
	w := newWorld(t)
	w.startAgent(lockedKey(t))
	w.write(".ssh/id", lockedKey(t).private)
	c := one("sftp", nas, map[string]string{"key_file": "~/.ssh/id", "pass": "by hand"})
	i, _, err := w.choose(wire.ImportRclone, []found.Connection{c},
		wire.ChosenEntry{Key: "one", UseAgent: true, Secrets: map[string]string{"key_file_pass": "open sesame"}})
	wantState(t, "the preview", i.Entries[0], wire.ImportNeeds, "pass", "key_file_pass")
	wantError(t, err, wire.CodeOptionInvalid, wire.Details{Field: "use_agent", Entry: "one"})
	if _, _, err = w.choose(wire.ImportRclone, []found.Connection{c},
		wire.ChosenEntry{Key: "one", UseAgent: true, Secrets: map[string]string{"pass": "password-of-nas"}}); err != nil {
		t.Fatal(err)
	}
	if o := w.stored()[0].Options; o["key_use_agent"] != "true" || len(w.runtime.OtherSecrets("sftp", o, map[string]string{"pass": w.hidden("password-of-nas")})) > 0 || o["pass"] == "" {
		t.Errorf("saved %v", o)
	}
	if _, _, err = w.choose(wire.ImportRclone, []found.Connection{c}, wire.ChosenEntry{Key: "one", UseAgent: true}); err != nil || w.stored()[1].Options["pass"] != "" {
		t.Errorf("only the agent: %v, %+v", err, w.stored())
	}
}

// Two entries can name different keys for one server, for example with a HostKeyAlias. Taking both would trust only one.
func TestTwoKeysForOneServer(t *testing.T) {
	w := newWorld(t)
	entry := func(name, host, key string) found.Connection {
		c := one("sftp", map[string]string{"host": host, "pass": w.hidden("x")})
		c.Key, c.Name, c.HostKey = name, name, key
		return c
	}
	first, second := newKey(t, "").text(), newKey(t, "").text()
	all := []found.Connection{entry("a", "nas.example", first), entry("b", "nas.example", second), entry("c", "nas.example", first),
		entry("d", "same.example", first), entry("e", "same.example", first)}
	i := w.preview(wire.ImportRclone, all...)
	for _, e := range i.Entries {
		differ := e.Key < "d"
		if (e.ServerKey == nil) != differ || slices.Contains(codes(e), "left_out ") != differ {
			t.Errorf("%s: %+v, %+v", e.Key, e.ServerKey, e.Notes)
		}
	}
	var chosen []wire.ChosenEntry
	for _, e := range i.Entries {
		chosen = append(chosen, wire.ChosenEntry{Key: e.Key, Trust: true})
	}
	if _, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: chosen}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w.store.TrustedKey("nas.example:22"); ok {
		t.Error("one of two keys is trusted")
	}
	if _, ok, _ := w.store.TrustedKey("same.example:22"); !ok {
		t.Error("the key of the other server is not trusted")
	}
}

func TestTwoRequestsAtOnce(t *testing.T) {
	w := newWorld(t)
	i := w.preview(wire.ImportRclone, one("local", nil))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}})
			if err != nil && wire.CodeOf(err) != wire.CodeNotFound {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(w.stored()); n != 1 {
		t.Errorf("saved %d times", n)
	}
}

// Somebody who leaves while the keys are opened, which takes long on purpose, gets nothing.
func TestLeavingWhileItSaves(t *testing.T) {
	w := newWorld(t)
	w.write("keys/id", lockedKey(t).private)
	c := one("sftp", nas, map[string]string{"key_file": "$KEYS/id"})
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one", Secrets: map[string]string{"key_file_pass": "open sesame"}}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var id string
	leave := func() {}
	w.computer.getenv = func(name string) string {
		if name != "KEYS" {
			return ""
		}
		leave()
		return filepath.Join(w.computer.home, "keys")
	}
	id = w.preview(wire.ImportRclone, c).ID
	leave = func() { _ = w.DeleteImport(id) }
	_, err := w.TakeOver(ctx, id, choice)
	wantError(t, err, wire.CodeNotFound, wire.Details{})
	leave = func() {}
	id = w.preview(wire.ImportRclone, c).ID
	leave = cancel
	if _, err := w.TakeOver(ctx, id, choice); !errors.Is(err, context.Canceled) {
		t.Errorf("after the client has gone: %v", err)
	}
	if n := len(w.stored()); n != 0 {
		t.Errorf("%d connections were saved", n)
	}

	// Whoever leaves while the file is read has nothing of a preview, so it is not kept with its passwords.
	w.previews = nil
	ctx, leave = context.WithCancel(t.Context())
	defer leave()
	if _, err := w.NewImport(ctx, wire.NewImport{Source: wire.ImportRclone}); !errors.Is(err, context.Canceled) || len(w.previews) != 0 {
		t.Errorf("%d previews, %v", len(w.previews), err)
	}
}

// Two windows can have read the same file, or a window and a script. What the first one has saved comes only once.
func TestSavedOnce(t *testing.T) {
	w := newWorld(t)
	w.write(".ssh/id", lockedKey(t).private)
	pass := map[string]string{"pass": w.hidden("a")}
	server := one("sftp", nas, pass)
	add := func(label string, options ...map[string]string) func(wire.ImportChoice) error {
		return func(wire.ImportChoice) error {
			return w.store.Memory.Add(store.Connection{ID: "c_other", Label: label, Type: "sftp", Options: one("", nil, options...).Options})
		}
	}
	for _, tt := range []struct {
		name   string
		c      found.Connection
		chosen wire.ChosenEntry
		other  func(wire.ImportChoice) error // what has saved something meanwhile; nil is another window
		comes  bool
	}{
		{"another window", server, wire.ChosenEntry{}, nil, false},
		{"one that needs a password", one("ftp", files, map[string]string{"pass": "by hand"}), wire.ChosenEntry{Secrets: map[string]string{"pass": "p"}}, nil, false},
		{"one that needs a passphrase", one("sftp", nas, map[string]string{"key_file": "~/.ssh/id"}), wire.ChosenEntry{Secrets: map[string]string{"key_file_pass": "open sesame"}}, nil, false},
		{"one without its sign-in", one("drive", nil), wire.ChosenEntry{}, nil, false},
		{"with another name in the first one", server, wire.ChosenEntry{}, add("My NAS", nas, pass), false},
		{"with another password", server, wire.ChosenEntry{}, add("one", nas, map[string]string{"pass": w.hidden("b")}), false},
		{"with other settings", server, wire.ChosenEntry{}, add("one", nas, pass, map[string]string{"chunk_size": "64Ki"}), false},
		{"another server of this name", server, wire.ChosenEntry{}, add("one", map[string]string{"host": "other.example"}, pass), true},
		{"another account", server, wire.ChosenEntry{}, add("other", nas, map[string]string{"pass": w.hidden("b")}), true},
	} {
		w.store.Memory = store.NewMemory()
		beside := one("local", nil)
		beside.Key, beside.Name = "beside", "beside"
		tt.chosen.Key = tt.c.Key
		choice := wire.ImportChoice{Entries: []wire.ChosenEntry{tt.chosen}}
		first, second := w.preview(wire.ImportRclone, tt.c, beside), w.preview(wire.ImportRclone, tt.c, beside)
		if tt.other == nil {
			tt.other = func(choice wire.ImportChoice) error {
				_, err := w.TakeOver(t.Context(), first.ID, choice)
				return err
			}
		}
		if err := tt.other(choice); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		choice.Entries = append(choice.Entries, wire.ChosenEntry{Key: "beside"})
		_, err := w.TakeOver(t.Context(), second.ID, choice)
		if tt.comes {
			if err != nil || len(w.stored()) != 3 {
				t.Errorf("%s: %v, saved %+v", tt.name, err, w.stored())
			}
			continue
		}
		if wire.CodeOf(err) != wire.CodeChanged || !strings.Contains(err.Error(), ": “one”;") || len(w.stored()) != 1 {
			t.Errorf("%s: %v, saved %+v", tt.name, err, w.stored())
		}
	}

	// The preview has shown what is there, so the user wants one more.
	w.store.Memory = store.NewMemory()
	for n, c := range []found.Connection{server, server, one("sftp", nas, pass, map[string]string{"chunk_size": "64Ki"})} {
		if _, _, err := w.choose(wire.ImportRclone, []found.Connection{c}, wire.ChosenEntry{Key: "one"}); err != nil || len(w.stored()) != n+1 {
			t.Errorf("one more: %v, saved %+v", err, w.stored())
		}
	}
}

// The answer to a slow save can be lost. Whoever reads the file again before its end sees nothing of it.
func TestSavedOnceWhileTheStoreIsSlow(t *testing.T) {
	w := newWorld(t)
	c := one("sftp", nas, map[string]string{"pass": w.hidden("a")})
	choice := wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "one"}}}
	i := w.preview(wire.ImportRclone, c)
	var again []wire.Import
	w.store.saving = func() {
		for range maxPreviews - 1 {
			again = append(again, w.preview(wire.ImportRclone, c))
		}
	}
	if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil {
		t.Fatal(err)
	}
	w.store.saving = nil
	for _, i := range again {
		wantState(t, "during the save", i.Entries[0], wire.ImportReady)
		_, err := w.TakeOver(t.Context(), i.ID, choice)
		wantError(t, err, wire.CodeChanged, wire.Details{})
	}
	wantState(t, "after it", w.entry(wire.ImportRclone, c), wire.ImportKnown)

	// Another one that comes in the middle of a save has to wait for its end. This gives it some time to be wrong.
	w.store.Memory = store.NewMemory()
	first, second := w.preview(wire.ImportRclone, c), w.preview(wire.ImportRclone, c)
	late := make(chan error, 1)
	w.store.saving = func() {
		w.store.saving = nil
		go func() {
			_, err := w.TakeOver(t.Context(), second.ID, choice)
			late <- err
		}()
		select {
		case err := <-late:
			t.Errorf("the second one did not wait: %v", err)
			late <- err
		case <-time.After(100 * time.Millisecond):
		}
	}
	if _, err := w.TakeOver(t.Context(), first.ID, choice); err != nil {
		t.Fatal(err)
	}
	wantError(t, <-late, wire.CodeChanged, wire.Details{})

	// Several at once.
	w.store.Memory = store.NewMemory()
	var all []wire.Import
	for range maxPreviews {
		all = append(all, w.preview(wire.ImportRclone, c))
	}
	var wg sync.WaitGroup
	for _, i := range all {
		wg.Go(func() {
			if _, err := w.TakeOver(t.Context(), i.ID, choice); err != nil && wire.CodeOf(err) != wire.CodeChanged {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(w.stored()); n != 1 {
		t.Errorf("saved %d times", n)
	}
}

// The whole way: from the file to a list of the server, without a question about its key.
func TestImportedConnectionsWork(t *testing.T) {
	w := newWorld(t)
	locked := lockedKey(t)
	path := w.write(".ssh/id", locked.private)
	host := newKey(t, "")
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host.signer}, AuthorizedKey: locked.signer.PublicKey()})
	server.Mkdir("/folder")
	address, port, _ := net.SplitHostPort(server.Addr())
	w.write(".ssh/known_hosts", "["+address+"]:"+port+" "+host.text())
	to := map[string]string{"host": address, "port": port, "user": testssh.User}

	skipWithoutAgent(t)
	socket := testssh.Socket(t)
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: locked.raw}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _ = agent.ServeAgent(keyring, c) }()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", socket)
	w.env["SSH_AUTH_SOCK"] = socket

	withPassword := one("sftp", to, map[string]string{"pass": w.hidden(testssh.Password)})
	withKey := one("sftp", to, map[string]string{"key_file": path})
	withKey.Key = "key"
	withAgent := withKey
	withAgent.Key = "agent"
	anyKey := one("sftp", to)
	anyKey.Key = "any"
	_, done, err := w.choose(wire.ImportSSH, []found.Connection{withPassword, withKey, withAgent, anyKey},
		wire.ChosenEntry{Key: "one", Trust: true},
		wire.ChosenEntry{Key: "key", Secrets: map[string]string{"key_file_pass": "open sesame"}},
		wire.ChosenEntry{Key: "agent", UseAgent: true},
		wire.ChosenEntry{Key: "any", UseAgent: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range done.Connections {
		list, err := w.runtime.List(t.Context(), c.ID, "")
		if err != nil || len(list.Entries) == 0 {
			t.Errorf("%s: %+v, %v", c.Label, list, err)
		}
	}
	for _, secret := range []string{testssh.Password, "open sesame", withPassword.Options["pass"]} {
		if strings.Contains(w.log.String(), secret) {
			t.Errorf("the log has %q", secret)
		}
	}
	for _, e := range w.preview(wire.ImportSSH, withPassword, withKey, withAgent, anyKey).Entries {
		if e.State != wire.ImportKnown {
			t.Errorf("%s the second time: %+v", e.Key, e)
		}
	}
}

// An old key with a passphrase often lies beside the one in use. Whichever the agent has, the saved connection has to work with it.
func TestAgentAtAServer(t *testing.T) {
	w := withSSH(t)
	used, host := newKey(t, ""), newKey(t, "")
	w.write(".ssh/id_rsa", lockedKey(t).private)
	w.write(".ssh/id_rsa.pub", lockedKey(t).public)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host.signer}, AuthorizedKey: used.signer.PublicKey()})
	server.Mkdir("/folder")
	address, port, _ := net.SplitHostPort(server.Addr())
	w.write(".ssh/known_hosts", "["+address+"]:"+port+" "+host.text())
	w.startAgent(used)
	t.Setenv("SSH_AUTH_SOCK", w.env["SSH_AUTH_SOCK"])
	for _, name := range []string{"a key that is only in the agent", "a second key file"} {
		w.store.Memory = store.NewMemory()
		i := w.fromSSH("Host nas\nHostName " + address + "\nPort " + port + "\nUser " + testssh.User + "\n")
		wantState(t, name, i.Entries[0], wire.ImportNeeds, "key_file_pass")
		done, err := w.TakeOver(t.Context(), i.ID, wire.ImportChoice{Entries: []wire.ChosenEntry{{Key: "nas", UseAgent: true, Trust: true}}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if list, err := w.runtime.List(t.Context(), done.Connections[0].ID, ""); err != nil || len(list.Entries) == 0 {
			t.Errorf("%s: %+v, %v", name, list, err)
		}
		block, err := ssh.MarshalPrivateKeyWithPassphrase(used.raw, "", []byte("open sesame"))
		if err != nil {
			t.Fatal(err)
		}
		w.write(".ssh/id_ed25519", string(pem.EncodeToMemory(block)))
		w.write(".ssh/id_ed25519.pub", used.public)
	}
}

var _ store.Store = (*brokenStore)(nil)
