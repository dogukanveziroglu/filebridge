// Package engine starts and stops the engine process: directories, lock, store,
// rclone, listener, runtime file. See docs/design/engine.md, section 2.
package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gofrs/flock"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/vault"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/webui"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Version is the engine version. Release builds set it with -ldflags.
var Version = "0.0.0-dev"

// ErrAlreadyRunning means that another engine holds the lock.
var ErrAlreadyRunning = errors.New("another engine is already running for this home folder")

// stopLimit is the time each step of a stop may take. A frozen server must not keep
// the process alive. Tests have less time.
var stopLimit = 10 * time.Second

// countLimit is the time to count at the end what is only on this computer.
const countLimit = 10 * time.Second

// Options configure Run.
type Options struct {
	Dirs home.Dirs
	// KeyFiles and Vault are the places where the key of the store can be. If there is no
	// store yet, one is created with its key in Vault.
	KeyFiles, Vault vault.Source
	// InitCommand is the command that creates a store with a key file, for texts to the user.
	InitCommand string
	// Program tells the user when it is not the one any more that is installed. See LookAtProgram.
	Program Program
	// Self is this engine as the system would start it.
	Self autostart.Engine
	// Debug turns on debug logging.
	Debug bool
	// Ready, if set, is called once the engine accepts requests.
	Ready func(wire.Engine)
}

// Run runs the engine until ctx ends or a client asks it to stop. Run returns nil
// after an orderly stop. The caller turns signals into the end of ctx. The log goes to
// standard error.
func Run(ctx context.Context, opts Options) error {
	return run(ctx, opts, func(cfg rcl.Config, stateDir, mounts string, own func() []string) (core, error) {
		return startCore(cfg, opts.Dirs.Root, stateDir, mounts, own)
	})
}

