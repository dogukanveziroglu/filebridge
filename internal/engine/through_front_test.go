//go:build unix

package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A connection that is built on the home folder meets the volumes in it like the home folder itself: nobody looks there, and the files come
// from the server.
func TestVolumesThroughLenses(t *testing.T) {
	n := newShownNAS(t)
	for _, c := range []store.Connection{
		{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, n.home[1:])}},
		{ID: "c_both", Label: "both", Type: "combine", BuildsOn: []wire.Reference{reference("me", "c_me", ""), reference("cellar", "c_nas", "docs")}},
		{ID: "c_union", Label: "union", Type: "union", BuildsOn: []wire.Reference{reference("", "c_nas", "docs"), reference("", "c_me", "")}},
	} {
		if err := n.files.own.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	for id, folder := range map[string]string{"c_me": "filebridge/NAS", "c_both": "me/filebridge/NAS"} {
		listing, err := n.Files(t.Context(), id, folder)
		var got []string
		for _, e := range listing.Entries {
			got = append(got, e.Path)
		}
		slices.Sort(got)
		if want := []string{folder + "/a.txt", folder + "/more"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: got %q, %v; want %q", id, got, err, want)
		}
		copied := wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: id, Path: folder + "/a.txt"})}
		if err := n.turn(t.Context(), &copied); err != nil || copied.Sources[0].Location != (wire.Location{Connection: "c_nas", Path: "docs/a.txt"}) {
			t.Errorf("%s: a copy comes from %+v, %v", id, copied.Sources[0].Location, err)
		}
		in := wire.Location{Connection: id, Path: folder + "/trap.txt"}
		_, listErr := n.files.List(t.Context(), wire.Location{Connection: id, Path: folder})
		_, lookErr := n.files.Look(t.Context(), in)
		for what, err := range map[string]error{"a list": listErr, "a look": lookErr, "a new folder": n.files.MakeFolder(t.Context(), in), "a change": n.notInVolume(t.Context(), id, in.Path)} {
			if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
				t.Errorf("%s: %s: got %v", id, what, err)
			}
		}
	}

	// rclone opens a union itself, so nobody can turn a path in it into one of the server.
	for _, path := range []string{"filebridge/NAS", "filebridge/NAS/a.txt"} {
		in := wire.Location{Connection: "c_union", Path: path}
		copied := wire.NewTransfer{Sources: wire.Sources(in)}
		_, filesErr := n.Files(t.Context(), in.Connection, path)
		_, listErr := n.files.List(t.Context(), in)
		_, lookErr := n.files.Look(t.Context(), in)
		for what, err := range map[string]error{"files": filesErr, "a list": listErr, "a look": lookErr, "a copy": n.turn(t.Context(), &copied)} {
			if wire.CodeOf(err) != wire.CodeBadRequest || err == nil {
				t.Errorf("%s of %q through a union: got %v", what, path, err)
			}
		}
	}

	// A search has the names that the user knows, goes through every part, and stays out of the volume as in the home folder itself.
	if w, hits := n.found(t, wire.Location{Connection: "c_both"}); w.Unread != 0 || !slices.Equal(hits, []string{"c_both:cellar", "c_both:cellar/a.txt", "c_both:cellar/more", "c_both:cellar/more/b.txt",
		"c_both:me", "c_both:me/filebridge", "c_both:me/filebridge/NAS"}) {
		t.Errorf("a search through both: %q, %+v", hits, w)
	}

	// Nothing is built in a volume. What the server has there was never written with the key of an encrypted folder.
	for id, path := range map[string]string{wire.LocalID: n.home[1:] + "/filebridge/NAS/more", "c_both": "me/filebridge/NAS"} {
		for _, typ := range []string{"crypt", "alias"} {
			_, err := n.Create(t.Context(), wire.NewConnection{Label: "new", Type: typ, MakePassword: typ == "crypt", BuildsOn: []wire.Reference{reference("", id, path)}})
			wantField(t, "a connection in a volume", err, wire.CodeOptionInvalid, "builds_on", "“NAS” is a server that filebridge shows here")
		}
		_, err := n.Look(t.Context(), wire.NewLook{Connection: id, Path: path})
		wantField(t, "a look into a volume", err, wire.CodeOptionInvalid, "path", "“NAS” is a server that filebridge shows here")
	}

	// A lens on this computer can be shown too, but not inside of what it shows.
	outside := t.TempDir()
	for _, test := range []struct {
		connection, path, place string
		contains                bool
	}{
		{"c_me", "", filepath.Join(n.home, "in"), true}, {"c_me", "docs", filepath.Join(n.home, "in"), false}, {"c_me", "", filepath.Join(outside, "one"), false},
		{"c_both", "", filepath.Join(n.home, "in"), true}, {"c_both", "cellar", filepath.Join(n.home, "in"), false},
		{"c_union", "", filepath.Join(n.home, "in"), true}, {"c_union", "docs", filepath.Join(n.home, "in"), false},
	} {
		volume, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: test.connection, Path: test.path, Name: "new", Place: test.place, ReadOnly: true})
		if test.contains && (wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "contain itself")) || !test.contains && err != nil {
			t.Errorf("%s:%s at %s: got %v", test.connection, test.path, test.place, err)
		}
		if err == nil {
			err = n.Volumes().Remove(t.Context(), volume.ID)
		}
		if err != nil && !test.contains {
			t.Error(err)
		}
	}
	if left, err := os.ReadDir(n.front.trap); err != nil || len(left) != 1 {
		t.Errorf("something has changed in the volume: %v, %v", left, err)
	}
}

