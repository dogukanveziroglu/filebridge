package compare_test

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
)

// "Compared in the NFC form always, and without case if one side ignores case."
func TestKeysOfNames(t *testing.T) {
	const composed, decomposed = "caf\u00e9", "cafe\u0301"
	for _, test := range []struct {
		name, a, b            string
		withCase, withoutCase bool // whether the two are one
	}{
		{"é in two forms", composed, decomposed, true, true},
		{"é in two forms and with another case", composed, "CAFE\u0301", false, true},
		{"another case", "Foo", "foo", false, true},
		{"another accent", composed, "cafe", false, false},
		{"bytes that are not UTF-8", "caf\xe9", "caf\xe8", false, false},
		{"the same bytes that are not UTF-8, with another case", "caf\xe9s", "CAF\xe9S", false, true},
		{"such a byte and the sign for one", "caf\xe9", "caf\ufffd", false, false},
		{"é in two forms beside such a byte", composed + "\xff", decomposed + "\xff", true, true},
		{"a ／ as each side writes it", "AC／DC", "AC‛／DC", true, true},
		{"a ／ and none", "AC／DC", "ACDC", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			for ignoreCase, want := range map[bool]bool{false: test.withCase, true: test.withoutCase} {
				key := compare.Key(ignoreCase)
				if got := key(test.a) == key(test.b); got != want {
					t.Errorf("ignoreCase %v: %q and %q", ignoreCase, key(test.a), key(test.b))
				}
			}
		})
	}
}
