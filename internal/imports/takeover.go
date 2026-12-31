package imports

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
)

// TakeOver saves the chosen entries, all or none, and ends the preview.
func (s *Service) TakeOver(ctx context.Context, id string, c wire.ImportChoice) (wire.Imported, error) {
	p, err := s.find(id)
	if err != nil {
		return wire.Imported{}, err
	}
	if len(c.Entries) == 0 {
		return wire.Imported{}, wire.Errorf(wire.CodeBadRequest, "nothing is chosen").WithField("entries")
	}
	if err := s.unchanged(ctx, p); err != nil {
		return wire.Imported{}, err
	}
	saved, err := s.Store.Connections()
	if err != nil {
		return wire.Imported{}, err
	}
	t := taking{Service: s, preview: p, ctx: ctx, now: time.Now().UTC(), saved: saved, ids: map[*entry]string{}, along: map[*entry]bool{},
		askAgent: sync.OnceValues(s.computer.askAgent), opened: map[[sha256.Size]byte]openedKey{}, keys: map[string]store.TrustedKey{}}
	for _, one := range c.Entries {
		if err := ctx.Err(); err != nil {
			return wire.Imported{}, err
		}
		if _, err := t.add(one); err != nil {
			return wire.Imported{}, err
		}
	}
	for i := 0; i < len(t.all); i++ { // each that comes along can need another one
		if through := t.from[i].through; through != nil {
			id, err := t.comesAs(through, through.leads)
			if err != nil {
				return wire.Imported{}, err
			}
			t.all[i].Options[jumpOption] = id
		}
		for _, one := range t.from[i].bases {
			id, err := t.base(one)
			if err != nil {
				return wire.Imported{}, err
			}
			t.all[i].BuildsOn = append(t.all[i].BuildsOn, wire.Reference{Connection: id, Path: one.path, Name: one.name})
		}
	}
	made, err := t.save(ctx)
	if err != nil {
		return wire.Imported{}, err
	}
	s.Runtime.KeysAdded(slices.Collect(maps.Keys(t.keys)))
	return wire.Imported{Connections: made}, nil
}

// save saves everything, if nothing has come in between. Only one import does that at a time: two of them that have looked at the
// store before either was saved would both save the same servers.
func (t *taking) save(ctx context.Context) ([]wire.Connection, error) {
	t.saving.Lock()
	defer t.saving.Unlock()
	if err := ctx.Err(); err != nil { // the lists of ssh can take long, and others wait for this
		return nil, err
	}
	if err := t.lookAgain(); err != nil {
		return nil, err
	}
	// The user can have left meanwhile, or the same preview was saved by a request that came at the same time.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := t.find(t.view.ID); err != nil {
		return nil, err
	}
	saved, err := t.Store.Connections()
	if err != nil {
		return nil, err
	}
	if err := t.compareAgain(saved); err != nil {
		return nil, err
	}
	labels := labelsOf(saved)
	for i := range t.all {
		if c := &t.all[i]; c.Label == "" {
			c.Label = labels.free(t.from[i].view.Label) // an entry that is there already has no number yet
		} else {
			labels[c.Label] = true
		}
		t.Runtime.Adopt(t.all[i].Type, t.all[i].Options, t.Redactor)
	}
	made, err := t.Connections.AddAll(t.all, slices.Collect(maps.Values(t.keys)))
	if err != nil {
		return nil, err
	}
	_ = t.DeleteImport(t.view.ID) // its time can be over by now
	return made, nil
}

// lookAgain returns an error if a key that the user trusts does not count any more in the lists of ssh, for example because it was
// revoked while the keys were opened or another import was saved.
func (t *taking) lookAgain() error {
	if len(t.trusts) == 0 {
		return nil
	}
	known, _ := t.computer.knownServers(nil)
	for _, e := range t.trusts {
		if !e.counts(known) {
			return wire.Errorf(wire.CodeChanged, "the lists of ssh have changed, and the key that was shown for the server %s does not fit them any more; read the file again", e.key.Address).WithEntry(e.view.Key)
		}
	}
	return nil
}

