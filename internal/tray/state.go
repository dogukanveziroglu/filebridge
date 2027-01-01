package tray

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Engine is what the icon knows of the engine as a whole.
type Engine int

// What an engine can be.
const (
	NotRunning Engine = iota
	Starting          // the icon is new, or somebody has just asked for an engine
	Running
	Ending       // somebody has chosen Quit
	NotAnswering // it is there, and says nothing
	OtherVersion // it speaks another version of the API
)

// State is all that the menu is made of. It keeps numbers where it can, because the lists can be long.
type State struct {
	Engine Engine
	// Store is that of wire.Engine.
	Store string
	// CanMount is false if this computer cannot show servers as folders.
	CanMount    bool
	Connections []wire.Connection
	Volumes     map[string]wire.Volume
	transfers   map[string]transfer
	changes     map[string]change
	edits       map[string]wire.Edit // files that are open in programs, if their last save was not sent
	jobs        map[string]wire.Job  // without a name if nobody has saved it
	unread      []string             // which of the lists the engine could not give
	// Pause is that for everything, or nil if the engine has none, and Room that for the files that wait.
	Pause *wire.Pause
	Room  wire.UnsentRoom
	// Notices are the settings of the notifications, and ends what has come to its end since somebody has last looked at that.
	Notices wire.Notices
	ends    []saying
	// Unsent is how many files were not sent when the last engine ended.
	Unsent int64
	// IsStuck says that some of them are not sent by the next engine either, before somebody does something.
	IsStuck bool

	AtSignIn bool
	// Note is why something that somebody has clicked did not work.
	Note string
}

// transfer is what the lines need of one. Those that have ended without a fault are not kept.
type transfer struct {
	state       wire.TransferState
	needsPerson bool
	reason      *wire.ErrorPayload
	connection  string // the one that it is about, or "" if it can be one of two
	isKnown     bool   // how much there is
	hasContent  bool   // it copies something
	isHeld      bool   // it waits only because everything is paused
	isOfFolder  bool   // it is for what programs do in a volume, and nobody has asked for it
	left        int64  // files
	failed      int64
	bytes, done int64
	speed       int64
}

type change struct {
	needsPerson, isHeld bool
	edit                string // the file that is open in a program, or ""
}

// isHeld reports whether something waits only because everything is paused.
func isHeld(reason *wire.ErrorPayload) bool { return reason != nil && reason.Code == wire.CodePaused }

// clear forgets everything about an engine that has ended, but for the files that wait on this computer.
func (s *State) clear() {
	if s.changes != nil {
		s.Unsent, s.IsStuck = int64(len(s.unsent())), s.work().stuck > 0
	}
	s.Store, s.CanMount, s.Connections = "", false, nil
	s.Volumes, s.transfers, s.changes, s.edits, s.jobs, s.unread, s.Pause, s.Room = nil, nil, nil, nil, nil, nil, nil, wire.UnsentRoom{}
}

// answers are those of the engine to the questions with which the icon begins.
type answers struct {
	engine      wire.Engine
	connections []wire.Connection
	volumes     []wire.Volume
	transfers   []wire.Transfer
	changes     []wire.Change
	edits       wire.Edits
	jobs        []wire.Job
	pause       *wire.Pause
	room        wire.UnsentRoom
	notices     wire.Notices
	unread      []string
}

func (s *State) begin(a answers) {
	s.Engine, s.Store, s.CanMount = Running, a.engine.Store, a.engine.Volumes.Problem == nil
	s.Connections, s.unread, s.Pause, s.Room, s.Notices = a.connections, a.unread, a.pause, a.room, a.notices
	transfers, jobs := s.transfers, s.jobs // from before a break of the stream, or nil
	s.Volumes, s.transfers, s.changes, s.edits, s.jobs = map[string]wire.Volume{}, map[string]transfer{}, map[string]change{}, map[string]wire.Edit{}, map[string]wire.Job{}
	for _, v := range a.volumes {
		s.Volumes[v.ID] = v
	}
	for _, t := range a.transfers {
		s.notesEnd(transfers[t.ID].endOf(t))
		s.setTransfer(t)
	}
	for _, c := range a.changes {
		s.setChange(c)
	}
	for _, e := range a.edits.Edits {
		s.setEdit(e)
	}
	for _, j := range a.jobs {
		if before, isThere := jobs[j.ID]; isThere && j.LastRun != nil {
			s.notesEnd(s.endOfRun(before, *j.LastRun))
		}
		s.setJob(j)
	}
}

// knows reports whether everything that needs somebody is about a connection that the icon has heard of. No event tells of a new one.
func (s *State) knows() bool {
	isThere := func(id string) bool {
		return slices.ContainsFunc(s.Connections, func(c wire.Connection) bool { return c.ID == id })
	}
	for _, v := range s.Volumes {
		if !isThere(v.Connection) {
			return false
		}
	}
	for _, t := range s.transfers {
		if t.needsPerson && t.connection != "" && !isThere(t.connection) {
			return false
		}
	}
	return true
}