// Whoever chooses a folder for an encrypted one, or opens one, lets the engine look at what is deeper in it. It stays out of a folder that shows a
// server, or it would wait for itself, and take the files of somebody else's encrypted folder for the ones here.
func TestLookStaysOutOfVolumes(t *testing.T) {
	n := newShownNAS(t)
	// The list of a folder shows a link as one, so this time the trap is a folder.
	place := filepath.Join(n.home, "filebridge", "NAS")
	if err := errors.Join(os.Remove(place), os.Mkdir(place, 0o700), os.Mkdir(filepath.Join(n.home, "links"), 0o700), os.Symlink(place, filepath.Join(n.home, "links", "to it"))); err != nil {
		t.Fatal(err)
	}
	const password = "the one of the files at the server"
	readable := []string{"filename_encryption", "off", "directory_name_encryption", "false"}
	for _, c := range []store.Connection{
		encrypted("c_there", password, reference("", wire.LocalID, n.here("filebridge/NAS").Path), readable...),
		encrypted("c_home", password, reference("", wire.LocalID, n.here("").Path), readable...),
		{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, n.here("").Path)}},
		{ID: "c_follows", Label: "follows", Type: "local", Root: n.home, Options: map[string]string{"copy_links": "true"}},
		{ID: "c_both", Label: "both", Type: "combine", BuildsOn: []wire.Reference{reference("me", "c_me", ""), reference("empty", "c_nas", "docs/none")}},
		{ID: "c_union", Label: "union", Type: "union", BuildsOn: []wire.Reference{reference("", "c_me", "links"), reference("", "c_me", "filebridge")}},
	} {
		if err := n.store.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	p, err := n.files.Below(t.Context(), wire.Location{Connection: "c_there", Path: "letter.txt"}, wire.File)
	if err != nil {
		t.Fatal(err)
	}
	trap := filepath.Join(place, "letter.txt.bin")
	if err := errors.Join(os.WriteFile(trap, sealedAt(t, p, strings.Repeat("a letter ", 20)), 0o600), os.Symlink(trap, filepath.Join(n.home, "links", "letter.txt.bin"))); err != nil {
		t.Fatal(err)
	}
	for _, at := range []wire.Location{n.here(""), n.here("filebridge"), {Connection: "c_me", Path: "filebridge"}, {Connection: "c_follows", Path: "links"},
		{Connection: "c_both", Path: "me"}, {Connection: "c_union"}, {Connection: "c_home"}, {Connection: "c_home", Path: "filebridge"}} {
		for _, typed := range []string{"", password} {
			look, err := n.Look(t.Context(), wire.NewLook{Connection: at.Connection, Path: at.Path, Password: typed})
			if err != nil || look.State != wire.LookUnknown || len(look.Names) > 0 {
				t.Errorf("%+v with the password %q: %+v, %v", at, typed, look, err)
			}
		}
	}
	// A part that a combine does not have any more is no folder, and that is no error of the look.
	if look, err := n.Look(t.Context(), wire.NewLook{Connection: "c_both", Path: "gone"}); err != nil || look.State != wire.LookMissing {
		t.Errorf("a part that is not there: %+v, %v", look, err)
	}
	if check, err := n.Check(t.Context(), "c_home"); err != nil || check.Encryption != wire.LookUnknown {
		t.Errorf("a check: %+v, %v", check, err)
	}
	if c, err := n.store.Connection("c_home"); err != nil || c.Settled {
		t.Errorf("the files of another folder have settled the password: %v", err)
	}
	// What is beside it counts as before.
	mine := filepath.Join(n.home, "mine.txt.bin")
	if err := os.WriteFile(mine, sealedAt(t, p, strings.Repeat("a letter ", 20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if check, err := n.Check(t.Context(), "c_home"); err != nil || check.Encryption != wire.LookFits {
		t.Errorf("a check with a file: %+v, %v", check, err)
	}
}

// The disk with the folder of a connection is missing at the server. No program hears that something in it does not exist, or one that mirrors
// it would delete its copies, whatever the connection is built on.
func TestVolumeWithoutItsDisk(t *testing.T) {
	n, disk := newShownNAS(t), t.TempDir()
	host := testssh.NewKey(t, ssh.KeyAlgoED25519)
	server := testssh.Start(t, testssh.Config{HostKeys: []ssh.Signer{host}, Dir: disk})
	options := server.Options()
	hidden, err := n.runtime.Obscure("sftp", map[string]string{"pass": options["pass"]})
	if err != nil {
		t.Fatal(err)
	}
	options["pass"] = hidden["pass"]
	key := store.TrustedKey{Address: server.Addr(), Type: host.PublicKey().Type(), Key: strings.Fields(string(ssh.MarshalAuthorizedKey(host.PublicKey())))[1]}
	if err := errors.Join(
		os.MkdirAll(filepath.Join(disk, "docs", "more"), 0o700), os.Mkdir(filepath.Join(disk, "other"), 0o700),
		n.store.AddAll([]store.Connection{{ID: "c_disk", Label: "disk", Type: "sftp", Root: disk, Options: options}}, []store.TrustedKey{key}),
		n.store.Add(store.Connection{ID: "c_alias", Label: "alias", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_disk", "docs")}}),
		n.store.Add(store.Connection{ID: "c_both", Label: "both", Type: "combine", BuildsOn: []wire.Reference{reference("p", "c_disk", "docs"), reference("o", "c_disk", "other")}}),
		n.store.Add(store.Connection{ID: "c_in", Label: "in", Type: "combine", BuildsOn: []wire.Reference{reference("both", "c_both", ""), reference("o", "c_disk", "other")}}),
	); err != nil {
		t.Fatal(err)
	}
	var lists []func() error // of the folder more, in each volume
	for i, shown := range []struct {
		at   wire.Location
		path string
	}{
		{wire.Location{Connection: "c_disk", Path: "docs"}, "more"}, {wire.Location{Connection: "c_alias"}, "more"},
		{wire.Location{Connection: "c_both", Path: "p"}, "more"}, {wire.Location{Connection: "c_both"}, "p/more"},
		{wire.Location{Connection: "c_in", Path: "both"}, "p/more"}, {wire.Location{Connection: "c_in"}, "both/p/more"},
	} {
		made, err := n.Volumes().Create(t.Context(), wire.NewVolume{Connection: shown.at.Connection, Path: shown.at.Path, Name: fmt.Sprint("shown ", i), ReadOnly: true})
		if err == nil {
			_, err = n.Volumes().Mount(t.Context(), made.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		view := n.front.view
		more := view.Root()
		for name := range strings.SplitSeq(shown.path, "/") {
			if more, err = view.Look(t.Context(), more, name); err != nil {
				t.Fatalf("%v: %s: %v", shown, name, err)
			}
		}
		lists = append(lists, func() error {
			if _, err := view.List(t.Context(), more); err != nil {
				return fmt.Errorf("%v: %w", shown.at, err)
			}
			return nil
		})
	}
	// later waits until a list works, or does not work any more, because what was seen last counts for a while.
	later := func(list func() error, works bool) (err error) {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if err = list(); (err == nil) == works {
				break
			}
		}
		return err
	}
	for gone, want := range map[string]wire.Code{"docs/more": wire.CodePathNotFound, "docs": wire.CodeRemoteError} { // somebody has deleted the first one
		if err := os.Rename(filepath.Join(disk, gone), filepath.Join(disk, "away")); err != nil {
			t.Fatal(err)
		}
		for _, list := range lists {
			if err := later(list, false); err == nil || wire.CodeOf(err) != want {
				t.Errorf("without %s, got %v, want %s", gone, err, want)
			}
		}
		if err := os.Rename(filepath.Join(disk, "away"), filepath.Join(disk, gone)); err != nil {
			t.Fatal(err)
		}
		for _, list := range lists {
			if err := later(list, true); err != nil {
				t.Fatalf("with %s again: %v", gone, err)
			}
		}
	}
}

// Somebody has chosen a folder of this computer on a way that leads through a link, or uses such a way later. It is one folder all the same.
func TestBuiltOnAFolderBehindALink(t *testing.T) {
	c, base := newClientOf(t), t.TempDir()
	folder := filepath.Join(base, "data", "vault")
	if err := errors.Join(os.MkdirAll(folder, 0o700), os.MkdirAll(filepath.Join(base, "data", "photos"), 0o700), os.Symlink("data", filepath.Join(base, "link")),
		os.WriteFile(filepath.Join(base, "plain.txt"), []byte("plain"), 0o600)); err != nil {
		t.Fatal(err)
	}
	folder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	here := func(path string) wire.Location {
		return wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(filepath.ToSlash(filepath.Join(base, path)), "/")}
	}
	if _, err := c.core.Create(t.Context(), wire.NewConnection{Label: "Photos", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, here("link/photos").Path)}}); err != nil {
		t.Fatal(err)
	}
	vault, err := c.core.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", wire.LocalID, here("link/vault").Path)}})
	if err != nil {
		t.Fatal(err)
	}
	if got := vault.BuildsOn[0].Path; got != strings.TrimPrefix(filepath.ToSlash(folder), "/") {
		t.Errorf("the folder is saved as %q", got)
	}
	for _, way := range []string{"data", "link"} {
		target := here(way + "/vault")
		copied := wire.NewTransfer{Operation: wire.OperationCopy, Sources: wire.Sources(here("plain.txt")), Target: &target}
		_, err := c.core.Transfers().Create(t.Context(), copied)
		wantField(t, "a plain copy into the encrypted folder by "+way, err, wire.CodeBadRequest, "target", "Use “Vault”")
		for _, gone := range []string{way + "/vault", way + "/photos"} {
			_, err = c.core.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(here(gone))})
			if wire.CodeOf(err) != wire.CodeInUse {
				t.Errorf("%s can be deleted: %v", gone, err)
			}
		}
		if err := c.core.files.MayWrite(here(way + "/vault/x")); wire.CodeOf(err) != wire.CodeCannotWrite {
			t.Errorf("programs may write plain files by %s: %v", way, err)
		}
		if held, err := c.core.files.Holds(here(way+"/vault"), time.Time{}); err != nil || !slices.Equal(held, []string{vault.ID}) {
			t.Errorf("a folder that gets its place by %s: got %q, %v", way, held, err)
		}
	}
	// The link itself is no part of the folder.
	tr, err := c.core.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(here("link"))})
	if err != nil {
		t.Fatal(err)
	}
	transferIn(t, c.core, tr.ID, wire.TransferFinished)
	if _, err := os.Lstat(filepath.Join(base, "link")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the link is still there: %v", err)
	}
}

