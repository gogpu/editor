package document

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Independent snapshot-stack oracle for History (ADR-001 v2.2 "History")
// ---------------------------------------------------------------------------

// hpEdit is one replacement in before-document coordinates.
type hpEdit struct {
	from, to int
	insert   string
}

// hpEvent is one undo-history event of the oracle. Unlike the production
// event (which stores inverse ChangeSets), it stores plain before/after
// document snapshots and the forward edit that turns before into after.
//
// The stored change of an event depends on its branch: events in done carry
// the inverse edit (after -> before, applied by undo); events in undone carry
// the forward edit (before -> after, applied by redo). In both cases:
//   - start is the selection restored when the stored change is applied, in
//     the change's codomain document;
//   - afterSels are the selections recorded after the event, in the change's
//     domain document (or the branch document for a selection-only event).
type hpEvent struct {
	changes   bool // false: selection-only event
	before    string
	after     string
	edit      hpEdit // forward edit before -> after
	start     Selection
	afterSels []Selection
}

const (
	hpTrimSlack     = 20  // CMH:221-226
	hpMaxSelections = 200 // ADR-001 v2.2: selectionsAfter holds at most 200
	hpSelectCap     = 199 // kept before appending one more
)

type hpOracle struct {
	done, undone  []hpEvent
	doc           string
	sel           Selection
	minDepth      int
	delay         time.Duration
	prevTime      time.Time
	prevUserEvent string
}

func newHPOracle(doc string, minDepth int, delay time.Duration) *hpOracle {
	return &hpOracle{doc: doc, sel: SingleSelection(0, 0), minDepth: minDepth, delay: delay}
}

// hpMapPos maps pos through a single replacement [from, to) -> insLen new
// bytes (CM6 ChangeDesc.mapPos, codemirror/state src/change.ts:122-142) with
// the given association.
func hpMapPos(pos, from, to, insLen, assoc int) int {
	if pos < from {
		return pos
	}
	if pos > to {
		return pos + insLen - (to - from)
	}
	ln := to - from
	switch {
	case pos == from:
		if ln > 0 {
			return from
		}
		if assoc < 0 {
			return from
		}
		return from + insLen
	case pos < to:
		if assoc < 0 {
			return from
		}
		return from + insLen
	default: // pos == to with ln > 0
		return from + insLen
	}
}

// hpMapSel maps sel through a single replacement [from, to) -> insLen bytes
// like CM6 EditorSelection.map(change, assoc): empty ranges use assoc, non-
// empty ranges map From with assoc 1 and To with assoc -1.
func hpMapSel(sel Selection, from, to, insLen, assoc int) Selection {
	ranges := sel.Ranges()
	mapped := make([]SelectionRange, len(ranges))
	for i, r := range ranges {
		if r.Empty() {
			p := hpMapPos(r.From(), from, to, insLen, assoc)
			mapped[i] = SelectionRange{Anchor: p, Head: p}
			continue
		}
		mFrom := hpMapPos(r.From(), from, to, insLen, 1)
		mTo := hpMapPos(r.To(), from, to, insLen, -1)
		if r.Anchor <= r.Head {
			mapped[i] = SelectionRange{Anchor: mFrom, Head: mTo}
		} else {
			mapped[i] = SelectionRange{Anchor: mTo, Head: mFrom}
		}
	}
	return NewSelection(mapped, sel.MainIndex())
}

// hpSelEq compares selections by range positions and main index (CM6
// EditorSelection.eq, ignoring assoc).
func hpSelEq(a, b Selection) bool {
	ar, br := a.Ranges(), b.Ranges()
	if len(ar) != len(br) || a.MainIndex() != b.MainIndex() {
		return false
	}
	for i := range ar {
		if ar[i].Anchor != br[i].Anchor || ar[i].Head != br[i].Head {
			return false
		}
	}
	return true
}

// hpEqualShape reports whether a and b have the same range count and the
// same emptiness per range (CMH:240-243).
func hpEqualShape(a, b Selection) bool {
	ar, br := a.Ranges(), b.Ranges()
	if len(ar) != len(br) {
		return false
	}
	for i := range ar {
		if ar[i].Empty() != br[i].Empty() {
			return false
		}
	}
	return true
}

// hpSelectUserEvent reports whether event matches ^select($|\.) (CMH:343).
func hpSelectUserEvent(ev string) bool {
	return ev == "select" || strings.HasPrefix(ev, "select.")
}

// hpJoinableEvent reports whether event matches ^(input\.type|delete)($|\.)
// (CMH:307).
func hpJoinableEvent(ev string) bool {
	for _, prefix := range []string{"input.type", "delete"} {
		if ev == prefix || (strings.HasPrefix(ev, prefix) && strings.HasPrefix(ev[len(prefix):], ".")) {
			return true
		}
	}
	return false
}

// hpUpdateBranch mirrors CM6 updateBranch (CMH:221-226): append newEvent at
// to, lazily trimming the branch once it would exceed maxLen + 20 events.
func hpUpdateBranch(branch []hpEvent, to, maxLen int, ev hpEvent) []hpEvent {
	start := 0
	if int64(to)+1 > int64(maxLen)+hpTrimSlack {
		start = to - maxLen - 1
	}
	out := make([]hpEvent, 0, to-start+1)
	out = append(out, branch[start:to]...)
	return append(out, ev)
}

// hpAddSelectionToBranch mirrors CM6 addSelection (CMH:253-263): append the
// selection to the top event, create a selection-only event when the branch
// is empty, and skip a selection that equals the last recorded one.
func hpAddSelectionToBranch(branch []hpEvent, sel Selection) []hpEvent {
	if len(branch) == 0 {
		return []hpEvent{{afterSels: []Selection{sel}}}
	}
	last := branch[len(branch)-1]
	kept := last.afterSels
	if len(kept) > hpSelectCap {
		kept = kept[len(kept)-hpSelectCap:]
	}
	if len(kept) > 0 && hpSelEq(kept[len(kept)-1], sel) {
		return branch
	}
	after := make([]Selection, len(kept), len(kept)+1)
	copy(after, kept)
	after = append(after, sel)
	out := make([]hpEvent, len(branch))
	copy(out, branch)
	last.afterSels = after
	out[len(out)-1] = last
	return out
}

// isolate resets the grouping window (CMH:315-317).
func (o *hpOracle) isolate() {
	if o.prevTime.IsZero() {
		return
	}
	o.prevTime = time.Time{}
	o.prevUserEvent = ""
}

