//go:build unix

package acceptance

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about links with which others can open a file in S3, see docs/design/services.md. The signature of each one becomes a
// secret of the test: engine.finish looks for it in the log of an engine with --debug, in its database, and in every answer after that.

// signatureOf returns what nobody can guess of an address.
func signatureOf(t *testing.T, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil || len(u.Query().Get("X-Amz-Signature")) < 32 {
		t.Fatalf("%q is no link: %v", address, err)
	}
	return u.Query().Get("X-Amz-Signature")
}

func (e *engine) share(connection, path string, works time.Duration) (wire.SharedLink, error) {
	var made wire.SharedLink
	n := wire.NewLink{Path: path, Kind: wire.File, Opens: wire.OpensAnyone, Ends: new(time.Now().Add(works))}
	err := e.do(http.MethodPost, "/v1/connections/"+connection+"/links", n, &made)
	return made, err
}

func (e *engine) links(query string) (all []wire.MadeLink) {
	e.t.Helper()
	if err := e.do(http.MethodGet, "/v1/links"+query, nil, &all); err != nil {
		e.t.Fatal(err)
	}
	return all
}

// openLink opens an address like a browser that knows nothing else.
func openLink(t *testing.T, address string) (status int, content string) {
	t.Helper()
	answer, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer.StatusCode, string(body)
}

// The server of rclone checks each signature. Everybody can open the file without a key, but no other one, and not after the end.
func TestLinkOpensOneFileUntilItsEnd(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.secrets = append(e.secrets, s3Secret)
	buckets := t.TempDir()
	put(t, filepath.Join(buckets, "bucket"), map[string]string{"docs/Ağrı Dağı+1.txt": "a mountain", "docs/secret.txt": "nobody", "empty": ""})
	id := e.add("s3", "bucket", startRclone(t, buckets))

	out, errOut, code := e.run("", "share", id+":docs/Ağrı Dağı+1.txt", "--for", "2h", "--yes")
	address := strings.TrimSuffix(out, "\n")
	if code != 0 || strings.Contains(address, "\n") {
		t.Fatalf("share ended with code %d: %q, %s", code, out, errOut)
	}
	wantTexts(t, "share", errOut, "Everybody who has this link can open the file, without signing in, until ", "Nobody can take this link back before that.", "Warning: This link only works on this computer.")
	if strings.Contains(errOut, "X-Amz-Signature") {
		t.Errorf("the address is in the text for people too: %s", errOut)
	}
	e.secrets = append(e.secrets, signatureOf(t, address))
	if status, content := openLink(t, address); status != http.StatusOK || content != "a mountain" {
		t.Errorf("the link gives %d %q", status, content)
	}
	other, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	other.Path = "/bucket/docs/secret.txt"
	other.RawPath = ""
	if status, content := openLink(t, other.String()); status/100 != 4 || strings.Contains(content, "nobody") {
		t.Errorf("another file with the same signature gives %d %q", status, content)
	}
	if status, content := openLink(t, strings.SplitN(address, "?", 2)[0]); status/100 != 4 {
		t.Errorf("without a signature, the file gives %d %q", status, content)
	}

	short, err := e.share(id, "docs/Ağrı Dağı+1.txt", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e.secrets = append(e.secrets, signatureOf(t, short.Address))
	status, content := openLink(t, short.Address)
	listed := len(e.links("?connection=" + id))
	if time.Now().Before(*short.Ends) && (status != http.StatusOK || listed != 2) {
		t.Errorf("before its end, a short link gives %d %q, and the list has %d links", status, content, listed)
	}
	time.Sleep(time.Until(short.Ends.Add(1500 * time.Millisecond))) // the server counts in whole seconds
	if status, content := openLink(t, short.Address); status/100 != 4 || strings.Contains(content, "a mountain") {
		t.Errorf("after its end, a link gives %d %q", status, content)
	}
	out, _, code = e.run("", "links", id)
	if code != 0 || strings.Count(out, "\n") != 2 || !strings.Contains(out, id+":docs/Ağrı Dağı+1.txt  ") {
		t.Errorf("links ended with code %d:\n%s", code, out)
	}
	if made, err := e.share(id, "empty", time.Hour); err != nil {
		t.Errorf("an empty file: %v", err)
	} else {
		e.secrets = append(e.secrets, signatureOf(t, made.Address))
	}
	for path, want := range map[string]wire.Code{"docs/none.txt": wire.CodePathNotFound, "docs": wire.CodePathNotFound, "": wire.CodeNotSupported} {
		if made, err := e.share(id, path, time.Hour); wire.CodeOf(err) != want {
			t.Errorf("%q: got %+v, %v, want %s", path, made, err, want)
		}
	}
	if _, errOut, code := e.run("", "share", id+":docs", "--yes"); code != 1 || !strings.Contains(errOut, "S3 has no links to folders") {
		t.Errorf("a folder: code %d, %s", code, errOut)
	}
	// The question says that a link is for the name, whatever file has it by then.
	for _, step := range []struct {
		from, name string
		status     int
		content    string
	}{{"docs/Ağrı Dağı+1.txt", "old.txt", http.StatusNotFound, ""}, {"docs/secret.txt", "Ağrı Dağı+1.txt", http.StatusOK, "nobody"}} {
		if _, errOut, code := e.run("", "rename", id+":"+step.from, step.name); code != 0 {
			t.Fatalf("rename ended with code %d: %s", code, errOut)
		}
		if status, content := openLink(t, address); status != step.status || step.content != "" && content != step.content {
			t.Errorf("%s is %s: the link gives %d %q", step.from, step.name, status, content)
		}
	}
	if out, _, code := e.run("", "links", id+":docs"); code != 0 || strings.Count(out, "\n") != 2 {
		t.Errorf("the link for the name is not in the list any more: code %d:\n%s", code, out)
	}
	if out, _, code := e.run("", "connections", "rm", id); code != 0 || !strings.Contains(out, "2 links to files there still work, the last one until ") {
		t.Errorf("rm ended with code %d: %s", code, out)
	}
	if status, _ := openLink(t, address); status != http.StatusOK {
		t.Errorf("without its connection, the link gives %d", status)
	}
}

// signatures collects those of all links that the engine has tried out, and does something at each request.
type signatures struct {
	mu  sync.Mutex
	all []string
}

func (s *signatures) watch(server *s3test.Server, at func(r s3test.Request) s3test.Fault) {
	server.Fail(func(r s3test.Request) s3test.Fault {
		if signature := r.HTTP.URL.Query().Get("X-Amz-Signature"); signature != "" {
			s.mu.Lock()
			s.all = append(s.all, signature)
			s.mu.Unlock()
		}
		return at(r)
	})
}

func (s *signatures) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.all)
}

