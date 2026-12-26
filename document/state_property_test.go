package document

import (
	"bytes"
	"errors"
	"fmt"
	"iter"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Shared oracle helpers
// ---------------------------------------------------------------------------

// propRangeKey renders a range and its full value for multiset comparison.
func propRangeKey(r Range[rsValue]) string {
	v := r.Value
	return fmt.Sprintf("%d-%d|%s|s%d,e%d,p%t,m%d", r.From, r.To, v.name, v.startSide, v.endSide, v.point, v.mapMode)
}

// propRangeKeys renders and sorts a range slice as a multiset.
func propRangeKeys(ranges []Range[rsValue]) []string {
	out := make([]string, len(ranges))
	for i, r := range ranges {
		out[i] = propRangeKey(r)
	}
	slices.Sort(out)
	return out
}

// propCollectSeq drains a range sequence into a sorted multiset of keys.
func propCollectSeq(seq iter.Seq[Range[rsValue]]) []string {
	var out []string
	for r := range seq {
		out = append(out, propRangeKey(r))
	}
	slices.Sort(out)
	return out
}

// propCollectBetween drains Between(0, MaxInt32) into a multiset of keys.
func propCollectBetween(rs *RangeSet[rsValue]) []string {
	return propCollectSeq(rs.Between(0, math.MaxInt32))
}

// propCollectCursor drains a cursor into a key multiset and checks that From
// and (at equal From) StartSide are non-decreasing.
func propCollectCursor(t testing.TB, c *RangeCursor[rsValue], label string) []string {
	t.Helper()
	var out []string
	var prev Range[rsValue]
	have := false
	for c.Next() {
		r := c.Range()
		if have {
			if r.From < prev.From {
				t.Fatalf("%s: cursor From went backwards: %d after %d", label, r.From, prev.From)
			}
			if r.From == prev.From && r.Value.startSide < prev.Value.startSide {
				t.Fatalf("%s: cursor StartSide went backwards at %d: %d after %d",
					label, r.From, r.Value.startSide, prev.Value.startSide)
			}
		}
		prev, have = r, true
		out = append(out, propRangeKey(r))
	}
	slices.Sort(out)
	return out
}

// propEqualKeys compares two sorted key multisets.
func propEqualKeys(t testing.TB, label string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s mismatch:\n got %v\nwant %v", label, got, want)
	}
}

// propCmpRange orders by (From, value.StartSide), independently of production
// helpers.
func propCmpRange(a, b Range[rsValue]) int {
	if a.From != b.From {
		if a.From < b.From {
			return -1
		}
		return 1
	}
	if a.Value.startSide != b.Value.startSide {
		if a.Value.startSide < b.Value.startSide {
			return -1
		}
		return 1
	}
	return 0
}

// propRandSide returns a range side from -1, 0 or 1.
func propRandSide(rng *rand.Rand) int {
	return []int{-1, 0, 1}[rng.IntN(3)]
}

// propRandValue builds a random range value with a unique name.
func propRandValue(rng *rand.Rand, name string) rsValue {
	return rsValue{
		name:      name,
		startSide: propRandSide(rng),
		endSide:   propRandSide(rng),
		point:     rng.IntN(3) == 0,
		mapMode:   MapMode(rng.IntN(4)),
	}
}

// propRandRanges builds count random ranges in [0, maxPos], sorted by
// (From, StartSide).
func propRandRanges(rng *rand.Rand, maxPos, count, idBase int) []Range[rsValue] {
	out := make([]Range[rsValue], 0, count)
	for i := 0; i < count; i++ {
		from := rng.IntN(maxPos + 1)
		to := from
		if rng.IntN(2) == 0 {
			to = from + rng.IntN(maxPos-from+1)
		}
		out = append(out, Range[rsValue]{
			From:  from,
			To:    to,
			Value: propRandValue(rng, fmt.Sprintf("r%d", idBase+i)),
		})
	}
	slices.SortStableFunc(out, propCmpRange)
	return out
}

// propRandChangeSpecs builds 1..3 sorted, non-overlapping edits for an ASCII
// document of length docLen.
func propRandChangeSpecs(rng *rand.Rand, docLen int) []ChangeSpec {
	n := 1 + rng.IntN(3)
	cursor := 0
	specs := make([]ChangeSpec, 0, n)
	for i := 0; i < n; i++ {
		from := cursor + rng.IntN(docLen-cursor+1)
		to := from + rng.IntN(docLen-from+1)
		var ins []byte
		switch rng.IntN(3) {
		case 0:
			ins = []byte("x")
		case 1:
			ins = []byte("xy")
		case 2:
			ins = nil
		}
		if from == to && len(ins) == 0 {
			ins = []byte("z")
		}
		specs = append(specs, ChangeSpec{From: from, To: to, Insert: ins})
		cursor = to
	}
	return specs
}

// ---------------------------------------------------------------------------
// RangeSet construction / Between / Cursor
// ---------------------------------------------------------------------------

// propCheckBuiltSet checks Size, Between and Cursor of a set against the flat
// oracle list it was built from.
func propCheckBuiltSet(t *testing.T, set *RangeSet[rsValue], flat []Range[rsValue], maxPos int, rng *rand.Rand) {
	t.Helper()
	if set.Size() != len(flat) {
		t.Fatalf("Size() = %d, want %d", set.Size(), len(flat))
	}
	propEqualKeys(t, "Between(0, MaxInt32)", propCollectBetween(set), propRangeKeys(flat))
	propCheckBetweenWindows(t, set, flat, maxPos, rng)
	propEqualKeys(t, "Cursor(0)", propCollectCursor(t, set.Cursor(0), "Cursor(0)"), propRangeKeys(flat))
	propCheckCursorPositions(t, set, flat, maxPos, rng)
	propCheckCursorEarlyStop(t, set, len(flat), rng)
}

// propFilterRanges returns the oracle ranges matching pred.
func propFilterRanges(flat []Range[rsValue], pred func(r Range[rsValue]) bool) []Range[rsValue] {
	var want []Range[rsValue]
	for _, r := range flat {
		if pred(r) {
			want = append(want, r)
		}
	}
	return want
}

// propCheckBetweenWindows checks random Between windows and early stops.
func propCheckBetweenWindows(t *testing.T, set *RangeSet[rsValue], flat []Range[rsValue], maxPos int, rng *rand.Rand) {
	t.Helper()
	for w := 0; w < 4; w++ {
		a, b := rng.IntN(maxPos+3), rng.IntN(maxPos+3)
		if a > b {
			a, b = b, a
		}
		want := propFilterRanges(flat, func(r Range[rsValue]) bool { return r.From <= b && r.To >= a })
		propEqualKeys(t, fmt.Sprintf("Between(%d,%d)", a, b), propCollectSeq(set.Between(a, b)), propRangeKeys(want))
		if len(want) == 0 {
			continue
		}
		stop := 1 + rng.IntN(len(want))
		got := 0
		for range set.Between(a, b) {
			got++
			if got == stop {
				break
			}
		}
		if got != stop {
			t.Fatalf("Between(%d,%d) break after %d yielded %d", a, b, stop, got)
		}
	}
}

// propCheckCursorPositions checks Cursor(pos) and Goto(pos) against the oracle
// ranges whose end is at or after pos.
func propCheckCursorPositions(t *testing.T, set *RangeSet[rsValue], flat []Range[rsValue], maxPos int, rng *rand.Rand) {
	t.Helper()
	for c := 0; c < 4; c++ {
		pos := rng.IntN(maxPos + 3)
		want := propFilterRanges(flat, func(r Range[rsValue]) bool { return r.To >= pos })
		label := fmt.Sprintf("Cursor(%d)", pos)
		cur := set.Cursor(pos)
		propEqualKeys(t, label, propCollectCursor(t, cur, label), propRangeKeys(want))
		// Goto re-arms Next and reproduces the fresh Cursor(pos) sequence.
		cur.Goto(pos)
		propEqualKeys(t, fmt.Sprintf("Goto(%d)", pos), propCollectCursor(t, cur, label), propRangeKeys(want))
	}
}

