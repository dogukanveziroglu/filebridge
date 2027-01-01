package tray

import (
	"slices"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/dogukanveziroglu/filebridge/internal/testdesktop"
)

// Servers are different: each one gets what it can show, and what it would read as something else is written in another way.
func TestNoticesOfDifferentServers(t *testing.T) {
	said := Notice{"filebridge", "“<b>A & B</b>” wants you to sign in\n2 > 1"}
	for name, c := range map[string]struct {
		can         []string
		title, text string
		actions     []string
	}{
		"one that can all":     {[]string{"body", "body-markup", "actions"}, "filebridge", "“&lt;b&gt;A &amp; B&lt;/b&gt;” wants you to sign in\n2 &gt; 1", []string{"default", "Open filebridge"}},
		"one without markup":   {[]string{"body", "actions"}, "filebridge", said.Text, []string{"default", "Open filebridge"}},
		"one without actions":  {[]string{"body"}, "filebridge", said.Text, []string{}},
		"one with a line only": {nil, "filebridge: “<b>A & B</b>” wants you to sign in, 2 > 1", "", []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, 0)
			server := testdesktop.NewNotifier(t, b.address, c.can...)
			b.Begin()
			server.Begin()
			b.run()
			b.Icon()
			b.icon.Tell(said)
			if got := server.Wait(1); got.Title != c.title || got.Text != c.text || !slices.Equal(got.Actions, c.actions) || got.App != "filebridge" || !got.HasPicture {
				t.Errorf("it has come as %+v, want %+v", got, c)
			}
			close(b.end)
			<-b.ended // the next test changes a time that the icon reads
		})
	}
}

// There is one notification of ours at most, a click on it comes to us, and nobody else can make one. A server that hangs, that goes or that is not there
// holds up nothing.
func TestOneNotice(t *testing.T) {
	old := busCall
	busCall = 300 * time.Millisecond
	t.Cleanup(func() { busCall = old })
	b := newBench(t, 0)
	b.Begin()
	b.run()
	b.Icon()
	b.icon.Tell(Notice{"filebridge", "nobody is there"})
	server := testdesktop.NewNotifier(t, b.address, "body", "actions")
	time.Sleep(100 * time.Millisecond)
	server.Begin()
	b.icon.Tell(Notice{"filebridge", "one"})
	server.Wait(1)
	b.icon.Tell(Notice{"filebridge", "two"})
	if got := server.Wait(2); got.Text != "two" || got.Over != 1 || server.Shown() != 1 {
		t.Errorf("the second one: %+v, and %d can be seen", got, server.Shown())
	}
	told := func(want int64, what string) {
		t.Helper()
		b.Wait(what, func() bool { return b.told.Load() >= want })
		time.Sleep(50 * time.Millisecond)
		if got := b.told.Load(); got != want {
			t.Errorf("%s: %d clicks have come", what, got)
		}
	}
	server.Click()
	told(1, "a click")

	// Another program says the same, also to us alone.
	other, err := dbus.Connect(b.address)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.Emit(noticePath, noticeName+".ActionInvoked", server.Number(), "default"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	told(1, "a click that another program has made up")

	server.Close()
	b.icon.Tell(Notice{"filebridge", "three"})
	if got := server.Wait(3); got.Over != 0 {
		t.Errorf("after somebody has closed the last one: %+v", got)
	}
	server.Click()
	told(2, "a click on the new one")

	goOn := server.Stall()
	b.icon.Tell(Notice{"filebridge", "nobody hears it"})
	b.icon.Show(view(MarkAtWork, Line{ID: 1, Text: "the icon goes on"}))
	b.Wait("the menu beside a server that hangs", func() bool { return b.Text() == "the icon goes on\n" })
	time.Sleep(400 * time.Millisecond)
	goOn()
	server.End()
	next := testdesktop.NewNotifier(t, b.address, "body")
	next.Begin()
	b.icon.Tell(Notice{"filebridge", "another server"})
	if got := next.Wait(1); got.Text != "another server" {
		t.Errorf("the next server has %+v", got)
	}
	close(b.end)
	if err := <-b.ended; err != nil {
		t.Error(err)
	}
}
