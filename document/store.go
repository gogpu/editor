package document

import (
	"sync"
	"sync/atomic"
)

// chunk is one fixed 64 KiB storage block behind a pointer. The pointer never
// changes, so readers and writers never race on a slice header; writers only
// fill add chunks from their end.
type chunk = [chunkSize]byte

// Per-chunk line-start index (ADR-001 v2.2, "Seek and line lookup").
//
// A chunk records the byte offsets of its '\n' bytes so that LineStart finds a
// newline inside a piece without scanning bytes. Offsets fit uint16 (0..65535
// inside a 64 KiB chunk). Entries are append-only: Load fills an original
// chunk's index once before publication, and writers append to the current add
// chunk under store.mu as bytes are written. A published Text snapshot only
// reads entries whose bytes lie in the snapshot; later appends occupy higher
// ranks and higher byte offsets, so lookup stays lock-free and branch-safe.
const (
	linePageShift = 10
	linePageSize  = 1 << linePageShift
	linePageMask  = linePageSize - 1
	// maxLinePages covers the worst case of 65536 newlines in one chunk.
	maxLinePages = chunkSize / linePageSize
)

// linePage is one page of newline offsets inside a chunk.
type linePage = [linePageSize]uint16

// lineIndex is the append-only per-chunk table of '\n' offsets (uint16 byte
// positions inside the chunk, ascending). count is atomic: a writer publishes
// an entry by writing it and then incrementing count, so a reader that loads
// count acquires every entry below it.
type lineIndex struct {
	pages [maxLinePages]atomic.Pointer[linePage]
	count atomic.Int32
}

// appendLineOffset appends one '\n' offset to li. The caller is the store's
// only writer for this chunk (store.mu held or exclusive ownership).
func appendLineOffset(li *lineIndex, pos uint16) {
	idx := li.count.Load()
	pageIdx := idx >> linePageShift
	slot := idx & linePageMask
	page := li.pages[pageIdx].Load()
	if page == nil {
		page = new(linePage)
		page[slot] = pos
		li.pages[pageIdx].Store(page)
	} else {
		page[slot] = pos
	}
	li.count.Store(idx + 1)
}

// at returns the '\n' offset with the given zero-based rank inside the chunk.
func (li *lineIndex) at(rank int32) uint16 {
	if li == nil || rank < 0 || rank >= li.count.Load() {
		panic("document: line index entry out of range")
	}
	page := li.pages[rank>>linePageShift].Load()
	if page == nil {
		panic("document: line index page missing")
	}
	return page[rank&linePageMask]
}

// lineage is the single version source shared by every store and arena of a
// document, including after byte compaction. Versions are unique and strictly
// increasing per document.
type lineage struct {
	next atomic.Uint64
}

// store owns the document bytes. Original chunks (filled by Load) are
// read-only after load; add chunks are appended by edits. The owner's mutex
// serializes reservations only; readers touch immutable ranges below their
// published view without locking.
type store struct {
	mu         sync.Mutex
	chunks     []*chunk     // Chunk table; grows by appending pointers only.
	lineIdx    []*lineIndex // Parallel to chunks; nil until the chunk has a '\n'.
	used       int32        // Bytes reserved in the current add chunk.
	addChunk   int32        // Index of the current add chunk; -1 until the first insert.
	origChunks int32        // Number of read-only original chunks (chunk indices below it).
	lin        *lineage     // Version source shared across compactions.
}

// newStore creates an empty store attached to lin. A nil lin starts a fresh
// lineage.
func newStore(lin *lineage) *store {
	if lin == nil {
		lin = &lineage{}
	}
	return &store{addChunk: -1, lin: lin}
}

// reserve allocates k bytes at the end of the add buffer, starting a new add
// chunk when k does not fit in the current one. k must be in [1, chunkSize].
func (s *store) reserve(k int32) (uint32, int32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reserveLocked(k)
}

// reserveLocked is reserve with the store mutex held by the caller.
func (s *store) reserveLocked(k int32) (uint32, int32) {
	if k <= 0 || k > chunkSize {
		panic("document: invalid reservation size")
	}
	if s.addChunk < 0 || s.used+k > chunkSize {
		s.chunks = append(s.chunks, new(chunk))
		s.lineIdx = append(s.lineIdx, nil)
		s.addChunk = toInt32(len(s.chunks) - 1)
		s.used = 0
	}
	off := s.used
	s.used += k
	return toUint32(s.addChunk), off
}

// tryExtend reserves k bytes at the end of the current add chunk only when the
// previous piece (prevChunk ending at prevEnd) lies in that chunk, ends exactly
// at store.used and the copy fits in the chunk. On success the reservation is
// contiguous with the piece, so the caller can extend it instead of creating a
// new piece.
func (s *store) tryExtend(prevChunk uint32, prevEnd, k int32) (uint32, int32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tryExtendLocked(prevChunk, prevEnd, k)
}

// tryExtendLocked is tryExtend with the store mutex held by the caller.
func (s *store) tryExtendLocked(prevChunk uint32, prevEnd, k int32) (uint32, int32, bool) {
	if k <= 0 || k > chunkSize || s.addChunk < 0 {
		return 0, 0, false
	}
	if prevChunk != toUint32(s.addChunk) || prevEnd != s.used || s.used+k > chunkSize {
		return 0, 0, false
	}
	off := s.used
	s.used += k
	return prevChunk, off, true
}

// writeAt copies data into a previously reserved chunk range.
func (s *store) writeAt(chunkIdx uint32, offset int32, data []byte) {
	c := s.chunks[chunkIdx]
	end := offset + toInt32(len(data))
	copy(c[offset:end], data)
}

// ensureLineIndexLocked returns the line index of chunkIdx, creating it on
// first use. The caller holds store.mu or owns the store exclusively.
func (s *store) ensureLineIndexLocked(chunkIdx uint32) *lineIndex {
	li := s.lineIdx[chunkIdx]
	if li == nil {
		li = &lineIndex{}
		s.lineIdx[chunkIdx] = li
	}
	return li
}

// newlineCountLocked returns the number of newlines already recorded in
// chunkIdx, which equals the newline count before the current write position.
func (s *store) newlineCountLocked(chunkIdx uint32) int32 {
	if li := s.lineIdx[chunkIdx]; li != nil {
		return li.count.Load()
	}
	return 0
}

// writeTextLocked copies text into a previously reserved chunk range and
// appends the offsets of its '\n' bytes to the chunk's line index. It returns
// the number of newlines written. The caller holds store.mu or owns the store
// exclusively.
func (s *store) writeTextLocked(chunkIdx uint32, offset int32, data []byte) int32 {
	s.writeAt(chunkIdx, offset, data)
	var n int32
	var li *lineIndex
	for i, b := range data {
		if b != '\n' {
			continue
		}
		if li == nil {
			li = s.ensureLineIndexLocked(chunkIdx)
		}
		appendLineOffset(li, toUint16(offset+toInt32(i)))
		n++
	}
	return n
}

// addCapacityLocked returns the total capacity that add chunks occupy. Unused
// tails of old add chunks count as wasted: an insert that did not fit started
// a new chunk.
func (s *store) addCapacityLocked() int64 {
	if s.addChunk < 0 {
		return 0
	}
	nAdd := int64(len(s.chunks)) - int64(s.origChunks)
	if nAdd <= 0 {
		return 0
	}
	return (nAdd-1)*int64(chunkSize) + int64(s.used)
}
