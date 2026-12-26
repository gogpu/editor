// Ported CodeMirror 6 tests for History.
//
// Cases are ported from codemirror/commands test/test-history.ts, commit
// 6f83cb9 (tag 6.10.3). CM6 offsets are UTF-16 code units; our offsets are
// UTF-8 byte offsets. The fixtures below are ASCII, where the two are
// identical (which is what the original cases assume). Every it(...) case of
// describe("history") (31 cases) and describe("undoSelection") (11 cases) is
// ported with the original name as a subtest: 42 cases in total.
//
// Four cases are not ported: no t.Skip is used, the cases are simply absent:
//   - describe("effects") "includes inverted effects in the history",
//     "can map effects" and "can restore comments lost through deletion":
//     CM6 effects (StateEffect/StateField/invertedEffects) have no equivalent
//     in Phase 1 (ADR-001 v2.3 "History": CM6's effects have no equivalent in
//     Phase 1), so there is nothing to call yet.
//   - describe("JSON") "survives serialization": History JSON serialization is
//     not part of the Phase 1 History API.
// Every other case runs with no weakened assertion.
//
// Where our API differs by design, it is noted at the harness:
//   - EditorState.create({extensions: [history(config)]}) becomes a Model
//     created from NewText, a History from NewHistory(cfg) and Attach(model);
//   - state.update(spec) becomes a Transaction applied through Model.Apply,
//     with the same fields: Changes (NewChangeSet), Selection (after, in new
//     coordinates), StartSelection (the state selection before the update),
//     UserEvent, SkipHistory (addToHistory.of(false)), Isolate
//     (isolateHistory), Remote, and an explicit deterministic Time instead of
//     Date.now();
//   - state.selection becomes the harness field sel, updated to CM6's
//     newSelection: an explicit selection, or the previous selection mapped
//     through the changes (empty ranges map with assoc -1, CM6
//     EditorSelection.map default);
//   - undo/redo/undoSelection/redoSelection commands become History.Undo/
//     Redo/UndoSelection/RedoSelection plus Model.Apply of the returned
//     transaction when ok is true; undoDepth/redoDepth become UndoDepth/
//     RedoDepth.
//
// CodeMirror 6 license notice, kept with the ported cases:
//
// MIT License
//
// Copyright (C) 2018-2021 by Marijn Haverbeke <marijn@haverbeke.berlin> and others
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.

package document

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// cm6HistBase is the fixed epoch of the ported tests' deterministic clock.
// CM6 relies on Date.now(); every transaction here is stamped with
// cm6HistBase plus a monotonically increasing millisecond count instead, so
// grouping never depends on wall-clock timing.
var cm6HistBase = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// cm6HistHarness mirrors the EditorState fixture of test-history.ts: a
// Model, a History attached to it and the current "state selection".
type cm6HistHarness struct {
	t   *testing.T
	m   *Model
	h   *History
	sel Selection // CM6 state.selection
	now time.Time
}

func newCM6Hist(t *testing.T, cfg HistoryConfig, doc string) *cm6HistHarness {
	t.Helper()
	h := NewHistory(cfg)
	m := NewModel(NewText([]byte(doc)))
	detach := h.Attach(m)
	t.Cleanup(detach)
	return &cm6HistHarness{t: t, m: m, h: h, sel: SingleSelection(0, 0), now: cm6HistBase}
}

func (s *cm6HistHarness) tick() time.Time {
	tm := s.now
	s.now = s.now.Add(time.Millisecond)
	return tm
}

func (s *cm6HistHarness) doc() string {
	return string(s.m.Text().Bytes())
}

func (s *cm6HistHarness) wantDoc(want string) {
	s.t.Helper()
	if got := s.doc(); got != want {
		s.t.Fatalf("document = %q, want %q", got, want)
	}
}

func (s *cm6HistHarness) wantDepths(undo, redo int) {
	s.t.Helper()
	if got := s.h.UndoDepth(); got != undo {
		s.t.Fatalf("UndoDepth = %d, want %d", got, undo)
	}
	if got := s.h.RedoDepth(); got != redo {
		s.t.Fatalf("RedoDepth = %d, want %d", got, redo)
	}
}

