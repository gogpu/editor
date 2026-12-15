package document

import "math"

// chunkSize is the fixed size of a storage chunk: 64 KiB (ADR-001 v2.2, Layer 1).
const chunkSize = 64 << 10

// pieceKind identifies the content kind of a piece. Only kindText exists in
// Phase 1; other kinds are reserved for WYSIWYG content (Phase 5).
type pieceKind = uint8

const (
	// kindText is regular UTF-8 text.
	kindText pieceKind = iota
	// Kinds above kindText are reserved for image and widget placeholders.
)

// replacementChar is U+FFFC OBJECT REPLACEMENT CHARACTER: 3 UTF-8 bytes,
// 1 UTF-16 code unit, 1 Unicode scalar value. It is reserved for non-text
// pieces; Phase 1 has no non-text behavior.
const replacementChar = "￼"

// piece is a lightweight pointer into one chunk. Pieces are never modified
// after creation and never cross a chunk boundary.
type piece struct {
	chunkIdx uint32 // Index into store.chunks.
	offset   int32  // Start offset inside the chunk.
	length   int32  // Byte length; always > 0.
	lfCount  int32  // Number of '\n' bytes in this piece.
	lfBefore int32  // Number of '\n' bytes in the chunk before offset.
	kind     uint8  // Piece content kind (kindText in Phase 1).
}

// toInt32 narrows a non-negative int to int32, panicking above the 2 GiB
// document limit (summary and piece offsets use int32).
func toInt32(n int) int32 {
	if n < 0 || n > math.MaxInt32 {
		panic("document: size exceeds the 2 GiB document limit")
	}
	return int32(n)
}

// toUint32 narrows a non-negative int32 index to uint32.
func toUint32(n int32) uint32 {
	if n < 0 {
		panic("document: negative index")
	}
	return uint32(n)
}

// toUint16 narrows a non-negative int32 in [0, 65535] to uint16.
func toUint16(n int32) uint16 {
	if n < 0 || n > math.MaxUint16 {
		panic("document: offset does not fit in uint16")
	}
	return uint16(n)
}

// toUint8 narrows a non-negative int in [0, 255] to uint8.
func toUint8(n int) uint8 {
	if n < 0 || n > math.MaxUint8 {
		panic("document: value does not fit in uint8")
	}
	return uint8(n)
}

// maxInt32 returns the larger of a and b.
func maxInt32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
}

// minInt32 returns the smaller of a and b.
func minInt32(a, b int32) int32 {
	if a < b {
		return a
	}
	return b
}
