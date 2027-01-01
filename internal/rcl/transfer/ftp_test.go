package transfer

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// ftpConfig says how a server treats names.
type ftpConfig struct {
	// faults decides what becomes of each command.
	faults *faults

	hidesDots   bool // keeps quiet about names that start with a dot, unless it is asked for all
	ignoresCase bool // as with a disk that was formatted for Windows
	noRename    bool
	// onRename runs instead of a rename, and calls do to have it done. It returns the answer of the
	// server; without one, the connection ends.
	onRename func(do func() error) string
	// drops is asked before the server makes a folder or lists one, with the command and the name. If it
	// returns true, the connection ends.
	drops func(command, name string) bool
	// keeps makes the server refuse to delete a file.
	keeps bool
	// facts makes it a server with lists for programs, "proftpd" or "pure-ftpd". They have numbers for
	// folders. The first one leaves out links that lead nowhere, and says that it has made a folder also if something
	// has the name, as version 1.3.9 does. The second one tells where links lead to, and for it, the folder above a
	// link is the one with the link.
	facts string
	// isUnknown: it does not say which program it is, and gives no numbers either.
	isUnknown bool
	// followsLinks: its lists show what a link leads to, or nothing if that is nowhere, and the current folder
	// has the path by which somebody has come, also through a link.
	followsLinks bool
	// takesAll: RMD deletes a folder with everything in it, also one that a link leads to.
	takesAll bool
	// newMode is that of the folders that it makes, if it is not 0700. noChmod: nobody can change it.
	newMode os.FileMode
	noChmod bool
	// owner says whose a folder is in the lists for people. Without it, everything belongs to one account.
	owner func(path string) int
	// keepsLinks: DELE refuses to delete a link, as some servers that look at what it leads to. sameWords: then
	// RMD says that the link is a folder that is not empty. vague: every refusal has the same words.
	keepsLinks, sameWords, vague bool
	// atMost is how many names are in a list, if it is not 0.
	atMost int
	// before can answer a command in place of the server, or wait. after is asked once the server has done
	// what a command says. If it returns true, the connection ends without the answer. Until then the server does the
	// rest of what it has got, so that no test meets it at that by chance.
	before func(command, argument string) (answer string)
	after  func(command, argument string) bool
	// rest changes that: the connection ends at once, and then rest is called, which can wait. It returns what the server
	// calls when it has done the rest. If that is nil, it does nothing more.
	rest func() (done func())
	// within is called once the server has said that a list or a file comes, and can wait.
	within func(command, argument string)
	// keepsWhole: it deletes a file whose upload has broken off.
	keepsWhole bool
	// tls: everything is encrypted from the beginning.
	tls *tls.Config
	// hasSizes: it says the size and the time of one file, as vsftpd does.
	hasSizes bool
	// hasMinutes: LIST has them, as for all files that are younger than half a year, and not only the day. The time is that of the
	// server, zone before UTC.
	hasMinutes bool
	zone       time.Duration
	// second is what it says after its answer to whoever does not want the rest of a file, and isBroken that there was somebody like that. If all of it has
	// found room on the way, there is nobody.
	second   string
	isBroken *atomic.Bool
}

// ftpServer serves a folder the way vsftpd does: it has no commands that describe one file,
// and replaces a file when another gets its name.
func ftpServer(t testing.TB, config ftpConfig) *target {
	t.Helper()
	root := t.TempDir()
	control, err := net.Listen("tcp", "127.0.0.1:0") // httptest would take ::1 without a word if no port is free
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testssh.CloseForGood(control) })
	go func() {
		for {
			c, err := control.Accept()
			if err != nil {
				return
			}
			if config.tls != nil {
				c = tls.Server(c, config.tls)
			}
			go serveFTP(c, root, config)
		}
	}()
	host, port, _ := net.SplitHostPort(control.Addr().String())
	return onDisk(t, connect(t, "ftp", "", map[string]string{
		"host": host, "port": port, "user": "u", "pass": obscure.MustObscure("ftp-pass-1"), "tls": strconv.FormatBool(config.tls != nil),
	}), root)
}