// cm6MapSel ports EditorSelection.map(change) with its default assoc -1: empty
// ranges map with assoc -1, non-empty ranges map From with assoc 1 and To with
// assoc -1 (codemirror/state src/selection.ts:67-78).
func cm6MapSel(sel Selection, cd *ChangeDesc) Selection {
	if cd.Empty() {
		return sel
	}
	const assoc = -1 // CM6 EditorSelection.map default
	ranges := sel.Ranges()
	mapped := make([]SelectionRange, len(ranges))
	for i, r := range ranges {
		if r.Empty() {
			p := cd.MapPos(r.From(), assoc)
			mapped[i] = SelectionRange{Anchor: p, Head: p, Assoc: r.Assoc}
			continue
		}
		mapped[i] = r.Map(cd)
	}
	return NewSelection(mapped, sel.MainIndex())
}

// cm6Cursors ports EditorSelection.create([cursor(p)...]): cursors with the
// default assoc 0.
func cm6Cursors(positions ...int) Selection {
	ranges := make([]SelectionRange, len(positions))
	for i, p := range positions {
		ranges[i] = SelectionRange{Anchor: p, Head: p, Assoc: 0}
	}
	return NewSelection(ranges, 0)
}

// cm6WantSelection compares selections by range positions and main index,
// like CM6's EditorSelection.eq (assoc is not part of eq).
func cm6WantSelection(t *testing.T, label string, got, want Selection) {
	t.Helper()
	gr, wr := got.Ranges(), want.Ranges()
	if len(gr) != len(wr) || got.MainIndex() != want.MainIndex() {
		t.Fatalf("%s: selection = %v (main %d), want %v (main %d)", label, gr, got.MainIndex(), wr, want.MainIndex())
	}
	for i := range gr {
		if gr[i].Anchor != wr[i].Anchor || gr[i].Head != wr[i].Head {
			t.Fatalf("%s: selection = %v, want %v", label, gr, wr)
		}
	}
}

func (s *cm6HistHarness) wantSel(label string, want Selection) {
	s.t.Helper()
	cm6WantSelection(s.t, label, s.sel, want)
}

func (s *cm6HistHarness) wantHead(label string, want int) {
	s.t.Helper()
	if got := s.sel.Main().Head; got != want {
		s.t.Fatalf("%s: selection.main.head = %d, want %d", label, got, want)
	}
}

// cm6TxOpts are the EditorState.update spec fields used by the ported cases.
type cm6TxOpts struct {
	sel       *Selection // explicit selection (after, in new coordinates)
	userEvent string
	isolate   Isolate
	skip      bool // addToHistory.of(false)
	remote    bool
	tm        *time.Time
}

func selPtr(sel Selection) *Selection {
	return &sel
}

// update applies one EditorState.update-style transaction: the state
// selection before it becomes StartSelection, an explicit selection or the
// mapped previous selection becomes Selection, and the harness advances its
// deterministic clock unless an explicit time is given.
func (s *cm6HistHarness) update(specs []ChangeSpec, opts cm6TxOpts) {
	s.t.Helper()
	start := s.sel
	var cs *ChangeSet
	if len(specs) > 0 {
		cs = NewChangeSet(s.m.Text(), specs...)
	}
	tx := &Transaction{
		Changes:        cs,
		StartSelection: &start,
		UserEvent:      opts.userEvent,
		Isolate:        opts.isolate,
		SkipHistory:    opts.skip,
		Remote:         opts.remote,
	}
	if opts.sel != nil {
		tx.Selection = selPtr(*opts.sel)
	} else if cs != nil && !cs.Empty() {
		mapped := cm6MapSel(start, cs.Desc())
		tx.Selection = &mapped
	}
	if opts.tm != nil {
		tx.Time = *opts.tm
	}
	s.applyTx(tx)
}

// applyTx applies tx through the Model: the version is filled from the
// current text, a zero time becomes the next deterministic tick, and s.sel
// becomes CM6's newSelection.
func (s *cm6HistHarness) applyTx(tx *Transaction) {
	s.t.Helper()
	tx.BaseVersion = s.m.Text().Version()
	if tx.Time.IsZero() {
		tx.Time = s.tick()
	}
	_, err := s.m.Apply(tx)
	if err != nil {
		s.t.Fatalf("Apply(%q): %v", tx.UserEvent, err)
	}
	switch {
	case tx.Selection != nil:
		s.sel = *tx.Selection
	case tx.Changes != nil && !tx.Changes.Empty():
		s.sel = cm6MapSel(s.sel, tx.Changes.Desc())
	}
}

