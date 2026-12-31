package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file lets TestVolumeModel work in a folder of a connection that is built on others. The disk in memory and all steps have the names and the
// contents that programs know, and here they are turned into those of the server, and back.

// TestVolumeModelEncrypted is TestVolumeModel in an encrypted folder. Somebody else has the password too, and somebody who does not know that the
// folder is encrypted puts plain files there, or damages others.
func TestVolumeModelEncrypted(t *testing.T) {
	t.Parallel()
	runVolumeModels(t, "v")
}

// TestVolumeModelCombined is TestVolumeModel in a part of a combine whose other part is at another server, which is away now and then. Some volumes
// show the whole combine.
func TestVolumeModelCombined(t *testing.T) {
	t.Parallel()
	runVolumeModels(t, "both")
}

// otherServer is the server of the other part.
const otherServer = "c_2"

// modelLens says where the files of the model are.
type modelLens struct {
	connection string // that of the volumes
	part       string // the folder there in which the programs work, or "" for all of it
	below      string // the same folder at the server
	key        lens.Place
	isWhole    []bool // the volumes that show all parts
	// beside are the contents that nobody may touch: what no program sees, and what is in the other part.
	beside map[string]string
	wasOut time.Time         // when the server of the other part was last away
	known  map[string]string // the names that programs know, by those of the server
}

// benchFor returns the servers for volumes that show a connection, or the server itself without one.
func (m *volumeModel) benchFor(t *testing.T, through string) *bench {
	l := &modelLens{connection: through, beside: map[string]string{}, known: map[string]string{}}
	var b *bench
	switch through {
	case "":
		return newBench(t, here, there, wire.SpoolID)
	case "v":
		kind := "crypt"
		if m.seed/6%3 == 2 {
			kind = "readable"
		}
		l.below = "in/v"
		b, _ = withLenses(t, []string{here, there, wire.SpoolID}, "v "+kind+" c_1:in/v")
	case "both":
		l.part, l.below = "p", "in/part"
		b, _ = withLenses(t, []string{here, there, otherServer, wire.SpoolID}, "both combine p=c_1:in/part q=c_2:")
	}
	l.isWhole = []bool{through == "both" && m.seed/6%2 == 0, through == "both" && m.seed%2 == 1 && m.seed/12%2 == 0}
	key, err := b.layer.Below(context.Background(), at(through, join(l.part, "x")), wire.File)
	if l.key = key; err != nil {
		t.Fatal(err)
	}
	b.files.set(func() {
		b.files.servers[there].put("in/beside", "{beside the folder}")
		l.beside["{beside the folder}"] = "beside the folder"
		if through == "both" {
			b.files.servers[otherServer].put("other", "{in the other part}")
			l.beside["{in the other part}"] = "in the other part"
		}
	})
	m.lens = l
	return b
}

func (m *volumeModel) isSealed() bool { return m.lens != nil && m.lens.key.IsSealed() }

// place returns where something is for the queue and for the volumes.
func (m *volumeModel) place(path string) wire.Location {
	if m.lens == nil {
		return at(there, path)
	}
	return at(m.lens.connection, inFolder(m.lens.part, path))
}

// inFolder is join for a path that can be empty.
func inFolder(folder, path string) string { return strings.TrimSuffix(join(folder, path), "/") }

// pathAt is the opposite of place.
func (m *volumeModel) pathAt(at wire.Location) string {
	if m.lens == nil {
		return at.Path
	}
	return strings.TrimPrefix(strings.TrimPrefix(at.Path, m.lens.part), "/")
}

// topOf returns what a volume shows.
func (m *volumeModel) topOf(i int) wire.Location {
	if m.isWhole(i) {
		return at(m.lens.connection, "")
	}
	return m.place(m.tops[i])
}

func (m *volumeModel) isWhole(i int) bool { return m.lens != nil && m.lens.isWhole[i] }

// inView returns the path of something in a volume, and outOfView is the opposite.
func (m *volumeModel) inView(i int, path string) string {
	path = strings.TrimPrefix(strings.TrimPrefix(path, m.tops[i]), "/")
	if m.isWhole(i) {
		return inFolder(m.lens.part, path)
	}
	return path
}

