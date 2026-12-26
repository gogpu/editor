package document

import (
	"bytes"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// mtApplyOK applies tx and fails the test on error.
func mtApplyOK(t *testing.T, m *Model, tx *Transaction) *Text {
	t.Helper()
	next, err := m.Apply(tx)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return next
}

// mtApplyExpectPanic applies tx and expects a panic value equal to want.
func mtApplyExpectPanic(t *testing.T, m *Model, tx *Transaction, want any) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("Apply did not panic")
		}
		if r != want {
			t.Fatalf("panic = %v, want %v", r, want)
		}
	}()
	if _, err := m.Apply(tx); err != nil {
		t.Fatalf("Apply returned error instead of panicking: %v", err)
	}
}

// mtSameTime compares two times by instant and zone offset.
func mtSameTime(a, b time.Time) bool {
	if !a.Equal(b) {
		return false
	}
	_, ao := a.Zone()
	_, bo := b.Zone()
	return ao == bo
}

// mtSelectionsEqual compares two optional selections.
func mtSelectionsEqual(a, b *Selection) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return a.MainIndex() == b.MainIndex() && slices.Equal(a.Ranges(), b.Ranges())
}

// mtAssertChangesEqual compares two optional change sets.
func mtAssertChangesEqual(t *testing.T, got, want *ChangeSet) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("Changes presence = %v, want %v", got != nil, want != nil)
	}
	if got == nil {
		return
	}
	if !slices.Equal(got.desc.sections, want.desc.sections) {
		t.Fatalf("Changes sections = %v, want %v", got.desc.sections, want.desc.sections)
	}
	if len(got.inserted) != len(want.inserted) {
		t.Fatalf("Changes inserted len = %d, want %d", len(got.inserted), len(want.inserted))
	}
	for i := range got.inserted {
		if !bytes.Equal(got.inserted[i], want.inserted[i]) {
			t.Fatalf("Changes inserted[%d] = %q, want %q", i, got.inserted[i], want.inserted[i])
		}
	}
}

// mtAssertTransactionEqual compares every exported field of two transactions.
func mtAssertTransactionEqual(t *testing.T, got, want Transaction) {
	t.Helper()
	mtAssertChangesEqual(t, got.Changes, want.Changes)
	if !mtSelectionsEqual(got.Selection, want.Selection) {
		t.Fatalf("Selection = %+v, want %+v", got.Selection, want.Selection)
	}
	if !mtSelectionsEqual(got.StartSelection, want.StartSelection) {
		t.Fatalf("StartSelection = %+v, want %+v", got.StartSelection, want.StartSelection)
	}
	if got.BaseVersion != want.BaseVersion {
		t.Fatalf("BaseVersion = %d, want %d", got.BaseVersion, want.BaseVersion)
	}
	if !mtSameTime(got.Time, want.Time) {
		t.Fatalf("Time = %v, want %v", got.Time, want.Time)
	}
	if got.UserEvent != want.UserEvent {
		t.Fatalf("UserEvent = %q, want %q", got.UserEvent, want.UserEvent)
	}
	if got.SkipHistory != want.SkipHistory {
		t.Fatalf("SkipHistory = %v, want %v", got.SkipHistory, want.SkipHistory)
	}
	if got.Isolate != want.Isolate {
		t.Fatalf("Isolate = %d, want %d", got.Isolate, want.Isolate)
	}
	if got.Remote != want.Remote {
		t.Fatalf("Remote = %v, want %v", got.Remote, want.Remote)
	}
	if got.SiteID != want.SiteID {
		t.Fatalf("SiteID = %d, want %d", got.SiteID, want.SiteID)
	}
	if got.SeqNo != want.SeqNo {
		t.Fatalf("SeqNo = %d, want %d", got.SeqNo, want.SeqNo)
	}
}

// mtFullTransaction builds a transaction exercising every serialized field.
func mtFullTransaction(t *testing.T) Transaction {
	t.Helper()
	doc := NewText([]byte("hello world"))
	cs := NewChangeSet(doc, ChangeSpec{From: 5, To: 5, Insert: []byte(", big")})
	next := cs.Apply(doc)
	sel := SingleSelection(next.Len(), next.Len())
	start := SingleSelection(5, 5)
	return Transaction{
		Changes:        cs,
		Selection:      &sel,
		StartSelection: &start,
		BaseVersion:    doc.Version(),
		Time:           time.Date(2026, 12, 16, 10, 11, 12, 123456789, time.FixedZone("UTC+3", 3*3600)),
		UserEvent:      "input.type",
		SkipHistory:    true,
		Isolate:        IsolateAfter,
		Remote:         true,
		SiteID:         7,
		SeqNo:          99,
	}
}

func TestNewModel(t *testing.T) {
	assertPanics(t, "NewModel(nil)", func() { NewModel(nil) })
	text := NewText([]byte("abc"))
	m := NewModel(text)
	if m.Text() != text {
		t.Fatalf("Text() = %p, want %p", m.Text(), text)
	}
}

