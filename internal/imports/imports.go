// Package imports takes connections over from the settings of other programs. A preview shows what comes, what does not and
// why. Nothing is saved before the user has chosen, and the other program's file is never changed. See docs/design/engine.md,
// section 5, "Taking connections over".
package imports

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/imports/exported"
	"github.com/dogukanveziroglu/filebridge/internal/imports/filezilla"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/rcloneconf"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/imports/winscp"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const (
	// lifetime is short, because the other program goes on: rclone writes its file each time it renews a sign-in.
	lifetime = 10 * time.Minute
	// maxPreviews is how many exist at a time. A new one takes the place of the oldest.
	maxPreviews = 4
)

// Runtime is the part of rcl.Runtime this package uses.
type Runtime interface {
	Adopt(typ string, options map[string]string, redactor *redact.Redactor) (unreadable []string)
	Obscure(typ string, typed map[string]string) (map[string]string, error)
	OtherSecrets(typ string, one, other map[string]string) []string
	ServerAddress(options map[string]string) (string, error)
	KeysAdded(addresses []string)
	ObscureFor(typ string, typed map[string]string, redactor *redact.Redactor) (map[string]string, error)
	Begins(ctx context.Context, id, absolute string) (begin, written string, err error)
	IsEmptySecret(typ, name, value string) bool
	DiskPath(path, encoding string) string
}

// Catalog is the part of catalog.Catalog this package uses.
type Catalog interface {
	Named(typ string) (name string, ok bool)
	Provider(typ string) (wire.Provider, error)
	Validate(typ string, options map[string]string) error
}

// Connections is the part of connection.Service this package uses.
type Connections interface {
	Classes(typ string) map[string]policy.Class
	Show(typ string, options map[string]string) map[string]wire.OptionValue
	CheckBases(c store.Connection, together []store.Connection) error
	CheckWay(c store.Connection, together []store.Connection) error
	Below(folders []wire.Reference, together []store.Connection) []wire.Reference
	AddAll(all []store.Connection, keys []store.TrustedKey) ([]wire.Connection, error)
	IsSamePlace(before, now store.Connection) bool
	FromServer(typ, path string) string
	DownloadFolder(path string) (string, bool)
}

// Config is what the service needs. All fields are required.
type Config struct {
	Store       store.Store
	Connections Connections
	Runtime     Runtime
	Catalog     Catalog
	Redactor    *redact.Redactor // of the engine; it learns only what is taken over
	// MayOpen, if set, refuses a file in a folder that the engine shows itself, see rcl.Config.
	MayOpen func(path string) error
	// MayBuildOn, if set, refuses a folder of the engine itself, or one that shows a volume. It returns the folder as it has to be saved.
	MayBuildOn func(ctx context.Context, at wire.Reference) (wire.Reference, error)
	// CheckStart, if set, refuses a folder in which no connection can begin.
	CheckStart func(path string) error
}

// Service implements the import routes of the API.
type Service struct {
	Config
	computer computer
	// The readers, which tests replace.
	rclone func(data []byte, password string) ([]found.Connection, []string, error)
	ssh    func(data []byte, c sshconfig.Config) ([]found.Connection, []string, error)

	saving   sync.Mutex // held while entries are compared with the store once more and saved
	mu       sync.Mutex
	previews []*preview // the oldest first
}

// New returns a Service.
func New(c Config) *Service {
	here := thisComputer()
	here.mayOpen = c.MayOpen
	return &Service{Config: c, computer: here, rclone: rcloneconf.Read, ssh: sshconfig.Read}
}

// preview is an import that the user has not decided about yet.
type preview struct {
	view     wire.Import
	entries  map[string]*entry            // by their keys
	saved    []store.Connection           // at the time of the preview
	sum      [sha256.Size]byte            // of the file at its usual place, or of all in a folder
	included map[string][sha256.Size]byte // of what each Include in it has found, by the pattern
	over     *time.Timer
}

var errOver = wire.Errorf(wire.CodeNotFound, "this import is over; read the file again")

