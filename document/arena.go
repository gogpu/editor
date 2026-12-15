package document

import (
	"sync"
	"unicode/utf8"
)

// pageSize is the number of tree nodes stored in one arena page. A leaf node
// is about 436 bytes and an internal node about 244 bytes, so one page is
// roughly 14 KiB of leaves or 8 KiB of internals: a single bounded noscan
// allocation per 32 nodes, small enough for tiny documents and large enough
// that loading a multi-megabyte file needs only a handful of page allocations.
// Nodes live behind pointers so a page never reallocates and existing nodes
// never move.
const pageSize = 32

// byteCompactThreshold is the amount of wasted space in add chunks above which
// Text.Compact copies the live text into a fresh store. Below it the cost of a
// full copy outweighs the wasted memory; 1 MiB is 16 chunks.
const byteCompactThreshold = 1 << 20

// internalChild pairs a child node index with its cached summary so a seek
// reads both from the same cache line.
type internalChild struct {
	index   int32
	summary summary
}

// internalNode is a B-tree branch. Children are leaf indices when height == 1
// and internal indices when height > 1. There is no parent index and no free
// list: persistent trees are allocated only at the arena's end.
type internalNode struct {
	height uint8
	count  uint8
	child  [maxFanout]internalChild
}

// leafItem pairs a piece with its cached summary so a seek reads both from the
// same cache line.
type leafItem struct {
	piece   piece
	summary summary
}

// leafNode is a B-tree leaf holding up to maxFanout pieces with their cached
// summaries. A leaf with count == 0 is the empty document leaf.
type leafNode struct {
	count uint8
	items [maxFanout]leafItem
}

// arena owns tree nodes in fixed-size pages behind pointers. Pages are never
// reallocated and nodes are never modified once published; allocation happens
// only at the end, under mu in an edit or exclusive ownership in Load/Compact.
type arena struct {
	mu            sync.Mutex
	internalPages []*[pageSize]internalNode
	leafPages     []*[pageSize]leafNode
	nInternals    int32
	nLeaves       int32
}

// newArena creates an empty node arena.
func newArena() *arena {
	return &arena{}
}

// allocLeafLocked appends one leaf node at the arena's end and returns its
// index. The caller holds a.mu or owns the arena exclusively.
func (a *arena) allocLeafLocked(n *leafNode) int32 {
	idx := a.nLeaves
	pageIdx := idx / pageSize
	if pageIdx == toInt32(len(a.leafPages)) {
		a.leafPages = append(a.leafPages, new([pageSize]leafNode))
	}
	a.leafPages[pageIdx][idx%pageSize] = *n
	a.nLeaves = idx + 1
	return idx
}

// allocInternalLocked appends one internal node at the arena's end and returns
// its index. The caller holds a.mu or owns the arena exclusively.
func (a *arena) allocInternalLocked(n internalNode) int32 {
	idx := a.nInternals
	pageIdx := idx / pageSize
	if pageIdx == toInt32(len(a.internalPages)) {
		a.internalPages = append(a.internalPages, new([pageSize]internalNode))
	}
	a.internalPages[pageIdx][idx%pageSize] = n
	a.nInternals = idx + 1
	return idx
}

// leafAt returns the leaf node at idx. The caller holds a.mu, owns the arena
// exclusively, or reads through a published snapshot of the page table.
func (a *arena) leafAt(idx int32) *leafNode {
	if idx < 0 {
		panic("document: invalid leaf node index")
	}
	return &a.leafPages[idx/pageSize][idx%pageSize]
}

// internalAt returns the internal node at idx. The caller holds a.mu, owns the
// arena exclusively, or reads through a published snapshot of the page table.
func (a *arena) internalAt(idx int32) *internalNode {
	if idx < 0 {
		panic("document: invalid internal node index")
	}
	return &a.internalPages[idx/pageSize][idx%pageSize]
}

// newTextLocked publishes a Text snapshot from the given tree. The caller
// holds the store and arena mutexes (or owns them exclusively). Slice headers
// are cut with a full slice expression so later appends by writers cannot
// touch this snapshot's view.
func newTextLocked(s *store, a *arena, tr treeRef, version uint64) *Text {
	o := treeOps{s: s, a: a}
	tr = o.collapse(tr)
	if o.isEmpty(tr) {
		if tr.root < 0 {
			empty := leafNode{}
			tr = treeRef{root: a.allocLeafLocked(&empty), isLeaf: true}
		}
	}
	var sum summary
	if !o.isEmpty(tr) {
		sum = o.summary(tr)
	}
	nChunks := len(s.chunks)
	nInt := len(a.internalPages)
	nLeaf := len(a.leafPages)
	return &Text{
		s:          s,
		a:          a,
		chunks:     s.chunks[:nChunks:nChunks],
		lineIdx:    s.lineIdx[:nChunks:nChunks],
		internals:  a.internalPages[:nInt:nInt],
		leaves:     a.leafPages[:nLeaf:nLeaf],
		root:       tr.root,
		rootIsLeaf: tr.isLeaf,
		summary:    sum,
		version:    version,
	}
}