func TestModelApplyBasic(t *testing.T) {
	text := NewText([]byte("hello"))
	m := NewModel(text)
	var notices int
	var gotPrev, gotNext *Text
	var gotTx Transaction
	unsubscribe := m.Subscribe(func(prev, next *Text, tx Transaction) {
		notices++
		gotPrev, gotNext, gotTx = prev, next, tx
	})
	defer unsubscribe()

	cs := NewChangeSet(text, ChangeSpec{From: 5, To: 5, Insert: []byte(" world")})
	sel := SingleSelection(11, 11)
	tx := &Transaction{
		Changes:     cs,
		Selection:   &sel,
		BaseVersion: text.Version(),
		UserEvent:   "input.type",
	}
	next, err := m.Apply(tx)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	equalBytes(t, next.Bytes(), "hello world")
	equalBytes(t, text.Bytes(), "hello")
	if m.Text() != next {
		t.Fatalf("Text() != returned next")
	}
	if next.Version() == text.Version() {
		t.Fatalf("version did not advance: %d", next.Version())
	}
	if notices != 1 {
		t.Fatalf("notices = %d, want 1", notices)
	}
	if gotPrev != text || gotNext != next {
		t.Fatalf("notice prev/next = %p/%p, want %p/%p", gotPrev, gotNext, text, next)
	}
	if gotTx.BaseVersion != text.Version() || gotTx.UserEvent != "input.type" || gotTx.Changes != cs {
		t.Fatalf("notified transaction = %+v", gotTx)
	}
	if gotTx.Time.IsZero() {
		t.Fatalf("notified Time is zero")
	}
	if gotTx.Time.Before(time.Now().Add(-time.Minute)) || gotTx.Time.After(time.Now().Add(time.Minute)) {
		t.Fatalf("notified Time = %v is not near now", gotTx.Time)
	}
	// Caller's transaction is never mutated.
	if !tx.Time.IsZero() {
		t.Fatalf("caller tx.Time mutated to %v", tx.Time)
	}
	if tx.UserEvent != "input.type" || tx.Changes != cs || tx.Selection != &sel {
		t.Fatalf("caller tx mutated: %+v", tx)
	}
}

func TestModelApplySelectionOnly(t *testing.T) {
	text := NewText([]byte("abc"))
	m := NewModel(text)
	var count int
	var gotPrev, gotNext *Text
	m.Subscribe(func(prev, next *Text, _ Transaction) {
		count++
		gotPrev, gotNext = prev, next
	})

	sel := SingleSelection(1, 1)
	next := mtApplyOK(t, m, &Transaction{Selection: &sel, BaseVersion: text.Version()})
	if next != text || m.Text() != text {
		t.Fatalf("selection-only Apply published a new snapshot")
	}
	if next.Version() != text.Version() {
		t.Fatalf("selection-only Apply changed version")
	}
	if count != 1 || gotPrev != text || gotNext != text {
		t.Fatalf("notice count=%d prev=%p next=%p, want same pointer", count, gotPrev, gotNext)
	}

	emptyChanges := NewChangeSet(text)
	if !emptyChanges.Empty() {
		t.Fatalf("test setup: expected empty change set")
	}
	next2 := mtApplyOK(t, m, &Transaction{Changes: emptyChanges, Selection: &sel, BaseVersion: text.Version()})
	if next2 != text || m.Text() != text || count != 2 {
		t.Fatalf("empty-change Apply next=%p text=%p count=%d", next2, m.Text(), count)
	}
}

func TestModelApplyErrors(t *testing.T) {
	dbgDoc := func(content string) *Text { return NewText([]byte(content)) }

	// Nil transaction.
	m := NewModel(dbgDoc("abc"))
	notified := 0
	m.Subscribe(func(*Text, *Text, Transaction) { notified++ })
	if next, err := m.Apply(nil); err == nil || next != nil {
		t.Fatalf("Apply(nil) = %v, %v; want error", next, err)
	}

	// Stale base version.
	cur := m.Text()
	if _, err := m.Apply(&Transaction{BaseVersion: cur.Version() + 1}); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("stale Apply error = %v, want ErrStaleVersion", err)
	}

	// Length mismatch.
	other := NewText([]byte("xy"))
	mismatched := NewChangeSet(other, ChangeSpec{From: 0, To: 1, Insert: []byte("z")})
	if _, err := m.Apply(&Transaction{Changes: mismatched, BaseVersion: cur.Version()}); !errors.Is(err, ErrLengthMismatch) {
		t.Fatalf("length mismatch error = %v, want ErrLengthMismatch", err)
	}

	// Selection outside the document.
	badSel := SingleSelection(cur.Len()+1, cur.Len()+1)
	if _, err := m.Apply(&Transaction{Selection: &badSel, BaseVersion: cur.Version()}); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("out of range selection error = %v, want ErrInvalidPosition", err)
	}

	// Selection inside a UTF-8 rune (second byte of "é").
	accented := dbgDoc("é")
	am := NewModel(accented)
	if accented.Len() != 2 {
		t.Fatalf("test setup: é length = %d, want 2", accented.Len())
	}
	midRune := SingleSelection(1, 1)
	if _, err := am.Apply(&Transaction{Selection: &midRune, BaseVersion: accented.Version()}); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("mid-rune selection error = %v, want ErrInvalidPosition", err)
	}

	// Selection is validated against the new document, StartSelection against
	// the current one.
	growDoc := dbgDoc("ab")
	gm := NewModel(growDoc)
	if growDoc.Version() != 1 {
		t.Fatalf("test setup: version = %d, want 1", growDoc.Version())
	}
	grow := NewChangeSet(growDoc, ChangeSpec{From: 0, To: 0, Insert: []byte("xyz")})
	newSel := SingleSelection(4, 4)
	badStart := SingleSelection(4, 4)
	if _, err := gm.Apply(&Transaction{Changes: grow, Selection: &newSel, StartSelection: &badStart, BaseVersion: growDoc.Version()}); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("bad StartSelection error = %v, want ErrInvalidPosition", err)
	}
	if _, err := gm.Apply(&Transaction{Changes: grow, Selection: &newSel, StartSelection: &badStart, BaseVersion: growDoc.Version()}); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("repeat bad StartSelection error = %v, want ErrInvalidPosition", err)
	}
	okStart := SingleSelection(1, 1)
	next := mtApplyOK(t, gm, &Transaction{Changes: grow, Selection: &newSel, StartSelection: &okStart, BaseVersion: growDoc.Version()})
	equalBytes(t, next.Bytes(), "xyzab")
	if m.Text() != cur {
		t.Fatalf("failed applies changed the model text")
	}
	if notified != 0 {
		t.Fatalf("failed applies notified subscribers %d times", notified)
	}

	// Changes.Validate errors propagate (missing inserted bytes).
	emptyDoc := dbgDoc("")
	em := NewModel(emptyDoc)
	badChanges := &ChangeSet{desc: ChangeDesc{sections: []int32{0, 3}}}
	if _, err := em.Apply(&Transaction{Changes: badChanges, BaseVersion: emptyDoc.Version()}); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("invalid inserted text error = %v, want ErrInvalidText", err)
	}
	if em.Text() != emptyDoc {
		t.Fatalf("invalid changes changed the model text")
	}
}