// Not every encrypted folder is saved with the path that it has without links: it can be chosen in another connection, come with an import, or be
// moved to another disk later. Nothing plain gets into it by any way, and it does not go away.
func TestEncryptedFolderBehindALink(t *testing.T) {
	for name, begin := range map[string]func(c *clientOf, base string, me store.Connection) (id string, err error){
		"chosen in an alias": func(c *clientOf, _ string, me store.Connection) (string, error) {
			if _, err := c.core.AddAll([]store.Connection{me}, nil); err != nil {
				return "", err
			}
			vault, err := c.core.Create(c.t.Context(), wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", me.ID, "docs/vault")}})
			return vault.ID, err
		},
		"chosen in a connection that begins there": func(c *clientOf, base string, me store.Connection) (string, error) {
			home := store.Connection{ID: "c_home", Label: "home", Type: "local", Root: filepath.Join(base, "me")}
			if _, err := c.core.AddAll([]store.Connection{me, home}, nil); err != nil {
				return "", err
			}
			vault, err := c.core.Create(c.t.Context(), wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", home.ID, "docs/vault")}})
			return vault.ID, err
		},
		"imported with its alias": func(c *clientOf, _ string, me store.Connection) (string, error) {
			vault := encrypted("c_vault", "a password", reference("", me.ID, "docs/vault"))
			vault.Label = "Vault"
			_, err := c.core.AddAll([]store.Connection{me, vault}, nil)
			return vault.ID, err
		},
		"moved to another disk": func(c *clientOf, base string, me store.Connection) (string, error) {
			data := filepath.Join(base, "data")
			vault, err := c.core.Create(c.t.Context(), wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", wire.LocalID, at(data).Path+"/vault")}})
			_, addErr := c.core.AddAll([]store.Connection{me}, nil)
			return vault.ID, errors.Join(err, addErr, os.Rename(data, filepath.Join(base, "large")), os.Symlink("large", data))
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, base := newClientOf(t), t.TempDir()
			c.t = t
			if err := errors.Join(os.MkdirAll(filepath.Join(base, "data", "vault"), 0o700), os.Mkdir(filepath.Join(base, "me"), 0o700), os.Symlink("../data", filepath.Join(base, "me", "docs")),
				os.WriteFile(filepath.Join(base, "plain.txt"), []byte("plain"), 0o600)); err != nil {
				t.Fatal(err)
			}
			here := func(path string) wire.Location { return at(filepath.Join(base, path)) }
			const me = "c_me"
			id, err := begin(c, base, store.Connection{ID: me, Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, here("me").Path)}})
			if err != nil {
				t.Fatal(err)
			}
			disk, err := c.core.Create(t.Context(), wire.NewConnection{Label: "disk", Type: "local", Root: base})
			if err != nil {
				t.Fatal(err)
			}
			large, err := filepath.EvalSymlinks(filepath.Join(base, "data")) // without links
			if err != nil {
				t.Fatal(err)
			}
			for _, folder := range []wire.Location{at(large), here("data"), here("me/docs"), {Connection: disk.ID, Path: filepath.Base(large)}, {Connection: me, Path: "docs"}} {
				vault := folder
				vault.Path += "/vault"
				_, err := c.core.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(here("plain.txt")), Target: &vault})
				wantField(t, "a plain copy into "+vault.Path, err, wire.CodeBadRequest, "target", "Use “Vault”")
				if err := c.core.files.MayWrite(vault); wire.CodeOf(err) != wire.CodeCannotWrite {
					t.Errorf("programs may write plain files into %s: %v", vault.Path, err)
				}
				_, err = c.core.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(vault)})
				if wire.CodeOf(err) != wire.CodeInUse {
					t.Errorf("%s can be deleted: %v", vault.Path, err)
				}
				for _, taken := range []wire.Location{vault, folder} {
					_, err = c.core.Create(t.Context(), wire.NewConnection{Label: "Other", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", taken.Connection, taken.Path)}})
					if wire.CodeOf(err) != wire.CodeExists || !strings.Contains(err.Error(), "“Vault” is the encrypted folder there already") {
						t.Errorf("a second encrypted folder in %s: %v", taken.Path, err)
					}
				}
			}
			if _, err := c.core.NewFile(t.Context(), id, wire.NewFile{Path: "letter.txt"}); err != nil {
				t.Errorf("nothing can be written through the connection itself: %v", err)
			}
			if name == "moved to another disk" { // it was not chosen through this link
				return
			}
			for _, link := range []wire.Location{here("me/docs"), {Connection: disk.ID, Path: "me/docs"}, {Connection: me, Path: "docs"}} {
				_, err := c.core.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(link)})
				if wire.CodeOf(err) != wire.CodeInUse {
					t.Errorf("the link %s can be deleted, and nobody finds the folder without it: %v", link.Path, err)
				}
			}
		})
	}
}

