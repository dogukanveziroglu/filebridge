//go:build unix

package engine

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// trapFront shows volumes only in its own table. In place of the folder there is a link to another one: whoever looks at the place of a
// volume that is mounted, or into it, finds what is no part of the volume.
type trapFront struct {
	trap string
	view volume.View // of the last mount

	mu        sync.Mutex
	last      uint32
	table     map[uint32]string
	isInUse   bool
	unmounted func() // while the last volume is going
	mounting  func() // while one is coming
	cleanUp   func() error
}

type trapMount struct {
	front       *trapFront
	number      uint32
	place       string
	gone, ended chan struct{}
}

func (f *trapFront) Problem() error { return nil }
func (f *trapFront) CleanUp(string, uint32) error {
	if f.cleanUp != nil {
		return f.cleanUp()
	}
	return nil
}
func (f *trapFront) Abort([]uint32) {}
func (f *trapFront) Mount(v volume.View, m volume.Mount) (volume.Mounted, error) {
	if f.mounting != nil {
		f.mounting()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last++
	f.view = v
	if f.table == nil {
		f.table = map[uint32]string{}
	}
	f.table[f.last] = m.Place
	return &trapMount{f, f.last, m.Place, make(chan struct{}), make(chan struct{})}, errors.Join(os.Remove(m.Place), os.Symlink(f.trap, m.Place))
}

func (m *trapMount) Places() []string {
	m.front.mu.Lock()
	defer m.front.mu.Unlock()
	if place, ok := m.front.table[m.number]; ok {
		return []string{place}
	}
	return nil
}
func (m *trapMount) Unmount(force bool) error {
	if m.front.isInUse && !force {
		return wire.Errorf(wire.CodeInUse, "busy")
	}
	if m.front.unmounted != nil {
		m.front.unmounted()
	}
	m.front.mu.Lock()
	defer m.front.mu.Unlock()
	delete(m.front.table, m.number)
	err := errors.Join(os.RemoveAll(m.place), os.Mkdir(m.place, volume.Closed)) // as with a real one, the folder below is there at once
	close(m.gone)
	close(m.ended)
	return err
}
func (m *trapMount) Gone() <-chan struct{}  { return m.gone }
func (m *trapMount) Ended() <-chan struct{} { return m.ended }
func (m *trapMount) Number() uint32         { return m.number }

// shownNAS is an engine with a server that is shown in the home folder.
type shownNAS struct {
	*realCore
	server *testssh.Server
	front  *trapFront
	home   string // without links
	volume wire.Volume
	log    *syncLog
	state  string
	store  *hookedStore
	start  func() error // begins the engine
}

// hookedStore lets something happen right before a connection goes. It can also be locked, and then each look into it asks the user for
// the key.
type hookedStore struct {
	*store.Memory
	deleting func()
	isLocked atomic.Bool
	asked    atomic.Int32
}

func (s *hookedStore) State() store.State {
	if s.isLocked.Load() {
		return store.Locked
	}
	return store.Ready
}

func (s *hookedStore) Connection(id string) (store.Connection, error) {
	if s.isLocked.Load() && id != wire.LocalID && !strings.Contains(id, "/") { // as store.Sealed
		s.asked.Add(1)
		return store.Connection{}, wire.Errorf(wire.CodeStoreLocked, "locked")
	}
	return s.Memory.Connection(id)
}

func (s *hookedStore) Connections() ([]store.Connection, error) {
	if s.isLocked.Load() {
		s.asked.Add(1)
		return nil, wire.Errorf(wire.CodeStoreLocked, "locked")
	}
	return s.Memory.Connections()
}

func (s *hookedStore) Delete(id string) error {
	if s.deleting != nil {
		s.deleting()
	}
	return s.Memory.Delete(id)
}

// newShownNAS starts an engine that shows a folder of a server. before is called right before it starts.
func newShownNAS(t *testing.T, before ...func(n *shownNAS)) *shownNAS {
	return newShownServer(t, testssh.Config{}, before...)
}

func newShownServer(t *testing.T, server testssh.Config, before ...func(n *shownNAS)) *shownNAS {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := &shownNAS{home: filepath.Join(base, "ada"), log: &syncLog{}, state: filepath.Join(base, "state"), front: &trapFront{trap: filepath.Join(base, "trap")}}
	if err := errors.Join(os.Mkdir(n.home, 0o700), os.Mkdir(n.state, 0o700), os.Mkdir(n.front.trap, 0o700),
		os.WriteFile(filepath.Join(n.front.trap, "trap.txt"), []byte("not from the server"), 0o600)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", n.home)
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "disabled:") // or this computer would wait for the test before it sleeps
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server.HostKeys = []ssh.Signer{host}
	n.server = testssh.Start(t, server)
	n.server.Mkdir("/docs")
	n.server.Mkdir("/docs/more")
	n.server.WriteFile("/docs/a.txt", "from the server")
	n.server.WriteFile("/docs/more/b.txt", "also from there")
	connections := &hookedStore{Memory: store.NewMemory()}
	n.store = connections
	for _, do := range before {
		do(n)
	}
	cfg := rcl.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: connections, Redactor: redact.New(), Logger: slog.New(slog.NewTextHandler(n.log, nil))}
	n.start = func() (err error) {
		n.realCore, err = startWithFront(n.front, cfg, "", n.state, filepath.Join(n.state, "mounts.json"),
			func() []string { return []string{n.state, "", filepath.Join(n.home, "stick", "key")} })
		return err
	}
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.realCore.Close(); err != nil {
			t.Error(err)
		}
	})
	options := n.server.Options()
	hidden, err := n.runtime.Obscure("sftp", map[string]string{"pass": options["pass"]})
	if err != nil {
		t.Fatal(err)
	}
	options["pass"] = hidden["pass"]
	key := store.TrustedKey{Address: n.server.Addr(), Type: host.PublicKey().Type(), Key: strings.Fields(string(ssh.MarshalAuthorizedKey(host.PublicKey())))[1]}
	if err := connections.AddAll([]store.Connection{{ID: "c_nas", Label: "Cellar", Type: "sftp", Options: options}}, []store.TrustedKey{key}); err != nil {
		t.Fatal(err)
	}
	n.volume, err = n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Path: "docs", Name: "NAS", ReadOnly: true})
	if err == nil {
		n.volume, err = n.Volumes().Mount(t.Context(), n.volume.ID)
	}
	for end := time.Now().Add(time.Minute); err == nil && n.volume.State == wire.VolumeWaiting && time.Now().Before(end); time.Sleep(time.Millisecond) {
		n.volume, err = n.Volumes().Get(t.Context(), n.volume.ID) // on a slow computer, a mount does not wait until the first answer
	}
	if err != nil {
		t.Fatal(err)
	}
	if n.volume.Place != filepath.Join(n.home, "filebridge", "NAS") || n.volume.State != wire.VolumeOn {
		t.Fatalf("mounted as %+v", n.volume)
	}
	return n
}

// here is a place of this computer.
func (n *shownNAS) here(path string) wire.Location { return at(filepath.Join(n.home, path)) }

