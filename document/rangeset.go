package document

import (
	"fmt"
	"iter"
	"math"
	"slices"
)

// rangeChunkSize is the maximum number of ranges stored in a single chunk
// (codemirror/state src/rangeset.ts:97, commit 821d9b7).
const rangeChunkSize = 250

// rangeSideMin and rangeSideMax are the side bounds of an unbounded findIndex
// search (the Go spelling of CM6's -Far / Far). Sides are compared in int64 so
// every user-supplied side compares correctly without a finite sentinel
// (codemirror/state src/rangeset.ts:99, commit 821d9b7).
const (
	rangeSideMin int64 = math.MinInt64
	rangeSideMax int64 = math.MaxInt64
)

// RangeValue is the constraint for values stored in a RangeSet. A value
// carries its ordering sides, whether it is a point range and how an empty
// range maps through changes (codemirror/state src/rangeset.ts:5-32, commit
// 821d9b7). Equal compares two values of the same type; mixed decorations are
// a RangeSet over an interface value type.
type RangeValue[T any] interface {
	// RangeSpec returns the value's ordering and mapping specification.
	RangeSpec() RangeSpec
	// Equal reports whether other is equal to the receiver.
	Equal(other T) bool
}

// RangeSpec describes how a range value is ordered at equal positions and how
// it maps through changes.
//
// StartSide and EndSide order ranges that start or end at the same position;
// they are also the association bias used when mapping. Point marks a point
// range: it is meaningful when empty and, when non-empty, atomic and
// shadowing ranges inside it. MapMode selects how an empty range maps
// (CM6 RangeValue default MapTrackDel).
type RangeSpec struct {
	StartSide int
	EndSide   int
	Point     bool
	MapMode   MapMode
}

// Range is one range of a RangeSet: the interval [From, To] associated with a
// value. Multiple ranges may carry the same or overlapping positions; ranges
// from the same layer never overlap and spring to the next layer instead.
type Range[T any] struct {
	From  int
	To    int
	Value T
}

// rangeChunk is an immutable chunk of at most rangeChunkSize ranges. The
// from and to slices hold positions relative to the chunk start, so a chunk
// can be shared by range sets at different positions
// (codemirror/state src/rangeset.ts:102-112, commit 821d9b7).
type rangeChunk[T RangeValue[T]] struct {
	from     []int
	to       []int
	value    []T
	maxPoint int
}

// length returns the chunk length, i.e. the last relative end position.
func (c *rangeChunk[T]) length() int {
	return c.to[len(c.to)-1]
}