// ImportSources returns the files that are at their usual places, and those places if they are not.
func (s *Service) ImportSources(context.Context) ([]wire.ImportSource, error) {
	var sources []wire.ImportSource
	for _, source := range []string{wire.ImportRclone, wire.ImportSSH, wire.ImportFileZilla, wire.ImportCyberduck, wire.ImportWinSCP} {
		places, err := s.computer.places(source)
		if err != nil {
			return nil, err
		}
		if len(places) == 0 { // on this system, the program has none
			continue
		}
		one := wire.ImportSource{Source: source, Path: places[0]}
		if source == wire.ImportCyberduck {
			if folder := s.computer.whereBookmarksMayBe(places); folder != "" {
				one.Path, one.Found = folder, true
			}
			sources = append(sources, one)
			continue
		}
		if path := s.computer.firstThatExists(places); path != "" {
			one.Path, one.Found = path, true
			if source == wire.ImportRclone || source == wire.ImportFileZilla {
				// If it cannot be read, the user hears why after choosing it.
				data, err := s.computer.readSettings(path)
				one.Encrypted = err == nil && (rcloneconf.IsEncrypted(data) || filezilla.Is(data) && filezilla.IsLocked(data))
			}
		}
		sources = append(sources, one)
	}
	return sources, nil
}

// NewImport reads a file and makes a preview.
func (s *Service) NewImport(ctx context.Context, n wire.NewImport) (wire.Import, error) {
	if err := checkSource(n); err != nil {
		return wire.Import{}, err
	}
	// First, so that nobody types a password and then hears that nothing can be saved.
	saved, err := s.Store.Connections()
	if err != nil {
		return wire.Import{}, err
	}
	files, path, err := s.content(ctx, n)
	if err != nil {
		return wire.Import{}, err
	}
	if n.Source == "" {
		if n.Source, err = sourceOf(files); err != nil {
			return wire.Import{}, err
		}
	}
	p := &preview{saved: saved, sum: sumOfFiles(files), included: map[string][sha256.Size]byte{}}
	all, warnings, err := s.read(n, files, path, p)
	if err != nil {
		return wire.Import{}, err
	}
	p.view = wire.Import{
		ID:        "i_" + strings.ToLower(rand.Text()),
		Source:    n.Source,
		Path:      path,
		ExpiresAt: time.Now().Add(lifetime).UTC().Truncate(time.Second),
	}
	secrets := redact.New() // of the whole file
	b := &builder{
		Service: s, source: n.Source, own: path != "", saved: saved, labels: labelsOf(saved),
		keyFiles: map[string]keyFile{}, forms: map[string]form{}, clean: secrets.String,
		raws: map[string]raw{}, made: map[string]*entry{}, ways: map[string]place{},
		ctx: ctx, silent: map[string]error{},
	}
	p.entries = b.made
	// All secrets first, so that no text about one entry has the one of another.
	for _, c := range all {
		if err := ctx.Err(); err != nil {
			return wire.Import{}, err
		}
		// A reader that gives a key twice would be wrong, and nobody could choose the second.
		if one := b.raw(c, secrets); b.raws[c.Key].options == nil {
			b.raws[c.Key] = one
		}
	}
	if slices.ContainsFunc(all, func(c found.Connection) bool { return isSSH(b.raws[c.Key].typ) }) {
		b.known, warnings = s.computer.knownServers(warnings)
		b.agentKeys, b.agent = s.computer.askAgent()
		p.view.Agent = b.agent
	}
	for _, c := range all {
		if err := ctx.Err(); err != nil {
			return wire.Import{}, err
		}
		if _, err := b.add(c.Key); err != nil {
			return wire.Import{}, err
		}
	}
	b.settleKeys()
	for _, e := range b.entries {
		p.view.Entries = append(p.view.Entries, e.view)
	}
	for _, warning := range b.known.addWarning(warnings) {
		p.view.Warnings = append(p.view.Warnings, wire.Shorten(b.clean(warning)))
	}
	if err := ctx.Err(); err != nil { // nobody would end it, and it has passwords
		return wire.Import{}, err
	}
	s.keep(p)
	return p.view, nil
}

