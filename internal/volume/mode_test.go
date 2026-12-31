package volume

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// mode is what programs see of the permissions of something.
func (b *writeBench) mode(path string) fs.FileMode {
	b.coreBench.Helper()
	n := b.mustFind(path)
	if now := b.Now(n); now.Mode != n.Mode {
		b.Errorf("%s has the mode %o, and for whoever knows it already %o", path, n.Mode, now.Mode)
	}
	return n.Mode
}

// makes is a program that makes a file with some bits, writes and closes it.
func (b *writeBench) makes(by Program, path, text string, bits fs.FileMode) {
	b.coreBench.Helper()
	how := toSave
	how.Mode = bits
	above, name := split(path)
	f, err := b.Writable.Create(b.Context(), b.folder(above), name, how, by)
	if err != nil {
		b.Fatal(err)
	}
	b.writes(f, text, 0)
	b.closes(f)
}

// modeOfRow is who may use the file of a change, as the queue finds it.
func (b *writeBench) modeOfRow(path string) (mode string) {
	b.coreBench.Helper()
	err := b.db.Read(b.Context(), func(tx *sql.Tx) error {
		c, isThere, err := changes.At(tx, wire.Location{Connection: "c_1", Path: path})
		if err == nil && !isThere {
			err = errors.New("there is no change")
		}
		if mode = "usual"; c.Mode != nil {
			mode = fmt.Sprintf("%o, %s", c.Mode.Bits, c.Mode.From)
		}
		return err
	})
	if err != nil {
		b.Fatalf("%s: %v", path, err)
	}
	return mode
}

// A private file has taken the place of one that all can read, and has got another name before it was sent. If it is given up then, the file of the server
// is there again, with its own permissions: an editor gives them to the next version.
func TestModeOfTheFileBelowAChange(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("docs/a", "old").mode = 0o644
		b.is("the mode at first", b.mode("docs/a"), fs.FileMode(0o644))
		b.makes(p, "docs/new", "private", 0o600)
		b.renames(p, "docs/new", "docs/a", "")
		b.renames(p, "docs/a", "docs/b", "")
		b.is("the mode of the new version", b.mode("docs/b"), fs.FileMode(0o600))
		b.gives("docs/b", true)
		b.is("the content", b.readsAs(p, "docs/b"), "old")
		b.is("the mode", b.mode("docs/b"), fs.FileMode(0o644))
	})
}

// Somebody has replaced a file, and a program finds that out when it opens it, because the list is older. Then a program makes the file private, and
// another one reads it. That open finds the same file, and what it says about the permissions counts, and not what the first one has said.
func TestWriteModeOfAFileThatIsRead(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.set(func() { b.delay = 10 * time.Second })
		b.put("docs/a", "old").mode = 0o644
		b.mustFind("docs/a")
		b.set(func() { b.delay = 0 })
		b.put("docs/a", "of somebody").mode = 0o644
		b.is("the new content", b.readsAs(program(1), "docs/a"), "of somebody")
		time.Sleep(time.Second)
		if err := b.Writable.SetMode(b.Context(), b.mustFind("docs/a"), 0o600, program(1)); err != nil {
			t.Fatal(err)
		}
		b.is("the mode", b.mode("docs/a"), fs.FileMode(0o600))
		time.Sleep(time.Second)
		b.is("the content", b.readsAs(program(2), "docs/a"), "of somebody")
		b.is("the mode after that", b.mode("docs/a"), fs.FileMode(0o600))
	})
}

