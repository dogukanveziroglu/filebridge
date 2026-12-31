package rcl

import (
	"encoding/base64"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// No provider may report success without having asked anybody, or because something that is
// no file server has answered. The test runs in a process whose network has no way out, so
// that it cannot send invented keys to public services.
func TestNoServerIsNoSuccess(t *testing.T) {
	if os.Getenv("FILEBRIDGE_TEST_OFFLINE") != "" {
		offlineChild(t)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestNoServerIsNoSuccess$", "-test.v")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"FILEBRIDGE_TEST_OFFLINE=1", "HOME=" + cmd.Dir, "TMPDIR=" + cmd.Dir}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		// As root of its own small world, the process may switch on the loopback interface.
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Skipf("this system does not allow a process without a network: %v", err)
	}
	if err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// waitUntilOpen returns when no attempt to open a connection is running any more, or after a while:
// some backends try for minutes to reach a network that is not there. By then they have long set
// their variables.
func waitUntilOpen(r *Runtime, id string) {
	for begin := time.Now(); time.Since(begin) < 3*time.Second; time.Sleep(5 * time.Millisecond) {
		r.mu.Lock()
		g := r.generations[id]
		isRunning := g != nil && (g.opening != nil || len(g.abandoned) > 0)
		r.mu.Unlock()
		if !isRunning {
			return
		}
	}
}

// switchLoopbackOn is "ip link set lo up".
func switchLoopbackOn() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(fd) }()
	request := struct {
		name  [syscall.IFNAMSIZ]byte
		flags uint16
		_     [22]byte
	}{flags: syscall.IFF_UP}
	copy(request.name[:], "lo")
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&request))); errno != 0 {
		return errno
	}
	return nil
}

// fewestOptions returns what a provider needs before it asks a server, and uses address
// wherever it can. It returns nil for a provider that builds on another connection.
func fewestOptions(ri *fs.RegInfo, address string) map[string]string {
	host, port, _ := net.SplitHostPort(address)
	url, pass := "http://"+address, obscure.MustObscure("some-pass-1")
	key := base64.StdEncoding.EncodeToString([]byte("some-key-1"))
	options := map[string]string{}
	for _, o := range ri.Options {
		described := describe(ri.Name, o)
		switch class := policy.Classify(described); {
		case class == policy.Reference:
			return nil
		case o.Name == "token" && !o.Required:
			options[o.Name] = `{"access_token":"x","token_type":"Bearer","refresh_token":"x","expiry":"2999-01-01T00:00:00Z"}`
		case !o.Required || policy.CheckOption(described, "x") != nil:
		case o.IsPassword:
			options[o.Name] = pass
		case class == policy.URL:
			options[o.Name] = url
		default:
			options[o.Name] = "x"
		}
	}
	maps.Copy(options, map[string]map[string]string{
		"azureblob":            {"account": "someone", "key": key, "endpoint": url + "/someone"},
		"azurefiles":           {"account": "someone", "key": key, "share_name": "x", "endpoint": url + "/someone"},
		"b2":                   {"endpoint": url},
		"filescom":             {"site": url, "api_key": "x"},
		"ftp":                  {"host": host, "port": port, "pass": pass},
		"google cloud storage": {"endpoint": url, "project_number": "1"},
		"hdfs":                 {"namenode": address, "username": "x"},
		"iclouddrive":          {"service": "drive", "cookies": "a=x", "trust_token": "x"},
		"internetarchive":      {"endpoint": url, "front_endpoint": url},
		"internxt":             {"mnemonic": pass},
		"jottacloud":           {"configVersion": "1"},
		"kdrive":               {"endpoint": url, "drive_id": "1", "access_token": "x"},
		"koofr":                {"provider": "other", "endpoint": url},
		"netstorage":           {"protocol": "http", "host": address + "/1"},
		"onedrive":             {"drive_id": "x", "drive_type": "personal"},
		"oracleobjectstorage":  {"provider": "no_auth", "endpoint": url},
		"pixeldrain":           {"api_key": "x"},
		"qingstor":             {"endpoint": url, "access_key_id": "x", "secret_access_key": "x"},
		"s3":                   {"provider": "Other", "endpoint": url, "access_key_id": "x", "secret_access_key": "x"},
		"sftp":                 {"host": host, "port": port},
		"sharefile":            {"endpoint": url, "root_folder_id": "x"},
		"smb":                  {"host": host, "port": port},
		"sugarsync":            {"refresh_token": "x", "access_key_id": "x", "private_access_key": "x", "app_id": "x", "root_id": "https://api.sugarsync.com/folder/x", "authorization": "x", "authorization_expiry": "2999-01-01T00:00:00Z"},
		"swift":                {"auth": url + "/v3", "user": "x", "key": "x"},
		"ulozto":               {"username": "x", "password": pass, "app_token": "x"},
		"zoho":                 {"region": "com"},
	}[ri.Name])
	return options
}

