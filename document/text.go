package document

import (
	"bytes"
	"iter"
	"unicode/utf8"
	"unsafe"
)

// Position is a 0-based line and column. Column is measured in the units of
// the Encoding used to produce it (UTF-8 bytes, UTF-16 code units or Unicode
// scalar values).
type Position struct {
	Line   int
	Column int
}

// Encoding selects the unit of Position columns: UTF-8 bytes, UTF-16 code
// units (LSP default) or Unicode scalar values (UTF-32).
type Encoding uint8

const (
	// EncUTF8 measures columns in UTF-8 bytes (the zero value).
	EncUTF8 Encoding = iota
	// EncUTF16 measures columns in UTF-16 code units.
	EncUTF16
	// EncUTF32 measures columns in Unicode scalar values.
	EncUTF32
)

// nodeView is a frozen view of an arena's page tables; every Text publishes
// its own slices cut with a full slice expression so readers need no lock.
type nodeView struct {
	internals []*[pageSize]internalNode
	leaves    []*[pageSize]leafNode
}

// internal returns the internal node at idx.
func (v nodeView) internal(idx int32) *internalNode {
	if idx < 0 {
		panic("document: invalid internal node index")
	}
	return &v.internals[idx/pageSize][idx%pageSize]
}

// leaf returns the leaf node at idx.
func (v nodeView) leaf(idx int32) *leafNode {
	if idx < 0 {
		panic("document: invalid leaf node index")
	}
	return &v.leaves[idx/pageSize][idx%pageSize]
}

// Text is an immutable document snapshot. All read operations are lock-free and
// safe for concurrent use; edits create a new Text while old snapshots stay
// valid.
type Text struct {
	s          *store
	a          *arena
	chunks     []*chunk                  // s[:n:n] of the store's table at publication.
	lineIdx    []*lineIndex              // s[:n:n] of the per-chunk line indexes at publication.
	internals  []*[pageSize]internalNode // a.internalPages[:m:m] at publication.
	leaves     []*[pageSize]leafNode     // a.leafPages[:k:k] at publication.
	root       int32
	rootIsLeaf bool
	summary    summary
	version    uint64
}

// view returns the frozen node view of this snapshot.
func (t *Text) view() nodeView {
	return nodeView{internals: t.internals, leaves: t.leaves}
}

// rootRef returns the tree reference of the root.
func (t *Text) rootRef() treeRef {
	return treeRef{root: t.root, isLeaf: t.rootIsLeaf}
}

// Len returns the length of the document in UTF-8 bytes.
func (t *Text) Len() int {
	return int(t.summary.bytes)
}

// LineCount returns the number of lines. A document ending in '\n' has an
// additional empty last line.
func (t *Text) LineCount() int {
	return int(t.summary.lfs) + 1
}

// Version returns the version assigned by the document lineage.
func (t *Text) Version() uint64 {
	return t.version
}

// pieceBytes returns the full byte range of a piece with cap cut to length.
func (t *Text) pieceBytes(p piece) []byte {
	c := t.chunks[p.chunkIdx]
	end := p.offset + p.length
	return c[p.offset:end:end]
}

// viewString returns an immutable, zero-copy string view over b and empty
// string when b is empty.
//
// Invariant (ADR-001 v2.3, "Immutable public views"): the bytes of b must never
// be modified again while the string exists. Callers may pass only storage the
// store and ChangeSet invariants already freeze:
//   - original chunks are read-only after Load (store.origChunks);
//   - add chunks are written only by appending at their end (store.reserve
//     returns newly reserved ranges), and a published range is never rewritten;
//   - compaction builds fresh store and arena storage and leaves every old
//     snapshot valid;
//   - ChangeSet inserted text is immutable after construction, Compose, Map
//     and decode.
//
// It must never be applied to a reusable scratch buffer such as the line
// reader buffer: the next use would rewrite the string's bytes. Multi-piece
// lines are therefore copied with string(buf). This helper is the only place
// the document package converts bytes to a string view.
func viewString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b)) //nolint:gosec // G103: viewString only views immutable store/ChangeSet bytes; see the invariant above.
}

// byteAt returns the byte at offset; offset must be in [0, Len).
func (t *Text) byteAt(offset int) byte {
	res, ok := t.view().seek(t.root, t.rootIsLeaf, dimBytes, toInt32(offset), biasRight)
	if !ok {
		panic("document: offset out of range")
	}
	local := toInt32(offset) - res.before.bytes
	c := t.chunks[res.piece.chunkIdx]
	return c[res.piece.offset+local]
}

