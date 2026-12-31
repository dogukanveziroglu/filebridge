package rcl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/hasher"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
)

// maxAbandoned is how many attempts to open one connection may still be running, after
// everybody has given up waiting for them, before new ones are refused.
const maxAbandoned = 3

// maxStuck is how many backends of one connection are replaced because they do not answer.
// The next one stays in use whatever happens: the reason can also be one folder of a
// healthy server, and then the calls for other folders still work.
const maxStuck = 2

// maxNested is how many backends one opening may open. References that lead to each other in a
// circle would go on for ever and fill the memory: rclone sees only an alias of itself.
const maxNested = 100

var errNested = wire.Errorf(wire.CodeOptionInvalid, "the connection is built on more than %d others, or they lead to each other in a circle", maxNested)

// maxUsers is how many calls may use one backend at a time. Calls that wait for a frozen
// server or a dead network mount cannot be cancelled, and each keeps a goroutine or even
// a thread of the system.
const maxUsers = 500

// generation is one life of a connection in the table of open backends. An edit, a
// delete and a trust change end it, and the next use starts a new one.
type generation struct {
	current *backend // nil until an opening has succeeded
	opening *opening // the attempt that new requests join, or nil
	// last is the latest attempt, whatever has become of it. It knows the id, and as soon as
	// it has come so far, what the connection refers to. Until then the ones before it do.
	last      *opening
	abandoned []*opening     // attempts that nobody waits for any more and that are still running
	stuck     int            // backends that were replaced because of isStuck and have not closed yet
	left      map[*call]bool // the calls that still wait for the server although nobody waits for them
}

// backend is an open backend and the calls that use it.
type backend struct {
	*opening
	generation *generation
	fs         fs.Fs
	door       *Backend // what the packages below internal/rcl see of it
	opened     time.Time
	calls      map[*call]bool
	answered   time.Time   // when the server last answered one of the calls
	silent     bool        // a call has ended without an answer since then, after the whole limit
	retired    bool        // closes after its last call
	stuck      bool        // counts in generation.stuck until it has closed
	unused     *time.Timer // closes it when it has had no calls for a while
}

// call is one use of a backend.
type call struct {
	*backend
	since time.Time     // it has been waiting for the server since then; guarded by Runtime.mu
	limit time.Duration // after waiting that long, the server seems to have forgotten it
}

// opening is one attempt to open a connection. rclone cannot cancel it, so it runs in
// its own goroutine and can outlive every request that waits for it.
type opening struct {
	id      string
	started time.Time
	// done is closed when there is a result, or when the attempt has been forgotten or was overtaken by a change of the connection, and
	// err is nil. Those who wait then look at the table again.
	done      chan struct{}
	err       error
	forgotten bool // guarded by Runtime.mu

	mu          sync.Mutex // union and combine open their members in parallel
	connections []string   // names of all backends that were opened on the way
	providers   []string   // of these backends
	servers     []sshServer
	tls         []tlsServer // for which the user can accept a certificate
	downloads   string      // where S3 gets its files, if its options have an address for that
	opened      []fs.Fs     // in the order they were ready, so wrappers come after their base
	accesses    []*access
	gaps        []string // why a listing can miss entries without an error
	refused     error
	slash       string // see Backend.Slash
	ways        []*way.Way
	insides     []inside
	// asked is the connection whose server has asked rclone something that only a person can answer, and question what that was.
	asked, question string
	// showsCertificate says that an SSH connection was opened with the certificate of its key, see Runtime.signInWith.
	showsCertificate bool
	hasReadKeys      bool // see readsKeys

	sending sending
}

// acquire starts a call on the open backend of a connection. The caller must release it.
// Requests that arrive together share one opening. asked is when the time limit in ctx
// started, and limit is how long the call may wait for the server.
func (r *Runtime) acquire(ctx context.Context, id string, asked time.Time, limit time.Duration) (*call, error) {
	begun := time.Now()
	c, err := r.acquireOne(ctx, id, asked, limit)
	if err != nil {
		r.heard(id, begun, err)
	}
	return c, err // an open backend says nothing: some open without an answer
}