// compareAgain returns an error if a chosen entry has come into the store since the preview: from another window, from a script, or by
// an import whose answer was lost. Only of what the preview has shown as known can the user want one more. A server on the way that
// nobody has chosen must not come if another connection leads there by now, and one that is there already has to be there still.
func (t *taking) compareAgain(saved []store.Connection) error {
	b := &builder{Service: t.Service, saved: saved, forms: map[string]form{}, ways: map[string]place{}}
	var come []string
	for _, e := range t.from {
		if e.view.State == wire.ImportKnown && !t.along[e] {
			continue
		}
		a := b.lookUp(e)
		if a.same != nil || a.named != nil || a.changed != nil && a.changed.ID != e.like || t.along[e] && b.leadsThere(e, a) != "" {
			come = append(come, "“"+e.name+"”")
		}
	}
	if len(come) > 0 {
		return wire.Errorf(wire.CodeChanged, "this was added since the file was read: %s; read it again", sshconfig.Few(come))
	}
	var inNew []wire.Reference
	for i, e := range t.from {
		for _, id := range t.all[i].Needs() {
			isIt := func(c store.Connection) bool { return c.ID == id }
			if id != wire.LocalID && !slices.ContainsFunc(t.all, isIt) && !slices.ContainsFunc(saved, isIt) {
				return wire.Errorf(wire.CodeChanged, "a connection that “%s” needs was deleted since the file was read; read it again", e.name)
			}
		}
		if label := t.movedBelow(t.all[i], saved); label != "" {
			return wire.Errorf(wire.CodeChanged, "“%s”, on which “%s” is built, leads to another place since the file was read; read it again", label, e.name)
		}
		for j, r := range t.all[i].BuildsOn {
			if isNew := slices.ContainsFunc(t.all, func(c store.Connection) bool { return c.ID == r.Connection }); isNew {
				inNew = append(inNew, r)
				continue
			} else if t.MayBuildOn == nil {
				continue
			}
			var err error
			if t.all[i].BuildsOn[j], err = t.MayBuildOn(t.ctx, r); err != nil {
				return err
			}
		}
	}
	return t.mayBuildIn(t.ctx, inNew, t.all)
}

// movedBelow returns the label of a saved connection below a new one that has led to another place at the time of the preview, or "". The folders
// in it are those that the preview has found there.
func (t *taking) movedBelow(c store.Connection, saved []store.Connection) string {
	below := slices.Clone(c.BuildsOn)
	for i := 0; i < len(below); i++ {
		isIt := func(c store.Connection) bool { return c.ID == below[i].Connection }
		now, before := slices.IndexFunc(saved, isIt), slices.IndexFunc(t.preview.saved, isIt)
		if now < 0 || before < 0 || slices.ContainsFunc(below[:i], func(r wire.Reference) bool { return r.Connection == below[i].Connection }) {
			continue
		}
		if !t.Connections.IsSamePlace(t.preview.saved[before], saved[now]) {
			return saved[now].Label
		}
		below = append(below, saved[now].BuildsOn...)
	}
	return ""
}

// unchanged returns an error if the file, or one that it includes, is not the one of the preview any more. The user
// would get something else than what is there, for example a sign-in that rclone has renewed meanwhile.
func (s *Service) unchanged(ctx context.Context, p *preview) error {
	if p.view.Path == "" {
		return nil
	}
	files, _, err := s.usual(ctx, p.view.Source, []string{p.view.Path})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	same := err == nil && sumOfFiles(files) == p.sum
	for pattern, sum := range p.included {
		same = same && sumOf(s.computer.include(pattern)) == sum
	}
	if !same {
		return wire.Errorf(wire.CodeChanged, "the file has changed since it was read; read it again")
	}
	return nil
}

// taking collects what is saved together.
type taking struct {
	*Service
	*preview
	ctx    context.Context
	now    time.Time
	saved  []store.Connection          // at the beginning
	from   []*entry                    // the entries that are taken
	trusts []*entry                    // those of which the user trusts the key of the server
	ids    map[*entry]string           // of their connections
	along  map[*entry]bool             // those that nobody has chosen: others need them
	all    []store.Connection          // of the entries; one without a label gets that of the preview
	keys   map[string]store.TrustedKey // by address
	// askAgent asks the SSH agent only once. It can have other keys than at the time of the preview, or be gone.
	askAgent func() (keys []ssh.PublicKey, there bool)
	opened   map[[sha256.Size]byte]openedKey // by key and passphrase; finding out whether they fit takes long on purpose
}

// comesAs returns the id of the connection over which others are reached or on which they are built: the saved one, if it is still there, the
// one that is chosen, or one that comes along. If the user takes one that is there once more, that one counts.
func (t *taking) comesAs(e *entry, saved string) (string, error) {
	chosen := t.ids[e]
	isThere := slices.ContainsFunc(t.saved, func(c store.Connection) bool { return c.ID == saved })
	switch {
	case isThere && (chosen == "" || e.view.State != wire.ImportKnown):
		return saved, nil
	case chosen != "":
		return chosen, nil
	}
	t.along[e] = true
	return t.add(wire.ChosenEntry{Key: e.view.Key})
}

// add takes one entry with what was typed for it, and returns the id of its connection. An error about it names the entry.
func (t *taking) add(one wire.ChosenEntry) (id string, err error) {
	c, err := t.connection(one)
	if e, ok := errors.AsType[*wire.Error](err); ok {
		return "", e.WithEntry(one.Key)
	} else if err != nil {
		return "", err
	}
	e := t.entries[one.Key]
	t.from, t.ids[e], t.all = append(t.from, e), c.ID, append(t.all, c)
	return c.ID, nil
}

