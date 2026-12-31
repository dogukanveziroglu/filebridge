package winfspfront

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func shown(n *names) (all []string) {
	for _, item := range n.all {
		all = append(all, item.Name+"="+item.Path)
	}
	return all
}

func named(names ...string) (all []volume.Named) {
	for _, name := range names {
		all = append(all, volume.Named{Name: name, Node: volume.Node{Path: name, Kind: wire.File}})
	}
	return all
}

// Two names that differ only in case are one for Windows. A program that opens the second one must never get the first.
func TestNamesThatDifferInCase(t *testing.T) {
	for _, test := range []struct{ names, want []string }{
		{[]string{"b", "A", "c"}, []string{"A=A", "b=b", "c=c"}},
		{[]string{"readme.txt", "README.txt", "Readme.txt"}, []string{"README.txt=README.txt", "Readme (2).txt=Readme.txt", "readme (3).txt=readme.txt"}},
		{[]string{"a.txt", "A.txt", "a (2).txt"}, []string{"A.txt=A.txt", "a (2).txt=a (2).txt", "a (3).txt=a.txt"}},
		{[]string{".x", ".X"}, []string{".X=.X", ".x (2)=.x"}},
		{[]string{"ünï", "ÜNÏ"}, []string{"ÜNÏ=ÜNÏ", "ünï (2)=ünï"}},
		{[]string{"ışık", "işik", "ıŞık"}, []string{"işik=işik", "ıŞık=ıŞık", "ışık (2)=ışık"}},
	} {
		if got := slices.Sorted(slices.Values(shown(namesOf(named(test.names...), nil, time.Now())))); !slices.Equal(got, test.want) {
			t.Errorf("%q: got %q, want %q", test.names, got, test.want)
		}
	}
}

// A name that Windows cannot have is left out, and then the folder has no list: a program that mirrors it would take the file for deleted.
func TestNamesThatWindowsCannotHave(t *testing.T) {
	for _, name := range []string{`a\b`, "a:b", "a?", "a\nb"} {
		if n := namesOf(named("a", name), nil, time.Now()); len(n.all) != 1 || n.err == nil {
			t.Errorf("%.20q: got %q, %v", name, shown(n), n.err)
		}
	}
	for _, name := range []string{"aux", "a.", "a ", strings.Repeat("ü", 255), strings.Repeat("😀", 127)} {
		if n := namesOf(named("a", name), nil, time.Now()); len(n.all) != 2 || n.err != nil {
			t.Errorf("%.20q: got %q, %v", name, shown(n), n.err)
		}
	}
}

// One that is too long gets a shorter form, which leads to the same file. Its number is never that of another one.
func TestNamesThatAreTooLong(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	for _, test := range []struct{ names, want []string }{
		{[]string{x(256)}, []string{x(251) + " (2)"}},
		{[]string{x(300) + ".txt", x(300) + "y.txt"}, []string{x(247) + " (2).txt", x(247) + " (3).txt"}},
		{[]string{x(247) + " (2).txt", x(300) + ".txt"}, []string{x(247) + " (2).txt", x(247) + " (3).txt"}},
		{[]string{x(200) + "." + x(100)}, []string{x(200) + "." + x(50) + " (2)"}},
		{[]string{strings.Repeat("😀", 128)}, []string{strings.Repeat("😀", 125) + " (2)"}},
		{[]string{x(251) + ".txt", "X" + x(250) + ".txt"}, []string{"X" + x(250) + ".txt", x(247) + " (2).txt"}}, // without room for the number
	} {
		n := namesOf(named(test.names...), nil, time.Now())
		var got []string
		for _, item := range n.all {
			got = append(got, item.Name)
			if lettersOf(item.Name) > longest {
				t.Errorf("%q has %d letters", item.Name, lettersOf(item.Name))
			}
		}
		if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(test.want))) || n.err != nil {
			t.Errorf("%.30q: got %q, %v", test.names, got, n.err)
		}
	}
	others := Again([]wire.Entry{{Name: "a.txt"}, {Name: "A.TXT"}, {Name: "b:c"}}, func(name string) string { return strings.ReplaceAll(name, ":", "：") })
	if len(others) != 1 || others["a.txt"] != "a (2).txt" {
		t.Errorf("with other names: %q", others)
	}
}