func (r *Runtime) acquireOne(ctx context.Context, id string, asked time.Time, limit time.Duration) (*call, error) {
	for {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return nil, errStopping
		}
		g := r.generations[id]
		if g == nil {
			g = &generation{}
			r.generations[id] = g
		}
		if b := g.current; b != nil && g.stuck < maxStuck && b.isStuck() {
			b.stuck = true
			g.stuck++
			r.retire(g)
		}
		if b := g.current; b != nil && len(b.calls) >= maxUsers {
			r.mu.Unlock()
			return nil, wire.Errorf(wire.CodeRemoteTimeout, "%d requests are waiting for an answer already", maxUsers)
		} else if b != nil {
			c := &call{backend: b, since: asked, limit: limit}
			if b.opened.After(asked) {
				c.since = b.opened
			}
			r.work.Add(1) // until release, so that Close waits for the call
			b.calls[c] = true
			b.unused.Stop()
			r.mu.Unlock()
			return c, nil
		}
		if g.opening != nil && time.Since(g.opening.started) >= r.limits.call {
			g.forget()
		}
		if g.opening == nil {
			if len(g.abandoned) >= maxAbandoned {
				abandoned := slices.Clone(g.abandoned)
				r.mu.Unlock()
				if err := r.waitsForAgent(abandoned...); err != nil {
					return nil, err
				}
				return nil, wire.Errorf(wire.CodeRemoteTimeout, "the server has not answered several earlier attempts, which are still running")
			}
			o := &opening{id: id, started: time.Now(), done: make(chan struct{})}
			g.opening, g.last = o, o
			r.work.Go(func() { r.open(g, o) })
		}
		o := g.opening
		r.mu.Unlock()

		select {
		case <-o.done:
			if o.err != nil {
				return nil, o.err
			}
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), errNoProgress) {
				// The next request starts a new attempt, so that a short hiccup does not
				// last for minutes. But a request that came earlier may have started this
				// one only a moment ago. Without a fair time for each attempt, requests that
				// keep coming would end them all.
				r.mu.Lock()
				if g.opening == o && time.Since(o.started) >= r.limits.call/2 {
					g.forget()
				}
				r.mu.Unlock()
				if err := r.waitsForAgent(o); err != nil {
					return nil, err
				}
			}
			return nil, endError(ctx)
		}
	}
}

// release ends a call. answered says whether it ended because the server had answered.
func (r *Runtime) release(c *call, answered bool) {
	defer r.work.Done()
	r.mu.Lock()
	defer r.mu.Unlock()
	b := c.backend
	if answered {
		b.answered, b.silent = time.Now(), false
	} else if b.isWaiting(c) {
		// Requests over HTTP end with their context and leave nothing behind in calls. But
		// with HTTP/2 the next ones would use the same lost connection again.
		b.silent = true
	}
	delete(b.calls, c)
	delete(b.generation.left, c)
	if len(b.calls) > 0 {
		return
	}
	switch _, hasNone := b.fs.(*noFiles); {
	case b.retired:
		r.close(b)
	case hasNone: // opening it is all that anybody can want, so each use has to do that again
		r.retire(b.generation)
		r.tidy(b.generation)
	default:
		b.unused.Reset(r.limits.unused)
	}
}

// answered records that the server has sent a part of the answer to a call.
func (r *Runtime) answered(c *call) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.since = time.Now()
	c.backend.answered, c.backend.silent = c.since, false
}

// asks sets the time since which a call waits for the server, which can still be to come.
func (r *Runtime) asks(c *call, since time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.since = since
}

// leave notes that nobody waits for these calls any more, if they still wait for the server.
func (r *Runtime) leave(calls []*call) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range calls {
		if c.calls[c] {
			if c.generation.left == nil {
				c.generation.left = map[*call]bool{}
			}
			c.generation.left[c] = true
			if c.opening.any(func(f fs.Fs) bool { _, isSFTP := f.(*sftp.Fs); return isSFTP && isLimited(f) }) {
				time.AfterFunc(r.limits.call, func() { r.leaveBehind(c) }) // on a slow line, a healthy one can need a while
			}
		}
	}
}

