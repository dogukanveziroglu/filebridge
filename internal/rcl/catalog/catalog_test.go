package catalog

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
)

func TestProviders(t *testing.T) {
	providers := Catalog{}.Providers()
	if len(providers) != 70 {
		t.Errorf("got %d providers, want 70 (71 in the registry, one is an alias)", len(providers))
	}
	types := map[string]bool{}
	for i, p := range providers {
		if p.Type == "" || p.Title == "" || len(p.Title) > 120 {
			t.Errorf("bad summary %+v", p)
		}
		if types[p.Type] {
			t.Errorf("%s is listed twice", p.Type)
		}
		types[p.Type] = true
		if i > 0 && strings.ToLower(providers[i-1].Title) > strings.ToLower(p.Title) {
			t.Errorf("%q comes after %q", p.Title, providers[i-1].Title)
		}
	}
	if types["tardigrade"] {
		t.Error("a hidden provider is listed")
	}
}

// TestSchema covers acceptance criterion 7: every visible backend converts to a
// schema in which each field has a known kind.
func TestSchema(t *testing.T) {
	kinds := []wire.Kind{
		wire.KindText, wire.KindPassword, wire.KindBool, wire.KindInt, wire.KindFloat, wire.KindSize,
		wire.KindDuration, wire.KindTime, wire.KindTristate, wire.KindList, wire.KindChoice,
		wire.KindMultiChoice, wire.KindEncoding, wire.KindConnectionRef,
	}
	seen := map[wire.Kind]bool{}
	for _, summary := range (Catalog{}).Providers() {
		p, err := Catalog{}.Provider(summary.Type)
		if err != nil {
			t.Errorf("%s: %v", summary.Type, err)
			continue
		}
		ri := fs.MustFind(summary.Type)
		if p.Type != summary.Type || p.Title != summary.Title || len(p.Fields) != len(ri.Options) {
			t.Errorf("%s: got type %q, title %q and %d fields", summary.Type, p.Type, p.Title, len(p.Fields))
			continue
		}
		for i, f := range p.Fields {
			name := p.Type + "." + f.Name
			seen[f.Kind] = true
			if !slices.Contains(kinds, f.Kind) {
				t.Errorf("%s has the unknown kind %q", name, f.Kind)
			}
			if typ := ri.Options[i].Type(); f.Kind == wire.KindText && typ != "string" {
				t.Errorf("%s: nothing is known about the option type %s", name, typ)
			}
			choice := f.Kind == wire.KindChoice || f.Kind == wire.KindMultiChoice
			if (choice || f.OnlyChoices) && (len(f.Choices) == 0 || !f.OnlyChoices) {
				t.Errorf("%s has kind %s, %d choices and only_choices %v", name, f.Kind, len(f.Choices), f.OnlyChoices)
			}
			if f.Class == string(policy.Secret) && f.Default != "" {
				t.Errorf("%s is a secret with the default %q", name, f.Default)
			}
			if f.Class == string(policy.Denied) || f.Class == "" {
				t.Errorf("%s has the class %q", name, f.Class)
			}
			if f.Required && f.Default != "" {
				t.Errorf("%s is required and has a default", name)
			}
		}
	}
	for _, kind := range kinds {
		if !seen[kind] {
			t.Errorf("no field has the kind %s", kind)
		}
	}
}

func TestProviderNotFound(t *testing.T) {
	// gcs is only a prefix, tardigrade a hidden alias.
	for _, typ := range []string{"", "nothing", "gcs", "tardigrade", "SFTP"} {
		_, err := Catalog{}.Provider(typ)
		if err == nil || wire.CodeOf(err) != wire.CodeNotFound {
			t.Errorf("Provider(%q): %v", typ, err)
		}
	}
}

func TestNamed(t *testing.T) {
	for typ, want := range map[string]string{
		"sftp":                 "sftp",
		"google cloud storage": "google cloud storage",
		"gcs":                  "google cloud storage", // its prefix
		"googlecloudstorage":   "google cloud storage", // its file name
		"tardigrade":           "storj",                // an old name
		"amazon cloud drive":   "",
		"":                     "",
	} {
		if got, ok := (Catalog{}).Named(typ); got != want || ok != (want != "") {
			t.Errorf("Named(%q) = %q, %v, want %q", typ, got, ok, want)
		}
	}
}

