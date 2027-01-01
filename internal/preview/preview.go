// Package preview decides what of a file a page may show, and how. Only the bytes of the file count, and neither its name nor what a server says
// about it. See docs/design/browser.md, section 3, "Details and preview".
//
// A file at a server is written by somebody else. So a page gets a text as text, whatever is in it, and one of four kinds of pictures whose size
// is known before anybody unpacks it. Of everything else it gets no byte.
package preview

import (
	"bytes"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// First is how much of a file is read to find out what it is, and the most of a text that is shown.
	First = 256 << 10
	// MostPicture is the size of the largest picture that is read, in bytes.
	MostPicture = 20 << 20
	// MostPixels is how many pixels a picture can have. A browser needs four bytes for each of them, also if the file is tiny.
	MostPixels = 64 << 20
	// mostSide is how long one side can be. Browsers draw nothing that is longer.
	mostSide = 32767
	// mostPasses is how often a JPEG can go over the whole picture to make it better. Usual ones do so ten times. A pass over nothing but the same
	// needs a hundred bytes, and in a file of 20 MiB they would keep a browser busy for many minutes.
	mostPasses = 100
	// mostPictures is how many of them an animated file can have. Only the first one is shown, but a browser looks for all of them, and for each in a
	// WebP it goes through all those before it: with 400,000, which need 18 MB, it is busy for minutes.
	mostPictures = 10_000
)

// Kind is what a page can do with a file.
type Kind string

// The kinds.
const (
	Picture Kind = "picture"
	Text    Kind = "text"
	Nothing Kind = "nothing" // that can be shown
)

// Found is what the bytes of a file say.
type Found struct {
	Kind Kind
	// Format is png, jpeg, gif or webp for a picture, and UTF-8 or UTF-16 for a text. For everything else it is what people call it, such as "a PDF
	// document", or "" if nobody knows.
	Format string
	// Width and Height are those of the largest picture in the file, and 0 as long as the bytes do not say them.
	Width, Height int64
	Moves         bool // it has more than one picture
	passes        int  // of a JPEG
	pictures      int  // of an animated file
}

// IsTooLarge reports whether a picture would need too much memory once it is unpacked.
func (f Found) IsTooLarge() bool {
	return f.Width > mostSide || f.Height > mostSide || f.Width*f.Height > MostPixels
}

// IsTooSlow reports whether a picture would keep a browser busy for too long.
func (f Found) IsTooSlow() bool { return f.passes > mostPasses || f.pictures > mostPictures }

// Look says what a file is that begins with head. isWhole says that nothing comes after that. For a picture it is called once more with all of it,
// because the size can stand further behind.
func Look(head []byte, isWhole bool) Found {
	if f := pictureOf(head); f.Kind == Picture {
		return f
	}
	// These two begin as a text does.
	for _, s := range early {
		if s.fits(head) {
			return Found{Kind: Nothing, Format: s.name}
		}
	}
	if _, format, isText := Decode(head, isWhole); isText {
		return Found{Kind: Text, Format: format}
	}
	for _, s := range signs {
		if s.fits(head) {
			return Found{Kind: Nothing, Format: s.name}
		}
	}
	return Found{Kind: Nothing}
}

// Decode returns a text in UTF-8, without the mark at its beginning. It is one if it is valid UTF-8, or UTF-16 with a mark, and has no NUL. All other
// encodings look alike, so nobody guesses. If more comes after content, a letter that is cut in two at its end is left out.
func Decode(content []byte, isWhole bool) (text []byte, format string, isText bool) {
	switch {
	case bytes.HasPrefix(content, []byte{0xff, 0xfe}):
		text, isText = fromUTF16(content[2:], isWhole, func(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 })
		return text, "UTF-16", isText
	case bytes.HasPrefix(content, []byte{0xfe, 0xff}):
		text, isText = fromUTF16(content[2:], isWhole, func(b []byte) uint16 { return uint16(b[1]) | uint16(b[0])<<8 })
		return text, "UTF-16", isText
	}
	text = bytes.TrimPrefix(content, []byte("\ufeff"))
	if !isWhole {
		text = withoutHalf(text)
	}
	if bytes.IndexByte(text, 0) >= 0 || !utf8.Valid(text) {
		return nil, "", false
	}
	return text, "UTF-8", true
}

