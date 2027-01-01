package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file keeps what the user has chosen about notifications, and whether he looks at a page of ours. The icon makes them, see docs/design/tray.md.

const (
	// frontLasts is for how long a page counts as in front after it has said so. It says it every 30 seconds.
	frontLasts = 45 * time.Second
	// mostPages is of how many pages that is known. Nobody looks at more.
	mostPages = 100
)

// notices implements api.Notices.
type notices struct {
	db *state.DB

	saving sync.Mutex // held while the row changes, and before mu
	mu     sync.Mutex
	is     wire.Notices
	told   []func(wire.Notices)
	pages  map[string]time.Time // until when each one counts as in front
}

func openNotices(ctx context.Context, db *state.DB) (*notices, error) {
	n := &notices{db: db, is: wire.Notices{Show: wire.NoticesAll, Problem: noticeProblem(runtime.GOOS)}, pages: map[string]time.Time{}}
	err := db.Read(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT show, names FROM notices").Scan(&n.is.Show, &n.is.Names)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("cannot read the settings of the notifications: %w", err)
	}
	return n, nil
}

// noticeProblem says why a system shows none of ours.
func noticeProblem(system string) string {
	if system == "darwin" {
		return "macOS shows notifications only for an app that is signed, and filebridge is none yet. The icon in the menu bar has an exclamation mark if something needs you."
	}
	return ""
}

// Notices implements api.Notices.
func (n *notices) Notices() wire.Notices {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.is
}

// SetNotices implements api.Notices.
func (n *notices) SetNotices(ctx context.Context, set wire.NewNotices) (wire.Notices, error) {
	switch set.Show {
	case wire.NoticesAll, wire.NoticesNeeds, wire.NoticesOff:
	default:
		return wire.Notices{}, wire.Errorf(wire.CodeBadRequest, "show must be %s, %s or %s", wire.NoticesAll, wire.NoticesNeeds, wire.NoticesOff).WithField("show")
	}
	n.saving.Lock()
	defer n.saving.Unlock()
	err := n.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO notices (n, show, names) VALUES (1, ?, ?) ON CONFLICT (n) DO UPDATE SET show = excluded.show, names = excluded.names", set.Show, set.Names)
		return err
	})
	if err != nil {
		return wire.Notices{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.is.Show, n.is.Names = set.Show, set.Names
	for _, told := range n.told {
		told(n.is)
	}
	return n.is, nil
}

// SubscribeNotices implements api.Notices.
func (n *notices) SubscribeNotices(changed func(wire.Notices)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.told = append(n.told, changed)
}

// SetFront implements api.Notices.
func (n *notices) SetFront(p wire.PageInFront) error {
	if p.Page == "" || len(p.Page) > 64 {
		return wire.Errorf(wire.CodeBadRequest, "page must be a name of up to 64 characters").WithField("page")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(n.pages, func(_ string, until time.Time) bool { return now.After(until) })
	delete(n.pages, p.Page)
	if p.Front && len(n.pages) < mostPages {
		n.pages[p.Page] = now.Add(frontLasts)
	}
	return nil
}

// Front implements api.Notices.
func (n *notices) Front() wire.Front {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, until := range n.pages {
		if time.Now().Before(until) {
			return wire.Front{Front: true}
		}
	}
	return wire.Front{}
}