// The form says what a command for the server can do.
func TestCommandsForTheServerHaveAWarning(t *testing.T) {
	p, err := Catalog{}.Provider("sftp")
	if err != nil {
		t.Fatal(err)
	}
	warned := 0
	for _, f := range p.Fields {
		if strings.Contains(f.Help, "The server runs this command") {
			warned++
		} else if f.Name == "server_command" {
			t.Error("server_command has no warning")
		}
	}
	if warned != 8 {
		t.Errorf("%d fields have the warning, want 8", warned)
	}
}

// Whoever believes that filebridge cannot use the format of ssh-keygen makes another key for nothing.
func TestHelpOfThePassphrase(t *testing.T) {
	p, err := Catalog{}.Provider("sftp")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(p.Fields, func(f wire.Field) bool { return f.Name == "key_file_pass" })
	if want := "The passphrase to decrypt the PEM-encoded private key file."; i < 0 || p.Fields[i].Help != want {
		t.Errorf("got field %d, want the help %q in %+v", i, want, p.Fields)
	}
}

func TestFields(t *testing.T) {
	find := func(typ, name string) []wire.Field {
		p, err := Catalog{}.Provider(typ)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(p.Fields, func(f wire.Field) bool { return f.Name != name })
	}

	passwords := find("koofr", "password")
	var filters []string
	for _, f := range passwords {
		filters = append(filters, f.Provider)
		if f.Kind != wire.KindPassword || f.Class != string(policy.Secret) || !f.Required {
			t.Errorf("koofr.password: %+v", f)
		}
	}
	if !slices.Equal(filters, []string{"koofr", "digistorage", "other"}) {
		t.Errorf("koofr.password has the filters %q", filters)
	}

	if f := find("oracleobjectstorage", "compartment")[0]; f.Provider != "!no_auth" {
		t.Errorf("oracleobjectstorage.compartment has the filter %q", f.Provider)
	}
	if f := find("ftp", "port")[0]; f.Kind != wire.KindInt || f.Default != "21" || f.Required {
		t.Errorf("ftp.port: %+v", f)
	}
	if f := find("s3", "secret_access_key")[0]; f.Kind != wire.KindPassword {
		t.Errorf("s3.secret_access_key has the kind %s", f.Kind)
	}
	if f := find("archive", "remote")[0]; f.Kind != wire.KindConnectionRef || !f.Required {
		t.Errorf("archive.remote: %+v", f)
	}
	if f := find("local", "time_type")[0]; f.Kind != wire.KindChoice || len(f.Choices) != 4 || !f.OnlyChoices {
		t.Errorf("local.time_type: %+v", f)
	}
	if f := find("mega", "session_id")[0]; !f.Advanced || f.Class != string(policy.Secret) {
		t.Errorf("mega.session_id: %+v", f)
	}
	owner := find("drive", "metadata_owner")[0]
	var values []string
	for _, c := range owner.Choices {
		values = append(values, c.Value)
	}
	if owner.Kind != wire.KindMultiChoice || !slices.Equal(values, []string{"off", "read", "write", "failok"}) {
		t.Errorf("drive.metadata_owner has the kind %s and the choices %q", owner.Kind, values)
	}
}

func TestUnknownOptionTypeIsText(t *testing.T) {
	type newType struct{}
	if k := kind("x", &fs.Option{Name: "x", Default: newType{}}, policy.Plain); k != wire.KindText {
		t.Errorf("got %s", k)
	}
}