// connection checks one choice and what was typed for it.
func (t *taking) connection(one wire.ChosenEntry) (store.Connection, error) {
	none := store.Connection{}
	e := t.entries[one.Key]
	switch {
	case e == nil:
		return none, wire.Errorf(wire.CodeBadRequest, "the file has no such entry").WithField("key")
	case t.ids[e] != "":
		return none, wire.Errorf(wire.CodeBadRequest, "the entry is chosen twice").WithField("key")
	case e.blocked():
		return none, wire.Errorf(wire.CodeOptionDenied, "%s cannot be taken over", e.view.Label)
	}
	label := one.Label
	if label != "" {
		var err error
		if label, err = connection.CleanLabel(label); err != nil {
			return none, err
		}
	}
	options, err := t.complete(e, one)
	if err != nil {
		return none, err
	}
	if err := t.Catalog.Validate(e.view.Type, options); err != nil {
		return none, err
	}
	if one.Trust && e.key != nil {
		key := *e.key // all entries for this server have the same one, see settleKeys
		key.ApprovedAt = t.now
		t.keys[key.Address] = key
		t.trusts = append(t.trusts, e)
	}
	return store.Connection{ID: connection.NewID(), Label: label, Type: e.view.Type, Root: e.view.Root, Options: options,
		Details: store.Details{Note: e.view.Note, Groups: e.view.Groups, Start: e.view.Start, DownloadTo: e.view.DownloadTo}}, nil
}

// complete returns the options of an entry with what was missing.
func (t *taking) complete(e *entry, one wire.ChosenEntry) (map[string]string, error) {
	needs := slices.Clone(e.view.Needs)
	for name := range one.Secrets {
		if !slices.Contains(needs, name) {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "%s is not missing in this entry", name).WithField(name)
		}
	}
	options := maps.Clone(e.options)
	if one.UseAgent && !isSSH(e.view.Type) {
		return nil, wire.Errorf(wire.CodeOptionInvalid, "only a server with SSH takes a key from the SSH agent").WithField("use_agent")
	}
	if one.UseAgent && (slices.Contains(needs, "key_file_pass") || slices.Contains(needs, "pass")) {
		if one.Secrets["key_file_pass"] != "" {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "enter the passphrase or use the SSH agent; with the agent, nobody needs it").WithField("use_agent")
		}
		if err := t.useAgent(e, options); err != nil {
			return nil, err
		}
		needs = slices.DeleteFunc(needs, func(name string) bool {
			return name == "key_file_pass" || name == "pass" && one.Secrets[name] == ""
		})
	}
	typed := make(map[string]string, len(needs))
	for _, name := range needs {
		if one.Secrets[name] == "" {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "%s is missing", name).WithField(name)
		}
		typed[name] = one.Secrets[name]
	}
	saved, err := t.Runtime.Obscure(e.view.Type, typed)
	if err != nil {
		return nil, err
	}
	if passphrase := typed["key_file_pass"]; passphrase != "" {
		half, err := t.open(options, passphrase)
		if err != nil {
			return nil, err
		}
		// The preview could not tell whether they belong together, and has said so.
		certificate, err := t.computer.readCertificate(t.computer.expand(options["pubkey_file"]))
		if t.view.Source == wire.ImportSSH && err == nil && !sameKey(certificate.Key, half) {
			delete(options, "pubkey_file")
		}
	}
	maps.Copy(options, saved)
	return options, nil
}

// openedKey is the public half of a locked key, or why nobody can open it.
type openedKey struct {
	half ssh.PublicKey
	err  error
}

// open opens the key of a connection, and returns its public half.
func (t *taking) open(options map[string]string, passphrase string) (ssh.PublicKey, error) {
	key, err := connection.PrivateKey(options, func(path string) ([]byte, error) {
		data, _, err := t.computer.readUsual(t.computer.expand(path))
		return data, err
	})
	if err != nil {
		return nil, wire.Errorf(wire.CodeOptionInvalid, "%w", err).WithField("key_file_pass")
	}
	id := sha256.Sum256(append(append(key[:len(key):len(key)], 0), passphrase...))
	o, tried := t.opened[id]
	if !tried {
		o.half, o.err = connection.OpenKey(key, passphrase)
		t.opened[id] = o
	}
	return o.half, o.err
}

// asError returns what an error says to people, and the option that it is about.
func asError(err error) (message, field string) {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok {
		return err.Error(), ""
	}
	if e.Details != nil {
		field = e.Details.Field
	}
	return e.Message, field
}
