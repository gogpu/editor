package document

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// raceHistoryEdit builds one deterministic edit on rune boundaries of doc.
func raceHistoryEdit(i int, doc string) propEdit {
	bounds := runeBoundaries(doc)
	a := bounds[(i*7+1)%len(bounds)]
	b := bounds[(i*11+3)%len(bounds)]
	if a > b {
		a, b = b, a
	}
	switch i % 4 {
	case 0:
		return propEdit{from: a, to: a, insert: []byte("é😀x")}
	case 1:
		if a == b {
			return propEdit{from: a, to: a, insert: []byte("ab")}
		}
		return propEdit{from: a, to: b}
	case 2:
		return propEdit{from: a, to: b, insert: []byte("€\n")}
	default:
		return propEdit{from: a, to: a, insert: []byte("xy\nz")}
	}
}

// raceHistReader exercises the pure History queries and transaction builders
// concurrently with the writer: UndoDepth, RedoDepth, Undo, Redo,
// UndoSelection and RedoSelection. Any transaction returned must be
// well-formed and carry the version of the snapshot it was built against; the
// snapshot itself must stay self-consistent and valid UTF-8.
type raceHistReader struct {
	h        *History
	m        *Model
	stop     *atomic.Bool
	id       int
	maxDepth int
	report   func(error)
	sel      Selection
	held     *Text
}

func (r *raceHistReader) run() {
	for !r.stop.Load() {
		if !r.iteration() {
			return
		}
	}
}

func (r *raceHistReader) iteration() bool {
	cur := r.m.Text()
	if r.id%2 == 0 || r.held == nil {
		r.held = cur
	}
	if err := raceCheckReaderSnapshots(r.id, cur, r.held); err != nil {
		r.report(err)
		return false
	}
	if err := raceCheckReaderQueries(r.h, cur, r.sel, r.maxDepth); err != nil {
		r.report(fmt.Errorf("reader %d: %w", r.id, err))
		return false
	}
	return true
}

func raceCheckReaderSnapshots(id int, cur, held *Text) error {
	if err := raceCheckSnapshot(cur); err != nil {
		return fmt.Errorf("reader %d snapshot: %w", id, err)
	}
	if err := raceCheckSnapshot(held); err != nil {
		return fmt.Errorf("reader %d held snapshot: %w", id, err)
	}
	return nil
}

func raceCheckReaderQueries(h *History, cur *Text, sel Selection, maxDepth int) error {
	ud, rd := h.UndoDepth(), h.RedoDepth()
	if ud < 0 || rd < 0 || ud > maxDepth || rd > maxDepth {
		return fmt.Errorf("depths out of range: undo=%d redo=%d (max %d)", ud, rd, maxDepth)
	}
	undoTx, undoOK := h.Undo(cur, sel)
	if err := raceCheckHistoryTx(undoTx, cur, "undo", undoOK); err != nil {
		return err
	}
	redoTx, redoOK := h.Redo(cur, sel)
	if err := raceCheckHistoryTx(redoTx, cur, "redo", redoOK); err != nil {
		return err
	}
	// The writer may legally move depths between calls, so the selection
	// commands only have their returned transactions checked.
	selUndoTx, selUndoOK := h.UndoSelection(cur, sel)
	if err := raceCheckSelectionTx(selUndoTx, cur, "UndoSelection", selUndoOK); err != nil {
		return err
	}
	selRedoTx, selRedoOK := h.RedoSelection(cur, sel)
	return raceCheckSelectionTx(selRedoTx, cur, "RedoSelection", selRedoOK)
}

// raceCheckHistoryTx validates a transaction returned by Undo or Redo without
// applying it. The concurrent writer may move the history between the reader's
// snapshot load and the call, so the ok flag itself is not predicted; a
// returned transaction must carry BaseVersion of cur and the command's user
// event, and a failed command must return nil.
func raceCheckHistoryTx(tx *Transaction, cur *Text, event string, ok bool) error {
	if ok != (tx != nil) {
		return fmt.Errorf("%s ok = %v with tx = %v", event, ok, tx)
	}
	if !ok {
		return nil
	}
	if tx.BaseVersion != cur.Version() {
		return fmt.Errorf("%s BaseVersion = %d, want %d", event, tx.BaseVersion, cur.Version())
	}
	if tx.UserEvent != event {
		return fmt.Errorf("%s UserEvent = %q, want %q", event, tx.UserEvent, event)
	}
	return nil
}

// raceCheckSelectionTx validates a transaction returned by UndoSelection or
// RedoSelection without applying it.
func raceCheckSelectionTx(tx *Transaction, cur *Text, name string, ok bool) error {
	if ok != (tx != nil) {
		return fmt.Errorf("%s ok = %v with tx = %v", name, ok, tx)
	}
	if !ok {
		return nil
	}
	if tx.BaseVersion != cur.Version() {
		return fmt.Errorf("%s BaseVersion = %d, want %d", name, tx.BaseVersion, cur.Version())
	}
	return nil
}

