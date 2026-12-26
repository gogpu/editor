package document

import (
	"strings"
	"sync"
	"time"
)

const (
	defaultHistoryMinDepth   = 100
	defaultHistoryGroupDelay = 500 * time.Millisecond
	// historyTrimSlack is the number of events a branch may exceed MinDepth
	// before it is trimmed (CMH:221-226).
	historyTrimSlack = 20
	// maxSelectionsPerEvent caps the selections recorded after one event
	// (CMH:251, :258).
	maxSelectionsPerEvent = 200

	userEventInputType  = "input.type"
	userEventDelete     = "delete"
	userEventSelect     = "select"
	userEventSelectUndo = "select.undo"
	userEventSelectRedo = "select.redo"
	userEventCompose    = "input.type.compose"
	userEventUndo       = "undo"
	userEventRedo       = "redo"
)

// HistoryConfig configures a History (codemirror/commands src/history.ts:23-48,
// commit 6f83cb9). The zero value selects the defaults: MinDepth 0 → 100 and
// NewGroupDelay 0 → 500 ms. Negative values panic in NewHistory. An actual
// zero depth or delay and disabling History are not supported (an explicit
// limitation of this API; additive later if a real need appears).
type HistoryConfig struct {
	// MinDepth is the minimum number of undo events kept per branch; 0 selects
	// 100. A branch is trimmed lazily when it would exceed MinDepth + 20
	// events (CMH:221-226).
	MinDepth int
	// NewGroupDelay is the largest gap between the last recorded change or
	// selection event and the next transaction for which the next change may
	// still join the previous undo event (a sliding window; skipped or remote
	// transactions and coalesced selections do not advance it, Isolate resets
	// it); 0 selects 500 ms. Negative values panic in NewHistory.
	NewGroupDelay time.Duration
	// JoinToEvent decides whether a change that is close enough in time joins
	// the previous undo event instead of the default adjacency test
	// (CMH:228-238). It receives a copy of the applied transaction (by value,
	// like Model.Subscribe subscribers) and whether the changes are adjacent;
	// nil means "join when adjacent".
	//
	// The history does not hold its mutex while calling it, so the predicate
	// must be deterministic, side-effect-free and non-reentrant: it must not
	// call History methods or Model.Apply, and it must not block.
	JoinToEvent func(tx Transaction, adjacent bool) bool
}

// History records undoable events for the transactions applied to one Model
// with CodeMirror 6 history semantics (codemirror/commands src/history.ts,
// commit 6f83cb9): changes are grouped by a sliding time window, adjacency
// and the user event; SkipHistory and Remote changes are mapped into the
// recorded events lazily; selection changes are recorded as selection events
// (CMH:55-82, :319-353).
//
// Undo, Redo, UndoSelection and RedoSelection are pure: they build the
// transaction to apply and change nothing. The history moves only when that
// transaction is applied to the Model the History is attached to and observed
// through Attach, so a failed Apply loses no event and a transaction with a
// forged UserEvent "undo" is recorded as a normal edit (CMH:58-65).
//
// A History is safe for concurrent use: Apply has a single logical writer as
// Model requires, notifications run outside the Model lock, and Undo, Redo,
// UndoSelection, RedoSelection, UndoDepth and RedoDepth may be called from any
// goroutine.
//
// Attach must be registered before any subscriber that issues history commands
// (Undo, Redo, UndoSelection, RedoSelection) from its callback: subscribers run
// in registration order, so a command issued by an earlier subscriber is
// computed on the pre-transaction history state, its origin is stale once the
// current transaction is observed, and the resulting Apply is treated as an
// ordinary edit — it clears redo and records an event, nothing is lost.
//
// The zero History value is not usable: create a History with NewHistory.
type History struct {
	minDepth      int
	newGroupDelay time.Duration
	joinToEvent   func(tx Transaction, adjacent bool) bool

	mu       sync.Mutex
	state    *historyState
	attached bool
	attachID uint64
}