// TestValidateRefuses covers acceptance criterion 8 except for setup_required, which
// needs rclone's own set-up.
func TestValidateRefuses(t *testing.T) {
	const denied, invalid = wire.CodeOptionDenied, wire.CodeOptionInvalid
	type opts = map[string]string
	sftp := func(name, value string) opts { return opts{"host": "example.com", name: value} }
	tests := []struct {
		name    string
		typ     string
		options opts
		code    wire.Code
		field   string
	}{
		{"unknown type", "nothing", nil, wire.CodeNotFound, "type"},
		{"alias of a type", "tardigrade", nil, wire.CodeNotFound, "type"},
		{"unknown option", "sftp", sftp("hots", "x"), invalid, "hots"},
		{"the type as an option", "sftp", sftp("type", "local"), invalid, "type"},

		{"not a number", "sftp", sftp("port", "ssh"), invalid, "port"},
		{"trailing garbage", "sftp", sftp("port", "22 23"), invalid, "port"},
		{"not a switch", "sftp", sftp("disable_hashcheck", "maybe"), invalid, "disable_hashcheck"},
		{"not a size", "sftp", sftp("chunk_size", "big"), invalid, "chunk_size"},
		{"not a duration", "sftp", sftp("idle_timeout", "soon"), invalid, "idle_timeout"},
		{"not a list", "http", opts{"url": "https://example.com", "headers": `a"b,"`}, invalid, "headers"},
		{"not an encoding", "local", opts{"encoding": "Nothing"}, invalid, "encoding"},
		{"not a choice", "local", opts{"time_type": "now"}, invalid, "time_type"},
		{"not one of the only choices", "azureblob", opts{"account": "a", "delete_snapshots": "all"}, invalid, "delete_snapshots"},
		{"not a tristate", "s3", opts{"list_url_encode": "2"}, invalid, "list_url_encode"},
		{"not a bit", "drive", opts{"metadata_owner": "read,sing"}, invalid, "metadata_owner"},
		{"not a time", "s3", opts{"version_at": "teatime"}, invalid, "version_at"},
		{"not an address", "webdav", opts{"url": "https://"}, invalid, "url"},

		{"missing host", "sftp", nil, invalid, "host"},
		{"empty host", "sftp", opts{"host": ""}, invalid, "host"},
		{"missing for this variant", "koofr", opts{"provider": "other", "user": "u", "password": "p"}, invalid, "endpoint"},
		{"missing drive of kDrive", "kdrive", nil, invalid, "drive_id"},
		{"missing region of Zoho", "zoho", nil, invalid, "region"},
		{"region of somebody else", "zoho", opts{"region": "eu.evil.example"}, invalid, "region"},
		{"names that rclone cannot write", "crypt", opts{"password": "p", "filename_encryption": "on"}, invalid, "filename_encryption"},
		{"letters that rclone does not have", "crypt", opts{"password": "p", "filename_encoding": "hex"}, invalid, "filename_encoding"},
		{"no password", "crypt", nil, invalid, "password"},
		{"sign-in page without a scheme", "dropbox", opts{"auth_url": "evil.example/authorize"}, invalid, "auth_url"},
		{"variant not chosen", "koofr", opts{"user": "u", "password": "p"}, invalid, "provider"},
		{"missing reference rclone does not ask for", "archive", nil, invalid, "remote"},

		{"reference", "crypt", opts{"remote": "c_x:", "password": "p"}, denied, "remote"},
		{"reference to a local path", "alias", opts{"remote": "/"}, denied, "remote"},
		{"references", "union", opts{"upstreams": "a: b:"}, denied, "upstreams"},
		{"exec", "sftp", sftp("ssh", "ssh user@example.com"), denied, "ssh"},
		{"exec switch", "s3", opts{"env_auth": "true"}, denied, "env_auth"},
		{"exec file", "s3", opts{"shared_credentials_file": "/tmp/x"}, denied, "shared_credentials_file"},
		{"weakens", "ftp", opts{"host": "example.com", "explicit_tls": "true", "no_check_certificate": "true"}, denied, "no_check_certificate"},
		{"managed", "sftp", sftp("known_hosts_file", "none"), denied, "known_hosts_file"},
		{"zeros in the place of damage", "crypt", opts{"password": "p", "pass_bad_blocks": "true"}, denied, "pass_bad_blocks"},
		{"names in the log", "crypt", opts{"password": "p", "show_mapping": "true"}, denied, "show_mapping"},
		{"managed and off", "sftp", sftp("pin_host_key", "false"), denied, "pin_host_key"},
		{"global", "sftp", sftp("global.password_command", "x"), denied, "global.password_command"},
		{"override", "webdav", opts{"url": "https://example.com", "override.no_check_certificate": "true"}, denied, "override.no_check_certificate"},
		{"override of nothing", "sftp", sftp("override.nonsense", ""), denied, "override.nonsense"},

		{"ftp without TLS", "ftp", opts{"host": "example.com"}, denied, "explicit_tls"},
		{"http address", "webdav", opts{"url": "http://example.com"}, denied, "url"},
		{"http endpoint", "s3", opts{"provider": "Other", "endpoint": "http://example.com"}, denied, "endpoint"},
		{"http token address", "drive", opts{"token_url": "http://example.com"}, denied, "token_url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Catalog{}.Validate(tt.typ, tt.options)
			var e *wire.Error
			if !errors.As(err, &e) {
				t.Fatalf("got %v, want %s", err, tt.code)
			}
			if e.Code != tt.code || e.Details == nil || e.Details.Field != tt.field {
				t.Errorf("got %v %+v, want %s for %s", err, e.Details, tt.code, tt.field)
			}
		})
	}
}

