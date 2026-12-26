package document

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// histHarness wires a History to a Model for the tests below. Sequential
// transactions get deterministic, strictly increasing times so grouping never
// depends on wall-clock timing.
type histHarness struct {
	t    *testing.T
	m    *Model
	h    *History
	now  time.Time
	step time.Duration
}

func newHistHarness(t *testing.T, doc string, cfg HistoryConfig) *histHarness {
	t.Helper()
	h := NewHistory(cfg)
	m := NewModel(NewText([]byte(doc)))
	detach := h.Attach(m)
	t.Cleanup(detach)
	return &histHarness{
		t:    t,
		m:    m,
		h:    h,
		now:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		step: time.Millisecond,
	}
}

func (hh *histHarness) at() time.Time {
	tm := hh.now
	hh.now = hh.now.Add(hh.step)
	return tm
}

// applyRaw applies tx without touching BaseVersion.
func (hh *histHarness) applyRaw(tx *Transaction) *Text {
	hh.t.Helper()
	next, err := hh.m.Apply(tx)
	if err != nil {
		hh.t.Fatalf("Apply: %v", err)
	}
	return next
}

// apply stamps tx with the current version and applies it.
func (hh *histHarness) apply(tx *Transaction) *Text {
	hh.t.Helper()
	tx.BaseVersion = hh.m.Text().Version()
	return hh.applyRaw(tx)
}

func (hh *histHarness) insert(from, to int, text, ev string) {
	hh.t.Helper()
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: from, To: to, Insert: []byte(text)}),
		UserEvent: ev,
		Time:      hh.at(),
	})
}

func (hh *histHarness) text() string {
	return string(hh.m.Text().Bytes())
}

func (hh *histHarness) wantDoc(want string) {
	hh.t.Helper()
	if got := hh.text(); got != want {
		hh.t.Fatalf("document = %q, want %q", got, want)
	}
}

func (hh *histHarness) wantDepths(undo, redo int) {
	hh.t.Helper()
	if got := hh.h.UndoDepth(); got != undo {
		hh.t.Fatalf("UndoDepth = %d, want %d", got, undo)
	}
	if got := hh.h.RedoDepth(); got != redo {
		hh.t.Fatalf("RedoDepth = %d, want %d", got, redo)
	}
}

// undo builds and applies the undo transaction, failing when none is
// available.
func (hh *histHarness) undo(sel Selection) *Transaction {
	hh.t.Helper()
	tx, ok := hh.h.Undo(hh.m.Text(), sel)
	if !ok {
		hh.t.Fatal("Undo: ok = false, want true")
	}
	hh.applyRaw(tx)
	return tx
}

func (hh *histHarness) redo(sel Selection) *Transaction {
	hh.t.Helper()
	tx, ok := hh.h.Redo(hh.m.Text(), sel)
	if !ok {
		hh.t.Fatal("Redo: ok = false, want true")
	}
	hh.applyRaw(tx)
	return tx
}

func (hh *histHarness) undoSelection(sel Selection) *Transaction {
	hh.t.Helper()
	tx, ok := hh.h.UndoSelection(hh.m.Text(), sel)
	if !ok {
		hh.t.Fatal("UndoSelection: ok = false, want true")
	}
	hh.applyRaw(tx)
	return tx
}

func (hh *histHarness) redoSelection(sel Selection) *Transaction {
	hh.t.Helper()
	tx, ok := hh.h.RedoSelection(hh.m.Text(), sel)
	if !ok {
		hh.t.Fatal("RedoSelection: ok = false, want true")
	}
	hh.applyRaw(tx)
	return tx
}

// histCursors builds a selection of empty cursors at the given positions.
func histCursors(positions ...int) Selection {
	ranges := make([]SelectionRange, len(positions))
	for i, p := range positions {
		ranges[i] = SelectionRange{Anchor: p, Head: p}
	}
	return NewSelection(ranges, 0)
}

// histWantSelection compares range positions and the main index (cursor assoc
// is not part of CM6's EditorSelection.eq).
func histWantSelection(t *testing.T, got, want Selection) {
	t.Helper()
	gr, wr := got.Ranges(), want.Ranges()
	if len(gr) != len(wr) || got.MainIndex() != want.MainIndex() {
		t.Fatalf("selection = %v (main %d), want %v (main %d)", gr, got.MainIndex(), wr, want.MainIndex())
	}
	for i := range gr {
		if gr[i].Anchor != wr[i].Anchor || gr[i].Head != wr[i].Head {
			t.Fatalf("selection = %v, want %v", gr, wr)
		}
	}
}

func TestHistoryUndoRedoBasics(t *testing.T) {
	hh := newHistHarness(t, "abc", HistoryConfig{})
	sel := histCursors(0)

	if tx, ok := hh.h.Undo(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("Undo on empty history = (%v, %v), want (nil, false)", tx, ok)
	}
	if tx, ok := hh.h.Redo(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("Redo on empty history = (%v, %v), want (nil, false)", tx, ok)
	}
	hh.wantDepths(0, 0)

	hh.insert(1, 1, "X", "input.type")
	hh.wantDoc("aXbc")
	hh.wantDepths(1, 0)

	cur := hh.m.Text()
	tx, ok := hh.h.Undo(cur, sel)
	if !ok {
		t.Fatal("Undo: ok = false, want true")
	}
	if tx.UserEvent != "undo" {
		t.Fatalf("undo UserEvent = %q, want %q", tx.UserEvent, "undo")
	}
	if tx.BaseVersion != cur.Version() {
		t.Fatalf("undo BaseVersion = %d, want %d", tx.BaseVersion, cur.Version())
	}
	wantStart := histCursors(0)
	if tx.StartSelection == nil || !selectionEqual(*tx.StartSelection, wantStart) {
		t.Fatalf("undo StartSelection = %v, want %v", tx.StartSelection, wantStart)
	}
	if tx.Changes == nil || tx.Changes.Len() != 4 || tx.Changes.NewLen() != 3 {
		t.Fatalf("undo Changes lengths = %d -> %d, want 4 -> 3", tx.Changes.Len(), tx.Changes.NewLen())
	}
	// Pure until applied: the document and the depths do not move.
	hh.wantDoc("aXbc")
	hh.wantDepths(1, 0)

	hh.applyRaw(tx)
	hh.wantDoc("abc")
	hh.wantDepths(0, 1)
	if tx, ok := hh.h.Undo(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("second Undo = (%v, %v), want (nil, false)", tx, ok)
	}

	cur = hh.m.Text()
	tx, ok = hh.h.Redo(cur, sel)
	if !ok {
		t.Fatal("Redo: ok = false, want true")
	}
	if tx.UserEvent != "redo" {
		t.Fatalf("redo UserEvent = %q, want %q", tx.UserEvent, "redo")
	}
	// Pure until applied.
	hh.wantDoc("abc")
	hh.wantDepths(0, 1)
	hh.applyRaw(tx)
	hh.wantDoc("aXbc")
	hh.wantDepths(1, 0)
	if tx, ok := hh.h.Redo(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("second Redo = (%v, %v), want (nil, false)", tx, ok)
	}

	// A new recorded edit clears the redo branch.
	hh.undo(sel)
	hh.wantDepths(0, 1)
	hh.insert(0, 0, "Y", "input.type")
	hh.wantDoc("Yabc")
	hh.wantDepths(1, 0)
	if tx, ok := hh.h.Redo(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("Redo after new edit = (%v, %v), want (nil, false)", tx, ok)
	}
	hh.undo(sel)
	hh.wantDoc("abc")
	hh.wantDepths(0, 1)
}

func TestHistoryPureUndoRedo(t *testing.T) {
	t.Run("failed apply loses no event", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "a", "input.type")
		cur := hh.m.Text()
		tx, ok := hh.h.Undo(cur, histCursors(1))
		if !ok {
			t.Fatal("Undo: ok = false")
		}
		tx.BaseVersion = cur.Version() + 100
		if _, err := hh.m.Apply(tx); !errors.Is(err, ErrStaleVersion) {
			t.Fatalf("Apply stale undo: err = %v, want ErrStaleVersion", err)
		}
		hh.wantDoc("a")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(1))
		hh.wantDoc("")
		hh.wantDepths(0, 1)
	})

	t.Run("forged undo user event is a normal edit", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "a", "input.type")
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("x")}),
			UserEvent: "undo",
			Time:      hh.at(),
		})
		hh.wantDoc("xa")
		// Recorded as its own event, not accepted as a history pop: the redo
		// branch stays empty and both edits are undoable.
		hh.wantDepths(2, 0)
		hh.undo(histCursors(2))
		hh.wantDoc("a")
		hh.undo(histCursors(1))
		hh.wantDoc("")
	})

	t.Run("stale origin after a selection event", func(t *testing.T) {
		hh := newHistHarness(t, "abc", HistoryConfig{})
		hh.insert(3, 3, "Z", "input.type")
		hh.wantDoc("abcZ")
		cur := hh.m.Text()
		txUndo, ok := hh.h.Undo(cur, histCursors(4))
		if !ok {
			t.Fatal("Undo: ok = false")
		}
		// A selection-only transaction keeps the version, so txUndo still
		// passes Model validation, but it records a selection event and makes
		// the origin stale.
		start := histCursors(4)
		end := histCursors(0)
		next := hh.apply(&Transaction{
			Selection:      &end,
			StartSelection: &start,
			UserEvent:      "select",
			Time:           hh.at(),
		})
		if next != cur {
			t.Fatal("selection-only transaction published a new snapshot")
		}
		if txUndo.BaseVersion != next.Version() {
			t.Fatal("selection-only transaction changed the version")
		}
		hh.wantDepths(1, 0)
		hh.applyRaw(txUndo)
		// Treated as a normal edit: no event silently dropped, redo not
		// populated, the inverse change recorded as a new undoable event.
		hh.wantDoc("abc")
		hh.wantDepths(2, 0)
		hh.undo(histCursors(3))
		hh.wantDoc("abcZ")
		hh.wantDepths(1, 1)
		// The selection event survived on the first event instead of being
		// dropped: UndoSelection restores its recorded selection cursor 4.
		txSel, ok := hh.h.UndoSelection(hh.m.Text(), histCursors(3))
		if !ok {
			t.Fatal("UndoSelection: ok = false")
		}
		if txSel.Changes != nil {
			t.Fatal("UndoSelection of a selection event carries changes")
		}
		if txSel.Selection == nil {
			t.Fatal("UndoSelection Selection = nil")
		}
		histWantSelection(t, *txSel.Selection, histCursors(4))
		hh.applyRaw(txSel)
		hh.wantDoc("abcZ")
		hh.undo(histCursors(4))
		hh.wantDoc("abc")
		hh.wantDepths(0, 2)
	})
}

