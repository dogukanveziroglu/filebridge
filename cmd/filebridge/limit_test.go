package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeSpeeds keeps what it gets. Which limits hold at the moment, a test says itself.
type fakeSpeeds struct{ wire.Speed }

func (f *fakeSpeeds) now() wire.Speed {
	is := f.Speed
	is.Times = append([]wire.SpeedTime{}, is.Times...)
	if len(is.Times) == 0 && !is.Off {
		is.Now = wire.SpeedNow{Up: is.Up, Down: is.Down}
	}
	return is
}

// speedsOf is a fakeSpeeds as the API wants it: its field has the name of a method.
type speedsOf struct{ *fakeSpeeds }

func (f speedsOf) Speed() wire.Speed { return f.now() }
func (f speedsOf) SetSpeed(_ context.Context, limits wire.SpeedLimits) (wire.Speed, error) {
	f.SpeedLimits, f.Off = limits, false
	return f.now(), nil
}
func (f speedsOf) SpeedOff(_ context.Context, off wire.SpeedOff) (wire.Speed, error) {
	f.Off = true
	if off.Seconds > 0 {
		f.Until = new(time.Date(2026, 12, 31, 13, 0, 0, 0, time.Local).Add(time.Duration(off.Seconds) * time.Second))
	}
	return f.now(), nil
}
func (f speedsOf) SpeedOn(context.Context) (wire.Speed, error) {
	f.Off, f.Until = false, nil
	return f.now(), nil
}
func (f speedsOf) Subscribe(func(wire.Speed)) {}

func TestLimitCommand(t *testing.T) {
	f := startFake(t)
	for _, step := range []struct {
		args []string
		code int
		out  string // all of it
		err  string // a part
	}{
		{args: []string{}, out: "Speed: no limit\n"},
		{args: []string{"--up", "2M"}, out: "Speed: at most 2 MB/s up, no limit down\n"},
		{args: []string{"--down", "1.5 MB/s"}, out: "Speed: at most 2 MB/s up and 1.5 MB/s down\n"},
		{args: []string{"off"}, out: "Speed: at most 2 MB/s up and 1.5 MB/s down\nAll limits are off. Turn them on with: filebridge limit on\n"},
		{args: []string{"off", "--for", "1h"}, out: "Speed: at most 2 MB/s up and 1.5 MB/s down\nAll limits are off until 2026-12-31 14:00:00. Turn them on with: filebridge limit on\n"},
		{args: []string{"on"}, out: "Speed: at most 2 MB/s up and 1.5 MB/s down\n"},
		{args: []string{"--up", "none", "--down", "none"}, out: "Speed: no limit\n"},
		{args: []string{"add", "--up", "2M", "--from", "08:00", "--to", "23:00"}, out: "Speed now: no limit\nLimits for some hours; the first one that fits counts:\n" +
			"  1. every day, 08:00 to 23:00: at most 2 MB/s up, no limit down\n  At all other times: no limit\n"},
		{args: []string{"add", "--down", "500k", "--from", "22:00", "--to", "06:00", "--days", "sat-mon"}, out: "Speed now: no limit\nLimits for some hours; the first one that fits counts:\n" +
			"  1. every day, 08:00 to 23:00: at most 2 MB/s up, no limit down\n  2. sat, sun, mon, 22:00 to 06:00: no limit up, at most 500 kB/s down\n  At all other times: no limit\n"},
		{args: []string{"rm", "3"}, code: exitUsage, err: "there is no time with the number 3"},
		{args: []string{"rm", "1"}, out: "Speed now: no limit\nLimits for some hours; the first one that fits counts:\n" +
			"  1. sat, sun, mon, 22:00 to 06:00: no limit up, at most 500 kB/s down\n  At all other times: no limit\n"},
		{args: []string{"--up", "2"}, code: exitUsage, err: `--up: "2" is no speed; write a number with k, M or G for one second, such as 500k or 2M, or none`},
		{args: []string{"--up", "0.0004k"}, code: exitUsage, err: `--up: "0.0004k" is no speed`}, // rounded, it would be none
		{args: []string{"add", "--from", "08:00", "--to", "09:00"}, code: exitUsage, err: "--up or --down is missing"},
		{args: []string{"add", "--up", "1M", "--from", "08:00", "--to", "09:00", "--days", "monday"}, code: exitUsage, err: `"monday" is no day`},
		{args: []string{"off", "--for", "0s"}, code: exitUsage, err: "--for needs a time"},
	} {
		got := f.run(t, "", append([]string{"limit"}, step.args...)...)
		if got.out = strings.ReplaceAll(got.out, " --home "+f.home, ""); got.code != step.code || got.out != step.out {
			t.Errorf("limit %v: code %d\n%s%s", step.args, got.code, got.out, got.errOut)
		}
		contains(t, "the error", got.errOut, step.err)
	}
	if want := (wire.SpeedTime{Days: []string{"sat", "sun", "mon"}, From: "22:00", To: "06:00", Down: 500_000}); len(f.speeds.Times) != 1 || describeDays(f.speeds.Times[0].Days) != describeDays(want.Days) || f.speeds.Times[0].Down != want.Down {
		t.Errorf("the engine has %+v", f.speeds.Times)
	}
}

func TestLimitOfOneTransfer(t *testing.T) {
	f := startFake(t)
	f.queue.set(wire.Transfer{ID: "t_1", Operation: wire.OperationCopy, State: wire.TransferActive, Scanned: true, SpeedLimit: 500_000, Files: wire.FileCounts{Total: 1}, Bytes: wire.ByteCounts{Total: 1000}})
	got := f.run(t, "", "transfers", "limit", "t_1", "500k")
	contains(t, "the answer", got.out, "limit 500 kB/s")
	if !f.queue.called("speed t_1 500000") {
		t.Errorf("the queue was asked for %v", f.queue.calls)
	}
	f.run(t, "", "transfers", "limit", "t_1", "none")
	if !f.queue.called("speed t_1 0") {
		t.Errorf("the queue was asked for %v", f.queue.calls)
	}
	if got := f.run(t, "", "transfers", "limit", "t_1", "fast"); got.code != exitUsage {
		t.Errorf("a word that is no speed: %+v", got)
	}
}