// NewHistory creates a History with the given configuration. It panics when
// MinDepth or NewGroupDelay is negative (programmer error).
func NewHistory(cfg HistoryConfig) *History {
	if cfg.MinDepth < 0 {
		panic("document: negative history min depth")
	}
	if cfg.NewGroupDelay < 0 {
		panic("document: negative history group delay")
	}
	h := &History{
		minDepth:      cfg.MinDepth,
		newGroupDelay: cfg.NewGroupDelay,
		joinToEvent:   cfg.JoinToEvent,
		state:         &historyState{},
	}
	if h.minDepth == 0 {
		h.minDepth = defaultHistoryMinDepth
	}
	if h.newGroupDelay == 0 {
		h.newGroupDelay = defaultHistoryGroupDelay
	}
	if h.joinToEvent == nil {
		h.joinToEvent = adjacentJoin
	}
	return h
}

// adjacentJoin is the default JoinToEvent predicate (CMH:41).
func adjacentJoin(_ Transaction, adjacent bool) bool {
	return adjacent
}

// Attach subscribes the history to m: like CM6's history StateField it sees
// every transaction applied to m (CMH:55-82), so SkipHistory, remote and
// selection-only transactions are observed too. It returns a detach function
// that unsubscribes; the function is idempotent.
//
// There is one History per Model (ADR-001 v2.3 "History"): Attach panics when
// m is nil or when the History is already attached (concurrent Attach calls
// are serialized by the History mutex and the second panics). Attaching starts
// a new history — events recorded before a detach refer to a document this
// model may never have had, so they are discarded. Attach must be registered
// before any subscriber that issues history commands from its callback; see
// History.
func (h *History) Attach(m *Model) (detach func()) {
	if m == nil {
		panic("document: nil model")
	}
	h.mu.Lock()
	if h.attached {
		h.mu.Unlock()
		panic("document: history already attached")
	}
	h.attached = true
	h.attachID++
	id := h.attachID
	h.state = &historyState{}
	h.mu.Unlock()

	unsubscribe := m.Subscribe(func(prev, _ *Text, tx Transaction) {
		h.observe(id, prev, tx)
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			unsubscribe()
			h.mu.Lock()
			if h.attachID == id {
				h.attached = false
			}
			h.mu.Unlock()
		})
	}
}

