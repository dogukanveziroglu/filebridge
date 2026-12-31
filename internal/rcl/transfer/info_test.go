package transfer

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A glance asks for the beginning of an old version, and for the rest only if somebody wants it. A server that knows no parts sends all of it, and
// nobody takes that for something else.
func TestGlanceAtAVersionOfNextcloud(t *testing.T) {
	t.Parallel()
	c := startCloud(t)
	g := c.connect(t, "/cloud/remote.php/dav/files/anna%20b/", "nextcloud")
	const file, versions = "files/anna b/docs/a.txt", "versions/anna b/versions/7/"
	large := strings.Repeat("0123456789", 10_000)
	c.put(file, "now", 1_700_000_300)
	c.put(versions+"1700000100", large, 1_700_000_100)
	c.put(versions+"1700000200", "", 1_700_000_200)
	files, at := New(runtime), g.at("a.txt")
	var asked []string
	knowsParts := true
	c.instead = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet {
			if asked = append(asked, r.Header.Get("Range")); !knowsParts {
				r.Header.Del("Range")
			}
		}
		return false
	}
	glance := func(version string, most int64) (Glance, []string, error) {
		asked = nil
		g, err := files.GlanceAt(t.Context(), Saving{At: at, Version: version}, 1000, func(first Glance) int64 {
			if len(first.Content) > 1000 {
				t.Errorf("the first part has %d bytes", len(first.Content))
			}
			return most
		})
		return g, asked, err
	}
	for range 2 {
		for name, test := range map[string]struct {
			version string
			most    int64
			want    string
			asks    []string
		}{
			"the beginning": {"1700000100", 0, large[:1000], []string{"bytes=0-999"}},
			"all of it":     {"1700000100", 1 << 20, large, []string{"bytes=0-999", ""}},
			"an empty one":  {"1700000200", 1 << 20, "", []string{""}},
			"a small one":   {"6e6f77", 1 << 20, "now", []string{""}},
		} {
			g, asks, err := glance(test.version, test.most)
			if err != nil || string(g.Content) != test.want || g.Size == nil || g.Time == nil || strings.Join(asks, "|") != strings.Join(test.asks, "|") {
				t.Errorf("%s, with parts: %t: got %d bytes after %q, %v", name, knowsParts, len(g.Content), asks, err)
			}
		}
		knowsParts = false
	}
	if _, asks, err := glance("1700000100", 5000); !errors.Is(err, volume.ErrTooLarge) || len(asks) != 1 {
		t.Errorf("one that is too large: %v after %q", err, asks)
	}
	if _, _, err := glance("1", 0); wire.CodeOf(err) != wire.CodePathNotFound {
		t.Errorf("one that nobody has: %v", err)
	}
}
