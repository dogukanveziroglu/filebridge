package preview

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func drawn(t *testing.T, format string, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	var err error
	switch bounds := image.Rect(0, 0, width, height); format {
	case "png":
		err = png.Encode(&b, image.NewNRGBA(bounds))
	case "jpeg":
		err = jpeg.Encode(&b, image.NewNRGBA(bounds), nil)
	case "gif":
		one := image.NewPaletted(bounds, palette.Plan9)
		err = gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{one, one}, Delay: []int{1, 1}})
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// webP makes the parts of a WebP that say how large it is.
func webP(parts ...string) []byte {
	all := strings.Join(parts, "")
	return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(all)+4)), "WEBP"+all...)
}

func chunk(name string, data ...byte) string {
	b := append(binary.LittleEndian.AppendUint32([]byte(name), uint32(len(data))), data...)
	if len(data)%2 != 0 {
		b = append(b, 0)
	}
	return string(b)
}

func changed(content []byte, at int, with ...byte) []byte {
	content = slices.Clone(content)
	copy(content[at:], with)
	return content
}

func TestPictures(t *testing.T) {
	small := map[string][]byte{"png": drawn(t, "png", 30, 20), "jpeg": drawn(t, "jpeg", 30, 20), "gif": drawn(t, "gif", 30, 20)}
	lossless := chunk("VP8L", append(binary.LittleEndian.AppendUint32([]byte{0x2f}, 29|19<<14), 0, 0, 0)...)
	lossy := chunk("VP8 ", 0, 0, 0, 0x9d, 0x01, 0x2a, 30, 0, 20, 0)
	ground := func(width, height int) string {
		w, h := binary.LittleEndian.AppendUint32(nil, uint32(width-1)), binary.LittleEndian.AppendUint32(nil, uint32(height-1))
		return chunk("VP8X", slices.Concat([]byte{0, 0, 0, 0}, w[:3], h[:3])...)
	}
	frame := chunk("ANMF", append([]byte{0, 0, 0, 0, 0, 0, 29, 0, 0, 19, 0, 0, 1, 0, 0, 0}, lossy...)...)

	large := binary.BigEndian.AppendUint32(nil, 100_000)
	bomb := changed(small["png"], 16, append(large, large...)...)
	// The GIF says that it has 30 × 20 pixels, and its second picture is larger than any screen.
	firstOf := func(content []byte, n int) int {
		at := -1
		for range n {
			at += 1 + bytes.Index(content[at+1:], []byte{0x2c, 0, 0, 0, 0, 30, 0, 20, 0})
		}
		return at
	}
	gifBomb := changed(small["gif"], firstOf(small["gif"], 2)+5, 0xff, 0xff, 0xff, 0xff)
	size := bytes.Index(small["jpeg"], []byte{0xff, 0xc0}) + 5
	jpegBomb := changed(small["jpeg"], size, 0xff, 0xff, 0xff, 0xff)
	// A small picture in front, as that of a camera, does not count. What the decoders pass over hides nothing.
	within := append(slices.Concat(jpegBomb[:2], []byte{0xff, 0xe1, 0, 12}, []byte{0xff, 0xc0, 0, 9, 8, 0, 1, 0, 1, 1}, []byte("rubbish\xff\x00\xff\xff")), jpegBomb[3:]...)

	for name, test := range map[string]struct {
		content       []byte
		format        string
		width, height int64
		moves, large  bool
	}{
		"PNG":                         {small["png"], "png", 30, 20, false, false},
		"JPEG":                        {small["jpeg"], "jpeg", 30, 20, false, false},
		"GIF with two pictures":       {small["gif"], "gif", 30, 20, true, false},
		"WebP":                        {webP(lossy), "webp", 30, 20, false, false},
		"WebP without a loss":         {webP(lossless), "webp", 30, 20, false, false},
		"WebP with a ground":          {webP(ground(30, 20), chunk("ICCP", 1, 2, 3), lossy), "webp", 30, 20, false, false},
		"WebP that moves":             {webP(ground(30, 20), chunk("ANIM", 0, 0, 0, 0, 0, 0), frame, frame), "webp", 30, 20, true, false},
		"PNG with 100,000 × 100,000":  {bomb, "png", 100_000, 100_000, false, true},
		"JPEG with 65,535 × 65,535":   {jpegBomb, "jpeg", 65_535, 65_535, false, true},
		"JPEG with a picture in it":   {within, "jpeg", 65_535, 65_535, false, true},
		"GIF that lies":               {gifBomb, "gif", 65_535, 65_535, true, true},
		"WebP with 65,536 × 65,536":   {webP(ground(65_536, 65_536), lossy), "webp", 65_536, 65_536, false, true},
		"WebP that is only a line":    {webP(ground(40_000, 1), lossy), "webp", 40_000, 20, false, true},
		"PNG that has only begun":     {small["png"][:12], "png", 0, 0, false, false},
		"GIF that is a page":          {[]byte("GIF89a<script>alert(1)</script>"), "gif", 29_500, 29_283, false, true},
		"JPEG with nothing behind it": {[]byte{0xff, 0xd8, 0xff}, "jpeg", 0, 0, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := Look(test.content, true)
			if f.Kind != Picture || f.Format != test.format || f.Width != test.width || f.Height != test.height || f.Moves != test.moves || f.IsTooLarge() != test.large {
				t.Errorf("got %+v, too large: %t", f, f.IsTooLarge())
			}
		})
	}
	// The last pass over the picture once more, and once more: that is a picture for every decoder, and never ends.
	begin := bytes.Index(small["jpeg"], []byte{0xff, 0xda})
	pass := small["jpeg"][begin : len(small["jpeg"])-2]
	for n, want := range map[int]bool{1: false, mostPasses: false, mostPasses + 1: true} {
		slow := append(slices.Clone(small["jpeg"][:begin]), bytes.Repeat(pass, n)...)
		if f := Look(slow, false); f.IsTooSlow() != want || f.Width != 30 {
			t.Errorf("%d passes: %+v, too slow: %t", n, f, f.IsTooSlow())
		}
	}
	// Decoders pass over these and go on with what comes then, so nothing can hide there. The third is such a mark in the middle of a pass, if the
	// file says that a decoder can begin anew there.
	many := bytes.Repeat(pass, mostPasses+1)
	for name, between := range map[string]string{
		"a length of 0": "\xff\xe3\x00\x00", "a length of 1": "\xff\xfe\x00\x01", "a mark that does not exist": "\xff\x05\xff\xff", "the last of them": "\xff\xbf\xff\xff",
	} {
		slow := slices.Concat(small["jpeg"][:begin], pass, []byte(between), many, make([]byte, 1<<16))
		if f := Look(slow, true); !f.IsTooSlow() || f.Width != 30 {
			t.Errorf("%s hides the passes behind it: %+v", name, f)
		}
	}
	// A browser looks at every picture of a file before it shows the first one.
	for n, want := range map[int]bool{2: false, mostPictures: false, mostPictures + 1: true} {
		one := bytes.Index(small["gif"], []byte{0x2c, 0, 0, 0, 0, 30, 0, 20, 0})
		moves := slices.Concat(small["gif"][:one], bytes.Repeat([]byte("\x2c\x00\x00\x00\x00\x1e\x00\x14\x00\x00\x02\x01\x00\x00"), n))
		control := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(make([]byte, 4), 30), 20)
		part := slices.Concat([]byte{0, 0, 0, byte(len(control))}, []byte("fcTL"), control, make([]byte, 4))
		for name, content := range map[string][]byte{
			"WebP": webP(ground(30, 20), strings.Repeat(frame, n)), "GIF": moves, "PNG": slices.Concat(small["png"][:33], bytes.Repeat(part, n)),
		} {
			if f := Look(content, true); f.IsTooSlow() != want || f.Width != 30 || f.Height != 20 {
				t.Errorf("%s with %d pictures: %+v, too slow: %t", name, n, f, f.IsTooSlow())
			}
		}
	}
	// Whatever is cut off, changed or repeated, it ends, and reads nothing beyond the end.
	for name, content := range small {
		for i := range content {
			Look(content[:i], false)
			Look(changed(content, i, 0xff), true)
			Look(append(changed(content, i, 0), content...), true)
		}
		t.Log(name, len(content))
	}
	for _, all := range [][]byte{webP(ground(30, 20), frame, lossless), within} {
		for i := range all {
			Look(all[:i], true)
			Look(changed(all, i, 0xff, 0xff, 0xff, 0xff), true)
		}
	}
}