// propCheckCursorEarlyStop checks that breaking after a range stops the cursor.
func propCheckCursorEarlyStop(t *testing.T, set *RangeSet[rsValue], n int, rng *rand.Rand) {
	t.Helper()
	if n == 0 {
		return
	}
	stop := 1 + rng.IntN(n)
	got := 0
	for c := set.Cursor(0); c.Next(); {
		_ = c.Range()
		got++
		if got == stop {
			break
		}
	}
	if got != stop {
		t.Fatalf("Cursor break after %d yielded %d", stop, got)
	}
}

func TestPropertyRangeSetConstructionBetweenCursor(t *testing.T) {
	// Deterministic fixture: multiple chunks (> 250 ranges) and layers.
	big := make([]Range[rsValue], 0, 640)
	for i := 0; i < 600; i++ {
		big = append(big, rsRange(i*3, i*3+2, fmt.Sprintf("b%d", i)))
	}
	for i := 0; i < 40; i++ {
		big = append(big, Range[rsValue]{
			From: i * 7,
			To:   i*7 + 50,
			Value: rsValue{
				name: fmt.Sprintf("o%d", i), startSide: -1, endSide: 1,
			},
		})
	}
	slices.SortStableFunc(big, propCmpRange)
	bigSet := NewRangeSet(big, false)
	if len(bigSet.chunks) < 2 {
		t.Fatalf("big fixture chunks = %d, want > 1", len(bigSet.chunks))
	}
	if bigSet.nextLayer == nil {
		t.Fatalf("big fixture has no layers")
	}
	propCheckBuiltSet(t, bigSet, big, 600*3+50, pct(0xB16, 1))

	for it := 0; it < propIters(60); it++ {
		rng := pct(0x5253, uint64(it)+1)
		maxPos := 20 + rng.IntN(300)
		count := 1 + rng.IntN(40)
		if it%13 == 0 {
			count = 300 + rng.IntN(80)
		}
		flat := propRandRanges(rng, maxPos, count, it*1000)
		sortInput := it%3 == 0
		if sortInput {
			input := append([]Range[rsValue](nil), flat...)
			rng.Shuffle(len(input), func(i, j int) { input[i], input[j] = input[j], input[i] })
			set := NewRangeSet(input, true)
			propCheckBuiltSet(t, set, flat, maxPos, rng)
			continue
		}
		set := NewRangeSet(flat, false)
		propCheckBuiltSet(t, set, flat, maxPos, rng)
	}
}

// ---------------------------------------------------------------------------
// RangeSet.Update oracle
// ---------------------------------------------------------------------------

func TestPropertyRangeSetUpdateOracle(t *testing.T) {
	for it := 0; it < propIters(80); it++ {
		rng := pct(0x5150, uint64(it)+1)
		maxPos := 30 + rng.IntN(150)
		baseCount := rng.IntN(25)
		if it%19 == 0 {
			baseCount = 300
		}
		baseRanges := propRandRanges(rng, maxPos, baseCount, it*10000)
		var base *RangeSet[rsValue]
		if baseCount > 0 {
			base = NewRangeSet(baseRanges, false)
		}
		addCount := rng.IntN(10)
		adds := propRandRanges(rng, maxPos, addCount, it*10000+5000)
		addInput := adds
		sortFlag := false
		if addCount > 0 && rng.IntN(2) == 0 {
			addInput = append([]Range[rsValue](nil), adds...)
			rng.Shuffle(len(addInput), func(i, j int) { addInput[i], addInput[j] = addInput[j], addInput[i] })
			sortFlag = true
		}
		var filter *RangeFilter[rsValue]
		var keep func(from, to int, v rsValue) bool
		var fFrom, fTo int
		useFilter := rng.IntN(4) != 0
		if useFilter {
			fFrom = rng.IntN(maxPos + 1)
			fTo = fFrom + rng.IntN(maxPos-fFrom+1)
			mod := 2 + rng.IntN(3)
			keep = func(from, to int, v rsValue) bool {
				return (from+to+len(v.name))%mod != 0
			}
			filter = &RangeFilter[rsValue]{From: fFrom, To: fTo, Keep: keep}
		}

		got := base.Update(RangeUpdate[rsValue]{Add: addInput, Sort: sortFlag, Filter: filter})

		oracle := make([]Range[rsValue], 0, baseCount+addCount)
		for _, r := range baseRanges {
			if useFilter && r.From <= fTo && r.To >= fFrom && !keep(r.From, r.To, r.Value) {
				continue
			}
			oracle = append(oracle, r)
		}
		oracle = append(oracle, adds...)

		if got.Size() != len(oracle) {
			t.Fatalf("iter %d: Size() = %d, want %d", it, got.Size(), len(oracle))
		}
		propEqualKeys(t, fmt.Sprintf("iter %d Update", it), propCollectBetween(got), propRangeKeys(oracle))

		// No add and no filter returns the receiver unchanged.
		if same := base.Update(RangeUpdate[rsValue]{}); same != base {
			t.Fatalf("iter %d: empty update changed the receiver", it)
		}
	}
}

// ---------------------------------------------------------------------------
// RangeSet.Map oracle
// ---------------------------------------------------------------------------

// propMapRangeNaive maps one range with the documented CM6 drop rules using
// only the public ChangeDesc mapping methods. It reports false when the range
// is dropped.
func propMapRangeNaive(r Range[rsValue], cd *ChangeDesc) (Range[rsValue], bool) {
	spec := r.Value.RangeSpec()
	var newFrom, newTo int
	var ok bool
	if r.From == r.To {
		newFrom, newTo, ok = propMapEmptyNaive(r.From, spec, cd)
	} else {
		newFrom, newTo, ok = propMapSpanNaive(r.From, r.To, spec, cd)
	}
	if !ok {
		return Range[rsValue]{}, false
	}
	if newTo == newFrom && spec.EndSide-spec.StartSide < 0 {
		return Range[rsValue]{}, false
	}
	return Range[rsValue]{From: newFrom, To: newTo, Value: r.Value}, true
}

// propMapEmptyNaive maps an empty range: it maps with its MapMode and, when
// the two sides differ, maps the end side separately.
func propMapEmptyNaive(pos int, spec RangeSpec, cd *ChangeDesc) (int, int, bool) {
	mapped, ok := cd.MapPosMode(pos, spec.StartSide, spec.MapMode)
	if !ok {
		return 0, 0, false
	}
	newFrom, newTo := mapped, mapped
	if spec.StartSide != spec.EndSide {
		newTo = cd.MapPos(pos, spec.EndSide)
		if newTo < newFrom {
			return 0, 0, false
		}
	}
	return newFrom, newTo, true
}

// propMapSpanNaive maps a non-empty range with the CM6 collapse rules.
func propMapSpanNaive(from, to int, spec RangeSpec, cd *ChangeDesc) (int, int, bool) {
	newFrom := cd.MapPos(from, spec.StartSide)
	newTo := cd.MapPos(to, spec.EndSide)
	if newFrom > newTo || (newFrom == newTo && spec.StartSide > 0 && spec.EndSide <= 0) {
		return 0, 0, false
	}
	return newFrom, newTo, true
}

// propTouch is the CM6 touchesRange verdict for a changed section against the
// [from, to] window: touchNone, touchPartial or touchCover (CM change.ts
// touchesRange). Sections are inspected in document order and the first one
// touching the window decides.
func propTouch(sections []ChangedRange, from, to int) Touch {
	for _, s := range sections {
		if s.FromA > to {
			return TouchNone
		}
		if s.ToA >= from {
			if s.FromA < from && s.ToA > to {
				return TouchCover
			}
			return TouchPartial
		}
	}
	return TouchNone
}

