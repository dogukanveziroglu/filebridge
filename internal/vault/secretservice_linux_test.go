package vault

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// These tests cover what a real service does not do on demand. TestGnomeKeyring has the rest.

// startBus starts a private bus that nobody else uses, and makes it the bus of the test. It
// cannot start any service.
func startBus(t *testing.T) {
	t.Helper()
	program, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "bus.conf")
	err = os.WriteFile(config, fmt.Appendf(nil, `<busconfig>
  <type>session</type>
  <listen>unix:path=%s</listen>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>`, dbus.EscapeBusAddressValue(filepath.Join(dir, "bus"))), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, program, "--config-file="+config, "--nofork", "--print-address")
	cmd.Stderr = os.Stderr
	// If the tests run out of time, nobody is left to end it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait() // it was killed
	})
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the bus has not started: %v", err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(address))
}

const (
	fakeCollection = dbus.ObjectPath("/org/freedesktop/secrets/collection/fake")
	fakePrompt     = dbus.ObjectPath("/org/freedesktop/secrets/prompt/fake")
	fakeSession    = dbus.ObjectPath("/org/freedesktop/secrets/session/fake")
)

// fakeService is a Secret Service for plain sessions with one collection.
type fakeService struct {
	silent       bool   // it never answers
	noCollection bool   // the user has none yet
	locked       bool   // the collection
	blind        bool   // it does not know the items of a locked collection, like KWallet
	stubborn     bool   // it stays locked even if the user agrees
	confirm      bool   // every change needs a prompt, as KeePassXC can do
	broken       bool   // every search fails
	user         string // what the user does with a prompt: "agrees", "refuses", "is away" or "logs out"

	conn      *dbus.Conn
	mu        sync.Mutex
	items     map[dbus.ObjectPath]*fakeItem
	made      int
	after     func() // what the current prompt is about
	prompts   int
	dismissed int // prompts that the client has taken back
}

type fakeItem struct {
	service    *fakeService
	path       dbus.ObjectPath
	attributes map[string]string
	secret     secret
}

// start puts the service on the bus of the test.
func (f *fakeService) start(t *testing.T) *fakeService {
	t.Helper()
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f.conn, f.items = conn, make(map[dbus.ObjectPath]*fakeItem)
	err = errors.Join(
		conn.Export(f, servicePath, serviceInterface),
		conn.Export(fakeCollectionObject{f}, fakeCollection, collectionInterface),
		conn.Export(fakeCollectionObject{f}, fakeCollection, "org.freedesktop.DBus.Properties"),
		conn.Export(fakePromptObject{f}, fakePrompt, promptInterface),
	)
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := conn.RequestName(serviceName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("cannot take the name of the service: %v, %v", reply, err)
	}
	return f
}

// ask returns the path of a prompt that does action if the user agrees. Without a need for a
// prompt, it does so at once.
func (f *fakeService) ask(needed bool, action func()) dbus.ObjectPath {
	if !needed {
		action()
		return nothing
	}
	f.after = action
	return fakePrompt
}

func (f *fakeService) OpenSession(algorithm string, _ dbus.Variant) (dbus.Variant, dbus.ObjectPath, *dbus.Error) {
	if f.silent {
		time.Sleep(limit)
	}
	if algorithm != "plain" {
		return dbus.MakeVariant(""), nothing, dbus.NewError("org.freedesktop.DBus.Error.NotSupported", nil)
	}
	return dbus.MakeVariant(""), fakeSession, nil
}

func (f *fakeService) SearchItems(wanted map[string]string) (open, locked []dbus.ObjectPath, err *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken {
		return nil, nil, dbus.NewError("org.freedesktop.DBus.Error.Failed", []any{"the disk is on fire"})
	}
	open, locked = []dbus.ObjectPath{}, []dbus.ObjectPath{}
	for path, item := range f.items {
		switch {
		case !maps.Equal(item.attributes, wanted):
		case !f.locked:
			open = append(open, path)
		case !f.blind:
			locked = append(locked, path)
		}
	}
	return open, locked, nil
}