// otherErrors are the providers that do not say that there is no network.
var otherErrors = map[string]string{
	"filen":               "hides the kind of the error",
	"hdfs":                "hides the kind of the error",
	"internetarchive":     "refused by listFolder, see there",
	"mega":                "hides the error",
	"netstorage":          "hides the error",
	"oracleobjectstorage": "cannot list the buckets without a real account",
	"pikpak":              "hides the kind of the error",
	"storj":               "needs an access grant, which nobody can invent",
	"tardigrade":          "an old name of storj",
}

func offlineChild(t *testing.T) {
	addresses, err := net.InterfaceAddrs()
	if err != nil || len(addresses) != 0 {
		t.Fatalf("this process has a network: %v, %v", addresses, err)
	}
	if err := switchLoopbackOn(); err != nil {
		t.Fatal(err)
	}
	s, l := newFakeStore(), defaultLimits
	l.call = time.Second
	r, err := start(Config{
		ConfigDir: t.TempDir(), CacheDir: t.TempDir(), Store: s,
		Logger: slog.New(slog.DiscardHandler), Redactor: redact.New(),
	}, l)
	if err != nil {
		t.Fatal(err)
	}

	closed := closedPort(t)
	providers := 0
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, ri := range fs.Registry {
		if ri.Name == "local" || ri.Name == "memory" || ri.Name == "fbtestfatal" || ri.Name == "testquestions" || ri.Name == policy.Vault || fewestOptions(ri, closed) == nil {
			continue
		}
		providers++
		paths := []string{"", "folder"}
		if ri.Name == "google photos" {
			paths = []string{"album"} // the root is the same for every account
		}
		// One connection after the other: some backends keep settings in global variables. The time
		// limit ends a request, but not what rclone has begun for it.
		list := func(id, path string) (wire.Listing, error) {
			defer waitUntilOpen(r, id)
			return r.List(t.Context(), id, path)
		}
		wg.Go(func() {
			for _, path := range paths {
				l, err := list(s.add("c_"+ri.Name, ri.Name, fewestOptions(ri, closed)), path)
				noNetwork := slices.Contains([]wire.Code{wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout}, wire.CodeOf(err))
				if err == nil || !noNetwork && otherErrors[ri.Name] == "" {
					t.Errorf("%s without a server, path %q: %+v, %v", ri.Name, path, l, err)
				}
			}
			for _, name := range []string{"tidy page", "sloppy page", "empty"} {
				server, asked := listen(t), new(atomic.Int32)
				go func() {
					_ = http.Serve(server, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						asked.Add(1)
						_, _ = io.WriteString(w, pages[name])
					}))
				}()
				id := s.add("c_"+ri.Name+"_"+name, ri.Name, fewestOptions(ri, server.Addr().String()))
				// These would believe such an answer, so they have to get one. On a slow computer, the
				// time limit can end a request before it was sent.
				believes := slices.Contains([]string{"azureblob", "qingstor", "s3", "webdav"}, ri.Name)
				for begin := time.Now(); ; {
					for _, path := range paths {
						if l, err := list(id, path); err == nil && l.Complete {
							t.Errorf("%s, answer %q, path %q: %+v", ri.Name, name, path, l)
						}
					}
					if !believes || asked.Load() > 0 {
						break
					}
					if time.Since(begin) > time.Minute {
						t.Errorf("%s has not asked the server", ri.Name)
						break
					}
				}
			}
		})
	}
	if providers < 50 {
		t.Errorf("only %d providers were asked", providers)
	}
}
