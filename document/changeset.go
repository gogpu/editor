package document

import (
	"bytes"
	"errors"
	"fmt"
	"iter"
	"math"
	"unicode/utf8"
)

// Sentinel errors returned by ChangeSet.Validate and the unmarshal functions.
var (
	// ErrStaleVersion reports that a transaction targets an outdated document version.
	ErrStaleVersion = errors.New("document: stale base version")
	// ErrLengthMismatch reports that a change length does not match the document.
	ErrLengthMismatch = errors.New("document: change length does not match the document")
	// ErrInvalidPosition reports a position out of range or inside a rune.
	ErrInvalidPosition = errors.New("document: position out of range or inside a rune")
	// ErrInvalidText reports inserted text that is not valid UTF-8 or contains '\r'.
	ErrInvalidText = errors.New("document: inserted text is not valid UTF-8 or contains '\\r'")
)

// Panic and error messages shared across the file.
const (
	msgChangeLimit = "document: change set exceeds the 2 GiB document limit"
	msgMismatched  = "document: mismatched change set lengths"
)

// Touch classifies how a change interacts with a range.
type Touch uint8

const (
	// TouchNone means no change touches the range.
	TouchNone Touch = iota
	// TouchPartial means a change overlaps the range without covering it entirely.
	TouchPartial
	// TouchCover means a single change entirely covers the range.
	TouchCover
)

// MapMode selects how MapPosMode reports deletions that affect a mapped position.
// The zero value is MapTrackDel, the CM6 RangeValue default (codemirror/state
// src/rangeset.ts, commit 821d9b7); ChangeDesc.MapPos is always MapSimple and
// MapPosMode takes the mode explicitly.
type MapMode uint8

const (
	// MapTrackDel drops the position when a deletion spans it.
	MapTrackDel MapMode = iota
	// MapSimple always maps to a valid new position, even when its context was deleted.
	MapSimple
	// MapTrackBefore drops the position when the character before it is deleted.
	MapTrackBefore
	// MapTrackAfter drops the position when the character after it is deleted.
	MapTrackAfter
)

// ChangeSpec is one replacement in original-document coordinates. Set To to
// From for a pure insertion. From and To must be UTF-8 rune boundaries within
// the document. Insert is copied and EOL-normalised: "\r\n" and lone "\r"
// become "\n". NewChangeSet panics on invalid ranges, mid-rune positions or
// invalid UTF-8.
type ChangeSpec struct {
	From   int
	To     int
	Insert []byte
}

// Change describes one changed range in original and new coordinates.
// Inserted is the immutable inserted text of the change: a zero-copy string
// view over the ChangeSet's inserted bytes for a single changed pair, or a
// fresh string for a merged run of adjacent pairs; it is valid while
// referenced, including after the ChangeSet is dropped, and is empty when the
// change inserts nothing.
type Change struct {
	FromA    int
	ToA      int
	FromB    int
	ToB      int
	Inserted string
}

// ChangedRange is the extent of a change in original coordinates (FromA-ToA)
// and the extent of its replacement in new coordinates (FromB-ToB).
type ChangedRange struct {
	FromA int
	ToA   int
	FromB int
	ToB   int
}

// Gap is an unchanged part of the document: Len bytes at PosA in the old
// document and at PosB in the new document.
type Gap struct {
	PosA int
	PosB int
	Len  int
}

// ChangeDesc describes the shape of a change without its inserted text.
// Sections are encoded as pairs (len, ins): ins == -1 marks len unchanged
// bytes, any other value marks len old bytes replaced by ins new bytes.
// A ChangeDesc is immutable after construction; all methods are safe for
// concurrent use.
type ChangeDesc struct {
	sections []int32
}

// ChangeSet is a ChangeDesc together with the inserted text. It is immutable
// after construction: inserted text is copied at construction and never
// modified afterwards, so Changes can yield immutable string views over it. A
// ChangeSet applies only to a document whose length equals Len().
type ChangeSet struct {
	desc     ChangeDesc
	inserted [][]byte
}

// narrowLen converts a non-negative length to int32, panicking above the 2 GiB
// document limit.
func narrowLen(v int64) int32 {
	if v < 0 || v > math.MaxInt32 {
		panic(msgChangeLimit)
	}
	return int32(v)
}

// narrowIns converts a section replacement length (>= -1) to int32.
func narrowIns(v int64) int32 {
	if v < -1 || v > math.MaxInt32 {
		panic(msgChangeLimit)
	}
	return int32(v)
}

// sumCount converts a accumulated section total to int, enforcing the 2 GiB
// document limit.
func sumCount(v int64) int {
	if v < 0 || v > math.MaxInt32 {
		panic(msgChangeLimit)
	}
	return int(v)
}