// Compact returns a Text with the same content and version rebuilt into a
// packed node arena; when garbage bytes in add chunks exceed the threshold, the
// live text is also copied into a fresh store sharing the document lineage.
// Old Texts remain valid.
func (t *Text) Compact() *Text {
	pieces := t.collectPieces()

	t.s.mu.Lock()
	garbage := t.s.addCapacityLocked()
	orig := t.s.origChunks
	lin := t.s.lin
	t.s.mu.Unlock()

	var liveAdd int64
	origU := toUint32(orig)
	for _, p := range pieces {
		if p.chunkIdx >= origU {
			liveAdd += int64(p.length)
		}
	}

	if garbage-liveAdd > byteCompactThreshold {
		return t.compactBytes(pieces, lin)
	}

	newA := newArena()
	o := treeOps{s: t.s, a: newA}
	t.s.mu.Lock()
	tree := o.build(pieces)
	nt := newTextLocked(t.s, newA, tree, t.version)
	t.s.mu.Unlock()
	return nt
}

// compactSink packs copied live bytes into fresh original chunks, one piece
// per destination chunk.
type compactSink struct {
	chunks   []*chunk
	pieces   []piece
	lines    []*lineIndex
	cur      *chunk
	curLines *lineIndex
	fill     int
	curLF    int32
}

// write appends valid UTF-8 bytes to fresh chunks without splitting runes at
// chunk boundaries, recording each newline offset in the destination chunk's
// line index.
func (s *compactSink) write(data []byte) {
	for len(data) > 0 {
		if s.cur == nil {
			s.cur = new(chunk)
			s.curLines = nil
		}
		rem := chunkSize - s.fill
		take := len(data)
		if take > rem {
			take = rem
			for take > 0 && take < len(data) && !utf8.RuneStart(data[take]) {
				take--
			}
			if take == 0 {
				s.finalize()
				continue
			}
		}
		seg := data[:take]
		copy(s.cur[s.fill:s.fill+take], seg)
		s.recordLines(seg)
		s.fill += take
		data = data[take:]
		if s.fill == chunkSize {
			s.finalize()
		}
	}
}

// recordLines appends the offsets of the newlines in seg to the current
// destination chunk's line index.
func (s *compactSink) recordLines(seg []byte) {
	for i, b := range seg {
		if b != '\n' {
			continue
		}
		if s.curLines == nil {
			s.curLines = &lineIndex{}
		}
		appendLineOffset(s.curLines, toUint16(toInt32(s.fill+i)))
		s.curLF++
	}
}

// finalize closes the current destination chunk and records its piece.
func (s *compactSink) finalize() {
	if s.cur == nil || s.fill == 0 {
		s.cur = nil
		s.curLines = nil
		s.fill = 0
		s.curLF = 0
		return
	}
	s.chunks = append(s.chunks, s.cur)
	s.lines = append(s.lines, s.curLines)
	s.pieces = append(s.pieces, piece{
		chunkIdx: toUint32(toInt32(len(s.chunks) - 1)),
		offset:   0,
		length:   toInt32(s.fill),
		lfCount:  s.curLF,
		lfBefore: 0,
		kind:     kindText,
	})
	s.cur = nil
	s.curLines = nil
	s.fill = 0
	s.curLF = 0
}

// compactBytes copies the live text into a fresh store with original chunks,
// keeps the lineage and builds a fresh packed arena. All pieces at this stage
// are text, so one piece per destination chunk suffices.
func (t *Text) compactBytes(pieces []piece, lin *lineage) *Text {
	var sink compactSink
	for _, p := range pieces {
		sink.write(t.pieceBytes(p))
	}
	sink.finalize()

	ns := newStore(lin)
	ns.chunks = sink.chunks
	ns.lineIdx = sink.lines
	ns.origChunks = toInt32(len(sink.chunks))
	ns.used = 0
	ns.addChunk = -1

	newA := newArena()
	o := treeOps{s: ns, a: newA}
	tree := o.build(sink.pieces)
	return newTextLocked(ns, newA, tree, t.version)
}