// checkRuneBoundary panics when offset is inside a UTF-8 rune. Offsets 0 and
// Len are always boundaries.
func (t *Text) checkRuneBoundary(offset int) {
	if offset <= 0 || offset >= t.Len() {
		return
	}
	if t.byteAt(offset)&0xC0 == 0x80 {
		panic("document: offset is inside a UTF-8 rune")
	}
}

// checkRange validates a byte range and both of its rune boundaries.
func (t *Text) checkRange(from, to int) {
	if from < 0 || to < from || to > t.Len() {
		panic("document: range out of bounds")
	}
	t.checkRuneBoundary(from)
	t.checkRuneBoundary(to)
}

// checkLine panics when n is not a valid 0-based line index.
func (t *Text) checkLine(n int) {
	if n < 0 || n >= t.LineCount() {
		panic("document: line index out of range")
	}
}

// Chunks returns an iterator over zero-copy immutable string views covering
// byte range [from, to). Every string views the piece-backed chunk bytes
// directly (no copy), is immutable by type, and stays valid while it is
// referenced — including after the snapshot is dropped. Bad ranges or mid-rune
// offsets panic.
func (t *Text) Chunks(from, to int) iter.Seq[string] {
	t.checkRange(from, to)
	return func(yield func(string) bool) {
		if from == to {
			return
		}
		w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, toInt32(from))
		remain := to - from
		for w.valid && remain > 0 {
			data := w.data()
			take := len(data)
			if take > remain {
				take = remain
			}
			if !yield(viewString(data[:take])) {
				return
			}
			remain -= take
			if take < len(data) {
				return
			}
			w.next()
		}
	}
}

// Slice returns a fresh copy of bytes [from, to). Bad ranges or mid-rune
// offsets panic.
func (t *Text) Slice(from, to int) []byte {
	if from < 0 || to < from || to > t.Len() {
		panic("document: range out of bounds")
	}
	if from == to {
		t.checkRuneBoundary(from)
		return make([]byte, 0)
	}
	// A single walk validates both rune boundaries and copies the bytes;
	// byteAt-based boundary checks would add two tree seeks per call.
	w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, toInt32(from))
	if !w.valid {
		panic("document: range out of bounds")
	}
	data := w.data()
	if from > 0 && data[0]&0xC0 == 0x80 {
		panic("document: offset is inside a UTF-8 rune")
	}
	out := make([]byte, 0, to-from)
	remain := to - from
	var lastData []byte
	lastTake := 0
	for remain > 0 {
		take := len(data)
		if take > remain {
			take = remain
		}
		out = append(out, data[:take]...)
		remain -= take
		lastData, lastTake = data, take
		if remain > 0 {
			w.next()
			data = w.data()
		}
	}
	if to < t.Len() {
		t.checkBoundaryAtStop(&w, lastData, lastTake)
	}
	return out
}

// checkBoundaryAtStop checks the byte at to after the Slice copy loop stopped:
// it is either the next byte of the last piece or the first byte of the next
// piece.
func (t *Text) checkBoundaryAtStop(w *pieceWalker, data []byte, take int) {
	if take < len(data) {
		t.checkBoundaryByte(data[take])
		return
	}
	w.next()
	t.checkBoundaryByte(w.data()[0])
}

// checkBoundaryByte panics when b is a UTF-8 continuation byte, i.e. the
// offset it sits at is inside a rune.
func (t *Text) checkBoundaryByte(b byte) {
	if b&0xC0 == 0x80 {
		panic("document: offset is inside a UTF-8 rune")
	}
}

// Bytes returns a fresh copy of the whole document.
func (t *Text) Bytes() []byte {
	return t.Slice(0, t.Len())
}

// LineStart returns the byte offset at which line n begins.
func (t *Text) LineStart(n int) int {
	t.checkLine(n)
	if n == 0 {
		return 0
	}
	return t.lineStartOffset(n)
}

// lineStartOffset returns the start offset of line n (0 <= n < LineCount).
func (t *Text) lineStartOffset(n int) int {
	if n == 0 {
		return 0
	}
	res, ok := t.view().seek(t.root, t.rootIsLeaf, dimLFs, toInt32(n), biasLeft)
	if !ok {
		panic("document: line index out of range")
	}
	k := toInt32(n) - res.before.lfs
	if k <= 0 {
		panic("document: invalid line seek")
	}
	p := res.piece
	li := t.lineIdx[p.chunkIdx]
	if li == nil {
		panic("document: piece line index missing")
	}
	pos := li.at(p.lfBefore + k - 1)
	return int(res.before.bytes) + int(pos) - int(p.offset) + 1
}