func TestModelSubscribeOrderAndSnapshot(t *testing.T) {
	text := NewText([]byte("abc"))
	m := NewModel(text)
	var log []string
	unsubB := func() {}
	unsubA := m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "A:"+tx.UserEvent)
		if tx.UserEvent == "first" {
			unsubB()
		}
	})
	unsubB = m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "B:"+tx.UserEvent)
	})

	mtApplyOK(t, m, &Transaction{BaseVersion: text.Version(), UserEvent: "first"})
	// Snapshot at delivery start: B still receives the first notification.
	if got := strings.Join(log, ","); got != "A:first,B:first" {
		t.Fatalf("first notification log = %s", got)
	}
	mtApplyOK(t, m, &Transaction{BaseVersion: text.Version(), UserEvent: "second"})
	if got := strings.Join(log, ","); got != "A:first,B:first,A:second" {
		t.Fatalf("second notification log = %s", got)
	}
	// Unsubscribe is idempotent.
	unsubB()
	unsubB()
	unsubA()
	unsubA()
	mtApplyOK(t, m, &Transaction{BaseVersion: text.Version(), UserEvent: "third"})
	if got := strings.Join(log, ","); got != "A:first,B:first,A:second" {
		t.Fatalf("after unsubscribe log = %s", got)
	}

	// Subscribing during a notification takes effect from the next one.
	log = nil
	added := false
	m2 := NewModel(text)
	m2.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "A:"+tx.UserEvent)
		if !added {
			added = true
			m2.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
				log = append(log, "C:"+tx.UserEvent)
			})
		}
	})
	m2.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "B:"+tx.UserEvent)
	})
	mtApplyOK(t, m2, &Transaction{BaseVersion: text.Version(), UserEvent: "one"})
	mtApplyOK(t, m2, &Transaction{BaseVersion: text.Version(), UserEvent: "two"})
	if got := strings.Join(log, ","); got != "A:one,B:one,A:two,B:two,C:two" {
		t.Fatalf("subscribe-during-notify log = %s", got)
	}

	assertPanics(t, "Subscribe(nil)", func() { m.Subscribe(nil) })
}

func TestModelSubscribeValueSemantics(t *testing.T) {
	text := NewText([]byte("ab"))
	m := NewModel(text)
	var second Transaction
	var secondNamed bool
	m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		tx.UserEvent = "mutated"
		tx.Changes = nil
		tx.Selection = nil
		tx.BaseVersion = 12345
	})
	m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		second = tx
		secondNamed = true
	})
	cs := NewChangeSet(text, ChangeSpec{From: 2, To: 2, Insert: []byte("c")})
	sel := SingleSelection(3, 3)
	tx := &Transaction{Changes: cs, Selection: &sel, BaseVersion: text.Version(), UserEvent: "type"}
	next := mtApplyOK(t, m, tx)
	if !secondNamed {
		t.Fatalf("second subscriber not called")
	}
	if second.UserEvent != "type" || second.BaseVersion != text.Version() || second.Changes != cs || second.Selection == nil {
		t.Fatalf("second subscriber saw mutated tx: %+v", second)
	}
	equalBytes(t, next.Bytes(), "abc")
}

func TestModelReentrantApply(t *testing.T) {
	text := NewText([]byte("ab"))
	m := NewModel(text)
	var log []string
	var outerNext, innerNext *Text
	var innerErr error
	var nested bool
	m.Subscribe(func(_ *Text, next *Text, tx Transaction) {
		log = append(log, "A:"+tx.UserEvent+":start")
		if tx.UserEvent == "outer" && !nested {
			nested = true
			cs2 := NewChangeSet(next, ChangeSpec{From: 0, To: 0, Insert: []byte("X")})
			sel2 := SingleSelection(4, 4)
			innerNext, innerErr = m.Apply(&Transaction{
				Changes:     cs2,
				Selection:   &sel2,
				BaseVersion: next.Version(),
				UserEvent:   "inner",
			})
			for _, entry := range log {
				if strings.HasPrefix(entry, "A:inner") || strings.HasPrefix(entry, "B:inner") {
					t.Errorf("nested notification delivered before nested Apply returned: %v", log)
				}
			}
			log = append(log, "A:outer:after-inner")
		}
		log = append(log, "A:"+tx.UserEvent+":end")
	})
	m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "B:"+tx.UserEvent)
	})

	cs1 := NewChangeSet(text, ChangeSpec{From: 2, To: 2, Insert: []byte("Y")})
	sel1 := SingleSelection(3, 3)
	outerNext = mtApplyOK(t, m, &Transaction{
		Changes:     cs1,
		Selection:   &sel1,
		BaseVersion: text.Version(),
		UserEvent:   "outer",
	})
	if innerErr != nil {
		t.Fatalf("nested Apply error: %v", innerErr)
	}
	equalBytes(t, outerNext.Bytes(), "abY")
	equalBytes(t, innerNext.Bytes(), "XabY")
	// The nested Apply published immediately; the outer returned its own next.
	if m.Text() != innerNext {
		t.Fatalf("model text after outer Apply = %q, want inner next", m.Text().Bytes())
	}
	want := "A:outer:start,A:outer:after-inner,A:outer:end,B:outer,A:inner:start,A:inner:end,B:inner"
	if got := strings.Join(log, ","); got != want {
		t.Fatalf("reentrant log = %s, want %s", got, want)
	}
}

