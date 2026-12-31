package rcl

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"golang.org/x/text/unicode/norm"
)

// This file tries a password that somebody has typed, and finds out with which settings the names were written.

// attempt is one form of the passwords, with the keys for the settings that can be told from the names alone.
type attempt struct {
	password, password2 string
	keys                []*lens.Key
}

// newAttempt makes the keys. With no settings at all, these are the ones with which names are encrypted.
func (r *Runtime) newAttempt(password, password2 string, settings map[string]string) (attempt, error) {
	options := maps.Clone(settings)
	if options == nil {
		options = map[string]string{}
	}
	delete(options, "password2")
	for name, password := range map[string]string{"password": password, "password2": password2} {
		if password == "" {
			continue
		}
		hidden, err := obscure.Obscure(password)
		if err != nil {
			return attempt{}, err
		}
		options[name] = hidden
	}
	r.learnAll("crypt", options)
	first, err := lens.NewKey(options)
	if err != nil {
		return attempt{}, err
	}
	a := attempt{password: password, password2: password2, keys: []*lens.Key{first}}
	if settings == nil {
		for _, encoding := range encodings[1:] {
			k, err := first.With(map[string]string{"filename_encoding": encoding})
			if err != nil {
				return attempt{}, err
			}
			a.keys = append(a.keys, k)
		}
	}
	return a, nil
}

// encodings are those of encrypted names. The first one is the usual one.
var encodings = []string{"base32", "base64", "base32768"}

// TryPassword looks whether a password opens what is in a folder. It changes nothing there. With Options, also with an empty map, the names
// have to fit these settings. Without them, that is nil, it finds them out.
func (r *Runtime) TryPassword(ctx context.Context, n wire.NewLook) (wire.Look, error) {
	s := r.newSearch(wire.Location{Connection: n.Connection, Path: n.Path})
	if n.Password == "" {
		if err := s.run(ctx, nil, nil); err != nil {
			return wire.Look{}, err
		}
		return s.look(s.judge(nil, false), nil), nil
	}
	// As it was typed, and in the form that rclone made of it before v1.75, if that is another one.
	passwords := [][2]string{{n.Password, n.Password2}}
	if other := [2]string{norm.NFKC.String(n.Password), norm.NFKC.String(n.Password2)}; other != passwords[0] {
		passwords = append(passwords, other)
	}
	if made := asMade(n.Password); made != "" && made != n.Password {
		passwords = append(passwords, [2]string{made, n.Password2})
	}
	var tries []attempt
	var keys []*lens.Key
	var owner []int
	for i, password := range passwords {
		try, err := r.newAttempt(password[0], password[1], n.Options)
		if err != nil {
			return wire.Look{}, err
		}
		tries, keys, owner = append(tries, try), append(keys, try.keys...), append(owner, slices.Repeat([]int{i}, len(try.keys))...)
	}
	// Somebody has typed this and waits for it. So it goes on until something there can say whether it is right, or everything was seen.
	if _, err := s.until(ctx, r.limits.typed, keys, owner); err != nil {
		return wire.Look{}, err
	}

	// The names decide if no block has opened. Without any of the two, it is the password as it was typed.
	best, most := 0, 0
	for i, try := range tries {
		for _, k := range try.keys {
			if proven := s.proven(k); s.opener < 0 && proven > most {
				best, most = i, proven
			}
		}
	}
	if s.opener >= 0 {
		best = s.opener
	}
	try := tries[best]
	key, options, unsure := try.keys[0], n.Options, []string{}
	if n.Options == nil {
		var err error
		if key, options, unsure, err = s.settings(ctx, try); err != nil {
			return wire.Look{}, err
		}
	}
	look := s.look(s.judge(key, s.opener >= 0), unsure)
	if look.State == wire.LookFits || look.State == wire.LookUnknown && s.opener >= 0 {
		maps.Copy(look.Options, options)
		maps.DeleteFunc(look.Options, func(name, value string) bool { return !lens.Matters(name, value) && !slices.Contains(unsure, name) })
		if best > 0 {
			look.Password, look.Password2 = try.password, try.password2
		}
	} else {
		look.Unsure = []string{}
	}
	return look, nil
}

func (s *search) look(v verdict, unsure []string) wire.Look {
	names := []wire.LookName{}
	if v.state == wire.LookFits && v.names != nil { // with another password, readable names open too
		names = v.names
	}
	return wire.Look{State: v.state, Options: map[string]string{}, Names: names, Entries: v.entries, Foreign: v.foreign, First: v.first, Unsure: unsure, Ours: s.hasOurs, Inside: v.inside}
}

// proven returns how many names say that the password of a key is right.
func (s *search) proven(k *lens.Key) (count int) {
	for _, e := range s.all {
		if shown, ok := k.Opens(e.above, e.Name, e.Kind); ok && !e.isOurs && k.Proves(shown) && shown != e.Name {
			count++
		}
	}
	return count
}