// If the service does not open the file through the link, nobody gets it, and nobody finds its address anywhere.
func TestLinkThatIsRefused(t *testing.T) {
	t.Parallel()
	e := start(t)
	b := inBucket(e, nil)
	b.put("docs/report.pdf")
	tried := &signatures{}
	for fault, want := range map[s3test.Fault]wire.Code{s3test.Denied: wire.CodeRemoteDenied, s3test.Broken: wire.CodeRemoteUnreachable, s3test.Lost: wire.CodeRemoteUnreachable} {
		tried.watch(b.server, func(r s3test.Request) s3test.Fault {
			if r.Operation == "GetObject" {
				return fault
			}
			return s3test.None
		})
		_, err := e.share(b.connection, "docs/report.pdf", time.Hour)
		if said := wantCode(t, err, want); strings.Contains(said.Message, "X-Amz") {
			t.Errorf("the error has the address: %s", said.Message)
		}
		out, errOut, code := e.run("", "share", b.connection+":docs/report.pdf", "--yes")
		if code != 1 || out != "" {
			t.Errorf("share ended with code %d: %s%s", code, out, errOut)
		}
		e.secrets = append(e.secrets, tried.seen()...)
		e.noSecret("the output", errOut)
	}
	if n := len(tried.seen()); n < 6 {
		t.Errorf("only %d links were tried out, so this test proves nothing", n)
	}
	if all := e.links(""); len(all) != 0 {
		t.Errorf("the list has %+v", all)
	}
}

