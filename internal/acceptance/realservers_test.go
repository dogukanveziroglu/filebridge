//go:build unix

package acceptance

import (
	secret "crypto/rand"
	"errors"
	"fmt"
	"io"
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
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests use the servers that people have, as far as they are installed. All of them run without the rights of root here, and
// have their files in a folder of the test.

// realPassword is the one of all these servers, and another one each time: some of them show everything that the user of the tests can see to
// whoever knows it, also to other people on this computer.
var realPassword = secret.Text()

// realServer is a way to start a server on a folder, and to connect to it.
type realServer struct {
	program string
	// command returns the arguments. own is a folder for the files of the server itself, and write puts one there and
	// returns its path.
	command command
	// needs is a file beside the program without which it cannot do this.
	needs   string
	ports   int // how many it needs besides its own, right after that
	typ     string
	path    string // the root of the connection
	options map[string]string
	// showsLinks says that a link can be seen as one, so no file replaces it.
	showsLinks bool
}

type command func(root, own, port string, write func(name, content string) string) []string

func smbServer(more, share string) command {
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
	"vsftpd":  {program: "vsftpd", typ: "ftp", options: map[string]string{"user": "anonymous"}, showsLinks: true, command: vsftpd()},
	"ProFTPD": {program: "proftpd", typ: "ftp", showsLinks: true, command: proftpd()},
}

func vsftpd(more ...string) command {
	return func(root, own, port string, write func(name, content string) string) []string {
		me := currentUser().Username
		return []string{write("conf", strings.Join(append([]string{
			"listen=YES", "listen_address=127.0.0.1", "listen_port=" + port, "background=NO", "run_as_launching_user=YES",
			// Users with a name of their own need the rights of root.
			"anonymous_enable=YES", "secure_email_list_enable=YES", "email_password_file=" + write("passwords", realPassword+"\n"),
			"anon_root=" + root, "write_enable=YES", "anon_upload_enable=YES",
			"anon_mkdir_write_enable=YES", "anon_other_write_enable=YES", "anon_world_readable_only=NO", "anon_umask=077",
			"seccomp_sandbox=NO", "secure_chroot_dir=" + own, "ftp_username=" + me, "nopriv_user=" + me, "",
		}, more...), "\n"))}
	}
}

func proftpd(more ...string) command {
	return func(root, own, port string, write func(name, content string) string) []string {
		me := currentUser()
		group, err := user.LookupGroupId(me.Gid)
		if err != nil {
			panic(err)
		}
		kept, err := bcrypt.GenerateFromPassword([]byte(realPassword), bcrypt.MinCost)
		if err != nil {
			panic(err)
		}
		users := write("users", fmt.Sprintf("nobody-here:%s:%s:%s::%s:/bin/sh\n", kept, me.Uid, me.Gid, root))
		return []string{"-n", "-q", "-c", write("conf", strings.Join(append([]string{
			"<IfModule mod_dso.c>", "ModulePath " + modulesOf("proftpd", "../lib/proftpd"),
			"LoadModule mod_ls.c", "LoadModule mod_xfer.c", "</IfModule>",
			"ServerType standalone", "DefaultAddress 127.0.0.1", "SocketBindTight on", "Port " + port, "UseIPv6 off",
			"User " + me.Username, "Group " + group.Name, "AuthOrder mod_auth_file.c", "AuthUserFile " + users, "RequireValidShell off",
			"WtmpLog off", "TransferLog none", "SystemLog " + own + "/log", "ScoreboardFile " + own + "/board", "PidFile " + own + "/pid", "",
		}, more...), "\n"))}
	}
}

// modulesOf returns the folder with the modules of a program, which is beside it.
func modulesOf(program, folder string) string {
	program, _ = exec.LookPath(program)
	return filepath.Join(filepath.Dir(program), folder)
}

// currentUser is who runs the servers. Tests that mount are root of a namespace, which these servers do not want to be. There they are nobody,
// who is the same user outside.
func currentUser() *user.User {
	me, err := user.Current()
	if err == nil && me.Uid == "0" {
		me, err = user.Lookup("nobody")
	}
	if err != nil {
		panic(err)
	}
	return me
}

// start starts the server on a folder and connects an engine to it.
func (s realServer) start(e *engine) *place {
	e.t.Helper()
	p, _ := s.startBehind(e, nil)
	return p
}

// startBehind is start for a server that the engine reaches through a cable, if there is one. That has the same port at another address.
func (s realServer) startBehind(e *engine, through *cable) (*place, *realProcess) {
	e.t.Helper()
	program, err := exec.LookPath(s.program)
	if err != nil {
		e.t.Skip(err)
	}
	if s.program == "smbd" && runtime.GOOS == "darwin" {
		e.t.Skip("the smbd of macOS is another program")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(program), s.needs)); err != nil {
		e.t.Skip(err)
	}
	root := e.t.TempDir()
	mark := "mark-" + strconv.FormatUint(rand.Uint64(), 36)
	put(e.t, root, map[string]string{mark: ""})
	for range 20 {
		port := 20000 + rand.IntN(10000) // none of them can choose a free one itself
		if !isFree(port) {
			continue
		}
		own := e.t.TempDir()
		host := "127.0.0.1"
		if through != nil {
			host = behindCable
			if err := through.lay(e.t, port, s.ports); err != nil {
				e.t.Log(err)
				continue
			}
		}
		r := &realProcess{t: e.t, program: program, port: strconv.Itoa(port)}
		r.args = s.command(root, own, r.port, func(name, content string) string {
			name = filepath.Join(own, name)
			write(e.t, name, []byte(content))
			return name
		})
		if os.Getuid() == 0 {
			me := currentUser()
			r.args = append([]string{"--user", "--map-user=" + me.Uid, "--map-group=" + me.Gid, program}, r.args...)
			r.program = "unshare"
		}
		e.t.Cleanup(r.stop)
		if !r.start() { // perhaps somebody else has the port
			continue
		}
		options := map[string]string{"user": "nobody-here", "pass": realPassword}
		if s.typ != "webdav" {
			options["host"], options["port"] = host, r.port
		}
		for name, value := range s.options {
			options[name] = strings.ReplaceAll(value, "ADDRESS", host+":"+r.port)
		}
		p := &place{engine: e, root: root, connection: e.add(s.typ, s.path, options), remote: true, untidy: true}
		// Another program can have the port, and then this is not the folder of the test.
		listing, err := p.list(p.connection, "")
		if e.accepts && wire.CodeOf(err) == wire.CodeTrustRequired {
			if err := e.trust(wantChallenge(e.t, err), wire.DecisionAccept); err != nil {
				e.t.Fatal(err)
			}
			listing, err = p.list(p.connection, "")
		}
		if err == nil && len(listing.Entries) == 1 && listing.Entries[0].Name == mark {
			if err := os.Remove(p.disk(mark)); err != nil {
				e.t.Fatal(err)
			}
			return p, r
		}
		e.t.Logf("%s: %+v, %v", s.program, listing.Entries, err)
		if err := e.do(http.MethodDelete, "/v1/connections/"+p.connection, nil, nil); err != nil {
			e.t.Fatal(err)
		}
	}
	e.t.Fatalf("%s has not started", s.program)
	return nil, nil
}

