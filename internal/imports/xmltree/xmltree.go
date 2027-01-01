// Package xmltree reads a small XML file into a tree. The file can come from a stranger: it can name no other file, its own entities
// count as mistakes, and no error repeats a part of it.
package xmltree

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/encoding/charmap"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

// Node is one element.
type Node struct {
	Name     string
	Attr     map[string]string
	Children []*Node
	Text     string // all text directly in it, as it stands there
}

// maxDepth is how deep elements can lie in each other. The programs whose files we read need less than 50.
const maxDepth = 100

// Parse returns the outermost element. Its error is a found.LineError.
func Parse(data []byte) (*Node, error) {
	d := xml.NewDecoder(bytes.NewReader(utf8Of(data)))
	d.CharsetReader = func(name string, r io.Reader) (io.Reader, error) {
		switch strings.ToLower(name) {
		case "utf-8", "utf8", "us-ascii", "utf-16", "utf-16le", "utf-16be": // utf8Of has done the last three
			return r, nil
		case "iso-8859-1", "windows-1252":
			return charmap.Windows1252.NewDecoder().Reader(r), nil
		}
		return nil, errors.New("unknown letters")
	}
	line := func() error {
		n, _ := d.InputPos()
		return found.LineError{Line: n}
	}
	var root *Node
	var open []*Node
	var texts [][]byte // of the open ones; there can be very many small pieces
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) && root != nil && len(open) == 0 {
			return root, nil
		} else if err != nil {
			return nil, line()
		}
		switch t := token.(type) {
		case xml.StartElement:
			n := &Node{Name: t.Name.Local}
			for _, a := range t.Attr {
				if n.Attr == nil {
					n.Attr = map[string]string{}
				}
				n.Attr[a.Name.Local] = a.Value
			}
			switch {
			case len(open) == maxDepth, len(open) == 0 && root != nil:
				return nil, line()
			case len(open) == 0:
				root = n
			default:
				above := open[len(open)-1]
				above.Children = append(above.Children, n)
			}
			open, texts = append(open, n), append(texts, nil)
		case xml.EndElement:
			last := len(open) - 1
			open[last].Text = string(texts[last])
			open, texts = open[:last], texts[:last]
		case xml.CharData:
			if len(open) > 0 {
				texts[len(texts)-1] = append(texts[len(texts)-1], t...)
			}
		}
	}
}

// utf8Of turns a file in UTF-16 into UTF-8, and takes the mark at the beginning away.
func utf8Of(data []byte) []byte {
	order := func(high, low int) []byte {
		units := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			units = append(units, uint16(data[i+high])<<8|uint16(data[i+low]))
		}
		return []byte(string(utf16.Decode(units)))
	}
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		return order(1, 0)
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		return order(0, 1)
	}
	return bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
}

// Child returns the first element with this name, or nil.
func (n *Node) Child(name string) *Node {
	if n != nil {
		for _, c := range n.Children {
			if c.Name == name {
				return c
			}
		}
	}
	return nil
}

// Value returns the text of the first element with this name without the space around it, or "".
func (n *Node) Value(name string) string {
	if c := n.Child(name); c != nil {
		return strings.TrimSpace(c.Text)
	}
	return ""
}
