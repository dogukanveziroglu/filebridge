package connection

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestVaultRecovery(t *testing.T) {
	tree, err := testvault.Unzip("../cryptomator/testdata/older.zip")
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []int{8, 7} {
		if format == 7 {
			if err := tree.Older(testvault.TheirPassphrase); err != nil {
				t.Fatal(err)
			}
		}
		s, f := newService()
		v := store.Vault{Mark: "the mark", Locked: true, Key: tree[cryptomator.KeyFile], Config: tree[cryptomator.ConfigFile]}
		c := store.Connection{ID: "c_vault", Label: "Photos", Type: policy.Vault, Vault: v, BuildsOn: on("c_nas:private/photos"),
			Options: map[string]string{passwordOption: hidden + testvault.TheirPassphrase}}
		if err := f.Store.Add(c); err != nil {
			t.Fatal(err)
		}
		got, err := s.Recovery(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Password != "" || got.Password2 != "" || got.Sheet != "" {
			t.Error("the backup came with a password or a sheet")
		}
		for _, secret := range []string{testvault.TheirPassphrase, v.Mark, c.BuildsOn[0].Path, c.Label} {
			if bytes.Contains(got.VaultBackup, []byte(secret)) {
				t.Error("the backup includes private information")
			}
		}
		z, err := zip.NewReader(bytes.NewReader(got.VaultBackup), int64(len(got.VaultBackup)))
		if err != nil {
			t.Fatal(err)
		}
		names := []string{cryptomator.KeyFile}
		if format == 8 {
			names = append(names, cryptomator.ConfigFile)
		}
		if len(z.File) != len(names) {
			t.Fatalf("format %d: %d files, want %d", format, len(z.File), len(names))
		}
		for _, f := range z.File {
			if f.Mode() != 0o600 {
				t.Errorf("%s: unexpected mode %v", f.Name, f.Mode())
			}
		}
		restored := testvault.Tree{}
		for _, name := range names {
			data, err := fs.ReadFile(z, name)
			if err != nil || !bytes.Equal(data, tree[name]) {
				t.Fatalf("format %d: %s is missing or changed: %v", format, name, err)
			}
			restored[name] = data
		}
		opened, err := cryptomator.Open(t.Context(), restored, testvault.TheirPassphrase)
		if err != nil {
			t.Fatalf("format %d: the restored files do not open the vault: %v", format, err)
		}
		opened.Lock()
		wantCalls(t, f)
	}
}

func TestVaultRecoveryRequiresCachedFiles(t *testing.T) {
	tree, err := testvault.Unzip("../cryptomator/testdata/theirs.zip")
	if err != nil {
		t.Fatal(err)
	}
	key, config := tree[cryptomator.KeyFile], tree[cryptomator.ConfigFile]
	for name, v := range map[string]store.Vault{
		"never opened": {Key: key, Config: config},
		"unfinished":   {Mark: "mark", Key: key, Config: config, Pending: []byte(secret)},
		"no key":       {Mark: "mark", Config: config},
		"no config":    {Mark: "mark", Key: key},
		"bad key":      {Mark: "mark", Key: []byte(secret), Config: config},
		"bad config":   {Mark: "mark", Key: key, Config: []byte(secret)},
		"too big":      {Mark: "mark", Key: append(bytes.Repeat([]byte(" "), 1<<16), key...), Config: config},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newService()
			if err := f.Store.Add(store.Connection{ID: "c_vault", Type: policy.Vault, Vault: v, BuildsOn: on("c_nas:private")}); err != nil {
				t.Fatal(err)
			}
			got, err := s.Recovery("c_vault")
			want := wire.CodeFileInvalid
			if v.Mark == "" || len(v.Pending) != 0 {
				want = wire.CodeLocked
			}
			wantCode(t, err, want)
			if strings.Contains(err.Error(), secret) || len(got.VaultBackup) > 0 || got.Password != "" || got.Password2 != "" || got.Sheet != "" {
				t.Error("the refusal gives something away")
			}
		})
	}
}
