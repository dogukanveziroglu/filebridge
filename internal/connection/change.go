package connection

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has the rules for a change of the options and the root, which say where a connection leads. A saved password goes only to the
// server for which somebody has entered it, and what depends on a connection never gets to other files without a question. See
// docs/design/connections.md, "Changing where a connection leads".

// plan is what a change does.
type plan struct {
	set    map[string]string // the options that are new, as somebody has typed them; an empty value takes one away
	root   *string           // the new one, or nil
	moves  []string          // those of set that lead to another server
	leads  bool              // its paths can mean other files then
	user   bool              // somebody else signs in
	secret bool              // one of set is a secret, or has one in it
	signIn string            // one of set that counts only from the next sign-in in the browser on, or ""
	turned bool              // a program signs in by itself, and people did before, or the other way round
	again  []string          // secrets that are needed again, whatever the server is
	// named says that the change names options or the root, also if they are like that already. Then everything that is open is closed, and
	// what waits tries again: somebody can have repaired something at the server.
	named bool
}

func (p plan) isNew() bool { return len(p.set) > 0 || p.root != nil }

// planOf says what a change does to a connection. What is so already, as after an answer that was lost, is no change. Its errors are about
// what can never be.
func (s *Service) planOf(c store.Connection, change wire.ConnectionChange) (plan, error) {
	p := plan{set: map[string]string{}, named: len(change.Options) > 0 || change.Root != nil}
	classes, defaults := s.classes(c.Type), s.defaults(c.Type)
	signIn, _ := policy.SignInOf(c.Type)
	for _, name := range slices.Sorted(maps.Keys(change.Options)) {
		class, known := classes[name]
		value, old := change.Options[name], c.Options[name]
		switch {
		case !known:
			return p, wire.Errorf(wire.CodeOptionInvalid, "%s has no option %s", c.Type, name).WithField(name)
		case name == store.NoteOption:
			return p, wire.Errorf(wire.CodeOptionDenied, "the description is the note of the connection; change the note instead").WithField(name)
		case class != policy.Secret && value == old && !hasPassword(class, value): // with one, somebody can have entered it again
			continue
		case class == policy.Through:
			return p, wire.Errorf(wire.CodeOptionDenied, "the way over another connection stays as it is; for another way, add a new connection").WithField(name)
		case class == policy.Secret && value == "" && name != keyPassphrase:
			return p, wire.Errorf(wire.CodeOptionInvalid, "the new value of %s is empty; to sign in without it, enter another password or key", name).WithField(name)
		case hasPassword(class, old) && !hasPassword(class, value) && policy.HasUser(value): // clients see the address like that, and send it back
			return p, wire.Errorf(wire.CodeOptionInvalid, "the saved %s has a password in it, and the new one has none; enter it with the password, or without the user name too", name).WithField(name)
		}
		if err := mayBePublic(c.Type, name, value, change.MakePublic); err != nil {
			return p, err
		}
		p.set[name] = value
		p.secret = p.secret || class == policy.Secret || hasPassword(class, value)
		p.user = p.user || saysWho(c.Type, name)
		turns := name == "client_credentials" && isProgram(old) != isProgram(value) // "false" says the same as nothing
		p.turned = p.turned || turns
		if policy.NeedsSignIn(c.Type, name) || turns && signIn.Browser {
			p.signIn = cmp.Or(p.signIn, name)
		}
		switch policy.EffectOn(class, c.Type, name, cmp.Or(old, defaults[name]), cmp.Or(value, defaults[name])) {
		case policy.Moves:
			p.moves, p.leads = append(p.moves, name), true
		case policy.Leads:
			p.leads = true
		}
	}
	if c.Type == "storj" {
		p.grant(c)
	}
	if change.Root != nil && *change.Root != c.Root {
		if err := checkRoot(c.Type, *change.Root); err != nil {
			return p, err
		}
		p.root, p.leads = change.Root, true
	}
	return p, nil
}

// IsSamePlace reports whether a connection still leads to the same files as before, by the rules of planOf. The first value of something
// that rclone finds out and saves, such as the drive of the user, is what the connection has led to all the time.
func (s *Service) IsSamePlace(before, now store.Connection) bool {
	if now.ID != before.ID || now.Type != before.Type || now.Root != before.Root {
		return false
	}
	if maps.Equal(before.Options, now.Options) { // which is so nearly always, and quicker to see
		return true
	}
	classes, defaults := s.classes(now.Type), s.defaults(now.Type)
	for _, options := range []map[string]string{before.Options, now.Options} {
		for name := range options {
			old, value := cmp.Or(before.Options[name], defaults[name]), cmp.Or(now.Options[name], defaults[name])
			written := policy.WrittenBack(now.Type, name)
			if value == old || written == policy.Passing || written == policy.Lasting && before.Options[name] == "" {
				continue
			}
			class, known := classes[name]
			if !known { // some backends save values that are in no form
				class = policy.Classify(policy.Option{Provider: now.Type, Name: name})
			}
			if effect := policy.EffectOn(class, now.Type, name, old, value); effect == policy.Moves || effect == policy.Leads {
				return false
			}
		}
	}
	return true
}