func TestTexts(t *testing.T) {
	wide := func(order binary.AppendByteOrder, text string) []byte {
		b := order.AppendUint16(nil, 0xfeff)
		for _, u := range utf16.Encode([]rune(text)) {
			b = order.AppendUint16(b, u)
		}
		return b
	}
	const svg = `<svg xmlns="http://www.w3.org/2000/svg" onload="fetch('/v1/connections')"><script>alert(1)</script></svg>`
	const page = "<!DOCTYPE html><html><body onload=alert(1)>"
	for name, test := range map[string]struct{ content, format, text string }{
		"UTF-8":                {"Işık, 日本, 🎉\r\n", "UTF-8", "Işık, 日本, 🎉\r\n"},
		"UTF-8 with a mark":    {"\ufeffa", "UTF-8", "a"},
		"UTF-16":               {string(wide(binary.LittleEndian, "Işık 🎉")), "UTF-16", "Işık 🎉"},
		"UTF-16 the other way": {string(wide(binary.BigEndian, page)), "UTF-16", page},
		"SVG":                  {svg, "UTF-8", svg},
		"HTML":                 {page, "UTF-8", page},
		"a script":             {"#!/bin/sh\nrm x\n", "UTF-8", "#!/bin/sh\nrm x\n"},
		"empty":                {"", "UTF-8", ""},
		"BM":                   {"BMW is no picture", "UTF-8", "BMW is no picture"},
	} {
		f := Look([]byte(test.content), true)
		text, format, isText := Decode([]byte(test.content), true)
		if f.Kind != Text || f.Format != test.format || !isText || format != test.format || string(text) != test.text {
			t.Errorf("%s: got %+v, %q in %s", name, f, text, format)
		}
	}
	for name, content := range map[string]string{
		"NUL": "a\x00b", "Latin-1": "I\xfe\xfdk", "half a letter at the end": "a\xc5", "a surrogate": "a\xed\xa0\x80",
		"UTF-16 with NUL": "\xff\xfea\x00\x00\x00", "UTF-32": "\xff\xfe\x00\x00a\x00\x00\x00", "half of a pair": "\xff\xfe\x00\xd8a\x00", "the other half": "\xff\xfe\x00\xdca\x00", "UTF-16 with an odd end": "\xff\xfea\x00b",
	} {
		if f := Look([]byte(content), true); f.Kind != Nothing {
			t.Errorf("%s: got %+v", name, f)
		}
	}
	// A letter that is cut in two at the end of the first part is left out, and nothing else is.
	const text = "aş日🎉"
	for i := range len(text) + 1 {
		got, _, isText := Decode([]byte(text[:i]), false)
		if want := strings.ToValidUTF8(text[:i], ""); !isText || string(got) != want {
			t.Errorf("%d bytes: got %q, %t, want %q", i, got, isText, want)
		}
		if _, _, isText := Decode([]byte(text[:i]+"\xffmore than that"), false); isText {
			t.Errorf("%d bytes and rubbish are a text", i)
		}
	}
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		all := wide(order, text)
		for i := 2; i <= len(all); i++ {
			if got, _, isText := Decode(all[:i], false); !isText || !strings.HasPrefix(text, string(got)) || len(all)-i < 2 && string(got) != text && i == len(all) {
				t.Errorf("%d bytes of UTF-16: got %q, %t", i, got, isText)
			}
		}
	}
}