// observe applies one notification of the attached model to the history. The
// new state is computed outside the mutex because JoinToEvent is user code;
// it is committed only when the state and attachment it was computed from are
// still current (CMH:55-82).
func (h *History) observe(id uint64, prev *Text, tx Transaction) {
	for {
		h.mu.Lock()
		if !h.currentLocked(id) {
			h.mu.Unlock()
			return
		}
		st := h.state
		h.mu.Unlock()

		next := h.apply(st, prev, tx)

		h.mu.Lock()
		if !h.currentLocked(id) {
			h.mu.Unlock()
			return
		}
		if h.state == st {
			h.state = next
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
	}
}

// currentLocked reports whether id still names the active attachment.
func (h *History) currentLocked(id uint64) bool {
	return h.attached && h.attachID == id
}

// apply returns the history state after tx, leaving st unchanged
// (CMH:55-82). It never mutates st or any slice it shares with older states.
func (h *History) apply(st *historyState, prev *Text, tx Transaction) *historyState {
	if tx.origin != nil && tx.origin.state == st {
		return h.applyOrigin(st, prev, tx, tx.origin)
	}
	if tx.Isolate == IsolateFull || tx.Isolate == IsolateBefore {
		st = st.isolate()
	}
	if tx.SkipHistory || tx.Remote {
		if hasChanges(tx.Changes) {
			return st.addMapping(tx.Changes.Desc())
		}
		return st
	}
	if event := newHistEvent(&tx, prev, nil); event != nil {
		st = h.addChanges(st, &tx, *event)
	} else if tx.Selection != nil && tx.StartSelection != nil {
		st = st.addSelection(*tx.StartSelection, tx.Time, tx.UserEvent, h.newGroupDelay)
	}
	if tx.Isolate == IsolateFull || tx.Isolate == IsolateAfter {
		st = st.isolate()
	}
	return st
}

// applyOrigin folds a transaction produced by Undo, Redo, UndoSelection or
// RedoSelection into the opposite branch and installs the recorded rest of
// the branch the transaction came from (CMH:58-66).
func (h *History) applyOrigin(st *historyState, prev *Text, tx Transaction, origin *histOrigin) *historyState {
	item := newHistEvent(&tx, prev, &origin.selection)
	other := st.done
	if origin.side == sideDone {
		other = st.undone
	}
	if item != nil {
		other = updateBranch(other, len(other), h.minDepth, *item)
	} else if tx.StartSelection != nil {
		other = addSelectionToBranch(other, *tx.StartSelection)
	}
	if origin.side == sideDone {
		return &historyState{done: origin.rest, undone: other}
	}
	return &historyState{done: other, undone: origin.rest}
}

// addChanges records a change event, joining the previous undo event when the
// grouping conditions hold (CMH:319-337).
func (h *History) addChanges(st *historyState, tx *Transaction, event histEvent) *historyState {
	done := st.done
	if len(done) > 0 && h.joins(done[len(done)-1], st, tx, event) {
		last := done[len(done)-1]
		joined := histEvent{
			changes:        event.changes.Compose(last.changes),
			mapped:         last.mapped,
			startSelection: last.startSelection,
		}
		done = updateBranch(done, len(done)-1, h.minDepth, joined)
		return &historyState{done: done, prevTime: tx.Time, prevUserEvent: tx.UserEvent}
	}
	done = updateBranch(done, len(done), h.minDepth, event)
	return &historyState{done: done, prevTime: tx.Time, prevUserEvent: tx.UserEvent}
}

// joins reports whether event joins last (CMH:322-328).
func (h *History) joins(last histEvent, st *historyState, tx *Transaction, event histEvent) bool {
	if last.changes == nil || last.changes.Empty() {
		return false
	}
	if tx.UserEvent != "" && !joinableUserEvent(tx.UserEvent) {
		return false
	}
	join := false
	if len(last.selectionsAfter) == 0 && tx.Time.Sub(st.prevTime) < h.newGroupDelay {
		adjacent := changesAdjacent(last.changes.Desc(), event.changes.Desc())
		join = h.joinToEvent(*tx, adjacent)
	}
	// A compose event (but not compose.start) always joins the previous one.
	if !join && tx.UserEvent == userEventCompose {
		join = true
	}
	return join
}

// joinableUserEvent reports whether event matches CM6's joinable user event
// pattern ^(input\.type|delete)($|\.) (CMH:307).
func joinableUserEvent(event string) bool {
	return isUserEventPrefix(event, userEventInputType) || isUserEventPrefix(event, userEventDelete)
}

// selectUserEvent reports whether event matches ^select($|\.) (CMH:343).
func selectUserEvent(event string) bool {
	return isUserEventPrefix(event, userEventSelect)
}

// isUserEventPrefix reports whether event equals prefix or continues it with
// a dot.
func isUserEventPrefix(event, prefix string) bool {
	if event == prefix {
		return true
	}
	return strings.HasPrefix(event, prefix) && len(event) > len(prefix) && event[len(prefix)] == '.'
}

// changesAdjacent reports whether a change of b touches a change of a, where
// a's old ranges and b's new ranges name the same document (CMH:228-238).
func changesAdjacent(a, b *ChangeDesc) bool {
	var ranges []int
	for r := range a.ChangedRanges(false) {
		ranges = append(ranges, r.FromA, r.ToA)
	}
	for r := range b.ChangedRanges(false) {
		for i := 0; i < len(ranges); i += 2 {
			if r.ToB >= ranges[i] && r.FromB <= ranges[i+1] {
				return true
			}
		}
	}
	return false
}

// histEvent is one undo history event (CM6 HistEvent, CMH:158-176): the
// inverse of the recorded changes, the accumulated mapping of skipped or remote
// changes that must be applied to older events, the selection before the event
// and the selections recorded after it. An event with nil changes is a
// selection-only event (CMH:214-216).
type histEvent struct {
	changes         *ChangeSet
	mapped          *ChangeDesc
	startSelection  *Selection
	selectionsAfter []Selection
}

// historyState is an immutable snapshot of both branches and the grouping
// window state (CM6 HistoryState, CMH:309-385). Every update returns a new
// snapshot; slices are never modified after a state references them.
type historyState struct {
	done          []histEvent
	undone        []histEvent
	prevTime      time.Time
	prevUserEvent string
}

// branchSide names an undo branch (CM6 BranchName, CMH:5).
type branchSide uint8

const (
	sideDone branchSide = iota
	sideUndone
)

// newHistEvent builds the event for tx against prev, or nil when tx has no
// changes (CM6 HistEvent.fromTransaction, CMH:204-212). override replaces the
// start selection (CM6's fromHistory selection).
func newHistEvent(tx *Transaction, prev *Text, override *Selection) *histEvent {
	if !hasChanges(tx.Changes) {
		return nil
	}
	start := override
	if start == nil {
		start = tx.StartSelection
	}
	return &histEvent{
		changes:        tx.Changes.Invert(prev),
		startSelection: selectionPtrOrNil(start),
	}
}

// isolate resets the grouping window and user event while keeping the branches
// (CMH:315-317).
func (st *historyState) isolate() *historyState {
	if st.prevTime.IsZero() {
		return st
	}
	return &historyState{done: st.done, undone: st.undone}
}

// addSelection records a selection-only transaction (CMH:339-347).
func (st *historyState) addSelection(selection Selection, tm time.Time, userEvent string, delay time.Duration) *historyState {
	var after []Selection
	if len(st.done) > 0 {
		after = st.done[len(st.done)-1].selectionsAfter
	}
	if len(after) > 0 && tm.Sub(st.prevTime) < delay && userEvent != "" &&
		userEvent == st.prevUserEvent && selectUserEvent(userEvent) &&
		selectionEqualShape(after[len(after)-1], selection) {
		return st
	}
	return &historyState{
		done:          addSelectionToBranch(st.done, selection),
		undone:        st.undone,
		prevTime:      tm,
		prevUserEvent: userEvent,
	}
}

// addMapping folds a skipped or remote change into both branches
// (CMH:349-353).
func (st *historyState) addMapping(mapping *ChangeDesc) *historyState {
	return &historyState{
		done:          addMappingToBranch(st.done, mapping),
		undone:        addMappingToBranch(st.undone, mapping),
		prevTime:      st.prevTime,
		prevUserEvent: st.prevUserEvent,
	}
}

// updateBranch replaces or appends the event at index to and trims the branch
// lazily when it would exceed maxLen + 20 (CMH:221-226).
func updateBranch(branch []histEvent, to, maxLen int, newEvent histEvent) []histEvent {
	start := 0
	if int64(to)+1 > int64(maxLen)+historyTrimSlack {
		start = to - maxLen - 1
	}
	n := to - start
	out := make([]histEvent, n, n+1)
	copy(out, branch[start:to])
	return append(out, newEvent)
}

// addSelectionToBranch appends a selection to the top event, creating a
// selection-only event when the branch is empty (CMH:253-263). It returns the
// branch unchanged when the selection repeats the last recorded one.
func addSelectionToBranch(branch []histEvent, selection Selection) []histEvent {
	if len(branch) == 0 {
		return []histEvent{{selectionsAfter: []Selection{selection}}}
	}
	last := branch[len(branch)-1]
	kept := last.selectionsAfter
	if len(kept) > maxSelectionsPerEvent-1 {
		kept = kept[len(kept)-(maxSelectionsPerEvent-1):]
	}
	if len(kept) > 0 && selectionEqual(kept[len(kept)-1], selection) {
		return branch
	}
	after := make([]Selection, len(kept)+1)
	copy(after, kept)
	after[len(kept)] = selection
	out := make([]histEvent, len(branch))
	copy(out, branch)
	last.selectionsAfter = after
	out[len(out)-1] = last
	return out
}

// addMappingToBranch maps the branch through mapping, dropping events whose
// changes are mapped away and carrying their selections to the next surviving
// event (CMH:276-292).
func addMappingToBranch(branch []histEvent, mapping *ChangeDesc) []histEvent {
	length := len(branch)
	var selections []Selection
	for length > 0 {
		event := mapEvent(branch[length-1], mapping, selections)
		if event.changes != nil && !event.changes.Empty() {
			result := make([]histEvent, length)
			copy(result, branch[:length-1])
			result[length-1] = event
			return result
		}
		mapping = event.mapped
		length--
		selections = event.selectionsAfter
	}
	if len(selections) > 0 {
		return []histEvent{{selectionsAfter: selections}}
	}
	return nil
}

// mapEvent maps one event and the selections it carries through mapping
// (CMH:294-305). extraSelections are the already mapped selections of dropped
// events below it.
func mapEvent(event histEvent, mapping *ChangeDesc, extraSelections []Selection) histEvent {
	var selections []Selection
	if len(event.selectionsAfter) > 0 {
		selections = make([]Selection, 0, len(event.selectionsAfter)+len(extraSelections))
		for _, s := range event.selectionsAfter {
			selections = append(selections, mapSelectionAssoc(s, mapping, -1))
		}
		selections = append(selections, extraSelections...)
	} else {
		selections = extraSelections
	}
	if event.changes == nil {
		return histEvent{selectionsAfter: selections}
	}
	mappedChanges := event.changes.Map(mapping, false)
	before := mapping.MapDesc(event.changes.Desc(), true)
	fullMapping := before
	if event.mapped != nil {
		fullMapping = event.mapped.ComposeDesc(before)
	}
	var start *Selection
	if event.startSelection != nil {
		mapped := mapSelectionAssoc(*event.startSelection, before, -1)
		start = &mapped
	}
	return histEvent{
		changes:         mappedChanges,
		mapped:          fullMapping,
		startSelection:  start,
		selectionsAfter: selections,
	}
}

// popSelection removes the most recent selection from the top event
// (CMH:266-271).
func popSelection(branch []histEvent) []histEvent {
	out := make([]histEvent, len(branch))
	copy(out, branch)
	last := out[len(out)-1]
	last.selectionsAfter = last.selectionsAfter[:len(last.selectionsAfter)-1]
	out[len(out)-1] = last
	return out
}

// branchDepth counts undoable change events, skipping a leading selection-only
// event (CMH:142-149).
func branchDepth(branch []histEvent) int {
	if len(branch) == 0 {
		return 0
	}
	if branch[0].changes == nil {
		return len(branch) - 1
	}
	return len(branch)
}

// Undo builds, without changing the history or the document, the transaction
// that undoes the most recent undoable event (CMH:355-382). It returns ok ==
// false when there is nothing to undo.
//
// sel is the issuing view's current selection in cur; it becomes the
// transaction's StartSelection (the selection to restore if the undo is
// itself undone) and is used when the event carries no start selection. The
// transaction's Selection is the event's startSelection, or nil when the event
// has none so each view maps its own. The transaction has UserEvent "undo" and
// BaseVersion cur.Version(); it carries an unexported origin naming the
// remaining branch, and the history moves only when the transaction is applied
// to the attached Model and observed.
//
// It panics when cur is nil or sel is not a valid selection of cur.
func (h *History) Undo(cur *Text, sel Selection) (tx *Transaction, ok bool) {
	return h.pop(sideDone, cur, sel, false)
}

// Redo builds the transaction that redoes the most recent undone event,
// mirroring Undo (CMH:355-382). The transaction has UserEvent "redo".
// It panics when cur is nil or sel is not a valid selection of cur.
func (h *History) Redo(cur *Text, sel Selection) (tx *Transaction, ok bool) {
	return h.pop(sideUndone, cur, sel, false)
}

// UndoSelection mirrors CodeMirror 6's undoSelection command (CMH:136-140):
// when the most recent undoable event has a recorded selection after it, it
// builds a selection-only transaction restoring that selection to the other
// branch (UserEvent "select.undo"); otherwise it behaves like Undo. Nothing is
// applied until the transaction is applied to the Model.
// It panics when cur is nil or sel is not a valid selection of cur.
func (h *History) UndoSelection(cur *Text, sel Selection) (*Transaction, bool) {
	return h.pop(sideDone, cur, sel, true)
}

// RedoSelection mirrors CodeMirror 6's redoSelection command (CMH:136-140) on
// the redo branch (UserEvent "select.redo" for a selection-only transaction,
// "redo" for a change). Nothing is applied until the transaction is applied to
// the Model.
// It panics when cur is nil or sel is not a valid selection of cur.
func (h *History) RedoSelection(cur *Text, sel Selection) (*Transaction, bool) {
	return h.pop(sideUndone, cur, sel, true)
}

// pop implements Undo, Redo, UndoSelection and RedoSelection (CMH:355-382).
func (h *History) pop(side branchSide, cur *Text, sel Selection, onlySelection bool) (*Transaction, bool) {
	if cur == nil {
		panic("document: nil text")
	}
	if err := validateSelection(&sel, cur, "selection"); err != nil {
		panic(err.Error())
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	st := h.state
	branch := st.done
	if side == sideUndone {
		branch = st.undone
	}
	if len(branch) == 0 {
		return nil, false
	}
	event := branch[len(branch)-1]
	originSelection := redoSelection(event, sel)
	if onlySelection && len(event.selectionsAfter) > 0 {
		rest := popSelection(branch)
		restore := event.selectionsAfter[len(event.selectionsAfter)-1]
		return &Transaction{
			Selection:      selectionPtrOrNil(&restore),
			StartSelection: selectionPtrOrNil(&sel),
			BaseVersion:    cur.Version(),
			UserEvent:      selectionUserEvent(side),
			origin: &histOrigin{
				state:     st,
				side:      side,
				rest:      rest,
				selection: originSelection,
			},
		}, true
	}
	if event.changes == nil {
		return nil, false
	}
	var rest []histEvent
	if len(branch) > 1 {
		rest = branch[:len(branch)-1]
	}
	if event.mapped != nil {
		rest = addMappingToBranch(rest, event.mapped)
	}
	return &Transaction{
		Changes:        event.changes,
		Selection:      selectionPtrOrNil(event.startSelection),
		StartSelection: selectionPtrOrNil(&sel),
		BaseVersion:    cur.Version(),
		UserEvent:      changeUserEvent(side),
		origin: &histOrigin{
			state:     st,
			side:      side,
			rest:      rest,
			selection: originSelection,
		},
	}, true
}

// redoSelection is the selection that undoing or redoing this event restores
// to the other branch: the first selection recorded after the event, else the
// event's start selection mapped forward through its changes with assoc 1,
// else the current selection (CMH:358-359).
func redoSelection(event histEvent, sel Selection) Selection {
	if len(event.selectionsAfter) > 0 {
		return event.selectionsAfter[0]
	}
	if event.startSelection != nil && event.changes != nil {
		return mapSelectionAssoc(*event.startSelection, event.changes.InvertedDesc(), 1)
	}
	return sel
}

// changeUserEvent returns the user event for a change undo or redo
// (CMH:378).
func changeUserEvent(side branchSide) string {
	if side == sideDone {
		return userEventUndo
	}
	return userEventRedo
}

// selectionUserEvent returns the user event for a selection-only undo or redo
// (CMH:364).
func selectionUserEvent(side branchSide) string {
	if side == sideDone {
		return userEventSelectUndo
	}
	return userEventSelectRedo
}

// UndoDepth returns the number of undoable change events in the undo branch
// (CMH:142-149). A leading selection-only event does not count.
func (h *History) UndoDepth() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return branchDepth(h.state.done)
}

// RedoDepth returns the number of redoable change events in the redo branch
// (CMH:142-149). A leading selection-only event does not count.
func (h *History) RedoDepth() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return branchDepth(h.state.undone)
}

