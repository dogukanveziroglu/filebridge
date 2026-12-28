package catalog

import (
	"bufio"
	"maps"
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

// TestReviewedEffects compares what a change of each option does to a saved connection with the reviewed list. An option that nobody has
// looked at could send a saved password to another server, or lead transfers and the trash to other files, without a question.
func TestReviewedEffects(t *testing.T) {
	const file = "../../policy/testdata/effects.txt"
	reviewed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{} // by provider, effect and option
	for line := range strings.Lines(string(reviewed)) {
		line, _, _ = strings.Cut(line, "#")
		row, names, _ := strings.Cut(line, ":")
		for name := range strings.FieldsSeq(names) {
			provider, effect, _ := strings.Cut(strings.TrimSpace(row), " = ")
			name, again := strings.CutSuffix(name, "*")
			if want[provider+"."+name] = effect; again {
				want[provider+"."+name] += "*"
			}
		}
	}
	seen := map[string]bool{}
	for _, ri := range fs.Registry {
		for i := range ri.Options {
			o := &ri.Options[i]
			key, class := ri.Name+"."+o.Name, classify(ri.Name, o)
			isInNoForm := slices.Contains(onOthers, ri.Name) && policy.Bases(ri.Name) == nil
			if ri.Hide || isInNoForm || seen[key+string(class)] {
				continue // a name can be there several times
			}
			seen[key+string(class)] = true
			effect := string(policy.EffectOf(class, ri.Name, o.Name))
			if policy.NeedsSignIn(ri.Name, o.Name) {
				effect += "*"
			}
			if effect != want[key] {
				t.Errorf("a change of %s: %s, reviewed as %q", key, effect, want[key])
			}
			delete(want, key)
		}
	}
	for key := range want {
		t.Errorf("%s is in %s, but not in rclone", key, file)
	}
}

// onOthers are built on other connections. The folders on which one of them is built never change, see policy.Bases. Two of them are no type of
// filebridge.
var onOthers = []string{"alias", "archive", "cache", "chunker", "combine", "compress", "crypt", "hasher", "union"}

// TestReviewedAccess compares the options that say who can read what is uploaded, and their values, with those of rclone.
func TestReviewedAccess(t *testing.T) {
	isAbout := regexp.MustCompile(`(?i)(^|_)acl|public`)
	names, open := map[string]bool{}, map[string]bool{}
	for _, ri := range fs.Registry {
		for i := range ri.Options {
			o := &ri.Options[i]
			if key := ri.Name + "." + o.Name; !ri.Hide && isAbout.MatchString(o.Name) {
				names[key] = policy.EffectOf(classify(ri.Name, o), ri.Name, o.Name) == policy.Opens
				for _, e := range o.Examples {
					if policy.MakesPublic(ri.Name, o.Name, e.Value) {
						open[key+"="+e.Value] = true
					}
				}
			}
		}
	}
	if want := map[string]bool{"azureblob.public_access": true, "google cloud storage.bucket_acl": true, "google cloud storage.object_acl": true, "s3.acl": true, "s3.bucket_acl": true,
		"filen.public_key": false, "imagekit.public_key": false}; !maps.Equal(names, want) {
		t.Errorf("the options are %v, want %v", names, want)
	}
	want := []string{"azureblob.public_access=blob", "azureblob.public_access=container",
		"google cloud storage.bucket_acl=authenticatedRead", "google cloud storage.bucket_acl=publicRead", "google cloud storage.bucket_acl=publicReadWrite",
		"google cloud storage.object_acl=authenticatedRead", "google cloud storage.object_acl=publicRead",
		"s3.acl=authenticated-read", "s3.acl=public-read", "s3.acl=public-read-write",
		"s3.bucket_acl=authenticated-read", "s3.bucket_acl=public-read", "s3.bucket_acl=public-read-write"}
	if got := slices.Sorted(maps.Keys(open)); !slices.Equal(got, want) {
		t.Errorf("open to everybody are %q, want %q", got, want)
	}
}

// Every type with a reference is built on others in one of the ways that filebridge knows, or not at all.
func TestTypesWithReferences(t *testing.T) {
	blocked := []string{"archive", "cache"}
	var found []string
	for _, ri := range fs.Registry {
		if ri.Hide {
			continue
		}
		isReference := slices.ContainsFunc(ri.Options, func(o fs.Option) bool { return classify(ri.Name, &o) == policy.Reference })
		form, err := Catalog{}.Provider(ri.Name)
		if err != nil {
			t.Fatal(err)
		}
		isBuilt := policy.Bases(ri.Name) != nil
		if isReference {
			found = append(found, ri.Name)
		}
		if isBuilt != (isReference && !slices.Contains(blocked, ri.Name)) || isBuilt != (form.BuildsOn != nil) || isBuilt != (policy.IsLens(ri.Name) != policy.IsReadOnly(ri.Name)) {
			t.Errorf("%s: reference %v, built on others %v, lens %v, read-only %v", ri.Name, isReference, isBuilt, policy.IsLens(ri.Name), policy.IsReadOnly(ri.Name))
		}
	}
	if slices.Sort(found); !slices.Equal(found, onOthers) {
		t.Errorf("types with a reference are %q, want %q", found, onOthers)
	}
}