func TestModelSubscriberPanic(t *testing.T) {
	// Panic with a queued nested notification: the queue survives and is
	// delivered by the next Apply before its own notification.
	text := NewText([]byte("a"))
	m := NewModel(text)
	var log []string
	m.Subscribe(func(_ *Text, next *Text, tx Transaction) {
		log = append(log, "A:"+tx.UserEvent)
		if tx.UserEvent == "outer" {
			cs := NewChangeSet(next, ChangeSpec{From: 0, To: 0, Insert: []byte("b")})
			if _, err := m.Apply(&Transaction{Changes: cs, BaseVersion: next.Version(), UserEvent: "inner"}); err != nil {
				t.Errorf("nested Apply: %v", err)
			}
			panic("boom")
		}
	})
	m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "B:"+tx.UserEvent)
	})
	outerCS := NewChangeSet(text, ChangeSpec{From: 0, To: 0, Insert: []byte("o")})
	mtApplyExpectPanic(t, m, &Transaction{
		Changes:     outerCS,
		BaseVersion: text.Version(),
		UserEvent:   "outer",
	}, "boom")
	if got := strings.Join(log, ","); got != "A:outer,B:outer" {
		t.Fatalf("log after panic = %s, want A:outer,B:outer", got)
	}
	equalBytes(t, m.Text().Bytes(), "boa")

	current := m.Text()
	thirdCS := NewChangeSet(current, ChangeSpec{From: current.Len(), To: current.Len(), Insert: []byte("!")})
	thirdNext := mtApplyOK(t, m, &Transaction{
		Changes:     thirdCS,
		BaseVersion: current.Version(),
		UserEvent:   "third",
	})
	equalBytes(t, thirdNext.Bytes(), "boa!")
	want := "A:outer,B:outer,A:inner,B:inner,A:third,B:third"
	if got := strings.Join(log, ","); got != want {
		t.Fatalf("log after recovery = %s, want %s", got, want)
	}

	// Panic without a queued notification: the model stays usable and the
	// panicking callback is not retried.
	m2 := NewModel(NewText([]byte("x")))
	var calls []string
	m2.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		calls = append(calls, "S:"+tx.UserEvent)
		if tx.UserEvent == "boom" {
			panic("fail")
		}
	})
	var panicked bool
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		cs := NewChangeSet(NewText([]byte("x")), ChangeSpec{From: 0, To: 0, Insert: []byte("y")})
		_, _ = m2.Apply(&Transaction{Changes: cs, BaseVersion: m2.Text().Version(), UserEvent: "boom"})
	}()
	if !panicked {
		t.Fatalf("Apply did not propagate subscriber panic")
	}
	// The snapshot was published before notification.
	if got := string(m2.Text().Bytes()); got != "yx" {
		t.Fatalf("model text after panic = %q, want %q", got, "yx")
	}
	mtApplyOK(t, m2, &Transaction{BaseVersion: m2.Text().Version(), UserEvent: "next"})
	if got := strings.Join(calls, ","); got != "S:boom,S:next" {
		t.Fatalf("calls = %s, want S:boom,S:next", got)
	}
}

// TestModelSubscriberPanicKeepsHistoryConsistent pins the panic-delivery
// contract against a stale history: an earlier subscriber panics on a skipped
// edit; History, registered after it, must still receive that notification so
// its inverse change is mapped through the skipped insertion. Undoing the
// earlier edit then leaves the skipped text intact instead of deleting it.
func TestModelSubscriberPanicKeepsHistoryConsistent(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m := NewModel(NewText([]byte("")))
	var log []string
	m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "panic:"+tx.UserEvent)
		if tx.UserEvent == "skip" {
			panic("subscriber failed")
		}
	})
	h := NewHistory(HistoryConfig{})
	detach := h.Attach(m)
	defer detach()
	m.Subscribe(func(_ *Text, _ *Text, tx Transaction) {
		log = append(log, "later:"+tx.UserEvent)
	})

	cur := m.Text()
	if _, err := m.Apply(&Transaction{
		Changes:     NewChangeSet(cur, ChangeSpec{From: 0, To: 0, Insert: []byte("a")}),
		BaseVersion: cur.Version(),
		UserEvent:   "input.type",
		Time:        base,
	}); err != nil {
		t.Fatalf("Apply edit: %v", err)
	}
	if got := h.UndoDepth(); got != 1 {
		t.Fatalf("UndoDepth = %d, want 1", got)
	}

	cur = m.Text()
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_, err := m.Apply(&Transaction{
			Changes:     NewChangeSet(cur, ChangeSpec{From: 0, To: 0, Insert: []byte("X")}),
			BaseVersion: cur.Version(),
			SkipHistory: true,
			UserEvent:   "skip",
			Time:        base.Add(time.Second),
		})
		if err != nil {
			t.Errorf("Apply skip edit: %v", err)
		}
	}()
	if panicked == nil {
		t.Fatal("Apply did not propagate the first subscriber panic")
	}
	if got, want := strings.Join(log, ","), "panic:input.type,later:input.type,panic:skip,later:skip"; got != want {
		t.Fatalf("notification log = %s, want %s", got, want)
	}
	if got := string(m.Text().Bytes()); got != "Xa" {
		t.Fatalf("document = %q, want %q", got, "Xa")
	}

	// Undo removes the recorded "a" and must keep the skipped "X": the inverse
	// change was mapped through the skipped insertion.
	undo, ok := h.Undo(m.Text(), SingleSelection(0, 0))
	if !ok {
		t.Fatal("Undo: ok = false")
	}
	if _, err := m.Apply(undo); err != nil {
		t.Fatalf("Apply undo: %v", err)
	}
	if got := string(m.Text().Bytes()); got != "X" {
		t.Fatalf("document after undo = %q, want %q (wrong-byte undo)", got, "X")
	}
	if got := h.UndoDepth(); got != 0 {
		t.Fatalf("UndoDepth after undo = %d, want 0", got)
	}
	if got := h.RedoDepth(); got != 1 {
		t.Fatalf("RedoDepth after undo = %d, want 1", got)
	}
}

