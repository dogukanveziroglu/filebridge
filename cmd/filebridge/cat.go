package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/preview"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// catPiece is how much of a file one request asks for. The first one is smaller, because many only want to see the beginning.
const catPiece = 4 << 20

func (a *app) catCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "cat PATH",
		Short: "Print what is in a file",
		Long: `Print what is in a file, for example to send it to another program. Every byte comes as it is, and all of them are from
one version: if somebody changes the file meanwhile, it ends with an error. The part before that was printed already.

In a terminal only a text is shown, in UTF-8 or UTF-16, and signs that could control the terminal are written out.
To save a file, use "filebridge cp", which also proves the copy.`,
		Example: `  filebridge cat NAS:docs/notes.txt
  filebridge cat NAS:logs/today.log | grep error`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.json {
				return usageError{errors.New("a file is printed as it is, so there is no --json for it")}
			}
			at, err := a.parsePlace(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.about = at.Connection
			out := io.Writer(a.out)
			if f, ok := a.out.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
				out = &textWriter{to: a.out}
			}
			return a.print(cmd.Context(), at, out)
		},
	}
}

// print writes a file piece by piece. Each one is asked for with the version of the first one.
func (a *app) print(ctx context.Context, at wire.Location, out io.Writer) error {
	query := url.Values{"path": {at.Path}, "from": {"0"}, "to": {strconv.Itoa(preview.First)}}
	for {
		var data []byte
		ask := func() (err error) {
			data, err = a.call(ctx, http.MethodGet, connectionPath(at.Connection, "/content?"+query.Encode()), nil, nil)
			return err
		}
		if err := a.withTrust(ctx, ask); err != nil {
			return err
		}
		head, content, _ := bytes.Cut(data, []byte("\n"))
		var part wire.Content
		if err := json.Unmarshal(head, &part); err != nil || part.To-part.From != int64(len(content)) {
			return errors.New("the engine's answer is not complete")
		}
		if _, err := out.Write(content); err != nil {
			return err
		}
		if part.To >= part.Size || len(content) == 0 {
			if text, ok := out.(*textWriter); ok {
				return text.close()
			}
			return nil
		}
		query.Set("from", strconv.FormatInt(part.To, 10))
		query.Set("to", strconv.FormatInt(part.To+catPiece, 10))
		query.Set("size", strconv.FormatInt(part.Size, 10))
		if part.MTime != nil {
			query.Set("mtime", part.MTime.Format(time.RFC3339Nano))
		}
	}
}

var errNoText = errors.New("this is no text in UTF-8 or UTF-16, and could do anything to a terminal; send it into a file or to another program")

// textWriter shows a text in a terminal. The pieces that it gets can end in the middle of a letter.
type textWriter struct {
	to     io.Writer
	rest   []byte // of a letter
	mark   []byte // of UTF-16, which stands only at the beginning
	isOpen bool   // something was written, and no end of a line after it
	isLate bool   // it is not the first piece
}

func (w *textWriter) Write(piece []byte) (int, error) { return len(piece), w.show(piece, false) }

// close writes what is left, so that the next command begins in a new line.
func (w *textWriter) close() error {
	err := w.show(nil, true)
	if w.isOpen && err == nil {
		_, err = io.WriteString(w.to, "\n")
	}
	return err
}

func (w *textWriter) show(piece []byte, isEnd bool) error {
	all := append(w.rest, piece...)
	if !w.isLate && !isEnd {
		if len(all) < 2 && len(all) > 0 { // the mark is not complete
			w.rest = all
			return nil
		}
		if bytes.HasPrefix(all, []byte{0xff, 0xfe}) || bytes.HasPrefix(all, []byte{0xfe, 0xff}) {
			w.mark, all = bytes.Clone(all[:2]), all[2:]
		}
		w.isLate = true
	}
	text, _, isText := preview.Decode(append(bytes.Clone(w.mark), all...), isEnd)
	if !isText {
		return errNoText
	}
	if !isEnd { // perhaps the other half of the end of a line comes next
		text = bytes.TrimSuffix(text, []byte("\r"))
	}
	used := len(text)
	if w.mark != nil {
		used = 2 * len(utf16.Encode([]rune(string(text))))
	} else if bom := []byte("\ufeff"); bytes.HasPrefix(all, bom) {
		used += len(bom)
	}
	w.rest = bytes.Clone(all[used:])
	shown := strings.ReplaceAll(string(text), "\r\n", "\n")
	var b strings.Builder
	for line := range strings.Lines(shown) {
		end := ""
		if strings.HasSuffix(line, "\n") {
			line, end = line[:len(line)-1], "\n"
		}
		for i, field := range strings.Split(line, "\t") {
			if i > 0 {
				b.WriteByte('\t')
			}
			b.WriteString(escape(field))
		}
		b.WriteString(end)
	}
	if shown != "" {
		w.isOpen = !strings.HasSuffix(shown, "\n")
	}
	_, err := io.WriteString(w.to, b.String())
	return err
}
