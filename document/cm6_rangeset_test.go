// Ported CodeMirror 6 tests for RangeSet.
//
// Cases are ported from codemirror/state test/test-rangeset.ts, commit 821d9b7
// (tag 6.6.0). CM6 offsets are UTF-16 code units; our offsets are UTF-8 byte
// offsets. The fixtures below are ASCII, where the two are identical (which is
// what the original cases assume). Every it(...) case is ported with the
// original name; the describe(...) groups become nested subtests.
//
// Two describe groups are skipped, one skipped subtest per case: "compare"
// (10 cases) and "spans" (9 cases). RangeSet.Compare, Eq, Spans and Join are
// Phase 2 statics, designed in ADR-001 v2.2 but not part of the Phase 1 public
// API, so there is nothing to call yet. Every other case runs with no weakened
// assertion.
//
// Where our API differs by design, it is noted at the test:
//   - set.chunk.length is len(set.chunks), set.nextLayer is set.nextLayer;
//   - set.length is not exposed on RangeSet (Between(0, math.MaxInt32) is the
//     same full sweep);
//   - RangeSet.of(ranges) becomes NewRangeSet(ranges, false);
//   - update({add, sort, filter, filterFrom, filterTo}) becomes
//     Update(RangeUpdate{Add, Sort, Filter: &RangeFilter{From, To, Keep}});
//   - set.iter(from) becomes set.Cursor(from) with Next/Range;
//   - set.between(from, to, f) becomes for r := range set.Between(from, to),
//     where a break stops the iteration;
//   - RangeSet.empty is the nil *RangeSet.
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
	"bytes"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
)

// cm6Value ports the Value class of test-rangeset.ts: startSide defaults to 1,
// endSide to 1 for an empty range and -1 otherwise, point is true for an empty
// range or when requested, name is "" for the JS null, and pos is -1 for the
// JS null.
type cm6Value struct {
	startSide int
	endSide   int
	point     bool
	name      string
	pos       int
}

// cm6Spec is the spec argument of mk in test-rangeset.ts.
type cm6Spec struct {
	startSide int
	endSide   int
	point     bool
	name      string
	pos       int
	hasPos    bool
}

// RangeSpec implements RangeValue.
func (v cm6Value) RangeSpec() RangeSpec {
	return RangeSpec{StartSide: v.startSide, EndSide: v.endSide, Point: v.point, MapMode: MapTrackDel}
}

// Equal implements RangeValue (other instanceof Value && other.name == this.name).
func (v cm6Value) Equal(other cm6Value) bool { return v.name == other.name }

// newCM6Value mirrors `new Value(spec, empty)`.
func newCM6Value(spec cm6Spec, empty bool) cm6Value {
	v := cm6Value{startSide: 1, point: empty || spec.point, name: spec.name, pos: -1}
	if spec.startSide != 0 {
		v.startSide = spec.startSide
	}
	switch {
	case spec.endSide != 0:
		v.endSide = spec.endSide
	case empty:
		v.endSide = 1
	default:
		v.endSide = -1
	}
	if spec.hasPos {
		v.pos = spec.pos
	}
	return v
}

// cm6MkRange is mk(from, to, spec) with an explicit spec.
func cm6MkRange(from, to int, spec cm6Spec) Range[cm6Value] {
	return Range[cm6Value]{From: from, To: to, Value: newCM6Value(spec, from == to)}
}

// cm6Mk is mk(from) / mk(from, spec): a point range.
func cm6Mk(from int, spec cm6Spec) Range[cm6Value] {
	return cm6MkRange(from, from, spec)
}

// cm6MkSet mirrors mkSet.
func cm6MkSet(ranges []Range[cm6Value]) *RangeSet[cm6Value] {
	return NewRangeSet(ranges, false)
}

// cm6CmpFrom is the original `cmp(a, b) { return a.from - b.from }`.
func cm6CmpFrom(a, b Range[cm6Value]) int {
	if a.From < b.From {
		return -1
	}
	if a.From > b.From {
		return 1
	}
	return 0
}

// cm6SortByFrom sorts a copy of ranges stably by From (JS Array.sort(cmp)).
func cm6SortByFrom(ranges []Range[cm6Value]) []Range[cm6Value] {
	out := append([]Range[cm6Value](nil), ranges...)
	slices.SortStableFunc(out, cm6CmpFrom)
	return out
}

// cm6DocLen is the document length changeSet builds its changes on (5100).
const cm6DocLen = 5100