// addChange records an edit transaction. adjacent reports the CM6 adjacency
// test (CMH:228-238), which the caller computes from plain intervals; the
// oracle applies the documented grouping rule (CMH:319-337) to decide whether
// the change joins the previous undo event.
func (o *hpOracle) addChange(before, after string, edit hpEdit, preSel, postSel Selection,
	ue string, tm time.Time, iso Isolate, adjacent bool) {
	if iso == IsolateFull || iso == IsolateBefore {
		o.isolate()
	}
	ev := hpEvent{changes: true, before: before, after: after, edit: edit, start: preSel}
	join := false
	if len(o.done) > 0 {
		last := o.done[len(o.done)-1]
		if last.changes && last.before != last.after && (ue == "" || hpJoinableEvent(ue)) {
			if (len(last.afterSels) == 0 && tm.Sub(o.prevTime) < o.delay && adjacent) ||
				ue == "input.type.compose" {
				join = true
			}
		}
	}
	if join {
		last := o.done[len(o.done)-1]
		// Only the append-only generator joins: after extends last.before.
		if !strings.HasPrefix(after, last.before) {
			panic("hpOracle: joined edit is not an append")
		}
		joined := hpEvent{
			changes: true,
			before:  last.before,
			after:   after,
			edit:    hpEdit{from: len(last.before), to: len(last.before), insert: after[len(last.before):]},
			start:   last.start,
		}
		o.done = hpUpdateBranch(o.done, len(o.done)-1, o.minDepth, joined)
	} else {
		o.done = hpUpdateBranch(o.done, len(o.done), o.minDepth, ev)
	}
	o.undone = nil
	o.prevTime = tm
	o.prevUserEvent = ue
	if iso == IsolateFull || iso == IsolateAfter {
		o.isolate()
	}
	o.doc = after
	o.sel = postSel
}

// addSelectionTx records a selection-only transaction (CMH:339-347).
func (o *hpOracle) addSelectionTx(preSel, newSel Selection, ue string, tm time.Time, iso Isolate) {
	if iso == IsolateFull || iso == IsolateBefore {
		o.isolate()
	}
	var lastAfter []Selection
	if len(o.done) > 0 {
		lastAfter = o.done[len(o.done)-1].afterSels
	}
	merge := len(lastAfter) > 0 &&
		tm.Sub(o.prevTime) < o.delay &&
		ue != "" && ue == o.prevUserEvent && hpSelectUserEvent(ue) &&
		hpEqualShape(lastAfter[len(lastAfter)-1], preSel)
	if !merge {
		o.done = hpAddSelectionToBranch(o.done, preSel)
		o.prevTime = tm
		o.prevUserEvent = ue
	}
	if iso == IsolateFull || iso == IsolateAfter {
		o.isolate()
	}
	o.sel = newSel
}

// redoSelectionFor is CM6 pop's selection for the opposite branch (CMH:358-359):
// the first recorded selection after the event, else the event's start
// selection mapped through the inverted change with assoc 1, else sel.
func (o *hpOracle) redoSelectionFor(ev hpEvent, inverse bool, sel Selection) Selection {
	if len(ev.afterSels) > 0 {
		return ev.afterSels[0]
	}
	if ev.changes {
		if inverse {
			// done event: stored change is after -> before, inverted is forward.
			return hpMapSel(ev.start, ev.edit.from, ev.edit.to, len(ev.edit.insert), 1)
		}
		// undone event: stored change is before -> after, inverted is inverse.
		return hpMapSel(ev.start, ev.edit.from, ev.edit.from+len(ev.edit.insert), ev.edit.to-ev.edit.from, 1)
	}
	return sel
}

// popChange mirrors CM6 HistoryState.pop for undo (sideDone) and redo.
func (o *hpOracle) popChange(sideDone bool) bool {
	branch, other := &o.done, &o.undone
	inverse := true
	if !sideDone {
		branch, other = &o.undone, &o.done
		inverse = false
	}
	if len(*branch) == 0 {
		return false
	}
	ev := (*branch)[len(*branch)-1]
	if !ev.changes {
		return false
	}
	origin := o.redoSelectionFor(ev, inverse, o.sel)
	counter := hpEvent{changes: true, before: ev.before, after: ev.after, edit: ev.edit, start: origin}
	*other = hpUpdateBranch(*other, len(*other), o.minDepth, counter)
	*branch = (*branch)[:len(*branch)-1]
	if sideDone {
		o.doc = ev.before
	} else {
		o.doc = ev.after
	}
	o.sel = ev.start
	// CM6's fromHistory path returns a fresh HistoryState with no grouping
	// window (CMH:58-66: new HistoryState(...) defaults prevTime to 0).
	o.prevTime = time.Time{}
	o.prevUserEvent = ""
	return true
}

// popSelection mirrors CM6 HistoryState.pop with onlySelection (CMH:355-382):
// it pops the last recorded selection when there is one, and behaves like a
// change pop otherwise.
func (o *hpOracle) popSelection(sideDone bool) bool {
	branch, other := &o.done, &o.undone
	if !sideDone {
		branch, other = &o.undone, &o.done
	}
	if len(*branch) == 0 {
		return false
	}
	ev := (*branch)[len(*branch)-1]
	if len(ev.afterSels) > 0 {
		restore := ev.afterSels[len(ev.afterSels)-1]
		nb := make([]hpEvent, len(*branch))
		copy(nb, *branch)
		rest := ev
		rest.afterSels = ev.afterSels[:len(ev.afterSels)-1]
		nb[len(nb)-1] = rest
		*branch = nb
		*other = hpAddSelectionToBranch(*other, o.sel)
		o.sel = restore
		o.prevTime = time.Time{}
		o.prevUserEvent = ""
		return true
	}
	if !ev.changes {
		return false
	}
	return o.popChange(sideDone)
}

// undoDepth is CM6 undoDepth (CMH:142-149): change events, skipping a leading
// selection-only event.
func hpBranchDepth(branch []hpEvent) int {
	if len(branch) == 0 {
		return 0
	}
	if !branch[0].changes {
		return len(branch) - 1
	}
	return len(branch)
}

func (o *hpOracle) undoDepth() int { return hpBranchDepth(o.done) }
func (o *hpOracle) redoDepth() int { return hpBranchDepth(o.undone) }

// check compares the harness with the oracle after one operation.
func (o *hpOracle) check(t *testing.T, s *cm6HistHarness, step int) {
	t.Helper()
	if got := s.doc(); got != o.doc {
		t.Fatalf("step %d: document = %q, oracle %q", step, got, o.doc)
	}
	if got := s.h.UndoDepth(); got != o.undoDepth() {
		t.Fatalf("step %d: UndoDepth = %d, oracle %d", step, got, o.undoDepth())
	}
	if got := s.h.RedoDepth(); got != o.redoDepth() {
		t.Fatalf("step %d: RedoDepth = %d, oracle %d", step, got, o.redoDepth())
	}
	cm6WantSelection(t, fmt.Sprintf("step %d", step), s.sel, o.sel)
	checkHistorySelectionValid(t, s.m.Text(), s.sel, fmt.Sprintf("step %d", step))
}