func TestFilesOfAVolume(t *testing.T) {
	n := newShownNAS(t)
	n.server.WriteFile("/docs/1／2\n.txt", "a slash that is none")
	listing, err := n.Files(t.Context(), wire.LocalID, n.here("filebridge/NAS").Path)
	if err != nil || !listing.Complete {
		t.Fatalf("got %+v, %v", listing, err)
	}
	var paths []string
	for _, e := range listing.Entries {
		paths = append(paths, e.Path)
	}
	slices.Sort(paths)
	place := n.here("filebridge/NAS").Path
	if want := []string{place + "/1‛／2␊.txt", place + "/a.txt", place + "/more"}; !slices.Equal(paths, want) {
		t.Errorf("got %q, want %q", paths, want)
	}
	listing, err = n.Files(t.Context(), wire.LocalID, place+"/more")
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Path != place+"/more/b.txt" || listing.Entries[0].Name != "b.txt" {
		t.Errorf("a folder in it: %+v, %v", listing, err)
	}
	if _, err := n.Files(t.Context(), wire.LocalID, place+"/not there"); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("a folder that the server does not have: %v", err)
	}
	if listing, err = n.Files(t.Context(), wire.LocalID, n.here("filebridge").Path); err != nil || len(listing.Entries) != 1 {
		t.Errorf("the folder above it: %+v, %v", listing, err)
	}
	// The server is gone. Nobody makes an empty folder out of that.
	n.server.Close()
	if listing, err := n.Files(t.Context(), wire.LocalID, place); err == nil {
		t.Errorf("without the server: %+v", listing)
	}
	if text := n.log.text.String(); strings.Contains(text, "trap") {
		t.Errorf("somebody has looked into the volume: %s", text)
	}
}

// After a link, ".." leads to the folder above its target. A key file is followed as the system does it, and not as its path looks.
func TestKeyFileBehindALink(t *testing.T) {
	n := newShownNAS(t)
	if err := errors.Join(os.Mkdir(n.home+"/a", 0o700), os.Symlink(n.home+"/filebridge", n.home+"/a/link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(n.home + "/a")
	const inVolume = "link/../filebridge/NAS/key"
	for path, isRefused := range map[string]bool{
		inVolume: true, n.home + "/a/" + inVolume: true, n.home + "/filebridge/NAS/key": true, "link/../key": false, "key": false,
	} {
		if err := n.Service.MayOpen(path); (wire.CodeOf(err) == wire.CodeBadRequest) != isRefused || !isRefused && err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// The user sees that the connection does not work. So nobody may say that its folder does, although no program has looked yet.
func TestCheckShutsTheGate(t *testing.T) {
	n := newShownNAS(t)
	hidden, err := n.runtime.Obscure("sftp", map[string]string{"pass": "not-the-password-4711"})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.runtime.Edit("c_nas", nil, func(c *store.Connection) error { c.Options["pass"] = hidden["pass"]; return nil }); err != nil { // not as the user, who tells the volumes too
		t.Fatal(err)
	}
	if now, err := n.Volumes().Get(t.Context(), n.volume.ID); err != nil || now.State != wire.VolumeOn {
		t.Fatalf("before the check it is %+v, %v", now, err)
	}
	if _, err := n.Check(t.Context(), "c_nas"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
		t.Fatalf("got %v", err)
	}
	if now, err := n.Volumes().Get(t.Context(), n.volume.ID); err != nil || now.State != wire.VolumeWaiting || now.Reason == nil || now.Reason.Code != wire.CodeRemoteAuthFailed {
		t.Errorf("after the check it is %+v, %v", now, err)
	}
}

// The user sees that the connection works. So nothing may go on waiting for it, not even for a new password. It also works if the server
// has no list of its root for this user, but one of a folder: the page and the command look at that of the volume then. A server that shows
// neither can have locked the account, and more tries would keep it locked. All of that is about the server, also if somebody checks or lists
// a connection that is built on the one to it.
func TestCheckOpensTheGate(t *testing.T) {
	n := newShownNAS(t)
	disk := t.TempDir()
	for _, folder := range []struct {
		name string
		mode os.FileMode
	}{{"closed", 0o700}, {"closed/ada", 0o700}, {"closed", 0o300}, {"locked", 0o700}, {"locked/ada", 0o300}, {"locked", 0o300}} {
		path := filepath.Join(disk, folder.name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, folder.mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) }) // or nobody could delete what is in it
	}
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}, Dir: disk})
	options := server.Options()
	hidden, err := n.runtime.Obscure("sftp", map[string]string{"pass": options["pass"]})
	if err != nil {
		t.Fatal(err)
	}
	options["pass"] = hidden["pass"]
	key := store.TrustedKey{Address: server.Addr(), Type: host.PublicKey().Type(), Key: strings.Fields(string(ssh.MarshalAuthorizedKey(host.PublicKey())))[1]}
	for _, test := range []struct {
		id, root        string
		want, folder    wire.Code
		checked, listed string // empty for the connection itself
	}{
		{"c_nas", "", "", "", "", ""},
		{"c_closed", filepath.Join(disk, "closed"), wire.CodeRemoteDenied, "", "", ""},
		{"c_locked", filepath.Join(disk, "locked"), wire.CodeRemoteDenied, wire.CodeRemoteDenied, "", ""},
		{"c_missing", filepath.Join(disk, "missing"), wire.CodeRemoteError, wire.CodeRemoteError, "", ""},
		{"c_checked", filepath.Join(disk, "closed"), wire.CodeRemoteDenied, "", "c_alias", ""},
		{"c_listed", filepath.Join(disk, "closed"), wire.CodeRemoteDenied, "", "", "c_alias"},
		{"c_both", filepath.Join(disk, "closed"), wire.CodeRemoteDenied, "", "c_alias", "c_alias"},
	} {
		t.Run(test.id, func(t *testing.T) {
			volume, checked, listed := n.volume, cmp.Or(test.checked, test.id), cmp.Or(test.listed, test.id)
			if test.id != "c_nas" {
				if test.want == wire.CodeRemoteDenied && os.Getuid() == 0 {
					t.Skip("root may list everything")
				}
				err := n.store.AddAll([]store.Connection{{ID: test.id, Label: test.id, Type: "sftp", Root: test.root, Options: options}}, []store.TrustedKey{key})
				if err == nil && checked+listed != test.id+test.id {
					err = n.store.Add(store.Connection{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: []wire.Reference{reference("", test.id, "")}})
					defer n.store.Delete("c_alias")
				}
				if err == nil {
					volume, err = n.Volumes().Create(t.Context(), wire.NewVolume{Connection: test.id, Path: "ada", Name: test.id, ReadOnly: true})
				}
				if err == nil {
					_, err = n.Volumes().Mount(t.Context(), volume.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			waitFor := func(want wire.VolumeState) {
				t.Helper()
				for begin := time.Now(); ; time.Sleep(time.Millisecond) {
					now, err := n.Volumes().Get(t.Context(), volume.ID)
					if err != nil {
						t.Fatal(err)
					}
					if now.State == want {
						return
					}
					if time.Since(begin) > 20*time.Second {
						t.Fatalf("it is %+v, want %s", now, want)
					}
				}
			}
			waitFor(wire.VolumeOn)
			n.queue.Heard(wire.Location{Connection: test.id}, wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
			waitFor(wire.VolumeWaiting)
			staysShut := func(after string) {
				t.Helper()
				err := n.queue.Ask(t.Context(), wire.Location{Connection: test.id}, func(context.Context) error { return nil })
				if wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
					t.Fatalf("%s, a program gets %v", after, err)
				}
			}
			folder := func() {
				t.Helper()
				if _, err := n.Files(t.Context(), listed, volume.Path); (err != nil || test.folder != "") && wire.CodeOf(err) != test.folder {
					t.Fatalf("the folder: %v, want %q", err, test.folder)
				}
			}
			folder()
			staysShut("after a list that nobody has checked anything before")
			if check, err := n.checkLater(t, checked); check.Complete != (test.want == "") || err != nil && wire.CodeOf(err) != test.want {
				t.Fatalf("got %+v, %v", check, err)
			}
			if test.want != "" {
				staysShut("after a check that could not read the root")
				folder()
			}
			if test.folder != "" {
				staysShut("after a folder that could not be read either")
				return
			}
			waitFor(wire.VolumeOn)
		})
	}
}

// The password was changed at the server, which takes longer to refuse the old one than a mount waits. Then the user types another wrong
// one. The page and the command check the connection right after both, and some servers lock an account after a few wrong passwords.
func TestCheckSendsNoPasswordTwice(t *testing.T) {
	var isSlow atomic.Bool
	n := newShownServer(t, testssh.Config{OnLogin: func() {
		if isSlow.Load() {
			time.Sleep(1500 * time.Millisecond)
		}
	}})
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	n.server.SetPassword("another-password-4711")
	n.server.DropConnections()
	isSlow.Store(true)
	check := func(what string, want int) {
		t.Helper()
		if _, err := n.Check(t.Context(), "c_nas"); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			t.Errorf("%s: got %v", what, err)
		}
		if sent := n.server.WrongPasswords(); sent != want {
			t.Errorf("%s: %d wrong passwords were sent, want %d", what, sent, want)
		}
	}
	if v, err := n.Volumes().Mount(t.Context(), n.volume.ID); err != nil || v.State != wire.VolumeWaiting {
		t.Fatalf("mounted: %+v, %v", v, err)
	}
	check("after the mount", 1)
	if _, err := n.Update(t.Context(), "c_nas", newSecret(n, "c_nas", map[string]string{"pass": "wrong-password-4711"})); err != nil {
		t.Fatal(err)
	}
	check("with another password", 2)
	if _, err := n.Update(t.Context(), "c_nas", newSecret(n, "c_nas", map[string]string{"pass": "another-password-4711"})); err != nil {
		t.Fatal(err)
	}
	if check, err := n.Check(t.Context(), "c_nas"); err != nil || !check.Complete {
		t.Errorf("with the right one: %+v, %v", check, err)
	}
}

// The user presses Ctrl+C or closes the page while the server is still sending a long list. That says nothing about the server.
func TestCheckThatIsGivenUp(t *testing.T) {
	var ends atomic.Pointer[context.CancelFunc]
	isOver := make(chan struct{})
	n := newShownServer(t, testssh.Config{OnList: func(string) {
		if cancel := ends.Swap(nil); cancel != nil {
			(*cancel)()
			<-isOver
		}
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ends.Store(&cancel)
	_, err := n.Check(ctx, "c_nas")
	now, getErr := n.Volumes().Get(t.Context(), n.volume.ID)
	close(isOver)
	if err == nil {
		t.Fatal("the check has an answer")
	}
	if getErr != nil || now.State != wire.VolumeOn {
		t.Errorf("after the check it is %+v, %v", now, getErr)
	}
}

// The server at the end has refused the password. Then the one on the way does not let anybody through, so nobody has signed in at the end, and
// whatever waits there goes on waiting for a new password.
func TestCheckDoesNotOpenTheGateFromTheWay(t *testing.T) {
	var isClosed atomic.Bool
	door := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}, Forward: func(address string) (string, error) {
		if isClosed.Load() {
			return "", testssh.ErrForbidden
		}
		return address, nil
	}})
	n := newShownNAS(t)
	_, behind, v := n.mountsBehind(t, door, "ssh")
	n.queue.Heard(wire.Location{Connection: behind}, wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
	isClosed.Store(true)
	n.server.DropConnections()
	if _, err := n.checkLater(t, behind); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Fatalf("got %v", err)
	}
	// A program gets the reason at once. If the gate were open, it would wait for a try, and then get through.
	err := n.queue.Ask(t.Context(), wire.Location{Connection: behind, Path: v.Path}, func(context.Context) error { return nil })
	if wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
		t.Errorf("after the check, a program gets %v", err)
	}
}