func TestHistorySelectionRestore(t *testing.T) {
	t.Run("restores start selection on undo", histRestoreStartSelection)
	t.Run("no start selection leaves selection to the views", histNoStartSelection)
	t.Run("restores the selection before the first change in a group", histRestoreGroupStartSelection)
	t.Run("puts the cursor after the change on redo", histCursorAfterChangeOnRedo)
	t.Run("restores multi-cursor selection on redo", histRestoreMultiCursorOnRedo)
}

func histRestoreStartSelection(t *testing.T) {
	hh := newHistHarness(t, "abc", HistoryConfig{})
	start := SingleSelection(1, 2)
	after := SingleSelection(1, 3)
	hh.apply(&Transaction{
		Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 2, Insert: []byte("XY")}),
		Selection:      &after,
		StartSelection: &start,
		UserEvent:      "input.type",
		Time:           hh.at(),
	})
	hh.wantDoc("aXYc")

	cur := hh.m.Text()
	tx, ok := hh.h.Undo(cur, after)
	if !ok {
		t.Fatal("Undo: ok = false")
	}
	if tx.Selection == nil {
		t.Fatal("undo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start)
	hh.applyRaw(tx)
	hh.wantDoc("abc")

	tx, ok = hh.h.Redo(hh.m.Text(), start)
	if !ok {
		t.Fatal("Redo: ok = false")
	}
	if tx.Selection == nil {
		t.Fatal("redo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, SingleSelection(1, 3))
	hh.applyRaw(tx)
	hh.wantDoc("aXYc")
}

func histNoStartSelection(t *testing.T) {
	hh := newHistHarness(t, "abc", HistoryConfig{})
	hh.insert(3, 3, "Z", "input.type")
	hh.wantDoc("abcZ")
	cur := hh.m.Text()
	viewSel := histCursors(3)
	tx, ok := hh.h.Undo(cur, viewSel)
	if !ok {
		t.Fatal("Undo: ok = false")
	}
	if tx.Selection != nil {
		t.Fatalf("undo Selection = %v, want nil", *tx.Selection)
	}
	hh.applyRaw(tx)
	hh.wantDoc("abc")
	tx, ok = hh.h.Redo(hh.m.Text(), histCursors(2))
	if !ok {
		t.Fatal("Redo: ok = false")
	}
	if tx.Selection == nil {
		t.Fatal("redo Selection = nil, want the undone view selection")
	}
	histWantSelection(t, *tx.Selection, viewSel)
	hh.applyRaw(tx)
	hh.wantDoc("abcZ")
}

func histRestoreGroupStartSelection(t *testing.T) {
	hh := newHistHarness(t, "", HistoryConfig{})
	start0, after1 := histCursors(0), histCursors(1)
	hh.apply(&Transaction{
		Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
		Selection:      &after1,
		StartSelection: &start0,
		UserEvent:      "input.type",
		Time:           hh.at(),
	})
	start1, after2 := histCursors(1), histCursors(2)
	hh.apply(&Transaction{
		Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
		Selection:      &after2,
		StartSelection: &start1,
		UserEvent:      "input.type",
		Time:           hh.at(),
	})
	hh.wantDoc("ab")
	hh.wantDepths(1, 0)
	tx := hh.undo(after2)
	hh.wantDoc("")
	if tx.Selection == nil {
		t.Fatal("undo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start0)
}

func histCursorAfterChangeOnRedo(t *testing.T) {
	hh := newHistHarness(t, "one\n\ntwo", HistoryConfig{})
	start := histCursors(0)
	after := histCursors(4)
	hh.apply(&Transaction{
		Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 3, To: 3, Insert: []byte("!")}),
		Selection:      &after,
		StartSelection: &start,
		UserEvent:      "input.type",
		Time:           hh.at(),
	})
	hh.wantDoc("one!\n\ntwo")
	// Selection-only transaction to the end of the document.
	docEnd := histCursors(9)
	hh.apply(&Transaction{Selection: &docEnd, StartSelection: &after, UserEvent: "select", Time: hh.at()})
	tx := hh.undo(histCursors(9))
	if tx.Selection == nil {
		t.Fatal("undo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start)
	hh.wantDoc("one\n\ntwo")
	tx = hh.redo(histCursors(0))
	if tx.Selection == nil {
		t.Fatal("redo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, after)
	hh.wantDoc("one!\n\ntwo")
}

func histRestoreMultiCursorOnRedo(t *testing.T) {
	hh := newHistHarness(t, "a\nb\nc\n", HistoryConfig{})
	before := histCursors(1, 3, 5)
	after := histCursors(2, 5, 8)
	changes := NewChangeSet(hh.m.Text(),
		ChangeSpec{From: 1, To: 1, Insert: []byte("-")},
		ChangeSpec{From: 3, To: 3, Insert: []byte("-")},
		ChangeSpec{From: 5, To: 5, Insert: []byte("-")})
	hh.apply(&Transaction{
		Changes:        changes,
		Selection:      &after,
		StartSelection: &before,
		UserEvent:      "input",
		Time:           hh.at(),
	})
	hh.wantDoc("a-\nb-\nc-\n")
	// Moving the cursor records a selection after on the change event.
	zero := histCursors(0)
	hh.apply(&Transaction{Selection: &zero, StartSelection: &after, UserEvent: "select", Time: hh.at()})
	tx := hh.undo(zero)
	if tx.Selection == nil {
		t.Fatal("undo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, before)
	hh.wantDoc("a\nb\nc\n")
	hh.apply(&Transaction{Selection: &zero, StartSelection: &before, UserEvent: "select", Time: hh.at()})
	tx = hh.redo(zero)
	if tx.Selection == nil {
		t.Fatal("redo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, after)
	hh.wantDoc("a-\nb-\nc-\n")
}

func TestHistoryGroupingTimeWindow(t *testing.T) {
	hh := newHistHarness(t, "", HistoryConfig{NewGroupDelay: 1000 * time.Millisecond})
	t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
		UserEvent: "input.type",
		Time:      at(0),
	})
	hh.wantDepths(1, 0)

	// 999 ms after the previous transaction: joins.
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
		UserEvent: "input.type",
		Time:      at(999),
	})
	hh.wantDoc("ab")
	hh.wantDepths(1, 0)

	// Still 999 ms after the previous transaction, although the group is now
	// almost 2 s old: the window slides with every transaction.
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 2, To: 2, Insert: []byte("c")}),
		UserEvent: "input.type",
		Time:      at(1998),
	})
	hh.wantDoc("abc")
	hh.wantDepths(1, 0)

	// Exactly one delay after the previous transaction: a new event.
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 3, To: 3, Insert: []byte("d")}),
		UserEvent: "input.type",
		Time:      at(2998),
	})
	hh.wantDoc("abcd")
	hh.wantDepths(2, 0)

	hh.undo(histCursors(0))
	hh.wantDoc("abc")
	hh.wantDepths(1, 1)
	hh.undo(histCursors(0))
	hh.wantDoc("")
	hh.wantDepths(0, 2)
	hh.redo(histCursors(0))
	hh.wantDoc("abc")
	hh.redo(histCursors(0))
	hh.wantDoc("abcd")
	hh.wantDepths(2, 0)
}

func TestHistoryGroupingAdjacency(t *testing.T) {
	cases := []struct {
		name      string
		doc       string
		first     ChangeSpec
		second    ChangeSpec
		wantDepth int
	}{
		{
			name:      "touching appends join",
			doc:       "",
			first:     ChangeSpec{From: 0, To: 0, Insert: []byte("a")},
			second:    ChangeSpec{From: 1, To: 1, Insert: []byte("b")},
			wantDepth: 1,
		},
		{
			name:      "edits far apart do not join",
			doc:       "abcdef",
			first:     ChangeSpec{From: 0, To: 0, Insert: []byte("X")},
			second:    ChangeSpec{From: 7, To: 7, Insert: []byte("Y")},
			wantDepth: 2,
		},
		{
			name:      "insert at the end of a replacement joins",
			doc:       "abcd",
			first:     ChangeSpec{From: 0, To: 2, Insert: []byte("X")},
			second:    ChangeSpec{From: 1, To: 1, Insert: []byte("Y")},
			wantDepth: 1,
		},
		{
			name:      "insert away from an earlier insert does not join",
			doc:       "abcdef",
			first:     ChangeSpec{From: 0, To: 0, Insert: []byte("X")},
			second:    ChangeSpec{From: 5, To: 5, Insert: []byte("Y")},
			wantDepth: 2,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			hh := newHistHarness(t, tt.doc, HistoryConfig{})
			hh.apply(&Transaction{
				Changes:   NewChangeSet(hh.m.Text(), tt.first),
				UserEvent: "input.type",
				Time:      hh.at(),
			})
			hh.apply(&Transaction{
				Changes:   NewChangeSet(hh.m.Text(), tt.second),
				UserEvent: "input.type",
				Time:      hh.at(),
			})
			hh.wantDepths(tt.wantDepth, 0)
			if tt.wantDepth == 1 {
				hh.undo(histCursors(0))
				hh.wantDoc(tt.doc)
				return
			}
			base := NewText([]byte(tt.doc))
			afterFirst := string(NewChangeSet(base, tt.first).Apply(base).Bytes())
			hh.undo(histCursors(0))
			hh.wantDoc(afterFirst)
			hh.undo(histCursors(0))
			hh.wantDoc(tt.doc)
		})
	}
}

