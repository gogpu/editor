package document

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
)

// rsValue is the test RangeValue used by the range set tests.
type rsValue struct {
	name      string
	startSide int
	endSide   int
	point     bool
	mapMode   MapMode
}

// RangeSpec implements RangeValue.
func (v rsValue) RangeSpec() RangeSpec {
	return RangeSpec{StartSide: v.startSide, EndSide: v.endSide, Point: v.point, MapMode: v.mapMode}
}

// Equal implements RangeValue.
func (v rsValue) Equal(other rsValue) bool { return v == other }

// rsRange builds a non-point range with the default sides start 1, end -1.
func rsRange(from, to int, name string) Range[rsValue] {
	return Range[rsValue]{From: from, To: to, Value: rsValue{name: name, startSide: 1, endSide: -1}}
}

// rsPoint builds a point range at pos with the given sides and map mode.
func rsPoint(pos int, name string, startSide, endSide int, mode MapMode) Range[rsValue] {
	return Range[rsValue]{
		From: pos,
		To:   pos,
		Value: rsValue{
			name:      name,
			startSide: startSide,
			endSide:   endSide,
			point:     true,
			mapMode:   mode,
		},
	}
}

// rsCollectJSON formats ranges yielded by Between for comparison.
func rsBetweenNames(rs *RangeSet[rsValue], from, to int) []string {
	var names []string
	for r := range rs.Between(from, to) {
		names = append(names, fmt.Sprintf("%s:%d-%d", r.Value.name, r.From, r.To))
	}
	return names
}

// rsCursorNames drains a cursor into formatted range strings.
func rsCursorNames(c *RangeCursor[rsValue]) []string {
	var names []string
	for c.Next() {
		r := c.Range()
		names = append(names, fmt.Sprintf("%s:%d-%d", r.Value.name, r.From, r.To))
	}
	return names
}

// rsExpectPanic fails unless fn panics with a message containing substr.
func rsExpectPanic(t *testing.T, name, substr string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("%s: expected panic", name)
		}
		if substr != "" {
			if msg := fmt.Sprint(r); !strings.Contains(msg, substr) {
				t.Fatalf("%s: panic %q does not contain %q", name, msg, substr)
			}
		}
	}()
	fn()
}

// rsEqualStrings compares two string slices.
func rsEqualStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
}

func TestRangeSetNilReceiver(t *testing.T) {
	var rs *RangeSet[rsValue]
	if got := rs.Size(); got != 0 {
		t.Fatalf("nil Size() = %d, want 0", got)
	}
	if got := rsBetweenNames(rs, 0, 100); len(got) != 0 {
		t.Fatalf("nil Between yielded %v", got)
	}
	c := rs.Cursor(0)
	if c.Next() {
		t.Fatalf("nil Cursor Next() = true")
	}
	rsExpectPanic(t, "Range after exhausted nil cursor", "", func() { c.Range() })
	c.Goto(5)
	if c.Next() {
		t.Fatalf("nil Cursor Next() after Goto = true")
	}
	doc := NewText([]byte("abc"))
	cd := NewChangeSet(doc, ChangeSpec{From: 1, To: 1, Insert: []byte("x")}).Desc()
	if got := rs.Map(cd); got != nil {
		t.Fatalf("nil Map() = %v, want nil", got)
	}
	if got := rs.Update(RangeUpdate[rsValue]{}); got != nil {
		t.Fatalf("nil Update(empty) = %v, want nil", got)
	}
	filterCalled := false
	got := rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{
		From: 0, To: 10, Keep: func(int, int, rsValue) bool { filterCalled = true; return true },
	}})
	if got != nil || filterCalled {
		t.Fatalf("nil Update(filter) = %v filterCalled=%v", got, filterCalled)
	}
	added := rs.Update(RangeUpdate[rsValue]{Add: []Range[rsValue]{rsRange(1, 2, "a")}})
	if added.Size() != 1 {
		t.Fatalf("nil Update(add) Size() = %d, want 1", added.Size())
	}
}

