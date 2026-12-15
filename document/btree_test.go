package document

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

// pieceText builds a sample document and rune-aligned piece lengths.
func pieceText(repetitions int) (string, []int, []piece) {
	runeSeq := []rune("aé€😀\n")
	var sb strings.Builder
	lens := make([]int, 0, repetitions)
	for i := 0; i < repetitions; i++ {
		r := runeSeq[i%len(runeSeq)]
		n := utf8.RuneLen(r)
		lens = append(lens, n)
		sb.WriteRune(r)
	}
	data := sb.String()
	pieces := make([]piece, len(lens))
	off := 0
	lfBefore := int32(0)
	for i, n := range lens {
		lf := countLineFeeds([]byte(data[off : off+n]))
		pieces[i] = piece{
			chunkIdx: 0,
			offset:   toInt32(off),
			length:   toInt32(n),
			lfCount:  lf,
			lfBefore: lfBefore,
			kind:     kindText,
		}
		lfBefore += lf
		off += n
	}
	return data, lens, pieces
}

func TestBuildTreeShapes(t *testing.T) {
	tests := []struct {
		name        string
		reps        int
		wantLeaf    bool
		wantHeight  int
		wantRootCnt int
	}{
		{"single", 1, true, 0, 0},
		{"full leaf", 12, true, 0, 0},
		{"two leaves", 13, false, 1, 2},
		{"twelve leaves", 144, false, 1, 12},
		{"thirteen leaves", 145, false, 2, 2},
		{"many pieces", 500, false, 2, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, lens, _ := pieceText(tt.reps)
			txt := textFromPieces(t, data, lens)
			if txt.rootIsLeaf != tt.wantLeaf {
				t.Fatalf("rootIsLeaf=%v, want %v", txt.rootIsLeaf, tt.wantLeaf)
			}
			if !tt.wantLeaf {
				root := txt.view().internal(txt.root)
				if int(root.height) != tt.wantHeight || int(root.count) != tt.wantRootCnt {
					t.Fatalf("root height=%d count=%d, want %d/%d", root.height, root.count, tt.wantHeight, tt.wantRootCnt)
				}
			}
			equalBytes(t, txt.Bytes(), data)
		})
	}
}

func TestBuildMultiPageArena(t *testing.T) {
	// 500 pieces create 42 leaves, which must span more than one 32-node page.
	data, lens, _ := pieceText(500)
	txt := textFromPieces(t, data, lens)
	if len(txt.leaves) < 2 {
		t.Fatalf("expected multiple leaf pages, got %d", len(txt.leaves))
	}
	equalBytes(t, txt.Bytes(), data)
}

func TestSplitReconstruct(t *testing.T) {
	docs := []struct {
		name string
		data string
		lens []int
	}{
		{"single piece", "hello world\nsecond line", []int{23}},
		{"many ascii pieces", "abcdef\nghijkl\nmnop\n", []int{3, 5, 2, 6, 1, 2}},
		{"unicode pieces", "aé€😀b\né€", nil},
		{"lines across pieces", "line one\nline two\nline three\n", []int{2, 6, 1, 7, 2, 8, 2, 1}},
	}
	for _, d := range docs {
		t.Run(d.name, func(t *testing.T) {
			lens := d.lens
			if lens == nil {
				for _, r := range d.data {
					lens = append(lens, utf8.RuneLen(r))
				}
			}
			base := textFromPieces(t, d.data, lens)
			ops := treeOps{s: base.s, a: base.a}
			for _, off := range runeBoundaries(d.data) {
				for _, b := range []bias{biasLeft, biasRight} {
					left, right := ops.split(base.rootRef(), toInt32(off), b)
					lt := textFromTree(t, base, left)
					rt := textFromTree(t, base, right)
					equalBytes(t, lt.Bytes(), d.data[:off])
					equalBytes(t, rt.Bytes(), d.data[off:])
					joined := ops.concat(left, right)
					jt := textFromTree(t, base, joined)
					equalBytes(t, jt.Bytes(), d.data)
				}
			}
			equalBytes(t, base.Bytes(), d.data)
		})
	}
}

