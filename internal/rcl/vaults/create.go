package vaults

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The connection store must have the entire plan before the first write to a server. A retry uses the same keys and the same bytes.
type creationFiles struct {
	root string
	kept store.Vault
}

func (p *creationFiles) MakeFolder(_ context.Context, path string) error {
	p.root = path
	return nil
}

func (p *creationFiles) Create(_ context.Context, path string, data []byte) error {
	switch path {
	case cryptomator.ConfigFile:
		p.kept.Config = bytes.Clone(data)
	case cryptomator.KeyFile:
		p.kept.Key = bytes.Clone(data)
	case p.root + "/" + cryptomator.BackupFile:
		p.kept.Pending = bytes.Clone(data)
	default:
		return errors.New("unexpected file in a new vault")
	}
	return nil
}

func (*creationFiles) Read(context.Context, string, int64) ([]byte, error) {
	return nil, fs.ErrNotExist
}
func (*creationFiles) Replace(context.Context, string, []byte, []byte) error { return errReadsOnly }

// PrepareNew checks the destination before reserving it. Nothing has been written to the server when this returns.
func (t *Table) PrepareNew(ctx context.Context, at wire.Location, passphrase string, longest int) (store.Vault, error) {
	t.Learn(passphrase)
	if t.To == nil {
		return store.Vault{}, wire.Errorf(wire.CodeCannotWrite, "this connection cannot create a vault")
	}
	if err := t.checkCreationBase(ctx, at); err != nil {
		return store.Vault{}, err
	}
	list, err := t.below.List(ctx, at)
	if err != nil {
		return store.Vault{}, err
	}
	if i := slices.IndexFunc(list.Entries, func(e wire.Entry) bool { return !isOfSystem(e) }); i >= 0 {
		return store.Vault{}, errNotEmpty(list.Entries[i].Name)
	} else if len(list.Dead) != 0 {
		return store.Vault{}, errNotEmpty(list.Dead[0])
	}
	if !listedAll(list) {
		return store.Vault{}, errUncertainFolder()
	}
	p := &creationFiles{}
	keys, err := cryptomator.Create(ctx, p, cryptomator.NewVault{Passphrase: passphrase, Longest: longest})
	if err != nil {
		return store.Vault{}, explain(err, at.Path)
	}
	defer keys.Lock()
	p.kept.Locked = true
	p.kept.Mark, err = keys.Mark()
	return p.kept, err
}

// isOfSystem reports whether a system has put a file there because somebody has opened the folder, as Finder does with .DS_Store. People do not see it, and it
// stays where it is. In an encrypted folder around the vault, nobody has encrypted its name.
func isOfSystem(e wire.Entry) bool {
	return names.IsJunk(e.Name) && (e.Kind == wire.File || e.Kind == wire.Foreign)
}

func errNotEmpty(name string) error {
	return wire.Errorf(wire.CodeExists, "a new vault needs an empty folder, and “%s” is in this one", name).WithField("builds_on")
}

func errUncertainFolder() error {
	return wire.Errorf(wire.CodeCannotWrite, "the server does not show everything in this folder. A new vault needs a complete list").WithField("builds_on")
}

func errCreationChanged() error {
	return wire.Errorf(wire.CodeChanged, "the folder has changed since creation began. Check its contents before continuing")
}

type creationStep struct {
	path string
	data []byte // nil for a directory
}

// A listing may show what a symbolic link leads to. A new vault must stay in the folder that was chosen.
func (t *Table) noLink(ctx context.Context, at wire.Location) error {
	if at.Path == "" {
		return nil
	}
	link, err := t.below.IsLink(ctx, at)
	if err != nil {
		return err
	}
	if link {
		return wire.Errorf(wire.CodeCannotWrite, "a symbolic link is in the way of the new vault. Choose a folder without links")
	}
	return nil
}