var (
	cm6DocOnce sync.Once
	cm6DocVal  *Text
)

// cm6Doc returns the 5100-byte ASCII document of the ported cases.
func cm6Doc() *Text {
	cm6DocOnce.Do(func() {
		cm6DocVal = NewText(bytes.Repeat([]byte("a"), cm6DocLen))
	})
	return cm6DocVal
}

// cm6ChangeSet ports changeSet(changes): for every [from, to, len], a
// replacement {insert, from, to} when len is non-zero and a deletion {from, to}
// when from < to (which NewChangeSet composes in new-document coordinates just
// like CM6 ChangeSet.of).
func cm6ChangeSet(changes [][3]int) *ChangeSet {
	var specs []ChangeSpec
	for _, ch := range changes {
		from, to, insLen := ch[0], ch[1], ch[2]
		if insLen != 0 {
			specs = append(specs, ChangeSpec{From: from, To: to, Insert: bytes.Repeat([]byte("x"), insLen)})
		}
		if from < to {
			specs = append(specs, ChangeSpec{From: from, To: to})
		}
	}
	return NewChangeSet(cm6Doc(), specs...)
}

var (
	cm6SmallOnce sync.Once
	cm6SmallVal  []Range[cm6Value]
)

// cm6SmallRanges is the 5000-range fixture of test-rangeset.ts.
func cm6SmallRanges() []Range[cm6Value] {
	cm6SmallOnce.Do(func() {
		out := make([]Range[cm6Value], 0, 5000)
		for i := 0; i < 5000; i++ {
			out = append(out, cm6MkRange(i, i+1+(i%4), cm6Spec{pos: i, hasPos: true}))
		}
		cm6SmallVal = out
	})
	return cm6SmallVal
}

var (
	cm6Set0Once sync.Once
	cm6Set0Val  *RangeSet[cm6Value]
)

// cm6Set0 mirrors set0(): the cached set of the 5000 small ranges.
func cm6Set0() *RangeSet[cm6Value] {
	cm6Set0Once.Do(func() {
		cm6Set0Val = cm6MkSet(cm6SmallRanges())
	})
	return cm6Set0Val
}

// cm6SetLength mirrors RangeSet.length: the largest end position in any layer.
func cm6SetLength(rs *RangeSet[cm6Value]) int {
	maxEnd := 0
	for c := rs.Cursor(0); c.Next(); {
		if r := c.Range(); r.To > maxEnd {
			maxEnd = r.To
		}
	}
	return maxEnd
}

// cm6CheckSet mirrors checkSet: a full sweep sees exactly set.size ranges and
// every range with a pos is at that pos.
func cm6CheckSet(t *testing.T, set *RangeSet[cm6Value]) {
	t.Helper()
	count := 0
	for r := range set.Between(0, math.MaxInt32) {
		count++
		if r.Value.pos >= 0 && r.From != r.Value.pos {
			t.Fatalf("range at %d has pos %d", r.From, r.Value.pos)
		}
	}
	if count != set.Size() {
		t.Fatalf("Between counted %d ranges, Size() = %d", count, set.Size())
	}
}

// TestCM6RangeSet ports describe("RangeSet") of codemirror/state
// test/test-rangeset.ts (commit 821d9b7).
func TestCM6RangeSet(t *testing.T) {
	t.Run("divides a set into chunks and layers", testCM6RangeSetChunksAndLayers)
	t.Run("complains about misordered ranges", testCM6RangeSetMisordered)
	t.Run("update", testCM6RangeSetUpdate)
	t.Run("map", testCM6RangeSetMap)
	t.Run("compare", testCM6RangeSetCompareSkipped)
	t.Run("spans", testCM6RangeSetSpansSkipped)
	t.Run("iter", testCM6RangeSetIter)
	t.Run("between", testCM6RangeSetBetween)
}

func testCM6RangeSetChunksAndLayers(t *testing.T) {
	all := append(append([]Range[cm6Value](nil), cm6SmallRanges()...),
		cm6MkRange(1000, 4000, cm6Spec{pos: 1000, hasPos: true}),
		cm6MkRange(2000, 3000, cm6Spec{pos: 2000, hasPos: true}),
	)
	set := cm6MkSet(cm6SortByFrom(all))
	if set.Size() != 5002 {
		t.Fatalf("Size() = %d, want 5002", set.Size())
	}
	if len(set.chunks) <= 1 {
		t.Fatalf("chunks = %d, want > 1", len(set.chunks))
	}
	if set.nextLayer == nil || set.nextLayer.Size() == 0 {
		t.Fatalf("expected a non-empty next layer")
	}
	cm6CheckSet(t, set)
}