// checkHistorySelectionValid verifies that sel lies in doc on rune boundaries.
func checkHistorySelectionValid(t testing.TB, txt *Text, sel Selection, label string) {
	t.Helper()
	data := txt.Bytes()
	for i, r := range sel.Ranges() {
		for _, p := range []int{r.Anchor, r.Head} {
			if p < 0 || p > len(data) {
				t.Fatalf("%s: selection range %d position %d outside [0, %d]", label, i, p, len(data))
			}
			if p < len(data) && !isRuneStartAt(data, p) {
				t.Fatalf("%s: selection range %d position %d is mid-rune", label, i, p)
			}
		}
	}
}

// isRuneStartAt reports whether data[pos] starts a UTF-8 rune.
func isRuneStartAt(data []byte, pos int) bool {
	return pos >= 0 && pos < len(data) && (data[pos]&0xC0) != 0x80
}

// ---------------------------------------------------------------------------
// Random generators shared by the property tests and FuzzHistory
// ---------------------------------------------------------------------------

var hpInsertTokens = []string{"a", "Z", "é", "€", "😀", "\n", "XY", "\t", "é€😀", "日本語"}

var hpJoinableEvents = []string{"input.type", "delete.backward", "input.type.compose", ""}
var hpOtherEvents = []string{"custom.edit", "input.paste", "format.bold"}

func hpRandomIsolate(rng *rand.Rand) Isolate {
	if rng.IntN(4) != 0 {
		return IsolateNone
	}
	return Isolate(1 + rng.IntN(3)) // IsolateBefore, IsolateAfter, IsolateFull
}

// hpRandomEdit builds one valid non-empty edit on rune boundaries of doc.
func hpRandomEdit(rng *rand.Rand, doc string) hpEdit {
	bounds := runeBoundaries(doc)
	a := bounds[rng.IntN(len(bounds))]
	b := bounds[rng.IntN(len(bounds))]
	if a > b {
		a, b = b, a
	}
	switch rng.IntN(4) {
	case 0: // pure insert
		return hpEdit{from: a, to: a, insert: hpInsertTokens[rng.IntN(len(hpInsertTokens))]}
	case 1: // pure delete, unless the range is empty
		if a == b {
			return hpEdit{from: a, to: a, insert: hpInsertTokens[rng.IntN(len(hpInsertTokens))]}
		}
		return hpEdit{from: a, to: b}
	case 2: // replacement
		return hpEdit{from: a, to: b, insert: hpInsertTokens[rng.IntN(len(hpInsertTokens))]}
	default:
		return hpEdit{from: a, to: b, insert: "r"}
	}
}

// hpRandomSelection builds a valid multi-range selection in doc.
func hpRandomSelection(rng *rand.Rand, doc string) Selection {
	bounds := runeBoundaries(doc)
	switch rng.IntN(5) {
	case 0, 1, 2: // cursor
		p := bounds[rng.IntN(len(bounds))]
		return SingleSelection(p, p)
	case 3: // range
		a := bounds[rng.IntN(len(bounds))]
		b := bounds[rng.IntN(len(bounds))]
		return SingleSelection(a, b)
	default: // two cursors
		i := rng.IntN(len(bounds))
		j := rng.IntN(len(bounds))
		if i == j {
			return SingleSelection(bounds[i], bounds[i])
		}
		if i > j {
			i, j = j, i
		}
		main := rng.IntN(2)
		return NewSelection([]SelectionRange{
			{Anchor: bounds[i], Head: bounds[i]},
			{Anchor: bounds[j], Head: bounds[j]},
		}, main)
	}
}

// hpRandomSelectionTwo builds a selection of one cursor or one range plus an
// optional second cursor, used to vary selection shapes.
func hpRandomSelectionTwo(rng *rand.Rand, doc string) Selection {
	bounds := runeBoundaries(doc)
	if rng.IntN(2) == 0 {
		p := bounds[rng.IntN(len(bounds))]
		return SingleSelection(p, p)
	}
	a := bounds[rng.IntN(len(bounds))]
	b := bounds[rng.IntN(len(bounds))]
	if a == b {
		return SingleSelection(a, a)
	}
	if a > b {
		a, b = b, a
	}
	return SingleSelection(a, b)
}

// hpSplice applies edit to doc with an independent []byte splice, normalising
// the insert like the document EOL rule.
func hpSplice(doc string, edit hpEdit) string {
	ins := normalizeInsert([]byte(edit.insert))
	out := make([]byte, 0, len(doc)+len(ins))
	out = append(out, doc[:edit.from]...)
	out = append(out, ins...)
	out = append(out, doc[edit.to:]...)
	return string(out)
}

// hpApplyTxOracle applies a transaction's changes to a plain oracle document,
// independently of History and Model.
func hpApplyTxOracle(doc string, tx *Transaction) string {
	if tx.Changes == nil || tx.Changes.Empty() {
		return doc
	}
	var edits []propEdit
	for ch := range tx.Changes.Changes(false) {
		edits = append(edits, propEdit{from: ch.FromA, to: ch.ToA, insert: []byte(ch.Inserted)})
	}
	return string(propSplice([]byte(doc), edits))
}

// ---------------------------------------------------------------------------
// Test 1: edits + selection events + undo/redo walk against the snapshot oracle
// ---------------------------------------------------------------------------

// TestPropertyHistorySnapshotOracle drives random edit, selection and undo/
// redo command sequences through Model+History and compares the document,
// UndoDepth, RedoDepth and current selection with the independent
// snapshot-stack oracle after every operation. Every edit carries a
// non-joinable user event, so each edit is its own event; selectionsAfter and
// UndoSelection/RedoSelection rounds are randomized.
func TestPropertyHistorySnapshotOracle(t *testing.T) {
	seeds := 40
	if raceEnabled {
		seeds = 5
	}
	for seed := uint64(1); seed <= uint64(seeds); seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			hpRunSnapshotOracle(t, seed, 90)
		})
	}
}

// hpDriverMode selects the operation mix of hpOracleDriver.
type hpDriverMode int

const (
	hpModeEdit hpDriverMode = iota
	hpModeGrouping
	hpModeTrimming
)