func TestSplitMultiLevel(t *testing.T) {
	for _, reps := range []int{30, 145} {
		data, lens, _ := pieceText(reps)
		base := textFromPieces(t, data, lens)
		if base.rootIsLeaf {
			t.Fatalf("reps=%d: expected multi-level tree", reps)
		}
		ops := treeOps{s: base.s, a: base.a}
		for _, off := range runeBoundaries(data) {
			for _, b := range []bias{biasLeft, biasRight} {
				left, right := ops.split(base.rootRef(), toInt32(off), b)
				lt := textFromTree(t, base, left)
				rt := textFromTree(t, base, right)
				equalBytes(t, lt.Bytes(), data[:off])
				equalBytes(t, rt.Bytes(), data[off:])
				joined := ops.concat(left, right)
				jt := textFromTree(t, base, joined)
				equalBytes(t, jt.Bytes(), data)
			}
		}
		equalBytes(t, base.Bytes(), data)
	}
	// Deep tree (height 3) at selected offsets.
	data, lens, _ := pieceText(2000)
	base := textFromPieces(t, data, lens)
	if base.rootIsLeaf || base.view().internal(base.root).height < 2 {
		t.Fatalf("expected deep tree, height=%d", base.view().internal(base.root).height)
	}
	ops := treeOps{s: base.s, a: base.a}
	bounds := runeBoundaries(data)
	for i := 0; i < len(bounds); i += 37 {
		off := bounds[i]
		left, right := ops.split(base.rootRef(), toInt32(off), biasLeft)
		joined := ops.concat(left, right)
		jt := textFromTree(t, base, joined)
		equalBytes(t, jt.Bytes(), data)
	}
}

func TestConcatSeamRepair(t *testing.T) {
	data, lens, pieces := pieceText(200)
	base := textFromPieces(t, data, lens)
	ops := treeOps{s: base.s, a: base.a}
	offsets := []int{1, 5, 6, 11, 12, 13, 24, 50, 100, 144, 145, 160, 199}
	for _, k := range offsets {
		leftTree := ops.build(pieces[:k])
		rightTree := ops.build(pieces[k:])
		for _, order := range []bool{false, true} {
			var a, b treeRef
			var want string
			if order {
				a, b = rightTree, leftTree
				want = data[sumLens(lens[:k]):] + data[:sumLens(lens[:k])]
			} else {
				a, b = leftTree, rightTree
				want = data
			}
			joined := ops.concat(a, b)
			jt := textFromTree(t, base, joined)
			equalBytes(t, jt.Bytes(), want)
		}
	}
	equalBytes(t, base.Bytes(), data)
}

func sumLens(lens []int) int {
	n := 0
	for _, l := range lens {
		n += l
	}
	return n
}

func TestConcatSmallUnderflowCases(t *testing.T) {
	data, lens, pieces := pieceText(40)
	base := textFromPieces(t, data, lens)
	ops := treeOps{s: base.s, a: base.a}
	for leftCount := 1; leftCount <= 20; leftCount++ {
		for rightCount := 1; rightCount <= 20; rightCount++ {
			if leftCount+rightCount > len(pieces) {
				continue
			}
			left := ops.build(pieces[:leftCount])
			right := ops.build(pieces[leftCount : leftCount+rightCount])
			joined := ops.concat(left, right)
			jt := textFromTree(t, base, joined)
			end := sumLens(lens[:leftCount+rightCount])
			equalBytes(t, jt.Bytes(), data[:end])
		}
	}
}

func TestSeekDimensionsAndBias(t *testing.T) {
	data, lens, _ := pieceText(60)
	txt := textFromPieces(t, data, lens)
	pieces := txt.collectPieces()
	sums := make([]summary, len(pieces))
	for i, p := range pieces {
		sums[i] = txt.s.pieceSummary(p)
	}
	for _, d := range []dim{dimBytes, dimLFs, dimUTF16, dimChars} {
		checkSeekDimension(t, txt, pieces, sums, d)
	}
}

func checkSeekDimension(t *testing.T, txt *Text, pieces []piece, sums []summary, d dim) {
	t.Helper()
	v := txt.view()
	total := txt.summary.at(d)
	for target := int32(0); target <= total; target++ {
		for _, b := range []bias{biasLeft, biasRight} {
			checkSeekOne(t, v, txt, pieces, sums, d, target, b)
		}
	}
	for _, b := range []bias{biasLeft, biasRight} {
		if _, ok := v.seek(txt.root, txt.rootIsLeaf, d, total+1, b); ok {
			t.Fatalf("dim %d target total+1 bias %d unexpectedly hit", d, b)
		}
	}
}

