package connection

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the rules for the passwords of encrypted folders. rclone writes with a wrong one without a word, and then nobody can read all
// files with one password. So each password is tried in the folder before it is saved. See docs/design/lenses.md, "Passwords".

const (
	encrypted      = "crypt" // the type
	passwordOption = "password"
	secondOption   = "password2"
	// shortest is how many characters a password for a new folder needs. Whoever has the files can try passwords as long as they like.
	shortest = 12
)

// makePassword returns a password that nobody can guess: 125 random bits, in groups that people can write down. The hyphens belong to it.
func makePassword() string {
	text := rand.Text()
	groups := text[:5]
	for i := 5; i < 25; i += 5 {
		groups += "-" + text[i:i+5]
	}
	return groups
}

// passwords are those of an encrypted folder as somebody has typed them.
type passwords struct{ first, second string }

// into returns options with these passwords in place of the ones there.
func (p passwords) into(options map[string]string) map[string]string {
	all := withoutPasswords(options)
	if all[passwordOption] = p.first; p.second != "" {
		all[secondOption] = p.second
	}
	return all
}

// withoutPasswords returns the settings of an encrypted folder: how its names and contents are written. They are as lens.Setting writes them,
// because everybody here compares them, and an import brings them like that too.
func withoutPasswords(options map[string]string) map[string]string {
	settings := make(map[string]string, len(options)+2)
	maps.Copy(settings, options)
	delete(settings, passwordOption)
	delete(settings, secondOption)
	for name, value := range settings {
		settings[name] = lens.Setting(name, value)
	}
	return settings
}

// tryPasswords looks whether passwords open what is in a folder. It returns them in the form that has to be saved: older versions of rclone
// have changed what somebody typed.
func (s *Service) tryPasswords(ctx context.Context, folder wire.Reference, typed passwords, settings map[string]string) (wire.Look, passwords, error) {
	look, err := s.runtime.TryPassword(ctx, wire.NewLook{Connection: folder.Connection, Path: folder.Path, Password: typed.first, Password2: typed.second, Options: settings})
	if look.Password != "" {
		typed = passwords{look.Password, look.Password2}
	}
	return look, typed, err
}

// Look implements api.Backend.
func (s *Service) Look(ctx context.Context, n wire.NewLook) (wire.Look, error) {
	for _, typ := range []string{policy.Vault, encrypted} { // which cannot be in all the same places
		err := s.checkBases(store.Connection{Type: typ, BuildsOn: []wire.Reference{{Connection: n.Connection, Path: n.Path}}})
		if e, ok := errors.AsType[*wire.Error](err); ok && e.Details != nil {
			return wire.Look{}, e.WithMessage(e.Message).WithField("path")
		}
		if err != nil {
			return wire.Look{}, err
		}
		if typ != policy.Vault {
			continue
		}
		if look, isVault, err := s.lookAtVault(ctx, n); isVault {
			return look, err
		}
	}
	if n.Password == "" && n.Password2 != "" {
		return wire.Look{}, wire.Errorf(wire.CodeBadRequest, "the first password is missing").WithField(passwordOption)
	}
	for _, name := range []string{passwordOption, secondOption} {
		if _, ok := n.Options[name]; ok {
			return wire.Look{}, wire.Errorf(wire.CodeBadRequest, "%s is no setting; it has a field of its own", name).WithField("options")
		}
	}
	if err := s.catalog.Validate(encrypted, passwords{first: cmp.Or(n.Password, "none"), second: n.Password2}.into(n.Options)); err != nil {
		return wire.Look{}, err
	}
	if err := checkSuffix(n.Options); err != nil {
		return wire.Look{}, err
	}
	return s.runtime.TryPassword(ctx, n)
}

// checkSuffix refuses what cannot be the end of a name. With a slash in it, every file would get into another folder.
func checkSuffix(options map[string]string) error {
	suffix := options["suffix"]
	if !strings.ContainsAny(suffix, `/\／`) && !strings.ContainsFunc(suffix, unicode.IsControl) {
		return nil
	}
	return wire.Errorf(wire.CodeOptionInvalid, "%q cannot be the end of a name", suffix).WithField("suffix")
}

