//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests use the servers that people have, as far as they are installed. All of them run without the rights of root here, and
// have their files in a folder of the test.

// realServer is a way to start a server on a folder, and to connect to it.
type realServer struct {
	program string
	// command returns the arguments. own is a folder for the files of the server itself, and write puts one there and
	// returns its path.
	command func(root, own, port string, write func(name, content string) string) []string
	typ     string
	path    string // the root of the connection
	options map[string]string
	// showsLinks says that a link can be seen as one, so no file replaces it.
	showsLinks bool
}

func smbServer(more, share string) func(root, own, port string, write func(name, content string) string) []string {
	return func(root, own, port string, write func(name, content string) string) []string {
		settings := "[global]\nserver role = standalone server\nmap to guest = Bad User\nguest account = " + currentUser().Username +
			"\ninterfaces = 127.0.0.1/8\nbind interfaces only = yes\nrpc start on demand helpers = no\ndisable netbios = yes" +
			"\ndisable spoolss = yes\nload printers = no\nlog level = 0\nlog file = " + own + "/log\nncalrpc dir = " + own + "/n\n" + more
		for _, name := range []string{"private dir", "lock directory", "state directory", "cache directory", "pid directory"} {
			settings += name + " = " + own + "\n"
		}
		settings += "[data]\npath = " + root + "\nguest ok = yes\nread only = no\n" + share
		return []string{"--foreground", "--configfile=" + write("smb.conf", settings), "--log-basename=" + own, "--option=smb ports=" + port}
	}
}

var realServers = map[string]realServer{
	"Samba": {program: "smbd", typ: "smb", path: "data", command: smbServer("", ""), showsLinks: true},
	"Samba with wide links": {program: "smbd", typ: "smb", path: "data",
		command: smbServer("smb3 unix extensions = no\nunix extensions = no\nallow insecure wide links = yes\n", "wide links = yes\n")},
	"vsftpd": {program: "vsftpd", typ: "ftp", options: map[string]string{"user": "anonymous"}, showsLinks: true,
		command: func(root, own, port string, write func(name, content string) string) []string {
			me := currentUser().Username
			return []string{write("conf", strings.Join([]string{
				"listen=YES", "listen_address=127.0.0.1", "listen_port=" + port, "background=NO", "run_as_launching_user=YES",
				"anonymous_enable=YES", "no_anon_password=YES", "anon_root=" + root, "write_enable=YES", "anon_upload_enable=YES",
				"anon_mkdir_write_enable=YES", "anon_other_write_enable=YES", "anon_world_readable_only=NO", "anon_umask=077",
				"seccomp_sandbox=NO", "secure_chroot_dir=" + own, "ftp_username=" + me, "nopriv_user=" + me, "",
			}, "\n"))}
		}},
	"ProFTPD": {program: "proftpd", typ: "ftp", showsLinks: true,
		command: func(root, own, port string, write func(name, content string) string) []string {
			me := currentUser()
			group, err := user.LookupGroupId(me.Gid)
			if err != nil {
				panic(err)
			}
			const password = "$1$filebrid$DQWcjMXJGZND9eTUchnRE1" // real-pass-1
			users := write("users", fmt.Sprintf("nobody-here:%s:%s:%s::%s:/bin/sh\n", password, me.Uid, me.Gid, root))
			program, _ := exec.LookPath("proftpd")
			return []string{"-n", "-q", "-c", write("conf", strings.Join([]string{
				"<IfModule mod_dso.c>", "ModulePath " + filepath.Join(filepath.Dir(program), "../lib/proftpd"),
				"LoadModule mod_ls.c", "LoadModule mod_xfer.c", "</IfModule>",
				"ServerType standalone", "DefaultAddress 127.0.0.1", "SocketBindTight on", "Port " + port, "UseIPv6 off",
				"User " + me.Username, "Group " + group.Name, "AuthOrder mod_auth_file.c", "AuthUserFile " + users, "RequireValidShell off",
				"WtmpLog off", "TransferLog none", "SystemLog " + own + "/log", "ScoreboardFile " + own + "/board", "PidFile " + own + "/pid", "",
			}, "\n"))}
		}},
}

func currentUser() *user.User {
	me, err := user.Current()
	if err != nil {
		panic(err)
	}
	return me
}

// start starts the server on a folder and connects an engine to it.
func (s realServer) start(e *engine) *place {
	e.t.Helper()
	program, err := exec.LookPath(s.program)
	if err != nil {
		e.t.Skip(err)
	}
	if s.program == "smbd" && runtime.GOOS == "darwin" {
		e.t.Skip("the smbd of macOS is another program")
	}
	root := e.t.TempDir()
	mark := "mark-" + strconv.FormatUint(rand.Uint64(), 36)
	put(e.t, root, map[string]string{mark: ""})
	for range 5 {
		own, port := e.t.TempDir(), strconv.Itoa(20000+rand.IntN(10000)) // none of them can choose a free one itself
		command := exec.Command(program, s.command(root, own, port, func(name, content string) string {
			name = filepath.Join(own, name)
			if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
				e.t.Fatal(err)
			}
			return name
		})...)
		input, err := command.StdinPipe() // Samba ends when this does
		if err == nil {
			err = command.Start()
		}
		if err != nil {
			e.t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = command.Wait(); close(ended) }()
		e.t.Cleanup(func() {
			_ = input.Close()
			_ = command.Process.Kill()
			<-ended
		})
		for hasEnded := false; !hasEnded; {
			if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
				_ = c.Close()
				break
			}
			select {
			case <-ended: // perhaps somebody else has the port
				hasEnded = true
			case <-time.After(20 * time.Millisecond):
			}
		}
		options := map[string]string{"host": "127.0.0.1", "port": port, "user": "nobody-here", "pass": "real-pass-1"}
		for name, value := range s.options {
			options[name] = value
		}
		p := &place{engine: e, root: root, connection: e.add(s.typ, s.path, options), remote: true, untidy: true}
		// Another program can have the port, and then this is not the folder of the test.
		listing, err := p.list(p.connection, "")
		if err == nil && len(listing.Entries) == 1 && listing.Entries[0].Name == mark {
			if err := os.Remove(p.disk(mark)); err != nil {
				e.t.Fatal(err)
			}
			return p
		}
		if err := e.do(http.MethodDelete, "/v1/connections/"+p.connection, nil, nil); err != nil {
			e.t.Fatal(err)
		}
	}
	e.t.Fatalf("%s has not started", s.program)
	return nil
}