// hpOracleDriver drives randomized operations through Model+History and the
// snapshot oracle, checking them against each other after every step.
type hpOracleDriver struct {
	t     *testing.T
	rng   *rand.Rand
	s     *cm6HistHarness
	o     *hpOracle
	tm    time.Time
	mode  hpDriverMode
	delay time.Duration
	edits int
}

func newHPOracleDriver(t *testing.T, seed, salt uint64, mode hpDriverMode,
	doc string, minDepth int, delay time.Duration) *hpOracleDriver {
	t.Helper()
	cfg := HistoryConfig{NewGroupDelay: delay}
	if mode == hpModeTrimming {
		cfg.MinDepth = minDepth
	}
	return &hpOracleDriver{
		t:     t,
		rng:   rand.New(rand.NewPCG(seed, salt)),
		s:     newCM6Hist(t, cfg, doc),
		o:     newHPOracle(doc, minDepth, delay),
		tm:    cm6HistBase,
		mode:  mode,
		delay: delay,
	}
}

// hpOracleCommand applies a History command to the oracle and reports whether
// it succeeded.
func hpOracleCommand(o *hpOracle, cmd cm6HistCmd) bool {
	switch cmd {
	case cm6CmdUndo:
		return o.popChange(true)
	case cm6CmdRedo:
		return o.popChange(false)
	case cm6CmdUndoSelection:
		return o.popSelection(true)
	case cm6CmdRedoSelection:
		return o.popSelection(false)
	default:
		panic("unknown history command")
	}
}

func (d *hpOracleDriver) nextTime() {
	if d.mode == hpModeGrouping {
		window := int(d.delay / time.Millisecond)
		if d.rng.IntN(3) == 0 {
			d.tm = d.tm.Add(time.Duration(1+d.rng.IntN(window)) * time.Millisecond)
		} else {
			d.tm = d.tm.Add(time.Duration(window+1+d.rng.IntN(window)) * time.Millisecond)
		}
	} else {
		d.tm = d.tm.Add(time.Duration(1+d.rng.IntN(8)) * time.Millisecond)
	}
	d.s.now = d.tm
}

func (d *hpOracleDriver) run(steps int) {
	for step := 0; step < steps; step++ {
		d.nextTime()
		d.step()
		d.o.check(d.t, d.s, step)
	}
}

func (d *hpOracleDriver) step() {
	switch d.mode {
	case hpModeGrouping:
		d.stepGrouping()
	case hpModeTrimming:
		d.stepTrimming()
	default:
		d.stepEdit()
	}
}

func (d *hpOracleDriver) stepEdit() {
	switch op := d.rng.IntN(10); {
	case op < 4:
		d.editTx(hpRandomIsolate(d.rng), hpRandomSelection)
	case op < 6:
		d.selectionTx(hpRandomSelection, []string{"select", "select.pointer", ""})
	default:
		d.commandTx()
	}
}

func (d *hpOracleDriver) stepTrimming() {
	switch op := d.rng.IntN(10); {
	case op < 6:
		d.editTx(IsolateNone, hpRandomSelection)
		d.edits++
	case op < 8:
		d.selectionTx(hpRandomSelection, []string{"select", ""})
	default:
		d.commandTx()
	}
}

func (d *hpOracleDriver) stepGrouping() {
	switch op := d.rng.IntN(10); {
	case op < 6:
		d.appendTx()
	case op < 8:
		d.selectionTx(hpRandomSelectionTwo, []string{"select", "select.pointer", ""})
	case op == 8:
		d.isolateTx()
	default:
		d.commandTx()
	}
}

// editTx records a single non-joinable edit, with an explicit post-edit
// selection, in both the oracle and the harness.
func (d *hpOracleDriver) editTx(iso Isolate, pickSel func(*rand.Rand, string) Selection) {
	o, rng, tm := d.o, d.rng, d.tm
	edit := hpRandomEdit(rng, o.doc)
	want := hpSplice(o.doc, edit)
	post := pickSel(rng, want)
	ue := hpOtherEvents[rng.IntN(len(hpOtherEvents))]
	pre := o.sel
	o.addChange(o.doc, want, edit, pre, post, ue, tm, iso, false)
	d.s.update([]ChangeSpec{{From: edit.from, To: edit.to, Insert: []byte(edit.insert)}}, cm6TxOpts{
		sel: selPtr(post), userEvent: ue, isolate: iso, tm: &tm,
	})
}

// appendTx records an append at the end of the document with a joinable or
// non-joinable user event; appends are adjacent to the previous event.
func (d *hpOracleDriver) appendTx() {
	o, rng, tm := d.o, d.rng, d.tm
	token := hpInsertTokens[rng.IntN(len(hpInsertTokens))]
	ue := hpJoinableEvents[rng.IntN(len(hpJoinableEvents))]
	iso := hpRandomIsolate(rng)
	before := o.doc
	after := before + token
	edit := hpEdit{from: len(before), to: len(before), insert: token}
	pre := o.sel
	// CM6 state.update({changes}) keeps a selection mapped with assoc -1; for
	// an append at the end this leaves it in place.
	o.addChange(before, after, edit, pre, pre, ue, tm, iso, true)
	d.s.update([]ChangeSpec{{From: edit.from, To: edit.to, Insert: []byte(token)}}, cm6TxOpts{
		userEvent: ue, isolate: iso, tm: &tm,
	})
}

// selectionTx records a selection-only transaction in both worlds.
func (d *hpOracleDriver) selectionTx(pickSel func(*rand.Rand, string) Selection, events []string) {
	o, rng, tm := d.o, d.rng, d.tm
	newSel := pickSel(rng, o.doc)
	ue := events[rng.IntN(len(events))]
	iso := hpRandomIsolate(rng)
	pre := o.sel
	o.addSelectionTx(pre, newSel, ue, tm, iso)
	d.s.update(nil, cm6TxOpts{sel: selPtr(newSel), userEvent: ue, isolate: iso, tm: &tm})
}

// isolateTx records an isolate-only transaction, which resets the grouping
// window without touching the document or the branches.
func (d *hpOracleDriver) isolateTx() {
	iso := Isolate(1 + d.rng.IntN(3))
	tm := d.tm
	d.o.isolate()
	d.s.update(nil, cm6TxOpts{isolate: iso, tm: &tm})
}

func (d *hpOracleDriver) commandTx() {
	cmd := cm6HistCmd(d.rng.IntN(4))
	ok := hpOracleCommand(d.o, cmd)
	d.s.command(cmd, ok)
}

func (d *hpOracleDriver) redoAllOracle() {
	for {
		ok := d.o.popChange(false)
		d.s.command(cm6CmdRedo, ok)
		if !ok {
			return
		}
	}
}

