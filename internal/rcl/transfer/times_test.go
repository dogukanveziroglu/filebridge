package transfer

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// aTime is the time that these tests set.
var aTime = time.Date(2005, 6, 7, 8, 9, 10, 0, time.UTC)

// timeOn returns the time of a file on the disk of a server.
func (to *target) timeOn(t testing.TB, path string) time.Time {
	t.Helper()
	info, err := os.Lstat(filepath.Join(to.root, path))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

// seen is what a list says about a file.
func (to *target) seen(t testing.TB, files *Files, path string) wire.Entry {
	t.Helper()
	l, err := files.List(t.Context(), to.at(folderOf(path)))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		if e.Path == path {
			return e
		}
	}
	t.Fatalf("%q is not in %+v", path, l)
	return wire.Entry{}
}

// Every server sets the time of a file, or says at once that it cannot, and then nothing changes. The content stays, and a file that somebody else has
// changed keeps its time.
func TestSetTime(t *testing.T) {
	cannot := map[string]bool{"webdav": true, "real apache": true, "ftp": true, "real vsftpd": true}
	everyServer(t, func(t *testing.T, to *target) {
		files := New(runtime)
		to.write("docs/ışık.txt", "text")
		to.write("docs/changed", "text")
		_, kind, _ := strings.Cut(t.Name(), "/")
		kind = strings.ReplaceAll(kind, "_", " ")
		at, seen := to.at("docs/ışık.txt"), to.seen(t, files, "docs/ışık.txt")
		was := to.timeOn(t, "docs/ışık.txt")
		if err := files.SetsTimes(t.Context(), at); cannot[kind] != errors.Is(err, errors.ErrUnsupported) || !cannot[kind] && err != nil {
			t.Fatalf("whether it can: %v", err)
		}
		exact := aTime.Add(time.Second/2 + 789) // no server but the disk of this computer keeps the last digits
		before, now, err := files.SetTime(t.Context(), at, seen, exact)
		if cannot[kind] {
			if !errors.Is(err, errors.ErrUnsupported) || !to.timeOn(t, "docs/ışık.txt").Equal(was) {
				t.Errorf("got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		on := to.timeOn(t, "docs/ışık.txt")
		if on.Sub(aTime).Abs() > time.Second || now.MTime == nil || now.MTime.Sub(on).Abs() >= time.Second || before.MTime == nil || before.MTime.Sub(was).Abs() >= time.Second {
			t.Errorf("on its disk it has %v, and before that %v; the answer is %+v and %+v", on, was, before, now)
		}
		if text, _ := to.read("docs/ışık.txt"); text != "text" {
			t.Errorf("its content is %q", text)
		}
		// A request whose answer was lost comes a second time.
		if _, _, err := files.SetTime(t.Context(), at, seen, exact); err != nil {
			t.Errorf("once more: %v", err)
		}
		other := to.seen(t, files, "docs/changed")
		to.write("docs/changed", "of somebody else")
		was = to.timeOn(t, "docs/changed")
		_, _, err = files.SetTime(t.Context(), to.at("docs/changed"), other, aTime)
		wantCode(t, err, wire.CodeChanged)
		if now := to.timeOn(t, "docs/changed"); !now.Equal(was) {
			t.Errorf("the file of somebody else has %v now", now)
		}
		_, _, err = files.SetTime(t.Context(), to.at("docs/nothing"), other, aTime)
		if code := wire.CodeOf(err); err == nil || code != wire.CodePathNotFound && code != wire.CodeRemoteError { // an FTP server never says it for certain
			t.Errorf("for nothing: %v", err)
		}
	})
}

// An object store would have to copy the object.
func TestSetTimeInAStore(t *testing.T) {
	t.Parallel()
	asked := 0
	to := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		asked++
		next.ServeHTTP(w, r)
	})
	to.write("a", "text")
	files := New(runtime)
	seen := to.seen(t, files, "a")
	was := asked
	if _, _, err := files.SetTime(t.Context(), to.at("a"), seen, aTime); !errors.Is(err, errors.ErrUnsupported) || !errors.Is(files.SetsTimes(t.Context(), to.at("a")), errors.ErrUnsupported) {
		t.Errorf("got %v", err)
	}
	if asked != was {
		t.Errorf("it was asked %d times for that", asked-was)
	}
}

// A server says yes and does nothing. That is found out once, and not for each file.
func TestSetTimeThatDoesNothing(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, _, _ string, do func() error) error {
		if method == "Setstat" {
			asked.Add(1)
			return nil
		}
		return do()
	}})
	to.write("a", "text")
	server.Mkdir("/docs")
	to.write("docs/b", "text")
	files := New(runtime)
	seen := to.seen(t, files, "a")
	if _, _, err := files.SetTime(t.Context(), to.at("a"), seen, aTime); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("got %v", err)
	}
	if text, _ := server.ReadFile("/a"); text != "text" {
		t.Errorf("its content is %q", text)
	}
	was := asked.Load()
	for _, path := range []string{"a", "docs/b"} {
		if err := files.SetsTimes(t.Context(), to.at(path)); was == 0 || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("after %d requests it says %v for %s", was, err, path)
		}
	}
	if _, _, err := files.SetTime(t.Context(), to.at("docs/b"), seen, aTime); !errors.Is(err, errors.ErrUnsupported) || asked.Load() != was {
		t.Errorf("for the next file it was asked %d times, %v", asked.Load()-was, err)
	}
}

