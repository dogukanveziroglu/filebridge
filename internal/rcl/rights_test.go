package rcl

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"

	pkgsftp "github.com/pkg/sftp"
)

// fakeFile is a file whose server refuses some changes. It notes whether the file was ever open to somebody who
// may not read the old one.
type fakeFile struct {
	now                                           Rights
	was                                           Rights
	noChmod, noOwner, noGroup, noList, noRemoving error
	ignoresChmod, ignoresOwner                    bool
	takes                                         func(now, mode fs.FileMode) fs.FileMode // what it makes of a mode, if that is not all of it
	isLost                                        bool                                    // the connection
	leaked                                        bool
}

func (f *fakeFile) check() {
	allowed := f.was.mode
	switch hasList := slices.Equal(f.now.list, f.was.list); {
	case !hasList && f.was.list != nil:
		allowed &= 0o700 // nobody knows whom the list has shut out
	case !hasList, f.now.gid != f.was.gid:
		both := allowed >> 3 & allowed & 0o7 // the group and the others are other people
		allowed = allowed&0o700 | both<<3 | both
	}
	f.leaked = f.leaked || f.now.mode&^allowed&forOthers != 0
}

func (f *fakeFile) rights() (Rights, error) {
	if f.isLost {
		return Rights{}, pkgsftp.ErrSSHFxConnectionLost
	}
	return f.now, nil
}

func (f *fakeFile) chmod(mode fs.FileMode) error {
	if f.noChmod != nil {
		return f.noChmod
	}
	switch {
	case f.takes != nil:
		f.now.mode = f.takes(f.now.mode, mode)
	case !f.ignoresChmod:
		f.now.mode = mode
	}
	f.check()
	return nil
}

func (f *fakeFile) chown(uid, gid int) error {
	if uid != f.now.uid && f.noOwner != nil {
		return f.noOwner
	}
	if gid != f.now.gid && f.noGroup != nil {
		return f.noGroup
	}
	if f.ignoresOwner {
		return nil
	}
	f.now.uid, f.now.gid = uid, gid
	f.check()
	return nil
}

func (f *fakeFile) setList(list []byte) error {
	if list == nil && f.noRemoving != nil {
		return f.noRemoving
	}
	if list != nil && f.noList != nil {
		return f.noList
	}
	f.now.list = list
	if list != nil {
		f.now.mode = f.was.mode // which is in the list
	}
	f.check()
	return nil
}

func (f *fakeFile) close() {}

