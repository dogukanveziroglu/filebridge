package rcl

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox"
	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/auth"
	jottacloud "github.com/rclone/rclone/backend/jottacloud/api"
	mailru "github.com/rclone/rclone/backend/mailru/api"
	pikpak "github.com/rclone/rclone/backend/pikpak/api"
	premiumizeme "github.com/rclone/rclone/backend/premiumizeme/api"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/fs/object"
	"google.golang.org/api/googleapi"
)

func init() { testcloud.ReservePort() }

// useCloud leads everything that rclone asks over https to a fake cloud. Call it before testRuntime, so that the cloud ends
// last.
func useCloud(t *testing.T) *testcloud.Cloud {
	t.Helper()
	cloud := testcloud.Start(t)
	ci := fs.GetConfig(context.Background())
	ci.HTTPProxy, ci.CaCert = cloud.Proxy(), []string{cloud.CAFile()}
	fshttp.ResetTransport()
	t.Cleanup(func() {
		ci.HTTPProxy, ci.CaCert = "", nil
		fshttp.ResetTransport()
		fshttp.NewTransport(context.Background()) // the strict one that the start has made for everybody, see start
	})
	return cloud
}

// serveAll lets one handler answer everything that rclone asks over https, whatever the server is called. Call it after
// testRuntime, which lets rclone look at certificates.
func serveAll(t *testing.T, answer http.HandlerFunc) {
	t.Helper()
	services := httptest.NewTLSServer(answer)
	t.Cleanup(services.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		to, err := net.Dial("tcp", services.Listener.Addr().String())
		if err != nil {
			return
		}
		defer to.Close()
		from, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer from.Close()
		_, _ = io.WriteString(from, "HTTP/1.1 200 OK\r\n\r\n")
		go func() {
			defer to.Close()
			_, _ = io.Copy(to, from)
		}()
		_, _ = io.Copy(from, to)
	}))
	t.Cleanup(proxy.Close)
	ci := fs.GetConfig(context.Background())
	old := ci.LowLevelRetries
	ci.HTTPProxy, ci.InsecureSkipVerify, ci.LowLevelRetries = proxy.URL, true, 1
	fshttp.ResetTransport()
	t.Cleanup(func() {
		ci.HTTPProxy, ci.InsecureSkipVerify, ci.LowLevelRetries = "", false, old
		fshttp.ResetTransport()
		fshttp.NewTransport(context.Background())
	})
}

const (
	youngToken = `{"access_token":"a1","token_type":"Bearer","refresh_token":"r1","expiry":"2099-01-01T00:00:00Z"}`
	oldToken   = `{"access_token":"a1","token_type":"Bearer","refresh_token":"r1","expiry":"2001-01-01T00:00:00Z"}`
)

// service is a provider with what its server says.
type service struct {
	typ     string
	options map[string]string // besides the token
	status  int
	body    string
}

// listAt returns the error of a listing at a service.
func (s *service) listAt(t *testing.T, r *Runtime, st *fakeStore, now *atomic.Pointer[service]) error {
	t.Helper()
	now.Store(s)
	options := map[string]string{"token": youngToken}
	maps.Copy(options, s.options)
	path := ""
	if s.typ == "google photos" { // rclone makes up its root
		path = "album"
	}
	id := st.add("c_"+strings.ReplaceAll(s.typ, " ", ""), s.typ, options)
	defer r.Invalidate(id)
	_, err := r.List(t.Context(), id, path)
	return err
}

// The user has withdrawn the access, or the sign-in was one that ends. Some services give out tokens that do not get old, so
// that this is the only way in which they can say it.
func TestRefusedToken(t *testing.T) {
	r, s := testRuntime(t, nil)
	var now atomic.Pointer[service]
	serveAll(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(now.Load().status)
		_, _ = io.WriteString(w, now.Load().body)
	})
	const google = `{"error":{"code":401,"message":"Invalid Credentials","errors":[{"reason":"authError"}]}}`
	drive := map[string]string{"drive_id": "7"}
	for _, one := range []service{
		{"box", nil, 401, ``},
		{"drive", nil, 401, google},
		{"google cloud storage", map[string]string{"project_number": "1"}, 401, google},
		{"google photos", nil, 401, `{"error":{"code":401,"message":"Invalid Credentials","status":"UNAUTHENTICATED"}}`},
		{"onedrive", oneDrive(youngToken), 401, `{"error":{"code":"InvalidAuthenticationToken","message":"x"}}`},
		{"dropbox", nil, 401, `{"error_summary":"invalid_access_token/..","error":{".tag":"invalid_access_token"}}`},
		{"dropbox", nil, 401, `{"error_summary":"expired_access_token/.","error":{".tag":"expired_access_token"}}`},
		{"hidrive", nil, 401, `{"msg":"Unauthorized","code":401}`},
		{"jottacloud", map[string]string{"configVersion": "1"}, 401, `<error><code>401</code><message>Unauthorized</message></error>`},
		{"kdrive", drive, 401, `{"result":"error","error":{"code":"not_authorized","description":"Authorization required"}}`},
		{"kdrive", drive, 401, ``},
		{"premiumizeme", nil, 401, `{"status":"error","message":"Not logged in."}`},
		{"premiumizeme", nil, 401, ``},
		{"putio", nil, 401, `{"status":"ERROR","status_code":401,"error_type":"invalid_grant","error_message":"The access token is invalid"}`},
		{"sharefile", map[string]string{"endpoint": "https://acme.sf-api.com"}, 401, `{"code":"Unauthorized","message":{"lang":"en","value":"x"}}`},
		{"yandex", nil, 401, `{"error":"UnauthorizedError","description":"Unauthorized","message":"x"}`},
	} {
		err := one.listAt(t, r, s, &now)
		if code := wire.CodeOf(err); code != wire.CodeRemoteAuthFailed || !strings.Contains(err.Error(), "sign in again") {
			t.Errorf("%s with the body %q: %s, %v", one.typ, one.body, code, err)
		}
	}

	// In other requests, Dropbox and rclone put words in front of it.
	for _, where := range []string{"%w", "list continue: %w", "upload failed: %w", "move failed: %w"} {
		refused := fmt.Errorf(where, auth.AuthAPIError{APIError: dropbox.APIError{ErrorSummary: "invalid_access_token/.."}})
		wantCode(t, mapError(refused), wire.CodeRemoteAuthFailed)
	}
	wantCode(t, mapError(auth.AuthAPIError{APIError: dropbox.APIError{ErrorSummary: "missing_scope/.."}}), wire.CodeRemoteError)
	wantCode(t, mapError(&pikpak.Error{Reason: "unauthenticated", Code: 16}), wire.CodeRemoteAuthFailed)
}

