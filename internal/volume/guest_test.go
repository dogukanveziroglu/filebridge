package volume

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A guest gets only a place that nobody needs, and hears at once that somebody does. Meanwhile the others do not even notice it.
func TestCoreGuestGoesAfterPrograms(t *testing.T) {
	at := wire.Location{Connection: "c_1", Path: "picture"}
	for _, room := range []Room{{Streams: 1, Lists: 1}, {Streams: 2, Lists: 1, IsLimited: true, Together: 1}} {
		synctest.Test(t, func(t *testing.T) {
			b := newCoreBench(t, "")
			b.room = room
			b.room.Connection = "c_1"
			b.speed = 1 << 20
			b.put("film", string(make([]byte, 8<<20)))
			b.put("small", "small")

			first := b.common.guest(at)
			if first == nil {
				t.Fatal("no place, although nobody reads")
			}
			if b.common.guest(at) != nil {
				t.Error("a second place, and there is only one")
			}
			gone := false
			go func() {
				<-first.Leave()
				gone = true
				first.Ends()
				first.Ends() // once more, as from a defer
			}()
			begun := time.Now()
			b.reads("small", "small")
			if took := time.Since(begun); !gone || took > 300*time.Millisecond {
				t.Errorf("a program has waited for %v, and the guest has left: %t", took, gone)
			}

			ends := make(chan struct{})
			go func() {
				defer close(ends)
				if got, err := b.all(b.open("film")); err != nil || len(got) != 8<<20 {
					t.Errorf("the film has %d bytes, %v", len(got), err)
				}
			}()
			time.Sleep(time.Second)
			if b.common.guest(at) != nil {
				t.Error("a place beside a program that has the only one")
			}
			<-ends
			time.Sleep(3 * time.Second)
			last := b.common.guest(at)
			if last == nil {
				t.Fatal("no place after the end")
			}
			time.Sleep(time.Minute)
			select {
			case <-last.Leave():
				t.Error("somebody has sent it away, and nobody needs the place")
			default:
			}
			last.Ends()
			b.reads("small", "small")
		})
	}
}
