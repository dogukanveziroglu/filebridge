//go:build unix

package acceptance

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// These tests are about old versions of files, see docs/design/services.md.

func (e *engine) oldVersions(connection, path string) (found wire.FileVersions, err error) {
	err = e.do(http.MethodGet, "/v1/connections/"+connection+"/versions?"+url.Values{"path": {path}}.Encode(), nil, &found)
	return found, err
}

// saved returns the content of everything in a folder, also of what is hidden.
func saved(t *testing.T, folder string) map[string]string {
	t.Helper()
	all := map[string]string{}
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		content, err := os.ReadFile(filepath.Join(folder, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all[e.Name()] = string(content)
	}
	return all
}

// With the program: what the bucket has kept of a file that is gone, and what a copy has replaced. Nothing on this computer is replaced.
func TestVersionsWithCommands(t *testing.T) {
	t.Parallel()
	e := start(t)
	b := inBucket(e, func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	const name = "docs/Ağrı Dağı.txt"
	first := b.server.Put(name, "one")
	b.server.Put(name, "")
	b.server.Delete(name)
	out, errOut, code := e.run("", "versions", b.connection+":"+name)
	if code != 0 || strings.Count(out, "\n") != 4 {
		t.Fatalf("versions ended with code %d: %s%s", code, out, errOut)
	}
	wantTexts(t, "versions", out, "  Deleted\n", "  Old version\n", "  3 B  ")
	folder := t.TempDir()
	title := "Ağrı Dağı (" + first.Time.Local().Format("2006-01-02 15.04.05") + ").txt"
	want := map[string]string{title: "one"}
	for _, args := range [][]string{{folder}, {filepath.Join(folder, "x.txt")}, {filepath.Join(folder, "x.txt")}} {
		out, errOut, code := e.run("", append([]string{"versions", "save", b.connection + ":" + name, first.ID}, args...)...)
		file := strings.TrimSuffix(out, "\n")
		if content, err := os.ReadFile(file); code != 0 || err != nil || string(content) != "one" {
			t.Errorf("save ended with code %d: %s%s, %v", code, out, errOut, err)
		}
	}
	want["x.txt"], want["x (2).txt"] = "one", "one"
	if got := saved(t, folder); !maps.Equal(got, want) {
		t.Errorf("this computer has %q, want %q", got, want)
	}

	disk := t.TempDir()
	put(t, disk, map[string]string{"new/a.txt": "new", "a.txt": "the old one"})
	then := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(disk, "a.txt"), then, then); err != nil {
		t.Fatal(err)
	}
	program, err := os.OpenFile(filepath.Join(disk, "a.txt"), os.O_WRONLY, 0) // which goes on writing into it later
	if err != nil {
		t.Fatal(err)
	}
	defer program.Close()
	if _, errOut, code := e.run("", "cp", "--replace", filepath.Join(disk, "new", "a.txt"), disk); code != 0 {
		t.Fatalf("cp ended with code %d: %s", code, errOut)
	}
	found, err := e.oldVersions(wire.LocalID, disk[1:]+"/a.txt")
	if err != nil || len(found.Versions) != 1 || found.Refused == nil {
		t.Fatalf("got %+v, %v", found, err)
	}
	out, errOut, code = e.run("", "versions", "save", filepath.Join(disk, "a.txt"), found.Versions[0].ID, filepath.Join(disk, "back"))
	if content, err := os.ReadFile(filepath.Join(disk, "back")); code != 0 || err != nil || string(content) != "the old one" {
		t.Errorf("save ended with code %d: %s%s, %q, %v", code, out, errOut, content, err)
	}

	// What a program has written into it since is no old version, also after an erase has looked at it.
	if _, err := program.WriteString("OF A PROGRA"); err != nil {
		t.Fatal(err)
	}
	refused := func(when, text string) {
		t.Helper()
		out, errOut, code := e.run("", "versions", "save", filepath.Join(disk, "a.txt"), found.Versions[0].ID, filepath.Join(disk, "other"))
		if _, err := os.Lstat(filepath.Join(disk, "other")); code == 0 || !strings.Contains(errOut, text) || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s, save ended with code %d: %s%s, %v", when, code, out, errOut, err)
		}
	}
	refused("before", "is not this version any more")
	if out, errOut, code := e.run("", "trash", "delete", found.Versions[0].ID, "--yes"); code == 0 || !strings.Contains(out+errOut, "something else is at the place") {
		t.Fatalf("trash delete ended with code %d: %s%s", code, out, errOut)
	}
	refused("after the erase", "look at the list again")
	if found, err := e.oldVersions(wire.LocalID, disk[1:]+"/a.txt"); err != nil || len(found.Versions) != 0 {
		t.Errorf("after the erase, the list has %+v, %v", found, err)
	}
}

// broken passes everything on to a server, but breaks the next content off at a point, if there is one.
type broken struct {
	server *s3test.Server
	next   atomic.Pointer[breakPoint]
}

// breakPoint calls at after so many bytes, or before the answer for 0.
type breakPoint struct {
	after int
	at    func(asked context.Context) // which ends as soon as the engine does not want the answer any more
}

func (b *broken) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var point *breakPoint
	if r.Method == http.MethodGet && r.URL.Query().Get("x-id") == "GetObject" {
		point = b.next.Swap(nil)
	}
	if point == nil {
		b.server.ServeHTTP(w, r)
		return
	}
	if point.after > 0 {
		answer := httptest.NewRecorder()
		b.server.ServeHTTP(answer, r)
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes()[:point.after])
		_ = http.NewResponseController(w).Flush()
	}
	point.at(r.Context())
	panic(http.ErrAbortHandler)
}