// createEncrypted saves an encrypted folder that has passed checked: a new one, or one with files that its password opens. isMade says that
// the engine has made the password.
func (s *Service) createEncrypted(ctx context.Context, c store.Connection, isMade bool) (wire.Created, error) {
	none := wire.Created{}
	if on, _ := strconv.ParseBool(c.Options["no_data_encryption"]); on {
		return none, wire.Errorf(wire.CodeOptionDenied, "with no_data_encryption, everybody who can read that folder can read the files").WithField("no_data_encryption")
	}
	if err := checkSuffix(c.Options); err != nil {
		return none, err
	}
	if _, err := s.runtime.Obscure(c.Type, c.Options); err != nil { // from here on, no log shows the passwords
		return none, err
	}
	folder, settings, typed := c.BuildsOn[0], withoutPasswords(c.Options), passwords{c.Options[passwordOption], c.Options[secondOption]}
	where := s.where(store.Connection{Type: c.Type, BuildsOn: c.BuildsOn})
	// A transfer can write where the look has been already, and end before the look does.
	isBusy := s.freeOf(c.BuildsOn, true)()
	var look wire.Look
	var err error
	if isMade { // it opens nothing, so the question is only whether anything is there
		look, err = s.runtime.TryPassword(ctx, wire.NewLook{Connection: folder.Connection, Path: folder.Path})
	} else {
		said := settings
		if len(said) == 0 {
			said = nil // so the look finds them out
		}
		look, typed, err = s.tryPasswords(ctx, folder, typed, said)
	}
	if err == nil {
		err = s.canBeUsed(folder, look, isMade)
	}
	if err != nil {
		return none, err
	}
	isNew := look.State == wire.LookEmpty
	switch {
	case isNew:
		if err = cmp.Or(isBusy, mayBeNew(typed, settings)); err == nil {
			err = s.mayBeThere(folder, settings)
		}
	case look.State == wire.LookUnknown && isShort(typed.first): // if all of it turns out to be empty, the first file keeps this one
		err = wire.Errorf(wire.CodeOptionInvalid, "Nothing that filebridge could read in “%s” shows whether this is its password, and a new encrypted folder needs one with at least %d characters. If there are encrypted files in it, see that filebridge can read them, and try again.",
			s.nameOf(folder), shortest).WithField(passwordOption)
	case len(settings) == 0:
		settings = look.Options
	}
	if err != nil {
		return none, err
	}
	if c.Options, err = s.runtime.Obscure(c.Type, typed.into(settings)); err != nil {
		return none, err
	}
	c.Settled = look.State == wire.LookFits
	recovery, err := s.runtime.Recovery(c) // before it is saved, or nobody would ever hear a password for which that is not possible
	if err == nil {
		err = s.add(&c, isNew, where)
	}
	if err != nil {
		return none, err
	}
	if isNew {
		// A transfer can have begun and ended between the look and this. From now on none gets past the password, so another look says whether it
		// stays: whoever has typed a new one has done it twice. Without that, the first change looks, and says what is in the way.
		if again, _, err := s.tryPasswords(ctx, folder, typed, settings); err == nil && (again.State == wire.LookEmpty && !again.Ours || again.State == wire.LookFits) {
			_ = s.store.Settle(c)
		}
		// The sheet says whether the password was tried, and people keep it. Somebody can have entered another one during that look.
		if saved, err := s.store.Connection(c.ID); err == nil && (saved.Settled || !maps.Equal(saved.Options, c.Options)) {
			if sheet, err := s.runtime.Recovery(saved); err == nil {
				c, recovery = saved, sheet
			}
		}
	}
	return wire.Created{Connection: s.withUsers(s.view(c)), Recovery: &recovery}, nil
}

// canBeUsed returns why a folder can be no encrypted one, after a look at it.
func (s *Service) canBeUsed(folder wire.Reference, look wire.Look, isMade bool) error {
	name := s.nameOf(folder)
	exists := func(format string, args ...any) error {
		return wire.Errorf(wire.CodeExists, format, args...).WithField("builds_on")
	}
	switch look.State {
	case wire.LookFits:
		if look.Inside != "" {
			return exists("The password is right, but nothing in “%s” itself is encrypted with it. The encrypted folder is “%s”. Open that one.", name, look.Inside)
		}
		return nil
	case wire.LookEmpty:
		if look.Ours {
			return exists("The trash in “%s” still has files that everybody there can read, or a copy there is not complete. Delete them for good first, or make the folder beside it.", name)
		}
		return nil
	case wire.LookMissing:
		return wire.Errorf(wire.CodePathNotFound, "“%s” does not exist. Make the folder first.", name).WithField("builds_on")
	case wire.LookPlain:
		return exists("There are files in “%s”, and none is encrypted. A new encrypted folder has to be empty. Make one beside it, and move them there.", name)
	case wire.LookUnknown:
		if isMade {
			return exists("filebridge has seen no file in “%s” so far, but not everything there. A new encrypted folder has to be empty. Make one beside it.", name)
		}
		return nil // before anything is written, the engine looks further
	case wire.LookOther:
		return errOtherSettings
	}
	if isMade {
		return exists("There are encrypted files in “%s” already. Open it with their password.", name)
	}
	return wire.Errorf(wire.CodeWrongPassword, "This is not the password of the files in “%s”, or its second password is missing or wrong. Nothing was changed.", name).WithField(passwordOption)
}

