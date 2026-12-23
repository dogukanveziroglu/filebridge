package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/slogtest"
)

func with(secrets ...string) *Redactor {
	r := New()
	r.Add(secrets...)
	return r
}

func TestString(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"no secrets", nil, "plain 100% text + more", "plain 100% text + more"},
		{"not present", []string{"hunter2"}, "50% of a+b", "50% of a+b"},
		{"empty text", []string{"hunter2"}, "", ""},
		{"in the middle", []string{"hunter2"}, "login hunter2 failed", "login [redacted] failed"},
		{"whole text", []string{"hunter2"}, "hunter2", "[redacted]"},
		{"twice", []string{"hunter2"}, "hunter2hunter2", "[redacted][redacted]"},
		{"too short", []string{"abc", "", "äöü"}, "abc äöü", "abc äöü"},
		{"four characters", []string{"abcd"}, "xabcdx", "x[redacted]x"},
		{"one contains the other", []string{"pass", "password1"}, "password1 pass", "[redacted] [redacted]"},
		{"same, other order", []string{"password1", "pass"}, "password1 pass", "[redacted] [redacted]"},
		{"overlap in the text", []string{"abcdef", "defghi"}, "-abcdefghi-", "-[redacted]-"},
		{"short one bridges", []string{"abcdefgh", "cdef", "ghij"}, "-abcdefghij-", "-[redacted]-"},
		{"rest of the text kept", []string{"p@ss/word"}, "a%20b p%40ss%2Fword c+d", "a%20b [redacted] c+d"},
		{"broken escapes", []string{"p@ss/word"}, "%zz %4 % p%40ss%2fword%", "%zz %4 % [redacted]%"},
		{"looks escaped", []string{"ab%41cd"}, "ab%41cd ab%2541cd", "[redacted] [redacted]"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := with(test.secrets...).String(test.in); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestStringEncodedForms(t *testing.T) {
	const secret = `p@ss "w+rd"/%&=ü\é;`
	r := with(secret)
	jsonForm, err := json.Marshal(map[string]string{"key": secret})
	if err != nil {
		t.Fatal(err)
	}
	for name, encoded := range map[string]string{
		"query":           url.QueryEscape(secret),
		"path segment":    url.PathEscape(secret),
		"path":            (&url.URL{Path: "/" + secret}).String(),
		"user info":       (&url.URL{Scheme: "https", Host: "h", User: url.UserPassword("me", secret)}).String(),
		"lower-case hex":  strings.ToLower(url.QueryEscape(secret)),
		"everything":      escapeAll(secret),
		"space as %20":    strings.ReplaceAll(url.QueryEscape(secret), "+", "%20"),
		"quoted":          fmt.Sprintf("%q", secret),
		"JSON":            string(jsonForm),
		"plain, repeated": secret + secret,
	} {
		text := "before " + encoded + " after"
		got := r.String(text)
		if !strings.Contains(got, mask) || strings.Contains(got, "ss") || strings.Contains(got, "rd") {
			t.Errorf("%s: %q became %q", name, text, got)
		}
		if !strings.HasPrefix(got, "before ") || !strings.HasSuffix(got, " after") {
			t.Errorf("%s: the text around the secret changed: %q", name, got)
		}
	}
}

// Servers escape more than Go does when they repeat a password in JSON or HTML. Libraries and
// rclone put such an answer in quotes again.
func TestStringTextEscapes(t *testing.T) {
	quoted := func(s string) string {
		s = strconv.Quote(s)
		return s[1 : len(s)-1]
	}
	tests := []struct{ name, secret, in string }{
		{"JSON of PHP", "şifre/gizli-4716", `\u015fifre\/gizli-4716`},
		{"JSON of Python", `şi"fre\gizli`, `\u015fi\"fre\\gizli`},
		{"upper-case hex", "gizli-ş", `gizli-\u015F`},
		{"two units", "key-😀-4716", `key-\ud83d\ude00-4716`},
		{"control characters", "one\ttwo/three", `one\ttwo\/three`},
		{"HTML", "R&D<geheim>4717", "R&amp;D&lt;geheim&gt;4717"},
		{"HTML of PHP", `it's "4717"`, "it&#039;s &quot;4717&quot;"},
		{"HTML in hex", "it's 4717", "it&#x27;s 4717"},
		{"HTML names for letters", "müşteri", "m&uuml;&scedil;teri"},
		{"JSON in HTML", "ş&/4717", `\u015f&amp;\/4717`},
		{"URL in JSON", "p@ss/word", `p%40ss\/word`},
		{"URL in HTML", "p@ss&word", "p%40ss&amp;word"},
		{"looks like HTML, in JSON", "a&amp;b/4717", `a&amp;b\/4717`},
		{"looks like HTML, in HTML", "a&amp;b<4717", "a&amp;amp;b&lt;4717"},
		{"looks like JSON, in HTML", `dom\nina<4717`, `dom\nina&lt;4717`},
		{"ASCII JSON, quoted", "pässwort-4717", quoted(`p\u00e4sswort-4717`)},
		{"ASCII JSON, quoted twice", `şi"fre\4717`, quoted(quoted(`\u015fi\"fre\\4717`))},
		{"JSON of PHP, quoted", "şifre/4717", quoted(`\u015fifre\/4717`)},
		{"URL in JSON, quoted", "p@ss/wörd", quoted(`p%40ss\/w%C3%B6rd`)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			const before, after = `C:\u12 & \ud83d\u0041 &x; &amp;\ `, ` \/ &lt; & \`
			if got, want := with(test.secret).String(before+test.in+after), before+mask+after; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// A form that is too short would hide ordinary text.
func TestAddShortForm(t *testing.T) {
	r := with(`\u0041`, "&amp;", `\/\/\/`)
	if got := r.String("A & ///"); got != "A & ///" {
		t.Errorf("got %q", got)
	}
}

func escapeAll(s string) string {
	var b strings.Builder
	for i := range len(s) {
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

func TestAddLater(t *testing.T) {
	r := with("first-secret")
	r.Add("second-secret")
	r.Add("first-secret") // again
	if got := r.String("first-secret second-secret"); got != mask+" "+mask {
		t.Errorf("got %q", got)
	}
}

// A search must not wait while secrets are being added.
func TestStringTakesNoLock(t *testing.T) {
	r := with("hunter2")
	r.mu.Lock()
	defer r.mu.Unlock()
	if got := r.String("hunter2"); got != mask {
		t.Errorf("got %q", got)
	}
}

func TestConcurrentUse(t *testing.T) {
	r := with("hunter2")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 200 {
				r.Add(fmt.Sprintf("secret-%d-%d", i, j))
			}
		})
		wg.Go(func() {
			for range 200 {
				if got := r.String("say hunter2"); got != "say "+mask {
					t.Errorf("got %q", got)
					return
				}
			}
		})
	}
	wg.Wait()
	if got := r.String("secret-3-199"); got != mask {
		t.Errorf("a concurrent Add was lost: %q", got)
	}
}

type lazy struct{ text string }

func (l lazy) LogValue() slog.Value { return slog.StringValue(l.text) }

type stringer struct{ text string }

func (s *stringer) String() string { return s.text }

func TestHandlerHidesSecrets(t *testing.T) {
	const secret = "hunter2/x"
	err := fmt.Errorf("open: %w", errors.New("server said hunter2/x"))
	attrs := []any{
		"text", "is hunter2/x",
		"error", err,
		"lazy", lazy{secret},
		"stringer", &stringer{secret},
		"struct", struct{ Pass string }{secret},
		"pointer", &struct{ Pass string }{secret},
		"map", map[string]string{"pass": secret},
		"list", []string{secret},
		"bytes", []byte(secret),
		"raw", json.RawMessage(`"` + secret + `"`),
		"key " + secret, 1,
		slog.Group("outer", slog.Group("inner", slog.String("pass", secret), slog.Any("error", err))),
		"url", &url.URL{Scheme: "ftp", Host: "h", User: url.UserPassword("me", secret)},
	}
	for name, newHandler := range handlers {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			log := slog.New(with(secret).Handler(newHandler(&out)))
			log.Debug("message with hunter2/x", attrs...)
			log.With(attrs...).WithGroup("group").With("again", secret).Info("bound", "last", secret)

			got := out.String()
			if strings.Contains(got, "hunter2") {
				t.Errorf("the secret is in the log:\n%s", got)
			}
			// The message and 14 attributes in the first line, 14 and 2 in the second.
			if n := strings.Count(got, mask); n != 15+16 {
				t.Errorf("%d masks:\n%s", n, got)
			}
			if !strings.Contains(got, "server said "+mask) {
				t.Errorf("the rest of the error text is gone:\n%s", got)
			}
		})
	}
}

var handlers = map[string]func(*bytes.Buffer) slog.Handler{
	"text": func(b *bytes.Buffer) slog.Handler {
		return slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})
	},
	"json": func(b *bytes.Buffer) slog.Handler {
		return slog.NewJSONHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})
	},
}

func TestHandlerKeepsOrdinaryValues(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(with("hunter2").Handler(slog.NewJSONHandler(&out, &slog.HandlerOptions{AddSource: true})))
	log.Info("hello", "n", 7, "ok", true, "s", "text")
	var line struct {
		Msg    string
		N      int
		OK     bool
		S      string
		Source struct{ Function string }
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line.Msg != "hello" || line.N != 7 || !line.OK || line.S != "text" {
		t.Errorf("got %s", out.String())
	}
	if !strings.HasSuffix(line.Source.Function, "TestHandlerKeepsOrdinaryValues") {
		t.Errorf("source = %q, want this test", line.Source.Function)
	}
}

func TestHandlerRespectsLevel(t *testing.T) {
	var out bytes.Buffer
	slog.New(New().Handler(slog.NewTextHandler(&out, nil))).Debug("hidden")
	if out.Len() != 0 {
		t.Errorf("got %q", out.String())
	}
}

// The standard library's conformance test for handlers.
func TestHandlerConforms(t *testing.T) {
	var out bytes.Buffer
	slogtest.Run(t, func(*testing.T) slog.Handler {
		out.Reset()
		return with("hunter2").Handler(slog.NewJSONHandler(&out, nil))
	}, func(t *testing.T) map[string]any {
		var line map[string]any
		if err := json.Unmarshal(out.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		return line
	})
}

func BenchmarkString(b *testing.B) {
	r := New()
	for i := range 5000 {
		r.Add(fmt.Sprintf(`{"access_token":"token number %d"}`, i))
	}
	line := strings.Repeat("sftp://user@host.example/some/folder: listed 12 entries ", 4)
	for b.Loop() {
		r.String(line)
	}
}
