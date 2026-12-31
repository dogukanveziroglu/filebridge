//go:build unix

package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests hand files over as a page does. See docs/design/browser.md, section 3, "Files from the desktop".

const pieceSize = 4 << 20

// begin makes a drop for some files.
func (b *browser) begin(target wire.Location, onConflict string, files map[string]string) (id string) {
	b.t.Helper()
	n := wire.NewDrop{Target: target, OnConflict: onConflict, Files: len(files)}
	for _, content := range files {
		n.Bytes += int64(len(content))
	}
	var d wire.Drop
	if resp := b.do(http.MethodPost, "/v1/drops", nil, n, &d); resp.StatusCode != http.StatusCreated {
		b.t.Fatalf("no drop: %s", resp.Status)
	}
	return d.ID
}

// piece sends a piece of a file, and returns the error of the engine or of the connection.
func (b *browser) piece(id string, n int, path, content string, from int) error {
	end := min(from+pieceSize, len(content))
	query := url.Values{"n": {strconv.Itoa(n)}, "path": {path}, "from": {strconv.Itoa(from)}, "size": {strconv.Itoa(len(content))}, "mtime": {past.Format("2006-01-02T15:04:05.000Z")}}
	req, err := http.NewRequest(http.MethodPut, b.address+"/v1/drops/"+id+"/content?"+query.Encode(), strings.NewReader(content[from:end]))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Origin", b.address)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	var failed wire.ErrorBody
	data, err := io.ReadAll(resp.Body)
	if err := errors.Join(err, json.Unmarshal(data, &failed)); err != nil {
		return err
	}
	return failed.Error.AsError()
}

// hand hands files over in the order of their names, until one is refused.
func (b *browser) hand(id string, files map[string]string) error {
	for i, path := range slices.Sorted(maps.Keys(files)) {
		for from := 0; from == 0 || from < len(files[path]); from += pieceSize {
			if err := b.piece(id, i+1, path, files[path], from); err != nil {
				return err
			}
		}
	}
	return nil
}

// drop does all of it, and returns the id of the transfer.
func (b *browser) drop(target wire.Location, onConflict string, files map[string]string) (drop, transfer string) {
	b.t.Helper()
	drop = b.begin(target, onConflict, files)
	if err := b.hand(drop, files); err != nil {
		b.t.Fatal(err)
	}
	var sent wire.Transfer
	if resp := b.do(http.MethodPost, "/v1/drops/"+drop+"/send", nil, wire.SendDrop{Files: len(files)}, &sent); resp.StatusCode != http.StatusCreated {
		b.t.Fatalf("not sent: %s", resp.Status)
	}
	return drop, sent.ID
}

// incoming returns the files that the engine still keeps, by the drop and their path in it.
func (e *engine) incoming() (kept []string) {
	e.t.Helper()
	folder := filepath.Join(e.dirs.Root, ".incoming")
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && (!entry.IsDir() || filepath.Dir(path) == folder) {
			kept = append(kept, path[len(folder)+1:])
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // something is being deleted
		e.t.Fatal(err)
	}
	return kept
}

// wantIncoming waits until only these are kept.
func (e *engine) wantIncoming(what string, want ...string) {
	e.t.Helper()
	var got []string
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if got = e.incoming(); slices.Equal(got, want) {
			return
		}
	}
	e.t.Errorf("%s: the engine keeps %q, want %q", what, got, want)
}

func manyFiles() map[string]string {
	files := map[string]string{"Büyük dosya.bin": strings.Repeat("0123456789abcdef", 9<<20/16) + "end", "empty": "", "İş/Özet – 1.txt": "text", "photos/.hidden": "h"}
	for i := range 250 {
		files[fmt.Sprintf("photos/Tatil %03d.jpg", i)] = strings.Repeat(strconv.Itoa(i), 50)
	}
	return files
}