// hear changes the state by one event. isKnown is false for an event after which everything has to be asked for again.
func (s *State) hear(name string, data []byte) (isKnown bool) {
	if s.Volumes == nil { // the engine is ending
		return true
	}
	var gone struct {
		ID string `json:"id"`
	}
	switch name {
	case wire.EventResync:
		return false
	case wire.EventTransfer:
		var t wire.Transfer
		if json.Unmarshal(data, &t) != nil {
			return false
		}
		s.notesEnd(s.transfers[t.ID].endOf(t))
		s.setTransfer(t)
	case wire.EventChange:
		var c wire.Change
		if json.Unmarshal(data, &c) != nil {
			return false
		}
		s.setChange(c)
	case wire.EventEdit:
		var e wire.Edit
		if json.Unmarshal(data, &e) != nil {
			return false
		}
		s.setEdit(e)
	case wire.EventVolume:
		var v wire.Volume
		if json.Unmarshal(data, &v) != nil {
			return false
		}
		s.Volumes[v.ID] = v
	case wire.EventPause:
		var p wire.Pause
		if json.Unmarshal(data, &p) != nil {
			return false
		}
		s.Pause = &p
	case wire.EventNotices:
		if json.Unmarshal(data, &s.Notices) != nil {
			return false
		}
	case wire.EventRoom:
		if json.Unmarshal(data, &s.Room) != nil {
			return false
		}
	case wire.EventJob:
		var j wire.Job
		if json.Unmarshal(data, &j) != nil {
			return false
		}
		if before, isThere := s.jobs[j.ID]; isThere && j.LastRun != nil {
			s.notesEnd(s.endOfRun(before, *j.LastRun))
		}
		s.setJob(j)
	case wire.EventRun:
		var r wire.Run
		if json.Unmarshal(data, &r) != nil {
			return false
		}
		if j, isThere := s.jobs[r.Job]; isThere {
			s.notesEnd(s.endOfRun(j, r))
		}
		if j, isThere := s.jobs[r.Job]; isThere && (j.LastRun == nil || !r.StartedAt.Before(j.LastRun.StartedAt)) {
			j.LastRun = &r
			s.jobs[r.Job] = j
		}
	case wire.EventRemoved, wire.EventChangeRemoved, wire.EventEditRemoved, wire.EventVolumeRemoved, wire.EventJobRemoved:
		if json.Unmarshal(data, &gone) != nil {
			return false
		}
		switch name {
		case wire.EventRemoved:
			delete(s.transfers, gone.ID)
		case wire.EventChangeRemoved:
			delete(s.changes, gone.ID)
		case wire.EventEditRemoved:
			delete(s.edits, gone.ID)
		case wire.EventVolumeRemoved:
			delete(s.Volumes, gone.ID)
		default:
			delete(s.jobs, gone.ID)
		}
	}
	return true // also one of a newer engine that says nothing to us
}

func (s *State) notesEnd(one saying, is bool) {
	if is {
		s.ends = append(s.ends, one)
	}
}

func (s *State) setTransfer(t wire.Transfer) {
	now := transfer{state: t.State, isOfFolder: t.Volume != nil, isKnown: t.Scanned, bytes: t.Bytes.Total, done: t.Bytes.Done, speed: t.Speed, hasContent: t.Bytes.Total > 0 && t.Volume == nil}
	now.left = max(0, t.Files.Total-t.Files.Done-t.Files.Skipped-t.Files.Failed)
	if now.failed = t.Files.Failed; t.Originals != nil {
		now.failed += t.Originals.Failed
	}
	if t.State == wire.TransferWaiting && t.Reason != nil {
		now.reason, now.needsPerson = t.Reason, !t.Reason.Retryable
		now.connection, now.isHeld = aboutWhich(t), isHeld(t.Reason)
	}
	hasEnded := t.State == wire.TransferFinished || t.State == wire.TransferCancelled
	if t.State == wire.TransferCancelled || hasEnded && now.failed == 0 {
		delete(s.transfers, t.ID)
		return
	}
	s.transfers[t.ID] = now
}

// aboutWhich returns the connection that a transfer waits for, or "" if nobody says it.
func aboutWhich(t wire.Transfer) string {
	if t.Reason.Details != nil && t.Reason.Details.Connection != "" {
		return t.Reason.Details.Connection
	}
	found := ""
	all := slices.Clone(t.Sources)
	if t.Target != nil {
		all = append(all, *t.Target)
	}
	for _, at := range all {
		switch {
		case at.Connection == wire.LocalID || at.Connection == wire.SpoolID || at.Connection == found:
		case found != "":
			return ""
		default:
			found = at.Connection
		}
	}
	return found
}