// Nothing is built on a folder that a transfer takes away by another path, and no encrypted folder is new where one still writes.
func TestTransferTakesAFolderBehindALink(t *testing.T) {
	for _, operation := range []wire.Operation{wire.OperationMove, wire.OperationCopy} {
		t.Run(string(operation), func(t *testing.T) {
			c, base := newClientOf(t), t.TempDir()
			here := func(path string) wire.Location { return at(filepath.Join(base, path)) }
			off := wire.Location{Connection: "c_off"}
			if err := errors.Join(os.MkdirAll(filepath.Join(base, "data", "vault"), 0o700), os.Mkdir(filepath.Join(base, "me"), 0o700), os.Symlink("../data", filepath.Join(base, "me", "docs")),
				c.core.files.own.store.Add(store.Connection{ID: off.Connection, Label: "off", Type: "sftp", Options: map[string]string{"host": "127.0.0.1", "port": "1", "user": "ada"}})); err != nil {
				t.Fatal(err)
			}
			me, err := c.core.Create(t.Context(), wire.NewConnection{Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, here("me").Path)}})
			if err != nil {
				t.Fatal(err)
			}
			home, err := c.core.Create(t.Context(), wire.NewConnection{Label: "home", Type: "local", Root: filepath.Join(base, "me")})
			if err != nil {
				t.Fatal(err)
			}
			ways := []wire.Location{here("data/vault"), here("me/docs/vault"), {Connection: me.ID, Path: "docs/vault"}, {Connection: home.ID, Path: "docs/vault"}}
			for _, way := range ways {
				n := wire.NewTransfer{Operation: operation, Sources: wire.Sources(way), Target: &off}
				if operation == wire.OperationCopy {
					n = wire.NewTransfer{Operation: operation, Sources: wire.Sources(wire.Location{Connection: off.Connection, Path: "docs"}), Target: &way}
				}
				made, err := c.core.Transfers().Create(t.Context(), n)
				if err != nil {
					t.Fatal(err)
				}
				for _, chosen := range ways {
					_, err = c.core.Create(t.Context(), wire.NewConnection{Label: "Vault", Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", chosen.Connection, chosen.Path)}})
					if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Transfer != made.ID {
						t.Errorf("%s of %+v: an encrypted folder is made in %+v: %v", operation, way, chosen, err)
					}
				}
				if _, err := c.core.Transfers().Cancel(t.Context(), made.ID); err != nil {
					t.Fatal(err)
				}
				transferIn(t, c.core, made.ID, wire.TransferCancelled)
			}
		})
	}
}

