// Package rcl is the only door to rclone. Nothing outside this package and the
// packages below it may import github.com/rclone. See docs/design/engine.md,
// sections 4, 6 and 7.
package rcl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/dogukanveziroglu/filebridge/internal/rcenv"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/signin"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	_ "github.com/rclone/rclone/backend/all" // every provider
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/fs/rc"
	"github.com/rclone/rclone/lib/atexit"
)

// Config is what the runtime needs. All fields but MayOpen and Spool are required.
type Config struct {
	// ConfigDir is only used to build a file name that is never created.
	ConfigDir string
	CacheDir  string
	Store     store.Store
	Logger    *slog.Logger
	// Redactor receives every secret that rcl gets to see, in plain and obscured form.
	Redactor *redact.Redactor
	// MayOpen refuses a path of this computer that a connection would open: the folder of a backend here, or a file that an option
	// names. It is asked before anything looks there. Without it, all are allowed.
	MayOpen func(path string) error
	// Spool is the folder behind wire.SpoolID, an absolute path. Without it, there is no such connection.
	Spool string
	// Drives are in place of the root folder of this computer. Without them, they are those of the system, which only Windows has.
	Drives Drives
}

// Runtime is rclone inside this process. rclone keeps global state, so there can be
// only one at a time.
type Runtime struct {
	// MayRead, if set before the first call, refuses files of this computer that rclone has found below another connection, by their full
	// names. A file of a chunker, for example, is read from others whose names nobody else knows.
	MayRead func(files []string) error
	// MayName, if set before the first call, refuses a file that an option of a connection names, as rclone opens it. That can send what is in it to the
	// server of the connection, such as a key with which that one is to encrypt.
	MayName func(file string) error
	// MayEnter, if set before the first call, refuses a place in a connection that has files of its own if nobody may look there. A look at an
	// encrypted folder also goes into the folders in it, and nobody else knows which.
	MayEnter func(ctx context.Context, at wire.Location) error
	// MountedIn returns the names of this engine's mounts immediately below an absolute path on disk.
	MountedIn func(folder string) map[string]bool
	// Vaults, if set before the first call, has the files of the connections that show a vault of Cryptomator.
	Vaults Vaults
	// Heard, if set before the first call, gets what any work with a connection says about its server: nil whenever that has just answered, or
	// the error with which the work has ended. begun is when the work has begun: the connection can lead somewhere else by now. It is called very
	// often and must not wait for anything. Work with two connections says nothing, because nobody can tell which of them has answered.
	Heard func(connection string, begun time.Time, err error)

	store    store.Store
	redactor *redact.Redactor
	log      slog.Handler
	cacheDir string
	mayOpen  func(path string) error // see Config
	spool    string                  // see Config
	drives   Drives                  // see Config; nil if this computer has one root folder
	limits   limits
	config   *storage
	lenses   *lens.Table
	looks    looks
	keys     *hostKeys
	// certificates has the questions about certificates.
	certificates *certificates
	ways         *way.Ways // to servers behind others, and to those that want a person at each sign-in
	asking       sync.Map  // of bool, by connection: what asksPerson says and nobody could save
	signIns      signIns
	// SignedIn, if set before the first call, hears of each connection to whose server a person has just signed in.
	SignedIn func(connection string)
	pacer    *pace.Pacer
	// openings finds the opening a nested backend belongs to: *fs.ConfigInfo to *opening.
	openings sync.Map
	// refusedCertificates says of a certificate whether its server has refused it and taken the key alone, see usedCertificate.
	refusedCertificates sync.Map
	certificateTries    sync.Map // of chan struct{}, by the same key: whose turn it is to show it
	// running ends, with a cause for the clients, when Close is called.
	running context.Context
	stop    context.CancelCauseFunc
	// callback gets what the browser brings back from a sign-in.
	callback *signin.Callback
	// work counts our goroutines and the calls on backends. Once closed is set, only
	// those counted already, or Close itself, may add to it.
	work sync.WaitGroup

	ends endedSessions

	mu          sync.Mutex // guards everything below and the fields of generation
	closed      bool
	generations map[string]*generation // by connection id
}

