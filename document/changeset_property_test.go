package document

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"unicode/utf8"
)

// propIters scales a property loop for the race detector: the race CI legs
// must stay well inside Go's 10-minute test timeout (LESSONS 6). Non-race runs
// use the full count; race runs stay in the 20-40 iteration band.
func propIters(n int) int {
	if !raceEnabled {
		return n
	}
	scaled := n / 6
	if scaled < 20 {
		return 20
	}
	if scaled > 40 {
		return 40
	}
	return scaled
}

// propEdit is a test-side edit in original-document coordinates. insert holds
// raw bytes; the oracle and NewChangeSet both apply the EOL rule.
type propEdit struct {
	from, to int
	insert   []byte
}

// propSpecs converts propEdits to ChangeSpecs.
func propSpecs(edits []propEdit) []ChangeSpec {
	out := make([]ChangeSpec, len(edits))
	for i, e := range edits {
		out[i] = ChangeSpec{From: e.from, To: e.to, Insert: e.insert}
	}
	return out
}

// propSplice is the independent []byte oracle: splice sorted, non-overlapping
// edits into doc, normalising each insert with the Layer 1 EOL rule.
func propSplice(doc []byte, edits []propEdit) []byte {
	out := make([]byte, 0, len(doc)+16*len(edits))
	pos := 0
	for _, e := range edits {
		out = append(out, doc[pos:e.from]...)
		out = append(out, normalizeInsert(e.insert)...)
		pos = e.to
	}
	return append(out, doc[pos:]...)
}

// randomPropEdits builds sorted, non-overlapping edits whose boundaries lie on
// rune boundaries of doc. Equal cut points yield same-position inserts; their
// order in the returned slice is preserved by the oracle and by NewChangeSet.
func randomPropEdits(rng *rand.Rand, doc string, maxCount int) []propEdit {
	bounds := runeBoundaries(doc)
	cuts := make([]int, 2*maxCount)
	for i := range cuts {
		cuts[i] = bounds[rng.IntN(len(bounds))]
	}
	slices.Sort(cuts)
	edits := make([]propEdit, 0, maxCount)
	for i := 0; i+1 < len(cuts); i += 2 {
		from, to := cuts[i], cuts[i+1]
		e := propEdit{from: from, to: to}
		switch rng.IntN(4) {
		case 0: // pure insert
			e.to = e.from
			e.insert = randomInsertBytes(rng)
		case 1: // pure delete
		case 2: // replacement
			e.insert = randomInsertBytes(rng)
		default: // short insert
			e.insert = []byte(randomTokenString(rng, 1+rng.IntN(6)))
		}
		edits = append(edits, e)
	}
	return edits
}

// randomDisjointEdits builds edits with strictly increasing start positions
// (no two edits share a boundary), optionally shuffled by the caller.
func randomDisjointEdits(rng *rand.Rand, doc string, maxCount int) []propEdit {
	bounds := runeBoundaries(doc)
	cuts := make([]int, 2*maxCount)
	for i := range cuts {
		cuts[i] = bounds[rng.IntN(len(bounds))]
	}
	slices.Sort(cuts)
	var edits []propEdit
	prevEnd := -1
	for i := 0; i+1 < len(cuts); i += 2 {
		from, to := cuts[i], cuts[i+1]
		if from <= prevEnd {
			continue
		}
		e := propEdit{from: from, to: to}
		if rng.IntN(3) == 0 {
			e.to = e.from
		}
		if rng.IntN(3) != 0 {
			e.insert = []byte(randomTokenString(rng, 1+rng.IntN(5)))
		}
		edits = append(edits, e)
		prevEnd = e.to
	}
	return edits
}

// verifyChangesReconstruct checks that Changes(false) and Changes(true) both
// reconstruct newDoc from oldDoc with correct coordinates and inserted text.
func verifyChangesReconstruct(t *testing.T, cs *ChangeSet, oldDoc, newDoc []byte) {
	t.Helper()
	for _, individual := range []bool{false, true} {
		posA, posB := 0, 0
		for ch := range cs.Changes(individual) {
			if ch.FromA < posA || ch.FromB < posB || ch.ToA < ch.FromA || ch.ToB < ch.FromB {
				t.Fatalf("individual=%v: out-of-order change %+v after %d/%d", individual, ch, posA, posB)
			}
			if len(ch.Inserted) != ch.ToB-ch.FromB {
				t.Fatalf("individual=%v: Inserted len %d != ToB-FromB %d", individual, len(ch.Inserted), ch.ToB-ch.FromB)
			}
			if !bytes.Equal(oldDoc[posA:ch.FromA], newDoc[posB:ch.FromB]) {
				t.Fatalf("individual=%v: gap %d..%d mismatch", individual, posA, ch.FromA)
			}
			if !bytes.Equal(ch.Inserted, newDoc[ch.FromB:ch.ToB]) {
				t.Fatalf("individual=%v: inserted %q != new doc slice %q",
					individual, ch.Inserted, newDoc[ch.FromB:ch.ToB])
			}
			posA, posB = ch.ToA, ch.ToB
		}
		if !bytes.Equal(oldDoc[posA:], newDoc[posB:]) {
			t.Fatalf("individual=%v: trailing gap mismatch", individual)
		}
	}
}

// verifyGaps checks Gaps bounds, content and length accounting.
func verifyGaps(t *testing.T, cs *ChangeSet, oldDoc, newDoc []byte) {
	t.Helper()
	var gapTotal, changedOld, changedNew int
	for ch := range cs.Changes(false) {
		changedOld += ch.ToA - ch.FromA
		changedNew += ch.ToB - ch.FromB
	}
	for g := range cs.Gaps() {
		if g.Len < 0 || g.PosA < 0 || g.PosB < 0 ||
			g.PosA+g.Len > len(oldDoc) || g.PosB+g.Len > len(newDoc) {
			t.Fatalf("gap out of bounds: %+v (old %d new %d)", g, len(oldDoc), len(newDoc))
		}
		if !bytes.Equal(oldDoc[g.PosA:g.PosA+g.Len], newDoc[g.PosB:g.PosB+g.Len]) {
			t.Fatalf("gap %+v content mismatch", g)
		}
		gapTotal += g.Len
	}
	if gapTotal+changedOld != len(oldDoc) {
		t.Fatalf("gaps %d + changed old %d != old len %d", gapTotal, changedOld, len(oldDoc))
	}
	if gapTotal+changedNew != cs.NewLen() {
		t.Fatalf("gaps %d + changed new %d != NewLen %d", gapTotal, changedNew, cs.NewLen())
	}
}

