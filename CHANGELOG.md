# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- Requires Go 1.27 or newer (was Go 1.25). `go.mod` moves to `go 1.27.0` and the README requirements line follows
  the ecosystem-wide Go-version statement. PATCH-level: the public API is unchanged.

### Added

- `document/` package, Phase 1a of the document model: immutable `Text` snapshots over a piece table with fixed
  64 KiB chunks and a persistent B-tree (bulk build, split, concat with seam repair, single-leaf fast path,
  multi-change edit, biased seek), `Load`/`NewText`/`Save` with the EOL/BOM rules and boundary hold-back,
  UTF-8/UTF-16/UTF-32 positions, `Compact` with node and byte compaction, and a per-chunk line-start index.
- `document/` package, Phase 1b of the document model: `ChangeDesc` and `ChangeSet` with CodeMirror 6 semantics
  over UTF-8 byte offsets — `NewChangeSet` (unsorted or overlapping specs, copied EOL-normalised inserts),
  `MapPos`/`MapPosMode` with `MapMode`, `TouchesRange`, `InvertedDesc`/`Invert`, `ComposeDesc`/`Compose`,
  `MapDesc`/`Map`, `Gaps`, `ChangedRanges`, `Changes`, `Apply`, `Validate` with sentinel errors, and validating
  binary and JSON serialisation.
- `document/` package, Phase 1c of the document model: `RangeSet` (CodeMirror 6 semantics over UTF-8 byte
  offsets: chunks, layers, `Update` with an inclusive filter, `Map`, `Between`, `Cursor`), `Selection` and
  `SelectionRange`, `Transaction`, the `Model` holder (validating `Apply`, subscriber notifications, compaction),
  and binary + JSON serialisation of selections and transactions.
- `document/` package, Phase 1d of the document model: `History` with CodeMirror 6 semantics — `Attach` to a
  `Model`, pure `Undo`/`Redo` and `UndoSelection`/`RedoSelection` that move the history only when applied,
  `UndoDepth`/`RedoDepth`, and `HistoryConfig` (`MinDepth`, `NewGroupDelay`, `JoinToEvent`); time-window and
  adjacency grouping, `Isolate` boundaries, lazy mapping of `SkipHistory`/remote changes, selection events and
  post-edit selection restore.
- `document/`: `Text.Chunks` and `Text.Lines` yield immutable string views and `Change.Inserted` is an immutable
  string (ADR-001 v2.3): piece-backed ranges are zero-copy, a line spanning pieces is copied, and `Text.Slice`,
  `Bytes`, `Line` and `AppendLine` still return fresh copies.
- `document/`: a panicking `Model` subscriber no longer hides a transaction from later subscribers (History
  included): the current notification is delivered to every subscriber exactly once before the first panic is
  re-raised, the panicking callback is not retried, and notifications queued by nested `Apply` calls stay queued
  for the next `Apply`.
- Initial project structure.