func TestNewRangeSetQuery(t *testing.T) {
	ranges := []Range[rsValue]{rsRange(0, 1, "a"), rsRange(2, 3, "b"), rsRange(4, 5, "c")}
	rs := NewRangeSet(ranges, false)
	if rs.Size() != 3 {
		t.Fatalf("Size() = %d, want 3", rs.Size())
	}
	rsEqualStrings(t, "Between(0,10)", rsBetweenNames(rs, 0, 10), []string{"a:0-1", "b:2-3", "c:4-5"})
	rsEqualStrings(t, "Between(1,1)", rsBetweenNames(rs, 1, 1), []string{"a:0-1"})
	rsEqualStrings(t, "Between(1,2)", rsBetweenNames(rs, 1, 2), []string{"a:0-1", "b:2-3"})
	rsEqualStrings(t, "Between(2,3)", rsBetweenNames(rs, 2, 3), []string{"b:2-3"})
	if got := rsBetweenNames(rs, 100, 200); len(got) != 0 {
		t.Fatalf("Between(100,200) = %v", got)
	}
	rsEqualStrings(t, "Cursor(0)", rsCursorNames(rs.Cursor(0)), []string{"a:0-1", "b:2-3", "c:4-5"})
	// Cursor includes ranges ending exactly at from.
	rsEqualStrings(t, "Cursor(1)", rsCursorNames(rs.Cursor(1)), []string{"a:0-1", "b:2-3", "c:4-5"})
	rsEqualStrings(t, "Cursor(2)", rsCursorNames(rs.Cursor(2)), []string{"b:2-3", "c:4-5"})
	rsEqualStrings(t, "Cursor(5)", rsCursorNames(rs.Cursor(5)), []string{"c:4-5"})
	rsEqualStrings(t, "Cursor(6)", rsCursorNames(rs.Cursor(6)), []string{})
	rsEqualStrings(t, "Cursor(100)", rsCursorNames(rs.Cursor(100)), []string{})
}

func TestRangeSetBetweenStops(t *testing.T) {
	rs := NewRangeSet([]Range[rsValue]{rsRange(0, 1, "a"), rsRange(2, 3, "b"), rsRange(4, 5, "c")}, false)
	count := 0
	for range rs.Between(0, 10) {
		count++
		break
	}
	if count != 1 {
		t.Fatalf("break count = %d, want 1", count)
	}
	// Stop from a later chunk.
	many := make([]Range[rsValue], 0, 300)
	for i := 0; i < 300; i++ {
		many = append(many, rsRange(i*2, i*2+1, strconv.Itoa(i)))
	}
	big := NewRangeSet(many, false)
	count = 0
	for range big.Between(0, 1000) {
		count++
		if count == 255 {
			break
		}
	}
	if count != 255 {
		t.Fatalf("break across chunks count = %d, want 255", count)
	}
}

func TestNewRangeSetChunksAndLayers(t *testing.T) {
	many := make([]Range[rsValue], 0, 600)
	for i := 0; i < 600; i++ {
		many = append(many, rsRange(i*2, i*2+1, strconv.Itoa(i)))
	}
	rs := NewRangeSet(many, false)
	if rs.Size() != 600 {
		t.Fatalf("Size() = %d, want 600", rs.Size())
	}
	if len(rs.chunks) != 3 {
		t.Fatalf("chunks = %d, want 3", len(rs.chunks))
	}
	if rs.nextLayer != nil {
		t.Fatalf("unexpected next layer")
	}
	if got := len(rsBetweenNames(rs, 0, 2000)); got != 600 {
		t.Fatalf("Between count = %d, want 600", got)
	}
	names := rsCursorNames(rs.Cursor(0))
	if len(names) != 600 || names[0] != "0:0-1" || names[599] != "599:1198-1199" {
		t.Fatalf("cursor names len=%d first=%q last=%q", len(names), names[0], names[len(names)-1])
	}

	// Overlapping ranges spill into the next layer.
	overlap := NewRangeSet([]Range[rsValue]{
		rsRange(0, 10, "a"),
		rsRange(2, 5, "b"),
		rsRange(6, 8, "c"),
	}, false)
	if overlap.Size() != 3 {
		t.Fatalf("overlap Size() = %d, want 3", overlap.Size())
	}
	if overlap.nextLayer == nil {
		t.Fatalf("overlap has no next layer")
	}
	rsEqualStrings(t, "overlap Between", rsBetweenNames(overlap, 0, 20), []string{"a:0-10", "b:2-5", "c:6-8"})
	rsEqualStrings(t, "overlap Cursor", rsCursorNames(overlap.Cursor(0)), []string{"a:0-10", "b:2-5", "c:6-8"})
}

