//go:build unix

package acceptance

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests search below folders and add up their sizes with the commands of README.md. See docs/design/browser.md, section 3.

// wantInAnyOrder compares what a command has printed, in any order, because several folders are read at the same time.
func wantInAnyOrder(t *testing.T, what, out string, want ...string) {
	t.Helper()
	var got []string
	if out != "" {
		got = strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

func TestFindAndSize(t *testing.T) {
	t.Parallel()
	e := start(t)
	folder := t.TempDir()
	writeFiles(t, folder, map[string]string{
		"docs/Report.pdf": "a report", "docs/2025/report old.PDF": "an old report", "docs/2025/notes.txt": "notes", "docs/.config/report": "hidden",
		"photos/İSTANBUL gezisi/ışık.jpg": strings.Repeat("x", 3000), "photos/new\u202eline.jpg": "y", "private/secret": "no", "bin/rubbish": "gone", "readme": "me",
	})
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, err := range []error{
		plain.Chtimes(filepath.Join(folder, "docs/2025/notes.txt"), old, old),
		plain.Chtimes(filepath.Join(folder, "readme"), old, old),
		plain.Symlink("..", filepath.Join(folder, "docs/2025/up")),     // the server shows a folder, and its lists have no end
		plain.Symlink("../..", filepath.Join(folder, "docs/2025/top")), // and two of them have very many
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	id := e.addTrusted(testssh.Start(t, testssh.Config{Dir: folder}))
	if _, errOut, code := e.run("", "rm", id+":bin/rubbish"); code != 0 {
		t.Fatalf("rm: %d %s", code, errOut)
	}
	run := func(want int, args ...string) (out, errOut string) {
		t.Helper()
		out, errOut, code := e.run("", args...)
		if code != want {
			t.Errorf("%q: code %d, want %d; %s%s", args, code, want, out, errOut)
		}
		return out, errOut
	}

	out, _ := run(0, "find", id+":", "report")
	wantInAnyOrder(t, "a part of a name", out, id+":docs/Report.pdf", id+":docs/2025/report old.PDF", id+":docs/.config/report")
	out, _ = run(0, "find", id+":docs/", "*.pdf")
	wantInAnyOrder(t, "a pattern", out, id+":docs/Report.pdf", id+":docs/2025/report old.PDF")
	out, _ = run(0, "find", id+":photos", "istanbul", "--folders")
	wantInAnyOrder(t, "a folder", out, id+":photos/İSTANBUL gezisi")
	out, _ = run(0, "find", id+":photos", "--files", "--larger", "2K")
	wantInAnyOrder(t, "a large file", out, id+":photos/İSTANBUL gezisi/ışık.jpg")
	out, _ = run(0, "find", id+":photos", "line", "--long")
	wantTexts(t, "a name that turns the text around", out, "             1  20", id+`:photos/new\u202eline.jpg`+"\n")
	out, _ = run(0, "find", id+":", "--files", "--newer", "2025-01-01", "*.*")
	wantInAnyOrder(t, "the new files", out, id+":docs/Report.pdf", id+":docs/2025/report old.PDF", id+":photos/İSTANBUL gezisi/ışık.jpg", id+`:photos/new\u202eline.jpg`)
	out, _ = run(0, "find", id+":bin")
	wantInAnyOrder(t, "a folder with a trash in it", out)
	out, _ = run(0, "find", id+":", "nothing like that")
	wantInAnyOrder(t, "nothing", out)
	if out, _ = run(0, "size", id+":docs/2025/notes.txt"); out != "5 B in 1 file and 0 folders\n" {
		t.Errorf("the size of a file is %s", out)
	}
	if out, _ = run(0, "size", id+":photos", id+":docs/.config"); out != "2.9 KiB in 3 files and 1 folder\n" {
		t.Errorf("the size of two folders is %s", out)
	}
	for _, command := range []string{"find", "size"} {
		if _, errOut := run(1, command, id+":gone"); !strings.Contains(errOut, "Not read: "+id+":gone: ") || !strings.Contains(errOut, `"gone" does not exist`) {
			t.Errorf("%s in a folder that is not there: %s", command, errOut)
		}
	}

	// A link on this computer that somebody names leads to its folder. One to a file is no folder, and nothing to add up either.
	links := t.TempDir()
	if err := errors.Join(plain.Symlink(filepath.Join(folder, "photos"), filepath.Join(links, "photos")), plain.Symlink(filepath.Join(folder, "readme"), filepath.Join(links, "readme"))); err != nil {
		t.Fatal(err)
	}
	if out, _ = run(0, "size", filepath.Join(links, "photos")); out != "2.9 KiB in 2 files and 1 folder\n" {
		t.Errorf("the size of a folder behind a link is %s", out)
	}
	for command, want := range map[string]string{"find": "this is a link to a file\n", "size": "this is a link to a file; name that file\n"} {
		if _, errOut := run(1, command, filepath.Join(links, "readme")); !strings.Contains(errOut, "Not read: "+filepath.Join(links, "readme")+": "+want) {
			t.Errorf("%s of a link to a file: %s", command, errOut)
		}
	}
	// What the walk through a folder leaves out counts if it is named too, and nothing else does.
	if err := errors.Join(plain.Symlink(filepath.Join(folder, "photos"), filepath.Join(folder, "bin/link")), plain.Mkfifo(filepath.Join(folder, "bin/pipe"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if out, _ = run(0, "size", folder+"/bin/link", folder+"/bin"); out != "2.9 KiB in 2 files and 1 folder\n" {
		t.Errorf("the size of a folder and of a link in it is %s", out)
	}
	for name, why := range map[string]string{"gone": "does not exist", "pipe": "this is neither a file nor a folder"} {
		if out, errOut := run(1, "size", folder+"/docs", folder+"/bin/"+name, folder+"/bin"); !strings.HasPrefix(out, "At least 3") || !strings.Contains(errOut, "/bin/"+name+": ") || !strings.Contains(errOut, why) {
			t.Errorf("the size of a folder and of %s in it: %s%s", name, out, errOut)
		}
	}
	if err := errors.Join(plain.Remove(filepath.Join(folder, "bin/link")), plain.Remove(filepath.Join(folder, "bin/pipe"))); err != nil {
		t.Fatal(err)
	}
	// The outer folder first, and then what is in it.
	if out, _ = run(0, "size", folder+"/photos", folder+"/photos/İSTANBUL gezisi", folder+"/photos/."); out != "2.9 KiB in 2 files and 1 folder\n" {
		t.Errorf("the size of a folder that is named three times is %s", out)
	}

	// The same folder on this computer, where nobody follows links. The folder of the engine is never searched.
	out, _ = run(0, "--json", "size", folder)
	var w wire.Walk
	if err := json.Unmarshal([]byte(out), &w); err != nil || w.State != wire.WalkDone || w.Files != 8 || w.Bytes != 8+13+5+6+3000+1+2+2 || w.Folders != 7 {
		t.Errorf("on this computer: %s, %v", out, err)
	}
	if out, _ = run(0, "find", e.dirs.Root, "sealed"); out != "" {
		t.Errorf("in the folder of the engine: %s", out)
	}
	if os.Geteuid() == 0 {
		return // who may read everything
	}
	private := filepath.Join(folder, "private")
	if err := plain.Chmod(private, 0); err != nil {
		t.Fatal(err)
	}
	defer plain.Chmod(private, 0o700)
	for _, place := range []string{id + ":", folder} {
		out, errOut := run(1, "find", place, "secret")
		if out != "" || !strings.Contains(errOut, "private: ") || !strings.Contains(errOut, "Warning: 1 folder was not read, or not wholly\n") {
			t.Errorf("%s with a private folder: %s%s", place, out, errOut)
		}
		if out, _ = run(1, "size", place); !strings.HasPrefix(out, "At least 3.0 KiB in 7 files and ") {
			t.Errorf("%s with a private folder has a size of %s", place, out)
		}
	}
}

// Every server lists in its own way. Several commands at once stay within what an FTP server allows, which has no third connection here.
func TestFindAndSizeOnRealServers(t *testing.T) {
	small, log := realServers["vsftpd"], filepath.Join(t.TempDir(), "log")
	small.command = vsftpd("max_clients=2", "xferlog_enable=YES", "vsftpd_log_file="+log)
	servers := maps.Clone(realServers)
	servers["vsftpd"] = small
	atEach(t, servers, func(t *testing.T, p *place, s realServer) {
		files := map[string]string{"docs/Report.pdf": "a report", "docs/2025/İstanbul ışık.txt": "notes", "docs/a b/c#d%20.txt": "odd", "docs/2025/up": "-> .."}
		for i := range 100 {
			files[fmt.Sprintf("many/%02d/file", i)] = "123"
		}
		put(t, p.root, files)
		code, whole := 0, ""
		if s.typ == "ftp" { // where a list never proves that it is whole
			code, whole = 1, "At least "
		}
		var all sync.WaitGroup
		for range 3 {
			all.Go(func() {
				if out, errOut, got := p.run("", "size", p.connection+":many"); got != code || out != whole+"300 B in 100 files and 100 folders\n" || strings.Contains(errOut, "not read") {
					t.Errorf("the size: code %d, %s%s", got, out, errOut)
				}
			})
		}
		all.Go(func() {
			out, errOut, got := p.run("", "find", p.connection+":", "ISTANBUL*")
			if wantInAnyOrder(t, "a file", out, p.connection+":docs/2025/İstanbul ışık.txt"); got != code {
				t.Errorf("the search: code %d, %s", got, errOut)
			}
		})
		all.Wait()
		out, _, _ := p.run("", "find", p.connection+":docs", "*.txt", "--files")
		wantInAnyOrder(t, "files with odd names", out, p.connection+":docs/2025/İstanbul ışık.txt", p.connection+":docs/a b/c#d%20.txt")
		if s.program == "vsftpd" {
			if text, err := plain.ReadFile(log); err != nil || !strings.Contains(string(text), "CONNECT") || strings.Contains(string(text), "refused") {
				t.Errorf("the server had to refuse connections, %v: %.2000s", err, text)
			}
		}
	})
}

// Somebody has copied a folder into itself, again and again and with all times. To a list that looks like a link that leads back, and what is in the copies counts
// all the same, if the server can tell the two apart. If it cannot, the folder is named.
func TestSizeOfACopyInItself(t *testing.T) {
	atEveryRealServer(t, func(t *testing.T, p *place, s realServer) {
		files, folder := map[string]string{}, "." // the first one is the connection itself, and with Samba the share
		for range 4 {
			files[filepath.Join(folder, "a")] = "1234567"
			folder = filepath.Join(folder, "backup")
		}
		files[folder+"/only here"] = "1234567"
		put(t, p.root, files)
		when := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		for ; folder != "."; folder = filepath.Dir(folder) {
			if err := plain.Chtimes(p.disk(folder), when, when); err != nil {
				t.Fatal(err)
			}
		}
		out, errOut, code := p.run("", "size", p.connection+":")
		switch {
		case s.program == "vsftpd":
			if code != 1 || !strings.HasPrefix(out, "At least ") || !strings.Contains(errOut, "/backup: it looks like a folder above it") {
				t.Errorf("where nobody can tell: code %d, %s%s", code, out, errOut)
			}
		case !strings.HasSuffix(out, "35 B in 5 files and 4 folders\n") || (code == 0) != (s.typ == "smb") || strings.Contains(errOut, "Not read"):
			t.Errorf("code %d, %s%s", code, out, errOut)
		}
	})
}

// The cable is pulled out in the middle of a search. It goes on by itself as soon as the server is back, and prints nothing twice.
func TestFindThroughAnOutage(t *testing.T) {
	t.Parallel()
	e, server := start(t), testssh.Start(t, testssh.Config{})
	c := newCable(t, server)
	options := server.Options()
	options["host"], options["port"], _ = net.SplitHostPort(c.Addr().String())
	id := e.addTrustedWith(options)
	var want []string
	for i := range 50 {
		server.Mkdir(fmt.Sprintf("/%02d", i))
		server.WriteFile(fmt.Sprintf("/%02d/file", i), "content")
		want = append(want, fmt.Sprintf("%s:%02d/file", id, i))
	}
	server.FreezeFolder("/07") // so that there is a middle
	find := e.command("find", id+":", "--files")
	out, outErr := find.StdoutPipe()
	errOut, err := find.StderrPipe()
	if err = errors.Join(outErr, err); err == nil {
		err = find.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	var got []string
	for len(got) < 49 && lines.Scan() {
		got = append(got, lines.Text())
	}
	c.setCut(true)
	if waits := bufio.NewScanner(errOut); !waits.Scan() || !strings.HasPrefix(waits.Text(), "Waiting: ") {
		t.Errorf("without a connection it says %q", waits.Text())
	}
	server.UnfreezeFolder("/07")
	c.setCut(false)
	for lines.Scan() {
		got = append(got, lines.Text())
	}
	if err := find.Wait(); err != nil {
		t.Errorf("the search ended with %v", err)
	}
	wantInAnyOrder(t, "all files", strings.Join(got, "\n")+"\n", want...)
}

// More than what the engine keeps. The program behind the pipe is slow, or ends early.
func TestFindVeryMany(t *testing.T) {
	t.Parallel()
	e, folder, want := start(t), t.TempDir(), map[string]bool{}
	for i := range 25_000 {
		if i%1000 == 0 {
			if err := plain.Mkdir(filepath.Join(folder, fmt.Sprintf("d%02d", i/1000)), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(folder, fmt.Sprintf("d%02d/f%05d", i/1000, i))
		if err := plain.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		want[path] = true
	}
	read := func(most int) (lines []string, errOut string, code int) {
		t.Helper()
		c := e.command("find", folder, "--files")
		var said strings.Builder
		c.Stderr = &said
		out, err := c.StdoutPipe()
		if err == nil {
			err = c.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		for all := bufio.NewScanner(out); len(lines) < most && all.Scan(); {
			if lines = append(lines, all.Text()); len(lines)%5000 == 0 {
				time.Sleep(100 * time.Millisecond)
			}
		}
		out.Close()
		_ = c.Wait()
		return lines, said.String(), c.ProcessState.ExitCode()
	}
	lines, errOut, code := read(len(want) + 1)
	for _, line := range lines {
		delete(want, line)
	}
	if code != 0 || len(lines) != 25_000 || len(want) != 0 {
		t.Errorf("code %d after %d lines, and %d are missing; %s", code, len(lines), len(want), errOut)
	}
	if _, errOut, code := read(3); code != 1 || errOut != "filebridge: nobody reads the list any more, so the search was stopped\n" {
		t.Errorf("with a program that ends early: code %d, %s", code, errOut)
	}
}

// storeOfFolders is an S3 server with folders in a folder, and one file in each of them. That of s3test sorts all its keys for each request.
func storeOfFolders(t *testing.T, groups, folders int) (options map[string]string, lists *atomic.Int64) {
	t.Helper()
	lists = new(atomic.Int64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || q.Get("list-type") != "2" || q.Get("delimiter") != "/" {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		lists.Add(1)
		prefix, inside := q.Get("prefix"), ""
		n := map[int]int{0: groups, 1: folders}[strings.Count(prefix, "/")]
		for i := range n {
			inside += fmt.Sprintf("<CommonPrefixes><Prefix>%s%03d/</Prefix></CommonPrefixes>", prefix, i)
		}
		if n == 0 {
			inside = "<Contents><Key>" + prefix + `file</Key><LastModified>2026-01-01T00:00:00Z</LastModified><ETag>"0"</ETag><Size>3</Size></Contents>`
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, "<ListBucketResult><Name>%s</Name><Prefix>%s</Prefix><IsTruncated>false</IsTruncated>%s</ListBucketResult>", s3test.Bucket, prefix, inside)
	}))
	t.Cleanup(server.Close)
	return map[string]string{"provider": "Minio", "endpoint": server.URL, "access_key_id": "tester", "secret_access_key": s3Secret}, lists
}

// A service can charge for 10,001 lists, so nobody gets them without a yes.
func TestFindWithManyRequests(t *testing.T) {
	t.Parallel()
	e := start(t)
	const groups, folders = 10, 999
	options, lists := storeOfFolders(t, groups, folders)
	e.secrets = append(e.secrets, s3Secret)
	id := e.add("s3", s3test.Bucket, options)
	out, errOut, code := e.run("", "find", id+":", "--files")
	// A list that a slow computer had to ask for twice counts twice.
	const most = 10_000 - 1 - groups
	if n := strings.Count(out, "\n"); code != 1 || n > most || n < most-10 || !strings.HasSuffix(errOut, "This has sent 10,000 requests, and the service may charge for them. It ends here; to go on without a question, use --yes\n") {
		t.Errorf("without a terminal: code %d with %d files, %s", code, n, errOut)
	}
	if n := lists.Swap(0); n < 10_000 || n > 10_010 { // with those of the gate, which asks whether the server is there
		t.Errorf("without an answer, the service has got %d requests", n)
	}
	out, errOut, code = e.run("", "size", id+":", "--yes")
	if code != 0 || out != "29.3 KiB in 9,990 files and 10,000 folders\n" || errOut != "" {
		t.Errorf("with --yes: code %d, %s%s", code, out, errOut)
	}
	// The files were stored on the first of January 2026.
	for day, want := range map[string]string{"2025-12-20": id + ":000/000/file\n", "2026-01-10": ""} {
		if out, errOut, code = e.run("", "find", id+":000/000", "--files", "--newer", day); code != 0 || out != want || errOut != "" {
			t.Errorf("newer than %s: code %d, %s%s", day, code, out, errOut)
		}
	}
}
