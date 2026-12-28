//go:build unix

package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Programs work in an encrypted folder like in every other one, and the server sees nothing of what they save, and no name.
func TestProgramsInAVault(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/secret")
	if err := n.store.Add(encrypted("c_vault", "first", reference("", "c_nas", "secret"))); err != nil {
		t.Fatal(err)
	}
	made, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_vault", Name: "Vault"})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), made.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, w, by := t.Context(), n.front.view.(volume.Writable), volume.Program{PID: 1, Start: time.Now()}

	// opened returns what the server has, as it is without the encryption.
	opened := func(path string) (string, bool) {
		p, err := n.files.Below(ctx, wire.Location{Connection: "c_vault", Path: path}, wire.File)
		if err != nil {
			t.Fatal(err)
		}
		stored, isThere := n.server.ReadFile("/" + p.Path)
		if !isThere {
			return "", false
		}
		in, err := p.Open(strings.NewReader(stored))
		if err != nil {
			t.Fatalf("%s has %d bytes at the server: %v", path, len(stored), err)
		}
		plain, err := io.ReadAll(in)
		if err != nil {
			t.Fatal(err)
		}
		return string(plain), true
	}
	arrives := func(path, want string) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			got, isThere := opened(path)
			if isThere && got == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s has %d bytes at the server (%v), want %d; %s", path, len(got), isThere, len(want), n.log.text.String())
			}
		}
	}
	save := func(f volume.File, text string) {
		t.Helper()
		_, _, err := f.Write(ctx, []byte(text), 0)
		if err := errors.Join(err, f.Flush(), f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	node := func(name string) volume.Node {
		t.Helper()
		found, err := w.Look(ctx, w.Root(), name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return found
	}

	versions := []string{textOf(200_000), textOf(100_000), textOf(100_000)}
	f, err := w.Create(ctx, w.Root(), "report.odt", volume.Access{Write: true}, by)
	if err != nil {
		t.Fatal(err)
	}
	save(f, versions[0])
	arrives("report.odt", versions[0])
	for _, text := range versions[1:] { // each one replaces what the one before it has left there
		f, err := w.OpenFor(ctx, node("report.odt"), volume.Access{Write: true, Empty: true}, by)
		if err != nil {
			t.Fatal(err)
		}
		save(f, text)
		arrives("report.odt", text)
	}
	if f, err = w.Create(ctx, w.Root(), "empty", volume.Access{Write: true}, by); err != nil {
		t.Fatal(err)
	} else if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	arrives("empty", "")
	folder, err := w.MakeFolder(ctx, w.Root(), "old papers", 0o755, by)
	if err == nil {
		err = w.Rename(ctx, w.Root(), "report.odt", folder, "2026.odt", false, by)
	}
	if err != nil {
		t.Fatal(err)
	}
	arrives("old papers/2026.odt", versions[2])

	// What somebody has put there with another connection is read like everything else.
	big := textOf(1_500_000)
	p, err := n.files.Below(ctx, wire.Location{Connection: "c_vault", Path: "old papers/film.mkv"}, wire.File)
	if err != nil {
		t.Fatal(err)
	}
	n.server.WriteFile("/"+p.Path, string(sealedAt(t, p, big)))
	var film volume.Node
	for end := time.Now().Add(60 * time.Second); film.Size != int64(len(big)); time.Sleep(10 * time.Millisecond) {
		if film, err = w.Look(ctx, folder, "film.mkv"); time.Now().After(end) {
			t.Fatalf("the film is %+v, %v", film, err)
		}
	}
	r, err := w.OpenFor(ctx, film, volume.Access{}, by)
	if err != nil {
		t.Fatal(err)
	}
	for range 40 {
		from := rand.IntN(len(big))
		part := make([]byte, min(1+rand.IntN(200_000), len(big)-from))
		if got, err := r.ReadAt(ctx, part, int64(from)); got != len(part) || err != nil && err != io.EOF || !bytes.Equal(part, []byte(big[from:from+len(part)])) {
			t.Fatalf("%d bytes from %d on: got %d, %v", len(part), from, got, err)
		}
	}
	if err := r.Close(); err != nil {
		t.Error(err)
	}
	if err := w.Remove(ctx, folder, "2026.odt", by); err != nil {
		t.Error(err)
	}

	all := n.server.Tree("/secret")
	deleted := 0
	for path, content := range all {
		for _, name := range []string{"report", "2026.odt", "empty", "old papers", "film.mkv"} { // a short one can be there by chance
			if strings.Contains(path, name) {
				t.Errorf("the server can read the name %s", path)
			}
		}
		for _, text := range append(versions, big) {
			if strings.Contains(content, text[:40]) {
				t.Errorf("the server can read what is in %s", path)
			}
		}
		if strings.Contains(path, ".partial") {
			t.Errorf("%s is left", path)
		}
		if strings.Contains(path, ".filebridge-trash/") && content != "" {
			deleted++
		}
	}
	if deleted != 3 { // two old versions and the deleted file
		t.Errorf("there are %d files in the trash: %d in all", deleted, len(all))
	}
}

// waitingSteps are those of a queue whose server has not answered yet.
type waitingSteps struct {
	volume.Steps
	begun chan struct{}
	goOn  chan struct{}
}

func (s waitingSteps) Trash(context.Context, string, changes.Thing) error {
	s.begun <- struct{}{}
	<-s.goOn
	return nil
}

func (s waitingSteps) Move(ctx context.Context, volume string, what changes.Thing, _ wire.Location) error {
	return s.Trash(ctx, volume, what)
}

// Somebody has typed a wrong password for an encrypted folder, and checks it. Everything else at its server goes on, and what waits for the
// folder can say why.
func TestCheckOfAVaultWithAWrongPassword(t *testing.T) {
	n := newShownNAS(t)
	key, err := testvault.New("the right one", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	n.server.Mkdir("/secret")
	for _, name := range []string{"one.txt", "two.txt"} {
		sealed, err := key.Seal([]byte(name))
		if err != nil {
			t.Fatal(err)
		}
		n.server.WriteFile("/secret/"+key.Name(name, false), string(sealed))
	}
	if err := errors.Join(
		n.store.Add(encrypted("c_vault", "a wrong one", reference("", "c_nas", "secret"))),
		n.store.Add(store.Connection{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_vault", "")}}),
	); err != nil {
		t.Fatal(err)
	}
	for _, checked := range []string{"c_vault", "c_alias"} {
		if _, err := n.Check(t.Context(), checked); wire.CodeOf(err) != wire.CodeWrongPassword {
			t.Fatalf("a check of %s: %v", checked, err)
		}
		if shut := n.queue.Shut(wire.Location{Connection: "c_nas"}); shut != nil {
			t.Errorf("after a check of %s, the server waits: %+v", checked, shut)
		}
		if shut := n.queue.Shut(wire.Location{Connection: checked}); shut == nil || shut.Code != wire.CodeWrongPassword {
			t.Errorf("after a check of %s, nobody knows that its password is wrong: %+v", checked, shut)
		}
	}
	if now, err := n.Volumes().Get(t.Context(), n.volume.ID); err != nil || now.State != wire.VolumeOn {
		t.Errorf("the volume of the server is %+v, %v", now, err)
	}
}

// The page checks something that is built on a server, and the server itself right before or behind it. All of that signs in there, and so does a
// mounted folder of the server behind that one. A wrong password still goes out once.
func TestCheckOfWhatIsBuiltOnOneServer(t *testing.T) {
	door := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}, Forward: func(address string) (string, error) { return address, nil }})
	n := newShownNAS(t)
	jump, behind, v := n.mountsBehind(t, door, "sftp")
	door.Mkdir("/secret")
	for _, c := range []store.Connection{
		encrypted("c_vault", "first", reference("", jump, "secret")),
		{ID: "c_both", Label: "Both", Type: "union", BuildsOn: []wire.Reference{reference("", behind, "docs"), reference("", behind, "docs/more")}},
	} {
		if err := n.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	types := func(id, password string) {
		t.Helper()
		if _, err := n.Update(t.Context(), id, newSecret(n, id, map[string]string{"pass": password})); err != nil {
			t.Fatal(err)
		}
	}
	try := func(server *testssh.Server, typed string, checked ...string) {
		t.Helper()
		before, right := server.WrongPasswords(), "another-password-4711"
		server.SetPassword(right)
		types(typed, "wrong-password-4711")
		for _, id := range checked {
			if _, err := n.Check(t.Context(), id); wire.CodeOf(err) != wire.CodeRemoteAuthFailed {
				t.Errorf("a check of %s: %v", id, err)
			}
		}
		if sent := server.WrongPasswords() - before; sent != 1 {
			t.Errorf("a wrong password of %s, and then checks of %q: it was sent %d times", typed, checked, sent)
		}
		types(typed, right)
		for _, id := range checked {
			if _, err := n.Check(t.Context(), id); err != nil {
				t.Errorf("%s with the right password: %v", id, err)
			}
		}
	}
	for range 4 { // which of the two asks first is up to chance
		try(door, jump, "c_vault", jump)
	}
	if _, err := n.Volumes().Unmount(t.Context(), v.ID, false); err != nil {
		t.Fatal(err)
	}
	try(n.server, behind, behind, "c_both")
	try(n.server, behind, "c_both", behind)
}

// The page checks an encrypted folder and its server at the same time, and something waits for the server. That the server works is no new
// sign-in, so the check of the folder does not end early: it still says how things are deleted there.
func TestCheckBesideGoodNews(t *testing.T) {
	var waits atomic.Bool
	hasBegun, goesOn := make(chan struct{}), make(chan struct{})
	n := newShownServer(t, testssh.Config{OnList: func(path string) {
		if strings.Contains(path, "secret") && waits.CompareAndSwap(true, false) {
			close(hasBegun)
			<-goesOn
		}
	}})
	n.server.Mkdir("/secret")
	if err := n.store.Add(encrypted("c_vault", "first", reference("", "c_nas", "secret"))); err != nil {
		t.Fatal(err)
	}
	if check, err := n.Check(t.Context(), "c_vault"); err != nil || check.Trash != wire.WayFolder {
		t.Fatalf("before: %+v, %v", check, err)
	}
	n.queue.Past("c_nas")(wire.Errorf(wire.CodeTrustRequired, "another key"))
	if n.queue.Shut(wire.Location{Connection: "c_nas"}) == nil {
		t.Fatal("the gate of the server is open")
	}
	waits.Store(true)
	checked := make(chan wire.Check, 1)
	go func() {
		check, err := n.Check(t.Context(), "c_vault")
		if err != nil {
			t.Error(err)
		}
		checked <- check
	}()
	<-hasBegun
	if _, err := n.Check(t.Context(), "c_nas"); err != nil {
		t.Error(err)
	}
	close(goesOn)
	if check := <-checked; check.Trash != wire.WayFolder {
		t.Errorf("the check has ended early: %+v", check)
	}
}

// The user types a wrong password for a server, or for the one on the way to it. The page and a program ask for an encrypted folder there, for
// the server and for the one on the way, in any order. It is sent once, and each of them hears whose password it is.
func TestCheckOfAVaultBehindTwoServers(t *testing.T) {
	for _, wrongAt := range []string{"door", "behind"} {
		for _, mounted := range []string{"", "vault", "behind"} {
			for _, order := range [][]string{{"vault", "behind", "door"}, {"door", "vault", "behind"}, {"behind", "vault", "door"}} {
				t.Run(fmt.Sprintf("wrong at %s, mounted %s, %v", wrongAt, cmp.Or(mounted, "nothing"), order), func(t *testing.T) {
					door := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{testssh.NewKey(t, ssh.KeyAlgoED25519)}, Forward: func(address string) (string, error) { return address, nil }})
					n := newShownNAS(t)
					jump, behind, v := n.mountsBehind(t, door, "sftp")
					ids, servers := map[string]string{"door": jump, "behind": behind, "vault": "c_vault"}, map[string]*testssh.Server{"door": door, "behind": n.server}
					n.server.Mkdir("/secret")
					if err := n.store.Add(encrypted("c_vault", "first", reference("", behind, "secret"))); err != nil {
						t.Fatal(err)
					}
					if mounted != "behind" {
						if _, err := n.Volumes().Unmount(t.Context(), v.ID, false); err != nil {
							t.Fatal(err)
						}
					}
					if mounted == "vault" {
						v, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_vault", Name: "vault", ReadOnly: true})
						if err == nil {
							_, err = n.Volumes().Mount(t.Context(), v.ID)
						}
						if err != nil {
							t.Fatal(err)
						}
					}
					if _, err := n.Check(t.Context(), "c_vault"); err != nil {
						t.Fatal(err)
					}

					servers[wrongAt].SetPassword("another-password-4711")
					if _, err := n.Update(t.Context(), ids[wrongAt], newSecret(n, ids[wrongAt], map[string]string{"pass": "wrong-password-4711"})); err != nil {
						t.Fatal(err)
					}
					for _, name := range order {
						_, err := n.Check(t.Context(), ids[name])
						if wrongAt == "behind" && name == "door" {
							if err != nil {
								t.Errorf("the one on the way has the right password: %v", err)
							}
							continue
						}
						e, ok := errors.AsType[*wire.Error](err)
						if !ok || e.Code != wire.CodeRemoteAuthFailed {
							t.Fatalf("%s: got %v", name, err)
						}
						names := ""
						if e.Details != nil {
							names = e.Details.Connection
						}
						if want := ids[wrongAt]; names != want && (name != wrongAt || names != "") {
							t.Errorf("%s: got %+v with %+v, which has to name %s", name, e, e.Details, want)
						}
					}
					if sent := servers[wrongAt].WrongPasswords(); sent != 1 {
						t.Errorf("%d wrong passwords were sent", sent)
					}

					if _, err := n.Update(t.Context(), ids[wrongAt], newSecret(n, ids[wrongAt], map[string]string{"pass": "another-password-4711"})); err != nil {
						t.Fatal(err)
					}
					for _, name := range order {
						if check, err := n.Check(t.Context(), ids[name]); err != nil || !check.Complete {
							t.Errorf("%s with the right one: %+v, %v", name, check, err)
						}
					}
				})
			}
		}
	}
}

// While somebody takes a folder away, nobody builds a connection on it, and the other way round: a transfer that is tried again, or a program.
func TestNothingIsBuiltOnWhatGoesAway(t *testing.T) {
	n := newShownNAS(t)
	below := waitingSteps{n.queue.Steps(), make(chan struct{}), make(chan struct{})}
	all := steps{below, n.realCore}
	folder := changes.Thing{At: wire.Location{Connection: "c_nas", Path: "docs/more"}, Seen: &wire.Entry{Kind: wire.Folder}}
	file := changes.Thing{At: wire.Location{Connection: "c_nas", Path: "docs/a.txt"}, Seen: &wire.Entry{Kind: wire.File}}
	goes := map[string]func() error{
		"a program deletes it": func() error { return all.Trash(t.Context(), "v", folder) },
		"a program renames it": func() error { return all.Move(t.Context(), "v", folder, wire.Location{}) },
	}
	for name, take := range goes {
		ended, saved := make(chan error, 1), make(chan error, 1)
		go func() { ended <- take() }()
		<-below.begun
		go func() { saved <- n.alone("c_nas", func([]string) error { return nil }) }()
		select {
		case err := <-saved:
			t.Errorf("%s: a connection is made meanwhile", name)
			saved <- err
		case <-time.After(50 * time.Millisecond):
		}
		below.goOn <- struct{}{}
		if err := errors.Join(<-ended, <-saved); err != nil {
			t.Error(err)
		}
	}
	// A file keeps nobody waiting.
	ended := make(chan error, 1)
	go func() { ended <- all.Trash(t.Context(), "v", file) }()
	<-below.begun
	if err := n.alone("c_nas", func([]string) error { return nil }); err != nil {
		t.Error(err)
	}
	below.goOn <- struct{}{}
	if err := <-ended; err != nil {
		t.Error(err)
	}

	goes["a transfer is tried again"] = func() error { _, err := n.Transfers().Retry(t.Context(), "t_none"); return err }
	for name, take := range goes {
		taken := make(chan error, 1)
		err := n.alone("c_nas", func([]string) error {
			go func() { taken <- take() }()
			select {
			case <-below.begun:
				t.Errorf("%s while a connection is made", name)
				go func() { below.begun <- struct{}{} }()
			case err := <-taken:
				t.Errorf("%s while a connection is made: %v", name, err)
				taken <- err
			case <-time.After(50 * time.Millisecond):
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
		if name != "a transfer is tried again" {
			<-below.begun
			below.goOn <- struct{}{}
		}
		if err := <-taken; err != nil && wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Somebody asks how a thing in an encrypted folder with readable names would go to the trash, and does not say what it is. There, a file has another name
// at the server than a folder.
func TestSizeWithoutAKindWithReadableNames(t *testing.T) {
	n := newShownNAS(t)
	folder := filepath.Join(n.home, "readable")
	if err := errors.Join(os.MkdirAll(filepath.Join(folder, "photos"), 0o700), os.WriteFile(filepath.Join(folder, "letter.txt.bin"), []byte("sealed"), 0o600),
		os.MkdirAll(filepath.Join(folder, "both"), 0o700), os.WriteFile(filepath.Join(folder, "both.bin"), []byte("sealed"), 0o600), os.WriteFile(filepath.Join(folder, "plain.txt"), []byte("of somebody else"), 0o600),
		n.store.Add(encrypted("c_readable", "a password", reference("", wire.LocalID, strings.TrimPrefix(folder, "/")), "filename_encryption", "off", "directory_name_encryption", "false"))); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]wire.Code{"photos": "", "letter.txt": "", "plain.txt": wire.CodePathNotFound, "none": wire.CodePathNotFound, "both": wire.CodeChanged} {
		size, err := n.Size(t.Context(), "c_readable", path, "", wire.OperationDelete)
		if wire.CodeOf(err) != want && (err != nil || want != "") || err == nil && (size.Way != wire.WayFolder || size.Refused != nil) {
			t.Errorf("%s: got %+v, %v", path, size, err)
		}
	}
}

// Transfers into an encrypted folder, in it and out of it, also with its trash. The server is another one each time, and nobody can see there
// what the files are.
func TestTransfersInAVault(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/secret")
	n.server.Mkdir("/readable")
	n.server.Mkdir("/docs/again")
	n.server.WriteFile("/docs/again/b.txt", "also from there")
	store3 := s3test.Start(t)
	if err := errors.Join(
		n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: store3.Options()}),
		n.store.Add(encrypted("c_on_nas", "first", reference("", "c_nas", "secret"))),
		n.store.Add(encrypted("c_on_s3", "second", reference("", "c_s3", "secret"))),
		n.store.Add(encrypted("c_readable", "third", reference("", "c_nas", "readable"), "filename_encryption", "off", "directory_name_encryption", "false")),
	); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"papers/letter.txt": textOf(100_000), "papers/deep down/photo.jpg": textOf(70_000), "papers/nothing.txt": ""}
	for path, text := range want {
		path = filepath.Join(n.home, path)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	do := func(what string, request wire.NewTransfer) wire.Transfer {
		t.Helper()
		made, err := n.Transfers().Create(t.Context(), request)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		done := transferIn(t, n, made.ID, wire.TransferFinished)
		if done.Files.Failed != 0 || done.Files.Skipped != 0 || len(done.Warnings) != 0 {
			t.Errorf("%s: %+v, %q", what, done.Files, done.Warnings)
		}
		return done
	}
	erase := func(entry string) {
		t.Helper()
		erased, err := n.Transfers().EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{entry}})
		if err != nil {
			t.Fatal(err)
		}
		transferIn(t, n, erased.ID, wire.TransferFinished)
	}
	hours := time.Duration(0)
	for id, tree := range map[string]func() map[string]string{"c_on_nas": func() map[string]string { return n.server.Tree("/secret") }, "c_on_s3": store3.Objects,
		"c_readable": func() map[string]string { return n.server.Tree("/readable") }} {
		in := func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
		comesOut := func(what, path string) {
			t.Helper()
			target := n.here(id + " " + what)
			if err := os.Mkdir("/"+target.Path, 0o700); err != nil {
				t.Fatal(err)
			}
			do(what, wire.NewTransfer{Sources: wire.Sources(in(path)), Target: &target})
			for name, text := range want {
				name = strings.TrimPrefix(name, "papers/")
				if got, err := os.ReadFile("/" + target.Path + "/" + lastName(path) + "/" + name); err != nil || string(got) != text {
					t.Errorf("%s: %s has %d bytes, %v", what, name, len(got), err)
				}
			}
		}
		do("a copy into it", wire.NewTransfer{Sources: wire.Sources(n.here("papers")), Target: new(in(""))})
		comesOut("a copy out of it", "papers")
		plain := map[string]string{"c_on_nas": "docs/more", "c_readable": "docs/again"}[id]
		if plain != "" { // an object store cannot give files another name without a copy, so nothing is replaced there
			letter := filepath.Join(n.home, "papers", "letter.txt")
			update := wire.NewTransfer{Sources: wire.Sources(n.here("papers")), Target: new(in("")), OnConflict: wire.Update}
			if done := do("an update without a change", update); done.Files.Unchanged != 3 {
				t.Errorf("an update without a change: %+v", done.Files)
			}
			was := want["papers/letter.txt"]
			want["papers/letter.txt"] = textOf(100_000)
			hours++ // a server knows only whole seconds, and the file was changed for the other folder a moment ago
			later := time.Now().Add(hours * time.Hour)
			if err := errors.Join(os.WriteFile(letter, []byte(want["papers/letter.txt"]), 0o600), os.Chtimes(letter, later, later)); err != nil {
				t.Fatal(err)
			}
			if done := do("an update", update); done.Files.Unchanged != 2 || done.Files.Replaced != 1 {
				t.Errorf("an update: %+v", done.Files)
			}
			comesOut("after the update", "papers")
			trash, err := n.Transfers().Trash(t.Context(), wire.TrashFilter{Connection: &id}, "")
			if err != nil || len(trash.Entries) != 1 || trash.Entries[0].Path != "papers/letter.txt" || trash.Entries[0].Size == nil || *trash.Entries[0].Size != int64(len(was)) {
				t.Fatalf("the trash has %+v, %v", trash.Entries, err)
			}
			if text, _, err := n.files.Whole(t.Context(), in(trash.Entries[0].Place), 1_000_000); err != nil || string(text) != was {
				t.Errorf("the old version has %d bytes, %v", len(text), err)
			}
			erase(trash.Entries[0].ID)
			// From a plain folder of the same server into the encrypted one: a rename would leave it as it is.
			do("a move into it", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(wire.Location{Connection: "c_nas", Path: plain}), Target: new(in(""))})
			if text, _, err := n.files.Whole(t.Context(), in(lastName(plain)+"/b.txt"), 100); err != nil || string(text) != "also from there" {
				t.Errorf("after the move: %q, %v", text, err)
			}
			if _, isThere := n.server.ReadFile("/" + plain + "/b.txt"); isThere {
				t.Error("the original is still there")
			}
		}
		// A single file, whose size the user sees in each list: an object store counts what it has.
		size := int64(len(want["papers/letter.txt"]))
		hasSize := func(what, transfer string) {
			t.Helper()
			items, err := n.Transfers().Items(t.Context(), transfer, "", "")
			if err != nil || len(items.Items) != 1 || items.Items[0].Size != nil && *items.Items[0].Size != size {
				t.Errorf("%s, %s: %+v, %v, want %d bytes", id, what, items.Items, err, size)
			}
		}
		hasSize("another name for a file", do("another name for a file", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("papers/letter.txt")), Target: new(in("papers")), Name: "mail.txt"}).ID)
		file := do("a deletion of a file", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("papers/mail.txt"))})
		hasSize("a deletion of a file", file.ID)
		if trash, err := n.Transfers().Trash(t.Context(), wire.TrashFilter{Connection: &id}, ""); err != nil || len(trash.Entries) != 1 || trash.Entries[0].Size == nil || *trash.Entries[0].Size != size {
			t.Errorf("%s: the trash has %+v, %v, want %d bytes", id, trash.Entries, err, size)
		}
		file, err := n.Transfers().Restore(t.Context(), file.ID)
		if err != nil {
			t.Fatal(err)
		}
		if file = transferIn(t, n, file.ID, wire.TransferFinished); file.Files.Failed > 0 {
			t.Errorf("%s: a file does not come back: %+v", id, file)
		}
		do("the name before", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("papers/mail.txt")), Target: new(in("papers")), Name: "letter.txt"})
		do("another name", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("papers")), Target: new(in("")), Name: "archive"})
		comesOut("after the move", "archive")
		deleted := do("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("archive"))})
		if _, err := n.files.Stat(t.Context(), in("archive/letter.txt")); wire.CodeOf(err) != wire.CodePathNotFound {
			t.Errorf("%s: after the deletion: %v", id, err)
		}
		restored, err := n.Transfers().Restore(t.Context(), deleted.ID)
		if err != nil {
			t.Fatal(err)
		}
		transferIn(t, n, restored.ID, wire.TransferFinished)
		comesOut("back from the trash", "archive")
		for path, content := range tree() {
			if id == "c_on_s3" {
				path = strings.TrimPrefix(path, "secret/")
			}
			for _, word := range []string{"papers", "archive", "letter", "deep down", "photo", "nothing"} {
				if strings.Contains(path, word) && id != "c_readable" {
					t.Errorf("%s: the server has %q", id, path)
				}
			}
			for name, text := range want {
				if text != "" && strings.Contains(content, text[:50]) {
					t.Errorf("%s: the server can read %s in %s", id, name, path)
				}
			}
		}
		do("a deletion for good", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("archive"))})
		trash, err := n.Transfers().Trash(t.Context(), wire.TrashFilter{Connection: &id}, "")
		if err != nil || len(trash.Entries) != 1 || trash.Entries[0].Path != "archive" {
			t.Fatalf("%s: the trash has %+v, %v", id, trash.Entries, err)
		}
		erase(trash.Entries[0].ID)
		if plain != "" {
			do("another deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in(lastName(plain)))})
			if trash, err = n.Transfers().Trash(t.Context(), wire.TrashFilter{Connection: &id}, ""); err != nil || len(trash.Entries) != 1 {
				t.Fatalf("the trash has %+v, %v", trash.Entries, err)
			}
			erase(trash.Entries[0].ID)
		}
		for path, content := range tree() {
			if content != "" {
				t.Errorf("%s: %s is left", id, path)
			}
		}
	}
}