// findIndex returns the first index at or after startAt whose position (from
// when end is false, to when end is true) is past pos, breaking ties by the
// range's endSide or startSide against side (codemirror/state
// src/rangeset.ts:116-126, commit 821d9b7). The side bound is int64 so
// unbounded searches need no finite sentinel and any int side is comparable.
func (c *rangeChunk[T]) findIndex(pos int, side int64, end bool, startAt int) int {
	arr := c.from
	if end {
		arr = c.to
	}
	lo, hi := startAt, len(arr)
	for {
		if lo == hi {
			return lo
		}
		mid := (lo + hi) >> 1
		diff := cmpInt(arr[mid], pos)
		if diff == 0 {
			spec := c.value[mid].RangeSpec()
			if end {
				diff = cmpInt64(int64(spec.EndSide), side)
			} else {
				diff = cmpInt64(int64(spec.StartSide), side)
			}
		}
		if mid == lo {
			if diff >= 0 {
				return lo
			}
			return hi
		}
		if diff >= 0 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
}

// cmpInt64 compares two int64 values.
func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// between yields the ranges whose interval intersects [from, to] (relative to
// the chunk, offset is added to absolute positions). It returns false when
// yield stopped iteration (codemirror/state src/rangeset.ts:128-131, commit
// 821d9b7).
func (c *rangeChunk[T]) between(offset, from, to int, yield func(Range[T]) bool) bool {
	i := c.findIndex(from, rangeSideMin, true, 0)
	e := c.findIndex(to, rangeSideMax, false, i)
	for ; i < e; i++ {
		r := Range[T]{From: c.from[i] + offset, To: c.to[i] + offset, Value: c.value[i]}
		if !yield(r) {
			return false
		}
	}
	return true
}

// map maps every range in the chunk through changes, returning the new chunk
// (nil when every range was dropped) and the new absolute chunk position
// (-1 when nil) (codemirror/state src/rangeset.ts:133-158, commit 821d9b7).
func (c *rangeChunk[T]) mapThrough(offset int, changes *ChangeDesc) (*rangeChunk[T], int) {
	value := make([]T, 0, len(c.value))
	from := make([]int, 0, len(c.value))
	to := make([]int, 0, len(c.value))
	newPos, maxPoint := -1, -1
	for i := range c.value {
		val := c.value[i]
		spec := val.RangeSpec()
		curFrom, curTo := c.from[i]+offset, c.to[i]+offset
		newFrom, newTo, ok := mapChunkRange(curFrom, curTo, spec, changes)
		if !ok {
			continue
		}
		if newPos < 0 {
			newPos = newFrom
		}
		if spec.Point && newTo-newFrom > maxPoint {
			maxPoint = newTo - newFrom
		}
		value = append(value, val)
		from = append(from, newFrom-newPos)
		to = append(to, newTo-newPos)
	}
	if len(value) == 0 {
		return nil, -1
	}
	return &rangeChunk[T]{from: from, to: to, value: value, maxPoint: maxPoint}, newPos
}

// mapChunkRange maps one range through changes. It reports false when the
// range is dropped by a deletion or collapses in an invalid way
// (codemirror/state src/rangeset.ts:137-150, commit 821d9b7).
func mapChunkRange(curFrom, curTo int, spec RangeSpec, changes *ChangeDesc) (newFrom, newTo int, ok bool) {
	if curFrom == curTo {
		newFrom, newTo, ok = mapEmptyChunkRange(curFrom, spec, changes)
	} else {
		newFrom, newTo, ok = mapSpanChunkRange(curFrom, curTo, spec, changes)
	}
	if !ok {
		return 0, 0, false
	}
	if rangeCollapsed(newFrom, newTo, spec) {
		return 0, 0, false
	}
	return newFrom, newTo, true
}

// rangeCollapsed reports whether (newTo-newFrom || endSide-startSide) is
// negative without subtracting possibly large sides
// (codemirror/state src/rangeset.ts:150, commit 821d9b7).
func rangeCollapsed(newFrom, newTo int, spec RangeSpec) bool {
	if newFrom != newTo {
		return newTo < newFrom
	}
	return spec.EndSide < spec.StartSide
}

// mapEmptyChunkRange maps an empty range, which uses its MapMode and, when
// the two sides differ, maps both ends separately.
func mapEmptyChunkRange(pos int, spec RangeSpec, changes *ChangeDesc) (newFrom, newTo int, ok bool) {
	mapped, tracked := changes.MapPosMode(pos, spec.StartSide, spec.MapMode)
	if !tracked {
		return 0, 0, false
	}
	newFrom, newTo = mapped, mapped
	if spec.StartSide != spec.EndSide {
		newTo = changes.MapPos(pos, spec.EndSide)
		if newTo < newFrom {
			return 0, 0, false
		}
	}
	return newFrom, newTo, true
}

// mapSpanChunkRange maps a non-empty range, dropping it when it collapses in
// a way the sides forbid.
func mapSpanChunkRange(curFrom, curTo int, spec RangeSpec, changes *ChangeDesc) (newFrom, newTo int, ok bool) {
	newFrom = changes.MapPos(curFrom, spec.StartSide)
	newTo = changes.MapPos(curTo, spec.EndSide)
	if newFrom > newTo || (newFrom == newTo && spec.StartSide > 0 && spec.EndSide <= 0) {
		return 0, 0, false
	}
	return newFrom, newTo, true
}

// RangeSet is an immutable collection of ranges organized in chunks and
// layers. Ranges in one layer never overlap; an overlapping range is stored in
// the next layer. Chunks are shared between sets produced by Map and Update
// (codemirror/state src/rangeset.ts:206-217, commit 821d9b7).
//
// A nil *RangeSet is the empty set; every method accepts a nil receiver.
type RangeSet[T RangeValue[T]] struct {
	chunkPos  []int
	chunks    []*rangeChunk[T]
	nextLayer *RangeSet[T]
	maxPoint  int
}

// chunkEnd returns the absolute end position of the chunk at index.
func (rs *RangeSet[T]) chunkEnd(index int) int {
	return rs.chunkPos[index] + rs.chunks[index].length()
}

// isEmptySet reports whether rs is the empty set.
func isEmptySet[T RangeValue[T]](rs *RangeSet[T]) bool {
	return rs == nil || len(rs.chunks) == 0
}

// Size returns the number of ranges in the set and all its layers. A nil
// receiver has size 0.
func (rs *RangeSet[T]) Size() int {
	size := 0
	for layer := rs; layer != nil; layer = layer.nextLayer {
		for _, chunk := range layer.chunks {
			size += len(chunk.value)
		}
	}
	return size
}

// NewRangeSet creates a range set from ranges (CM6 RangeSet.of,
// codemirror/state src/rangeset.ts:420-425, commit 821d9b7). With sort false
// the ranges must already be sorted by (From, value.StartSide); a misordered
// range panics. With sort true a sorted copy is built and the caller's slice
// is never modified. Out-of-range positions panic.
func NewRangeSet[T RangeValue[T]](ranges []Range[T], sort bool) *RangeSet[T] {
	if sort {
		ranges = lazySortRanges(ranges)
	}
	var b RangeSetBuilder[T]
	for _, r := range ranges {
		b.Add(r.From, r.To, r.Value)
	}
	return b.Finish()
}

// lazySortRanges sorts a copy only when the ranges are not already in
// (From, StartSide) order (codemirror/state src/rangeset.ts:442-449, commit
// 821d9b7).
func lazySortRanges[T RangeValue[T]](ranges []Range[T]) []Range[T] {
	for i := 1; i < len(ranges); i++ {
		if cmpRange(ranges[i-1], ranges[i]) > 0 {
			return sortedRangesCopy(ranges)
		}
	}
	return ranges
}

// sortedRangesCopy returns a new slice with ranges sorted stably by (From,
// StartSide). The input slice is not modified.
func sortedRangesCopy[T RangeValue[T]](ranges []Range[T]) []Range[T] {
	out := make([]Range[T], len(ranges))
	copy(out, ranges)
	slices.SortStableFunc(out, cmpRange[T])
	return out
}

// cmpRange orders ranges by (From, value.StartSide)
// (codemirror/state src/rangeset.ts:58-60, commit 821d9b7).
func cmpRange[T RangeValue[T]](a, b Range[T]) int {
	if d := cmpInt(a.From, b.From); d != 0 {
		return d
	}
	return cmpInt(a.Value.RangeSpec().StartSide, b.Value.RangeSpec().StartSide)
}

// cmpInt compares two ints without subtraction, avoiding overflow.
func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// RangeSetBuilder builds a range set from ranges added in sorted order
// without allocating intermediate slices. The zero value is ready to use;
// after Finish the builder must not be reused.
type RangeSetBuilder[T RangeValue[T]] struct {
	chunks      []*rangeChunk[T]
	chunkPos    []int
	chunkStart  int
	last        T
	lastSpec    RangeSpec
	hasLast     bool
	lastFrom    int
	lastTo      int
	from        []int
	to          []int
	value       []T
	maxPoint    int
	setMaxPoint int
	nextLayer   *RangeSetBuilder[T]
	initialized bool
	finished    bool
}

// rangeEndDiff compares a new range's (from, startSide) against the end of the
// previously added range: positive when the new range starts after it, zero
// when touching, negative when overlapping. It reports positive when there is
// no previous range (codemirror/state src/rangeset.ts:492-495, commit 821d9b7).
func (b *RangeSetBuilder[T]) rangeEndDiff(from int, spec RangeSpec) int {
	if !b.hasLast {
		return 1
	}
	diff := cmpInt(from, b.lastTo)
	if diff == 0 {
		diff = cmpInt(spec.StartSide, b.lastSpec.EndSide)
	}
	return diff
}

// rangeStartDiff compares a new range's (from, startSide) against the start of
// the previously added range: negative only when misordered.
func (b *RangeSetBuilder[T]) rangeStartDiff(from int, spec RangeSpec) int {
	if !b.hasLast {
		return 1
	}
	diff := cmpInt(from, b.lastFrom)
	if diff == 0 {
		diff = cmpInt(spec.StartSide, b.lastSpec.StartSide)
	}
	return diff
}

// Add adds a range. Ranges must be added in sorted order by (from,
// value.StartSide); a misordered range panics. Out-of-range positions panic.
// Calling Add after Finish or Finish again panics.
func (b *RangeSetBuilder[T]) Add(from, to int, value T) {
	if b.finished {
		panic("document: RangeSetBuilder reused after Finish")
	}
	b.ensureInit()
	if !b.addInner(from, to, value) {
		if b.nextLayer == nil {
			b.nextLayer = &RangeSetBuilder[T]{}
		}
		b.nextLayer.Add(from, to, value)
	}
}

// ensureInit initializes the sentinel fields of a zero-value builder on first
// use.
func (b *RangeSetBuilder[T]) ensureInit() {
	if b.initialized {
		return
	}
	b.initialized = true
	b.chunkStart = -1
	b.maxPoint = -1
	b.setMaxPoint = -1
}

// addInner adds a range to this builder's own layer, reporting false when it
// overlaps the previous range and must spill to the next layer
// (codemirror/state src/rangeset.ts:491-506, commit 821d9b7).
func (b *RangeSetBuilder[T]) addInner(from, to int, value T) bool {
	checkRangeBounds(from, to)
	spec := value.RangeSpec()
	diff := b.rangeEndDiff(from, spec)
	if diff <= 0 && b.rangeStartDiff(from, spec) < 0 {
		panic("document: ranges must be added sorted by from position and startSide")
	}
	if diff < 0 {
		return false
	}
	if len(b.from) == rangeChunkSize {
		b.finishChunk(true)
	}
	if b.chunkStart < 0 {
		b.chunkStart = from
	}
	b.from = append(b.from, from-b.chunkStart)
	b.to = append(b.to, to-b.chunkStart)
	b.last = value
	b.lastSpec = spec
	b.hasLast = true
	b.lastFrom = from
	b.lastTo = to
	b.value = append(b.value, value)
	if spec.Point && to-from > b.maxPoint {
		b.maxPoint = to - from
	}
	return true
}

// addChunk appends an existing chunk when it fits, reporting false otherwise
// (codemirror/state src/rangeset.ts:509-520, commit 821d9b7).
func (b *RangeSetBuilder[T]) addChunk(from int, chunk *rangeChunk[T]) bool {
	if b.hasLast {
		diff := cmpInt(from, b.lastTo)
		if diff == 0 {
			diff = cmpInt(chunk.value[0].RangeSpec().StartSide, b.lastSpec.EndSide)
		}
		if diff < 0 {
			return false
		}
	}
	if len(b.from) > 0 {
		b.finishChunk(true)
	}
	if chunk.maxPoint > b.setMaxPoint {
		b.setMaxPoint = chunk.maxPoint
	}
	b.chunks = append(b.chunks, chunk)
	b.chunkPos = append(b.chunkPos, from)
	last := len(chunk.value) - 1
	b.last = chunk.value[last]
	b.lastSpec = chunk.value[last].RangeSpec()
	b.hasLast = true
	b.lastFrom = chunk.from[last] + from
	b.lastTo = chunk.to[last] + from
	return true
}

// finishChunk finalizes the pending range arrays into a chunk. With
// newArrays the arrays are replaced by fresh slices so the chunk keeps its
// own backing storage (codemirror/state src/rangeset.ts:471-478, commit
// 821d9b7).
func (b *RangeSetBuilder[T]) finishChunk(newArrays bool) {
	b.chunks = append(b.chunks, &rangeChunk[T]{
		from:     b.from,
		to:       b.to,
		value:    b.value,
		maxPoint: b.maxPoint,
	})
	b.chunkPos = append(b.chunkPos, b.chunkStart)
	b.chunkStart = -1
	if b.maxPoint > b.setMaxPoint {
		b.setMaxPoint = b.maxPoint
	}
	b.maxPoint = -1
	if newArrays {
		b.from = nil
		b.to = nil
		b.value = nil
	}
}

// Finish returns the built range set and marks the builder finished. It panics
// when called more than once or after a previous Finish.
func (b *RangeSetBuilder[T]) Finish() *RangeSet[T] {
	if b.finished {
		panic("document: RangeSetBuilder reused after Finish")
	}
	b.ensureInit()
	return b.finishInner(nil)
}

// finishInner finalizes this builder and its spill layers, linking next as
// the next layer of the last one (codemirror/state src/rangeset.ts:527-534,
// commit 821d9b7).
func (b *RangeSetBuilder[T]) finishInner(next *RangeSet[T]) *RangeSet[T] {
	if len(b.from) > 0 {
		b.finishChunk(false)
	}
	if len(b.chunks) == 0 {
		b.finished = true
		return next
	}
	nextLayer := next
	if b.nextLayer != nil {
		nextLayer = b.nextLayer.finishInner(next)
	}
	b.finished = true
	return &RangeSet[T]{
		chunkPos:  b.chunkPos,
		chunks:    b.chunks,
		nextLayer: nextLayer,
		maxPoint:  b.setMaxPoint,
	}
}

// checkRangeBounds panics when a range position is negative, inverted or above
// the 2 GiB document limit.
func checkRangeBounds(from, to int) {
	if from < 0 || to < from || to > math.MaxInt32 {
		panic(fmt.Sprintf("document: invalid range %d..%d", from, to))
	}
}

// RangeFilter keeps the ranges for which Keep returns true, among those that
// touch [From, To] inclusively (CM filterFrom/filterTo,
// codemirror/state src/rangeset.ts:251-272, commit 821d9b7). A nil *RangeFilter
// means no filtering.
type RangeFilter[T any] struct {
	From int
	To   int
	Keep func(from, to int, v T) bool
}

// RangeUpdate describes an update of a range set: ranges to add and an
// optional filter of existing ranges (codemirror/state src/rangeset.ts:182-200,
// commit 821d9b7).
type RangeUpdate[T any] struct {
	Add    []Range[T]
	Sort   bool // sort Add by (From, StartSide) first
	Filter *RangeFilter[T]
}

// Update returns a range set with ranges added and existing ranges filtered
// (codemirror/state src/rangeset.ts:251-280, commit 821d9b7). When Add is
// empty and Filter is nil the receiver is returned unchanged. A non-nil
// Filter with a nil Keep, or with From < 0 or To < From, panics. Out-of-range
// added ranges panic.
func (rs *RangeSet[T]) Update(u RangeUpdate[T]) *RangeSet[T] {
	validateRangeUpdate(u)
	add := u.Add
	if u.Sort {
		add = sortedRangesCopy(add)
	}
	if len(add) == 0 && u.Filter == nil {
		return rs
	}
	if isEmptySet(rs) {
		if len(add) > 0 {
			return NewRangeSet(add, false)
		}
		return rs
	}
	st := &updateState[T]{rs: rs, add: add, filter: u.Filter}
	st.run()
	var next *RangeSet[T]
	if isEmptySet(rs.nextLayer) && len(st.spill) == 0 {
		next = nil
	} else {
		next = rs.nextLayer.Update(RangeUpdate[T]{Add: st.spill, Filter: u.Filter})
	}
	return st.builder.finishInner(next)
}

// validateRangeUpdate checks the programmer-error preconditions of an update.
func validateRangeUpdate[T any](u RangeUpdate[T]) {
	if f := u.Filter; f != nil && (f.Keep == nil || f.From < 0 || f.To < f.From) {
		panic("document: invalid range filter")
	}
}

// updateState carries the state of RangeSet.Update's merge loop.
type updateState[T RangeValue[T]] struct {
	rs      *RangeSet[T]
	add     []Range[T]
	i       int
	filter  *RangeFilter[T]
	spill   []Range[T]
	builder RangeSetBuilder[T]
	cur     layerCursor[T]
}

// run merges the receiver's first layer with the added ranges and filters
// existing ranges (codemirror/state src/rangeset.ts:258-276, commit 821d9b7).
func (st *updateState[T]) run() {
	st.builder.ensureInit()
	st.cur = layerCursor[T]{layer: st.rs}
	st.cur.moveTo(0, rangeSideMin)
	for st.cur.hasValue || st.i < len(st.add) {
		st.step()
	}
}

// step performs one iteration of the update loop.
func (st *updateState[T]) step() {
	if st.addNext() {
		r := st.add[st.i]
		st.i++
		st.addToBuilder(r.From, r.To, r.Value)
		return
	}
	if st.reuseChunk() {
		return
	}
	st.stepCurrent()
}

// addNext reports whether the next item in the merged order is an added
// range rather than the cursor's current range.
func (st *updateState[T]) addNext() bool {
	if st.i >= len(st.add) {
		return false
	}
	if !st.cur.hasValue {
		return true
	}
	diff := st.cur.from - st.add[st.i].From
	if diff == 0 {
		diff = cmpInt(st.cur.startSide(), st.add[st.i].Value.RangeSpec().StartSide)
	}
	return diff >= 0
}

// reuseChunk copies the cursor's whole current chunk into the builder when it
// needs no change and still fits after the builder's previous range, reporting
// whether it did. A chunk that cannot join the builder's last range is
// processed range by range instead (codemirror/state src/rangeset.ts:264-268,
// commit 821d9b7).
func (st *updateState[T]) reuseChunk() bool {
	if st.cur.rangeIndex != 1 || st.cur.chunkIndex >= len(st.rs.chunks) {
		return false
	}
	idx := st.cur.chunkIndex
	if st.i < len(st.add) && st.rs.chunkEnd(idx) >= st.add[st.i].From {
		return false
	}
	if f := st.filter; f != nil &&
		(f.From <= st.rs.chunkEnd(idx) && f.To >= st.rs.chunkPos[idx]) {
		return false
	}
	if !st.builder.addChunk(st.rs.chunkPos[idx], st.rs.chunks[idx]) {
		return false
	}
	st.cur.nextChunk()
	return true
}

// stepCurrent keeps or drops the cursor's current range and advances the
// cursor.
func (st *updateState[T]) stepCurrent() {
	if st.keepCurrent() {
		st.addToBuilder(st.cur.from, st.cur.to, st.cur.value)
	}
	st.cur.next()
}

// keepCurrent reports whether the cursor's current range passes the filter.
func (st *updateState[T]) keepCurrent() bool {
	f := st.filter
	if f == nil || f.From > st.cur.to || f.To < st.cur.from {
		return true
	}
	return f.Keep(st.cur.from, st.cur.to, st.cur.value)
}

// addToBuilder adds a range to the builder, spilling it when it overlaps the
// current layer.
func (st *updateState[T]) addToBuilder(from, to int, value T) {
	if !st.builder.addInner(from, to, value) {
		st.spill = append(st.spill, Range[T]{From: from, To: to, Value: value})
	}
}

// Map maps the range set through a change description
// (codemirror/state src/rangeset.ts:283-305, commit 821d9b7). An empty change
// or a nil receiver returns the receiver unchanged.
func (rs *RangeSet[T]) Map(cd *ChangeDesc) *RangeSet[T] {
	if rs == nil {
		return nil
	}
	if cd == nil {
		panic("document: nil change desc")
	}
	if cd.Empty() {
		return rs
	}
	var chunks []*rangeChunk[T]
	var chunkPos []int
	maxPoint := -1
	for i, chunk := range rs.chunks {
		start := rs.chunkPos[i]
		switch cd.TouchesRange(start, start+chunk.length()) {
		case TouchNone:
			if chunk.maxPoint > maxPoint {
				maxPoint = chunk.maxPoint
			}
			chunks = append(chunks, chunk)
			chunkPos = append(chunkPos, cd.MapPos(start, -1))
		case TouchPartial:
			mapped, pos := chunk.mapThrough(start, cd)
			if mapped != nil {
				if mapped.maxPoint > maxPoint {
					maxPoint = mapped.maxPoint
				}
				chunks = append(chunks, mapped)
				chunkPos = append(chunkPos, pos)
			}
		case TouchCover:
			// The change covers the chunk entirely; drop it.
		}
	}
	next := rs.nextLayer.Map(cd)
	if len(chunks) == 0 {
		return next
	}
	return &RangeSet[T]{chunkPos: chunkPos, chunks: chunks, nextLayer: next, maxPoint: maxPoint}
}

// Between iterates over the ranges that touch [from, to] inclusively, in
// chunk order and then layer order; there is no stronger ordering guarantee
// (codemirror/state src/rangeset.ts:311-319, commit 821d9b7). A nil receiver
// yields nothing.
func (rs *RangeSet[T]) Between(from, to int) iter.Seq[Range[T]] {
	return func(yield func(Range[T]) bool) {
		rs.between(from, to, yield)
	}
}

// between walks the layers and chunks, stopping when yield returns false.
func (rs *RangeSet[T]) between(from, to int, yield func(Range[T]) bool) bool {
	if rs == nil {
		return true
	}
	for i, chunk := range rs.chunks {
		start := rs.chunkPos[i]
		if to >= start && from <= start+chunk.length() {
			if !chunk.between(start, from-start, to-start, yield) {
				return false
			}
		}
	}
	return rs.nextLayer.between(from, to, yield)
}

// Cursor returns a cursor over the set's ranges armed at from. The first Next
// call returns the first range whose end is at or after from (CM6 goto
// semantics, including ranges ending exactly at from); each later Next
// advances one range in CM6 iteration order and returns false when the ranges
// are exhausted. Range panics before a successful Next, after exhaustion and
// after Goto until Next is called again.
func (rs *RangeSet[T]) Cursor(from int) *RangeCursor[T] {
	c := &RangeCursor[T]{}
	for layer := rs; layer != nil; layer = layer.nextLayer {
		if len(layer.chunks) > 0 {
			c.heap = append(c.heap, layerCursor[T]{layer: layer})
		}
	}
	c.reset(from)
	return c
}

// layerCursor iterates the chunks of a single range set layer
// (codemirror/state src/rangeset.ts:551-635, commit 821d9b7, with skip nil,
// minPoint -1 and rank 0).
type layerCursor[T RangeValue[T]] struct {
	layer      *RangeSet[T]
	from       int
	to         int
	value      T
	hasValue   bool
	chunkIndex int
	rangeIndex int
}

// startSide returns the current range's start side, or 0 when exhausted.
func (c *layerCursor[T]) startSide() int {
	if !c.hasValue {
		return 0
	}
	return c.value.RangeSpec().StartSide
}

// endSide returns the current range's end side, or 0 when exhausted.
func (c *layerCursor[T]) endSide() int {
	if !c.hasValue {
		return 0
	}
	return c.value.RangeSpec().EndSide
}

// goto positions the cursor on the first range ending at or after pos
// (codemirror/state src/rangeset.ts:567-571, commit 821d9b7).
func (c *layerCursor[T]) moveTo(pos int, side int64) {
	c.chunkIndex, c.rangeIndex = 0, 0
	c.gotoInner(pos, side, false)
}

// gotoInner seeks within the layer and advances to the next range
// (codemirror/state src/rangeset.ts:573-587, commit 821d9b7).
func (c *layerCursor[T]) gotoInner(pos int, side int64, forward bool) {
	for c.chunkIndex < len(c.layer.chunks) {
		if c.layer.chunkEnd(c.chunkIndex) >= pos {
			break
		}
		c.chunkIndex++
		forward = false
	}
	if c.chunkIndex < len(c.layer.chunks) {
		chunk := c.layer.chunks[c.chunkIndex]
		rel := 0
		if pos > c.layer.chunkPos[c.chunkIndex] {
			rel = pos - c.layer.chunkPos[c.chunkIndex]
		}
		rangeIndex := chunk.findIndex(rel, side, true, 0)
		if !forward || c.rangeIndex < rangeIndex {
			c.setRangeIndex(rangeIndex)
		}
	}
	c.next()
}

// next advances the cursor to the next range, or marks it exhausted
// (codemirror/state src/rangeset.ts:594-610, commit 821d9b7).
func (c *layerCursor[T]) next() {
	if c.chunkIndex >= len(c.layer.chunks) {
		c.from, c.to = 0, 0
		var zero T
		c.value = zero
		c.hasValue = false
		return
	}
	chunkPos := c.layer.chunkPos[c.chunkIndex]
	chunk := c.layer.chunks[c.chunkIndex]
	c.from = chunkPos + chunk.from[c.rangeIndex]
	c.to = chunkPos + chunk.to[c.rangeIndex]
	c.value = chunk.value[c.rangeIndex]
	c.hasValue = true
	c.setRangeIndex(c.rangeIndex + 1)
}

// setRangeIndex sets the range index, moving to the next chunk when the
// current one is exhausted (codemirror/state src/rangeset.ts:612-623, commit
// 821d9b7).
func (c *layerCursor[T]) setRangeIndex(index int) {
	if index == len(c.layer.chunks[c.chunkIndex].value) {
		c.chunkIndex++
		c.rangeIndex = 0
		return
	}
	c.rangeIndex = index
}

// nextChunk moves to the next chunk and advances to its first range
// (codemirror/state src/rangeset.ts:625-629, commit 821d9b7).
func (c *layerCursor[T]) nextChunk() {
	c.chunkIndex++
	c.rangeIndex = 0
	c.next()
}

// compare orders two layer cursors by position, side, rank, end and end side
// (codemirror/state src/rangeset.ts:631-634, commit 821d9b7). Rank is always 0
// for a single-set cursor. An exhausted cursor compares greater than every live
// cursor, so a live range at any legal position (up to MaxInt32) still wins the
// heap (CM6 relies on its 1e9 Far, which is below our 2 GiB limit).
func (c *layerCursor[T]) compare(other *layerCursor[T]) int {
	switch {
	case !c.hasValue && !other.hasValue:
		return 0
	case !c.hasValue:
		return 1
	case !other.hasValue:
		return -1
	}
	if d := cmpInt(c.from, other.from); d != 0 {
		return d
	}
	if d := cmpInt(c.startSide(), other.startSide()); d != 0 {
		return d
	}
	if d := cmpInt(c.to, other.to); d != 0 {
		return d
	}
	return cmpInt(c.endSide(), other.endSide())
}

// RangeCursor iterates over a RangeSet in CM6 order without allocating a
// range list. It is obtained from RangeSet.Cursor and is not safe for
// concurrent use.
type RangeCursor[T RangeValue[T]] struct {
	heap         []layerCursor[T]
	from         int
	to           int
	value        T
	hasValue     bool
	firstPending bool
	ready        bool
}

// reset positions every layer cursor at pos, rebuilds the heap and yields the
// first range (codemirror/state src/rangeset.ts:662-667, commit 821d9b7).
func (c *RangeCursor[T]) reset(pos int) {
	for i := range c.heap {
		c.heap[i].moveTo(pos, rangeSideMin)
	}
	for i := len(c.heap) >> 1; i >= 0 && len(c.heap) > 0; i-- {
		heapBubble(c.heap, i)
	}
	c.heapNext()
	c.firstPending = true
	c.ready = false
}

// heapNext pops the smallest heap entry into the cursor's current range and
// advances that entry (codemirror/state src/rangeset.ts:675-689, commit
// 821d9b7).
func (c *RangeCursor[T]) heapNext() {
	if len(c.heap) == 0 {
		c.from, c.to = 0, 0
		var zero T
		c.value = zero
		c.hasValue = false
		return
	}
	top := c.heap[0]
	c.from, c.to, c.value, c.hasValue = top.from, top.to, top.value, top.hasValue
	if top.hasValue {
		c.heap[0].next()
	}
	heapBubble(c.heap, 0)
}

// heapBubble restores the min-heap invariant at index (codemirror/state
// src/rangeset.ts:692-706, commit 821d9b7).
func heapBubble[T RangeValue[T]](heap []layerCursor[T], index int) {
	cur := heap[index]
	for {
		childIndex := (index << 1) + 1
		if childIndex >= len(heap) {
			return
		}
		child := heap[childIndex]
		if childIndex+1 < len(heap) && child.compare(&heap[childIndex+1]) >= 0 {
			childIndex++
			child = heap[childIndex]
		}
		if cur.compare(&child) < 0 {
			return
		}
		heap[childIndex] = cur
		heap[index] = child
		index = childIndex
	}
}

// Next advances the cursor and reports whether a range is available. The
// first Next after construction or Goto reports the range armed at that
// position without advancing past it.
func (c *RangeCursor[T]) Next() bool {
	if c.firstPending {
		c.firstPending = false
	} else {
		c.heapNext()
	}
	c.ready = c.hasValue
	return c.hasValue
}

// Goto repositions the cursor to pos and re-arms the first Next call
// (codemirror/state src/rangeset.ts:567-571, commit 821d9b7).
func (c *RangeCursor[T]) Goto(pos int) {
	c.reset(pos)
}

// Range returns the current range. It panics when called before a successful
// Next or after the ranges are exhausted.
func (c *RangeCursor[T]) Range() Range[T] {
	if !c.ready {
		panic("document: range cursor has no current range")
	}
	return Range[T]{From: c.from, To: c.to, Value: c.value}
}