// propMapOracle maps the set through cd the way CM6 RangeSet.map documents it:
// a chunk the change covers entirely is dropped, an untouched chunk is kept
// and shifted uniformly, and every range of a partially touched chunk is mapped
// naively with propMapRangeNaive. Chunk and layer layout come from the built set
// (the ADR fixes chunks of up to 250 ranges and one layer per overlap).
func propMapOracle(set *RangeSet[rsValue], cd *ChangeDesc) []Range[rsValue] {
	var sections []ChangedRange
	for cr := range cd.ChangedRanges(true) {
		sections = append(sections, cr)
	}
	var out []Range[rsValue]
	for layer := set; layer != nil; layer = layer.nextLayer {
		for i, chunk := range layer.chunks {
			out = propMapChunkOracle(out, layer.chunkPos[i], chunk, sections, cd)
		}
	}
	return out
}

// propMapChunkOracle appends the mapped ranges of one chunk to out.
func propMapChunkOracle(out []Range[rsValue], start int, chunk *rangeChunk[rsValue],
	sections []ChangedRange, cd *ChangeDesc) []Range[rsValue] {
	switch propTouch(sections, start, start+chunk.length()) {
	case TouchCover:
		return out
	case TouchNone:
		// No changed section touches [start, end]: every position in the chunk
		// shifts by the same delta.
		delta := cd.MapPos(start, -1) - start
		for j := range chunk.value {
			out = append(out, Range[rsValue]{
				From:  start + chunk.from[j] + delta,
				To:    start + chunk.to[j] + delta,
				Value: chunk.value[j],
			})
		}
		return out
	default:
		for j := range chunk.value {
			r := Range[rsValue]{
				From:  start + chunk.from[j],
				To:    start + chunk.to[j],
				Value: chunk.value[j],
			}
			if mapped, ok := propMapRangeNaive(r, cd); ok {
				out = append(out, mapped)
			}
		}
		return out
	}
}

func TestPropertyRangeSetMapOracle(t *testing.T) {
	for it := 0; it < propIters(80); it++ {
		rng := pct(0x524D, uint64(it)+1)
		docLen := 20 + rng.IntN(180)
		doc := NewText(bytes.Repeat([]byte("a"), docLen))
		cs := NewChangeSet(doc, propRandChangeSpecs(rng, docLen)...)
		cd := cs.Desc()

		count := 1 + rng.IntN(15)
		ranges := propRandRanges(rng, docLen, count, it*1000)
		set := NewRangeSet(ranges, false)
		mapped := set.Map(cd)
		want := propMapOracle(set, cd)

		if mapped.Size() != len(want) {
			t.Fatalf("iter %d: mapped Size() = %d, want %d", it, mapped.Size(), len(want))
		}
		propEqualKeys(t, fmt.Sprintf("iter %d Map", it), propCollectBetween(mapped), propRangeKeys(want))

		// Map of an empty change returns the same pointer.
		emptyCd := NewChangeSet(doc).Desc()
		if got := set.Map(emptyCd); got != set {
			t.Fatalf("iter %d: Map(empty) did not return the receiver", it)
		}
	}
}

// ---------------------------------------------------------------------------
// Selection oracle
// ---------------------------------------------------------------------------

// propAssocFor is the independent direction-derived association: 0 for empty,
// -1 forward and 1 reversed.
func propAssocFor(anchor, head int) int8 {
	switch {
	case anchor == head:
		return 0
	case anchor < head:
		return -1
	default:
		return 1
	}
}

// propNormalizeSelection sorts by From and merges ranges per the CM6
// EditorSelection.normalized rules, tracking the main range independently.
func propNormalizeSelection(ranges []SelectionRange, mainIdx int) ([]SelectionRange, int) {
	type item struct {
		r    SelectionRange
		orig int
	}
	items := make([]item, len(ranges))
	for i, r := range ranges {
		items[i] = item{r: r, orig: i}
	}
	slices.SortStableFunc(items, func(a, b item) int {
		fa, fb := a.r.From(), b.r.From()
		switch {
		case fa < fb:
			return -1
		case fa > fb:
			return 1
		default:
			return 0
		}
	})
	res := make([]SelectionRange, len(items))
	mainPos := -1
	for i, it := range items {
		res[i] = it.r
		if it.orig == mainIdx {
			mainPos = i
		}
	}
	for i := 1; i < len(res); i++ {
		r, prev := res[i], res[i-1]
		merge := (r.Empty() && r.From() <= prev.To()) || (!r.Empty() && r.From() < prev.To())
		if !merge {
			continue
		}
		from := prev.From()
		to := r.To()
		if prev.To() > to {
			to = prev.To()
		}
		if i <= mainPos {
			mainPos--
		}
		var merged SelectionRange
		if r.Anchor > r.Head {
			merged = SelectionRange{Anchor: to, Head: from, Assoc: propAssocFor(to, from)}
		} else {
			merged = SelectionRange{Anchor: from, Head: to, Assoc: propAssocFor(from, to)}
		}
		res[i-1] = merged
		res = append(res[:i], res[i+1:]...)
		i--
	}
	return res, mainPos
}

// propCheckSelectionInvariants verifies the normalisation invariants.
func propCheckSelectionInvariants(t testing.TB, ranges []SelectionRange, main int, label string) {
	t.Helper()
	if len(ranges) == 0 {
		t.Fatalf("%s: empty selection", label)
	}
	if main < 0 || main >= len(ranges) {
		t.Fatalf("%s: main %d out of [0, %d)", label, main, len(ranges))
	}
	for i := 1; i < len(ranges); i++ {
		cur, prev := ranges[i], ranges[i-1]
		if cur.Empty() {
			if cur.From() <= prev.To() {
				t.Fatalf("%s: empty range %d at %d not past previous end %d", label, i, cur.From(), prev.To())
			}
		} else if cur.From() < prev.To() {
			t.Fatalf("%s: range %d from %d overlaps previous end %d", label, i, cur.From(), prev.To())
		}
	}
}

// propRandSelectionRanges builds count randomized ranges in [0, maxPos]
// (unsorted, reversed, overlapping, empty with random assoc).
func propRandSelectionRanges(rng *rand.Rand, maxPos, count int) []SelectionRange {
	out := make([]SelectionRange, count)
	for i := range out {
		a := rng.IntN(maxPos + 1)
		b := rng.IntN(maxPos + 1)
		if rng.IntN(3) == 0 {
			b = a
		}
		out[i] = SelectionRange{Anchor: a, Head: b, Assoc: int8(rng.IntN(3) - 1)}
	}
	return out
}

func TestPropertySelection(t *testing.T) {
	for it := 0; it < propIters(100); it++ {
		rng := pct(0x5345, uint64(it)+1)
		propCheckSelectionBuild(t, it, rng)
		cd := propCheckSelectionMapCase(t, it, rng)
		propCheckZeroSelectionCase(t, it, cd)
	}
}

// propCheckSelectionBuild checks NewSelection normalisation and main tracking
// against the independent oracle.
func propCheckSelectionBuild(t *testing.T, it int, rng *rand.Rand) {
	t.Helper()
	maxPos := 10 + rng.IntN(100)
	count := 1 + rng.IntN(10)
	input := propRandSelectionRanges(rng, maxPos, count)
	orig := append([]SelectionRange(nil), input...)
	main := rng.IntN(count)

	sel := NewSelection(input, main)
	wantRanges, wantMain := propNormalizeSelection(orig, main)
	if got := sel.Ranges(); !slices.Equal(got, wantRanges) {
		t.Fatalf("iter %d: Ranges() = %+v, want %+v", it, got, wantRanges)
	}
	if sel.MainIndex() != wantMain {
		t.Fatalf("iter %d: MainIndex() = %d, want %d", it, sel.MainIndex(), wantMain)
	}
	if !slices.Equal(input, orig) {
		t.Fatalf("iter %d: NewSelection mutated the caller slice", it)
	}
	propCheckSelectionInvariants(t, sel.Ranges(), sel.MainIndex(), fmt.Sprintf("iter %d", it))
}