// vaultsOnABucket adds a bucket and folders in it that are encrypted in each way in which files and folders can have two forms. The key of each
// is the connection, and the value where it is in the bucket.
func vaultsOnABucket(t *testing.T, n *shownNAS, server *s3test.Server) map[string]string {
	t.Helper()
	folders := map[string]string{"c_s3": "", "c_hidden": "hidden", "c_readable": "readable", "c_half": "half"}
	if err := errors.Join(
		n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()}),
		n.store.Add(encrypted("c_hidden", "first", reference("", "c_s3", "hidden"))),
		n.store.Add(encrypted("c_readable", "second", reference("", "c_s3", "readable"), "filename_encryption", "off", "directory_name_encryption", "false")),
		n.store.Add(encrypted("c_half", "third", reference("", "c_s3", "half"), "directory_name_encryption", "false")),
	); err != nil {
		t.Fatal(err)
	}
	return folders
}

// A deleted file comes back, and a folder has its name by now. In an encrypted folder, the server can have the two under different names, and
// the user sees one all the same, so nobody could tell them apart any more.
func TestBackBesideANewFolderInAVault(t *testing.T) {
	n := newShownNAS(t)
	server := s3test.Start(t)
	server.Set(func(w *s3test.Switches) { w.Versions = s3test.Enabled })
	folders := vaultsOnABucket(t, n, server)
	for path, text := range map[string]string{"report": "old", "docs/report": "old", "new/report/new.txt": "new", "ending/report.bin/new.txt": "new"} {
		path = filepath.Join(n.home, path)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	ends := func(t *testing.T, made wire.Transfer, err error) wire.Transfer {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if made = transferIn(t, n, made.ID, wire.TransferFinished); made.Files.Failed != 0 {
			t.Errorf("%+v, %q", made.Files, made.Warnings)
		}
		return made
	}
	const byNow, atServer = "A folder has the name %q, so the file came back as %q.", "At the server, a folder has the name of %q, so the file came back as %q."
	for id := range folders {
		in := func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
		for i, c := range []struct{ deleted, folder, at, warning string }{
			{"report", "new/report", "", byNow},
			{"docs", "new/report", "docs", byNow},
			{"docs", "ending/report.bin", "docs", map[string]string{"c_readable": atServer}[id]},
			{"report", "ending/report.bin", "", map[string]string{"c_readable": atServer}[id]},
		} {
			t.Run(fmt.Sprintf("%s, %s and %s", id, c.deleted, lastName(c.folder)), func(t *testing.T) {
				do := func(request wire.NewTransfer) wire.Transfer {
					t.Helper()
					made, err := n.Transfers().Create(t.Context(), request)
					return ends(t, made, err)
				}
				base := fmt.Sprint(i)
				at := strings.TrimSuffix(below(base, c.at), "/")
				file, folder := below(at, "report"), below(at, lastName(c.folder))
				if err := n.files.NewFolder(t.Context(), in(base)); err != nil {
					t.Fatal(err)
				}
				do(wire.NewTransfer{Sources: wire.Sources(n.here(c.deleted)), Target: new(in(base))})
				deleted := do(wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in(below(base, c.deleted)))})
				if at != base {
					if err := n.files.NewFolder(t.Context(), in(at)); err != nil {
						t.Fatal(err)
					}
				}
				do(wire.NewTransfer{Sources: wire.Sources(n.here(c.folder)), Target: new(in(at))})
				back, err := n.Transfers().Restore(t.Context(), deleted.ID)
				back = ends(t, back, err)
				warnings, isBack := []string{}, file
				if c.warning != "" {
					isBack += " (2)"
					warnings = append(warnings, fmt.Sprintf(c.warning, file, isBack))
				}
				if !slices.Equal(back.Warnings, warnings) {
					t.Errorf("the warnings are %q, want %q", back.Warnings, warnings)
				}
				if text, _, err := n.files.Whole(t.Context(), in(isBack), 100); err != nil || string(text) != "old" {
					t.Errorf("%s has %q, %v", isBack, text, err)
				}
				do(wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in(folder), in(isBack))})
				if list, err := n.files.List(t.Context(), in(at)); err != nil || len(list.Entries) != 0 {
					t.Errorf("there is still %+v, %v", list.Entries, err)
				}
			})
		}
	}
}