// While a service has no time, transfers have to wait. With any other code the files would have failed after 40 seconds.
func TestBusyService(t *testing.T) {
	r, s := testRuntime(t, nil)
	var now atomic.Pointer[service]
	serveAll(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(now.Load().status)
		_, _ = io.WriteString(w, now.Load().body)
	})
	google := func(status int, reason string) string {
		return fmt.Sprintf(`{"error":{"code":%d,"message":"x","errors":[{"domain":"usageLimits","reason":%q,"message":"x"}]}}`, status, reason)
	}
	bucket, share := map[string]string{"project_number": "1"}, map[string]string{"endpoint": "https://acme.sf-api.com"}
	pass := obscure.MustObscure("right")
	for _, one := range []service{
		{"box", nil, 429, `{"type":"error","status":429,"code":"rate_limit_exceeded","message":"x"}`},
		{"drive", nil, 403, google(403, "userRateLimitExceeded")},
		{"drive", nil, 403, google(403, "rateLimitExceeded")},
		{"drive", nil, 429, google(429, "rateLimitExceeded")},
		{"google cloud storage", bucket, 503, google(503, "backendError")},
		{"google photos", nil, 429, `{"error":{"code":429,"message":"x","status":"RESOURCE_EXHAUSTED"}}`},
		{"onedrive", oneDrive(youngToken), 429, `{"error":{"code":"activityLimitReached","message":"x"}}`},
		{"onedrive", oneDrive(youngToken), 503, `{"error":{"code":"serviceNotAvailable","message":"x"}}`},
		{"onedrive", oneDrive(youngToken), 503, ``},
		{"dropbox", nil, 429, `{"error_summary":"too_many_requests/..","error":{"reason":{".tag":"too_many_requests"},"retry_after":0}}`},
		{"hidrive", nil, 503, `{"msg":"busy","code":503}`},
		{"jottacloud", map[string]string{"configVersion": "1"}, 503, ``},
		{"kdrive", map[string]string{"drive_id": "7"}, 429, `{"result":"error","error":{"code":"too_many_requests","description":"x"}}`},
		{"kdrive", map[string]string{"drive_id": "7"}, 503, ``},
		{"pcloud", nil, 200, `{"result":4000,"error":"Too many login tries from this IP address."}`},
		{"sharefile", share, 429, ``},
		{"yandex", nil, 429, `{"error":"TooManyRequestsError","description":"x","message":"x"}`},
		{"zoho", map[string]string{"region": "eu", "root_folder_id": "w1"}, 429, ``},
		{"box", nil, 503, ``},
		{"onedrive", oneDrive(youngToken), 429, `{"error":{"code":"TooManyRequests","innerError":{"code":"429"},"message":"Please retry again later."}}`},
		{"onedrive", oneDrive(youngToken), 503, `{"error":{"code":"ServiceUnavailable","message":"x"}}`},
		{"dropbox", nil, 503, ``},
		{"dropbox", nil, 503, `down for maintenance`},
		{"google photos", nil, 503, ``},
		{"hidrive", nil, 429, ``},
		{"huaweidrive", nil, 429, ``},
		{"huaweidrive", nil, 503, `{"error":{"code":503,"description":"x"}}`},
		{"pcloud", nil, 429, ``},
		{"pcloud", nil, 503, ``},
		{"premiumizeme", nil, 429, ``},
		{"premiumizeme", nil, 503, ``},
		{"putio", nil, 503, ``},
		{"sharefile", share, 429, `{"code":"TooManyRequests","message":{"lang":"en","value":"x"}}`},
		{"sharefile", share, 503, `{"code":"ServiceUnavailable","message":{"lang":"en","value":"x"}}`},
		{"yandex", nil, 503, ``},
		{"zoho", map[string]string{"region": "eu", "root_folder_id": "w1"}, 503, ``},
		{"sugarsync", map[string]string{"app_id": "a", "access_key_id": "k", "private_access_key": "p", "refresh_token": "https://api.sugarsync.com/app-authorization/1"}, 503, ``},
		{"seafile", map[string]string{"url": "https://sea.example", "user": "me", "pass": pass}, 503, ``},
		{"iclouddrive", map[string]string{"apple_id": "me", "password": pass, "trust_token": "t"}, 503, ``},
		{"mailru", map[string]string{"user": "me", "pass": pass}, 503, ``},
		{"gofile", map[string]string{"access_token": "k1"}, 429, `{"status":"error-rateLimit","data":{}}`},
		{"gofile", map[string]string{"access_token": "k1"}, 503, ``},
		{"opendrive", map[string]string{"username": "me", "password": pass}, 429, ``},
		{"opendrive", map[string]string{"username": "me", "password": pass}, 503, ``},
		{"ulozto", map[string]string{"app_token": "a", "username": "me", "password": pass}, 503, ``},
		{"b2", map[string]string{"account": "a", "key": "k1"}, 429, `{"status":429,"code":"too_many_requests","message":"x"}`},
		{"b2", map[string]string{"account": "a", "key": "k1"}, 503, ``},
		{"filefabric", map[string]string{"url": "https://fabric.example", "permanent_token": "k1"}, 503, ``},
		{"fichier", map[string]string{"api_key": "k1"}, 503, ``},
		{"linkbox", map[string]string{"token": "k1", "email": "me", "password": pass}, 503, ``},
		{"filelu", map[string]string{"key": "k1"}, 503, ``},
		{"shade", map[string]string{"drive_id": "7", "api_key": "k1"}, 503, ``},
		{"dosya", map[string]string{"api_key": "k1"}, 503, ``},
	} {
		err := one.listAt(t, r, s, &now)
		if _, why, says := strings.Cut(fmt.Sprint(err), "the service has no time at the moment: "); wire.CodeOf(err) != wire.CodeRemoteUnreachable || !says || why == "" {
			t.Errorf("%s with %d %s: %s, %v", one.typ, one.status, one.body, wire.CodeOf(err), err)
		}
	}
	// These are no reason to wait.
	for _, one := range []service{
		{"drive", nil, 403, google(403, "insufficientFilePermissions")},
		{"onedrive", oneDrive(youngToken), 500, `{"error":{"code":"generalException","message":"x"}}`},
		{"kdrive", map[string]string{"drive_id": "7"}, 403, ``},
	} {
		if err := one.listAt(t, r, s, &now); err == nil || wire.CodeOf(err) == wire.CodeRemoteUnreachable {
			t.Errorf("%s with %d %s: %v", one.typ, one.status, one.body, err)
		}
	}

	b := &Backend{opening: &opening{}}
	for _, err := range []error{
		&googleapi.Error{Code: 429},
		&jottacloud.Error{StatusCode: 503},
		&premiumizeme.Response{Status: "429 Too Many Requests (429)"},
		&pikpak.Error{Reason: "x", Code: 503},
		&mailru.ServerErrorResponse{Status: 503},
		errors.New("unexpected status code (429) response while doing GET to https://api.put.io/v2/files/list"),
		errors.New("sign in failed: 503 Service Unavailable: {}"), // iCloud
		errors.New("sign in failed: 429 Too Many Requests: {}"),
		errors.New("repair/complete returned 503 Service Unavailable"),
	} {
		wantCode(t, mapError(fmt.Errorf("copy: %w", err)), wire.CodeRemoteUnreachable)
		if b.WasLost(err) {
			t.Errorf("%v: the connection was lost, although the service has answered", err)
		}
	}
}

// PikPak wants a captcha with each request, which rclone asks for by itself. If that fails, rclone keeps only the text of the reason.
func TestNoCaptcha(t *testing.T) {
	r, s := testRuntime(t, nil)
	options := map[string]string{"user": "me", "pass": obscure.MustObscure("right"), "token": youngToken, "device_id": strings.Repeat("a", 32)}
	for _, one := range []struct {
		status int // 0 cuts the connection
		body   string
		want   wire.Code
	}{
		{0, "", wire.CodeRemoteUnreachable},
		{429, "", wire.CodeRemoteUnreachable},
		{503, `<html>x</html>`, wire.CodeRemoteUnreachable},
		{429, `{"error":"too \"many\"","error_code":429}`, wire.CodeRemoteUnreachable},
		{400, `{"error":"invalid_argument","error_code":3}`, wire.CodeRemoteError},
		{400, `{"error":"429","error_code":3}`, wire.CodeRemoteError},
	} {
		serveAll(t, func(w http.ResponseWriter, r *http.Request) {
			if one.status != 0 {
				answerJSON(w, one.status, one.body)
				return
			}
			c, _, _ := http.NewResponseController(w).Hijack()
			c.Close()
		})
		_, err := r.List(t.Context(), s.add("c_1", "pikpak", options), "")
		r.Invalidate("c_1")
		if wire.CodeOf(err) != one.want || !strings.Contains(err.Error(), "couldn't get captcha token") {
			t.Errorf("%d %s: %s, %v; want %s", one.status, one.body, wire.CodeOf(err), err, one.want)
		}
	}
}