func TestHistoryGroupingUserEvents(t *testing.T) {
	cases := []struct {
		name      string
		firstEv   string
		secondEv  string
		wantDepth int
	}{
		{"absent user events join", "", "", 1},
		{"input.type follows input.type", "input.type", "input.type", 1},
		{"delete follows input.type", "input.type", "delete.backward", 1},
		{"input.type follows delete", "delete.backward", "input.type", 1},
		{"dotted input.type suffix joins", "input.type", "input.type.other", 1},
		{"input.paste does not join", "input.type", "input.paste", 2},
		{"delete suffix without dot does not join", "input.type", "deletex", 2},
		{"undo event does not join", "input.type", "undo", 2},
		{"redo event does not join", "input.type", "redo", 2},
		{"previous paste does not block a joinable event", "input.paste", "input.type", 1},
		{"previous undo does not block a joinable event", "undo", "input.type", 1},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			hh := newHistHarness(t, "", HistoryConfig{})
			hh.insert(0, 0, "a", tt.firstEv)
			hh.insert(1, 1, "b", tt.secondEv)
			hh.wantDoc("ab")
			hh.wantDepths(tt.wantDepth, 0)
			if tt.wantDepth == 2 {
				hh.undo(histCursors(0))
				hh.wantDoc("a")
			}
			hh.undo(histCursors(0))
			hh.wantDoc("")
		})
	}
}

func TestHistoryGroupingCompose(t *testing.T) {
	t.Run("input.type.compose always joins", func(t *testing.T) {
		hh := newHistHarness(t, "abcdefgh", HistoryConfig{NewGroupDelay: 10 * time.Millisecond})
		t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 1, Insert: []byte("X")}),
			UserEvent: "input.type",
			Time:      t0,
		})
		// Far outside the time window and not adjacent.
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 8, To: 8, Insert: []byte("Y")}),
			UserEvent: "input.type.compose",
			Time:      t0.Add(time.Hour),
		})
		hh.wantDoc("XbcdefghY")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("abcdefgh")
	})

	t.Run("input.type.compose joins despite recorded selections and clears them", func(t *testing.T) {
		hh := newHistHarness(t, "abcdefgh", HistoryConfig{NewGroupDelay: 10 * time.Millisecond})
		t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 1, Insert: []byte("X")}),
			UserEvent: "input.type",
			Time:      t0,
		})
		start, end := histCursors(1), histCursors(1)
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: t0.Add(time.Millisecond)})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 8, To: 8, Insert: []byte("Y")}),
			UserEvent: "input.type.compose",
			Time:      t0.Add(time.Hour),
		})
		hh.wantDoc("XbcdefghY")
		hh.wantDepths(1, 0)
		tx := hh.undo(histCursors(0))
		hh.wantDoc("abcdefgh")
		if tx.Selection != nil {
			t.Fatalf("merged event kept a recorded selection: %v", *tx.Selection)
		}
	})

	t.Run("compose.start uses the normal rules", func(t *testing.T) {
		hh := newHistHarness(t, "abcdefgh", HistoryConfig{NewGroupDelay: 10 * time.Millisecond})
		t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 1, Insert: []byte("X")}),
			UserEvent: "input.type",
			Time:      t0,
		})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 8, To: 8, Insert: []byte("Y")}),
			UserEvent: "input.type.compose.start",
			Time:      t0.Add(time.Hour),
		})
		hh.wantDepths(2, 0)
	})
}

func TestHistoryJoinToEvent(t *testing.T) {
	t.Run("predicate overrides adjacency and receives the flag", histJoinOverride)
	t.Run("predicate is skipped when grouping is impossible", histJoinSkipped)
	t.Run("space-aware predicate", histJoinSpace)
	t.Run("predicate cannot change the applied transaction", histJoinIsolated)
}

func histJoinOverride(t *testing.T) {
	var flags []bool
	cfg := HistoryConfig{JoinToEvent: func(_ Transaction, adjacent bool) bool {
		flags = append(flags, adjacent)
		return false
	}}
	hh := newHistHarness(t, "abc", cfg)
	hh.insert(0, 0, "X", "input.type")
	hh.insert(1, 1, "Y", "input.type")
	hh.wantDoc("XYabc")
	hh.wantDepths(2, 0)
	if len(flags) != 1 || !flags[0] {
		t.Fatalf("JoinToEvent flags = %v, want [true]", flags)
	}
	hh.undo(histCursors(0))
	hh.wantDoc("Xabc")
	hh.undo(histCursors(0))
	hh.wantDoc("abc")

	called := 0
	force := HistoryConfig{JoinToEvent: func(_ Transaction, adjacent bool) bool {
		called++
		return !adjacent || called > 0
	}}
	hh2 := newHistHarness(t, "abcdef", force)
	hh2.insert(0, 0, "X", "input.type")
	hh2.insert(7, 7, "Y", "input.type")
	hh2.wantDoc("XabcdefY")
	hh2.wantDepths(1, 0)
	if called != 1 {
		t.Fatalf("JoinToEvent calls = %d, want 1", called)
	}
	hh2.undo(histCursors(0))
	hh2.wantDoc("abcdef")
}

func histJoinSkipped(t *testing.T) {
	calls := 0
	cfg := HistoryConfig{NewGroupDelay: 10 * time.Millisecond, JoinToEvent: func(_ Transaction, _ bool) bool {
		calls++
		return true
	}}

	hh := newHistHarness(t, "", cfg)
	t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
		UserEvent: "input.type",
		Time:      t0,
	})
	// Time window exceeded.
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
		UserEvent: "input.type",
		Time:      t0.Add(time.Hour),
	})
	hh.wantDepths(2, 0)

	// Non-joinable user event.
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 2, To: 2, Insert: []byte("c")}),
		UserEvent: "input.paste",
		Time:      t0.Add(time.Hour + time.Millisecond),
	})
	hh.wantDepths(3, 0)

	// A recorded selection after the previous event.
	start, end := histCursors(1), histCursors(3)
	hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: t0.Add(time.Hour + 2*time.Millisecond)})
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 3, To: 3, Insert: []byte("d")}),
		UserEvent: "input.type",
		Time:      t0.Add(time.Hour + 3*time.Millisecond),
	})
	hh.wantDepths(4, 0)
	if calls != 0 {
		t.Fatalf("JoinToEvent calls = %d, want 0", calls)
	}
}

func histJoinSpace(t *testing.T) {
	cfg := HistoryConfig{JoinToEvent: func(tx Transaction, adjacent bool) bool {
		if !adjacent {
			return false
		}
		for ch := range tx.Changes.Changes(false) {
			if ch.Inserted != "" && ch.Inserted[0] == ' ' {
				return false
			}
		}
		return true
	}}
	hh := newHistHarness(t, "", cfg)
	for _, ch := range []string{"a", "b", " ", "c", "d"} {
		hh.insert(hh.m.Text().Len(), hh.m.Text().Len(), ch, "")
	}
	hh.wantDoc("ab cd")
	hh.wantDepths(2, 0)
	hh.undo(histCursors(0))
	hh.wantDoc("ab")
	hh.undo(histCursors(0))
	hh.wantDoc("")
}

func histJoinIsolated(t *testing.T) {
	cfg := HistoryConfig{JoinToEvent: func(tx Transaction, adjacent bool) bool {
		tx.SkipHistory = true
		tx.UserEvent = "hacked"
		return adjacent
	}}
	hh := newHistHarness(t, "", cfg)
	hh.insert(0, 0, "a", "input.type")
	hh.insert(1, 1, "b", "input.type")
	hh.wantDoc("ab")
	hh.wantDepths(1, 0)
	hh.undo(histCursors(0))
	hh.wantDoc("")
}