// mountsBehind makes a volume of the server behind another one, to which a connection of a type leads. That one has to be there before the
// engine, so that it goes after it: rclone tries for a while to reach a server that is gone, and the end of the engine waits for that.
func (n *shownNAS) mountsBehind(t *testing.T, door *testssh.Server, typ string) (jump, behind string, v wire.Volume) {
	t.Helper()
	add := func(label, typ string, options map[string]string) string {
		t.Helper()
		c, err := n.Create(t.Context(), wire.NewConnection{Label: label, Type: typ, Options: options})
		if err != nil {
			t.Fatal(err)
		}
		_, err = n.Check(t.Context(), c.ID)
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Details == nil || e.Details.Challenge == nil {
			t.Fatalf("%s: got %v", label, err)
		} else if err := n.Trust(t.Context(), e.Details.Challenge.ID, wire.DecisionAccept); err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	options := door.Options()
	maps.DeleteFunc(options, func(name, _ string) bool { return !slices.Contains([]string{"host", "port", "user", "pass"}, name) })
	jump = add("door", typ, options)
	options = n.server.Options()
	options["jump"] = jump
	behind = add("behind", "sftp", options)
	v, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: behind, Path: "docs", Name: "behind", ReadOnly: true})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), v.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Check(t.Context(), behind); err != nil {
		t.Fatal(err)
	}
	return jump, behind, v
}

// wantSentOnce makes sure that a wrong password was sent once since began. Whoever asks past the gate hears of a refusal for two seconds
// (justNow in internal/queue), so a computer that stands still for longer between two checks proves nothing.
func wantSentOnce(t *testing.T, sent int, began time.Time) {
	t.Helper()
	took := time.Since(began)
	if sent > 1 && took > 2*time.Second {
		t.Logf("a wrong password was sent %d times in %v, which is too slow to say anything", sent, took)
	} else if sent != 1 {
		t.Errorf("a wrong password was sent %d times in %v", sent, took)
	}
}

// The user types a wrong password for the server on the way. The volume behind it sends it at once, and the page checks the server right after
// that: when the server has refused it, or while it still needs some time for that.
func TestCheckOfAServerOnTheWay(t *testing.T) {
	for _, test := range []struct {
		name, typ string
		isSlow    bool
	}{{"ssh", "ssh", false}, {"sftp", "sftp", false}, {"slow ssh", "ssh", true}, {"slow sftp", "sftp", true}} {
		t.Run(test.name, func(t *testing.T) {
			var isSlow atomic.Bool
			door := testssh.Start(t, testssh.Config{
				HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}, Forward: func(address string) (string, error) { return address, nil },
				OnLogin: func() {
					if isSlow.Load() {
						time.Sleep(500 * time.Millisecond)
					}
				},
			})
			n := newShownNAS(t)
			jump, behind, v := n.mountsBehind(t, door, test.typ)
			door.SetPassword("another-password-4711")
			isSlow.Store(test.isSlow)
			if _, err := n.Update(t.Context(), jump, newSecret(n, jump, map[string]string{"pass": "wrong-password-4711"})); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			isRefused := func() {
				t.Helper()
				for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
					if is := n.queue.Shut(wire.Location{Connection: behind}); is != nil && is.Code == wire.CodeRemoteAuthFailed {
						return
					} else if time.Now().After(end) {
						t.Fatalf("the volume waits because of %+v", is)
					}
				}
			}
			if !test.isSlow {
				isRefused()
			}
			_, err := n.Check(t.Context(), jump)
			isRefused() // or its password would not count yet
			if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeRemoteAuthFailed || e.Details != nil && e.Details.Connection != "" {
				t.Errorf("got %+v, which has to be about this server and not about one on its way", err)
			}
			wantSentOnce(t, door.WrongPasswords(), began)
			if _, err := n.Update(t.Context(), jump, newSecret(n, jump, map[string]string{"pass": "another-password-4711"})); err != nil {
				t.Fatal(err)
			}
			if check, err := n.Check(t.Context(), jump); err != nil || !check.Complete {
				t.Errorf("with the right one: %+v, %v", check, err)
			}
			if err := n.queue.Ask(t.Context(), wire.Location{Connection: behind, Path: v.Path}, func(context.Context) error { return nil }); err != nil {
				t.Errorf("a program behind it: %v", err)
			}
		})
	}
}