func TestNewRangeSetPanics(t *testing.T) {
	rsExpectPanic(t, "misordered from", "sorted", func() {
		NewRangeSet([]Range[rsValue]{rsRange(8, 9, "a"), rsRange(7, 10, "b")}, false)
	})
	rsExpectPanic(t, "misordered side", "sorted", func() {
		NewRangeSet([]Range[rsValue]{
			rsPoint(1, "a", 1, 1, MapSimple),
			rsPoint(1, "b", -1, -1, MapSimple),
		}, false)
	})
	rsExpectPanic(t, "negative from", "invalid range", func() {
		NewRangeSet([]Range[rsValue]{rsRange(-1, 2, "a")}, false)
	})
	rsExpectPanic(t, "to below from", "invalid range", func() {
		NewRangeSet([]Range[rsValue]{rsRange(3, 2, "a")}, false)
	})
	if strconv.IntSize == 64 {
		// Values above MaxInt32 do not fit in int on 32-bit platforms.
		one := 1
		over := int(math.MaxInt32) + one
		rsExpectPanic(t, "to above MaxInt32", "invalid range", func() {
			NewRangeSet([]Range[rsValue]{Range[rsValue]{From: 0, To: over, Value: rsValue{name: "a"}}}, false)
		})
	}
}

func TestNewRangeSetSortCopy(t *testing.T) {
	input := []Range[rsValue]{rsRange(4, 5, "c"), rsRange(0, 1, "a"), rsRange(2, 3, "b")}
	original := append([]Range[rsValue](nil), input...)
	rs := NewRangeSet(input, true)
	rsEqualStrings(t, "sorted Cursor", rsCursorNames(rs.Cursor(0)), []string{"a:0-1", "b:2-3", "c:4-5"})
	for i := range input {
		if input[i] != original[i] {
			t.Fatalf("input slice mutated at %d: %+v, want %+v", i, input[i], original[i])
		}
	}

	sorted := []Range[rsValue]{rsRange(0, 1, "a"), rsRange(2, 3, "b")}
	rs2 := NewRangeSet(sorted, true)
	if rs2.Size() != 2 {
		t.Fatalf("sorted input Size() = %d, want 2", rs2.Size())
	}
}

func TestRangeSetBuilder(t *testing.T) {
	var b RangeSetBuilder[rsValue]
	b.Add(0, 2, rsValue{name: "a", startSide: 1, endSide: -1})
	b.Add(2, 4, rsValue{name: "b", startSide: 1, endSide: -1})
	rs := b.Finish()
	if rs.Size() != 2 {
		t.Fatalf("Size() = %d, want 2", rs.Size())
	}
	rsEqualStrings(t, "builder Cursor", rsCursorNames(rs.Cursor(0)), []string{"a:0-2", "b:2-4"})

	rsExpectPanic(t, "Add after Finish", "Finish", func() {
		b.Add(4, 5, rsValue{name: "c", startSide: 1, endSide: -1})
	})
	rsExpectPanic(t, "Finish twice", "Finish", func() { b.Finish() })

	var empty RangeSetBuilder[rsValue]
	if got := empty.Finish(); got.Size() != 0 {
		t.Fatalf("empty builder Size() = %d, want 0", got.Size())
	}

	rsExpectPanic(t, "Add misordered", "sorted", func() {
		var mb RangeSetBuilder[rsValue]
		mb.Add(5, 6, rsValue{name: "a", startSide: 1, endSide: -1})
		mb.Add(1, 2, rsValue{name: "b", startSide: 1, endSide: -1})
	})
	rsExpectPanic(t, "Add invalid range", "invalid range", func() {
		var mb RangeSetBuilder[rsValue]
		mb.Add(5, 2, rsValue{name: "a", startSide: 1, endSide: -1})
	})

	// Builder spill into a next layer.
	var ob RangeSetBuilder[rsValue]
	ob.Add(0, 10, rsValue{name: "a", startSide: 1, endSide: -1})
	ob.Add(2, 5, rsValue{name: "b", startSide: 1, endSide: -1})
	ob.Add(6, 8, rsValue{name: "c", startSide: 1, endSide: -1})
	layerSet := ob.Finish()
	if layerSet.Size() != 3 || layerSet.nextLayer == nil {
		t.Fatalf("builder spill Size()=%d nextLayer=%v", layerSet.Size(), layerSet.nextLayer != nil)
	}
	rsEqualStrings(t, "builder spill Between", rsBetweenNames(layerSet, 0, 20), []string{"a:0-10", "b:2-5", "c:6-8"})
}

