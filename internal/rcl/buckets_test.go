package rcl

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/policy"

	"github.com/rclone/rclone/fs"
)

// Where the first name of a path is that of a bucket, nobody may encrypt it. rclone says that of a backend only once it is open, so the list
// of the policy is compared with the source.
func TestTopOfEachService(t *testing.T) {
	source := sourceOfRclone(t)
	says := regexp.MustCompile(`BucketBased:\s*true`)
	found := 0
	for _, ri := range fs.Registry {
		if ri.Hide || policy.Bases(ri.Name) != nil || ri.Name == "archive" || ri.Name == "cache" || ri.Name == onlyAWay { // the first ones pass on what is below them
			continue
		}
		folder := filepath.Join(source, "backend", strings.ReplaceAll(ri.Name, " ", ""))
		files, err := filepath.Glob(filepath.Join(folder, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 { // one that a test has made
			continue
		}
		hasBuckets := false
		for _, file := range files {
			text, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			hasBuckets = hasBuckets || says.Match(text)
		}
		if hasBuckets {
			found++
		}
		if top := policy.TopOf(ri.Name); (top != "") != hasBuckets {
			t.Errorf("%s: buckets at its top: %v, and the policy says %q", ri.Name, hasBuckets, top)
		}
	}
	if found < 11 {
		t.Errorf("only %d services with buckets", found)
	}
}