// settings finds out how the names were written, once a password is right. unsure are the settings that nobody can tell from them. If the
// password is wrong, they do not matter.
func (s *search) settings(ctx context.Context, try attempt) (key *lens.Key, options map[string]string, unsure []string, err error) {
	key, options, unsure = try.keys[0], map[string]string{}, []string{}
	most := 0
	for i, k := range try.keys {
		if proven := s.proven(k); proven > most {
			most, key = proven, k
			options["filename_encoding"] = encodings[i]
		}
	}
	for i, k := range try.keys { // the file that has opened can have got another name since
		if most == 0 && slices.ContainsFunc(s.all, func(e *seen) bool { return e.isOpened && isRenamed(e, k) }) {
			most, key = 1, k
			options["filename_encoding"] = encodings[i]
		}
	}
	if most == 0 {
		if s.opener < 0 {
			return key, options, unsure, nil
		}
		files, err := s.sealedFiles(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(files) == 0 { // only an unfinished copy of filebridge has opened
			return key, options, []string{"filename_encryption", "directory_name_encryption"}, nil
		}
		options["filename_encryption"] = "obfuscate"
		if key, err = key.With(options); err != nil {
			return nil, nil, nil, err
		}
		foreign := 0
		for _, e := range files {
			if !opensAny([]*lens.Key{key}, e) {
				foreign++
			}
		}
		if 2*foreign > len(files) { // a few can be of somebody else, or have got another name since
			ending, isSure := endingOf(files)
			if len(files) == 1 && len(s.todo) > 0 { // somebody can have given it a name of their own, and nobody has seen all others
				return try.keys[0], map[string]string{"suffix": ending}, []string{"filename_encryption", "directory_name_encryption"}, nil
			}
			options = map[string]string{"filename_encryption": "off", "suffix": ending}
			if !isSure {
				unsure = append(unsure, "suffix")
			}
			key, err = key.With(options)
			return key, options, unsure, err // the names of folders are readable too, whatever the other setting says
		}
	}

	// One encrypted name of a folder says that all of them are. A readable one says nothing by itself.
	folders, looks := 0, 0
	for _, e := range s.all {
		if e.Kind == wire.Folder {
			if folders++; opensAny([]*lens.Key{key}, e) {
				return key, options, unsure, nil
			}
			if looksWritten(e) || isRenamed(e, key) {
				looks++
			}
		}
	}
	if folders == 0 || looks > 0 || !s.hasReadable(ctx, key) {
		return key, options, append(unsure, "directory_name_encryption"), nil
	}
	options["directory_name_encryption"] = "false"
	key, err = key.With(options)
	return key, options, unsure, err
}

// hasReadable reports whether one of the folders, of which none has an encrypted name, has a file whose name opens. Those that a NAS, a disk
// or a program makes for itself have none, or they have deleted and older ones: such a trash, or such versions, say nothing about the names of
// folders. Nearly all of these begin with a sign, so no folder that does counts, and none in it, such as “.Trash-1000/files”. If one cannot be
// listed, somebody has to be asked too.
func (s *search) hasReadable(ctx context.Context, key *lens.Key) bool {
	before := *s
	defer func() { *s = before }() // what is deeper is no part of the answer
	has := func(found []*seen, kind wire.EntryKind) bool {
		return slices.ContainsFunc(found, func(e *seen) bool {
			shown, ok := key.Opens(e.above, e.Name, e.Kind)
			return ok && e.Kind == kind && shown != e.Name && (key.Proves(shown) || !key.HidesNames())
		})
	}
	isOfSystem := func(e *seen) bool {
		inside := strings.Trim(strings.TrimPrefix(e.Path, s.folder.Path), "/")
		return slices.ContainsFunc(strings.Split(inside, "/"), func(name string) bool {
			first, _ := utf8.DecodeRuneInString(name)
			return !unicode.IsLetter(first) && !unicode.IsDigit(first)
		})
	}
	todo := slices.Clone(s.all)
	for lists := 0; lists < mostLists && len(todo) > 0; {
		e := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if e.Kind != wire.Folder || isOfSystem(e) {
			continue
		}
		found, err := s.list(ctx, e.Path)
		if err != nil || has(found, wire.Folder) { // the last is a copy of an encrypted folder in a plain one
			return false
		}
		if has(found, wire.File) {
			return true
		}
		todo, lists = append(todo, found...), lists+1
	}
	return false
}

// sealedFiles returns files that begin like an encrypted one, without the unfinished copies. The search ends at the first one, so this
// reads the beginning of some more.
func (s *search) sealedFiles(ctx context.Context) (files []*seen, err error) {
	var others []*seen
	for _, e := range s.all {
		switch {
		case e.isOurs:
		case e.isOpened || e.isSealed:
			files = append(files, e)
		case !e.isRead && e.canHaveBlock():
			others = append(others, e)
		}
	}
	for _, e := range spread(others, mostFiles) {
		begin, err := s.read(ctx, e, leastBlock)
		if err != nil {
			return nil, err
		}
		if lens.HasHead(begin) {
			files = append(files, e)
		}
	}
	return files, nil
}

// endingOf returns what stands behind the readable names of encrypted files. It is not sure if all of them share an ending that can also be
// a part of the names, or if some have another one behind the usual one.
func endingOf(files []*seen) (ending string, isSure bool) {
	usual, others := 0, 0
	for _, e := range files {
		if i := strings.LastIndex(e.Name, ".bin"); i > 0 && hasEnding(e.Name[i+len(".bin"):]) {
			others++
		} else if i > 0 { // also with something behind it, as in “a.jpg.bin (1)”
			usual++
		}
	}
	if usual > 0 && usual+others == len(files) {
		return ".bin", others == 0
	}
	ending = path.Ext(files[0].Name)
	if ending == "" || ending == "." || slices.ContainsFunc(files, func(e *seen) bool { return !strings.HasSuffix(e.Name, ending) || e.Name == ending }) {
		return "none", true
	}
	return ending, false
}

// asMade returns a password that filebridge can have made as it was made: people write it down in small letters, without the hyphens or with
// spaces or line breaks beside them. It is "" for every other one.
func asMade(typed string) string {
	letters := strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToUpper(typed))
	if len(letters) != 25 || strings.Trim(letters, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return ""
	}
	return strings.Join([]string{letters[:5], letters[5:10], letters[10:15], letters[15:20], letters[20:]}, "-")
}