// leaveBehind makes the next call open the connection again if this one still waits for the server, although everything that lend can cut
// was cut by then. That leaves the questions that a lens asks with functions of rclone. If the number of connections is limited, each of
// them would keep one from all others until the server answers, and with a dead disk that can be never. Over FTP rclone gives up after
// five minutes, and there a new sign-in could be refused with the words for a wrong password, because the old one still counts.
func (r *Runtime) leaveBehind(c *call) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g := c.generation; !r.closed && g.left[c] && g.current == c.backend && g.stuck < maxStuck {
		c.stuck = true
		g.stuck++
		r.retire(g)
	}
}

func isLimited(f fs.Fs) bool {
	limit := ""
	switch f.(type) {
	case *ftp.Fs:
		limit = "Concurrency"
	case *sftp.Fs:
		limit = "Connections"
	default:
		return false
	}
	return reflect.ValueOf(f).Elem().FieldByName("opt").FieldByName(limit).Int() > 0
}

// IsCurrent reports whether new calls of a connection get this backend, and not one with other options or another password.
func (r *Runtime) IsCurrent(id string, b *Backend) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.generations[id]
	return g != nil && g.current != nil && g.current.door == b
}

// Left returns how many calls of a connection still wait for the server although nobody waits for them. Each keeps one of its connections.
func (r *Runtime) Left(id string) (count int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g := r.generations[id]; g != nil {
		for c := range g.left {
			if c.backend == g.current { // the connections of an older one do not count
				count++
			}
		}
	}
	return count
}

// isStuck reports whether the server seems to have forgotten the backend: a call has been
// waiting for the whole time limit, whether its caller still waits or not, and nothing else
// was answered meanwhile. Such a backend can wait for a lost connection for minutes, while a
// new one would work. On the local disk only a dead network mount does not answer, and there
// a new backend is of no use. The caller holds Runtime.mu.
func (b *backend) isStuck() bool {
	if b.fs.Features().IsLocal {
		return false
	}
	for c := range b.calls {
		if b.isWaiting(c) {
			return true
		}
	}
	return b.silent
}

// isWaiting reports whether a call has waited for its whole limit while the server has
// answered nothing at all.
func (b *backend) isWaiting(c *call) bool {
	return time.Since(c.since) >= c.limit && !b.answered.After(c.since)
}

// close shuts a retired backend without calls down. The caller holds Runtime.mu.
func (r *Runtime) close(b *backend) {
	r.work.Go(func() {
		b.shutdown()
		if b.stuck {
			r.mu.Lock()
			defer r.mu.Unlock()
			b.generation.stuck--
			r.tidy(b.generation)
		}
	})
}

// remote returns the rclone form of a connection.
func (r *Runtime) remote(id string) (string, error) {
	if id == wire.LocalID {
		if r.drives != nil {
			return "", wire.Errorf(wire.CodeInternal, "nobody has said on which drive of this computer that is") // see OnDrive
		}
		return "/", nil
	}
	if root, ok := r.rootOfDrive(id); ok {
		return root, nil
	}
	if r.isSpool(id) {
		return r.spool, nil
	}
	c, err := r.store.Connection(id)
	if err != nil {
		return "", err
	}
	if lens.IsLens(c) || c.Type == policy.Vault { // rclone would find neither the root below it nor the names of the engine there
		return "", wire.Errorf(wire.CodeInternal, "nobody has asked where the files of %q are, which is built on another connection", c.Label)
	}
	if policy.IsReadOnly(c.Type) && len(c.BuildsOn) > 0 {
		if _, _, err := r.lenses.Written(c); err != nil {
			return "", err
		}
	}
	root, err := rootOf(c)
	return c.ID + ":" + root, err
}

