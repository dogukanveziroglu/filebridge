// Package drops keeps the files that a page hands over until the queue has copied them. See docs/design/browser.md, section 3, "Files from
// the desktop".
//
// Each drop is a folder on this computer. Until it is sent, what is known about it is in memory only, and the next engine deletes it. Then
// it belongs to the transfer that has it as its origin, and goes with that.
package drops

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// mostFiles is how many one drop can have. A copy from pane to pane has no such limit.
	mostFiles = 100_000
	// leave is how much room the disk keeps for others, in bytes.
	leave = 1_000_000_000
	// forgottenAfter is how long a drop lives without a piece.
	forgottenAfter = 10 * time.Minute
)

// Queue is what a drop needs from the transfers.
type Queue interface {
	// Create goes through the checks of internal/engine, as every request.
	Create(ctx context.Context, n wire.NewTransfer) (wire.Transfer, error)
	// From returns the transfer with an origin, or not_found.
	From(ctx context.Context, origin string) (wire.Transfer, error)
	// Left returns what a retry of that transfer would still read.
	Left(ctx context.Context, origin string) (left []wire.Location, hasEnded, isThere bool, err error)
	// Subscribe is that of api.Transfers.
	Subscribe(changed func(wire.Transfer), removed func(id string))
}

// Config is what the service needs. All fields are required.
type Config struct {
	Folder string // in which the drops are, or "" if this user has no home folder
	State  string // the state folder of the engine. Others can use Folder too, and only this one knows the transfers of its drops
	Queue  Queue
	Logger *slog.Logger
	// At returns the place of something on this computer, as the queue knows it.
	At func(file string) wire.Location
	// Check refuses paths that nothing in a drop can have.
	Check func(path string) error
	// MayUse returns why nothing can be kept in Folder now. Without an error, nobody has to wait there.
	MayUse func() error
	// Room returns how many bytes there is still room for in a folder.
	Room func(folder string) (int64, error)
	// IsBeside reports whether a target is on the disk of Folder. That one then has everything twice until the copy has ended.
	IsBeside func(target wire.Location) bool
}

// Service has the drops of an engine.
type Service struct {
	Config
	mine string // how the id of each drop of this engine begins

	mu   sync.Mutex
	open map[string]*drop
	sent map[string]string // the ids of the transfers of the others, by that of the drop
	// rest is how many bytes the disk still has to take for a drop. One that was sent has it only if it is copied to the same disk.
	rest map[string]int64

	tidying  sync.Mutex // held while something of a sent drop is deleted
	isClosed bool       // guarded by tidying
}

// drop is one that was not sent yet. Whoever needs its lock and that of the service takes this one first.
type drop struct {
	wire.NewDrop
	id, folder string
	isBeside   bool // the target is on the same disk

	mu      sync.Mutex
	isOver  bool          // sent or deleted
	isAsked bool          // the queue was asked for a transfer, and nobody knows whether it has made one
	files   map[int]*file // by their numbers
	// taken has the files and folders by names.Key of their paths, with nil for a folder. The target can take two names for the same one although
	// this disk does not.
	taken  map[string]*file
	inside map[string]bool // the paths of the folders
	used   time.Time
	forget *time.Timer
}

type file struct {
	wire.DropPiece       // the first one
	have           int64 // how much of the file is here
	counted        int64 // how much of it was taken off Service.rest
	// isWhole is true if all of it is here, with its time, and survives a failure of the power. Of an empty file, nothing is ever missing.
	isWhole bool
}