// raceHistoryWriterTx builds the transaction for step i: an edit, an undo or
// a redo.
func raceHistoryWriterTx(i int, tm time.Time, oracle string, h *History, m *Model, sel Selection) (*Transaction, error) {
	switch i % 5 {
	case 0, 1, 2:
		edit := raceHistoryEdit(i, oracle)
		cur := m.Text()
		return &Transaction{
			Changes:   NewChangeSet(cur, ChangeSpec{From: edit.from, To: edit.to, Insert: edit.insert}),
			UserEvent: "input.type",
			Time:      tm,
		}, nil
	case 3:
		tx, ok := h.Undo(m.Text(), sel)
		if !ok {
			return nil, fmt.Errorf("step %d: Undo = false with UndoDepth %d", i, h.UndoDepth())
		}
		tx.Time = tm
		return tx, nil
	default:
		tx, ok := h.Redo(m.Text(), sel)
		if !ok {
			return nil, fmt.Errorf("step %d: Redo = false with RedoDepth %d", i, h.RedoDepth())
		}
		tx.Time = tm
		return tx, nil
	}
}

// raceHistoryWriter applies one writer transaction and checks the resulting
// document against the independent byte oracle.
func raceHistoryWriterApply(m *Model, tx *Transaction, oracle string, i int) (string, error) {
	tx.BaseVersion = m.Text().Version()
	want := hpApplyTxOracle(oracle, tx)
	next, err := m.Apply(tx)
	if err != nil {
		return "", fmt.Errorf("step %d Apply: %w", i, err)
	}
	if got := string(next.Bytes()); got != want {
		return "", fmt.Errorf("step %d: document = %q, oracle %q", i, got, want)
	}
	if !utf8.Valid(next.Bytes()) {
		return "", fmt.Errorf("step %d: document is not valid UTF-8", i)
	}
	return want, nil
}

// raceHistoryWriter drives the single writer: deterministic edits, undo and
// redo interleaved, checking every applied document against the independent
// byte oracle. It returns the final oracle document.
func raceHistoryWriter(t *testing.T, h *History, m *Model, iterations int) (string, error) {
	t.Helper()
	oracle := string(m.Text().Bytes())
	tm := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sel := SingleSelection(0, 0)
	for i := 0; i < iterations; i++ {
		tm = tm.Add(time.Millisecond)
		tx, err := raceHistoryWriterTx(i, tm, oracle, h, m, sel)
		if err != nil {
			return "", err
		}
		oracle, err = raceHistoryWriterApply(m, tx, oracle, i)
		if err != nil {
			return "", err
		}
	}
	return oracle, nil
}

// raceHistoryDrain applies undo (or redo) until the branch is empty, with a
// fixed deterministic transaction time.
func raceHistoryDrain(t *testing.T, h *History, m *Model, undo bool, sel Selection, what string) {
	t.Helper()
	tm := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := 0; ; i++ {
		var tx *Transaction
		var ok bool
		if undo {
			tx, ok = h.Undo(m.Text(), sel)
		} else {
			tx, ok = h.Redo(m.Text(), sel)
		}
		if !ok {
			return
		}
		if i > 100000 {
			t.Fatalf("%s did not terminate", what)
		}
		tx.Time = tm
		if _, err := m.Apply(tx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// TestRaceHistoryReadersWriter runs four reader goroutines calling Undo,
// Redo, UndoSelection, RedoSelection, UndoDepth and RedoDepth while the single
// writer interleaves deterministic edits with undo and redo. Each reader also
// validates the snapshot it loads, so Model.Text() is checked to stay
// self-consistent and valid UTF-8 throughout; the final document must equal
// the independent oracle and survive an undo-all/redo-all round trip.
func TestRaceHistoryReadersWriter(t *testing.T) {
	baseDoc := "héllo €😀\nsecond line\n"
	h := NewHistory(HistoryConfig{})
	m := NewModel(NewText([]byte(baseDoc)))
	detach := h.Attach(m)
	defer detach()

	iterations := 500
	if raceEnabled {
		iterations = 120
	}
	// Every iteration can record at most one event (edits are non-joinable
	// "input.type" at random positions; undo/redo add none), so this bound
	// holds with headroom for selection events created by UndoSelection.
	maxDepth := iterations + 8

	var stop atomic.Bool
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	for r := 0; r < 4; r++ {
		rd := &raceHistReader{
			h: h, m: m, stop: &stop, id: r, maxDepth: maxDepth,
			report: report, sel: SingleSelection(0, 0),
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rd.run()
		}()
	}

	oracle, err := raceHistoryWriter(t, h, m, iterations)
	stop.Store(true)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := string(m.Text().Bytes()); got != oracle {
		t.Fatalf("final document = %q, want %q", got, oracle)
	}
	checkInvariants(t, m.Text())

	// Redo to the tip, then undo-all and redo-all: the tip document must
	// round-trip, and the history must still be usable after the concurrent
	// readers are gone.
	sel := SingleSelection(0, 0)
	raceHistoryDrain(t, h, m, false, sel, "redo to tip")
	tip := string(m.Text().Bytes())
	if tip != oracle {
		t.Fatalf("tip document = %q, want %q", tip, oracle)
	}
	raceHistoryDrain(t, h, m, true, sel, "undo-all")
	if got := h.UndoDepth(); got != 0 {
		t.Fatalf("after undo-all: UndoDepth = %d, want 0", got)
	}
	raceHistoryDrain(t, h, m, false, sel, "redo-all")
	if got := string(m.Text().Bytes()); got != tip {
		t.Fatalf("after undo-all+redo-all: document = %q, want tip %q", got, tip)
	}
	checkInvariants(t, m.Text())
}