// checkSectionTotals verifies that the old and new document lengths described
// by sections both fit in the 2 GiB document limit.
func checkSectionTotals(sections []int32) {
	var oldLen, newLen int64
	for i := 0; i < len(sections); i += 2 {
		ln := int64(sections[i])
		ins := int64(sections[i+1])
		oldLen += ln
		if ins < 0 {
			newLen += ln
		} else {
			newLen += ins
		}
		if oldLen > math.MaxInt32 || newLen > math.MaxInt32 {
			panic(msgChangeLimit)
		}
	}
}

// newDesc wraps validated sections in a ChangeDesc.
func newDesc(sections []int32) *ChangeDesc {
	checkSectionTotals(sections)
	return &ChangeDesc{sections: sections}
}

// addSection appends or merges one section, following CM6 addSection
// (codemirror/state src/change.ts:384-391, commit 821d9b7).
func addSection(sections []int32, length, ins int, forceJoin bool) []int32 {
	if length < 0 || ins < -1 {
		panic("document: invalid change section")
	}
	if length == 0 && ins <= 0 {
		return sections
	}
	last := len(sections) - 2
	switch {
	case last >= 0 && ins <= 0 && ins == int(sections[last+1]):
		sections[last] = mergeSection(sections[last], int64(length))
	case last >= 0 && length == 0 && sections[last] == 0:
		sections[last+1] = mergeSection(sections[last+1], int64(ins))
	case forceJoin && last >= 0:
		sections[last] = mergeSection(sections[last], int64(length))
		sections[last+1] = mergeSection(sections[last+1], int64(ins))
	default:
		sections = append(sections, narrowLen(int64(length)), narrowIns(int64(ins)))
	}
	return sections
}

// mergeSection adds add to a section entry, keeping it within int32 bounds.
func mergeSection(base int32, add int64) int32 {
	v := int64(base) + add
	if v < -1 || v > math.MaxInt32 {
		panic(msgChangeLimit)
	}
	return int32(v)
}

// addInsert records inserted text for the pair that ends sections. It follows
// CM6 addInsert (codemirror/state src/change.ts:393-402, commit 821d9b7) and
// never mutates a shared backing array: appending to an existing entry uses a
// full slice expression so append allocates a fresh buffer.
func addInsert(values [][]byte, sections []int32, value []byte) [][]byte {
	if len(value) == 0 {
		return values
	}
	index := (len(sections) - 2) >> 1
	if index < len(values) {
		last := len(values) - 1
		values[last] = append(values[last][:len(values[last]):len(values[last])], value...)
		return values
	}
	for len(values) < index {
		values = append(values, nil)
	}
	return append(values, value)
}

// insertedAt returns the read-only inserted text of pair, or nil when absent.
func insertedAt(inserted [][]byte, pair int) []byte {
	if pair < 0 || pair >= len(inserted) {
		return nil
	}
	b := inserted[pair]
	return b[:len(b):len(b)]
}

// normalizeInsertText validates and copies inserted text, converting "\r\n"
// and lone "\r" to "\n" (Layer 1 EOL rule).
func normalizeInsertText(insert []byte) []byte {
	if len(insert) == 0 {
		return nil
	}
	if !utf8.Valid(insert) {
		panic("document: inserted text must be valid UTF-8")
	}
	if bytes.IndexByte(insert, '\r') < 0 {
		return bytes.Clone(insert)
	}
	out := make([]byte, 0, len(insert))
	for i := 0; i < len(insert); i++ {
		b := insert[i]
		if b != '\r' {
			out = append(out, b)
			continue
		}
		out = append(out, '\n')
		if i+1 < len(insert) && insert[i+1] == '\n' {
			i++
		}
	}
	return out
}

// changeBuilder accumulates ChangeSpecs for NewChangeSet (CM6 ChangeSet.of,
// codemirror/state src/change.ts:312-349, commit 821d9b7).
type changeBuilder struct {
	doc      *Text
	length   int
	sections []int32
	inserted [][]byte
	pos      int
	total    *ChangeSet
}

// flush finishes the pending run of specs, padding it to the document length.
func (b *changeBuilder) flush(force bool) {
	if !force && len(b.sections) == 0 {
		return
	}
	if b.pos < b.length {
		b.sections = addSection(b.sections, b.length-b.pos, -1, false)
	}
	checkSectionTotals(b.sections)
	set := &ChangeSet{desc: ChangeDesc{sections: b.sections}, inserted: b.inserted}
	if b.total != nil {
		mapped := set.Map(&b.total.desc, false)
		b.total = b.total.Compose(mapped)
	} else {
		b.total = set
	}
	b.sections = nil
	b.inserted = nil
	b.pos = 0
}

