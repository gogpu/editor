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

// histOrigin marks a transaction produced by History.Undo or History.Redo.
// It is unexported so a transaction from outside the package cannot spoof a
// history operation; History sets it in Phase 1d and it is never serialized.
type histOrigin struct{}

// Transaction is one atomic change of a Model: a change set, the selections
// around it and metadata used by subscribers, History and remote
// collaboration (codemirror/state src/transaction.ts, commit 821d9b7).
// Zero values mean a normal local edit.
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
	// BaseVersion is the document version the transaction was built on;
	// Model.Apply rejects a stale transaction with ErrStaleVersion.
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
	// origin is set only by History.Undo and History.Redo.
	origin *histOrigin
}