func TestRangeSetUpdateNoOpAndSort(t *testing.T) {
	rs := NewRangeSet([]Range[rsValue]{rsRange(0, 1, "a")}, false)
	if got := rs.Update(RangeUpdate[rsValue]{}); got != rs {
		t.Fatalf("empty update changed the set pointer")
	}
	if got := rs.Update(RangeUpdate[rsValue]{Sort: true}); got != rs {
		t.Fatalf("sort-only update changed the set pointer")
	}

	add := []Range[rsValue]{rsRange(4, 5, "d"), rsRange(2, 3, "c")}
	original := append([]Range[rsValue](nil), add...)
	var empty *RangeSet[rsValue]
	got := empty.Update(RangeUpdate[rsValue]{Add: add, Sort: true})
	if got.Size() != 2 {
		t.Fatalf("sorted update Size() = %d, want 2", got.Size())
	}
	rsEqualStrings(t, "sorted update Cursor", rsCursorNames(got.Cursor(0)), []string{"c:2-3", "d:4-5"})
	for i := range add {
		if add[i] != original[i] {
			t.Fatalf("Add slice mutated at %d", i)
		}
	}

	rsExpectPanic(t, "unsorted add without Sort", "sorted", func() {
		empty.Update(RangeUpdate[rsValue]{Add: add})
	})
	rsExpectPanic(t, "invalid add bounds", "invalid range", func() {
		empty.Update(RangeUpdate[rsValue]{Add: []Range[rsValue]{rsRange(3, 1, "bad")}})
	})
}

func TestRangeSetUpdateAddAndFilter(t *testing.T) {
	ranges := make([]Range[rsValue], 0, 10)
	for i := 0; i < 10; i++ {
		ranges = append(ranges, rsRange(i, i+1, strconv.Itoa(i)))
	}
	rs := NewRangeSet(ranges, false)

	added := rs.Update(RangeUpdate[rsValue]{Add: []Range[rsValue]{rsRange(20, 21, "x")}})
	if added.Size() != 11 {
		t.Fatalf("added Size() = %d, want 11", added.Size())
	}
	rsEqualStrings(t, "added Between", rsBetweenNames(added, 0, 50),
		[]string{"0:0-1", "1:1-2", "2:2-3", "3:3-4", "4:4-5", "5:5-6", "6:6-7", "7:7-8", "8:8-9", "9:9-10", "x:20-21"})
	if added.chunks[0] != rs.chunks[0] {
		t.Fatalf("unchanged chunk was not reused")
	}

	var touched []int
	filtered := rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{
		From: 3,
		To:   6,
		Keep: func(from, _ int, _ rsValue) bool {
			touched = append(touched, from)
			return from%2 == 0
		},
	}})
	wantTouched := []int{2, 3, 4, 5, 6}
	if len(touched) != len(wantTouched) {
		t.Fatalf("Keep calls = %v, want %v", touched, wantTouched)
	}
	for i := range touched {
		if touched[i] != wantTouched[i] {
			t.Fatalf("Keep calls = %v, want %v", touched, wantTouched)
		}
	}
	rsEqualStrings(t, "filtered Cursor", rsCursorNames(filtered.Cursor(0)),
		[]string{"0:0-1", "1:1-2", "2:2-3", "4:4-5", "6:6-7", "7:7-8", "8:8-9", "9:9-10"})

	// Filter outside every range reuses the chunk and never calls Keep.
	keepCalls := 0
	untouched := rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{
		From: 1000,
		To:   1001,
		Keep: func(int, int, rsValue) bool { keepCalls++; return false },
	}})
	if keepCalls != 0 {
		t.Fatalf("Keep called %d times for a filter outside the set", keepCalls)
	}
	if untouched.Size() != 10 {
		t.Fatalf("untouched Size() = %d, want 10", untouched.Size())
	}
	if untouched.chunks[0] != rs.chunks[0] {
		t.Fatalf("chunk outside filter was not reused")
	}

	allDropped := rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{
		From: 0, To: 10, Keep: func(int, int, rsValue) bool { return false },
	}})
	if allDropped != nil {
		t.Fatalf("all dropped set = %v, want nil", allDropped)
	}
}

