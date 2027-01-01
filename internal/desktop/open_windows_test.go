package desktop

import "testing"

// Windows knows more endings than the list, and nothing that people open every day is among them.
func TestDangerousOnWindows(t *testing.T) {
	for ending, want := range map[string]bool{".exe": true, ".msi": true, ".lnk": true, ".hta": true, ".docx": false, ".jpg": false, ".txt": false, ".pdf": false, "": false, ".": false} {
		if got := isDangerous(ending); got != want {
			t.Errorf("%q is dangerous: %v, want %v", ending, got, want)
		}
	}
}