func checkSeekOne(t *testing.T, v nodeView, txt *Text, pieces []piece, sums []summary, d dim, target int32, b bias) {
	t.Helper()
	wantIdx, wantBefore := seekOracle(sums, d, target, b)
	got, ok := v.seek(txt.root, txt.rootIsLeaf, d, target, b)
	if wantIdx < 0 {
		if ok {
			t.Fatalf("dim %d target %d bias %d: expected miss, got %+v", d, target, b, got)
		}
		return
	}
	if !ok {
		t.Fatalf("dim %d target %d bias %d: expected hit at %d", d, target, b, wantIdx)
	}
	if got.piece != pieces[wantIdx] || got.before != wantBefore {
		t.Fatalf("dim %d target %d bias %d: got piece %+v before %+v, want piece %+v before %+v",
			d, target, b, got.piece, got.before, pieces[wantIdx], wantBefore)
	}
}

func seekOracle(sums []summary, d dim, target int32, b bias) (int, summary) {
	var acc summary
	for i, ps := range sums {
		end := acc.at(d) + ps.at(d)
		if target < end || (target == end && b == biasLeft) {
			return i, acc
		}
		acc.add(ps)
	}
	return -1, summary{}
}

func TestEditFastPathLeaf(t *testing.T) {
	base := NewText([]byte("hello world"))
	checkInvariants(t, base)
	beforeLeaves := base.a.nLeaves
	beforeInternals := base.a.nInternals

	t1 := base.edit([]editSpec{{from: 5, to: 5, insert: []byte(" beautiful")}})
	checkInvariants(t, t1)
	equalBytes(t, t1.Bytes(), "hello beautiful world")
	equalBytes(t, base.Bytes(), "hello world")
	if t1.Version() != 2 || base.Version() != 1 {
		t.Fatalf("versions: base %d t1 %d", base.Version(), t1.Version())
	}
	if t1.a.nLeaves != beforeLeaves+1 || t1.a.nInternals != beforeInternals {
		t.Fatalf("fast path allocations: leaves %d->%d internals %d->%d",
			beforeLeaves, t1.a.nLeaves, beforeInternals, t1.a.nInternals)
	}
	if len(t1.collectPieces()) != 3 {
		t.Fatalf("expected 3 pieces after mid-piece insert, got %d", len(t1.collectPieces()))
	}

	// Inserting at the end of the document does not coalesce with an original piece.
	t2 := base.edit([]editSpec{{from: 11, to: 11, insert: []byte("!")}})
	checkInvariants(t, t2)
	equalBytes(t, t2.Bytes(), "hello world!")
	if len(t2.collectPieces()) != 2 {
		t.Fatalf("expected 2 pieces after end insert, got %d", len(t2.collectPieces()))
	}
	// The next end insert coalesces into the add piece.
	chunksBefore := len(t2.s.chunks)
	p2 := t2.collectPieces()
	t3 := t2.edit([]editSpec{{from: 12, to: 12, insert: []byte("?")}})
	checkInvariants(t, t3)
	equalBytes(t, t3.Bytes(), "hello world!?")
	p3 := t3.collectPieces()
	if len(p3) != len(p2) {
		t.Fatalf("coalescing created a new piece: %d -> %d", len(p2), len(p3))
	}
	if len(t3.s.chunks) != chunksBefore {
		t.Fatalf("coalescing allocated a chunk: %d -> %d", chunksBefore, len(t3.s.chunks))
	}
	last := p3[len(p3)-1]
	if string(t3.pieceBytes(last)) != "!?" {
		t.Fatalf("coalesced piece bytes %q", t3.pieceBytes(last))
	}
	equalBytes(t, t2.Bytes(), "hello world!")
}

func TestEditCoalescingBranchSafety(t *testing.T) {
	t0 := NewText([]byte("abc"))
	t1 := t0.edit([]editSpec{{from: 3, to: 3, insert: []byte("DE")}})
	t2 := t1.edit([]editSpec{{from: 5, to: 5, insert: []byte("FG")}})
	t3 := t1.edit([]editSpec{{from: 5, to: 5, insert: []byte("XY")}})
	checkInvariants(t, t1)
	checkInvariants(t, t2)
	checkInvariants(t, t3)
	equalBytes(t, t1.Bytes(), "abcDE")
	equalBytes(t, t2.Bytes(), "abcDEFG")
	equalBytes(t, t3.Bytes(), "abcDEXY")
	equalBytes(t, t1.Bytes(), "abcDE")
	if t2.Version() == t3.Version() {
		t.Fatal("two applies on one base produced equal versions")
	}
}