func TestRangeSetUpdateFilterPanics(t *testing.T) {
	rs := NewRangeSet([]Range[rsValue]{rsRange(0, 1, "a")}, false)
	rsExpectPanic(t, "nil Keep", "filter", func() {
		rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{From: 0, To: 1}})
	})
	rsExpectPanic(t, "negative filter From", "filter", func() {
		rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{From: -1, To: 1, Keep: func(int, int, rsValue) bool { return true }}})
	})
	rsExpectPanic(t, "filter To below From", "filter", func() {
		rs.Update(RangeUpdate[rsValue]{Filter: &RangeFilter[rsValue]{From: 3, To: 2, Keep: func(int, int, rsValue) bool { return true }}})
	})
}

func TestRangeSetUpdateSpillAndFilter(t *testing.T) {
	rs := NewRangeSet([]Range[rsValue]{rsRange(0, 10, "a"), rsRange(2, 5, "b")}, false)
	got := rs.Update(RangeUpdate[rsValue]{
		Add: []Range[rsValue]{rsRange(1, 3, "c")},
		Filter: &RangeFilter[rsValue]{
			From: 0, To: 20,
			Keep: func(_ int, _ int, v rsValue) bool { return v.name != "b" },
		},
	})
	if got.Size() != 2 {
		t.Fatalf("spill+filter Size() = %d, want 2", got.Size())
	}
	rsEqualStrings(t, "spill+filter Between", rsBetweenNames(got, 0, 20), []string{"a:0-10", "c:1-3"})
}

func TestRangeSetMapInsertAndChunkSharing(t *testing.T) {
	doc := NewText([]byte("abcdefghij"))
	cdIns := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: []byte("ZZ")}).Desc()

	rs := NewRangeSet([]Range[rsValue]{rsRange(8, 9, "x")}, false)
	mapped := rs.Map(cdIns)
	if mapped.Size() != 1 {
		t.Fatalf("mapped Size() = %d, want 1", mapped.Size())
	}
	if mapped.chunks[0] != rs.chunks[0] {
		t.Fatalf("untouched chunk pointer changed")
	}
	rsEqualStrings(t, "mapped untouched", rsBetweenNames(mapped, 0, 100), []string{"x:10-11"})

	edge := NewRangeSet([]Range[rsValue]{rsRange(0, 3, "a")}, false)
	rsEqualStrings(t, "mapped edge", rsBetweenNames(edge.Map(cdIns), 0, 100), []string{"a:2-5"})
}