// process adds one spec in spec order.
func (b *changeBuilder) process(spec ChangeSpec) {
	if spec.From < 0 || spec.To < spec.From || spec.To > b.length {
		panic(fmt.Sprintf("document: invalid change range %d to %d (in doc of length %d)",
			spec.From, spec.To, b.length))
	}
	b.doc.checkRuneBoundary(spec.From)
	b.doc.checkRuneBoundary(spec.To)
	ins := normalizeInsertText(spec.Insert)
	insLen := len(ins)
	if insLen > math.MaxInt32 {
		panic(msgChangeLimit)
	}
	if spec.From == spec.To && insLen == 0 {
		return
	}
	if spec.From < b.pos {
		b.flush(false)
	}
	if spec.From > b.pos {
		b.sections = addSection(b.sections, spec.From-b.pos, -1, false)
	}
	b.sections = addSection(b.sections, spec.To-spec.From, insLen, false)
	b.inserted = addInsert(b.inserted, b.sections, ins)
	b.pos = spec.To
}

// NewChangeSet builds a ChangeSet from specs in original-document coordinates.
// Specs may be unsorted or overlapping; same-position inserts concatenate in
// spec order. It panics on an invalid range, a mid-rune position, insert text
// that is not valid UTF-8, or a result exceeding the 2 GiB document limit.
// With no specs it returns an empty ChangeSet of doc.Len() bytes.
func NewChangeSet(doc *Text, specs ...ChangeSpec) *ChangeSet {
	if doc == nil {
		panic("document: nil document")
	}
	b := changeBuilder{doc: doc, length: doc.Len()}
	for _, spec := range specs {
		b.process(spec)
	}
	b.flush(b.total == nil)
	return b.total
}

// Len returns the length of the document before the change in UTF-8 bytes.
func (cd *ChangeDesc) Len() int {
	var total int64
	for i := 0; i < len(cd.sections); i += 2 {
		total += int64(cd.sections[i])
	}
	return sumCount(total)
}

// NewLen returns the length of the document after the change in UTF-8 bytes.
func (cd *ChangeDesc) NewLen() int {
	var total int64
	for i := 0; i < len(cd.sections); i += 2 {
		ln := int64(cd.sections[i])
		if ins := cd.sections[i+1]; ins < 0 {
			total += ln
		} else {
			total += int64(ins)
		}
	}
	return sumCount(total)
}

// Empty reports whether the change set has no actual changes.
func (cd *ChangeDesc) Empty() bool {
	return len(cd.sections) == 0 || (len(cd.sections) == 2 && cd.sections[1] < 0)
}

// MapPos maps pos through the change to a position in the new document. A
// negative assoc sticks the position to the character before it; assoc >= 0
// sticks it to the character after. It panics when pos is outside [0, Len()].
func (cd *ChangeDesc) MapPos(pos, assoc int) int {
	mapped, ok := cd.MapPosMode(pos, assoc, MapSimple)
	if !ok {
		panic("document: position mapping failed")
	}
	return mapped
}

// MapPosMode maps pos through the change with deletion tracking (CM6 mapPos,
// codemirror/state src/change.ts:122-142, commit 821d9b7). It returns ok ==
// false when, by mode, the position's context was deleted. It panics when pos
// is outside [0, Len()].
func (cd *ChangeDesc) MapPosMode(pos, assoc int, mode MapMode) (int, bool) {
	if pos < 0 {
		panic("document: position out of range")
	}
	secs := cd.sections
	posA, posB := 0, 0
	for i := 0; i < len(secs); {
		ln := int(secs[i])
		ins := int(secs[i+1])
		i += 2
		endA := posA + ln
		if ins < 0 {
			if endA > pos {
				return posB + (pos - posA), true
			}
			posB += ln
		} else {
			mapped, ok, resolved := mapPosInChange(mode, pos, assoc, posA, endA, posB, ln, ins)
			if resolved {
				return mapped, ok
			}
			posB += ins
		}
		posA = endA
	}
	if pos > posA {
		panic("document: position out of range")
	}
	return posB, true
}

// mapPosInChange resolves pos against one changed section [posA, endA).
func mapPosInChange(mode MapMode, pos, assoc, posA, endA, posB, ln, ins int) (int, bool, bool) {
	if deletedByMode(mode, pos, posA, endA) {
		return 0, false, true
	}
	if endA > pos || (endA == pos && assoc < 0 && ln == 0) {
		if pos == posA || assoc < 0 {
			return posB, true, true
		}
		return posB + ins, true, true
	}
	return 0, false, false
}