// A program sees who can use a file at the server, and says it for its own ones. That goes along, also with the name of a conflict.
func TestWriteModes(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		for path, bits := range map[string]fs.FileMode{"open": 0o644, "secret": 0o600, "script": 0o755, "unknown": 0} {
			b.put(path, "text").mode = bits
		}
		b.is("the modes", fmt.Sprintf("%o", []fs.FileMode{b.mode("open"), b.mode("secret"), b.mode("script"), b.mode("unknown")}), fmt.Sprintf("%o", []fs.FileMode{0o644, 0o600, 0o755, 0}))

		// What is private stays private if the queue finds no file there any more, or another one.
		b.saves(p, "secret", "mine")
		b.is("a private file that is saved", b.modeOfRow("secret"), "600, base")
		b.is("its mode", b.mode("secret"), fs.FileMode(0o600))
		b.saves(p, "open", "mine")
		b.is("one that is open to all", b.modeOfRow("open"), "usual")

		b.makes(p, "key", "new", 0o600)
		b.is("a file that is made private", b.modeOfRow("key"), "600, made")
		b.is("its mode", b.mode("key"), fs.FileMode(0o600))
		b.makes(p, "usual", "new", 0o644)
		b.is("a usual one", b.modeOfRow("usual"), "usual")
		b.is("its mode", b.mode("usual"), fs.FileMode(0o644))

		// As editors do it: another name for the old one, and a new file with the mode of the old one.
		b.renames(p, "script", "script~", "")
		b.makes(p, "script", "new", b.mode("script~"))
		b.is("a script", b.modeOfRow("script"), "755, made")
		b.makes(p, "temporary", "newer", 0o600)
		b.renames(p, "temporary", "usual", "")
		b.is("a private file over another one", b.modeOfRow("usual"), "600, made")

		time.Sleep(changes.Settle)
		b.send()
		for path, want := range map[string]fs.FileMode{"secret": 0o600, "key": 0o600, "usual": 0o600, "script": 0o755, "script~": 0o755, "open": 0o644} {
			if got := b.mode(path); got != want { // the server says it only in its next list
				t.Errorf("right after it was sent, %s has the mode %o", path, got)
			}
		}
	})
}

// chmod is for what waits, and for what the server has. It says so if the server refuses, and does nothing where nobody knows permissions.
func TestWriteSetMode(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		set := func(path string, bits fs.FileMode) error {
			return b.Writable.SetMode(t.Context(), b.mustFind(path), bits, Program{})
		}
		b.put("docs/there", "text").mode = 0o644
		b.saves(p, "docs/new", "new")
		if err := errors.Join(set("docs/new", 0o600), set("docs/there", 0o600), set("docs", 0o700)); err != nil {
			t.Fatal(err)
		}
		b.is("what waits", b.modeOfRow("docs/new"), "600, set")
		b.is("the modes", fmt.Sprintf("%o", []fs.FileMode{b.mode("docs/new"), b.mode("docs/there"), b.mode("docs")}), fmt.Sprintf("%o", []fs.FileMode{0o600, 0o600, 0o700}))
		b.is("at the server", fmt.Sprintf("%o", []fs.FileMode{b.files["docs/there"].mode, b.files["docs"].mode}), fmt.Sprintf("%o", []fs.FileMode{0o600, 0o700}))

		// It is open, and was sent. The next version must not be open to more people either.
		f := b.mustOpen(p, "docs/new", toAppend)
		time.Sleep(changes.Settle)
		b.send()
		b.is("sent", b.at("docs/new"), "new")
		if err := set("docs/new", 0o640); err != nil {
			t.Fatal(err)
		}
		b.is("at the server", b.files["docs/new"].mode, fs.FileMode(0o640))
		b.is("the next version", b.modeOfRow("docs/new"), "640, base")
		f.Close()

		// Somebody else opens a file at the server. The next list says it, and then the folder does not show any more that it is private.
		b.set(func() { b.files["docs/there"].mode = 0o644 })
		time.Sleep(longestList)
		b.is("opened at the server", b.mode("docs/there"), fs.FileMode(0o644))
		if err := set("docs/there", 0o600); err != nil {
			t.Fatal(err)
		}

		if err := b.Writable.SetMode(t.Context(), b.Writable.Root(), 0o777, Program{}); err != nil || b.files[""].mode != 0 {
			t.Errorf("the folder of the volume: %v, and it has %o", err, b.files[""].mode)
		}
		b.set(func() { b.coreServer.fails["docs/there"] = wire.Errorf(wire.CodeRemoteDenied, "no") })
		if err := set("docs/there", 0o644); wire.CodeOf(err) != wire.CodeRemoteDenied || b.mode("docs/there") != 0o600 {
			t.Errorf("refused: %v, and it shows %o", err, b.mode("docs/there"))
		}
		b.set(func() { delete(b.coreServer.fails, "docs/there"); b.knowsNoModes = true })
		if err := set("docs/there", 0o644); err != nil || b.mode("docs/there") != 0o600 {
			t.Errorf("without permissions: %v, and it shows %o", err, b.mode("docs/there"))
		}
	})
}

