package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/home"
	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// TestMain lets the test binary act as the program, for tests that need a process.
func TestMain(m *testing.M) {
	if os.Getenv("FILEBRIDGE_TEST_MAIN") != "" {
		os.Args[0] = "filebridge" // see calledAs
		main()
	}
	if os.Getenv("FILEBRIDGE_TEST_WORDS") != "" { // the words of its own command line, see TestQuoteForTheShellsOfWindows
		_ = json.NewEncoder(os.Stdout).Encode(os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// ours returns a full path as the engine has it, and onScreen as the commands print it. On Windows both begin with a drive, which is the current one
// for /srv.
func ours(full string) string {
	full, err := filepath.Abs(full)
	if err != nil {
		panic(err)
	}
	return strings.TrimPrefix(filepath.ToSlash(full), "/")
}

func onScreen(full string) string { return ourNames.OnThisComputer(ours(full)) }

const onWindows = runtime.GOOS == "windows"

const (
	newKey = "SHA256:new-fingerprint"
	oldKey = "SHA256:old-fingerprint"
)

// fakeEngine is an engine without rclone. It serves the real API.
type fakeEngine struct {
	*fakeDrafts
	api.Imports // which only some tests need
	api.SignIns // which only real engines have
	home        string
	stopped     func()
	asked       func() // called by Engine, if set
	checked     func() // the same by Check
	created     *wire.NewConnection
	changed     map[string]string // by the last Update
	deleted     string
	forced      bool   // by the last Delete
	path        string // of the last listing
	listing     wire.Listing
	challenge   *wire.Challenge   // open, until Trust answers it
	challenges  []*wire.Challenge // that come one after the other when that one is answered
	between     map[string]string // the connections that challenges are about, by their ids, if it is a server on the way
	decision    string
	noScreens   bool
	typ         string                   // of every connection; empty is sftp
	lost        error                    // the answer of Get, if set
	folders     []wire.NewFolder         // that NewFolder was asked for, with the connection in front of the path
	files       []string                 // the same for NewFile
	refused     map[string]error         // the answers of both, in the same way
	forms       map[string]wire.Provider // more than sftp
	queue       fakeQueue
	speeds      fakeSpeeds
	allPauses   fakePauses
	notices     fakeNotices
	volumes     fakeVolumes
	changes     fakeChanges
	services    fakeServices
	walks       fakeWalks
	fields      []wire.Field // more options of the provider
	types       []string     // of more providers
	summaries   []wire.ProviderSummary
	change      wire.ConnectionChange // that Update was asked for
	copied      wire.NewCopy          // that Copy was asked for
	exports     []wire.NewExport      // that Export was asked for
	exported    wire.Export           // its answer
	copyOf      string
	copyNotes   []wire.ImportNote
	addresses   map[string]wire.Address // the answers of Address; it is an error for all others
	looked      int                     // how many calls of List there were
	noChange    error                   // the answer of Update, if set
	noDetails   error                   // the same for a change without options
	noDelete    error                   // the answer of Delete, if set
	noList      error                   // the answer of Files, if set
	noLists     map[string]error        // the same for single folders
	asksAt      string                  // the only folder of which the list needs an answer to challenge; empty for all
	server      *httptest.Server
	options     map[string]wire.OptionValue // of the saved connections
	listed      []wire.Connection           // in place of all of that
	counts      bool                        // whether every connection leads to an object store
	sizes       map[string]wire.Size
	sized       []string        // the path, the kind and the operation of each call of Size
	sizeErr     error           // the answer for everything that sizes does not have
	sizing      <-chan struct{} // Size waits for its end, if set
	kept        wire.Check      // what Check says about deleted things
	lists       int             // how many calls of Files there were
	lookAnswers []wire.Look     // the answers of Look, of which the last one stays
	lookedWith  []wire.NewLook
	noLook      error          // the answer of Look, if set
	recovery    *wire.Recovery // of every connection, if it is an encrypted folder
	unlocking   *wire.Unlock
	noCreate    error // the answer of Create, if set
}

func (f *fakeEngine) Engine() wire.Engine {
	if f.asked != nil {
		f.asked()
	}
	return wire.Engine{API: 1, EngineVersion: "1.2.3", RcloneVersion: "v1", PID: 42, Store: "ready", Warnings: []string{"not encrypted"}}
}

func (f *fakeEngine) Stop() { f.stopped() }

func (f *fakeEngine) Providers() []wire.ProviderSummary {
	return append([]wire.ProviderSummary{{Type: "sftp", Title: "SSH/SFTP"}}, f.summaries...)
}

func (f *fakeEngine) Provider(typ string) (wire.Provider, error) {
	if form, ok := f.forms[typ]; ok {
		return form, nil
	}
	if typ != "sftp" && typ != f.typ && !slices.Contains(f.types, typ) {
		return wire.Provider{}, wire.Errorf(wire.CodeNotFound, "unknown provider %q", typ)
	}
	return wire.Provider{Type: "sftp", Title: "SSH/SFTP", Fields: append([]wire.Field{
		{Name: "host", Kind: wire.KindText, Class: "plain", Required: true, Help: "The server.\nA name or address."},
		{Name: "pass", Kind: wire.KindPassword, Class: "secret"},
		{Name: "key_file_pass", Kind: wire.KindPassword, Class: "secret"},
	}, f.fields...)}, nil
}

func (f *fakeEngine) Export(n wire.NewExport) (wire.Export, error) {
	f.exports = append(f.exports, n)
	return f.exported, nil
}

func (f *fakeEngine) Address(typed wire.TypedAddress) (wire.Address, error) {
	if found, ok := f.addresses[typed.Address]; ok && typed.Highest {
		return found, nil
	}
	return wire.Address{}, wire.Errorf(wire.CodeOptionInvalid, "the name of the server is not right").WithField("address")
}

func (f *fakeEngine) List() ([]wire.Connection, error) {
	f.looked++
	if f.listed != nil {
		return f.listed, nil
	}
	return []wire.Connection{{ID: "c_1", Label: "evil\x1b[2J\u202e", Type: "sftp", Root: "/srv"}}, nil
}

func (f *fakeEngine) Get(id string) (wire.Connection, error) {
	for _, c := range f.listed {
		if c.ID == id {
			return c, f.lost
		}
	}
	return wire.Connection{ID: id, Label: "NAS", Type: cmp.Or(f.typ, "sftp"), Options: f.options, Counts: f.counts}, f.lost
}

func (f *fakeEngine) Update(_ context.Context, id string, c wire.ConnectionChange) (wire.Connection, error) {
	f.changed, f.change = c.Options, c
	if e, ok := errors.AsType[*wire.Error](f.noChange); ok && e.Code == wire.CodeSecretsRequired && c.Options[e.Details.Fields[0]] != "" {
		return f.Get(id)
	}
	if err := f.noDetails; err != nil && len(c.Options) == 0 {
		return wire.Connection{}, err
	}
	if f.noChange != nil {
		return wire.Connection{}, f.noChange
	}
	return f.Get(id)
}

func (f *fakeEngine) Copy(_ context.Context, id string, n wire.NewCopy) (wire.ConnectionCopy, error) {
	f.copied, f.copyOf = n, id
	return wire.ConnectionCopy{Connection: wire.Connection{ID: "c_copy", Label: n.Label}, Notes: f.copyNotes}, nil
}

func (f *fakeEngine) Create(_ context.Context, n wire.NewConnection) (wire.Created, error) {
	f.created = &n
	if f.noCreate != nil {
		return wire.Created{}, f.noCreate
	}
	if len(n.BuildsOn) > 0 {
		return wire.Created{Connection: wire.Connection{ID: "c_new", Label: n.Label, Type: n.Type}, Recovery: f.recovery}, nil
	}
	if n.Options["host"] == "" {
		return wire.Created{}, wire.Errorf(wire.CodeOptionInvalid, "a value is required").WithField("host")
	}
	return wire.Created{Connection: wire.Connection{ID: "c_new", Label: n.Label}}, nil
}

func (f *fakeEngine) Look(_ context.Context, n wire.NewLook) (wire.Look, error) {
	f.lookedWith = append(f.lookedWith, n)
	// An FTP server shows a folder once it is there, but perhaps not one with a dot.
	if f.noLook != nil && (len(f.folders) == 0 || strings.Contains(n.Path, "/.")) {
		return wire.Look{}, f.noLook
	}
	if len(f.lookAnswers) == 0 {
		return wire.Look{}, errors.ErrUnsupported
	}
	look := f.lookAnswers[0]
	if len(f.lookAnswers) > 1 {
		f.lookAnswers = f.lookAnswers[1:]
	}
	return look, nil
}

func (f *fakeEngine) Unlock(_ context.Context, id string, with wire.Unlock) (wire.Connection, error) {
	f.unlocking = &with
	if with.Password != "open sesame" {
		return wire.Connection{}, wire.Errorf(wire.CodeWrongPassword, "This is not the passphrase of the vault.").WithField("password")
	}
	return wire.Connection{ID: id, Label: "Photos", Type: "cryptomator", Vault: &wire.Vault{Remembered: with.Remember}}, nil
}

func (f *fakeEngine) Lock(_ context.Context, id string, anyway bool) (wire.Connection, error) {
	if id == "c_busy" && !anyway {
		return wire.Connection{}, wire.Errorf(wire.CodeInUse, "A transfer still reads in “Photos”.")
	}
	return wire.Connection{ID: id, Label: "Photos", Type: "cryptomator", Vault: &wire.Vault{Locked: true}}, nil
}

func (f *fakeEngine) Recovery(id string) (wire.Recovery, error) {
	if f.recovery == nil {
		return wire.Recovery{}, wire.Errorf(wire.CodeBadRequest, "%s is no encrypted folder", id)
	}
	return *f.recovery, nil
}

func (f *fakeEngine) Delete(id string, force bool) error {
	f.deleted, f.forced = id, force
	return f.noDelete
}

func (f *fakeEngine) Check(ctx context.Context, id string) (wire.Check, error) {
	if f.checked != nil {
		f.checked()
	}
	l, err := f.Files(ctx, id, "")
	check := f.kept
	check.Complete, check.Warnings = l.Complete, l.Warnings
	return check, err
}

func (f *fakeEngine) Files(_ context.Context, _, path string) (wire.Listing, error) {
	f.path = path
	f.lists++
	if f.challenge != nil && (f.asksAt == "" || f.asksAt == path) {
		return wire.Listing{}, &wire.Error{Code: wire.CodeTrustRequired, Message: "the server key is not trusted",
			Details: &wire.Details{Challenge: f.challenge, Connection: f.between[f.challenge.ID]}}
	}
	if err := f.noLists[path]; err != nil {
		return wire.Listing{}, err
	}
	return f.listing, f.noList
}

func (f *fakeEngine) Size(_ context.Context, _, path string, kind wire.EntryKind, operation wire.Operation) (wire.Size, error) {
	f.sized = append(f.sized, path+" "+string(kind)+" "+string(operation))
	if f.sizing != nil {
		<-f.sizing
	}
	if size, found := f.sizes[path]; found {
		return size, nil
	}
	return wire.Size{Way: wire.WayFolder, Complete: true}, f.sizeErr
}

func (f *fakeEngine) NewFolder(_ context.Context, id string, n wire.NewFolder) (wire.Entry, error) {
	if f.challenge != nil {
		return wire.Entry{}, &wire.Error{Code: wire.CodeTrustRequired, Message: "the server key is not trusted",
			Details: &wire.Details{Challenge: f.challenge}}
	}
	entry := wire.Entry{Path: n.Path, Kind: wire.Folder}
	n.Path = id + ":" + n.Path
	f.folders = append(f.folders, n)
	return entry, f.refused[n.Path]
}

func (f *fakeEngine) NewFile(_ context.Context, id string, n wire.NewFile) (wire.Entry, error) {
	f.files = append(f.files, id+":"+n.Path)
	return wire.Entry{Path: n.Path, Kind: wire.File, Size: new(int64)}, f.refused[id+":"+n.Path]
}

func (f *fakeEngine) Distrust(id string) error {
	for i, c := range f.listed {
		if c.ID == id && len(c.Certificates) > 0 {
			f.listed[i].Certificates = nil
			return nil
		}
	}
	return wire.Errorf(wire.CodeNotFound, "nobody has accepted a certificate for this connection")
}

func (f *fakeEngine) Trust(_ context.Context, id, decision string) error {
	if f.challenge == nil || id != f.challenge.ID {
		return wire.Errorf(wire.CodeNotFound, "no such challenge")
	}
	f.decision = decision
	if f.challenge.NeedsReplace() && decision != wire.DecisionReplace {
		return &wire.Error{Code: wire.CodeTrustRequired, Message: "the server key has changed",
			Details: &wire.Details{Challenge: f.challenge}}
	}
	f.challenge = nil
	if len(f.challenges) > 0 {
		f.challenge, f.challenges = f.challenges[0], f.challenges[1:]
	}
	return nil
}

// noContacts never says anything of a server. Only the screens want to hear of that.
type noContacts struct{}

func (noContacts) Subscribe(func(wire.Contact)) {}

// noEdits has no file that is open in a program. Those are tried with the real engine, see internal/acceptance.
type noEdits struct{ api.Edits }

func (noEdits) Subscribe(func(wire.Edit), func(string)) {}

func (noEdits) List(context.Context) (wire.Edits, error) { return wire.Edits{}, nil }

func startFake(t *testing.T) *fakeEngine {
	t.Helper()
	return startWith(t, &fakeJobs{})
}

// startWith is startFake with the given jobs.
func startWith(t *testing.T, all api.Jobs) *fakeEngine {
	t.Helper()
	t.Setenv("FILEBRIDGE_HOME", "")                            // that of the caller must not matter
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22") // so that no test opens the browser of the user
	f := &fakeEngine{home: t.TempDir(), listing: wire.Listing{Complete: true}}
	f.fakeDrafts = &fakeDrafts{create: f.Create}
	const token, proofKey = "fbk_test", "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	key, _ := hex.DecodeString(proofKey)
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = api.New(api.Config{
		Backend:     f,
		Transfers:   &f.queue,
		Volumes:     &f.volumes,
		Changes:     &f.changes,
		Services:    &f.services,
		Walks:       &f.walks,
		Speeds:      speedsOf{&f.speeds},
		Pauses:      &f.allPauses,
		Notices:     &f.notices,
		Contacts:    noContacts{},
		Contents:    badNames{},
		Jobs:        all,
		Edits:       noEdits{},
		Credentials: []api.Credentials{{Client: "owner", TokenHash: sha256.Sum256([]byte(token)), ProofKey: key}},
		Address:     server.Listener.Addr().String(),
		Logger:      slog.New(slog.DiscardHandler),
		Redactor:    redact.New(),
		Screens: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if f.noScreens {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}),
	})
	f.queue.calls = nil // the API has asked for the parts of the last engine
	server.Start()
	t.Cleanup(server.Close)

	dirs, err := home.Resolve(f.home)
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(dirs.Create(), dirs.WriteRuntime(wire.RuntimeFile{
		API: wire.APIVersion, URL: server.URL, Client: "owner", Token: token, ProofKey: proofKey, PID: 42,
	}))
	if err != nil {
		t.Fatal(err)
	}
	f.stopped, f.server = func() { dirs.RemoveRuntime() }, server
	return f
}

type result struct {
	code        int
	out, errOut string
}

// run runs the program with the text as standard input, which is not a terminal.
func (f *fakeEngine) run(t *testing.T, input string, args ...string) result {
	t.Helper()
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	go func() {
		io.WriteString(w, input)
		w.Close()
	}()
	return runWith(t, in, append([]string{"--home", f.home}, args...)...)
}

// noInput is standard input that is not a terminal.
func noInput(t *testing.T) *os.File {
	t.Helper()
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close() })
	return in
}