// Dropbox can say in plain text that there are too many requests, and a page of the network is no answer of the service either.
func TestAnswerThatIsNoJSON(t *testing.T) {
	r, s := testRuntime(t, nil)
	var now atomic.Pointer[service]
	serveAll(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, now.Load().status, now.Load().body) })
	for _, one := range []service{
		{"dropbox", nil, 429, `too_many_requests`},
		{"dropbox", nil, 200, `<html>a hotel</html>`},
		{"onedrive", oneDrive(youngToken), 200, `<html>a hotel</html>`},
	} {
		if e := wantCode(t, one.listAt(t, r, s, &now), wire.CodeRemoteUnreachable); !strings.Contains(e.Message, "is not in its form") {
			t.Errorf("%s with %s: %s", one.typ, one.body, e.Message)
		}
	}
	// This is about what is saved, and waiting does not change it.
	_, err := r.List(t.Context(), s.add("c_1", "onedrive", oneDrive("no token")), "")
	wantCode(t, err, wire.CodeRemoteAuthFailed)
	_, err = r.List(t.Context(), s.add("c_1", "drive", map[string]string{"service_account_credentials": "no key"}), "")
	wantCode(t, err, wire.CodeRemoteError)
}

// Whoever has one of these addresses can read or write a file without a sign-in. The error of a lost connection repeats it, and rclone
// also writes some of them to its log.
func TestKeysInAddressesStayOut(t *testing.T) {
	var log lockedBuffer
	r, s := runtimeWithLog(t, &log, nil)
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/session/login.json"):
			answerJSON(w, http.StatusOK, `{"SessionID":"key-of-session"}`)
		case strings.HasSuffix(path, "/content") && r.Host == "graph.microsoft.com":
			http.Redirect(w, r, "https://contoso.sharepoint.com/_layouts/15/download.aspx?UniqueId=1&tempauth=v1.key-of-download", http.StatusFound)
		case strings.HasSuffix(path, "/createUploadSession"):
			answerJSON(w, http.StatusOK, `{"uploadUrl":"https://sn3302.up.1drv.com/up/key-of-upload?guid=1&tempauth=v1.key-of-upload"}`)
		case r.Host == "graph.microsoft.com":
			answerJSON(w, http.StatusOK, `{"id":"1","name":"a.bin","size":1,"file":{},"parentReference":{"driveId":"drive1","id":"root1"},"value":[]}`)
		default:
			c, _, _ := http.NewResponseController(w).Hijack()
			c.Close()
		}
	})
	s.add("c_one", "onedrive", oneDrive(youngToken))
	s.add("c_open", "opendrive", map[string]string{"username": "me", "password": obscure.MustObscure("right")})
	for name, err := range map[string]error{
		"download": r.use(t.Context(), "c_one", func(ctx context.Context, f fs.Fs) error {
			o, err := f.NewObject(ctx, "a.bin")
			if err != nil {
				t.Fatal(err)
			}
			_, err = o.Open(ctx)
			return err
		}),
		"upload": r.use(t.Context(), "c_one", func(ctx context.Context, f fs.Fs) error {
			_, err := f.Put(ctx, strings.NewReader("x"), object.NewStaticObjectInfo("b.bin", time.Now(), 1, true, nil, f))
			return err
		}),
		"OpenDrive": func() error { _, err := r.List(t.Context(), "c_open", ""); return err }(),
	} {
		e := wantCode(t, err, wire.CodeRemoteUnreachable)
		// rclone notices the end when it reads, or when it renews its time limit right after it has written.
		saysWhy := strings.Contains(e.Message, "EOF") || strings.Contains(e.Message, "use of closed network connection")
		if strings.Contains(e.Message, "key-of") || !strings.Contains(e.Message, "https://") || !saysWhy {
			t.Errorf("%s: %s", name, e.Message)
		}
	}
	if text := log.String(); strings.Contains(text, "key-of") || !strings.Contains(text, "OpenDrive session") {
		t.Errorf("the log has a key, or nothing about the session:\n%s", text)
	}
}

// lockedBuffer is a log that several can write to.
type lockedBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// Only a clear refusal may keep transfers until the user signs in again: the sign-in can be good, and nobody would try again.
func TestTokenServerInTrouble(t *testing.T) {
	r, s := testRuntime(t, nil)
	answers := map[string]struct {
		status int
		body   string
		code   wire.Code
	}{
		"withdrawn":        {400, `{"error":"invalid_grant","error_description":"x"}`, wire.CodeRemoteAuthFailed},
		"withdrawn-401":    {401, `{"error":"invalid_grant"}`, wire.CodeRemoteAuthFailed},
		"withdrawn-200":    {200, `{"error":"invalid_code"}`, wire.CodeRemoteAuthFailed}, // as Zoho says it
		"other-code":       {400, `{"error":"AADSTS70000"}`, wire.CodeRemoteAuthFailed},
		"no-code":          {401, `{"message":"no"}`, wire.CodeRemoteAuthFailed},
		"unavailable":      {400, `{"error":"temporarily_unavailable","error_description":"x"}`, wire.CodeRemoteUnreachable},
		"server-error":     {401, `{"error":"server_error"}`, wire.CodeRemoteUnreachable},
		"slow-down":        {400, `{"error":"slow_down"}`, wire.CodeRemoteUnreachable},
		"unavailable-200":  {200, `{"error":"temporarily_unavailable"}`, wire.CodeRemoteUnreachable},
		"page-400":         {400, `<html>a filter</html>`, wire.CodeRemoteUnreachable},
		"page-401":         {401, `<html>a filter</html>`, wire.CodeRemoteUnreachable},
		"page-200":         {200, `<html>a hotel</html>`, wire.CodeRemoteUnreachable},
		"nothing-200":      {200, `{}`, wire.CodeRemoteUnreachable},
		"forbidden":        {403, `<html>rate limited</html>`, wire.CodeRemoteUnreachable},
		"forbidden-reason": {403, `{"error":"access_denied"}`, wire.CodeRemoteUnreachable},
		"not-found":        {404, `<html>not found</html>`, wire.CodeRemoteUnreachable},
		"timeout":          {408, ``, wire.CodeRemoteUnreachable},
		"too-many":         {429, `{"error":"x"}`, wire.CodeRemoteUnreachable},
		"down":             {503, ``, wire.CodeRemoteUnreachable},
	}
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		name, _, _ := strings.Cut(r.Host, ".")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answers[name].status)
		_, _ = io.WriteString(w, answers[name].body)
	})
	// rclone asks up to five times with a second in between, so all of them at the same time.
	var all sync.WaitGroup
	for name, answer := range answers {
		options := oneDrive(oldToken)
		options["token_url"] = "https://" + name + ".example/token"
		id := s.add("c_"+strings.ReplaceAll(name, "-", ""), "onedrive", options)
		all.Go(func() {
			_, err := r.List(t.Context(), id, "")
			if wire.CodeOf(err) != answer.code {
				t.Errorf("%s: %s, %v", name, wire.CodeOf(err), err)
			} else if text := err.Error(); strings.Contains(text, "rclone") || strings.Contains(text, "sign in again") != (answer.code == wire.CodeRemoteAuthFailed) {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	all.Wait()
}

// The same rule holds when the browser has just come back with a code.
func TestTokenServerInTroubleAfterTheBrowser(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := useCloud(t)
	r, _ := testRuntime(t, nil)
	const trouble, refused = wire.CodeRemoteUnreachable, wire.CodeRemoteAuthFailed
	for _, one := range []struct {
		status int
		body   string
		code   wire.Code
		text   string
	}{
		{400, `{"error":"temporarily_unavailable","error_description":"x"}`, trouble, "(temporarily_unavailable)"},
		{401, `{"error":"server_error"}`, trouble, "(server_error)"},
		{400, `{"error":"slow_down"}`, trouble, "(slow_down)"},
		{200, `{"error":"temporarily_unavailable"}`, trouble, "(temporarily_unavailable)"},
		{400, `{"error":"x","error_description":"You have made too many requests continuously."}`, trouble, "(x)"},
		{200, `{"result":4000,"error":"Too many login tries from this IP address."}`, trouble, "Too many login tries"}, // as pCloud says it
		{403, `{"error":"access_denied"}`, trouble, "(access_denied)"},
		{400, `<html>a filter</html>`, trouble, "(400 Bad Request)"},
		{401, `<html>a filter</html>`, trouble, "(401 Unauthorized)"},
		{403, `<html>rate limited</html>`, trouble, "(403 Forbidden)"},
		{404, ``, trouble, "(404 Not Found)"},
		{407, `<html>a proxy</html>`, trouble, "(407 Proxy Authentication Required)"},
		{408, ``, trouble, "(408 Request Timeout)"},
		{503, ``, trouble, "(503 Service Unavailable)"},
		{200, `<html>a hotel</html>`, trouble, "a page of the network can be in the way"},
		{400, `{"error":"invalid_grant"}`, refused, "was too old or was used already; try again (invalid_grant)"},
		{401, `{"error":"invalid_client","error_description":"y"}`, refused, "the service does not accept the client id; use one of your own, and check its secret: y (invalid_client)"},
		{400, `{"sub_error":20152,"error_description":"the code has expired","error":1101}`, refused, "the service does not accept the sign-in (1101)"},
		{401, `{"message":"no"}`, refused, "the service does not accept the sign-in"},
		{400, `{}`, trouble, "(400 Bad Request)"},
		{401, `null`, trouble, "(401 Unauthorized)"},
		{401, `"no"`, trouble, "(401 Unauthorized)"},
	} {
		cloud.Handle("api.dropboxapi.com", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(one.status)
			_, _ = io.WriteString(w, one.body)
		})
		s := begin(t, r, cloud, store.Connection{Type: "dropbox"}, false)
		s.signIn()
		if wire.CodeOf(s.err) != one.code || !strings.Contains(s.err.Error(), one.text) {
			t.Errorf("%d %s: %v, want %s with %q", one.status, one.body, s.err, one.code, one.text)
		}
		e, _ := errors.AsType[*wire.Error](s.err)
		if asks := e != nil && e.Details != nil && e.Details.Field == "client_id"; asks != strings.Contains(one.body, "invalid_client") {
			t.Errorf("%d %s asks for another client id: %v", one.status, one.body, asks)
		}
		s.Close()
	}
}

// Two services say it in a way of their own, which rclone does not understand.
func TestReasonsThatRcloneCannotRead(t *testing.T) {
	r, s := testRuntime(t, nil)
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		if strings.Contains(r.Host, "zoho") {
			_, _ = io.WriteString(w, `{"error_description":"You have made too many requests continuously. Please try again after some time.","error":"Access Denied","status":"failure"}`)
			return
		}
		_, _ = io.WriteString(w, `{"sub_error":11205,"error_description":"the refresh token is invalid","error":1203}`)
	})
	_, err := r.List(t.Context(), s.add("c_huawei", "huaweidrive", map[string]string{"token": oldToken}), "")
	if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.HasSuffix(e.Message, "sign in again") {
		t.Errorf("a number as the reason: %s", e.Message)
	}
	_, err = r.List(t.Context(), s.add("c_zoho", "zoho", map[string]string{"region": "eu", "root_folder_id": "w1", "token": oldToken}), "")
	wantCode(t, err, wire.CodeRemoteUnreachable)
	// At all others, a page of the network is more likely.
	_, err = r.List(t.Context(), s.add("c_one", "onedrive", oneDrive(oldToken)), "")
	wantCode(t, err, wire.CodeRemoteUnreachable)
}