func TestPropertyChangeSetApplyOracle(t *testing.T) {
	for it := 0; it < propIters(250); it++ {
		rng := pct(0x5EED, uint64(it)+1)
		raw, want := randomRawDocument(rng)
		txt := NewText(raw)
		if got := string(txt.Bytes()); got != want {
			t.Fatalf("iter %d: NewText(%q) = %q, want %q", it, raw, got, want)
		}
		edits := randomPropEdits(rng, want, 1+rng.IntN(4))
		cs := NewChangeSet(txt, propSpecs(edits)...)
		oracle := propSplice([]byte(want), edits)
		if cs.Len() != len(want) || cs.NewLen() != len(oracle) {
			t.Fatalf("iter %d: lens %d/%d, want %d/%d", it, cs.Len(), cs.NewLen(), len(want), len(oracle))
		}
		applied := cs.Apply(txt)
		if !bytes.Equal(applied.Bytes(), oracle) {
			t.Fatalf("iter %d: doc=%q edits=%+v: apply=%q, oracle=%q",
				it, want, edits, applied.Bytes(), oracle)
		}
		if string(txt.Bytes()) != want {
			t.Fatalf("iter %d: old snapshot changed to %q", it, txt.Bytes())
		}
		verifyChangesReconstruct(t, cs, []byte(want), oracle)
		verifyGaps(t, cs, []byte(want), oracle)
	}
}

func TestPropertyChangeSetUnsortedSpecs(t *testing.T) {
	for it := 0; it < propIters(150); it++ {
		rng := pct(0x5EED, 0x10000+uint64(it))
		raw, want := randomRawDocument(rng)
		txt := NewText(raw)
		edits := randomDisjointEdits(rng, want, 1+rng.IntN(5))
		oracle := propSplice([]byte(want), edits)
		shuffled := slices.Clone(edits)
		rng.Shuffle(len(shuffled), func(i, j int) {
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		})
		cs := NewChangeSet(txt, propSpecs(shuffled)...)
		if got := cs.Apply(txt).Bytes(); !bytes.Equal(got, oracle) {
			t.Fatalf("iter %d: shuffled specs %+v: apply=%q, oracle=%q", it, shuffled, got, oracle)
		}
		if string(txt.Bytes()) != want {
			t.Fatalf("iter %d: old snapshot changed", it)
		}
	}
	// Same-position inserts concatenate in spec order.
	doc := NewText([]byte("abcd"))
	fwd := NewChangeSet(doc,
		ChangeSpec{From: 2, To: 2, Insert: []byte("X")},
		ChangeSpec{From: 2, To: 2, Insert: []byte("Y")},
	)
	equalBytes(t, fwd.Apply(doc).Bytes(), "abXYcd")
	rev := NewChangeSet(doc,
		ChangeSpec{From: 2, To: 2, Insert: []byte("Y")},
		ChangeSpec{From: 2, To: 2, Insert: []byte("X")},
	)
	equalBytes(t, rev.Apply(doc).Bytes(), "abYXcd")
}

func TestPropertyChangeSetComposeAssociative(t *testing.T) {
	for it := 0; it < propIters(150); it++ {
		rng := pct(0x5EED, 0x20000+uint64(it))
		raw, want := randomRawDocument(rng)
		docA := NewText(raw)
		editsA := randomPropEdits(rng, want, 1+rng.IntN(3))
		csA := NewChangeSet(docA, propSpecs(editsA)...)
		docB := csA.Apply(docA)
		oracleB := propSplice([]byte(want), editsA)
		if !bytes.Equal(docB.Bytes(), oracleB) {
			t.Fatalf("iter %d: A apply = %q, want %q", it, docB.Bytes(), oracleB)
		}
		editsB := randomPropEdits(rng, string(oracleB), 1+rng.IntN(3))
		csB := NewChangeSet(docB, propSpecs(editsB)...)
		docD := csB.Apply(docB)
		oracleD := propSplice(oracleB, editsB)
		if !bytes.Equal(docD.Bytes(), oracleD) {
			t.Fatalf("iter %d: B apply = %q, want %q", it, docD.Bytes(), oracleD)
		}
		editsC := randomPropEdits(rng, string(oracleD), 1+rng.IntN(3))
		csC := NewChangeSet(docD, propSpecs(editsC)...)
		oracleE := propSplice(oracleD, editsC)

		left := csA.Compose(csB).Compose(csC).Apply(docA).Bytes()
		right := csA.Compose(csB.Compose(csC)).Apply(docA).Bytes()
		if !bytes.Equal(left, oracleE) || !bytes.Equal(right, oracleE) {
			t.Fatalf("iter %d: left=%q right=%q oracle=%q", it, left, right, oracleE)
		}

		dLeft := csA.Desc().ComposeDesc(csB.Desc()).ComposeDesc(csC.Desc())
		dRight := csA.Desc().ComposeDesc(csB.Desc().ComposeDesc(csC.Desc()))
		if dLeft.Len() != dRight.Len() || dLeft.NewLen() != dRight.NewLen() {
			t.Fatalf("iter %d: desc lenses %d/%d vs %d/%d",
				it, dLeft.Len(), dLeft.NewLen(), dRight.Len(), dRight.NewLen())
		}
		if !slices.Equal(collectRanges(dLeft, false), collectRanges(dRight, false)) {
			t.Fatalf("iter %d: desc ranges differ: %v vs %v",
				it, collectRanges(dLeft, false), collectRanges(dRight, false))
		}
		if !slices.Equal(propGaps(dLeft), propGaps(dRight)) {
			t.Fatalf("iter %d: desc gaps differ", it)
		}
	}
}