// propCheckSelectionMapCase checks Selection.Map against the independent oracle
// and returns the change description used.
func propCheckSelectionMapCase(t *testing.T, it int, rng *rand.Rand) *ChangeDesc {
	t.Helper()
	docLen := 20 + rng.IntN(120)
	doc := NewText(bytes.Repeat([]byte("a"), docLen))
	cd := NewChangeSet(doc, propRandChangeSpecs(rng, docLen)...).Desc()
	inRanges := propRandSelectionRanges(rng, docLen, 1+rng.IntN(8))
	sel := NewSelection(inRanges, rng.IntN(len(inRanges)))
	normalized := sel.Ranges()
	mappedInput := make([]SelectionRange, len(normalized))
	for i, r := range normalized {
		mappedInput[i] = propMapSelectionRangeOracle(r, cd)
	}
	wantMapped, wantMappedMain := propNormalizeSelection(mappedInput, sel.MainIndex())
	mapped := sel.Map(cd)
	if got := mapped.Ranges(); !slices.Equal(got, wantMapped) {
		t.Fatalf("iter %d: mapped Ranges() = %+v, want %+v", it, got, wantMapped)
	}
	if mapped.MainIndex() != wantMappedMain {
		t.Fatalf("iter %d: mapped MainIndex() = %d, want %d", it, mapped.MainIndex(), wantMappedMain)
	}
	propCheckSelectionInvariants(t, mapped.Ranges(), mapped.MainIndex(), fmt.Sprintf("iter %d mapped", it))
	propCheckSelectionInDocument(t, it, mapped, cd.NewLen())
	emptyCd := NewChangeSet(doc).Desc()
	if same := sel.Map(emptyCd); same.MainIndex() != sel.MainIndex() || !slices.Equal(same.Ranges(), sel.Ranges()) {
		t.Fatalf("iter %d: Map(empty) changed the selection", it)
	}
	return cd
}

// propMapSelectionRangeOracle maps one range per the documented CM6 rules.
func propMapSelectionRangeOracle(r SelectionRange, cd *ChangeDesc) SelectionRange {
	if r.Empty() {
		p := cd.MapPos(r.From(), int(r.Assoc))
		return SelectionRange{Anchor: p, Head: p, Assoc: r.Assoc}
	}
	from := cd.MapPos(r.From(), 1)
	to := cd.MapPos(r.To(), -1)
	if r.Anchor <= r.Head {
		return SelectionRange{Anchor: from, Head: to, Assoc: r.Assoc}
	}
	return SelectionRange{Anchor: to, Head: from, Assoc: r.Assoc}
}

// propCheckSelectionInDocument checks every range of sel lies in [0, docLen].
func propCheckSelectionInDocument(t *testing.T, it int, sel Selection, docLen int) {
	t.Helper()
	for _, r := range sel.Ranges() {
		for _, p := range []int{r.Anchor, r.Head} {
			if p < 0 || p > docLen {
				t.Fatalf("iter %d: mapped position %d outside [0, %d]", it, p, docLen)
			}
		}
	}
}

// propCheckZeroSelectionCase checks the zero Selection value and its mapping.
func propCheckZeroSelectionCase(t *testing.T, it int, cd *ChangeDesc) {
	t.Helper()
	var zero Selection
	if got := zero.Ranges(); !slices.Equal(got, []SelectionRange{{}}) {
		t.Fatalf("iter %d: zero Ranges() = %+v", it, got)
	}
	if zero.Main() != (SelectionRange{}) || zero.MainIndex() != 0 {
		t.Fatalf("iter %d: zero Main()=%+v MainIndex()=%d", it, zero.Main(), zero.MainIndex())
	}
	zp := cd.MapPos(0, 0)
	zeroMapped := zero.Map(cd)
	if got := zeroMapped.Ranges(); !slices.Equal(got, []SelectionRange{{Anchor: zp, Head: zp, Assoc: 0}}) {
		t.Fatalf("iter %d: zero Map Ranges() = %+v, want cursor at %d", it, got, zp)
	}
	if zeroMapped.MainIndex() != 0 {
		t.Fatalf("iter %d: zero Map MainIndex() = %d", it, zeroMapped.MainIndex())
	}
}

// ---------------------------------------------------------------------------
// Selection / Transaction codecs
// ---------------------------------------------------------------------------

// propSelectionsSame compares two optional selections by observable fields.
func propSelectionsSame(a, b *Selection) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return a.MainIndex() == b.MainIndex() && slices.Equal(a.Ranges(), b.Ranges())
}

// propChangeSetsEqual compares two optional change sets structurally.
func propChangeSetsEqual(a, b *ChangeSet) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	if !slices.Equal(a.desc.sections, b.desc.sections) {
		return false
	}
	if len(a.inserted) != len(b.inserted) {
		return false
	}
	for i := range a.inserted {
		if !bytes.Equal(a.inserted[i], b.inserted[i]) {
			return false
		}
	}
	return true
}

// propTimesEqual compares two timestamps: both zero or the same instant.
func propTimesEqual(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && b.IsZero()
	}
	return a.Equal(b)
}

// propCheckTxEqual compares every exported field of two transactions.
func propCheckTxEqual(t testing.TB, got, want Transaction, label string) {
	t.Helper()
	if !propChangeSetsEqual(got.Changes, want.Changes) {
		t.Fatalf("%s: Changes differ", label)
	}
	if !propSelectionsSame(got.Selection, want.Selection) {
		t.Fatalf("%s: Selection = %+v, want %+v", label, got.Selection, want.Selection)
	}
	if !propSelectionsSame(got.StartSelection, want.StartSelection) {
		t.Fatalf("%s: StartSelection differs", label)
	}
	if got.BaseVersion != want.BaseVersion {
		t.Fatalf("%s: BaseVersion = %d, want %d", label, got.BaseVersion, want.BaseVersion)
	}
	if !propTimesEqual(got.Time, want.Time) {
		t.Fatalf("%s: Time = %v, want %v", label, got.Time, want.Time)
	}
	if got.UserEvent != want.UserEvent {
		t.Fatalf("%s: UserEvent = %q, want %q", label, got.UserEvent, want.UserEvent)
	}
	if got.SkipHistory != want.SkipHistory {
		t.Fatalf("%s: SkipHistory = %v, want %v", label, got.SkipHistory, want.SkipHistory)
	}
	if got.Isolate != want.Isolate {
		t.Fatalf("%s: Isolate = %d, want %d", label, got.Isolate, want.Isolate)
	}
	if got.Remote != want.Remote {
		t.Fatalf("%s: Remote = %v, want %v", label, got.Remote, want.Remote)
	}
	if got.SiteID != want.SiteID {
		t.Fatalf("%s: SiteID = %d, want %d", label, got.SiteID, want.SiteID)
	}
	if got.SeqNo != want.SeqNo {
		t.Fatalf("%s: SeqNo = %d, want %d", label, got.SeqNo, want.SeqNo)
	}
	if got.origin != nil || want.origin != nil {
		t.Fatalf("%s: origin = %v, want nil", label, got.origin)
	}
}

// propRandPos picks a position, sometimes near uint32/varint boundaries.
func propRandSelectionPos(rng *rand.Rand) int {
	switch rng.IntN(6) {
	case 0:
		return 0
	case 1:
		return math.MaxInt32
	case 2:
		return 256 + rng.IntN(256)
	default:
		return rng.IntN(1000)
	}
}