func TestListGoesOnBehindAName(t *testing.T) {
	n := namesOf(named("b", "A", "d", "C"), nil, time.Now())
	for marker, want := range map[string]int{"": 4, "a": 3, "A": 3, "b": 2, "bb": 2, "d": 0, "z": 0} {
		if got := len(n.after(marker)); got != want {
			t.Errorf("behind %q there are %d names, want %d", marker, got, want)
		}
	}
}

func TestLook(t *testing.T) {
	s := newServer("docs/Report.txt", "docs/deep/x", "a")
	tr := newTree(s.view())
	for at, want := range map[string][2]string{`\`: {"", `\`}, `\docs`: {"docs", `\docs`}, `\DOCS\report.TXT`: {"docs/Report.txt", `\docs\Report.txt`},
		`\docs\deep\x`: {"docs/deep/x", `\docs\deep\x`}} {
		if n, real, _, err := tr.look(t.Context(), at); err != nil || n.Path != want[0] || real != want[1] {
			t.Errorf("%s: got %q at %q, %v", at, n.Path, real, err)
		}
	}
	for at, below := range map[string]bool{`\none`: false, `\docs\none`: false, `\none\x`: true, `\a\x`: true} {
		if _, _, isBelow, err := tr.look(t.Context(), at); wire.CodeOf(err) != wire.CodePathNotFound || isBelow != below {
			t.Errorf("%s: got %t, %v", at, isBelow, err)
		}
	}
}

// While a server is away, nothing may seem to be missing that was there.
func TestLookWhileTheServerIsAway(t *testing.T) {
	s := newServer("docs/a", "new/b")
	tr := newTree(s.view())
	if _, _, _, err := tr.look(t.Context(), `\docs\a`); err != nil {
		t.Fatal(err)
	}
	s.goes(true)
	time.Sleep(knownFor + 10*time.Millisecond)
	for _, at := range []string{`\docs\a`, `\new\b`, `\new`} {
		if _, _, _, err := tr.look(t.Context(), at); wire.CodeOf(err) == wire.CodePathNotFound {
			t.Errorf("%s is missing: %v", at, err)
		}
	}
	n, _, _, err := tr.look(t.Context(), `\new`)
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.list(t.Context(), n); got.err == nil {
		t.Errorf("a folder without a list has %d names and no error", len(got.all))
	}
	time.Sleep(outage - knownFor)
	s.goes(false)
	if n, _, _, err = tr.look(t.Context(), `\new\b`); err != nil {
		t.Errorf("when the server is back: %v", err)
	}
}

func TestShareOf(t *testing.T) {
	long := strings.Repeat("a", 59)
	for name, want := range map[string]string{"NAS": "NAS", "my work": "my work", `a:b\c`: "a-b-c", "NAS.": "NAS", "NAS . .": "NAS", ". .": "-", "": "-", ".a": ".a", long + " and more": long, long + "üü": long + "ü"} {
		if got := shareOf(name); got != want {
			t.Errorf("%q is %q on the network, want %q", name, got, want)
		}
	}
}

// Two volumes whose names are the same for Windows keep their places on the network, whichever of them is there first.
func TestSharesOf(t *testing.T) {
	for name, want := range map[string][]string{"NAS": {"NAS", "NAS 0000002a"}, "a:b": {"a-b 0000002a"}, "a-b": {"a-b", "a-b 0000002a"}, "NAS.": {"NAS 0000002a"},
		strings.Repeat("a", 61): {strings.Repeat("a", 60) + " 0000002a"}} {
		if got := sharesOf(name, 42); !slices.Equal(got, want) {
			t.Errorf("%q can be %q, want %q", name, got, want)
		}
	}
}