// Right after a server, the page checks those behind it again that have failed only because of it, and at its start it checks all of them. No
// volume and no transfer asks for them.
func TestCheckOfAServerAndOfOneBehindIt(t *testing.T) {
	for _, test := range []struct {
		name, typ     string
		isBehindFirst bool
	}{{"ssh", "ssh", false}, {"sftp", "sftp", false}, {"behind ssh", "ssh", true}, {"behind sftp", "sftp", true}} {
		t.Run(test.name, func(t *testing.T) {
			door := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}, Forward: func(address string) (string, error) { return address, nil }})
			n := newShownNAS(t)
			jump, behind, v := n.mountsBehind(t, door, test.typ)
			if _, err := n.Volumes().Unmount(t.Context(), v.ID, false); err != nil {
				t.Fatal(err)
			}
			door.SetPassword("another-password-4711")
			if _, err := n.Update(t.Context(), jump, newSecret(n, jump, map[string]string{"pass": "wrong-password-4711"})); err != nil {
				t.Fatal(err)
			}
			ids := []string{jump, behind}
			if test.isBehindFirst {
				slices.Reverse(ids)
			}
			began := time.Now()
			for _, id := range ids {
				_, err := n.Check(t.Context(), id)
				e, ok := errors.AsType[*wire.Error](err)
				if !ok || e.Code != wire.CodeRemoteAuthFailed {
					t.Fatalf("got %v", err)
				}
				if names := e.Details != nil && e.Details.Connection == jump; names != (id == behind) {
					t.Errorf("%s: got %+v with %+v", id, e, e.Details)
				}
			}
			wantSentOnce(t, door.WrongPasswords(), began)
		})
	}
}

// Nobody may list the root, so the next list of a folder shows that the server has let the user in. But one that has begun before the user types
// another password goes over a connection from before, and does not let anybody send a wrong one again.
func TestCheckAndAListFromBefore(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may list everything")
	}
	n := newShownNAS(t)
	disk := t.TempDir()
	closed := filepath.Join(disk, "closed")
	if err := errors.Join(os.MkdirAll(filepath.Join(closed, "ada"), 0o700), os.Chmod(closed, 0o300)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) }) // or nobody could delete what is in it
	var waits atomic.Bool
	hasBegun, goesOn := make(chan struct{}), make(chan struct{})
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}, Dir: disk, Links: testssh.Honest, OnList: func(string) {
		if waits.CompareAndSwap(true, false) {
			hasBegun <- struct{}{}
			<-goesOn
		}
	}})
	t.Cleanup(func() { close(goesOn) }) // also for whoever still waits after an error
	options := server.Options()
	hidden, err := n.runtime.Obscure("sftp", map[string]string{"pass": options["pass"]})
	if err != nil {
		t.Fatal(err)
	}
	options["pass"] = hidden["pass"]
	key := store.TrustedKey{Address: server.Addr(), Type: host.PublicKey().Type(), Key: strings.Fields(string(ssh.MarshalAuthorizedKey(host.PublicKey())))[1]}
	if err := n.store.AddAll([]store.Connection{{ID: "c_closed", Label: "closed", Type: "sftp", Root: closed, Options: options}}, []store.TrustedKey{key}); err != nil {
		t.Fatal(err)
	}
	v, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_closed", Path: "ada", Name: "closed", ReadOnly: true})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), v.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	at := wire.Location{Connection: "c_closed"}
	n.queue.Heard(at, wire.Errorf(wire.CodeRemoteAuthFailed, "wrong password"))
	if _, err := n.checkLater(t, "c_closed"); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Fatalf("got %v", err)
	}
	asks := func(do func() error) (answer chan error) {
		answer = make(chan error, 1)
		waits.Store(true)
		go func() { answer <- do() }()
		<-hasBegun
		return answer
	}
	listed := asks(func() error { _, err := n.Files(t.Context(), "c_closed", "ada"); return err })
	checked := asks(func() error { _, err := n.Check(t.Context(), "c_closed"); return err })
	n.mistypes(t, "c_closed", server)
	goesOn <- struct{}{}
	goesOn <- struct{}{}
	if err := <-checked; wire.CodeOf(err) != wire.CodeRemoteDenied { // so that a list would count again
		t.Fatalf("the check from before: %v", err)
	}
	if err := <-listed; err != nil {
		t.Fatalf("the list from before: %v", err)
	}
	n.isStillRefused(t, "c_closed", server)
	if _, isWaiting := n.closedRoots.Load("c_closed"); isWaiting {
		t.Error("the check from before lets the next list open the gate")
	}
}

// The check has begun before the user types another password, and lists the root over a connection from before. That it works says nothing about
// the new password, so nobody sends a wrong one again because of that.
func TestCheckFromBeforeAChange(t *testing.T) {
	var waits atomic.Bool
	hasBegun, goesOn := make(chan struct{}), make(chan struct{})
	n := newShownServer(t, testssh.Config{OnList: func(string) {
		if waits.CompareAndSwap(true, false) {
			close(hasBegun)
			<-goesOn
		}
	}})
	if _, err := n.Check(t.Context(), "c_nas"); err != nil {
		t.Fatal(err)
	}
	waits.Store(true)
	checked := make(chan error, 1)
	go func() {
		_, err := n.Check(t.Context(), "c_nas")
		checked <- err
	}()
	<-hasBegun
	n.mistypes(t, "c_nas", n.server)
	close(goesOn)
	if err := <-checked; err != nil {
		t.Fatalf("the check from before: %v", err)
	}
	n.isStillRefused(t, "c_nas", n.server)
}

// mistypes gives a connection a wrong password, and returns when the server has refused it.
func (n *shownNAS) mistypes(t *testing.T, id string, server *testssh.Server) {
	t.Helper()
	if _, err := n.Update(t.Context(), id, newSecret(n, id, map[string]string{"pass": "wrong-password-4711"})); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); server.WrongPasswords() == 0 || n.queue.Shut(wire.Location{Connection: id}) == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody has tried the new password")
		}
	}
}

// isStillRefused fails if somebody has sent the wrong password again, or may do so.
func (n *shownNAS) isStillRefused(t *testing.T, id string, server *testssh.Server) {
	t.Helper()
	// If the gate were open for a try, this would wait for that.
	if err := n.queue.Ask(t.Context(), wire.Location{Connection: id}, func(context.Context) error { return nil }); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
		t.Errorf("a program gets %v", err)
	}
	if sent := server.WrongPasswords(); sent != 1 {
		t.Errorf("%d wrong passwords were sent", sent)
	}
}

// checkLater checks a connection as soon as a refusal from before does not count as the answer any more.
func (n *shownNAS) checkLater(t *testing.T, id string) (check wire.Check, err error) {
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if check, err = n.Check(t.Context(), id); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
			break
		}
	}
	return check, err
}

func TestAsListed(t *testing.T) {
	for _, test := range []struct{ path, volume, other, want string }{
		{"docs/a‛／b/c", "docs", "home/NAS/a／b/c", "docs/a／b/c"},
		{"a‛／b", "", "home/NAS/a／b", "a／b"},
		{"docs/more/b", "docs", "home/link/b", "docs/more/b"},
		{"docs/a‛／b/c", "docs", "x/link/c", "docs/a‛／b/c"},
		{"docs", "docs", "home/docs", "docs"},
		{"a‛／b/c", "a‛／b", "home/a／b/c", "a‛／b/c"}, // the folder of the volume is not the client's
		{"", "", "home/NAS", ""},
		{"a", "", "a", "a"},
	} {
		if got := asListed(test.path, len(test.volume), test.other); got != test.want {
			t.Errorf("%q in %q as %q: got %q, want %q", test.path, test.volume, test.other, got, test.want)
		}
	}
}

