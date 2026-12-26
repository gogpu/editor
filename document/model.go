package document

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Model is the mutable holder of the current Text snapshot and its
// subscribers (ADR-001 v2.3 "Model"). It is single-writer: Apply is called
// from one logical writer goroutine, mu serializes applies and protects the
// subscriber list and notification queue, and readers load the current
// snapshot atomically without locking.
type Model struct {
	current   atomic.Pointer[Text]
	mu        sync.Mutex
	subs      []modelSubscriber
	nextSubID uint64
	queue     []modelNotice
	notifying bool
}

// modelSubscriber is one registered notification callback.
type modelSubscriber struct {
	id uint64
	fn func(prev, next *Text, tx Transaction)
}

// modelNotice is one queued notification for an applied transaction.
type modelNotice struct {
	prev *Text
	next *Text
	tx   Transaction
}

// NewModel creates a model holding t. It panics when t is nil.
func NewModel(t *Text) *Model {
	if t == nil {
		panic("document: nil initial text")
	}
	m := &Model{}
	m.current.Store(t)
	return m
}

// Text returns the current immutable document snapshot. Readers never lock.
func (m *Model) Text() *Text {
	return m.current.Load()
}

// Apply validates and applies tx to the current snapshot, publishes the new
// snapshot when tx carries changes, and then notifies subscribers in
// registration order outside the lock (ADR-001 v2.3 "Model").
//
// A nil transaction returns an error rather than panicking because input may
// arrive over the wire. Validation failures wrap ErrStaleVersion,
// ErrLengthMismatch, ErrInvalidPosition or ErrInvalidText. The caller's tx is
// never modified: Apply works on a copy and fills its Time with time.Now()
// when zero. A selection-only transaction publishes nothing new, keeps the
// version and notifies with prev == next.
//
// A subscriber may call Apply re-entrantly: the nested call publishes and
// returns before its notification runs, and the queued notification is
// delivered after the current round. A panic in a subscriber is recovered for
// the other subscribers of that notification: every subscriber registered for
// it still receives it exactly once (History included), then the first panic
// is re-raised to the caller of Apply. The panicking callback is not retried;
// notifications queued by nested Apply calls stay queued and are delivered by
// the next Apply call.
func (m *Model) Apply(tx *Transaction) (*Text, error) {
	if tx == nil {
		return nil, fmt.Errorf("document: nil transaction")
	}
	next, err := m.applyLocked(tx)
	if err != nil {
		return nil, err
	}
	m.deliver()
	return next, nil
}

// applyLocked validates tx under mu, applies it, queues its notification and
// releases the lock.
func (m *Model) applyLocked(tx *Transaction) (*Text, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.current.Load()
	next, err := validateTransaction(tx, cur)
	if err != nil {
		return nil, err
	}
	applied := *tx
	if applied.Time.IsZero() {
		applied.Time = time.Now()
	}
	if hasChanges(tx.Changes) {
		m.current.Store(next)
	}
	m.queue = append(m.queue, modelNotice{prev: cur, next: next, tx: applied})
	return next, nil
}

// hasChanges reports whether changes contains an actual edit.
func hasChanges(changes *ChangeSet) bool {
	return changes != nil && !changes.Empty()
}

// validateTransaction checks tx against cur and returns the result snapshot.
func validateTransaction(tx *Transaction, cur *Text) (*Text, error) {
	if tx.BaseVersion != cur.Version() {
		return nil, fmt.Errorf("document: base version %d does not match document version %d: %w",
			tx.BaseVersion, cur.Version(), ErrStaleVersion)
	}
	if tx.Changes != nil {
		if err := tx.Changes.Validate(cur); err != nil {
			return nil, err
		}
	}
	next := cur
	if hasChanges(tx.Changes) {
		next = tx.Changes.Apply(cur)
	}
	if tx.Selection != nil {
		if err := validateSelection(tx.Selection, next, "selection"); err != nil {
			return nil, err
		}
	}
	if tx.StartSelection != nil {
		if err := validateSelection(tx.StartSelection, cur, "start selection"); err != nil {
			return nil, err
		}
	}
	return next, nil
}