func TestDropFiles(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"in/empty": "not empty", "in/photos/Tatil 001.jpg": "another one", "in/photos/own.jpg": "own"})
		page, files := p.signIn(), manyFiles()
		_, id := page.drop(p.at("in"), wire.Replace, files)
		done := p.finished(id)
		if done.Files.Done != int64(len(files)) || done.Files.Replaced != 2 || done.Files.Failed+done.Files.Skipped > 0 {
			t.Errorf("replaced: %s", summary(done))
		}
		p.wantIncoming("replaced")
		got := readFiles(t, filepath.Join(p.root, "in"))
		maps.DeleteFunc(got, func(name, _ string) bool { return strings.Contains(name, ".filebridge-trash") })
		want := maps.Clone(files)
		want["photos/own.jpg"], want["photos/"], want["İş/"] = "own", "", ""
		compareTrees(t, "replaced", got, want)
		for _, name := range []string{"Büyük dosya.bin", "photos/Tatil 100.jpg"} {
			if info, err := plain.Stat(p.disk("in/" + name)); err != nil || info.ModTime().Unix() != past.Unix() {
				t.Errorf("%s: %v %v", name, info, err)
			}
		}

		_, id = page.drop(p.at("in"), wire.Skip, map[string]string{"empty": "new", "other": "new"})
		if done := p.finished(id); done.Files.Done != 1 || done.Files.Skipped != 1 {
			t.Errorf("skipped: %s", summary(done))
		}
		if out, errOut, _ := p.run("", "transfers", id); !strings.Contains(out, "skipped: empty: ") || strings.Contains(out+errOut, ".incoming") {
			t.Errorf("filebridge transfers ID: %s%s", out, errOut)
		}
		p.wantIncoming("skipped")
		later := time.Now().Add(time.Hour)
		if err := plain.Chtimes(p.disk("in/photos/own.jpg"), later, later); err != nil {
			t.Fatal(err)
		}
		_, id = page.drop(p.at("in"), wire.Update, map[string]string{"photos/own.jpg": "older", "photos/new.jpg": "new"})
		if done := p.finished(id); done.Files.Done+done.Files.Skipped+done.Files.Unchanged != 2 || readFile(t, p.disk("in/photos/own.jpg")) != "own" || readFile(t, p.disk("in/photos/new.jpg")) != "new" {
			t.Errorf("only what is newer: %s", summary(done))
		}
		p.wantIncoming("only what is newer")
		_, id = page.drop(p.at("in"), "", map[string]string{"empty": "new"})
		p.arrived(id)
		if one, two := readFile(t, p.disk("in/empty")), readFile(t, p.disk("in/empty (2)")); one != "" || two != "new" {
			t.Errorf("both: %q and %q", one, two)
		}
		p.wantIncoming("both")

		out, errOut, code := p.run("", "transfers", id)
		if code != 0 || !strings.Contains(out, "From:    a browser\n") || strings.Contains(out, ".incoming") {
			t.Errorf("filebridge transfers ID: %d %s%s", code, out, errOut)
		}
		if out, _, _ := p.run("", "transfers"); strings.Count(out, "  a browser  ") != 4 || strings.Contains(out, ".incoming") {
			t.Errorf("filebridge transfers: %s", out)
		}
	})
}

// arrived is complete for a transfer that has given a new name.
func (p *place) arrived(id string) {
	p.t.Helper()
	if done := p.finished(id); done.Files.Done != done.Files.Total || done.Files.Failed > 0 {
		p.t.Errorf("not everything was copied: %s", summary(done))
	}
}