// givenPorts has every port that isFree has found.
var givenPorts sync.Map

// isFree reports whether nobody has a port, and says so only once for each. Two servers of Samba can have the same port without an error, and then each
// gets some of the connections: to a test, half of its folders are missing until the other test ends.
func isFree(port int) bool {
	if _, isGiven := givenPorts.LoadOrStore(port, true); isGiven {
		return false
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	return l.Close() == nil
}

const behindCable = "127.0.0.2"

// lay lets the cable lead to the same ports of this computer, the first one and as many more as a server needs.
func (c *cable) lay(t *testing.T, port, more int) error {
	for last := port + more; port <= last; port++ {
		l, err := net.Listen("tcp", net.JoinHostPort(behindCable, strconv.Itoa(port)))
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = l.Close() })
		c.lead(l, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	}
	return nil
}

// realProcess is the process of a real server. It can be started again at the same place.
type realProcess struct {
	t       *testing.T
	program string
	args    []string
	env     []string // instead of that of the tests
	out     io.Writer
	port    string
	command *exec.Cmd
	input   io.Closer
	ended   chan struct{}
}

// start waits until the server listens. It returns false if it has ended before.
func (r *realProcess) start() bool {
	r.t.Helper()
	r.command = exec.Command(r.program, r.args...)
	r.command.Env, r.command.Stdout, r.command.Stderr = r.env, r.out, r.out
	testssh.InheritNothing(r.command)
	testssh.EndWithTests(r.command) // Samba and vsftpd would end by themselves, and others would not
	var err error
	if r.input, err = r.command.StdinPipe(); err == nil { // Samba ends when this does
		err = r.command.Start()
	}
	if err != nil {
		r.t.Fatal(err)
	}
	command, ended := r.command, make(chan struct{})
	r.ended = ended
	go func() { _ = command.Wait(); close(ended) }()
	for {
		if c, err := net.Dial("tcp", "127.0.0.1:"+r.port); err == nil {
			_ = c.Close()
			return true
		}
		select {
		case <-r.ended:
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (r *realProcess) stop() {
	_ = r.input.Close()
	_ = r.command.Process.Kill()
	<-r.ended
}

// atEveryRealServer runs a test with each server that is installed, and an engine for each.
func atEveryRealServer(t *testing.T, test func(t *testing.T, p *place, s realServer)) {
	t.Helper()
	atEach(t, realServers, test)
}

func atEach(t *testing.T, servers map[string]realServer, test func(t *testing.T, p *place, s realServer)) {
	t.Parallel()
	for name, s := range servers {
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

// A check finds out how things are deleted without deleting one, and each server says in its own way that nothing has the
// name that it asks about.
func TestCheckOfRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) {
		var check wire.Check
		if err := p.do(http.MethodPost, "/v1/connections/"+p.connection+"/check", nil, &check); err != nil || check.Trash != wire.WayFolder {
			t.Errorf("got %+v, %v", check, err)
		}
		if left := inventory(t, p.root); len(left) != 0 {
			t.Errorf("the check has left %v", left)
		}
	})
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

// Another program has put a file of the same size at the place of something in the trash, which was deleted or replaced. Only the
// time tells the two apart, and not every server has that in its lists. The file goes only if somebody chooses it who can have
// seen it.
func TestAnotherFileInTheTrashOfRealServers(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, _ realServer) {
		source := onThisComputer(p.engine, t.TempDir())
		put(t, source.root, map[string]string{"replaced": "a new one"})
		put(t, p.root, map[string]string{"docs/deleted": "12345", "docs/replaced": "12345"})
		p.whole(p.remove(p.sources("docs/deleted")...), 1)
		if tr := p.finished(p.copy(wire.Replace, p.at("docs"), source.at("replaced"))); tr.Files.Replaced != 1 {
			t.Fatalf("%s", summary(tr))
		}
		for _, name := range []string{"docs/deleted", "docs/replaced"} {
			entry, _ := p.thingInTrash(name)
			put(t, p.root, map[string]string{entry.Place: "other"})
			later := past.Add(time.Hour)
			if err := os.Chtimes(p.disk(entry.Place), later, later); err != nil {
				t.Fatal(err)
			}
			p.notGone(p.erase(entry), 1, wire.CodeChanged)
			if text := readFile(t, p.disk(entry.Place)); text != "other" {
				t.Errorf("%s: %q is there", name, text)
			}
			entry, _ = p.thingInTrash(name)
			p.gone(p.erase(entry), entry)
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