// limits are the times the design fixes. Tests use shorter ones.
type limits struct {
	call      time.Duration // a call without progress
	transfer  time.Duration // the same for the copy of a file
	probe     time.Duration // reading the key of an SSH server
	reprobe   time.Duration // between two probes of one server
	challenge time.Duration // the life of a challenge
	unused    time.Duration // until an unused backend is closed
	resave    time.Duration // until a failed save is tried again
	session   time.Duration // how long a new session has to last, see endedSessions
	growing   time.Duration // between two looks at a file that somebody is perhaps still writing
	looked    time.Duration // how long the answer counts that a password does not fit, if somebody only reads
	typed     time.Duration // how long a look goes on if nothing there can say whether a password is right, see search.until
	changes   time.Duration // how long a change waits for such a look
	ways      way.Limits
	// certificate is how long an opening waits for another one that shows the same certificate. That one can hang at a server that
	// has forgotten it.
	certificate time.Duration
}

var defaultLimits = limits{
	call: 30 * time.Second,
	// Longer than the 5 minutes after which rclone itself gives up a silent connection. It
	// then knows the reason, and a hash of a large file can take that long.
	transfer:  10 * time.Minute,
	probe:     15 * time.Second,
	reprobe:   30 * time.Second,
	challenge: 10 * time.Minute,
	unused:    5 * time.Minute,
	resave:    30 * time.Second,
	session:   time.Minute,
	growing:   time.Second,
	looked:    10 * time.Second,
	typed:     30 * time.Second,
	changes:   15 * time.Second, // a program in a volume hears nothing at all after 30 seconds, see volume.answerLimit
	ways:      way.DefaultLimits,

	certificate: 10 * time.Second,
}

// active is the runtime that the guard and the log handler of this process serve.
var active atomic.Pointer[Runtime]

var errStopping = wire.Errorf(wire.CodeEngineStopping, "the engine is stopping")

// Start sets rclone up: global settings, config adapter, backend guard.
func Start(cfg Config) (*Runtime, error) { return start(cfg, defaultLimits) }

func start(cfg Config, limits limits) (*Runtime, error) {
	r := &Runtime{
		store:       cfg.Store,
		redactor:    cfg.Redactor,
		log:         cfg.Redactor.Handler(cfg.Logger.Handler()),
		cacheDir:    cfg.CacheDir,
		mayOpen:     cfg.MayOpen,
		spool:       cfg.Spool,
		drives:      cfg.Drives,
		limits:      limits,
		callback:    signin.NewCallback(),
		generations: make(map[string]*generation),
		looks:       looks{all: make(map[string]*looked)},
		pacer:       pace.New(),
		ends:        endedSessions{last: make(map[string]time.Time)},
	}
	if r.drives == nil {
		r.drives = drivesOfSystem()
	}
	r.running, r.stop = context.WithCancelCause(context.Background())
	learn := func(typ, name, value string) { r.learn(typ, name, value) }
	r.config = newStorage(cfg.Store, learn, limits.resave)
	r.lenses = lens.New(cfg.Store, func(c store.Connection) { r.learnAll(c.Type, c.Options) })
	r.lenses.RootOf, r.lenses.ReadPath, r.lenses.PlaceOfRead = rootBelow, readPath, placeOfRead
	if r.drives != nil {
		r.lenses.OnDisk = r.pathOnDrive
	}
	r.config.written = r.lenses.Written
	r.keys = newHostKeys(r.running, cfg.Store, limits)
	r.certificates = newCertificates(cfg.Store, limits)
	r.ways = way.New(limits.ways, func(secret string) { r.redactor.Add(secret) }, func(text string) { fs.Debugf(nil, "%s", text) })
	if !active.CompareAndSwap(nil, r) {
		return nil, errors.New("rclone is already running in this process")
	}
	if err := r.setUp(cfg); err != nil {
		active.Store(nil)
		return nil, err
	}
	return r, nil
}