// withoutHalf leaves out a letter at the end that has only begun.
func withoutHalf(text []byte) []byte {
	for back := 1; back < utf8.UTFMax && back <= len(text); back++ {
		if last := text[len(text)-back:]; utf8.RuneStart(last[0]) {
			if !utf8.FullRune(last) {
				return text[:len(text)-back]
			}
			break
		}
	}
	return text
}

func fromUTF16(content []byte, isWhole bool, unit func([]byte) uint16) (text []byte, isText bool) {
	if len(content)%2 != 0 {
		if isWhole {
			return nil, false
		}
		content = content[:len(content)-1]
	}
	units := make([]uint16, 0, len(content)/2)
	for i := 0; i < len(content); i += 2 {
		units = append(units, unit(content[i:]))
	}
	const high, low, end = 0xd800, 0xdc00, 0xe000
	if n := len(units); n > 0 && !isWhole && units[n-1] >= high && units[n-1] < low {
		units = units[:n-1]
	}
	for i := 0; i < len(units); i++ {
		switch u := units[i]; {
		case u == 0, u >= low && u < end:
			return nil, false
		case u >= high && u < low:
			if i++; i == len(units) || units[i] < low || units[i] >= end {
				return nil, false
			}
		}
	}
	return []byte(string(utf16.Decode(units))), true
}

// sign is how files of a kind begin.
type sign struct {
	at    int // where the sign stands
	bytes string
	name  string
}

func (s sign) fits(head []byte) bool {
	return len(head) >= s.at+len(s.bytes) && string(head[s.at:s.at+len(s.bytes)]) == s.bytes
}

var early = []sign{
	{0, "%PDF-", "a PDF document"},
	{0, "%!PS", "a PostScript document"},
}

// signs are asked only after it is certain that a file is no text. Those with a brand behind "ftyp" come before that itself.
var signs = []sign{
	{0, "PK\x03\x04", "a ZIP archive, or a document that is packed like one"},
	{0, "PK\x05\x06", "an empty ZIP archive"},
	{0, "\x1f\x8b", "a file that is packed with gzip"},
	{0, "BZh", "a file that is packed with bzip2"},
	{0, "\xfd7zXZ\x00", "a file that is packed with xz"},
	{0, "\x28\xb5\x2f\xfd", "a file that is packed with zstd"},
	{0, "7z\xbc\xaf\x27\x1c", "a 7-Zip archive"},
	{0, "Rar!\x1a\x07", "a RAR archive"},
	{257, "ustar", "a TAR archive"},
	{0, "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1", "a document of an older office program"},
	{4, "ftypheic", "a HEIC picture"},
	{4, "ftypheix", "a HEIC picture"},
	{4, "ftypmif1", "a HEIC picture"},
	{4, "ftypavif", "an AVIF picture"},
	{4, "ftypM4A ", "a sound"},
	{4, "ftyp", "a film"},
	{0, "\x1aE\xdf\xa3", "a film"},
	{8, "AVI ", "a film"},
	{8, "WAVE", "a sound"},
	{0, "ID3", "a sound"},
	{0, "fLaC", "a sound"},
	{0, "OggS", "a sound or a film"},
	{0, "\xff\xfb", "a sound"},
	{0, "\xff\xf3", "a sound"},
	{0, "II*\x00", "a TIFF picture"},
	{0, "MM\x00*", "a TIFF picture"},
	{0, "BM", "a BMP picture"},
	{0, "\x00\x00\x01\x00", "an icon"},
	{0, "8BPS", "a Photoshop picture"},
	{0, "\x7fELF", "a program"},
	{0, "MZ", "a program"},
	{0, "\xcf\xfa\xed\xfe", "a program"},
	{0, "\xca\xfe\xba\xbe", "a program"},
	{0, "SQLite format 3\x00", "a SQLite database"},
	{0, "wOFF", "a font"},
	{0, "wOF2", "a font"},
	{0, "\x00\x01\x00\x00\x00", "a font"},
	{0, "OTTO", "a font"},
	{0, "RCLONE\x00\x00", "a file that rclone has encrypted"},
}