func TestTakeRights(t *testing.T) {
	denied := &os.PathError{Op: "change", Path: "x", Err: os.ErrPermission}
	list, inherited := []byte("the list"), []byte("that of the folder")
	letsGroupRead := func(now, mode fs.FileMode) fs.FileMode { return mode | now&0o040 }
	onlyReadOnly := func(now, mode fs.FileMode) fs.FileMode { // as a disk of Windows, which knows nothing else
		if mode&0o200 == 0 {
			return now &^ 0o222
		}
		return now | 0o200
	}
	for name, test := range map[string]struct {
		was, now  Rights
		file      fakeFile
		want      fs.FileMode
		warns     bool
		err       error
		keepsNone bool
	}{
		"private file":          {was: Rights{mode: 0o600}, now: Rights{mode: 0o600}, want: 0o600},
		"program":               {was: Rights{mode: 0o755}, now: Rights{mode: 0o600}, want: 0o755},
		"closed for its owner":  {was: Rights{mode: 0o040}, now: Rights{mode: 0o600}, want: 0o440},
		"new file was open":     {was: Rights{mode: 0o600}, now: Rights{mode: 0o664}, want: 0o600},
		"other group":           {was: Rights{mode: 0o660, gid: 7}, now: Rights{mode: 0o664}, want: 0o660},
		"other owner":           {was: Rights{mode: 0o640, uid: 7, gid: 7}, now: Rights{mode: 0o600}, want: 0o640},
		"owner of others":       {was: Rights{mode: 0o640, uid: 7, gid: 7}, now: Rights{mode: 0o600}, file: fakeFile{noOwner: denied}, want: 0o640, warns: true},
		"private, of others":    {was: Rights{mode: 0o600, uid: 7}, now: Rights{mode: 0o600}, file: fakeFile{noOwner: denied}, want: 0o600, warns: true},
		"group of others":       {was: Rights{mode: 0o664, gid: 7}, now: Rights{mode: 0o664}, file: fakeFile{noGroup: denied}, want: 0o644, warns: true},
		"closed for a group":    {was: Rights{mode: 0o604, gid: 7}, now: Rights{mode: 0o600}, file: fakeFile{noGroup: denied}, want: 0o600, warns: true},
		"less for a group":      {was: Rights{mode: 0o757, gid: 7}, now: Rights{mode: 0o600}, file: fakeFile{noGroup: denied}, want: 0o755, warns: true},
		"open for all":          {was: Rights{mode: 0o666, gid: 7}, now: Rights{mode: 0o600}, file: fakeFile{noGroup: denied}, want: 0o666},
		"readable for all":      {was: Rights{mode: 0o444, gid: 7}, now: Rights{mode: 0o644}, file: fakeFile{noGroup: denied}, want: 0o444},
		"list for nobody":       {was: Rights{mode: 0o600, list: list}, now: Rights{mode: 0o600}, file: fakeFile{noList: denied}, want: 0o600},
		"list":                  {was: Rights{mode: 0o660, list: list}, now: Rights{mode: 0o664}, want: 0o660},
		"list and group":        {was: Rights{mode: 0o660, gid: 7, list: list}, now: Rights{mode: 0o664}, file: fakeFile{noGroup: denied}, want: 0o600, warns: true},
		"list that shuts out":   {was: Rights{mode: 0o644, list: list}, now: Rights{mode: 0o600}, file: fakeFile{noList: denied}, want: 0o600, warns: true},
		"no lists":              {was: Rights{mode: 0o660, list: list}, now: Rights{mode: 0o600}, file: fakeFile{noList: errors.ErrUnsupported}, want: 0o600, warns: true},
		"list of the folder":    {was: Rights{mode: 0o644}, now: Rights{mode: 0o664, list: inherited}, want: 0o644},
		"list stays":            {was: Rights{mode: 0o644}, now: Rights{mode: 0o600, list: inherited}, file: fakeFile{noRemoving: denied}, err: os.ErrPermission},
		"nothing can change":    {was: Rights{mode: 0o777}, now: Rights{mode: 0o777}, file: fakeFile{noChmod: denied}, want: 0o777},
		"cannot be opened":      {was: Rights{mode: 0o644}, now: Rights{mode: 0o600}, file: fakeFile{noChmod: denied}, want: 0o600, warns: true},
		"cannot be closed":      {was: Rights{mode: 0o600}, now: Rights{mode: 0o644}, file: fakeFile{noChmod: denied}, err: ErrTooOpen},
		"says that it is":       {was: Rights{mode: 0o600}, now: Rights{mode: 0o644}, file: fakeFile{ignoresChmod: true}, err: ErrTooOpen, keepsNone: true},
		"takes only a part":     {was: Rights{mode: 0o600}, now: Rights{mode: 0o666}, file: fakeFile{takes: letsGroupRead}, err: ErrTooOpen},
		"has only a part":       {was: Rights{mode: 0o700}, now: Rights{mode: 0o740}, file: fakeFile{takes: letsGroupRead}, err: ErrTooOpen},
		"knows only read-only":  {was: Rights{mode: 0o400}, now: Rights{mode: 0o777}, file: fakeFile{takes: onlyReadOnly}, err: ErrTooOpen, keepsNone: true},
		"says it has the group": {was: Rights{mode: 0o664, gid: 7}, now: Rights{mode: 0o664}, file: fakeFile{ignoresOwner: true}, want: 0o644, warns: true},
		"cannot get its group":  {was: Rights{mode: 0o600, gid: 7}, now: Rights{mode: 0o644}, file: fakeFile{noChmod: denied}, err: ErrTooOpen},
		"connection lost":       {was: Rights{mode: 0o600}, now: Rights{mode: 0o644}, file: fakeFile{isLost: true}, err: pkgsftp.ErrSSHFxConnectionLost},
	} {
		file := test.file
		file.was, file.now = test.was, test.now
		wasOpen := file.leaked
		for range 2 { // it can be called again
			warning, err := takeRights(test.was, &file)
			if !errors.Is(err, test.err) || errors.Is(err, ErrKeepsNone) != test.keepsNone || (warning != "") != test.warns {
				t.Errorf("%s: %q, %v", name, warning, err)
			}
			if err == nil && file.now.mode != test.want {
				t.Errorf("%s: got %o, want %o", name, file.now.mode, test.want)
			}
			if err == nil && file.leaked != wasOpen {
				t.Errorf("%s: more people could read it for a moment", name)
			}
		}
	}
}

// What a new file may be open for is less if it does not have the group or the access list of the old one.
func TestRightsForANewFile(t *testing.T) {
	list := []byte("the list")
	for _, test := range []struct {
		was       Rights
		same, not fs.FileMode
	}{
		{Rights{mode: 0o600}, 0, 0},
		{Rights{mode: 0o644}, 0o044, 0o044},
		{Rights{mode: 0o664}, 0o064, 0o044},
		{Rights{mode: 0o640}, 0o040, 0},
		{Rights{mode: 0o604}, 0o004, 0},
		{Rights{mode: 0o777, list: list}, 0o077, 0},
	} {
		if same, not := test.was.forNew(true), test.was.forNew(false); same != test.same || not != test.not {
			t.Errorf("%o: got %o and %o, want %o and %o", test.was.mode, same, not, test.same, test.not)
		}
	}
}