// fixedSettings makes the changes to rclone that are the same for every Runtime. They
// are made once, because backends of an earlier Runtime may still be reading them.
var fixedSettings = sync.OnceValue(func() error {
	// internal/rcenv has set it so that nothing is created during initialisation.
	if err := os.Unsetenv("RCLONE_CONFIG"); err != nil {
		return err
	}
	// Otherwise rclone handles SIGINT and SIGTERM itself and ends the process in the
	// middle of our own shutdown.
	atexit.IgnoreSignals()

	ci := fs.GetConfig(context.Background())
	ci.AskPassword = false
	ci.ConnectTimeout = fs.Duration(15 * time.Second)
	ci.LowLevelRetries = 3
	ci.DefaultTime = fs.Time{}
	// More than there can be calls at a time: rclone drops the oldest group when there
	// are too many, with the errors in it. See forgetStats.
	ci.MaxStatsGroups = 100_000
	// The shared backend cache holds one lock while it closes a backend, so one frozen
	// server would block every connection. Our own table replaces it.
	ci.FsCacheExpireDuration = 0
	// rclone makes every HTTP client from a copy of http.DefaultTransport. The first use of the
	// original changes it, which could happen during the copying. It also sets a map that tells a
	// copy to leave HTTP/2 to somebody else, so all later clients would do without. The original
	// does not need the map any more.
	if original, ok := http.DefaultTransport.(*http.Transport); ok {
		original.CloseIdleConnections() // counts as the first use
		original.TLSNextProto = nil
	}
	// Some backends share one transport that keeps the settings of whoever asks first. Each of them gets one of its own, see
	// withOwnTransport, and whoever does not come through the guard has to find a strict one.
	ci.InsecureSkipVerify = false
	fshttp.NewTransport(context.Background())
	// The cipher for hidden passwords is made for the first one of them, without a lock. Two connections can be the first at the same time.
	if _, err := obscure.Obscure(""); err != nil {
		return err
	}

	fs.SetLogger(logHandler{})
	installJump()
	installVault()
	installGuard()
	return nil
})

// logHandler passes the log of rclone on to the active runtime. rclone reads its logger
// without a lock, and backends of an earlier Runtime can leave goroutines behind that
// still log, so the logger itself must not change.
type logHandler struct{}

func (logHandler) active() slog.Handler {
	if r := active.Load(); r != nil {
		return r.log
	}
	return slog.DiscardHandler
}

func (h logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.active().Enabled(ctx, level)
}

func (h logHandler) Handle(ctx context.Context, rec slog.Record) error {
	if hasPlainName(rec) {
		return nil
	}
	return h.active().Handle(ctx, rec)
}

// hasPlainName reports whether a line of rclone can have a plain name of an encrypted folder with it. Some have it in their text, and some
// are about a thing that is called so.
func hasPlainName(rec slog.Record) (has bool) {
	for _, begin := range []string{"crypt: directory ", "Skipping undecryptable ", "Undecryptable ", "Creating backend with remote ", "fs cache: "} {
		if strings.HasPrefix(rec.Message, begin) {
			return true
		}
	}
	rec.Attrs(func(a slog.Attr) bool {
		has = a.Key == "objectType" && canBeSealed(a.Value.String())
		return !has
	})
	return has
}

// canBeSealed reports whether what has a type of rclone can be in an encrypted folder and have its plain name. rclone opens such a folder itself if
// a union, a chunker or a compress is built on it, also through others. Nobody can tell from the type whether there is one, so it counts for all of
// these backends.
func canBeSealed(typ string) bool {
	backend, _, _ := strings.Cut(strings.TrimPrefix(typ, "*"), ".")
	return slices.Contains([]string{"chunker", "combine", "compress", "crypt", "hasher", "union", "upstream"}, backend)
}

// NameInLog returns the name of a file for a log, or "" if that can be a plain one of an encrypted folder.
func NameInLog(o fs.Object) string {
	if canBeSealed(fmt.Sprintf("%T", o)) {
		return ""
	}
	return o.String()
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler { return h.active().WithAttrs(attrs) }

func (h logHandler) WithGroup(name string) slog.Handler { return h.active().WithGroup(name) }

// setUp connects rclone's process-wide state with r.
func (r *Runtime) setUp(cfg Config) error {
	if err := fixedSettings(); err != nil {
		return err
	}
	level := fs.LogLevelInfo
	if cfg.Logger.Enabled(context.Background(), slog.LevelDebug) {
		level = fs.LogLevelDebug
	}
	if ci := fs.GetConfig(context.Background()); ci.LogLevel != level {
		ci.LogLevel = level
	}
	if err := config.SetCacheDir(cfg.CacheDir); err != nil {
		return err
	}
	if err := config.SetConfigPath(filepath.Join(cfg.ConfigDir, "rclone.conf")); err != nil {
		return err
	}
	config.SetData(r.config)
	if config.Data() != config.Storage(r.config) {
		// SetData does nothing, without an error, for some paths.
		return fmt.Errorf("rclone does not accept %q as its configuration folder", cfg.ConfigDir)
	}
	return nil
}

// Version returns the version of the embedded rclone. fs.Version would add "-DEV", as in
// every program that is not rclone's own release.
func Version() string { return fs.VersionTag }

// Close shuts all open backends down.
func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	for _, g := range r.generations {
		r.retire(g)
	}
	r.mu.Unlock()
	r.stop(errStopping)

	done := make(chan struct{})
	go func() {
		defer close(done)
		atexit.Run()
		r.work.Wait()
	}()
	// Calls to servers behind others end only with the way there, which can wait for a person.
	waysErr := r.ways.Close(ctx)
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil || waysErr != nil {
		err = errors.New("some connections did not close in time")
	}
	r.config.close()
	active.CompareAndSwap(r, nil)
	return err
}

