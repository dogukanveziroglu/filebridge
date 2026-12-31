package rcl

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

// What Windows keeps for a junction says whether it leads to a folder or to a whole disk that is mounted there.
func TestTargetsOfJunctions(t *testing.T) {
	junction := func(target, shown string) []byte {
		text := func(s string) (b []byte) {
			for _, c := range utf16.Encode([]rune(s)) {
				b = binary.LittleEndian.AppendUint16(b, c)
			}
			return b
		}
		data := binary.LittleEndian.AppendUint32(nil, 0xA0000003)
		data = append(data, 0, 0, 0, 0)
		for _, n := range []int{0, len(text(target)), len(text(target)) + 2, len(text(shown))} {
			data = binary.LittleEndian.AppendUint16(data, uint16(n))
		}
		return append(append(append(append(data, text(target)...), 0, 0), text(shown)...), 0, 0)
	}
	for target, want := range map[string]bool{
		`\??\C:\Users\me`:    false,
		`\??\D:\`:            false, // the way to a drive, and not the place where it is mounted
		`\??\C:\Volume{abc}`: false,
		`\??\Volume{0b1e3c2a-0000-0000-0000-100000000000}\`:       true,
		`\??\volume{0b1e3c2a-0000-0000-0000-100000000000}`:        true,
		`\??\Volume{0b1e3c2a-0000-0000-0000-100000000000}\folder`: false,
		"": true, // nobody knows what that is
	} {
		got := targetOfJunction(junction(target, "text"))
		if got != target {
			t.Errorf("%q became %q", target, got)
		}
		if isWholeDisk(got) != want {
			t.Errorf("%q is a disk: %t", target, !want)
		}
	}
	whole := junction(`\??\C:\Users\me`, "text")
	for n := range 40 {
		if got := targetOfJunction(whole[:n]); !isWholeDisk(got) {
			t.Errorf("%d bytes lead to %q", n, got)
		}
	}
}