func TestRangeSetMapPointAndDeletion(t *testing.T) {
	doc := NewText([]byte("abcdefghij"))

	// A point inside a deletion is dropped by MapTrackDel while the other
	// range in the same chunk survives.
	cdDel := NewChangeSet(doc, ChangeSpec{From: 2, To: 4}).Desc()
	rs := NewRangeSet([]Range[rsValue]{
		rsRange(0, 1, "keep"),
		rsPoint(3, "drop", 1, 1, MapTrackDel),
	}, true)
	rsEqualStrings(t, "TrackDel drop", rsBetweenNames(rs.Map(cdDel), 0, 100), []string{"keep:0-1"})

	// Point at the start boundary: only TrackAfter drops it.
	startModes := []struct {
		name string
		mode MapMode
		want []string
	}{
		{"TrackDel", MapTrackDel, []string{"p:2-2"}},
		{"Simple", MapSimple, []string{"p:2-2"}},
		{"TrackBefore", MapTrackBefore, []string{"p:2-2"}},
		{"TrackAfter", MapTrackAfter, nil},
	}
	for _, tt := range startModes {
		t.Run("start/"+tt.name, func(t *testing.T) {
			point := NewRangeSet([]Range[rsValue]{rsPoint(2, "p", 1, 1, tt.mode)}, false)
			rsEqualStrings(t, "point at delete start", rsBetweenNames(point.Map(cdDel), 0, 100), tt.want)
		})
	}

	// Point at the end boundary: TrackBefore drops it, others keep it.
	endModes := []struct {
		name string
		mode MapMode
		want []string
	}{
		{"TrackDel", MapTrackDel, []string{"p:2-2"}},
		{"Simple", MapSimple, []string{"p:2-2"}},
		{"TrackBefore", MapTrackBefore, nil},
		{"TrackAfter", MapTrackAfter, []string{"p:2-2"}},
	}
	for _, tt := range endModes {
		t.Run("end/"+tt.name, func(t *testing.T) {
			point := NewRangeSet([]Range[rsValue]{rsPoint(4, "p", 1, 1, tt.mode)}, false)
			rsEqualStrings(t, "point at delete end", rsBetweenNames(point.Map(cdDel), 0, 100), tt.want)
		})
	}
}

func TestRangeSetMapCollapseAndCover(t *testing.T) {
	doc := NewText([]byte("abcdefghij"))
	cdDel := NewChangeSet(doc, ChangeSpec{From: 2, To: 4}).Desc()

	collapse := NewRangeSet([]Range[rsValue]{rsRange(2, 4, "x")}, false)
	if got := collapse.Map(cdDel); got.Size() != 0 || got != nil {
		t.Fatalf("collapsed range = %v size=%d, want nil", got, got.Size())
	}

	// With sides that make the collapsed range valid, it survives empty.
	sided := NewRangeSet([]Range[rsValue]{
		{From: 2, To: 4, Value: rsValue{name: "s", startSide: -1, endSide: 1}},
	}, false)
	rsEqualStrings(t, "sided collapse", rsBetweenNames(sided.Map(cdDel), 0, 100), []string{"s:2-2"})

	// A change covering the whole chunk drops it without mapping.
	cdCover := NewChangeSet(doc, ChangeSpec{From: 1, To: 6}).Desc()
	covered := NewRangeSet([]Range[rsValue]{rsRange(2, 4, "x")}, false)
	if got := covered.Map(cdCover); got != nil {
		t.Fatalf("covered range = %v, want nil", got)
	}
}

func TestRangeSetMapLayersAndNoOp(t *testing.T) {
	doc := NewText([]byte("abcdefghij"))
	cdDel := NewChangeSet(doc, ChangeSpec{From: 2, To: 3}).Desc()
	rs := NewRangeSet([]Range[rsValue]{rsRange(0, 10, "a"), rsRange(2, 5, "b")}, false)
	if rs.nextLayer == nil {
		t.Fatalf("test setup: expected a next layer")
	}
	mapped := rs.Map(cdDel)
	if mapped.Size() != 2 {
		t.Fatalf("layered map Size() = %d, want 2", mapped.Size())
	}
	rsEqualStrings(t, "layered map Between", rsBetweenNames(mapped, 0, 100), []string{"a:0-9", "b:2-4"})

	emptyCd := NewChangeSet(NewText(nil)).Desc()
	if got := rs.Map(emptyCd); got != rs {
		t.Fatalf("Map(empty) did not return the receiver")
	}
	rsExpectPanic(t, "nil change desc", "nil change desc", func() { rs.Map(nil) })
}