func testCM6RangeSetMisordered(t *testing.T) {
	rsExpectPanic(t, "misordered from", "sorted", func() {
		cm6MkSet([]Range[cm6Value]{cm6MkRange(8, 9, cm6Spec{}), cm6MkRange(7, 10, cm6Spec{})})
	})
	rsExpectPanic(t, "misordered startSide", "sorted", func() {
		cm6MkSet([]Range[cm6Value]{
			cm6Mk(1, cm6Spec{startSide: 1}),
			cm6Mk(1, cm6Spec{startSide: -1}),
		})
	})
}

func testCM6RangeSetUpdate(t *testing.T) {
	t.Run("can add ranges", testCM6UpdateAddRange)
	t.Run("can add a large amount of ranges", testCM6UpdateAddMany)
	t.Run("can filter ranges", testCM6UpdateFilterRanges)
	t.Run("can filter all over", testCM6UpdateFilterAllOver)
	t.Run("collapses the chunks when removing almost all ranges", testCM6UpdateCollapseChunks)
	t.Run("calls filter on precisely those ranges touching the filter range", testCM6UpdateFilterTouching)
	t.Run("returns the empty set when filter removes everything", testCM6UpdateFilterEverything)
}

func testCM6UpdateAddRange(t *testing.T) {
	set := cm6Set0().Update(RangeUpdate[cm6Value]{
		Add: []Range[cm6Value]{cm6Mk(4000, cm6Spec{pos: 4000, hasPos: true})},
	})
	if set.Size() != 5001 {
		t.Fatalf("Size() = %d, want 5001", set.Size())
	}
	if set.chunks[0] != cm6Set0().chunks[0] {
		t.Fatalf("first chunk was not shared with set0")
	}
}

func testCM6UpdateAddMany(t *testing.T) {
	ranges := make([]Range[cm6Value], 0, 2000)
	for i := 0; i < 4000; i += 2 {
		ranges = append(ranges, cm6Mk(i, cm6Spec{}))
	}
	set := cm6Set0().Update(RangeUpdate[cm6Value]{Add: ranges})
	if want := 2000 + cm6Set0().Size(); set.Size() != want {
		t.Fatalf("Size() = %d, want %d", set.Size(), want)
	}
	cm6CheckSet(t, set)
}

// cm6FilterSet applies a filter over the full span of set0.
func cm6FilterSet(keep func(from, to int, v cm6Value) bool) *RangeSet[cm6Value] {
	return cm6Set0().Update(RangeUpdate[cm6Value]{
		Filter: &RangeFilter[cm6Value]{From: 0, To: cm6SetLength(cm6Set0()), Keep: keep},
	})
}

func testCM6UpdateFilterRanges(t *testing.T) {
	set := cm6FilterSet(func(from, _ int, _ cm6Value) bool { return from >= 2500 })
	if set.Size() != 2500 {
		t.Fatalf("Size() = %d, want 2500", set.Size())
	}
	if len(set.chunks) >= len(cm6Set0().chunks) {
		t.Fatalf("chunks = %d, want < %d", len(set.chunks), len(cm6Set0().chunks))
	}
	cm6CheckSet(t, set)
}

func testCM6UpdateFilterAllOver(t *testing.T) {
	set := cm6FilterSet(func(from, _ int, _ cm6Value) bool { return (from % 200) >= 100 })
	if set.Size() != 2500 {
		t.Fatalf("Size() = %d, want 2500", set.Size())
	}
	cm6CheckSet(t, set)
}

func testCM6UpdateCollapseChunks(t *testing.T) {
	set := cm6FilterSet(func(from, _ int, _ cm6Value) bool { return from == 500 || from == 501 })
	if set.Size() != 2 {
		t.Fatalf("Size() = %d, want 2", set.Size())
	}
	if len(set.chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(set.chunks))
	}
}