// rootOf returns the root of a connection as it is at the server.
func rootOf(c store.Connection) (string, error) {
	root := c.Root
	if drive := filepath.VolumeName(root); c.Type == "local" && drive != "" && drive == root {
		root += string(filepath.Separator) // D: alone would be the folder in which that drive was left
	}
	if c.Type != "local" || filepath.IsAbs(root) {
		return root, nil
	}
	// rclone would start in the folder the engine happens to run in. Start in the
	// home folder instead, as SFTP does.
	home, err := os.UserHomeDir()
	if err != nil {
		return "", wire.Errorf(wire.CodeInternal, "cannot find the home folder: %w", err)
	}
	return filepath.Join(home, root), nil
}

// rootBelow returns the root of a connection as rclone writes it in a path. Nobody turns it later for a connection that rclone opens below
// another one, see guard.
func rootBelow(c store.Connection) (string, error) {
	switch {
	case c.ID == wire.LocalID:
		return "/", nil
	case c.Type == "local":
		root, err := rootOf(c)
		root = ourNames.Usual(root)
		own, below, _ := encodingsOf(c.Type, c.Options["encoding"])
		if own != localEncoding { // rclone turns it then where the engine opens the connection, see setNames
			root = folderOf(root, own)
		}
		drive := filepath.VolumeName(root) // its colon is no part of a name, as in PathFromDisk
		return filepath.ToSlash(drive) + turnNames(PathFromDisk(filepath.ToSlash(root[len(drive):])), localEncoding, below), err
	}
	return readPath(c, rootPath(c.Root)), nil
}

// IsLocal reports whether a connection leads to a disk of this computer. It opens nothing.
func (r *Runtime) IsLocal(id string) bool {
	if _, isDrive := r.rootOfDrive(id); isDrive || id == wire.LocalID || r.isSpool(id) {
		return true
	}
	c, err := r.store.Connection(id)
	return err == nil && c.Type == "local"
}

// open runs one opening and stores its result in the table.
func (r *Runtime) open(g *generation, o *opening) {
	f, err := r.newFs(o)

	r.mu.Lock()
	kept := false
	switch {
	case o.forgotten:
		g.abandoned = slices.DeleteFunc(g.abandoned, func(other *opening) bool { return other == o })
	case errors.Is(err, errEdited): // and Invalidate is about to come. Those who wait look again, and open the connection as it is now.
	case err != nil:
		o.err = err
	default:
		b := &backend{opening: o, generation: g, fs: f, door: newBackend(o, f), opened: time.Now(), calls: make(map[*call]bool)}
		b.unused = time.AfterFunc(r.limits.unused, func() { r.retireUnused(g, b) })
		g.current = b
		kept = true
	}
	if !o.forgotten {
		g.opening = nil
		close(o.done)
	}
	r.tidy(g)
	r.mu.Unlock()

	if kept {
		o.shutdownLeftovers(f)
	} else {
		o.shutdown()
	}
}

// newFs opens the backend. Its context has no end, because many backends keep it for
// later token refreshes.
func (r *Runtime) newFs(o *opening) (fs.Fs, error) {
	// Not earlier: from now on, Invalidate finds o and discards it.
	remote, err := r.remote(o.id)
	if err == nil {
		err = r.tryBelow(o.id)
	}
	if err != nil {
		return nil, err
	}
	// rclone hands this config object on to every nested opening. The guard uses it to
	// find o.
	ctx, ci := fs.AddConfig(context.Background())
	r.openings.Store(ci, o)
	defer r.openings.Delete(ci)

	var f fs.Fs
	err = runJob(ctx, "", func(ctx context.Context) (err error) {
		f, err = fs.NewFs(ctx, remote)
		return err
	})
	switch refused := o.refusal(); {
	case refused != nil:
		// Also when a wrapper got along without the refused part or hid the reason.
		return nil, r.Clean(notAbout(refused, o.id)) // a server on the way can have said something
	case errors.Is(err, fs.ErrorIsFile):
		return nil, wire.Errorf(wire.CodeNotAFolder, "the root of the connection is a file")
	case err != nil:
		return nil, r.explain(context.WithValue(ctx, startedKey{}, o.started), err, o)
	}
	o.keepWhatLinksLeadTo(f)
	return f, nil
}