func (f *fakeService) Unlock(objects []dbus.ObjectPath) ([]dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []dbus.ObjectPath{}, f.ask(true, func() { f.locked = f.stubborn }), nil
}

func (f *fakeService) ReadAlias(name string) (dbus.ObjectPath, *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != "default" || f.noCollection {
		return nothing, nil
	}
	return fakeCollection, nil
}

func (f *fakeService) CreateCollection(_ map[string]dbus.Variant, alias string) (dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if alias != "default" {
		return nothing, nothing, dbus.MakeFailedError(errors.New("want the alias default"))
	}
	return nothing, f.ask(true, func() { f.noCollection = false }), nil
}

type fakeCollectionObject struct{ f *fakeService }

func (c fakeCollectionObject) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if iface != collectionInterface || name != "Locked" {
		return dbus.Variant{}, dbus.MakeFailedError(errors.New("no such property"))
	}
	return dbus.MakeVariant(c.f.locked), nil
}

func (c fakeCollectionObject) CreateItem(properties map[string]dbus.Variant, s secret, replace bool) (dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	attributes, ok := properties[itemInterface+".Attributes"].Value().(map[string]string)
	if title, _ := properties[itemInterface+".Label"].Value().(string); !ok || title == "" || replace || s.Session != fakeSession {
		return nothing, nothing, dbus.MakeFailedError(errors.New("wrong arguments"))
	}
	if f.locked {
		return nothing, nothing, dbus.NewError(isLockedError, nil)
	}
	f.made++
	item := &fakeItem{f, dbus.ObjectPath(fmt.Sprintf("%s/%d", fakeCollection, f.made)), attributes, s}
	if err := f.conn.Export(item, item.path, itemInterface); err != nil {
		return nothing, nothing, dbus.MakeFailedError(err)
	}
	prompt := f.ask(f.confirm, func() { f.items[item.path] = item })
	if prompt != nothing {
		return nothing, prompt, nil
	}
	return item.path, nothing, nil
}

func (i *fakeItem) GetSecret(dbus.ObjectPath) (secret, *dbus.Error) {
	i.service.mu.Lock()
	defer i.service.mu.Unlock()
	if i.service.locked {
		return secret{Session: nothing}, dbus.NewError(isLockedError, nil)
	}
	return i.secret, nil
}

func (i *fakeItem) Delete() (dbus.ObjectPath, *dbus.Error) {
	i.service.mu.Lock()
	defer i.service.mu.Unlock()
	return i.service.ask(i.service.confirm, func() { delete(i.service.items, i.path) }), nil
}

type fakePromptObject struct{ f *fakeService }

func (p fakePromptObject) Prompt(string) *dbus.Error {
	f := p.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts++
	switch f.user {
	case "agrees":
		f.after()
	case "is away":
		return nil
	case "logs out": // the service ends before it can reply
		f.conn.Close()
		return nil
	}
	if err := f.conn.Emit(fakePrompt, promptInterface+".Completed", f.user != "agrees", dbus.MakeVariant("")); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (p fakePromptObject) Dismiss() *dbus.Error {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	p.f.dismissed++
	return nil
}

// expect compares how often the user was asked since the last call.
func (f *fakeService) expect(t *testing.T, prompts int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prompts != prompts {
		t.Errorf("the user was asked %d times, want %d", f.prompts, prompts)
	}
	f.prompts = 0
}

func (f *fakeService) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// wantUnavailable checks that nobody has to wait for a vault that is not there.
func wantUnavailable(t *testing.T) {
	t.Helper()
	defer func(limit time.Duration) { answerLimit = limit }(answerLimit)
	answerLimit = 200 * time.Millisecond
	start := time.Now()
	wantError(t, System(""), "key", ErrUnavailable)
	if took := time.Since(start); took > answerLimit+time.Second {
		t.Errorf("this took %v", took)
	}
}

func TestNoBus(t *testing.T) {
	for name, address := range map[string]string{
		"no socket":  "unix:path=" + filepath.Join(t.TempDir(), "bus"),
		"no address": "nonsense",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
			wantUnavailable(t)
			if err := (secretService{}).Put(newContext(t), "key", newKey(1)); !errors.Is(err, ErrUnavailable) {
				t.Errorf("Put: %v, want ErrUnavailable", err)
			}
			if err := (secretService{}).Delete(newContext(t), "key"); !errors.Is(err, ErrUnavailable) {
				t.Errorf("Delete: %v, want ErrUnavailable", err)
			}
		})
	}
}