// A parent can turn into a link after the empty-folder check. Looking at just the last component would follow that link.
func (t *Table) checkCreationBase(ctx context.Context, at wire.Location) error {
	for i := range len(at.Path) {
		if at.Path[i] == '/' {
			if err := t.noLink(ctx, wire.Location{Connection: at.Connection, Path: at.Path[:i]}); err != nil {
				return err
			}
		}
	}
	return t.noLink(ctx, at)
}

// checkStep reads back the exact bytes that we prepared. Check the directories in order before reading their children.
func (o *opened) checkStep(ctx context.Context, step creationStep) error {
	at := o.at(step.path)
	if err := o.t.noLink(ctx, at); err != nil {
		return o.error(err, nil)
	}
	if step.data == nil {
		return nil
	}
	data, e, err := o.t.below.Whole(ctx, at, cryptomator.MostSmall)
	if err != nil {
		return o.error(err, nil)
	}
	if e.Kind != wire.File || !bytes.Equal(data, step.data) {
		return errCreationChanged()
	}
	return nil
}

// creationTries is how many temporary names each file of a new vault has. An upload can end in the middle, and what is there then is never written over or
// deleted, so the next one needs another name. All of them follow from the plan, and nobody else knows them before they are there.
const creationTries = 32

func (o *opened) creationItem(path string, try int) string {
	return letters("new vault", o.c.ID, path, strconv.Itoa(try))
}

// unfinished looks at the temporary files in the folder of a new vault of which so many steps are done. Each has to be all of a file of these steps or of the
// next one, or its beginning. It returns the id with which the next file is uploaded, see queue.WithNewFileItem: if a complete one is there, that of it.
func (o *opened) unfinished(ctx context.Context, found []string, plan []creationStep, done int) (item string, err error) {
	type upload struct {
		step int
		item string
	}
	ours := map[string]upload{}
	for i, step := range plan[:min(done+1, len(plan))] {
		if step.data == nil {
			continue
		}
		folder, name := split(step.path)
		for try := range creationTries {
			u := upload{i, o.creationItem(step.path, try)}
			temp := join(folder, names.Temporary(u.item, name))
			if ours[temp] = u; i == done && item == "" && !slices.Contains(found, temp) {
				item = u.item
			}
		}
	}
	for _, temp := range found {
		u, isOurs := ours[temp]
		if !isOurs {
			return "", errCreationChanged()
		}
		if err := o.t.noLink(ctx, o.at(temp)); err != nil {
			return "", o.error(err, nil)
		}
		data, _, err := o.t.below.Whole(ctx, o.at(temp), cryptomator.MostSmall)
		if errors.Is(err, lens.ErrDamaged) { // the beginning of a file does not open in an encrypted folder around the vault
			continue
		} else if err != nil {
			return "", o.error(err, nil)
		}
		if !bytes.HasPrefix(plan[u.step].data, data) {
			return "", errCreationChanged()
		}
		if u.step == done && len(data) == len(plan[u.step].data) {
			item = u.item
		}
	}
	return item, nil
}

// Before publication only an exact prefix is safe to continue. After publication another client may have added files.
// In that case verify all three original files and never issue a write, even if the final answer was lost. item is for the next file, see unfinished.
func (o *opened) progressOfCreation(ctx context.Context, plan []creationStep) (done int, item string, err error) {
	if err := o.t.checkCreationBase(ctx, o.base); err != nil {
		return 0, "", o.error(err, nil)
	}
	expected := make(map[string]creationStep, len(plan))
	for _, step := range plan {
		expected[step.path] = step
	}
	seen := make(map[string]bool)
	var temporary []string
	dirs := []string{""}
	for len(dirs) != 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		l, err := o.t.below.List(ctx, o.at(dir))
		if err != nil {
			return 0, "", o.error(err, nil)
		}
		if !listedAll(l) {
			return 0, "", errUncertainFolder()
		}
		if dir == "" && slices.ContainsFunc(l.Entries, func(e wire.Entry) bool { return e.Kind == wire.File && e.Name == cryptomator.ConfigFile }) {
			for _, step := range plan {
				if err := o.checkStep(ctx, step); err != nil {
					return 0, "", err
				}
			}
			return len(plan), "", nil
		}
		for _, e := range l.Entries {
			if e.Name == "" || strings.Contains(e.Name, "/") || e.Name == "." || e.Name == ".." {
				return 0, "", errCreationChanged()
			}
			if names.IsTemporary(e.Name) && (e.Kind == wire.File || e.Kind == wire.Foreign) {
				temporary = append(temporary, join(dir, e.Name))
				continue
			} else if isOfSystem(e) { // somebody can open the folder at any moment
				continue
			}
			path := join(dir, e.Name)
			step, ok := expected[path]
			if !ok || seen[path] || step.data == nil && e.Kind != wire.Folder || step.data != nil && e.Kind != wire.File {
				return 0, "", errCreationChanged()
			}
			if err := o.checkStep(ctx, step); err != nil {
				return 0, "", err
			}
			if step.data == nil {
				dirs = append(dirs, path)
			}
			seen[path] = true
		}
	}
	for _, step := range plan[:len(seen)] {
		if !seen[step.path] {
			return 0, "", errCreationChanged()
		}
	}
	item, err = o.unfinished(ctx, temporary, plan, len(seen))
	return len(seen), item, err
}