func runWith(t *testing.T, in *os.File, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	code := run(ctx, args, in, &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// contains checks an output for texts that must and, after "!", must not be in it.
func contains(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		unwanted, not := strings.CutPrefix(text, "!")
		if strings.Contains(got, unwanted) == not {
			t.Errorf("%s: %q, found or missing: %s", what, got, text)
		}
	}
}

// Somebody who begins sees what comes first, and whoever forgets something sees how the command is written.
func TestWordsForBeginners(t *testing.T) {
	f := startFake(t)
	if err := os.Mkdir(filepath.Join(f.home, "Documents"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(f.home)
	for args, want := range map[string][]string{
		"":                                 {"engine start ", "filebridge ui ", "a command is missing"},
		"ls":                               {"something is missing; the command is written like this: filebridge ls ID[:PATH]\n"},
		"ls c_1: c_2:":                     {`"c_2:" is one too many; the command is written like this: filebridge ls ID[:PATH]` + "\n"},
		"ls c_1: sftp://ada:hunter2@nas/x": {"the address is one too many; the command is written like this: filebridge ls ID[:PATH]", "!hunter2"}, // it can end in a log
		"rename c_1:a":                     {"this does not fit; the command is written like this: filebridge rename "},
		"nonsense":                         {`unknown command "nonsense"`},
		"ls Documents":                     {`no connection has the ID or the name "Documents"; for the folder or file of this computer with that name, write ` + quote("."+string(filepath.Separator)+"Documents")},
		"ls Nothing-of-that":               {`no connection has the ID or the name "Nothing-of-that"; to see all of them, use: `},
	} {
		contains(t, args, f.run(t, "", strings.Fields(args)...).errOut, append(want, "!arg(s)")...)
	}
}

func TestExitCodes(t *testing.T) {
	f := startFake(t)
	for _, test := range []struct {
		args string
		want int
	}{
		{"status", 0},
		{"--json status", 0},
		{"--help", 0},
		{"providers sftp", 0},
		{"providers nothing", 1},
		{"", 2},
		{"engine", 2},
		{"nonsense", 2},
		{"engine nonsense", 2},
		{"connections nonsense", 2},
		{"status extra", 2},
		{"ls", 2},
		{"status --nonsense", 2},
		{"init", 2},
		{"init --key-file", 2},
		{"init key", 2},
		{"connections add sftp", 2},
		{"connections add sftp --label x -o host", 2},
		{"connections add sftp --label x -o host=a -o host=b", 2},
		{"cp", 2},
		{"cp a", 2},
		{"cp a c_1: --move", 2},
		{"mv", 2},
		{"mv a", 2},
		{"mv a c_1: --force", 2},
		{"rename c_1:a", 2},
		{"rename c_1:a b c", 2},
		{"rm", 2},
		{"rm -r c_1:a", 2},
		{"mkdir", 2},
		{"trash a b", 2},
		{"trash restore", 2},
		{"trash empty --yes a b", 2},
		{"trash empty --yes --all", 2},
		{"trash empty --yes --older-than", 2},
		{"trash delete --yes", 2},
		{"trash forget", 2},
		{"trash forget --missing a b", 2},
		{"transfers restore", 2},
		{"transfers restore t_1 t_2", 2},
		{"transfers t_1 t_2", 2},
		{"transfers pause", 2},
		{"transfers clear t_1", 2},
		{"mount", 2},
		{"mount :docs", 2},
		{"mount c_1: a b", 2},
		{"mount c_1: --read-write", 2},
		{"mounts NAS", 2},
		{"mounts rm", 2},
		{"unmount", 2},
		{"unmount a b", 2},
		{"unsent retry", 2},
	} {
		r := f.run(t, "", strings.Fields(test.args)...)
		if r.code != test.want {
			t.Errorf("%q: exit code %d, want %d; %s", test.args, r.code, test.want, r.errOut)
		}
		if test.want != 0 {
			contains(t, test.args, r.errOut, "filebridge: ")
		}
	}
}

func TestNoEngine(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "with space")
	r := runWith(t, os.Stdin, "--home", folder, "status")
	if r.code != exitError {
		t.Errorf("exit code %d", r.code)
	}
	contains(t, "errors", r.errOut, "no engine is running", "the folder "+folder, "filebridge --home "+quote(folder)+" engine start")

	t.Setenv("FILEBRIDGE_HOME", folder)
	r = runWith(t, os.Stdin, "engine", "stop")
	if r.code != exitError {
		t.Errorf("exit code %d", r.code)
	}
	contains(t, "errors", r.errOut, "no engine is running", "Start it with: filebridge engine start\n")
}

func TestStatusAndStop(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "", "status")
	contains(t, "status", r.out, "1.2.3", "process 42", "ready", "Warning: not encrypted")
	f.changes.all = []wire.Change{unsentFile("w_1", wire.ChangeQueued, nil), unsentFile("w_2", wire.ChangeInterrupted, nil), unsentFile("w_3", wire.ChangeDeleted, nil)}
	want := "NOTICE: 2 files that programs have saved are only on this computer, and 1 of them needs you. See: filebridge --home " + f.home + " unsent\n" +
		"What waits is sent after the next start of the engine.\n"
	if r := f.run(t, "", "engine", "stop"); r != (result{exitOK, "The engine has stopped.\n", want}) {
		t.Errorf("stop: %+v", r)
	}
	if r := f.run(t, "", "status"); r.code != exitError {
		t.Errorf("the engine still runs: %+v", r)
	}
}

func TestProviders(t *testing.T) {
	f := startFake(t)
	if r := f.run(t, "", "providers"); r.out != "sftp  SSH/SFTP\n" {
		t.Errorf("got %q", r.out)
	}
	r := f.run(t, "", "providers", "sftp")
	contains(t, "form", r.out, "host (text, required)\n    The server.\n    A name or address.\n", "pass (password, secret)")
}

// People write the name of a service and not the one that rclone has for it.
func TestTypeThatIsNotThere(t *testing.T) {
	f := startFake(t)
	f.summaries = []wire.ProviderSummary{{Type: "drive", Title: "Google Drive"}, {Type: "google photos", Title: "Google Photos"}, {Type: "onedrive", Title: "Microsoft OneDrive"}}
	for typ, want := range map[string]string{
		"Google Drive": "unknown provider \"Google Drive\". Did you mean drive (Google Drive)? (not_found)",
		"OneDrive":     "Did you mean onedrive (Microsoft OneDrive)?",
		"Google":       "Did you mean drive (Google Drive) or " + quote("google photos") + " (Google Photos)?",
		"nextcloud":    "See all types with: filebridge --home " + f.home + " providers\n",
	} {
		for _, args := range [][]string{{"connections", "add", typ, "--label", "x", "--secret", "pass"}, {"providers", typ}} {
			r := f.run(t, "secret\n", args...)
			if r.code != exitError || f.begun != nil {
				t.Errorf("%q: %+v", args, r)
			}
			contains(t, typ, r.errOut, want)
		}
	}
}

func TestJSONIsUnchanged(t *testing.T) {
	f := startFake(t)
	f.listing.Entries = []wire.Entry{{Name: "a\x1b<b", Path: "a\x1b<b", Kind: wire.File}}
	r := f.run(t, "", "ls", "c_1", "--json")
	want := `{"entries":[{"name":"a\u001b\u003cb","path":"a\u001b\u003cb","kind":"file","size":null,"mtime":null}],"complete":true,"warnings":[],"next":null}` + "\n"
	if r.code != exitOK || r.out != want {
		t.Errorf("got  %d %q\nwant %q", r.code, r.out, want)
	}

	f.listing.Complete = false
	if r := f.run(t, "", "ls", "c_1", "--json"); r.code != exitError || !strings.Contains(r.out, `"complete":false`) {
		t.Errorf("incomplete: %+v", r)
	}

	r = f.run(t, "", "--json", "providers", "nothing")
	if want := `{"error":{"code":"not_found","message":"unknown provider \"nothing\"","retryable":false}}` + "\n"; r.code != exitError || r.out != want {
		t.Errorf("error: got %+v, want %q", r, want)
	}
}

func TestList(t *testing.T) {
	f := startFake(t)
	size := int64(1234)
	changed := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	f.listing.Entries = []wire.Entry{
		{Name: "docs", Kind: wire.Folder, MTime: &changed},
		{Name: "şöför.txt", Kind: wire.File, Size: &size, MTime: &changed},
		{Name: "report\x1b]0;owned\a\r\n\u009b\u202egpj.exe\xff", Kind: wire.File},
		{Name: "latest", Kind: wire.Link},
	}
	r := f.run(t, "", "ls", "c_1:a b:c")
	local := changed.Local().Format("2006-01-02 15:04:05")
	want := "             -  " + local + "  docs/\n" +
		"          1234  " + local + "  şöför.txt\n" +
		"             -  -                    report\\x1b]0;owned\\x07\\x0d\\x0a\\u009b\\u202egpj.exe\ufffd\n" +
		"          link  -                    latest\n"
	if r.code != exitOK || r.out != want {
		t.Errorf("got  %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	if f.path != "a b:c" {
		t.Errorf("listed %q", f.path)
	}

	f.listing.Complete, f.listing.Warnings = false, []string{"cannot read \x1b[31mx"}
	r = f.run(t, "", "ls", "c_1")
	if r.code != exitError || r.out != want {
		t.Errorf("an incomplete listing: exit code %d, output %q", r.code, r.out)
	}
	contains(t, "errors", r.errOut, `Warning: cannot read \x1b[31mx`, "could not be read completely")
}

func TestConnections(t *testing.T) {
	f := startFake(t)
	for _, args := range [][]string{{"connections"}, {"connections", "list"}} {
		r := f.run(t, "", args...)
		if want := "ID   TYPE  ROOT  LABEL\nc_1  sftp  /srv  evil\\x1b[2J\\u202e\n"; r.out != want {
			t.Errorf("%v: got %q, want %q", args, r.out, want)
		}
	}
	if r := f.run(t, "", "connections", "rm", "c_1"); r.code != exitOK || f.deleted != "c_1" || f.forced || r.out != "Removed.\n" {
		t.Errorf("rm: %+v, deleted %q, forced %t", r, f.deleted, f.forced)
	}
	if r := f.run(t, "", "connections", "rm", "--force", "c_1"); r.code != exitOK || !f.forced {
		t.Errorf("rm --force: %+v, forced %t", r, f.forced)
	}
	f.noDelete = wire.Errorf(wire.CodeInUse, "something is in its trash.")
	contains(t, "rm", f.run(t, "", "connections", "rm", "c_1").errOut, "in its trash. To remove", "use: filebridge --home "+f.home+" connections rm --force c_1\n")
	if r := f.run(t, "", "connections", "check", "c_1"); r.code != exitOK {
		t.Errorf("check: %+v", r)
	}
	f.listing = wire.Listing{Warnings: []string{"cannot read x"}}
	r := f.run(t, "", "connections", "check", "c_1")
	if r.code != exitOK || r.out != "The connection works.\n" {
		t.Errorf("incomplete check: %+v", r)
	}
	contains(t, "check", r.errOut, "Warning: cannot read x")
}

func TestAddConnection(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "first, secret\r\nsecond=secret", "connections", "add", "sftp", "--label", "NAS", "--root", "/srv",
		"-o", "host=a,b=c", "--secret", "pass", "--secret", "key_file_pass")
	if r.code != exitOK {
		t.Fatalf("got %+v", r)
	}
	n := f.created
	if n.Label != "NAS" || n.Type != "sftp" || n.Root != "/srv" || len(n.Options) != 3 ||
		n.Options["host"] != "a,b=c" || n.Options["pass"] != "first, secret" || n.Options["key_file_pass"] != "second=secret" {
		t.Errorf("sent %+v", *n)
	}
	contains(t, "output", r.out+r.errOut, "c_new", "connections check c_new", "!secret")

	f.created = nil
	r = f.run(t, "", "connections", "add", "sftp", "--label", "NAS", "-o", "pass=hunter2")
	if r.code != exitUsage || f.created != nil {
		t.Errorf("a secret argument: %+v", r)
	}
	contains(t, "errors", r.errOut, "--secret pass", "!hunter2")

	r = f.run(t, "\n", "connections", "add", "sftp", "--label", "NAS", "--secret", "pass")
	if r.code != exitError || f.created != nil {
		t.Errorf("an empty secret: %+v", r)
	}

	r = f.run(t, "", "connections", "add", "sftp", "--label", "NAS")
	if r.code != exitError {
		t.Errorf("a refused connection: %+v", r)
	}
	contains(t, "errors", r.errOut, "a value is required (option_invalid)", "This is about the option: host")
}

func TestChangeConnection(t *testing.T) {
	f := startFake(t)
	r := f.run(t, "new secret\n", "connections", "change", "c_1", "-o", "user=me", "--secret", "pass")
	if want := map[string]string{"user": "me", "pass": "new secret"}; r.code != exitOK || !maps.Equal(f.changed, want) {
		t.Errorf("got %+v, changed %q", r, f.changed)
	}
	contains(t, "output", r.out+r.errOut, "Changed c_1 (NAS)", "connections check c_1", "!new secret")

	// A key that has no passphrase any more. Without a line, it is not clear that somebody means that.
	r = f.run(t, "\n", "connections", "change", "c_1", "--secret", "key_file_pass")
	if want := map[string]string{"key_file_pass": ""}; r.code != exitOK || !maps.Equal(f.changed, want) {
		t.Errorf("got %+v, changed %q", r, f.changed)
	}
	f.changed = nil
	for input, name := range map[string]string{"": "key_file_pass", "\n": "pass"} {
		if r := f.run(t, input, "connections", "change", "c_1", "--secret", name); r.code != exitError || f.changed != nil || !strings.Contains(r.errOut, "no value for "+name) {
			t.Errorf("%s: %+v, changed %q", name, r, f.changed)
		}
	}

	for _, args := range [][]string{{}, {"-o", "pass=hunter2"}, {"-o", "user"}} {
		if r := f.run(t, "", append([]string{"connections", "change", "c_1"}, args...)...); r.code != exitUsage || f.changed != nil || strings.Contains(r.errOut, "hunter2") {
			t.Errorf("%q: %+v, changed %q", args, r, f.changed)
		}
	}
}

// Without a terminal nobody is asked. The answer is a second command.
func TestTrustInScripts(t *testing.T) {
	f := startFake(t)
	f.challenge = &wire.Challenge{ID: "ch1", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey}
	r := f.run(t, "yes\n", "ls", "c_1")
	if r.code != exitError || f.decision != "" {
		t.Errorf("got %+v, decision %q", r, f.decision)
	}
	contains(t, "errors", r.errOut, "nas.example:22", "ssh-ed25519", newKey, "trust ch1\n")
	if r := f.run(t, "", "trust", "ch1"); r.code != exitOK || f.decision != wire.DecisionAccept {
		t.Errorf("trust: %+v, decision %q", r, f.decision)
	}

	f.challenge = &wire.Challenge{ID: "ch2", Address: "nas.example:22", KeyType: "ssh-ed25519", Fingerprint: newKey, OldFingerprint: oldKey}
	r = f.run(t, "", "ls", "c_1", "--json")
	contains(t, "answer", r.out, `"code":"trust_required"`, `"id":"ch2"`)
	r = f.run(t, "", "trust", "ch2")
	if r.code != exitError {
		t.Errorf("a changed key was accepted: %+v", r)
	}
	contains(t, "errors", r.errOut, "CHANGED", oldKey, newKey, "trust ch2 --replace")
	if r := f.run(t, "", "trust", "ch2", "--replace"); r.code != exitOK || f.decision != wire.DecisionReplace {
		t.Errorf("trust --replace: %+v, decision %q", r, f.decision)
	}
}

func TestEscape(t *testing.T) {
	for in, want := range map[string]string{
		"": "",
		"plain ğüşiöç 日本 👩\u200d💻 \\x1b": "plain ğüşiöç 日本 👩\u200d💻 \\x1b",
		"tab\tdel\x7f":              `tab\x09del\x7f`,
		"\u0085\u061c\u200e\u2066x": `\u0085\u061c\u200e\u2066x`,
		"line\u2028end":             `line\u2028end`,
		"bad\xff\xfe":               `bad\xff\xfe`,
		"real \ufffd":               "real \ufffd",
	} {
		if got := escape(in); got != want {
			t.Errorf("escape(%q) = %q, want %q", in, got, want)
		}
	}
}