// propRandSelectionPtr builds a random non-nil Selection whose positions fit
// the codec range [0, MaxInt32].
func propRandSelectionPtr(rng *rand.Rand) *Selection {
	count := 1 + rng.IntN(5)
	ranges := make([]SelectionRange, count)
	for i := range ranges {
		a, b := propRandSelectionPos(rng), propRandSelectionPos(rng)
		if rng.IntN(4) == 0 {
			b = a
		}
		ranges[i] = SelectionRange{Anchor: a, Head: b, Assoc: int8(rng.IntN(3) - 1)}
	}
	sel := NewSelection(ranges, rng.IntN(count))
	return &sel
}

// propRandTime returns zero or a timestamp in one of several zones.
func propRandTime(rng *rand.Rand) time.Time {
	if rng.IntN(3) == 0 {
		return time.Time{}
	}
	zone := time.UTC
	switch rng.IntN(3) {
	case 1:
		zone = time.FixedZone("UTC+3", 3*3600)
	case 2:
		zone = time.FixedZone("UTC-5", -5*3600)
	}
	return time.Date(2020+rng.IntN(10), time.Month(1+rng.IntN(12)), 1+rng.IntN(28),
		rng.IntN(24), rng.IntN(60), rng.IntN(60), rng.IntN(1_000_000_000), zone)
}

// propRandTransaction builds a random transaction covering every optional
// field, present or absent.
func propRandTransaction(rng *rand.Rand, it int) Transaction {
	var tx Transaction
	if rng.IntN(4) != 0 {
		docLen := rng.IntN(200)
		doc := NewText(bytes.Repeat([]byte("a"), docLen))
		switch rng.IntN(4) {
		case 0:
			tx.Changes = NewChangeSet(doc)
		default:
			tx.Changes = NewChangeSet(doc, propRandChangeSpecs(rng, docLen)...)
		}
	}
	if rng.IntN(2) == 0 {
		tx.Selection = propRandSelectionPtr(rng)
	}
	if rng.IntN(3) == 0 {
		tx.StartSelection = propRandSelectionPtr(rng)
	}
	tx.BaseVersion = []uint64{0, 1, 255, 256, math.MaxUint64}[rng.IntN(5)]
	tx.Time = propRandTime(rng)
	tx.UserEvent = []string{"", "input.type", "delete.backward", "input.type.compose", "日本語", "é😀"}[rng.IntN(6)]
	tx.SkipHistory = rng.IntN(2) == 0
	tx.Isolate = Isolate(rng.IntN(4))
	tx.Remote = rng.IntN(2) == 0
	if rng.IntN(3) == 0 {
		tx.SiteID = math.MaxUint32
	} else {
		tx.SiteID = rng.Uint32()
	}
	tx.SeqNo = []uint64{0, 1, uint64(it), math.MaxUint64}[rng.IntN(4)]
	return tx
}

// propCheckDecodedSelection verifies invariants of a successfully decoded
// Selection and its round trips.
func propCheckDecodedSelection(t testing.TB, sel *Selection, label string) {
	t.Helper()
	ranges := sel.Ranges()
	propCheckSelectionInvariants(t, ranges, sel.MainIndex(), label)
	binData, err := sel.MarshalBinary()
	if err != nil {
		t.Fatalf("%s: re-MarshalBinary: %v", label, err)
	}
	var binBack Selection
	if err := binBack.UnmarshalBinary(binData); err != nil {
		t.Fatalf("%s: re-UnmarshalBinary: %v", label, err)
	}
	if binBack.MainIndex() != sel.MainIndex() || !slices.Equal(binBack.Ranges(), ranges) {
		t.Fatalf("%s: binary round trip changed selection", label)
	}
	jsonData, err := sel.MarshalJSON()
	if err != nil {
		t.Fatalf("%s: re-MarshalJSON: %v", label, err)
	}
	var jsonBack Selection
	if err := jsonBack.UnmarshalJSON(jsonData); err != nil {
		t.Fatalf("%s: re-UnmarshalJSON: %v", label, err)
	}
	if jsonBack.MainIndex() != sel.MainIndex() || !slices.Equal(jsonBack.Ranges(), ranges) {
		t.Fatalf("%s: JSON round trip changed selection", label)
	}
}

// propCheckDecodedTransaction verifies invariants and round trips of a
// successfully decoded Transaction.
func propCheckDecodedTransaction(t testing.TB, tx *Transaction, label string) {
	t.Helper()
	if tx.Isolate > IsolateFull {
		t.Fatalf("%s: invalid isolate %d", label, tx.Isolate)
	}
	if !utf8.ValidString(tx.UserEvent) {
		t.Fatalf("%s: invalid UTF-8 user event %q", label, tx.UserEvent)
	}
	if tx.Changes != nil {
		propCheckDecodedSetShape(t, tx.Changes, 0, label)
	}
	if tx.Selection != nil {
		propCheckDecodedSelection(t, tx.Selection, label+" selection")
	}
	if tx.StartSelection != nil {
		propCheckDecodedSelection(t, tx.StartSelection, label+" start selection")
	}
	binData, err := tx.MarshalBinary()
	if err != nil {
		t.Fatalf("%s: re-MarshalBinary: %v", label, err)
	}
	var binBack Transaction
	if err := binBack.UnmarshalBinary(binData); err != nil {
		t.Fatalf("%s: re-UnmarshalBinary: %v", label, err)
	}
	propCheckTxEqual(t, binBack, *tx, label+" binary round trip")
	jsonData, err := tx.MarshalJSON()
	if err != nil {
		t.Fatalf("%s: re-MarshalJSON: %v", label, err)
	}
	var jsonBack Transaction
	if err := jsonBack.UnmarshalJSON(jsonData); err != nil {
		t.Fatalf("%s: re-UnmarshalJSON: %v", label, err)
	}
	propCheckTxEqual(t, jsonBack, *tx, label+" JSON round trip")
}

// propMutatedBytes returns a truncated or byte-flipped copy of data.
func propMutatedBytes(rng *rand.Rand, data []byte) []byte {
	out := append([]byte(nil), data...)
	switch rng.IntN(3) {
	case 0:
		if len(out) > 0 {
			out = out[:rng.IntN(len(out))]
		}
	case 1:
		if len(out) > 0 {
			out[rng.IntN(len(out))] ^= byte(1 << rng.IntN(8))
		}
	default:
		out = append(out, byte(rng.IntN(256)))
	}
	return out
}

func TestPropertySelectionTransactionCodecs(t *testing.T) {
	for it := 0; it < propIters(60); it++ {
		rng := pct(0x434F, uint64(it)+1)

		sel := propRandSelectionPtr(rng)
		propCheckDecodedSelection(t, sel, fmt.Sprintf("iter %d selection", it))
		var zero Selection
		propCheckDecodedSelection(t, &zero, fmt.Sprintf("iter %d zero selection", it))

		tx := propRandTransaction(rng, it)
		label := fmt.Sprintf("iter %d transaction", it)
		binData, err := tx.MarshalBinary()
		if err != nil {
			t.Fatalf("%s: MarshalBinary: %v", label, err)
		}
		var binBack Transaction
		if err := binBack.UnmarshalBinary(binData); err != nil {
			t.Fatalf("%s: UnmarshalBinary: %v", label, err)
		}
		propCheckTxEqual(t, binBack, tx, label+" binary")

		jsonData, err := tx.MarshalJSON()
		if err != nil {
			t.Fatalf("%s: MarshalJSON: %v", label, err)
		}
		var jsonBack Transaction
		if err := jsonBack.UnmarshalJSON(jsonData); err != nil {
			t.Fatalf("%s: UnmarshalJSON: %v", label, err)
		}
		propCheckTxEqual(t, jsonBack, tx, label+" JSON")

		// JSON round trip of the binary-decoded value preserves fields.
		binJSON, err := binBack.MarshalJSON()
		if err != nil {
			t.Fatalf("%s: binBack MarshalJSON: %v", label, err)
		}
		var binViaJSON Transaction
		if err := binViaJSON.UnmarshalJSON(binJSON); err != nil {
			t.Fatalf("%s: binBack UnmarshalJSON: %v", label, err)
		}
		propCheckTxEqual(t, binViaJSON, binBack, label+" binary via JSON")

		// Malformed random and mutated bytes never panic.
		for k := 0; k < 30; k++ {
			raw := make([]byte, rng.IntN(48))
			for j := range raw {
				raw[j] = byte(rng.IntN(256))
			}
			propTryDecodeBytes(t, raw, fmt.Sprintf("%s random %d", label, k))
			propTryDecodeBytes(t, propMutatedBytes(rng, binData), fmt.Sprintf("%s bin-mut %d", label, k))
			propTryDecodeBytes(t, propMutatedBytes(rng, jsonData), fmt.Sprintf("%s json-mut %d", label, k))
		}
	}
}

