package winfspfront

import (
	"testing"
)

// What Windows says about its drives, as it was read on a real one, with other names.
func TestWhatIsBehindADrive(t *testing.T) {
	for _, test := range []struct{ target, leads, what string }{
		{`\Device\HarddiskVolume3`, "", "a disk of this computer"},
		{`\Device\CdRom0`, "", "a drive for CDs of this computer"},
		{`\??\C:\Users\ada`, `C:\Users\ada`, `another name for C:\Users\ada`},
		{`\??\S:\`, `S:\`, `another name for S:\`},
		{`\??\UNC\nas\photos\2026`, `\\nas\photos\2026`, `the drive of the shared folder \\nas\photos\2026`},
		{`\Device\LanmanRedirector\;Z:000000000004c1d2\nas\photos`, `\\nas\photos`, `the drive of the shared folder \\nas\photos`},
		{`\Device\WinFsp.Mup\;T:00000000000abcde\filebridge\NAS`, `\\filebridge\NAS`, `the drive of the shared folder \\filebridge\NAS`},
		{`\Device\Volume{1f0c-22}\filebridge\NAS`, `\\?\GLOBALROOT\Device\Volume{1f0c-22}\filebridge\NAS`, "a drive that another engine of filebridge shows"},
		{`\Device\Volume{1f0c-22}\rclone\NAS`, "", "a disk of this computer"},
		{"", "", "a disk of this computer"}, // Windows says that there is a drive, and not what it is
	} {
		if leads, what := leadsTo(test.target), whatIs(test.target); leads != test.leads || what != test.what {
			t.Errorf("%s: %q, %q", test.target, leads, what)
		}
	}
	if got := deviceOf(`\Device\Volume{1f0c-22}\filebridge\a}\b`); got != `\Device\Volume{1f0c-22}` {
		t.Errorf("the device is %q", got)
	}
	all := drivesFrom(map[string]string{"C:": `\Device\HarddiskVolume3`, "S:": `\Device\LanmanRedirector\;S:01\nas\photos`}, map[string]string{"S:": `\\nas\photos`, "P:": `\\nas\private`},
		map[string]bool{"C:": true, "E:": true, "P:": true})
	if len(all) != 4 || all["C:"].IsAway || all["S:"].IsAway || !all["E:"].IsAway || all["E:"].IsKept || !all["P:"].IsKept || all["P:"].What != `the shared folder \\nas\private` {
		t.Errorf("all drives: %+v", all)
	}
}