// deletedByMode reports whether mode rejects pos given the change section
// [posA, endA).
func deletedByMode(mode MapMode, pos, posA, endA int) bool {
	if mode == MapSimple || endA < pos {
		return false
	}
	switch mode {
	case MapTrackDel:
		return posA < pos && endA > pos
	case MapTrackBefore:
		return posA < pos
	case MapTrackAfter:
		return endA > pos
	case MapSimple:
		return false
	default:
		return false
	}
}

// TouchesRange reports whether the changes touch the closed range [from, to]:
// a change that starts at to or ends at from counts. It returns TouchCover
// when one change entirely covers the range (CM6 touchesRange, codemirror/state
// src/change.ts:147-154, commit 821d9b7). It panics when the range is out of
// bounds or from > to.
func (cd *ChangeDesc) TouchesRange(from, to int) Touch {
	if from < 0 || to < from || to > cd.Len() {
		panic("document: range out of bounds")
	}
	secs := cd.sections
	for i, pos := 0, 0; i < len(secs) && pos <= to; {
		ln := int(secs[i])
		ins := int(secs[i+1])
		i += 2
		end := pos + ln
		if ins >= 0 && end >= from {
			if pos < from && end > to {
				return TouchCover
			}
			return TouchPartial
		}
		pos = end
	}
	return TouchNone
}

// InvertedDesc returns the shape of the inverse change (CM6 invertedDesc,
// codemirror/state src/change.ts:84-92, commit 821d9b7).
func (cd *ChangeDesc) InvertedDesc() *ChangeDesc {
	secs := cd.sections
	out := make([]int32, 0, len(secs))
	for i := 0; i < len(secs); i += 2 {
		ln, ins := secs[i], secs[i+1]
		if ins < 0 {
			out = append(out, ln, ins)
		} else {
			out = append(out, ins, ln)
		}
	}
	return newDesc(out)
}

// ComposeDesc returns the shape of applying other after cd. It panics unless
// cd.NewLen() == other.Len().
func (cd *ChangeDesc) ComposeDesc(other *ChangeDesc) *ChangeDesc {
	if cd.NewLen() != other.Len() {
		panic(msgMismatched)
	}
	if cd.Empty() {
		return other
	}
	if other.Empty() {
		return cd
	}
	desc, _ := composeSets(cd, nil, other, nil, false)
	return desc
}

// MapDesc maps cd, which starts in the same document as other, over other so
// it can be applied after it. It panics unless cd.Len() == other.Len().
func (cd *ChangeDesc) MapDesc(other *ChangeDesc, before bool) *ChangeDesc {
	if cd.Len() != other.Len() {
		panic(msgMismatched)
	}
	if other.Empty() {
		return cd
	}
	desc, _ := mapSet(cd, nil, other, before, false)
	return desc
}

// Gaps iterates over the unchanged parts left by the change (CM6 iterGaps,
// codemirror/state src/change.ts:56-67, commit 821d9b7).
func (cd *ChangeDesc) Gaps() iter.Seq[Gap] {
	return func(yield func(Gap) bool) {
		secs := cd.sections
		posA, posB := 0, 0
		for i := 0; i < len(secs); {
			ln := int(secs[i])
			ins := int(secs[i+1])
			i += 2
			if ins < 0 {
				if !yield(Gap{PosA: posA, PosB: posB, Len: ln}) {
					return
				}
				posB += ln
			} else {
				posB += ins
			}
			posA += ln
		}
	}
}

// ChangedRanges iterates over the ranges changed by this description
// (codemirror/state src/change.ts:79-81, commit 821d9b7). When individual is
// true, adjacent changed pairs are reported separately.
func (cd *ChangeDesc) ChangedRanges(individual bool) iter.Seq[ChangedRange] {
	return func(yield func(ChangedRange) bool) {
		eachChange(cd, nil, individual, func(r ChangedRange, _ []byte) bool {
			return yield(r)
		})
	}
}

// eachChange walks changed runs of cd. text comes from inserted when non-nil.
func eachChange(cd *ChangeDesc, inserted [][]byte, individual bool, fn func(ChangedRange, []byte) bool) {
	secs := cd.sections
	posA, posB := 0, 0
	for i := 0; i < len(secs); {
		ln := int(secs[i])
		ins := int(secs[i+1])
		i += 2
		if ins < 0 {
			posA += ln
			posB += ln
			continue
		}
		endA, endB := posA, posB
		var text []byte
		for {
			endA += ln
			endB += ins
			if ins > 0 {
				text = appendInsertedRun(text, insertedAt(inserted, (i-2)>>1))
			}
			if individual || i == len(secs) || secs[i+1] < 0 {
				break
			}
			ln = int(secs[i])
			ins = int(secs[i+1])
			i += 2
		}
		if !fn(ChangedRange{FromA: posA, ToA: endA, FromB: posB, ToB: endB}, text) {
			return
		}
		posA, posB = endA, endB
	}
}

