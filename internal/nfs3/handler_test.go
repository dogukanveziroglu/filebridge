package nfs3_test

import (
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/nfs3/nfs3test"
)

// puppet notes what it was asked, and answers what it was told.
type puppet struct {
	mu  sync.Mutex
	got []any
	told
}

type told struct {
	give []any
	err  error
}

func (p *puppet) note(args ...any) told {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = args
	return p.told
}

func (p *puppet) tell(err error, give ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told = told{give, err}
}

func (p *puppet) asked() []any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.got
}

func gives[T any](t told, i int) (v T) {
	if i < len(t.give) {
		v = t.give[i].(T)
	}
	return v
}

func (p *puppet) Mount(_ context.Context, by *nfs3.Caller, path string) (nfs3.Handle, error) {
	a := p.note("Mount", by, path)
	return gives[nfs3.Handle](a, 0), a.err
}

func (p *puppet) Unmounted(path string) { p.note("Unmounted", path) }

func (p *puppet) GetAttr(_ context.Context, h nfs3.Handle) (*nfs3.Attr, error) {
	a := p.note("GetAttr", h)
	return gives[*nfs3.Attr](a, 0), a.err
}

func (p *puppet) Access(_ context.Context, by *nfs3.Caller, h nfs3.Handle, wants nfs3.Access) (nfs3.Access, *nfs3.Attr, error) {
	a := p.note("Access", by, h, wants)
	return gives[nfs3.Access](a, 0), gives[*nfs3.Attr](a, 1), a.err
}

func (p *puppet) Lookup(_ context.Context, dir nfs3.Handle, name string) (nfs3.Lookup, error) {
	a := p.note("Lookup", dir, name)
	return gives[nfs3.Lookup](a, 0), a.err
}

func (p *puppet) ReadLink(_ context.Context, h nfs3.Handle) (string, *nfs3.Attr, error) {
	a := p.note("ReadLink", h)
	return gives[string](a, 0), gives[*nfs3.Attr](a, 1), a.err
}

func (p *puppet) Read(_ context.Context, h nfs3.Handle, offset uint64, count uint32) (nfs3.Read, error) {
	a := p.note("Read", h, offset, count)
	return gives[nfs3.Read](a, 0), a.err
}

func (p *puppet) ReadDir(_ context.Context, dir nfs3.Handle, cookie uint64, verifier nfs3.Verifier, isPlus bool, most int) (nfs3.List, error) {
	a := p.note("ReadDir", dir, cookie, verifier, isPlus, most)
	return gives[nfs3.List](a, 0), a.err
}

func (p *puppet) FSStat(_ context.Context, h nfs3.Handle) (nfs3.FSStat, error) {
	a := p.note("FSStat", h)
	return gives[nfs3.FSStat](a, 0), a.err
}

func (p *puppet) FSInfo(_ context.Context, h nfs3.Handle) (nfs3.FSInfo, error) {
	a := p.note("FSInfo", h)
	return gives[nfs3.FSInfo](a, 0), a.err
}

func (p *puppet) PathConf(_ context.Context, h nfs3.Handle) (nfs3.PathConf, error) {
	a := p.note("PathConf", h)
	return gives[nfs3.PathConf](a, 0), a.err
}

func (p *puppet) SetAttr(_ context.Context, by *nfs3.Caller, h nfs3.Handle, to nfs3.SetAttr, guard *time.Time) (nfs3.Change, error) {
	a := p.note("SetAttr", by, h, to, guard)
	return gives[nfs3.Change](a, 0), a.err
}

func (p *puppet) Write(_ context.Context, h nfs3.Handle, offset uint64, data []byte, stable nfs3.Stable) (nfs3.Write, error) {
	a := p.note("Write", h, offset, string(data), stable)
	return gives[nfs3.Write](a, 0), a.err
}

func (p *puppet) Commit(_ context.Context, h nfs3.Handle, offset uint64, count uint32) (nfs3.Verifier, nfs3.Change, error) {
	a := p.note("Commit", h, offset, count)
	return gives[nfs3.Verifier](a, 0), gives[nfs3.Change](a, 1), a.err
}

func (p *puppet) Create(_ context.Context, by *nfs3.Caller, dir nfs3.Handle, name string, how nfs3.Create) (nfs3.Made, error) {
	a := p.note("Create", by, dir, name, how)
	return gives[nfs3.Made](a, 0), a.err
}

func (p *puppet) MkDir(_ context.Context, by *nfs3.Caller, dir nfs3.Handle, name string, attr nfs3.SetAttr) (nfs3.Made, error) {
	a := p.note("MkDir", by, dir, name, attr)
	return gives[nfs3.Made](a, 0), a.err
}

func (p *puppet) SymLink(_ context.Context, by *nfs3.Caller, dir nfs3.Handle, name, target string, attr nfs3.SetAttr) (nfs3.Made, error) {
	a := p.note("SymLink", by, dir, name, target, attr)
	return gives[nfs3.Made](a, 0), a.err
}

func (p *puppet) Remove(_ context.Context, dir nfs3.Handle, name string) (nfs3.Change, error) {
	a := p.note("Remove", dir, name)
	return gives[nfs3.Change](a, 0), a.err
}

func (p *puppet) RmDir(_ context.Context, dir nfs3.Handle, name string) (nfs3.Change, error) {
	a := p.note("RmDir", dir, name)
	return gives[nfs3.Change](a, 0), a.err
}

func (p *puppet) Rename(_ context.Context, from nfs3.Handle, name string, to nfs3.Handle, newName string) (nfs3.Change, nfs3.Change, error) {
	a := p.note("Rename", from, name, to, newName)
	return gives[nfs3.Change](a, 0), gives[nfs3.Change](a, 1), a.err
}

func (p *puppet) Link(_ context.Context, h nfs3.Handle, dir nfs3.Handle, name string) (*nfs3.Attr, nfs3.Change, error) {
	a := p.note("Link", h, dir, name)
	return gives[*nfs3.Attr](a, 0), gives[nfs3.Change](a, 1), a.err
}

// faults are the errors in the log of a server. There must be none that a test does not expect.
type faults struct {
	mu   sync.Mutex
	text strings.Builder
}

func (f *faults) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.text.Write(b)
}

// taken returns what was in the log since the last time.
func (f *faults) taken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.text.Reset()
	return f.text.String()
}

type server struct {
	*nfs3.Server
	addr string
	log  *faults
}

func start(t testing.TB, h nfs3.Handler, limits nfs3.Limits) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{addr: l.Addr().String(), log: &faults{}}
	s.Server = nfs3.ServeWith(l, h, slog.New(slog.NewTextHandler(s.log, &slog.HandlerOptions{Level: slog.LevelWarn})), limits)
	t.Cleanup(func() {
		s.Close()
		select {
		case <-s.Ended():
		case <-time.After(10 * time.Second):
			t.Error("a call has not ended")
		}
		if text := s.log.taken(); text != "" {
			t.Errorf("the server has said: %s", text)
		}
	})
	return s
}

func (s *server) client(t testing.TB) *nfs3test.Client { return nfs3test.Dial(t, s.addr) }

// marked puts the mark of a record in front of it.
func marked(record []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, 1<<31|uint32(len(record))), record...)
}