// mapSelectionAssoc maps every range of s through cd, mapping empty ranges
// with the given assoc exactly as CM6's EditorSelection.map(change, assoc)
// does: it ignores the cursor's own assoc for the position (History calls it
// with 1 when deriving the redo selection and with -1 while mapping events).
func mapSelectionAssoc(s Selection, cd *ChangeDesc, assoc int) Selection {
	if cd.Empty() {
		return s
	}
	ranges := s.Ranges()
	mapped := make([]SelectionRange, len(ranges))
	for i, r := range ranges {
		if r.Empty() {
			p := cd.MapPos(r.From(), assoc)
			mapped[i] = SelectionRange{Anchor: p, Head: p, Assoc: r.Assoc}
			continue
		}
		mapped[i] = r.Map(cd)
	}
	return NewSelection(mapped, s.MainIndex())
}

// selectionEqual compares two selections by range positions and main index,
// ignoring cursor assoc (CM6 EditorSelection.eq, selection.ts:132-138).
func selectionEqual(a, b Selection) bool {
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

// selectionEqualShape reports whether a and b have the same range count and
// the same emptiness per range (CMH:240-243).
func selectionEqualShape(a, b Selection) bool {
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

// selectionPtrOrNil returns a copy of s, or nil when s is nil.
func selectionPtrOrNil(s *Selection) *Selection {
	if s == nil {
		return nil
	}
	copied := *s
	return &copied
}