func TestHistorySkipHistoryMapping(t *testing.T) {
	t.Run("skipped changes stay when the edit is undone", func(t *testing.T) {
		// CM6 test-history.ts "allows changes that aren't part of the history".
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "hello", "input.type")
		hh.wantDoc("hello")
		hh.wantDepths(1, 0)
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("oops")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 9, To: 9, Insert: []byte("!")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("oopshello!")
		hh.wantDepths(1, 0)
		tx := hh.undo(histCursors(0))
		hh.wantDoc("oops!")
		hh.wantDepths(0, 1)
		if tx.Changes == nil || tx.Changes.Len() != 10 || tx.Changes.NewLen() != 5 {
			t.Fatalf("undo Changes lengths = %d -> %d, want 10 -> 5", tx.Changes.Len(), tx.Changes.NewLen())
		}
		hh.redo(histCursors(0))
		hh.wantDoc("oopshello!")
		hh.wantDepths(1, 0)
	})

	t.Run("remote changes are mapped like skipped ones", func(t *testing.T) {
		hh := newHistHarness(t, "abc", HistoryConfig{})
		hh.insert(3, 3, "X", "input.type")
		hh.apply(&Transaction{
			Changes: NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("Y")}),
			Remote:  true,
			Time:    hh.at(),
		})
		hh.wantDoc("YabcX")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("Yabc")
		hh.wantDepths(0, 1)
		hh.redo(histCursors(0))
		hh.wantDoc("YabcX")
		hh.wantDepths(1, 0)
	})

	t.Run("redo branch is mapped through skipped changes", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "a", "input.type")
		hh.insert(1, 1, "b", "input.type")
		hh.wantDoc("ab")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("")
		hh.wantDepths(0, 1)
		hh.apply(&Transaction{
			Changes: NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
			Remote:  true,
			Time:    hh.at(),
		})
		hh.wantDoc("X")
		hh.wantDepths(0, 1)
		hh.redo(histCursors(0))
		hh.wantDoc("Xab")
		hh.wantDepths(1, 0)
	})

	t.Run("skipped insert inside a recorded change survives undo", func(t *testing.T) {
		// CM6 test-history.ts "preserves text inserted inside a change".
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "1234", "input.type")
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 2, To: 2, Insert: []byte("x")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("12x34")
		hh.undo(histCursors(0))
		hh.wantDoc("x")
		hh.redo(histCursors(0))
		hh.wantDoc("12x34")
	})

	t.Run("unsynced delete maps the event away", func(t *testing.T) {
		// CM6 test-history.ts "supports overlapping unsynced deletes".
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "hi", "input.type")
		hh.apply(&Transaction{Time: hh.at(), Isolate: IsolateBefore})
		hh.insert(2, 2, "hello", "input.type")
		hh.wantDoc("hihello")
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 7}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("")
		hh.wantDepths(0, 0)
		if tx, ok := hh.h.Undo(hh.m.Text(), histCursors(0)); ok || tx != nil {
			t.Fatalf("Undo after all events were mapped away = (%v, %v), want (nil, false)", tx, ok)
		}
	})

	t.Run("grouping continues across a skipped change", func(t *testing.T) {
		// CM6 test-history.ts "can group events around a non-history transaction".
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "a", "")
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.insert(1, 1, "c", "")
		hh.wantDoc("acb")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("b")
	})

	t.Run("skipped transaction without changes leaves history untouched", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.insert(0, 0, "a", "input.type")
		hh.apply(&Transaction{SkipHistory: true, Time: hh.at()})
		hh.apply(&Transaction{Changes: NewChangeSet(hh.m.Text()), SkipHistory: true, Time: hh.at()})
		hh.apply(&Transaction{Remote: true, Time: hh.at()})
		hh.wantDoc("a")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("")
	})

	t.Run("skip with isolate before resets grouping", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
			UserEvent: "input.type",
			Time:      hh.at(),
		})
		hh.apply(&Transaction{SkipHistory: true, Isolate: IsolateBefore, Time: hh.at()})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
			UserEvent: "input.type",
			Time:      hh.at(),
		})
		hh.wantDoc("ab")
		hh.wantDepths(2, 0)
	})

	t.Run("skip with isolate after keeps the grouping window", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
			UserEvent: "input.type",
			Time:      hh.at(),
		})
		hh.apply(&Transaction{SkipHistory: true, Isolate: IsolateAfter, Time: hh.at()})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
			UserEvent: "input.type",
			Time:      hh.at(),
		})
		hh.wantDoc("ab")
		hh.wantDepths(1, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("")
	})
}

func TestHistorySelectionEvents(t *testing.T) {
	t.Run("selection change breaks grouping", histSelectionBreaksGroup)
	t.Run("selection-only transactions are not undoable by Undo", histSelectionOnlyNotUndoable)
	t.Run("selection-only events from other sources do not merge", histSelectionEventsOtherSources)
	t.Run("keyboard select events merge by shape", histSelectEventsMerge)
	t.Run("range count change starts a new selection event", histSelectRangeCountChange)
	t.Run("emptiness change starts a new selection event", histSelectEmptinessChange)
	t.Run("undoSelection undoes a change when no selection follows", histUndoSelectionChange)
	t.Run("undoSelection changes only the selection", histUndoSelectionOnlySelection)
	t.Run("selections recorded after one event are capped", histSelectionEventCap)
}

func histSelectionEventCap(t *testing.T) {
	// CM6 keeps the most recent MaxSelectionsPerEvent (200) selections per
	// event (CMH:251-258) but its slice-then-push transiently holds 201;
	// ADR-001 v2.3 caps strictly at the newest 200 (an intentional deviation,
	// which this test pins).
	const moves = 230
	hh := newHistHarness(t, strings.Repeat("a", moves+1), HistoryConfig{})
	for i := range moves {
		start, end := histCursors(i), histCursors(i+1)
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, Time: hh.at()})
	}
	sel := histCursors(moves)
	for restored := moves - 1; restored >= moves-maxSelectionsPerEvent; restored-- {
		tx := hh.undoSelection(sel)
		if tx.Selection == nil {
			t.Fatal("UndoSelection Selection = nil")
		}
		histWantSelection(t, *tx.Selection, histCursors(restored))
		sel = *tx.Selection
	}
	if tx, ok := hh.h.UndoSelection(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("UndoSelection past the cap = (%v, %v), want (nil, false)", tx, ok)
	}
}

func histSelectionBreaksGroup(t *testing.T) {
	// CM6 test-history.ts "doesn't merge document changes if there's a
	// selection change in between".
	hh := newHistHarness(t, "", HistoryConfig{})
	hh.insert(0, 0, "hi", "input.type")
	start, end := histCursors(2), SingleSelection(0, 2)
	hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
	hh.apply(&Transaction{
		Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 2, Insert: []byte("hello")}),
		UserEvent: "input.type",
		Time:      hh.at(),
	})
	hh.wantDoc("hello")
	hh.wantDepths(2, 0)
}

func histSelectionOnlyNotUndoable(t *testing.T) {
	// CM6 test-history.ts "doesn't undo selection-only transactions" and
	// "allows to undo/redo selection-only transactions".
	hh := newHistHarness(t, "abc", HistoryConfig{})
	before := hh.m.Text()
	start, end := histCursors(0), histCursors(2)
	next := hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
	if next != before || next.Version() != before.Version() {
		t.Fatal("selection-only transaction published a new snapshot or version")
	}
	hh.wantDepths(0, 0)
	if tx, ok := hh.h.Undo(hh.m.Text(), end); ok || tx != nil {
		t.Fatalf("Undo = (%v, %v), want (nil, false)", tx, ok)
	}
	if tx, ok := hh.h.Redo(hh.m.Text(), end); ok || tx != nil {
		t.Fatalf("Redo = (%v, %v), want (nil, false)", tx, ok)
	}
	tx := hh.undoSelection(end)
	hh.wantDoc("abc")
	if tx.Changes != nil {
		t.Fatal("UndoSelection of a selection event carries changes")
	}
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start)
	if tx.UserEvent != "select.undo" {
		t.Fatalf("UndoSelection UserEvent = %q, want %q", tx.UserEvent, "select.undo")
	}
	// The leading selection-only event in the redo branch is not counted.
	hh.wantDepths(0, 0)
	tx = hh.redoSelection(start)
	if tx.Selection == nil {
		t.Fatal("RedoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, end)
	if tx.UserEvent != "select.redo" {
		t.Fatalf("RedoSelection UserEvent = %q, want %q", tx.UserEvent, "select.redo")
	}
	hh.wantDoc("abc")
}

func histSelectionEventsOtherSources(t *testing.T) {
	// CM6 test-history.ts "doesn't merge selection-only transactions from
	// other sources".
	hh := newHistHarness(t, "abc", HistoryConfig{})
	for _, mv := range [][2]int{{0, 2}, {2, 3}, {3, 1}} {
		start, end := histCursors(mv[0]), histCursors(mv[1])
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, Time: hh.at()})
	}
	sel := histCursors(1)
	for _, wantPos := range []int{3, 2, 0} {
		tx := hh.undoSelection(sel)
		if tx.Selection == nil {
			t.Fatal("UndoSelection Selection = nil")
		}
		histWantSelection(t, *tx.Selection, histCursors(wantPos))
		sel = *tx.Selection
	}
	if tx, ok := hh.h.UndoSelection(hh.m.Text(), sel); ok || tx != nil {
		t.Fatalf("UndoSelection after exhausting selection events = (%v, %v), want (nil, false)", tx, ok)
	}
	// RedoSelection walks the undone selections back: cursor 2 then 3.
	for _, wantPos := range []int{2, 3} {
		tx := hh.redoSelection(sel)
		if tx.Selection == nil {
			t.Fatal("RedoSelection Selection = nil")
		}
		histWantSelection(t, *tx.Selection, histCursors(wantPos))
		sel = *tx.Selection
	}
}

