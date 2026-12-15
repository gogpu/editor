package document

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

type invariantChecker struct {
	t      testing.TB
	txt    *Text
	v      nodeView
	pieces []piece
}

// checkInvariants verifies every tree and storage invariant of ADR-001 v2.2.
func checkInvariants(t testing.TB, txt *Text) {
	t.Helper()
	if txt == nil {
		t.Fatal("nil Text")
	}
	c := &invariantChecker{t: t, txt: txt, v: txt.view()}
	c.checkHeaders()
	rootExpected := 0
	if !txt.rootIsLeaf {
		rootExpected = -1
	}
	rootSum := c.visit(txt.root, txt.rootIsLeaf, rootExpected, true)
	if rootSum != txt.summary {
		t.Fatalf("root summary %+v, instantiated %+v", txt.summary, rootSum)
	}
	c.checkPieceTotal()
}

func (c *invariantChecker) failf(format string, args ...any) {
	c.t.Helper()
	c.t.Fatalf(format, args...)
}

func (c *invariantChecker) checkHeaders() {
	c.t.Helper()
	if cap(c.txt.chunks) != len(c.txt.chunks) || cap(c.txt.lineIdx) != len(c.txt.lineIdx) ||
		cap(c.txt.internals) != len(c.txt.internals) || cap(c.txt.leaves) != len(c.txt.leaves) {
		c.failf("published slice headers not cut with cap == len: chunks %d/%d lineIdx %d/%d internals %d/%d leaves %d/%d",
			len(c.txt.chunks), cap(c.txt.chunks), len(c.txt.lineIdx), cap(c.txt.lineIdx),
			len(c.txt.internals), cap(c.txt.internals), len(c.txt.leaves), cap(c.txt.leaves))
	}
	if len(c.txt.lineIdx) != len(c.txt.chunks) {
		c.failf("line index table len %d != chunk table len %d", len(c.txt.lineIdx), len(c.txt.chunks))
	}
	if c.txt.root < 0 {
		c.failf("root index negative")
	}
}

func (c *invariantChecker) checkPieceTotal() {
	c.t.Helper()
	var total int
	for _, p := range c.pieces {
		total += int(p.length)
	}
	if total != c.txt.Len() {
		c.failf("piece bytes total %d, Len %d", total, c.txt.Len())
	}
	if len(c.pieces) == 0 && c.txt.rootIsLeaf && c.v.leaf(c.txt.root).count != 0 {
		c.failf("non-empty leaf with zero pieces")
	}
	if len(c.pieces) != 0 && c.txt.rootIsLeaf && c.v.leaf(c.txt.root).count == 0 {
		c.failf("pieces collected from empty root leaf")
	}
}

func (c *invariantChecker) visit(idx int32, isLeaf bool, expectedHeight int, isRoot bool) summary {
	c.t.Helper()
	if isLeaf {
		return c.visitLeaf(idx, expectedHeight, isRoot)
	}
	return c.visitInternal(idx, expectedHeight, isRoot)
}

func (c *invariantChecker) visitLeaf(idx int32, expectedHeight int, isRoot bool) summary {
	c.t.Helper()
	if expectedHeight != 0 {
		c.failf("leaf at height %d", expectedHeight)
	}
	if idx < 0 {
		c.failf("negative leaf index")
	}
	n := c.v.leaf(idx)
	if int(n.count) > maxFanout {
		c.failf("leaf count %d > %d", n.count, maxFanout)
	}
	if n.count == 0 && !isRoot {
		c.failf("empty leaf in non-empty tree")
	}
	var s summary
	for i := 0; i < int(n.count); i++ {
		p := n.items[i].piece
		s.add(c.checkPiece(p, n.items[i].summary))
		c.pieces = append(c.pieces, p)
	}
	return s
}

func (c *invariantChecker) checkPiece(p piece, cached summary) summary {
	c.t.Helper()
	if p.length <= 0 || p.offset < 0 || p.offset+p.length > chunkSize {
		c.failf("bad piece geometry: %+v", p)
	}
	if int(p.chunkIdx) >= len(c.txt.chunks) {
		c.failf("piece chunk index %d out of range %d", p.chunkIdx, len(c.txt.chunks))
	}
	if p.kind != kindText {
		c.failf("unexpected piece kind %d", p.kind)
	}
	ch := c.txt.chunks[p.chunkIdx]
	data := ch[p.offset : p.offset+p.length : p.offset+p.length]
	c.checkPieceBytes(p, data)
	ps := summarizeData(data)
	if ps != cached {
		c.failf("piece summary %+v, want %+v", cached, ps)
	}
	if ps.lfs != p.lfCount {
		c.failf("summary lfs %d != piece lfCount %d", ps.lfs, p.lfCount)
	}
	c.checkLineIndex(p, ch, data)
	return ps
}

// checkLineIndex verifies the piece's newline rank in its chunk and that the
// chunk line index resolves every newline of the piece.
func (c *invariantChecker) checkLineIndex(p piece, ch *chunk, data []byte) {
	c.t.Helper()
	if p.lfBefore < 0 {
		c.failf("negative piece lfBefore: %+v", p)
	}
	if before := countLineFeeds(ch[:p.offset:p.offset]); before != p.lfBefore {
		c.failf("piece lfBefore %d, chunk has %d newlines before offset %d", p.lfBefore, before, p.offset)
	}
	if p.lfCount == 0 {
		return
	}
	li := c.txt.lineIdx[p.chunkIdx]
	if li == nil {
		c.failf("missing line index for chunk %d", p.chunkIdx)
	}
	rank := p.lfBefore
	for i := 0; i < len(data); i++ {
		if data[i] != '\n' {
			continue
		}
		if got := li.at(rank); int(got) != int(p.offset)+i {
			c.failf("line index rank %d = %d, want newline at chunk offset %d", rank, got, int(p.offset)+i)
		}
		rank++
	}
	if rank-p.lfBefore != p.lfCount {
		c.failf("line index verified %d newlines, piece lfCount %d", rank-p.lfBefore, p.lfCount)
	}
}