func TestTransfersOutOfAVolume(t *testing.T) {
	n := newShownNAS(t)
	if err := errors.Join(os.Mkdir(filepath.Join(n.home, "target"), 0o700), os.WriteFile(filepath.Join(n.home, "own.txt"), []byte("own"), 0o600),
		os.Symlink("filebridge/NAS/more", filepath.Join(n.home, "link"))); err != nil {
		t.Fatal(err)
	}
	target := n.here("target")
	request := wire.NewTransfer{Sources: wire.Sources(n.here("filebridge/NAS/a.txt"), n.here("own.txt"), n.here("link/b.txt")), Target: &target}
	made, err := n.Transfers().Create(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if request.Sources[0].Location != n.here("filebridge/NAS/a.txt") {
		t.Error("the request of the caller was changed")
	}
	if want := []wire.Location{{Connection: "c_nas", Path: "docs/a.txt"}, n.here("own.txt"), {Connection: "c_nas", Path: "docs/more/b.txt"}}; !slices.Equal(made.Sources, want) {
		t.Errorf("the sources are %+v, want %+v", made.Sources, want)
	}
	done := transferIn(t, n, made.ID, wire.TransferFinished)
	for name, want := range map[string]string{"a.txt": "from the server", "own.txt": "own", "b.txt": "also from there"} {
		if got, err := os.ReadFile(filepath.Join(n.home, "target", name)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; %+v", name, got, err, done.Files)
		}
	}

	in := n.here("filebridge/NAS/more")
	for what, test := range map[string]struct {
		request wire.NewTransfer
		field   string
		texts   []string
	}{
		"the folder itself":      {wire.NewTransfer{Sources: wire.Sources(n.here("filebridge/NAS")), Target: &target}, "sources", []string{"This is all of “NAS”"}},
		"a target":               {wire.NewTransfer{Sources: wire.Sources(n.here("own.txt")), Target: &in}, "target", []string{"shows “NAS”", "the connection “Cellar”"}},
		"a target behind a link": {wire.NewTransfer{Sources: wire.Sources(n.here("own.txt")), Target: new(n.here("link"))}, "target", []string{"“NAS”"}},
		"a move":                 {wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(n.here("filebridge/NAS/a.txt")), Target: &target}, "sources", []string{"To change something there"}},
		"a new name":             {wire.NewTransfer{Operation: wire.OperationMove, Name: "b", Sources: wire.Sources(n.here("filebridge/NAS/a.txt")), Target: new(n.here("filebridge/NAS"))}, "target", []string{"To change something there"}},
		"a deletion":             {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("own.txt"), n.here("filebridge/NAS/a.txt"))}, "sources", []string{"To change something there"}},
		"a deletion of all":      {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("filebridge/NAS"))}, "sources", []string{"To change something there"}},
		"a deletion above":       {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("filebridge"))}, "sources", []string{"while “NAS” is shown in it"}},
		"a goal with this name":  {wire.NewTransfer{OnConflict: wire.Replace, Sources: wire.Sources(wire.Location{Connection: "c_nas", Path: "x/NAS"}), Target: new(n.here("filebridge"))}, "sources", []string{"“NAS”"}},
	} {
		_, err := n.Transfers().Create(t.Context(), test.request)
		wantField(t, what, err, wire.CodeBadRequest, test.field, test.texts...)
	}
	place := n.here("filebridge/NAS").Path
	_, err = n.NewFolder(t.Context(), wire.LocalID, wire.NewFolder{Path: place + "/new", Parents: true})
	wantField(t, "a new folder", err, wire.CodeBadRequest, "path", "To change something there")
	_, err = n.Size(t.Context(), wire.LocalID, place+"/a.txt", wire.File, wire.OperationDelete)
	wantField(t, "a size", err, wire.CodeBadRequest, "path", "To change something there")
	if _, err := os.Stat(filepath.Join(n.front.trap, "new")); err == nil {
		t.Error("a folder was made in the volume")
	}
}

// Whoever copies the home folder does not want the servers in it. Not one request goes there.
func TestCopyOfTheHomeFolder(t *testing.T) {
	n := newShownNAS(t)
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(n.home, "own.txt"), []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The queue passes over links, so this time the trap is a folder.
	place := filepath.Join(n.home, "filebridge", "NAS")
	if err := errors.Join(os.Remove(place), os.Mkdir(place, 0o700), os.WriteFile(place+"/trap.txt", nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	before := n.server.Connections() // the engine has asked once whether it works
	made, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(n.home)), Target: new(at(target))})
	if err != nil {
		t.Fatal(err)
	}
	done := transferIn(t, n, made.ID, wire.TransferFinished)
	if got, err := os.ReadFile(filepath.Join(target, "ada", "own.txt")); err != nil || string(got) != "own" {
		t.Errorf("got %q, %v", got, err)
	}
	inside, _ := filepath.Glob(filepath.Join(target, "ada", "filebridge", "NAS", "*"))
	if len(inside) != 0 || n.server.Connections() != before {
		t.Errorf("copied %q, with %d connections to the server", inside, n.server.Connections()-before)
	}
	items, err := n.Transfers().Items(t.Context(), made.ID, wire.ItemSkipped, "")
	if err != nil || len(items.Items) != 1 || items.Items[0].Error == nil || !strings.Contains(items.Items[0].Error.Message, "“NAS” is a server that filebridge shows here") {
		t.Errorf("skipped: %+v, %v; %+v", items, err, done)
	}
}

// A link in the trash can lead to a place at which a volume was made since. It stays, and everything beside it goes.
func TestEraseALinkToAVolume(t *testing.T) {
	n := newShownNAS(t)
	place, folder := filepath.Join(n.home, "later"), filepath.Join(n.home, "a")
	if err := errors.Join(os.Mkdir(folder, 0o700), os.Symlink(place, filepath.Join(folder, "link")), os.WriteFile(filepath.Join(folder, "other.txt"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	made, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("a/link"), n.here("a/other.txt"))})
	if err != nil {
		t.Fatal(err)
	}
	transferIn(t, n, made.ID, wire.TransferFinished)
	later, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Name: "later", Place: place, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, isOn := range []bool{false, true} {
		if isOn {
			if _, err := n.Volumes().Mount(t.Context(), later.ID); err != nil {
				t.Fatal(err)
			}
		}
		trash, err := n.Transfers().Trash(t.Context(), wire.TrashFilter{}, "")
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, entry := range trash.Entries {
			ids = append(ids, entry.ID)
		}
		erase, err := n.Transfers().EraseTrash(t.Context(), wire.EraseTrash{IDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(time.Minute); erase.State != wire.TransferFinished; time.Sleep(time.Millisecond) {
			if erase, err = n.Transfers().Get(t.Context(), erase.ID); err != nil || time.Now().After(end) {
				t.Fatalf("mounted %v: %+v, %v", isOn, erase, err)
			}
		}
		items, err := n.Transfers().Items(t.Context(), erase.ID, wire.ItemFailed, "")
		if err != nil || len(items.Items) != 1 || items.Items[0].Error == nil || !strings.Contains(items.Items[0].Error.Message, "“later”") {
			t.Errorf("mounted %v: failed are %+v, %v", isOn, items, err)
		}
		if trash, err = n.Transfers().Trash(t.Context(), wire.TrashFilter{}, ""); err != nil || len(trash.Entries) != 1 || !strings.HasSuffix(trash.Entries[0].Path, "a/link") {
			t.Fatalf("mounted %v: left in the trash are %+v, %v", isOn, trash, err)
		}
	}
	if left, err := os.ReadDir(n.front.trap); err != nil || len(left) != 1 {
		t.Errorf("something has changed in the volume: %v, %v", left, err)
	}
}

// Each look into a locked store can be a window that asks for the password. Whoever closes the first one does not want another.
func TestLockedStoreIsAskedOnce(t *testing.T) {
	n := newShownNAS(t)
	n.store.isLocked.Store(true)
	defer n.store.isLocked.Store(false)
	source := wire.Location{Connection: "c_nas", Path: "docs/a.txt"}
	for what, target := range map[string]wire.Location{"at the server": {Connection: "c_nas", Path: "docs/more"}, "here": at(n.home)} {
		n.store.asked.Store(0)
		_, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(source), Target: &target})
		if asked := n.store.asked.Load(); wire.CodeOf(err) != wire.CodeStoreLocked || asked != 1 {
			t.Errorf("a target %s: the user was asked %d times, and then: %v", what, asked, err)
		}
	}
	n.store.asked.Store(0)
	_, err := n.Check(t.Context(), "c_nas")
	if asked := n.store.asked.Load(); wire.CodeOf(err) != wire.CodeStoreLocked || asked != 1 {
		t.Errorf("a check: the user was asked %d times, and then: %v", asked, err)
	}
}