// TestModelZeroBaseVersionRejected pins that BaseVersion is mandatory: zero never
// matches a production snapshot (versions start at 1) and is rejected like any
// other stale version, for change and selection-only transactions.
func TestModelZeroBaseVersionRejected(t *testing.T) {
	m := NewModel(NewText([]byte("abc")))
	if got := m.Text().Version(); got == 0 {
		t.Fatalf("fresh snapshot Version() = 0, want >= 1")
	}
	cur := m.Text()
	cs := NewChangeSet(cur, ChangeSpec{From: 0, To: 0, Insert: []byte("X")})
	if _, err := m.Apply(&Transaction{Changes: cs}); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("change transaction with zero BaseVersion: err = %v, want ErrStaleVersion", err)
	}
	sel := SingleSelection(1, 1)
	if _, err := m.Apply(&Transaction{Selection: &sel}); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("selection-only transaction with zero BaseVersion: err = %v, want ErrStaleVersion", err)
	}
	if got := string(m.Text().Bytes()); got != "abc" {
		t.Fatalf("document changed: %q", got)
	}
}

func TestModelCompact(t *testing.T) {
	text := NewText([]byte("hello"))
	m := NewModel(text)
	notified := 0
	m.Subscribe(func(_ *Text, _ *Text, _ Transaction) {
		notified++
	})

	cur := m.Text()
	cs1 := NewChangeSet(cur, ChangeSpec{From: 5, To: 5, Insert: []byte(" world")})
	next1 := mtApplyOK(t, m, &Transaction{Changes: cs1, BaseVersion: cur.Version()})
	cs2 := NewChangeSet(next1, ChangeSpec{From: 11, To: 11, Insert: []byte("!")})
	next2 := mtApplyOK(t, m, &Transaction{Changes: cs2, BaseVersion: next1.Version()})
	notified = 0

	old := m.Text()
	m.Compact()
	now := m.Text()
	if notified != 0 {
		t.Fatalf("Compact notified %d subscribers", notified)
	}
	if now == old {
		t.Fatalf("Compact returned the same snapshot pointer")
	}
	equalBytes(t, now.Bytes(), "hello world!")
	equalBytes(t, old.Bytes(), "hello world!")
	if now.Version() != old.Version() || now.Version() != next2.Version() {
		t.Fatalf("Compact version = %d, want %d", now.Version(), old.Version())
	}
	cs3 := NewChangeSet(now, ChangeSpec{From: now.Len(), To: now.Len(), Insert: []byte("?")})
	next3 := mtApplyOK(t, m, &Transaction{Changes: cs3, BaseVersion: now.Version()})
	equalBytes(t, next3.Bytes(), "hello world!?")
}

func TestTransactionMarshalBinaryRoundTrip(t *testing.T) {
	tx := mtFullTransaction(t)
	var marshaler encoding.BinaryMarshaler = tx
	data, err := marshaler.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary: %v", err)
	}
	var dst Transaction
	if err := dst.UnmarshalBinary(data); err != nil {
		t.Fatalf("UnmarshalBinary: %v", err)
	}
	mtAssertTransactionEqual(t, dst, tx)
	if dst.origin != nil {
		t.Fatalf("origin was serialized")
	}

	// Origin is never serialized even when set.
	withOrigin := tx
	withOrigin.origin = &histOrigin{}
	dataWithOrigin, err := withOrigin.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary with origin: %v", err)
	}
	if !bytes.Equal(data, dataWithOrigin) {
		t.Fatalf("origin changed the binary encoding")
	}
	var dst2 Transaction
	if err := dst2.UnmarshalBinary(dataWithOrigin); err != nil {
		t.Fatalf("UnmarshalBinary with origin: %v", err)
	}
	if dst2.origin != nil {
		t.Fatalf("decoded origin is not nil")
	}

	// Zero transaction has the documented minimal encoding.
	var zero Transaction
	zeroData, err := zero.MarshalBinary()
	if err != nil {
		t.Fatalf("zero MarshalBinary: %v", err)
	}
	if !bytes.Equal(zeroData, []byte{1, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("zero binary = %v", zeroData)
	}
	var zeroDecoded Transaction
	if err := zeroDecoded.UnmarshalBinary(zeroData); err != nil {
		t.Fatalf("zero UnmarshalBinary: %v", err)
	}
	mtAssertTransactionEqual(t, zeroDecoded, Transaction{})

	// Selection-only transaction.
	sel := SingleSelection(1, 2)
	selOnly := Transaction{Selection: &sel, BaseVersion: 3}
	selData, err := selOnly.MarshalBinary()
	if err != nil {
		t.Fatalf("selection-only MarshalBinary: %v", err)
	}
	var selDecoded Transaction
	if err := selDecoded.UnmarshalBinary(selData); err != nil {
		t.Fatalf("selection-only UnmarshalBinary: %v", err)
	}
	mtAssertTransactionEqual(t, selDecoded, selOnly)

	// Maximum uint32/uint64 counters survive.
	big := Transaction{BaseVersion: math.MaxUint64, SiteID: math.MaxUint32, SeqNo: math.MaxUint64}
	bigData, err := big.MarshalBinary()
	if err != nil {
		t.Fatalf("big MarshalBinary: %v", err)
	}
	var bigDecoded Transaction
	if err := bigDecoded.UnmarshalBinary(bigData); err != nil {
		t.Fatalf("big UnmarshalBinary: %v", err)
	}
	mtAssertTransactionEqual(t, bigDecoded, big)
}