// propGaps collects Gaps of a ChangeDesc.
func propGaps(cd *ChangeDesc) []Gap {
	var out []Gap
	for g := range cd.Gaps() {
		out = append(out, g)
	}
	return out
}

func TestPropertyChangeSetMapConvergence(t *testing.T) {
	for it := 0; it < propIters(200); it++ {
		rng := pct(0x5EED, 0x30000+uint64(it))
		raw, want := randomRawDocument(rng)
		doc := NewText(raw)
		editsA := randomPropEdits(rng, want, 1+rng.IntN(3))
		editsB := randomPropEdits(rng, want, 1+rng.IntN(3))
		csA := NewChangeSet(doc, propSpecs(editsA)...)
		csB := NewChangeSet(doc, propSpecs(editsB)...)
		ab := csA.Compose(csB.Map(csA.Desc(), false)).Apply(doc).Bytes()
		ba := csB.Compose(csA.Map(csB.Desc(), true)).Apply(doc).Bytes()
		if !bytes.Equal(ab, ba) {
			t.Fatalf("iter %d: A.Compose(B.Map(A))=%q, B.Compose(A.Map(B))=%q (doc=%q A=%+v B=%+v)",
				it, ab, ba, want, editsA, editsB)
		}
	}
	// Three-way convergence: mapping A and B through C must agree.
	for it := 0; it < propIters(150); it++ {
		rng := pct(0x5EED, 0x31000+uint64(it))
		raw, want := randomRawDocument(rng)
		doc := NewText(raw)
		editsA := randomPropEdits(rng, want, 1+rng.IntN(3))
		csA := NewChangeSet(doc, propSpecs(editsA)...)
		oracleA := propSplice([]byte(want), editsA)
		docB := csA.Apply(doc)
		if !bytes.Equal(docB.Bytes(), oracleA) {
			t.Fatalf("iter %d: A apply mismatch", it)
		}
		editsB := randomPropEdits(rng, string(oracleA), 1+rng.IntN(3))
		csB := NewChangeSet(docB, propSpecs(editsB)...)
		editsC := randomPropEdits(rng, want, 1+rng.IntN(3))
		csC := NewChangeSet(doc, propSpecs(editsC)...)

		cA := csC.Map(csA.Desc(), false)
		cAB := cA.Map(csB.Desc(), false)
		aC := csA.Map(csC.Desc(), true)
		bCA := csB.Map(cA.Desc(), true)
		left := csA.Compose(csB).Compose(cAB).Apply(doc).Bytes()
		right := csC.Compose(aC).Compose(bCA).Apply(doc).Bytes()
		if !bytes.Equal(left, right) {
			t.Fatalf("iter %d: three-way convergence left=%q right=%q", it, left, right)
		}
	}
}

func TestPropertyChangeSetInvertRoundTrip(t *testing.T) {
	for it := 0; it < propIters(200); it++ {
		rng := pct(0x5EED, 0x40000+uint64(it))
		propCheckInvertRoundTrip(t, rng, it)
	}
}

func propCheckInvertRoundTrip(t *testing.T, rng *rand.Rand, it int) {
	t.Helper()
	raw, want := randomRawDocument(rng)
	doc := NewText(raw)
	edits := randomPropEdits(rng, want, 1+rng.IntN(4))
	cs := NewChangeSet(doc, propSpecs(edits)...)
	oracle := propSplice([]byte(want), edits)
	changed := cs.Apply(doc)
	if !bytes.Equal(changed.Bytes(), oracle) {
		t.Fatalf("iter %d: apply=%q oracle=%q", it, changed.Bytes(), oracle)
	}
	inv := cs.Invert(doc)
	if inv.Len() != cs.NewLen() || inv.NewLen() != cs.Len() {
		t.Fatalf("iter %d: inverted lens %d/%d, want %d/%d",
			it, inv.Len(), inv.NewLen(), cs.NewLen(), cs.Len())
	}
	if got := inv.Apply(changed).Bytes(); !bytes.Equal(got, []byte(want)) {
		t.Fatalf("iter %d: invert apply = %q, want %q", it, got, want)
	}
	if got := cs.Compose(inv).Apply(doc).Bytes(); !bytes.Equal(got, []byte(want)) {
		t.Fatalf("iter %d: compose with inverse = %q, want %q", it, got, want)
	}
	if descString(cs.InvertedDesc()) != descString(inv.Desc()) {
		t.Fatalf("iter %d: InvertedDesc %q != inv.Desc %q",
			it, descString(cs.InvertedDesc()), descString(inv.Desc()))
	}
	if descString(cs.Desc().InvertedDesc()) != descString(inv.Desc()) {
		t.Fatalf("iter %d: Desc().InvertedDesc differs from inverse", it)
	}
	propCheckInvertMirror(t, cs, inv, want, it)
	if !slices.Equal(collectRanges(cs.Desc().InvertedDesc(), true), propMirror(collectRanges(cs.Desc(), true))) {
		t.Fatalf("iter %d: InvertedDesc ranges do not mirror the original", it)
	}
}

// propCheckInvertMirror verifies that individual inverse changes mirror the
// original pairs and carry the deleted old text.
func propCheckInvertMirror(t *testing.T, cs, inv *ChangeSet, want string, it int) {
	t.Helper()
	origCh := collectChanges(cs, true)
	invCh := collectChanges(inv, true)
	if len(origCh) != len(invCh) {
		t.Fatalf("iter %d: individual change counts %d vs %d", it, len(origCh), len(invCh))
	}
	oldBytes := []byte(want)
	for i := range origCh {
		p, q := origCh[i], invCh[i]
		if q.FromA != p.FromB || q.ToA != p.ToB || q.FromB != p.FromA || q.ToB != p.ToA {
			t.Fatalf("iter %d: inverted pair %d = %+v, mirror of %+v", it, i, q, p)
		}
		if !bytes.Equal(q.Inserted, oldBytes[p.FromA:p.ToA]) {
			t.Fatalf("iter %d: inverted inserted %q != old slice %q",
				it, q.Inserted, oldBytes[p.FromA:p.ToA])
		}
	}
}