func (m *volumeModel) outOfView(i int, path string) string {
	if m.isWhole(i) {
		return strings.TrimPrefix(strings.TrimPrefix(path, m.lens.part), "/")
	}
	return join(m.tops[i], path)
}

// root returns the folder of a volume in which the programs work. Beside it, a combine has its other part and nothing else.
func (m *volumeModel) root(i int) (volume.Node, error) {
	root := m.views[i].Root()
	if !m.isWhole(i) {
		return root, nil
	}
	all, err := m.views[i].List(m.t.Context(), root)
	if err != nil {
		return root, fmt.Errorf("the list of the whole combine: %w", err)
	}
	if len(all) != 2 || all[0].Name != "p" || all[1].Name != "q" || all[0].Kind != wire.Folder || all[1].Kind != wire.Folder {
		return root, fmt.Errorf("the whole combine has %+v", all)
	}
	return all[0].Node, nil
}

// shown are the servers for the core of the volumes.
func (m *volumeModel) shown() volume.Files {
	if m.lens == nil {
		return shownFiles{m.files}
	}
	return lensedFiles{m.layer, shownFiles{m.files}}
}

// mayWrite is Writing.MayWrite, as internal/engine has it.
func (m *volumeModel) mayWrite(at wire.Location) error {
	if m.lens == nil {
		return nil
	}
	_, err := m.layer.Below(context.Background(), at, wire.File)
	if wire.CodeOf(err) == wire.CodePathNotFound && err != nil {
		return wire.Errorf(wire.CodeCannotWrite, "nothing new can be beside the folders that this connection shows side by side")
	}
	return err
}

// modelSteps are those of internal/engine: of two parts at two servers, each one is a disk of its own for programs.
type modelSteps struct {
	volume.Steps
	layer *layer
}

func (s modelSteps) Move(ctx context.Context, id string, what changes.Thing, to wire.Location) error {
	one, err := s.layer.Below(ctx, what.At, wire.Folder)
	other, otherErr := s.layer.Below(ctx, to, wire.Folder)
	if err == nil && otherErr == nil && !isFixed(one) && !isFixed(other) && !one.IsWith(other) {
		return volume.ErrElsewhere
	}
	return s.Steps.Move(ctx, id, what, to)
}

func (m *volumeModel) stepsOf(s *Service) volume.Steps {
	if m.lens == nil {
		return s.Steps()
	}
	return modelSteps{s.Steps(), m.layer}
}

// lensedFiles are the servers behind the lenses for the core of a volume.
type lensedFiles struct {
	*layer
	below shownFiles
}

func (f lensedFiles) Space(context.Context, wire.Location) (wire.Space, error) {
	return wire.Space{}, nil
}

func (f lensedFiles) Room(at wire.Location) volume.Room {
	p, err := f.Below(context.Background(), at, wire.Folder)
	if err != nil || p.Parts != nil {
		return volume.Room{Connection: at.Connection, Streams: 1, Lists: 1}
	}
	room := f.below.Room(p.Location)
	_, room.Longest = p.Names()
	room.Way = strings.Join(f.Depends(at), "\n")
	return room
}

func (f lensedFiles) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	p, err := f.to(at, wire.File)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	stored, e, err := f.below.Whole(ctx, p.Location, most)
	plain, sealErr := unseal(p, string(stored))
	if err != nil || sealErr != nil {
		return nil, entryAt(p, e), p.Error(errors.Join(err, sealErr))
	}
	return []byte(plain), entryAt(p, e), nil
}

func (f lensedFiles) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	p, err := f.to(at, wire.File)
	if err != nil {
		return nil, wire.Entry{}, err
	}
	s, e, err := f.below.Open(ctx, p.Location, *p.Turned(&seen), 0)
	if err != nil {
		return nil, entryAt(p, e), p.Error(err)
	}
	stored, _ := io.ReadAll(s)
	plain, err := unseal(p, string(stored))
	if err != nil {
		return nil, entryAt(p, e), p.Error(err)
	}
	rests := make(chan struct{})
	close(rests)
	return shownStream{bytes.NewReader([]byte(plain[from:])), rests}, entryAt(p, e), nil
}

