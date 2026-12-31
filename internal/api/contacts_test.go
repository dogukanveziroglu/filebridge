package api

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

type fakeContacts struct{ changed func(wire.Contact) }

func (f *fakeContacts) Subscribe(changed func(wire.Contact)) { f.changed = changed }

// The clients hear of a server that does not answer any more, and nothing secret comes with that.
func TestEventsOfContacts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		r, _ := f.listen(t, "")
		r.next(t)
		at := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
		f.contacts.changed(wire.Contact{Connection: "c_1", AnsweredAt: &at, FailedAt: &at, Failure: secretive().Reason})
		if m := r.next(t); m.event != wire.EventContact || !strings.Contains(m.data, `"connection":"c_1"`) || !strings.Contains(m.data, "reason [redacted]") || strings.Contains(m.data, password) {
			t.Errorf("got %+v", m)
		}
	})
}