// propMirror swaps old and new coordinates of each ChangedRange.
func propMirror(in []ChangedRange) []ChangedRange {
	out := make([]ChangedRange, len(in))
	for i, r := range in {
		out[i] = ChangedRange{FromA: r.FromB, ToA: r.ToB, FromB: r.FromA, ToB: r.ToA}
	}
	return out
}

// propSection is one section of a change description reconstructed from the
// public ChangedRanges(true) iterator, independent of production internals.
type propSection struct {
	lenA, lenB int
	changed    bool
}

func propSections(cd *ChangeDesc) []propSection {
	var secs []propSection
	posA := 0
	for r := range cd.ChangedRanges(true) {
		if r.FromA > posA {
			secs = append(secs, propSection{lenA: r.FromA - posA, lenB: r.FromA - posA})
		}
		secs = append(secs, propSection{lenA: r.ToA - r.FromA, lenB: r.ToB - r.FromB, changed: true})
		posA = r.ToA
	}
	if posA < cd.Len() {
		secs = append(secs, propSection{lenA: cd.Len() - posA, lenB: cd.Len() - posA})
	}
	return secs
}

// oracleMapPos is the documented CM6 mapPos rule over the reconstructed
// sections (codemirror/state src/change.ts mapPos, commit 821d9b7).
func oracleMapPos(secs []propSection, pos, assoc int, mode MapMode) (int, bool) {
	posA, posB := 0, 0
	for _, s := range secs {
		endA := posA + s.lenA
		if !s.changed {
			if endA > pos {
				return posB + (pos - posA), true
			}
			posB += s.lenB
			posA = endA
			continue
		}
		if mode != MapSimple && endA >= pos && oracleMapDrops(mode, pos, posA, endA) {
			return 0, false
		}
		if endA > pos || (endA == pos && assoc < 0 && s.lenA == 0) {
			return oracleMapResolved(posA, posB, s.lenB, pos, assoc), true
		}
		posB += s.lenB
		posA = endA
	}
	return posB, true
}

// oracleMapDrops reports whether mode rejects pos against the changed section
// [posA, endA) (the CM6 MapMode conditions).
func oracleMapDrops(mode MapMode, pos, posA, endA int) bool {
	switch mode {
	case MapTrackDel:
		return posA < pos && endA > pos
	case MapTrackBefore:
		return posA < pos
	case MapTrackAfter:
		return endA > pos
	case MapSimple:
		return false
	}
	return false
}

// oracleMapResolved is the CM6 mapping result once pos is inside or at the end
// of a changed section.
func oracleMapResolved(posA, posB, lenB, pos, assoc int) int {
	if pos == posA || assoc < 0 {
		return posB
	}
	return posB + lenB
}

func TestPropertyChangeSetMapPos(t *testing.T) {
	for it := 0; it < propIters(120); it++ {
		rng := pct(0x5EED, 0x50000+uint64(it))
		propCheckMapPos(t, rng, it)
	}
}

func propCheckMapPos(t *testing.T, rng *rand.Rand, it int) {
	t.Helper()
	raw, want := randomRawDocument(rng)
	doc := NewText(raw)
	edits := randomPropEdits(rng, want, 1+rng.IntN(4))
	cs := NewChangeSet(doc, propSpecs(edits)...)
	secs := propSections(cs.Desc())
	propCheckMapPosModes(t, cs, secs, it)
	propCheckMapPosSimple(t, cs, it)
	propCheckMapPosTrackDel(t, cs, it)
}

func propCheckMapPosModes(t *testing.T, cs *ChangeSet, secs []propSection, it int) {
	t.Helper()
	modes := []MapMode{MapSimple, MapTrackDel, MapTrackBefore, MapTrackAfter}
	for _, assoc := range []int{-1, 1} {
		for _, mode := range modes {
			for pos := 0; pos <= cs.Len(); pos++ {
				propCheckOneMapPos(t, cs, secs, pos, assoc, mode, it)
			}
		}
	}
}

func propCheckOneMapPos(t *testing.T, cs *ChangeSet, secs []propSection, pos, assoc int, mode MapMode, it int) {
	t.Helper()
	got, ok := cs.MapPosMode(pos, assoc, mode)
	wantPos, wantOK := oracleMapPos(secs, pos, assoc, mode)
	if ok != wantOK || (ok && got != wantPos) {
		t.Fatalf("iter %d pos=%d assoc=%d mode=%v: got (%d,%v), want (%d,%v)",
			it, pos, assoc, mode, got, ok, wantPos, wantOK)
	}
	if ok && (got < 0 || got > cs.NewLen()) {
		t.Fatalf("iter %d: mapped %d out of [0, %d]", it, got, cs.NewLen())
	}
}

// propCheckMapPosSimple checks MapPos == MapPosMode(Simple) and monotonicity.
func propCheckMapPosSimple(t *testing.T, cs *ChangeSet, it int) {
	t.Helper()
	for _, assoc := range []int{-1, 1} {
		prev := -1
		for pos := 0; pos <= cs.Len(); pos++ {
			got := cs.MapPos(pos, assoc)
			if simple, ok := cs.MapPosMode(pos, assoc, MapSimple); !ok || got != simple {
				t.Fatalf("iter %d: MapPos(%d,%d)=%d != MapPosMode Simple (%d,%v)", it, pos, assoc, got, simple, ok)
			}
			if got < prev {
				t.Fatalf("iter %d assoc=%d: MapPos not monotonic at %d: %d < %d", it, assoc, pos, got, prev)
			}
			prev = got
		}
	}
}