func testCM6UpdateFilterTouching(t *testing.T) {
	ranges := make([]Range[cm6Value], 0, 1000)
	for i := 0; i < 1000; i++ {
		ranges = append(ranges, cm6MkRange(i, i+1, cm6Spec{pos: i, hasPos: true}))
	}
	set := cm6MkSet(ranges)
	var called [][2]int
	set.Update(RangeUpdate[cm6Value]{
		Filter: &RangeFilter[cm6Value]{
			From: 400, To: 600,
			Keep: func(from, to int, _ cm6Value) bool {
				called = append(called, [2]int{from, to})
				return true
			},
		},
	})
	if len(called) != 202 {
		t.Fatalf("filter called %d times, want 202", len(called))
	}
	for j := 0; j < 202; j++ {
		i := 399 + j
		if called[j] != [2]int{i, i + 1} {
			t.Fatalf("filter call %d = %v, want [%d %d]", j, called[j], i, i+1)
		}
	}
}

func testCM6UpdateFilterEverything(t *testing.T) {
	set := cm6FilterSet(func(_, _ int, _ cm6Value) bool { return false })
	if set != nil {
		t.Fatalf("Update removing everything = %v, want the empty (nil) set", set)
	}
}

// cm6MappedStrings drains a mapped set as "from-to" strings.
func cm6MappedStrings(set *RangeSet[cm6Value]) []string {
	var out []string
	for c := set.Cursor(0); c.Next(); {
		r := c.Range()
		out = append(out, fmt.Sprintf("%d-%d", r.From, r.To))
	}
	return out
}

// cm6MapTestCase mirrors the `test` helper inside describe("map").
func cm6MapTestCase(t *testing.T, positions []Range[cm6Value], changes [][3]int, want []string) {
	t.Helper()
	set := cm6MkSet(positions)
	mapped := set.Map(cm6ChangeSet(changes).Desc())
	rsEqualStrings(t, "mapped ranges", cm6MappedStrings(mapped), want)
}

func testCM6RangeSetMap(t *testing.T) {
	t.Run("can map through changes", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{cm6Mk(1, cm6Spec{}), cm6Mk(4, cm6Spec{}), cm6Mk(10, cm6Spec{})},
			[][3]int{{0, 0, 1}, {2, 3, 0}, {8, 8, 20}},
			[]string{"2-2", "4-4", "30-30"})
	})

	t.Run("takes inclusivity into account", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{cm6MkRange(1, 2, cm6Spec{startSide: -1, endSide: 1})},
			[][3]int{{1, 1, 2}, {2, 2, 2}},
			[]string{"1-6"})
	})

	t.Run("uses side to determine mapping of points", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{
				cm6MkRange(1, 1, cm6Spec{startSide: -1, endSide: -1}),
				cm6MkRange(1, 1, cm6Spec{startSide: 1, endSide: 1}),
			},
			[][3]int{{1, 1, 2}},
			[]string{"1-1", "3-3"})
	})

	t.Run("defaults to exclusive on both sides", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{cm6MkRange(1, 2, cm6Spec{})},
			[][3]int{{1, 1, 2}, {4, 4, 2}},
			[]string{"3-4"})
	})

	t.Run("drops point ranges", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{cm6MkRange(1, 2, cm6Spec{})},
			[][3]int{{1, 2, 0}, {1, 1, 1}},
			nil)
	})

	t.Run("drops ranges in deleted regions", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{cm6MkRange(1, 2, cm6Spec{}), cm6Mk(3, cm6Spec{})},
			[][3]int{{0, 4, 0}},
			nil)
	})

	t.Run("shrinks ranges", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{
				cm6MkRange(2, 4, cm6Spec{}),
				cm6MkRange(2, 8, cm6Spec{}),
				cm6MkRange(6, 8, cm6Spec{}),
			},
			[][3]int{{3, 7, 0}},
			[]string{"2-3", "2-4", "3-4"})
	})

	t.Run("leaves point ranges on change boundaries", func(t *testing.T) {
		cm6MapTestCase(t,
			[]Range[cm6Value]{cm6Mk(2, cm6Spec{}), cm6Mk(4, cm6Spec{})},
			[][3]int{{2, 4, 6}},
			[]string{"2-2", "8-8"})
	})

	t.Run("can collapse chunks", func(t *testing.T) {
		smaller := cm6Set0().Map(cm6ChangeSet([][3]int{{30, 4500, 0}}).Desc())
		if smaller == nil {
			t.Fatalf("smaller set is empty")
		}
		if len(smaller.chunks) >= len(cm6Set0().chunks) {
			t.Fatalf("smaller chunks = %d, want < %d", len(smaller.chunks), len(cm6Set0().chunks))
		}
		empty := smaller.Map(cm6ChangeSet([][3]int{{0, 1000, 0}}).Desc())
		if empty != nil {
			t.Fatalf("empty set = %v, want the empty (nil) set", empty)
		}
	})
}