// forget gives up on the opening. Its goroutine goes on and cleans up after itself.
// The caller holds Runtime.mu.
func (g *generation) forget() {
	g.opening.forgotten = true
	close(g.opening.done)
	g.abandoned = append(g.abandoned, g.opening)
	g.opening = nil
}

// retire ends the use of what a generation holds. It closes in the background after its
// last call. The caller holds Runtime.mu.
func (r *Runtime) retire(g *generation) {
	if g.opening != nil {
		g.forget()
	}
	if b := g.current; b != nil {
		g.current = nil
		b.retired = true
		b.unused.Stop()
		if len(b.calls) == 0 {
			r.close(b)
		}
	}
}

// tidy removes a generation from the table when it holds nothing any more. The caller
// holds Runtime.mu.
func (r *Runtime) tidy(g *generation) {
	if g.current == nil && g.opening == nil && len(g.abandoned) == 0 && g.stuck == 0 && r.generations[g.last.id] == g {
		delete(r.generations, g.last.id)
	}
}

// retireIf retires every generation of which an opening matches, whatever state it is in.
func (r *Runtime) retireIf(match func(*opening) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	for id, g := range r.generations {
		if match(g.last) || slices.ContainsFunc(g.abandoned, match) {
			delete(r.generations, id)
			r.retire(g)
		}
	}
}

func (r *Runtime) retireUnused(g *generation, b *backend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && g.current == b && len(b.calls) == 0 {
		r.retire(g)
		r.tidy(g)
	}
}

// saw records the name of a backend that is being opened, and reports whether it is the first
// one: the connection itself, and not one that it is built on. rclone adds a suffix in braces to
// the name of a remote with changed options. ok is false if the opening has as many backends as it may.
func (o *opening) saw(name, provider string) (first, ok bool) {
	name, _, _ = strings.Cut(name, "{")
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.connections) >= maxNested {
		return false, false
	}
	o.connections, o.providers = append(o.connections, name), append(o.providers, provider)
	return len(o.connections) == 1, true
}

func (o *opening) refersTo(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Contains(o.connections, id)
}

// anyProvider reports whether a provider behind one of the openings matches.
func anyProvider(openings []*opening, match func(provider string) bool) bool {
	return slices.ContainsFunc(openings, func(o *opening) bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return slices.ContainsFunc(o.providers, match)
	})
}

func (o *opening) addAccess(a *access) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.accesses = append(o.accesses, a)
}

// isBehind reports whether one of the connections has another sign-in by now than its backend knows.
func (o *opening) isBehind() bool {
	o.mu.Lock()
	accesses := slices.Clone(o.accesses)
	o.mu.Unlock()
	return slices.ContainsFunc(accesses, (*access).isBehind)
}

func (o *opening) readKeys() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.hasReadKeys = true
}

func (o *opening) readsKeys() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hasReadKeys
}

func (o *opening) showCertificate() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.showsCertificate = true
}

func (o *opening) hasCertificate() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.showsCertificate
}

// hasToken reports whether one of the connections signs in with a token.
func (o *opening) hasToken() bool {
	o.mu.Lock()
	accesses := slices.Clone(o.accesses)
	o.mu.Unlock()
	return slices.ContainsFunc(accesses, (*access).hasToken)
}

func (o *opening) addServer(s sshServer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !slices.ContainsFunc(o.servers, func(other sshServer) bool { return other.address == s.address }) {
		o.servers = append(o.servers, s)
	}
}

func (o *opening) sshServers() []sshServer {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.servers)
}

func (o *opening) addTLSServers(servers []tlsServer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tls = append(o.tls, servers...)
}

func (o *opening) addDownloads(address string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if at, _ := httpsAddress(address); at != "" { // a union can have several, and one is enough for a better text
		o.downloads = at
	}
}

func (o *opening) downloadsFrom() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.downloads
}

func (o *opening) tlsServers() []tlsServer {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.tls)
}

func (o *opening) connectsTo(address string) bool {
	return slices.ContainsFunc(o.sshServers(), func(s sshServer) bool { return s.address == address })
}

