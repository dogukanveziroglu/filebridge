package desktop

import "testing"

// Windows knows more endings than the list, and nothing that people open every day is among them.
func TestDangerousOnWindows(t *testing.T) {
	for name, want := range map[string]bool{
		"setup.exe": true, "setup.EXE. ": true, "install.msi": true, "link.lnk": true, "page.hta": true,
		"a.docx": false, "a.jpg": false, "a.txt": false, "a.pdf": false, "README": false, "README.": false,
	} {
		// CheckName and kindOf use a dot even when there is no extension. AssocIsDangerous can reject an empty argument.
		if got := isDangerous("." + ending(name)); got != want {
			t.Errorf("%q is dangerous: %v, want %v", name, got, want)
		}
	}
	if kindOf("README. ", []byte("hello"), true) != text || kindOf("README. ", []byte{0, 1, 2}, true) != program {
		t.Error("only plain text without an extension should open in the text editor")
	}
}