// A connection that waits for its first sign-in is not opened. rclone would say something else at each provider, some of it with the
// advice to run "rclone config", and no transfer would wait.
func TestNobodyHasSignedIn(t *testing.T) {
	r, s := testRuntime(t, nil)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	var requests atomic.Int64
	serveAll(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusTeapot)
	})
	list := func(id, typ string, options map[string]string) error {
		path := ""
		if typ == "google photos" {
			path = "album"
		}
		_, err := r.List(t.Context(), s.add(id, typ, options), path)
		return err
	}
	const text = "nobody has signed in to this connection yet"
	providers := 0
	for _, provider := range fs.Registry {
		if in, _ := policy.SignInOf(provider.Name); !in.Browser {
			continue
		}
		providers++
		id := "c_" + strings.ReplaceAll(provider.Name, " ", "")
		if e := wantCode(t, list(id, provider.Name, nil), wire.CodeRemoteAuthFailed); !strings.HasPrefix(e.Message, text) || !strings.HasSuffix(e.Message, "sign in") {
			t.Errorf("%s: %s", provider.Name, e.Message)
		}
		if e := wantCode(t, list(id+"below", "crypt", map[string]string{"remote": id + ":", "password": obscure.MustObscure("x")}), wire.CodeRemoteAuthFailed); !strings.HasPrefix(e.Message, text) {
			t.Errorf("crypt on top of %s: %s", provider.Name, e.Message)
		}
	}
	if providers < 16 || requests.Load() != 0 {
		t.Errorf("%d providers and %d requests", providers, requests.Load())
	}
	// With something in the place of the token they are opened, whatever the service says then.
	for typ, options := range map[string]map[string]string{
		"box":                  {"access_token": "a1"},
		"premiumizeme":         {"api_key": "k1"},
		"onedrive":             {"client_credentials": "true", "client_id": "i1", "client_secret": "s1", "tenant": "t1", "drive_id": "d", "drive_type": "business"},
		"google cloud storage": {"anonymous": "true", "project_number": "1"},
	} {
		if err := list("c_other", typ, options); err == nil || strings.Contains(err.Error(), text) {
			t.Errorf("%s with %v: %v", typ, slices.Collect(maps.Keys(options)), err)
		}
	}
	// This one also finds what "gcloud auth application-default login" has left.
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"type":"authorized_user","client_id":"i1","client_secret":"s1","refresh_token":"r1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentials)
	if err := list("c_gcs", "google cloud storage", map[string]string{"project_number": "1"}); err == nil || strings.Contains(err.Error(), text) {
		t.Errorf("with the credentials of this computer: %v", err)
	}
}

