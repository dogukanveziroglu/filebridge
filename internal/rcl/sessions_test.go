package rcl

import (
	"context"
	"encoding/base64"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// sessions is a service that gives out sessions for a password.
type sessions struct {
	mu        sync.Mutex
	current   string // the one that works
	next      string // the one that a sign-in gives
	signIns   int
	twoFactor bool // a password alone is not enough
	refuses   bool // no session is good enough for the files
	noLogin   bool // the password is right, and nobody gets a session
}

func (s *sessions) signIn() (session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signIns++
	s.current = s.next
	return s.current
}

// end ends the current session, and says which one comes after it. It returns the number of sign-ins so far.
func (s *sessions) end(next string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current, s.next = "", next
	return s.signIns
}

func (s *sessions) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signIns
}

func (s *sessions) knows(shown string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current != "" && strings.Contains(shown, s.current)
}

func (s *sessions) set(change func(s *sessions)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

func (s *sessions) is(what func(s *sessions) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return what(s)
}

func answerJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// iCloud is a fake that says 421 to an old session, as Apple does.
func (s *sessions) iCloud(w http.ResponseWriter, r *http.Request) {
	number := base64.StdEncoding.EncodeToString([]byte("12345678"))
	const servers = `{"dsInfo":{"hsaVersion":2},"webservices":{"drivews":{"url":"https://p1-drivews.icloud.com","status":"active"},"docws":{"url":"https://p1-docws.icloud.com","status":"active"}}}`
	knows := s.knows(r.Header.Get("Cookie"))
	switch path := r.URL.Path; {
	case strings.HasSuffix(path, "/signin/init"):
		answerJSON(w, http.StatusOK, `{"iteration":1000,"salt":"`+number+`","protocol":"s2k","b":"`+number+`","c":"c"}`)
	case strings.HasSuffix(path, "/signin/complete"):
		status := http.StatusOK
		if s.is(func(s *sessions) bool { return s.twoFactor }) {
			status = http.StatusConflict
		}
		answerJSON(w, status, `{}`)
	case strings.HasSuffix(path, "/accountLogin") && s.is(func(s *sessions) bool { return s.noLogin }):
		s.signIn()
		answerJSON(w, http.StatusMisdirectedRequest, `{}`)
	case strings.HasSuffix(path, "/accountLogin"):
		http.SetCookie(w, &http.Cookie{Name: "session", Value: s.signIn()})
		answerJSON(w, http.StatusOK, servers)
	case strings.HasPrefix(r.Host, "idmsa."):
		answerJSON(w, http.StatusOK, `{}`)
	case strings.HasSuffix(path, "/validate") && knows:
		answerJSON(w, http.StatusOK, servers)
	case strings.HasPrefix(r.Host, "p1-drivews.") && knows && !s.is(func(s *sessions) bool { return s.refuses }):
		answerJSON(w, http.StatusOK, `[{"drivewsid":"FOLDER::com.apple.CloudDocs::root","type":"FOLDER","items":[]}]`)
	default:
		answerJSON(w, http.StatusMisdirectedRequest, `{"error":"Missing X-APPLE-WEBAUTH-TOKEN cookie"}`)
	}
}

func (s *sessions) openDrive(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/session/login.json"):
		answerJSON(w, http.StatusOK, `{"SessionID":"`+s.signIn()+`"}`)
	case s.knows(r.URL.Path):
		answerJSON(w, http.StatusOK, `{"Folders":[],"Files":[]}`)
	default:
		answerJSON(w, http.StatusUnauthorized, `{"error":{"code":401,"message":"Session does not exist"}}`)
	}
}

func (s *sessions) seafile(w http.ResponseWriter, r *http.Request) {
	knows := s.knows(r.Header.Get("Authorization"))
	switch path := r.URL.Path; {
	case strings.HasSuffix(path, "/api2/server-info/"):
		answerJSON(w, http.StatusOK, `{"version":"11.0.1","features":[]}`)
	case strings.HasSuffix(path, "/api2/auth-token/"):
		answerJSON(w, http.StatusOK, `{"token":"`+s.signIn()+`"}`)
	case !knows:
		answerJSON(w, http.StatusUnauthorized, `{"detail":"Invalid token"}`)
	case strings.HasSuffix(path, "/api2/account/info/"):
		answerJSON(w, http.StatusOK, `{"usage":1,"total":2,"email":"me"}`)
	case strings.HasSuffix(path, "/dir/") && strings.Contains(r.URL.Query().Get("p"), "secret"):
		answerJSON(w, http.StatusForbidden, `{"error_msg":"You do not have permission."}`)
	case strings.HasSuffix(path, "/dir/"):
		answerJSON(w, http.StatusOK, `{"dirent_list":[{"type":"dir","name":"secret","id":"1","mtime":1,"permission":"rw"}]}`)
	default:
		answerJSON(w, http.StatusOK, `[{"id":"r1","name":"mine","encrypted":false,"type":"repo","permission":"rw","owner":"me","size":1}]`)
	}
}

func sessionServices(s *sessions) map[string]struct {
	serve   http.HandlerFunc
	options map[string]string
} {
	pass := obscure.MustObscure("right")
	return map[string]struct {
		serve   http.HandlerFunc
		options map[string]string
	}{
		"iclouddrive": {s.iCloud, map[string]string{"apple_id": "me", "password": pass, "trust_token": "trusted", "cookies": "session=first;"}},
		"opendrive":   {s.openDrive, map[string]string{"username": "me", "password": pass}},
		"seafile":     {s.seafile, map[string]string{"url": "https://sea.example", "user": "me", "pass": pass, "library": "mine"}},
	}
}