// Somebody ends the engine or the command at every point. No half gets a real name, and the next try leaves nothing else behind.
func TestSavingAVersionIsBrokenOff(t *testing.T) {
	t.Parallel()
	e := start(t)
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	content := strings.Repeat("0123456789abcdef", 200_000)
	version := server.Put("a.txt", content).ID
	server.Put("a.txt", "new")
	front := &broken{server: server}
	proxy := httptest.NewServer(front)
	t.Cleanup(proxy.Close)
	options := server.Options()
	options["endpoint"] = proxy.URL
	id := e.add("s3", s3test.Bucket, options)
	if _, err := e.oldVersions(id, "a.txt"); err != nil { // the first request also asks for the region of the bucket
		t.Fatal(err)
	}
	for _, who := range []string{"the engine", "the command"} {
		for _, after := range []int{0, 1, len(content) / 2, len(content) - 1, len(content)} {
			what, folder := fmt.Sprintf("%s ends after %d bytes", who, after), t.TempDir()
			process, done := e.process.Process, e.done
			command := e.command("versions", "save", id+":a.txt", version, folder)
			begun, broken := make(chan struct{}), make(chan struct{})
			front.next.Store(&breakPoint{after, func(asked context.Context) {
				defer close(broken)
				if who == "the engine" {
					_ = process.Kill()
					<-done
				} else {
					<-begun
					_ = command.Process.Signal(syscall.SIGINT)
					limit := 10 * time.Second // the engine has to hear of it from the command, and not from here
					if after == len(content) {
						limit = 50 * time.Millisecond // it wants nothing any more
					}
					select {
					case <-asked.Done():
					case <-time.After(limit):
					}
				}
			}})
			err := command.Start()
			close(begun)
			if err == nil {
				err = command.Wait()
			}
			select {
			case <-broken: // with all bytes, the command can be done before
			case <-time.After(time.Minute):
				t.Fatalf("%s: that point has not come, and the command has ended with %v", what, err)
			}
			if err == nil && after < len(content) {
				t.Errorf("%s: the command has ended without an error", what)
			}
			if who == "the engine" {
				e.launch()
			}
			complete := 0
			for name, got := range saved(t, folder) {
				if isTemporary := strings.HasPrefix(name, ".fb-"); !isTemporary && got != content {
					t.Errorf("%s: %s has %d bytes", what, name, len(got))
				} else if !isTemporary {
					complete++
				}
			}
			if complete > 0 && after < len(content) {
				t.Errorf("%s: something has a real name", what)
			}
			if _, errOut, code := e.run("", "versions", "save", id+":a.txt", version, folder); code != 0 {
				t.Errorf("%s: the next try has ended with code %d: %s", what, code, errOut)
			}
			names := slices.Sorted(maps.Keys(saved(t, folder)))
			if len(names) != complete+1 || strings.HasPrefix(names[0], ".fb-") {
				t.Errorf("%s: at the end there is %q", what, names)
			}
		}
	}
}

// The servers that nobody has written for these tests say the same as their own client, and give the bytes of each version.
func TestVersionsOnRealServers(t *testing.T) {
	onRealServers(t, func(t *testing.T, kind kindOfBucket) {
		if kind.options != nil || kind.real == "Garage" {
			return // copies in parts are not about this, and Garage knows no versions
		}
		b := kind.on(start(t))
		inside := b.inside.(*realBucket)
		const name = "docs/ışık+1.txt"
		b.inside.Put(name+".old", "another file")
		for _, content := range []string{"one", "", "three"} {
			b.inside.Put(name, content)
		}
		check := func(what, kept string) {
			t.Helper()
			versions := b.inside.Versions()[name]
			found, err := b.oldVersions(b.connection, name)
			if err != nil || len(found.Versions) != len(versions) || found.Kept != kept || !found.Complete {
				t.Errorf("%s: got %+v, %v, want %+v", what, found, err, versions)
				return
			}
			for i, v := range found.Versions {
				if v.Current != (i == 0) || v.Deleted != versions[i].IsMarker || v.Time == nil {
					t.Errorf("%s: number %d is %+v, want %+v", what, i, v, versions[i])
				}
				folder := t.TempDir()
				var to wire.SavedVersion
				err := b.do(http.MethodPost, "/v1/connections/"+b.connection+"/versions/save", wire.SaveVersion{Path: name, Version: v.ID, Folder: folder}, &to)
				if v.Deleted {
					if wantCode(t, err, wire.CodeBadRequest); len(saved(t, folder)) > 0 {
						t.Errorf("%s: a deletion has content", what)
					}
					continue
				}
				if content, readErr := os.ReadFile(to.File); err != nil || readErr != nil || string(content) != versions[i].Content || *v.Size != int64(len(content)) {
					t.Errorf("%s: %+v gives %q, %v, %v, want %q", what, v, content, err, readErr, versions[i].Content)
				}
			}
		}
		kept := map[s3test.Versioning]string{s3test.Enabled: wire.VersionsKept, s3test.Suspended: wire.VersionsNotKept, s3test.Never: wire.VersionsNotKept}[kind.versioning]
		check("three times", kept)
		if kind.versioning == s3test.Never {
			return
		}
		if _, err := inside.client.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: aws.String(s3test.Bucket), Key: aws.String(name)}); err != nil {
			t.Fatal(err)
		}
		check("deleted", kept)
	})
}
