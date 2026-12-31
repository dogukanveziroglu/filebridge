package policy

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCoverage compares the list of features, the list of the tests behind them, and the tests that there are. So nobody can say
// that something works without naming a test, and no test can go without a look at what it has proven.
func TestCoverage(t *testing.T) {
	read := func(name string) string {
		content, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	for _, mistake := range coverageMistakes(read("coverage.md"), read("coverage-tests.md"), testsBelow(filepath.Join("..", ".."))) {
		t.Error(mistake)
	}
}

const coverageList, coverageTests = "docs/coverage.md", "docs/coverage-tests.md"

var (
	featureID     = regexp.MustCompile(`^[PMTNL][1-9][0-9]*$`)
	featureStatus = regexp.MustCompile(`^(yes|partial|form|no)(?:: (\S.*))?$`)
	seeFeature    = regexp.MustCompile(`^see ([PMTNL][0-9]+)$`)
	proofLine     = regexp.MustCompile(`^- ([^ :]+): (.+)$`)
	namedTests    = regexp.MustCompile("^([^ `]+): ((?:`[^`]+`(?:, |$))+)$")
	checkedByHand = regexp.MustCompile(`^by hand on (\S+): \S`)

	// counted are the columns of the table of sizes: all rows, what rclone gives, and the status.
	counted = []string{"rows", "full", "part", "nothing", "other", "yes", "partial", "form"}
)

type coverage struct {
	hasTest  func(place, name string) bool
	mistakes []string

	features map[string]*feature
	order    []string                  // of the features in the list
	counts   map[string]map[string]int // by the titles of the sections
	sizes    map[string]sizeLine       // the table of sizes, by its first column
}

// feature is a row of the list.
type feature struct {
	line   int
	status string // its first word
	see    string // the row that has the status, if this one only points there
	proofs int    // the line with its tests, or 0
	tests  string // the row that has the tests, if that line only points there
}

type sizeLine struct {
	line  int
	cells []string
}

// coverageMistakes says for each wrong line of the two files what to do.
func coverageMistakes(list, tests string, hasTest func(place, name string) bool) []string {
	c := &coverage{hasTest: hasTest, features: map[string]*feature{}, counts: map[string]map[string]int{"Total": {}}, sizes: map[string]sizeLine{}}
	c.readList(list)
	c.compareSizes()
	c.readTests(tests)
	for _, id := range c.order {
		if f := c.features[id]; f.proofs == 0 && f.needsTests() {
			c.wrong(coverageList, f.line, "%s is %q, but %s has no line for it: name its tests there, or write \"no\" here", id, f.status, coverageTests)
		}
	}
	return c.mistakes
}

func (c *coverage) wrong(file string, line int, format string, args ...any) {
	c.mistakes = append(c.mistakes, fmt.Sprintf("%s:%d: ", file, line)+fmt.Sprintf(format, args...))
}

func (f *feature) needsTests() bool { return f.status == "yes" || f.status == "partial" }

func cellsOf(line string) []string {
	cells := strings.Split(strings.ReplaceAll(line, `\|`, "\x00"), "|")
	for i, cell := range cells {
		cells[i] = strings.TrimSpace(strings.ReplaceAll(cell, "\x00", `\|`))
	}
	return cells[1:max(1, len(cells)-1)]
}

func (c *coverage) readList(list string) {
	section, header := "", []string(nil)
	for i, line := range strings.Split(list, "\n") {
		i++
		if title, ok := strings.CutPrefix(line, "## "); ok {
			section = title
		}
		if !strings.HasPrefix(line, "|") {
			header = nil
			continue
		}
		cells := cellsOf(line)
		switch {
		case header == nil:
			header = cells
		case strings.HasPrefix(line, "|---"):
		case header[0] == "Heading":
			c.sizes[cells[0]] = sizeLine{i, cells[1:]}
		case slices.Index(header, "Status") > 0: // the table that explains the words begins with it
			c.readFeature(i, section, header, cells)
		}
	}
	for _, id := range c.order {
		f := c.features[id]
		if other := c.features[f.see]; f.see == "" {
			continue
		} else if other == nil || other.see != "" {
			c.wrong(coverageList, f.line, "%s points to %s, which has no status of its own: name the row that has one", id, f.see)
		} else if other.status != f.status {
			c.wrong(coverageList, f.line, "%s is %q, and %s, to which it points, is %q: give both the same status", id, f.status, f.see, other.status)
		}
	}
}

func (c *coverage) readFeature(line int, section string, header, cells []string) {
	if len(cells) != len(header) {
		c.wrong(coverageList, line, "the row has %d cells, and its table has %d: write \\| for a | inside of a cell", len(cells), len(header))
		return
	}
	id, _, _ := strings.Cut(cells[0], " ")
	if !featureID.MatchString(id) {
		c.wrong(coverageList, line, "the row begins with %q: give it a letter and a number of its own, such as P200", id)
		return
	}
	if first := c.features[id]; first != nil {
		c.wrong(coverageList, line, "%s is the row in line %d: take the next free number for this one", id, first.line)
		return
	}
	f := &feature{line: line}
	c.features[id], c.order = f, append(c.order, id)

	status := cells[slices.Index(header, "Status")]
	if found := featureStatus.FindStringSubmatch(status); found == nil || status == "partial" {
		c.wrong(coverageList, line, "%s has the status %q: write \"yes\", \"partial: what is missing\", \"form\" or \"no\"; a few words can follow each of them after a colon", id, status)
	} else {
		f.status = found[1]
		if see := seeFeature.FindStringSubmatch(found[2]); see != nil {
			f.see = see[1]
		}
	}
	if f.status == "form" && id[0] != 'P' {
		c.wrong(coverageList, line, "%s has the status \"form\", which only a provider can have: write \"no\"", id)
	}

	gives := regexp.MustCompile("[a-z]+").FindString(cells[slices.Index(header, "What rclone gives")])
	if !slices.Contains([]string{"full", "part", "nothing"}, gives) {
		gives = "other"
	}
	if c.counts[section] == nil {
		c.counts[section] = map[string]int{}
	}
	for _, count := range []map[string]int{c.counts[section], c.counts["Total"]} {
		count["rows"]++
		count[gives]++
		count[f.status]++
	}
}

func (c *coverage) compareSizes() {
	for _, heading := range slices.Sorted(maps.Keys(c.counts)) {
		var numbers []string
		for _, what := range counted {
			numbers = append(numbers, fmt.Sprint(c.counts[heading][what]))
		}
		want := "| " + heading + " | " + strings.Join(numbers, " | ") + " |"
		if got, ok := c.sizes[heading]; !ok {
			c.wrong(coverageList, 1, "the table of sizes has no line for %q: add %s", heading, want)
		} else if !slices.Equal(got.cells, numbers) {
			c.wrong(coverageList, got.line, "the numbers are not those of the rows: write %s", want)
		}
	}
}

func (c *coverage) readTests(tests string) {
	begun, last := false, 0
	for i, line := range strings.Split(tests, "\n") {
		i++
		isTitle := strings.HasPrefix(line, "## ")
		if begun = begun || isTitle; !begun || isTitle || line == "" {
			continue
		}
		found := proofLine.FindStringSubmatch(line)
		if found == nil {
			c.wrong(coverageTests, i, "this is no line for a row: write \"- P1: package: `TestName`\"")
			continue
		}
		id := found[1]
		f := c.features[id]
		if f == nil {
			c.wrong(coverageTests, i, "%s has no row %s: remove the line", coverageList, id)
			continue
		}
		if f.proofs != 0 {
			c.wrong(coverageTests, i, "%s has the line %d already: put all of its tests there", id, f.proofs)
			continue
		}
		f.proofs = i
		if !f.needsTests() && f.status != "" {
			c.wrong(coverageTests, i, "%s is %q in %s: remove the line, or change the status there", id, f.status, coverageList)
		}
		if at := slices.Index(c.order, id); at < last {
			c.wrong(coverageTests, i, "%s stands before %s in %s: put the line there here too", id, c.order[last], coverageList)
		} else {
			last = at
		}
		c.readProofs(i, id, f, found[2])
	}
	for _, id := range c.order {
		if f := c.features[id]; f.tests == "" {
			continue
		} else if other := c.features[f.tests]; other == nil || other.proofs == 0 || other.tests != "" {
			c.wrong(coverageTests, f.proofs, "%s points to %s, which names no tests: name them here, or a row that has some", id, f.tests)
		}
	}
}

func (c *coverage) readProofs(line int, id string, f *feature, proofs string) {
	if see := seeFeature.FindStringSubmatch(proofs); see != nil {
		f.tests = see[1]
		return
	}
	for proof := range strings.SplitSeq(proofs, "; ") {
		if day := checkedByHand.FindStringSubmatch(proof); day != nil {
			if _, err := time.Parse(time.DateOnly, day[1]); err != nil {
				c.wrong(coverageTests, line, "%s was checked by hand on %q: write the day as in 2026-12-31", id, day[1])
			}
			continue
		}
		named := namedTests.FindStringSubmatch(proof)
		if named == nil {
			c.wrong(coverageTests, line, "%s has %q: write \"package: `TestOne`, `TestTwo`\", \"ui/file.test.ts: `title`\", \"by hand on 2026-12-31: what was done\", or \"see P1\" alone", id, proof)
			continue
		}
		for name := range strings.SplitSeq(strings.Trim(named[2], "`"), "`, `") {
			if !c.hasTest(named[1], name) {
				c.wrong(coverageTests, line, "%s names the test %q, which is not in %s: write its new name or place, or look for another proof, or change the status", id, name, named[1])
			}
		}
	}
}

// testsBelow returns a function that says whether a package has a test, or a file of the screens one with this title. A title that is
// commented out or skipped does not count.
func testsBelow(root string) func(place, name string) bool {
	return func(place, name string) bool {
		at, pattern := filepath.Join(root, filepath.FromSlash(place)), `(?m)^func `+regexp.QuoteMeta(name)+`\(t \*testing\.T\)`
		files := []string{at}
		if strings.HasSuffix(place, ".ts") || strings.HasSuffix(place, ".tsx") {
			var quoted []string
			for _, quote := range []string{"'", `"`, "`"} {
				quoted = append(quoted, regexp.QuoteMeta(quote+strings.ReplaceAll(name, quote, `\`+quote)+quote))
			}
			pattern = `(?m)^\s*(?:test|it)\((?:` + strings.Join(quoted, "|") + `),`
		} else {
			files, _ = filepath.Glob(filepath.Join(at, "*_test.go"))
		}
		test := regexp.MustCompile(pattern)
		return slices.ContainsFunc(files, func(file string) bool {
			content, err := os.ReadFile(file)
			return err == nil && test.Match(content)
		})
	}
}

func TestTestsBelow(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"a/one_test.go": "package a\n\nfunc TestOne(t *testing.T) {}\n\n// func TestOld(t *testing.T) {}\nfunc TestMain(m *testing.M) {}\n",
		"a/two.go":      "package a\n\nfunc TestInTheProgram(t *testing.T) {}\n",
		"ui/x.test.ts": "test('one (and more)', () => {\ndescribe('all', () => {\n  it(\"it's here\", () => {\ntest('it\\'s there', () => {\n" +
			"// test('old', () => {\ntest.skip('later', () => {\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	has := testsBelow(root)
	for _, test := range []struct {
		place, name string
		want        bool
	}{
		{"a", "TestOne", true},
		{"a", "TestOn", false},
		{"a", "TestOld", false},
		{"a", "TestMain", false},
		{"a", "TestInTheProgram", false},
		{"b", "TestOne", false},
		{"ui/x.test.ts", "one (and more)", true},
		{"ui/x.test.ts", "one", false},
		{"ui/x.test.ts", "it's here", true},
		{"ui/x.test.ts", "it's there", true},
		{"ui/x.test.ts", "all", false},
		{"ui/x.test.ts", "old", false},
		{"ui/x.test.ts", "later", false},
		{"ui/y.test.ts", "one (and more)", false},
	} {
		if got := has(test.place, test.name); got != test.want {
			t.Errorf("%s %q: %t", test.place, test.name, got)
		}
	}
}

// Each rule finds its own mistake in two short files that are right otherwise, and nothing else.
func TestCoverageMistakes(t *testing.T) {
	const list = `# List
| Status | Evidence needed |
|---|---|
| maybe | this table only explains the words |

| Heading | Rows | rclone: full | part | nothing | other | Status: yes | partial | form |
|---|---|---|---|---|---|---|---|---|
| 1. Providers | 5 | 3 | 1 | 1 | 0 | 2 | 0 | 2 |
| 2. Others | 3 | 0 | 1 | 1 | 1 | 0 | 1 | 0 |
| Total | 8 | 3 | 2 | 2 | 1 | 2 | 1 | 2 |

## 1. Providers

| Protocol | What rclone gives | Status | Phase |
|---|---|---|---|
| P1 Disk | full: ` + "`local`" + ` | yes: as a disk | 1 |
| P2 Servers | **part**: \| | yes: see P1 | 1 |
| P3 Clouds | full | form | 1 |
| P4 More clouds | full | form: see P3 | 1 |
| P5 Others | nothing | no | 1 |

## 2. Others

| Feature | What rclone gives | Status | Phase |
|---|---|---|---|
| T10 Copy | part | partial: no folders | 1 |
| T9 Move | see 1 | no | 1 |
| T11 Paint | nothing | no: nobody wants it | 1 |

## 3. No rows

| Other | Table |
|---|---|
| of any | kind |
`
	const lastLines = "## 2. Others\n\n- T10: by hand on 2026-12-27: copied a file; a/b: `TestTwo`\n"
	const tests = "# Tests\n- not a row yet\n\n## 1. Providers\n\n- P1: a/b: `TestOne`, `TestTwo`; ui/a.test.ts: `it works, and well`\n- P2: see P1\n\n" +
		lastLines
	there := []string{"a/b TestOne", "a/b TestTwo", "ui/a.test.ts it works, and well"}
	for _, test := range []struct {
		name     string
		old, new string // in one of the two files
		want     []string
	}{
		{name: "everything is right"},
		{"no status", "| no | 1 |\n\n## 2", "| | 1 |\n\n## 2", []string{`docs/coverage.md:20: P5 has the status "": write "yes", `}},
		{"another word", "no: nobody", "never: nobody", []string{`docs/coverage.md:28: T11 has the status "never: nobody wants it": write "yes", `}},
		{"words without a colon", "no: nobody", "no, nobody", []string{`docs/coverage.md:28: T11 has the status "no, nobody wants it": write "yes", `}},
		{"nothing is said to be missing", "partial: no folders", "partial", []string{`docs/coverage.md:26: T10 has the status "partial": write "yes", "partial: what is missing"`,
			"docs/coverage.md:9: the numbers", "docs/coverage.md:10: the numbers"}},
		{"a form of something else", "| no | 1 |\n| T11", "| form | 1 |\n| T11", []string{`docs/coverage.md:27: T9 has the status "form", which only a provider can have`,
			"docs/coverage.md:9: the numbers are not those of the rows: write | 2. Others | 3 | 0 | 1 | 1 | 1 | 0 | 1 | 1 |", "docs/coverage.md:10: the numbers"}},
		{"a number twice", "| T9 ", "| T10 ", []string{"docs/coverage.md:27: T10 is the row in line 26: take the next free number", "docs/coverage.md:9: the numbers", "docs/coverage.md:10: the numbers"}},
		{"no number", "| T9 ", "| ", []string{`docs/coverage.md:27: the row begins with "Move": give it a letter and a number`, "docs/coverage.md:9: the numbers", "docs/coverage.md:10: the numbers"}},
		{"a | in a cell", `\|`, "|", []string{`docs/coverage.md:17: the row has 5 cells, and its table has 4: write \|`, "docs/coverage.md:8: the numbers", "docs/coverage.md:10: the numbers",
			"docs/coverage-tests.md:7: docs/coverage.md has no row P2: remove the line"}},
		{"a pointer to nothing", "yes: see P1", "yes: see P7", []string{"docs/coverage.md:17: P2 points to P7, which has no status of its own"}},
		{"a pointer to a pointer", "form: see P3", "form: see P4", []string{"docs/coverage.md:19: P4 points to P4, which has no status of its own"}},
		{"a pointer to another status", "form: see P3", "form: see P5", []string{`docs/coverage.md:19: P4 is "form", and P5, to which it points, is "no": give both the same status`}},
		{"a wrong number", "| 5 | 3 |", "| 5 | 4 |", []string{"docs/coverage.md:8: the numbers are not those of the rows: write | 1. Providers | 5 | 3 | 1 | 1 | 0 | 2 | 0 | 2 |"}},
		{"a wrong total", "| Total | 8", "| Total | 9", []string{"docs/coverage.md:10: the numbers are not those of the rows: write | Total | 8 | 3 | 2 | 2 | 1 | 2 | 1 | 2 |"}},
		{"a section without numbers", "| 2. Others | 3", "| 2. Other | 3", []string{`docs/coverage.md:1: the table of sizes has no line for "2. Others": add | 2. Others | 3 | 0 | 1 | 1 | 1 | 0 | 1 | 0 |`}},

		{"no tests", "- P2: see P1\n", "", []string{`docs/coverage.md:17: P2 is "yes", but docs/coverage-tests.md has no line for it`}},
		{"tests of what does not work", "- P2: see P1\n", "- P2: see P1\n- P5: see P1\n", []string{`docs/coverage-tests.md:8: P5 is "no" in docs/coverage.md: remove the line, or change the status`}},
		{"tests of a form", "- P2: see P1\n", "- P2: see P1\n- P3: see P1\n", []string{`docs/coverage-tests.md:8: P3 is "form" in docs/coverage.md: remove the line`}},
		{"tests of no row", "- P2: see P1\n", "- P2: see P1\n- P8: see P1\n", []string{"docs/coverage-tests.md:8: docs/coverage.md has no row P8: remove the line"}},
		{"two lines", "- P2: see P1\n", "- P2: see P1\n- P2: a/b: `TestOne`\n", []string{"docs/coverage-tests.md:8: P2 has the line 7 already: put all of its tests there"}},
		{"another order", "- P2: see P1\n\n" + lastLines, lastLines + "- P2: see P1\n", []string{"docs/coverage-tests.md:10: P2 stands before T10 in docs/coverage.md: put the line there here too"}},
		{"no line for a row", "- P2: see P1\n", "- P2: see P1\nmore of it\n", []string{"docs/coverage-tests.md:8: this is no line for a row: write"}},
		{"a line that points to nothing", "- P2: see P1", "- P2: see P5", []string{"docs/coverage-tests.md:7: P2 points to P5, which names no tests: name them here"}},
		{"a line that points to itself", "- P2: see P1", "- P2: see P2", []string{"docs/coverage-tests.md:7: P2 points to P2, which names no tests: name them here"}},
		{"a test that is gone", "`TestTwo`; ui", "`TestThree`; ui", []string{`docs/coverage-tests.md:6: P1 names the test "TestThree", which is not in a/b: write its new name`}},
		{"a title that has changed", "`it works, and well`", "`it works`", []string{`docs/coverage-tests.md:6: P1 names the test "it works", which is not in ui/a.test.ts`}},
		{"a test without its package", "a/b: `TestTwo`\n", "`TestTwo`\n", []string{"docs/coverage-tests.md:11: T10 has \"`TestTwo`\": write \"package: "}},
		{"a check on no day", "on 2026-12-27", "on 27.12.2026", []string{`docs/coverage-tests.md:11: T10 was checked by hand on "27.12.2026": write the day as in`}},
		{"a check without its result", "2026-12-27: copied a file", "2026-12-27", []string{`docs/coverage-tests.md:11: T10 has "by hand on 2026-12-27": write`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if n := strings.Count(list+tests, test.old); test.old != "" && n != 1 {
				t.Fatalf("%q is there %d times", test.old, n)
			}
			change := func(text string) string {
				if test.old == "" {
					return text
				}
				return strings.Replace(text, test.old, test.new, 1)
			}
			got := coverageMistakes(change(list), change(tests), func(place, name string) bool { return slices.Contains(there, place+" "+name) })
			if !slices.EqualFunc(got, test.want, strings.HasPrefix) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(test.want, "\n"))
			}
		})
	}
}