// Programs give a new file the permissions that they see at the old one. So an open file shows those of now, whoever has changed them.
func TestWriteModeOfAnOpenFile(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("reads", "text").mode = 0o644
		b.put("can write", "text").mode = 0o644
		for name, how := range map[string]Access{"reads": toRead, "can write": toChange} {
			f := b.mustOpen(p, name, how)
			if err := b.Writable.SetMode(t.Context(), b.mustFind(name), 0o600, p); err != nil {
				t.Error(err)
			}
			b.is(name+": after chmod", f.Node().Mode, fs.FileMode(0o600))
			b.renames(p, name, name+".old", "")
			b.set(func() { b.files[name+".old"].mode = 0o640 })
			time.Sleep(longestList)
			b.mustFind(name + ".old")
			b.is(name+": after somebody else has changed it, and with another name", f.Node().Mode, fs.FileMode(0o640))
			b.put(name+".old", "another text").mode = 0o666
			time.Sleep(longestList)
			b.mustFind(name + ".old")
			b.is(name+": after another file has taken its place", f.Node().Mode&0o044, fs.FileMode(0o040))
			b.closes(f)
		}
	})
}

// A folder can be deleted and made anew through another volume. Whoever has the old one open does not mean the new one.
func TestWriteSetModeOfAFolderThatWasMadeAnew(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		other := b.volume("")
		if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "docs", 0o755, Program{}); err != nil {
			t.Fatal(err)
		}
		old := b.mustFind("docs")
		b.renames(program(1), "docs", "letters", "")
		old.Path = "letters"
		if err := b.Writable.SetMode(t.Context(), old, 0o750, Program{}); err != nil {
			t.Errorf("after a rename: %v", err)
		}
		err := other.RemoveFolder(t.Context(), other.Root(), "letters", Program{})
		if err == nil {
			_, err = other.MakeFolder(t.Context(), other.Root(), "letters", 0o700, Program{})
		}
		if err != nil {
			t.Fatal(err)
		}
		b.fails("a folder that was made anew", b.Writable.SetMode(t.Context(), old, 0o755, Program{}), wire.CodeChanged)
		b.is("at the server", b.files["letters"].mode, fs.FileMode(0o700))
	})
}

// The permissions of an open file that has lost its place are not for what has that by now. They go along with it to another name.
func TestWriteSetModeOfAFileThatLostItsPlace(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p, other := program(1), program(2)
		b.put("there", "public").mode = 0o644
		n := b.mustFind("there")
		b.put("there", "a secret").mode = 0o600
		time.Sleep(longestList)
		b.mustFind("there")
		b.fails("a file that somebody else has replaced", b.Writable.SetMode(t.Context(), n, 0o644, p), wire.CodeChanged)
		b.is("at the server", b.files["there"].mode, fs.FileMode(0o600))

		// A program that has it open still has the old File, and means the same one.
		n = b.mustFind("there")
		b.renames(other, "there", "here", "")
		n.Path = "here"
		if err := b.Writable.SetMode(t.Context(), n, 0o640, p); err != nil {
			t.Error(err)
		}
		b.is("at the server", b.files["here"].mode, fs.FileMode(0o640))

		for name, path := range map[string]string{"replaced": "", "just replaced": "just replaced"} { // the front knows it a moment later
			b.saves(p, name, "one, ")
			f := b.mustOpen(p, name, toAppend)
			b.saves(other, name+".tmp", "another one")
			b.renames(other, name+".tmp", name, "")
			n = f.Node()
			n.Path = path
			if err := b.Writable.SetMode(t.Context(), n, 0o600, p); err != nil {
				t.Error(err)
			}
			b.writes(f, "a secret", AtEnd)
			b.closes(f)
			time.Sleep(changes.Settle)
			for _, path := range b.send() {
				if want := map[bool]fs.FileMode{true: 0o644, false: 0o600}[path == name]; b.files[path].mode != want {
					t.Errorf("%s: %s has %o at the server", name, path, b.files[path].mode)
				}
			}
		}
	})
}

