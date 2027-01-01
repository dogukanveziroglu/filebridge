package compare_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/compare"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

const unfinished = "fb-abcdefghijklmnopqrstuvwx27.partial"

// A path with a slash at the end is a folder.
func TestPatterns(t *testing.T) {
	for _, test := range []struct {
		name, pattern string
		out, in       []string
	}{
		{"every file and folder with such a name, at any depth", "*.tmp",
			[]string{"a.tmp", "b.tmp/", "x/y/.tmp", "A.TMP", "b.tmp/in/it"}, []string{"a.tmp.txt", "atmp", "a.tmpx"}},
		{"only folders with this name, with everything in them", "cache/",
			[]string{"cache/", "x/Cache/", "cache/a/b.txt"}, []string{"cache", "x/cache", "cache2/", "mycache/"}},
		{"only this one, from the root of the sides", "/docs/drafts",
			[]string{"docs/drafts", "docs/drafts/", "docs/drafts/a", "Docs/Drafts"}, []string{"docs", "x/docs/drafts", "docs/drafts2", "docs/x/drafts"}},
		{"raw at any depth below any photos", "photos/**/raw",
			[]string{"photos/raw", "photos/2019/raw/", "x/photos/2019/may/raw", "photos/raw/a.jpg"}, []string{"raw", "photos", "photos/2019", "myphotos/raw"}},
		{"* stops at a slash", "/a*z", []string{"az", "a.z", "abcz"}, []string{"a/z", "x/az", "ab/cz"}},
		{"* stops at a slash, with an ending", "/docs/*.txt", []string{"docs/a.txt", "docs/a.txt/in it"}, []string{"docs/2026/a.txt", "docs/2026/"}},
		{"* stops at a slash, but a folder is left out with everything in it", "/docs/*", []string{"docs/a", "docs/2026/", "docs/2026/a"}, []string{"docs/", "x/docs/a"}},
		{"? is one character", "?.txt", []string{"a.txt", "é.txt", "e\u0301.txt", "\xff.txt", "x/b.txt"}, []string{".txt", "ab.txt", "/.txt"}},
		{"\\* is the character itself", `a\*`, []string{"a*"}, []string{"ab", "a", `a\*`}},
		{"\\? is the character itself", `a\?`, []string{"a?"}, []string{"ab"}},
		{"\\\\ is the character itself", `a\\b`, []string{`a\b`}, []string{"ab", `a\\b`}},
		{"case and Unicode forms do not matter", "CAFE\u0301*", []string{"caf\u00e9", "Cafe\u0301.txt"}, []string{"cafe"}},
		{"a pattern with two folders, at any depth", "a/b", []string{"a/b", "x/a/b/c"}, []string{"a", "b", "a/x/b"}},
		{"only folders, from the root", "/a/", []string{"a/", "a/b"}, []string{"a", "x/a/"}},
		{"everything in a folder, and not the folder", "/a/**", []string{"a/b", "a/b/c"}, []string{"a/", "a", "b/a/c"}},
		{"any depth from the root", "/**/x", []string{"x", "a/x", "a/b/x"}, []string{"xy"}},
		{"many stars", "*a*b*/**/c*d", []string{"xaxbx/1/2/cd", "ab/c-d"}, []string{"ba/cd", "ab/dc"}},
		{"signs of other programs are only characters", "[ab]!#$.txt", []string{"[ab]!#$.txt"}, []string{"a!#$.txt"}},
		{"a name with a space at its end", "a ", []string{"a "}, []string{"a"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			leaveOut, err := compare.Patterns([]string{"", test.pattern, " "}, true)
			if err != nil {
				t.Fatal(err)
			}
			for want, paths := range map[compare.Out][]string{compare.Holds: test.out, compare.In: test.in} {
				for _, path := range paths {
					bare, isFolder := strings.CutSuffix(path, "/")
					if got := leaveOut(bare, isFolder); got != want {
						t.Errorf("%q: got %d, want %d", path, got, want)
					}
				}
			}
			if leaveOut("", true) != compare.In {
				t.Error("the sides themselves are left out")
			}
		})
	}
}

func TestPatternsThatNobodyCanRead(t *testing.T) {
	for _, pattern := range []string{"/", "//", "a//b", "../a", "a/./b", `docs\drafts`, `a\`, `a\/b`} {
		_, err := compare.Patterns([]string{"*.tmp", pattern}, false)
		e, isOurs := errors.AsType[*wire.Error](err)
		if !isOurs || e.Code != wire.CodeBadRequest || e.Details == nil || e.Details.Line != 2 || !strings.HasPrefix(e.Message, "line 2, ") {
			t.Errorf("%q: %+v, %v", pattern, e, err)
		}
	}
}

// The two tables and the list of "What is left out".
func TestAlwaysLeftOut(t *testing.T) {
	for _, test := range []struct {
		name, path    string
		isFolder      bool
		without, with compare.Out // if the job does not want system files, and if it does
	}{
		{"our trash folders go along", ".filebridge-trash", true, compare.GoesAlong, compare.GoesAlong},
		{"those of other people", "a/.filebridge-trash-2026_ab", true, compare.GoesAlong, compare.GoesAlong},
		{"what is in them", ".filebridge-trash/2026_ab/old.txt", false, compare.GoesAlong, compare.GoesAlong},
		{"a file with their name", ".filebridge-trash", false, compare.In, compare.In},
		{"our temporary files hold the folder", "a/" + unfinished, false, compare.Holds, compare.Holds},
		{"something like them", "a/fb-notes.partial", false, compare.In, compare.In},
		{".DS_Store", "a/.DS_Store", false, compare.GoesAlong, compare.In},
		{"._*", "a/._b.txt", false, compare.GoesAlong, compare.In},
		{"Thumbs.db", "thumbs.db", false, compare.GoesAlong, compare.In},
		{"desktop.ini", "Desktop.ini", false, compare.GoesAlong, compare.In},
		{"~$*", "~$report.docx", false, compare.GoesAlong, compare.In},
		{"a folder with such a name, of which nobody knows what is in it", "~$report", true, compare.In, compare.In},
		{".Trash-*", ".Trash-1000", true, compare.Holds, compare.In},
		{".Trashes", ".Trashes", true, compare.Holds, compare.In},
		{".Spotlight-V100", ".Spotlight-V100", true, compare.Holds, compare.In},
		{".fseventsd", ".fseventsd", true, compare.Holds, compare.In},
		{"$RECYCLE.BIN", "$Recycle.Bin/S-1-5/$R1.txt", false, compare.Holds, compare.In},
		{"System Volume Information", "System Volume Information", true, compare.Holds, compare.In},
		{"lost+found", "lost+found", true, compare.Holds, compare.In},
		{"everything else", "a/b.txt", false, compare.In, compare.In},
	} {
		t.Run(test.name, func(t *testing.T) {
			for withSystemFiles, want := range map[bool]compare.Out{false: test.without, true: test.with} {
				leaveOut, err := compare.Patterns(nil, withSystemFiles)
				if err != nil {
					t.Fatal(err)
				}
				if got := leaveOut(test.path, test.isFolder); got != want {
					t.Errorf("with system files %v: got %d, want %d", withSystemFiles, got, want)
				}
			}
		})
	}
	// "What a rule leaves out is never deleted", also if it is a file that would go along by itself.
	leaveOut, err := compare.Patterns([]string{".DS_*"}, false)
	if err != nil || leaveOut(".DS_Store", false) != compare.Holds {
		t.Errorf("a file that the user leaves out goes along, %v", err)
	}
}