func TestEditMultiChangeGeneral(t *testing.T) {
	data, lens, _ := pieceText(30)
	base := textFromPieces(t, data, lens)
	if base.rootIsLeaf {
		t.Fatal("test expects a multi-level tree")
	}
	bounds := runeBoundaries(data)
	specs := []editSpec{
		{from: bounds[1], to: bounds[4], insert: []byte("X")},
		{from: bounds[10], to: bounds[10], insert: []byte("inserted\n")},
		{from: bounds[15], to: bounds[20], insert: []byte("€")},
		{from: bounds[25], to: bounds[26], insert: nil},
	}
	want := applyOracle(data, specs)
	txt := base.edit(specs)
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), want)
	equalBytes(t, base.Bytes(), data)
	if txt.Version() != base.Version()+1 {
		t.Fatalf("version %d, want %d", txt.Version(), base.Version()+1)
	}
}

func TestEditLeafFastPathWithAncestors(t *testing.T) {
	data := strings.Repeat("a", 30)
	lens := make([]int, 30)
	for i := range lens {
		lens[i] = 1
	}
	base := textFromPieces(t, data, lens)
	if base.rootIsLeaf {
		t.Fatal("expected multi-level tree")
	}
	beforeLeaves := base.a.nLeaves
	beforeInternals := base.a.nInternals
	txt := base.edit([]editSpec{{from: 2, to: 3, insert: []byte("XY")}})
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), "aaXY"+strings.Repeat("a", 27))
	if txt.a.nLeaves != beforeLeaves+1 || txt.a.nInternals != beforeInternals+1 {
		t.Fatalf("path copy allocations: leaves %d->%d internals %d->%d",
			beforeLeaves, txt.a.nLeaves, beforeInternals, txt.a.nInternals)
	}
}

func TestEditLeafOverflowFallsBack(t *testing.T) {
	data := strings.Repeat("b", 12)
	lens := make([]int, 12)
	for i := range lens {
		lens[i] = 1
	}
	base := textFromPieces(t, data, lens)
	if !base.rootIsLeaf {
		t.Fatal("expected single leaf")
	}
	txt := base.edit([]editSpec{{from: 0, to: 0, insert: []byte("x")}})
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), "x"+data)
	if len(txt.collectPieces()) != 13 {
		t.Fatalf("pieces %d, want 13", len(txt.collectPieces()))
	}
	if txt.rootIsLeaf {
		t.Fatal("13 pieces must not fit into one leaf")
	}
	equalBytes(t, base.Bytes(), data)
}

func TestEditLargeInsertChunkBoundaryRune(t *testing.T) {
	base := NewText([]byte("start"))
	insert := strings.Repeat("a", chunkSize-1) + "é" + "bbbb"
	// 'é' straddles the 64 KiB boundary: its first byte is at chunkSize-1.
	specs := []editSpec{{from: 5, to: 5, insert: []byte(insert)}}
	txt := base.edit(specs)
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), "start"+insert)
	pieces := txt.collectPieces()
	if len(pieces) < 2 {
		t.Fatalf("expected insert to split across chunks, got %d pieces", len(pieces))
	}
	for _, p := range pieces {
		if p.length > chunkSize {
			t.Fatalf("piece length %d > chunk size", p.length)
		}
		if !utf8.Valid(txt.pieceBytes(p)) {
			t.Fatalf("piece splits a rune: %+v", p)
		}
	}
}

func TestEditDeleteToEmptyAndInsertBack(t *testing.T) {
	base := NewText([]byte("abc\ndef"))
	txt := base.edit([]editSpec{{from: 0, to: 7, insert: nil}})
	checkInvariants(t, txt)
	if txt.Len() != 0 || txt.LineCount() != 1 || len(txt.Bytes()) != 0 {
		t.Fatalf("empty result: len=%d lines=%d", txt.Len(), txt.LineCount())
	}
	if !txt.rootIsLeaf || txt.view().leaf(txt.root).count != 0 {
		t.Fatal("empty document must be one empty leaf")
	}
	if l := txt.Line(0); len(l) != 0 {
		t.Fatalf("empty line %q", l)
	}
	txt2 := txt.edit([]editSpec{{from: 0, to: 0, insert: []byte("new")}})
	checkInvariants(t, txt2)
	equalBytes(t, txt2.Bytes(), "new")
	equalBytes(t, base.Bytes(), "abc\ndef")
}

func TestEditZeroLengthInsertChain(t *testing.T) {
	base := NewText([]byte("abc"))
	specs := make([]editSpec, 0, 16)
	oracle := applyOracle("abc", specs)
	for i := 0; i < 16; i++ {
		specs = append(specs, editSpec{from: 1, to: 1, insert: []byte{byte('a' + i)}})
		oracle = applyOracle("abc", specs)
	}
	// Same-position inserts in original coordinates must keep spec order in oracle too.
	txt := base.edit(specs)
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), oracle)
}

