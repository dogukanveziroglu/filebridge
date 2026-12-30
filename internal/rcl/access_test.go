package rcl

import "testing"

func TestSameAccess(t *testing.T) {
	const usual = "D:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;FA;;;S-1-5-21-1-2-3-1001)"
	for _, test := range []struct {
		one, other string
		want       bool
	}{
		{usual, usual, true},
		{usual, "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;S-1-5-21-1-2-3-1001)", true}, // its own lines, and no others
		{usual, "D:AI(A;;FR;;;BU)(A;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;FA;;;S-1-5-21-1-2-3-1001)", false},
		{usual, "D:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)", false},
		{usual, "D:AI(D;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;FA;;;S-1-5-21-1-2-3-1001)", false},
		{"D:P", "D:", true}, // for nobody
		{"D:P", usual, false},
		{"D:NO_ACCESS_CONTROL", "D:", false}, // for everybody
		{"D:NO_ACCESS_CONTROL", "D:NO_ACCESS_CONTROL", true},
		{"", "", false}, // nobody could read them
		{usual, "", false},
	} {
		if got := sameAccess(test.one, test.other); got != test.want {
			t.Errorf("%s and %s: got %v", test.one, test.other, got)
		}
	}
}

// The new version of a file can be closed for more people than the old one, and not open for more.
func TestNoWiderAccess(t *testing.T) {
	const me = "S-1-5-21-1-2-3-1001"
	const was = "D:AI(D;;FW;;;BG)(A;;FR;;;AU)(A;ID;FA;;;SY)(A;ID;0x1301bf;;;BU)"
	for name, test := range map[string]struct {
		now  string
		want bool
	}{
		"the same":                        {was, true},
		"in another order":                {"D:(D;;FW;;;BG)(A;;0x1301bf;;;BU)(A;;FA;;;SY)(A;;FR;;;AU)", true},
		"without somebody":                {"D:P(D;;FW;;;BG)(A;;FA;;;SY)", true},
		"for nobody":                      {"D:P(D;;FW;;;BG)", true},
		"less for somebody":               {"D:P(D;;FW;;;BG)(A;;FA;;;SY)(A;;FR;;;BU)", true},
		"in two lines":                    {"D:P(D;;FW;;;BG)(A;;FR;;;BU)(A;;SD;;;BU)", true},
		"more for me, who writes it":      {"D:P(D;;FW;;;BG)(A;;FA;;;SY)(A;;FA;;;" + me + ")", true},
		"only for what would be below it": {"D:P(D;;FW;;;BG)(A;;FA;;;SY)(A;OICIIO;FA;;;WD)", true},
		"somebody else is denied":         {"D:P(D;;FW;;;BG)(D;;FA;;;AN)(A;;FA;;;SY)", true},

		"for one more":                 {"D:P(D;;FW;;;BG)(A;;FA;;;SY)(A;;FR;;;WD)", false},
		"more for somebody":            {"D:P(D;;FW;;;BG)(A;;FA;;;AU)", false},
		"more in a number":             {"D:P(D;;FW;;;BG)(A;;0x1f01ff;;;BU)", false},
		"nobody is denied":             {"D:P(A;;FR;;;AU)", false},
		"less is denied":               {"D:P(D;;SD;;;BG)(A;;FR;;;AU)", false},
		"denied after it was allowed":  {"D:(A;;FR;;;AU)(D;;FW;;;BG)", false},
		"for everybody":                {"D:NO_ACCESS_CONTROL", false},
		"none":                         {"", false},
		"a line of another kind":       {"D:P(D;;FW;;;BG)(XA;;FR;;;AU;(x))", false},
		"rights that nobody has named": {"D:P(D;;FW;;;BG)(A;;ZZ;;;AU)", false},
	} {
		if got := isNoWider(was, test.now, me); got != test.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
	if !isNoWider("D:NO_ACCESS_CONTROL", "D:NO_ACCESS_CONTROL", me) {
		t.Error("a file that is for everybody cannot be replaced by another one")
	}
}