// A connection that has only a password or a key cannot sign in again, so nobody must be told to.
func TestNoSignInToRepeat(t *testing.T) {
	r, s := testRuntime(t, nil)
	serveAll(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"no"}`)
	})
	for typ, options := range map[string]map[string]string{
		"fichier":    {"api_key": "k1"},
		"filefabric": {"url": "https://fabric.example", "permanent_token": "k1"},
		"shade":      {"drive_id": "7", "api_key": "k1"},
	} {
		_, err := r.List(t.Context(), s.add("c_"+typ, typ, options), "")
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "enter its password or key again: ") || strings.Contains(e.Message, "sign in again") {
			t.Errorf("%s: %s", typ, e.Message)
		}
		if _, err := r.SetupAgain(t.Context(), store.Connection{ID: "c_" + typ, Type: typ, Options: options}, nil); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s can sign in again: %v", typ, err)
		}
	}
}

// Each of these says in its own way that a password or a key is wrong. After any other code than this one, transfers would fail
// in place of waiting for the right one.
func TestWrongKeyAtAService(t *testing.T) {
	r, s := testRuntime(t, nil)
	var now atomic.Pointer[service]
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=cookie-4711")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api2/server-info/"): // Seafile tells that everybody
			_, _ = io.WriteString(w, `{"version":"11.0.1","features":[]}`)
		case strings.HasSuffix(r.URL.Path, "/session/login.json") && now.Load().status == 499: // the session ends later
			_, _ = io.WriteString(w, `{"SessionID":"s1"}`)
		default:
			status := now.Load().status
			if status == 499 {
				status = http.StatusUnauthorized
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, now.Load().body)
		}
	})
	pass := obscure.MustObscure("wrong")
	koofr, drive := map[string]string{"user": "me", "password": pass}, map[string]string{"username": "me", "password": pass}
	gofile, seafile := map[string]string{"access_token": "k1"}, map[string]string{"url": "https://sea.example", "user": "me", "pass": pass}
	const wrong = wire.CodeRemoteAuthFailed
	for _, one := range []struct {
		service
		want wire.Code
	}{
		{service{"koofr", koofr, 401, `{"error":{"code":"Unauthorized"}}`}, wrong},
		{service{"koofr", koofr, 403, `{}`}, wire.CodeRemoteDenied},
		{service{"koofr", koofr, 503, `{}`}, wire.CodeRemoteUnreachable},
		{service{"koofr", koofr, 418, `{}`}, wire.CodeRemoteError},
		{service{"opendrive", drive, 401, `{"error":{"code":401,"message":"Invalid username or password"}}`}, wrong},
		{service{"opendrive", drive, 401, ``}, wrong},
		{service{"opendrive", drive, 499, `{"error":{"code":401,"message":"Session does not exist"}}`}, wire.CodeRemoteError},
		{service{"pixeldrain", map[string]string{"api_key": "k1"}, 401, `{"success":false,"value":"authentication_failed","message":"x"}`}, wrong},
		{service{"pixeldrain", map[string]string{"api_key": "k1"}, 401, `{"success":false,"value":"authentication_required","message":"x"}`}, wrong},
		{service{"b2", map[string]string{"account": "a", "key": "k1"}, 401, `{"status":401,"code":"unauthorized","message":"x"}`}, wrong},
		{service{"gofile", gofile, 401, `{"status":"error-wrongToken","data":{}}`}, wrong},
		{service{"gofile", gofile, 401, ``}, wrong},
		{service{"gofile", gofile, 400, `{"status":"error-notPremium","data":{}}`}, wire.CodeRemoteError},
		{service{"seafile", seafile, 400, `{"non_field_errors":["Unable to login with provided credentials."]}`}, wrong},
		{service{"seafile", seafile, 400, `{"non_field_errors":["Two factor auth token is missing."]}`}, wrong},
		{service{"seafile", map[string]string{"url": "https://sea.example", "user": "me", "auth_token": "t1", "library": "mine"}, 401, `{"detail":"Invalid token"}`}, wrong},
	} {
		err := one.listAt(t, r, s, &now)
		if wire.CodeOf(err) != one.want {
			t.Errorf("%s with %d %s: %s, %v", one.typ, one.status, one.body, wire.CodeOf(err), err)
		} else if strings.Contains(err.Error(), "4711") || strings.Contains(err.Error(), "Content-Type") {
			t.Errorf("%s shows the headers of the answer: %v", one.typ, err)
		}
	}
}

// Zoho takes files from 10 MiB on in another way, and rclone makes only text of the errors there.
func TestLargeFileForZoho(t *testing.T) {
	r, s := testRuntime(t, nil)
	var status atomic.Int64
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/upload") {
			w.WriteHeader(int(status.Load()))
			return
		}
		_, _ = io.WriteString(w, `{"data":[],"links":{"cursor":{"has_next":false}}}`)
	})
	const size = 11 << 20
	for answer, want := range map[int64]wire.Code{429: wire.CodeRemoteUnreachable, 503: wire.CodeRemoteUnreachable, 401: wire.CodeRemoteAuthFailed} {
		status.Store(answer)
		id := s.add(fmt.Sprintf("c_%d", answer), "zoho", map[string]string{"region": "eu", "root_folder_id": "w1", "token": youngToken})
		wantCode(t, r.use(t.Context(), id, func(ctx context.Context, f fs.Fs) error {
			_, err := f.Put(ctx, bytes.NewReader(make([]byte, size)), object.NewStaticObjectInfo("a.bin", time.Now(), size, true, nil, f))
			return err
		}), want)
	}
}

// Seafile takes the password, and forbids something else: a guest may not make a library, or nobody may see the folder. rclone has
// the same error for that as for a token that is too old.
func TestForbiddenAtSeafile(t *testing.T) {
	r, s := testRuntime(t, nil)
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/api2/server-info/"):
			_, _ = io.WriteString(w, `{"version":"11.0.1","features":[]}`)
		case strings.HasSuffix(path, "/api2/auth-token/"):
			_, _ = io.WriteString(w, `{"token":"t1"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/api2/repos/"):
			_, _ = io.WriteString(w, `[{"id":"r1","name":"mine","encrypted":false,"type":"repo","permission":"rw","owner":"me","size":1}]`)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error_msg":"You do not have permission."}`)
		}
	})
	options := map[string]string{"url": "https://sea.example", "user": "me", "pass": obscure.MustObscure("right")}
	guest, folder := maps.Clone(options), maps.Clone(options)
	maps.Copy(guest, map[string]string{"library": "new", "create_library": "true"})
	folder["library"] = "mine"
	for _, c := range []store.Connection{{ID: "c_guest", Type: "seafile", Options: guest}, {ID: "c_folder", Type: "seafile", Root: "secret/folder", Options: folder}} {
		if c.Label = c.ID; s.Add(c) != nil {
			t.Fatal("not added")
		}
		_, err := r.List(t.Context(), c.ID, "")
		wantCode(t, err, wire.CodeRemoteDenied)
	}
}

// Not every connection with a token signs in in a browser.
func TestRefusedPassword(t *testing.T) {
	r, s := testRuntime(t, nil)
	var apple atomic.Int64 // the status for a password
	var google atomic.Value
	google.Store(`{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`)
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, body string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
		number := base64.StdEncoding.EncodeToString([]byte("12345678"))
		switch path := r.URL.Path; {
		case r.Host == "oauth2.googleapis.com":
			answer(http.StatusBadRequest, google.Load().(string))
		case strings.HasSuffix(path, "/signin/init"):
			answer(http.StatusOK, `{"iteration":1000,"salt":"`+number+`","protocol":"s2k","b":"`+number+`","c":"c"}`)
		case strings.HasSuffix(path, "/signin/complete"):
			answer(int(apple.Load()), `{}`)
		case strings.HasSuffix(path, "/v1/auth/signin"): // PikPak
			answer(http.StatusBadRequest, `{"error":"invalid_account_or_password","error_code":4022,"error_description":"Invalid username or password"}`)
		case strings.HasSuffix(path, "/captcha/init"):
			answer(http.StatusOK, `{"captcha_token":"c","expires_in":300}`)
		case strings.HasSuffix(path, "/token"):
			answer(http.StatusBadRequest, `{"error":"invalid_grant"}`)
		case strings.HasPrefix(r.Host, "setup.icloud.com"): // the session has ended
			answer(http.StatusMisdirectedRequest, `{}`)
		default:
			answer(http.StatusOK, `{}`)
		}
	})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	account, _ := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "a@example.org", "token_uri": "https://oauth2.googleapis.com/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	})
	pass := obscure.MustObscure("wrong")
	icloud := map[string]string{"apple_id": "me", "password": pass, "trust_token": "old", "cookies": "a=b;"}
	list := func(typ string, options map[string]string) error {
		id := s.add("c_"+typ, typ, options)
		defer r.Invalidate(id)
		_, err := r.List(t.Context(), id, "")
		return err
	}
	for _, one := range []struct {
		name, typ string
		options   map[string]string
		apple     int64
		text      string
	}{
		{"Mail.ru", "mailru", map[string]string{"user": "me", "pass": pass}, 0, "enter its password or key again (invalid_grant)"},
		{"PikPak", "pikpak", map[string]string{"user": "me", "pass": pass, "token": oldToken, "device_id": strings.Repeat("a", 32)}, 0, "enter its password or key again"},
		{"a service account", "drive", map[string]string{"service_account_credentials": string(account)}, 0, "enter its password or key again, or sign in again (invalid_grant)"},
		{"iCloud after 30 days", "iclouddrive", icloud, http.StatusConflict, "sign in again, which Apple asks for every 30 days"},
		{"iCloud with another password", "iclouddrive", icloud, http.StatusForbidden, "enter its password or key again"},
		{"iCloud with another password, in other words", "iclouddrive", icloud, http.StatusUnauthorized, "enter its password or key again"},
	} {
		apple.Store(one.apple)
		if e := wantCode(t, list(one.typ, one.options), wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, one.text) {
			t.Errorf("%s: %s", one.name, e.Message)
		}
	}
	// This is about the rights of the account. It has no client id that a new sign-in could change.
	google.Store(`{"error":"unauthorized_client"}`)
	e := wantCode(t, list("drive", map[string]string{"service_account_credentials": string(account)}), wire.CodeRemoteAuthFailed)
	if e.Details != nil || !strings.HasSuffix(e.Message, "enter its password or key again, or sign in again (unauthorized_client)") {
		t.Errorf("a service account without the right: %+v, %s", e.Details, e.Message)
	}
	google.Store(`<html>a filter</html>`)
	wantCode(t, list("drive", map[string]string{"service_account_credentials": string(account)}), wire.CodeRemoteUnreachable)
}