// cm6Type ports `type(state, text, at = state.doc.length)`: an insert with no
// user event and no explicit selection.
func (s *cm6HistHarness) cm6Type(text string, at ...int) {
	s.t.Helper()
	pos := s.m.Text().Len()
	if len(at) > 0 {
		pos = at[0]
	}
	s.update([]ChangeSpec{{From: pos, To: pos, Insert: []byte(text)}}, cm6TxOpts{})
}

// timedType ports `timedType(state, text, atTime)`: an insert at the end with
// an explicit Transaction.time.
func (s *cm6HistHarness) timedType(text string, atMs int) {
	s.t.Helper()
	pos := s.m.Text().Len()
	tm := cm6HistBase.Add(time.Duration(atMs) * time.Millisecond)
	if tm.After(s.now) {
		s.now = tm.Add(time.Millisecond)
	}
	s.update([]ChangeSpec{{From: pos, To: pos, Insert: []byte(text)}}, cm6TxOpts{tm: &tm})
}

// receive ports `receive(state, text, from, to = from)`: a change excluded
// from the history (Transaction.addToHistory.of(false)).
func (s *cm6HistHarness) receive(text string, from int, to ...int) {
	s.t.Helper()
	until := from
	if len(to) > 0 {
		until = to[0]
	}
	s.update([]ChangeSpec{{From: from, To: until, Insert: []byte(text)}}, cm6TxOpts{skip: true})
}

// isolateBefore ports `state.update({annotations: isolateHistory.of("before")})`
// with no changes and no selection.
func (s *cm6HistHarness) isolateBefore() {
	s.t.Helper()
	s.update(nil, cm6TxOpts{isolate: IsolateBefore})
}

// setSelection ports `state.update({selection})`: a selection-only
// transaction whose recorded selection is the selection before it (CM6 reads
// tr.startState.selection).
func (s *cm6HistHarness) setSelection(sel Selection, userEvent string) {
	s.t.Helper()
	s.update(nil, cm6TxOpts{sel: &sel, userEvent: userEvent})
}

// replaceSelection ports `state.update(state.replaceSelection(text))`: every
// range of the current selection is replaced by text and replaced with a
// cursor after the inserted text (codemirror/state src/state.ts:128-134).
func (s *cm6HistHarness) replaceSelection(text string) {
	s.t.Helper()
	ranges := s.sel.Ranges()
	specs := make([]ChangeSpec, len(ranges))
	newRanges := make([]SelectionRange, len(ranges))
	delta := 0
	for i, r := range ranges {
		specs[i] = ChangeSpec{From: r.From(), To: r.To(), Insert: []byte(text)}
		pos := r.From() + delta + len(text)
		delta += len(text) - (r.To() - r.From())
		newRanges[i] = SelectionRange{Anchor: pos, Head: pos, Assoc: 0}
	}
	sel := NewSelection(newRanges, s.sel.MainIndex())
	s.update(specs, cm6TxOpts{sel: &sel})
}

// cm6HistCmd names a History command of test-history.ts.
type cm6HistCmd int

const (
	cm6CmdUndo cm6HistCmd = iota
	cm6CmdRedo
	cm6CmdUndoSelection
	cm6CmdRedoSelection
)

func (c cm6HistCmd) String() string {
	switch c {
	case cm6CmdUndo:
		return "undo"
	case cm6CmdRedo:
		return "redo"
	case cm6CmdUndoSelection:
		return "undoSelection"
	case cm6CmdRedoSelection:
		return "redoSelection"
	default:
		return fmt.Sprintf("cmd(%d)", int(c))
	}
}