// Open deletes what the last engine has left and no transfer needs. That goes on after it has returned.
func Open(ctx context.Context, cfg Config) (*Service, error) {
	sum := sha256.Sum256([]byte(cfg.State))
	s := &Service{Config: cfg, mine: "d_" + hex.EncodeToString(sum[:4]) + "_", open: map[string]*drop{}, sent: map[string]string{}, rest: map[string]int64{}}
	found := map[string]wire.Transfer{}
	if s.Folder != "" && s.MayUse() == nil {
		all, err := os.ReadDir(s.Folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.Logger.Warn("cannot look for files that were dropped before", "error", err)
		}
		for _, entry := range all {
			if strings.HasPrefix(entry.Name(), s.mine) {
				found[entry.Name()] = wire.Transfer{}
			}
		}
	}
	s.Queue.Subscribe(s.changed, s.removed) // before the look at the transfers, or one could end in between
	s.mu.Lock()                             // news that comes meanwhile is newer than what is found here
	defer s.mu.Unlock()
	for id := range found {
		t, isThere, err := s.transferOf(ctx, id)
		if err != nil {
			return nil, err
		}
		if !isThere {
			continue
		}
		s.sent[id], found[id] = t.ID, t
		// Not for other connections: whether they are on the same disk is in the vault, and that can ask the user for its password.
		if t.Target != nil && t.Target.Connection == wire.LocalID {
			s.rest[id] = stillTakes(t) // one that is paused sends no news
		}
	}
	go func() {
		for id, t := range found {
			if t.Target != nil && t.Target.Connection == wire.LocalID {
				s.lookAgain(ctx, id, t)
			}
			s.tidy(id)
		}
	}()
	return s, nil
}

// lookAgain corrects the room that Open keeps for a copy on this computer, where that takes long to find out.
func (s *Service) lookAgain(ctx context.Context, id string, found wire.Transfer) {
	if !s.IsBeside(*found.Target) {
		s.mu.Lock()
		delete(s.rest, id)
		s.mu.Unlock()
		return
	}
	isUnread := func(t wire.Transfer) bool { return !hasEnded(t) && !t.Scanned }
	if !isUnread(found) {
		return
	}
	// The queue has not counted its files yet, and does not do it before somebody lets a paused copy go on.
	size := int64(0)
	_ = filepath.WalkDir(filepath.Join(s.Folder, id), func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				size += info.Size()
			}
		}
		return nil
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, isThere, err := s.transferOf(ctx, id); err == nil && isThere && isUnread(t) {
		s.rest[id] = max(s.rest[id], size-t.Bytes.Done)
	}
}

// Close waits until nothing is being deleted any more, but not longer than ctx. The next engine goes on with that.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	for _, d := range s.open {
		d.forget.Stop()
	}
	s.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		s.tidying.Lock()
		s.isClosed = true
		s.tidying.Unlock()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return errors.New("dropped files were still being deleted")
	}
}

func refuse(field, format string, args ...any) error {
	return wire.Errorf(wire.CodeBadRequest, format, args...).WithField(field)
}