// A step of the queue can meet a volume that has come since. It must not even look there.
func TestStepsDoNotLookIntoVolumes(t *testing.T) {
	n := newShownNAS(t)
	in, f := n.here("filebridge/NAS/trap.txt"), n.files
	trash := wire.Location{Connection: wire.LocalID, Path: n.here("filebridge/NAS/.filebridge-trash/x").Path}
	upload := queueUpload(in)
	behind := f.own.files
	f.own.files = struct{ servers }{} // whatever gets through ends in a panic
	for what, call := range map[string]func() error{
		"list":     func() error { _, err := f.List(t.Context(), in); return err },
		"look":     func() error { _, err := f.Look(t.Context(), in); return err },
		"stat":     func() error { _, err := f.Stat(t.Context(), in); return err },
		"folder":   func() error { _, err := f.Folder(t.Context(), n.here("filebridge/NAS")); return err },
		"has":      func() error { _, err := f.Has(t.Context(), in); return err },
		"space":    func() error { _, err := f.Space(t.Context(), in); return err },
		"open":     func() error { _, _, err := f.Open(t.Context(), in, wire.Entry{}, 0); return err },
		"whole":    func() error { _, _, err := f.Whole(t.Context(), in, 1); return err },
		"make":     func() error { return f.MakeFolder(t.Context(), in) },
		"can move": func() error { return f.CanMove(t.Context(), in, wire.File) },
		"trash":    func() error { _, err := f.TrashFolder(t.Context(), n.here("filebridge/NAS"), "x"); return err },
		"mark":     func() error { return f.Mark(t.Context(), upload) },
		"step":     func() error { _, err := f.TimeStep(t.Context(), upload); return err },
		"discard":  func() error { return f.Discard(t.Context(), upload) },
		"commit":   func() error { return f.Commit(t.Context(), upload, receipt) },
		"replace":  func() error { _, err := f.Replace(t.Context(), upload, receipt, oldAt(trash.Path+"/a")); return err },
		"upload":   func() error { _, err := f.Upload(t.Context(), upload, nil); return err },
		"move":     func() error { return f.Move(t.Context(), moveOf(in, n.here("x"), false, false)) },
		"again":    func() error { return f.Move(t.Context(), moveOf(in, n.here("x"), true, false)) },
		"ask":      func() error { return f.Move(t.Context(), moveOf(n.here("x"), in, true, true)) },
		"erase":    func() error { return f.Erase(t.Context(), eraseIn(trash, false), noNews) },
		"erased":   func() error { return f.Erase(t.Context(), eraseIn(trash, true), noNews) },
		"tidy":     func() error { f.Tidy(t.Context(), trash); return errInVolume(n.volume) }, // it has no answer
	} {
		func() {
			defer func() {
				if recover() != nil {
					t.Errorf("%s has asked for something in the volume", what)
				}
			}()
			if err := call(); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "“NAS” is a server that filebridge shows here") {
				t.Errorf("%s: got %v", what, err)
			}
		}()
	}
	f.own.files = behind
	if left, err := os.ReadDir(n.front.trap); err != nil || len(left) != 1 {
		t.Errorf("something has changed in the volume: %v, %v", left, err)
	}
	// Not even with the whole folder in the trash.
	if err := f.Move(t.Context(), moveOf(n.here("filebridge"), n.here("elsewhere"), false, false)); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the folder above it was moved: %v", err)
	}
	if err := f.CanMove(t.Context(), n.here("filebridge"), wire.Folder); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("the folder above it can be moved: %v", err)
	}
}

// The folder of a volume that is off is closed. Whoever copies the home folder hears why it is not in the copy, and that is no failure.
func TestClosedFolderOfAVolume(t *testing.T) {
	n := newShownNAS(t)
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(filepath.Join(n.home, "target"), 0o700), os.WriteFile(filepath.Join(n.home, "own.txt"), []byte("own"), 0o600)); err != nil {
		t.Fatal(err)
	}
	const text = "This is the folder of “NAS”, which is not mounted"
	copied := func() (skipped wire.TransferItems, target string) {
		t.Helper()
		target = t.TempDir()
		made, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(n.home)), Target: new(at(target))})
		if err != nil {
			t.Fatal(err)
		}
		if done := transferIn(t, n, made.ID, wire.TransferFinished); done.Files.Failed != 0 {
			t.Errorf("failed: %+v", done)
		}
		if skipped, err = n.Transfers().Items(t.Context(), made.ID, wire.ItemSkipped, ""); err != nil {
			t.Fatal(err)
		}
		return skipped, filepath.Join(target, "ada")
	}
	items, target := copied()
	if len(items.Items) != 1 || items.Items[0].Error == nil || !strings.Contains(items.Items[0].Error.Message, text) {
		t.Errorf("skipped: %+v", items)
	}
	if got, err := os.ReadFile(filepath.Join(target, "own.txt")); err != nil || string(got) != "own" {
		t.Errorf("got %q, %v", got, err)
	}

	target2 := n.here("target")
	for what, test := range map[string]struct {
		request wire.NewTransfer
		field   string
	}{
		"a copy into it":      {wire.NewTransfer{Sources: wire.Sources(n.here("own.txt")), Target: new(n.here("filebridge/NAS"))}, "target"},
		"a copy below it":     {wire.NewTransfer{Sources: wire.Sources(n.here("own.txt")), Target: new(n.here("filebridge/NAS/docs"))}, "target"},
		"a copy out of it":    {wire.NewTransfer{Sources: wire.Sources(n.here("filebridge/NAS/a.txt")), Target: &target2}, "sources"},
		"a move of it":        {wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(n.here("filebridge/NAS")), Target: &target2}, "sources"},
		"a deletion of it":    {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("filebridge/NAS"))}, "sources"},
		"a deletion above it": {wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("filebridge"))}, "sources"},
	} {
		want := text
		if what == "a deletion above it" { // in the trash, nobody could delete it
			want = "the folder of “NAS” is in it, and is closed"
		}
		_, err := n.Transfers().Create(t.Context(), test.request)
		wantField(t, what, err, wire.CodeBadRequest, test.field, want)
	}
	if _, err := n.Files(t.Context(), wire.LocalID, n.here("filebridge/NAS").Path); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), text) {
		t.Errorf("the page Files: %v", err)
	}
	if listing, err := n.Files(t.Context(), wire.LocalID, n.here("filebridge").Path); err != nil || len(listing.Entries) != 1 {
		t.Errorf("the folder above it: %+v, %v", listing, err)
	}

	// Somebody has opened it and put a file there. That one is on this computer and nowhere else.
	place := filepath.Join(n.home, "filebridge", "NAS")
	if err := errors.Join(os.Chmod(place, 0o700), os.WriteFile(place+"/mine", []byte("mine"), 0o600)); err != nil {
		t.Fatal(err)
	}
	items, target = copied()
	if got, err := os.ReadFile(filepath.Join(target, "filebridge", "NAS", "mine")); err != nil || string(got) != "mine" || len(items.Items) != 0 {
		t.Errorf("got %q, %v, and %+v", got, err, items)
	}
	if err := errors.Join(os.Remove(place+"/mine"), n.Volumes().Remove(t.Context(), n.volume.ID)); err != nil {
		t.Fatal(err)
	}
	if made, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(n.here("filebridge"))}); err != nil {
		t.Errorf("a deletion after the volume is removed: %v", err)
	} else {
		transferIn(t, n, made.ID, wire.TransferFinished)
	}
}

