package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/transfer"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// anyPassword is what rcl says after a look that has found that the password fits. It is for a server that exists only in the test.
type anyPassword struct{ looks }

func (anyPassword) MayChange(context.Context, wire.Location, bool) error { return nil }
func (anyPassword) ErrorAt(_ context.Context, err error, places ...lens.Place) error {
	return places[0].Error(err, places[1:]...)
}

func encrypted(id, password string, on wire.Reference, options ...string) store.Connection {
	c := store.Connection{ID: id, Label: id, Type: "crypt", BuildsOn: []wire.Reference{on}, Options: map[string]string{"password": testvault.Hidden(password)}}
	for i := 0; i < len(options); i += 2 {
		c.Options[options[i]] = options[i+1]
	}
	return c
}

// onlyWhereItErases skips a test where nothing is deleted for good yet.
func onlyWhereItErases(t *testing.T) {
	t.Helper()
	if names.HasDrives {
		t.Skip("filebridge deletes nothing for good on a computer with Windows")
	}
}

// withVaults adds encrypted folders on this computer: one, one in that one, and one with names that everybody can read.
func (d *disk) withVaults(t *testing.T) *through {
	t.Helper()
	for _, folder := range []string{"vault", "readable"} {
		if err := os.Mkdir(filepath.Join(d.folder, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []store.Connection{
		encrypted("c_vault", "first", reference("", wire.LocalID, inBuiltIn(d.folder)+"/vault")),
		encrypted("c_inner", "second", reference("", "c_vault", "in here")),
		encrypted("c_readable", "third", reference("", wire.LocalID, inBuiltIn(d.folder)+"/readable"), "filename_encryption", "off", "directory_name_encryption", "false"),
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	l := d.through()
	if err := l.MakeFolder(t.Context(), wire.Location{Connection: "c_vault", Path: "in here"}); err != nil {
		t.Fatal(err)
	}
	return l
}

// copies lets the layer copy a file as the queue does.
func copies(t *testing.T, l *through, from, to wire.Location) (queue.Receipt, error) {
	t.Helper()
	seen, err := l.Stat(t.Context(), from)
	if err != nil {
		t.Fatalf("%+v: %v", from, err)
	}
	u := queue.Upload{Item: fmt.Sprintf("i%d", rand.Uint64()), Source: from, Target: to, Seen: seen}
	last := int64(0)
	r, err := l.Upload(t.Context(), u, func(p queue.Progress) {
		if p.Bytes < last {
			t.Errorf("%+v: the progress goes back from %d to %d", to, last, p.Bytes)
		}
		last = p.Bytes
	})
	if err != nil {
		return r, errors.Join(err, l.Discard(t.Context(), u))
	}
	if last != *seen.Size {
		t.Errorf("%+v: at the end the progress is %d of %d", to, last, *seen.Size)
	}
	return r, l.Commit(t.Context(), u, r)
}

func textOf(size int) string {
	text := make([]byte, size)
	for i := range text {
		text[i] = byte('a' + rand.IntN(26))
	}
	return string(text)
}

func hashOf(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// readFrom reads a file from a position to its end, as often as the server gives its connection back.
func readFrom(t *testing.T, l *through, at wire.Location, seen wire.Entry, from int64) (string, error) {
	t.Helper()
	var all []byte
	for {
		s, now, err := l.Open(t.Context(), at, seen, from+int64(len(all)))
		if err != nil {
			return string(all), err
		}
		if now.Path != at.Path || now.Name != lastName(at.Path) || now.Size == nil || *now.Size != *seen.Size {
			t.Errorf("%+v is %+v", at, now)
		}
		seen = now
		got, err := io.ReadAll(s)
		_ = s.Close()
		if all = append(all, got...); err == nil {
			return string(all), nil
		} else if !errors.Is(err, volume.ErrRests) {
			return string(all), err
		}
	}
}

// Whatever goes into an encrypted folder, or into one in another one, comes out as it was, and the server never has anything plain.
func TestSealedFiles(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	const block = 64 << 10
	for _, size := range []int{0, 1, block - 1, block, block + 1, 5*block + 7} {
		plain := textOf(size)
		name := fmt.Sprintf("file %d.txt", size)
		from := at(filepath.Join(d.folder, "docs", name))
		if err := os.WriteFile(fullPath(from.Path), []byte(plain), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"c_vault", "c_inner", "c_readable"} {
			to := wire.Location{Connection: id, Path: name}
			r, err := copies(t, l, from, to)
			if err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			below, err := l.Below(t.Context(), to, wire.File)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := os.ReadFile(fullPath(below.Path))
			if err != nil || len(stored) <= size || size > 100 && bytes.Contains(stored, []byte(plain[:50])) {
				t.Errorf("%s: the server has %d bytes for %d, %v", id, len(stored), size, err)
			}
			if r.Size != int64(size) || r.Plain != hashOf(plain) || r.SHA256 != hashOf(string(stored)) {
				t.Errorf("%s: %d bytes: the receipt is %+v", id, size, r)
			}
			seen, err := l.Stat(t.Context(), to)
			if err != nil || seen.Size == nil || *seen.Size != int64(size) || seen.Path != name || seen.Name != name {
				t.Fatalf("%s: %+v, %v", id, seen, err)
			}
			if sum, err := l.SHA256(t.Context(), to, seen); err != nil || sum != r.Content() {
				t.Errorf("%s: %d bytes: its hash is %s, %v", id, size, sum, err)
			}
			if whole, now, err := l.Whole(t.Context(), to, int64(size)); err != nil || string(whole) != plain || now.Size == nil || *now.Size != int64(size) {
				t.Errorf("%s: %d bytes: got %d, %+v, %v", id, size, len(whole), now, err)
			}
			if size > 0 {
				if _, _, err := l.Whole(t.Context(), to, int64(size-1)); !errors.Is(err, volume.ErrTooLarge) {
					t.Errorf("%s: %d bytes are not more than %d: %v", id, size, size-1, err)
				}
			}
			for _, from := range []int{0, 1, block - 1, block, block + 1, 2 * block, 4*block + 5, size - 1, size, rand.IntN(size + 1)} {
				if from < 0 || from > size {
					continue
				}
				if got, err := readFrom(t, l, to, seen, int64(from)); err != nil || got != plain[from:] {
					t.Errorf("%s: %d bytes from %d on: got %d, %v", id, size, from, len(got), err)
				}
			}
			// Between two encrypted folders, and out again.
			for i, next := range []wire.Location{{Connection: "c_inner", Path: "from " + id + " " + name}, at(filepath.Join(d.folder, "docs", "from "+id+" "+name))} {
				if _, err := copies(t, l, to, next); err != nil {
					t.Errorf("%s: to %+v: %v", id, next, err)
				}
				if got, _ := os.ReadFile(fullPath(next.Path)); i == 1 && string(got) != plain {
					t.Errorf("%s: %d bytes came out as %d", id, size, len(got))
				}
			}
		}
	}
	list, err := l.List(t.Context(), wire.Location{Connection: "c_vault"})
	if err != nil || len(list.Entries) != 7 || slices.ContainsFunc(list.Entries, func(e wire.Entry) bool { return e.Kind == wire.Foreign }) {
		t.Errorf("the list is %+v, %v", list, err)
	}
}

// An empty new file has a head, or nobody could open it.
func TestNewSealedFile(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	for _, id := range []string{"c_vault", "c_inner", "c_readable"} {
		to := wire.Location{Connection: id, Path: "new"}
		made, err := l.NewFile(t.Context(), to, nil)
		if err != nil || made.Path != "new" || made.Size == nil || *made.Size != 0 {
			t.Errorf("%s: got %+v, %v", id, made, err)
		}
		below, _ := l.Below(t.Context(), to, wire.File)
		if info, err := os.Stat(fullPath(below.Path)); err != nil || info.Size() != below.Stored(0) || info.Size() == 0 {
			t.Errorf("%s: the server has %+v, %v", id, info, err)
		}
		if got, err := readFrom(t, l, to, made, 0); err != nil || got != "" {
			t.Errorf("%s: got %q, %v", id, got, err)
		}
		if _, err := l.NewFile(t.Context(), to, nil); !errors.Is(err, queue.ErrExists) {
			t.Errorf("%s: once more: %v", id, err)
		}
	}
}

// parts is a server below the layer that gives its connection back after some bytes of each stream.
type parts struct {
	*recorder
	content func(opened int) []byte // of the only file
	most    int
	opened  int
	mtime   *time.Time
}

type part struct {
	io.Reader
	rests bool
}

func (p part) Read(b []byte) (int, error) {
	n, err := p.Reader.Read(b)
	if err == io.EOF && p.rests {
		err = volume.ErrRests
	}
	return n, err
}
func (part) Rest()                  {}
func (part) Rests() <-chan struct{} { return nil }
func (part) Close() error           { return nil }

func (p *parts) Open(_ context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	content := p.content(p.opened)
	p.opened++
	now := p.entry(at)
	now.Size, now.MTime = new(int64(len(content))), p.mtime
	if *seen.Size != *now.Size {
		return nil, now, wire.Errorf(wire.CodeChanged, "another one")
	}
	rest := content[from:]
	first := min(len(rest), volume.FirstPart) // which is always there
	most := max(min(len(rest), p.most), first)
	return part{bytes.NewReader(rest[:most]), most < len(rest)}, now, nil
}

// sealedAt returns the bytes that a server has of a file.
func sealedAt(t *testing.T, p lens.Place, plain string) []byte {
	t.Helper()
	seal, err := p.NewSeal(nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := io.ReadAll(seal(strings.NewReader(plain)))
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// A stream can rest in the middle of a block. Then the next one begins with that block, and nothing is missing or there twice.
func TestSealedStreamThatRests(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	plain := textOf(2_000_000)
	for _, id := range []string{"c_vault", "c_inner"} {
		at := wire.Location{Connection: id, Path: "a"}
		below, err := l.Below(t.Context(), at, wire.File)
		if err != nil {
			t.Fatal(err)
		}
		stored := sealedAt(t, below, plain)
		seen := wire.Entry{Name: "a", Path: "a", Kind: wire.File, Size: new(int64(len(plain)))}
		for _, most := range []int{1, 300_000, 65552 * 5, 65552*5 + 32, 777_777, len(stored) - 1, len(stored)} {
			server := &parts{recorder: &recorder{t: t}, content: func(int) []byte { return stored }, most: most}
			d.files.files = server
			for _, from := range []int{0, 1, 262_144, 700_001, len(plain) - 1, rand.IntN(len(plain))} {
				if got, err := readFrom(t, l, at, seen, int64(from)); err != nil || got != plain[from:] {
					t.Errorf("%s: %d bytes at a time from %d on: got %d of %d, %v", id, most, from, len(got), len(plain)-from, err)
				}
			}
		}
	}
}

// A program that jumps in a file asks for the place only, once somebody has read its beginning. Nobody goes by that of an older version.
func TestSealedFileFromTheMiddle(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	place := func(name string) (wire.Location, lens.Place) {
		at := wire.Location{Connection: "c_inner", Path: name}
		below, err := l.Below(t.Context(), at, wire.File)
		if err != nil {
			t.Fatal(err)
		}
		return at, below
	}
	at, below := place("a")
	plain, other := textOf(1_000_000), textOf(1_000_000)
	stored := sealedAt(t, below, plain)
	server := &parts{recorder: &recorder{t: t}, content: func(int) []byte { return stored }, most: 2_000_000, mtime: new(time.Unix(1_700_000_000, 0))}
	d.files.files = server
	seen := wire.Entry{Name: "a", Path: "a", Kind: wire.File, Size: new(int64(len(plain)))}
	reads := func(at wire.Location, from, requests int, want string) {
		t.Helper()
		server.opened = 0
		s, now, err := l.Open(t.Context(), at, seen, int64(from))
		if err != nil {
			t.Fatalf("from %d on: %v", from, err)
		}
		seen = now
		if got, err := io.ReadAll(s); err != nil || string(got) != want[from:] || server.opened != requests {
			t.Errorf("from %d on: got %d bytes with %d requests, want %d; %v", from, len(got), server.opened, requests, err)
		}
		_ = s.Close()
	}
	reads(at, 0, 1, plain)
	reads(at, 700_000, 1, plain)
	reads(at, 5, 1, plain)
	reads(at, 999_999, 1, plain)
	stored = sealedAt(t, below, other) // with the same size and time
	reads(at, 600_000, 3, other)
	reads(at, 700_000, 1, other)
	server.mtime = new(server.mtime.Add(time.Second))
	seen.MTime = server.mtime
	stored = sealedAt(t, below, plain)
	reads(at, 600_000, 2, plain)
	server.mtime, seen.MTime = nil, nil // then nobody can tell the versions apart
	reads(at, 600_000, 2, plain)
	reads(at, 700_000, 2, plain)

	server.mtime = new(time.Unix(1_700_000_000, 0))
	for i := range mostHeads + 1 {
		at, _ := place(fmt.Sprint(i))
		reads(at, 600_000, 2, plain)
	}
	if len(l.heads.last) != mostHeads {
		t.Errorf("%d beginnings are kept", len(l.heads.last))
	}
	reads(at, 600_000, 2, plain)
}

// What does not open is an error before one byte of it is given on, and never the plain rest of something.
func TestDamagedSealedFile(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	at := wire.Location{Connection: "c_vault", Path: "film.mkv"}
	below, err := l.Below(t.Context(), at, wire.File)
	if err != nil {
		t.Fatal(err)
	}
	plain := textOf(1_000_000)
	good, other := sealedAt(t, below, plain), sealedAt(t, below, textOf(1_000_000))
	broken := slices.Clone(good)
	broken[700_000] ^= 1
	bad := 700_000 / 65552 * 65536 // where the plain block begins
	seen := wire.Entry{Name: "film.mkv", Path: "film.mkv", Kind: wire.File, Size: new(int64(len(plain)))}
	server := &parts{recorder: &recorder{t: t}, content: func(int) []byte { return broken }, most: 2_000_000}
	d.files.files = server

	if got, err := readFrom(t, l, at, seen, 0); wire.CodeOf(err) != wire.CodeRemoteError || err == nil || got != plain[:bad] {
		t.Errorf("got %d bytes, want %d; %v", len(got), bad, err)
	}
	for _, from := range []int{bad, bad + 7} {
		if _, _, err := l.Open(t.Context(), at, seen, int64(from)); wire.CodeOf(err) != wire.CodeRemoteError || err == nil {
			t.Errorf("%d bytes behind the start of the broken block: %v", from-bad, err)
		}
	}
	if got, err := readFrom(t, l, at, seen, int64(bad+65536)); err != nil || got != plain[bad+65536:] {
		t.Errorf("behind it: got %d bytes, %v", len(got), err)
	}
	fromTheStart := slices.Clone(good)
	fromTheStart[100] ^= 1
	server.content = func(int) []byte { return fromTheStart }
	if _, _, err := l.Open(t.Context(), at, seen, 0); wire.CodeOf(err) != wire.CodeRemoteError || err == nil {
		t.Errorf("a file that is broken at its start: %v", err)
	}
	// Somebody replaces the file between the two requests for one position, and no list shows it.
	server.opened, server.content = 0, func(opened int) []byte {
		if opened == 0 {
			return good
		}
		return other
	}
	if s, _, err := l.Open(t.Context(), at, seen, 900_000); err != nil || server.opened != 4 {
		t.Errorf("after %d requests: %v", server.opened, err)
	} else {
		_ = s.Close()
	}
	// The same with a file of another size: whoever has asked has to hear of it.
	server.opened, server.content = 0, func(opened int) []byte {
		if opened == 0 {
			return good
		}
		return other[:len(other)-1]
	}
	if _, now, err := l.Open(t.Context(), at, seen, 900_000); wire.CodeOf(err) != wire.CodeChanged || now.Path != "film.mkv" || now.Size == nil || *now.Size != int64(len(plain)-1) {
		t.Errorf("got %+v, %v", now, err)
	}

	// Everything that the queue asks for says the same.
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	if err := os.WriteFile(fullPath(below.Path), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if seen, err = l.Stat(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	_, hash := l.SHA256(t.Context(), at, seen)
	_, _, whole := l.Whole(t.Context(), at, 2_000_000)
	target := wire.Location{Connection: wire.LocalID, Path: inBuiltIn(d.folder) + "/docs/film.mkv"}
	_, copied := copies(t, l, at, target)
	for what, err := range map[string]error{"SHA256": hash, "Whole": whole, "Upload": copied} {
		if wire.CodeOf(err) != wire.CodeRemoteError || err == nil || errors.As(err, new(*queue.ConnectionError)) || errors.As(err, new(queue.Unreadable)) != (what == "SHA256") {
			t.Errorf("%s: got %v", what, err)
		}
	}
	// With a wrong password nothing opens either, and that is about the connection.
	l.looks = nothingFits{l.looks}
	_, _, open := l.Open(t.Context(), at, seen, int64(bad))
	_, hash = l.SHA256(t.Context(), at, seen)
	_, copied = copies(t, l, at, target)
	for what, err := range map[string]error{"SHA256": hash, "Open": open, "Upload": copied} {
		if about, ok := errors.AsType[*queue.ConnectionError](err); !ok || about.Connection != "c_vault" || wire.CodeOf(err) != wire.CodeWrongPassword || errors.As(err, new(queue.Unreadable)) {
			t.Errorf("%s: got %v", what, err)
		}
	}
	// Nothing is found with it, so nobody may say that something is not there.
	none := wire.Location{Connection: "c_vault", Path: "letter.txt"}
	_, has := l.Has(t.Context(), none)
	_, look := l.Look(t.Context(), none)
	_, link := l.IsLink(t.Context(), none, "")
	_, gone := l.Upload(t.Context(), queue.Upload{Item: "gone", Source: none, Target: target, Seen: seen}, nil)
	d.files.files = &recorder{t: t}
	l.objects = nowhere{}
	_, folder := l.HasFolder(t.Context(), none)
	for what, err := range map[string]error{"Has": has, "Look": look, "IsLink": link, "Upload": gone, "HasFolder": folder} {
		if about, ok := errors.AsType[*queue.ConnectionError](err); !ok || about.Connection != "c_vault" || wire.CodeOf(err) != wire.CodeWrongPassword {
			t.Errorf("%s: got %v", what, err)
		}
	}
	if left, err := os.ReadDir(filepath.Join(d.folder, "docs")); err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool { return e.Name() != "a.txt" && e.Name() != "deep" }) {
		t.Errorf("%v is left, %v", left, err)
	}
}

// A folder in an encrypted one can have the name that the encrypted one has at the server. What is said about something in it names that, and not
// something else beside the folder.
func TestTextsAboutAFolderWithTheSameName(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	for _, c := range []store.Connection{
		{ID: "c_nas", Label: "NAS", Type: "local", Root: d.folder},
		encrypted("c_photos", "fourth", reference("", "c_nas", "Photos")),
		encrypted("c_open", "fifth", reference("", "c_nas", "Open"), "filename_encryption", "off", "directory_name_encryption", "false"),
		{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_nas", "Alias")}},
	} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	says := func(what string, err error, name string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: got %v, want one about %s", what, err, name)
		}
	}
	at := func(connection, path string) wire.Location {
		return wire.Location{Connection: connection, Path: path}
	}
	write := func(at wire.Location, content []byte) {
		t.Helper()
		p, err := l.Below(t.Context(), at, wire.File)
		file := filepath.Join(d.folder, p.Path)
		if err = errors.Join(err, os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, content, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(d.folder, "Photos"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := copies(t, l, at(wire.LocalID, inBuiltIn(d.folder)+"/docs/a.txt"), at("c_photos", "good.txt")); err != nil { // which shows that the password is right
		t.Fatal(err)
	}
	for _, folder := range []string{"Photos", "Other"} {
		file := at("c_photos", folder+"/a.txt")
		p, err := l.Below(t.Context(), file, wire.File)
		if err != nil {
			t.Fatal(err)
		}
		stored := sealedAt(t, p, "some text")
		stored[len(stored)-1] ^= 1
		target := at(wire.LocalID, inBuiltIn(d.folder)+"/docs/copy.txt")
		for what, content := range map[string][]byte{"changed": stored, "cut": stored[:40]} {
			write(file, content)
			seen, err := l.Stat(t.Context(), file)
			if err != nil {
				t.Fatal(err)
			}
			_, copied := copies(t, l, file, target)
			says("a copy of a file that was "+what, copied, "“"+folder+"/a.txt” is damaged")
			if what == "changed" {
				_, _, opened := l.Open(t.Context(), file, seen, 0)
				_, hashed := l.SHA256(t.Context(), file, seen)
				says("open", opened, "“"+folder+"/a.txt” is damaged")
				says("SHA256", hashed, "“"+folder+"/a.txt” is damaged")
			}
		}
	}
	write(at("c_open", "Open/x"), sealedAt(t, lens.Place{}, "a file"))
	if err := os.Mkdir(filepath.Join(d.folder, "Open/Open/x"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, both := l.Stat(t.Context(), at("c_open", "Open/x"))
	says("a file and a folder with one name", both, `with the name "Open/x"`)

	d.files.files = &recorder{t: t}
	l.looks = anyPassword{d.runtime}
	for connection, folder := range map[string]string{"c_photos": "Photos", "c_open": "Open", "c_alias": "Alias"} {
		from, to := at(connection, folder+"/a"), at(connection, folder+"/b")
		kept, _ := l.Replace(t.Context(), queue.Upload{Item: "i", Source: from, Target: to}, queue.Receipt{}, queue.Old{Place: folder + "/.filebridge-trash/t/b"})
		if want := "“" + to.Path + "” is open"; kept.Warning != want {
			t.Errorf("Replace says %s, want %s", kept.Warning, want)
		}
		warning := ""
		_ = l.Relocate(t.Context(), queue.Relocation{Connection: connection, From: from.Path, To: to.Path, Kind: wire.File},
			queue.Relocating{Warn: func(text string) { warning = text }, Counted: func(queue.Counted) error { return nil }})
		if want := "“" + from.Path + "” is still there"; warning != want {
			t.Errorf("Relocate says %s, want %s", warning, want)
		}
	}
}

// nowhere is a store in which nothing is.
type nowhere struct{ objects }

func (nowhere) HasFolder(context.Context, wire.Location) (bool, error) { return false, nil }

// nothingFits is what rcl finds out about a wrong password when something does not open.
type nothingFits struct{ looks }

func (n nothingFits) ErrorAt(ctx context.Context, err error, places ...lens.Place) error {
	if code := wire.CodeOf(err); places[0].IsSealed() && (code == wire.CodeRemoteError || code == wire.CodePathNotFound) {
		return wire.Errorf(wire.CodeWrongPassword, "not the password")
	}
	return n.looks.ErrorAt(ctx, err, places...)
}

// With readable names, a file and a folder with one name are two things at the server, which sees no reason to refuse the second one.
func TestNameWithTwoForms(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	ctx := t.Context()
	in := func(path string) wire.Location { return wire.Location{Connection: "c_readable", Path: path} }
	from := at(filepath.Join(d.folder, "docs", "a.txt"))
	if err := l.MakeFolder(ctx, in("folder")); err != nil {
		t.Fatal(err)
	}
	if _, err := copies(t, l, from, in("file")); err != nil {
		t.Fatal(err)
	}
	if _, err := copies(t, l, from, in("other")); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(d.folder, "readable")
	before := tree(t, folder)
	if want := []string{"file.bin", "folder", "other.bin"}; !slices.Equal(before, want) {
		t.Fatalf("the server has %q, want %q", before, want)
	}
	_, upload := copies(t, l, from, in("folder"))
	_, file := l.NewFile(ctx, in("folder"), nil)
	for what, err := range map[string]error{
		"a copy": upload, "a new file": file, "another name for a file": l.Move(ctx, moveOf(in("other"), in("folder"), false, false)),
		"a commit": l.Commit(ctx, queueUpload(in("folder")), queue.Receipt{}),
	} {
		if !errors.Is(err, queue.ErrExists) {
			t.Errorf("%s onto a folder: %v", what, err)
		}
	}
	renamed := moveOf(in("folder"), in("file"), false, false)
	renamed.Kind = wire.Folder
	if err := l.Move(ctx, renamed); !errors.Is(err, queue.ErrExists) {
		t.Errorf("another name for a folder: %v", err)
	}
	for _, path := range []string{"file", "file/new", "file/new/deep"} { // the server would make those above too
		if err := l.MakeFolder(ctx, in(path)); wire.CodeOf(err) != wire.CodeNotAFolder || !strings.Contains(err.Error(), `"file" is a file`) {
			t.Errorf("a new folder %s: %v", path, err)
		}
	}
	for path, want := range map[string]wire.Code{"file": wire.CodeNotAFolder, "none": wire.CodePathNotFound} {
		if _, err := l.Folder(ctx, in(path)); wire.CodeOf(err) != want || err == nil {
			t.Errorf("the folder %s: %v, want %s", path, err, want)
		}
	}
	if _, err := l.Folder(ctx, in("folder")); err != nil {
		t.Error(err)
	}
	if after := tree(t, folder); !slices.Equal(before, after) {
		t.Errorf("the server has %q, want %q", after, before)
	}

	// Each call without a kind finds the one that is there, and a file of somebody else is none of them.
	if err := errors.Join(os.WriteFile(filepath.Join(folder, "plain"), []byte("plain"), 0o600), os.Mkdir(filepath.Join(folder, "deep.bin"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for path, kind := range map[string]wire.EntryKind{"file": wire.File, "folder": wire.Folder, "deep.bin": wire.Folder, "deep": "", "plain": ""} {
		e, err := l.Look(ctx, in(path))
		if kind == "" && wire.CodeOf(err) != wire.CodePathNotFound || kind != "" && (err != nil || e.Kind != kind || e.Path != path) {
			t.Errorf("%s is %+v, %v", path, e, err)
		}
	}
	if err := l.Move(ctx, queue.Move{Item: "x", Connection: "c_readable", From: "folder", To: "renamed"}); err != nil {
		t.Errorf("a move of something whose kind nobody knows: %v", err)
	}
	if after := tree(t, folder); !slices.Contains(after, "renamed") {
		t.Errorf("the server has %q", after)
	}
	if _, err := copies(t, l, from, in("plain")); err != nil { // which is at “plain.bin”, beside the other one
		t.Error(err)
	}

	// A link that leads nowhere is there too, whatever has the name that it shall get.
	if err := os.Symlink("nowhere", filepath.Join(folder, "dead.bin")); err != nil {
		t.Fatal(err)
	}
	if err := l.Move(ctx, queue.Move{Item: "y", Connection: "c_readable", From: "dead", To: "renamed"}); !errors.Is(err, queue.ErrExists) {
		t.Errorf("a dead link gets the name of a folder: %v", err)
	}
	if err := l.Move(ctx, queue.Move{Item: "z", Connection: "c_readable", From: "dead", To: "dead too"}); err != nil {
		t.Errorf("a dead link gets another name: %v", err)
	}
	if err := os.Symlink("nowhere", filepath.Join(folder, "dead folder")); err != nil {
		t.Fatal(err)
	}
	real := d.files.files
	d.files.files = blind{real, func(path string) error { return wire.Errorf(wire.CodePathNotFound, "%q does not exist", path) }}
	if err := l.Move(ctx, queue.Move{Item: "f", Connection: "c_readable", From: "dead folder", To: "dead folder too"}); err != nil {
		t.Errorf("a link to a folder that has gone gets another name: %v", err)
	}
	if after := tree(t, folder); !slices.Contains(after, "dead too.bin") || !slices.Contains(after, "dead folder too") {
		t.Errorf("the server has %q", after)
	}

	// What was asked for is not there. A file of somebody else is where a folder with this name would be, or a folder where a file would be,
	// and stays.
	if err := os.WriteFile(filepath.Join(folder, "of others"), []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{"of others", "deep", "nothing"} {
		if err := l.Move(ctx, queue.Move{Item: from, Connection: "c_readable", From: from, To: "mine"}); err == nil {
			t.Errorf("a move of %s has worked", from)
		}
	}
	if after := tree(t, folder); !slices.Contains(after, "of others") || !slices.Contains(after, "deep.bin") {
		t.Errorf("the server has %q", after)
	}

	// Here only the new name has two forms, because rclone leaves a version at the end of a file as it is.
	hidden := func(path string) wire.Location { return wire.Location{Connection: "c_vault", Path: path} }
	const version = "x-v2026-01-02-030405-678.txt"
	if err := errors.Join(l.MakeFolder(ctx, hidden("papers")), l.Move(ctx, queue.Move{Item: "v", Connection: "c_vault", From: "papers", To: version})); err != nil {
		t.Error(err)
	}
	if e, err := l.Look(ctx, hidden(version)); err != nil || e.Kind != wire.Folder {
		t.Errorf("a folder with the name of a version is %+v, %v", e, err)
	}

	// What was deleted by versions comes back all the same, as without a password: the layer itself looks what has the old name.
	d.files.files = &recorder{t: t}
	for way, want := range map[wire.Way]error{wire.WayCopy: queue.ErrExists, wire.WayVersions: nil} {
		r := queue.Relocation{ID: "r", Connection: "c_readable", Way: way, To: "a folder", Kind: wire.File}
		if way == wire.WayCopy {
			r.From = ".filebridge-trash/t/a folder"
		}
		if err := l.Relocate(ctx, r, queue.Relocating{Counted: func(queue.Counted) error { return nil }, Warn: func(string) {}}); !errors.Is(err, want) {
			t.Errorf("a file comes back with %s to the name of a folder: %v", way, err)
		}
	}

	// An FTP server does not say of the other form that it is missing.
	d.files.files = blind{real, func(path string) error {
		return wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen("cannot tell whether “"+path+"” exists"))
	}}
	if err := l.MakeFolder(ctx, in("new folder")); err != nil {
		t.Errorf("a new folder over FTP: %v", err)
	}
	if _, err := copies(t, l, from, in("new folder/new")); err != nil {
		t.Errorf("a copy over FTP: %v", err)
	}
	for path, kind := range map[string]wire.EntryKind{"new folder": wire.Folder, "new folder/new": wire.File} {
		if e, err := l.Look(ctx, in(path)); err != nil || e.Kind != kind {
			t.Errorf("over FTP, %s is %+v, %v", path, e, err)
		}
	}
	if err := l.MakeFolder(ctx, in("new folder/new/deep")); wire.CodeOf(err) != wire.CodeNotAFolder {
		t.Errorf("a new folder in a file over FTP: %v", err)
	}
	for from, to := range map[string]string{"new folder/new": "moved", "dead too": "dead3"} {
		if err := l.Move(ctx, queue.Move{Item: to, Connection: "c_readable", From: from, To: to}); err != nil {
			t.Errorf("a move of %s over FTP: %v", from, err)
		}
	}
	if err := l.Move(ctx, queue.Move{Item: "d", Connection: "c_readable", From: "deep", To: "mine"}); err == nil {
		t.Error("a move of something that is not there has worked over FTP")
	}
	if after := tree(t, folder); !slices.Contains(after, "dead3.bin") || !slices.Contains(after, "deep.bin") {
		t.Errorf("the server has %q", after)
	}
	if _, err := l.Look(ctx, in("nothing")); !lens.IsUnseen(err) {
		t.Errorf("over FTP, nobody knows whether something is missing: %v", err)
	}

	// If it cannot say anything about the other form, nothing is moved, and the queue has not to wait for the end of a request.
	d.files.files = blind{real, func(string) error { return wire.Errorf(wire.CodeRemoteError, "failure") }}
	for to, want := range map[string]wire.Code{"newer name": wire.CodeRemoteError, "fb-" + strings.Repeat("a1", 13) + ".partial": wire.CodeBadRequest} {
		err := l.Move(ctx, queue.Move{Item: "n", Connection: "c_readable", From: "new name", To: to, Kind: wire.File})
		if wire.CodeOf(err) != want || !errors.As(err, new(*queue.Refused)) {
			t.Errorf("a move to %s: %v", to, err)
		}
	}
}

// blind shows what a link leads to and never the link, as most servers do. missing is its answer if it shows nothing.
type blind struct {
	servers
	missing func(path string) error
}

func (b blind) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if _, err := os.Stat(fullPath(at.Path)); err != nil {
		return wire.Entry{}, b.missing(at.Path)
	}
	return b.servers.Look(ctx, at)
}

func (b blind) Has(ctx context.Context, at wire.Location) (bool, error) {
	if lens.IsUnseen(b.missing(at.Path)) {
		return false, errors.ErrUnsupported // such a server has no request that asks for it either
	}
	return b.servers.Has(ctx, at)
}

// refusing is a server that takes no file.
type refusing struct {
	servers
	err error
}

func (r refusing) Upload(context.Context, queue.Upload, func(queue.Progress)) (queue.Receipt, error) {
	return queue.Receipt{}, r.err
}

// Somebody puts a folder where a file was in the trash, or the other way round. With readable names, both are there under another name than
// the thing that shall be deleted for good. Nobody has asked to delete that, and nothing says that the thing has gone.
func TestEraseWhereSomethingOfAnotherKindIs(t *testing.T) {
	onlyWhereItErases(t)
	d := newDisk(t)
	l := d.withVaults(t)
	ctx, old := t.Context(), time.Now().Add(-time.Hour)
	const operation = "2026-01-02_030405_abcdefghijkl"
	trash, err := l.TrashFolder(ctx, wire.Location{Connection: "c_readable"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := filepath.Join(d.folder, "readable", trash)
	if err := errors.Join(os.MkdirAll(filepath.Join(onDisk, "was a file", "precious"), 0o700), os.WriteFile(filepath.Join(onDisk, "was a folder.bin"), []byte("precious"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(onDisk, "is gone"), []byte("of somebody else"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, said := tree(t, onDisk), map[string]error{}
	e := queue.Erase{Folder: wire.Location{Connection: "c_readable", Path: trash}, Operation: operation, Things: []queue.Erased{
		{ID: "e_1", Name: "was a file", Kind: wire.File, Size: new(int64(5)), MTime: &old}, {ID: "e_2", Name: "was a folder", Kind: wire.Folder}, {ID: "e_3", Name: "is gone", Kind: wire.File},
	}}
	err = l.Erase(ctx, e, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if wire.CodeOf(said["was a file"]) != wire.CodeChanged || wire.CodeOf(said["was a folder"]) != wire.CodeChanged || said["is gone"] != nil || len(said) != 3 {
		t.Errorf("it says %+v", said)
	}
	if after := tree(t, onDisk); !slices.Equal(before, after) {
		t.Errorf("the trash has %q, want %q", after, before)
	}
	// Of two with one name, it is the one of the right kind.
	if err := os.WriteFile(filepath.Join(onDisk, "was a folder.bin"), []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(onDisk, "was a folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	clear(said)
	e.Things = []queue.Erased{{ID: "e_5", Name: "was a folder", Kind: wire.Folder}}
	err = l.Erase(ctx, e, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil }})
	if after := tree(t, onDisk); err != nil || said["was a folder"] != nil || len(said) != 1 || !slices.Equal(before, after) {
		t.Errorf("it says %+v, %v, and the trash has %q, want %q", said, err, after, before)
	}
	// If nobody knows what it was, and both are there, nobody knows which one is meant.
	if err := os.WriteFile(filepath.Join(onDisk, "was a file.bin"), []byte("the other one"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, e.Things = tree(t, onDisk), []queue.Erased{{ID: "e_4", Name: "was a file"}}
	err = l.Erase(ctx, e, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { t.Errorf("%s has ended with %v", name, err) }, Link: func(string, string) error { return nil }})
	if wire.CodeOf(err) != wire.CodeChanged {
		t.Errorf("got %v", err)
	}
	if after := tree(t, onDisk); !slices.Equal(before, after) {
		t.Errorf("the trash has %q, want %q", after, before)
	}
}

// unlisted is a server that does not list one folder.
type unlisted struct {
	servers
	path string
	code wire.Code
}

func (u unlisted) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	if at.Path == u.path {
		return wire.Listing{}, wire.Errorf(u.code, "no answer")
	}
	return u.servers.List(ctx, at)
}

// If a call ends before it has touched anything, it says so for each thing. Otherwise a part of a folder could be gone, for the queue, and
// nobody could put it back any more.
func TestEraseEndsBeforeItBegins(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	ctx := t.Context()
	const operation = "2026-01-02_030405_abcdefghijkl"
	trash, err := l.TrashFolder(ctx, wire.Location{Connection: "c_readable"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	onDisk, real := filepath.Join(d.folder, "readable", trash), d.files.files
	if err := os.Mkdir(filepath.Join(onDisk, "photos"), 0o700); err != nil {
		t.Fatal(err)
	}
	e := queue.Erase{Folder: wire.Location{Connection: "c_readable", Path: trash}, Operation: operation, Things: []queue.Erased{{ID: "e_1", Name: "photos", Kind: wire.Folder}, {ID: "e_2", Name: "a.txt", Kind: wire.File}}}
	password := func(code wire.Code) func() {
		return func() {
			l.looks = wrongPassword{d.runtime, wire.Errorf(code, "it is not known whether the password fits")}
		}
	}
	ways := map[string]func(){}
	for _, code := range []wire.Code{ // after which the queue waits, and nobody knows anything about the things
		wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeEngineStopping, wire.CodeRemoteAuthFailed, wire.CodeTrustRequired, wire.CodeWrongPassword,
		wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreDamaged, wire.CodeStoreUninitialised, wire.CodeStoreSaveFailed,
	} {
		ways["while it looks for the kinds, "+string(code)] = func() { d.files.files = unlisted{real, inBuiltIn(onDisk), code} }
		ways["while it looks whether all is ours, "+string(code)] = func() { d.files.files = unlisted{real, inBuiltIn(onDisk) + "/photos", code} }
		ways["while it looks for the password, "+string(code)] = password(code)
	}
	for what, lose := range ways {
		lose()
		var said []string
		err := l.Erase(ctx, e, queue.Erasing{Gone: func(int64) {}, Link: func(string, string) error { return nil }, Ended: func(name string, partly bool, err error) {
			said = append(said, fmt.Sprintf("%s %v %s", name, partly, wire.CodeOf(err)))
		}})
		slices.Sort(said)
		if code := string(wire.CodeOf(err)); err == nil || !slices.Equal(said, []string{"a.txt false " + code, "photos false " + code}) {
			t.Errorf("%s: got %v, and it says %q", what, err, said)
		}
		d.files.files, l.looks = real, d.runtime
	}
	if after := tree(t, onDisk); !slices.Equal(after, []string{"photos"}) {
		t.Errorf("the trash has %q", after)
	}
}

// A folder that somebody has deleted has a file of somebody else in it, which was shown in grey. It can be the only one, so the folder stays in
// the trash, and all others go.
func TestEraseLeavesWhatIsOfOthers(t *testing.T) {
	onlyWhereItErases(t)
	d := newDisk(t)
	l := d.withVaults(t)
	ctx := t.Context()
	const operation = "2026-01-02_030405_abcdefghijkl"
	trash, err := l.TrashFolder(ctx, wire.Location{Connection: "c_readable"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	onDisk, all := filepath.Join(d.folder, "readable", trash), []queue.Erased{{ID: "e_0", Name: "was a folder", Kind: wire.Folder}, {ID: "e_1", Name: "gone", Kind: wire.Folder}}
	for folder, files := range map[string][]string{
		"docs": {"letter.txt.bin", "deep/thesis.doc"}, "photos": {"a.jpg.bin", ".DS_Store", "in/b.jpg.bin", "in/fb-abcdefghijklmnopqrstuvwx23.partial",
			"in/fb-abcdefghijklmnopqrstuvwx23.new.partial/fb-abcdefghijklmnopqrstuvwx23.open"}, "empty": {"in/.keep.bin"},
	} {
		for _, file := range files {
			if err := errors.Join(os.MkdirAll(filepath.Join(onDisk, folder, filepath.Dir(file)), 0o700), os.WriteFile(filepath.Join(onDisk, folder, file), []byte("x"), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		all = append(all, queue.Erased{ID: "e_" + folder, Name: folder, Kind: wire.Folder})
	}
	if err := os.WriteFile(filepath.Join(onDisk, "was a folder"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stay := []string{"docs", "docs/deep", "docs/deep/thesis.doc", "docs/letter.txt.bin", "was a folder"}
	if runtime.GOOS != "windows" { // where that is no name of a file
		const useless = "hidden/in/..\\notes"
		if err := errors.Join(os.MkdirAll(filepath.Join(onDisk, "hidden", "in"), 0o700), os.WriteFile(filepath.Join(onDisk, "hidden", "in", "a.jpg.bin"), []byte("x"), 0o600), os.WriteFile(onDisk+"/"+useless, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
		all = append(all, queue.Erased{ID: "e_hidden", Name: "hidden", Kind: wire.Folder})
		stay = slices.Insert(stay, 4, "hidden", "hidden/in", useless, "hidden/in/a.jpg.bin")
	}
	said := map[string]error{}
	err = l.Erase(ctx, queue.Erase{Folder: wire.Location{Connection: "c_readable", Path: trash}, Operation: operation, Things: all, Whole: true},
		queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if e := said["docs"]; wire.CodeOf(e) != wire.CodeCannotErase || e == nil || !strings.Contains(e.Error(), "“thesis.doc” in it is not encrypted") || !strings.Contains(e.Error(), "Put “docs” back") {
		t.Errorf("docs: %v", e)
	}
	if said["photos"] != nil || said["empty"] != nil || said["gone"] != nil || wire.CodeOf(said["was a folder"]) != wire.CodeChanged || len(said) != len(all) {
		t.Errorf("it says %+v", said)
	}
	if e := said["hidden"]; runtime.GOOS != "windows" && (wire.CodeOf(e) != wire.CodeCannotErase || !strings.Contains(e.Error(), "“in” has something in it that cannot be shown here")) {
		t.Errorf("hidden: %v", e)
	}
	if got := tree(t, onDisk); !slices.Equal(got, stay) {
		t.Errorf("the trash has %q, want %q", got, stay)
	}
}

// A link that leads nowhere can be of somebody else too, and over SFTP no list has it as an entry.
func TestEraseLeavesDeadLinksOfOthers(t *testing.T) {
	l := newDisk(t).withVaults(t)
	at := wire.Location{Connection: "c_vault", Path: "photos"}
	ours, err := l.Below(t.Context(), wire.Location{Connection: "c_vault", Path: "photos/ours"}, wire.File)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Dir(fullPath(ours.Path))
	if err := errors.Join(os.Mkdir(folder, 0o700), os.Symlink("nowhere", fullPath(ours.Path))); err != nil {
		t.Fatal(err)
	}
	l.own.files = asOverSFTP{l.own.files}
	thing := queue.Erased{ID: "e_1", Name: "photos", Kind: wire.Folder}
	if err := l.stays(t.Context(), at, thing, func(int64) {}); err != nil {
		t.Errorf("with a link of our own: %v", err)
	}
	if err := os.Symlink("nowhere", filepath.Join(folder, "their link")); err != nil {
		t.Fatal(err)
	}
	if err := l.stays(t.Context(), at, thing, func(int64) {}); wire.CodeOf(err) != wire.CodeCannotErase || !strings.Contains(err.Error(), "“their link” in it is not encrypted") {
		t.Errorf("with one of others: %v", err)
	}
}

// asOverSFTP leaves links that lead nowhere out of its lists.
type asOverSFTP struct{ servers }

func (s asOverSFTP) List(ctx context.Context, at wire.Location) (wire.Listing, error) {
	l, err := s.servers.List(ctx, at)
	var shown []wire.Entry
	for _, e := range l.Entries {
		if e.Kind == wire.Link {
			l.Complete, l.Dead = false, append(l.Dead, e.Name)
		} else {
			shown = append(shown, e)
		}
	}
	l.Entries = shown
	return l, err
}

// silent is a server that does not say what is a link.
type silent struct{ servers }

func (silent) IsLink(context.Context, wire.Location, string) (bool, error) { return false, nil }

// Most servers show a link as the folder to which it leads. Only the link goes, so nobody has to look at what is behind it. And with two that
// lead back, a look at everything would never end. What nobody can look into stays, and the others go.
func TestEraseLooksBehindNoLink(t *testing.T) {
	onlyWhereItErases(t)
	d := newDisk(t)
	own := d.withVaults(t).own.files
	isRoot := os.Getuid() == 0 // for whom no folder is closed, also in a namespace
	ctx := t.Context()
	const operation = "2026-01-02_030405_abcdefghijkl"
	if err := errors.Join(os.Mkdir(filepath.Join(d.folder, "linked"), 0o700), os.MkdirAll(filepath.Join(d.folder, "theirs", "in"), 0o700), os.WriteFile(filepath.Join(d.folder, "theirs", "in", "thesis.doc"), nil, 0o600),
		d.connections.Add(store.Connection{ID: "c_follows", Label: "follows", Type: "local", Root: d.folder, Options: map[string]string{"copy_links": "true"}}),
		d.connections.Add(encrypted("c_linked", "fourth", reference("", "c_follows", "linked"), "filename_encryption", "off", "directory_name_encryption", "false"))); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		files servers
		links map[string]string
		stays []string
	}{
		"which the server tells": {own, map[string]string{"back": ".", "up": "../..", "album/back": "..", "album/theirs": "../../../../theirs", "a link": "../../../theirs"},
			[]string{"closed", "closed/in", "closed/in/c.jpg.bin"}},
		"which the server does not tell": {silent{own}, map[string]string{"back": ".", "album/back": "..", "album/again": "..", "album/deep/up": "../.."}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			if isRoot {
				test.stays = nil
			}
			d.files.files = test.files
			l := d.through()
			trash, err := l.TrashFolder(ctx, wire.Location{Connection: "c_linked"}, operation)
			if err != nil {
				t.Fatal(err)
			}
			onDisk := filepath.Join(d.folder, "linked", trash)
			for _, file := range append([]string{"album/a.jpg.bin", "album/deep/b.jpg.bin"}, test.stays[len(test.stays)-min(len(test.stays), 1):]...) {
				if err := errors.Join(os.MkdirAll(filepath.Join(onDisk, filepath.Dir(file)), 0o700), os.WriteFile(filepath.Join(onDisk, file), []byte("x"), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			all, closed := []queue.Erased{{ID: "e_album", Name: "album", Kind: wire.Folder}}, filepath.Join(onDisk, "closed", "in")
			if len(test.stays) > 0 {
				all = append(all, queue.Erased{ID: "e_closed", Name: "closed", Kind: wire.Folder})
				if err := os.Chmod(closed, 0); err != nil {
					t.Fatal(err)
				}
			}
			for link, target := range test.links {
				if err := os.Symlink(target, filepath.Join(onDisk, link)); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(link, "/") {
					all = append(all, queue.Erased{ID: "e_" + link, Name: link}) // nobody knows its kind
				}
			}
			said := map[string]error{}
			err = l.Erase(ctx, queue.Erase{Folder: wire.Location{Connection: "c_linked", Path: trash}, Operation: operation, Things: all, Whole: true},
				queue.Erasing{Gone: func(int64) {}, Ended: func(name string, _ bool, err error) { said[name] = err }, Link: func(string, string) error { return nil }})
			if len(test.stays) > 0 {
				if err := os.Chmod(closed, 0o700); err != nil {
					t.Error(err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, thing := range all {
				if err, hasEnded := said[thing.Name]; !hasEnded || (err != nil) != (thing.Name == "closed") {
					t.Errorf("%s: %v, %v", thing.Name, hasEnded, err)
				}
			}
			if err := said["closed"]; len(test.stays) > 0 && wire.CodeOf(err) != wire.CodeRemoteDenied {
				t.Errorf("the closed one: %v", err)
			}
			if got := tree(t, onDisk); !slices.Equal(got, test.stays) {
				t.Errorf("the trash has %q, want %q", got, test.stays)
			}
			if err := os.RemoveAll(filepath.Join(onDisk, "closed")); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(d.folder, "theirs", "in", "thesis.doc")); err != nil {
		t.Error(err)
	}
}

// In a bucket with versions, what is in the trash is only hidden. So the queue says what was in a folder, with the keys of the server.
func TestHiddenThingsOfOthers(t *testing.T) {
	l := newDisk(t).withVaults(t)
	key := func(path string, kind wire.EntryKind) string { // as c_vault writes it
		p, err := l.Below(t.Context(), wire.Location{Connection: "c_vault", Path: path}, kind)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(p.Path, p.Base+"/")
	}
	album, photo := key("photos/album", wire.Folder), key("photos/album/in/a.jpg", wire.File)
	inAlbum := strings.TrimPrefix(photo, album) // the queue keeps what comes after the key of the folder, so each begins with a slash
	for name, test := range map[string]struct {
		connection string
		keys       []string
		want       string
	}{
		"only ours":              {"c_readable", []string{"/", "/a.jpg.bin", "/in/", "/in/b.jpg.bin", "/.filebridge-trash/2026-01-02_030405_abcdefghijkl/c.jpg", "/in/.DS_Store", "/fb-abcdefghijklmnopqrstuvwx23.partial"}, ""},
		"a file of others":       {"c_readable", []string{"/a.jpg.bin", "/in/deep/thesis.doc"}, "thesis.doc"},
		"no name at all":         {"c_readable", []string{"/a.jpg.bin", "/in//b.jpg.bin"}, "in//b.jpg.bin"},
		"encrypted names":        {"c_vault", []string{"/", inAlbum}, ""},
		"beside a plain one":     {"c_vault", []string{inAlbum, "/notes.txt"}, "notes.txt"},
		"in a folder of others":  {"c_vault", []string{inAlbum, "/their album" + inAlbum}, "their album"},
		"in many parts of a row": {"c_vault", append(slices.Repeat([]string{inAlbum}, 25), "/last.txt"), "last.txt"},
	} {
		known := func(part int) (objects []queue.Object, err error) { // ten in a part
			for i := part * 10; i < min(len(test.keys), part*10+10); i++ {
				objects = append(objects, queue.Object{Name: test.keys[i]})
			}
			return objects, nil
		}
		thing := queue.Erased{ID: "e_1", Name: "album", Kind: wire.Folder, Hidden: &queue.Hidden{Path: "photos/album", Known: known}}
		err := l.stays(t.Context(), wire.Location{Connection: test.connection, Path: "photos/.filebridge-trash/op/album"}, thing, func(int64) {})
		if isRefused := wire.CodeOf(err) == wire.CodeCannotErase; isRefused != (test.want != "") || isRefused && !strings.Contains(err.Error(), ": “"+test.want+"” in it is not encrypted") {
			t.Errorf("%s: %v", name, err)
		}
	}
	thing := queue.Erased{ID: "e_1", Name: "album", Kind: wire.Folder, Hidden: &queue.Hidden{Path: "photos/album", Known: func(int) ([]queue.Object, error) { return nil, errors.New("no database") }}}
	if err := l.stays(t.Context(), wire.Location{Connection: "c_vault", Path: "photos/.filebridge-trash/op/album"}, thing, func(int64) {}); err == nil || err.Error() != "no database" {
		t.Errorf("got %v", err)
	}
}

// tree returns what is in a folder of this computer.
func tree(t *testing.T, folder string) (all []string) {
	t.Helper()
	err := filepath.WalkDir(folder, func(path string, _ os.DirEntry, err error) error {
		if path != folder {
			all = append(all, filepath.ToSlash(strings.TrimPrefix(path, folder+string(filepath.Separator))))
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return all
}

func TestNamesThatDoNotFit(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	ctx := t.Context()
	long := strings.Repeat("ab", 72) // 256 bytes when it is encrypted, and disks take 255
	for id, want := range map[string]int{"c_vault": 143, "c_inner": 79, "c_readable": 251, wire.LocalID: 0} {
		if got := l.Room(wire.Location{Connection: id, Path: "docs"}).Longest; got != want {
			t.Errorf("a volume of %s hears that names can have %d bytes, not %d", id, got, want)
		}
	}
	in := func(path string) wire.Location { return wire.Location{Connection: "c_vault", Path: path} }
	from := at(filepath.Join(d.folder, "docs", "a.txt"))
	if _, err := copies(t, l, from, in("short")); err != nil {
		t.Fatal(err)
	}
	if _, err := copies(t, l, from, in(long[1:])); err != nil {
		t.Errorf("a name that just fits: %v", err)
	}
	before := tree(t, filepath.Join(d.folder, "vault"))
	_, upload := copies(t, l, from, in(long))
	_, file := l.NewFile(ctx, in(long), nil)
	for what, err := range map[string]error{"a copy": upload, "a new file": file, "a new folder": l.MakeFolder(ctx, in(long)), "a move": l.Move(ctx, moveOf(in("short"), in(long), false, false))} {
		e, ok := errors.AsType[*wire.Error](err)
		if !ok || e.Code != wire.CodeBadRequest || !strings.Contains(e.Message, "too long for an encrypted folder: encrypted it has 256 bytes") || !strings.Contains(e.Message, "Up to 143 letters") {
			t.Errorf("%s: %v", what, err)
		}
	}
	// Before a program saves a file, the volume has to hear it. With readable names, that of a file has an ending at the server.
	for name, isLong := range map[string]bool{"c_vault " + long[2:]: false, "c_vault " + long: true, "c_readable " + strings.Repeat("n", 251): false, "c_readable " + strings.Repeat("n", 252): true} {
		connection, name, _ := strings.Cut(name, " ")
		if _, err := l.Look(ctx, wire.Location{Connection: connection, Path: name}); err == nil || errors.Is(err, syscall.ENAMETOOLONG) != isLong {
			t.Errorf("a look for %d letters in %s: %v", len(name), connection, err)
		}
	}
	// A folder has no ending there, so it can have a name that no file can have. A volume asks for it before it sends what is beside it.
	real := d.files.files
	for what, server := range map[string]servers{"disk": real, "server": blind{real, func(string) error { return wire.Errorf(wire.CodeRemoteError, "Bad message") }}} {
		d.files.files = server
		folder := wire.Location{Connection: "c_readable", Path: strings.Repeat(what[:1], 252)}
		if err := l.MakeFolder(ctx, folder); err != nil {
			t.Errorf("a %s, a folder: %v", what, err)
		}
		if e, err := l.Look(ctx, folder); err != nil || e.Kind != wire.Folder {
			t.Errorf("a %s shows %+v, %v", what, e, err)
		}
		if isThere, err := l.Has(ctx, folder); err != nil || !isThere {
			t.Errorf("a %s has the folder: %t, %v", what, isThere, err)
		}
	}
	// The source of a copy has its name at the server already, so there this answer is about something else.
	d.files.files = refusing{real, wire.Errorf(wire.CodeRemoteError, `sftp: "Bad message"`)}
	if _, err := copies(t, l, in(long[1:]), at(filepath.Join(d.folder, "docs", "out"))); wire.CodeOf(err) != wire.CodeRemoteError || strings.Contains(fmt.Sprint(err), "too long") {
		t.Errorf("a copy of a file with a long name: %v", err)
	}
	d.files.files = real
	// Nobody could tell it from what an upload has left there.
	unfinished := "fb-" + strings.Repeat("a1", 13) + ".partial"
	_, upload = copies(t, l, from, in(unfinished))
	for what, err := range map[string]error{"a copy": upload, "a folder": l.MakeFolder(ctx, in(unfinished))} {
		if wire.CodeOf(err) != wire.CodeBadRequest || err == nil || !strings.Contains(err.Error(), "the name of an unfinished copy") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if after := tree(t, filepath.Join(d.folder, "vault")); !slices.Equal(before, after) {
		t.Errorf("the server has %q, want %q", after, before)
	}
}

// A number goes into the name that the user knows. At the server it would make a name of it that no password opens.
func TestNumberInAnEncryptedName(t *testing.T) {
	l := newDisk(t).withVaults(t)
	for _, c := range []struct {
		connection, name, want string
		room                   int // for the name at the server
	}{
		{"c_vault", "letter.txt", "letter (2).txt", 1000},
		{"c_vault", "letter-12.txt", "letter- (2).txt", 26}, // it would be longer there with one more
		{"c_vault", strings.Repeat("n", 139) + ".txt", strings.Repeat("n", 135) + " (2).txt", 1000},
		{"c_inner", strings.Repeat("n", 75) + ".txt", strings.Repeat("n", 71) + " (2).txt", 1000},
		{"c_readable", "letter.txt", "letter (2).txt", 1000},
	} {
		stored := func(name string, kind wire.EntryKind) string {
			p, err := l.Below(t.Context(), wire.Location{Connection: c.connection, Path: "docs/" + name}, kind)
			if err != nil {
				t.Fatal(err)
			}
			return lastName(p.Path)
		}
		docs, err := l.Below(t.Context(), wire.Location{Connection: c.connection, Path: "docs"}, wire.Folder)
		if err != nil {
			t.Fatal(err)
		}
		wantFile, wantFolder := stored(c.want, wire.File), stored(c.want, wire.Folder)
		if wantFolder == wantFile {
			wantFolder = ""
		}
		fits := func(name string) bool { return len(name) <= c.room }
		if file, folder, err := l.beside(t.Context(), docs, stored(c.name, wire.File), 2, fits); file != wantFile || folder != wantFolder || err != nil {
			t.Errorf("%s in %s: got %q and %q (%v), want %q and %q", c.name, c.connection, file, folder, err, wantFile, wantFolder)
		}
		if file, _, err := l.beside(t.Context(), docs, "of somebody else.txt", 2, fits); file != "" || err != nil {
			t.Errorf("a file of somebody else in %s gets the name %q (%v)", c.connection, file, err)
		}
		if folder := docs.FolderOf(wantFile); folder != wantFolder {
			t.Errorf("a folder with the name of %s in %s is %q, want %q", c.want, c.connection, folder, wantFolder)
		}
		if folder := docs.FolderOf("of somebody else.txt"); folder != "" {
			t.Errorf("a folder with the name of a file of somebody else in %s is %q", c.connection, folder)
		}
	}
}

// another is what rcl does if somebody enters another password while it finds out whether the one before fits.
type another struct {
	looks
	enters func()
}

func (a another) MayChange(context.Context, wire.Location, bool) error { a.enters(); return nil }

// Before the first request, the queue has to hear that nothing has happened, or it would look for the end of what has never begun. A later
// call says nothing about the ones before. And what is not there is looked for by the queue itself.
func TestCallsThatHaveNotBegun(t *testing.T) {
	d := newDisk(t).withLenses(t)
	r := &recorder{t: t}
	d.files.files = r
	if err := d.connections.Add(encrypted("c_sealed", "first", reference("", "c_server", "sealed"))); err != nil {
		t.Fatal(err)
	}
	wrong, unsure, fits := newThrough(d.files, r, d.runtime), newThrough(d.files, r, d.runtime), newThrough(d.files, r, d.runtime)
	wrong.looks, fits.looks = wrongPassword{d.runtime, wire.Errorf(wire.CodeWrongPassword, "wrong")}, anyPassword{d.runtime}
	unsure.looks = wrongPassword{d.runtime, wire.Errorf(wire.CodeRemoteError, "no list")}
	moves := func(l *through, connection, from, to string, again bool) (isRefused bool, err error) {
		err = l.Move(t.Context(), queue.Move{Item: "m", Connection: connection, From: from, To: to, Kind: wire.File, Again: again})
		refused, isRefused := errors.AsType[*queue.Refused](err)
		if isRefused && refused.Unsent == refused.Lasting { // the next try can have another answer, but for what lasts
			t.Errorf("%s to %s: %+v", from, to, refused)
		}
		return isRefused, err
	}
	for what, test := range map[string]struct {
		l                    *through
		connection, from, to string
		code                 wire.Code
		isRefused            bool
	}{
		"a wrong password":     {wrong, "c_sealed", "a", "b", wire.CodeWrongPassword, true},
		"no answer":            {unsure, "c_sealed", "a", "b", wire.CodeRemoteError, true},
		"a name with an end":   {fits, "c_sealed", "a", "-v2026-01-02-030405-678.txt", wire.CodeBadRequest, true},
		"beside the parts":     {fits, "c_side", "mine/a", "none", wire.CodePathNotFound, false},
		"between two of them":  {fits, "c_side", "mine/a", "music/a", wire.CodeCannotMove, true},
		"through a read union": {fits, "c_in", "a", "b", wire.CodeCannotWrite, true},
	} {
		if isRefused, err := moves(test.l, test.connection, test.from, test.to, false); wire.CodeOf(err) != test.code || isRefused != test.isRefused {
			t.Errorf("%s: %v, refused: %v", what, err, isRefused)
		}
	}
	if isRefused, err := moves(wrong, "c_sealed", "a", "b", true); wire.CodeOf(err) != wire.CodeWrongPassword || isRefused {
		t.Errorf("once more: %v, refused: %v", err, isRefused)
	}
	for connection, isLasting := range map[string]bool{"c_sealed": false, "c_in": true} { // another password can be entered
		u := queue.Upload{Item: "m", Source: wire.Location{Connection: wire.LocalID, Path: "a"}, Target: wire.Location{Connection: connection, Path: "a"}}
		_, sent := wrong.Upload(t.Context(), u, func(queue.Progress) {})
		for what, err := range map[string]error{"a copy": sent, "a marker": wrong.Mark(t.Context(), u)} {
			if refused, ok := errors.AsType[*queue.Refused](err); !ok || refused.Lasting != isLasting {
				t.Errorf("%s to %s: %v", what, connection, err)
			}
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("a server was asked: %q", r.calls)
	}
}

// unsized is a service that says for no object how large it is.
type unsized struct{ *recorder }

func (unsized) Relocate(_ context.Context, _ queue.Relocation, on queue.Relocating) error {
	return errors.Join(on.Save(0, []queue.Object{{ETag: `"1"`, Unsized: true}}), on.Counted(queue.Counted{Kind: wire.File, Objects: 1}))
}

// Nobody knows how large such a file is. That is not 0, which an empty file has: then another one would be in the trash when that goes for good.
func TestDeletionOfASealedFileWithoutASize(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	d.files.files, l.looks = unsized{&recorder{t: t}}, anyPassword{d.runtime}
	var saved []queue.Object
	var counted queue.Counted
	err := l.Relocate(t.Context(), queue.Relocation{ID: "r", Connection: "c_vault", Way: wire.WayVersions, From: "a.txt"}, queue.Relocating{
		Save:    func(_ int, list []queue.Object) error { saved = list; return nil },
		Counted: func(c queue.Counted) error { counted = c; return nil },
	})
	if err != nil || counted.Bytes != -1 || len(saved) != 1 || !saved[0].Unsized || saved[0].Plain == nil || *saved[0].Plain != -1 {
		t.Errorf("got %v, %+v and %+v", err, counted, saved)
	}
}

// hides is a bucket that has perhaps only hidden what somebody has deleted, and that lets nobody see its versions.
type hides struct{ *recorder }

func (hides) Erase(_ context.Context, e queue.Erase, on queue.Erasing) error {
	for _, thing := range e.Things {
		on.Ended(thing.Name, thing.CanBeHidden, wire.Errorf(wire.CodeCannotErase, "nobody may list the versions"))
	}
	return nil
}

// What a bucket has perhaps only hidden is known by its name at the server, and the next call has to hear of it.
func TestEraseOfWhatIsPerhapsHidden(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	d.files.files, l.looks = hides{&recorder{t: t}}, anyPassword{d.runtime}
	var said []string
	err := l.Erase(t.Context(), queue.Erase{Folder: wire.Location{Connection: "c_vault", Path: "trash"}, Things: []queue.Erased{
		{ID: "e_1", Name: "a.txt", Kind: wire.File, Size: new(int64(3)), CanBeHidden: true}, {ID: "e_2", Name: "b.txt", Kind: wire.File},
	}}, queue.Erasing{Gone: func(int64) {}, Ended: func(name string, partly bool, err error) {
		said = append(said, fmt.Sprintf("%s %v %s", name, partly, wire.CodeOf(err)))
	}})
	if want := []string{"a.txt true cannot_erase", "b.txt false cannot_erase"}; err != nil || !slices.Equal(said, want) {
		t.Errorf("got %v and %q, want %q", err, said, want)
	}
}

// Only the password that stays may write something.
func TestPasswordChangesBeforeTheFirstFile(t *testing.T) {
	d := newDisk(t)
	d.files.files = withDrives(transfer.New(d.runtime), d.runtime)
	l := d.through()
	from := at(filepath.Join(d.folder, "docs", "a.txt"))
	hidden, readable := filepath.Join(d.folder, "hidden"), filepath.Join(d.folder, "readable")
	if err := errors.Join(os.WriteFile(fullPath(from.Path), []byte("some text"), 0o600), os.Mkdir(hidden, 0o700), os.Mkdir(readable, 0o700),
		d.connections.Add(encrypted("c_hidden", "first", reference("", wire.LocalID, inBuiltIn(hidden)))),
		d.connections.Add(encrypted("c_readable", "first", reference("", wire.LocalID, inBuiltIn(readable)), "filename_encryption", "off", "directory_name_encryption", "false"))); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"c_hidden", "c_readable"} {
		in := func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
		enters := func() {
			i++
			if err := d.connections.SetOption(id, "password", testvault.Hidden(fmt.Sprintf("password %d", i))); err != nil {
				t.Fatal(err)
			}
		}
		for name, do := range map[string]func(path string) error{
			"a copy":       func(path string) error { _, err := copies(t, l, from, in(path)); return err },
			"a new file":   func(path string) error { _, err := l.NewFile(t.Context(), in(path), nil); return err },
			"a new folder": func(path string) error { return l.MakeFolder(t.Context(), in(path)) },
			"a marker": func(path string) error { // in a folder that somebody has made with the right password
				return l.Mark(t.Context(), queue.Upload{Item: "m", Target: in(path + "/fb-abcdefghijklmnopqrstuvwx23.partial")})
			},
		} {
			l.looks = another{d.runtime, sync.OnceFunc(func() {
				if enters(); name == "a marker" {
					if p, err := l.Below(t.Context(), in(name), wire.Folder); err != nil || os.Mkdir(fullPath(p.Path), 0o700) != nil {
						t.Fatalf("no folder %+v: %v", p, err)
					}
				}
			})}
			if err := do(name); err != nil {
				t.Errorf("%s: %s: %v", id, name, err)
			}
			e, err := l.Look(t.Context(), in(name))
			if err != nil {
				t.Errorf("%s: %s is not there with the password that has stayed: %v", id, name, err)
			} else if text, _, err := l.Whole(t.Context(), in(name), 100); e.Kind == wire.File && (err != nil || len(text) != int(*e.Size)) {
				t.Errorf("%s: %s: got %q, %v", id, name, text, err)
			}
		}
	}
}

// If the folder of an encrypted one was moved or its disk is not there, nothing new gets there, and nobody makes it anew.
func TestFolderOfAVaultIsGone(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	base := filepath.Join(d.folder, "vault")
	if err := os.Rename(base, base+" moved"); err != nil {
		t.Fatal(err)
	}
	from := at(filepath.Join(d.folder, "docs", "a.txt"))
	for _, id := range []string{"c_vault", "c_inner"} {
		in := func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
		_, upload := copies(t, l, from, in("x"))
		_, deep := copies(t, l, from, in("x/y"))
		_, file := l.NewFile(t.Context(), in("x"), nil)
		_, trash := l.TrashFolder(t.Context(), in(""), "t")
		for what, err := range map[string]error{"a copy": upload, "a copy into a folder": deep, "a new file": file, "a new folder": l.MakeFolder(t.Context(), in("x/y")), "its root": l.MakeFolder(t.Context(), in("")), "a trash": trash} {
			if wire.CodeOf(err) != wire.CodePathNotFound || err == nil {
				t.Errorf("%s: %s: %v", id, what, err)
			}
		}
	}
	if _, err := os.Lstat(base); err == nil {
		t.Error("the folder is there again")
	}
}

// Names that everybody can read could lead to the places of the engine.
func TestOwnFilesThroughAVault(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	for _, c := range []store.Connection{
		encrypted("c_open", "first", reference("", wire.LocalID, inBuiltIn(d.home)), "filename_encryption", "off", "suffix", "none"),
		{ID: "c_far", Label: "far", Type: "hasher", BuildsOn: []wire.Reference{reference("", "c_open", "")}},
	} {
		c.Settled = true // so nobody looks at the files there first
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	ctx, fine := t.Context(), at(filepath.Join(d.folder, "docs", "a.txt"))
	for _, own := range []wire.Location{{Connection: "c_open", Path: ".config/filebridge/connections.sealed"}, {Connection: "c_far", Path: ".config/filebridge/connections.sealed"}, {Connection: "c_open", Path: "docs/../.config/filebridge/x"}} {
		_, from := l.Upload(ctx, queue.Upload{Item: "i", Source: own, Target: fine, Seen: wire.Entry{Size: new(int64(0))}}, nil)
		_, to := l.Upload(ctx, queue.Upload{Item: "i", Source: fine, Target: own, Seen: wire.Entry{Size: new(int64(0))}}, nil)
		_, _, open := l.Open(ctx, own, wire.Entry{Size: new(int64(0))}, 0)
		_, _, whole := l.Whole(ctx, own, 100)
		_, sum := l.SHA256(ctx, own, wire.Entry{Size: new(int64(0))})
		for what, err := range map[string]error{"Upload from": from, "Upload to": to, "Open": open, "Whole": whole, "SHA256": sum, "MakeFolder": l.MakeFolder(ctx, own),
			"Move": l.Move(ctx, moveOf(own, wire.Location{Connection: own.Connection, Path: "docs/x"}, false, false)), "refused": l.refused(ctx, "sources", own.Connection, []string{own.Path}, false)} {
			if what == "refused" && strings.Contains(own.Path, "..") { // whoever makes the request has said so before
				continue
			}
			if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
				t.Errorf("%s %+v: %v", what, own, err)
			}
		}
	}
}

// If the engine refuses something in an encrypted folder on this computer, it names what the user knows, and not how that is called on the disk.
func TestRefusalInAVault(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	if err := l.MakeFolder(t.Context(), wire.Location{Connection: "c_vault", Path: "papers/deep"}); err != nil {
		t.Fatal(err)
	}
	p, err := l.Below(t.Context(), wire.Location{Connection: "c_vault", Path: "papers"}, wire.Folder)
	if err != nil {
		t.Fatal(err)
	}
	d.places = append(d.places, fullPath(p.Path)+"/of the engine")
	err = l.refused(t.Context(), "sources", "c_vault", []string{"letter.txt", "papers"}, false)
	wantField(t, "papers", err, wire.CodeBadRequest, "sources", `"papers" cannot be moved or deleted`)
	if strings.Contains(fmt.Sprint(err), lastName(p.Path)) {
		t.Errorf("it says how the folder is called on the disk: %v", err)
	}
}

// With a wrong password nothing at the server changes, whatever is asked, and nobody hears that something is not there. Everything names the
// folder whose password it is.
func TestVaultWithAWrongPassword(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	ctx := t.Context()
	from := at(filepath.Join(d.folder, "docs", "a.txt"))
	if err := os.WriteFile(fullPath(from.Path), []byte("some text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.MakeFolder(ctx, wire.Location{Connection: "c_vault", Path: "in"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if _, err := copies(t, l, from, wire.Location{Connection: "c_vault", Path: "in/" + name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []store.Connection{encrypted("c_wrong", "another one", reference("", wire.LocalID, inBuiltIn(d.folder)+"/vault")), {ID: "c_behind", Label: "behind", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_wrong", "")}}} {
		if err := d.connections.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	before := tree(t, filepath.Join(d.folder, "vault"))
	saysNothing := []string{"Names", "Store", "Space", "MayWrite", "Discard", "HasFolder", "Size", "CanMove", "TimeStep", "SetsTimes"} // of what is in a folder
	for _, id := range []string{"c_wrong", "c_behind"} {
		all := every(t, l, id, "in")
		all["Replace"] = func() (string, error) {
			at := wire.Location{Connection: id, Path: "in/b"}
			_, err := l.Replace(ctx, queue.Upload{Item: "i", Source: from, Target: at}, queue.Receipt{}, queue.Old{Place: "in/.filebridge-trash/t/b"})
			return "", err
		}
		all["a list of all"] = func() (string, error) { _, err := l.List(ctx, wire.Location{Connection: id}); return "", err }
		for name, call := range all {
			_, err := call()
			if slices.Contains(saysNothing, name) {
				continue
			}
			if about, ok := errors.AsType[*queue.ConnectionError](err); !ok || about.Connection != "c_wrong" || wire.CodeOf(err) != wire.CodeWrongPassword {
				t.Errorf("%s in %s: %v", name, id, err)
			}
		}
	}
	if after := tree(t, filepath.Join(d.folder, "vault")); !slices.Equal(before, after) {
		t.Errorf("the server has %q, want %q", after, before)
	}
}

// shortNamed is a disk of Windows that has given a second name to a folder. No list shows that.
type shortNamed struct{ servers }

func (s shortNamed) Look(ctx context.Context, at wire.Location) (wire.Entry, error) {
	if lastName(at.Path) == "LONGFO~1" {
		return wire.Entry{}, wire.Errorf(wire.CodeBadRequest, "%w", names.ShortName{Name: "LONGFO~1", Long: "long folder"})
	}
	return s.servers.Look(ctx, at)
}

// With readable names, a file and a folder with one name have two at the server. If one of these is only the short name of something else, the
// other one is free, and what is there is found.
func TestFileWithTheShortNameOfAFolder(t *testing.T) {
	d := newDisk(t)
	l := d.withVaults(t)
	d.files.files = shortNamed{d.files.files}
	at := wire.Location{Connection: "c_readable", Path: "LONGFO~1"}
	if _, err := l.Look(t.Context(), at); !lens.IsShort(err) {
		t.Errorf("before the file is there: %v", err)
	}
	if e, err := l.NewFile(t.Context(), at, nil); err != nil || e.Path != at.Path {
		t.Errorf("a new file: %+v, %v", e, err)
	}
	if e, err := l.Look(t.Context(), at); err != nil || e.Kind != wire.File || e.Path != at.Path {
		t.Errorf("the file: %+v, %v", e, err)
	}
	if err := l.CanMove(t.Context(), at, ""); err != nil {
		t.Errorf("a move of it: %v", err)
	}
}