// A server says yes to the permissions of a private file and keeps none. As soon as it has the file, nobody must believe that others cannot
// read it, also if a program looks before the core has heard of the end of the sending.
func TestWritePrivateFileThatIsOpenThere(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.writeSteps.set(func() { b.keepsNone = true })
		b.makes(p, "key", "secret", 0o600)
		time.Sleep(changes.Settle)
		n := b.mustFind("key")
		tells := b.sendsUntold("key")
		b.writeSteps.set(func() { b.timeless = true })
		if err := b.Writable.SetTime(t.Context(), n, time.Now(), p); !errors.Is(err, errors.ErrUnsupported) {
			t.Error(err)
		}
		b.common.writes.told(changes.News{Changes: []int64{1}})
		b.is("while the core does not know", b.mode("key"), fs.FileMode(0o644))
		tells()
		b.is("afterwards", b.mode("key"), fs.FileMode(0o644))
	})
}

// A private file is opened to all while its next version waits. As soon as that is at the server, the folder shows it.
func TestWriteModeOfTheNextVersion(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.makes(p, "key", "one", 0o600)
		time.Sleep(changes.Settle)
		b.send()
		b.is("at the server", b.files["key"].mode, fs.FileMode(0o600))
		b.is("its mode", b.mode("key"), fs.FileMode(0o600))
		b.saves(p, "key", "two")
		if err := b.Writable.SetMode(t.Context(), b.mustFind("key"), 0o644, p); err != nil {
			t.Fatal(err)
		}
		b.is("while it waits", b.mode("key"), fs.FileMode(0o644))
		time.Sleep(changes.Settle)
		b.send()
		b.is("at the server", b.files["key"].mode, fs.FileMode(0o644))
		b.is("its mode", b.mode("key"), fs.FileMode(0o644))
	})
}

// A program closes a file for others at the moment in which the server has just got it, and the core does not know that yet. The one at the
// server is closed. If its time cannot be changed there, the program hears that.
func TestWriteSetModeOfWhatHasJustArrived(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "key", "secret")
		time.Sleep(changes.Settle)
		n := b.mustFind("key")
		tells := b.sendsUntold("key")
		b.writeSteps.set(func() { b.timeless = true })
		if err := b.Writable.SetTime(t.Context(), n, time.Now(), p); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("its time: %v", err)
		}
		b.saves(p, "other", "secret")
		time.Sleep(changes.Settle)
		m := b.mustFind("other")
		more := b.sendsUntold("other")
		if err := b.Writable.SetMode(t.Context(), m, 0o600, p); err != nil {
			t.Fatal(err)
		}
		tells()
		more()
		b.is("at the server", b.files["other"].mode, fs.FileMode(0o600))
		b.is("its mode", b.mode("other"), fs.FileMode(0o600))
	})
}

// A folder that a program makes private is closed before anything is in it. If the server does not do that, the program hears of it.
func TestWritePrivateFolder(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		makes := func(name string, bits fs.FileMode) (fs.FileMode, error) {
			n, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), name, bits, Program{})
			return n.Mode, err
		}
		if mode, err := makes("private", 0o700); err != nil || mode != 0o700 || b.files["private"].mode != 0o700 || b.mode("private") != 0o700 {
			t.Errorf("a private folder has %o, and at the server %o: %v", mode, b.files["private"].mode, err)
		}
		if mode, err := makes("usual", 0o755); err != nil || mode != 0 || b.files["usual"].mode != 0 {
			t.Errorf("a usual one has %o, and at the server %o: %v", mode, b.files["usual"].mode, err)
		}
		b.set(func() { b.knowsNoModes = true })
		if mode, err := makes("other", 0o700); err != nil || mode != 0 {
			t.Errorf("without permissions, it shows %o: %v", mode, err)
		}
		b.makes(program(1), "key", "a", 0o600)
		if err := b.Writable.SetMode(t.Context(), b.mustFind("key"), 0o600, Program{}); err != nil {
			t.Error(err)
		}
		b.is("a private file there", b.modeOfRow("key"), "usual")
		b.is("its mode", b.mode("key"), fs.FileMode(0))
	})
}