// propCheckMapPosTrackDel checks that TrackDel drops exactly positions strictly
// inside an old changed range.
func propCheckMapPosTrackDel(t *testing.T, cs *ChangeSet, it int) {
	t.Helper()
	changes := collectChanges(cs, true)
	for pos := 0; pos <= cs.Len(); pos++ {
		inside := false
		for _, ch := range changes {
			if ch.FromA < pos && pos < ch.ToA {
				inside = true
				break
			}
		}
		_, ok := cs.MapPosMode(pos, -1, MapTrackDel)
		if ok == inside {
			t.Fatalf("iter %d: TrackDel at pos=%d ok=%v, inside=%v", it, pos, ok, inside)
		}
	}
}

func TestPropertyChangeSetTouchesRange(t *testing.T) {
	for it := 0; it < propIters(150); it++ {
		rng := pct(0x5EED, 0x60000+uint64(it))
		propCheckAllTouches(t, rng, it)
	}
}

func propCheckAllTouches(t *testing.T, rng *rand.Rand, it int) {
	t.Helper()
	raw, want := randomRawDocument(rng)
	doc := NewText(raw)
	edits := randomPropEdits(rng, want, 1+rng.IntN(4))
	cs := NewChangeSet(doc, propSpecs(edits)...)
	secs := propSections(cs.Desc())
	chRanges := collectChanges(cs, true)
	for from := 0; from <= cs.Len(); from++ {
		for to := from; to <= cs.Len(); to++ {
			propCheckTouchesPair(t, cs, secs, chRanges, from, to, it)
		}
	}
}

func propCheckTouchesPair(t *testing.T, cs *ChangeSet, secs []propSection, chRanges []Change, from, to, it int) {
	t.Helper()
	got := cs.TouchesRange(from, to)
	want := oracleTouches(secs, from, to)
	if got != want {
		t.Fatalf("iter %d range [%d,%d]: got %v, want %v (secs=%+v)",
			it, from, to, got, want, secs)
	}
	touched := false
	for _, ch := range chRanges {
		if ch.FromA <= to && ch.ToA >= from {
			touched = true
			break
		}
	}
	if touched != (got != TouchNone) {
		t.Fatalf("iter %d range [%d,%d]: TouchNone=%v but changed ranges touched=%v",
			it, from, to, got == TouchNone, touched)
	}
}

// oracleTouches implements the documented CM6 touchesRange over sections.
func oracleTouches(secs []propSection, from, to int) Touch {
	pos := 0
	for _, s := range secs {
		end := pos + s.lenA
		if s.changed && pos <= to && end >= from {
			if pos < from && end > to {
				return TouchCover
			}
			return TouchPartial
		}
		pos = end
	}
	return TouchNone
}

func TestPropertyChangeSetSerialization(t *testing.T) {
	for it := 0; it < propIters(150); it++ {
		rng := pct(0x5EED, 0x70000+uint64(it))
		raw, want := randomRawDocument(rng)
		doc := NewText(raw)
		edits := randomPropEdits(rng, want, 1+rng.IntN(4))
		cs := NewChangeSet(doc, propSpecs(edits)...)
		propCheckSetSerialization(t, cs, doc, it)
	}
}

func propCheckSetSerialization(t *testing.T, cs *ChangeSet, doc *Text, it int) {
	t.Helper()
	propCheckSetBinaryRoundTrip(t, cs, doc, it)
	propCheckSetJSONRoundTrip(t, cs, doc, it)
	propCheckDescRoundTrips(t, cs.Desc(), it)
}

func propCheckSetBinaryRoundTrip(t *testing.T, cs *ChangeSet, doc *Text, it int) {
	t.Helper()
	binData, err := cs.MarshalBinary()
	if err != nil {
		t.Fatalf("iter %d: MarshalBinary: %v", it, err)
	}
	var binBack ChangeSet
	if err := binBack.UnmarshalBinary(binData); err != nil {
		t.Fatalf("iter %d: UnmarshalBinary: %v", it, err)
	}
	propSameSets(t, cs, &binBack, doc, it, "binary")
}

func propCheckSetJSONRoundTrip(t *testing.T, cs *ChangeSet, doc *Text, it int) {
	t.Helper()
	jsonData, err := cs.MarshalJSON()
	if err != nil {
		t.Fatalf("iter %d: MarshalJSON: %v", it, err)
	}
	var jsonBack ChangeSet
	if err := jsonBack.UnmarshalJSON(jsonData); err != nil {
		t.Fatalf("iter %d: UnmarshalJSON(%s): %v", it, jsonData, err)
	}
	propSameSets(t, cs, &jsonBack, doc, it, "json")
	again, err := jsonBack.MarshalJSON()
	if err != nil {
		t.Fatalf("iter %d: re-MarshalJSON: %v", it, err)
	}
	if !bytes.Equal(again, jsonData) {
		t.Fatalf("iter %d: canonical JSON changed: %s vs %s", it, again, jsonData)
	}
}

func propCheckDescRoundTrips(t *testing.T, desc *ChangeDesc, it int) {
	t.Helper()
	descBin, err := desc.MarshalBinary()
	if err != nil {
		t.Fatalf("iter %d: desc MarshalBinary: %v", it, err)
	}
	var descBinBack ChangeDesc
	if err := descBinBack.UnmarshalBinary(descBin); err != nil {
		t.Fatalf("iter %d: desc UnmarshalBinary: %v", it, err)
	}
	propSameDescs(t, desc, &descBinBack, it, "binary")
	descJSON, err := desc.MarshalJSON()
	if err != nil {
		t.Fatalf("iter %d: desc MarshalJSON: %v", it, err)
	}
	var descJSONBack ChangeDesc
	if err := descJSONBack.UnmarshalJSON(descJSON); err != nil {
		t.Fatalf("iter %d: desc UnmarshalJSON: %v", it, err)
	}
	propSameDescs(t, desc, &descJSONBack, it, "json")
}