// In a bucket, a folder that filebridge has made is an object without content, which no encrypted file can be. The user reads how large the
// folder is all the same, in the trash and in the transfer.
func TestSizeOfADeletedFolderInAVault(t *testing.T) {
	n := newShownNAS(t)
	server := s3test.Start(t)
	folders := vaultsOnABucket(t, n, server)
	if err := os.WriteFile(filepath.Join(n.home, "a.txt"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, versions := range []s3test.Versioning{"", s3test.Enabled} {
		server.Set(func(w *s3test.Switches) { w.Versions = versions })
		for id := range folders {
			t.Run(fmt.Sprintf("%s, versions %q", id, versions), func(t *testing.T) {
				in := func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
				want := int64(3)
				if id != "c_s3" {
					want = 51 // the sum of the plain sizes cannot be told from that at the server
				}
				hasSize := func(what string, request wire.NewTransfer) {
					t.Helper()
					made, err := n.Transfers().Create(t.Context(), request)
					if err != nil {
						t.Fatal(err)
					}
					made = transferIn(t, n, made.ID, wire.TransferFinished)
					items, err := n.Transfers().Items(t.Context(), made.ID, "", "")
					if err != nil || made.Files.Failed != 0 || len(items.Items) != 1 || items.Items[0].Size == nil || *items.Items[0].Size != want {
						t.Errorf("%s: %+v, %v, want %d bytes", what, items.Items, err, want)
					}
				}
				if err := n.files.NewFolder(t.Context(), in("album")); err != nil {
					t.Fatal(err)
				}
				made, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(n.here("a.txt")), Target: new(in("album"))})
				if err != nil {
					t.Fatal(err)
				}
				transferIn(t, n, made.ID, wire.TransferFinished)
				hasSize("another name", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("album")), Target: new(in("")), Name: "photos"})
				hasSize("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("photos"))})
				trash, err := n.Transfers().Trash(t.Context(), wire.TrashFilter{Connection: &id}, "")
				if err != nil || len(trash.Entries) != 1 || trash.Entries[0].Size == nil || *trash.Entries[0].Size != want || trash.Totals.Unsized != 0 {
					t.Fatalf("the trash has %+v and %+v, %v, want %d bytes", trash.Entries, trash.Totals, err, want)
				}
				erased, err := n.Transfers().EraseTrash(t.Context(), wire.EraseTrash{IDs: []string{trash.Entries[0].ID}})
				if err != nil {
					t.Fatal(err)
				}
				transferIn(t, n, erased.ID, wire.TransferFinished)
			})
		}
	}
}

