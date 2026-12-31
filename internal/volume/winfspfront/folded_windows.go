package winfspfront

import (
	"sync"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// upper is the table with which Windows compares names, one letter of UTF-16 after the other. Unicode says nearly the same, but for Windows an ı
// is not an I, and two names of a server that differ in that are two files.
var upper = sync.OnceValue(func() *[1 << 16]uint16 {
	is := new([1 << 16]uint16)
	of := windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlUpcaseUnicodeChar")
	for i := range is {
		letter, _, _ := of.Call(uintptr(i))
		is[i] = uint16(letter)
	}
	return is
})

// folded is a name as Windows compares it.
func folded(name string) string {
	table, letters := upper(), utf16.Encode([]rune(name))
	for i, letter := range letters {
		letters[i] = table[letter]
	}
	return string(utf16.Decode(letters))
}