// grant is for Storj. An access grant says everything about a connection there. rclone makes one out of three other options, keeps it, and
// does not look at them any more. Nobody can see which project a grant opens, and with another passphrase each file has another name.
func (p *plan) grant(c store.Connection) {
	parts := []string{"satellite_address", "api_key", "passphrase"}
	switch {
	case p.set["access_grant"] != "":
		for _, name := range parts {
			p.set[name] = ""
		}
	case slices.ContainsFunc(parts, func(name string) bool { return p.set[name] != "" }):
		p.set["access_grant"], p.set["provider"], p.leads = "", "new", true
		for _, name := range parts[1:] {
			if p.set[name] == "" && (name == "api_key" || c.Options[name] != "") {
				p.again = append(p.again, name)
			}
		}
	}
}

// isProgram reports whether a program signs in by itself with this value of client_credentials, so that nobody sees a page.
func isProgram(value string) bool {
	on, _ := strconv.ParseBool(value)
	return on
}

// hasPassword reports whether an option is an address with a password in it.
func hasPassword(class policy.Class, value string) bool {
	if class != policy.URL {
		return false
	}
	_, password := policy.SplitURL(value)
	return password != ""
}

func mayBePublic(typ, name, value string, isWanted bool) error {
	if isWanted || !policy.MakesPublic(typ, name, value) {
		return nil
	}
	refused := wire.Errorf(wire.CodeOptionDenied, "with %s=%s, everybody on the internet can read what you upload here; if you want that, say so", name, value)
	refused.Details = &wire.Details{Field: name, MakePublic: true}
	return refused
}

