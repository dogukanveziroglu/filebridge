package tray

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/testdesktop"
)

// A notification is seen at the real desktop of this computer. Everybody who sits there sees it too, so it is only for whoever has asked for it, as
// TestIconOnTheDesktop. A Windows that is new to its user holds such things back for an hour, so the word about that is left out here.
func TestNoticeOnTheDesktop(t *testing.T) {
	pictures := os.Getenv("FILEBRIDGE_TEST_DESKTOP")
	if pictures == "" {
		t.Skip("this test shows a notification on the desktop of this computer. If you want that, set FILEBRIDGE_TEST_DESKTOP to a folder for pictures")
	}
	heard := make(chan uintptr, 9)
	oldFlags, oldHeard := noticeFlags, heardNotice
	noticeFlags, heardNotice = niifNoSound, func(what uintptr) { heard <- what }
	shown := make(chan struct{})
	icon, err := NewIcon(Options{Patience: 20 * time.Second, Asks: Asks{
		Shown: sync.OnceFunc(func() { close(shown) }),
		Told:  func() {},
		Opens: func() { t.Error("opening the menu can hide the notification before the screenshot") },
		Click: func(int32) { t.Error("the notification test clicked a menu item") },
	}})
	if err != nil {
		t.Fatal(err)
	}
	icon.Show(says(MarkWell, "filebridge: a test"))
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		if err := icon.Run(end); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		close(end)
		<-ended
		noticeFlags, heardNotice = oldFlags, oldHeard
	})
	select {
	case <-shown:
	case <-ended:
		t.Fatal("the icon has ended")
	case <-time.After(40 * time.Second):
		t.Fatal("the icon is not there")
	}
	icon.Tell(Notice{"filebridge: 2 things need you", "A server wants you to sign in\n1 file could not be sent"})
	select {
	case what := <-heard:
		if what != ninBalloonShow {
			t.Errorf("the Explorer has done %#x with the notification", what)
		}
		time.Sleep(time.Second)
		testdesktop.Screenshot(t, filepath.Join(pictures, "windows-notice.png"))
	case <-time.After(30 * time.Second):
		testdesktop.Screenshot(t, filepath.Join(pictures, "windows-no-notice.png"))
		t.Error("the Explorer has taken the notification and does not show it. Notifications can be off on this computer: Settings, System, Notifications")
	}
}
