//go:build unix

package engine

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Everything in the engine that names a place in a connection is named when somebody leads it somewhere else, and nobody can begin
// something new between the look at that and the save.
func TestWhatDependsOnAConnection(t *testing.T) {
	n := newShownNAS(t)
	if err := n.store.Add(store.Connection{ID: "c_behind", Label: "Attic", Type: "sftp", Options: map[string]string{"host": "attic", "jump": "c_nas"}}); err != nil {
		t.Fatal(err)
	}
	deleted, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Operation: wire.OperationDelete, Sources: []wire.Source{{Location: wire.Location{Connection: "c_nas", Path: "docs/a.txt"}, Kind: wire.File}}})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); deleted.State != wire.TransferFinished; time.Sleep(10 * time.Millisecond) {
		if deleted, err = n.Transfers().Get(t.Context(), deleted.ID); err != nil || time.Now().After(deadline) {
			t.Fatalf("got %+v, %v", deleted, err)
		}
	}
	err = n.db.Write(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO links (id, connection, account, path, kind, follows, removable, ends, created_at, unclear) VALUES ('l_1', 'c_nas', '', 'docs/more/b.txt', 'file', 0, 0, ?, 0, 0)",
			time.Now().Add(time.Hour).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO edits (id, connection, path, stage, read_only, file, encrypted, created_at, used_at)
			VALUES ('e_1', 'c_nas', 'docs/a.txt', 'open', 0, 'a', 0, 0, 0), ('e_2', 'c_nas', 'docs/b.txt', 'ended', 0, 'b', 0, 0, 0)`); err != nil {
			return err
		}
		for _, name := range []string{"new.txt", "deleted.txt"} {
			c, err := changes.Begin(tx, changes.New{Volume: "v_gone", At: wire.Location{Connection: "c_nas", Path: "docs/" + name}, File: name, Empty: true})
			if err != nil {
				return err
			}
			if name == "deleted.txt" { // before the server had it, so nobody else has it, and people can put it back
				now := time.Now()
				if _, err := changes.Whole(tx, c.N, changes.Version{N: c.Next, MTime: now}, now.Add(-time.Hour)); err != nil {
					return err
				}
				if _, isKept, err := changes.Remove(tx, c.N, 0, now); err != nil || !isKept {
					return fmt.Errorf("the deleted file: %t, %w", isKept, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	change := wire.ConnectionChange{Root: new("/")}
	_, err = n.Update(t.Context(), "c_nas", change)
	e, _ := err.(*wire.Error)
	if e == nil || e.Code != wire.CodeInUse || !e.Details.SameFiles || *e.Details.Uses != (wire.Uses{InTrash: 1, Links: 1, Edits: 1, Unsent: 2}) ||
		len(e.Details.Volumes) != 1 || e.Details.Volumes[0] != n.volume.ID || len(e.Details.Connections) != 1 || e.Details.Connections[0] != "c_behind" {
		t.Fatalf("got %v, %+v", err, e)
	}

	// A transfer that comes while the change is saved waits for it.
	waited := make(chan error, 1)
	alone := n.Service.Alone
	n.Service.Alone = func(id string, save func([]string) error) error {
		return alone(id, func(volumes []string) error {
			go func() {
				_, err := n.Transfers().Create(t.Context(), wire.NewTransfer{Sources: wire.Sources(wire.Location{Connection: "c_nas", Path: "docs/more"}), Target: &wire.Location{Connection: wire.LocalID, Path: n.here("").Path}})
				waited <- err
			}()
			select {
			case err := <-waited:
				t.Errorf("a transfer began during the save: %v", err)
				waited <- err
			case <-time.After(100 * time.Millisecond):
			}
			return save(volumes)
		})
	}
	change.SameFiles, change.Start = true, new("docs")
	c, err := n.Update(t.Context(), "c_nas", change)
	if err != nil || c.Root != "/" || c.Start != "docs" {
		t.Fatalf("got %+v, %v", c, err)
	}
	if err := <-waited; err != nil {
		t.Error(err)
	}
	// The folder of this computer goes on at once.
	if listing, err := n.Files(t.Context(), wire.LocalID, n.here("filebridge/NAS").Path); err != nil || len(listing.Entries) == 0 {
		t.Errorf("the volume shows %+v, %v", listing, err)
	}
}

// These are the rules with the real options of rclone.
func TestChangesOfRealProviders(t *testing.T) {
	n := newShownNAS(t)
	type options = map[string]string
	azure := "BlobEndpoint=https://acme.blob.core.windows.net;SharedAccessSignature=sig=one"
	for name, test := range map[string]struct {
		typ           string
		saved, change options
		code          wire.Code
		field         string
		want          options // the whole result
	}{
		"the size of a part needs no sign-in": {"dropbox", options{"token": "{}"}, options{"chunk_size": "8Mi"}, "", "", options{"token": "{}", "chunk_size": "8Mi"}},
		"the scope needs one":                 {"drive", options{"token": "{}"}, options{"scope": "drive"}, wire.CodeSetupRequired, "scope", nil},
		"another region of Zoho needs one":    {"zoho", options{"token": "{}", "region": "eu"}, options{"region": "com"}, wire.CodeSetupRequired, "region", nil},
		"but not with a key of the service":   {"drive", options{"service_account_file": "/key.json", "scope": "drive.readonly"}, options{"scope": "drive"}, "", "", options{"service_account_file": "/key.json", "scope": "drive"}},
		"a session of another user":           {"mega", options{"user": "a", "pass": "x", "session_id": "s", "master_key": "m"}, options{"user": "b"}, "", "", options{"user": "b", "pass": "x"}},
		"another account of FileFabric": {"filefabric", options{"url": "https://a.example", "permanent_token": "x", "token": "s", "token_expiry": "2030-01-01T00:00:00Z", "version": "1"},
			options{"permanent_token": "y"}, "", "", options{"url": "https://a.example", "permanent_token": "y"}},
		"another account of Shade": {"shade", options{"drive_id": "d", "api_key": "x", "token": "s", "token_expiry": "2030-01-01T00:00:00Z"}, options{"api_key": "y"}, "", "",
			options{"drive_id": "d", "api_key": "y"}},
		"a key of the service, and a server for the token": {"google cloud storage", options{"token": "{}", "anonymous": "true"}, options{"token_url": "https://a.example/token"}, "", "",
			options{"anonymous": "true", "token_url": "https://a.example/token"}},
		"another organisation, without a page": {"onedrive", options{"client_credentials": "true", "client_id": "i", "client_secret": "s", "tenant": "a", "token": "{}"}, options{"tenant": "b"}, "", "",
			options{"client_credentials": "true", "client_id": "i", "client_secret": "s", "tenant": "b"}},
		"a page again, and no program": {"onedrive", options{"client_credentials": "true", "client_id": "i", "client_secret": "s", "token": "{}"}, options{"client_credentials": ""},
			wire.CodeSetupRequired, "client_credentials", nil},
		"no program, but a key of the service": {"drive", options{"client_credentials": "true", "service_account_file": "/key.json", "token": "{}"}, options{"client_credentials": "false"}, "", "",
			options{"client_credentials": "false", "service_account_file": "/key.json"}},
		"a program, and no page": {"onedrive", options{"client_id": "i", "client_secret": "s", "token": "{}"}, options{"client_credentials": "true"}, "", "",
			options{"client_credentials": "true", "client_id": "i", "client_secret": "s"}},
		"no program, as before": {"box", options{"token": "{}"}, options{"client_credentials": "false", "upload_cutoff": "60Mi"}, "", "",
			options{"token": "{}", "client_credentials": "false", "upload_cutoff": "60Mi"}},
		"no word about a program":                         {"onedrive", options{"client_credentials": "false", "token": "{}"}, options{"client_credentials": ""}, "", "", options{"token": "{}"}},
		"another socket gets the password in the address": {"webdav", options{"url": "https://me:pw@a.example", "unix_socket": "/run/a"}, options{"unix_socket": "/run/b"}, wire.CodeSecretsRequired, "", nil},
		"no socket any more":                              {"webdav", options{"url": "https://me:pw@a.example", "unix_socket": "/run/a"}, options{"unix_socket": ""}, wire.CodeSecretsRequired, "", nil},
		"a socket, and the address once more":             {"webdav", options{"url": "https://me:pw@a.example"}, options{"url": "https://me:pw@a.example", "unix_socket": "/run/b"}, "", "", options{"url": "https://me:pw@a.example", "unix_socket": "/run/b"}},
		"a socket, and no password":                       {"webdav", options{"url": "https://me@a.example"}, options{"unix_socket": "/run/b"}, "", "", options{"url": "https://me@a.example", "unix_socket": "/run/b"}},
		"an endpoint for S3":                              {"s3", options{"provider": "AWS", "access_key_id": "k", "secret_access_key": "s"}, options{"endpoint": "https://s3.example"}, wire.CodeSecretsRequired, "", nil},
		"another provider of S3":                          {"s3", options{"provider": "AWS", "secret_access_key": "s"}, options{"provider": "Other"}, wire.CodeSecretsRequired, "", nil},
		"open to everybody":                               {"s3", options{"provider": "AWS"}, options{"acl": "public-read"}, wire.CodeOptionDenied, "acl", nil},
		"open to all who have an account":                 {"s3", options{"provider": "AWS"}, options{"bucket_acl": "authenticated-read"}, wire.CodeOptionDenied, "bucket_acl", nil},
		"private":                                         {"s3", options{"provider": "AWS", "acl": "public-read"}, options{"acl": "private"}, "", "", options{"provider": "AWS", "acl": "private"}},
		"a new signature":                                 {"azureblob", options{"connection_string": azure, "key": "k"}, options{"connection_string": azure + "2"}, "", "", options{"connection_string": azure + "2", "key": "k"}},
		"another account in the string":                   {"azureblob", options{"connection_string": azure, "key": "k"}, options{"connection_string": "AccountName=b;AccountKey=k"}, wire.CodeSecretsRequired, "", nil},
		"without encryption":                              {"webdav", options{"url": "https://a.example"}, options{"url": "http://a.example"}, wire.CodeOptionDenied, "url", nil},
		"a program":                                       {"sftp", options{"host": "a.example"}, options{"ssh": "touch /x"}, wire.CodeOptionDenied, "ssh", nil},
		"SharePoint signs in at Microsoft":                {"webdav", options{"url": "https://a.example", "pass": "x"}, options{"vendor": "sharepoint"}, wire.CodeSecretsRequired, "", nil},
		"another vendor":                                  {"webdav", options{"url": "https://a.example", "pass": "x"}, options{"vendor": "nextcloud"}, "", "", options{"url": "https://a.example", "pass": "x", "vendor": "nextcloud"}},
		"the usual port":                                  {"smb", options{"host": "a.example", "pass": "x"}, options{"port": "445"}, "", "", options{"host": "a.example", "pass": "x", "port": "445"}},
		"another port":                                    {"smb", options{"host": "a.example", "pass": "x"}, options{"port": "4450"}, wire.CodeSecretsRequired, "", nil},
		"one key of Storj":                                {"storj", options{"satellite_address": "eu1.storj.io", "api_key": "k", "passphrase": "p", "access_grant": "g"}, options{"api_key": "k2"}, wire.CodeSecretsRequired, "", nil},
		"another grant of Storj":                          {"storj", options{"satellite_address": "eu1.storj.io", "api_key": "k", "passphrase": "p", "access_grant": "g"}, options{"access_grant": "g2"}, "", "", options{"access_grant": "g2"}},
	} {
		t.Run(name, func(t *testing.T) {
			_ = n.store.Memory.Delete("c_1")
			if err := n.store.Add(store.Connection{ID: "c_1", Label: "x", Type: test.typ, Options: test.saved}); err != nil {
				t.Fatal(err)
			}
			seen, err := n.Get("c_1")
			if err != nil {
				t.Fatal(err)
			}
			change := wire.ConnectionChange{Options: test.change, Where: seen.Where}
			_, err = n.Update(t.Context(), "c_1", change)
			if test.code == "" {
				if c, _ := n.store.Connection("c_1"); err != nil || !maps.Equal(c.Options, test.want) {
					t.Errorf("saved %q, %v; want %q", c.Options, err, test.want)
				}
				return
			}
			e, _ := err.(*wire.Error)
			if e == nil || e.Code != test.code || test.field != "" && e.Details.Field != test.field {
				t.Fatalf("got %v, want %s about %q", err, test.code, test.field)
			}
			if c, _ := n.store.Connection("c_1"); !maps.Equal(c.Options, test.saved) {
				t.Errorf("saved %q", c.Options)
			}
			if e.Details.MakePublic {
				_, err := n.Create(t.Context(), wire.NewConnection{Label: "new", Type: test.typ, Options: test.change})
				if wire.CodeOf(err) != wire.CodeOptionDenied {
					t.Errorf("a new connection: %v", err)
				}
				change.MakePublic = true
				_, err = n.Update(t.Context(), "c_1", change)
				_, madeErr := n.Create(t.Context(), wire.NewConnection{Label: "new", Type: test.typ, Options: test.change, MakePublic: true})
				if err != nil || madeErr != nil {
					t.Errorf("with the answer: %v, %v", err, madeErr)
				}
			}
		})
	}
}

// A program has saved a file in a mounted folder, and the server does not have it yet. The page shows the list of the server, so somebody can
// make something of that name there. What the program has saved would get another name then.
func TestNewThingAtAnUnsentFile(t *testing.T) {
	n := newShownNAS(t)
	c := changes.Change{}
	err := n.db.Write(t.Context(), func(tx *sql.Tx) (err error) {
		c, err = changes.Begin(tx, changes.New{Volume: n.volume.ID, At: wire.Location{Connection: "c_nas", Path: "docs/reports/may.txt"}, File: "may", Empty: true})
		if err == nil {
			_, err = changes.Whole(tx, c.N, changes.Version{N: c.Next, MTime: time.Now()}, time.Now().Add(time.Hour)) // which is not due soon
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if e, ok := errors.AsType[*wire.Error](err); !ok || e.Code != wire.CodeInUse || e.Details == nil || !slices.Equal(e.Details.Changes, []string{c.ID}) {
			t.Errorf("%s: got %v", what, err)
		}
	}
	file := func(path string) error {
		_, err := n.NewFile(t.Context(), "c_nas", wire.NewFile{Path: path})
		return err
	}
	folder := func(path string, parents bool) error {
		_, err := n.NewFolder(t.Context(), "c_nas", wire.NewFolder{Path: path, Parents: parents})
		return err
	}
	refused("a file above it", file("docs/reports"))
	if err := folder("docs/reports", false); err != nil { // somebody else has deleted it, and the file has to go somewhere
		t.Errorf("the folder of the file: %v", err)
	}
	refused("a file", file("docs/reports/may.txt"))
	refused("a file in another spelling", file("docs/reports/May.txt"))
	refused("a folder", folder("docs/reports/may.txt", false))
	refused("a folder below it", folder("docs/reports/may.txt/new", true))
	if err := n.store.Add(store.Connection{ID: "c_reports", Label: "reports", Type: "alias", BuildsOn: []wire.Reference{reference("", "c_nas", "docs/reports")}}); err != nil {
		t.Fatal(err)
	}
	_, err = n.NewFile(t.Context(), "c_reports", wire.NewFile{Path: "may.txt"})
	refused("a file through another connection", err)
	_, err = n.NewFolder(t.Context(), "c_reports", wire.NewFolder{Path: "may.txt"})
	refused("a folder through another connection", err)
	for what, err := range map[string]error{"a file beside it": file("docs/reports/june.txt"), "a folder beside it": folder("docs/reports/june", false)} {
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}
