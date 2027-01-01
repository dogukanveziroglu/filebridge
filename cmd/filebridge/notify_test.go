package main

import (
	"context"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeNotices keeps what it gets.
type fakeNotices struct{ is wire.Notices }

func (f *fakeNotices) Notices() wire.Notices {
	if f.is.Show == "" {
		f.is.Show = wire.NoticesAll
	}
	return f.is
}

func (f *fakeNotices) SetNotices(_ context.Context, n wire.NewNotices) (wire.Notices, error) {
	f.is.Show, f.is.Names = n.Show, n.Names
	return f.is, nil
}
func (f *fakeNotices) SubscribeNotices(func(wire.Notices)) {}
func (f *fakeNotices) SetFront(wire.PageInFront) error     { return nil }
func (f *fakeNotices) Front() wire.Front                   { return wire.Front{} }

func TestNotifyCommand(t *testing.T) {
	f := startFake(t)
	for _, step := range []struct {
		args []string
		code int
		out  string // all of it
		err  string // a part
	}{
		{args: []string{}, out: "The icon tells everything, without names.\n"},
		{args: []string{"needs"}, out: "The icon tells only what needs you, without names.\n"},
		{args: []string{"--names"}, out: "The icon tells only what needs you, with the names of connections and jobs.\n"},
		{args: []string{"all"}, out: "The icon tells everything, with the names of connections and jobs.\n"},
		{args: []string{"off", "--without-names"}, out: "The icon tells nothing with notifications.\n"},
		{args: []string{"some"}, code: exitUsage, err: "is none of all, needs and off"},
		{args: []string{"--names", "--without-names"}, code: exitUsage, err: "do not go together"},
	} {
		got := f.run(t, "", append([]string{"notify"}, step.args...)...)
		if got.code != step.code || got.out != step.out {
			t.Errorf("notify %v: code %d\n%s%s", step.args, got.code, got.out, got.errOut)
		}
		contains(t, "the error", got.errOut, step.err)
	}
	f.notices.is.Problem = "macOS wants a signature."
	if got := f.run(t, "", "notify"); got.out != "The icon tells nothing with notifications.\nThis computer shows none: macOS wants a signature.\n" {
		t.Errorf("on a Mac: %s", got.out)
	}
}