// addGap records a reason why a listing can miss entries without an error.
func (o *opening) addGap(reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !slices.Contains(o.gaps, reason) {
		o.gaps = append(o.gaps, reason)
	}
}

type openingKey struct{}

// mark returns the context for work on the backend of o alone. It is how gaps finds o.
func (o *opening) mark(ctx context.Context) context.Context {
	return context.WithValue(ctx, openingKey{}, o)
}

// marked returns the opening that ctx is marked with, or nothing.
func marked(ctx context.Context) []*opening {
	if o, ok := ctx.Value(openingKey{}).(*opening); ok {
		return []*opening{o}
	}
	return nil
}

// gaps returns the reasons for the connection that ctx is marked with.
func gaps(ctx context.Context) (reasons []string) {
	for _, o := range marked(ctx) {
		o.mu.Lock()
		defer o.mu.Unlock()
		reasons = slices.Clone(o.gaps)
	}
	return reasons
}

// refuse records the first reason why the guard refused a part of the connection.
func (o *opening) refuse(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refused == nil {
		o.refused = err
	}
}

func (o *opening) refusal() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.refused
}

// hashers is locked while a hasher is shut down: rclone looks into a table of all of them without a lock of its own.
var hashers sync.Mutex

// shutdownHasher shuts the base down first, because that can take as long as its server.
func shutdownHasher(f *hasher.Fs, shutdown func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) (err error) {
		if do := f.UnWrap().Features().Shutdown; do != nil {
			err = do(ctx)
		}
		hashers.Lock()
		defer hashers.Unlock()
		return errors.Join(err, shutdown(ctx))
	}
}

// add records an open backend. Wrappers shut their base down themselves, so each
// Shutdown is made to work only once.
func (o *opening) add(f fs.Fs) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if slices.Contains(o.opened, f) { // an alias gives back the backend that it leads to
		return
	}
	if features := f.Features(); features.Shutdown != nil {
		shutdown := features.Shutdown
		if h, ok := f.(*hasher.Fs); ok {
			shutdown = shutdownHasher(h, shutdown)
		}
		var once sync.Once
		features.Shutdown = func(ctx context.Context) (err error) {
			once.Do(func() { err = shutdown(ctx) })
			return err
		}
	}
	o.opened = append(o.opened, f)
}

// any reports whether one of the open backends matches.
func (o *opening) any(match func(f fs.Fs) bool) bool {
	o.mu.Lock()
	opened := slices.Clone(o.opened)
	o.mu.Unlock()
	return slices.ContainsFunc(opened, match)
}

func (o *opening) isFTP() bool {
	return o.any(func(f fs.Fs) bool { _, ok := f.(*ftp.Fs); return ok })
}

// shutdown closes every backend of the opening. It can take as long as the slowest
// server.
func (o *opening) shutdown() {
	o.mu.Lock()
	opened := slices.Clone(o.opened)
	o.mu.Unlock()
	slices.Reverse(opened)
	shutdown(opened)
	o.releaseWays() // not earlier, because the backends say good-bye to their servers
}

// shutdownLeftovers closes the backends that wrappers opened only to see whether a path
// is a file. Otherwise each would keep a connection to the server.
func (o *opening) shutdownLeftovers(top fs.Fs) {
	var inUse []fs.Fs
	for f := top; ; f = f.Features().UnWrap() {
		inUse = append(inUse, f)
		if f.Features().UnWrap == nil {
			if f.Features().Overlay {
				return // union and combine do not say which backends they use
			}
			break
		}
	}
	o.mu.Lock()
	leftovers := slices.DeleteFunc(slices.Clone(o.opened), func(f fs.Fs) bool { return slices.Contains(inUse, f) })
	o.mu.Unlock()
	shutdown(leftovers)
}

func shutdown(backends []fs.Fs) {
	for _, f := range backends {
		if do := f.Features().Shutdown; do != nil {
			if err := runJob(context.Background(), "", do); err != nil {
				fs.Debugf(f, "Shutdown failed: %v", err)
			}
		}
	}
}