func TestOthers(t *testing.T) {
	for content, want := range map[string]string{
		"%PDF-1.7\n1 0 obj\n<</JS (app.alert(1))>>": "a PDF document", "PK\x03\x04\x14\x00": "a ZIP archive, or a document that is packed like one",
		"\x00\x00\x00\x18ftypheic\x00\x00": "a HEIC picture", "\x00\x00\x00\x18ftypmp42\x00\x00": "a film", "\x00\x00\x00\x18ftypM4A \x00\x00": "a sound",
		"MZ\x90\x00": "a program", "\x7fELF\x02\x00": "a program", "RIFF\x00\x00\x00\x00WAVEfmt ": "a sound", "RIFF\x00\x00\x00\x00AVI LIST": "a film",
		strings.Repeat("a\x00", 128) + "xustar": "a TAR archive", "\x01\x02\x00": "", "RCLONE\x00\x00\x01": "a file that rclone has encrypted",
	} {
		if f := Look([]byte(content), false); f.Kind != Nothing || f.Format != want {
			t.Errorf("%.20q: got %+v, want %q", content, f, want)
		}
	}
}

func FuzzLook(f *testing.F) {
	f.Add([]byte("GIF89a"), true)
	f.Add([]byte("\xff\xd8\xff\xe0\x00\x10"), false)
	f.Fuzz(func(t *testing.T, content []byte, isWhole bool) {
		found := Look(content, isWhole)
		if found.Kind == Text && bytes.HasPrefix(content, []byte("%PDF-")) || found.Kind != Picture && found.IsTooLarge() {
			t.Errorf("%+v", found)
		}
	})
}
