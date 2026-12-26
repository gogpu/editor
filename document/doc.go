// Package document implements the immutable text model of gogpu/editor.
//
// The model follows ADR-001 v2.3 (three-layer architecture):
//
//   - Layer 1 (storage): a piece table over fixed 64 KiB append-only chunks.
//     The loaded text lives in read-only original chunks; edits append to add
//     chunks. A piece never crosses a chunk boundary and never splits a rune.
//   - Layer 2 (index): a persistent B-tree over pieces with fanout 12, stored
//     in a paged arena. Nodes contain no pointers, are never mutated once a
//     Text is published, and carry per-child summaries of bytes, line feeds,
//     UTF-16 code units and Unicode scalar values. Splits and concatenations
//     share untouched subtrees; old snapshots stay valid forever.
//   - Layer 3 (changes): ChangeDesc and ChangeSet (CodeMirror 6 semantics over
//     UTF-8 byte offsets), RangeSet, Selection, Transaction, the Model
//     snapshot holder and History (CodeMirror 6 undo/redo).
//
// Text is an immutable snapshot. Every read operation is lock-free and safe to
// call concurrently with writers: a snapshot holds its own slice headers cut
// with a full slice expression, and both owners (byte store and node arena)
// allocate only at their end. Every []byte returned to a caller is a fresh
// copy. Piece-backed reads that need no copy return immutable strings
// (Text.Chunks, Text.Lines, Change.Inserted) over ranges the store and
// ChangeSet invariants never modify again; a string is immutable by type,
// stays valid while referenced and survives dropping the snapshot.
//
// The document never contains a carriage return: \r\n, lone \r and \n are
// normalised to \n on load and on every inserted text; the original EOL style
// and a UTF-8 BOM are recorded in Format and re-applied by Save.
package document