// command ports `command(state, cmd, success = true)`: it runs the command
// with the current state selection, checks ok == success, checks the
// transaction's user event and BaseVersion, and applies the transaction when
// the command succeeded.
func (s *cm6HistHarness) command(cmd cm6HistCmd, success bool) {
	s.t.Helper()
	cur := s.m.Text()
	var tx *Transaction
	var ok bool
	switch cmd {
	case cm6CmdUndo:
		tx, ok = s.h.Undo(cur, s.sel)
	case cm6CmdRedo:
		tx, ok = s.h.Redo(cur, s.sel)
	case cm6CmdUndoSelection:
		tx, ok = s.h.UndoSelection(cur, s.sel)
	case cm6CmdRedoSelection:
		tx, ok = s.h.RedoSelection(cur, s.sel)
	default:
		s.t.Fatalf("unknown history command %d", int(cmd))
	}
	if ok != success {
		s.t.Fatalf("%s: ok = %v, want %v", cmd, ok, success)
	}
	if !ok {
		if tx != nil {
			s.t.Fatalf("%s: returned %v with ok = false", cmd, tx)
		}
		return
	}
	if tx == nil {
		s.t.Fatalf("%s: ok = true with nil transaction", cmd)
	}
	if tx.BaseVersion != cur.Version() {
		s.t.Fatalf("%s: BaseVersion = %d, want %d", cmd, tx.BaseVersion, cur.Version())
	}
	wantEvent := "undo"
	switch cmd {
	case cm6CmdRedo:
		wantEvent = "redo"
	case cm6CmdUndoSelection:
		if tx.Changes == nil {
			wantEvent = "select.undo"
		}
	case cm6CmdRedoSelection:
		wantEvent = "redo"
		if tx.Changes == nil {
			wantEvent = "select.redo"
		}
	case cm6CmdUndo:
	}
	if tx.UserEvent != wantEvent {
		s.t.Fatalf("%s: UserEvent = %q, want %q", cmd, tx.UserEvent, wantEvent)
	}
	if tx.Time.IsZero() {
		tx.Time = s.tick()
	}
	s.applyTx(tx)
}

// The remaining TestCM6History* functions port describe("history") of
// codemirror/commands test/test-history.ts (commit 6f83cb9): 31 cases, with the
// three effects cases skipped (see the file header). The cases are grouped by
// topic so each test function stays small.

// TestCM6HistoryUndoRedo ports the undo/redo basics of describe("history").
func TestCM6HistoryUndoRedo(t *testing.T) {
	t.Run("allows to undo a change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("newtext")
		s.command(cm6CmdUndo, true)
		s.wantDoc("")
	})

	t.Run("allows to undo nearby changes in one change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("new")
		s.cm6Type("text")
		s.command(cm6CmdUndo, true)
		s.wantDoc("")
	})

	t.Run("allows to redo a change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("newtext")
		s.command(cm6CmdUndo, true)
		s.command(cm6CmdRedo, true)
		s.wantDoc("newtext")
	})

	t.Run("allows to redo nearby changes in one change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("new")
		s.cm6Type("text")
		s.command(cm6CmdUndo, true)
		s.command(cm6CmdRedo, true)
		s.wantDoc("newtext")
	})

	t.Run("puts the cursor after the change on redo", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "one\n\ntwo")
		s.update([]ChangeSpec{{From: 3, To: 3, Insert: []byte("!")}}, cm6TxOpts{sel: selPtr(SingleSelection(4, 4))})
		docEnd := s.m.Text().Len()
		s.setSelection(SingleSelection(docEnd, docEnd), "")
		s.command(cm6CmdUndo, true)
		s.command(cm6CmdRedo, true)
		s.wantHead("after redo", 4)
	})

	t.Run("restores selection on undo-redo-undo", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "1\n2\n3")
		s.setSelection(SingleSelection(5, 5), "")
		s.update([]ChangeSpec{{From: 5, To: 5, Insert: []byte(".")}}, cm6TxOpts{sel: selPtr(SingleSelection(6, 6))})
		s.setSelection(SingleSelection(0, 0), "")
		s.command(cm6CmdUndo, true)
		s.wantHead("after undo", 5)
		s.setSelection(SingleSelection(0, 0), "")
		s.command(cm6CmdRedo, true)
		s.wantHead("after redo", 6)
		s.setSelection(SingleSelection(0, 0), "")
		s.command(cm6CmdUndo, true)
		s.wantHead("after second undo", 5)
	})
}