var errOtherSettings = wire.Errorf(wire.CodeWrongPassword, "The password is right, but the files were written with other settings.").WithField("options")

// nameOf returns the path of a folder, or the name of its connection if it is all of that.
func (s *Service) nameOf(folder wire.Reference) string {
	if folder.Path != "" {
		return folder.Path
	}
	base, _ := s.onTheWay(folder.Connection, nil)
	return base.Label
}

// mayBeNew refuses a password that somebody could guess, and settings that are only for files that were written with them.
func mayBeNew(typed passwords, settings map[string]string) error {
	if isShort(typed.first) {
		return wire.Errorf(wire.CodeOptionInvalid, "the password for a new encrypted folder needs at least %d characters: whoever has the files can try passwords as long as they like", shortest).WithField(passwordOption)
	}
	for name, value := range map[string]string{"filename_encryption": "obfuscate", "filename_encoding": "base64"} {
		if settings[name] == value {
			return wire.Errorf(wire.CodeOptionDenied, "%s=%s is only for a folder that has such names already", name, value).WithField(name)
		}
	}
	return nil
}

func isShort(password string) bool { return utf8.RuneCountInString(password) < shortest }

// mayBeThere refuses a new encrypted folder where nothing could be written, or where its files could not be deleted. In an object store, one
// long name in a hundred has a character that no request to delete can have. They are for services that count characters, and it counts bytes.
func (s *Service) mayBeThere(folder wire.Reference, settings map[string]string) error {
	base, err := s.onTheWay(folder.Connection, nil)
	if err != nil {
		return err
	}
	for _, server := range s.serversOf(base, folder.Path, 0) {
		switch {
		case policy.OnlyReads(server.Type):
			return wire.Errorf(wire.CodeCannotWrite, "filebridge only reads in “%s”, so nothing could be written into a new encrypted folder there.", server.Label).WithField("builds_on")
		case policy.TopOf(server.Type) == "bucket" && settings["filename_encoding"] == "base32768":
			return wire.Errorf(wire.CodeOptionDenied, "“%s” is an object store, where less fits with long names, and some of the files could not be deleted. Leave them out.", server.Label).WithField("filename_encoding")
		}
	}
	return nil
}

// isFree returns an error if a new encrypted folder would be in another one, or have one in it: what is written there would be noise in the
// other one, and nothing plain may be written past that.
func (s *Service) isFree(folder wire.Reference) error {
	lenses, at := s.runtime.Lenses(), wire.Location{Connection: folder.Connection, Path: folder.Path}
	other, err := lenses.Past(at, wire.Folder, time.Time{})
	if err == nil && other == "" {
		var inside []string
		inside, err = lenses.BuiltOn(append(lenses.Real(at), at)...)
		for _, id := range inside {
			if c, err := s.store.Connection(id); err == nil && c.Type == encrypted {
				other = id
			}
		}
	}
	if err != nil || other == "" {
		return err
	}
	taken := wire.Errorf(wire.CodeExists, "“%s” is the encrypted folder there already. Use that one, or make a folder beside it.", lenses.Label(other))
	taken.Details = &wire.Details{Field: "builds_on", Connection: other}
	return taken
}

