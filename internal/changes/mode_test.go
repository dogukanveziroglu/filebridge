package changes

import (
	"database/sql"
	"io/fs"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Whom a program has shut out gets nothing, and nobody gets more than with every new file at the server, unless the program has said so.
func TestModeOf(t *testing.T) {
	for _, test := range []struct {
		bits  fs.FileMode
		from  ModeFrom
		usual fs.FileMode // what the file would have otherwise
		isNew bool
		want  fs.FileMode
	}{
		{0o600, ModeMade, 0o644, true, 0o600},
		{0o640, ModeMade, 0o644, true, 0o640},
		{0o640, ModeMade, 0o600, true, 0o600},
		{0o644, ModeMade, 0o664, true, 0o664}, // a folder at the server for a group, which nobody here knows of
		{0o644, ModeMade, 0o600, true, 0o600},
		{0o755, ModeMade, 0o644, true, 0o755},
		{0o755, ModeMade, 0o600, true, 0o700},
		{0o700, ModeMade, 0o644, true, 0o700},
		{0o600, ModeMade, 0o644, false, 0o600}, // renamed over another file
		{0o755, ModeMade, 0o600, false, 0o700},
		{0o600, ModeSet, 0o644, false, 0o600},
		{0o644, ModeSet, 0o600, true, 0o644},
		{0o755, ModeSet, 0o644, false, 0o755},
		{0, ModeSet, 0o644, true, 0o400},       // or nobody could prove it
		{0o600, ModeBase, 0o644, false, 0o644}, // the file at the server counts, which somebody can have opened since
		{0o600, ModeBase, 0o644, true, 0o600},
		{0o640, ModeBase, 0o644, true, 0o600}, // its group can be another one
		{0o755, ModeBase, 0o644, true, 0o755},
	} {
		m := NewMode(test.bits, test.from)
		if got := m.Of(test.usual, test.isNew); got != test.want {
			t.Errorf("%o, %s, instead of %o, new %v: %o, want %o", test.bits, test.from, test.usual, test.isNew, got, test.want)
		}
		if test.isNew && (m.Shuts() != (test.bits&0o044 != 0o044) || test.want&^m.Most()&0o077 != 0) {
			t.Errorf("%o, %s: shuts %v, and leaves %o", test.bits, test.from, m.Shuts(), m.Most())
		}
	}
	for _, bits := range []fs.FileMode{0, 0o644, 0o664, 0o666, 0o444} {
		if m := NewMode(bits, ModeMade); m != nil || m.Shuts() || m.Of(0o640, true) != 0o640 {
			t.Errorf("%o says %+v", bits, m)
		}
	}
}

// What the server had at one place says nothing about the file that is replaced at another one: that can be open to more people, or belong to another
// group. Of the bits of a program, nothing is another one there.
func TestModeElsewhere(t *testing.T) {
	for _, test := range []struct {
		bits  fs.FileMode
		from  ModeFrom
		usual fs.FileMode // of the file that it replaces
		want  fs.FileMode
	}{
		{0o600, ModeBase, 0o644, 0o600},
		{0o640, ModeBase, 0o644, 0o600},
		{0o755, ModeBase, 0o644, 0o755},
		{0o644, ModeBase, 0o640, 0o640},
		{0o060, ModeBase, 0o644, 0o600}, // what only its group could read
		{0o640, ModeMade, 0o644, 0o640},
		{0o644, ModeSet, 0o600, 0o644},
	} {
		if got := NewMode(test.bits, test.from).elsewhere().Of(test.usual, false); got != test.want {
			t.Errorf("%o, %s, in the place of %o: %o, want %o", test.bits, test.from, test.usual, got, test.want)
		}
	}
}

// A change remembers who may use its file, whatever becomes of it.
func TestModeOfAChange(test *testing.T) {
	t := newTable(test)
	private := NewMode(0o600, ModeMade)
	begin := func(path string, base *Base, mode *Mode) (c Change) {
		t.do(func(tx *sql.Tx) (err error) {
			c, err = Begin(tx, New{Volume: "v_1", At: place(path), File: path, Base: base, Empty: true, Mode: mode})
			return err
		})
		t.files[c.Next] = true
		return c
	}
	has := func(what string, c Change, want *Mode) {
		t.Helper()
		if is := t.get(c); (is.Mode == nil) != (want == nil) || want != nil && *is.Mode != *want {
			t.Errorf("%s: %+v, want %+v", what, is.Mode, want)
		}
	}
	c := begin("a", nil, private)
	has("a new file", c, private)
	var left Change
	t.do(func(tx *sql.Tx) (err error) {
		left, _, err = Broken(tx, c.N, wire.ChangeInterrupted, nil, t.now)
		return err
	})
	has("interrupted", left, private)
	t.do(func(tx *sql.Tx) error { return Retry(tx, left.N, new(place("b")), false, false, t.now) })
	has("tried again elsewhere", left, private)
	t.do(func(tx *sql.Tx) error { return Diverted(tx, left.N, place("b (conflict)"), nil) })
	has("after a conflict", left, private)

	// A file that is renamed over another one is not open to more people than that, unless its program has said so.
	secret := NewMode(0o600, ModeBase)
	over := func(mode, secret *Mode) Change {
		c := begin("new", nil, mode)
		t.whole(c, c.Next)
		t.do(func(tx *sql.Tx) error {
			_, err := Rename(tx, c.N, New{At: place("old"), Base: &Base{Size: 1}, Mode: secret}, t.now)
			return err
		})
		return c
	}
	for what, test := range map[string][2]*Mode{
		"nothing": {nil, secret}, "private": {private, private}, "to start": {NewMode(0o755, ModeMade), NewMode(0o700, ModeMade)}, "set": {NewMode(0o644, ModeSet), NewMode(0o644, ModeSet)},
	} {
		c := over(test[0], secret)
		has("over a private file, "+what, c, test[1])
		t.do(func(tx *sql.Tx) error { return SetMode(tx, c.N, NewMode(0o640, ModeSet)) })
		has("after chmod", c, NewMode(0o640, ModeSet))
		t.now = t.now.Add(Settle)
		item := t.takes()[c.N]
		version := t.uploads(item)
		if err := t.try(func(tx *sql.Tx) error { return SetMode(tx, c.N, nil) }); err != ErrSending {
			t.Errorf("while it is sent: %v", err)
		}
		next := t.next(c, Beginning{})
		t.ends(item, "done", func(tx *sql.Tx) ([]int64, error) { return Sent(tx, c.N, version, Base{Size: 1}, t.now) })
		has("afterwards the server has it", c, NewMode(0o640, ModeBase))
		t.do(func(tx *sql.Tx) error { _, err := NotBegun(tx, c.N, next.Version); return err })
		delete(t.files, next.Version)
		t.do(func(tx *sql.Tx) error { _, err := Left(tx, c.N); return err })
	}

	// Together the two let nobody in, and that is not the same as a mode that nobody knows.
	if is := t.get(over(private, NewMode(0o060, ModeBase))); !is.Mode.Shuts() || is.Mode.Of(0o060, false)&0o077 != 0 {
		t.Errorf("a private file in the place of one for its group: %+v", is.Mode)
	}
}