func TestTransactionMarshalBinaryErrors(t *testing.T) {
	tx := mtFullTransaction(t)
	valid, err := tx.MarshalBinary()
	if err != nil {
		t.Fatalf("fixture MarshalBinary: %v", err)
	}

	// Every proper prefix must be rejected.
	for i := 0; i < len(valid); i++ {
		dst := tx
		if err := dst.UnmarshalBinary(valid[:i]); err == nil {
			t.Fatalf("prefix %d/%d decoded without error", i, len(valid))
		}
	}

	// Build raw encodings for targeted header/payload errors.
	rawWithChanges := func(flags byte, payloads [][]byte) []byte {
		out := []byte{1, flags}
		for _, p := range payloads {
			out = binary.AppendUvarint(out, uint64(len(p)))
			out = append(out, p...)
		}
		out = append(out, 0, 0, 0, 0, 0) // baseVersion, userEvent len, isolate, siteId, seqNo
		return out
	}
	badChangesPayload := []byte{1, 0, 2, 0xff} // ChangeSet with invalid UTF-8 inserted text
	badSelectionPayload := []byte{1, 1, 0, 0, 0, 3}

	badUTF8Event := []byte{1, 0, 0}
	badUTF8Event = binary.AppendUvarint(badUTF8Event, 1)
	badUTF8Event = append(badUTF8Event, 0xff, 0, 0, 0)

	badSiteID := []byte{1, 0, 0, 0, 0}
	badSiteID = binary.AppendUvarint(badSiteID, math.MaxUint32+1)
	badSiteID = append(badSiteID, 0)

	flagBits := append([]byte(nil), valid...)
	flagBits[1] |= 0x40
	flagBitsHigh := append([]byte(nil), valid...)
	flagBitsHigh[1] |= 0x80

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"bad version", []byte{2, 0}},
		{"missing flags", []byte{1}},
		{"unknown flag bit 6", flagBits},
		{"unknown flag bit 7", flagBitsHigh},
		{"trailing byte", append(append([]byte(nil), valid...), 0)},
		{"invalid isolate", []byte{1, 0, 0, 0, 4, 0, 0}},
		{"siteId overflow", badSiteID},
		{"invalid userEvent UTF-8", badUTF8Event},
		{"truncated nested length", []byte{1, 1, 100, 1, 2}},
		{"invalid nested length varint", []byte{1, 1, 0xff}},
		{"invalid nested changes", rawWithChanges(1<<0, [][]byte{badChangesPayload})},
		{"invalid nested selection", rawWithChanges(1<<1, [][]byte{badSelectionPayload})},
		{"invalid nested startSelection", rawWithChanges(1<<2, [][]byte{badSelectionPayload})},
		{"invalid nested time", rawWithChanges(1<<3, [][]byte{[]byte("bad")})},
	}
	unchanged := tx
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dst := unchanged
			err := dst.UnmarshalBinary(tt.data)
			if err == nil {
				t.Fatalf("UnmarshalBinary(%v) = nil error", tt.data)
			}
			mtAssertTransactionEqual(t, dst, unchanged)
		})
	}

	var invalidText Transaction
	if err := invalidText.UnmarshalBinary(rawWithChanges(1<<0, [][]byte{badChangesPayload})); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("nested changes error = %v, want ErrInvalidText", err)
	} else if !strings.Contains(err.Error(), "changes") {
		t.Fatalf("nested changes error lacks context: %v", err)
	}

	// Marshal errors.
	badIsolate := tx
	badIsolate.Isolate = Isolate(7)
	if _, err := badIsolate.MarshalBinary(); err == nil {
		t.Fatalf("invalid isolate MarshalBinary = nil error")
	}
	badEvent := tx
	badEvent.UserEvent = string([]byte{0xff})
	if _, err := badEvent.MarshalBinary(); err == nil {
		t.Fatalf("invalid UTF-8 userEvent MarshalBinary = nil error")
	}
	negSel := NewSelection([]SelectionRange{{Anchor: -1, Head: 0, Assoc: -1}}, 0)
	badSel := tx
	badSel.Selection = &negSel
	if _, err := badSel.MarshalBinary(); err == nil || !strings.Contains(err.Error(), "selection") {
		t.Fatalf("negative nested selection MarshalBinary err = %v", err)
	}
	badChanges := tx
	badChanges.Changes = &ChangeSet{desc: ChangeDesc{sections: []int32{0, 2}}}
	if _, err := badChanges.MarshalBinary(); err == nil || !strings.Contains(err.Error(), "changes") {
		t.Fatalf("inconsistent nested changes MarshalBinary err = %v", err)
	}
}

