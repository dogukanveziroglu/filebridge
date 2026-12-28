package signin

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/lib/oauthutil"
)

func init() { testcloud.ReservePort() }

// visit opens an address of the callback in a browser.
func visit(t *testing.T, method, address string) (status int, page string, header http.Header) {
	t.Helper()
	request, err := http.NewRequest(method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body), response.Header
}

func listens(address string) bool {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// addresses returns those that "localhost" can mean on this computer.
func addresses() []string {
	if !hasIPv6() {
		return []string{"127.0.0.1:" + port}
	}
	return []string{"127.0.0.1:" + port, "[::1]:" + port}
}

func TestCallback(t *testing.T) {
	testcloud.HoldPort(t)
	c := NewCallback()
	first, firstDone, err := c.expect("one")
	if err != nil {
		t.Fatal(err)
	}
	second, secondDone, err := c.expect("two")
	if err != nil {
		t.Fatal(err)
	}

	// Whoever does not know the state changes nothing: other programs, and pages that let the browser ask this address.
	for _, address := range addresses() {
		for _, path := range []string{"/", "/?error=x", "/?code=evil", "/?code=evil&state=wrong", "/?state=one", "/other?code=evil&state=one"} {
			if status, page, _ := visit(t, http.MethodGet, "http://"+address+path); status != http.StatusBadRequest || !strings.Contains(page, pageUnknown) {
				t.Errorf("%s%s: %d %s", address, path, status, page)
			}
		}
		if status, _, _ := visit(t, http.MethodPost, "http://"+address+"/?code=evil&state=one"); status != http.StatusBadRequest {
			t.Errorf("a POST is taken: %d", status)
		}
	}

	last := addresses()[len(addresses())-1]
	status, page, header := visit(t, http.MethodGet, "http://"+last+"/?code=abc&state=two&hostname=eu.example")
	if status != http.StatusOK || !strings.Contains(page, "You can close this page") || strings.Contains(page, "abc") {
		t.Errorf("%d %s", status, page)
	}
	for name, want := range map[string]string{"Referrer-Policy": "no-referrer", "Cache-Control": "no-store", "Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'"} {
		if got := header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := <-second; got.Get("code") != "abc" || got.Get("hostname") != "eu.example" {
		t.Errorf("the second got %v", got)
	}
	if status, _, _ := visit(t, http.MethodGet, "http://127.0.0.1:"+port+"/?error=access_denied&state=one"); status != http.StatusOK {
		t.Errorf("a refusal: %d", status)
	}
	if status, page, _ := visit(t, http.MethodGet, "http://127.0.0.1:"+port+"/?code=late&state=one"); status != http.StatusBadRequest || !strings.Contains(page, "has it already") {
		t.Errorf("a second answer: %d %s", status, page)
	}
	if got := <-first; got.Get("error") != "access_denied" {
		t.Errorf("the first got %v", got)
	}

	// It listens only while somebody waits.
	firstDone()
	firstDone() // does nothing
	if !slices.ContainsFunc(addresses(), listens) {
		t.Error("nobody listens although the second still waits")
	}
	secondDone()
	if slices.ContainsFunc(addresses(), listens) {
		t.Error("the port is still open")
	}
	_, done, err := c.expect("three")
	if err != nil {
		t.Fatalf("right after the last one: %v", err)
	}
	done()
}

// Browsers may try ::1 first for "localhost". A program of another user there would get the code.
func TestPortOfSomebodyElse(t *testing.T) {
	testcloud.HoldPort(t)
	for _, address := range addresses() {
		other, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		c := NewCallback()
		_, _, err = c.expect("one")
		if wire.CodeOf(err) != wire.CodeInUse {
			t.Errorf("%s: %v", address, err)
		}
		for _, text := range []string{port, "another filebridge", "15 minutes", "another program"} {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("the user does not read %q in: %v", text, err)
			}
		}
		other.Close()
		if slices.ContainsFunc(addresses(), listens) {
			t.Errorf("%s: the other address stays open", address)
		}
		_, done, err := c.expect("one")
		if err != nil {
			t.Fatalf("%s: after the other one has ended: %v", address, err)
		}
		done()
	}
}

// Some computers have no ::1, and nobody can wait for a code there. Without 127.0.0.1, nobody would get the answer.
func TestComputerWithoutIPv6(t *testing.T) {
	testcloud.HoldPort(t)
	c := NewCallback()
	c.hasIPv6 = func() bool { return false }
	for _, test := range []struct {
		taken string
		works bool
	}{{"[::1]:" + port, true}, {"127.0.0.1:" + port, false}} {
		other, err := net.Listen("tcp", test.taken)
		if err != nil {
			if test.works { // the computer of this test has none either
				continue
			}
			t.Fatal(err)
		}
		_, done, err := c.expect("one")
		if test.works != (err == nil) {
			t.Errorf("with %s taken: %v", test.taken, err)
		}
		if err == nil {
			done()
		}
		other.Close()
	}
}

// Each connection is for one request, so that nobody can hold many of them while a sign-in waits.
func TestCallbackKeepsNoConnection(t *testing.T) {
	testcloud.HoldPort(t)
	c := NewCallback()
	_, done, err := c.expect("one")
	if err != nil {
		t.Fatal(err)
	}
	// ask returns what comes until the connection ends.
	ask := func(request string) string {
		conn, err := net.Dial("tcp", "127.0.0.1:"+port)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(conn, request); err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(conn)
		if err != nil {
			t.Errorf("%.20q: the connection does not end: %v", request, err)
		}
		return string(answer)
	}
	if answer := ask("GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); !strings.Contains(answer, pageUnknown) || !strings.Contains(answer, "Connection: close") {
		t.Errorf("%q", answer)
	}
	done()

	c.limit = 100 * time.Millisecond
	_, done, err = c.expect("two")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	ask("")                                                                         // says nothing
	ask("POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100000\r\n\r\nhalf") // does not end
}

// Some services change the token server only when the browser has come back. It gets the code and the client secret.
func TestTokenServerNeedsEncryption(t *testing.T) {
	for _, address := range []string{"http://evil.example/token", "evil.example/token", ""} {
		s := &SignIn{config: &oauthutil.Config{TokenURL: address}, options: &oauthutil.Options{}, answer: url.Values{"code": {"abc"}}}
		s.remote.Learn = func(...string) {}
		_, err := s.Finish(t.Context())
		if code := wire.CodeOf(err); code != wire.CodeOptionDenied && code != wire.CodeOptionInvalid {
			t.Errorf("%q: %v", address, err)
		}
	}
}

func TestPaste(t *testing.T) {
	testcloud.HoldPort(t)
	c := NewCallback()
	const page = "https://login.example/authorize?client_id=x&response_type=code&state=mine"
	begin := func() *SignIn {
		s := &SignIn{URL: page, ReturnsTo: "http://localhost:53682/", state: "mine", callback: c}
		s.remote.Learn = func(...string) {}
		var err error
		if s.answers, s.done, err = c.expect(s.state); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	s := begin()
	for address, want := range map[string]string{
		"":                       "it begins with http://localhost:53682/?",
		"hello":                  "it begins with http://localhost:53682/?",
		"http://localhost:53682": "it begins with http://localhost:53682/?",
		"https://example.com/?q": "it begins with http://localhost:53682/?",
		page:                     "the address of the sign-in page",
		"http://localhost:53682/?code=abc&state=other":     "another sign-in",
		"http://localhost:53682/?code=abc":                 "another sign-in",
		"http://localhost:53682/?code=%zz&state=mine":      "it begins with",
		"http://localhost:53682/?state=somebody&scope=all": "it begins with",
	} {
		err := s.Paste(address)
		var e *wire.Error
		if e, _ = err.(*wire.Error); e == nil || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Field != "address" || !strings.Contains(e.Message, want) {
			t.Errorf("%q: %v, want %q", address, err, want)
		}
	}
	for _, address := range []string{
		"http://localhost:53682/?code=a%2Fb&state=mine", "  localhost:53682/?state=mine&code=a%2Fb#top\n", "https://oauth.rclone.org/?code=a%2Fb&state=mine",
	} {
		s.Close()
		s = begin()
		if err := s.Paste(address); err != nil {
			t.Errorf("%q: %v", address, err)
			continue
		}
		if err := s.Wait(t.Context()); err != nil || s.answer.Get("code") != "a/b" {
			t.Errorf("%q: %v, %v", address, s.answer, err)
		}
	}

	// The browser can be faster, before and after somebody has looked.
	const last = "http://localhost:53682/?code=abc&state=mine"
	s.Close()
	s = begin()
	for range 2 {
		if err := s.Paste(last); err != nil {
			t.Error(err)
		}
	}
	if err := s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Paste(last); err != nil {
		t.Error(err)
	}
	// But the user has to hear it if nobody waits any more.
	s = begin()
	s.Close()
	if err := s.Paste(last); wire.CodeOf(err) != wire.CodeBadRequest || !strings.Contains(err.Error(), "nobody waits") {
		t.Errorf("nobody waits: %v", err)
	}
}
