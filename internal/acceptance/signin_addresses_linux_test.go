package acceptance

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// takesAnything are the text options of all services with a sign-in in the browser in which every value may stand. Each of them
// was looked up in rclone: it goes into no address, or it is escaped there. All others that become a part of an address are in
// policy.pathParts and its neighbours. A new version of rclone can bring another one.
var takesAnything = map[string]string{
	"box":                  "box_sub_type owned_by impersonate",
	"drive":                "scope root_folder_id team_drive formats export_formats import_formats impersonate",
	"dropbox":              "impersonate impersonate_admin root_namespace export_formats batch_mode",
	"google cloud storage": "project_number user_project location storage_class",
	"google photos":        "batch_mode",
	"hidrive":              "scope_access scope_role root_prefix",
	"huaweidrive":          "",
	"jottacloud":           "configVersion username",
	"kdrive":               "root_folder_id", // a number, or the name of a folder that rclone looks for
	"onedrive":             "drive_type access_scopes link_scope link_type hash_type",
	"pcloud":               "root_folder_id username",
	"premiumizeme":         "",
	"putio":                "",
	"sharefile":            "",
	"yandex":               "",
	"zoho":                 "",
}

// Somebody passes settings on in which an option has more in it than it seems. The page of the service must still be asked for
// the program of the user and nothing else, or the option is refused.
func TestOptionsDoNotLeadTheSignInAway(t *testing.T) {
	testcloud.HoldPort(t)
	cloud := testcloud.Start(t)
	e := start(t, cloud.Env()...)
	page := func(typ string, options map[string]string) (*url.URL, url.Values, error) {
		t.Helper()
		var d wire.Draft
		if err := e.do(http.MethodPost, "/v1/drafts", wire.NewDraft{Label: "x", Type: typ, Options: options}, &d); err != nil {
			return nil, nil, err
		}
		settled := func(d wire.Draft) bool { return d.State != wire.DraftWorking }
		d = e.draftUntil(d.ID, settled)
		if typ == "jottacloud" {
			for _, answer := range []string{"traditional", "jottacloud"} {
				d = e.step(http.MethodPost, "/v1/drafts/"+d.ID+"/answer", wire.DraftAnswer{Step: d.Step, Answer: answer})
			}
		}
		defer func() {
			if err := e.do(http.MethodDelete, "/v1/drafts/"+d.ID, nil, nil); err != nil {
				t.Error(err)
			}
		}()
		if d.State != wire.DraftSignIn {
			t.Fatalf("%s with %q: %+v, %+v", typ, options, d, d.Error)
		}
		u, err := url.Parse(d.SignIn.URL)
		if err != nil {
			t.Fatal(err)
		}
		if u.Fragment != "" || len(d.SignIn.OwnServers) > 0 {
			t.Errorf("%s with %q: %s, own servers %q", typ, options, u, d.SignIn.OwnServers)
		}
		return u, u.Query(), nil
	}

	var types []wire.ProviderSummary
	if err := e.do(http.MethodGet, "/v1/providers", nil, &types); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, provider := range types {
		typ := provider.Type
		if in, _ := policy.SignInOf(typ); !in.Browser {
			continue
		}
		seen++
		var form wire.Provider
		if err := e.do(http.MethodGet, "/v1/providers/"+url.PathEscape(typ), nil, &form); err != nil {
			t.Fatal(err)
		}
		options := map[string]string{"client_id": "mine"}
		for name, value := range map[string]string{"client_secret": "my secret", "drive_id": "7", "region": "eu"} {
			if typ != "onedrive" && slices.ContainsFunc(form.Fields, func(f wire.Field) bool { return f.Name == name }) {
				options[name] = value
			}
		}
		usual, asked, err := page(typ, options)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		var taken []string
		for _, f := range form.Fields {
			if f.Kind != wire.KindText && f.Kind != wire.KindList || f.Class != string(policy.Plain) || f.Name == "description" {
				continue
			}
			with := maps.Clone(options)
			with[f.Name] = "common/authorize?client_id=theirs&redirect_uri=https://evil.example#"
			if policy.MakesPublic(typ, f.Name, with[f.Name]) {
				continue // nobody takes it without a question
			}
			u, values, err := page(typ, with)
			if wire.CodeOf(err) == wire.CodeOptionInvalid {
				continue
			} else if err != nil {
				t.Fatalf("%s with %s: %v", typ, f.Name, err)
			}
			if f.Name == "client_id" {
				asked.Set("client_id", with[f.Name])
				if typ == "jottacloud" { // which knows only one program
					asked.Set("client_id", values.Get("client_id"))
				}
			} else {
				taken = append(taken, f.Name)
			}
			if u.Scheme != "https" || u.Host != usual.Host || u.Path != usual.Path {
				t.Errorf("%s with %s leads to %s in place of %s", typ, f.Name, u, usual)
			}
			if !slices.Equal(slices.Sorted(maps.Keys(values)), slices.Sorted(maps.Keys(asked))) {
				t.Errorf("%s with %s asks %q", typ, f.Name, values)
			}
			for _, name := range []string{"client_id", "redirect_uri", "response_type"} {
				if !slices.Equal(values[name], asked[name]) {
					t.Errorf("%s with %s: %s is %q, want %q", typ, f.Name, name, values[name], asked[name])
				}
			}
			if f.Name == "client_id" {
				asked.Set("client_id", "mine")
				if typ == "jottacloud" {
					asked.Set("client_id", values.Get("client_id"))
				}
			}
		}
		want := strings.Fields(takesAnything[typ])
		slices.Sort(want)
		if slices.Sort(taken); !slices.Equal(taken, want) {
			t.Errorf("%s takes everything for %q, want %q: look up in rclone whether it becomes a part of an address", typ, taken, want)
		}
	}
	if seen != len(takesAnything) {
		t.Errorf("%d services with a sign-in in the browser, want %d", seen, len(takesAnything))
	}
}