func (d *hpOracleDriver) undoAllOracle() {
	for {
		ok := d.o.popChange(true)
		d.s.command(cm6CmdUndo, ok)
		if !ok {
			return
		}
	}
}

// roundTrip runs a full redo-to-tip, undo-all and redo-all cycle and checks
// the tip document and UndoDepth per the oracle.
func (d *hpOracleDriver) roundTrip(step int) {
	d.redoAllOracle()
	if got := d.s.h.RedoDepth(); got != 0 {
		d.t.Fatalf("at tip: RedoDepth = %d, want 0", got)
	}
	tip := d.s.doc()
	tipUndoDepth := d.o.undoDepth()
	d.undoAllOracle()
	if got := d.s.h.UndoDepth(); got != 0 {
		d.t.Fatalf("after undo-all: UndoDepth = %d, want 0", got)
	}
	d.redoAllOracle()
	d.o.check(d.t, d.s, step)
	if got := d.s.doc(); got != tip {
		d.t.Fatalf("after undo-all+redo-all: document = %q, want tip %q", got, tip)
	}
	if got := d.s.h.RedoDepth(); got != 0 {
		d.t.Fatalf("after undo-all+redo-all: RedoDepth = %d, want 0", got)
	}
	if tipUndoDepth > 0 {
		if got := d.s.h.UndoDepth(); got != tipUndoDepth {
			d.t.Fatalf("after undo-all+redo-all: UndoDepth = %d, want tip depth %d", got, tipUndoDepth)
		}
	}
}

func hpRunSnapshotOracle(t *testing.T, seed uint64, steps int) {
	t.Helper()
	// Default MinDepth: the number of events stays below MinDepth + 20, so
	// the final round trip cannot lose events to trimming.
	d := newHPOracleDriver(t, seed, 0x0A11CE, hpModeEdit, "", defaultHistoryMinDepth, 10*time.Millisecond)
	d.run(steps)
	d.roundTrip(steps + 1)
}

// ---------------------------------------------------------------------------
// Test 2: grouping windows, user events, compose, isolates and selections
// ---------------------------------------------------------------------------

// TestPropertyHistoryGroupingOracle runs random append-only typing sequences
// with time deltas around NewGroupDelay, joinable and non-joinable user
// events, input.type.compose, isolateHistory on both sides and selection-only
// transactions, and compares document, depths and selections with the oracle
// after every operation. Appends are adjacent to the previous change by
// construction, so the oracle's grouping rule sees adjacent == true.
func TestPropertyHistoryGroupingOracle(t *testing.T) {
	seeds := 30
	if raceEnabled {
		seeds = 5
	}
	for seed := uint64(1); seed <= uint64(seeds); seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			hpRunGroupingOracle(t, seed, 80)
		})
	}
}

func hpRunGroupingOracle(t *testing.T, seed uint64, steps int) {
	t.Helper()
	// Default MinDepth keeps every event of the run (no trimming), so the
	// final round trip restores the snapshot.
	d := newHPOracleDriver(t, seed, 0x6A0A91, hpModeGrouping, "abc", defaultHistoryMinDepth, 20*time.Millisecond)
	d.run(steps)
	d.roundTrip(steps + 1)
}

// ---------------------------------------------------------------------------
// Test 3: SkipHistory/Remote interleavings with invariants and round trips
// ---------------------------------------------------------------------------

// TestPropertyHistorySkipRemoteInvariants mixes regular edits, SkipHistory
// and Remote edits, isolates, selection-only transactions, undo/redo and
// selection commands, and forged "undo"/"redo" user events. After every
// transaction the document equals an independent plain-byte oracle; history
// state invariants hold (ok flags match depths, returned transactions carry
// the current version, selections are valid); a forged undo is recorded as a
// normal edit; a stale BaseVersion is rejected without changing the history;
// and undo-all followed by redo-all returns to the exact document snapshot.
func TestPropertyHistorySkipRemoteInvariants(t *testing.T) {
	seeds := 30
	if raceEnabled {
		seeds = 5
	}
	for seed := uint64(1); seed <= uint64(seeds); seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			hpRunSkipRemoteInvariants(t, seed, 70)
		})
	}
}

// hpMixedDriver drives mixed edit, SkipHistory, Remote, isolate, selection
// and history-command sequences with independent byte-oracle checks, shared
// by TestPropertyHistorySkipRemoteInvariants and FuzzHistory.
type hpMixedDriver struct {
	t         *testing.T
	rng       *rand.Rand
	s         *cm6HistHarness
	oracleDoc string
	tm        time.Time
	maxDoc    int // 0 = unbounded; fuzz caps the document size
	fuzz      bool
}

func newHPMixedDriver(t *testing.T, seed uint64, doc string, maxDoc int, fuzz bool) *hpMixedDriver {
	t.Helper()
	d := &hpMixedDriver{
		t:         t,
		rng:       rand.New(rand.NewPCG(seed, 0x5C1B7E)),
		s:         newCM6Hist(t, HistoryConfig{}, doc),
		oracleDoc: doc,
		tm:        cm6HistBase,
		maxDoc:    maxDoc,
		fuzz:      fuzz,
	}
	if got := d.s.doc(); got != doc {
		t.Fatalf("initial document = %q, want %q", got, doc)
	}
	return d
}

// apply applies tx, checks the document against the plain byte oracle and
// the history invariants, and advances the tracked state selection.
func (d *hpMixedDriver) apply(tx *Transaction, label string) {
	d.t.Helper()
	tx.BaseVersion = d.s.m.Text().Version()
	if tx.Time.IsZero() {
		tx.Time = d.tm
	}
	want := hpApplyTxOracle(d.oracleDoc, tx)
	if _, err := d.s.m.Apply(tx); err != nil {
		d.t.Fatalf("%s: Apply: %v", label, err)
	}
	if got := d.s.doc(); got != want {
		d.t.Fatalf("%s: document = %q, oracle %q", label, got, want)
	}
	d.oracleDoc = want
	if !utf8.ValidString(d.oracleDoc) {
		d.t.Fatalf("%s: document is not valid UTF-8: %q", label, d.oracleDoc)
	}
	switch {
	case tx.Selection != nil:
		d.s.sel = *tx.Selection
	case tx.Changes != nil && !tx.Changes.Empty():
		d.s.sel = cm6MapSel(d.s.sel, tx.Changes.Desc())
	}
	checkHistorySelectionValid(d.t, d.s.m.Text(), d.s.sel, label)
	checkHistoryDepthInvariants(d.t, d.s, label)
}