// Create makes a folder for the files of a page, if there is room for all of them. It does not check the target.
func (s *Service) Create(n wire.NewDrop) (wire.Drop, error) {
	rules := []string{wire.KeepBoth, wire.Skip, wire.Replace, wire.Update}
	switch {
	case n.OnConflict != "" && !slices.Contains(rules, n.OnConflict):
		return wire.Drop{}, refuse("on_conflict", "on_conflict must be one of %s", strings.Join(rules, ", "))
	case n.Files < 0:
		return wire.Drop{}, refuse("files", "the number of files cannot be negative")
	case n.Files > mostFiles:
		return wire.Drop{}, refuse("files", "These are %d files, and a page can hand over %d at most. Open their folder in a pane and copy it from there, or choose a part of them.", n.Files, mostFiles)
	case n.Bytes < 0:
		return wire.Drop{}, refuse("bytes", "the size of the files cannot be negative")
	case s.Folder == "":
		return wire.Drop{}, wire.Errorf(wire.CodeCannotWrite, "This user has no home folder, in which filebridge could keep the files until they are copied. Open their folder in a pane and copy them from there.")
	}
	if err := s.MayUse(); err != nil {
		return wire.Drop{}, err
	}
	if err := home.MakeFolder(s.Folder); err != nil {
		return wire.Drop{}, s.explain(err, "")
	}
	needs, isBeside := n.Bytes, s.IsBeside(n.Target)
	if isBeside {
		needs += min(needs, math.MaxInt64-needs)
	}
	d := &drop{NewDrop: n, isBeside: isBeside, id: s.mine + strings.ToLower(rand.Text()[:12]), files: map[int]*file{}, taken: map[string]*file{}, inside: map[string]bool{}, used: time.Now()}
	d.folder = filepath.Join(s.Folder, d.id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.hasRoom(n.Bytes, needs); err != nil {
		return wire.Drop{}, err
	}
	if err := os.Mkdir(d.folder, 0o700); err != nil {
		return wire.Drop{}, s.explain(err, "")
	}
	d.forget = time.AfterFunc(forgottenAfter, func() { s.giveUp(d) })
	s.open[d.id], s.rest[d.id] = d, needs
	return wire.Drop{ID: d.id}, nil
}

// hasRoom also leaves room for what the other drops have announced, and for the copies of those that were sent. bytes is the size of the files,
// and needs what they take on the disk.
func (s *Service) hasRoom(bytes, needs int64) error {
	free, err := s.Room(s.Folder)
	if err != nil {
		s.Logger.Warn("nobody knows how much room there is for files that are dropped", "error", err)
		return nil // a full disk ends it later
	}
	kept := int64(0)
	for _, rest := range s.rest {
		kept += rest
	}
	if free = max(0, free-leave-kept); needs <= free { // what has no bytes always finds room
		return nil
	}
	size, others := "have "+units.Size(bytes), ""
	if needs > bytes {
		size = "need " + units.Size(needs) + ", twice their size because they are copied to the same disk"
	}
	if kept > 0 {
		others = " Another " + units.Size(kept) + " are kept for files that are still being handed over or copied: wait for their transfers, or cancel them. One that is paused keeps its room until then."
	}
	return wire.Errorf(wire.CodeNoRoom, "These files %s, and there is only room for %s on the disk of this computer with %s, where filebridge keeps them until they are copied. It always leaves %s free for other programs.%s Make room there, or open the folder of these files in a pane and copy them from there.",
		size, units.Size(free), s.Folder, units.Size(leave), others)
}

// take returns a drop that was not sent yet, and locks it. It is nil if there is none.
func (s *Service) take(ctx context.Context, id string) (*drop, error) {
	s.mu.Lock()
	d := s.open[id]
	s.mu.Unlock()
	if d == nil {
		return nil, nil
	}
	d.mu.Lock()
	if d.isAsked {
		t, isThere, err := s.transferOf(ctx, id)
		if err != nil {
			d.mu.Unlock()
			return nil, err
		}
		if d.isAsked = false; isThere {
			s.handOver(d, t)
		}
	}
	if d.isOver {
		d.mu.Unlock()
		return nil, nil
	}
	return d, nil
}

// use is take for a call that needs the drop, and begins its time anew.
func (s *Service) use(ctx context.Context, id string) (*drop, error) {
	d, err := s.take(ctx, id)
	if err != nil {
		return nil, err
	}
	if d == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.sent[id] != "" {
			return nil, wire.Errorf(wire.CodeChanged, "These files are on their way already, so nothing can be added to them.")
		}
		return nil, errOver
	}
	d.used = time.Now()
	d.forget.Reset(forgottenAfter)
	return d, nil
}

var errOver = wire.Errorf(wire.CodeNotFound, "The engine does not have these files any more: it was started again, or nothing has come for ten minutes. Choose them once more.")

// transferOf returns the transfer of a drop, if there is one.
func (s *Service) transferOf(ctx context.Context, id string) (t wire.Transfer, isThere bool, err error) {
	t, err = s.Queue.From(ctx, wire.DropOrigin+id)
	if err != nil && wire.CodeOf(err) == wire.CodeNotFound {
		return wire.Transfer{}, false, nil
	}
	return t, err == nil, err
}

// handOver notes that a drop belongs to its transfer. The caller has locked it.
func (s *Service) handOver(d *drop, t wire.Transfer) {
	d.isOver = true
	d.forget.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, d.id)
	s.sent[d.id] = t.ID
	if !d.isBeside {
		delete(s.rest, d.id)
	}
}