// AppendLine appends the content of line n (without the terminating '\n') to
// dst and returns the extended slice. With a preallocated dst it allocates
// nothing on the hot path.
func (t *Text) AppendLine(dst []byte, n int) []byte {
	t.checkLine(n)
	start := int32(0)
	if n > 0 {
		start = toInt32(t.lineStartOffset(n))
	}
	w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, start)
	for w.valid {
		data := w.data()
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			return append(dst, data[:idx]...)
		}
		dst = append(dst, data...)
		w.next()
	}
	return dst
}

// Line returns a fresh copy of the content of line n without its '\n'.
func (t *Text) Line(n int) []byte {
	t.checkLine(n)
	return t.AppendLine(make([]byte, 0, 16), n)
}

// Lines iterates over line numbers [from, to), yielding the line number and
// its content without the terminating '\n'. Content is an immutable string,
// valid while referenced (also after the snapshot is dropped): a line held by
// one piece is a zero-copy view of the chunk bytes, while a line spanning
// pieces is a fresh string copied out of the line reader's scratch buffer.
// Bad line ranges panic.
func (t *Text) Lines(from, to int) iter.Seq2[int, string] {
	lineCount := t.LineCount()
	if from < 0 || to < from || to > lineCount {
		panic("document: line range out of bounds")
	}
	return func(yield func(int, string) bool) {
		if from == to {
			return
		}
		if from == lineCount {
			return
		}
		start := 0
		if from > 0 {
			start = t.lineStartOffset(from)
		}
		lr := lineReader{w: newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, toInt32(start))}
		for line := from; line < to; line++ {
			content, hadNewline := lr.next()
			if !yield(line, content) {
				return
			}
			if !hadNewline {
				return
			}
		}
	}
}

// lineReader yields lines sequentially from a piece walker, reusing one buffer
// for lines that span pieces.
type lineReader struct {
	w   pieceWalker
	buf []byte
}

// next returns the next line content and whether it ended with a newline. A
// line inside one piece is a zero-copy immutable view; a line assembled from
// several pieces is copied with string(lr.buf) because lr.buf is reused by the
// next call.
func (lr *lineReader) next() (string, bool) {
	if !lr.w.valid {
		return "", false
	}
	data := lr.w.data()
	if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
		lr.w.consume(toInt32(idx))
		lr.w.consume(1)
		return viewString(data[:idx]), true
	}
	if !lr.w.hasNextPiece() {
		// Final line without a trailing newline held by one piece: the bytes
		// are immutable chunk storage, so return a zero-copy view.
		lr.w.next()
		return viewString(data), false
	}
	lr.buf = lr.buf[:0]
	lr.buf = append(lr.buf, data...)
	lr.w.consume(toInt32(len(data)))
	for lr.w.valid {
		seg := lr.w.data()
		if idx := bytes.IndexByte(seg, '\n'); idx >= 0 {
			lr.buf = append(lr.buf, seg[:idx]...)
			lr.w.consume(toInt32(idx))
			lr.w.consume(1)
			return string(lr.buf), true
		}
		lr.buf = append(lr.buf, seg...)
		lr.w.consume(toInt32(len(seg)))
	}
	return string(lr.buf), false
}

// validateEncoding panics on an unknown Encoding.
func validateEncoding(enc Encoding) {
	switch enc {
	case EncUTF8, EncUTF16, EncUTF32:
	default:
		panic("document: invalid encoding")
	}
}

// PositionOf converts a byte offset to a line and column in enc units. Bad or
// mid-rune offsets panic.
func (t *Text) PositionOf(offset int, enc Encoding) Position {
	validateEncoding(enc)
	if offset < 0 || offset > t.Len() {
		panic("document: offset out of range")
	}
	t.checkRuneBoundary(offset)
	if offset == 0 {
		return Position{}
	}
	var line int
	if offset == t.Len() {
		line = int(t.summary.lfs)
	} else {
		res, ok := t.view().seek(t.root, t.rootIsLeaf, dimBytes, toInt32(offset), biasRight)
		if !ok {
			panic("document: offset out of range")
		}
		local := toInt32(offset) - res.before.bytes
		c := t.chunks[res.piece.chunkIdx]
		prefix := c[res.piece.offset : res.piece.offset+local]
		line = int(res.before.lfs + countLineFeeds(prefix))
	}
	start := 0
	if line > 0 {
		start = t.lineStartOffset(line)
	}
	return Position{Line: line, Column: t.unitsInRange(start, offset, enc)}
}

// unitsInRange counts encoding units between two rune-aligned byte offsets.
func (t *Text) unitsInRange(start, end int, enc Encoding) int {
	if start == end {
		return 0
	}
	if enc == EncUTF8 {
		return end - start
	}
	return t.scanUnits(start, end, enc)
}