func TestNoServiceUntilLater(t *testing.T) {
	startBus(t)
	wantUnavailable(t)
	source := System("")
	wantError(t, source, "key", ErrUnavailable)

	new(fakeService).start(t)
	testSource(t, source, "key", "other")
}

// Whether the vault is open is found out without a question to the user, and without a start of the service.
func TestIsOpen(t *testing.T) {
	isOpen := func() bool { return (secretService{}).IsOpen(newContext(t)) }
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "bus"))
	if isOpen() {
		t.Error("without a bus")
	}
	startBus(t)
	if isOpen() {
		t.Error("without a service")
	}
	f := (&fakeService{noCollection: true, locked: true, user: "agrees"}).start(t)
	if isOpen() {
		t.Error("without a keyring")
	}
	f.set(func() { f.noCollection = false })
	if isOpen() {
		t.Error("it is locked")
	}
	f.set(func() { f.locked = false })
	if !isOpen() {
		t.Error("it is open")
	}
	f.expect(t, 0)
}

func TestSilentBus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bus")
	listener, err := net.Listen("unix", path) // connections wait here for ever
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+path)
	wantUnavailable(t)
}

func TestSilentService(t *testing.T) {
	startBus(t)
	(&fakeService{silent: true}).start(t)
	wantUnavailable(t)

	// If the caller gives up first, this says nothing about the vault.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := (secretService{}).Get(ctx, "key"); err != context.DeadlineExceeded {
		t.Errorf("Get: %v, want the error of the context", err)
	}
}

func TestPlainSession(t *testing.T) {
	startBus(t)
	f := new(fakeService).start(t)
	testSource(t, secretService{}, "key", "other")
	f.expect(t, 0)
}

func TestServiceThatConfirmsEveryChange(t *testing.T) {
	startBus(t)
	f := (&fakeService{confirm: true, user: "agrees"}).start(t)
	testSource(t, secretService{}, "key", "other")
	f.expect(t, 4)

	f.set(func() { f.user = "refuses" })
	if err := (secretService{}).Put(newContext(t), "key", newKey(1)); !errors.Is(err, ErrLocked) {
		t.Errorf("Put: %v, want ErrLocked", err)
	}
	f.expect(t, 1)
}

func TestUnlock(t *testing.T) {
	for _, blind := range []bool{false, true} {
		t.Run(fmt.Sprintf("blind=%v", blind), func(t *testing.T) {
			startBus(t)
			s := secretService{}
			f := (&fakeService{blind: blind}).start(t)
			if err := s.Put(newContext(t), "key", newKey(1)); err != nil {
				t.Fatal(err)
			}

			f.set(func() { f.locked, f.user = true, "refuses" })
			for _, name := range []string{"key", "missing"} {
				wantError(t, s, name, ErrLocked)
				f.expect(t, 1)
			}
			if err := s.Put(newContext(t), "new", newKey(2)); !errors.Is(err, ErrLocked) {
				t.Errorf("Put: %v, want ErrLocked", err)
			}
			if err := s.Delete(newContext(t), "key"); !errors.Is(err, ErrLocked) {
				t.Errorf("Delete: %v, want ErrLocked", err)
			}
			f.expect(t, 2)

			// It says that it is open now, but it is not. Asking again and again would not help.
			f.set(func() { f.user, f.stubborn = "agrees", true })
			wantError(t, s, "key", ErrLocked)
			f.expect(t, 1)

			f.set(func() { f.stubborn = false })
			wantKey(t, s, "key", newKey(1))
			f.expect(t, 1)
			wantError(t, s, "missing", ErrNotFound)
			f.expect(t, 0)

			f.set(func() { f.locked = true })
			wantError(t, s, "missing", ErrNotFound)
			f.expect(t, 1)
			f.set(func() { f.locked = true })
			if err := s.Put(newContext(t), "new", newKey(2)); err != nil {
				t.Errorf("Put: %v", err)
			}
			f.expect(t, 1)
			wantKey(t, s, "new", newKey(2))
		})
	}
}