func run(ctx context.Context, opts Options, start func(cfg rcl.Config, stateDir, mounts string, own func() []string) (core, error)) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	redactor := redact.New()
	level := slog.LevelInfo
	if opts.Debug {
		level = slog.LevelDebug
	}
	logger := slog.New(redactor.Handler(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	// A core file would hold every secret in plain text.
	if err := disableCoreDumps(); err != nil {
		logger.Warn("cannot turn core dumps off", "error", err)
	}

	if err := opts.Dirs.Create(); err != nil {
		return fmt.Errorf("cannot prepare the engine's folders: %w", err)
	}
	mounts := filepath.Join(opts.Dirs.Runtime, "mounts.json")
	unlock, err := lockSoon(ctx, opts.Dirs, func() bool { return volume.FreeDead(mounts, newFront(logger)) })
	if err != nil {
		return err
	}
	defer unlock()
	if err := opts.Dirs.Check(); err != nil {
		return fmt.Errorf("cannot use the engine's folders: %w", err)
	}
	// Under the locks, a runtime file can only be left over from a crash. Clients and a
	// second engine would take its process id for ours.
	if err := opts.Dirs.RemoveRuntime(); err != nil {
		return err
	}
	if err := opts.Dirs.EmptyTemp(); err != nil {
		return fmt.Errorf("cannot prepare the folder for temporary files: %w", err)
	}
	// It goes last and still under the locks, so that its end means that the engine has
	// finished, and that it is never the file of the next engine.
	defer func() {
		if err := opts.Dirs.RemoveRuntime(); err != nil {
			logger.Error("cannot delete the runtime file", "error", err)
		}
	}()

	sealed := store.Open(ctx, store.Config{
		Dir:            opts.Dirs.Config,
		KeyFiles:       opts.KeyFiles,
		Vault:          opts.Vault,
		WithoutSecrets: withoutSecrets,
		InitCommand:    opts.InitCommand,
	})
	b := &backend{stop: stop, store: sealed, program: opts.Program}
	defer func() {
		if err := b.store.Close(); err != nil {
			logger.Error("cannot close the store", "error", err)
		}
	}()

	b.core, err = start(rcl.Config{
		ConfigDir: opts.Dirs.Config,
		CacheDir:  opts.Dirs.Cache,
		Store:     b.store,
		Logger:    logger,
		Redactor:  redactor,
	}, opts.Dirs.State, mounts, func() []string {
		return []string{opts.Dirs.Config, opts.Dirs.State, opts.Dirs.Cache, opts.Dirs.Runtime, sealed.KeyFile()}
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := b.core.Close(); err != nil {
			logger.Error("the engine did not stop cleanly", "error", err)
		}
	}()

	// The user may unlock the vault much later, and nobody but the store learns of it.
	go b.store.Watch(ctx)
	go func() {
		select {
		case <-b.store.Opened():
			b.core.StoreOpened()
		case <-ctx.Done():
		}
	}()

	return b.serve(ctx, opts, logger, redactor)
}

// freeLimit is the time that an engine has to end after its mounts were taken away, and the system to give back the locks of one that has ended.
const freeLimit = 3 * time.Second

// lockSoon is lock for an engine that takes the place of one which was killed. That one cannot end while one of its threads waits for a
// mount that only it has served, and would hold the lock until the computer is started again. freeDead is volume.FreeDead. And macOS can hold the locks
// for a moment longer than the process (seen once in 25 runs).
func lockSoon(ctx context.Context, dirs home.Dirs, freeDead func() bool) (unlock func(), err error) {
	unlock, err = lock(dirs)
	if !errors.Is(err, ErrAlreadyRunning) || !hasEnded(dirs) && !freeDead() {
		return unlock, err
	}
	for end := time.Now().Add(freeLimit); errors.Is(err, ErrAlreadyRunning) && time.Now().Before(end) && ctx.Err() == nil; {
		pause(ctx, 20*time.Millisecond)
		unlock, err = lock(dirs)
	}
	return unlock, err
}

// hasEnded reports whether the runtime folder has the file of an engine that is certainly gone. One that ends in the usual way takes it along.
func hasEnded(dirs home.Dirs) bool {
	f, err := dirs.ReadRuntime()
	if err != nil {
		return false
	}
	return isGone(f.PID)
}

const runtimeLock = "runtime.lock"

// lock makes sure that there is one engine for each folder with something that only one may change. The folders can be chosen
// separately. The lock files have different names, because two of them can also be the same folder. The system releases the
// locks when the process ends, however it ends, so the files themselves are never deleted.
func lock(dirs home.Dirs) (unlock func(), err error) {
	var held []*flock.Flock
	unlock = func() {
		for _, l := range slices.Backward(held) {
			_ = l.Unlock()
		}
	}
	for _, folder := range []struct {
		dir, file string
		why       func() string
	}{
		{dirs.Runtime, runtimeLock, func() string {
			// The first engine may still be starting and have no runtime file yet.
			if f, err := dirs.ReadRuntime(); err == nil {
				return fmt.Sprintf(" (process %d)", f.PID)
			}
			return ""
		}},
		// Clients with our runtime folder do not find that engine. A runtime file in it was left by a crash, so the
		// process id there is not the right one.
		{dirs.Config, "engine.lock", func() string {
			return fmt.Sprintf(", but with a runtime folder other than %s; check XDG_RUNTIME_DIR", dirs.Runtime)
		}},
		{dirs.State, "state.lock", func() string {
			return fmt.Sprintf(", and uses %s too, but with other settings than those in %s; check XDG_STATE_HOME and XDG_CONFIG_HOME", dirs.State, dirs.Config)
		}},
	} {
		l := flock.New(filepath.Join(folder.dir, folder.file), flock.SetPermissions(0o600))
		isLocked, err := l.TryLock()
		if err == nil && isLocked {
			held = append(held, l)
			continue
		}
		unlock()
		if err != nil {
			return nil, fmt.Errorf("cannot lock %s: %w", l, err)
		}
		return nil, fmt.Errorf("%w%s", ErrAlreadyRunning, folder.why())
	}
	return unlock, nil
}

// serve runs the API until ctx ends.
func (b *backend) serve(ctx context.Context, opts Options, logger *slog.Logger, redactor *redact.Redactor) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("cannot listen on 127.0.0.1: %w", err)
	}
	address := listener.Addr().String()

	b.started = time.Now().UTC().Truncate(time.Second)
	token, proofKey := "fbk_"+randomHex(), randomHex()
	redactor.Add(token, proofKey)
	rawKey, _ := hex.DecodeString(proofKey)

	requests, refuse := context.WithCancelCause(context.Background())
	defer refuse(nil)
	server := &http.Server{
		Handler: api.New(api.Config{
			Backend:     b,
			Transfers:   b.Transfers(),
			Volumes:     b.Volumes(),
			Changes:     b.Changes(),
			Services:    b.Services(),
			Walks:       b.Walks(),
			Drops:       b.Drops(),
			Contents:    b.Contents(),
			AtSignIn:    &atSignIn{engine: opts.Self},
			Speeds:      b.Speeds(),
			Pauses:      b.Pauses(),
			Notices:     b.Notices(),
			Contacts:    b.Contacts(),
			Shown:       b.LastShown(),
			Jobs:        b.Jobs(),
			Edits:       b.Edits(),
			Credentials: []api.Credentials{{Client: "owner", TokenHash: sha256.Sum256([]byte(token)), ProofKey: rawKey}},
			Address:     address,
			Logger:      logger,
			Redactor:    redactor,
			Screens:     webui.Handler(),
		}),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      api.WriteLimit, // the API starts it again for each answer
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		BaseContext:       func(net.Listener) context.Context { return requests },
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()

	file := wire.RuntimeFile{
		API:           wire.APIVersion,
		URL:           "http://" + address,
		Client:        "owner",
		Token:         token,
		ProofKey:      proofKey,
		PID:           os.Getpid(),
		EngineVersion: Version,
		StartedAt:     b.started,
		Config:        opts.Dirs.Config,
	}
	if err := opts.Dirs.WriteRuntime(file); err != nil {
		server.Close()
		return fmt.Errorf("cannot write the runtime file: %w", err)
	}
	looking, enough := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		staysFound(looking, opts.Dirs, file, logger)
	}()
	defer func() { enough(); <-done }() // before Run deletes the file

	info := b.Engine()
	logger.Info("engine started", "address", address, "version", Version, "rclone", info.RcloneVersion, "store", info.Store)
	if opts.Ready != nil {
		opts.Ready(info)
	}

	select {
	case <-ctx.Done():
	case err = <-served:
		err = fmt.Errorf("the API stopped by itself: %w", err)
	}

	logger.Info("engine is stopping")
	refuse(wire.Errorf(wire.CodeEngineStopping, "the engine is stopping"))
	limit, cancel := context.WithTimeout(context.Background(), stopLimit)
	defer cancel()
	if shutdownErr := server.Shutdown(limit); shutdownErr != nil {
		logger.Error("requests did not end in time", "error", shutdownErr)
		server.Close()
	}
	limit, cancel = context.WithTimeout(context.Background(), countLimit) // the requests can have needed all of the other one
	defer cancel()
	switch n, countErr := unsentFiles(limit, b.Changes()); { // whoever turns the computer off now has to know it
	case countErr != nil:
		logger.Warn("nobody can say whether files that programs have saved are only on this computer", "error", countErr)
	case n > 0:
		logger.Warn("files that programs have saved are only on this computer, and what waits is sent after the next start", "files", n)
	}
	return err
}

