package engine

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestShown(t *testing.T) {
	dir := t.TempDir()
	s := openShown(dir)
	if got := s.Shown(); got != (wire.Shown{Active: "left"}) {
		t.Errorf("at the first start: %+v", got)
	}
	want := wire.Shown{Left: &wire.Location{Connection: wire.LocalID, Path: "home/ada/Fotoğraflar"}, Right: &wire.Location{Connection: "c_1"}, Active: "right"}
	if err := s.SetShown(want); err != nil {
		t.Fatal(err)
	}
	if got := openShown(dir).Shown(); !reflect.DeepEqual(got, want) {
		t.Errorf("after a restart: %+v", got)
	}
	file := filepath.Join(dir, "shown.json")
	if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v", info, err)
	}
	for name, wrong := range map[string]wire.Shown{"no side": {}, "another side": {Active: "middle"}, "no connection": {Left: &wire.Location{Path: "x"}, Active: "left"}} {
		if err := s.SetShown(wrong); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := s.Shown(); !reflect.DeepEqual(got, want) {
		t.Errorf("after what was refused: %+v", got)
	}
	// A page that only says what it shows does not know what a double-click does.
	want.DoubleClick = "edit"
	if err := s.SetShown(want); err != nil {
		t.Fatal(err)
	}
	if err := s.SetShown(wire.Shown{Active: "left"}); err != nil || s.Shown().DoubleClick != "edit" {
		t.Errorf("the double-click is %q, %v", s.Shown().DoubleClick, err)
	}
	if err := s.SetShown(wire.Shown{Active: "left", DoubleClick: "run"}); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("an unknown double-click: %v", err)
	}
	if err := os.WriteFile(file, []byte(`{"left":{"conn`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openShown(dir).Shown(); got != (wire.Shown{Active: "left"}) {
		t.Errorf("a damaged file: %+v", got)
	}
}