func TestTransactionMarshalJSONRoundTrip(t *testing.T) {
	tx := mtFullTransaction(t)
	var marshaler json.Marshaler = tx
	data, err := marshaler.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("unmarshal raw JSON fields: %v", err)
	}
	wantKeys := []string{
		"changes", "selection", "startSelection", "baseVersion", "time",
		"userEvent", "skipHistory", "isolate", "remote", "siteId", "seqNo",
	}
	for _, key := range wantKeys {
		if _, ok := fields[key]; !ok {
			t.Fatalf("JSON missing key %q: %s", key, data)
		}
	}
	if len(fields) != len(wantKeys) {
		t.Fatalf("JSON has unexpected keys: %s", data)
	}
	if bytes.Contains(data, []byte("origin")) {
		t.Fatalf("JSON mentions origin: %s", data)
	}

	var dst Transaction
	if err := dst.UnmarshalJSON(data); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	mtAssertTransactionEqual(t, dst, tx)
	if dst.origin != nil {
		t.Fatalf("decoded origin is not nil")
	}

	// Zero transaction marshals as an empty object.
	var zero Transaction
	zeroJSON, err := zero.MarshalJSON()
	if err != nil {
		t.Fatalf("zero MarshalJSON: %v", err)
	}
	if string(zeroJSON) != "{}" {
		t.Fatalf("zero MarshalJSON = %s, want {}", zeroJSON)
	}
	var zeroDecoded Transaction
	if err := zeroDecoded.UnmarshalJSON(zeroJSON); err != nil {
		t.Fatalf("zero UnmarshalJSON: %v", err)
	}
	mtAssertTransactionEqual(t, zeroDecoded, Transaction{})

	// Non-zero baseVersion and isolate are emitted.
	onlyBase := Transaction{BaseVersion: 5}
	baseJSON, err := onlyBase.MarshalJSON()
	if err != nil {
		t.Fatalf("onlyBase MarshalJSON: %v", err)
	}
	if string(baseJSON) != `{"baseVersion":5}` {
		t.Fatalf("onlyBase JSON = %s", baseJSON)
	}
	onlyIsolate := Transaction{Isolate: IsolateFull}
	isoJSON, err := onlyIsolate.MarshalJSON()
	if err != nil {
		t.Fatalf("onlyIsolate MarshalJSON: %v", err)
	}
	if string(isoJSON) != `{"isolate":3}` {
		t.Fatalf("onlyIsolate JSON = %s", isoJSON)
	}

	// Maximum counters round trip through JSON.
	big := Transaction{BaseVersion: math.MaxUint64, SiteID: math.MaxUint32, SeqNo: math.MaxUint64}
	bigJSON, err := big.MarshalJSON()
	if err != nil {
		t.Fatalf("big MarshalJSON: %v", err)
	}
	var bigDecoded Transaction
	if err := bigDecoded.UnmarshalJSON(bigJSON); err != nil {
		t.Fatalf("big UnmarshalJSON: %v", err)
	}
	mtAssertTransactionEqual(t, bigDecoded, big)

	// Origin is never serialized.
	withOrigin := tx
	withOrigin.origin = &histOrigin{}
	originJSON, err := withOrigin.MarshalJSON()
	if err != nil {
		t.Fatalf("origin MarshalJSON: %v", err)
	}
	if !bytes.Equal(originJSON, data) {
		t.Fatalf("origin changed JSON output")
	}
}

func TestTransactionUnmarshalJSONOptionalNulls(t *testing.T) {
	payload := `{"changes":null,"selection":null,"startSelection":null,"baseVersion":0,"userEvent":"x"}`
	var tx Transaction
	tx.Changes = &ChangeSet{}
	tx.Selection = &Selection{}
	tx.StartSelection = &Selection{}
	if err := tx.UnmarshalJSON([]byte(payload)); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if tx.Changes != nil || tx.Selection != nil || tx.StartSelection != nil {
		t.Fatalf("null optional fields did not decode to nil: %+v", tx)
	}
	if tx.BaseVersion != 0 || tx.UserEvent != "x" {
		t.Fatalf("scalar fields = %+v", tx)
	}

	var bools Transaction
	if err := bools.UnmarshalJSON([]byte(`{"skipHistory":true,"remote":true,"isolate":2,"siteId":4294967295,"seqNo":18446744073709551615}`)); err != nil {
		t.Fatalf("bools UnmarshalJSON: %v", err)
	}
	if !bools.SkipHistory || !bools.Remote || bools.Isolate != IsolateAfter || bools.SiteID != math.MaxUint32 || bools.SeqNo != math.MaxUint64 {
		t.Fatalf("bools = %+v", bools)
	}
}