// entryAt is Place.Entry for an answer that can be empty, beside an error.
func entryAt(p lens.Place, e wire.Entry) wire.Entry {
	if e.Kind == "" {
		return e
	}
	return p.Entry(e)
}

// spoilt begins the content of a file in an encrypted folder that nobody can open. The server has it as it is here.
const spoilt = "~"

func (t *modelThing) isDamaged() bool { return strings.HasPrefix(t.text, spoilt) }

// plainSize returns the size that programs see of a content: 0 for a damaged file that says none.
func plainSize(text string) int64 {
	const head, tag = 32, 16 // of one block, see internal/rcl/lens
	if !strings.HasPrefix(text, spoilt) {
		return int64(len(text))
	}
	return int64(max(len(text)-head-tag, 0))
}

// stored returns the path and the content of a file at the server, or the path of a folder, which ends with /.
func (m *volumeModel) stored(path, text string) (string, string) {
	if m.lens == nil {
		return path, text
	}
	kind := wire.File
	if strings.HasSuffix(path, "/") {
		kind = wire.Folder
	}
	p, err := m.layer.Below(context.Background(), m.place(strings.TrimSuffix(path, "/")), kind)
	if err != nil {
		m.t.Fatal(err)
	}
	if kind == wire.Folder {
		p.Path += "/"
	} else if !strings.HasPrefix(text, spoilt) {
		text = seal(p, text)
	}
	return p.Path, text
}

// puts lets somebody save a file at the server. The caller holds the lock of the files.
func (m *volumeModel) puts(path string, d *data) {
	path, d.text = m.stored(path, d.text)
	m.files.servers[there].files[path] = d
}

// knownAs returns the path that programs know for one at the server. It is false for what is none of theirs. What stands for something that is
// different in every run stays as it is, see plainPath.
func (m *volumeModel) knownAs(path string, kind wire.EntryKind) (string, bool) {
	l := m.lens
	if path == l.below {
		return "", true
	}
	rest, isIn := strings.CutPrefix(path, l.below+"/")
	if !isIn {
		return "", false
	}
	key := string(kind) + path
	if known, isKnown := l.known[key]; isKnown {
		return known, true
	}
	parts, above := strings.Split(rest, "/"), ""
	for i, name := range parts {
		as := wire.Folder
		if i == len(parts)-1 {
			as = kind
		}
		plain, isOpen := l.key.Opens(above, name, as)
		if !isOpen && !names.IsTemporary(name) && kind != "" {
			return "", false
		}
		parts[i], above = plain, name
	}
	l.known[key] = strings.Join(parts, "/")
	return l.known[key], true
}

// asKnown returns a call at the server with the path that programs know. It is false for one at the server of the other part.
func (m *volumeModel) asKnown(call string) (string, bool) {
	name, path, isThere := strings.Cut(call, " "+there+":")
	switch {
	case m.lens == nil:
		return call, true
	case !isThere:
		return call, !strings.Contains(call, " "+otherServer+":")
	}
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	known, isIn := m.knownAs(path, "")
	if !isIn {
		known = "/" + path
	}
	return name + " " + there + ":" + known, true
}

// server returns what the server has, with the names and the contents that programs know, and without what is none of theirs. The caller holds
// the lock of the files.
func (m *volumeModel) server() *server {
	v := m.files.servers[there]
	if m.lens == nil {
		return v
	}
	is := &server{files: map[string]*data{}, folders: map[string]bool{}, names: v.names, replacing: v.replacing}
	if isHidden, _ := m.lens.key.Names(); isHidden {
		is.names.IgnoreCase = false
	}
	for path := range v.folders {
		if known, isIn := m.knownAs(path, wire.Folder); isIn {
			is.folders[known] = true
		}
	}
	for path, d := range v.files {
		if known, isIn := m.knownAs(path, wire.File); isIn {
			copied := *d
			if plain, err := unseal(m.lens.key, d.text); err == nil {
				copied.text = plain
			}
			is.files[known] = &copied
		}
	}
	return is
}