func serveFTP(c net.Conn, root string, config ftpConfig) {
	defer func() { _ = c.Close() }()
	data, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(c, "421 %v\r\n", err)
		return
	}
	defer func() { _ = data.Close() }()
	folder, from := "/", ""
	command, argument := "", ""
	isLost, isOver, done := false, false, func() {}
	defer func() { done() }()
	begin := int64(0) // where RETR begins
	say := func(format string, args ...any) {
		isEnd := config.after != nil && config.after(command, argument)
		switch {
		case isLost:
		case isEnd && config.rest == nil:
			isLost = true
			_ = c.SetReadDeadline(time.Now()) // what has been read stays
		case isEnd:
			isLost = true
			_ = c.Close()
			if done = config.rest(); done == nil {
				isOver, done = true, func() {}
			}
		default:
			fmt.Fprintf(c, format+"\r\n", args...)
		}
	}
	onDisk := func(name string) string {
		if !path.IsAbs(name) {
			name = path.Join(folder, name)
		}
		at := root
		for part := range strings.SplitSeq(strings.Trim(path.Clean(name), "/"), "/") {
			if config.ignoresCase {
				entries, _ := os.ReadDir(at)
				for _, entry := range entries {
					if strings.EqualFold(entry.Name(), part) {
						part = entry.Name()
					}
				}
			}
			at = filepath.Join(at, part)
		}
		return at
	}
	result := func(err error) {
		if reason := syscall.Errno(0); errors.As(err, &reason) && config.facts != "" && !config.vague {
			say("550 %s: %s", argument, reason) // as those servers do
		} else if err != nil {
			say("550 failed")
		} else {
			say("250 done")
		}
	}
	transfer := func(fn func(net.Conn) error) {
		say("150 here it comes")
		if isLost { // the client does not know that it can begin
			return
		}
		conn, err := data.Accept()
		if err == nil {
			if config.tls != nil {
				// This one never goes on with another session, because then Go would send its tickets earlier than OpenSSL does.
				own := config.tls.Clone()
				own.SetSessionTicketKeys([][32]byte{[32]byte([]byte(text(32)))})
				encrypted := tls.Server(conn, own)
				conn, err = encrypted, encrypted.Handshake()
			}
			if config.within != nil {
				config.within(command, argument)
			}
			if err == nil {
				err = fn(conn)
			}
			err = errors.Join(err, conn.Close())
		}
		if err != nil {
			if command == "STOR" && config.keepsWhole {
				_ = os.Remove(onDisk(argument))
			}
			if config.isBroken != nil {
				config.isBroken.Store(true)
			}
			if say("451 failed"); command == "RETR" && config.second != "" {
				say("%s", config.second)
			}
		} else {
			say("226 done")
		}
	}
	// real is the path behind all links.
	realRoot, _ := filepath.EvalSymlinks(root)
	real := func(name string) string {
		at, err := filepath.EvalSymlinks(onDisk(name))
		if err != nil || config.followsLinks || config.facts == "pure-ftpd" {
			at = onDisk(name)
		}
		return "/" + strings.Trim(filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(at, realRoot), root)), "/")
	}
	// number stands for a file or a folder, whatever way leads there, and stays if it gets another name.
	var numbered []os.FileInfo
	number := func(at string) string {
		info, err := os.Stat(at)
		if err != nil || config.isUnknown {
			return ""
		}
		i := slices.IndexFunc(numbered, func(other os.FileInfo) bool { return os.SameFile(other, info) })
		if i < 0 {
			i, numbered = len(numbered), append(numbered, info)
		}
		return fmt.Sprintf("unique=%dg1;", i+1)
	}
	owner := func(at string) int {
		if config.owner == nil {
			return 0
		}
		return config.owner(strings.TrimPrefix(at, root))
	}
	// factsOf describes something in a list for programs, or "" if the server leaves it out.
	factsOf := func(at, name string) string {
		info, err := os.Lstat(at)
		if err != nil {
			return ""
		}
		kind, modified := "file", info.ModTime() // that of a link itself, whatever else is about what it leads to
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Stat(at)
			to, _ := os.Readlink(at)
			switch {
			case config.followsLinks && err == nil && config.facts == "pure-ftpd":
				info = target
			case config.followsLinks && err == nil:
				if target.IsDir() {
					kind = "dir"
				}
			case config.facts == "pure-ftpd":
				if kind = "OS.unix=slink:" + to; strings.ContainsAny(to, ";\r\n") {
					kind = "OS.unix=symlink"
				}
			case err != nil:
				return ""
			default:
				kind = "OS.unix=symlink"
			}
		}
		if info.IsDir() {
			kind = "dir"
		}
		return fmt.Sprintf("type=%s;size=%d;modify=%s;%s %s", kind, info.Size(), modified.UTC().Format("20060102150405"), number(at), name)
	}
	say("220 ready")
	for lines := bufio.NewScanner(c); !isOver && lines.Scan(); {
		command, argument, _ = strings.Cut(lines.Text(), " ")
		if (command == "MKD" || command == "LIST") && config.drops != nil && config.drops(command, argument) {
			return
		}
		if config.before != nil {
			if answer := config.before(command, argument); answer != "" {
				say("%s", answer)
				continue
			}
		}
		if config.hasSizes && command == "FEAT" {
			say("211-Features:\r\n MDTM\r\n REST STREAM\r\n SIZE\r\n211 End")
			continue
		}
		if config.facts == "" && (command == "FEAT" || strings.HasPrefix(command, "MLS")) {
			say("502 unknown")
			continue
		}
		if config.faults != nil && !isLost {
			switch config.faults.ask(command) {
			case lost:
				return
			case mute: // it does the rest of what it has got too
				isLost = true
				_ = c.SetReadDeadline(time.Now())
			case tardy:
				isLost, done = true, config.faults.tardy.Done
				_ = c.Close()
				<-config.faults.open
			}
		}
		switch command {
		case "FEAT":
			say("211-Features:\r\n MDTM\r\n MLST type*;size*;modify*;unique*;\r\n REST STREAM\r\n SIZE\r\n211 End")
		case "STAT":
			if config.facts == "" && !config.isUnknown {
				say("211-FTP server status:\r\n     vsFTPd 3.0.5 - secure, fast, stable\r\n211 End of status")
			} else {
				say("211 all is well")
			}
		case "SITE":
			change, name, _ := strings.Cut(strings.TrimPrefix(argument, "CHMOD "), " ")
			mode, err := strconv.ParseUint(change, 8, 9)
			if config.noChmod {
				err = syscall.EPERM
			} else if err == nil {
				err = os.Chmod(onDisk(name), os.FileMode(mode))
			}
			result(err)
		case "MLST":
			at := onDisk(argument)
			info, err := os.Lstat(at)
			if target, err := os.Stat(at); err == nil && config.followsLinks && config.facts == "pure-ftpd" {
				info = target
			}
			facts := factsOf(at, real(argument))
			if facts == "" || err != nil {
				say("550 failed")
				break
			}
			// Without followsLinks, both servers say the size, the time and the mode of a link itself, and only the first one the type of
			// what it leads to.
			if target, err := os.Stat(at); err == nil && config.facts == "proftpd" {
				kind := "file"
				if target.IsDir() {
					kind = "dir"
				}
				_, others, _ := strings.Cut(facts, ";")
				facts = "type=" + kind + ";" + others
			}
			say("250-Here it is:\r\n UNIX.mode=%04o;%s\r\n250 End", info.Mode().Perm(), facts)
		case "USER":
			say("331 password")
		case "PASS":
			say("230 logged in")
		case "TYPE", "OPTS", "NOOP", "PBSZ", "PROT":
			say("200 ok")
		case "PWD":
			say(`257 "%s"`, strings.ReplaceAll(folder, `"`, `""`))
		case "CWD":
			_, err := os.Stat(onDisk(argument) + "/.") // only a folder that one may enter has that
			if err == nil {
				folder = real(argument)
			}
			result(err)
		case "MKD":
			err := os.Mkdir(onDisk(argument), 0o700)
			if err == nil && config.newMode != 0 {
				err = os.Chmod(onDisk(argument), config.newMode)
			}
			if err != nil && (config.facts != "proftpd" || !errors.Is(err, os.ErrExist)) {
				say("550 failed")
			} else {
				say("257 %q", argument)
			}
		case "DELE", "RMD":
			at := onDisk(argument)
			info, err := os.Lstat(at)
			switch {
			case err != nil:
			case command == "DELE" && config.keeps:
				err = syscall.EPERM
			case command == "RMD" && config.takesAll:
				for _, entry := range namesIn(at) {
					err = errors.Join(err, os.RemoveAll(filepath.Join(at, entry.Name())))
				}
				err = errors.Join(err, os.Remove(at))
			case command == "RMD" && !info.IsDir():
				if err = syscall.ENOTDIR; config.sameWords {
					err = syscall.ENOTEMPTY
				}
			case command == "RMD" && at == onDisk(folder) && len(namesIn(at)) == 0: // some keep the current folder
				err = syscall.EBUSY
			case command == "DELE" && info.IsDir(), command == "DELE" && config.keepsLinks && info.Mode()&os.ModeSymlink != 0:
				err = syscall.EISDIR
			default:
				err = os.Remove(at)
			}
			result(err)
		case "RNFR":
			// vsftpd says about a link that leads nowhere that there is nothing.
			from = onDisk(argument)
			_, err := os.Lstat(from)
			if config.facts == "" && err == nil {
				_, err = os.Stat(from)
			}
			if err != nil {
				from = ""
				say("550 failed")
				break
			}
			say("350 and to?")
		case "RNTO":
			if config.noRename || from == "" {
				say("550 failed")
				break
			}
			do := func() error { return os.Rename(from, onDisk(argument)) }
			if config.onRename == nil {
				result(do())
				break
			}
			answer := config.onRename(do)
			if answer == "" {
				return
			}
			say("%s", answer)
		case "EPSV":
			// A connection from a command that was refused may still wait at the old port.
			_ = data.Close()
			next, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				say("421 %v", err)
				return
			}
			data = next
			say("229 (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "LIST", "MLSD":
			argument, all := strings.CutPrefix(argument+" ", "-a ")
			argument = strings.TrimSuffix(argument, " ")
			at := onDisk(argument)
			entries, err := os.ReadDir(at)
			if err != nil && (command == "MLSD" || !errors.Is(err, os.ErrPermission)) { // LIST says nothing about that
				say("550 failed")
				break
			}
			if config.atMost > 0 {
				entries = entries[:min(len(entries), config.atMost)]
			}
			transfer(func(conn net.Conn) error {
				if command == "MLSD" {
					if there, err := filepath.EvalSymlinks(at); err == nil && !config.isUnknown {
						above, kind := filepath.Dir(there), "pdir"
						if config.facts == "pure-ftpd" {
							above = filepath.Dir(at)
							if info, err := os.Lstat(above); err == nil && info.Mode()&os.ModeSymlink != 0 && !config.followsLinks {
								kind = "OS.unix=slink:"
							}
						}
						fmt.Fprintf(conn, "type=cdir;%sUNIX.mode=%04o; .\r\n", number(there), permissionsOf(there))
						fmt.Fprintf(conn, "type=%s;%sUNIX.mode=%04o; ..\r\n", kind, number(above), permissionsOf(above))
					}
					for _, entry := range entries {
						if line := factsOf(filepath.Join(at, entry.Name()), entry.Name()); line != "" {
							fmt.Fprintf(conn, "%s\r\n", line)
						}
					}
					return nil
				}
				if all && err == nil {
					for name, folder := range map[string]string{".": at, "..": filepath.Dir(at)} {
						fmt.Fprintf(conn, "d%s    1 %-8d 0        0 Jan 02  2006 %s\r\n", permissionsOf(folder).String()[1:], owner(folder), name)
					}
				}
				for _, entry := range entries {
					info, err := entry.Info()
					if err != nil || config.hidesDots && !all && strings.HasPrefix(info.Name(), ".") {
						continue
					}
					kind, name := "-", info.Name()
					if info.Mode()&os.ModeSymlink != 0 {
						if to, _ := os.Readlink(filepath.Join(at, name)); !config.followsLinks {
							kind, name = "l", name+" -> "+to
						} else if info, err = os.Stat(filepath.Join(at, name)); err != nil {
							continue
						}
					}
					if info.IsDir() {
						kind = "d"
					}
					format := "Jan 02  2006"
					if config.hasMinutes {
						format = "Jan 02 15:04"
					}
					fmt.Fprintf(conn, "%srw-r--r--    1 0        0        %d %s %s\r\n", kind, info.Size(), info.ModTime().UTC().Add(config.zone).Format(format), name)
				}
				return nil
			})
		case "STOR":
			transfer(func(conn net.Conn) error {
				f, err := os.Create(onDisk(argument))
				if err != nil {
					return err
				}
				if config.tls != nil {
					untilWritten(conn) // Most of it still waits on the side of the client then.
				}
				_, err = io.Copy(f, conn)
				return errors.Join(err, f.Close())
			})
		case "RETR":
			f, err := os.Open(onDisk(argument))
			if err != nil {
				say("550 failed")
				break
			}
			_, err = f.Seek(begin, io.SeekStart)
			begin = 0
			transfer(func(conn net.Conn) error {
				if err == nil {
					_, err = io.Copy(conn, f)
				}
				return errors.Join(err, f.Close())
			})
		case "SIZE", "MDTM":
			info, err := os.Stat(onDisk(argument))
			switch {
			case config.facts == "" && !config.hasSizes:
				say("502 unknown")
			case err != nil || !info.Mode().IsRegular():
				say("550 failed")
			case command == "SIZE":
				say("213 %d", info.Size())
			default:
				say("213 %s", info.ModTime().UTC().Format("20060102150405"))
			}
		case "REST":
			begin, err = strconv.ParseInt(argument, 10, 64)
			if err != nil {
				say("501 failed")
				break
			}
			say("350 from there")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 unknown")
		}
	}
}