// appendInsertedRun concatenates read-only pieces for a multi-pair change run.
func appendInsertedRun(text, piece []byte) []byte {
	if len(piece) == 0 {
		return text
	}
	if text == nil {
		return piece
	}
	return append(text, piece...)
}

// sectionIter iterates over sections, following CM6 SectionIter
// (codemirror/state src/change.ts:530-576, commit 821d9b7).
type sectionIter struct {
	sections []int32
	inserted [][]byte
	i        int
	ln       int
	off      int
	ins      int
}

// newSectionIter starts an iterator at the first section.
func newSectionIter(cd *ChangeDesc, inserted [][]byte) sectionIter {
	it := sectionIter{sections: cd.sections, inserted: inserted}
	it.next()
	return it
}

// next advances to the next section; past the end it sets ins to -2 (done).
func (it *sectionIter) next() {
	if it.i < len(it.sections) {
		it.ln = int(it.sections[it.i])
		it.ins = int(it.sections[it.i+1])
		it.i += 2
	} else {
		it.ln = 0
		it.ins = -2
	}
	it.off = 0
}

// done reports whether the iterator is past the last section.
func (it *sectionIter) done() bool { return it.ins == -2 }

// len2 returns the section length in the new document.
func (it *sectionIter) len2() int {
	if it.ins < 0 {
		return it.ln
	}
	return it.ins
}

// text returns the full inserted text of the current section.
func (it *sectionIter) text() []byte {
	index := (it.i - 2) >> 1
	if index < 0 || index >= len(it.inserted) {
		return nil
	}
	return it.inserted[index]
}

// textBit returns n bytes of the current inserted text starting at off, cut
// read-only.
func (it *sectionIter) textBit(n int) []byte {
	index := (it.i - 2) >> 1
	if index < 0 || index >= len(it.inserted) {
		return nil
	}
	b := it.inserted[index]
	start := it.off
	if start > len(b) {
		start = len(b)
	}
	end := start + n
	if n < 0 || end > len(b) {
		end = len(b)
	}
	return b[start:end:end]
}

// forward advances n bytes within the current section.
func (it *sectionIter) forward(n int) {
	if n == it.ln {
		it.next()
		return
	}
	it.ln -= n
	it.off += n
}

// forward2 advances n bytes in the new-document space of the current section.
func (it *sectionIter) forward2(n int) {
	switch {
	case it.ins == -1:
		it.forward(n)
	case n == it.ins:
		it.next()
	default:
		it.ins -= n
		it.off += n
	}
}

// composeState is the working state of composeSets.
type composeState struct {
	a, b      sectionIter
	hasInsert bool
	open      bool
	sections  []int32
	insert    [][]byte
}

// composeSets combines two change descriptions (CM6 composeSets,
// codemirror/state src/change.ts:494-528, commit 821d9b7).
func composeSets(aDesc *ChangeDesc, aIns [][]byte, bDesc *ChangeDesc, bIns [][]byte, mkSet bool) (*ChangeDesc, [][]byte) {
	st := composeState{
		a:         newSectionIter(aDesc, aIns),
		b:         newSectionIter(bDesc, bIns),
		hasInsert: mkSet,
	}
	if mkSet {
		st.insert = make([][]byte, 0)
	}
	for {
		if st.a.done() && st.b.done() {
			return newDesc(st.sections), st.insert
		}
		st.advance()
	}
}

// advance consumes one section step in composeSets.
func (st *composeState) advance() {
	a, b := &st.a, &st.b
	switch {
	case a.ins == 0:
		st.sections = addSection(st.sections, a.ln, 0, st.open)
		a.next()
	case b.ln == 0 && !b.done():
		st.sections = addSection(st.sections, 0, b.ins, st.open)
		if st.hasInsert {
			st.insert = addInsert(st.insert, st.sections, b.text())
		}
		b.next()
	case a.done() || b.done():
		panic(msgMismatched)
	default:
		st.combine()
	}
}

// combine processes overlapping sections of both sets in composeSets.
func (st *composeState) combine() {
	a, b := &st.a, &st.b
	ln := min(a.len2(), b.ln)
	sectionLen := len(st.sections)
	st.addCombined(a, b, ln)
	moreA := a.ins > ln
	moreB := b.ins >= 0 && b.ln > ln
	st.open = (moreA || moreB) && (st.open || len(st.sections) > sectionLen)
	a.forward2(ln)
	b.forward(ln)
}