// scanUnits counts UTF-16 units or Unicode scalar values in [start, end).
func (t *Text) scanUnits(start, end int, enc Encoding) int {
	w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, toInt32(start))
	remain := end - start
	units := 0
	for w.valid && remain > 0 {
		data := w.data()
		take := len(data)
		if take > remain {
			take = remain
		}
		seg := data[:take]
		for i := 0; i < len(seg); {
			r, size := utf8.DecodeRune(seg[i:])
			if r == utf8.RuneError && size == 1 {
				panic("document: invalid UTF-8")
			}
			units += unitWidth(r, enc)
			i += size
		}
		remain -= take
		if take < len(data) {
			break
		}
		w.next()
	}
	if remain != 0 {
		panic("document: range out of bounds")
	}
	return units
}

// unitWidth returns the number of enc units a rune occupies.
func unitWidth(r rune, enc Encoding) int {
	switch enc {
	case EncUTF16:
		if r >= 0x10000 {
			return 2
		}
		return 1
	case EncUTF32:
		return 1
	default:
		panic("document: unsupported encoding")
	}
}

// lineByteLength returns the byte length of the line starting at start.
func (t *Text) lineByteLength(start int) int {
	w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, toInt32(start))
	total := 0
	for w.valid {
		data := w.data()
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			return total + idx
		}
		total += len(data)
		w.next()
	}
	return total
}

// OffsetOf converts a line and column in enc units to a byte offset. Bad
// positions, columns beyond the line or positions inside a rune panic.
func (t *Text) OffsetOf(p Position, enc Encoding) int {
	validateEncoding(enc)
	t.checkLine(p.Line)
	if p.Column < 0 {
		panic("document: invalid position")
	}
	start := 0
	if p.Line > 0 {
		start = t.lineStartOffset(p.Line)
	}
	if enc == EncUTF8 {
		lineLen := t.lineByteLength(start)
		if p.Column > lineLen {
			panic("document: position column out of range")
		}
		if p.Column > 0 && p.Column < lineLen && !utf8.RuneStart(t.byteAt(start+p.Column)) {
			panic("document: position is inside a UTF-8 rune")
		}
		return start + p.Column
	}
	return t.offsetInLineEncoded(start, p.Column, enc)
}

// offsetInLineEncoded resolves a UTF-16 or UTF-32 column within a line.
func (t *Text) offsetInLineEncoded(start, col int, enc Encoding) int {
	w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, toInt32(start))
	pos := start
	units := 0
	var hit bool
	for w.valid {
		data := w.data()
		seg := data
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			seg = data[:idx]
		}
		pos, units, hit = scanLineRunes(seg, pos, units, col, enc)
		if hit {
			return pos
		}
		if len(seg) < len(data) {
			if units == col {
				return pos
			}
			panic("document: position column out of range")
		}
		w.consume(toInt32(len(data)))
	}
	if units == col {
		return pos
	}
	panic("document: position column out of range")
}

// scanLineRunes advances through runes of seg, counting enc units from units
// at byte offset pos. It returns the updated pos and units and whether the
// target column was reached at pos.
func scanLineRunes(seg []byte, pos, units, col int, enc Encoding) (int, int, bool) {
	for i := 0; i < len(seg); {
		r, size := utf8.DecodeRune(seg[i:])
		if r == utf8.RuneError && size == 1 {
			panic("document: invalid UTF-8")
		}
		if units == col {
			return pos + i, units, true
		}
		units += unitWidth(r, enc)
		if units > col {
			panic("document: position splits a rune")
		}
		i += size
	}
	return pos + len(seg), units, false
}

// collectPieces returns all pieces of the document in order.
func (t *Text) collectPieces() []piece {
	w := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, 0)
	var out []piece
	for w.valid {
		out = append(out, w.piece)
		w.next()
	}
	return out
}

// walkFrame is one internal node on a piece walker's path to its leaf.
type walkFrame struct {
	node   int32
	height uint8
	child  int
}

// pieceWalker walks pieces in document order starting at a byte offset. Its
// path stack is a fixed array so AppendLine stays zero-allocation for shallow
// trees.
type pieceWalker struct {
	view    nodeView
	chunks  []*chunk
	frames  [maxTreeHeight]walkFrame
	nFrames int
	leafIdx int32
	slot    int
	piece   piece
	off     int32
	valid   bool
}

// newPieceWalker creates a walker at byte offset (which must be in [0, Len]).
func newPieceWalker(v nodeView, chunks []*chunk, root int32, rootIsLeaf bool, offset int32) pieceWalker {
	w := pieceWalker{view: v, chunks: chunks}
	w.seek(offset, root, rootIsLeaf)
	return w
}

