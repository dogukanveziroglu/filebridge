package engine

import (
	"testing"
	"time"
)

// While the computer is awake, the time that it was asleep stays the same. Nobody can send this one to sleep.
func TestAsleepOnWindows(t *testing.T) {
	first, err := asleep()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	second, err := asleep()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("asleep for %s since the start", first)
	if first < -time.Second || second-first > 500*time.Millisecond || first-second > 500*time.Millisecond {
		t.Errorf("asleep for %s, and two seconds later for %s", first, second)
	}
}