func TestTransactionUnmarshalJSONErrors(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"invalid utf8", []byte{'{', 0xff, '}'}},
		{"null root", []byte(`null`)},
		{"array root", []byte(`[]`)},
		{"string root", []byte(`"x"`)},
		{"number root", []byte(`5`)},
		{"unknown field", []byte(`{"bogus":1}`)},
		{"snake_case field", []byte(`{"base_version":1}`)},
		{"trailing data", []byte(`{} x`)},
		{"baseVersion string", []byte(`{"baseVersion":"1"}`)},
		{"baseVersion negative", []byte(`{"baseVersion":-1}`)},
		{"baseVersion fractional", []byte(`{"baseVersion":1.5}`)},
		{"baseVersion overflow", []byte(`{"baseVersion":18446744073709551616}`)},
		{"baseVersion null", []byte(`{"baseVersion":null}`)},
		{"siteId overflow", []byte(`{"siteId":4294967296}`)},
		{"siteId negative", []byte(`{"siteId":-1}`)},
		{"seqNo negative", []byte(`{"seqNo":-1}`)},
		{"seqNo overflow", []byte(`{"seqNo":18446744073709551616}`)},
		{"skipHistory string", []byte(`{"skipHistory":"true"}`)},
		{"skipHistory number", []byte(`{"skipHistory":1}`)},
		{"skipHistory null", []byte(`{"skipHistory":null}`)},
		{"remote string", []byte(`{"remote":"false"}`)},
		{"isolate too large", []byte(`{"isolate":4}`)},
		{"isolate negative", []byte(`{"isolate":-1}`)},
		{"isolate fractional", []byte(`{"isolate":1.5}`)},
		{"isolate string", []byte(`{"isolate":"1"}`)},
		{"isolate null", []byte(`{"isolate":null}`)},
		{"time unparseable", []byte(`{"time":"not-a-time"}`)},
		{"time number", []byte(`{"time":5}`)},
		{"time null", []byte(`{"time":null}`)},
		{"userEvent number", []byte(`{"userEvent":5}`)},
		{"userEvent null", []byte(`{"userEvent":null}`)},
		{"changes empty inner part", []byte(`{"changes":[[]]}`)},
		{"changes string", []byte(`{"changes":"x"}`)},
		{"selection empty ranges", []byte(`{"selection":{"ranges":[],"main":0}}`)},
		{"selection number", []byte(`{"selection":5}`)},
		{"startSelection invalid", []byte(`{"startSelection":{"ranges":[{"anchor":0,"head":1}],"main":3}}`)},
	}
	full := mtFullTransaction(t)
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dst := full
			err := dst.UnmarshalJSON(tt.data)
			if err == nil {
				t.Fatalf("UnmarshalJSON(%s) = nil error", tt.data)
			}
			mtAssertTransactionEqual(t, dst, full)
		})
	}

	// Marshal errors from nested values propagate.
	badIsolate := full
	badIsolate.Isolate = Isolate(9)
	if _, err := badIsolate.MarshalJSON(); err == nil {
		t.Fatalf("invalid isolate MarshalJSON = nil error")
	}
	badEvent := full
	badEvent.UserEvent = string([]byte{0xff})
	if _, err := badEvent.MarshalJSON(); err == nil {
		t.Fatalf("invalid UTF-8 userEvent MarshalJSON = nil error")
	}
	negSel := NewSelection([]SelectionRange{{Anchor: -1, Head: 0, Assoc: -1}}, 0)
	badSel := full
	badSel.Selection = &negSel
	if _, err := badSel.MarshalJSON(); err == nil || !strings.Contains(err.Error(), "selection") {
		t.Fatalf("negative nested selection MarshalJSON err = %v", err)
	}
	badChanges := full
	badChanges.Changes = &ChangeSet{desc: ChangeDesc{sections: []int32{0, 2}}}
	if _, err := badChanges.MarshalJSON(); err == nil || !strings.Contains(err.Error(), "changes") {
		t.Fatalf("inconsistent nested changes MarshalJSON err = %v", err)
	}
}

func TestTransactionTimeRejectsUnrepresentable(t *testing.T) {
	badTimes := []struct {
		name string
		time time.Time
	}{
		{"year 10000", time.Date(10000, 3, 19, 13, 34, 56, 0, time.UTC)},
		{"negative year", time.Date(-1, 3, 19, 13, 34, 56, 0, time.UTC)},
		{"zone offset with seconds", time.Date(2026, 3, 19, 13, 34, 56, 0, time.FixedZone("x", 3*3600+30))},
		{"zone offset past 24h", time.Date(2026, 3, 19, 13, 34, 56, 0, time.FixedZone("x", 25*3600))},
	}
	for _, tc := range badTimes {
		t.Run(tc.name, func(t *testing.T) { checkUnrepresentableTimeRejected(t, tc.time) })
	}
}

// checkUnrepresentableTimeRejected checks that every codec rejects a time that
// cannot round-trip through RFC3339.
func checkUnrepresentableTimeRejected(t *testing.T, tm time.Time) {
	t.Helper()
	tx := Transaction{BaseVersion: 1, Time: tm}
	if _, err := tx.MarshalBinary(); err == nil {
		t.Fatalf("MarshalBinary accepted %v", tm)
	}
	if _, err := tx.MarshalJSON(); err == nil {
		t.Fatalf("MarshalJSON accepted %v", tm)
	}
	payload, err := tm.MarshalBinary()
	if err != nil {
		t.Fatalf("time.MarshalBinary: %v", err)
	}
	raw := []byte{binaryFormatVersion, 0x08} // time present
	raw = appendLengthPrefixed(raw, payload)
	raw = append(raw, 0, 0, 0, 0, 0)
	var decoded Transaction
	if err := decoded.UnmarshalBinary(raw); err == nil {
		t.Fatalf("UnmarshalBinary accepted time %v", tm)
	}
}

func TestTransactionTimeRoundTripBoundaries(t *testing.T) {
	for _, tm := range []time.Time{
		{},
		time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("x", 24*3600)),
		time.Date(2026, 12, 16, 10, 11, 12, 123456789, time.FixedZone("x", 3*3600)),
	} {
		checkTransactionTimeRoundTrip(t, tm)
	}
}

// checkTransactionTimeRoundTrip checks binary and JSON round trips of tm.
func checkTransactionTimeRoundTrip(t *testing.T, tm time.Time) {
	t.Helper()
	tx := Transaction{BaseVersion: 1, Time: tm}
	bin, err := tx.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary(%v): %v", tm, err)
	}
	var binBack Transaction
	if err := binBack.UnmarshalBinary(bin); err != nil {
		t.Fatalf("UnmarshalBinary(%v): %v", tm, err)
	}
	js, err := tx.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON(%v): %v", tm, err)
	}
	var jsonBack Transaction
	if err := jsonBack.UnmarshalJSON(js); err != nil {
		t.Fatalf("UnmarshalJSON(%v): %v", tm, err)
	}
	if !propTimesEqual(binBack.Time, tm) || !propTimesEqual(jsonBack.Time, tm) {
		t.Fatalf("round trip times = %v / %v, want %v", binBack.Time, jsonBack.Time, tm)
	}
}