// seek positions the walker at the piece containing offset, or at the piece
// starting at offset at a piece boundary (bias right). offset == Len makes the
// walker invalid.
func (w *pieceWalker) seek(offset, root int32, rootIsLeaf bool) {
	w.valid = false
	w.nFrames = 0
	if root < 0 {
		return
	}
	if rootIsLeaf {
		w.leafIdx = root
		w.initLeaf(offset)
		return
	}
	var nodeStart int32
	cur := root
	for {
		n := w.view.internal(cur)
		var before int32
		chosen := -1
		for i := 0; i < int(n.count); i++ {
			cb := n.child[i].summary.bytes
			if offset < nodeStart+before+cb {
				chosen = i
				break
			}
			before += cb
		}
		if chosen < 0 {
			return
		}
		if w.nFrames >= maxTreeHeight {
			panic("document: tree height exceeds limit")
		}
		w.frames[w.nFrames] = walkFrame{node: cur, height: n.height, child: chosen}
		w.nFrames++
		nodeStart += before
		child := n.child[chosen].index
		if n.height == 1 {
			w.leafIdx = child
			w.initLeaf(offset - nodeStart)
			return
		}
		cur = child
	}
}

// initLeaf positions the walker inside the leaf at local byte offset.
func (w *pieceWalker) initLeaf(local int32) {
	node := w.view.leaf(w.leafIdx)
	var pos int32
	for i := 0; i < int(node.count); i++ {
		p := node.items[i].piece
		if local < pos+p.length {
			w.slot = i
			w.piece = p
			w.off = local - pos
			w.valid = true
			return
		}
		pos += p.length
	}
	w.valid = false
}

// data returns the remaining bytes of the current piece, cut with cap == len.
func (w *pieceWalker) data() []byte {
	p := w.piece
	c := w.chunks[p.chunkIdx]
	start := p.offset + w.off
	end := p.offset + p.length
	return c[start:end:end]
}

// consume advances by n bytes within the current piece, moving to the next
// piece when the current one is exhausted.
func (w *pieceWalker) consume(n int32) {
	if n == 0 {
		return
	}
	if !w.valid {
		panic("document: walker at end")
	}
	if n < 0 || w.off+n > w.piece.length {
		panic("document: walker consumed past piece")
	}
	w.off += n
	if w.off == w.piece.length {
		w.nextSlot()
	}
}

// next advances to the next piece.
func (w *pieceWalker) next() {
	if !w.valid {
		return
	}
	w.nextSlot()
}

// hasNextPiece reports whether another piece follows the current one without
// advancing the walker.
func (w *pieceWalker) hasNextPiece() bool {
	if !w.valid {
		return false
	}
	n := *w
	n.next()
	return n.valid
}

// nextSlot advances to the next slot in the current leaf or ascends.
func (w *pieceWalker) nextSlot() {
	node := w.view.leaf(w.leafIdx)
	if w.slot+1 < int(node.count) {
		w.slot++
		w.piece = node.items[w.slot].piece
		w.off = 0
		return
	}
	w.ascend()
}

// ascend finds the next sibling subtree and descends to its leftmost leaf.
func (w *pieceWalker) ascend() {
	for w.nFrames > 0 {
		w.nFrames--
		f := w.frames[w.nFrames]
		node := w.view.internal(f.node)
		if f.child+1 < int(node.count) {
			w.frames[w.nFrames] = walkFrame{node: f.node, height: f.height, child: f.child + 1}
			w.nFrames++
			w.descendLeftmost(node.child[f.child+1].index, f.height)
			return
		}
	}
	w.valid = false
}

// descendLeftmost parks the walker at the leftmost leaf of a child subtree.
// parentHeight is the height of the parent whose child is nodeIdx.
func (w *pieceWalker) descendLeftmost(nodeIdx int32, parentHeight uint8) {
	cur := nodeIdx
	h := parentHeight - 1
	for h > 0 {
		n := w.view.internal(cur)
		if w.nFrames >= maxTreeHeight {
			panic("document: tree height exceeds limit")
		}
		w.frames[w.nFrames] = walkFrame{node: cur, height: n.height, child: 0}
		w.nFrames++
		cur = n.child[0].index
		h = n.height - 1
	}
	w.leafIdx = cur
	node := w.view.leaf(cur)
	if node.count == 0 {
		panic("document: empty leaf in non-empty tree")
	}
	w.slot = 0
	w.piece = node.items[0].piece
	w.off = 0
	w.valid = true
}