func TestPromptWithoutAnswer(t *testing.T) {
	startBus(t)
	f := (&fakeService{noCollection: true, user: "is away"}).start(t)
	timeout := func(use func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if err := use(ctx); err != context.DeadlineExceeded {
			t.Errorf("%v, want the end of the time", err)
		}
		f.expect(t, 1)
	}
	timeout(func(ctx context.Context) error { return secretService{}.Put(ctx, "key", newKey(1)) })
	dismissed := func() (n int) {
		f.set(func() { n = f.dismissed })
		return n
	}
	for deadline := time.Now().Add(limit); dismissed() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nobody has taken the prompt off the screen")
		}
	}

	// TestGnomeKeyring shows what would happen to GNOME Keyring.
	f.set(func() { f.noCollection, f.locked = false, true })
	timeout(func(ctx context.Context) error {
		_, err := secretService{}.Get(ctx, "key")
		return err
	})
	f.set(func() { f.user = "refuses" })
	wantError(t, secretService{}, "key", ErrLocked) // the service has seen everything before this
	if n := dismissed(); n != 1 {
		t.Errorf("%d prompts were taken back, want only the one for a new collection", n)
	}
}

// Nobody can answer a question any more if the service that has asked it is gone.
func TestServiceEndsDuringPrompt(t *testing.T) {
	for _, user := range []string{"is away", "logs out"} {
		t.Run("the user "+user, func(t *testing.T) {
			startBus(t)
			f := (&fakeService{locked: true, user: user}).start(t)
			got := make(chan error, 1)
			go func() {
				_, err := secretService{}.Get(t.Context(), "key")
				got <- err
			}()
			for asked := 0; asked == 0; time.Sleep(5 * time.Millisecond) {
				f.set(func() { asked = f.prompts })
			}
			f.conn.Close()
			new(fakeService).start(t)
			select {
			case err := <-got:
				if !errors.Is(err, ErrUnavailable) {
					t.Errorf("Get: %v, want ErrUnavailable", err)
				}
			case <-time.After(limit):
				t.Fatal("Get still waits for an answer")
			}
			wantError(t, secretService{}, "key", ErrNotFound) // the new service is open
		})
	}
}

func TestNoCollection(t *testing.T) {
	startBus(t)
	s := secretService{}
	f := (&fakeService{noCollection: true, user: "refuses"}).start(t)
	wantError(t, s, "key", ErrNotFound)
	f.expect(t, 0)
	if err := s.Put(newContext(t), "key", newKey(1)); !errors.Is(err, ErrLocked) {
		t.Errorf("Put without a password for the new collection: %v, want ErrLocked", err)
	}
	f.expect(t, 1)

	f.set(func() { f.user = "agrees" })
	if err := s.Put(newContext(t), "key", newKey(1)); err != nil {
		t.Fatal(err)
	}
	f.expect(t, 1)
	wantKey(t, s, "key", newKey(1))
}

// What cannot be read is not missing: the engine would make a new key.
func TestServiceErrorIsNotMissing(t *testing.T) {
	startBus(t)
	s := secretService{}
	f := new(fakeService).start(t)
	if err := s.Put(newContext(t), "key", newKey(1)); err != nil {
		t.Fatal(err)
	}
	refuses := func(problem, text string) {
		t.Helper()
		key, err := s.Get(newContext(t), "key")
		if err == nil || key != nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: Get = %d bytes, %v; want an error with %q", problem, len(key), err, text)
		}
	}
	f.set(func() { f.broken = true })
	refuses("a failed search", "the disk is on fire")
	if err := s.Put(newContext(t), "key", newKey(2)); err == nil {
		t.Error("Put has stored a key although it could not look for an old one")
	}
	f.set(func() {
		f.broken = false
		for _, item := range f.items {
			item.secret.Value = []byte("not a key")
		}
	})
	refuses("a damaged item", "cannot be used")
}