// propSameSets compares two ChangeSets by observable behavior.
func propSameSets(t *testing.T, a, b *ChangeSet, doc *Text, it int, label string) {
	t.Helper()
	if a.Len() != b.Len() || a.NewLen() != b.NewLen() {
		t.Fatalf("iter %d %s: lens %d/%d vs %d/%d", it, label, a.Len(), a.NewLen(), b.Len(), b.NewLen())
	}
	if !bytes.Equal(a.Apply(doc).Bytes(), b.Apply(doc).Bytes()) {
		t.Fatalf("iter %d %s: apply differs", it, label)
	}
	propSameChanges(t, a, b, it, label)
	propSameMapPos(t, a, b, it, label)
}

func propSameChanges(t *testing.T, a, b *ChangeSet, it int, label string) {
	t.Helper()
	for _, individual := range []bool{false, true} {
		ca, cb := collectChanges(a, individual), collectChanges(b, individual)
		if len(ca) != len(cb) {
			t.Fatalf("iter %d %s: changes(%v) count %d vs %d", it, label, individual, len(ca), len(cb))
		}
		for i := range ca {
			if ca[i].FromA != cb[i].FromA || ca[i].ToA != cb[i].ToA ||
				ca[i].FromB != cb[i].FromB || ca[i].ToB != cb[i].ToB ||
				!bytes.Equal(ca[i].Inserted, cb[i].Inserted) {
				t.Fatalf("iter %d %s: change %d %+v vs %+v", it, label, i, ca[i], cb[i])
			}
		}
	}
}

func propSameMapPos(t *testing.T, a, b *ChangeSet, it int, label string) {
	t.Helper()
	step := 1
	if a.Len() > 32 {
		step = a.Len() / 32
	}
	for pos := 0; pos <= a.Len(); pos += step {
		for _, assoc := range []int{-1, 1} {
			for _, mode := range []MapMode{MapSimple, MapTrackDel, MapTrackBefore, MapTrackAfter} {
				pa, oka := a.MapPosMode(pos, assoc, mode)
				pb, okb := b.MapPosMode(pos, assoc, mode)
				if pa != pb || oka != okb {
					t.Fatalf("iter %d %s: MapPosMode(%d,%d,%v) = (%d,%v) vs (%d,%v)",
						it, label, pos, assoc, mode, pa, oka, pb, okb)
				}
			}
		}
	}
}

// propSameDescs compares two ChangeDescs by observable shape and mapping.
func propSameDescs(t *testing.T, a, b *ChangeDesc, it int, label string) {
	t.Helper()
	if descString(a) != descString(b) {
		t.Fatalf("iter %d %s: desc %q vs %q", it, label, descString(a), descString(b))
	}
	if a.Len() != b.Len() || a.NewLen() != b.NewLen() {
		t.Fatalf("iter %d %s: desc lens %d/%d vs %d/%d", it, label, a.Len(), a.NewLen(), b.Len(), b.NewLen())
	}
	if descString(a.InvertedDesc()) != descString(b.InvertedDesc()) {
		t.Fatalf("iter %d %s: inverted desc differs", it, label)
	}
}

func TestPropertyChangeSetUnmarshalNeverPanics(t *testing.T) {
	for it := 0; it < propIters(200); it++ {
		rng := pct(0x5EED, 0x80000+uint64(it))
		payload := propFuzzPayload(rng, it)
		propExerciseDecoders(t, payload, it)
	}
}

// propFuzzPayload mixes random blobs with mutated valid encodings.
func propFuzzPayload(rng *rand.Rand, it int) []byte {
	switch it % 3 {
	case 0:
		payload := make([]byte, rng.IntN(40))
		for i := range payload {
			payload[i] = byte(rng.IntN(256))
		}
		return payload
	case 1:
		raw, want := randomRawDocument(rng)
		doc := NewText(raw)
		cs := NewChangeSet(doc, propSpecs(randomPropEdits(rng, want, 1+rng.IntN(3)))...)
		payload, _ := cs.MarshalBinary()
		if len(payload) > 0 {
			payload[rng.IntN(len(payload))] ^= byte(1 + rng.IntN(255))
		}
		return payload
	default:
		raw, want := randomRawDocument(rng)
		doc := NewText(raw)
		cs := NewChangeSet(doc, propSpecs(randomPropEdits(rng, want, 1+rng.IntN(3)))...)
		payload, _ := cs.MarshalJSON()
		if len(payload) > 0 {
			payload[rng.IntN(len(payload))] ^= byte(1 + rng.IntN(255))
		}
		return payload
	}
}

// mustNotPanic runs fn and fails the test if it panics.
func mustNotPanic(t testing.TB, name string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s panicked: %v", name, r)
		}
	}()
	fn()
}

func propExerciseDecoders(t *testing.T, payload []byte, it int) {
	t.Helper()
	var csBin ChangeSet
	binOK := false
	mustNotPanic(t, "ChangeSet.UnmarshalBinary", func() {
		binOK = csBin.UnmarshalBinary(payload) == nil
	})
	if binOK {
		propCheckDecodedSet(t, &csBin, it, "binary")
	}
	var csJSON ChangeSet
	jsonOK := false
	mustNotPanic(t, "ChangeSet.UnmarshalJSON", func() {
		jsonOK = csJSON.UnmarshalJSON(payload) == nil
	})
	if jsonOK {
		propCheckDecodedSet(t, &csJSON, it, "json")
	}
	var cdBin ChangeDesc
	descBinOK := false
	mustNotPanic(t, "ChangeDesc.UnmarshalBinary", func() {
		descBinOK = cdBin.UnmarshalBinary(payload) == nil
	})
	if descBinOK {
		propCheckDecodedDesc(t, &cdBin, it)
	}
	var cdJSON ChangeDesc
	descJSONOK := false
	mustNotPanic(t, "ChangeDesc.UnmarshalJSON", func() {
		descJSONOK = cdJSON.UnmarshalJSON(payload) == nil
	})
	if descJSONOK {
		propCheckDecodedDesc(t, &cdJSON, it)
	}
}

// propCheckDecodedSet verifies invariants of a successfully decoded set.
func propCheckDecodedSet(t testing.TB, cs *ChangeSet, it int, label string) {
	t.Helper()
	propCheckDecodedSetShape(t, cs, it, label)
	if cs.Len() > 4096 || cs.NewLen() > 4096 {
		return
	}
	propCheckDecodedSetApply(t, cs, it, label)
}