// To every program, two folders of a combine at two servers or with two keys are two disks: it copies then, and deletes the original.
func TestProgramsMoveBetweenParts(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/secret")
	n.server.Mkdir("/photos")
	n.server.Mkdir("/photos/album")
	n.server.WriteFile("/photos/b.jpg", "a photo")
	err := errors.Join(n.store.Add(encrypted("c_vault", "first", reference("", "c_nas", "secret"))),
		n.store.Add(store.Connection{ID: "c_sides", Label: "sides", Type: "combine", BuildsOn: []wire.Reference{reference("vault", "c_vault", ""), reference("photos", "c_nas", "photos"), reference("docs", "c_nas", "docs")}}))
	if err != nil {
		t.Fatal(err)
	}
	made, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: "c_sides", Name: "sides"})
	if err == nil {
		_, err = n.Volumes().Mount(t.Context(), made.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	w, by := n.front.view.(volume.Writable), volume.Program{PID: 1, Start: time.Now()}
	moves := func(from, name, to, newName string) error {
		t.Helper()
		nodes := map[string]volume.Node{"": w.Root()}
		for _, part := range []string{from, to} {
			if part != "" {
				if nodes[part], err = w.Look(t.Context(), w.Root(), part); err != nil {
					t.Fatal(err)
				}
			}
		}
		return w.Rename(t.Context(), nodes[from], name, nodes[to], newName, false, by)
	}
	for _, name := range []string{"b.jpg", "album"} {
		if err := moves("photos", name, "vault", name); !errors.Is(err, volume.ErrElsewhere) {
			t.Errorf("%s into the encrypted folder: %v", name, err)
		}
	}
	if err := moves("photos", "b.jpg", "docs", "b.jpg"); err != nil {
		t.Errorf("between two folders of one server: %v", err)
	}
	if err := moves("", "photos", "", "pictures"); err == nil || errors.Is(err, volume.ErrElsewhere) {
		t.Errorf("another name for a part: %v", err)
	}
	if _, isThere := n.server.ReadFile("/docs/b.jpg"); !isThere {
		t.Error("the photo is not in its new folder")
	}
	if err := moves("docs", "b.jpg", "", "b.jpg"); wire.CodeOf(err) != wire.CodeCannotWrite {
		t.Errorf("beside the parts, a program hears that its folder is missing: %v", err)
	}
}

// Nobody has the right password, and nothing was done at the server. So nothing holds up whoever cancels what waits for it, and removes the
// connection. With readable names, the files can be seen all the same.
func TestNothingIsLeftWithoutThePassword(t *testing.T) {
	n, server := newShownNAS(t), s3test.Start(t)
	key, err := testvault.New("the right one", "", map[string]string{"filename_encryption": "off", "directory_name_encryption": "false"})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := key.Seal([]byte("a letter"))
	if err != nil {
		t.Fatal(err)
	}
	n.server.Mkdir("/readable")
	n.server.WriteFile("/readable/a.txt.bin", string(sealed))
	server.Put("readable/a.txt.bin", string(sealed))
	if err := n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()}); err != nil {
		t.Fatal(err)
	}
	in := func(connection, path string) wire.Location { return wire.Location{Connection: connection, Path: path} }
	for _, on := range []string{"c_nas", "c_s3"} { // a bucket gets no marker, so there the file itself is refused
		wrong := "c_on" + on[1:]
		if err := n.store.Add(encrypted(wrong, "a wrong one", reference("", on, "readable"), "filename_encryption", "off", "directory_name_encryption", "false")); err != nil {
			t.Fatal(err)
		}
		for what, request := range map[string]wire.NewTransfer{
			"a copy":         {Sources: wire.Sources(in("c_nas", "docs/more/b.txt")), Target: new(in(wrong, ""))},
			"another name":   {Operation: wire.OperationMove, Sources: wire.Sources(in(wrong, "a.txt")), Target: new(in(wrong, "")), Name: "b.txt"},
			"a deletion":     {Operation: wire.OperationDelete, Sources: wire.Sources(in(wrong, "a.txt"))},
			"a move into it": {Operation: wire.OperationMove, Sources: wire.Sources(in("c_nas", "docs/more")), Target: new(in(wrong, ""))},
		} {
			made, err := n.Transfers().Create(t.Context(), request)
			if err != nil {
				t.Fatalf("%s, %s: %v", wrong, what, err)
			}
			if now := transferIn(t, n, made.ID, wire.TransferWaiting); now.Reason.Code != wire.CodeWrongPassword {
				t.Errorf("%s, %s: it waits because of %+v", wrong, what, now.Reason)
			}
			if _, err := n.Transfers().Cancel(t.Context(), made.ID); err != nil {
				t.Fatal(err)
			}
			if now := transferIn(t, n, made.ID, wire.TransferCancelled); len(now.Warnings) != 0 {
				t.Errorf("%s, %s: %q", wrong, what, now.Warnings)
			}
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				uses, err := n.queue.Uses(t.Context(), wrong)
				if err == nil && uses == (wire.Uses{}) {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("%s, %s: the connection is still in use: %+v, %v", wrong, what, uses, err)
				}
			}
		}
		if err := n.Delete(wrong, false); err != nil {
			t.Errorf("%s cannot be removed: %v", wrong, err)
		}
	}
	if disk, bucket := n.server.Tree("/readable"), server.Objects(); len(disk) != 1 || len(bucket) != 1 {
		t.Errorf("the server has %q, and the bucket %q", disk, bucket)
	}
}

