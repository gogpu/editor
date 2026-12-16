package document

import "slices"

// SelectionRange is a single selection range with an anchor and a head
// (codemirror/state src/selection.ts:21-108, commit 821d9b7). When Anchor and
// Head differ, the selection is oriented from Anchor to Head; the range is
// empty when they are equal.
type SelectionRange struct {
	Anchor int
	Head   int
	// Assoc is -1 (stick to the character before), 0 (no association) or 1
	// (stick to the character after) for an empty range.
	Assoc int8
}

// From returns the lower boundary of the range.
func (r SelectionRange) From() int {
	if r.Anchor < r.Head {
		return r.Anchor
	}
	return r.Head
}

// To returns the upper boundary of the range.
func (r SelectionRange) To() int {
	if r.Anchor > r.Head {
		return r.Anchor
	}
	return r.Head
}

// Empty reports whether the range is a cursor with Anchor equal to Head.
func (r SelectionRange) Empty() bool {
	return r.Anchor == r.Head
}

// Map maps the range through a change description. An empty range maps with
// its own Assoc; a non-empty range maps From with assoc 1 and To with assoc
// -1 so it does not grow over insertions at its edges, preserving its
// direction (codemirror/state src/selection.ts:67-78, commit 821d9b7).
func (r SelectionRange) Map(cd *ChangeDesc) SelectionRange {
	if cd == nil {
		panic("document: nil change desc")
	}
	if r.Empty() {
		p := cd.MapPos(r.From(), int(r.Assoc))
		return SelectionRange{Anchor: p, Head: p, Assoc: r.Assoc}
	}
	from := cd.MapPos(r.From(), 1)
	to := cd.MapPos(r.To(), -1)
	if r.Anchor <= r.Head {
		return SelectionRange{Anchor: from, Head: to, Assoc: r.Assoc}
	}
	return SelectionRange{Anchor: to, Head: from, Assoc: r.Assoc}
}

// Selection is an immutable set of non-overlapping selection ranges together
// with the index of the main range (codemirror/state src/selection.ts:110-119,
// commit 821d9b7). The zero Selection is a single cursor at offset 0.
type Selection struct {
	ranges []SelectionRange
	main   int
}

// NewSelection creates a normalised selection from ranges and the index of
// the main range (CM6 EditorSelection.create and normalized,
// codemirror/state src/selection.ts:184-226, commit 821d9b7). Ranges are
// sorted by From and overlapping ranges are merged, preserving the direction
// of the later range and adjusting main to follow the merged range.
//
// It panics when ranges is empty, main is outside [0, len(ranges)) or a range
// has an invalid Assoc. Positions themselves are not checked against a
// document; Model.Apply performs that check.
func NewSelection(ranges []SelectionRange, main int) Selection {
	if len(ranges) == 0 {
		panic("document: selection needs at least one range")
	}
	if main < 0 || main >= len(ranges) {
		panic("document: selection main index out of range")
	}
	for _, r := range ranges {
		if r.Assoc < -1 || r.Assoc > 1 {
			panic("document: selection range has invalid assoc")
		}
	}
	if !selectionSorted(ranges) {
		return normalizeSelection(ranges, main)
	}
	out := make([]SelectionRange, len(ranges))
	copy(out, ranges)
	return Selection{ranges: out, main: main}
}

// selectionSorted reports whether ranges are already sorted and
// non-overlapping in the sense of CM6's create fast path
// (codemirror/state src/selection.ts:186-190, commit 821d9b7).
func selectionSorted(ranges []SelectionRange) bool {
	pos := 0
	for _, r := range ranges {
		from := r.From()
		if r.Empty() {
			if from <= pos {
				return false
			}
		} else if from < pos {
			return false
		}
		pos = r.To()
	}
	return true
}

// normalizeSelection sorts and merges overlapping ranges, tracking the main
// range (codemirror/state src/selection.ts:213-226, commit 821d9b7).
func normalizeSelection(ranges []SelectionRange, mainIndex int) Selection {
	type item struct {
		r    SelectionRange
		orig int
	}
	items := make([]item, len(ranges))
	for i, r := range ranges {
		items[i] = item{r: r, orig: i}
	}
	slices.SortStableFunc(items, func(a, b item) int {
		return cmpInt(a.r.From(), b.r.From())
	})
	res := make([]SelectionRange, len(items))
	mainPos := -1
	for i, it := range items {
		res[i] = it.r
		if it.orig == mainIndex {
			mainPos = i
		}
	}
	for i := 1; i < len(res); i++ {
		r, prev := res[i], res[i-1]
		if !selectionRangesMerge(r, prev) {
			continue
		}
		from := prev.From()
		to := max(r.To(), prev.To())
		if i <= mainPos {
			mainPos--
		}
		var merged SelectionRange
		if r.Anchor > r.Head {
			merged = selectionRangeWithAssoc(to, from)
		} else {
			merged = selectionRangeWithAssoc(from, to)
		}
		res[i-1] = merged
		res = append(res[:i], res[i+1:]...)
		i--
	}
	return Selection{ranges: res, main: mainPos}
}

// selectionRangesMerge reports whether range r merges into its predecessor
// prev (codemirror/state src/selection.ts:219, commit 821d9b7).
func selectionRangesMerge(r, prev SelectionRange) bool {
	if r.Empty() {
		return r.From() <= prev.To()
	}
	return r.From() < prev.To()
}

// assocFor returns the default association of a range: 0 for empty, -1 for
// forward and 1 for reversed (codemirror/state src/selection.ts:204-210,
// commit 821d9b7).
func assocFor(anchor, head int) int8 {
	switch {
	case anchor == head:
		return 0
	case anchor < head:
		return -1
	default:
		return 1
	}
}

// selectionRangeWithAssoc builds a range with the default association.
func selectionRangeWithAssoc(anchor, head int) SelectionRange {
	return SelectionRange{Anchor: anchor, Head: head, Assoc: assocFor(anchor, head)}
}

// SingleSelection creates a selection holding one range
// (codemirror/state src/selection.ts:178-180, commit 821d9b7).
func SingleSelection(anchor, head int) Selection {
	return NewSelection([]SelectionRange{selectionRangeWithAssoc(anchor, head)}, 0)
}

// Ranges returns a fresh copy of the selection's ranges. For the zero
// Selection it returns a single cursor at offset 0.
func (s Selection) Ranges() []SelectionRange {
	if len(s.ranges) == 0 {
		return []SelectionRange{{}}
	}
	out := make([]SelectionRange, len(s.ranges))
	copy(out, s.ranges)
	return out
}

// Main returns the main selection range.
func (s Selection) Main() SelectionRange {
	if len(s.ranges) == 0 {
		return SelectionRange{}
	}
	return s.ranges[s.main]
}

// MainIndex returns the index of the main range in the selection; 0 for the
// zero Selection.
func (s Selection) MainIndex() int {
	if len(s.ranges) == 0 {
		return 0
	}
	return s.main
}

// Map maps every range through cd and re-normalises the result so overlaps
// merge and the main index follows its range (codemirror/state
// src/selection.ts:121-126, commit 821d9b7). It returns the receiver
// unchanged when cd has no changes.
func (s Selection) Map(cd *ChangeDesc) Selection {
	if cd == nil {
		panic("document: nil change desc")
	}
	if cd.Empty() {
		return s
	}
	ranges := s.Ranges()
	mapped := make([]SelectionRange, len(ranges))
	for i, r := range ranges {
		mapped[i] = r.Map(cd)
	}
	return NewSelection(mapped, s.MainIndex())
}