// checkPassword is check for another password of an encrypted folder. Only one with which nothing was written can become another one, and only
// if the new one opens something there.
func (s *Service) checkPassword(ctx context.Context, c store.Connection, change wire.ConnectionChange) (ready, error) {
	r := ready{plan: plan{named: true, secret: true}, from: c, where: s.where(c), values: map[string]string{}}
	for _, name := range slices.Sorted(maps.Keys(change.Options)) {
		if name != passwordOption && name != secondOption {
			return r, wire.Errorf(wire.CodeOptionDenied, "%s says how the files in “%s” are written, so it stays as it is. For files with other settings, add the folder once more.", name, c.Label).WithField(name)
		}
	}
	switch root := change.Root; {
	case root != nil && *root != "":
		return r, checkRoot(c.Type, *root)
	case change.Where == "":
		return r, errNoWhere
	case change.Where != r.where:
		return r, errLeadsElsewhere
	}
	saved, err := s.runtime.Recovery(c)
	if err != nil && saved.Password == "" {
		return r, err
	}
	was := passwords{saved.Password, saved.Password2}
	typed := was
	if first, ok := change.Options[passwordOption]; ok {
		typed.first = first
	}
	if second, ok := change.Options[secondOption]; ok { // an empty one takes it away
		typed.second = second
	}
	switch isSame := typed == was; {
	case typed.first == "":
		return r, wire.Errorf(wire.CodeOptionInvalid, "the new password is empty").WithField(passwordOption)
	case isSame && c.Settled: // as after an answer that was lost
		return r, nil
	case !isSame:
		if r.values, err = s.runtime.Obscure(c.Type, typed.into(nil)); err != nil {
			return r, err
		}
	}
	if c.Settled {
		return r, nil // the store refuses it, and says why
	}
	look, fitting, err := s.tryPasswords(ctx, c.BuildsOn[0], typed, withoutPasswords(c.Options))
	if err != nil {
		return r, err
	}
	switch look.State {
	case wire.LookFits:
	case wire.LookOther:
		return r, errOtherSettings.WithMessage(errOtherSettings.Message + " Remove the connection and add the folder once more, and filebridge finds them out.")
	case wire.LookUnknown:
		return r, wire.Errorf(wire.CodeWrongPassword, "Nothing that filebridge could read in “%s” so far shows whether a password is right, so nothing was changed. Check the connection to look further.", c.Label)
	case wire.LookMissing, wire.LookEmpty, wire.LookPlain:
		return r, wire.Errorf(wire.CodeOptionDenied, "“%s” has no encrypted file, so no password can be tried there. If the folder is where it should be, remove the connection and make it again.", c.Label).WithField(passwordOption)
	default:
		return r, wire.Errorf(wire.CodeWrongPassword, "This is not the password of “%s”, or its second password is missing or wrong. Nothing was changed.", c.Label).WithField(passwordOption)
	}
	if fitting != typed {
		if r.values, err = s.runtime.Obscure(c.Type, fitting.into(nil)); err != nil {
			return r, err
		}
	}
	if len(r.values) > 0 && fitting.second == "" {
		r.values[secondOption] = "" // takes the old one away
	}
	r.settles = true
	return r, nil
}

// Recovery implements api.Backend. A vault gives only its protected key files. If rclone cannot write down the name of an encrypted folder,
// the passwords come without a sheet.
func (s *Service) Recovery(id string) (wire.Recovery, error) {
	c := store.Connection{}
	var err error
	if !isLocal(id) {
		if c, err = s.store.Connection(id); err != nil {
			return wire.Recovery{}, err
		}
	}
	if c.Type == policy.Vault {
		return vaultRecovery(c.Vault)
	}
	if c.Type != encrypted {
		return wire.Recovery{}, wire.Errorf(wire.CodeBadRequest, "“%s” is no encrypted folder, so it has no password of its own", cmp.Or(c.Label, id))
	}
	recovery, err := s.runtime.Recovery(c)
	if recovery.Password != "" && wire.CodeOf(err) == wire.CodeBadRequest {
		return recovery, nil
	}
	return recovery, err
}

// topOf returns what the names in a folder are the names of, if nobody can choose them there: "bucket", "share", "drive", or "part" for the root of a
// combine. For every other folder it is "". It asks no server, and a path that is encrypted can stay as it is, because only the number of
// names in it counts.
func (s *Service) topOf(at wire.Reference, together []store.Connection) (what string, err error) {
	for range lens.Most + 1 { // for more, see deep
		c, err := s.onTheWay(at.Connection, together)
		if err != nil {
			return "", err
		}
		if !policy.IsLens(c.Type) || len(c.BuildsOn) == 0 {
			switch {
			case strings.Trim(c.Root, "/") != "" || at.Path != "":
				return "", nil
			case isLocal(c.ID) && s.HasDrives:
				return "drive", nil
			}
			return policy.TopOf(c.Type), nil
		}
		next, path := c.BuildsOn[0], at.Path
		if c.Type == "combine" {
			if path == "" {
				return "part", nil
			}
			name, rest, _ := strings.Cut(path, "/")
			i := slices.IndexFunc(c.BuildsOn, func(r wire.Reference) bool { return r.Name == name })
			if i < 0 {
				return "", nil // whoever looks there hears it
			}
			next, path = c.BuildsOn[i], rest
		}
		at = wire.Reference{Connection: next.Connection, Path: strings.Trim(next.Path+"/"+path, "/")}
	}
	return "", nil
}