func oneDrive(token string) map[string]string {
	return map[string]string{"token": token, "drive_id": "drive1", "drive_type": "personal"}
}

func (s *fakeStore) token(t *testing.T, id string) string {
	t.Helper()
	c, err := s.Connection(id)
	if err != nil {
		t.Fatal(err)
	}
	return c.Options["token"]
}

// An ended sign-in is something that only the user can change, so transfers have to wait for them. rclone has no type for it.
func TestEndedSignIn(t *testing.T) {
	cloud := useCloud(t)
	r, s := testRuntime(t, nil)
	list := func(t *testing.T, typ string, options map[string]string) error {
		t.Helper()
		_, err := r.List(t.Context(), s.add("c_"+strings.ReplaceAll(t.Name(), "/", "_"), typ, options), "")
		if err == nil {
			t.Fatal("the listing worked")
		}
		if strings.Contains(err.Error(), "rclone") {
			t.Errorf("the text names a command that does not work here: %v", err)
		}
		return err
	}
	for typ, options := range map[string]map[string]string{
		"onedrive": {"drive_id": "drive1", "drive_type": "personal"},
		"drive":    {}, "dropbox": {}, "box": {}, "pcloud": {}, "zoho": {"region": "eu", "root_folder_id": "w1"},
	} {
		t.Run(typ, func(t *testing.T) {
			options["token"] = cloud.Token(false, true)
			if e := wantCode(t, list(t, typ, options), wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "sign in again (invalid_grant)") {
				t.Errorf("withdrawn: %s", e.Message)
			}
			options["token"] = cloud.Token(false, false)
			if e := wantCode(t, list(t, typ, options), wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, "sign in again") {
				t.Errorf("refused: %s", e.Message)
			}
		})
	}
	t.Run("no refresh token", func(t *testing.T) {
		old := `{"access_token":"old","token_type":"Bearer","expiry":"2020-01-01T00:00:00Z"}`
		wantCode(t, list(t, "onedrive", oneDrive(old)), wire.CodeRemoteAuthFailed)
	})
	for _, reason := range []string{"deleted_client", "invalid_client"} {
		t.Run(reason, func(t *testing.T) {
			cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = reason })
			defer cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = "" })
			e := wantCode(t, list(t, "onedrive", oneDrive(cloud.Token(true, true))), wire.CodeRemoteAuthFailed)
			if !strings.Contains(e.Message, "sign in again with a client id of your own or with a new secret ("+reason+")") {
				t.Errorf("the message is %q", e.Message)
			}
			if e.Details == nil || e.Details.Field != "client_id" {
				t.Errorf("the error has the details %+v", e.Details)
			}
		})
	}
	t.Run("token server down", func(t *testing.T) {
		// rclone asks five times with a second in between, and the backend does all of that three times.
		ci := fs.GetConfig(context.Background())
		defer func(n int) { ci.LowLevelRetries = n }(ci.LowLevelRetries)
		ci.LowLevelRetries = 1
		cloud.Change(func(b *testcloud.Behaviour) { b.Down = true })
		defer cloud.Change(func(b *testcloud.Behaviour) { b.Down = false })
		wantCode(t, list(t, "onedrive", oneDrive(cloud.Token(true, true))), wire.CodeRemoteUnreachable)
	})
}

// The field says that another client id repairs the connection. That is only so where people can give one with a new sign-in.
func TestClientIDIsNamedOnlyWhereItHelps(t *testing.T) {
	refused := errors.New("couldn't fetch token: invalid_client: if you're using your own client id/secret, make sure they're properly set up following the docs")
	for provider, want := range map[string]bool{"onedrive": true, "mailru": false, "pikpak": false, "": true} {
		var openings []*opening
		if provider != "" { // else nobody knows it
			openings = append(openings, &opening{providers: []string{"crypt", provider}})
		}
		e := wantCode(t, mapError(refused, openings...), wire.CodeRemoteAuthFailed)
		if got := e.Details != nil && e.Details.Field == "client_id"; got != want || strings.Contains(e.Message, "client id") != want {
			t.Errorf("%q: %+v, %s", provider, e.Details, e.Message)
		}
	}
}

// waitForRequest returns when the cloud has got a request.
func waitForRequest(t *testing.T, cloud *testcloud.Cloud, request string) {
	t.Helper()
	eventually(t, "the request "+request, func() bool { return slices.Contains(cloud.Requests(), request) })
}

const renewal = "POST login.microsoftonline.com/common/oauth2/v2.0/token refresh_token"

func TestNewSignInIsKept(t *testing.T) {
	cloud := useCloud(t)
	r, s := testRuntime(t, func(l *limits) { l.resave = 20 * time.Millisecond })
	signIn := func(id string) string {
		t.Helper()
		token := cloud.Token(true, false)
		if err := r.Edit(id, nil, withOptions(map[string]string{"token": token})); err != nil {
			t.Fatal(err)
		}
		return token
	}

	// A renewed token could not be saved. The next try must not write it over the new sign-in.
	s.add("c_unsaved", "onedrive", oneDrive(cloud.Token(true, true)))
	s.failSaves(errors.New("disk full"))
	if _, err := r.List(t.Context(), "c_unsaved", ""); err != nil {
		t.Fatal(err)
	}
	if len(r.Warnings()) != 1 {
		t.Fatalf("warnings = %q", r.Warnings())
	}
	want := signIn("c_unsaved")
	s.failSaves(nil)
	if r.Warnings() != nil {
		t.Errorf("warnings = %q", r.Warnings())
	}
	_ = r.config.Save()
	if got := s.token(t, "c_unsaved"); got != want {
		t.Errorf("after a failed save the store has %s, want %s", got, want)
	}

	// A renewal is on its way while the user signs in again.
	s.add("c_late", "onedrive", oneDrive(cloud.Token(true, true)))
	hold := make(chan struct{})
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = hold })
	cloud.Requests()
	listed := make(chan error, 1)
	go func() {
		_, err := r.List(context.Background(), "c_late", "")
		listed <- err
	}()
	waitForRequest(t, cloud, renewal)
	want = signIn("c_late")
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = nil })
	close(hold)
	if err := <-listed; err != nil {
		t.Errorf("the listing that came before the new sign-in: %v", err)
	}
	eventually(t, "the old backend to end", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		g := r.generations["c_late"]
		return g != nil && len(g.abandoned) == 0
	})
	if got := s.token(t, "c_late"); got != want {
		t.Errorf("after a renewal on its way the store has %s, want %s", got, want)
	}

	// The old backend does not get the new sign-in either, because it could renew it.
	old := r.config.newAccess("c_late{suffix}", nil, nil)
	m := managedMapper{fs.ConfigMap("onedrive", nil, "c_late", nil), nil, old}
	if token, _ := m.Get("token"); token != want {
		t.Errorf("token = %q", token)
	}
	want = signIn("c_late")
	if token, found := m.Get("token"); found {
		t.Errorf("an old backend reads %q", token)
	}
	m.Set("token", "late")
	if got := s.token(t, "c_late"); got != want {
		t.Errorf("an old backend has written %q", got)
	}
	// Each token that is saved stays in memory until the engine ends.
	m.access = r.config.newAccess("c_late", nil, nil)
	m.Set("token", strings.Repeat("x", 100<<10))
	if got := s.token(t, "c_late"); got != want {
		t.Errorf("a token of %d bytes was saved", len(got))
	}

	// If the new sign-in cannot be saved, the old one goes on.
	m.access = r.config.newAccess("c_late", nil, nil)
	s.replaceErr = errors.New("disk full")
	if err := r.Edit("c_late", nil, withOptions(map[string]string{"token": "lost"})); err == nil {
		t.Error("no error for a sign-in that was not saved")
	}
	m.Set("token", "renewed")
	if got := s.token(t, "c_late"); got != "renewed" {
		t.Errorf("the store has %q", got)
	}
}

