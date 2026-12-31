package changes

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about how values are written in the tables. Times of files are as in the table items, because they can have any year.

func damaged(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", state.ErrDamaged, err)
}

func exec(tx *sql.Tx, statement string, args ...any) error {
	_, err := tx.Exec(statement, args...)
	return err
}

func has(tx *sql.Tx, query string, args ...any) (found bool, err error) {
	return found, tx.QueryRow("SELECT EXISTS ("+query+")", args...).Scan(&found)
}

// one does something if a query finds a row, and otherwise returns not_found.
func one(tx *sql.Tx, query string, args []any, do func() error) error {
	found, err := has(tx, query, args...)
	switch {
	case err != nil:
		return err
	case !found:
		return errGone
	}
	return do()
}

func moment(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func millisOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func packTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return fmt.Sprintf("%d %d", t.Unix(), t.Nanosecond())
}

func unpackTime(text sql.NullString) (*time.Time, error) {
	if !text.Valid {
		return nil, nil
	}
	seconds, nanoseconds, _ := strings.Cut(text.String, " ")
	s, err1 := strconv.ParseInt(seconds, 10, 64)
	ns, err2 := strconv.ParseInt(nanoseconds, 10, 64)
	t := time.Unix(s, ns).UTC()
	return &t, errors.Join(err1, err2)
}

// packed is a Base in the database.
type packed struct {
	Size    int64  `json:"size"`
	MTime   string `json:"mtime,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	IsWeak  bool   `json:"weak,omitempty"`
	Version int64  `json:"version,omitempty"`
	Others  bool   `json:"others,omitempty"`
	Unknown bool   `json:"unknown,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	Taken   bool   `json:"taken,omitempty"`
}

func packBase(b *Base) any {
	if b == nil {
		return nil
	}
	p := packed{Size: b.Size, SHA256: b.SHA256, IsWeak: b.IsWeak, Version: b.Version, Others: b.IsOthers, Unknown: b.Unknown, Mode: uint32(b.Mode), Taken: b.WasTaken}
	if b.MTime != nil {
		p.MTime = packTime(b.MTime).(string)
	}
	return packJSON(p)
}

func unpackBase(text sql.NullString) (*Base, error) {
	if !text.Valid {
		return nil, nil
	}
	var p packed
	if err := json.Unmarshal([]byte(text.String), &p); err != nil {
		return nil, err
	}
	at, err := unpackTime(sql.NullString{String: p.MTime, Valid: p.MTime != ""})
	return &Base{Size: p.Size, MTime: at, SHA256: p.SHA256, IsWeak: p.IsWeak, Version: p.Version, IsOthers: p.Others, Unknown: p.Unknown, Mode: fs.FileMode(p.Mode), WasTaken: p.Taken}, err
}

func packNames(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	return packJSON(names)
}

func packReason(r *wire.ErrorPayload) any {
	if r == nil {
		return nil
	}
	return packJSON(r)
}

func packMode(m *Mode) any {
	if m == nil {
		return nil
	}
	return packJSON(m)
}

// packJSON is for types that can always be encoded.
func packJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}
