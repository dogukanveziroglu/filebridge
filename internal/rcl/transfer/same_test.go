package transfer

import (
	"context"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
)

// Two folders with the same things in them are one, because a link leads back, or a folder and a copy of it. A server that knows which has to say it, and
// nobody may guess for one that does not.
func TestIsSameFolder(t *testing.T) {
	t.Parallel()
	const all, nearly, nothing = "all", "nearly all", "nothing" // nearly: not what is behind a link that leads somewhere else
	sftp := func(config testssh.Config) func(t testing.TB) *target {
		return func(t testing.TB) *target { to, _ := sftpOn(t, config); return to }
	}
	ftp := func(config ftpConfig) func(t testing.TB) *target {
		return func(t testing.TB) *target { return ftpServer(t, config) }
	}
	for name, server := range map[string]struct {
		make  func(t testing.TB) *target
		tells string
	}{
		"local":                          {func(t testing.TB) *target { return localDisk(t) }, all},
		"openssh":                        {func(t testing.TB) *target { return openSSH(t, nil) }, all},
		"sftp that only reads links":     {sftp(testssh.Config{Links: testssh.Honest}), nearly},
		"sftp with links as in ProFTPD":  {sftp(testssh.Config{Links: testssh.LikeProFTPD}), nearly},
		"sftp that follows all links":    {sftp(testssh.Config{Links: testssh.NoLstat}), nearly},
		"sftp that says nothing of them": {sftp(testssh.Config{Links: testssh.NoReadlink}), nothing},
		"smb":                            {func(t testing.TB) *target { return smbShare(t, "data", nil) }, all},
		"webdav":                         {func(t testing.TB) *target { return webDAV(t, nil) }, nothing},
		"ftp":                            {ftp(ftpConfig{followsLinks: true}), nothing},
		"ftp like ProFTPD":               {ftp(ftpConfig{facts: "proftpd", followsLinks: true}), all},
		"ftp like Pure-FTPd":             {ftp(ftpConfig{facts: "pure-ftpd"}), all},
		"real proftpd":                   {func(t testing.TB) *target { return realFTP(t, "proftpd", "") }, all},
		"real vsftpd":                    {func(t testing.TB) *target { return realFTP(t, "vsftpd", "") }, nothing},
		"real apache":                    {func(t testing.TB) *target { return realApache(t).target }, nothing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to := server.make(t)
			for _, path := range []string{"docs/a", "docs/in/b", "mirror/a", "mirror/in/b"} {
				to.write(path, "the same")
			}
			link(t, to.root, "docs/in/up", "..")
			link(t, to.root, "docs/in/top", "../..")
			link(t, to.root, "docs/in/other", "../../mirror")
			asks := func(above, below string) (isSame, isKnown bool, err error) {
				var said struct{ isSame, isKnown bool }
				err = runtime.UseSoon(t.Context(), to.id, func(ctx context.Context, b *rcl.Backend) (err error) {
					said.isSame, said.isKnown, err = b.IsSameFolder(ctx, above, below)
					return err
				})
				return said.isSame, said.isKnown, err
			}
			for _, one := range []struct {
				above, below        string
				isSame, isElsewhere bool
			}{
				{"docs", "docs/in", false, false}, {"", "docs", false, false}, {"docs", "docs/in/up", true, false}, {"", "docs/in/top", true, false}, {"docs", "docs/in/top/docs", true, false},
				{"docs", "docs/in/up/in/up", true, false}, {"docs/in", "docs/in/up/in", true, false}, {"docs", "docs/in/other", false, true}, {"docs/in", "docs/in/other/in", false, true},
			} {
				isTold := server.tells == all || server.tells == nearly && !one.isElsewhere
				if isSame, isKnown, err := asks(one.above, one.below); err != nil || isKnown != isTold || isSame != (isTold && one.isSame) {
					t.Errorf("%q and %q: same %t, known %t, %v", one.above, one.below, isSame, isKnown, err)
				}
			}
			if _, isKnown, err := asks("docs", "docs/gone"); isKnown || server.tells == all && err == nil {
				t.Errorf("a folder that is not there: known %t, %v", isKnown, err)
			}
		})
	}
}