// missing returns the secrets that somebody has to enter again, because another server would get them.
func (s *Service) missing(c store.Connection, p plan) []string {
	names := slices.Clone(p.again)
	if len(p.moves) > 0 {
		signIn, _ := policy.SignInOf(c.Type) // nobody can type what that gives
		atSocket := slices.Contains(p.moves, "unix_socket")
		for name, class := range s.classes(c.Type) {
			_, isNew := p.set[name]
			isSaved := class == policy.Secret && c.Options[name] != "" && name != signIn.Option && !policy.StaysHere(name) &&
				policy.WrittenBack(c.Type, name) == policy.ByUser
			// An address names the server for its own password, but not who listens at a socket.
			if (isSaved || atSocket && hasPassword(class, c.Options[name])) && !isNew && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// where returns a checksum over what says where a connection leads and who signs in, see wire.Connection.Where. Its key exists only in this
// process, so nobody can guess with it what is in an address.
func (s *Service) where(c store.Connection) string { return s.whereWith(c, s.classes(c.Type)) }

func (s *Service) whereWith(c store.Connection, classes map[string]policy.Class) string {
	return s.whereOf(c, classes, map[string]string{})
}

// whereOf looks at each connection below only once, because one can be in another in many places. known has what it knows already, and "" for
// one that leads back to itself, which a damaged store can have. None of those can be opened.
func (s *Service) whereOf(c store.Connection, classes map[string]policy.Class, known map[string]string) string {
	parts := [][2]string{{"type", c.Type}, {"root", c.Root}, {"encoding", c.Options["encoding"]}}
	for _, name := range slices.Sorted(maps.Keys(c.Options)) {
		if class, known := classes[name]; known && c.Options[name] != "" && policy.InPlace(class, c.Type, name) {
			parts = append(parts, [2]string{name, policy.Place(class, name, c.Options[name])})
		}
	}
	for _, r := range c.BuildsOn {
		if _, isKnown := known[r.Connection]; !isKnown {
			known[r.Connection] = ""
			base, _ := s.onTheWay(r.Connection, nil)
			known[r.Connection] = s.whereOf(base, s.classes(base.Type), known)
		}
		parts = append(parts, [2]string{r.Connection, r.Path}, [2]string{r.Name, known[r.Connection]})
	}
	text, _ := json.Marshal(parts) // cannot fail
	sum := hmac.New(sha256.New, s.key[:])
	sum.Write(text)
	return hex.EncodeToString(sum.Sum(nil)[:16])
}

var errNoWhere = wire.Errorf(wire.CodeBadRequest, "a new secret needs the field where, as it is in the connection that somebody has looked at").WithField("where")

var errLeadsElsewhere = wire.Errorf(wire.CodeChanged, "This connection leads to another server or user now. Look at it again.")

// ready is a change that has passed all checks for a connection as it was at the beginning.
type ready struct {
	plan
	from   store.Connection
	where  string            // as it was then, because a connection below can lead elsewhere by the time that this one is saved
	values map[string]string // of the options, as they are saved; an empty value takes one away
	// keys are there if the server has proven that it is the same one: its key at the new address, and then those of the servers behind it.
	keys []store.TrustedKey
	// settles says that a new password of an encrypted folder has opened something there, so it stays for ever.
	settles bool
}

// check does everything about a change that can be done before it is saved and without a sign-in. whole are the options as they will be, in
// which the new ones are as somebody has typed them.
func (s *Service) check(ctx context.Context, c store.Connection, change wire.ConnectionChange) (r ready, whole map[string]string, err error) {
	if c.Type == encrypted && len(change.Options) > 0 {
		r, err = s.checkPassword(ctx, c, change)
		return r, c.Options, err
	}
	if c.Type == policy.Vault && len(change.Options) > 0 {
		return r, nil, wire.Errorf(wire.CodeOptionDenied, "Unlock “%s” with its passphrase to save that one. Only an app of Cryptomator can give the vault itself another one.", c.Label).WithField("options")
	}
	r.from, r.where = c, s.where(c)
	if r.plan, err = s.planOf(c, change); err != nil || !r.isNew() {
		return r, c.Options, err
	}
	switch {
	case r.secret && change.Where == "":
		return r, nil, errNoWhere
	case r.secret && change.Where != r.where:
		return r, nil, errLeadsElsewhere
	}
	if whole = maps.Clone(c.Options); len(r.set) > 0 { // or the options stay as they are, whatever is wrong with them
		if whole, err = s.after(ctx, r.plan, c); err == nil {
			err = s.checkWay(store.Connection{ID: c.ID, Type: c.Type, Options: whole})
		}
	}
	if err != nil {
		return r, nil, err
	}
	isAddress := func(name string) bool { return name == "host" || name == "port" }
	if (c.Type == "sftp" || c.Type == onlyAWay) && len(r.moves) > 0 && len(slices.DeleteFunc(slices.Clone(r.moves), isAddress)) == 0 {
		r.keys = s.runtime.KeysAt(ctx, c, whole)
	}
	return r, whole, s.stillFits(c, r)
}

// after returns the options of a connection after a change, once they are right.
func (s *Service) after(ctx context.Context, p plan, c store.Connection) (map[string]string, error) {
	classes := s.classes(c.Type)
	whole := maps.Clone(c.Options)
	p.endSession(c.Type, whole)
	if p.set["key_file"] != "" && p.set["key_pem"] == "" {
		delete(whole, "key_pem") // rclone would go on with that one, and never read the file
	}
	put(whole, p.set)
	known := maps.Clone(whole) // backends also save values that are in no form, and Validate would not know them
	maps.DeleteFunc(known, func(name, _ string) bool { return classes[name] == "" })
	if err := s.catalog.Validate(c.Type, known); err != nil {
		return nil, err
	}
	return whole, s.checkKey(ctx, p, c, whole)
}

// endSession takes the session out of saved options if it is that of another account or of another server than the new one. Many backends
// would go on with it.
func (p plan) endSession(typ string, options map[string]string) {
	signIn, _ := policy.SignInOf(typ)
	if signIn.Browser {
		// It stays for another user, because only a new sign-in there can say who that is. A program that signs in by itself needs no page, so
		// nothing would replace what it has got with other values. What is Passing there says how the token was made, such as configVersion of
		// Jottacloud, and a new sign-in brings the same value.
		if len(p.moves) > 0 || p.turned || isProgram(options["client_credentials"]) && p.signIn != "" {
			delete(options, signIn.Option)
		}
		return
	}
	if p.user || len(p.moves) > 0 {
		maps.DeleteFunc(options, func(name, _ string) bool {
			return policy.WrittenBack(typ, name) == policy.Passing || name == signIn.Option
		})
	}
}

// put gives options new values. An empty one takes an option away, because rclone would read it in place of the default.
func put(options, values map[string]string) {
	for name, value := range values {
		if value == "" {
			delete(options, name)
		} else {
			options[name] = value
		}
	}
}

// prepare brings what check has returned into the form of the store. Only a new user, secret or server goes through rclone: a provider with
// a sign-in would begin to ask for it, also for the size of a part.
func (s *Service) prepare(ctx context.Context, r *ready, whole map[string]string) error {
	const how = "so this needs a new sign-in: POST /v1/drafts with the connection and these options"
	if r.signIn != "" && !policy.SignsInOtherwise(whole) {
		return wire.Errorf(wire.CodeSetupRequired, "another value of %s counts only from the next sign-in on, %s", r.signIn, how).WithField(r.signIn)
	}
	c := r.from
	if c.Type == encrypted {
		return nil // see checkPassword
	}
	if r.user || r.secret || len(r.moves) > 0 {
		// The saved secrets are obscured already, and Prepare would do it once more.
		draft, classes := maps.Clone(whole), s.classes(c.Type)
		maps.DeleteFunc(draft, func(name, _ string) bool {
			return classes[name] == "" || classes[name] == policy.Secret && r.set[name] == ""
		})
		prepared, err := s.runtime.Prepare(ctx, store.Connection{ID: c.ID, Type: c.Type, Root: c.Root, Options: draft})
		if wire.CodeOf(err) == wire.CodeSetupRequired {
			return wire.Errorf(wire.CodeSetupRequired, "%s asks something before it takes a new value, %s", c.Type, how)
		}
		if err != nil {
			return err
		}
		maps.DeleteFunc(whole, func(name, _ string) bool { return draft[name] != "" && prepared[name] == "" })
		put(whole, prepared)
	}
	// Only what is new, because rclone can have renewed something else meanwhile.
	r.values = maps.Clone(whole)
	maps.DeleteFunc(r.values, func(name, value string) bool { return c.Options[name] == value })
	for name := range c.Options {
		if _, stays := whole[name]; !stays {
			r.values[name] = ""
		}
	}
	return nil
}

// stillFits looks once more before a change is saved, because everything can have taken minutes. The caller holds saving, and now is the
// connection as it is saved.
func (s *Service) stillFits(now store.Connection, r ready) error {
	if (r.secret || len(r.moves) > 0) && s.where(now) != r.where {
		return errLeadsElsewhere
	}
	// Somebody can have saved a password meanwhile.
	needed := s.missing(now, r.plan)
	if len(needed) == 0 || len(r.keys) > 0 {
		return nil
	}
	why := "this is another server, or another way to it, and what you have entered before must not get there by itself. Enter it again"
	if len(r.moves) == 0 {
		why = "these belong together. Enter all of them again"
	}
	refused := wire.Errorf(wire.CodeSecretsRequired, "%s: %s", why, strings.Join(needed, ", "))
	refused.Details = &wire.Details{Fields: needed}
	return refused
}

// alone does something while nothing can begin to use a connection. volumes are the ids of those that show it.
func (s *Service) alone(id string, do func(volumes []string) error) error {
	if s.Alone == nil {
		return do(nil)
	}
	return s.Alone(id, do)
}

// free returns in_use if a change leads to other files and something depends on the connection.
func (s *Service) free(id string, p plan, sameFiles bool, volumes []string) error {
	if !p.leads {
		return nil
	}
	if sameFiles {
		// A pending creation has reserved one particular folder. Even an empty folder on another server could accept its files.
		behind, err := s.behind(id)
		if err != nil {
			return err
		}
		for _, c := range behind {
			if len(c.Vault.Pending) != 0 {
				return wire.Errorf(wire.CodeInUse, "finish creating the vault “%s” before changing where this connection leads", c.Label)
			}
		}
		return nil
	}
	uses, err := s.queue.Uses(context.Background(), id) // reads only the engine's own database
	if err != nil {
		return err
	}
	behind, err := s.Dependents(id)
	if err != nil {
		return err
	}
	var jobs []string
	run := ""
	if s.Compared != nil {
		if jobs, run, err = s.Compared(context.Background(), id); err != nil {
			return err
		}
	}
	uses.Jobs = len(jobs)
	var all []string
	shownAs := "folder"
	if s.HasDrives {
		shownAs = "drive"
	}
	for _, one := range []struct {
		n          int
		what, more string
	}{
		{uses.Transfers, "1 transfer", "%d transfers"},
		{uses.Unfinished, "1 unfinished copy", "%d unfinished copies"},
		{uses.InTrash, "1 thing in the trash", "%d things in the trash"},
		{uses.Unsent, "1 file that programs have saved and the server does not have", "%d files that programs have saved and the server does not have"},
		{uses.Links, "1 link to a file", "%d links to files"},
		{uses.Edits, "1 file that is open in a program", "%d files that are open in programs"}, // the next save would go to the new place
		{len(volumes), "1 " + shownAs + " of this computer that shows it", "%d " + shownAs + "s of this computer that show it"},
		{len(behind), "1 connection that needs it", "%d connections that need it"},
		{uses.Jobs, "1 comparison of folders that remembers its files", "%d comparisons of folders that remember their files"},
	} {
		if one.n == 1 {
			all = append(all, one.what)
		} else if one.n > 1 {
			all = append(all, fmt.Sprintf(one.more, one.n))
		}
	}
	if len(all) == 0 {
		return nil
	}
	list := all[0]
	if last := len(all) - 1; last > 0 {
		list = strings.Join(all[:last], ", ") + " and " + all[last]
	}
	inUse := wire.Errorf(wire.CodeInUse, "this connection has %s, and other files can be at the new place. If the same files are there, say so. If not, make a second connection", list)
	inUse.Details = &wire.Details{Uses: &uses, Volumes: volumes, Connections: behind, Jobs: jobs, Run: run, SameFiles: true}
	return inUse
}

// Update changes a connection. What a person has chosen beside the options and the root can change at any time, see details.go.
func (s *Service) Update(ctx context.Context, id string, change wire.ConnectionChange) (wire.Connection, error) {
	if isLocal(id) {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "the built-in connection cannot be changed")
	}
	if isNothing(change) {
		return wire.Connection{}, wire.Errorf(wire.CodeBadRequest, "there is nothing to change").WithField("options")
	}
	c, err := s.store.Connection(id)
	if err != nil {
		return wire.Connection{}, err
	}
	if err := s.tidy(c.Type, &change); err != nil {
		return wire.Connection{}, err
	}
	r, whole, err := s.check(ctx, c, change)
	if err == nil && r.leads && !change.SameFiles {
		// Before a password goes anywhere, or a code is used up for nothing.
		err = s.alone(id, func(volumes []string) error { return s.free(id, r.plan, change.SameFiles, volumes) })
	}
	if err == nil {
		err = s.prepare(ctx, &r, whole)
	}
	if err != nil {
		return wire.Connection{}, err
	}
	save := func(volumes []string) error {
		s.saving.Lock() // or two connections could get one group in two spellings
		defer s.saving.Unlock()
		now, err := s.store.Connection(id)
		if err == nil {
			err = s.stillFits(now, r)
		}
		if err == nil {
			err = s.free(id, r.plan, change.SameFiles, volumes)
		}
		if err != nil {
			return err
		}
		if err := s.edit(id, change, r); err != nil || !r.settles {
			return err
		}
		if now, err = s.store.Connection(id); err != nil {
			return err
		}
		return s.store.Settle(now)
	}
	if !r.named {
		err = save(nil)
	} else if err = s.alone(id, save); err == nil {
		s.signsInAnew(id)
	}
	if err != nil {
		return wire.Connection{}, err
	}
	return s.Get(id)
}

// isNothing reports whether a change names nothing that could be another one.
func isNothing(change wire.ConnectionChange) bool {
	change.Where, change.SameFiles, change.MakePublic = "", false, false
	if len(change.Options) == 0 {
		change.Options = nil
	}
	return reflect.ValueOf(change).IsZero()
}

// checkKey makes sure that a new key of an SSH connection opens with its passphrase, and a new passphrase the key. It takes the saved
// passphrase away if the key needs none, because rclone refuses one then.
func (s *Service) checkKey(ctx context.Context, p plan, c store.Connection, whole map[string]string) error {
	if _, typed := p.set[keyPassphrase]; typed && (p.set["key_pem"] == "" || !isOpen(PEM(p.set["key_pem"]))) {
		whole[keyPassphrase] = p.set[keyPassphrase]
		return s.takesPassphrase(ctx, whole, c.Options[keyPassphrase] != "")
	}
	_, turned := p.set["key_use_agent"]
	hasNew := p.set["key_file"] != "" || p.set["key_pem"] != ""
	if agent, _ := strconv.ParseBool(whole["key_use_agent"]); !hasNew && !turned || whole["key_pem"] == "" && (whole["key_file"] == "" || agent) {
		return nil // rclone does not read a key file if the agent has the key
	}
	key, err := s.keyInTime(ctx, whole)
	switch {
	case wire.CodeOf(err) == wire.CodeRemoteTimeout:
		return err
	case err != nil:
		return wire.Errorf(wire.CodeOptionInvalid, "%w", err).WithField("key_file")
	case isOpen(key):
		delete(whole, keyPassphrase)
	case whole[keyPassphrase] == "": // a saved one can be that of the new key too
		return wire.Errorf(wire.CodeOptionInvalid, "the key has a passphrase; enter it too").WithField(keyPassphrase)
	}
	return nil
}