// A backend goes on until its last call has ended, also after a new sign-in and after its connection was deleted. A token that it gets
// meanwhile is saved nowhere, but the service can repeat it in an error.
func TestTokenThatNobodySaves(t *testing.T) {
	r, s := testRuntime(t, nil)
	var renewals atomic.Int64
	var isOver atomic.Bool
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		switch _, token, _ := strings.Cut(r.Header.Get("Authorization"), " "); {
		case strings.HasSuffix(r.URL.Path, "/token"):
			answerJSON(w, http.StatusOK, fmt.Sprintf(`{"access_token":"renewed-%d","refresh_token":"r","token_type":"Bearer","expires_in":1}`, renewals.Add(1)))
		case !isOver.Load():
			answerJSON(w, http.StatusOK, `{"id":"root1","name":"root","folder":{"childCount":0},"value":[]}`)
		default:
			answerJSON(w, http.StatusBadRequest, `{"error":{"code":"invalidRequest","message":"the token `+token+` is not for this drive"}}`)
		}
	})
	for name, end := range map[string]func(id string) error{
		"a new sign-in": func(id string) error { return r.Edit(id, nil, withOptions(map[string]string{"token": youngToken})) },
		"a delete": func(id string) error {
			defer r.Invalidate(id)
			return s.Delete(id)
		},
	} {
		isOver.Store(false)
		id := s.add("c_1", "onedrive", oneDrive(oldToken))
		err := r.use(t.Context(), id, func(ctx context.Context, f fs.Fs) error {
			if _, err := f.List(ctx, ""); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if err := end(id); err != nil {
				t.Fatal(err)
			}
			isOver.Store(true)
			_, err := f.List(ctx, "") // with a new token, because the last one lives for a second only
			return err
		})
		if text := fmt.Sprint(err); strings.Contains(text, "renewed-") || !strings.Contains(text, "the token [redacted] is not for this drive") {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// At services like Box, a refresh token works once. If two backends of a connection renew at the same moment, the second is
// refused although the connection has a good sign-in.
func TestTwoRenewalsAtOnce(t *testing.T) {
	cloud := useCloud(t)
	r, s := testRuntime(t, nil)
	cloud.Change(func(b *testcloud.Behaviour) { b.Rotate = true })
	s.add("c_box", "onedrive", oneDrive(cloud.Token(true, true)))
	hold := make(chan struct{})
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = hold })
	results := make(chan error, 1)
	go func() {
		_, err := r.List(context.Background(), "c_box", "")
		results <- err
	}()
	waitForRequest(t, cloud, renewal)

	// Another backend of the connection is faster.
	renewed := cloud.Token(true, false)
	fs.ConfigMap("onedrive", nil, "c_box", nil).Set("token", renewed)
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = nil })
	close(hold)
	if err := <-results; err != nil {
		t.Errorf("the slower one: %v", err)
	}
	if got := s.token(t, "c_box"); got != renewed {
		t.Errorf("the store has %s, want %s", got, renewed)
	}
}

// The answer to a renewal takes longer than a request waits. At a service at which a refresh token works once, the next attempt is
// refused then, and the first one still brings the new token.
func TestSlowRenewal(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.call = 2 * time.Second })
	late := make(chan struct{})
	end := sync.OnceFunc(func() { close(late) })
	defer end()
	var mu sync.Mutex
	renewals := 0
	serveAll(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = io.WriteString(w, `{"id":"root1","name":"root","folder":{"childCount":0},"value":[]}`)
			return
		}
		mu.Lock()
		renewals++
		isFirst := renewals == 1
		mu.Unlock()
		if !isFirst {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		<-late
		_, _ = io.WriteString(w, `{"access_token":"a2","refresh_token":"r2","token_type":"Bearer","expires_in":3600}`)
	})
	s.add("c_slow", "onedrive", oneDrive(oldToken))
	_, err := r.List(t.Context(), "c_slow", "")
	wantCode(t, err, wire.CodeRemoteTimeout)
	eventually(t, "a second attempt with an answer", func() bool {
		_, err = r.List(t.Context(), "c_slow", "")
		return wire.CodeOf(err) != wire.CodeRemoteTimeout
	})
	wantCode(t, err, wire.CodeRemoteUnreachable) // and so transfers try again
	end()
	eventually(t, "the connection to work", func() bool {
		_, err := r.List(t.Context(), "c_slow", "")
		return err == nil
	})
}

func TestRefusalDuringARenewal(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_1", "onedrive", oneDrive(oldToken))
	refused := errors.New(`couldn't fetch token: invalid_grant: maybe token expired? - try refreshing with "rclone config reconnect c_1:"`)
	knows := &opening{id: "c_1", accesses: []*access{{storage: r.config, section: "c_1", edits: r.config.editsOf("c_1"), token: oldToken}}}
	for name, test := range map[string]struct {
		others *generation
		o      *opening
		want   wire.Code
	}{
		"nobody else":                            {nil, knows, wire.CodeRemoteAuthFailed},
		"an attempt that nobody waits for":       {&generation{last: knows, abandoned: []*opening{{id: "c_1"}}}, knows, wire.CodeRemoteUnreachable},
		"a backend that does not answer":         {&generation{last: knows, stuck: 1}, knows, wire.CodeRemoteUnreachable},
		"a password, which nobody can use up":    {&generation{last: knows, stuck: 1}, &opening{id: "c_1", accesses: []*access{r.config.newAccess("c_1", nil, nil)}}, wire.CodeRemoteAuthFailed},
		"the attempt itself, without any others": {&generation{last: knows, opening: knows}, knows, wire.CodeRemoteAuthFailed},
	} {
		r.mu.Lock()
		if delete(r.generations, "c_1"); test.others != nil {
			r.generations["c_1"] = test.others
		}
		r.mu.Unlock()
		if got := r.explain(t.Context(), refused, test.o); wire.CodeOf(got) != test.want {
			t.Errorf("%s: %s, %v", name, wire.CodeOf(got), got)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.generations, "c_1")
}

// An old backend must not get the new sign-in in the moment in which it is saved: it would renew it and could not save that. Nor may it
// write its own over it then.
func TestOldBackendDuringANewSignIn(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_1", "onedrive", oneDrive(oldToken))
	saved := make(chan error, 1)
	signInAnew := func() {
		go func() { saved <- r.Edit("c_1", nil, withOptions(map[string]string{"token": youngToken})) }()
		select {
		case err := <-saved:
			saved <- err
		case <-time.After(100 * time.Millisecond): // it waits
		}
	}
	token, _ := r.config.newAccess("c_1", nil, nil).get("token", getter(func(string) (string, bool) {
		signInAnew()
		return s.token(t, "c_1"), true
	}))
	if token == youngToken {
		t.Error("the old backend has the new sign-in")
	}
	if err := <-saved; err != nil {
		t.Error(err)
	}

	s.add("c_1", "onedrive", oneDrive(oldToken))
	r.config.newAccess("c_1", nil, nil).set("token", oldToken, setter(func(key, value string) {
		signInAnew()
		r.config.SetValue("c_1", key, value)
		_ = r.config.Save()
	}))
	if err := <-saved; err != nil {
		t.Error(err)
	}
	if got := s.token(t, "c_1"); got != youngToken {
		t.Errorf("the old backend has written %q over the new sign-in", got)
	}
}

// Another size of a part has nothing to do with the sign-in. At a service at which a refresh token works once, the one that a backend has
// got before the change, or after it, is the only one that works.
func TestTokenRenewedDuringAnotherChange(t *testing.T) {
	cloud := useCloud(t)
	r, s := testRuntime(t, nil)
	cloud.Change(func(b *testcloud.Behaviour) { b.Rotate = true })
	otherSize := func(id string) {
		t.Helper()
		if err := r.Edit(id, nil, withOptions(map[string]string{"chunk_size": "20Mi"})); err != nil {
			t.Fatal(err)
		}
	}

	s.add("c_unsaved", "onedrive", oneDrive(cloud.Token(true, true)))
	s.failSaves(errors.New("disk full"))
	if _, err := r.List(t.Context(), "c_unsaved", ""); err != nil {
		t.Fatal(err)
	}
	s.failSaves(nil)
	otherSize("c_unsaved")
	if _, err := r.List(t.Context(), "c_unsaved", ""); err != nil {
		t.Errorf("a token that could not be saved is gone: %v", err)
	}
	if r.Warnings() != nil {
		t.Errorf("warnings = %q", r.Warnings())
	}

	s.add("c_late", "onedrive", oneDrive(cloud.Token(true, true)))
	hold := make(chan struct{})
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = hold })
	cloud.Requests()
	listed := make(chan error, 1)
	go func() {
		_, err := r.List(context.Background(), "c_late", "")
		listed <- err
	}()
	waitForRequest(t, cloud, renewal)
	otherSize("c_late")
	cloud.Change(func(b *testcloud.Behaviour) { b.Hold = nil })
	close(hold)
	<-listed // it can have used the old token a second time
	eventually(t, "the connection to work", func() bool {
		_, err := r.List(t.Context(), "c_late", "")
		if wire.CodeOf(err) == wire.CodeRemoteAuthFailed {
			t.Fatalf("a token that came after the change is gone: %v", err)
		}
		return err == nil
	})
}