// The engine is killed at each request while it makes a link, and after the answer. Nobody has got a link that the next engine does not
// know of, and it lists none that nobody has got.
func TestLinkAndTheEndOfTheEngine(t *testing.T) {
	t.Parallel()
	e := start(t)
	b := inBucket(e, nil)
	b.put("a.txt")
	tried := &signatures{}
	made, err := e.share(b.connection, "a.txt", time.Hour) // the first one also asks for the region of the bucket
	if err != nil {
		t.Fatal(err)
	}
	e.secrets = append(e.secrets, signatureOf(t, made.Address))
	for _, at := range []string{"HeadObject", "GetObject"} {
		var killed atomic.Bool
		process, done := e.process.Process, e.done
		tried.watch(b.server, func(r s3test.Request) s3test.Fault {
			if r.Operation == at && killed.CompareAndSwap(false, true) {
				_ = process.Kill()
				<-done
			}
			return s3test.None
		})
		if made, err := e.share(b.connection, "a.txt", time.Hour); err == nil || !killed.Load() {
			t.Errorf("%s: got %+v, %v, killed: %v", at, made, err, killed.Load())
		}
		b.server.Fail(nil)
		e.secrets = append(e.secrets, tried.seen()...)
		e.launch()
		if all := e.links(""); len(all) != 1 || all[0].ID != made.ID {
			t.Errorf("%s: the next engine has %+v", at, all)
		}
	}
	if len(tried.seen()) != 1 {
		t.Errorf("%d links were tried out", len(tried.seen()))
	}
	last, err := e.share(b.connection, "a.txt", 2*time.Hour) // two of the same length and the same second have the same address
	if err != nil {
		t.Fatal(err)
	}
	e.secrets = append(e.secrets, signatureOf(t, last.Address))
	e.stop(syscall.SIGKILL)
	e.launch()
	all := e.links("?connection=" + b.connection + "&path=a.txt")
	if len(all) != 2 || all[0].ID != last.ID || !all[0].Ends.Equal(*last.Ends) {
		t.Errorf("after the answer, the next engine has %+v", all)
	}
	if data, err := os.ReadFile(e.log); err != nil || !strings.Contains(string(data), "POST /v1/connections/{id}/links") {
		t.Errorf("the log does not name the request, so nobody has looked at what it says: %v", err)
	}
}

// Two at once, for one file and for several: each one is in the list, and each address is another one or the same file.
func TestManyLinksAtOnce(t *testing.T) {
	t.Parallel()
	e := start(t)
	b := inBucket(e, nil)
	b.put("a.txt", "ş/b.txt")
	var all sync.WaitGroup
	results := make(chan wire.SharedLink, 40)
	for i := range 40 {
		all.Go(func() {
			path := []string{"a.txt", "ş/b.txt"}[i%2]
			var made wire.SharedLink
			n := wire.NewLink{Path: path, Opens: wire.OpensAnyone, Ends: new(time.Now().Add(time.Duration(i+1) * time.Hour))}
			if err := e.do(http.MethodPost, "/v1/connections/"+b.connection+"/links", n, &made); err != nil {
				t.Error(err)
			}
			results <- made
		})
	}
	all.Wait()
	close(results)
	listed := map[string]wire.MadeLink{}
	for _, l := range e.links("") {
		listed[l.ID] = l
	}
	for made := range results {
		if l, ok := listed[made.ID]; !ok || l.Path != made.Path || !l.Ends.Equal(*made.Ends) {
			t.Errorf("%+v is in the list as %+v", made, l)
		}
		if status, content := openLink(t, made.Address); status != http.StatusOK || content != "this is "+made.Path {
			t.Errorf("%s gives %d %q", made.Path, status, content)
		}
		e.secrets = append(e.secrets, signatureOf(t, made.Address))
	}
	if len(listed) != 40 {
		t.Errorf("the list has %d links, want 40", len(listed))
	}
}