func (s *State) setChange(c wire.Change) {
	if !c.State.IsUnsent() {
		delete(s.changes, c.ID)
		return
	}
	s.changes[c.ID] = change{needsPerson: changeNeedsPerson(c), isHeld: isHeld(c.Reason), edit: c.Edit}
}

func (s *State) setEdit(e wire.Edit) {
	if !e.IsUnsent() {
		delete(s.edits, e.ID)
		return
	}
	s.edits[e.ID] = e
}

// unsent are the files that were not sent. Of those that are open in programs, the queue has most saves. The others are only in the copy: in one to read, or if this
// computer has no room for them.
func (s *State) unsent() (all []change) {
	isQueued := map[string]bool{}
	for _, c := range s.changes {
		isQueued[c.edit] = true
		c.needsPerson = c.needsPerson || s.edits[c.edit].State == wire.EditAsks
		all = append(all, c)
	}
	for id, e := range s.edits {
		if !isQueued[id] { // if it waits for no server, nothing becomes of it before somebody makes room
			all = append(all, change{needsPerson: e.State == wire.EditAsks || e.State == wire.EditWaiting && e.Reason != nil && !e.Reason.Retryable, isHeld: isHeld(e.Reason)})
		}
	}
	return all
}

// changeNeedsPerson is needsYou in ui/src/screens/unsent/words.ts: nothing becomes of the file by itself.
func changeNeedsPerson(c wire.Change) bool {
	switch c.State {
	case wire.ChangeFailed, wire.ChangeIncomplete, wire.ChangeInterrupted:
		return true
	case wire.ChangeSettling, wire.ChangeQueued, wire.ChangeSending:
		return c.Reason != nil && (c.Reason.Code == wire.CodePathNotFound || c.State != wire.ChangeSending && NeedsPerson(c.Reason.Code))
	}
	return false
}

// NeedsPerson reports whether an error of a server or of the store stays until somebody does something on the screens.
func NeedsPerson(code wire.Code) bool {
	return slices.Contains([]wire.Code{wire.CodeRemoteAuthFailed, wire.CodeCodeRequired, wire.CodeWrongPassword, wire.CodeLocked, wire.CodeWrongVault, wire.CodeTrustRequired,
		wire.CodeStoreLocked, wire.CodeStoreWrongKey, wire.CodeStoreUninitialised, wire.CodeStoreDamaged}, code)
}

func (s *State) setJob(j wire.Job) { s.jobs[j.ID] = j }

// work adds up what is on its way.
type work struct {
	active, contents, waiting, paused int64 // transfers
	left, bytes, done, speed, failed  int64
	isKnown                           bool // how much there is, for all that copy something
	unsent, stuck                     int64
	jobs, pausedJobs                  int64
	jobName                           string // of the only one at work
	jobWaits                          bool   // and whether it waits for something
	// These wait only because everything is paused, and are in none of the numbers above.
	heldTransfers, heldFiles, heldJobs int64
}

func (s *State) work() work {
	w := work{isKnown: true}
	for _, t := range s.transfers {
		w.failed += t.failed
		switch {
		case t.state == wire.TransferWaiting && t.isHeld:
			if !t.isOfFolder { // the saved files for which it is are counted below
				w.heldTransfers++
			}
		case t.state == wire.TransferActive:
			w.active++
			if t.hasContent {
				w.contents++
				w.left, w.bytes, w.done, w.speed = w.left+t.left, w.bytes+t.bytes, w.done+t.done, w.speed+t.speed
				w.isKnown = w.isKnown && t.isKnown
			}
		case t.state == wire.TransferPaused:
			w.paused++
		case t.state == wire.TransferWaiting && !t.needsPerson:
			w.waiting++
		}
	}
	for _, c := range s.unsent() {
		if c.needsPerson {
			w.stuck++
		} else if c.isHeld {
			w.heldFiles++
		} else {
			w.unsent++
		}
	}
	for _, j := range s.jobs {
		if j.LastRun == nil || j.Needs == "waits" && j.LastRun.State != wire.RunPaused { // it is among what needs somebody
			continue
		}
		switch j.LastRun.State {
		case wire.RunLooking, wire.RunWorking:
			if isHeld(j.LastRun.Reason) {
				w.heldJobs++
				continue
			}
			w.jobs++
			w.jobName, w.jobWaits = j.Name, j.LastRun.Reason != nil
		case wire.RunPaused:
			w.pausedJobs++
		}
	}
	return w
}

// remaining is how long the copies still take, or 0 if nobody knows it.
func (w work) remaining() time.Duration {
	if !w.isKnown || w.speed <= 0 || w.bytes <= w.done {
		return 0
	}
	return time.Duration(float64(w.bytes-w.done) / float64(w.speed) * float64(time.Second))
}