// Warnings returns the problems the user should know about, for GET /v1/engine.
func (r *Runtime) Warnings() []string { return r.config.warnings() }

// Prepare runs rclone's own set-up for a new connection on a draft that exists only
// in memory, and returns the options to store, with passwords obscured. It does not
// touch the store. It returns setup_required when the provider asks a question; a Setup answers those.
func (r *Runtime) Prepare(ctx context.Context, draft store.Connection) (map[string]string, error) {
	provider, err := fs.Find(draft.Type)
	if err != nil {
		return nil, wire.Errorf(wire.CodeNotFound, "unknown provider %q", draft.Type)
	}
	params, err := r.typedOptions(draft)
	if err != nil {
		return nil, err
	}
	section := r.config.addDraft()
	defer r.config.takeDraft(section)
	var question *fs.ConfigOut
	err = r.ask(ctx, provider, func(ctx context.Context) (err error) {
		if err := r.mayRead(provider, params); err != nil {
			return err
		}
		question, err = config.CreateRemote(ctx, section, draft.Type, params, config.UpdateRemoteOpt{
			NonInteractive: true,
			// Without this, a typed password that looks obscured would be stored as it is.
			Obscure: true,
		})
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case question == nil:
	case question.State != "":
		return nil, wire.Errorf(wire.CodeSetupRequired, "%s needs a sign-in or asks questions before the connection can be saved", draft.Type)
	case question.Error != "":
		return nil, r.Clean(errors.New(strings.TrimSpace(question.Error)))
	}
	options := newOptions(r.config.takeDraft(section))
	r.learnAll(draft.Type, options)
	return options, nil
}

// typedOptions checks the options that somebody has entered, and returns them for rclone.
func (r *Runtime) typedOptions(draft store.Connection) (rc.Params, error) {
	params, typed := make(rc.Params, len(draft.Options)), make(map[string]string, len(draft.Options))
	for name, value := range withSwitches(draft.Type, draft.Options) {
		if strings.ContainsAny(value, "\r\n") {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "the value must be a single line").WithField(name)
		}
		// To rclone an empty value is the same as none, except that it would turn an
		// empty password into one that is set.
		if value != "" {
			params[name] = value
			typed[name] = value
		}
	}
	r.learnAll(draft.Type, typed)
	return params, nil
}

// withSwitches returns options in which every switch has one of the words "true" and "false". rclone takes others too, such as "1",
// but its questions do not: Seafile would not ask for the code of a second factor then, and the connection could never sign in.
func withSwitches(typ string, options map[string]string) map[string]string {
	ri, err := fs.Find(typ)
	if err != nil {
		return options
	}
	options = maps.Clone(options)
	for name, value := range options {
		if o := ri.Options.Get(name); o != nil && (o.Type() == "bool" || o.Type() == "Tristate") {
			if on, err := strconv.ParseBool(value); err == nil {
				options[name] = strconv.FormatBool(on)
			}
		}
	}
	return options
}

// newOptions returns what to store of the content of a draft.
func newOptions(draft map[string]string) map[string]string {
	maps.DeleteFunc(draft, func(name, value string) bool { return name == "type" || value == "" })
	return draft
}

// List returns one folder of a connection (or of wire.LocalID). The path is relative
// to the root of the connection. For one that is built on another one, the list comes from there.
func (r *Runtime) List(ctx context.Context, id, path string) (wire.Listing, error) {
	if err := CheckPath(path); err != nil {
		return wire.Listing{}, err
	}
	place, err := r.lenses.Below(ctx, wire.Location{Connection: id, Path: path}, wire.Folder)
	if err != nil {
		return wire.Listing{}, err
	}
	var listing wire.Listing
	if place.Parts == nil {
		if listing, err = r.list(ctx, place.Connection, place.Path); err != nil {
			return wire.Listing{}, r.ErrorAt(ctx, err, place)
		}
	}
	return r.ListOf(ctx, place, listing)
}

