package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/azureblob"
	"github.com/rclone/rclone/backend/b2"
	"github.com/rclone/rclone/backend/cloudinary"
	"github.com/rclone/rclone/backend/doi"
	"github.com/rclone/rclone/backend/googlecloudstorage"
	"github.com/rclone/rclone/backend/googlephotos"
	"github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/imagekit"
	"github.com/rclone/rclone/backend/internetarchive"
	"github.com/rclone/rclone/backend/linkbox"
	memorybackend "github.com/rclone/rclone/backend/memory"
	"github.com/rclone/rclone/backend/netstorage"
	"github.com/rclone/rclone/backend/qingstor"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/sia"
	"github.com/rclone/rclone/backend/swift"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// What MayWrite says without asking anybody is what canReplace says as soon as the connection is open.
func TestMayWrite(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	disk, dav, mem := localDisk(t), webDAV(t, nil), memory(t)
	ssh, _ := sftpServer(t, testssh.Config{})
	password := map[string]string{"password": obscure.MustObscure("crypt-pass-1")}
	lens := func(typ, remote string, more map[string]string) string {
		options := map[string]string{"remote": remote}
		for name, value := range more {
			options[name] = value
		}
		return connect(t, typ, "", options)
	}
	sshX, davX := ssh.id+":/", dav.id+":"
	for name, test := range map[string]struct {
		id  string
		can bool
	}{
		"a disk":                {disk.id, true},
		"SFTP":                  {ssh.id, true},
		"WebDAV":                {dav.id, true},
		"an object store":       {mem.id, false},
		"alias over SFTP":       {lens("alias", sshX, nil), true},
		"crypt over SFTP":       {lens("crypt", sshX, password), false},
		"crypt over WebDAV":     {lens("crypt", davX, password), true},
		"crypt over alias":      {lens("crypt", lens("alias", sshX, nil)+":", password), false},
		"hasher over WebDAV":    {lens("hasher", davX, nil), true},
		"hasher over SFTP":      {lens("hasher", sshX, nil), false},
		"crypt over a store":    {lens("crypt", mem.id+":x", password), false},
		"chunker over WebDAV":   {lens("chunker", davX, nil), false},
		"union":                 {connect(t, "union", "", map[string]string{"upstreams": davX + " " + sshX}), false},
		"a part of a combine":   {connect(t, "combine", "", map[string]string{"upstreams": "a=" + davX + " b=" + davX}), true},
		"a combine with a disk": {connect(t, "combine", "", map[string]string{"upstreams": "a=" + davX + " b=" + sshX}), false},
	} {
		err := files.MayWrite(wire.Location{Connection: test.id})
		if (err == nil) != test.can || err != nil && wire.CodeOf(err) != wire.CodeCannotWrite {
			t.Errorf("%s: got error %v, want one: %v", name, err, !test.can)
		}
		if can := withBackend(t, test.id, func(b *rcl.Backend) bool { return canReplace(b) == nil }); can != test.can {
			t.Errorf("%s: Replace works: %v", name, can)
		}
		// rclone puts what is behind an alias in its place.
		if knows := withBackend(t, test.id, hasRights); test.can && files.KnowsModes(wire.Location{Connection: test.id}) != knows {
			t.Errorf("%s: it knows permissions: %v", name, knows)
		}
	}
	wantCode(t, files.MayWrite(wire.Location{Connection: "c_unknown"}), wire.CodeNotFound)
	if files.KnowsModes(wire.Location{Connection: "c_unknown"}) || !files.KnowsModes(wire.Location{Connection: wire.LocalID}) {
		t.Error("who knows permissions?")
	}
}

// Whoever takes a new version of rclone has to look at each new type of connection.
func TestMayWriteKnowsEveryType(t *testing.T) {
	t.Parallel()
	for typ, f := range map[string]any{
		"azureblob": (*azureblob.Fs)(nil), "b2": (*b2.Fs)(nil), "cloudinary": (*cloudinary.Fs)(nil), "doi": (*doi.Fs)(nil), "google cloud storage": (*googlecloudstorage.Fs)(nil),
		"google photos": (*googlephotos.Fs)(nil), "http": (*http.Fs)(nil), "imagekit": (*imagekit.Fs)(nil), "internetarchive": (*internetarchive.Fs)(nil), "linkbox": (*linkbox.Fs)(nil),
		"memory": (*memorybackend.Fs)(nil), "netstorage": (*netstorage.Fs)(nil), "qingstor": (*qingstor.Fs)(nil), "s3": (*s3.Fs)(nil), "sia": (*sia.Fs)(nil), "swift": (*swift.Fs)(nil),
	} {
		if _, canMove := f.(fs.Mover); canMove || cannotReplace(typ) == "" {
			t.Errorf("%s can rename files: %v, and MayWrite refuses it: %v", typ, canMove, cannotReplace(typ) != "")
		}
	}
	// These can rename files and have real folders, or they are lenses over others.
	canMove := strings.Fields(`alias azurefiles box combine crypt dosya drime drive dropbox fichier filefabric filelu filen filescom ftp gofile hasher hdfs hidrive huaweidrive
		iclouddrive internxt jottacloud kdrive koofr local mailru mega onedrive opendrive pcloud pikpak pixeldrain premiumizeme protondrive putio quatrix seafile sftp shade sharefile smb
		sugarsync ulozto webdav yandex zoho`)
	for _, ri := range fs.Registry {
		if !strings.HasPrefix(ri.Name, "test") && cannotReplace(ri.Name) == "" && !slices.Contains(canMove, ri.Name) {
			t.Errorf("nobody has looked whether files of the type %q can be replaced", ri.Name)
		}
	}
}

func TestSHA256(t *testing.T) {
	everyServer(t, func(t *testing.T, to *target) {
		files := New(runtime)
		content := strings.Repeat("some text ", 30_000)
		to.write("docs/a.txt", content)
		at := to.at("docs/a.txt")
		seen, err := files.Look(t.Context(), at)
		if err != nil {
			t.Fatal(err)
		}
		want := sha256.Sum256([]byte(content))
		for range 2 { // the connection goes on working
			if got, err := files.SHA256(t.Context(), at, seen); err != nil || got != hex.EncodeToString(want[:]) {
				t.Errorf("got %q, %v", got, err)
			}
		}
		other := seen
		other.Size = new(*seen.Size + 1)
		_, err = files.SHA256(t.Context(), at, other)
		wantCode(t, err, wire.CodeChanged)
		if _, err = files.SHA256(t.Context(), to.at("docs/none.txt"), seen); err == nil {
			t.Error("a missing file has a hash")
		}
	})
}