func (d *hpMixedDriver) step(step int) {
	d.tm = d.tm.Add(time.Duration(1+d.rng.IntN(8)) * time.Millisecond)
	d.s.now = d.tm
	label := fmt.Sprintf("step %d", step)
	switch op := d.rng.IntN(12); {
	case op < 5:
		d.editTx(label)
	case op < 7:
		d.changeTx(label, true, false)
	case op < 9:
		d.changeTx(label, false, true)
	case op < 10:
		d.selectionTx(label)
	case op < 11:
		d.commandTx(label)
	default:
		d.specialTx(label)
	}
}

// randomEdit builds an edit and reports false when it would exceed maxDoc.
func (d *hpMixedDriver) randomEdit() (hpEdit, bool) {
	var edit hpEdit
	if d.fuzz {
		edit = hpRandomFuzzEdit(d.rng, d.oracleDoc)
	} else {
		edit = hpRandomEdit(d.rng, d.oracleDoc)
	}
	if d.maxDoc > 0 && len(d.oracleDoc)-edit.to+edit.from+len(edit.insert) > d.maxDoc {
		return hpEdit{}, false
	}
	return edit, true
}

func (d *hpMixedDriver) editTx(label string) {
	edit, ok := d.randomEdit()
	if !ok {
		return
	}
	events := []string{"input.type", "custom.edit", "input.type"}
	if d.fuzz {
		events = []string{"input.type", "delete.backward", "custom.edit", "input.type.compose"}
	}
	cur := d.s.m.Text()
	tx := &Transaction{
		Changes:   NewChangeSet(cur, ChangeSpec{From: edit.from, To: edit.to, Insert: []byte(edit.insert)}),
		UserEvent: events[d.rng.IntN(len(events))],
		Isolate:   hpRandomIsolate(d.rng),
		Time:      d.tm,
	}
	hpAttachSelections(d.rng, tx, cur)
	d.apply(tx, label)
}

// changeTx applies a SkipHistory (skip) or Remote (remote) edit.
func (d *hpMixedDriver) changeTx(label string, skip, remote bool) {
	edit, ok := d.randomEdit()
	if !ok {
		return
	}
	cur := d.s.m.Text()
	tx := &Transaction{
		Changes:     NewChangeSet(cur, ChangeSpec{From: edit.from, To: edit.to, Insert: []byte(edit.insert)}),
		Isolate:     hpRandomIsolate(d.rng),
		SkipHistory: skip,
		Remote:      remote,
		Time:        d.tm,
	}
	if remote {
		tx.UserEvent = "remote.edit"
	}
	hpAttachSelections(d.rng, tx, cur)
	d.apply(tx, label)
}

func (d *hpMixedDriver) selectionTx(label string) {
	newSel := hpRandomSelection(d.rng, d.oracleDoc)
	pre := d.s.sel
	tx := &Transaction{
		Selection:      &newSel,
		StartSelection: &pre,
		UserEvent:      []string{"select", "select.pointer", ""}[d.rng.IntN(3)],
		Time:           d.tm,
	}
	d.apply(tx, label)
}

func (d *hpMixedDriver) commandTx(label string) {
	cmd := cm6HistCmd(d.rng.IntN(4))
	cur := d.s.m.Text()
	var tx *Transaction
	var ok bool
	switch cmd {
	case cm6CmdUndo:
		tx, ok = d.s.h.Undo(cur, d.s.sel)
		if ok != (d.s.h.UndoDepth() > 0) {
			d.t.Fatalf("%s: Undo ok = %v with UndoDepth %d", label, ok, d.s.h.UndoDepth())
		}
	case cm6CmdRedo:
		tx, ok = d.s.h.Redo(cur, d.s.sel)
		if ok != (d.s.h.RedoDepth() > 0) {
			d.t.Fatalf("%s: Redo ok = %v with RedoDepth %d", label, ok, d.s.h.RedoDepth())
		}
	case cm6CmdUndoSelection:
		tx, ok = d.s.h.UndoSelection(cur, d.s.sel)
	case cm6CmdRedoSelection:
		tx, ok = d.s.h.RedoSelection(cur, d.s.sel)
	default:
		d.t.Fatalf("%s: unknown command %d", label, int(cmd))
	}
	if !ok {
		return
	}
	if tx == nil || tx.BaseVersion != cur.Version() {
		d.t.Fatalf("%s: bad %s transaction %+v", label, cmd, tx)
	}
	d.apply(tx, label+":"+cmd.String())
}

func (d *hpMixedDriver) specialTx(label string) {
	switch d.rng.IntN(3) {
	case 0:
		hpCheckForgedUndo(d.t, d.rng, d.s, d.apply, d.tm, label)
	case 1:
		hpCheckStaleOrigin(d.t, d.rng, d.s, d.apply, d.tm, label)
	default:
		hpCheckStaleBaseVersion(d.t, d.rng, d.s, d.tm, label)
	}
	d.oracleDoc = d.s.doc()
}

func (d *hpMixedDriver) undoAll(prefix string, limit int) {
	for i := 0; ; i++ {
		tx, ok := d.s.h.Undo(d.s.m.Text(), d.s.sel)
		if !ok {
			return
		}
		if i > limit {
			d.t.Fatalf("%s ran more than %d undos", prefix, limit)
		}
		d.apply(tx, fmt.Sprintf("%s %d", prefix, i))
	}
}

func (d *hpMixedDriver) redoAll(prefix string, limit int) {
	for i := 0; ; i++ {
		tx, ok := d.s.h.Redo(d.s.m.Text(), d.s.sel)
		if !ok {
			return
		}
		if i > limit {
			d.t.Fatalf("%s ran more than %d redos", prefix, limit)
		}
		d.apply(tx, fmt.Sprintf("%s %d", prefix, i))
	}
}