func TestEditPanics(t *testing.T) {
	base := NewText([]byte("aé b"))
	tests := []struct {
		name  string
		specs []editSpec
	}{
		{"negative from", []editSpec{{from: -1, to: 0}}},
		{"to before from", []editSpec{{from: 2, to: 1}}},
		{"past end", []editSpec{{from: 0, to: 99}}},
		{"unsorted", []editSpec{{from: 3, to: 4}, {from: 1, to: 2}}},
		{"overlapping", []editSpec{{from: 0, to: 3}, {from: 2, to: 5}}},
		{"mid rune from", []editSpec{{from: 2, to: 3}}},
		{"mid rune to", []editSpec{{from: 0, to: 2}}},
		{"carriage return", []editSpec{{from: 0, to: 0, insert: []byte("\r\n")}}},
		{"invalid utf8", []editSpec{{from: 0, to: 0, insert: []byte{0xFF}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s did not panic", tt.name)
				}
			}()
			base.edit(tt.specs)
		})
	}
}

func TestEditNoSpecsReturnsSameText(t *testing.T) {
	base := NewText([]byte("abc"))
	if got := base.edit(nil); got != base {
		t.Fatal("edit with no specs returned a new Text")
	}
	if got := base.edit([]editSpec{}); got != base {
		t.Fatal("edit with empty specs returned a new Text")
	}
}

func TestEditLargeTreeStress(t *testing.T) {
	data := strings.Repeat("a", 145)
	lens := make([]int, 145)
	for i := range lens {
		lens[i] = 1
	}
	base := textFromPieces(t, data, lens)
	cases := [][]editSpec{
		{{from: 0, to: 10}},
		{{from: 10, to: 100}},
		{{from: 100, to: 145}},
		{{from: 0, to: 145}},
		{{from: 0, to: 145, insert: []byte("xyz")}},
		{{from: 50, to: 50, insert: []byte("hello")}},
		{{from: 0, to: 1}, {from: 2, to: 144}, {from: 144, to: 145, insert: []byte("Q")}},
	}
	for i, specs := range cases {
		txt := base.edit(specs)
		checkInvariants(t, txt)
		equalBytes(t, txt.Bytes(), applyOracle(data, specs))
		if i == 0 && txt.rootIsLeaf {
			t.Fatalf("case %d: expected non-leaf tree after deleting 10 of 145 pieces", i)
		}
	}
	equalBytes(t, base.Bytes(), data)
}

func TestSplitPanics(t *testing.T) {
	base := NewText([]byte("abc"))
	ops := treeOps{s: base.s, a: base.a}
	for _, off := range []int32{-1, 4} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("split(%d) did not panic", off)
				}
			}()
			ops.split(base.rootRef(), off, biasLeft)
		}()
	}
	empty := NewText(nil)
	opsE := treeOps{s: empty.s, a: empty.a}
	if l, r := opsE.split(empty.rootRef(), 0, biasLeft); !opsE.isEmpty(l) || !opsE.isEmpty(r) {
		t.Fatal("split of empty tree must return empty halves")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("split(1) on empty tree did not panic")
			}
		}()
		opsE.split(empty.rootRef(), 1, biasLeft)
	}()
}

func TestSliceTreeRange(t *testing.T) {
	data, lens, _ := pieceText(50)
	base := textFromPieces(t, data, lens)
	ops := treeOps{s: base.s, a: base.a}
	offsets := runeBoundaries(data)
	for _, from := range offsets {
		for _, to := range offsets {
			if to < from {
				continue
			}
			tree := ops.sliceTree(base.rootRef(), toInt32(from), toInt32(to))
			part := textFromTree(t, base, tree)
			equalBytes(t, part.Bytes(), data[from:to])
		}
	}
}

func TestConcatHeightMismatchPanic(t *testing.T) {
	// Build a leaf and a height-1 tree and ensure pushTree handles the delta.
	data, lens, _ := pieceText(20)
	base := textFromPieces(t, data, lens)
	ops := treeOps{s: base.s, a: base.a}
	leafTree := ops.build(base.collectPieces()[:1])
	tallTree := ops.build(base.collectPieces()[:15])
	if ops.height(leafTree) != 0 || ops.height(tallTree) != 1 {
		t.Fatalf("unexpected heights %d %d", ops.height(leafTree), ops.height(tallTree))
	}
	joined := ops.concat(leafTree, tallTree)
	jt := textFromTree(t, base, joined)
	if !bytes.HasPrefix(jt.Bytes(), base.Bytes()[:utf8.RuneLen('a')]) {
		t.Fatal("unexpected prefix")
	}
}