// finishNew proves the passphrase and the identity of the root before contacting the server. The caller holds the turn of the vault.
func (t *Table) finishNew(ctx context.Context, c store.Connection, passphrase string) (*opened, error) {
	saved := c.Vault
	keys, err := cryptomator.OpenWith(ctx, cryptomator.KeyFiles{Config: saved.Config, Key: saved.Key}, passphrase)
	if err != nil {
		return nil, explain(err, c.Label)
	}
	keep := false
	defer func() {
		if !keep {
			keys.Lock()
		}
	}()
	mark, err := keys.Mark()
	root, rootErr := keys.FolderOf(saved.Pending)
	if err != nil || mark != saved.Mark || rootErr != nil || root.ID() != keys.Root().ID() || keys.Info().Format != 8 {
		return nil, wire.Errorf(wire.CodeStoreDamaged, "the saved files of the new vault do not belong together")
	}
	path, err := root.Path()
	if err != nil {
		return nil, explain(err, c.Label)
	}
	above, _ := split(path)
	plan := []creationStep{
		{cryptomator.DataFolder, nil}, {above, nil}, {path, nil},
		{path + "/" + cryptomator.BackupFile, saved.Pending},
		{cryptomator.KeyFile, saved.Key}, {cryptomator.ConfigFile, saved.Config},
	}
	if t.To == nil {
		return nil, wire.Errorf(wire.CodeCannotWrite, "this connection cannot create a vault")
	}
	o := t.forConnection(c)
	o.keys = keys
	to := t.To(c.ID)
	for previous := -1; ; {
		n, item, err := o.progressOfCreation(ctx, plan)
		if err != nil {
			return nil, err
		}
		if n <= previous || n < saved.Confirmed {
			return nil, errCreationChanged()
		}
		if n == len(plan) {
			keep = true
			o.c.Vault.Locked, o.c.Vault.Pending, o.c.Vault.Confirmed = false, nil, 0
			return o, nil
		}
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		if n > saved.Confirmed {
			// Record how far we got before the next call. A disconnected disk can look like an empty folder after a restart.
			if err := t.store.Edit(c.ID, nil, func(now *store.Connection) error {
				if now.Vault.Mark != saved.Mark || !bytes.Equal(now.Vault.Pending, saved.Pending) || now.Vault.Confirmed > n {
					return errCreationChanged()
				}
				now.Vault.Confirmed = n
				return nil
			}); err != nil {
				return nil, err
			}
			saved.Confirmed = n
		}
		next := plan[n]
		previous = n
		if next.data == nil {
			err = to.MakeFolder(ctx, o.at(next.path))
		} else {
			_, err = to.NewFile(queue.WithNewFileItem(ctx, item), o.at(next.path), next.data)
		}
		// Even a successful answer needs a read back. After a lost answer the next attempt checks the same prefix again.
		if err != nil {
			return nil, o.error(err, nil)
		}
	}
}