func (r *Runtime) list(ctx context.Context, id, path string) (wire.Listing, error) {
	if r.isVault(id) {
		return r.Vaults.List(ctx, wire.Location{Connection: id, Path: path})
	}
	at, err := r.OnDrive(wire.Location{Connection: id, Path: path})
	if err != nil {
		return wire.Listing{}, err
	}
	if at.IsList() {
		return r.listDrives()
	}
	var listing wire.Listing
	err = r.use(ctx, at.Connection, func(ctx context.Context, f fs.Fs) (err error) {
		listing, err = listFolder(ctx, f, at.Path)
		return err
	})
	if err != nil {
		return wire.Listing{}, at.Error(err)
	}
	for i, warning := range listing.Warnings {
		listing.Warnings[i] = wire.Shorten(r.redactor.String(warning)) // as in explain
	}
	listing.Lost = wire.Shorten(r.redactor.String(listing.Lost))
	return at.Listing(listing), nil
}

// Stat returns the entry of one file or folder of a connection, as List shows it. It reads
// the whole folder above it, because that is the only proof if there is no such entry.
func (r *Runtime) Stat(ctx context.Context, id, path string) (wire.Entry, error) {
	if err := CheckPath(path); err != nil {
		return wire.Entry{}, err
	}
	forms, err := r.lenses.Forms(ctx, wire.Location{Connection: id, Path: path})
	if err != nil {
		return wire.Entry{}, err
	}
	_, entry, err := lens.Find(forms, func(p lens.Place) (wire.Entry, error) { return r.stat(ctx, p.Connection, p.Path) })
	if err != nil {
		return wire.Entry{}, r.ErrorAt(ctx, err, forms...)
	}
	return entry, nil
}

func (r *Runtime) stat(ctx context.Context, id, path string) (wire.Entry, error) {
	if r.isVault(id) {
		return r.Vaults.Stat(ctx, wire.Location{Connection: id, Path: path})
	}
	at, err := r.OnDrive(wire.Location{Connection: id, Path: path})
	if err != nil {
		return wire.Entry{}, err
	}
	if at.IsList() {
		return wire.Entry{Kind: wire.Folder}, nil
	}
	var entry wire.Entry
	err = r.use(ctx, at.Connection, func(ctx context.Context, f fs.Fs) (err error) {
		path, err := ownPath(f, at.Path)
		if err != nil {
			return err
		}
		if path == "" {
			entry = wire.Entry{Kind: wire.Folder}
			return checkFolder(ctx, f, "")
		}
		entry, err = lookUp(ctx, f, path)
		return err
	})
	if err != nil {
		return wire.Entry{}, at.Error(err)
	}
	return at.Entry(entry), nil
}

// WithPath is lens.WithPath.
func WithPath(e wire.Entry, path string) wire.Entry { return lens.WithPath(e, path) }

// Invalidate makes the next use of the connection, and of every connection that
// refers to it or is reached through it, open a new backend. Call it after a delete or an edit.
func (r *Runtime) Invalidate(id string) {
	r.ways.Forget(id)
	r.closes(id)
}

// Awake is Invalidate for all connections after the computer has slept, because most of them are dead then without saying so. A connection
// for which somebody has given a code stays as long as its server answers.
func (r *Runtime) Awake() {
	r.ways.Awake()
	all, _ := r.store.Connections()
	for _, c := range all {
		r.closes(c.ID)
	}
}

func (r *Runtime) closes(id string) {
	r.ends.forget(id)
	r.lenses.Forget(id)
	r.looks.forget(id)
	r.retireIf(func(o *opening) bool { return o.id == id || o.refersTo(id) })
}

// Edit saves a change by the user, such as a new password, a new sign-in or a new address, with the keys that the user trusts then, see
// store.Store. Backends that are open already cannot write over it, and the next use opens a new one.
func (r *Runtime) Edit(id string, keys []store.TrustedKey, change func(*store.Connection) error) error {
	err := r.config.edit(id, keys, func(c *store.Connection) error {
		err := change(c)
		withoutOld(c)
		return err
	})
	if err != nil {
		return err
	}
	for _, key := range keys {
		r.keys.settle(key.Address)
	}
	r.Invalidate(id)
	return nil
}

// Answer decides an open question about the key or the certificate of a server. Accepting a changed one without replace
// returns trust_required with the same challenge.
func (r *Runtime) Answer(_ context.Context, challengeID string, replace bool) error {
	if connection, isOurs, err := r.certificates.answer(challengeID, replace); isOurs {
		if err == nil {
			r.Invalidate(connection)
		}
		return err
	}
	address, err := r.keys.answer(challengeID, replace)
	if err != nil {
		return err
	}
	r.retireIf(func(o *opening) bool { return o.connectsTo(address) })
	return nil
}