// Every disk has a first and a last time, such as FAT the beginning of 1980, and keeps that one if a program sets one before or after it. That is no change
// by somebody else, but a file that somebody has saved in this moment is.
func TestSetTimeThatTheDiskDoesNotHave(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keeps := time.Date(1980, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3*3600))
	to, _ := sftpOn(t, testssh.Config{Dir: dir, Links: testssh.Honest, OnCommand: func(method, path, _ string, do func() error) error {
		err := do()
		if method == "Setstat" {
			err = errors.Join(err, os.Chtimes(filepath.Join(dir, filepath.Base(path)), keeps, keeps))
		}
		return err
	}})
	to.write("a", "text")
	files := New(runtime)
	seen := to.seen(t, files, "a")
	early := time.Date(1975, 6, 7, 8, 9, 10, 0, time.UTC)
	for range 2 { // the second time as after a lost answer
		if _, now, err := files.SetTime(t.Context(), to.at("a"), seen, early); err != nil || now.MTime == nil || !now.MTime.Equal(keeps) {
			t.Errorf("got %+v, %v", now, err)
		}
	}
	to.write("a", "text")
	if err := os.Chtimes(filepath.Join(dir, "a"), aTime, aTime); err != nil {
		t.Fatal(err)
	}
	keeps = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	_, _, err := files.SetTime(t.Context(), to.at("a"), to.seen(t, files, "a"), early)
	wantCode(t, err, wire.CodeChanged)
}

// A Nextcloud sets it with PROPPATCH.
func TestSetTimeOnNextcloud(t *testing.T) {
	t.Parallel()
	c := startCloud(t)
	const file = "files/anna b/docs/a.txt"
	c.put(file, "text", 1_700_000_300)
	isDeaf := false
	c.instead = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PROPPATCH" {
			return false
		}
		body, status := new(strings.Builder), "200 OK"
		_ = r.Write(body)
		at := regexp.MustCompile(`lastmodified[^>]*>(\d+)<`).FindStringSubmatch(body.String())
		if at == nil {
			t.Errorf("got %q", body)
			return false
		}
		if seconds, _ := strconv.ParseInt(at[1], 10, 64); !isDeaf {
			c.time[file] = time.Unix(seconds, 0).UTC()
		}
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:lastmodified/></d:prop><d:status>HTTP/1.1 %s</d:status></d:propstat></d:response></d:multistatus>`, r.URL.EscapedPath(), status)
		return true
	}
	files, to := New(runtime), c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "nextcloud")
	seen, err := files.Look(t.Context(), to.at("a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, now, err := files.SetTime(t.Context(), to.at("a.txt"), seen, aTime.Add(time.Second/3))
	if err != nil || !c.time[file].Equal(aTime) || now.MTime == nil || !now.MTime.Equal(aTime) {
		t.Errorf("it has %v, and the answer is %+v, %v", c.time[file], now, err)
	}
	isDeaf = true
	asks := 0
	for range 3 {
		if _, _, err := files.SetTime(t.Context(), to.at("a.txt"), now, aTime.Add(time.Hour)); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("a server that does nothing: %v", err)
		}
		if asks != 0 && len(c.asks) != asks {
			t.Errorf("it was asked %q once more", c.asks[asks:])
		}
		asks = len(c.asks)
	}
	other := c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "other")
	if err := files.SetsTimes(t.Context(), other.at("a.txt")); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("another WebDAV server: %v", err)
	}
}

// A Nextcloud refuses it for a file in a folder that somebody has shared only to read. In all other folders it still works, and there nobody asks for each file.
func TestSetTimeThatIsRefused(t *testing.T) {
	t.Parallel()
	c := startCloud(t)
	const root = "files/anna b/docs/"
	for _, file := range []string{"a.txt", "shared/b.txt", "shared/c.txt"} {
		c.put(root+file, "text", 1_700_000_300)
	}
	c.instead = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PROPPATCH" {
			return false
		}
		status := "200 OK"
		if strings.Contains(r.URL.Path, "/shared/") {
			status = "403 Forbidden"
		} else {
			c.time[root+"a.txt"] = aTime
		}
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:lastmodified/></d:prop><d:status>HTTP/1.1 %s</d:status></d:propstat></d:response></d:multistatus>`, r.URL.EscapedPath(), status)
		return true
	}
	files, to := New(runtime), c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "nextcloud")
	sets := func(path string) error {
		t.Helper()
		seen, err := files.Look(t.Context(), to.at(path))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = files.SetTime(t.Context(), to.at(path), seen, aTime)
		return err
	}
	if err := sets("shared/b.txt"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("in the shared folder: %v", err)
	}
	if err := files.SetsTimes(t.Context(), to.at("shared/c.txt")); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("for the next file there: %v", err)
	}
	if err := sets("a.txt"); err != nil || !c.time[root+"a.txt"].Equal(aTime) {
		t.Errorf("in another folder: %v", err)
	}
}