// delete ends a drop that was not sent. The caller has locked it.
func (s *Service) delete(d *drop) {
	d.isOver = true
	d.forget.Stop()
	s.mu.Lock()
	delete(s.open, d.id)
	delete(s.rest, d.id)
	s.mu.Unlock()
	if err := os.RemoveAll(d.folder); err != nil {
		s.Logger.Warn("cannot delete files that were dropped", "error", err) // the next engine tries it again
	}
}

func (s *Service) giveUp(of *drop) {
	d, err := s.take(context.Background(), of.id)
	if err != nil {
		of.forget.Reset(forgottenAfter)
	}
	if d == nil {
		return
	}
	defer d.mu.Unlock()
	if time.Since(d.used) >= forgottenAfter { // or a piece has just come
		s.delete(d)
	}
}

// For returns how many drops are still handed over for a connection.
func (s *Service) For(connection string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.open {
		if d.Target.Connection == connection {
			n++
		}
	}
	return n
}

// Delete ends a drop and deletes its files. It is in_use if the drop was sent, and no error if there is none.
func (s *Service) Delete(ctx context.Context, id string) error {
	d, err := s.take(ctx, id)
	if err != nil {
		return err
	}
	if d != nil {
		defer d.mu.Unlock()
		s.delete(d)
		return nil
	}
	t, isThere, err := s.transferOf(ctx, id)
	if err != nil || !isThere {
		return err
	}
	inUse := wire.Errorf(wire.CodeInUse, "These files are on their way already. Cancel their transfer instead.")
	inUse.Details = &wire.Details{Transfer: t.ID}
	return inUse
}

// Send makes the transfer. files is how many files the page has handed over; what it has given up halfway is deleted. A drop that was sent
// before gives the same transfer again, because the page can have lost the answer.
func (s *Service) Send(ctx context.Context, id string, files int) (wire.Transfer, error) {
	d, err := s.take(ctx, id)
	if err != nil {
		return wire.Transfer{}, err
	}
	if d == nil {
		t, isThere, err := s.transferOf(ctx, id)
		if err == nil && !isThere {
			err = errOver
		}
		return t, err
	}
	defer d.mu.Unlock()
	d.used = time.Now()
	d.forget.Reset(forgottenAfter)
	n, err := s.request(d, files)
	if err != nil {
		return wire.Transfer{}, err
	}
	d.isAsked = true
	ctx = context.WithoutCancel(ctx) // whoever has sent this wants the files to arrive, also if they do not wait for the answer
	t, err := s.Queue.Create(ctx, n)
	if err != nil {
		made, isThere, fromErr := s.transferOf(ctx, id)
		if d.isAsked = fromErr != nil; !isThere {
			return wire.Transfer{}, err
		}
		t = made
	}
	s.handOver(d, t)
	return t, nil
}

// request returns the transfer for a drop, if everything of it is here and survives a failure of the power.
func (s *Service) request(d *drop, files int) (n wire.NewTransfer, err error) {
	whole := 0
	for _, f := range d.files {
		if f.isWhole {
			whole++
		}
	}
	// The page counts a file when it has the answer to its last piece, so all of those are whole. With the same number, there are no others.
	if whole != files {
		return n, wire.Errorf(wire.CodeChanged, "The page says that it has handed over %d whole files, and %d are here. Nothing was copied. Choose the files once more.", files, whole)
	}
	root, err := os.OpenRoot(d.folder)
	if err != nil {
		return n, s.explain(err, "")
	}
	defer root.Close()
	for number, f := range d.files {
		if !f.isWhole {
			if err := root.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return n, s.explain(err, f.Path)
			}
			delete(d.files, number)
			delete(d.taken, names.Key(f.Path, true))
		}
	}
	for folder := range d.inside {
		if err := flush(root, folder); err != nil {
			return n, s.explain(err, folder)
		}
	}
	if err := errors.Join(flush(root, "."), flushFolder(s.Folder)); err != nil {
		return n, s.explain(err, "")
	}
	direct, err := os.ReadDir(d.folder) // and not what the page has said: this disk can take two names for one folder
	if err != nil {
		return n, s.explain(err, "")
	}
	if len(direct) == 0 {
		return n, refuse("files", "there is nothing in this drop")
	}
	n = wire.NewTransfer{Target: &d.Target, TargetHas: d.TargetHas, OnConflict: d.OnConflict, Origin: wire.DropOrigin + d.id}
	for _, entry := range direct {
		n.Sources = append(n.Sources, wire.Source{Location: s.At(filepath.Join(d.folder, entry.Name()))})
	}
	return n, nil
}