func histSelectEventsMerge(t *testing.T) {
	// CM6 test-history.ts "merges selection-only transactions from keyboard".
	hh := newHistHarness(t, "abc", HistoryConfig{})
	for _, mv := range [][2]int{{0, 2}, {2, 3}, {3, 1}} {
		start, end := histCursors(mv[0]), histCursors(mv[1])
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
	}
	tx := hh.undoSelection(histCursors(1))
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, histCursors(0))
	if tx, ok := hh.h.UndoSelection(hh.m.Text(), *tx.Selection); ok || tx != nil {
		t.Fatalf("merged selection event popped twice = (%v, %v), want (nil, false)", tx, ok)
	}
	// RedoSelection restores the selection before the undoSelection.
	tx = hh.redoSelection(histCursors(0))
	if tx.Selection == nil {
		t.Fatal("RedoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, histCursors(1))
}

func histSelectRangeCountChange(t *testing.T) {
	// CM6 test-history.ts "doesn't merge selection-only transactions if
	// they change the number of selections".
	hh := newHistHarness(t, "abc", HistoryConfig{})
	start0, end1 := histCursors(0), histCursors(2)
	hh.apply(&Transaction{Selection: &end1, StartSelection: &start0, UserEvent: "select", Time: hh.at()})
	two := histCursors(1, 3)
	hh.apply(&Transaction{Selection: &two, StartSelection: &end1, UserEvent: "select", Time: hh.at()})
	start2, end3 := two, histCursors(1)
	hh.apply(&Transaction{Selection: &end3, StartSelection: &start2, UserEvent: "select", Time: hh.at()})

	tx := hh.undoSelection(end3)
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	if got := len(tx.Selection.Ranges()); got != 2 {
		t.Fatalf("UndoSelection ranges = %d, want 2", got)
	}
	histWantSelection(t, *tx.Selection, two)
	tx = hh.undoSelection(two)
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start0)
}

func histSelectEmptinessChange(t *testing.T) {
	// CM6 test-history.ts "doesn't merge selection-only transactions if a
	// selection changes empty state".
	hh := newHistHarness(t, "abc", HistoryConfig{})
	start0, end1 := histCursors(0), histCursors(2)
	hh.apply(&Transaction{Selection: &end1, StartSelection: &start0, UserEvent: "select", Time: hh.at()})
	nonEmpty := SingleSelection(2, 3)
	hh.apply(&Transaction{Selection: &nonEmpty, StartSelection: &end1, UserEvent: "select", Time: hh.at()})
	start2, end3 := nonEmpty, histCursors(1)
	hh.apply(&Transaction{Selection: &end3, StartSelection: &start2, UserEvent: "select", Time: hh.at()})

	tx := hh.undoSelection(end3)
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, nonEmpty)
	tx = hh.undoSelection(nonEmpty)
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start0)
}

func histUndoSelectionChange(t *testing.T) {
	// CM6 test-history.ts "undoSelection allows to undo/redo a change".
	hh := newHistHarness(t, "", HistoryConfig{})
	hh.insert(0, 0, "newtext", "input.type")
	tx := hh.undoSelection(histCursors(7))
	hh.wantDoc("")
	if tx.Changes == nil {
		t.Fatal("UndoSelection of a change carries no changes")
	}
	if tx.UserEvent != "undo" {
		t.Fatalf("UndoSelection UserEvent = %q, want %q", tx.UserEvent, "undo")
	}
	tx = hh.redoSelection(histCursors(0))
	hh.wantDoc("newtext")
	if tx.Changes == nil {
		t.Fatal("RedoSelection of a change carries no changes")
	}
	if tx.UserEvent != "redo" {
		t.Fatalf("RedoSelection UserEvent = %q, want %q", tx.UserEvent, "redo")
	}
}

func histUndoSelectionOnlySelection(t *testing.T) {
	// CM6 test-history.ts "undoSelection only changes selection".
	hh := newHistHarness(t, "", HistoryConfig{})
	start0, after2 := histCursors(0), histCursors(2)
	hh.apply(&Transaction{
		Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("hi")}),
		Selection:      &after2,
		StartSelection: &start0,
		UserEvent:      "input.type",
		Time:           hh.at(),
	})
	hh.apply(&Transaction{Time: hh.at(), Isolate: IsolateBefore})
	before := histCursors(2)
	selection := SingleSelection(0, 2)
	hh.apply(&Transaction{Selection: &selection, StartSelection: &before, UserEvent: "select", Time: hh.at()})
	hh.wantDepths(1, 0)

	tx := hh.undoSelection(selection)
	hh.wantDoc("hi")
	if tx.Changes != nil {
		t.Fatal("UndoSelection of a selection event carries changes")
	}
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, before)
	hh.wantDepths(1, 0)

	tx = hh.redoSelection(before)
	if tx.Selection == nil {
		t.Fatal("RedoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, selection)
	hh.wantDepths(1, 0)

	after := histCursors(5)
	hh.apply(&Transaction{
		Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 2, Insert: []byte("hello")}),
		Selection:      &after,
		StartSelection: &selection,
		UserEvent:      "input",
		Time:           hh.at(),
	})
	hh.wantDoc("hello")
	hh.wantDepths(2, 0)

	tx = hh.undoSelection(after)
	hh.wantDoc("hi")
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, selection)
	hh.wantDepths(1, 1)

	tx = hh.redo(selection)
	hh.wantDoc("hello")
	if tx.Selection == nil {
		t.Fatal("Redo Selection = nil")
	}
	histWantSelection(t, *tx.Selection, SingleSelection(0, 5))
}

func TestHistoryDepthAndTrimming(t *testing.T) {
	t.Run("default min depth trims lazily", histTrimDefault)
	t.Run("custom min depth keeps the newest events", histTrimCustom)
	t.Run("depth counters across skip, undo and redo", histDepthCounters)
	t.Run("leading selection event is not counted", histLeadingSelectionDepth)
}

func histTrimDefault(t *testing.T) {
	hh := newHistHarness(t, "", HistoryConfig{})
	maxDepth := 0
	for range 130 {
		hh.insert(hh.m.Text().Len(), hh.m.Text().Len(), "a", "test.edit")
		if d := hh.h.UndoDepth(); d > maxDepth {
			maxDepth = d
		}
	}
	// Trimmed when an append would exceed MinDepth + 20 = 120, then it
	// keeps MinDepth + 2 events (CMH:222).
	if maxDepth != 120 {
		t.Fatalf("max UndoDepth = %d, want 120", maxDepth)
	}
	hh.wantDepths(111, 0)
}

func histTrimCustom(t *testing.T) {
	hh := newHistHarness(t, "", HistoryConfig{MinDepth: 10})
	maxDepth := 0
	for range 40 {
		hh.insert(hh.m.Text().Len(), hh.m.Text().Len(), "a", "test.edit")
		if d := hh.h.UndoDepth(); d > maxDepth {
			maxDepth = d
		}
	}
	if maxDepth != 30 {
		t.Fatalf("max UndoDepth = %d, want 30", maxDepth)
	}
	hh.wantDepths(21, 0)
	for range 21 {
		hh.undo(histCursors(0))
	}
	hh.wantDoc(strings.Repeat("a", 19))
	hh.wantDepths(0, 21)
	if tx, ok := hh.h.Undo(hh.m.Text(), histCursors(0)); ok || tx != nil {
		t.Fatalf("Undo after exhausting the trimmed branch = (%v, %v), want (nil, false)", tx, ok)
	}
}

func histDepthCounters(t *testing.T) {
	// CM6 test-history.ts "supports querying for the undo and redo depth".
	hh := newHistHarness(t, "", HistoryConfig{})
	hh.insert(0, 0, "a", "input.type")
	hh.wantDepths(1, 0)
	hh.apply(&Transaction{
		Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("b")}),
		SkipHistory: true,
		Time:        hh.at(),
	})
	hh.wantDepths(1, 0)
	hh.undo(histCursors(0))
	hh.wantDepths(0, 1)
	hh.redo(histCursors(0))
	hh.wantDepths(1, 0)
}

func histLeadingSelectionDepth(t *testing.T) {
	hh := newHistHarness(t, "abc", HistoryConfig{})
	start, end := histCursors(0), histCursors(2)
	hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
	hh.wantDepths(0, 0)
	hh.insert(0, 0, "X", "input.type")
	hh.wantDoc("Xabc")
	hh.wantDepths(1, 0)
	hh.undo(histCursors(1))
	hh.wantDoc("abc")
	hh.wantDepths(0, 1)
	if tx, ok := hh.h.Undo(hh.m.Text(), histCursors(0)); ok || tx != nil {
		t.Fatalf("Undo of a selection-only event = (%v, %v), want (nil, false)", tx, ok)
	}
	tx, ok := hh.h.UndoSelection(hh.m.Text(), histCursors(0))
	if !ok {
		t.Fatal("UndoSelection: ok = false")
	}
	if tx.Changes != nil {
		t.Fatal("UndoSelection of a selection event carries changes")
	}
	if tx.Selection == nil {
		t.Fatal("UndoSelection Selection = nil")
	}
	histWantSelection(t, *tx.Selection, start)
	hh.applyRaw(tx)
	hh.redo(histCursors(0))
	hh.wantDoc("Xabc")
	hh.wantDepths(1, 0)
}