func propCheckDecodedSetShape(t testing.TB, cs *ChangeSet, it int, label string) {
	t.Helper()
	if cs.Len() < 0 || cs.NewLen() < 0 || cs.Len() > math.MaxInt32 || cs.NewLen() > math.MaxInt32 {
		t.Fatalf("iter %d %s: decoded lens %d/%d", it, label, cs.Len(), cs.NewLen())
	}
	if _, err := cs.MarshalBinary(); err != nil {
		t.Fatalf("iter %d %s: re-MarshalBinary: %v", it, label, err)
	}
	jsonBack, err := cs.MarshalJSON()
	if err != nil {
		t.Fatalf("iter %d %s: re-MarshalJSON: %v", it, label, err)
	}
	var again ChangeSet
	if err := again.UnmarshalJSON(jsonBack); err != nil {
		t.Fatalf("iter %d %s: re-UnmarshalJSON: %v", it, label, err)
	}
	if again.Len() != cs.Len() || again.NewLen() != cs.NewLen() {
		t.Fatalf("iter %d %s: JSON round trip lens changed", it, label)
	}
	propCheckDecodedSetCoords(t, cs, it, label)
	inv := cs.InvertedDesc()
	if inv.Len() != cs.NewLen() || inv.NewLen() != cs.Len() {
		t.Fatalf("iter %d %s: inverted lens %d/%d", it, label, inv.Len(), inv.NewLen())
	}
}

func propCheckDecodedSetCoords(t testing.TB, cs *ChangeSet, it int, label string) {
	t.Helper()
	for _, individual := range []bool{false, true} {
		for ch := range cs.Changes(individual) {
			if ch.FromA < 0 || ch.ToA < ch.FromA || ch.ToA > cs.Len() ||
				ch.FromB < 0 || ch.ToB < ch.FromB || ch.ToB > cs.NewLen() ||
				len(ch.Inserted) != ch.ToB-ch.FromB {
				t.Fatalf("iter %d %s: change out of bounds: %+v", it, label, ch)
			}
		}
	}
	for g := range cs.Gaps() {
		if g.Len < 0 || g.PosA < 0 || g.PosB < 0 ||
			g.PosA+g.Len > cs.Len() || g.PosB+g.Len > cs.NewLen() {
			t.Fatalf("iter %d %s: gap out of bounds: %+v", it, label, g)
		}
	}
}

func propCheckDecodedSetApply(t testing.TB, cs *ChangeSet, it int, label string) {
	t.Helper()
	doc := NewText(bytes.Repeat([]byte("a"), cs.Len()))
	if err := cs.Validate(doc); err != nil {
		t.Fatalf("iter %d %s: decoded set failed Validate: %v", it, label, err)
	}
	applied := cs.Apply(doc)
	inv := cs.Invert(doc)
	restored := inv.Apply(applied)
	if !bytes.Equal(restored.Bytes(), doc.Bytes()) {
		t.Fatalf("iter %d %s: invert round trip failed", it, label)
	}
	propCheckDecodedSetAlgebra(t, cs, inv, doc, it, label)
	step := 1
	if cs.Len() > 32 {
		step = cs.Len() / 32
	}
	for pos := 0; pos <= cs.Len(); pos += step {
		for _, assoc := range []int{-1, 1} {
			for _, mode := range []MapMode{MapSimple, MapTrackDel, MapTrackBefore, MapTrackAfter} {
				mapped, ok := cs.MapPosMode(pos, assoc, mode)
				if ok && (mapped < 0 || mapped > cs.NewLen()) {
					t.Fatalf("iter %d %s: MapPosMode(%d,%d,%v) = %d out of range", it, label, pos, assoc, mode, mapped)
				}
			}
		}
	}
}

// propCheckDecodedSetAlgebra exercises equal-length Map/Compose/MapDesc/
// ComposeDesc over decoded inputs: they must not panic and must obey the
// length and map-convergence guarantees.
func propCheckDecodedSetAlgebra(t testing.TB, cs, inv *ChangeSet, doc *Text, it int, label string) {
	t.Helper()
	other := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: []byte("z")})
	mappedAfter := cs.Map(other.Desc(), false)
	if mappedAfter.Len() != other.NewLen() {
		t.Fatalf("iter %d %s: Map len = %d, want %d", it, label, mappedAfter.Len(), other.NewLen())
	}
	_ = mappedAfter.Apply(other.Apply(doc))
	mappedBefore := cs.Map(other.Desc(), true)
	if mappedBefore.Len() != other.NewLen() {
		t.Fatalf("iter %d %s: Map(before) len = %d, want %d", it, label, mappedBefore.Len(), other.NewLen())
	}
	if md := cs.MapDesc(other.Desc(), false); md.Len() != other.NewLen() {
		t.Fatalf("iter %d %s: MapDesc len = %d, want %d", it, label, md.Len(), other.NewLen())
	}
	if cd := cs.ComposeDesc(inv.Desc()); cd.Len() != doc.Len() || cd.NewLen() != doc.Len() {
		t.Fatalf("iter %d %s: ComposeDesc(invert) lens %d/%d", it, label, cd.Len(), cd.NewLen())
	}
	comp := cs.Compose(inv)
	if got := comp.Apply(doc).Bytes(); !bytes.Equal(got, doc.Bytes()) {
		t.Fatalf("iter %d %s: Compose(invert) = %q, want %q", it, label, got, doc.Bytes())
	}
	left := cs.Compose(other.Map(cs.Desc(), false)).Apply(doc)
	right := other.Compose(cs.Map(other.Desc(), true)).Apply(doc)
	if !bytes.Equal(left.Bytes(), right.Bytes()) {
		t.Fatalf("iter %d %s: map convergence %q vs %q", it, label, left.Bytes(), right.Bytes())
	}
}