// entryAt returns what the server says about something, as programs see it. The caller holds the lock of the files.
func (m *volumeModel) entryAt(path string) (wire.Entry, bool) {
	v := m.files.servers[there]
	if m.lens == nil {
		return v.entry(path)
	}
	for _, kind := range []wire.EntryKind{wire.File, wire.Folder} {
		p, err := m.layer.Below(context.Background(), m.place(path), kind)
		if err != nil {
			m.t.Fatal(err)
		}
		if e, isThere := v.entry(p.Path); isThere && e.Kind == kind {
			return p.Entry(e), true
		}
	}
	return wire.Entry{}, false
}

// damages makes a file of somebody else one that nobody can open, now and then. t and d are what programs and the server have at its place.
func (m *volumeModel) damages(is, t *modelThing, d *data) {
	if !m.isSealed() || m.random.IntN(4) > 0 {
		return
	}
	m.met.meets("somebody has damaged a file")
	is.text = spoilt + is.text // no encrypted file has this size
	hasNoSize := d != nil && plainSize(d.text) == 0 || t != nil && (plainSize(t.text) == 0 || t.whole != nil && plainSize(t.whole.text) == 0)
	if hasNoSize || m.random.IntN(2) == 0 { // and this one could be right
		is.text = strings.Repeat(spoilt, 40) + is.text
	}
}

// cannotRead is for a program that wants to read a damaged file.
func (m *volumeModel) cannotRead(u *modelUser, path, what string, began time.Time, f volume.File, err error) {
	if err == nil { // only the first read asks the server
		u.sees(path, m.disk[path])
		_, err = contentOf(m.t.Context(), f)
		f.Close()
	}
	switch {
	case err == nil:
		m.wrong("%s: a program can read a file that is damaged", what)
	case wire.CodeOf(err) == wire.CodeRemoteError:
		m.met.meets("a program cannot read a damaged file")
	default:
		m.fails(what, began, err)
	}
}

// visitsBeside is what somebody does who does not know that the folder is encrypted, or at the server of the other part, and what programs want to
// do with that one.
func (m *volumeModel) visitsBeside() {
	if m.isSealed() {
		m.leavesPlain()
		return
	}
	v := m.files.servers[otherServer]
	if m.random.IntN(2) == 0 {
		m.files.set(func() {
			if v.down == nil {
				v.down = errUnreachable
			} else {
				v.down = nil
			}
			m.lens.wasOut = time.Now()
			m.say("the server of the other part is away: %v", v.down != nil)
		})
		m.met.meets("an outage of the other part")
		return
	}
	i := slices.Index(m.lens.isWhole, true)
	if i < 0 {
		return
	}
	m.leavesPart(i)
}

// leavesPlain puts something into an encrypted folder whose name does not open. No program sees it, and it stays there.
func (m *volumeModel) leavesPlain() {
	folders := slices.DeleteFunc(append(m.disk.some(wire.Folder), ""), func(path string) bool { return !m.isFree(path) })
	if len(folders) == 0 {
		return
	}
	folder := folders[m.random.IntN(len(folders))]
	m.texts++
	text := fmt.Sprintf("{%d without a password}", m.texts)
	m.files.set(func() {
		path, _ := m.stored(folder+"/", "")
		if folder == "" {
			path = m.lens.below + "/"
		}
		name := []string{"a", "notes.txt", "sub"}[m.random.IntN(3)]
		if isHidden, _ := m.lens.key.Names(); !isHidden && name == "sub" { // which is how a folder is written there, so that has the name
			name = "b"
		}
		v := m.files.servers[there]
		if path += name; v.files[path] != nil || v.folders[path] {
			return
		}
		if known, isOurs := m.knownAs(path, wire.File); isOurs {
			m.t.Fatalf("%s would be %s", path, known)
		}
		v.files[path] = &data{text: text, mtime: time.Now()}
		m.lens.beside[text] = "at " + path
		m.say("somebody saves %s, which is not encrypted", path)
	})
	m.met.meets("a file that is not encrypted")
}