// propTryDecodeBytes feeds raw to all four codec decoders; decoding must not
// panic and any success must satisfy the invariants.
func propTryDecodeBytes(t *testing.T, raw []byte, label string) {
	t.Helper()
	var selBin Selection
	if err := selBin.UnmarshalBinary(raw); err == nil {
		propCheckDecodedSelection(t, &selBin, label+" sel binary")
	}
	var selJSON Selection
	if err := selJSON.UnmarshalJSON(raw); err == nil {
		propCheckDecodedSelection(t, &selJSON, label+" sel JSON")
	}
	var txBin Transaction
	if err := txBin.UnmarshalBinary(raw); err == nil {
		propCheckDecodedTransaction(t, &txBin, label+" tx binary")
	}
	var txJSON Transaction
	if err := txJSON.UnmarshalJSON(raw); err == nil {
		propCheckDecodedTransaction(t, &txJSON, label+" tx JSON")
	}
}

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

// propUserEvents is the pool of transaction user events used by the model
// property tests.
var propUserEvents = []string{"", "input.type", "input.type.compose", "delete.backward", "paste", "日本語 é😀"}

// propModelNotice is one recorded subscriber notification.
type propModelNotice struct {
	prev, next         *Text
	prevData, nextData string
	prevVer, nextVer   uint64
	tx                 Transaction
}

// propModelState drives random transactions through a Model while tracking an
// independent []byte oracle and the recorded notifications.
type propModelState struct {
	t       *testing.T
	rng     *rand.Rand
	m       *Model
	oracle  string
	notices []propModelNotice
}

// propRandomSelection builds a *Selection with 1..3 ranges on rune boundaries.
func propRandomSelection(rng *rand.Rand, doc string) *Selection {
	bounds := runeBoundaries(doc)
	n := 1 + rng.IntN(3)
	ranges := make([]SelectionRange, n)
	for i := 0; i < n; i++ {
		a := bounds[rng.IntN(len(bounds))]
		b := bounds[rng.IntN(len(bounds))]
		ranges[i] = SelectionRange{Anchor: a, Head: b, Assoc: int8(rng.IntN(3) - 1)}
	}
	sel := NewSelection(ranges, rng.IntN(n))
	return &sel
}

// propRandomEventName picks a random user event.
func (s *propModelState) propRandomEventName() string {
	return propUserEvents[s.rng.IntN(len(propUserEvents))]
}

// propRandomTime returns zero or a fixed timestamp.
func (s *propModelState) propRandomTime() time.Time {
	if s.rng.IntN(2) == 0 {
		return time.Time{}
	}
	return time.Date(2026, time.Month(1+s.rng.IntN(12)), 1+s.rng.IntN(28),
		s.rng.IntN(24), s.rng.IntN(60), s.rng.IntN(60), s.rng.IntN(1_000_000_000),
		time.FixedZone("UTC+3", 3*3600))
}

// checkNotice verifies the latest notification of a successful Apply.
func (s *propModelState) checkNotice(beforeLen int, prev, next *Text, wantNextData string,
	sent Transaction, sentSnap Transaction, beforeApply, afterApply time.Time, fixedTime time.Time) {
	s.t.Helper()
	if len(s.notices) != beforeLen+1 {
		s.t.Fatalf("notices = %d, want %d", len(s.notices), beforeLen+1)
	}
	notice := s.notices[beforeLen]
	if notice.prev != prev || notice.next != next {
		s.t.Fatalf("notice pointers prev=%p next=%p, want %p/%p", notice.prev, notice.next, prev, next)
	}
	if notice.prevData != s.oracle {
		s.t.Fatalf("previous snapshot bytes changed: %q, want %q", notice.prevData, s.oracle)
	}
	if notice.nextData != wantNextData {
		s.t.Fatalf("next snapshot bytes = %q, want %q", notice.nextData, wantNextData)
	}
	if notice.prevVer != prev.Version() || notice.nextVer != next.Version() {
		s.t.Fatalf("notice versions %d/%d, want %d/%d", notice.prevVer, notice.nextVer, prev.Version(), next.Version())
	}
	got := notice.tx
	if !propChangeSetsEqual(got.Changes, sentSnap.Changes) ||
		!propSelectionsSame(got.Selection, sentSnap.Selection) ||
		!propSelectionsSame(got.StartSelection, sentSnap.StartSelection) ||
		got.BaseVersion != sentSnap.BaseVersion ||
		got.UserEvent != sentSnap.UserEvent ||
		got.SkipHistory != sentSnap.SkipHistory ||
		got.Isolate != sentSnap.Isolate ||
		got.Remote != sentSnap.Remote ||
		got.SiteID != sentSnap.SiteID ||
		got.SeqNo != sentSnap.SeqNo {
		s.t.Fatalf("notified transaction differs from the sent one: %+v vs %+v", got, sentSnap)
	}
	if fixedTime.IsZero() {
		if got.Time.IsZero() {
			s.t.Fatalf("notified Time was not filled")
		}
		if got.Time.Before(beforeApply) || got.Time.After(afterApply) {
			s.t.Fatalf("notified Time %v outside [%v, %v]", got.Time, beforeApply, afterApply)
		}
	} else if !got.Time.Equal(fixedTime) {
		s.t.Fatalf("notified Time = %v, want %v", got.Time, fixedTime)
	}
	if sent.Time.IsZero() != sentSnap.Time.IsZero() || !propTimesEqual(sent.Time, sentSnap.Time) {
		s.t.Fatalf("caller transaction Time mutated to %v", sent.Time)
	}
}