// propCheckDecodedDesc verifies invariants of a successfully decoded desc.
func propCheckDecodedDesc(t testing.TB, cd *ChangeDesc, it int) {
	t.Helper()
	if cd.Len() < 0 || cd.NewLen() < 0 || cd.Len() > math.MaxInt32 || cd.NewLen() > math.MaxInt32 {
		t.Fatalf("iter %d: decoded desc lens %d/%d", it, cd.Len(), cd.NewLen())
	}
	if _, err := cd.MarshalBinary(); err != nil {
		t.Fatalf("iter %d: desc re-MarshalBinary: %v", it, err)
	}
	if _, err := cd.MarshalJSON(); err != nil {
		t.Fatalf("iter %d: desc re-MarshalJSON: %v", it, err)
	}
	inv := cd.InvertedDesc()
	if inv.Len() != cd.NewLen() || inv.NewLen() != cd.Len() {
		t.Fatalf("iter %d: inverted desc lens %d/%d", it, inv.Len(), inv.NewLen())
	}
	propCheckDecodedDescCoords(t, cd, it)
	propCheckDecodedDescMap(t, cd, it)
}

func propCheckDecodedDescCoords(t testing.TB, cd *ChangeDesc, it int) {
	t.Helper()
	for _, individual := range []bool{false, true} {
		for r := range cd.ChangedRanges(individual) {
			if r.FromA < 0 || r.ToA < r.FromA || r.ToA > cd.Len() ||
				r.FromB < 0 || r.ToB < r.FromB || r.ToB > cd.NewLen() {
				t.Fatalf("iter %d: desc range out of bounds: %+v", it, r)
			}
		}
	}
	for g := range cd.Gaps() {
		if g.Len < 0 || g.PosA < 0 || g.PosB < 0 ||
			g.PosA+g.Len > cd.Len() || g.PosB+g.Len > cd.NewLen() {
			t.Fatalf("iter %d: desc gap out of bounds: %+v", it, g)
		}
	}
}

func propCheckDecodedDescMap(t testing.TB, cd *ChangeDesc, it int) {
	t.Helper()
	for _, pos := range []int{0, cd.Len()} {
		for _, assoc := range []int{-1, 1} {
			mapped := cd.MapPos(pos, assoc)
			if mapped < 0 || mapped > cd.NewLen() {
				t.Fatalf("iter %d: MapPos(%d,%d) = %d out of [0,%d]", it, pos, assoc, mapped, cd.NewLen())
			}
		}
	}
	if tr := cd.TouchesRange(0, cd.Len()); tr > TouchCover {
		t.Fatalf("iter %d: TouchesRange returned %v", it, tr)
	}
}

func TestPropertyChangeSetValidate(t *testing.T) {
	for it := 0; it < propIters(150); it++ {
		rng := pct(0x5EED, 0x90000+uint64(it))
		propCheckValidateRandom(t, rng, it)
	}
	propCheckValidateDeterministic(t)
}

func propCheckValidateRandom(t *testing.T, rng *rand.Rand, it int) {
	t.Helper()
	raw, want := randomRawDocument(rng)
	doc := NewText(raw)
	edits := randomPropEdits(rng, want, 1+rng.IntN(4))
	cs := NewChangeSet(doc, propSpecs(edits)...)
	if err := cs.Validate(doc); err != nil {
		t.Fatalf("iter %d: valid set failed Validate: %v", it, err)
	}
	other := NewText(bytes.Repeat([]byte("x"), len(want)+1))
	if err := cs.Validate(other); !errors.Is(err, ErrLengthMismatch) {
		t.Fatalf("iter %d: different-length doc error = %v, want ErrLengthMismatch", it, err)
	}
	propCheckMidRuneValidate(t, want, doc, it)
}

// propCheckMidRuneValidate builds a set with a boundary inside a multi-byte
// rune of want and checks Validate reports ErrInvalidPosition.
func propCheckMidRuneValidate(t *testing.T, want string, doc *Text, it int) {
	t.Helper()
	b, ok := midRuneOffset(want)
	if !ok {
		return
	}
	rest := len(want) - b - 1
	jsonText := fmt.Sprintf("[%d,[1]]", b)
	if rest > 0 {
		jsonText = fmt.Sprintf("[%d,[1],%d]", b, rest)
	}
	var mid ChangeSet
	if err := mid.UnmarshalJSON([]byte(jsonText)); err != nil {
		t.Fatalf("iter %d: unmarshal mid-rune set %s: %v", it, jsonText, err)
	}
	if err := mid.Validate(doc); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("iter %d: mid-rune boundary error = %v, want ErrInvalidPosition (doc=%q)", it, err, want)
	}
}

// propCheckValidateDeterministic covers fixed mid-rune and invalid inserted
// text cases.
func propCheckValidateDeterministic(t *testing.T) {
	t.Helper()
	multi := NewText([]byte("aé")) // bytes: 'a' 0, 'é' 1..3
	var midRune ChangeSet
	if err := midRune.UnmarshalJSON([]byte("[2,[1]]")); err != nil {
		t.Fatalf("unmarshal mid-rune set: %v", err)
	}
	if err := midRune.Validate(multi); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("mid-rune error = %v, want ErrInvalidPosition", err)
	}
	doc := NewText([]byte("abcde"))
	withCR := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{0, 1, 5, -1}},
		inserted: [][]byte{[]byte("\r")},
	}
	if err := withCR.Validate(doc); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("CR insert error = %v, want ErrInvalidText", err)
	}
	badUTF8 := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{0, 1, 5, -1}},
		inserted: [][]byte{{0xff}},
	}
	if err := badUTF8.Validate(doc); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("invalid UTF-8 insert error = %v, want ErrInvalidText", err)
	}
}

// midRuneOffset returns a byte offset strictly inside a multi-byte rune of s.
func midRuneOffset(s string) (int, bool) {
	for i := 0; i < len(s); {
		_, size := utf8.DecodeRuneInString(s[i:])
		if size > 1 {
			return i + 1, true
		}
		i += size
	}
	return 0, false
}