// These services give out a session when rclone opens the connection, and it never asks for another one. What is saved is enough for a new
// one, so nobody hears of it, and no file fails.
func TestSessionThatHasEnded(t *testing.T) {
	for typ := range sessionServices(&sessions{}) {
		t.Run(typ, func(t *testing.T) {
			r, s := testRuntime(t, nil)
			service := &sessions{current: "first", next: "first"}
			one := sessionServices(service)[typ]
			serveAll(t, one.serve)
			id := s.add("c_1", typ, one.options)
			list := func() error { _, err := r.List(t.Context(), id, ""); return err }
			if err := list(); err != nil {
				t.Fatal(err)
			}

			before := service.end("second")
			var all sync.WaitGroup
			for range 4 { // files of one transfer
				all.Go(func() {
					err := r.use(t.Context(), id, func(ctx context.Context, f fs.Fs) error {
						_, err := f.List(ctx, "")
						return err
					})
					if err != nil {
						t.Errorf("the session has ended: %v", err)
					}
				})
			}
			all.Wait()
			if n := service.count() - before; n != 1 {
				t.Errorf("%d new sessions, want 1", n)
			}
			// What changes something is not sent again by itself, but the code tells the queue that it can be.
			c, err := r.acquire(t.Context(), id, time.Now(), r.limits.call)
			if err != nil {
				t.Fatal(err)
			}
			r.ends.forget(id) // the last one was long ago
			before = service.end("third")
			err = r.run(t.Context(), []*call{c}, func(ctx context.Context) error {
				_, err := c.fs.List(ctx, "")
				return err
			})
			if e := wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(e.Message, "try again") {
				t.Errorf("the message is %q", e.Message)
			}
			if err := list(); err != nil {
				t.Errorf("after that: %v", err)
			}
			if n := service.count() - before; n != 1 {
				t.Errorf("%d new sessions, want 1", n)
			}
			// It holds after a new opening too, and so after a restart.
			before = service.end("fourth")
			r.Invalidate(id)
			if err := list(); err != nil || service.count() != before+1 {
				t.Errorf("a new opening with the old session: %v, %d new sessions", err, service.count()-before)
			}
		})
	}
}

// If the service does not take a new session either, the reason is another one. More tries could lock the account.
func TestSessionThatNeverWorks(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.session = time.Hour })
	service := &sessions{current: "first", next: "second"}
	one := sessionServices(service)["iclouddrive"]
	serveAll(t, one.serve)
	id := s.add("c_1", "iclouddrive", one.options)
	list := func() error { _, err := r.List(t.Context(), id, ""); return err }
	if err := list(); err != nil {
		t.Fatal(err)
	}
	before := service.end("second")
	service.set(func(s *sessions) { s.refuses = true })
	for range 3 {
		if e := wantCode(t, list(), wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "sign in again") {
			t.Errorf("the message is %q", e.Message)
		}
	}
	if n := service.count() - before; n != 1 {
		t.Errorf("%d new sessions, want 1", n)
	}
	service.set(func(s *sessions) { s.refuses = false })
	if err := list(); err != nil {
		t.Errorf("when the service works again: %v", err)
	}

	service.end("third")
	service.set(func(s *sessions) { s.noLogin = true })
	r.Invalidate(id)
	for range 2 { // each is one look of the user, or one step of the queue
		before = service.count()
		wantCode(t, list(), wire.CodeRemoteAuthFailed)
		if n := service.count() - before; n != 1 {
			t.Errorf("%d sign-ins at once", n)
		}
	}
}

// Without a new code of the second factor there is no new session, and only the user has it.
func TestSessionThatNeedsTheUser(t *testing.T) {
	r, s := testRuntime(t, nil)
	icloud := &sessions{current: "first", next: "second"}
	one := sessionServices(icloud)["iclouddrive"]
	serveAll(t, one.serve)
	id := s.add("c_1", "iclouddrive", one.options)
	if _, err := r.List(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	icloud.end("second")
	icloud.set(func(s *sessions) { s.twoFactor = true })
	_, err := r.List(t.Context(), id, "")
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "sign in again, which Apple asks for every 30 days") {
		t.Errorf("iCloud: %s", e.Message)
	}

	seafile := &sessions{current: "first", next: "second"}
	one = sessionServices(seafile)["seafile"]
	serveAll(t, one.serve)
	delete(one.options, "pass")
	maps.Copy(one.options, map[string]string{"2fa": "true", "auth_token": "first"})
	id = s.add("c_2", "seafile", one.options)
	if _, err := r.List(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	seafile.end("second")
	_, err = r.List(t.Context(), id, "")
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "sign in again") {
		t.Errorf("Seafile: %s", e.Message)
	}
}

// A folder that nobody may see is no reason for a new session.
func TestForbiddenFolderKeepsTheSession(t *testing.T) {
	r, s := testRuntime(t, nil)
	service := &sessions{next: "first"}
	one := sessionServices(service)["seafile"]
	serveAll(t, one.serve)
	id := s.add("c_1", "seafile", one.options)
	if _, err := r.List(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	before := service.count()
	for range 2 {
		_, err := r.List(t.Context(), id, "secret")
		wantCode(t, err, wire.CodeRemoteDenied)
	}
	if n := service.count() - before; n != 0 {
		t.Errorf("%d new sessions", n)
	}
}