// TestCM6HistoryGrouping ports the grouping cases of describe("history").
func TestCM6HistoryGrouping(t *testing.T) {
	t.Run("tracks multiple levels of history", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "one")
		s.cm6Type("new")
		s.cm6Type("text")
		s.cm6Type("some", 0)
		s.wantDoc("someonenewtext")
		s.command(cm6CmdUndo, true)
		s.wantDoc("onenewtext")
		s.command(cm6CmdUndo, true)
		s.wantDoc("one")
		s.command(cm6CmdRedo, true)
		s.wantDoc("onenewtext")
		s.command(cm6CmdRedo, true)
		s.wantDoc("someonenewtext")
		s.command(cm6CmdUndo, true)
		s.wantDoc("onenewtext")
	})

	t.Run("starts a new event when newGroupDelay elapses", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{NewGroupDelay: 1000 * time.Millisecond}, "")
		s.timedType("a", 1000)
		s.timedType("b", 1600)
		s.wantDepths(1, 0)
		s.timedType("c", 2700)
		s.wantDepths(2, 0)
		s.command(cm6CmdUndo, true)
		s.timedType("d", 2800)
		s.wantDepths(2, 0)
	})

	t.Run("supports a custom join predicate", func(t *testing.T) {
		cfg := HistoryConfig{JoinToEvent: func(tx Transaction, adjacent bool) bool {
			if !adjacent {
				return false
			}
			space := false
			for ch := range tx.Changes.Changes(false) {
				if ch.Inserted != "" && ch.Inserted[0] == ' ' {
					space = true
				}
			}
			return !space
		}}
		s := newCM6Hist(t, cfg, "")
		for _, ch := range "ab cd" {
			s.cm6Type(string(ch))
		}
		s.wantDoc("ab cd")
		s.command(cm6CmdUndo, true)
		s.wantDoc("ab")
		s.command(cm6CmdUndo, true)
		s.wantDoc("")
	})
}

// TestCM6HistorySkipHistory ports the skipped-change mapping cases of
// describe("history").
func TestCM6HistorySkipHistory(t *testing.T) {
	t.Run("allows changes that aren't part of the history", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hello")
		s.receive("oops", 0)
		s.receive("!", 9)
		s.command(cm6CmdUndo, true)
		s.wantDoc("oops!")
	})

	t.Run("doesn't get confused by an undo not adding any redo item", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "ab")
		s.cm6Type("cd", 1)
		s.receive("123", 0, 4)
		s.wantDoc("123")
		s.command(cm6CmdUndo, false)
		s.command(cm6CmdRedo, false)
	})

	t.Run("accurately maps changes through each other", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "123")
		s.update([]ChangeSpec{
			{From: 0, To: 1, Insert: []byte("ab")},
			{From: 1, To: 2, Insert: []byte("cd")},
			{From: 2, To: 3, Insert: []byte("ef")},
		}, cm6TxOpts{})
		s.wantDoc("abcdef")
		s.receive("!!!!!!!!", 2, 2)
		s.command(cm6CmdUndo, true)
		s.command(cm6CmdRedo, true)
		s.wantDoc("ab!!!!!!!!cdef")
	})
}

// TestCM6HistoryOverlaps ports the overlapping-edit cases of describe("history").
func TestCM6HistoryOverlaps(t *testing.T) {
	t.Run("can handle complex editing sequences", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hello")
		s.isolateBefore()
		s.cm6Type("!")
		s.receive("....", 0)
		s.cm6Type("\n\n", 2)
		s.wantDoc("..\n\n..hello!")
		s.receive("\n\n", 1)
		s.command(cm6CmdUndo, true)
		s.command(cm6CmdUndo, true)
		s.wantDoc(".\n\n...hello")
		s.command(cm6CmdUndo, true)
		s.wantDoc(".\n\n...")
	})

	t.Run("supports overlapping edits", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hello")
		s.isolateBefore()
		s.update([]ChangeSpec{{From: 0, To: 5}}, cm6TxOpts{})
		s.wantDoc("")
		s.command(cm6CmdUndo, true)
		s.wantDoc("hello")
		s.command(cm6CmdUndo, true)
		s.wantDoc("")
	})

	t.Run("supports overlapping edits that aren't collapsed", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.receive("h", 0)
		s.cm6Type("ello")
		s.isolateBefore()
		s.update([]ChangeSpec{{From: 0, To: 5}}, cm6TxOpts{})
		s.wantDoc("")
		s.command(cm6CmdUndo, true)
		s.wantDoc("hello")
		s.command(cm6CmdUndo, true)
		s.wantDoc("h")
	})

	t.Run("supports overlapping unsynced deletes", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hi")
		s.isolateBefore()
		s.cm6Type("hello")
		s.receive("", 0, 7)
		s.wantDoc("")
		s.command(cm6CmdUndo, false)
		s.wantDoc("")
	})
}

