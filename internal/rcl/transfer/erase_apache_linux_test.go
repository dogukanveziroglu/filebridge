package transfer

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// realApache starts Apache with mod_dav_fs on a folder, without the rights of root. The other tests have a model of
// it that follows its source, and only this one can show that the model is right.
func realApache(t testing.TB) *davServer {
	t.Helper()
	program, err := exec.LookPath("apache2")
	if err != nil {
		t.Skip(err)
	}
	s := &davServer{t: t, base: t.TempDir()}
	root, own := filepath.Join(s.base, "served"), t.TempDir()
	folder(t, root, davTrash)
	folder(t, s.base, "outside/sub")
	modules, mark := filepath.Join(filepath.Dir(program), "../lib/apache2/modules"), "mark-"+text(20)
	if err := os.WriteFile(filepath.Join(root, mark), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var said []byte
	for range 5 { // somebody else can take the port right before Apache does
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := free.Addr().String()
		_ = free.Close()
		config := filepath.Join(own, "conf")
		if err := os.WriteFile(config, []byte(strings.NewReplacer("ADDRESS", address, "OWN", own, "MODULES", modules, "ROOT", root).Replace(apacheConfig)), 0o600); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(program, "-X", "-f", config)
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = command.Wait(); close(ended) }()
		t.Cleanup(func() {
			_ = command.Process.Kill()
			<-ended
		})
		for hasEnded := false; !hasEnded; {
			// Only this one has the file.
			if resp, err := http.Get("http://" + address + "/" + mark); err == nil {
				if _ = resp.Body.Close(); resp.StatusCode == http.StatusOK {
					if err := os.Remove(filepath.Join(root, mark)); err != nil {
						t.Fatal(err)
					}
					s.target = onDisk(t, connect(t, "webdav", "", map[string]string{"url": "http://" + address, "vendor": "other"}), root)
					return s
				}
			}
			select {
			case <-ended:
				hasEnded = true
			case <-time.After(20 * time.Millisecond):
			}
		}
		said, _ = os.ReadFile(filepath.Join(own, "log"))
	}
	t.Fatalf("Apache has not started: %s", said)
	return nil
}

const apacheConfig = `
ServerName localhost
ServerRoot "OWN"
Listen ADDRESS
PidFile "OWN/pid"
Mutex file:OWN
ErrorLog "OWN/log"
LoadModule mpm_event_module "MODULES/mod_mpm_event.so"
LoadModule authz_core_module "MODULES/mod_authz_core.so"
LoadModule dav_module "MODULES/mod_dav.so"
LoadModule dav_fs_module "MODULES/mod_dav_fs.so"
DavLockDB "OWN/locks"
DocumentRoot "ROOT"
<Directory "ROOT">
	Dav On
	Options +FollowSymLinks
	Require all granted
</Directory>
`

func TestEraseOnRealApache(t *testing.T) {
	t.Parallel()
	s := realApache(t)
	for name, text := range map[string]string{"precious": "P", "sub/deep": "D"} {
		if err := os.WriteFile(filepath.Join(s.base, "outside", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.write("docs/keep", "K")
	for _, name := range []string{"plain", "100% of #1?.txt", "Ümlaut ğ", "folder/x", "beside"} {
		s.write(davTrash+"/"+name, "x")
	}
	outside := filepath.Join(s.base, "outside")
	links := map[string]string{
		"to a file": outside + "/precious", "near": "../../keep", "to a folder": outside + "/sub", "to nothing": "nowhere",
	}
	for name, to := range links {
		link(t, s.root, davTrash+"/"+name, to)
	}
	folder(t, s.root, davTrash+"/empty")
	names := []string{"plain", "100% of #1?.txt", "Ümlaut ğ", "to a file", "near", "folder", "empty", "to a folder", "to nothing"} // it lists no link
	got := s.erase(t.Context(), longStarted(), false, s.things(names...)...)
	if got.err != nil {
		t.Fatal(got.err)
	}
	for _, name := range names[:3] {
		if err, hasEnded := got.ended[name]; !hasEnded || err != nil {
			t.Errorf("%q has ended: %t, %v", name, hasEnded, err)
		}
	}
	for _, name := range names[3:] {
		if err := got.ended[name]; wire.CodeOf(err) != wire.CodeCannotErase || got.partly[name] {
			t.Errorf("%q: %v, partly %t", name, err, got.partly[name])
		}
	}
	wantTree(t, outside, map[string]string{"precious": "P", "sub/": "", "sub/deep": "D"})
	left := map[string]string{"beside": "x", "folder/": "", "folder/x": "x", "empty/": ""}
	for name, to := range links {
		left[name] = "-> " + to
	}
	wantTree(t, filepath.Join(s.root, davTrash), left)
	s.wantFile(t, "docs/keep", "K")
	if got.gone != 3 {
		t.Errorf("%d things are gone", got.gone)
	}
}