// In an object store, every name can be a folder. With readable names, no server sees that a file has it, and that a file and a folder can
// have one name there and two here.
func TestReadableNamesInABucket(t *testing.T) {
	n, server := newShownNAS(t), s3test.Start(t)
	if err := errors.Join(
		n.store.Add(store.Connection{ID: "c_s3", Label: "bucket", Type: "s3", Root: s3test.Bucket, Options: server.Options()}),
		n.store.Add(encrypted("c_readable", "first", reference("", "c_s3", "vault"), "filename_encryption", "off", "directory_name_encryption", "false")),
		os.WriteFile(filepath.Join(n.home, "one.txt"), []byte("one"), 0o600),
		os.MkdirAll(filepath.Join(n.home, "report.bin", "deep"), 0o700),
		os.WriteFile(filepath.Join(n.home, "report.bin", "deep", "two.txt"), []byte("two"), 0o600),
		os.MkdirAll(filepath.Join(n.home, "notes"), 0o700),
		os.WriteFile(filepath.Join(n.home, "notes", "three.txt"), []byte("three"), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	in := func(path string) wire.Location { return wire.Location{Connection: "c_readable", Path: path} }
	folder := func(path string, parents bool) error {
		_, err := n.NewFolder(t.Context(), "c_readable", wire.NewFolder{Path: path, Parents: parents})
		return err
	}
	file := func(path string) error {
		_, err := n.NewFile(t.Context(), "c_readable", wire.NewFile{Path: path})
		return err
	}
	if err := errors.Join(file("report"), folder("photos.bin", false), file("photos.bin/a.jpg"), folder("other", false)); err != nil {
		t.Fatal(err)
	}
	server.Put("vault/notes", "of somebody else")
	before := slices.Sorted(maps.Keys(server.Objects()))
	if want := []string{"vault/notes", "vault/other/", "vault/photos.bin/", "vault/photos.bin/a.jpg.bin", "vault/report.bin"}; !slices.Equal(before, want) {
		t.Fatalf("the server has %q, want %q", before, want)
	}

	isNoFolder := func(name string) {
		t.Helper()
		for what, err := range map[string]error{"a new folder": folder(name+"/new", false), "a new folder with those above": folder(name+"/a/b", true), "a new file": file(name + "/new"), "a new file further below": file(name + "/a/b")} {
			if wire.CodeOf(err) != wire.CodeNotAFolder {
				t.Errorf("%s in the file %s: %v", what, name, err)
			}
		}
	}
	isNoFolder("report")
	for path, want := range map[string]error{"other": nil, "none": nil, "report": wire.Errorf(wire.CodeNotAFolder, `"report" is a file`)} { // a copy can go to a new name
		if _, err := n.files.Folder(t.Context(), in(path)); fmt.Sprint(err) != fmt.Sprint(want) {
			t.Errorf("the folder %s: %v, want %v", path, err, want)
		}
	}
	fails := func(what string, request wire.NewTransfer, want wire.Code) {
		t.Helper()
		made, err := n.Transfers().Create(t.Context(), request)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		for end := time.Now().Add(time.Minute); made.Files.Failed == 0; time.Sleep(20 * time.Millisecond) {
			if made, err = n.Transfers().Get(t.Context(), made.ID); err != nil || made.State == wire.TransferFinished && made.Files.Failed == 0 || time.Now().After(end) {
				t.Errorf("%s: %+v, %v", what, made, err)
				return
			}
		}
		items, err := n.Transfers().Items(t.Context(), made.ID, "", "")
		if err != nil || made.Files.Done > 0 || !slices.ContainsFunc(items.Items, func(i wire.TransferItem) bool { return i.Error != nil && i.Error.Code == want }) {
			t.Errorf("%s: %+v, %v, want %s", what, items.Items, err, want)
		}
	}
	fails("a copy into a file", wire.NewTransfer{Sources: wire.Sources(n.here("one.txt")), Target: new(in("report"))}, wire.CodeNotAFolder)
	// No list shows that the names of these folders are taken there.
	fails("a folder with the stored name of a file", wire.NewTransfer{Sources: wire.Sources(n.here("report.bin")), Target: new(in(""))}, wire.CodeNotAFolder)
	fails("a folder with the name of a grey file", wire.NewTransfer{Sources: wire.Sources(n.here("notes")), Target: new(in(""))}, wire.CodeNotAFolder)
	// Nobody says what “photos” is, as on the command line, and it is not there.
	fails("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("photos"))}, wire.CodePathNotFound)
	fails("a move", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("photos")), Target: new(in("other"))}, wire.CodePathNotFound)
	fails("another name", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("photos")), Target: new(in("")), Name: "pictures"}, wire.CodePathNotFound)
	if after := slices.Sorted(maps.Keys(server.Objects())); !slices.Equal(before, after) {
		t.Errorf("the server has %q, want %q", after, before)
	}

	// Another program has made the file "photos" beside the folder "photos.bin". Of the two, a look shows only the folder.
	server.Put("vault/photos.bin", server.Objects()["vault/report.bin"])
	if e, err := n.files.Look(t.Context(), in("photos")); err != nil || e.Kind != wire.File || e.Path != "photos" || e.Size == nil || *e.Size != 0 {
		t.Errorf("the file is %+v, %v", e, err)
	}
	if size, err := n.Size(t.Context(), "c_readable", "photos", "", wire.OperationDelete); err != nil || size.Refused == nil || size.Refused.Code != wire.CodeChanged {
		t.Errorf("its size is %+v, %v", size, err)
	}
	fails("a deletion of one of two", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(in("photos"))}, wire.CodeChanged)
	fails("a move of one of two", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("photos")), Target: new(in("other"))}, wire.CodeChanged)
	fails("another name for one of two", wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(in("photos")), Target: new(in("")), Name: "pictures"}, wire.CodeChanged)
	fails("a copy into one of two", wire.NewTransfer{Sources: wire.Sources(n.here("one.txt")), Target: new(in("photos"))}, wire.CodeNotAFolder)
	isNoFolder("photos")
	server.Change("vault/photos.bin", func(v *s3test.Version) { v.Header = http.Header{"X-Amz-Storage-Class": {"GLACIER"}} }) // it cannot be moved, but it is there
	isNoFolder("photos")
	if err := folder("photos", false); wire.CodeOf(err) != wire.CodeExists {
		t.Errorf("a new folder with the name of the file: %v", err)
	}
	server.Fail(func(r s3test.Request) s3test.Fault { // without an answer about the file, the name is not free
		if r.HTTP.URL.Query().Get("prefix") == "vault/photos.bin" {
			return s3test.Denied
		}
		return s3test.None
	})
	if err := folder("photos", false); wire.CodeOf(err) != wire.CodeRemoteDenied {
		t.Errorf("a new folder without an answer: %v", err)
	}
	server.Fail(nil)

	// Another program has made a folder with the name of the file. Then it is there, and new things can get into it.
	server.Put("vault/report/", "")
	if _, err := n.files.Folder(t.Context(), in("report")); err != nil {
		t.Error(err)
	}
	if err := file("report/new"); err != nil {
		t.Error(err)
	}

	// Most other stores do not say whether a folder is there without a list of all names beside it.
	bucket := fmt.Sprintf("b%d", rand.Uint64()) // rclone keeps what is in memory until the program ends
	if err := errors.Join(
		n.store.Add(store.Connection{ID: "c_memory", Label: "memory", Type: "memory"}),
		n.files.MakeFolder(t.Context(), wire.Location{Connection: "c_memory", Path: bucket}),
		n.store.Add(encrypted("c_other", "first", reference("", "c_memory", bucket), "filename_encryption", "off", "directory_name_encryption", "false")),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := n.NewFile(t.Context(), "c_other", wire.NewFile{Path: "papers/letter"}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]error{"papers": nil, "papers/letter": wire.Errorf(wire.CodeNotAFolder, `"papers/letter" is a file`)} {
		if _, err := n.files.Folder(t.Context(), wire.Location{Connection: "c_other", Path: path}); fmt.Sprint(err) != fmt.Sprint(want) {
			t.Errorf("the folder %s in another store: %v, want %v", path, err, want)
		}
	}

	// None of that reads the names beside it, because there can be a million.
	lists := func(name string) int {
		server.Requests()
		_, err := n.files.Folder(t.Context(), in(name))
		if err := errors.Join(err, file(name), folder(name+" folder", false)); err != nil {
			t.Error(err)
		}
		return server.Requests()["ListObjectsV2"]
	}
	few := lists("new")
	for i := range 3000 {
		server.Put(fmt.Sprintf("vault/%04d.bin", i), "")
	}
	if many := lists("another"); many != few {
		t.Errorf("a new file and a new folder beside 3000 others need %d lists, and %d without them", many, few)
	}
}