// hasPlain reports whether a folder has something that no program sees.
func (m *volumeModel) hasPlain(folder string) (has bool) {
	if !m.isSealed() {
		return false
	}
	m.files.set(func() {
		path, _ := m.stored(folder+"/", "")
		for other := range m.files.servers[there].files {
			if _, isOurs := m.knownAs(other, wire.File); strings.HasPrefix(other, path) && !isOurs {
				has = true
			}
		}
	})
	return has
}

// leavesPart lets a program give a file a name in the other part, or beside both, where nothing can be. Nothing happens then.
func (m *volumeModel) leavesPart(i int) {
	path := m.file()
	if path == "" || !m.isFree(path) {
		return
	}
	u, t, began, root := m.users[m.random.IntN(len(m.users))], m.disk[path], time.Now(), m.views[i].Root()
	if m.isOpen && !u.knows(path, t) {
		m.reads(u, path)
	}
	if !m.learns(u, path) || m.disk[path] != t || !m.isFree(path) || t.isDamaged() || m.t.Failed() || slices.ContainsFunc(m.open, func(h *modelHandle) bool { return h.thing == t }) {
		return
	}
	atServer := func() (is bool) {
		m.files.set(func() { is = m.server().files[path] != nil })
		return is
	}
	wasAtServer := atServer()
	folder, name, err := m.at(i, path)
	if err != nil {
		m.fails("the way to "+path, began, err)
		return
	}
	to, want := root, func(err error) bool { return wire.CodeOf(err) == wire.CodeCannotWrite }
	if m.random.IntN(2) == 0 {
		if to, err = m.views[i].Look(m.t.Context(), root, "q"); err != nil {
			m.wrong("the other part: %v", err)
			return
		}
		isAway := m.files.is(func() bool { return m.files.servers[otherServer].down != nil }) || time.Since(m.lens.wasOut) < 5*time.Minute // see hasTrouble
		want = func(err error) bool {
			return errors.Is(err, volume.ErrElsewhere) || isAway && wire.CodeOf(err) == wire.CodeRemoteUnreachable
		}
	}
	m.texts++
	newName := fmt.Sprint("new ", m.texts)
	err = m.views[i].Rename(m.t.Context(), folder, name, to, newName, false, u.Program)
	m.say("a rename of %s to %q in %q: %v", path, newName, to.Path, err)
	m.met.meets("a rename out of the part")
	if err == nil && !wasAtServer && !atServer() && to != root { // nobody else has it yet, so it is sent there at once
		m.met.meets("a file goes to the other part before it was sent")
		m.disk = m.disk.without(path)
		if t.loses("deleted", path); t.text != "" {
			m.lens.beside[t.text] = "sent to the other part as " + newName
		}
		return
	}
	if !want(err) && !m.allows(err, began) {
		m.wrong("a rename of %s out of its part: %v", path, err)
	}
}

// isBesideThere makes sure at the end that nobody has touched what is none of the programs.
func (m *volumeModel) isBesideThere() {
	if m.lens == nil {
		return
	}
	m.files.set(func() {
		texts := map[string]string{}
		for _, connection := range []string{there, otherServer} {
			if v := m.files.servers[connection]; v != nil {
				for path, d := range v.files {
					if names.IsTemporary(path[strings.LastIndexByte(path, '/')+1:]) {
						continue // only a part of a file, see ends
					}
					if texts[d.text] = path; connection == there && m.isSealed() && strings.HasPrefix(path, m.lens.below+"/") && m.lens.beside[d.text] == "" &&
						!strings.HasPrefix(d.text, "#") && !strings.HasPrefix(d.text, spoilt) {
						m.wrong("%s is in the encrypted folder as it is: %q", path, d.text)
					}
				}
			}
		}
		for text, where := range m.lens.beside {
			if texts[text] == "" {
				m.wrong("%q was %s, and it is gone", text, where)
			}
		}
	})
}
