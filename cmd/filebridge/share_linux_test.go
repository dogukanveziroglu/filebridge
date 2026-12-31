package main

import (
	"strings"
	"testing"
)

// Whoever does not say yes shares nothing.
func TestShareAsks(t *testing.T) {
	for typed, agrees := range map[string]bool{"y\n": true, "yes\n": true, "\n": false, "n\n": false, "\x04": false} {
		f := onS3(t)
		r := f.at(t, typed, "share", "c_1:docs/a.txt")
		if agrees != (len(f.services.made) == 1) || agrees != (r.code == exitOK) || agrees != (r.out == madeAddress+"\n") || !strings.HasSuffix(strings.Split(r.errOut, "Make the link? [y/N] ")[0], "for each download.\n") {
			t.Errorf("%q: got %+v, made %+v", typed, r, f.services.made)
		}
		if !agrees {
			contains(t, "a no", r.errOut, "nothing was shared")
		}
	}
}