// validateSelection checks that every range of sel lies in [0, len(t)] and on
// UTF-8 rune boundaries of t.
func validateSelection(sel *Selection, t *Text, what string) error {
	for i, r := range sel.Ranges() {
		if !isRuneBoundary(t, r.Anchor) {
			return fmt.Errorf("document: %s range %d anchor %d is out of range or inside a rune: %w",
				what, i, r.Anchor, ErrInvalidPosition)
		}
		if !isRuneBoundary(t, r.Head) {
			return fmt.Errorf("document: %s range %d head %d is out of range or inside a rune: %w",
				what, i, r.Head, ErrInvalidPosition)
		}
	}
	return nil
}

// Subscribe registers fn to be called for every applied transaction in
// registration order. It panics on a nil fn. The returned function
// unsubscribes and is safe to call more than once and from inside a
// subscriber.
//
// Each notification is delivered to the subscribers registered when that
// notification's delivery starts; subscribing or unsubscribing during a
// notification takes effect from the next notification. Subscribers receive
// the applied transaction by value, so mutating a copy cannot affect other
// subscribers or the model. A panic in one subscriber does not prevent the
// others from receiving the same notification (see Apply).
func (m *Model) Subscribe(fn func(prev, next *Text, tx Transaction)) (unsubscribe func()) {
	if fn == nil {
		panic("document: nil subscriber")
	}
	m.mu.Lock()
	m.nextSubID++
	id := m.nextSubID
	m.subs = append(m.subs, modelSubscriber{id: id, fn: fn})
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		for i := range m.subs {
			if m.subs[i].id == id {
				m.subs = append(m.subs[:i], m.subs[i+1:]...)
				break
			}
		}
		m.mu.Unlock()
	}
}

// deliver drains the notification queue FIFO. It never holds mu while calling
// a subscriber; re-entrant Apply calls see notifying set and leave their
// notifications queued for the active loop.
func (m *Model) deliver() {
	if !m.beginDelivery() {
		return
	}
	defer m.endDelivery()
	for {
		notice, subs, ok := m.nextNotice()
		if !ok {
			return
		}
		deliverNotice(subs, notice)
	}
}

// deliverNotice invokes every subscriber registered for one notice in
// registration order. A panic in a subscriber is recovered so the remaining
// subscribers still receive the notice exactly once (History included); the
// first panic is then re-raised to the caller of Apply. The panicking callback
// is not retried, and notices queued by nested Apply calls stay queued for the
// next Apply.
func deliverNotice(subs []modelSubscriber, notice modelNotice) {
	var (
		first    any
		panicked bool
	)
	for _, sub := range subs {
		if p, failed := callSubscriber(sub, notice); failed && !panicked {
			first, panicked = p, true
		}
	}
	if panicked {
		panic(first)
	}
}

// callSubscriber invokes one subscriber once, reporting a recovered panic.
// The completed flag distinguishes a normal return from an in-flight panic
// (recover must be called by the deferred function itself).
func callSubscriber(sub modelSubscriber, notice modelNotice) (p any, panicked bool) {
	completed := false
	defer func() {
		if !completed {
			p, panicked = recover(), true
		}
	}()
	sub.fn(notice.prev, notice.next, notice.tx)
	completed = true
	return nil, false
}

// beginDelivery claims the delivery loop, reporting false when another call
// is already delivering or the queue is empty.
func (m *Model) beginDelivery() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.notifying || len(m.queue) == 0 {
		return false
	}
	m.notifying = true
	return true
}

// endDelivery releases the delivery flag, including when a subscriber panics;
// queued notifications are kept for the next Apply call.
func (m *Model) endDelivery() {
	m.mu.Lock()
	m.notifying = false
	m.mu.Unlock()
}

// nextNotice pops the oldest notification and snapshots the subscribers
// registered at the start of its delivery.
func (m *Model) nextNotice() (modelNotice, []modelSubscriber, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.queue) == 0 {
		return modelNotice{}, nil, false
	}
	notice := m.queue[0]
	m.queue = m.queue[1:]
	subs := make([]modelSubscriber, len(m.subs))
	copy(subs, m.subs)
	return notice, subs, true
}

// Compact swaps the current snapshot for its compacted twin with the same
// content and version. It notifies no subscriber and is safe with concurrent
// readers holding the previous snapshot.
func (m *Model) Compact() {
	m.mu.Lock()
	m.current.Store(m.current.Load().Compact())
	m.mu.Unlock()
}