// TestCM6HistoryBackAndForth ports the repeated undo/redo walk of
// describe("history").
func TestCM6HistoryBackAndForth(t *testing.T) {
	t.Run("can go back and forth through history multiple times", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("one")
		s.cm6Type(" two")
		s.isolateBefore()
		s.cm6Type(" three")
		s.cm6Type("zero ", 0)
		s.isolateBefore()
		s.cm6Type("\n\n", 0)
		s.cm6Type("top", 0)
		for i := 0; i < 6; i++ {
			redo := i%2 == 1
			cmd := cm6CmdUndo
			if redo {
				cmd = cm6CmdRedo
			}
			for j := 0; j < 4; j++ {
				s.command(cmd, true)
			}
			want := ""
			if redo {
				want = "top\n\nzero one two three"
			}
			s.wantDoc(want)
		}
	})
}

// TestCM6HistoryPreservingItems ports the cases of describe("history") that
// keep non-history edits across undo/redo cycles.
func TestCM6HistoryPreservingItems(t *testing.T) {
	t.Run("supports non-tracked changes next to tracked changes", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("o")
		s.cm6Type("\n\n", 0)
		s.receive("zzz", 3)
		s.command(cm6CmdUndo, true)
		s.wantDoc("zzz")
	})

	t.Run("can go back and forth through history when preserving items", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("one")
		s.cm6Type(" two")
		s.isolateBefore()
		s.receive("xxx", s.m.Text().Len())
		s.cm6Type(" three")
		s.cm6Type("zero ", 0)
		s.isolateBefore()
		s.cm6Type("\n\n", 0)
		s.cm6Type("top", 0)
		s.receive("yyy", 0)
		for i := 0; i < 3; i++ {
			for j := 0; j < 4; j++ {
				s.command(cm6CmdUndo, true)
			}
			s.wantDoc("yyyxxx")
			for j := 0; j < 4; j++ {
				s.command(cm6CmdRedo, true)
			}
			s.wantDoc("yyytop\n\nzero one twoxxx three")
		}
	})
}

// TestCM6HistorySelections ports the selection-restoration cases of
// describe("history").
func TestCM6HistorySelections(t *testing.T) {
	t.Run("restores selection on undo", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hi")
		s.isolateBefore()
		s.setSelection(SingleSelection(0, 2), "")
		selection := s.sel
		s.update([]ChangeSpec{
			{From: 0, To: 2},
			{From: 0, To: 0, Insert: []byte("hello")},
		}, cm6TxOpts{})
		selection2 := s.sel
		s.command(cm6CmdUndo, true)
		s.wantSel("after undo", selection)
		s.command(cm6CmdRedo, true)
		s.wantSel("after redo", selection2)
	})

	t.Run("restores the selection before the first change in an item (#46)", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.update([]ChangeSpec{{From: 0, To: 0, Insert: []byte("a")}}, cm6TxOpts{sel: selPtr(SingleSelection(1, 1))})
		s.update([]ChangeSpec{{From: 1, To: 1, Insert: []byte("b")}}, cm6TxOpts{sel: selPtr(SingleSelection(2, 2))})
		s.command(cm6CmdUndo, true)
		s.wantDoc("")
		if got := s.sel.Main().Anchor; got != 0 {
			t.Fatalf("selection.main.anchor = %d, want 0", got)
		}
	})

	t.Run("doesn't merge document changes if there's a selection change in between", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hi")
		s.setSelection(SingleSelection(0, 2), "")
		s.replaceSelection("hello")
		s.wantDoc("hello")
		s.wantDepths(2, 0)
	})

	t.Run("rebases selection on undo", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hi")
		s.isolateBefore()
		s.setSelection(SingleSelection(0, 2), "")
		s.cm6Type("hello", 0)
		s.receive("---", 0)
		s.command(cm6CmdUndo, true)
		if got := s.sel.Ranges()[0].Head; got != 5 {
			t.Fatalf("selection.ranges[0].head = %d, want 5", got)
		}
		s.wantDoc("---hi")
	})
}