// A long copy goes on with the backend from before a change, and others already use a new one. At Jottacloud, the sign-in of both ends if
// one of them uses an old token.
func TestOldAndNewBackendShareASignIn(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_1", "onedrive", map[string]string{"token": "first", "chunk_size": "10Mi"})
	wantOption := func(who string, m managedMapper, name, want string) {
		t.Helper()
		if got, _ := m.Get(name); got != want {
			t.Errorf("%s: %s = %q, want %q", who, name, got, want)
		}
	}
	edit := func(values map[string]string) {
		t.Helper()
		if err := r.Edit("c_1", nil, withOptions(values)); err != nil {
			t.Fatal(err)
		}
	}
	old := optionsOf(t, r, "onedrive", "c_1")
	wantOption("before the change", old, "token", "first")
	edit(map[string]string{"chunk_size": "20Mi"})
	next := optionsOf(t, r, "onedrive", "c_1")
	wantOption("the new one", next, "chunk_size", "20Mi")
	next.Set("token", "second")
	wantOption("the old one", old, "token", "second")
	old.Set("token", "third")
	wantOption("the new one", next, "token", "third")
	wantOption("the old one", old, "chunk_size", "10Mi")
	old.Set("drive_id", "of-the-old-one")
	wantOption("the new one", next, "drive_id", "")

	edit(map[string]string{"token": "of another sign-in"})
	for who, m := range map[string]managedMapper{"the old one": old, "the new one": next} {
		wantOption(who, m, "token", "")
		m.Set("token", "too late")
	}
	if got := s.token(t, "c_1"); got != "of another sign-in" {
		t.Errorf("the store has %q", got)
	}
}

// optionsOf returns the options of a connection as a backend gets them that is opened at this moment.
func optionsOf(t *testing.T, r *Runtime, provider, id string) managedMapper {
	t.Helper()
	ri, err := fs.Find(provider)
	if err != nil {
		t.Fatal(err)
	}
	m := fs.ConfigMap(ri.Prefix, ri.Options, id, nil)
	a := r.config.newAccess(id, ri.Options, m)
	a.provider = provider
	return managedMapper{m, nil, a}
}

// With a saved session, Mega does not look at the user. An old backend can bring that of the last one after the change, also the first that
// was ever saved.
func TestSessionOfTheLastUser(t *testing.T) {
	r, s := testRuntime(t, nil)
	s.add("c_1", "mega", map[string]string{"user": "anna"})
	old := optionsOf(t, r, "mega", "c_1")
	if err := r.Edit("c_1", nil, withOptions(map[string]string{"user": "bert"})); err != nil {
		t.Fatal(err)
	}
	old.Set("session_id", "of anna")
	optionsOf(t, r, "mega", "c_1").Set("master_key", "of bert")
	if c, _ := s.Connection("c_1"); !maps.Equal(c.Options, map[string]string{"user": "bert", "master_key": "of bert"}) {
		t.Errorf("saved %q", c.Options)
	}
}

// The disk with the connections can stand still for a while. That holds up only the connection that is being saved.
func TestOthersDuringASave(t *testing.T) {
	r, s := testRuntime(t, nil)
	folder := t.TempDir()
	for _, id := range []string{"c_changed", "c_other"} {
		_ = s.Add(store.Connection{ID: id, Label: id, Type: "local", Root: folder, Options: map[string]string{}})
	}
	began, goOn := make(chan struct{}), make(chan struct{})
	s.editing = func(edit func() error) error {
		close(began)
		<-goOn
		return edit()
	}
	saved := make(chan error, 1)
	go func() { saved <- r.Edit("c_changed", nil, withOptions(map[string]string{"nounc": "true"})) }()
	<-began
	var lists sync.WaitGroup
	for id, path := range map[string]string{"c_other": "", wire.LocalID: strings.TrimPrefix(filepath.ToSlash(folder), "/")} {
		lists.Go(func() {
			if _, err := r.List(context.Background(), id, path); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		})
	}
	lists.Wait()
	close(goOn)
	if err := <-saved; err != nil {
		t.Error(err)
	}
	if _, err := r.List(t.Context(), "c_changed", ""); err != nil {
		t.Error(err)
	}
}

// While a backend is being opened, somebody enters another server and its password. Whatever the moment is, neither of the two servers may get
// the password of the other one.
func TestPasswordForAnotherServerDuringAnOpening(t *testing.T) {
	r, s := testRuntime(t, nil)
	var mu sync.Mutex
	got := map[string]bool{}
	serve := func(name string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, password, _ := r.BasicAuth()
			mu.Lock()
			got[name+" got "+password] = true
			mu.Unlock()
			http.NotFound(w, r)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	first, second := serve("the first server"), serve("the second server")
	options := func(url, password string) map[string]string {
		return map[string]string{"url": url, "vendor": "other", "user": "me", "pass": obscure.MustObscure(password)}
	}
	_ = s.Add(store.Connection{ID: "c_nas", Label: "NAS", Type: "webdav", Root: "docs", Options: options(first, "one")}) // rclone looks at the root at once
	for n := 1; ; n++ {
		// As a user would do it: an attempt of the last round can still be at work, and only this tells it that the connection is another one.
		if err := r.Edit("c_nas", nil, withOptions(options(first, "one"))); err != nil {
			t.Fatal(err)
		}
		hasHappened := s.beforeRead(n, func() { _ = r.Edit("c_nas", nil, withOptions(options(second, "two"))) })
		_, _ = r.List(t.Context(), "c_nas", "")
		if !hasHappened() {
			break
		}
		if n > 5000 {
			t.Fatal("no end")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]bool{"the first server got one": true, "the second server got two": true}; !maps.Equal(got, want) {
		t.Errorf("%v", slices.Sorted(maps.Keys(got)))
	}

	// The same for a server that leads to others.
	for n := 1; ; n++ {
		s.add("c_gate", onlyAWay, map[string]string{"host": "first.example", "user": "me", "pass": "one"})
		c, _ := s.Memory.Connection("c_gate")
		hasHappened := s.beforeRead(n, func() {
			_ = r.Edit("c_gate", nil, withOptions(map[string]string{"host": "second.example", "pass": "two"}))
		})
		server, options, err := r.serverOnTheWay(c)
		if !hasHappened() {
			break
		}
		if pair := server.Host + " " + options["pass"]; err == nil && pair != "first.example one" && pair != "second.example two" {
			t.Errorf("a change before read %d: %s", n, pair)
		}
	}
}

type getter func(key string) (string, bool)

func (g getter) Get(key string) (string, bool) { return g(key) }

type setter func(key, value string)

func (s setter) Set(key, value string) { s(key, value) }