func TestHistoryIsolate(t *testing.T) {
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }

	t.Run("isolate after and full", func(t *testing.T) {
		// CM6 test-history.ts "isolates transactions when asked to".
		hh := newHistHarness(t, "", HistoryConfig{})
		steps := []struct {
			at      int
			isolate Isolate
		}{
			{0, IsolateAfter},
			{1, IsolateNone},
			{2, IsolateAfter},
			{3, IsolateNone},
			{4, IsolateFull},
			{5, IsolateNone},
		}
		const typed = "aacdef"
		for i, st := range steps {
			hh.apply(&Transaction{
				Changes: NewChangeSet(hh.m.Text(), ChangeSpec{From: i, To: i, Insert: []byte(typed[i : i+1])}),
				Isolate: st.isolate,
				Time:    at(st.at),
			})
		}
		hh.wantDoc("aacdef")
		hh.wantDepths(5, 0)
		for _, want := range []string{"aacde", "aacd", "aac", "a", ""} {
			hh.undo(histCursors(0))
			hh.wantDoc(want)
		}
		hh.wantDepths(0, 5)
	})

	t.Run("isolate before on an empty transaction breaks the group", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
			UserEvent: "input.type",
			Time:      at(0),
		})
		hh.apply(&Transaction{Isolate: IsolateBefore, Time: at(1)})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
			UserEvent: "input.type",
			Time:      at(2),
		})
		hh.wantDoc("ab")
		hh.wantDepths(2, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("a")
		hh.undo(histCursors(0))
		hh.wantDoc("")
	})

	t.Run("isolate full breaks on both sides", func(t *testing.T) {
		hh := newHistHarness(t, "", HistoryConfig{})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
			UserEvent: "input.type",
			Isolate:   IsolateFull,
			Time:      at(0),
		})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("b")}),
			UserEvent: "input.type",
			Time:      at(1),
		})
		hh.apply(&Transaction{
			Changes:   NewChangeSet(hh.m.Text(), ChangeSpec{From: 2, To: 2, Insert: []byte("c")}),
			UserEvent: "input.type",
			Isolate:   IsolateFull,
			Time:      at(2),
		})
		hh.wantDoc("abc")
		hh.wantDepths(3, 0)
		hh.undo(histCursors(0))
		hh.wantDoc("ab")
	})

	t.Run("complex editing sequence", func(t *testing.T) {
		// CM6 test-history.ts "can handle complex editing sequences".
		hh := newHistHarness(t, "", HistoryConfig{})
		start0, after5 := histCursors(0), histCursors(5)
		hh.apply(&Transaction{
			Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("hello")}),
			Selection:      &after5,
			StartSelection: &start0,
			UserEvent:      "input.type",
			Time:           at(0),
		})
		hh.apply(&Transaction{Isolate: IsolateBefore, Time: at(1)})
		start5, after6 := histCursors(5), histCursors(6)
		hh.apply(&Transaction{
			Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 5, To: 5, Insert: []byte("!")}),
			Selection:      &after6,
			StartSelection: &start5,
			UserEvent:      "input.type",
			Time:           at(2),
		})
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("....")}),
			SkipHistory: true,
			Time:        at(3),
		})
		start2, after4 := histCursors(2), histCursors(4)
		hh.apply(&Transaction{
			Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 2, To: 2, Insert: []byte("\n\n")}),
			Selection:      &after4,
			StartSelection: &start2,
			UserEvent:      "input.type",
			Time:           at(4),
		})
		hh.wantDoc("..\n\n..hello!")
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 1, To: 1, Insert: []byte("\n\n")}),
			SkipHistory: true,
			Time:        at(5),
		})
		hh.wantDoc(".\n\n.\n\n..hello!")
		hh.undo(histCursors(0))
		hh.wantDoc(".\n\n...hello!")
		hh.undo(histCursors(0))
		hh.wantDoc(".\n\n...hello")
		hh.undo(histCursors(0))
		hh.wantDoc(".\n\n...")
		hh.wantDepths(0, 3)
	})
}

func TestHistoryMappingThroughSkips(t *testing.T) {
	t.Run("changes map through each other", func(t *testing.T) {
		// CM6 test-history.ts "accurately maps changes through each other".
		hh := newHistHarness(t, "123", HistoryConfig{})
		changes := NewChangeSet(hh.m.Text(),
			ChangeSpec{From: 0, To: 1, Insert: []byte("ab")},
			ChangeSpec{From: 1, To: 2, Insert: []byte("cd")},
			ChangeSpec{From: 2, To: 3, Insert: []byte("ef")})
		hh.apply(&Transaction{Changes: changes, UserEvent: "input.type", Time: hh.at()})
		hh.wantDoc("abcdef")
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 2, To: 2, Insert: []byte("!!!!!!!!")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("ab!!!!!!!!cdef")
		hh.undo(histCursors(0))
		hh.wantDoc("1!!!!!!!!23")
		hh.wantDepths(0, 1)
		hh.redo(histCursors(0))
		hh.wantDoc("ab!!!!!!!!cdef")
		hh.wantDepths(1, 0)
	})

	t.Run("selections map through skipped changes", func(t *testing.T) {
		// CM6 test-history.ts "properly maps selections through non-history
		// changes".
		hh := newHistHarness(t, "abc", HistoryConfig{})
		before := histCursors(0, 1, 2)
		after := histCursors(0)
		hh.apply(&Transaction{
			Changes:        NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 3, Insert: []byte("d")}),
			Selection:      &after,
			StartSelection: &before,
			UserEvent:      "input.type",
			Time:           hh.at(),
		})
		hh.wantDoc("d")
		skip := NewChangeSet(hh.m.Text(),
			ChangeSpec{From: 0, To: 0, Insert: []byte("x")},
			ChangeSpec{From: 1, To: 1, Insert: []byte("y")})
		hh.apply(&Transaction{Changes: skip, SkipHistory: true, Time: hh.at()})
		hh.wantDoc("xdy")
		tx := hh.undo(histCursors(0))
		hh.wantDoc("xabcy")
		if tx.Selection == nil {
			t.Fatal("undo Selection = nil")
		}
		got := tx.Selection.Ranges()
		if len(got) != 3 || got[0].From() != 0 || got[1].From() != 2 || got[2].From() != 3 {
			t.Fatalf("undo selection froms = %v, want 0,2,3", got)
		}
	})
}

func TestHistoryAttachDetach(t *testing.T) {
	t.Run("nil model panics", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		assertPanics(t, "Attach(nil)", func() { h.Attach(nil) })
	})

	t.Run("double attach panics", func(t *testing.T) {
		hh := newHistHarness(t, "abc", HistoryConfig{})
		assertPanics(t, "second Attach on the same model", func() { hh.h.Attach(hh.m) })
		assertPanics(t, "second Attach on another model", func() {
			hh.h.Attach(NewModel(NewText([]byte("other"))))
		})
	})

	t.Run("detach stops observing and is idempotent", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		m := NewModel(NewText([]byte("abc")))
		detach := h.Attach(m)
		applyHistEdit(t, m, 0, 0, "X", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		if got := h.UndoDepth(); got != 1 {
			t.Fatalf("UndoDepth = %d, want 1", got)
		}
		detach()
		detach()
		applyHistEdit(t, m, 0, 0, "Y", time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC))
		if got := h.UndoDepth(); got != 1 {
			t.Fatalf("UndoDepth after detach = %d, want 1", got)
		}
	})

	t.Run("attach resets the history", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		m1 := NewModel(NewText([]byte("abc")))
		detach1 := h.Attach(m1)
		applyHistEdit(t, m1, 0, 0, "X", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		if got := h.UndoDepth(); got != 1 {
			t.Fatalf("UndoDepth on the first model = %d, want 1", got)
		}
		detach1()
		other := NewModel(NewText([]byte("hello")))
		detach2 := h.Attach(other)
		t.Cleanup(detach2)
		if got := h.UndoDepth(); got != 0 {
			t.Fatalf("UndoDepth after re-attach = %d, want 0", got)
		}
		if tx, ok := h.Undo(other.Text(), histCursors(0)); ok || tx != nil {
			t.Fatalf("Undo after re-attach = (%v, %v), want (nil, false)", tx, ok)
		}
		applyHistEdit(t, other, 5, 5, "!", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		if got := h.UndoDepth(); got != 1 {
			t.Fatalf("UndoDepth on the new model = %d, want 1", got)
		}
	})

	t.Run("old detach does not detach a new attachment", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		m1 := NewModel(NewText([]byte("a")))
		detach1 := h.Attach(m1)
		detach1()
		m2 := NewModel(NewText([]byte("b")))
		detach2 := h.Attach(m2)
		t.Cleanup(detach2)
		detach1()
		applyHistEdit(t, m2, 1, 1, "!", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		if got := h.UndoDepth(); got != 1 {
			t.Fatalf("UndoDepth = %d, want 1", got)
		}
	})
}