// An import can build a connection on a folder in another one that is as new. Then only the folder at the server says whether it is about to go.
func TestTransferTakesAFolderOfAnImport(t *testing.T) {
	c, base := newClientOf(t), t.TempDir()
	off, me := wire.Location{Connection: "c_off"}, at(filepath.Join(base, "me"))
	hidden, err := c.core.runtime.Obscure("crypt", map[string]string{"password": "correct horse battery"})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Join(base, "me", "vault", "in"), 0o700),
		c.core.files.own.store.Add(store.Connection{ID: off.Connection, Label: "off", Type: "sftp", Options: map[string]string{"host": "127.0.0.1", "port": "1", "user": "ada"}})); err != nil {
		t.Fatal(err)
	}
	made, err := c.core.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationMove, Sources: wire.Sources(at(filepath.Join(base, "me", "vault"))), Target: &off})
	if err != nil {
		t.Fatal(err)
	}
	all := func(path string) []store.Connection {
		return []store.Connection{
			{ID: "c_in", Label: "in", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_vault", "in")}},
			{ID: "c_vault", Label: "vault", Type: "crypt", Options: hidden, BuildsOn: []wire.Reference{reference("", "c_both", "me/"+path)}},
			{ID: "c_both", Label: "both", Type: "combine", BuildsOn: []wire.Reference{reference("me", "c_me", "")}},
			{ID: "c_me", Label: "me", Type: "alias", BuildsOn: []wire.Reference{reference("", wire.LocalID, me.Path)}},
		}
	}
	_, err = c.core.AddAll(all("vault"), nil)
	if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || e.Details.Transfer != made.ID {
		t.Errorf("a folder that is about to go: %v", err)
	}
	if _, err := c.core.AddAll(all("other"), nil); err != nil {
		t.Errorf("the one beside it: %v", err)
	}
}