// roundTripInvariants redoes to the tip, undoes everything and redoes
// everything again: the tip document must round-trip. One undo can drop
// several older events through lazy SkipHistory/Remote mapping, so the number
// of undos only has to stay within UndoDepth.
func (d *hpMixedDriver) roundTripInvariants() {
	d.redoAll("redo-to-tip", d.s.h.RedoDepth())
	if got := d.s.h.RedoDepth(); got != 0 {
		d.t.Fatalf("at tip: RedoDepth = %d, want 0", got)
	}
	tip := d.s.doc()
	depthBefore := d.s.h.UndoDepth()
	d.undoAll("undo-all", depthBefore)
	if got := d.s.h.UndoDepth(); got != 0 {
		d.t.Fatalf("after undo-all: UndoDepth = %d, want 0", got)
	}
	if tx, ok := d.s.h.Undo(d.s.m.Text(), d.s.sel); ok || tx != nil {
		d.t.Fatalf("after undo-all: Undo = (%v, %v), want (nil, false)", tx, ok)
	}
	d.redoAll("redo-all", d.s.h.RedoDepth())
	if got := d.s.h.RedoDepth(); got != 0 {
		d.t.Fatalf("after redo-all: RedoDepth = %d, want 0", got)
	}
	if tx, ok := d.s.h.Redo(d.s.m.Text(), d.s.sel); ok || tx != nil {
		d.t.Fatalf("after redo-all: Redo = (%v, %v), want (nil, false)", tx, ok)
	}
	if got := d.s.doc(); got != tip {
		d.t.Fatalf("after undo-all+redo-all: document = %q, want tip %q", got, tip)
	}
}

func hpRunSkipRemoteInvariants(t *testing.T, seed uint64, steps int) {
	t.Helper()
	d := newHPMixedDriver(t, seed, "héllo €😀\nsecond line\n", 0, false)
	for step := 0; step < steps; step++ {
		d.step(step)
	}
	d.roundTripInvariants()
}

// TestPropertyHistoryTrimmingOracle exercises the lazy branch trimming
// (MinDepth + 20 slack, CMH:221-226) with small depths: random non-joinable
// edits, selection events and undo/redo commands are compared with the
// snapshot oracle after every step, including UndoDepth/RedoDepth.
func TestPropertyHistoryTrimmingOracle(t *testing.T) {
	seeds := 20
	if raceEnabled {
		seeds = 4
	}
	for seed := uint64(1); seed <= uint64(seeds); seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			hpRunTrimmingOracle(t, seed, 120)
		})
	}
}

func hpRunTrimmingOracle(t *testing.T, seed uint64, steps int) {
	t.Helper()
	minDepth := 3 + int(seed%4)
	d := newHPOracleDriver(t, seed, 0x771ADD, hpModeTrimming, "", minDepth, 10*time.Millisecond)
	d.run(steps)
	if d.edits <= minDepth+hpTrimSlack {
		t.Fatalf("generator made %d edits, need more than MinDepth+%d to exercise trimming", d.edits, hpTrimSlack)
	}
	if got := d.s.h.UndoDepth(); got >= d.edits {
		t.Fatalf("UndoDepth = %d after %d edits, want trimming to keep it below the edit count", got, d.edits)
	}
}

// hpAttachSelections randomly attaches StartSelection and/or Selection to a
// change transaction. The selections are valid in the before and after
// documents respectively.
func hpAttachSelections(rng *rand.Rand, tx *Transaction, before *Text) {
	if tx.Changes == nil || tx.Changes.Empty() {
		return
	}
	afterLen := tx.Changes.NewLen()
	if rng.IntN(4) != 0 {
		sel := SingleSelection(rng.IntN(before.Len()+1), rng.IntN(before.Len()+1))
		if hpValidSelInDoc(before, sel) {
			tx.StartSelection = &sel
		}
	}
	if rng.IntN(2) == 0 {
		p := rng.IntN(afterLen + 1)
		sel := SingleSelection(p, p)
		// A cursor at a byte offset may be mid-rune; validate against the
		// result text built from the oracle on the caller side only when
		// non-empty. Conservatively use offset 0 or the end.
		if p == 0 || p == afterLen {
			tx.Selection = &sel
		}
	}
}

// hpValidSelInDoc reports whether sel positions lie on rune boundaries of txt.
func hpValidSelInDoc(txt *Text, sel Selection) bool {
	data := txt.Bytes()
	for _, r := range sel.Ranges() {
		for _, p := range []int{r.Anchor, r.Head} {
			if p < 0 || p > len(data) {
				return false
			}
			if p < len(data) && !isRuneStartAt(data, p) {
				return false
			}
		}
	}
	return true
}

// checkHistoryDepthInvariants asserts the ok-flag/depth correspondence.
func checkHistoryDepthInvariants(t *testing.T, s *cm6HistHarness, label string) {
	t.Helper()
	cur := s.m.Text()
	ud, rd := s.h.UndoDepth(), s.h.RedoDepth()
	if ud < 0 || rd < 0 {
		t.Fatalf("%s: negative depths UndoDepth=%d RedoDepth=%d", label, ud, rd)
	}
	if tx, ok := s.h.Undo(cur, s.sel); ok != (ud > 0) {
		t.Fatalf("%s: Undo ok = %v with UndoDepth %d", label, ok, ud)
	} else if ok && (tx == nil || tx.BaseVersion != cur.Version() || tx.UserEvent != "undo") {
		t.Fatalf("%s: bad Undo transaction %+v", label, tx)
	}
	if tx, ok := s.h.Redo(cur, s.sel); ok != (rd > 0) {
		t.Fatalf("%s: Redo ok = %v with RedoDepth %d", label, ok, rd)
	} else if ok && (tx == nil || tx.BaseVersion != cur.Version() || tx.UserEvent != "redo") {
		t.Fatalf("%s: bad Redo transaction %+v", label, tx)
	}
}

// hpCheckForgedUndo applies a transaction whose UserEvent claims "undo" or
// "redo" through a normal edit path and verifies it is recorded as a normal
// edit: the undo depth grows by one (the event is non-joinable) and the redo
// branch is cleared.
func hpCheckForgedUndo(t *testing.T, rng *rand.Rand, s *cm6HistHarness,
	apply func(*Transaction, string), tm time.Time, label string) {
	t.Helper()
	edit := hpRandomEdit(rng, s.doc())
	cur := s.m.Text()
	beforeDone := s.h.UndoDepth()
	ue := []string{"undo", "redo"}[rng.IntN(2)]
	tx := &Transaction{
		Changes:   NewChangeSet(cur, ChangeSpec{From: edit.from, To: edit.to, Insert: []byte(edit.insert)}),
		UserEvent: ue,
		Time:      tm,
	}
	apply(tx, label+":forged "+ue)
	if got := s.h.UndoDepth(); got != beforeDone+1 {
		t.Fatalf("%s: forged %q: UndoDepth = %d, want %d", label, ue, got, beforeDone+1)
	}
	if got := s.h.RedoDepth(); got != 0 {
		t.Fatalf("%s: forged %q: RedoDepth = %d, want 0", label, ue, got)
	}
}

