package catalog

import (
	"bufio"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"

	"github.com/rclone/rclone/fs"
)

// Words in names and help texts of options that may start a program, read a local
// file, carry a password in an address, become a part of the name of a server or weaken the encryption.
var (
	suspiciousName = regexp.MustCompile(`(?i)command|cmd|exec|_file|path|profile|env_|ssh|ur[li]$|_url|endpoint|proxy|insecure|certificate|cipher|tls|https|protocol|protection|redirect|socket|ask_|region|zone|satellite|hostname`)
	suspiciousHelp = regexp.MustCompile(`(?i)command to|command used|path or command|cli tool|executable|binary\.|path to a|path to the|path to pem|optional path|json file|credentials file|environment variable|user:pass|http://|unencrypted|insecure|verification`)
)

// TestReviewedOptions compares every option that deserves a look with the reviewed
// list, so an rclone upgrade cannot add or change one unnoticed. Names and help texts
// are only a hint, so the list also holds all options with a special class, and the
// ones that rclone calls sensitive and policy does not treat as secrets.
func TestReviewedOptions(t *testing.T) {
	const file = "../../policy/testdata/options.txt"
	reviewed := readReviewed(t, file)
	used := map[string]bool{}
	for _, ri := range fs.Registry {
		if ri.Hide {
			continue // an alias of a visible provider
		}
		for i := range ri.Options {
			o := &ri.Options[i]
			key, class := ri.Name+"."+o.Name, classify(ri.Name, o)
			ordinary := class == policy.Secret || class == policy.Plain && !o.Sensitive
			if ordinary && !suspiciousName.MatchString(o.Name) && !suspiciousHelp.MatchString(o.Help) {
				continue
			}
			entry := key
			if _, ok := reviewed[entry]; !ok {
				entry = "*." + o.Name
			}
			switch want, ok := reviewed[entry]; {
			case !ok:
				help, _, _ := strings.Cut(o.Help, "\n")
				t.Errorf("not in %s: %s = %s # %s", file, key, class, help)
			case want != string(class):
				t.Errorf("%s has class %s, reviewed as %s", key, class, want)
			}
			used[entry] = true
		}
	}
	for key := range reviewed {
		if !used[key] {
			t.Errorf("%s is in %s but no longer needs to be", key, file)
		}
	}
}

// readReviewed reads lines of the form "provider.option = class # note". The provider
// * stands for all providers without a line of their own.
func readReviewed(t *testing.T, name string) map[string]string {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reviewed := map[string]string{}
	for lines := bufio.NewScanner(f); lines.Scan(); {
		line, note, _ := strings.Cut(lines.Text(), "#")
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, class, _ := strings.Cut(line, "=")
		key, class = strings.TrimSpace(key), strings.TrimSpace(class)
		if _, twice := reviewed[key]; twice {
			t.Errorf("%s is listed twice", key)
		}
		if class == string(policy.Plain) && strings.TrimSpace(note) == "" {
			t.Errorf("%s: say why it is harmless", key)
		}
		reviewed[key] = class
	}
	return reviewed
}

// TestHiddenProvidersAreAliases makes sure that skipping hidden providers above
// skips nothing but old names.
func TestHiddenProvidersAreAliases(t *testing.T) {
	var aliases []string
	for _, ri := range fs.Registry {
		aliases = append(aliases, ri.Aliases...)
	}
	for _, ri := range fs.Registry {
		if ri.Hide && !slices.Contains(aliases, ri.Name) {
			t.Errorf("provider %s is hidden and not an alias", ri.Name)
		}
	}
}
