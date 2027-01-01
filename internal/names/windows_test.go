package names

import "testing"

func TestCutDrive(t *testing.T) {
	for path, want := range map[string][2]string{
		"C:":                {"C:", ""},
		"c:":                {"C:", ""},
		"C:/":               {"C:", ""},
		"c:/Users/me/a:b":   {"C:", "Users/me/a:b"},
		"Z:/ä/ö":            {"Z:", "ä/ö"},
		"C:Users":           {}, // in the folder in which the drive was left, which nobody here knows
		"":                  {},
		"/":                 {},
		"/C:/Users":         {},
		"Users/C:":          {},
		"C":                 {},
		"CC:/x":             {},
		"1:/x":              {},
		"[:/x":              {}, // the character after Z
		"@:/x":              {}, // and the one before A
		`\\server\share\a`:  {},
		`C:\Users`:          {},
		"C：/Users":          {}, // a folder that is called like that
		`//server/share/a`:  {},
		"local:C:/anything": {},
	} {
		drive, rest, ok := CutDrive(path)
		if drive != want[0] || rest != want[1] || ok != (want[0] != "") {
			t.Errorf("CutDrive(%q) = %q, %q, %v; want %q", path, drive, rest, ok, want)
		}
	}
}

func TestPathsAsPeopleWriteThem(t *testing.T) {
	for path, want := range map[string][2]string{ // elsewhere, and on Windows
		"home/me":  {"/home/me", "home/me"},
		"C:/Users": {"/C:/Users", "C:/Users"},
		"C:":       {"/C:", "C:/"},
		"":         {"/", "/"},
	} {
		if got := [2]string{onComputer(path, false), onComputer(path, true)}; got != want {
			t.Errorf("%q is shown as %q, want %q", path, got, want)
		}
	}
}

func TestUsual(t *testing.T) {
	for path, want := range map[string]string{
		`\\?\C:\Users\me`:          `C:\Users\me`,
		`\\?\C:\`:                  `C:\`,
		`\\?\UNC\server\share\a`:   `\\server\share\a`,
		`\\?\unc\server\share`:     `\\server\share`,
		`C:\Users`:                 `C:\Users`,
		`\\server\share`:           `\\server\share`,
		`\\?\Volume{0a-1b}\folder`: `\\?\Volume{0a-1b}\folder`,
		`\??\C:\Users\me`:          `C:\Users\me`,
		`\??\UNC\server\share\a`:   `\\server\share\a`,
		`\??\Volume{0a-1b}\folder`: `\??\Volume{0a-1b}\folder`,
		`\\?\`:                     `\\?\`,
		`/home/me`:                 `/home/me`,
		``:                         ``,
	} {
		if got := Usual(path); got != want {
			t.Errorf("Usual(%q) = %q, want %q", path, got, want)
		}
	}
	for path, want := range map[string]bool{
		`\\server\share\a`: true, `//server/share`: true, `\\?\UNC\server\share`: true, `\\.\NUL`: true, `\\?\Volume{0a-1b}\`: true,
		`\??\UNC\server\share`: true, `/??/unc/server/share`: true, `\??\pipe\a`: true, `\??\C:\Users`: false, `/??/C:/Users`: false,
		`\\?\C:\Users`: false, `C:\Users`: false, `C:/Users`: false, `\Users`: false, ``: false,
	} {
		if got := IsNetworkPath(path); got != want {
			t.Errorf("IsNetworkPath(%q) = %v", path, got)
		}
	}
}

func TestIsDevice(t *testing.T) {
	for name, want := range map[string]bool{
		"CON": true, "con": true, "Nul": true, "nul.txt": true, "NUL.tar.gz": true, "aux ": true, "AUX .c": true, "prn": true,
		"COM1": true, "com9.log": true, "LPT1": true, "COM¹": true, "lpt³.x": true, "CONIN$": true, "conout$": true, "con:x": true,
		"COM": false, "COM0": false, "COM10": false, "LPT": false, "CONTRACT": false, "con-1": false, ".con": false, "nul_": false,
		"": false, ".": false, "a.nul": false, "console.log": false, "com1 2": false, "COM 1": false, "CO": false,
	} {
		if got := IsDevice(name); got != want {
			t.Errorf("IsDevice(%q) = %v", name, got)
		}
	}
}

func TestPathsInATextOfWindows(t *testing.T) {
	for text, want := range map[string]string{
		`open \\?\C:\Users\me\a b.txt: Access is denied.`:  `open C:/Users/me/a b.txt: Access is denied.`,
		`rename \\?\C:\a \\?\C:\b c: it is in use`:         `rename C:/a C:/b c: it is in use`,
		`rename C:\a D:\b: the disks are not the same`:     `rename C:/a D:/b: the disks are not the same`,
		`"\\\\?\\C:\\Users\\me" was not found`:             `"C:/Users/me" was not found`,
		`"C:\\Users" and “D:\x y” are two`:                 `"C:/Users" and “D:/x y” are two`,
		`"C:/Users/me/a.txt" is a file, and \ in it stays`: `"C:/Users/me/a.txt" is a file, and \ in it stays`,
		`\\server\share\a is not here`:                     `\\server\share\a is not here`,
		`nas:docs\a, abc:\x and the disk C: stay`:          `nas:docs\a, abc:\x and the disk C: stay`,
		"": "",
	} {
		if got := PathsIn(text); got != want {
			t.Errorf("%s\nis   %s\nwant %s", text, got, want)
		}
	}
}