// read gives the files to their reader. No error has a part of a file or its password in it.
func (s *Service) read(n wire.NewImport, files []file, path string, p *preview) (all []found.Connection, warnings []string, err error) {
	data := files[0].data
	switch n.Source {
	case wire.ImportRclone:
		all, warnings, err = s.rclone(data, n.Password)
	case wire.ImportFileZilla:
		all, warnings, err = filezilla.Read(data, n.Password, n.WithoutPassword)
	case wire.ImportCyberduck:
		all, warnings, err = readBookmarks(files)
	case wire.ImportWinSCP:
		all, warnings, err = winscp.Read(data)
	case wire.ImportFilebridge:
		all, warnings, err = exported.Read(data, filepath.ToSlash(s.computer.home))
	default:
		c := sshconfig.Config{Home: s.computer.home, User: s.computer.user, HostName: s.computer.name, System: s.computer.systemSSH, Exists: s.computer.isFile}
		if path != "" { // a file from somewhere else must not lead to files of this computer
			c.Include = func(pattern string) (map[string][]byte, []string, error) {
				files, order, err := s.computer.include(pattern)
				sum := sumOf(files, order, err)
				if last, isKnown := p.included[pattern]; isKnown && last != sum {
					sum = [sha256.Size]byte{} // it has changed since another line has named it, so what comes of both is of no file
				}
				p.included[pattern] = sum
				return files, order, err
			}
		}
		all, warnings, err = s.ssh(data, c)
	}
	var line rcloneconf.LineError
	var lineOfSSH sshconfig.LineError
	var lineOfOther found.LineError
	switch {
	case err == nil:
		return all, warnings, nil
	case errors.Is(err, found.ErrPassword) && n.Password == "":
		return nil, nil, onlyPasswords(n.Source, "the passwords in the file are locked with the master password of FileZilla")
	case errors.Is(err, found.ErrPassword):
		return nil, nil, onlyPasswords(n.Source, "this is not the master password of FileZilla for this file")
	case errors.Is(err, exported.ErrNewer):
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "a newer version of filebridge has made this file; get that version to read it")
	case errors.As(err, &lineOfOther) && lineOfOther.Line > 0:
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "this is not a file of %s: line %d cannot be read", programs[n.Source], lineOfOther.Line).WithLine(lineOfOther.Line)
	case errors.Is(err, found.ErrInvalid):
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "this is not a file of %s", programs[n.Source])
	case errors.Is(err, rcloneconf.ErrPassword) && n.Password == "":
		return nil, nil, wire.Errorf(wire.CodePasswordRequired, "the file is protected with a password").WithField("password")
	case errors.Is(err, rcloneconf.ErrPassword):
		return nil, nil, wire.Errorf(wire.CodePasswordRequired, "this password does not open the file").WithField("password")
	case errors.As(err, &line) && line.Line > 0:
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "this is not a file of rclone: line %d cannot be read", line.Line).WithLine(line.Line)
	case errors.As(err, &lineOfSSH) && lineOfSSH.Line > 0:
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "this is not a configuration of ssh: line %d cannot be read", lineOfSSH.Line).WithLine(lineOfSSH.Line)
	case errors.Is(err, rcloneconf.ErrInvalid), errors.Is(err, sshconfig.ErrInvalid):
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "%w", err)
	default:
		// Its text could have a line of the file in it.
		return nil, nil, wire.Errorf(wire.CodeFileInvalid, "the file cannot be read")
	}
}

// onlyPasswords is for a file that can also be read without the password that is missing.
func onlyPasswords(source, message string) error {
	return &wire.Error{Code: wire.CodePasswordRequired, Message: message, Details: &wire.Details{Field: "password", Source: source}}
}

// sumOf stands for the files that an Include has found. One that nobody may read is not among them.
func sumOf(files map[string][]byte, order []string, _ error) [sha256.Size]byte {
	h := sha256.New()
	for _, name := range order {
		fmt.Fprintf(h, "%q %d\n", name, len(files[name]))
		h.Write(files[name])
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// keep adds a preview, and forgets it with its secrets when its time is over.
func (s *Service) keep(p *preview) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.previews = append(s.previews, p)
	if len(s.previews) > maxPreviews {
		s.previews[0].over.Stop()
		s.previews = slices.Delete(s.previews, 0, 1)
	}
	p.over = time.AfterFunc(time.Until(p.view.ExpiresAt), func() { _ = s.DeleteImport(p.view.ID) })
}

func (s *Service) find(id string) (*preview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.previews {
		// A computer that was asleep can be late with its timers.
		if p.view.ID == id && time.Now().Before(p.view.ExpiresAt) {
			return p, nil
		}
	}
	return nil, errOver
}

// Import returns a preview that was made before. Nobody may change what is in it: the choice is compared with it.
func (s *Service) Import(id string) (wire.Import, error) {
	p, err := s.find(id)
	if err != nil {
		return wire.Import{}, err
	}
	return p.view, nil
}

// DeleteImport ends a preview.
func (s *Service) DeleteImport(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.previews, func(p *preview) bool { return p.view.ID == id })
	if i < 0 {
		return errOver
	}
	s.previews[i].over.Stop()
	s.previews = slices.Delete(s.previews, i, i+1)
	return nil
}