// TestCM6HistoryDepthAndNoHistory ports the depth query and the no-history
// cases of describe("history").
func TestCM6HistoryDepthAndNoHistory(t *testing.T) {
	t.Run("supports querying for the undo and redo depth", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("a")
		s.wantDepths(1, 0)
		s.receive("b", 0)
		s.wantDepths(1, 0)
		s.command(cm6CmdUndo, true)
		s.wantDepths(0, 1)
		s.command(cm6CmdRedo, true)
		s.wantDepths(1, 0)
	})

	t.Run("all functions gracefully handle EditorStates without history", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		txt := NewText([]byte("abc"))
		sel := SingleSelection(0, 0)
		if got := h.UndoDepth(); got != 0 {
			t.Fatalf("UndoDepth = %d, want 0", got)
		}
		if got := h.RedoDepth(); got != 0 {
			t.Fatalf("RedoDepth = %d, want 0", got)
		}
		if tx, ok := h.Undo(txt, sel); ok || tx != nil {
			t.Fatalf("Undo = (%v, %v), want (nil, false)", tx, ok)
		}
		if tx, ok := h.Redo(txt, sel); ok || tx != nil {
			t.Fatalf("Redo = (%v, %v), want (nil, false)", tx, ok)
		}
		if tx, ok := h.UndoSelection(txt, sel); ok || tx != nil {
			t.Fatalf("UndoSelection = (%v, %v), want (nil, false)", tx, ok)
		}
		if tx, ok := h.RedoSelection(txt, sel); ok || tx != nil {
			t.Fatalf("RedoSelection = (%v, %v), want (nil, false)", tx, ok)
		}
	})
}

// TestCM6HistoryTruncationAndSelectionOnly ports the truncation and
// selection-only cases of describe("history").
func TestCM6HistoryTruncationAndSelectionOnly(t *testing.T) {
	t.Run("truncates history", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{MinDepth: 10}, "")
		for i := 0; i < 40; i++ {
			s.cm6Type("a")
			s.isolateBefore()
		}
		s.wantDoc(strings.Repeat("a", 40))
		if d := s.h.UndoDepth(); d >= 40 {
			t.Fatalf("UndoDepth = %d, want < 40", d)
		}
	})

	t.Run("doesn't undo selection-only transactions", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "")
		s.command(cm6CmdUndo, false)
		s.wantHead("after undo", 2)
	})

	t.Run("isolates transactions when asked to", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		steps := []struct {
			from int
			ins  string
			iso  Isolate
		}{
			{0, "a", IsolateAfter},
			{1, "a", IsolateNone},
			{2, "c", IsolateAfter},
			{3, "d", IsolateNone},
			{4, "e", IsolateFull},
			{5, "f", IsolateNone},
		}
		for _, st := range steps {
			s.update([]ChangeSpec{{From: st.from, To: st.from, Insert: []byte(st.ins)}}, cm6TxOpts{isolate: st.iso})
		}
		s.wantDoc("aacdef")
		s.wantDepths(5, 0)
	})
}

// TestCM6HistoryNonHistoryMapping ports the cases of describe("history") that
// map selections and events through non-history transactions.
func TestCM6HistoryNonHistoryMapping(t *testing.T) {
	t.Run("can group events around a non-history transaction", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.update([]ChangeSpec{{From: 0, To: 0, Insert: []byte("a")}}, cm6TxOpts{})
		s.receive("b", 1)
		s.update([]ChangeSpec{{From: 1, To: 1, Insert: []byte("c")}}, cm6TxOpts{})
		s.command(cm6CmdUndo, true)
		s.wantDoc("b")
	})

	t.Run("properly maps selections through non-history changes", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		s.setSelection(cm6Cursors(0, 1, 2), "")
		s.update([]ChangeSpec{{From: 0, To: 3, Insert: []byte("d")}}, cm6TxOpts{})
		s.update([]ChangeSpec{
			{From: 0, To: 0, Insert: []byte("x")},
			{From: 1, To: 1, Insert: []byte("y")},
		}, cm6TxOpts{skip: true})
		s.command(cm6CmdUndo, true)
		s.wantDoc("xabcy")
		ranges := s.sel.Ranges()
		parts := make([]string, len(ranges))
		for i, r := range ranges {
			parts[i] = fmt.Sprintf("%d", r.From())
		}
		if got := strings.Join(parts, ","); got != "0,2,3" {
			t.Fatalf("selection ranges from = %q, want %q", got, "0,2,3")
		}
	})

	t.Run("restores selection on redo", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "a\nb\nc\n")
		s.setSelection(cm6Cursors(1, 3, 5), "")
		s.replaceSelection("-")
		s.wantDoc("a-\nb-\nc-\n")
		s.setSelection(SingleSelection(0, 0), "")
		s.command(cm6CmdUndo, true)
		s.wantDoc("a\nb\nc\n")
		s.setSelection(SingleSelection(0, 0), "")
		s.command(cm6CmdRedo, true)
		ranges := s.sel.Ranges()
		parts := make([]string, len(ranges))
		for i, r := range ranges {
			parts[i] = fmt.Sprintf("%d", r.Head)
		}
		if got := strings.Join(parts, ","); got != "2,5,8" {
			t.Fatalf("selection ranges head = %q, want %q", got, "2,5,8")
		}
	})
}