func hasEnded(t wire.Transfer) bool {
	return t.State == wire.TransferFinished || t.State == wire.TransferCancelled
}

// stillTakes returns how many bytes a copy still has to write, as far as its folders were read. What has failed can be tried again, and then it
// counts once more.
func stillTakes(t wire.Transfer) int64 {
	if hasEnded(t) {
		return 0
	}
	return t.Bytes.Total - t.Bytes.Done
}

// changed hears of each step of a transfer, and of its end.
func (s *Service) changed(t wire.Transfer) {
	id, isDrop := strings.CutPrefix(t.Origin, wire.DropOrigin)
	if !isDrop {
		return
	}
	s.mu.Lock()
	switch rest, isBeside := s.rest[id]; {
	case !isBeside:
	case hasEnded(t) || t.Scanned:
		s.rest[id] = stillTakes(t)
	default: // its folders are still being read, and the page can have said more than was found in them
		s.rest[id] = max(rest, stillTakes(t))
	}
	s.mu.Unlock()
	if hasEnded(t) {
		s.tidy(id)
	}
}

func (s *Service) removed(transfer string) {
	s.mu.Lock()
	var gone []string
	for id, of := range s.sent {
		if of == transfer {
			gone = append(gone, id)
		}
	}
	s.mu.Unlock()
	for _, id := range gone {
		s.tidy(id)
	}
}

// tidy deletes what the transfer of a drop does not need any more: everything if all has arrived, if it was cancelled or if there is no
// transfer. What has failed stays for another try.
func (s *Service) tidy(id string) {
	s.tidying.Lock()
	defer s.tidying.Unlock()
	if s.isClosed || !strings.HasPrefix(id, "d_") || s.MayUse() != nil {
		return
	}
	left, hasEnded, isThere, err := s.Queue.Left(context.Background(), wire.DropOrigin+id)
	if err != nil || isThere && !hasEnded {
		return // the next change, or the next engine, looks again
	}
	folder := filepath.Join(s.Folder, id)
	if len(left) > 0 {
		stays, above := map[string]bool{}, map[string]bool{}
		for _, at := range left {
			in := inDrop(at, id)
			stays[in] = true
			for in = folderOf(in); in != "" && !above[in]; in = folderOf(in) {
				above[in] = true
			}
		}
		err = s.keep(folder, stays, above)
	} else if err = os.RemoveAll(folder); err == nil {
		s.mu.Lock()
		delete(s.sent, id)
		delete(s.rest, id)
		s.mu.Unlock()
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.Logger.Warn("cannot delete dropped files that were copied", "error", err)
	}
}

// inDrop returns the path in a drop of something in it. The folders above can have another name than in the transfer: that has it from an
// engine that was started with another path to the same home folder.
func inDrop(at wire.Location, id string) string {
	_, in, _ := strings.Cut(at.Path, "/"+id+"/")
	return in
}

// keep deletes everything in the folder of a drop but the files and folders with some paths in it. above are the folders around those.
// Nothing outside goes with it, also if somebody has put a link there.
func (s *Service) keep(drop string, stays, above map[string]bool) error {
	root, err := os.OpenRoot(drop)
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	var clean func(folder string)
	clean = func(folder string) {
		all, err := fs.ReadDir(root.FS(), folder)
		errs = append(errs, err)
		for _, entry := range all {
			name := path.Join(folder, entry.Name())
			switch at := inDrop(s.At(filepath.Join(drop, name)), filepath.Base(drop)); {
			case stays[at]:
			case above[at]:
				clean(name)
			default:
				errs = append(errs, root.RemoveAll(name))
			}
		}
	}
	clean(".")
	return errors.Join(errs...)
}
