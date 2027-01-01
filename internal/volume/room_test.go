package volume

import (
	"database/sql"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The room gets low while programs save and nothing is sent. That is said, also when it gets lower, and once more when it is over, and what was deleted does not count: it goes
// by itself. A pause for everything is the reason of each file, before what its server says.
func TestRoomGetsLow(t *testing.T) {
	var paused *wire.ErrorPayload
	synctest.Test(t, func(t *testing.T) {
		c := newUnsentTest(t)
		c.service.cfg.Paused = func() *wire.ErrorPayload { return paused }
		c.spool.Set(func(s *testspool.Spool) { s.Most = 100 })
		var said []wire.UnsentRoom
		c.SubscribeRoom(func(is wire.UnsentRoom) { said = append(said, is) })
		wants := func(when string, isLow bool, times int) {
			t.Helper()
			time.Sleep(5 * time.Second)
			synctest.Wait()
			if is, err := c.Room(t.Context()); err != nil || is.IsLow != isLow || len(said) != times {
				t.Errorf("%s: %+v, %v, and it was said %d times", when, is, err, len(said))
			}
		}
		wants("nothing is in it", false, 0)
		a := c.saves("a", strings.Repeat("a", 60))
		c.Heard(a.N)
		wants("60 of 100", false, 0)
		b := c.opens("b", strings.Repeat("b", 25))
		c.Heard(b.N)
		wants("85, some of which a program is writing", true, 1)
		c.Heard(b.N)
		wants("the same", true, 1)
		c.Heard(c.saves("d", strings.Repeat("d", 10)).N)
		wants("95, which the screens show as a number", true, 2)
		if used := said[len(said)-1].Used; used != 95 {
			t.Errorf("%d are used", used)
		}
		c.do(func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE changes SET state = 'deleted' WHERE n = ?", a.N)
			return err
		})
		c.Heard(a.N)
		wants("60 of it can go", false, 3)
		if most := said[0].Most; most != 100 {
			t.Errorf("the room is %d", most)
		}
		waits := c.saves("c", "c")
		c.gates.set("c_1", &wire.ErrorPayload{Code: wire.CodeRemoteUnreachable, Message: "away"})
		for _, want := range []wire.Code{wire.CodeRemoteUnreachable, wire.CodePaused} {
			if is := c.get(waits); is.Reason == nil || is.Reason.Code != want {
				t.Errorf("a file waits for %+v, want %s", is.Reason, want)
			}
			paused = &wire.ErrorPayload{Code: wire.CodePaused, Message: "everything is paused", Retryable: true}
		}
	})
}