// TestCM6HistoryUndoSelection ports describe("undoSelection") of
// codemirror/commands test/test-history.ts (commit 6f83cb9): 11 cases.
func TestCM6HistoryUndoSelection(t *testing.T) {
	t.Run("allows to undo a change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("newtext")
		s.command(cm6CmdUndoSelection, true)
		s.wantDoc("")
	})

	t.Run("allows to undo selection-only transactions", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "")
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after undoSelection", 0)
	})

	t.Run("merges selection-only transactions from keyboard", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "select")
		s.setSelection(SingleSelection(3, 3), "select")
		s.setSelection(SingleSelection(1, 1), "select")
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after undoSelection", 0)
	})

	t.Run("doesn't merge selection-only transactions from other sources", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "")
		s.setSelection(SingleSelection(3, 3), "")
		s.setSelection(SingleSelection(1, 1), "")
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after first undoSelection", 3)
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after second undoSelection", 2)
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after third undoSelection", 0)
	})

	t.Run("doesn't merge selection-only transactions if they change the number of selections", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "select")
		s.setSelection(cm6Cursors(1, 3), "select")
		s.setSelection(SingleSelection(1, 1), "select")
		s.command(cm6CmdUndoSelection, true)
		if got := len(s.sel.Ranges()); got != 2 {
			t.Fatalf("selection.ranges length = %d, want 2", got)
		}
		s.wantSel("after first undoSelection", cm6Cursors(1, 3))
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after second undoSelection", 0)
	})

	t.Run("doesn't merge selection-only transactions if a selection changes empty state", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "select")
		s.setSelection(SingleSelection(2, 3), "select")
		s.setSelection(SingleSelection(1, 1), "select")
		s.command(cm6CmdUndoSelection, true)
		if got := s.sel.Main().Anchor; got != 2 {
			t.Fatalf("selection.main.anchor = %d, want 2", got)
		}
		s.wantHead("after first undoSelection", 3)
		s.command(cm6CmdUndoSelection, true)
		s.wantHead("after second undoSelection", 0)
	})

	t.Run("allows to redo a change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("newtext")
		s.command(cm6CmdUndoSelection, true)
		s.command(cm6CmdRedoSelection, true)
		s.wantDoc("newtext")
	})

	t.Run("allows to redo selection-only transactions", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "abc")
		if got := s.sel.Main().Head; got != 0 {
			t.Fatalf("initial selection.main.head = %d, want 0", got)
		}
		s.setSelection(SingleSelection(2, 2), "")
		s.command(cm6CmdUndoSelection, true)
		s.command(cm6CmdRedoSelection, true)
		s.wantHead("after redoSelection", 2)
	})

	t.Run("only changes selection", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hi")
		s.isolateBefore()
		selection := s.sel
		s.setSelection(SingleSelection(0, 2), "")
		selection2 := s.sel
		s.command(cm6CmdUndoSelection, true)
		s.wantSel("after undoSelection", selection)
		s.wantDoc("hi")
		s.command(cm6CmdRedoSelection, true)
		s.wantSel("after redoSelection", selection2)
		s.replaceSelection("hello")
		s.wantDoc("hello")
		s.command(cm6CmdUndoSelection, true)
		s.wantSel("after undoSelection of the change", selection2)
		s.wantDoc("hi")
		s.command(cm6CmdRedo, true)
		s.wantHead("after redo", 5)
		s.wantDoc("hello")
	})

	t.Run("can undo a selection through remote changes", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("hello")
		selection := s.sel
		s.setSelection(SingleSelection(0, 2), "")
		s.receive("oops", 0)
		s.receive("!", 9)
		s.wantSel("after remote changes", SingleSelection(4, 6))
		s.command(cm6CmdUndoSelection, true)
		s.wantDoc("oopshello!")
		s.wantSel("after undoSelection", selection)
	})

	t.Run("preserves text inserted inside a change", func(t *testing.T) {
		s := newCM6Hist(t, HistoryConfig{}, "")
		s.cm6Type("1234")
		s.receive("x", 2)
		s.wantDoc("12x34")
		s.command(cm6CmdUndo, true)
		s.wantDoc("x")
	})
}