// applyChange applies a random valid change transaction.
func (s *propModelState) applyChange() {
	s.t.Helper()
	cur := s.m.Text()
	specs := randomSpecs(s.rng, cur, s.oracle)
	changeSpecs := make([]ChangeSpec, len(specs))
	edits := make([]propEdit, len(specs))
	for i, sp := range specs {
		changeSpecs[i] = ChangeSpec{From: sp.from, To: sp.to, Insert: sp.insert}
		edits[i] = propEdit(sp)
	}
	cs := NewChangeSet(cur, changeSpecs...)
	if cs.Empty() {
		changeSpecs = []ChangeSpec{{From: 0, To: 0, Insert: []byte("Z")}}
		edits = []propEdit{{from: 0, to: 0, insert: []byte("Z")}}
		cs = NewChangeSet(cur, changeSpecs...)
	}
	want := string(propSplice([]byte(s.oracle), edits))
	if cs.NewLen() != len(want) {
		s.t.Fatalf("test setup: change new length %d != oracle length %d", cs.NewLen(), len(want))
	}

	var nextSel, startSel *Selection
	if s.rng.IntN(2) == 0 {
		nextSel = propRandomSelection(s.rng, want)
	}
	if s.rng.IntN(3) == 0 {
		startSel = propRandomSelection(s.rng, s.oracle)
	}
	fixedTime := s.propRandomTime()
	tx := &Transaction{
		Changes:        cs,
		Selection:      nextSel,
		StartSelection: startSel,
		BaseVersion:    cur.Version(),
		Time:           fixedTime,
		UserEvent:      s.propRandomEventName(),
		SkipHistory:    s.rng.IntN(2) == 0,
		Isolate:        Isolate(s.rng.IntN(4)),
		Remote:         s.rng.IntN(2) == 0,
		SiteID:         s.rng.Uint32(),
		SeqNo:          s.rng.Uint64(),
	}
	snap := *tx
	before := len(s.notices)
	beforeApply := time.Now()
	got, err := s.m.Apply(tx)
	afterApply := time.Now()
	if err != nil {
		s.t.Fatalf("Apply: %v", err)
	}
	if *tx != snap {
		s.t.Fatalf("Apply mutated the caller transaction: %+v vs %+v", *tx, snap)
	}
	if got != s.m.Text() {
		s.t.Fatalf("Apply returned %p, model holds %p", got, s.m.Text())
	}
	if string(got.Bytes()) != want {
		s.t.Fatalf("Apply result = %q, want %q", got.Bytes(), want)
	}
	if got.Version() <= cur.Version() {
		s.t.Fatalf("version did not advance: %d after %d", got.Version(), cur.Version())
	}
	s.checkNotice(before, cur, got, want, *tx, snap, beforeApply, afterApply, fixedTime)
	s.oracle = want
}

// applySelectionOnly applies a selection-only transaction.
func (s *propModelState) applySelectionOnly() {
	s.t.Helper()
	cur := s.m.Text()
	sel := propRandomSelection(s.rng, s.oracle)
	var changes *ChangeSet
	if s.rng.IntN(2) == 0 {
		changes = NewChangeSet(cur)
	}
	fixedTime := s.propRandomTime()
	tx := &Transaction{
		Changes:     changes,
		Selection:   sel,
		BaseVersion: cur.Version(),
		Time:        fixedTime,
		UserEvent:   s.propRandomEventName(),
	}
	snap := *tx
	before := len(s.notices)
	beforeApply := time.Now()
	got, err := s.m.Apply(tx)
	afterApply := time.Now()
	if err != nil {
		s.t.Fatalf("selection-only Apply: %v", err)
	}
	if *tx != snap {
		s.t.Fatalf("selection-only Apply mutated the caller transaction")
	}
	if got != cur || s.m.Text() != cur {
		s.t.Fatalf("selection-only Apply published a new snapshot")
	}
	if got.Version() != cur.Version() {
		s.t.Fatalf("selection-only Apply changed version %d -> %d", cur.Version(), got.Version())
	}
	s.checkNotice(before, cur, cur, s.oracle, *tx, snap, beforeApply, afterApply, fixedTime)
}

// applyInvalid applies a rejected transaction and verifies nothing changed.
func (s *propModelState) applyInvalid() {
	s.t.Helper()
	cur := s.m.Text()
	before := len(s.notices)
	versions := cur.Version()
	data := s.oracle

	var tx *Transaction
	var wantErr error
	label := ""
	switch s.rng.IntN(5) {
	case 0:
		label = "stale version"
		tx = &Transaction{BaseVersion: cur.Version() + 1, Selection: propRandomSelection(s.rng, s.oracle)}
		wantErr = ErrStaleVersion
	case 1:
		label = "out of range selection"
		bad := SingleSelection(cur.Len()+1, cur.Len()+1)
		tx = &Transaction{BaseVersion: cur.Version(), Selection: &bad}
		wantErr = ErrInvalidPosition
	case 2:
		label = "mid-rune selection"
		idx := -1
		for i := 0; i < len(s.oracle); i++ {
			if s.oracle[i]&0xC0 == 0x80 {
				idx = i
				break
			}
		}
		if idx < 0 {
			// No multi-byte rune: fall back to an out-of-range selection.
			bad := SingleSelection(cur.Len()+1, cur.Len()+1)
			tx = &Transaction{BaseVersion: cur.Version(), Selection: &bad}
			wantErr = ErrInvalidPosition
			label = "out of range selection (no multibyte rune)"
			break
		}
		bad := SingleSelection(idx, idx)
		tx = &Transaction{BaseVersion: cur.Version(), Selection: &bad}
		wantErr = ErrInvalidPosition
	case 3:
		label = "length mismatch"
		other := NewText(bytes.Repeat([]byte("a"), cur.Len()+1))
		cs := NewChangeSet(other, ChangeSpec{From: 0, To: 0, Insert: []byte("q")})
		tx = &Transaction{Changes: cs, BaseVersion: cur.Version()}
		wantErr = ErrLengthMismatch
	case 4:
		label = "invalid inserted text"
		bad := &ChangeSet{desc: ChangeDesc{sections: []int32{int32(cur.Len()), 3}}}
		tx = &Transaction{Changes: bad, BaseVersion: cur.Version()}
		wantErr = ErrInvalidText
	}
	next, err := s.m.Apply(tx)
	if err == nil {
		s.t.Fatalf("%s: Apply succeeded, want error", label)
	}
	if wantErr != nil && !errors.Is(err, wantErr) {
		s.t.Fatalf("%s: error = %v, want errors.Is %v", label, err, wantErr)
	}
	if next != nil {
		s.t.Fatalf("%s: Apply returned a snapshot on error", label)
	}
	if s.m.Text() != cur || s.m.Text().Version() != versions || string(s.m.Text().Bytes()) != data {
		s.t.Fatalf("%s: failed Apply changed the model", label)
	}
	if len(s.notices) != before {
		s.t.Fatalf("%s: failed Apply notified %d subscribers", label, len(s.notices)-before)
	}
	// nil transaction is rejected too.
	if next, err := s.m.Apply(nil); err == nil || next != nil {
		s.t.Fatalf("Apply(nil) = %v, %v; want error", next, err)
	}
	if len(s.notices) != before {
		s.t.Fatalf("Apply(nil) notified subscribers")
	}
}

// compact runs Model.Compact and verifies it is silent.
func (s *propModelState) compact() {
	s.t.Helper()
	old := s.m.Text()
	before := len(s.notices)
	s.m.Compact()
	now := s.m.Text()
	if len(s.notices) != before {
		s.t.Fatalf("Compact notified %d subscribers", len(s.notices)-before)
	}
	if string(now.Bytes()) != s.oracle {
		s.t.Fatalf("Compact content = %q, want %q", now.Bytes(), s.oracle)
	}
	if now.Version() != old.Version() {
		s.t.Fatalf("Compact version = %d, want %d", now.Version(), old.Version())
	}
	if string(old.Bytes()) != s.oracle {
		s.t.Fatalf("Compact changed the old snapshot")
	}
}