// One file of three cannot be read, and only that stays. Another engine has its own files.
func TestDropWithAFailure(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can read everything")
	}
	p := overSFTP(start(t), t.TempDir(), "")
	page := p.signIn()
	files := map[string]string{"docs/bad ／.txt": "bad", "docs/good": "good", "good": "good"}
	drop := page.begin(p.at(""), "", files)
	if err := page.hand(drop, files); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(p.dirs.Root, ".incoming", drop, "docs/bad ／.txt")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	var sent wire.Transfer
	page.do(http.MethodPost, "/v1/drops/"+drop+"/send", nil, wire.SendDrop{Files: 3}, &sent)
	done := p.finished(sent.ID)
	if done.Files.Done != 2 || done.Files.Failed != 1 {
		t.Fatalf("the first try: %s", summary(done))
	}
	p.wantIncoming("the first try", drop, drop+"/docs/bad ／.txt")
	// The reason is that of the system, which names the place at which the file still is.
	if out, errOut, _ := p.run("", "transfers", sent.ID); !strings.Contains(out, "failed: docs/bad ／.txt: ") {
		t.Errorf("filebridge transfers ID: %s%s", out, errOut)
	}
	second := start(t)
	other := second.signIn().begin(wire.Location{Connection: wire.LocalID, Path: t.TempDir()[1:]}, "", files)
	second.wantIncoming("the other engine", other)
	p.stop(syscall.SIGKILL)
	p.launch()
	p.wantIncoming("the next engine", drop, drop+"/docs/bad ／.txt")
	if err := os.Chmod(bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := p.run("", "transfers", "retry", sent.ID); code != 0 {
		t.Fatalf("retry: %d %s%s", code, out, errOut)
	}
	if done := p.finished(sent.ID); done.Files.Done != 3 || done.Files.Failed != 0 {
		t.Errorf("the second try: %s", summary(done))
	}
	files["docs/"] = ""
	compareTrees(t, "the server", readFiles(t, p.root), files)
	p.wantIncoming("the second try")
}

// Whenever the engine is killed, all files arrive as they are, or none, and nobody keeps them for ever.
func TestKilledDuringADrop(t *testing.T) {
	t.Parallel()
	for i := range kills() {
		way := []string{"while the page hands over", "right after the page has sent", "while it copies"}[i%3]
		t.Run(fmt.Sprintf("%s %d", way, i), func(t *testing.T) {
			t.Parallel()
			seed := rand.Uint64()
			t.Logf("seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			p, files := overSFTP(start(t), t.TempDir(), ""), manyFiles()
			page := p.signIn()
			id := page.begin(p.at(""), "", files)
			process, killed := p.process.Process, make(chan struct{})
			kill := func(after time.Duration) {
				time.AfterFunc(after, func() {
					_ = process.Kill()
					close(killed)
				})
			}
			if i%3 == 0 {
				kill(time.Duration(random.Int64N(int64(500 * time.Millisecond))))
			}
			if err := page.hand(id, files); err != nil && i%3 != 0 {
				t.Fatal(err)
			}
			if i%3 != 0 {
				var sent wire.Transfer
				page.do(http.MethodPost, "/v1/drops/"+id+"/send", nil, wire.SendDrop{Files: len(files)}, &sent)
				kill(time.Duration(random.Int64N(int64(max(1, (i%3-1)*500)) * int64(time.Millisecond))))
			}
			<-killed
			<-p.done
			p.launch()
			var all []wire.Transfer
			if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil {
				t.Fatal(err)
			}
			if len(all) != min(i%3, 1) {
				t.Fatalf("there are %d transfers", len(all))
			}
			page = p.signIn()
			if len(all) == 0 {
				compareTrees(t, "nothing was sent", readFiles(t, p.root), map[string]string{})
				p.wantIncoming("nothing was sent")
				if err := page.piece(id, 1, "late", "x", 0); wire.CodeOf(err) != wire.CodeNotFound {
					t.Errorf("a piece for the last engine: %v", err)
				}
				_, id := page.drop(p.at(""), "", files)
				p.complete(id)
			} else {
				p.complete(all[0].ID)
				// The page can ask once more, and gets the same.
				var again wire.Transfer
				if page.do(http.MethodPost, "/v1/drops/"+id+"/send", nil, wire.SendDrop{Files: len(files)}, &again); again.ID != all[0].ID {
					t.Errorf("once more it is %+v", again)
				}
			}
			files["photos/"], files["İş/"] = "", ""
			compareTrees(t, "the server", readFiles(t, p.root), files)
			p.wantIncoming("at the end")
		})
	}
}