// A link in an encrypted folder leads to another place in it, and whoever uses it through the connection does everything right. But a link leads
// nobody into an encrypted folder with another password.
func TestLinksInAnEncryptedFolder(t *testing.T) {
	c, base := newClientOf(t), t.TempDir()
	if err := errors.Join(os.Mkdir(filepath.Join(base, "vault"), 0o700), os.Mkdir(filepath.Join(base, "other"), 0o700), os.WriteFile(filepath.Join(base, "plain.txt"), []byte("plain"), 0o600)); err != nil {
		t.Fatal(err)
	}
	made := func(label, connection, path string) string {
		t.Helper()
		one, err := c.core.Create(t.Context(), wire.NewConnection{Label: label, Type: "crypt", MakePassword: true, BuildsOn: []wire.Reference{reference("", connection, path)}})
		if err != nil {
			t.Fatal(err)
		}
		return one.ID
	}
	vault, other := made("Vault", wire.LocalID, at(filepath.Join(base, "vault")).Path), made("Other", wire.LocalID, at(filepath.Join(base, "other")).Path)
	onDisk := func(connection, path string) string {
		t.Helper()
		p, err := c.core.files.Below(t.Context(), wire.Location{Connection: connection, Path: path}, wire.Folder)
		if err != nil {
			t.Fatal(err)
		}
		return "/" + p.Path
	}
	for _, path := range []string{"photos", "inner"} {
		if _, err := c.core.NewFolder(t.Context(), vault, wire.NewFolder{Path: path}); err != nil {
			t.Fatal(err)
		}
	}
	made("Inner", vault, "inner")
	if err := errors.Join(os.Symlink(onDisk(vault, "photos"), onDisk(vault, "latest")), os.Symlink(onDisk(other, ""), onDisk(vault, "to other")), os.Symlink(onDisk(vault, "inner"), onDisk(vault, "to inner")),
		os.Symlink(onDisk(vault, "photos"), onDisk(other, "to vault")), os.Symlink(onDisk(vault, "photos"), filepath.Join(base, "link"))); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		connection, path, refused string
	}{
		{vault, "latest", ""}, {vault, "to other", "Use “Other”"}, {vault, "to inner", "Use “Inner”"}, {other, "to vault", "Use “Vault”"}, {wire.LocalID, at(filepath.Join(base, "link")).Path, "Use “Vault”"},
	} {
		target := wire.Location{Connection: test.connection, Path: test.path}
		copied, copyErr := c.core.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(at(filepath.Join(base, "plain.txt"))), Target: &target})
		_, fileErr := c.core.NewFile(t.Context(), test.connection, wire.NewFile{Path: test.path + "/new.txt"})
		_, folderErr := c.core.NewFolder(t.Context(), test.connection, wire.NewFolder{Path: test.path + "/new"})
		for what, err := range map[string]error{"a copy": copyErr, "a new file": fileErr, "a new folder": folderErr, "programs": c.core.files.MayWrite(target)} {
			if test.refused == "" && err != nil || test.refused != "" && (err == nil || !strings.Contains(err.Error(), test.refused)) {
				t.Errorf("%s in %q: got %v, want %q", what, test.path, err, test.refused)
			}
		}
		if copyErr == nil {
			transferIn(t, c.core, copied.ID, wire.TransferFinished)
		}
	}
	if listing, err := c.core.Files(t.Context(), vault, "photos"); err != nil || len(listing.Entries) != 3 {
		t.Errorf("got %+v, %v", listing.Entries, err)
	}
}

