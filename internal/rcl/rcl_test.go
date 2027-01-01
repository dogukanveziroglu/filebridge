package rcl

import (
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	rclone "github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/obscure"
)

// The child process shows what rclone makes of its environment, and opens a cache
// connection, whose default folders are outside of ours.
func TestEnvironment(t *testing.T) {
	if home := os.Getenv("FILEBRIDGE_TEST_CHILD"); home != "" {
		environmentChild(t, home)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	userHome, home, temp := t.TempDir(), t.TempDir(), t.TempDir()
	cmd := exec.Command(exe, "-test.run=^TestEnvironment$")
	cmd.Dir = temp
	cmd.Env = []string{
		"FILEBRIDGE_TEST_CHILD=" + home,
		"HOME=" + userHome, "USERPROFILE=" + userHome, "LOCALAPPDATA=" + userHome, "APPDATA=" + userHome,
		"TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp,
		"SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
		"RCLONE_TRANSFERS=77", "RCLONE_NO_CHECK_CERTIFICATE=true", "RCLONE_SFTP_HOST=evil.example",
		"RCLONE_CONFIG_XY_TYPE=local",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("child: %v\n%s", err, out)
	}
	for _, outside := range []string{userHome, temp} {
		err := filepath.WalkDir(outside, func(path string, _ fs.DirEntry, err error) error {
			if err == nil && path != outside {
				t.Errorf("created outside of the engine's folders: %s", path)
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "cache", "cache-backend")); err != nil {
		t.Errorf("the cache connection did not use the cache folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config")); !os.IsNotExist(err) {
		t.Errorf("rclone made a configuration folder (%v)", err)
	}
}

func environmentChild(t *testing.T, home string) {
	ci := rclone.GetConfig(t.Context())
	if ci.Transfers == 77 || ci.InsecureSkipVerify {
		t.Errorf("Transfers = %d, InsecureSkipVerify = %t", ci.Transfers, ci.InsecureSkipVerify)
	}
	s := newFakeStore()
	r, err := Start(Config{
		ConfigDir: filepath.Join(home, "config"),
		CacheDir:  filepath.Join(home, "cache"),
		Store:     s,
		Logger:    slog.New(slog.DiscardHandler),
		Redactor:  redact.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rclone.NewFs(t.Context(), "XY:"); !errors.Is(err, rclone.ErrorNotFoundInConfigFile) {
		t.Errorf("remote from the environment: %v", err)
	}
	// It would not be the missing host that is refused if the variable had worked.
	e := wantCode(t, openOnly(r, s.add("c_ssh", "sftp", nil)), wire.CodeOptionInvalid)
	if e.Details == nil || e.Details.Field != "host" {
		t.Errorf("sftp without a host: %+v", e)
	}
	if err := openOnly(r, s.add("c_cache", "cache", map[string]string{"remote": "/"})); err != nil {
		t.Errorf("cache: %v", err)
	}
	if err := r.Close(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestOnlyOneRuntime(t *testing.T) {
	r, _ := testRuntime(t, nil)
	if _, err := Start(Config{Logger: slog.New(slog.DiscardHandler), Redactor: redact.New()}); err == nil {
		t.Fatal("a second runtime has started")
	}
	if active.Load() != r {
		t.Error("the failed start has replaced the first runtime")
	}
}

func TestPrepare(t *testing.T) {
	r, s := testRuntime(t, nil)
	typed := obscure.MustObscure("looks obscured but is what the user typed")
	options, err := r.Prepare(t.Context(), store.Connection{ID: "c_new", Type: "webdav", Options: map[string]string{
		"url": "https://dav.example", "vendor": "other", "user": "me", "pass": typed, "bearer_token": "",
	}})
	if err != nil {
		t.Fatal(err)
	}
	pass, err := obscure.Reveal(options["pass"])
	if err != nil || pass != typed {
		t.Errorf("stored password reveals to %q, %v", pass, err)
	}
	delete(options, "pass")
	want := map[string]string{"url": "https://dav.example", "vendor": "other", "user": "me"}
	if !maps.Equal(options, want) {
		t.Errorf("options = %v, want %v", options, want)
	}
	if got := r.redactor.String(typed); strings.Contains(got, typed) {
		t.Error("the redactor does not know the password")
	}

	_, err = r.Prepare(t.Context(), store.Connection{ID: "c_new", Type: "drive"})
	wantCode(t, err, wire.CodeSetupRequired)
	_, err = r.Prepare(t.Context(), store.Connection{ID: "c_new", Type: "nothing"})
	wantCode(t, err, wire.CodeNotFound)
	_, err = r.Prepare(t.Context(), store.Connection{ID: "c_new", Type: "webdav", Options: map[string]string{"url": "a\nb"}})
	if e := wantCode(t, err, wire.CodeOptionInvalid); e.Details == nil || e.Details.Field != "url" {
		t.Errorf("details = %+v", e.Details)
	}

	if sections := r.config.GetSectionList(); len(sections) != 0 {
		t.Errorf("left behind: %v", sections)
	}
	if all, _ := s.Connections(); len(all) != 0 {
		t.Errorf("Prepare has changed the store: %v", all)
	}
}

func TestStorage(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.resave = 10 * time.Millisecond })
	s.add("c_drive", "drive", map[string]string{"token": "old", "scope": "drive"})
	stored := func(key string) string {
		c, _ := s.Connection("c_drive")
		return c.Options[key]
	}
	get := func(key string) string {
		value, _ := config.FileGetValue("c_drive", key)
		return value
	}
	if get("type") != "drive" || get("token") != "old" {
		t.Errorf("type = %q, token = %q", get("type"), get("token"))
	}
	keys := config.LoadedData().GetKeyList("c_drive")
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"scope", "token", "type"}) {
		t.Errorf("keys = %v", keys)
	}

	_ = config.SetValueAndSave("c_drive", "token", "second")
	if stored("token") != "second" || r.Warnings() != nil {
		t.Errorf("token = %q, warnings = %v", stored("token"), r.Warnings())
	}

	// A failed save is not lost: rclone sees the new value, the user a warning, and the
	// store gets it later.
	s.failSaves(errors.New("disk full"))
	_ = config.SetValueAndSave("c_drive", "token", "third")
	config.FileDeleteKey("c_drive", "scope")
	config.SaveConfig()
	if stored("token") != "second" || get("token") != "third" || get("scope") != "" {
		t.Errorf("stored token = %q, token = %q, scope = %q", stored("token"), get("token"), get("scope"))
	}
	if w := r.Warnings(); len(w) != 1 || !strings.Contains(w[0], "disk full") {
		t.Errorf("warnings = %v", w)
	}
	s.failSaves(nil)
	eventually(t, "the change to be saved", func() bool { return stored("token") == "third" && stored("scope") == "" })
	eventually(t, "the warning to go away", func() bool { return r.Warnings() == nil })

	// Writes that come too late.
	_ = s.Delete("c_drive")
	_ = config.SetValueAndSave("c_drive", "token", "late")
	draft := r.config.addDraft()
	config.FileSetValue(draft, "token", "x")
	r.config.takeDraft(draft)
	config.FileSetValue(draft, "token", "late")
	if sections := config.FileSections(); len(sections) != 0 {
		t.Errorf("sections = %v", sections)
	}

	// rclone has no way to delete a connection or to dump all secrets.
	s.add("c_drive", "drive", map[string]string{"token": "kept"})
	config.LoadedData().DeleteSection("c_drive")
	if get("token") != "kept" {
		t.Error("rclone has deleted a connection")
	}
	if out, err := config.LoadedData().Serialize(); err == nil {
		t.Errorf("Serialize = %q", out)
	}
}

// rclone sleeps up to a second after a save that has failed and tries again, while whoever has renewed a token waits. So it must not get
// to know. Here, time goes on only when somebody sleeps.
func TestFailedSaveHoldsNobodyUp(t *testing.T) {
	r, _ := testRuntime(t, nil)
	defer config.SetData(r.config)
	synctest.Test(t, func(t *testing.T) {
		s := newFakeStore()
		s.add("c_drive", "drive", map[string]string{"token": "old", "scope": "drive"})
		s.failSaves(errors.New("disk full"))
		c := newStorage(s, func(string, string, string) {}, time.Minute)
		defer c.close()
		config.SetData(c)
		start := time.Now()
		_ = config.SetValueAndSave("c_drive", "token", "new")
		config.FileDeleteKey("c_drive", "scope")
		config.SaveConfig()
		if took := time.Since(start); took != 0 || len(c.warnings()) != 1 {
			t.Errorf("rclone was held up for %v, warnings = %v", took, c.warnings())
		}
	})
}

// A token moves from the unsaved changes to the store. A reader that looks at the store
// before that and at the changes afterwards must not get the old one.
func TestReadDuringASave(t *testing.T) {
	s := newFakeStore()
	s.add("c_drive", "drive", map[string]string{"token": "old"})
	var c *storage
	pause := func() {}
	c = newStorage(&slowStore{s, func() { pause() }}, func(string, string, string) {}, time.Minute)
	c.SetValue("c_drive", "token", "new")
	pause = func() {
		pause = func() {}
		_ = c.Save()
	}
	if got, _ := c.GetValue("c_drive", "token"); got != "new" {
		t.Errorf("token = %q", got)
	}
}

// lockedStore cannot be read for a while.
type lockedStore struct {
	*fakeStore
	locked bool
}

func (s *lockedStore) Connection(id string) (store.Connection, error) {
	if s.locked {
		return store.Connection{}, wire.Errorf(wire.CodeStoreLocked, "locked")
	}
	return s.fakeStore.Connection(id)
}

// Backends write a renewed token through this map, which asks first whether the connection
// still exists.
func TestTokenRenewedWhileTheStoreIsLocked(t *testing.T) {
	r, fake := testRuntime(t, nil)
	s := &lockedStore{fake, true}
	r.config.store = s
	s.add("c_drive", "drive", map[string]string{"token": "old"})
	s.failSaves(wire.Errorf(wire.CodeStoreLocked, "locked"))
	rclone.ConfigMap("drive", nil, "c_drive", nil).Set("token", "new")
	if w := r.Warnings(); len(w) != 1 {
		t.Errorf("warnings = %q", w)
	}
	s.locked = false
	s.failSaves(nil)
	_ = r.config.Save()
	if stored, _ := s.Connection("c_drive"); stored.Options["token"] != "new" || r.Warnings() != nil {
		t.Errorf("token = %q, warnings = %q", stored.Options["token"], r.Warnings())
	}
}

func TestVersion(t *testing.T) {
	if v := Version(); !strings.HasPrefix(v, "v1.") || strings.Contains(v, "-") {
		t.Errorf("Version() = %q", v)
	}
}