func TestValidateAccepts(t *testing.T) {
	type opts = map[string]string
	tests := []struct {
		typ     string
		options opts
	}{
		{"local", nil},
		{"memory", opts{}},
		{"crypt", opts{"password": "p"}}, // what it is built on is no option
		{"crypt", opts{"password": "p", "password2": "q", "filename_encryption": "obfuscate", "directory_name_encryption": "false", "filename_encoding": "base32768", "suffix": "none"}},
		{"drive", nil}, // rclone asks for the sign-in later
		{"sftp", opts{"host": "example.com", "port": "2222", "pass": "p", "key_file": "~/key", "socks_proxy": "u:p@proxy:1080"}},
		{"sftp", opts{"host": "example.com", "port": "", "ssh": "", "description": "at home"}},
		{"ftp", opts{"host": "example.com", "explicit_tls": "true", "no_check_certificate": "false"}},
		{"ftp", opts{"host": "127.0.0.1"}},
		{"webdav", opts{"url": "https://user:pass@example.com/dav", "vendor": "other"}},
		{"http", opts{"url": "http://localhost:8080", "headers": `Cookie,"a=b, c=d"`}},
		{"s3", opts{"provider": "Minio", "endpoint": "192.0.2.5:9000", "env_auth": "false", "chunk_size": "16Mi"}},
		{"koofr", opts{"provider": "koofr", "user": "u", "password": "p"}},
		{"koofr", opts{"endpoint": "https://example.com", "user": "u", "password": "p"}},
		{"smb", opts{"host": "example.com"}},
		{"sia", opts{"api_password": "p"}}, // the default address is on loopback
		{"mega", opts{"user": "u", "pass": "p"}},
		{"kdrive", opts{"drive_id": "7"}},
		{"hdfs", opts{"namenode": "localhost:8020"}},
		{"onedrive", opts{"access_scopes": "Files.Read offline_access", "metadata_permissions": "read,write"}},
	}
	for _, tt := range tests {
		if err := (Catalog{}).Validate(tt.typ, tt.options); err != nil {
			t.Errorf("%s %v: %v", tt.typ, tt.options, err)
		}
	}
}

// The policy has a list of its own, because it does not know rclone.
func TestRegionsOfZoho(t *testing.T) {
	p, err := Catalog{}.Provider("zoho")
	if err != nil {
		t.Fatal(err)
	}
	region := p.Fields[slices.IndexFunc(p.Fields, func(f wire.Field) bool { return f.Name == "region" })]
	if !region.Required || !region.OnlyChoices || region.Kind != wire.KindChoice || len(region.Choices) < 6 {
		t.Errorf("%+v", region)
	}
	for _, c := range region.Choices {
		if err := (Catalog{}).Validate("zoho", map[string]string{"region": c.Value}); err != nil {
			t.Errorf("%s: %v", c.Value, err)
		}
	}
}

func TestValidateDoesNotRepeatSecrets(t *testing.T) {
	tests := []struct {
		typ     string
		options map[string]string
	}{
		{"webdav", map[string]string{"url": "https://example.com", "headers": `hunter2"x,"`}},
		{"webdav", map[string]string{"url": "http://user:hunter2@example.com"}},
		{"webdav", map[string]string{"url": "https://user:hunter2%zz@example.com"}},
		{"azureblob", map[string]string{"sas_url": "http://example.com/?sig=hunter2"}},
		{"s3", map[string]string{"provider": "Other", "session_token": "hunter2", "endpoint": "gopher://hunter2"}},
	}
	for _, tt := range tests {
		err := Catalog{}.Validate(tt.typ, tt.options)
		if err == nil {
			t.Errorf("%s %v was accepted", tt.typ, tt.options)
		}
		for ; err != nil; err = errors.Unwrap(err) {
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s: the error repeats the value: %v", tt.typ, err)
			}
		}
	}
}

// TestRegistryUntouched makes sure that validation leaves no value behind.
func TestRegistryUntouched(t *testing.T) {
	if err := (Catalog{}).Validate("sftp", map[string]string{"host": "example.com", "port": "2222"}); err != nil {
		t.Fatal(err)
	}
	if o := fs.MustFind("sftp").Options.Get("port"); o.Value != nil || o.String() != "22" {
		t.Errorf("sftp.port is now %v", o)
	}
}