// Everything that a connection opens on this computer has to be on this computer.
func TestConnectionsDoNotOpenVolumes(t *testing.T) {
	n := newShownNAS(t)
	place := filepath.Join(n.home, "filebridge", "NAS")
	if err := os.Symlink(place, filepath.Join(n.home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.front.trap, "id"), []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	add := func(id, typ, root string, options map[string]string) {
		t.Helper()
		if err := n.files.own.store.Add(store.Connection{ID: id, Label: id, Type: typ, Root: root, Options: options}); err != nil {
			t.Fatal(err)
		}
	}
	add("c_in", "local", place+"/more", nil)
	add("c_above", "local", n.home, nil)
	add("c_key", "sftp", "", map[string]string{"host": "server.example", "user": "u", "key_file": n.home + "/link/id"})
	add("c_box", "box", "", map[string]string{"box_config_file": place + "/id"})
	t.Chdir(n.home) // rclone begins there with a path that is not a full one
	add("c_from_here", "box", "", map[string]string{"box_config_file": "filebridge/NAS/id"})

	// The page Files gets this from the server.
	if listing, err := n.Files(t.Context(), "c_above", "filebridge/NAS"); err != nil || len(listing.Entries) != 2 {
		t.Errorf("a connection to a folder above it: %+v, %v", listing, err)
	}
	for what, call := range map[string]func() error{
		"files": func() error { _, err := n.Files(t.Context(), "c_in", ""); return err },
		"check": func() error { _, err := n.Check(t.Context(), "c_in"); return err },
	} {
		if err := call(); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "“NAS”") {
			t.Errorf("%s of a connection to a folder in the volume: %v", what, err)
		}
	}
	n.shownIsNot(t, "c_in", "")
	for id, option := range map[string]string{"c_key": "key_file", "c_box": "box_config_file", "c_from_here": "box_config_file"} {
		_, err := n.Files(t.Context(), id, "")
		wantField(t, id, err, wire.CodeBadRequest, option, "“NAS”")
	}
	_, err := n.Update(t.Context(), "c_key", newSecret(n, "c_key", map[string]string{"key_file_pass": "x"}))
	if err == nil || !strings.Contains(err.Error(), "“NAS”") {
		t.Errorf("a new passphrase: %v", err)
	}
	// Box reads its file before there is a connection.
	options := map[string]string{"box_config_file": place + "/id", "box_sub_type": "user"}
	_, err = n.Create(t.Context(), wire.NewConnection{Label: "new", Type: "box", Options: options})
	wantField(t, "a new connection", err, wire.CodeBadRequest, "box_config_file", "“NAS”")
	draft, err := n.CreateDraft(t.Context(), wire.NewDraft{Label: "new", Type: "box", Options: options})
	for end := time.Now().Add(time.Minute); err == nil && draft.Error == nil && time.Now().Before(end); time.Sleep(time.Millisecond) {
		draft, err = n.Draft(draft.ID)
	}
	if err != nil || draft.Error == nil || !strings.Contains(draft.Error.Message, "“NAS”") {
		t.Errorf("a new connection with questions: %+v, %v", draft, err)
	}
}

// shownIsNot opens a connection without the detour of the page Files.
func (n *shownNAS) shownIsNot(t *testing.T, id, path string) {
	t.Helper()
	if _, err := n.runtime.List(t.Context(), id, path); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "“NAS”") {
		t.Errorf("%s was opened: %v", id, err)
	}
}

func TestWhatCanBeShown(t *testing.T) {
	n := newShownNAS(t)
	if err := errors.Join(os.Mkdir(filepath.Join(n.home, "stick"), 0o700), n.files.own.store.Add(store.Connection{ID: "c_disk", Label: "disk", Type: "local", Root: "/tmp"}),
		n.files.own.store.Add(store.Connection{ID: "c_gate", Label: "gate", Type: "ssh"})); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		v     wire.NewVolume
		code  wire.Code
		field string
	}{
		"this computer":       {wire.NewVolume{Connection: wire.LocalID}, wire.CodeBadRequest, "connection"},
		"a folder of it":      {wire.NewVolume{Connection: "c_disk"}, wire.CodeBadRequest, "connection"},
		"a server on the way": {wire.NewVolume{Connection: "c_gate"}, wire.CodeBadRequest, "connection"},
		"a path out of it":    {wire.NewVolume{Connection: "c_nas", Path: "../etc"}, wire.CodeBadRequest, "path"},
		"a path with a slash": {wire.NewVolume{Connection: "c_nas", Path: "docs/"}, wire.CodeBadRequest, "path"},
		"above a place of the engine that is not there": {wire.NewVolume{Connection: "c_nas", Place: filepath.Join(n.home, "stick")}, wire.CodeBadRequest, "place"},
		"a place of the engine":                         {wire.NewVolume{Connection: "c_nas", Place: n.state + "/x"}, wire.CodeBadRequest, "place"},
	} {
		test.v.ReadOnly = true
		_, err := n.Volumes().Create(t.Context(), test.v)
		wantField(t, name, err, test.code, test.field)
	}
	if _, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_none", ReadOnly: true}); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("an unknown connection: %v", err)
	}
	if v, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", ReadOnly: true}); err != nil || v.Name != "Cellar" {
		t.Errorf("without a name: %+v, %v", v, err)
	}
	// Programs can save where the server renames and nothing is replaced on the way.
	if v, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas"}); err != nil || v.ReadOnly {
		t.Errorf("for writing: %+v, %v", v, err)
	}
	if err := errors.Join(n.files.own.store.Add(store.Connection{ID: "c_memory", Label: "memory", Type: "memory"}),
		n.files.own.store.Add(store.Connection{ID: "c_secret", Label: "secret", Type: "crypt", Options: map[string]string{"remote": "c_nas:docs"}})); err != nil {
		t.Fatal(err)
	}
	for _, connection := range []string{"c_memory", "c_secret"} {
		_, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: connection})
		wantField(t, connection, err, wire.CodeCannotWrite, "read_only")
		if _, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: connection, ReadOnly: true}); err != nil {
			t.Errorf("%s, only for reading: %v", connection, err)
		}
	}
}

// After a start of the computer, the volumes come back before anybody has given the key.
func TestMountWithALockedStore(t *testing.T) {
	n := newShownNAS(t)
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	n.queue.Changed("c_nas") // nobody knows any more whether it works
	n.store.isLocked.Store(true)
	if v, err := n.Volumes().Mount(t.Context(), n.volume.ID); err != nil || v.State != wire.VolumeWaiting || v.Reason == nil || v.Reason.Code != wire.CodeStoreLocked {
		t.Errorf("got %+v, %v", v, err)
	}
	if asked := n.store.asked.Load(); asked != 0 {
		t.Errorf("the user was asked for the key %d times", asked)
	}
	n.store.isLocked.Store(false)
	n.StoreOpened()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if now, err := n.Volumes().Get(t.Context(), n.volume.ID); err != nil || time.Now().After(end) {
			t.Fatalf("with the key it is %+v, %v", now, err)
		} else if now.State == wire.VolumeOn {
			break
		}
	}
}