func (c *invariantChecker) checkPieceBytes(p piece, data []byte) {
	c.t.Helper()
	if bytes.IndexByte(data, '\r') >= 0 {
		c.failf("piece contains carriage return: %+v", p)
	}
	if !utf8.Valid(data) {
		c.failf("piece is not valid UTF-8: %+v", p)
	}
	if got := countLineFeeds(data); got != p.lfCount {
		c.failf("piece lfCount %d, bytes have %d", p.lfCount, got)
	}
}

func (c *invariantChecker) visitInternal(idx int32, expectedHeight int, isRoot bool) summary {
	c.t.Helper()
	if idx < 0 {
		c.failf("negative internal index")
	}
	n := c.v.internal(idx)
	c.checkInternalShape(n, expectedHeight, isRoot)
	childLeaf := n.height == 1
	var s summary
	for i := 0; i < int(n.count); i++ {
		cs := c.visit(n.child[i].index, childLeaf, int(n.height)-1, false)
		if cs != n.child[i].summary {
			c.failf("child %d summary %+v, instantiated %+v", i, n.child[i].summary, cs)
		}
		s.add(cs)
	}
	return s
}

func (c *invariantChecker) checkInternalShape(n *internalNode, expectedHeight int, isRoot bool) {
	c.t.Helper()
	if n.height == 0 {
		c.failf("internal node with height 0")
	}
	if expectedHeight >= 0 && int(n.height) != expectedHeight {
		c.failf("internal height %d, want %d", n.height, expectedHeight)
	}
	if int(n.count) == 0 || int(n.count) > maxFanout {
		c.failf("internal count %d out of range", n.count)
	}
	if isRoot && n.count < 2 {
		c.failf("root internal node has %d child (root collapse violated)", n.count)
	}
}

// textFromPieces builds a Text directly from one original chunk split into
// pieces of the given byte lengths. Boundaries must be rune boundaries.
func textFromPieces(t *testing.T, data string, lens []int) *Text {
	t.Helper()
	if len(data) > chunkSize {
		t.Fatalf("test helper data too large: %d", len(data))
	}
	sum := 0
	for _, n := range lens {
		if n <= 0 {
			t.Fatalf("piece length must be positive: %d", n)
		}
		sum += n
	}
	if sum != len(data) {
		t.Fatalf("piece lengths sum %d != data length %d", sum, len(data))
	}
	st := newStore(nil)
	if data != "" {
		c := new(chunk)
		copy(c[:], data)
		st.chunks = []*chunk{c}
		var li *lineIndex
		for i := 0; i < len(data); i++ {
			if data[i] == '\n' {
				if li == nil {
					li = &lineIndex{}
				}
				appendLineOffset(li, toUint16(toInt32(i)))
			}
		}
		st.lineIdx = []*lineIndex{li}
		st.origChunks = 1
	}
	pieces := make([]piece, 0, len(lens))
	off := 0
	lfBefore := int32(0)
	for _, n := range lens {
		if off < len(data) && !utf8.RuneStart(data[off]) {
			t.Fatalf("piece boundary %d is mid-rune", off)
		}
		lf := st.countLineFeedsInChunk(0, toInt32(off), toInt32(n))
		pieces = append(pieces, piece{
			chunkIdx: 0,
			offset:   toInt32(off),
			length:   toInt32(n),
			lfCount:  lf,
			lfBefore: lfBefore,
			kind:     kindText,
		})
		lfBefore += lf
		off += n
	}
	ar := newArena()
	o := treeOps{s: st, a: ar}
	tree := o.build(pieces)
	version := st.lin.next.Add(1)
	txt := newTextLocked(st, ar, tree, version)
	checkInvariants(t, txt)
	return txt
}

// textFromTree wraps a treeRef built in base's arena as a Text for assertions.
func textFromTree(t *testing.T, base *Text, tr treeRef) *Text {
	t.Helper()
	txt := newTextLocked(base.s, base.a, tr, base.version+1000)
	checkInvariants(t, txt)
	return txt
}

// equalBytes fails the test when got and want differ.
func equalBytes(t testing.TB, got []byte, want string) {
	t.Helper()
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// applyOracle applies sorted non-overlapping edits to s.
func applyOracle(s string, specs []editSpec) string {
	var b strings.Builder
	pos := 0
	for _, sp := range specs {
		b.WriteString(s[pos:sp.from])
		b.Write(sp.insert)
		pos = sp.to
	}
	b.WriteString(s[pos:])
	return b.String()
}

// runeBoundaries returns byte offsets of every rune boundary in s.
func runeBoundaries(s string) []int {
	out := []int{0}
	for i := range s {
		if i > 0 {
			out = append(out, i)
		}
	}
	if s != "" {
		out = append(out, len(s))
	}
	return out
}

// assertPanics fails unless fn panics.
func assertPanics(t testing.TB, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s did not panic", name)
		}
	}()
	fn()
}

func TestReplacementCharConstant(t *testing.T) {
	if replacementChar != "￼" {
		t.Fatalf("replacementChar = %q", replacementChar)
	}
	if len(replacementChar) != 3 {
		t.Fatalf("replacementChar byte length %d, want 3", len(replacementChar))
	}
	got := summarizeData([]byte(replacementChar))
	want := summary{bytes: 3, utf16: 1, chars: 1}
	if got != want {
		t.Fatalf("replacementChar summary %+v, want %+v", got, want)
	}
}