func TestPropertyModel(t *testing.T) {
	for it := 0; it < propIters(40); it++ {
		rng := pct(0x4D4F, uint64(it)+1)
		doc := randomTokenString(rng, 10+rng.IntN(80))
		m := NewModel(NewText([]byte(doc)))
		st := &propModelState{t: t, rng: rng, m: m, oracle: doc}
		unsub := m.Subscribe(func(prev, next *Text, tx Transaction) {
			st.notices = append(st.notices, propModelNotice{
				prev: prev, next: next,
				prevData: string(prev.Bytes()), nextData: string(next.Bytes()),
				prevVer: prev.Version(), nextVer: next.Version(),
				tx: tx,
			})
		})

		for step := 0; step < propIters(25); step++ {
			switch rng.IntN(10) {
			case 0, 1, 2, 3, 4, 5:
				st.applyChange()
			case 6, 7:
				st.applySelectionOnly()
			case 8:
				st.applyInvalid()
			default:
				st.compact()
			}
		}

		// Notifications arrive in apply order with consistent data.
		for i := 1; i < len(st.notices); i++ {
			prev, cur := st.notices[i-1], st.notices[i]
			if prev.nextData != cur.prevData {
				t.Fatalf("iter %d: notice %d nextData %q != notice %d prevData %q",
					it, i-1, prev.nextData, i, cur.prevData)
			}
			if prev.nextVer != cur.prevVer {
				t.Fatalf("iter %d: notice %d nextVer %d != notice %d prevVer %d",
					it, i-1, prev.nextVer, i, cur.prevVer)
			}
		}
		if got := string(m.Text().Bytes()); got != st.oracle {
			t.Fatalf("iter %d: final model text = %q, want %q", it, got, st.oracle)
		}

		// Unsubscribe stops notifications and is idempotent.
		unsub()
		unsub()
		before := len(st.notices)
		sel := SingleSelection(0, 0)
		cur := m.Text()
		if _, err := m.Apply(&Transaction{Selection: &sel, BaseVersion: cur.Version()}); err != nil {
			t.Fatalf("iter %d: selection-only Apply after unsubscribe: %v", it, err)
		}
		if len(st.notices) != before {
			t.Fatalf("iter %d: unsubscribed subscriber was notified", it)
		}
	}
}

// TestPropertyModelReentrantAndPanic verifies re-entrant Apply and subscriber
// panic semantics across seeded variants of insertion text and panic on/off.
func TestPropertyModelReentrantAndPanic(t *testing.T) {
	for it := 0; it < propIters(12); it++ {
		propModelReentrantCase(t, it)
	}
}

// propReentrant holds the state of one re-entrant Apply scenario.
type propReentrant struct {
	t         *testing.T
	it        int
	m         *Model
	panicMode bool
	innerIns  []byte
	log       []string
	innerErr  error
	nested    bool
}

// onA is the first subscriber: on an outer transaction it re-enters Apply.
func (r *propReentrant) onA(_, next *Text, tx Transaction) {
	r.log = append(r.log, "A:"+tx.UserEvent+":start")
	if tx.UserEvent == "outer" && !r.nested {
		r.runNested(next)
	}
	r.log = append(r.log, "A:"+tx.UserEvent+":end")
}

// runNested applies the nested transaction and checks that its notification
// has not been delivered yet when the nested Apply returns.
func (r *propReentrant) runNested(next *Text) {
	r.nested = true
	innerCS := NewChangeSet(next, ChangeSpec{From: 0, To: 0, Insert: r.innerIns})
	_, r.innerErr = r.m.Apply(&Transaction{
		Changes:     innerCS,
		BaseVersion: next.Version(),
		UserEvent:   "inner",
	})
	for _, e := range r.log {
		if strings.HasPrefix(e, "A:inner") || strings.HasPrefix(e, "B:inner") {
			r.t.Errorf("iter %d: nested notification delivered before nested Apply returned: %v", r.it, r.log)
		}
	}
	r.log = append(r.log, "A:outer:after-inner")
	if r.panicMode {
		panic("boom")
	}
}

// onB is the second subscriber.
func (r *propReentrant) onB(_, _ *Text, tx Transaction) {
	r.log = append(r.log, "B:"+tx.UserEvent)
}

// apply calls Apply and reports whether a subscriber panic propagated.
func (r *propReentrant) apply(tx *Transaction) (panicked bool, err error) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	_, err = r.m.Apply(tx)
	return panicked, err
}

// propModelReentrantCase runs one seeded scenario.
func propModelReentrantCase(t *testing.T, it int) {
	t.Helper()
	rng := pct(0x5245, uint64(it)+1)
	outerIns := []byte{byte('Y' + rng.IntN(3))}
	innerIns := []byte{byte('X' + rng.IntN(3))}
	thirdIns := []byte{byte('0' + rng.IntN(3))}
	doc := NewText([]byte("ab"))
	m := NewModel(doc)
	h := &propReentrant{t: t, it: it, m: m, panicMode: it%2 == 1, innerIns: innerIns}
	m.Subscribe(h.onA)
	m.Subscribe(h.onB)

	outerCS := NewChangeSet(doc, ChangeSpec{From: 2, To: 2, Insert: outerIns})
	panicked, outerErr := h.apply(&Transaction{
		Changes:     outerCS,
		BaseVersion: doc.Version(),
		UserEvent:   "outer",
	})
	if h.nested && h.innerErr != nil {
		t.Fatalf("iter %d: nested Apply error: %v", it, h.innerErr)
	}
	if h.panicMode {
		h.verifyPanicked(it, panicked, outerErr, outerIns, thirdIns)
		return
	}
	h.verifyNormal(it, panicked, outerErr, outerIns)
}

// propCheckLog compares the recorded notification log to want.
func propCheckLog(t *testing.T, it int, log []string, what, want string) {
	t.Helper()
	if got := strings.Join(log, ","); got != want {
		t.Fatalf("iter %d: %s log = %s, want %s", it, what, got, want)
	}
}

// verifyNormal checks the non-panic scenario.
func (r *propReentrant) verifyNormal(it int, panicked bool, outerErr error, outerIns []byte) {
	r.t.Helper()
	if panicked {
		r.t.Fatalf("iter %d: unexpected panic", it)
	}
	if outerErr != nil {
		r.t.Fatalf("iter %d: outer Apply error: %v", it, outerErr)
	}
	wantLog := "A:outer:start,A:outer:after-inner,A:outer:end,B:outer,A:inner:start,A:inner:end,B:inner"
	propCheckLog(r.t, it, r.log, "", wantLog)
	wantText := string(r.innerIns) + "ab" + string(outerIns)
	if got := string(r.m.Text().Bytes()); got != wantText {
		r.t.Fatalf("iter %d: text = %q, want %q", it, got, wantText)
	}
}

// verifyPanicked checks the panic scenario and the delivery of queued notices
// by the next Apply.
func (r *propReentrant) verifyPanicked(it int, panicked bool, outerErr error, outerIns, thirdIns []byte) {
	r.t.Helper()
	if !panicked {
		r.t.Fatalf("iter %d: subscriber panic did not propagate", it)
	}
	if outerErr != nil {
		r.t.Fatalf("iter %d: outer Apply returned error: %v", it, outerErr)
	}
	wantText := string(r.innerIns) + "ab" + string(outerIns)
	if got := string(r.m.Text().Bytes()); got != wantText {
		r.t.Fatalf("iter %d: text after panic = %q, want %q", it, got, wantText)
	}
	propCheckLog(r.t, it, r.log, "after panic", "A:outer:start,A:outer:after-inner,B:outer")
	// The queued nested notification is delivered by the next Apply before
	// its own notification.
	cur := r.m.Text()
	thirdCS := NewChangeSet(cur, ChangeSpec{From: cur.Len(), To: cur.Len(), Insert: thirdIns})
	if _, err := r.m.Apply(&Transaction{
		Changes:     thirdCS,
		BaseVersion: cur.Version(),
		UserEvent:   "third",
	}); err != nil {
		r.t.Fatalf("iter %d: recovery Apply: %v", it, err)
	}
	propCheckLog(r.t, it, r.log, "after recovery",
		"A:outer:start,A:outer:after-inner,B:outer,A:inner:start,A:inner:end,B:inner,A:third:start,A:third:end,B:third")
	wantText += string(thirdIns)
	if got := string(r.m.Text().Bytes()); got != wantText {
		r.t.Fatalf("iter %d: text after recovery = %q, want %q", it, got, wantText)
	}
}