// What is not encrypted in an encrypted folder has its name only at the server. So something new can have the same one, as a copy can.
func TestNewThingsWithTheNamesOfOthers(t *testing.T) {
	n := newShownNAS(t)
	n.server.Mkdir("/secret")
	if err := n.store.Add(encrypted("c_vault", "first", reference("", "c_nas", "secret"))); err != nil {
		t.Fatal(err)
	}
	if _, err := n.NewFile(t.Context(), "c_vault", wire.NewFile{Path: "ours"}); err != nil { // so that the password fits
		t.Fatal(err)
	}
	n.server.Mkdir("/secret/photos")
	n.server.WriteFile("/secret/notes.txt", "of somebody else")
	for _, isTaken := range []bool{false, true} { // the second time by one of ours
		_, file := n.NewFile(t.Context(), "c_vault", wire.NewFile{Path: "notes.txt"})
		_, folder := n.NewFolder(t.Context(), "c_vault", wire.NewFolder{Path: "photos"})
		for what, err := range map[string]error{"a file": file, "a folder": folder} {
			if !isTaken && err != nil || isTaken && wire.CodeOf(err) != wire.CodeExists {
				t.Errorf("%s: got %v, and the name is taken: %v", what, err, isTaken)
			}
		}
	}
	if text, _ := n.server.ReadFile("/secret/notes.txt"); text != "of somebody else" {
		t.Errorf("the file of somebody else has %q", text)
	}
}
