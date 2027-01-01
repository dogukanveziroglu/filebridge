// Package testdesktop is the side of a desktop that shows icons, for tests.
package testdesktop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type mac struct{ t testing.TB }

// Here returns the desktop of this computer.
func Here(t testing.TB) Side { return mac{t} }

// The first lines of each script: item is our icon in the menu bar, as the programs for people who cannot see find it. System Events may only do that if the
// user has allowed it, as on the computers of the CI.
const script = `
const all = Application('System Events').processes.whose({name: 'filebridge'})();
let item = null;
for (const p of all) for (const bar of p.menuBars()) for (const i of bar.menuBarItems()) item = i;
const words = %s;
`

func (m mac) run(code string, words ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	list, _ := json.Marshal(words)
	c := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", fmt.Sprintf(script, list)+code)
	var errOut bytes.Buffer
	c.Stderr = &errOut
	out, err := c.Output()
	if err != nil {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSuffix(string(out), "\n"), err
}

func (m mac) HasIcon() bool {
	out, err := m.run(`item !== null`)
	if err != nil {
		m.t.Log(err)
	}
	return out == "true"
}

func (m mac) Text() string {
	out, err := m.run(`
const out = [];
function walk(menu, before) {
	for (const i of menu.menuItems()) {
		out.push(before + (i.name() || '---'));
		if (i.menus.length > 0) walk(i.menus[0], before + '  ');
	}
}
if (item !== null) walk(item.menus[0], '');
out.join('\n') + '\n'`)
	if err != nil {
		return "the menu cannot be read: " + err.Error()
	}
	return out
}

func (m mac) Click(words ...string) error {
	_, err := m.run(`
let menu = item.menus[0];
words.forEach((word, n) => {
	const line = menu.menuItems.byName(word);
	if (!line.enabled()) throw new Error(word + ' cannot be clicked');
	if (n === words.length - 1) line.click(); else menu = line.menus[0];
});`, words...)
	return err
}

func (m mac) Picture(file string) {
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		_, _ = m.run(`item.click()`) // which can last until the menu is closed
	}()
	time.Sleep(3 * time.Second)
	if out, err := exec.Command("/usr/sbin/screencapture", "-x", file).CombinedOutput(); err != nil {
		m.t.Logf("no picture: %v: %s", err, out)
	}
	_, _ = m.run(`Application('System Events').keyCode(53)`)
	<-opened
}