// unsentFiles returns how many files that programs have saved are not at their server.
func unsentFiles(ctx context.Context, all api.Changes) (n int, err error) {
	some, err := all.List(ctx)
	for _, c := range some {
		if c.State.IsUnsent() {
			n++
		}
	}
	return n, err
}

func randomHex() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// core is everything behind the API. Tests replace it.
type core interface {
	Providers() []wire.ProviderSummary
	Provider(typ string) (wire.Provider, error)
	List() ([]wire.Connection, error)
	Get(id string) (wire.Connection, error)
	Create(ctx context.Context, n wire.NewConnection) (wire.Created, error)
	Look(ctx context.Context, n wire.NewLook) (wire.Look, error)
	Recovery(id string) (wire.Recovery, error)
	Update(ctx context.Context, id string, c wire.ConnectionChange) (wire.Connection, error)
	Unlock(ctx context.Context, id string, with wire.Unlock) (wire.Connection, error)
	Lock(ctx context.Context, id string, anyway bool) (wire.Connection, error)
	Copy(ctx context.Context, id string, n wire.NewCopy) (wire.ConnectionCopy, error)
	Address(typed wire.TypedAddress) (wire.Address, error)
	Export(n wire.NewExport) (wire.Export, error)
	Delete(id string, force bool) error
	Check(ctx context.Context, id string) (wire.Check, error)
	Files(ctx context.Context, id, path string) (wire.Listing, error)
	Size(ctx context.Context, id, path string, kind wire.EntryKind, operation wire.Operation) (wire.Size, error)
	NewFolder(ctx context.Context, id string, n wire.NewFolder) (wire.Entry, error)
	NewFile(ctx context.Context, id string, n wire.NewFile) (wire.Entry, error)
	Trust(ctx context.Context, challengeID, decision string) error
	Distrust(id string) error
	api.Drafts
	api.Imports
	api.SignIns
	Transfers() api.Transfers
	Volumes() api.Volumes
	Changes() api.Changes
	Services() api.Services
	VolumeSupport() wire.VolumeSupport
	Walks() api.Walks
	Drops() api.Drops
	Contents() api.Contents
	Speeds() api.Speeds
	Pauses() api.Pauses
	Notices() api.Notices
	Contacts() api.Contacts
	LastShown() api.Shown
	Jobs() api.Jobs
	Edits() api.Edits
	// StoreOpened is called once the store can be used, at the start or later.
	StoreOpened()
	// Warnings returns the problems the user should know about.
	Warnings() []string
	// Close stops the walks, the volumes and the transfers and closes everything. Each step takes stopLimit at most.
	Close() error
}

// backend adds what the engine knows about itself to the core.
type backend struct {
	core
	store   *store.Sealed
	stop    func()
	started time.Time
	program Program
}

// Engine implements api.Backend.
func (b *backend) Engine() wire.Engine {
	return wire.Engine{
		API:           wire.APIVersion,
		EngineVersion: Version,
		RcloneVersion: rcl.Version(),
		PID:           os.Getpid(),
		StartedAt:     b.started,
		Store:         string(b.store.State()),
		Warnings:      slices.Concat(b.program.warnings(), b.store.Warnings(), b.core.Warnings()),
		Volumes:       b.core.VolumeSupport(),
	}
}

// Stop implements api.Backend.
func (b *backend) Stop() { b.stop() }