// hpCheckStaleBaseVersion verifies that a stale transaction is rejected with
// ErrStaleVersion and leaves the document and history untouched.
func hpCheckStaleBaseVersion(t *testing.T, rng *rand.Rand, s *cm6HistHarness, tm time.Time, label string) {
	t.Helper()
	edit := hpRandomEdit(rng, s.doc())
	cur := s.m.Text()
	ud, rd := s.h.UndoDepth(), s.h.RedoDepth()
	tx := &Transaction{
		Changes:     NewChangeSet(cur, ChangeSpec{From: edit.from, To: edit.to, Insert: []byte(edit.insert)}),
		BaseVersion: cur.Version() + 1000,
		UserEvent:   "input.type",
		Time:        tm,
	}
	if _, err := s.m.Apply(tx); !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("%s: stale Apply error = %v, want ErrStaleVersion", label, err)
	}
	if s.h.UndoDepth() != ud || s.h.RedoDepth() != rd {
		t.Fatalf("%s: stale Apply changed depths to %d/%d, want %d/%d",
			label, s.h.UndoDepth(), s.h.RedoDepth(), ud, rd)
	}
}

// FuzzHistory drives random edit, skip, remote, isolate, selection and history
// command sequences from fuzz input seeded multi-byte text, asserting the
// independent byte oracle, selection validity, depth invariants, the forged
// origin and stale BaseVersion rules, and that undo-all followed by redo-all
// restores the final document.
func FuzzHistory(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("hello"))
	f.Add([]byte("aé€😀\nline\n"))
	f.Add([]byte("a\r\nb\rc\n"))
	f.Add([]byte("\xEF\xBB\xBFhéllo €😀\r\n"))
	f.Add([]byte("日本語 é \U0001F680\n"))
	f.Add([]byte("0123456789"))
	f.Add([]byte{0xFF}) // invalid UTF-8 is skipped
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 2048 {
			return
		}
		if !utf8.Valid(raw) {
			return
		}
		hpRunFuzzHistory(t, raw)
	})
}

var hpFuzzTokens = []string{"a", "é", "€😀", "\r\n", "\r", "\n", "xy\r\nz", "日本語"}

func hpRandomFuzzEdit(rng *rand.Rand, doc string) hpEdit {
	bounds := runeBoundaries(doc)
	a := bounds[rng.IntN(len(bounds))]
	b := bounds[rng.IntN(len(bounds))]
	if a > b {
		a, b = b, a
	}
	switch rng.IntN(4) {
	case 0:
		return hpEdit{from: a, to: a, insert: hpFuzzTokens[rng.IntN(len(hpFuzzTokens))]}
	case 1:
		if a == b {
			return hpEdit{from: a, to: a, insert: hpFuzzTokens[rng.IntN(len(hpFuzzTokens))]}
		}
		return hpEdit{from: a, to: b}
	case 2:
		return hpEdit{from: a, to: b, insert: hpFuzzTokens[rng.IntN(len(hpFuzzTokens))]}
	default:
		return hpEdit{from: a, to: b, insert: "Z"}
	}
}

// hpCheckStaleOrigin builds an undo transaction, applies a selection-only
// transaction (which keeps the version), then applies the undo transaction:
// its origin no longer matches the current history state, so it must be
// treated as a normal edit — the inverse change is recorded as a new undo
// event, the redo branch is cleared and no event is silently dropped.
func hpCheckStaleOrigin(t *testing.T, rng *rand.Rand, s *cm6HistHarness,
	apply func(*Transaction, string), tm time.Time, label string) {
	t.Helper()
	if s.h.UndoDepth() == 0 {
		return
	}
	cur := s.m.Text()
	tx, ok := s.h.Undo(cur, s.sel)
	if !ok || tx == nil {
		t.Fatalf("%s: Undo on non-empty history = (%v, %v)", label, tx, ok)
	}
	if tx.Changes == nil || tx.Changes.Empty() {
		return
	}
	ud := s.h.UndoDepth()
	newSel := hpRandomSelection(rng, s.doc())
	pre := s.sel
	// UserEvent "" guarantees the selection transaction records an event and
	// installs a new history state, making the origin stale.
	if _, err := s.m.Apply(&Transaction{
		Selection:      &newSel,
		StartSelection: &pre,
		UserEvent:      "",
		BaseVersion:    cur.Version(),
		Time:           tm,
	}); err != nil {
		t.Fatalf("%s: selection Apply: %v", label, err)
	}
	s.sel = newSel
	if s.m.Text().Version() != cur.Version() {
		t.Fatalf("%s: selection-only transaction changed the version", label)
	}
	apply(tx, label+":stale origin")
	if got := s.h.UndoDepth(); got != ud+1 {
		t.Fatalf("%s: stale origin UndoDepth = %d, want %d", label, got, ud+1)
	}
	if got := s.h.RedoDepth(); got != 0 {
		t.Fatalf("%s: stale origin RedoDepth = %d, want 0", label, got)
	}
}

func hpRunFuzzHistory(t *testing.T, raw []byte) {
	t.Helper()
	wantDoc, _ := oracleLoad(raw)
	d := newHPMixedDriver(t, fnv64(raw), wantDoc, 2048, true)
	for step := 0; step < 25; step++ {
		d.step(step)
	}
	d.roundTripInvariants()
}

// TestPropertyHistoryOracleSelfCheck verifies the oracle's own mapping helper
// against CM6 MapPos on a small set of hand-computed cases, so a bug in the
// oracle cannot mask a History bug.
func TestPropertyHistoryOracleSelfCheck(t *testing.T) {
	text := NewText([]byte("abcdef"))
	cs := NewChangeSet(text, ChangeSpec{From: 2, To: 4, Insert: []byte("XY")})
	cd := cs.Desc()
	for _, tc := range []struct {
		pos, assoc, want int
	}{
		{0, 0, 0},
		{2, -1, 2},
		{2, 1, 2},
		{3, -1, 2},
		{3, 1, 4},
		{4, -1, 4},
		{4, 1, 4},
		{6, -1, 6},
	} {
		if got := hpMapPos(tc.pos, 2, 4, 2, tc.assoc); got != tc.want {
			t.Fatalf("hpMapPos(%d, assoc %d) = %d, want %d", tc.pos, tc.assoc, got, tc.want)
		}
		if tc.assoc != 0 {
			if got := cd.MapPos(tc.pos, tc.assoc); got != tc.want {
				t.Fatalf("ChangeDesc.MapPos(%d, assoc %d) = %d, oracle %d", tc.pos, tc.assoc, got, tc.want)
			}
		}
	}
	if got := hpSplice("abcdef", hpEdit{from: 2, to: 4, insert: "X\r\nY"}); got != "abX\nYef" {
		t.Fatalf("hpSplice CRLF normalisation = %q, want %q", got, "abX\nYef")
	}
}
