package rcl

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"

	"github.com/rclone/rclone/backend/b2"
	"github.com/rclone/rclone/backend/box"
	"github.com/rclone/rclone/backend/drive"
	"github.com/rclone/rclone/backend/googlecloudstorage"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/fs"
)

// The name of the bucket is in the address of an object, or in front of it. Two objects of one server must never be taken for each other.
func TestStampOfAnAddress(t *testing.T) {
	r, s := testRuntime(t, nil)
	for name, test := range map[string]struct {
		root    string
		options map[string]string
		address string
		remote  string
		isIt    bool
	}{
		"path":                  {"photos", map[string]string{"endpoint": "https://nas:9000"}, "nas:9000/photos/a/b c", "a/b c", true},
		"all buckets":           {"", map[string]string{"endpoint": "https://nas:9000"}, "nas:9000/photos/a", "photos/a", true},
		"below an address":      {"photos", map[string]string{"endpoint": "https://nas:9000/s3/"}, "nas:9000/s3/photos/a", "a", true},
		"host":                  {"photos", map[string]string{"provider": "AWS", "region": "eu-west-1", "force_path_style": "false"}, "photos.s3.eu-west-1.amazonaws.com/a", "a", true},
		"host, another object":  {"photos", map[string]string{"provider": "AWS", "region": "eu-west-1", "force_path_style": "false"}, "photos.s3.eu-west-1.amazonaws.com/photos/a", "a", false},
		"path, another object":  {"photos", map[string]string{"endpoint": "https://nas:9000"}, "nas:9000/photos/x/a", "a", false},
		"path, a bucket called": {"nas", map[string]string{"endpoint": "https://nas.home:9000"}, "nas.home:9000/nas/a", "a", true},
		"without an answer":     {"photos", map[string]string{"endpoint": "https://nas:9000"}, "nas:9000/photos/b", "a", false},
	} {
		_ = s.Add(store.Connection{ID: "c_1", Label: "c_1", Type: "s3", Root: test.root, Options: test.options})
		if err := r.Use(t.Context(), []string{"c_1"}, func(ctx context.Context, b []*Backend) error {
			said := &tags{asked: map[string]string{test.address: `"one"`}, listed: map[string]string{}}
			want := ""
			if test.isIt {
				want = "etag:one"
			}
			if got := said.tagOf(b[0].Fs.(*s3.Fs), test.remote); got != want {
				t.Errorf("%s: %q, want %q", name, got, want)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		r.Invalidate("c_1")
	}
}

func TestStampOfATag(t *testing.T) {
	for tag, want := range map[string]string{`"a1"`: "etag:a1", "a1": "etag:a1", `W/"a1"`: "etag:a1", `"a1-3"`: "etag:a1-3", `""`: "", "": ""} {
		if got := TagStamp(tag); got != want {
			t.Errorf("%s: %q, want %q", tag, got, want)
		}
	}
}

// What a service says of a file in a list has to stay where the engine looks for it.
func TestStampsOfServices(t *testing.T) {
	set := func(o fs.Object, field, value string) fs.DirEntry {
		t.Helper()
		*(*string)(reflect.ValueOf(o).Elem().FieldByName(field).Addr().UnsafePointer()) = value
		return o
	}
	for name, test := range map[string]struct {
		entry       fs.DirEntry
		stamp, hash string
	}{
		"google cloud storage":          {set(&googlecloudstorage.Object{}, "md5sum", "AB12"), "md5:ab12", "md5:ab12"},
		"google drive":                  {set(&drive.Object{}, "md5sum", "ab12"), "md5:ab12", "md5:ab12"},
		"box":                           {set(&box.Object{}, "sha1", "ab12"), "sha1:ab12", "sha1:ab12"},
		"b2":                            {set(&b2.Object{}, "id", "4_z1"), "id:4_z1", ""},
		"a file whose hash nobody says": {set(&drive.Object{}, "md5sum", ""), "", ""},
		"a folder":                      {fs.NewDir("a", time.Unix(5, 0)), "", ""},
	} {
		if stamp, sum := saysOf(t.Context(), test.entry); stamp != test.stamp || sum != test.hash {
			t.Errorf("%s: %q and %q, want %q and %q", name, stamp, sum, test.stamp, test.hash)
		}
	}
}