// With other settings, a chunker or a compress shows other files, so what is built on it keeps it as it is. A union shows the same names.
func TestSettingsOfWhatOthersAreBuiltOn(t *testing.T) {
	c, base := newClientOf(t), t.TempDir()
	for _, test := range []struct {
		typ, name, value string
		code             wire.Code
	}{
		{"chunker", "start_from", "0", wire.CodeInUse},
		{"chunker", "chunk_size", "1Gi", ""},
		{"compress", "mode", "zstd", wire.CodeInUse},
		{"union", "search_policy", "newest", ""},
	} {
		what := test.typ + " " + test.name
		on := []wire.Reference{reference("", wire.LocalID, at(filepath.Join(base, "a")).Path)}
		if test.typ == "union" {
			on = append(on, reference("", wire.LocalID, at(filepath.Join(base, "b")).Path))
		}
		made, err := c.core.Create(t.Context(), wire.NewConnection{Label: what, Type: test.typ, BuildsOn: on})
		if err != nil {
			t.Fatal(what, err)
		}
		if _, err := c.core.Create(t.Context(), wire.NewConnection{Label: what + ", used", Type: "alias", BuildsOn: []wire.Reference{reference("", made.ID, "x")}}); err != nil {
			t.Fatal(what, err)
		}
		change := wire.ConnectionChange{Options: map[string]string{test.name: test.value}}
		if _, err := c.core.Update(t.Context(), made.ID, change); err != nil && wire.CodeOf(err) != test.code || err == nil && test.code != "" {
			t.Errorf("%s: got %v, want %q", what, err, test.code)
		}
		change.SameFiles = true
		if _, err := c.core.Update(t.Context(), made.ID, change); err != nil {
			t.Errorf("%s, with the same files: %v", what, err)
		}
	}
}
