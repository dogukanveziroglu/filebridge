package preview

import (
	"bytes"
	"encoding/binary"
)

// This file finds out how large a picture gets when a browser unpacks it. A file names its size in several places, and a browser can believe
// each of them: the first picture of a GIF can be larger than the GIF says itself. So the largest one counts, wherever it stands.

const pngSign = "\x89PNG\r\n\x1a\n"

// pictureOf returns a Found with another kind if the bytes do not begin as one of the four do.
func pictureOf(content []byte) Found {
	f := Found{Kind: Picture}
	switch {
	case bytes.HasPrefix(content, []byte(pngSign)):
		f.Format = "png"
		f.measurePNG(content)
	case bytes.HasPrefix(content, []byte{0xff, 0xd8, 0xff}):
		f.Format = "jpeg"
		f.measureJPEG(content)
	case bytes.HasPrefix(content, []byte("GIF87a")), bytes.HasPrefix(content, []byte("GIF89a")):
		f.Format = "gif"
		f.measureGIF(content)
	case len(content) >= 12 && string(content[:4]) == "RIFF" && string(content[8:12]) == "WEBP":
		f.Format = "webp"
		f.measureWebP(content[12:])
	default:
		return Found{}
	}
	return f
}

// has notes the size of one of the pictures in a file.
func (f *Found) has(width, height int64) {
	f.Width, f.Height = max(f.Width, width), max(f.Height, height)
}

func (f *Found) measurePNG(content []byte) {
	big := binary.BigEndian
	for rest := content[len(pngSign):]; len(rest) >= 8; {
		length, name, data := int64(big.Uint32(rest)), string(rest[4:8]), rest[8:]
		switch {
		case name == "IHDR" && len(data) >= 8:
			f.has(int64(big.Uint32(data)), int64(big.Uint32(data[4:])))
		case name == "fcTL" && len(data) >= 12:
			f.pictures++
			f.has(int64(big.Uint32(data[4:])), int64(big.Uint32(data[8:])))
		case name == "acTL" && len(data) >= 4:
			f.Moves = big.Uint32(data) > 1
		case name == "IEND":
			return
		}
		if length += 4; length > int64(len(data)) { // the sum at the end of each part
			return
		}
		rest = data[length:]
	}
}

// measureJPEG goes from mark to mark, as the decoders do: what is between two of them is passed over, also the picture itself, in which 0xff is
// followed by a 0 or by one of the marks that have nothing behind them. A decoder goes on where a careful reader would stop, and a file can count
// on that: behind a mark that does not exist, and behind a length that is too short to count itself.
func (f *Found) measureJPEG(content []byte) {
	big := binary.BigEndian
	for rest := content[2:]; ; {
		at := bytes.IndexByte(rest, 0xff)
		if at < 0 {
			return
		}
		for at < len(rest) && rest[at] == 0xff { // there can be several of them
			at++
		}
		if rest = from(rest, at); len(rest) == 0 {
			return
		}
		mark := rest[0]
		rest = rest[1:]
		switch {
		case mark < 0xc0, mark >= 0xd0 && mark <= 0xd8: // these have nothing behind them, or do not exist
			continue
		case mark == 0xd9: // the end
			return
		case len(rest) < 2:
			return
		case mark >= 0xc0 && mark <= 0xcf && mark != 0xc4 && mark != 0xc8 && mark != 0xcc && len(rest) >= 7:
			f.has(int64(big.Uint16(rest[5:])), int64(big.Uint16(rest[3:])))
		}
		if mark == 0xda {
			f.passes++
		}
		length := max(int(big.Uint16(rest)), 2)
		if length > len(rest) {
			return
		}
		rest = rest[length:]
	}
}

func (f *Found) measureGIF(content []byte) {
	little := binary.LittleEndian
	const head, picture = 13, 10
	if len(content) < head {
		return
	}
	f.has(int64(little.Uint16(content[6:])), int64(little.Uint16(content[8:])))
	colours := func(flags byte) int {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	rest := from(content, head+colours(content[10]))
	for len(rest) > 0 {
		switch rest[0] {
		case 0x21:
			rest = from(rest, 2)
		case 0x2c:
			if len(rest) < picture {
				return
			}
			f.pictures++
			f.Moves = f.pictures > 1
			f.has(int64(little.Uint16(rest[1:]))+int64(little.Uint16(rest[5:])), int64(little.Uint16(rest[3:]))+int64(little.Uint16(rest[7:])))
			rest = from(rest, picture+colours(rest[9])+1)
		default:
			return
		}
		for len(rest) > 0 && rest[0] != 0 {
			rest = from(rest, 1+int(rest[0]))
		}
		rest = from(rest, 1)
	}
}

func (f *Found) measureWebP(rest []byte) {
	little := binary.LittleEndian
	three := func(b []byte) int64 { return int64(b[0]) | int64(b[1])<<8 | int64(b[2])<<16 }
	for len(rest) >= 8 {
		name, length, data := string(rest[:4]), int64(little.Uint32(rest[4:])), rest[8:]
		f.measureChunk(name, data)
		if name == "ANMF" && len(data) >= 16 {
			f.pictures++
			f.Moves = true
			f.has(three(data[6:])+1, three(data[9:])+1)
			for within := data[16:min(max(length, 16), int64(len(data)))]; len(within) >= 8; { // the picture has a size of its own once more
				f.measureChunk(string(within[:4]), within[8:])
				within = from(within, 8+int(even(int64(little.Uint32(within[4:])))))
			}
		}
		rest = from(data, int(even(length)))
	}
}

func even(length int64) int64 { return length + length&1 }

// measureChunk reads the size of a picture that stands by itself, or that of the ground on which all of them are shown.
func (f *Found) measureChunk(name string, data []byte) {
	little := binary.LittleEndian
	switch {
	case name == "VP8X" && len(data) >= 10:
		three := func(b []byte) int64 { return int64(b[0]) | int64(b[1])<<8 | int64(b[2])<<16 }
		f.has(three(data[4:])+1, three(data[7:])+1)
	case name == "VP8 " && len(data) >= 10:
		f.has(int64(little.Uint16(data[6:])&0x3fff), int64(little.Uint16(data[8:])&0x3fff))
	case name == "VP8L" && len(data) >= 5:
		bits := little.Uint32(data[1:])
		f.has(int64(bits&0x3fff)+1, int64(bits>>14&0x3fff)+1)
	}
}

// from returns what comes after n bytes, or nothing.
func from(content []byte, n int) []byte {
	if n < 0 || n >= len(content) {
		return nil
	}
	return content[n:]
}
