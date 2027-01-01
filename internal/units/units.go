// Package units writes sizes for people. Everything that filebridge shows has the units of the screens and of providers: 1 kB is 1000 bytes.
package units

import "strconv"

var names = []string{"B", "kB", "MB", "GB", "TB", "PB", "EB"}

// Size writes a number of bytes with up to three digits, such as "1.24 MB". The screens write the same, see formatBytes in ui/src/lib/format.ts.
func Size(bytes int64) string {
	value, unit := float64(bytes), 0
	for value >= 999.5 && unit < len(names)-1 { // 999.5 would round to 1000, which is the next unit
		value, unit = value/1000, unit+1
	}
	digits := 2
	switch {
	case unit == 0 || value >= 99.95:
		digits = 0
	case value >= 9.995:
		digits = 1
	}
	return strconv.FormatFloat(value, 'f', digits, 64) + " " + names[unit]
}