// addCombined emits the section for one overlapping step of composeSets.
func (st *composeState) addCombined(a, b *sectionIter, ln int) {
	switch {
	case a.ins == -1:
		insB := -1
		if b.ins != -1 {
			insB = b.ins
			if b.off != 0 {
				insB = 0
			}
		}
		st.sections = addSection(st.sections, ln, insB, st.open)
		// CM6 tests `insert && insB`; -1 is truthy there and yields no text.
		if st.hasInsert && insB != 0 {
			st.insert = addInsert(st.insert, st.sections, b.text())
		}
	case b.ins == -1:
		oldLen := a.ln
		if a.off != 0 {
			oldLen = 0
		}
		st.sections = addSection(st.sections, oldLen, ln, st.open)
		if st.hasInsert {
			st.insert = addInsert(st.insert, st.sections, a.textBit(ln))
		}
	default:
		oldLen, newLen := a.ln, b.ins
		if a.off != 0 {
			oldLen = 0
		}
		if b.off != 0 {
			newLen = 0
		}
		st.sections = addSection(st.sections, oldLen, newLen, st.open)
		if st.hasInsert && b.off == 0 {
			st.insert = addInsert(st.insert, st.sections, b.text())
		}
	}
}

// mapState is the working state of mapSet.
type mapState struct {
	a, b      sectionIter
	before    bool
	hasInsert bool
	inserted  int
	sections  []int32
	insert    [][]byte
}

// mapSet maps setA over setB (CM6 mapSet, codemirror/state
// src/change.ts:428-490, commit 821d9b7).
func mapSet(setA *ChangeDesc, insA [][]byte, setB *ChangeDesc, before, mkSet bool) (*ChangeDesc, [][]byte) {
	st := mapState{
		a:         newSectionIter(setA, insA),
		b:         newSectionIter(setB, nil),
		before:    before,
		hasInsert: mkSet,
		inserted:  -1,
	}
	if mkSet {
		st.insert = make([][]byte, 0)
	}
	for {
		if st.a.done() && st.b.done() {
			return newDesc(st.sections), st.insert
		}
		st.advance()
	}
}

// advance consumes one step of mapSet.
func (st *mapState) advance() {
	a, b := &st.a, &st.b
	if (a.done() && b.ln > 0) || (b.done() && a.ln > 0) {
		panic(msgMismatched)
	}
	switch {
	case a.ins == -1 && b.ins == -1:
		ln := min(a.ln, b.ln)
		st.sections = addSection(st.sections, ln, -1, false)
		a.forward(ln)
		b.forward(ln)
	case b.ins >= 0 && st.bFirst():
		st.applyB()
	case a.ins >= 0:
		st.applyA()
	default:
		panic(msgMismatched)
	}
}

// bFirst reports whether B's change at the current section comes before A's
// next change (CM6 tie-break, codemirror/state src/change.ts:446).
func (st *mapState) bFirst() bool {
	a, b := &st.a, &st.b
	if a.ins < 0 || st.inserted == a.i {
		return true
	}
	if a.off != 0 {
		return false
	}
	return b.ln < a.ln || (b.ln == a.ln && !st.before)
}

// applyB applies one section of B in mapSet.
func (st *mapState) applyB() {
	a, b := &st.a, &st.b
	ln := b.ln
	st.sections = addSection(st.sections, b.ins, -1, false)
	for ln > 0 {
		piece := min(a.ln, ln)
		if a.ins >= 0 && st.inserted < a.i && a.ln <= piece {
			st.sections = addSection(st.sections, 0, a.ins, false)
			if st.hasInsert {
				st.insert = addInsert(st.insert, st.sections, a.text())
			}
			st.inserted = a.i
		}
		a.forward(piece)
		ln -= piece
	}
	b.next()
}

// applyA applies one section of A in mapSet.
func (st *mapState) applyA() {
	a, b := &st.a, &st.b
	consumed, left := 0, a.ln
loop:
	for left > 0 {
		switch {
		case b.ins == -1:
			piece := min(left, b.ln)
			consumed += piece
			left -= piece
			b.forward(piece)
		case b.ins == 0 && b.ln < left:
			left -= b.ln
			b.next()
		default:
			break loop
		}
	}
	ins := 0
	if st.inserted < a.i {
		ins = a.ins
	}
	st.sections = addSection(st.sections, consumed, ins, false)
	if st.hasInsert && st.inserted < a.i {
		st.insert = addInsert(st.insert, st.sections, a.text())
	}
	st.inserted = a.i
	a.forward(a.ln - left)
}

// Desc returns the change description of cs. The returned value shares the
// read-only sections and must be treated as immutable.
func (cs *ChangeSet) Desc() *ChangeDesc {
	return &ChangeDesc{sections: cs.desc.sections}
}