func TestDeleteAConnectionWithVolumes(t *testing.T) {
	n := newShownNAS(t)
	other, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Name: "off", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{false, true} {
		err := n.Delete("c_nas", force)
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeInUse || e.Details == nil || !slices.Equal(e.Details.Volumes, []string{n.volume.ID}) {
			t.Errorf("deleted with force=%v while it is shown: %v", force, err)
		}
	}
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := n.Delete("c_nas", false); err != nil {
		t.Fatal(err)
	}
	all, err := n.Volumes().List(t.Context())
	left, _ := os.ReadDir(filepath.Join(n.home, "filebridge"))
	if err != nil || len(all) != 0 || len(left) != 0 {
		t.Errorf("left are the volumes %+v, %v and the folders %v", all, err, left)
	}
	if _, err := n.Volumes().Mount(t.Context(), other.ID); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("a volume without its connection: %v", err)
	}
}

// The volumes go first: while they do, everything else still works, because the last changes have to be written down (part 2).
func TestVolumesGoBeforeTheTransfersStop(t *testing.T) {
	n := newShownNAS(t)
	target, isDone := t.TempDir(), false
	n.front.isInUse = true
	n.front.unmounted = func() {
		made, err := n.Transfers().Create(context.Background(), wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: "c_nas", Path: "docs/a.txt"}), Target: new(at(target))})
		if err != nil {
			t.Error(err)
			return
		}
		transferIn(t, n, made.ID, wire.TransferFinished)
		isDone = true
	}
	if err := n.realCore.Close(); err != nil {
		t.Fatal(err)
	}
	if !isDone {
		t.Error("the volume has not gone")
	}
}

// Everybody who waits for a server gets an answer before the sleep, and after it no connection from before is used.
func TestSleepOfTheEngine(t *testing.T) {
	n := newShownNAS(t)
	list := func() {
		t.Helper()
		if _, err := n.Files(t.Context(), "c_nas", ""); err != nil {
			t.Error(err)
		}
	}
	list()
	list()
	if got := n.server.Connections(); got != 1 {
		t.Fatalf("%d connections for two lists", got)
	}
	n.sleep(true)
	n.server.StallConnections() // the server has forgotten them meanwhile
	defer n.server.DropConnections()
	n.sleep(false)
	list()
	if got := n.server.Connections(); got != 2 {
		t.Errorf("%d connections, want a new one after the sleep", got)
	}
}

// The computer cannot go to sleep as long as a program waits for the engine. That holds for a deletion and a rename too, for which the queue
// asks a frozen server.
func TestSleepWhileProgramsWait(t *testing.T) {
	n := newShownNAS(t)
	made, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_nas", Path: "docs", Name: "Desk"})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), made.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	w, by := n.front.view.(volume.Writable), volume.Program{PID: 1, Start: time.Now()}
	for name, do := range map[string]func() error{
		"rm":    func() error { return w.Remove(t.Context(), w.Root(), "a.txt", by) },
		"mv":    func() error { return w.Rename(t.Context(), w.Root(), "a.txt", w.Root(), "c.txt", false, by) },
		"mkdir": func() error { _, err := w.MakeFolder(t.Context(), w.Root(), "new", 0o755, by); return err },
	} {
		if _, err := w.List(t.Context(), w.Root()); err != nil {
			t.Fatal(err)
		}
		n.server.Freeze()
		ended := make(chan error, 1)
		go func() { ended <- do() }()
		time.Sleep(200 * time.Millisecond)
		n.sleep(true)
		select {
		case err := <-ended:
			if wire.CodeOf(err) != wire.CodeRemoteUnreachable {
				t.Errorf("%s ends with %v", name, err)
			}
		case <-time.After(20 * time.Second): // so long has the kernel; without the sleep, the program would wait for 30 seconds
			t.Errorf("%s still waits when the system wants to stop all programs", name)
			<-ended
		}
		n.server.Unfreeze()
		n.sleep(false)
	}
}

// The start had too little time for what a crash has left. Once that is away, nobody says any more that it is there.
func TestWarningOfADeadFolder(t *testing.T) {
	n := newShownNAS(t)
	atStart := true
	if _, err := n.Volumes().Change(t.Context(), n.volume.ID, wire.VolumeChange{AtStart: &atStart}); err != nil {
		t.Fatal(err)
	}
	if err := n.realCore.Close(); err != nil {
		t.Fatal(err)
	}
	isAway, asked := make(chan struct{}), atomic.Int32{}
	n.front.cleanUp = func() error {
		if asked.Add(1) == 1 {
			return errors.New("the system is slow")
		}
		<-isAway
		return nil
	}
	if err := n.start(); err != nil {
		t.Fatal(err)
	}
	if got := n.Warnings(); len(got) != 1 || !strings.Contains(got[0], "the system is slow") || !strings.Contains(got[0], "“NAS”") {
		t.Errorf("before it is away: %q", got)
	}
	close(isAway)
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if now, err := n.Volumes().Get(t.Context(), n.volume.ID); err != nil || time.Now().After(end) {
			t.Fatalf("it has not come back: %+v, %v", now, err)
		} else if now.State == wire.VolumeOn {
			break
		}
	}
	if got := n.Warnings(); len(got) != 0 {
		t.Errorf("the volume is on: %q", got)
	}
}

// A mount can take long. Whoever deletes a connection meanwhile has to wait for it, and nobody else has to wait for him.
func TestTransfersWhileADeletionWaits(t *testing.T) {
	n := newShownNAS(t)
	if err := n.store.Add(store.Connection{ID: "c_m", Label: "m", Type: "memory"}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
		t.Fatal(err)
	}
	isMounting, goOn := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(release)
	n.front.mounting = func() { close(isMounting); <-goOn }
	mounted, deleted := make(chan error, 1), make(chan error, 1)
	go func() { _, err := n.Volumes().Mount(t.Context(), n.volume.ID); mounted <- err }()
	<-isMounting
	go func() { deleted <- n.Delete("c_m", false) }()
	for range 100 {
		if !n.using.TryRLock() {
			t.Fatal("a new transfer has to wait")
		}
		n.using.RUnlock()
		time.Sleep(time.Millisecond)
	}
	if _, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: "c_nas", Path: "docs/a.txt"}), Target: new(at(t.TempDir()))}); err != nil {
		t.Error(err)
	}
	select {
	case err := <-deleted:
		t.Errorf("deleted while a volume is being mounted: %v", err)
	default:
	}
	release()
	if err := errors.Join(<-mounted, <-deleted); err != nil {
		t.Error(err)
	}
}

// Somebody deletes a connection while somebody else mounts a volume of it. One of them has to be first.
func TestDeleteWhileMounting(t *testing.T) {
	n := newShownNAS(t)
	if err := n.store.Add(store.Connection{ID: "c_m", Label: "m", Type: "memory"}); err != nil {
		t.Fatal(err)
	}
	v, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_m", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	mounted := make(chan error, 1)
	n.store.deleting = func() {
		go func() { _, err := n.Volumes().Mount(t.Context(), v.ID); mounted <- err }()
		select {
		case err := <-mounted:
			t.Error("mounted while its connection is just being deleted")
			mounted <- err
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err := n.Delete("c_m", false); err != nil {
		t.Error(err)
	}
	if err := <-mounted; wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("mounted after the deletion: %v", err)
	}
	if _, err := n.Volumes().Get(t.Context(), v.ID); wire.CodeOf(err) != wire.CodeNotFound {
		t.Errorf("the volume is still in the list: %v", err)
	}
}