// atEveryRealServer runs a test with each server that is installed, and an engine for each.
func atEveryRealServer(t *testing.T, test func(t *testing.T, p *place, s realServer)) {
	t.Parallel()
	for name, s := range realServers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, s.start(start(t)), s)
		})
	}
}

// thingInTrash returns what is on the disk at the place of the only entry with an old path.
func (p *place) thingInTrash(old string) (entry wire.TrashEntry, info os.FileInfo) {
	p.t.Helper()
	for _, e := range p.trash() {
		if e.Path == old {
			if info != nil {
				p.t.Errorf("two entries of the trash are about %q", old)
			}
			var err error
			entry = e
			if info, err = os.Lstat(p.disk(e.Place)); err != nil {
				p.t.Errorf("%q is in the list, and not at its place: %v", old, err)
			}
		}
	}
	return entry, info
}

// A link is in the place of a file that is to be replaced. If the server shows it as one, it stays. Otherwise it goes to
// the trash itself, and stays in the list also if the server does not show it there. What it leads to is never touched.
func TestLinksAreNotReplacedOnRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, s realServer) {
		source := onThisComputer(p.engine, t.TempDir())
		put(t, p.root, map[string]string{
			"docs/plain.txt": "old", "docs/real.txt": "precious", "docs/sub/x": "also precious",
			"docs/near.txt": "-> real.txt", "docs/whole.txt": "-> " + p.disk("docs/real.txt"), "docs/folder": "-> sub",
		})
		var sources []wire.Location
		for _, name := range []string{"plain.txt", "near.txt", "whole.txt", "folder"} {
			put(t, source.root, map[string]string{name: "the new " + name})
			sources = append(sources, source.at(name))
		}
		before := inventory(t, p.root)
		tr := p.finished(p.copy(wire.Replace, p.at("docs"), sources...))
		links := []string{"docs/near.txt", "docs/whole.txt"}
		replaced := int64(1)
		if !s.showsLinks {
			replaced += int64(len(links))
		}
		if tr.Files.Replaced != replaced || tr.Files.Done != replaced || tr.Files.Skipped != int64(len(sources))-replaced || tr.Files.Failed != 0 {
			t.Errorf("%s", summary(tr))
		}
		after := inventory(t, p.root)
		for _, name := range []string{"docs/real.txt", "docs/sub/x", "docs/folder"} {
			if after[name] != before[name] {
				t.Errorf("%s was %s, and is %s", name, before[name], after[name])
			}
		}
		if _, info := p.thingInTrash("docs/plain.txt"); info == nil || !info.Mode().IsRegular() {
			t.Errorf("the old version is not in the trash: %v", info)
		}
		for _, name := range links {
			entry, info := p.thingInTrash(name)
			if s.showsLinks {
				if after[name] != before[name] || info != nil {
					t.Errorf("%s was %s, and is %s", name, before[name], after[name])
				}
				continue
			}
			if text, err := os.ReadFile(p.disk(name)); err != nil || string(text) != "the new "+path.Base(name) {
				t.Errorf("%s is %q, %v", name, text, err)
			}
			if info == nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("%s: in the trash is %v, and not the link", name, info)
			} else if after[entry.Place] != before[name] {
				t.Errorf("%s was %s, and is %s in the trash", name, before[name], after[entry.Place])
			}
		}
	})
}

// What is deleted is the link, and not what it leads to.
func TestLinksAreDeletedAsLinksOnRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) {
		put(t, p.root, map[string]string{
			"docs/real.txt": "precious", "docs/sub/x": "also precious", "docs/near.txt": "-> real.txt", "docs/folder": "-> sub",
		})
		before := inventory(t, p.root)
		p.finished(p.remove(p.sources("docs/near.txt", "docs/folder")...))
		after := inventory(t, p.root)
		for _, name := range []string{"docs/real.txt", "docs/sub/x"} {
			if after[name] != before[name] {
				t.Errorf("%s was %s, and is %s", name, before[name], after[name])
			}
		}
		for _, name := range []string{"docs/near.txt", "docs/folder"} {
			if _, err := os.Lstat(p.disk(name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s is still there: %v", name, err)
			}
			if entry, _ := p.thingInTrash(name); after[entry.Place] != before[name] {
				t.Errorf("%s was %s, and is %s in the trash", name, before[name], after[entry.Place])
			}
		}
	})
}
