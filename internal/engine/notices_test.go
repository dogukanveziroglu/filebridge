package engine

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestNotices(t *testing.T) {
	dir := t.TempDir()
	open := func() (*notices, func()) {
		t.Helper()
		db, err := state.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		n, err := openNotices(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return n, func() { _ = db.Close() }
	}
	n, end := open()
	if is := n.Notices(); is.Show != wire.NoticesAll || is.Names {
		t.Errorf("at first: %+v", is)
	}
	var told wire.Notices
	n.SubscribeNotices(func(is wire.Notices) { told = is })
	if is, err := n.SetNotices(t.Context(), wire.NewNotices{Show: wire.NoticesNeeds, Names: true}); err != nil || is.Show != wire.NoticesNeeds || told != is {
		t.Errorf("%+v, %v, and the clients have heard %+v", is, err, told)
	}
	if _, err := n.SetNotices(t.Context(), wire.NewNotices{Show: "some"}); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("another word: %v", err)
	}
	end()
	n, end = open()
	defer end()
	if is := n.Notices(); is.Show != wire.NoticesNeeds || !is.Names {
		t.Errorf("after a restart: %+v", is)
	}
}

// A page counts as in front until it says something else, or until it has said nothing for a while, and others do not take that away.
func TestPagesInFront(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &notices{pages: map[string]time.Time{}}
		set := func(page string, front bool) {
			t.Helper()
			if err := n.SetFront(wire.PageInFront{Page: page, Front: front}); err != nil {
				t.Error(err)
			}
		}
		wants := func(when string, want bool) {
			t.Helper()
			if is := n.Front().Front; is != want {
				t.Errorf("%s: %v", when, is)
			}
		}
		wants("at first", false)
		set("a", true)
		set("b", true)
		set("a", false)
		wants("one of two", true)
		time.Sleep(frontLasts + time.Second)
		wants("nobody has said anything for a while", false)
		for i := range 2 * mostPages {
			set(fmt.Sprint(i), true)
		}
		if len(n.pages) > mostPages {
			t.Errorf("%d pages are known", len(n.pages))
		}
		if err := n.SetFront(wire.PageInFront{}); wire.CodeOf(err) != wire.CodeBadRequest {
			t.Errorf("without a name: %v", err)
		}
	})
}
