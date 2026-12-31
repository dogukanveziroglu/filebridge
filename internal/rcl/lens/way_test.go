package lens

import (
	"errors"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

func TestOutside(t *testing.T) {
	s := store.NewMemory()
	add := func(id, typ string, on ...wire.Reference) error {
		c := store.Connection{ID: id, Type: typ, BuildsOn: on}
		if typ == "crypt" {
			c.Options = map[string]string{"password": obscure.MustObscure("one")}
		}
		return s.Add(c)
	}
	if err := errors.Join(
		add("c_nas", "sftp"), add("c_docs", "alias", wire.Reference{Connection: "c_nas", Path: "docs"}),
		add("c_vault", "crypt", wire.Reference{Connection: "c_docs", Path: "vault"}),
		add("c_all", "combine", wire.Reference{Name: "secret", Connection: "c_vault", Path: "in"}, wire.Reference{Name: "nas", Connection: "c_nas"}),
	); err != nil {
		t.Fatal(err)
	}
	table := New(s, func(store.Connection) {})
	at := func(id, path string) wire.Location { return wire.Location{Connection: id, Path: path} }
	for place, want := range map[wire.Location]wire.Location{
		at("c_nas", "a"): at("c_nas", "a"), at("c_docs", "a/b"): at("c_nas", "docs/a/b"), at("c_docs", ""): at("c_nas", "docs"), at(wire.LocalID, "srv"): at(wire.LocalID, "srv"),
		at("c_vault", "a"): at("c_vault", "a"), at("c_all", "secret/a"): at("c_vault", "in/a"), at("c_all", "nas/a"): at("c_nas", "a"),
	} {
		if got, err := table.Outside(t.Context(), place); err != nil || got != want {
			t.Errorf("%+v: got %+v, %v; want %+v", place, got, err, want)
		}
	}
	for place, want := range map[wire.Location]wire.Code{at("c_all", ""): wire.CodeBadRequest, at("c_all", "x"): wire.CodePathNotFound, at("c_gone", ""): wire.CodeNotFound, at("c_docs", "../x"): wire.CodeBadRequest} {
		if _, err := table.Outside(t.Context(), place); wire.CodeOf(err) != want {
			t.Errorf("%+v: got %v, want %s", place, err, want)
		}
	}
}