func TestRangeSetCursorContract(t *testing.T) {
	rs := NewRangeSet([]Range[rsValue]{rsRange(0, 2, "a"), rsRange(2, 4, "b")}, false)

	c := rs.Cursor(0)
	rsExpectPanic(t, "Range before Next", "cursor", func() { c.Range() })
	if !c.Next() {
		t.Fatalf("first Next = false")
	}
	if got := c.Range(); got.Value.name != "a" || got.From != 0 || got.To != 2 {
		t.Fatalf("first Range = %+v", got)
	}
	if !c.Next() {
		t.Fatalf("second Next = false")
	}
	if got := c.Range(); got.Value.name != "b" {
		t.Fatalf("second Range = %+v", got)
	}
	if c.Next() {
		t.Fatalf("third Next = true")
	}
	rsExpectPanic(t, "Range after exhaustion", "cursor", func() { c.Range() })
	if c.Next() {
		t.Fatalf("Next after exhaustion = true")
	}

	// Goto re-arms Next; Range panics until Next succeeds.
	c.Goto(1)
	rsExpectPanic(t, "Range after Goto before Next", "cursor", func() { c.Range() })
	if !c.Next() {
		t.Fatalf("Next after Goto = false")
	}
	if got := c.Range(); got.Value.name != "a" {
		t.Fatalf("Range after Goto = %+v", got)
	}

	// Range ending exactly at from is included (CM6 goto semantics).
	c2 := rs.Cursor(2)
	var names []string
	for c2.Next() {
		names = append(names, c2.Range().Value.name)
	}
	rsEqualStrings(t, "Cursor(2)", names, []string{"a", "b"})
}

func TestRangeSetUpdateOverlappingAddKeepsChunk(t *testing.T) {
	// An added range overlapping the start of an existing multi-range chunk
	// must spill the chunk's ranges to the next layer, not drop the chunk.
	base := NewRangeSet([]Range[rsValue]{
		rsRange(5, 7, "a"),
		rsRange(8, 9, "b"),
	}, false)
	got := base.Update(RangeUpdate[rsValue]{
		Add: []Range[rsValue]{{From: 0, To: 10, Value: rsValue{name: "add", startSide: 1, endSide: -1}}},
	})
	if got.Size() != 3 {
		t.Fatalf("Size = %d, want 3 (ranges: %v)", got.Size(), rsBetweenNames(got, 0, 10))
	}
	rsEqualStrings(t, "Between(0,10)", rsBetweenNames(got, 0, 10), []string{"add:0-10", "a:5-7", "b:8-9"})
}

func TestRangeSetLargePositions(t *testing.T) {
	// Positions up to MaxInt32 are legal (2 GiB limit); heap order and builder
	// comparisons must neither drop high ranges nor overflow 32-bit ints.
	base := math.MaxInt32 - 100
	hi1 := fmt.Sprintf("hi:%d-%d", base, base+5)
	hi2 := fmt.Sprintf("hi2:%d-%d", base+6, base+10)
	hi3 := fmt.Sprintf("new:%d-%d", base+20, base+25)
	rs := NewRangeSet([]Range[rsValue]{
		rsRange(base, base+5, "hi"),
		rsRange(base+6, base+10, "hi2"),
	}, false)
	if rs.Size() != 2 {
		t.Fatalf("Size = %d, want 2", rs.Size())
	}
	rsEqualStrings(t, "Cursor(base)", rsCursorNames(rs.Cursor(base)), []string{hi1, hi2})
	withAdd := rs.Update(RangeUpdate[rsValue]{
		Add: []Range[rsValue]{rsRange(base+20, base+25, "new")},
	})
	if withAdd.Size() != 3 {
		t.Fatalf("Size after add = %d, want 3", withAdd.Size())
	}
	rsEqualStrings(t, "Between(base, base+30)", rsBetweenNames(withAdd, base, base+30), []string{hi1, hi2, hi3})

	over := NewRangeSet([]Range[rsValue]{
		rsRange(0, 5, "a"),
		rsRange(2, 3, "b"),
		rsRange(1_500_000_000, 1_500_000_005, "high"),
	}, true)
	if over.Size() != 3 {
		t.Fatalf("multi-layer Size = %d, want 3", over.Size())
	}
	rsEqualStrings(t, "multi-layer Cursor", rsCursorNames(over.Cursor(0)),
		[]string{"a:0-5", "b:2-3", "high:1500000000-1500000005"})
	rsEqualStrings(t, "Cursor(1.5e9)", rsCursorNames(over.Cursor(1_500_000_000)),
		[]string{"high:1500000000-1500000005"})
}
