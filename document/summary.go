package document

import (
	"unicode/utf8"
)

// summary aggregates the four seek dimensions of a tree node or a piece
// (ADR-001 v2.2, Layer 2). int32 limits a document to 2 GiB.
type summary struct {
	bytes int32 // UTF-8 bytes.
	lfs   int32 // Number of '\n' bytes.
	utf16 int32 // UTF-16 code units (surrogate pairs count as 2).
	chars int32 // Unicode scalar values.
}

// dim selects one summary dimension for seeking.
type dim uint8

const (
	dimBytes dim = iota
	dimLFs
	dimUTF16
	dimChars
)

// add accumulates other into s.
func (s *summary) add(other summary) {
	s.bytes += other.bytes
	s.lfs += other.lfs
	s.utf16 += other.utf16
	s.chars += other.chars
}

// at returns the value of dimension d.
func (s summary) at(d dim) int32 {
	switch d {
	case dimBytes:
		return s.bytes
	case dimLFs:
		return s.lfs
	case dimUTF16:
		return s.utf16
	case dimChars:
		return s.chars
	default:
		panic("document: unknown summary dimension")
	}
}

// summarizeData computes the full summary of valid UTF-8 data that contains
// no '\r'. It panics on invalid UTF-8 because callers only pass validated
// text (document invariant).
func summarizeData(data []byte) summary {
	var s summary
	s.bytes = toInt32(len(data))
	for i := 0; i < len(data); {
		b := data[i]
		if b < utf8.RuneSelf {
			s.chars++
			s.utf16++
			if b == '\n' {
				s.lfs++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			panic("document: invalid UTF-8 in text")
		}
		s.chars++
		if r >= 0x10000 {
			s.utf16 += 2
		} else {
			s.utf16++
		}
		i += size
	}
	return s
}

// countLineFeeds returns the number of '\n' bytes in data.
func countLineFeeds(data []byte) int32 {
	var n int32
	for _, b := range data {
		if b == '\n' {
			n++
		}
	}
	return n
}

// countLineFeedsInChunk returns the number of '\n' bytes in a chunk range.
func (s *store) countLineFeedsInChunk(chunkIdx uint32, offset, length int32) int32 {
	c := s.chunks[chunkIdx]
	end := offset + length
	var n int32
	for i := offset; i < end; i++ {
		if c[i] == '\n' {
			n++
		}
	}
	return n
}

// pieceSummary computes the cached summary of one piece by scanning its bytes
// once. The lf count is taken from the piece (already known at creation); the
// UTF-16 and scalar counts require a scan because a piece stores only lfCount.
func (s *store) pieceSummary(p piece) summary {
	c := s.chunks[p.chunkIdx]
	data := c[p.offset : p.offset+p.length : p.offset+p.length]
	sum := summarizeData(data)
	if sum.lfs != p.lfCount {
		panic("document: piece line-feed count does not match its bytes")
	}
	return sum
}