// Len returns the length of the document before the change in UTF-8 bytes.
func (cs *ChangeSet) Len() int { return cs.desc.Len() }

// NewLen returns the length of the document after the change in UTF-8 bytes.
func (cs *ChangeSet) NewLen() int { return cs.desc.NewLen() }

// Empty reports whether the change set has no actual changes.
func (cs *ChangeSet) Empty() bool { return cs.desc.Empty() }

// MapPos maps pos through the change to a position in the new document. A
// negative assoc sticks the position to the character before it; assoc >= 0
// sticks it to the character after. It panics when pos is outside [0, Len()].
func (cs *ChangeSet) MapPos(pos, assoc int) int { return cs.desc.MapPos(pos, assoc) }

// MapPosMode maps pos through the change with deletion tracking. It returns
// ok == false when, by mode, the position's context was deleted. It panics
// when pos is outside [0, Len()].
func (cs *ChangeSet) MapPosMode(pos, assoc int, mode MapMode) (int, bool) {
	return cs.desc.MapPosMode(pos, assoc, mode)
}

// TouchesRange reports whether the changes touch the closed range [from, to].
// It panics when the range is out of bounds or from > to.
func (cs *ChangeSet) TouchesRange(from, to int) Touch { return cs.desc.TouchesRange(from, to) }

// InvertedDesc returns the shape of the inverse change.
func (cs *ChangeSet) InvertedDesc() *ChangeDesc { return cs.desc.InvertedDesc() }

// ComposeDesc returns the shape of applying other after cs. It panics unless
// cs.NewLen() == other.Len().
func (cs *ChangeSet) ComposeDesc(other *ChangeDesc) *ChangeDesc {
	if cs.NewLen() != other.Len() {
		panic(msgMismatched)
	}
	if cs.Empty() {
		return other
	}
	if other.Empty() {
		return &cs.desc
	}
	desc, _ := composeSets(&cs.desc, cs.inserted, other, nil, false)
	return desc
}

// MapDesc maps cs over other so it can be applied after it. It panics unless
// cs.Len() == other.Len().
func (cs *ChangeSet) MapDesc(other *ChangeDesc, before bool) *ChangeDesc {
	if cs.Len() != other.Len() {
		panic(msgMismatched)
	}
	if other.Empty() {
		return &cs.desc
	}
	desc, _ := mapSet(&cs.desc, cs.inserted, other, before, false)
	return desc
}

// Gaps iterates over the unchanged parts left by the change.
func (cs *ChangeSet) Gaps() iter.Seq[Gap] { return cs.desc.Gaps() }

// ChangedRanges iterates over the ranges changed by this set. When individual
// is true, adjacent changed pairs are reported separately.
func (cs *ChangeSet) ChangedRanges(individual bool) iter.Seq[ChangedRange] {
	return cs.desc.ChangedRanges(individual)
}

// Changes iterates over changed ranges with their inserted text
// (codemirror/state src/change.ts:260-262, commit 821d9b7). Inserted is an
// immutable string: a zero-copy view of the ChangeSet's inserted bytes for a
// single changed pair, or a fresh string for a merged run of adjacent pairs
// when individual is false. When individual is true, adjacent changed pairs
// are reported separately.
func (cs *ChangeSet) Changes(individual bool) iter.Seq[Change] {
	return func(yield func(Change) bool) {
		eachChange(&cs.desc, cs.inserted, individual, func(r ChangedRange, text []byte) bool {
			return yield(Change{FromA: r.FromA, ToA: r.ToA, FromB: r.FromB, ToB: r.ToB, Inserted: viewString(text)})
		})
	}
}

// Apply applies the change set to t and returns a new Text. The old Text stays
// valid and unchanged. Applying an empty change set returns t itself. It
// panics when cs.Len() != t.Len().
func (cs *ChangeSet) Apply(t *Text) *Text {
	if t == nil || cs.Len() != t.Len() {
		panic("document: change set length does not match document")
	}
	if cs.Empty() {
		return t
	}
	var specs []editSpec
	eachChange(&cs.desc, cs.inserted, false, func(r ChangedRange, text []byte) bool {
		specs = append(specs, editSpec{from: r.FromA, to: r.ToA, insert: text})
		return true
	})
	return t.edit(specs)
}