// Over FTP too, only the owner of a file can set its time on most servers. That is an answer, and nobody asks for the other files of that folder.
func TestSetTimeThatFTPRefuses(t *testing.T) {
	t.Parallel()
	var to *target
	asked := 0
	to = ftpServer(t, ftpConfig{facts: "proftpd", before: func(command, argument string) string {
		switch command {
		case "FEAT":
			return "211-Features:\r\n MDTM\r\n MFMT\r\n MLST type*;size*;modify*;unique*;\r\n REST STREAM\r\n SIZE\r\n211 End"
		case "MFMT":
			when, name, _ := strings.Cut(argument, " ")
			if asked++; strings.Contains(name, "theirs/") {
				return "550 " + name + ": Operation not permitted"
			}
			at, err := time.Parse("20060102150405", when)
			if err == nil {
				err = os.Chtimes(filepath.Join(to.root, name), at, at)
			}
			if err != nil {
				t.Error(err)
			}
			return "213 Modify=" + when + "; " + name
		}
		return ""
	}})
	files := New(runtime)
	sets := func(path string) error {
		to.write(path, "text")
		_, _, err := files.SetTime(t.Context(), to.at(path), to.seen(t, files, path), aTime)
		return err
	}
	for _, path := range []string{"theirs/a", "theirs/b"} {
		if err := sets(path); !errors.Is(err, errors.ErrUnsupported) || asked != 1 {
			t.Errorf("%s: %v, and it was asked %d times", path, err, asked)
		}
	}
	if err := sets("mine/a"); err != nil || !to.timeOn(t, "mine/a").Equal(aTime) {
		t.Errorf("in another folder: %v", err)
	}
}

// A file can have the last time of some disks by chance. The disk of this computer can keep a later one, so it gets that.
func TestSetTimeOfAFileFromTheEnd(t *testing.T) {
	t.Parallel()
	to := localDisk(t)
	to.write("a", "text")
	end, later := time.Unix(math.MaxInt32, 0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(to.root, "a"), end, end); err != nil {
		t.Fatal(err)
	}
	files := New(runtime)
	if _, _, err := files.SetTime(t.Context(), to.at("a"), to.seen(t, files, "a"), later); err != nil || !to.timeOn(t, "a").Equal(later) {
		t.Errorf("it has %v, %v", to.timeOn(t, "a"), err)
	}
}

// Somebody else saves the file right after the look. Theirs keeps its time, also where a request names only the path.
func TestSetTimeWhileSomebodySaves(t *testing.T) {
	t.Parallel()
	c := startCloud(t)
	const file = "files/anna b/docs/a.txt"
	c.put(file, "text", 1_700_000_300)
	looks, sets := -10, 0
	c.instead = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method {
		case "PROPFIND":
			if looks++; looks == 2 {
				c.content[file], c.time[file] = "TEXT", time.Unix(1_700_000_400, 0).UTC()
			}
		case "PROPPATCH":
			sets++
			c.time[file] = aTime
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:lastmodified/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.EscapedPath())
			return true
		}
		return false
	}
	files, to := New(runtime), c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "nextcloud")
	seen, err := files.Look(t.Context(), to.at("a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	looks = 0
	_, _, err = files.SetTime(t.Context(), to.at("a.txt"), seen, aTime)
	if wantCode(t, err, wire.CodeChanged); sets != 0 {
		t.Errorf("the file of somebody else has got another time, after %q", c.asks)
	}
}

// Over FTP, a list can have the same minute for both, and only the question for the time of the file tells them apart.
func TestSetTimeWhileSomebodySavesOverFTP(t *testing.T) {
	t.Parallel()
	var to *target
	asked, sets := 0, 0
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	saves := func(text string, at time.Time) {
		name := filepath.Join(to.root, "a")
		if err := errors.Join(os.WriteFile(name, []byte(text), 0o600), os.Chtimes(name, at, at)); err != nil {
			t.Error(err)
		}
	}
	to = ftpServer(t, ftpConfig{before: func(command, argument string) string {
		switch command {
		case "FEAT":
			return "211-Features:\r\n MDTM\r\n MFMT\r\n REST STREAM\r\n SIZE\r\n211 End"
		case "MDTM":
			info, err := os.Stat(filepath.Join(to.root, argument))
			if err != nil {
				t.Error(err)
				return "550 no"
			}
			if asked++; asked == 1 { // it comes right after this answer
				defer saves("next", old.Add(20*time.Second))
			}
			return "213 " + info.ModTime().UTC().Format("20060102150405")
		case "MFMT":
			sets++
			return "213 Modify=20050607080910; " + argument
		}
		return ""
	}})
	saves("text", old)
	files := New(runtime)
	seen := to.seen(t, files, "a")
	_, _, err := files.SetTime(t.Context(), to.at("a"), seen, aTime)
	if wantCode(t, err, wire.CodeChanged); sets != 0 || asked < 2 {
		t.Errorf("the file of somebody else has got another time, after %d questions for it", asked)
	}
}
