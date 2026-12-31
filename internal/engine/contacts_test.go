package engine

import (
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestContacts(t *testing.T) {
	c := newContacts()
	var told []wire.Contact
	c.Subscribe(func(now wire.Contact) { told = append(told, now) })
	is := func(when string, news int, answered bool, code wire.Code) {
		t.Helper()
		now, got := c.of("c_1"), wire.Code("")
		if now.Failure != nil {
			got = now.Failure.Code
		}
		if (now.AnsweredAt != nil) != answered || got != code || (now.FailedAt != nil) != (code != "") || now.Connection != "c_1" {
			t.Errorf("%s: got %+v", when, now)
		}
		if len(told) != news {
			t.Errorf("%s: %d news, want %d", when, len(told), news)
		}
		told = nil
	}
	is("nobody has used it", 0, false, "")
	c.heard("c_1", time.Now(), wire.Errorf(wire.CodeInternal, "the disk of this computer is full"))
	is("about something else", 0, false, "")
	for range 100 {
		c.heard("c_1", time.Now(), nil)
	}
	is("a copy hears from it all the time", 1, true, "")
	away := wire.Errorf(wire.CodeRemoteUnreachable, "it is away")
	c.heard("c_1", time.Now(), away)
	c.heard("c_1", time.Now(), away)
	is("away", 1, true, wire.CodeRemoteUnreachable)
	c.heard("c_1", time.Now(), wire.Errorf(wire.CodeRemoteAuthFailed, "it refuses the password"))
	is("back, with another password", 1, true, wire.CodeRemoteAuthFailed)
	c.heard("c_1", time.Now(), wire.Errorf(wire.CodePathNotFound, "no such folder"))
	is("it has said something", 1, true, "")
	c.heard("c_2", time.Now(), nil)
	c.forget("c_3")
	is("others", 1, true, "")
	before := time.Now()
	c.forget("c_1")
	is("it leads somewhere else now", 1, false, "")
	c.heard("c_1", before, away)
	is("a list of the old server, which has waited for a minute", 0, false, "")
	time.Sleep(20 * time.Millisecond) // the clock of Windows has steps of 16
	c.heard("c_1", time.Now(), nil)
	c.heard("c_1", before, away)
	is("the new one has answered, and then the old one has not", 1, true, "")
}