// Invert returns the inverse change set, which maps the changed document back
// to doc. doc must be the document before the change. It panics when
// doc.Len() != cs.Len().
func (cs *ChangeSet) Invert(doc *Text) *ChangeSet {
	if doc == nil || doc.Len() != cs.Len() {
		panic("document: change set length does not match document")
	}
	secs := cs.desc.sections
	out := make([]int32, len(secs))
	var inserted [][]byte
	if n := invertInsertedLen(secs); n > 0 {
		inserted = make([][]byte, n)
	}
	pos := 0
	for i := 0; i < len(secs); i += 2 {
		ln, ins := secs[i], secs[i+1]
		if ins < 0 {
			out[i], out[i+1] = ln, ins
		} else {
			out[i], out[i+1] = ins, ln
			if ln > 0 {
				inserted[i>>1] = doc.Slice(pos, pos+int(ln))
			}
		}
		pos += int(ln)
	}
	checkSectionTotals(out)
	return &ChangeSet{desc: ChangeDesc{sections: out}, inserted: inserted}
}

// invertInsertedLen returns the inserted array length an inverted change set
// needs: one past the last changed pair that held deleted text. Earlier pairs
// stay nil and the array is never padded past the last such pair.
func invertInsertedLen(secs []int32) int {
	for i := len(secs) - 2; i >= 0; i -= 2 {
		if secs[i+1] >= 0 && secs[i] > 0 {
			return (i >> 1) + 1
		}
	}
	return 0
}

// Compose combines two subsequent change sets. other must start in the
// document produced by cs. It panics unless cs.NewLen() == other.Len().
func (cs *ChangeSet) Compose(other *ChangeSet) *ChangeSet {
	if cs.NewLen() != other.Len() {
		panic(msgMismatched)
	}
	if cs.Empty() {
		return other
	}
	if other.Empty() {
		return cs
	}
	desc, inserted := composeSets(&cs.desc, cs.inserted, &other.desc, other.inserted, true)
	return &ChangeSet{desc: *desc, inserted: inserted}
}

// Map transforms cs over a concurrent other so it can be applied to the
// document produced by other. When before is true, cs is treated as if it
// happened before other. A.Compose(B.Map(A)) and B.Compose(A.Map(B, true))
// produce the same document (codemirror/state src/change.ts:246-249, commit
// 821d9b7). It panics unless cs.Len() == other.Len().
func (cs *ChangeSet) Map(other *ChangeDesc, before bool) *ChangeSet {
	if cs.Len() != other.Len() {
		panic(msgMismatched)
	}
	if other.Empty() {
		return cs
	}
	desc, inserted := mapSet(&cs.desc, cs.inserted, other, before, true)
	return &ChangeSet{desc: *desc, inserted: inserted}
}

// Validate reports whether cs can be applied to t: lengths match, every
// change boundary is a UTF-8 rune boundary of t, and inserted text is valid
// UTF-8 without '\r'. Errors wrap ErrLengthMismatch, ErrInvalidPosition or
// ErrInvalidText.
func (cs *ChangeSet) Validate(t *Text) error {
	if t == nil {
		return fmt.Errorf("document: validate against nil document: %w", ErrLengthMismatch)
	}
	if cs.Len() != t.Len() {
		return fmt.Errorf("document: change set length %d does not match document length %d: %w",
			cs.Len(), t.Len(), ErrLengthMismatch)
	}
	secs := cs.desc.sections
	pos := 0
	for i := 0; i < len(secs); i += 2 {
		ln := int(secs[i])
		ins := int(secs[i+1])
		if ins >= 0 {
			if err := validateChangePair(t, pos, pos+ln, ins, cs.inserted, i>>1); err != nil {
				return err
			}
		}
		pos += ln
	}
	return nil
}

// validateChangePair checks rune boundaries and inserted text of one pair.
func validateChangePair(t *Text, from, to, ins int, inserted [][]byte, pair int) error {
	if !isRuneBoundary(t, from) || !isRuneBoundary(t, to) {
		return fmt.Errorf("document: change at %d..%d is not on UTF-8 rune boundaries: %w",
			from, to, ErrInvalidPosition)
	}
	if ins == 0 {
		return nil
	}
	if pair >= len(inserted) || len(inserted[pair]) != ins {
		return fmt.Errorf("document: inserted text length does not match section length %d: %w",
			ins, ErrInvalidText)
	}
	text := inserted[pair]
	if !utf8.Valid(text) || bytes.IndexByte(text, '\r') >= 0 {
		return fmt.Errorf("document: inserted text is not valid UTF-8 or contains '\\r': %w", ErrInvalidText)
	}
	return nil
}

// isRuneBoundary reports whether pos is a valid offset boundary in t without
// panicking.
func isRuneBoundary(t *Text, pos int) bool {
	if pos < 0 || pos > t.Len() {
		return false
	}
	if pos == 0 || pos == t.Len() {
		return true
	}
	return t.byteAt(pos)&0xC0 != 0x80
}