// cm6CompareSkipReason is the recorded reason for the skipped Phase 2 cases.
const cm6CompareSkipReason = "Phase 2: RangeSet.Compare/Eq/Spans/Join are not in Phase 1 (ADR-001 v2.2 Public API)"

// testCM6RangeSetCompareSkipped records one skipped subtest per it(...) case
// of describe("compare") in test-rangeset.ts.
func testCM6RangeSetCompareSkipped(t *testing.T) {
	for _, name := range []string{
		"notices added ranges",
		"notices deleted ranges",
		"recognizes identical ranges",
		"skips changes",
		"ignores identical sub-nodes",
		"ignores changes in points",
		"notices adding a point",
		"notices removing a point",
		"can handle multiple changes",
		"reports point decorations with different cover",
	} {
		t.Run(name, func(t *testing.T) {
			t.Skip(cm6CompareSkipReason)
		})
	}
}

// testCM6RangeSetSpansSkipped records one skipped subtest per it(...) case of
// describe("spans") in test-rangeset.ts.
func testCM6RangeSetSpansSkipped(t *testing.T) {
	for _, name := range []string{
		"separates the range in covering spans",
		"can retrieve a limited range",
		"reads from multiple sets at once",
		"orders active ranges by origin set",
		"doesn't get confused by same-place points",
		"properly resyncs active ranges after points",
		"doesn't split spans on ignored ranges",
		"omits points that are covered by the previous point",
		"puts smaller spans inside bigger ones with the same rank",
	} {
		t.Run(name, func(t *testing.T) {
			t.Skip(cm6CompareSkipReason)
		})
	}
}

func testCM6RangeSetIter(t *testing.T) {
	t.Run("iterates over ranges", testCM6IterAllRanges)
	t.Run("can iterate over a subset", testCM6IterSubset)
}

func testCM6IterAllRanges(t *testing.T) {
	all := append(append([]Range[cm6Value](nil), cm6SmallRanges()...),
		cm6MkRange(1000, 4000, cm6Spec{pos: 1000, hasPos: true}),
		cm6MkRange(2000, 3000, cm6Spec{pos: 2000, hasPos: true}),
	)
	set := cm6MkSet(cm6SortByFrom(all))
	count := 0
	for c := set.Cursor(0); c.Next(); count++ {
		from := c.Range().From
		want := count
		if count > 2001 {
			want = count - 2
		} else if count > 1000 {
			want = count - 1
		}
		if from != want {
			t.Fatalf("range %d: from = %d, want %d", count, from, want)
		}
	}
	if count != 5002 {
		t.Fatalf("count = %d, want 5002", count)
	}
}

func testCM6IterSubset(t *testing.T) {
	count := 0
	for c := cm6Set0().Cursor(1000); c.Next(); {
		r := c.Range()
		if r.From > 2000 {
			break
		}
		if want := r.From + 1 + (r.From % 4); r.To != want {
			t.Fatalf("range %d-%d: to = %d, want %d", r.From, r.To, r.To, want)
		}
		count++
	}
	if count != 1003 {
		t.Fatalf("count = %d, want 1003", count)
	}
}

func testCM6RangeSetBetween(t *testing.T) {
	t.Run("iterates over ranges", func(t *testing.T) {
		found := 0
		for r := range cm6Set0().Between(100, 200) {
			if want := r.From + 1 + (r.From % 4); r.To != want {
				t.Fatalf("range %d-%d: to = %d, want %d", r.From, r.To, r.To, want)
			}
			if r.To < 100 {
				t.Fatalf("range %d-%d ends before 100", r.From, r.To)
			}
			if r.From > 200 {
				t.Fatalf("range %d-%d starts after 200", r.From, r.To)
			}
			found++
		}
		if found != 103 {
			t.Fatalf("found = %d, want 103", found)
		}
	})

	t.Run("returns ranges in a zero-length set", func(t *testing.T) {
		set := NewRangeSet([]Range[cm6Value]{cm6MkRange(0, 0, cm6Spec{})}, false)
		var found []string
		for r := range set.Between(0, 0) {
			found = append(found, fmt.Sprintf("%d,%d", r.From, r.To))
		}
		if got := strings.Join(found, ","); got != "0,0" {
			t.Fatalf("found = %q, want %q", got, "0,0")
		}
	})
}