// untilWritten waits until the other end of a connection, which is in this process, has written everything and closed its half. The
// system tells that at once, although not all of it has arrived. If the file is larger than what the system takes, the other end
// waits for the server, and nothing closes.
func untilWritten(conn net.Conn) {
	from, to := conn.RemoteAddr().(*net.TCPAddr), conn.LocalAddr().(*net.TCPAddr)
	// The address in the table is four bytes in the order of the processor, and 01 is a connection that is open in both directions.
	open := regexp.MustCompile(fmt.Sprintf(`(?m)^ *\d+: [0-9A-F]+:%04X [0-9A-F]+:%04X 01 `, from.Port, to.Port))
	for range 500 {
		table, err := os.ReadFile("/proc/net/tcp")
		if err != nil { // no Linux
			time.Sleep(time.Second)
			return
		}
		if !open.Match(table) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func namesIn(folder string) []os.DirEntry {
	entries, _ := os.ReadDir(folder)
	return entries
}

// permissionsOf returns the permissions of a folder.
func permissionsOf(folder string) os.FileMode {
	info, err := os.Stat(folder)
	if err != nil {
		return 0
	}
	return info.Mode().Perm()
}

func TestFTP(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	content := text(3 << 20)
	source.write("a.txt", content)
	to := ftpServer(t, ftpConfig{hidesDots: true})
	if err := files.MakeFolder(t.Context(), to.at("one/two")); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"", "one/two/"} {
		u := newUpload(t, files, source.at("a.txt"), to.at(folder+"a.txt"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verified != "readback" || r.Committed {
			t.Errorf("receipt %+v", r)
		}
		to.wantNone(t, folder+"a.txt")
		for range 2 {
			if err := files.Commit(t.Context(), u, r); err != nil {
				t.Fatal(err)
			}
		}
		to.wantFile(t, folder+"a.txt", content)
		_, err = files.Upload(t.Context(), u, ignore)
		wantExists(t, err)
		for range 2 {
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
		}
		to.wantFile(t, folder+"a.txt", content)
	}
	copyTo(t, files, to.at("a.txt"), source.at("back.txt"))
	source.wantFile(t, "back.txt", content)
}

// A list meets a connection that ends then. The user does not hear of it, also if another connection such as crypt is between the
// server and them.
func TestListAfterTheEndOfAConnection(t *testing.T) {
	t.Parallel()
	var ends atomic.Bool
	server := ftpServer(t, ftpConfig{drops: func(command, _ string) bool { return command == "LIST" && ends.CompareAndSwap(true, false) }})
	server.write("a", "A")
	for kind, id := range map[string]string{
		"ftp": server.id,
		"crypt": connect(t, "crypt", "", map[string]string{
			"remote": server.id + ":", "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none",
		}),
		"combine": connect(t, "combine", "", map[string]string{"upstreams": "all=" + server.id + ":"}),
	} {
		folder := ""
		if kind == "combine" {
			folder = "all"
		}
		for _, end := range []bool{false, true} {
			ends.Store(end)
			if listing, err := runtime.List(t.Context(), id, folder); err != nil || len(listing.Entries) != 1 {
				t.Errorf("%s, %v: %+v, %v", kind, end, listing, err)
			}
			if ends.Load() {
				t.Errorf("%s: no list has met the end", kind)
			}
		}
	}
}

// Nobody can ask such a server whether a name with a dot is taken, and it replaces what has
// the name.
func TestHiddenNames(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	source.write(".htaccess", "new")
	silent, open := ftpServer(t, ftpConfig{hidesDots: true}), ftpServer(t, ftpConfig{})
	for _, to := range []*target{silent, open} {
		to.write(".htaccess", "old")
		u := newUpload(t, files, source.at(".htaccess"), to.at(".htaccess"))
		_, err := files.Upload(t.Context(), u, ignore)
		if to == open {
			wantExists(t, err)
		} else if wantCode(t, err, wire.CodeRemoteError); !strings.Contains(err.Error(), rcl.WhyHidden) {
			t.Errorf("the user cannot know why: %v", err)
		}
		to.wantFile(t, ".htaccess", "old")
		// The server has the whole copy, under a name that it does not show.
		for range 2 {
			if err := files.Discard(t.Context(), u); err != nil {
				t.Error(err)
			}
			if entries, err := os.ReadDir(to.root); err != nil || len(entries) != 1 {
				t.Errorf("%v, %v", entries, err)
			}
		}
	}
	// If it cannot be deleted, somebody has to know.
	strict := ftpServer(t, ftpConfig{hidesDots: true, noRename: true})
	u := newUpload(t, files, source.at(".htaccess"), strict.at(".htaccess"))
	if _, err := files.Upload(t.Context(), u, ignore); err == nil {
		t.Error("the server does not show the copy")
	}
	wantCode(t, files.Discard(t.Context(), u), wire.CodeRemoteError)
	copyTo(t, files, source.at(".htaccess"), open.at("one.htaccess"))
	copyTo(t, files, source.at(".htaccess"), open.at(".other"))
	open.wantFile(t, ".other", "new")
}

// The same for a thing that gets such a name. A server that shows names with a dot is one that can be
// asked.
func TestMoveToHiddenNames(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	silent, open := ftpServer(t, ftpConfig{hidesDots: true}), ftpServer(t, ftpConfig{})
	hidden, err := connections.Connection(silent.id)
	if err != nil {
		t.Fatal(err)
	}
	options := maps.Clone(hidden.Options)
	options["force_list_hidden"] = "true"
	all := &target{id: connect(t, "ftp", "", options)}
	for _, to := range []*target{silent, open} {
		to.write("site/.htaccess", "the only rules")
		to.write("site/new", "new")
		to.write("site/folder/x", "X")
		to.write("up/.htaccess", "other rules")
		to.write("plain/a", "A")
	}
	before := tree(t, silent.root)
	for _, m := range []queue.Move{
		newMove(silent, "site/new", "site/.htaccess", wire.File), newMove(silent, "up/.htaccess", "site/.htaccess", wire.File),
		newMove(silent, "site/folder", "site/.git", wire.Folder), newMove(silent, "site/new", "plain/.new", wire.File),
	} {
		err := files.Move(t.Context(), m)
		wantRefused(t, err, wire.CodeRemoteError)
		if !strings.Contains(err.Error(), rcl.WhyHidden) {
			t.Errorf("the user cannot know why: %v", err)
		}
	}
	for _, to := range []*target{open, all} {
		for _, from := range []string{"site/new", "up/.htaccess"} {
			if err := files.Move(t.Context(), newMove(to, from, "site/.htaccess", wire.File)); err != queue.ErrExists {
				t.Errorf("%s: got error %v, want ErrExists", from, err)
			}
		}
	}
	wantTree(t, silent.root, before)
	wantTree(t, open.root, before)
	// The option says that the server shows them, and so do a name with a dot in the folder and the
	// thing itself.
	for _, m := range []queue.Move{
		newMove(all, "site/new", "plain/.new", wire.File), newMove(open, "site/new", "site/.new", wire.File),
		newMove(open, "up/.htaccess", "plain/.htaccess", wire.File),
	} {
		if err := files.Move(t.Context(), m); err != nil {
			t.Errorf("%s to %s: %v", m.From, m.To, err)
		}
	}
}

// Such a server does not show a folder that is empty and whose name starts with a dot. Nothing can
// be copied into it, and the user has to learn why and what helps.
func TestHiddenFolder(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	source.write("a", "new")
	to := ftpServer(t, ftpConfig{hidesDots: true})
	if err := files.MakeFolder(t.Context(), to.at("proj/.config")); err != nil {
		t.Fatal(err)
	}
	u := newUpload(t, files, source.at("a"), to.at("proj/.config/a"))
	_, err := files.Upload(t.Context(), u, ignore)
	wantCode(t, err, wire.CodeRemoteError)
	if text := err.Error(); !strings.Contains(text, `"proj/.config"`) || !strings.Contains(text, rcl.WhyHidden) {
		t.Errorf("the user cannot know why: %v", err)
	}
	// Nothing was uploaded, so there must be no warning that something may still be there.
	if err := files.Discard(t.Context(), u); err != nil {
		t.Errorf("Discard: %v", err)
	}
	if len(files.items) != 0 {
		t.Errorf("%d uploads are remembered", len(files.items))
	}
	// After a restart of the engine nobody knows that any more.
	wantCode(t, New(runtime).Discard(t.Context(), u), wire.CodeRemoteError)

	// What the text says does help.
	hidden, err := connections.Connection(to.id)
	if err != nil {
		t.Fatal(err)
	}
	options := maps.Clone(hidden.Options)
	options["force_list_hidden"] = "true"
	all := onDisk(t, connect(t, "ftp", "", options), to.root)
	for _, path := range []string{"proj/.config/a", "proj/.config/.env"} {
		copyTo(t, files, source.at("a"), all.at(path))
		all.wantFile(t, path, "new")
	}
	all.write("proj/.htaccess", "old")
	_, err = files.Upload(t.Context(), newUpload(t, files, source.at("a"), all.at("proj/.htaccess")), ignore)
	wantExists(t, err)
	all.wantFile(t, "proj/.htaccess", "old")
	if entries, err := os.ReadDir(filepath.Join(to.root, "proj", ".config")); err != nil || len(entries) != 2 {
		t.Errorf("%v, %v", entries, err)
	}
}

// rclone looks for exactly the same name in the list of such a server, but its disk replaces a
// file whose name differs only in case.
func TestFTPIgnoresCase(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	source := localDisk(t)
	source.write("a", "new")
	to := ftpServer(t, ftpConfig{ignoresCase: true})
	to.write("Report.txt", "old")
	to.write("Docs/file", "old")
	to.write("Übung", "old")
	for _, name := range []string{"report.txt", "Report.txt", "docs", "docs/FILE", "U\u0308bung"} {
		_, err := files.Upload(t.Context(), newUpload(t, files, source.at("a"), to.at(name)), ignore)
		if err != queue.ErrExists {
			t.Errorf("%s: %v", name, err)
		}
	}
	u := newUpload(t, files, source.at("a"), to.at("late.txt"))
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatal(err)
	}
	to.write("LATE.txt", "old")
	wantExists(t, files.Commit(t.Context(), u, r))
	u.Target.Path = "late (2).txt"
	if err := files.Commit(t.Context(), u, r); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Report.txt", "Docs/file", "Übung", "LATE.txt"} {
		to.wantFile(t, name, "old")
	}
	to.wantFile(t, "late (2).txt", "new")
	// So the queue gives two files that differ only in case different names.
	if names, err := files.Names(t.Context(), to.at("")); err != nil || !names.IgnoreCase {
		t.Errorf("%+v, %v", names, err)
	}
}

// The lists of these servers say what is a link, and rclone does not pass it on.
func TestKindOnFTP(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	everyFTP(t, func(t *testing.T, to *target, _ string) {
		for _, folder := range []string{"", "docs/"} {
			to.write(folder+"file", "x")
			to.write(folder+"with ; a = sign -> x", "x")
			to.write(folder+"program", "x")
			if err := os.Chmod(filepath.Join(to.root, folder, "program"), 0o755); err != nil {
				t.Fatal(err)
			}
			to.write(folder+"folder/x", "x")
			link(t, to.root, folder+"to a file", "file")
			link(t, to.root, folder+"to a folder", "folder")
			link(t, to.root, folder+"to nothing", "nowhere")
			for name, want := range map[string][]wire.EntryKind{
				"file": {wire.File}, "with ; a = sign -> x": {wire.File}, "program": {wire.File}, "folder": {wire.Folder}, "to a file": {wire.Link},
				"to a folder": {wire.Link, wire.Folder}, "to nothing": {wire.Link, ""}, "none": {""}, "none/x": {""},
			} {
				var kind wire.EntryKind
				if err := runtime.Use(t.Context(), []string{to.id}, func(ctx context.Context, b []*rcl.Backend) (err error) {
					kind, err = b[0].KindOnFTP(ctx, folder+name)
					return err
				}); err != nil || !slices.Contains(want, kind) {
					t.Errorf("%s is %q, %v, want one of %q", folder+name, kind, err, want)
				}
			}
		}
	})
}