// applyHistEdit applies a single typed insert transaction with an explicit
// time.
func applyHistEdit(t *testing.T, m *Model, from, to int, text string, tm time.Time) {
	t.Helper()
	cur := m.Text()
	if _, err := m.Apply(&Transaction{
		Changes:     NewChangeSet(cur, ChangeSpec{From: from, To: to, Insert: []byte(text)}),
		UserEvent:   "input.type",
		Time:        tm,
		BaseVersion: cur.Version(),
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

func TestHistoryErrorPanics(t *testing.T) {
	assertPanics(t, "negative min depth", func() { NewHistory(HistoryConfig{MinDepth: -1}) })
	assertPanics(t, "negative group delay", func() {
		NewHistory(HistoryConfig{NewGroupDelay: -time.Millisecond})
	})

	h := NewHistory(HistoryConfig{})
	sel := histCursors(0)
	assertPanics(t, "Undo(nil)", func() { _, _ = h.Undo(nil, sel) })
	assertPanics(t, "Redo(nil)", func() { _, _ = h.Redo(nil, sel) })
	assertPanics(t, "UndoSelection(nil)", func() { _, _ = h.UndoSelection(nil, sel) })
	assertPanics(t, "RedoSelection(nil)", func() { _, _ = h.RedoSelection(nil, sel) })

	hh := newHistHarness(t, "héllo", HistoryConfig{})
	hh.insert(0, 0, "!", "input.type")
	cur := hh.m.Text()
	// "!héllo": "é" occupies bytes 2 and 3, so offset 3 is mid-rune.
	assertPanics(t, "mid-rune selection", func() { _, _ = hh.h.Undo(cur, histCursors(3)) })
	assertPanics(t, "out-of-range selection", func() { _, _ = hh.h.Undo(cur, histCursors(99)) })
	assertPanics(t, "negative selection", func() { _, _ = hh.h.Redo(cur, histCursors(-1)) })
	if _, ok := hh.h.Undo(cur, histCursors(2)); !ok {
		t.Fatal("Undo with a valid selection on a rune boundary: ok = false")
	}
}

func TestHistoryReentrantSubscriberApply(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := NewHistory(HistoryConfig{})
	m := NewModel(NewText([]byte("")))
	fired := false
	unsubscribe := m.Subscribe(func(_ *Text, next *Text, tx Transaction) {
		if fired || tx.UserEvent != "input.type" {
			return
		}
		fired = true
		if _, err := m.Apply(&Transaction{
			Changes:     NewChangeSet(next, ChangeSpec{From: next.Len(), To: next.Len(), Insert: []byte("!")}),
			BaseVersion: next.Version(),
			UserEvent:   "input.type",
			Time:        base.Add(time.Millisecond),
		}); err != nil {
			t.Errorf("nested Apply: %v", err)
		}
	})
	defer unsubscribe()
	detach := h.Attach(m)
	defer detach()

	cur := m.Text()
	if _, err := m.Apply(&Transaction{
		Changes:     NewChangeSet(cur, ChangeSpec{From: 0, To: 0, Insert: []byte("ab")}),
		BaseVersion: cur.Version(),
		UserEvent:   "input.type",
		Time:        base,
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "ab!" {
		t.Fatalf("document = %q, want %q", got, "ab!")
	}
	if got := h.UndoDepth(); got != 1 {
		t.Fatalf("UndoDepth = %d, want 1 (both edits grouped)", got)
	}
	tx, ok := h.Undo(m.Text(), histCursors(3))
	if !ok {
		t.Fatal("Undo: ok = false")
	}
	if _, err := m.Apply(tx); err != nil {
		t.Fatalf("Apply undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "" {
		t.Fatalf("document after undo = %q, want empty", got)
	}
}

func TestHistoryConcurrentDepthReads(t *testing.T) {
	hh := newHistHarness(t, "", HistoryConfig{})
	const edits = 50
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			histReadDepths(t, hh.h, hh.m, edits, stop)
		}()
	}
	for range edits {
		hh.insert(hh.m.Text().Len(), hh.m.Text().Len(), "a", "test.edit")
	}
	close(stop)
	wg.Wait()
	if got := hh.h.UndoDepth(); got != edits {
		t.Fatalf("UndoDepth = %d, want %d", got, edits)
	}
	if got := hh.h.RedoDepth(); got != 0 {
		t.Fatalf("RedoDepth = %d, want 0", got)
	}
	hh.wantDoc(strings.Repeat("a", edits))
}

// histReadDepths exercises the history readers concurrently with the writer
// until stop is closed.
func histReadDepths(t *testing.T, h *History, m *Model, edits int, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		if d := h.UndoDepth(); d < 0 || d > edits {
			t.Errorf("UndoDepth = %d, want within [0, %d]", d, edits)
		}
		if d := h.RedoDepth(); d < 0 || d > edits {
			t.Errorf("RedoDepth = %d, want within [0, %d]", d, edits)
		}
		cur := m.Text()
		sel := histCursors(0)
		if tx, ok := h.Undo(cur, sel); ok && tx.BaseVersion != cur.Version() {
			t.Errorf("undo BaseVersion = %d, want %d", tx.BaseVersion, cur.Version())
		}
		_, _ = h.Redo(cur, sel)
		_, _ = h.UndoSelection(cur, sel)
		_, _ = h.RedoSelection(cur, sel)
	}
}

func TestHistorySkipHistoryMapsSelections(t *testing.T) {
	t.Run("selection after an edit maps through a skipped change", func(t *testing.T) {
		hh := newHistHarness(t, "abc", HistoryConfig{})
		hh.insert(3, 3, "X", "input.type")
		hh.wantDoc("abcX")
		start, end := histCursors(4), histCursors(0)
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("Y")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("YabcX")
		hh.undo(histCursors(0))
		hh.wantDoc("Yabc")
		tx := hh.redo(histCursors(0))
		hh.wantDoc("YabcX")
		if tx.Selection == nil {
			t.Fatal("redo Selection = nil")
		}
		// The recorded post-edit cursor 4 of "abcX" is mapped to 5 in "YabcX".
		histWantSelection(t, *tx.Selection, histCursors(5))
	})

	t.Run("leading selection event maps through a skipped change", func(t *testing.T) {
		hh := newHistHarness(t, "abc", HistoryConfig{})
		start, end := histCursors(0), histCursors(2)
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("Xabc")
		hh.wantDepths(0, 0)
		tx := hh.undoSelection(histCursors(3))
		if tx.Changes != nil {
			t.Fatal("UndoSelection of a selection event carries changes")
		}
		if tx.Selection == nil {
			t.Fatal("UndoSelection Selection = nil")
		}
		// The cursor 0 recorded before the skip stays at 0 (assoc -1).
		histWantSelection(t, *tx.Selection, histCursors(0))
		hh.wantDoc("Xabc")
	})

	t.Run("empty selection events are dropped by a skipped change", func(t *testing.T) {
		hh := newHistHarness(t, "abc", HistoryConfig{})
		start, end := histCursors(0), histCursors(2)
		hh.apply(&Transaction{Selection: &end, StartSelection: &start, UserEvent: "select", Time: hh.at()})
		hh.undoSelection(end)
		// The done branch now holds a selection event with no recorded
		// selections left; a skipped change maps it away.
		hh.apply(&Transaction{
			Changes:     NewChangeSet(hh.m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
			SkipHistory: true,
			Time:        hh.at(),
		})
		hh.wantDoc("Xabc")
		hh.wantDepths(0, 0)
		if tx, ok := hh.h.Undo(hh.m.Text(), histCursors(0)); ok || tx != nil {
			t.Fatalf("Undo = (%v, %v), want (nil, false)", tx, ok)
		}
		// The redo branch selection (cursor 2 before the skip) was mapped to 3.
		tx := hh.redoSelection(histCursors(0))
		if tx.Selection == nil {
			t.Fatal("RedoSelection Selection = nil")
		}
		histWantSelection(t, *tx.Selection, histCursors(3))
		hh.wantDoc("Xabc")
	})
}

// TestHistoryEarlierSubscriberOrdering pins the Attach-ordering contract:
// subscribers run in registration order, so a history command issued by a
// subscriber registered before Attach is computed on the pre-transaction
// history state; its origin is stale once the current transaction is observed,
// and the resulting Apply is treated as an ordinary edit — redo is cleared and
// an event is recorded, nothing is lost.
func TestHistoryEarlierSubscriberOrdering(t *testing.T) {
	h := NewHistory(HistoryConfig{})
	m := NewModel(NewText([]byte("ab")))
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	var pending *Transaction
	unsubscribe := m.Subscribe(func(_ *Text, next *Text, tx Transaction) {
		if pending != nil || tx.UserEvent != "select.pointer" {
			return
		}
		undo, ok := h.Undo(next, histCursors(0))
		if !ok {
			t.Error("Undo in earlier subscriber: ok = false")
			return
		}
		pending = undo
	})
	defer unsubscribe()
	detach := h.Attach(m)
	defer detach()

	// Edit 1 is recorded normally: the History observes it after the earlier
	// subscriber ignores it.
	e1 := m.Text()
	if _, err := m.Apply(&Transaction{
		Changes:     NewChangeSet(e1, ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
		BaseVersion: e1.Version(),
		UserEvent:   "input.type",
		Time:        base,
	}); err != nil {
		t.Fatalf("Apply edit 1: %v", err)
	}
	if got := h.UndoDepth(); got != 1 {
		t.Fatalf("UndoDepth after edit 1 = %d, want 1", got)
	}

	// A selection-only transaction notifies the earlier subscriber first: the
	// History has not recorded it yet, so Undo is computed on the state after
	// edit 1. Its Apply is queued and observed after the selection event.
	cur := m.Text()
	start, end := histCursors(1), histCursors(2)
	if _, err := m.Apply(&Transaction{
		Selection:      &end,
		StartSelection: &start,
		BaseVersion:    cur.Version(),
		UserEvent:      "select.pointer",
		Time:           base.Add(time.Second),
	}); err != nil {
		t.Fatalf("Apply selection transaction: %v", err)
	}
	if pending == nil {
		t.Fatal("earlier subscriber did not issue Undo")
	}
	// The queued undo (inverse of edit 1) removes "X" from "Xab" → "ab".
	if _, err := m.Apply(pending); err != nil {
		t.Fatalf("Apply earlier-subscriber undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "ab" {
		t.Fatalf("document = %q, want %q", got, "ab")
	}
	// Its origin was stale (the selection event changed the history state), so
	// it was recorded as an ordinary edit: edit 1 and the undo-as-edit are in
	// the stack and redo was cleared.
	if got := h.UndoDepth(); got != 2 {
		t.Fatalf("UndoDepth = %d, want 2 (nothing lost)", got)
	}
	if got := h.RedoDepth(); got != 0 {
		t.Fatalf("RedoDepth = %d, want 0", got)
	}
	// The top event is the undo-as-edit: undoing it re-inserts "X" → "Xab".
	top, ok := h.Undo(m.Text(), histCursors(0))
	if !ok {
		t.Fatal("Undo of the undo-as-edit: ok = false")
	}
	if _, err := m.Apply(top); err != nil {
		t.Fatalf("Apply top undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "Xab" {
		t.Fatalf("document after undo = %q, want %q", got, "Xab")
	}
	// The next undo pops edit 1 ("Xab" → "ab"): edit 1 was not lost.
	second, ok := h.Undo(m.Text(), histCursors(1))
	if !ok {
		t.Fatal("Undo of edit 1: ok = false")
	}
	if _, err := m.Apply(second); err != nil {
		t.Fatalf("Apply edit 1 undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "ab" {
		t.Fatalf("document after second undo = %q, want %q", got, "ab")
	}
}

// TestHistoryConcurrentAttach pins the concurrent Attach contract: calls are
// serialized by the History mutex, exactly one attaches and the other panics.
func TestHistoryConcurrentAttach(t *testing.T) {
	for range 20 {
		h := NewHistory(HistoryConfig{})
		m := NewModel(NewText([]byte("abc")))
		var wg sync.WaitGroup
		results := make(chan bool, 2)
		start := make(chan struct{})
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				attached := false
				defer func() {
					if recover() != nil {
						results <- false
						return
					}
					results <- attached
				}()
				detach := h.Attach(m)
				attached = true
				_ = detach // the History stays attached to m for the rest of the iteration
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		okCount := 0
		for ok := range results {
			if ok {
				okCount++
			}
		}
		if okCount != 1 {
			t.Fatalf("successful Attach calls = %d, want 1", okCount)
		}
	}
}

// TestHistoryStaleDeliveryAcrossDetach pins the attachment-id guard: a
// notification already in flight when a subscriber that runs before History
// detaches or re-attaches must not reach a later attachment.
func TestHistoryStaleDeliveryAcrossDetach(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("detach during notification ignores the in-flight transaction", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		m := NewModel(NewText([]byte("abc")))
		var detach func()
		detached := false
		m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
			if !detached && tx.UserEvent == "input.paste" {
				detached = true
				detach()
			}
		})
		detach = h.Attach(m)
		if _, err := m.Apply(&Transaction{
			Changes:     NewChangeSet(m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
			BaseVersion: m.Text().Version(),
			UserEvent:   "input.paste",
			Time:        t0,
		}); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if got := h.UndoDepth(); got != 0 {
			t.Fatalf("UndoDepth = %d, want 0 (stale delivery after detach)", got)
		}
	})

	t.Run("re-attach during notification starts fresh and ignores the old delivery", func(t *testing.T) {
		h := NewHistory(HistoryConfig{})
		m := NewModel(NewText([]byte("abc")))
		var detach func()
		reattached := false
		m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
			if !reattached && tx.UserEvent == "input.paste" {
				reattached = true
				detach()
				detach = h.Attach(m)
			}
		})
		detach = h.Attach(m)
		t.Cleanup(func() { detach() })
		if _, err := m.Apply(&Transaction{
			Changes:     NewChangeSet(m.Text(), ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
			BaseVersion: m.Text().Version(),
			UserEvent:   "input.paste",
			Time:        t0,
		}); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if got := h.UndoDepth(); got != 0 {
			t.Fatalf("UndoDepth after re-attach during notification = %d, want 0", got)
		}
		// The fresh attachment observes the next transaction.
		applyHistEdit(t, m, m.Text().Len(), m.Text().Len(), "!", t0.Add(time.Second))
		if got := h.UndoDepth(); got != 1 {
			t.Fatalf("UndoDepth after the next edit = %d, want 1", got)
		}
	})
}

// TestHistorySelectionOnlyNilStart pins the rule that a selection-only
// transaction without StartSelection is not recorded (the Phase 1 Transaction
// has no implicit state selection) and leaves the redo branch intact.
func TestHistorySelectionOnlyNilStart(t *testing.T) {
	hh := newHistHarness(t, "abc", HistoryConfig{})
	hh.insert(0, 0, "X", "input.type")
	hh.wantDoc("Xabc")
	hh.wantDepths(1, 0)
	hh.undo(histCursors(0))
	hh.wantDoc("abc")
	hh.wantDepths(0, 1)

	end := histCursors(2)
	hh.apply(&Transaction{
		Selection: &end,
		UserEvent: "select.pointer",
		Time:      hh.at(),
	})
	hh.wantDoc("abc")
	hh.wantDepths(0, 1) // not recorded, redo branch not cleared
	// A wrongly recorded leading change-less event would be invisible to
	// branchDepth and would survive undo/redo, so pin its absence directly:
	// UndoSelection has nothing to pop and the done branch is empty.
	if tx, ok := hh.h.UndoSelection(hh.m.Text(), histCursors(0)); ok || tx != nil {
		t.Fatalf("UndoSelection after nil-StartSelection transaction = (%v, %v), want (nil, false)", tx, ok)
	}
	if got := len(hh.h.state.done); got != 0 {
		t.Fatalf("done branch length = %d, want 0 (nil-StartSelection transaction must not be recorded)", got)
	}
	hh.redo(histCursors(0))
	hh.wantDoc("Xabc")
	hh.wantDepths(1, 0)
}

// TestHistoryCommandsWhileDetached pins the detached-history contract for an
// Undo: it builds a transaction from the last observed state; nothing observes
// it while detached, so applying it is an ordinary edit and the history state
// does not move (the redo branch stays empty, so Redo is unavailable here).
func TestHistoryCommandsWhileDetached(t *testing.T) {
	h := NewHistory(HistoryConfig{})
	m := NewModel(NewText([]byte("abc")))
	detach := h.Attach(m)
	applyHistEdit(t, m, 0, 0, "X", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if got := h.UndoDepth(); got != 1 {
		t.Fatalf("UndoDepth = %d, want 1", got)
	}
	detach()

	undo, ok := h.Undo(m.Text(), histCursors(0))
	if !ok {
		t.Fatal("Undo while detached: ok = false")
	}
	if undo == nil || undo.Changes == nil {
		t.Fatal("Undo while detached returned no changes")
	}
	if _, err := m.Apply(undo); err != nil {
		t.Fatalf("Apply detached undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "abc" {
		t.Fatalf("document after detached undo = %q, want %q", got, "abc")
	}
	// Nothing observed the applied undo, so the history did not move:
	// UndoDepth is still 1 and the redo branch is still empty, so Redo is
	// unavailable in this scenario.
	if got := h.UndoDepth(); got != 1 {
		t.Fatalf("UndoDepth after detached undo = %d, want 1 (unchanged)", got)
	}
	if got := h.RedoDepth(); got != 0 {
		t.Fatalf("RedoDepth after detached undo = %d, want 0", got)
	}
	if redo, ok := h.Redo(m.Text(), histCursors(0)); ok || redo != nil {
		t.Fatalf("Redo while detached = (%v, %v), want (nil, false) (no observed undo)", redo, ok)
	}
	// Re-attaching starts a fresh history.
	detach2 := h.Attach(m)
	t.Cleanup(detach2)
	if got := h.UndoDepth(); got != 0 {
		t.Fatalf("UndoDepth after re-attach = %d, want 0", got)
	}
}

// TestHistoryDetachedRedo pins the detached-history contract for a non-empty
// Redo: an Undo applied while attached creates a redo event; after detach,
// Redo builds a transaction from that last observed branch, applying it is an
// ordinary edit and the history state does not move.
func TestHistoryDetachedRedo(t *testing.T) {
	h := NewHistory(HistoryConfig{})
	m := NewModel(NewText([]byte("abc")))
	detach := h.Attach(m)
	applyHistEdit(t, m, 0, 0, "X", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	undo, ok := h.Undo(m.Text(), histCursors(0))
	if !ok {
		t.Fatal("Undo while attached: ok = false")
	}
	if _, err := m.Apply(undo); err != nil {
		t.Fatalf("Apply undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "abc" {
		t.Fatalf("document after undo = %q, want %q", got, "abc")
	}
	if got := h.UndoDepth(); got != 0 {
		t.Fatalf("UndoDepth after undo = %d, want 0", got)
	}
	if got := h.RedoDepth(); got != 1 {
		t.Fatalf("RedoDepth after undo = %d, want 1", got)
	}
	detach()

	redo, ok := h.Redo(m.Text(), histCursors(0))
	if !ok {
		t.Fatal("Redo while detached: ok = false")
	}
	if redo == nil || redo.Changes == nil {
		t.Fatal("Redo while detached returned no changes")
	}
	if _, err := m.Apply(redo); err != nil {
		t.Fatalf("Apply detached redo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "Xabc" {
		t.Fatalf("document after detached redo = %q, want %q", got, "Xabc")
	}
	// Nothing observed the applied redo, so the history did not move.
	if got := h.UndoDepth(); got != 0 {
		t.Fatalf("UndoDepth after detached redo = %d, want 0 (unchanged)", got)
	}
	if got := h.RedoDepth(); got != 1 {
		t.Fatalf("RedoDepth after detached redo = %d, want 1 (unchanged)", got)
	}
	detach2 := h.Attach(m)
	t.Cleanup(detach2)
	if got := h.UndoDepth(); got != 0 {
		t.Fatalf("UndoDepth after re-attach = %d, want 0", got)
	}
}
