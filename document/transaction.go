package document

import "time"

// Isolate controls how a transaction breaks undo grouping
// (codemirror/state commands src/history.ts isolateHistory, commit 6f83cb9).
type Isolate uint8

const (
	// IsolateNone leaves history grouping untouched.
	IsolateNone Isolate = iota
	// IsolateBefore breaks the group before the transaction.
	IsolateBefore
	// IsolateAfter breaks the group after the transaction.
	IsolateAfter
	// IsolateFull breaks grouping on both sides.
	IsolateFull
)

// histOrigin marks a transaction produced by History.Undo, Redo,
// UndoSelection or RedoSelection and records the history state it was built
// from (CM6's fromHistory annotation, codemirror/commands src/history.ts:7,
// :58-65, commit 6f83cb9). It is unexported so a transaction from outside the
// package cannot spoof a history operation; History accepts it only while
// state is still its current snapshot, and it is never serialized.
type histOrigin struct {
	// state is the history snapshot the operation was built from.
	state *historyState
	// side is the branch the event is popped from.
	side branchSide
	// rest is the remaining branch after the pop, with the popped event's
	// lazy mapping applied.
	rest []histEvent
	// selection is the selection that undoing or redoing restores to the
	// opposite branch.
	selection Selection
}

// Transaction is one atomic change of a Model: a change set, the selections
// around it and metadata used by subscribers, History and remote
// collaboration (codemirror/state src/transaction.ts, commit 821d9b7).
//
// Metadata fields have zero-value defaults: Time zero is filled by Model.Apply,
// an empty UserEvent is allowed, SkipHistory and Remote false, IsolateNone,
// nil selections. BaseVersion is mandatory: it must capture the current
// snapshot's version, and zero is never a valid version (versions start at 1)
// — a zero BaseVersion is rejected with ErrStaleVersion, never treated as
// "current".
type Transaction struct {
	// Changes holds the edit; nil or an empty change set describes a
	// selection-only transaction.
	Changes *ChangeSet
	// Selection is the selection after the change, in new-document
	// coordinates; nil lets each view map its own selection.
	Selection *Selection
	// StartSelection is the issuing view's selection before the change; nil
	// for remote and programmatic edits.
	StartSelection *Selection
	// BaseVersion is the document version the transaction was built on and is
	// mandatory: it must equal the current Text's Version(). Versions start at
	// 1, so zero never matches; Model.Apply rejects a stale or zero value with
	// ErrStaleVersion.
	BaseVersion uint64
	// Time is the transaction time; Model.Apply fills time.Now() when zero.
	Time time.Time
	// UserEvent names the command that produced the transaction, such as
	// "input.type" or "delete.backward"; History matches by dot prefix.
	UserEvent string
	// SkipHistory excludes the transaction from undo history (formatting,
	// remote edits); the zero value is recorded.
	SkipHistory bool
	// Isolate controls undo group isolation around this transaction.
	Isolate Isolate
	// Remote reports that the transaction came from a collaborator.
	Remote bool
	// SiteID identifies the originating site for CRDT use; 0 means local.
	SiteID uint32
	// SeqNo is the per-site sequence number for CRDT use.
	SeqNo uint64
	// origin is set only by History.Undo, Redo, UndoSelection and RedoSelection.
	origin *histOrigin
}
