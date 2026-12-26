package document

import (
	"bytes"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// normalizeInsert applies the Layer 1 EOL rule independently of the
// implementation: \r\n and lone \r become \n. Text.edit requires already
// normalised inserts; Phase 1b's NewChangeSet performs this normalisation.
func normalizeInsert(raw []byte) []byte {
	out := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	out = bytes.ReplaceAll(out, []byte("\r"), []byte("\n"))
	return out
}

// pct returns a pseudo-random generator with a fixed PCG seed.
func pct(s1, s2 uint64) *rand.Rand {
	return rand.New(rand.NewPCG(s1, s2))
}

var textTokens = []string{
	"a", "b", "z", "0", " ", "\t", "\n",
	"é", "ß", "€", "中", "😀", "🚀", "́", "é", " ", "\u0085",
}

// randomTokenString builds a valid UTF-8 string of up to maxLen bytes.
func randomTokenString(rng *rand.Rand, maxLen int) string {
	var b strings.Builder
	for b.Len() < maxLen {
		b.WriteString(textTokens[rng.IntN(len(textTokens))])
	}
	return b.String()
}

// randomRawDocument returns a raw byte document with mixed EOL styles, an
// optional BOM and optional arbitrary text tokens. The expected normalised
// document is returned separately, computed by the independent oracle.
func randomRawDocument(rng *rand.Rand) (raw []byte, want string) {
	var b strings.Builder
	bom := rng.IntN(4) == 0
	if bom {
		b.Write([]byte{0xEF, 0xBB, 0xBF})
	}
	parts := rng.IntN(12)
	pool := []string{"\r\n", "\r", "\n"}
	for i := 0; i < parts; i++ {
		if rng.IntN(3) == 0 {
			b.WriteString(pool[rng.IntN(len(pool))])
			continue
		}
		b.WriteString(randomTokenString(rng, 1+rng.IntN(12)))
	}
	raw = []byte(b.String())
	want = string(normalizeInsert(raw))
	if bom {
		want = strings.TrimPrefix(want, "\xEF\xBB\xBF")
	}
	return raw, want
}

// randomInsertBytes produces raw insert text (possibly containing \r\n, lone
// \r or \n) that the caller normalises before handing it to edit.
func randomInsertBytes(rng *rand.Rand) []byte {
	switch rng.IntN(7) {
	case 0:
		return nil
	case 1:
		return []byte("")
	case 2:
		return []byte(randomTokenString(rng, 1+rng.IntN(8)))
	case 3:
		var b strings.Builder
		n := 1 + rng.IntN(4)
		for i := 0; i < n; i++ {
			switch rng.IntN(3) {
			case 0:
				b.WriteString("\r\n")
			case 1:
				b.WriteString("\r")
			default:
				b.WriteString("\n")
			}
			b.WriteString(randomTokenString(rng, rng.IntN(6)))
		}
		return []byte(b.String())
	case 4:
		return []byte(strings.Repeat("é€😀", 1+rng.IntN(10)))
	case 5:
		return []byte(strings.Repeat("\n", 1+rng.IntN(3)) + randomTokenString(rng, 1+rng.IntN(20)))
	default:
		return []byte(randomTokenString(rng, 1+rng.IntN(60)))
	}
}

// pieceBoundaries returns the cumulative byte offsets of piece borders in txt.
func pieceBoundaries(txt *Text) []int {
	pieces := txt.collectPieces()
	out := make([]int, 0, len(pieces)+1)
	pos := 0
	out = append(out, 0)
	for _, p := range pieces {
		pos += int(p.length)
		out = append(out, pos)
	}
	return out
}

// randomSpecs builds 1..3 sorted, non-overlapping edits at rune boundaries.
// It sometimes picks positions from piece borders to exercise leaf and chunk
// boundaries.
func randomSpecs(rng *rand.Rand, txt *Text, doc string) []editSpec {
	bounds := runeBoundaries(doc)
	if rng.IntN(4) == 0 && txt.Len() > 0 {
		pb := pieceBoundaries(txt)
		if len(pb) >= 2 {
			bounds = pb
		}
	}
	nSpecs := 1 + rng.IntN(3)
	cursor := 0
	specs := make([]editSpec, 0, nSpecs)
	for i := 0; i < nSpecs; i++ {
		fromIdx := cursor + rng.IntN(len(bounds)-cursor)
		toIdx := fromIdx + rng.IntN(len(bounds)-fromIdx)
		insert := normalizeInsert(randomInsertBytes(rng))
		specs = append(specs, editSpec{from: bounds[fromIdx], to: bounds[toIdx], insert: insert})
		cursor = toIdx
	}
	return specs
}

// treeStats are the structural measurements read from a published tree.
type treeStats struct {
	height int // leaf = 0
	leaves int
	pieces int
}

// collectTreeStats walks reachable nodes from the root; arena garbage is not
// counted.
func collectTreeStats(txt *Text) treeStats {
	var st treeStats
	v := txt.view()
	var walk func(idx int32, isLeaf bool, level int)
	walk = func(idx int32, isLeaf bool, level int) {
		if isLeaf {
			if level > st.height {
				st.height = level
			}
			st.leaves++
			st.pieces += int(v.leaf(idx).count)
			return
		}
		n := v.internal(idx)
		for i := 0; i < int(n.count); i++ {
			walk(n.child[i].index, n.height == 1, level+1)
		}
	}
	walk(txt.root, txt.rootIsLeaf, 0)
	return st
}

// ceilLog6 returns the smallest k with 6^k >= n.
func ceilLog6(n int) int {
	if n <= 1 {
		return 0
	}
	k := 0
	p := 1
	for p < n {
		p *= 6
		k++
	}
	return k
}

// checkDocOracle verifies every read API against the oracle string. full
// controls exhaustive per-line and per-position checks; sampled checks always
// cover boundaries and random positions.
func checkDocOracle(t testing.TB, txt *Text, oracle string, rng *rand.Rand, full bool) {
	t.Helper()
	checkInvariants(t, txt)
	if got := txt.Bytes(); string(got) != oracle {
		t.Fatalf("Bytes = %q, want %q", got, oracle)
	}
	if txt.Len() != len(oracle) {
		t.Fatalf("Len = %d, want %d", txt.Len(), len(oracle))
	}
	lines := strings.Split(oracle, "\n")
	if txt.LineCount() != len(lines) {
		t.Fatalf("LineCount = %d, want %d", txt.LineCount(), len(lines))
	}
	starts := lineStartsOracle(oracle)
	checkLinesAgainstOracle(t, txt, lines, starts, rng, full)
	if got := chunksString(txt, 0, txt.Len()); got != oracle {
		t.Fatalf("Chunks over document = %q, want %q", got, oracle)
	}
	for c := range txt.Chunks(0, txt.Len()) {
		if c == "" {
			t.Fatal("Chunks yielded an empty chunk")
		}
	}
	checkSlicesAgainstOracle(t, txt, oracle, rng)
	checkPositionsAgainstOracle(t, txt, oracle, lines, starts, rng, full)
}

func checkLinesAgainstOracle(t testing.TB, txt *Text, lines []string, starts []int, rng *rand.Rand, full bool) {
	t.Helper()
	checkLine := func(n int) {
		if got := string(txt.Line(n)); got != lines[n] {
			t.Fatalf("Line(%d) = %q, want %q", n, got, lines[n])
		}
		if got := txt.LineStart(n); got != starts[n] {
			t.Fatalf("LineStart(%d) = %d, want %d", n, got, starts[n])
		}
		if got := string(txt.AppendLine([]byte("p:"), n)); got != "p:"+lines[n] {
			t.Fatalf("AppendLine(%d) = %q, want %q", n, got, "p:"+lines[n])
		}
	}
	if full {
		for n := range lines {
			checkLine(n)
		}
		checkAllLinesIterator(t, txt, lines)
		return
	}
	for _, n := range []int{0, len(lines) - 1, rng.IntN(len(lines))} {
		checkLine(n)
	}
	from := rng.IntN(len(lines))
	to := from + rng.IntN(len(lines)-from+1)
	checkLinesRange(t, txt, lines, from, to)
}

func checkAllLinesIterator(t testing.TB, txt *Text, lines []string) {
	t.Helper()
	count := 0
	for n, content := range txt.Lines(0, txt.LineCount()) {
		if n != count {
			t.Fatalf("Lines yielded number %d, want %d", n, count)
		}
		if content != lines[n] {
			t.Fatalf("Lines[%d] = %q, want %q", n, content, lines[n])
		}
		count++
	}
	if count != len(lines) {
		t.Fatalf("Lines yielded %d lines, want %d", count, len(lines))
	}
}

func checkLinesRange(t testing.TB, txt *Text, lines []string, from, to int) {
	t.Helper()
	n := from
	for line, content := range txt.Lines(from, to) {
		if line != n {
			t.Fatalf("Lines(%d,%d) yielded %d, want %d", from, to, line, n)
		}
		if content != lines[line] {
			t.Fatalf("Lines(%d,%d) line %d = %q, want %q", from, to, line, content, lines[line])
		}
		n++
	}
	if n != to {
		t.Fatalf("Lines(%d,%d) yielded up to %d", from, to, n)
	}
}

func checkSlicesAgainstOracle(t testing.TB, txt *Text, oracle string, rng *rand.Rand) {
	t.Helper()
	bounds := runeBoundaries(oracle)
	checkRange := func(from, to int) {
		want := oracle[from:to]
		if got := string(txt.Slice(from, to)); got != want {
			t.Fatalf("Slice(%d,%d) = %q, want %q", from, to, got, want)
		}
		if got := chunksString(txt, from, to); got != want {
			t.Fatalf("Chunks(%d,%d) = %q, want %q", from, to, got, want)
		}
	}
	checkRange(0, 0)
	checkRange(len(oracle), len(oracle))
	checkRange(0, len(oracle))
	for i := 0; i < 8; i++ {
		a := bounds[rng.IntN(len(bounds))]
		b := bounds[rng.IntN(len(bounds))]
		if a > b {
			a, b = b, a
		}
		checkRange(a, b)
	}
}

func checkPositionsAgainstOracle(t testing.TB, txt *Text, oracle string, lines []string, starts []int, rng *rand.Rand, full bool) {
	t.Helper()
	offsets := runeBoundaries(oracle)
	if !full && len(offsets) > 24 {
		sampled := make([]int, 0, 24)
		sampled = append(sampled, 0, len(oracle))
		for len(sampled) < 24 {
			sampled = append(sampled, offsets[rng.IntN(len(offsets))])
		}
		offsets = sampled
	}
	for _, enc := range []Encoding{EncUTF8, EncUTF16, EncUTF32} {
		for _, off := range offsets {
			want := posOracle(oracle, off, enc)
			got := txt.PositionOf(off, enc)
			if got != want {
				t.Fatalf("PositionOf(%d,%d) = %+v, want %+v", off, enc, got, want)
			}
			if back := txt.OffsetOf(got, enc); back != off {
				t.Fatalf("OffsetOf(PositionOf(%d,%d)) = %d", off, enc, back)
			}
		}
		checkLinePositions(t, txt, lines, starts, enc, full)
	}
}

func checkLinePositions(t testing.TB, txt *Text, lines []string, starts []int, enc Encoding, full bool) {
	t.Helper()
	for n, line := range lines {
		if !full && n != 0 && n != len(lines)-1 && n%7 != 0 {
			continue
		}
		if got := txt.OffsetOf(Position{Line: n, Column: 0}, enc); got != starts[n] {
			t.Fatalf("OffsetOf(line %d col 0 enc %d) = %d, want %d", n, enc, got, starts[n])
		}
		endCol := encodingUnits(line, enc)
		if got := txt.OffsetOf(Position{Line: n, Column: endCol}, enc); got != starts[n]+len(line) {
			t.Fatalf("OffsetOf(line %d end col %d enc %d) = %d, want %d", n, endCol, enc, got, starts[n]+len(line))
		}
	}
}

// snapshotRecord keeps a snapshot to prove it never changes.
type snapshotRecord struct {
	txt     *Text
	data    string
	version uint64
}

func checkSnapshotsUnchanged(t testing.TB, snaps []snapshotRecord) {
	t.Helper()
	for i, s := range snaps {
		if got := string(s.txt.Bytes()); got != s.data {
			t.Fatalf("snapshot %d bytes changed: got %q, want %q", i, got, s.data)
		}
		if s.txt.Len() != len(s.data) {
			t.Fatalf("snapshot %d Len = %d, want %d", i, s.txt.Len(), len(s.data))
		}
		if s.txt.Version() != s.version {
			t.Fatalf("snapshot %d Version = %d, want %d", i, s.txt.Version(), s.version)
		}
	}
}

func TestPropertyRandomDocuments(t *testing.T) {
	for seed := uint64(1); seed <= 25; seed++ {
		rng := pct(seed, seed*7919)
		raw, want := randomRawDocument(rng)
		t.Run("", func(t *testing.T) {
			var txt *Text
			var err error
			if seed%2 == 0 {
				txt, _, err = Load(strings.NewReader(string(raw)), LoadOptions{})
			} else {
				txt, _, err = Load(&chunkReader{data: raw, sizes: []int{1, 3, 2, 5}}, LoadOptions{})
			}
			if err != nil {
				t.Fatalf("Load(%q): %v", raw, err)
			}
			checkDocOracle(t, txt, want, pct(seed, 11), true)
			// NewText runs the same pipeline and drops Format.
			native := NewText(raw)
			checkDocOracle(t, native, want, pct(seed, 12), true)
			// EOLLF Save round-trips exactly for a normalised document.
			var buf bytes.Buffer
			if _, err := Save(&buf, txt, Format{EOL: EOLLF}); err != nil {
				t.Fatalf("Save: %v", err)
			}
			if buf.String() != want {
				t.Fatalf("Save EOLLF = %q, want %q", buf.String(), want)
			}
		})
	}
}

func TestPropertyRandomEdits(t *testing.T) {
	for seed := uint64(1); seed <= 10; seed++ {
		rng := pct(0xED17, seed)
		rawDoc := randomTokenString(rng, 60+rng.IntN(140))
		rawDoc = strings.ReplaceAll(rawDoc, "\r", "")
		base := NewText([]byte(rawDoc))
		cur := base
		oracle := rawDoc
		snaps := []snapshotRecord{{txt: base, data: rawDoc, version: base.Version()}}
		opCount := 120
		for op := 0; op < opCount; op++ {
			var specs []editSpec
			switch {
			case op%37 == 0 && oracle != "":
				specs = []editSpec{{from: 0, to: len(oracle), insert: nil}}
			case op%29 == 0:
				// Consecutive end inserts exercise add-piece coalescing.
				specs = []editSpec{{from: len(oracle), to: len(oracle), insert: normalizeInsert(randomInsertBytes(rng))}}
			case op%23 == 0:
				// Insert at the start and in the middle of a growing document.
				specs = []editSpec{{from: 0, to: 0, insert: []byte("HEAD\n")}}
			default:
				specs = randomSpecs(rng, cur, oracle)
			}
			for _, sp := range specs {
				if bytes.IndexByte(sp.insert, '\r') >= 0 || !utf8.Valid(sp.insert) {
					t.Fatalf("generated raw insert not normalised: %q", sp.insert)
				}
			}
			want := applyOracle(oracle, specs)
			next := cur.edit(specs)
			checkDocOracle(t, next, want, rng, op%10 == 0)
			cur = next
			oracle = want
			snaps = append(snaps, snapshotRecord{txt: cur, data: oracle, version: cur.Version()})
			checkSnapshotsUnchanged(t, snaps)
		}
	}
}

// TestPropertyLargeInsertsAcrossChunks covers inserts larger than one 64 KiB
// chunk, multi-byte runes at chunk borders, deletes to empty and re-inserts.
func TestPropertyLargeInsertsAcrossChunks(t *testing.T) {
	base := NewText([]byte("start\n"))
	oracle := "start\n"
	snaps := make([]snapshotRecord, 0, 5)
	snaps = append(snaps, snapshotRecord{txt: base, data: oracle, version: base.Version()})
	rng := pct(0x1A26, 7)

	// More than two chunks with a multi-byte rune straddling the first 64 KiB
	// boundary. Few newlines keep the sampled line-position checks fast.
	big := strings.Repeat("é", chunkSize/2-1) + "€😀" + strings.Repeat("a", chunkSize/3) + "\nline\n"
	bigNorm := normalizeInsert([]byte(big))
	t0 := base
	t1 := t0.edit([]editSpec{{from: 6, to: 6, insert: bigNorm}})
	oracle = applyOracle(oracle, []editSpec{{from: 6, to: 6, insert: bigNorm}})
	checkDocOracle(t, t1, oracle, rng, false)
	snaps = append(snaps, snapshotRecord{txt: t1, data: oracle, version: t1.Version()})

	// Delete most of the insert, crossing chunk boundaries in the middle.
	mid := 6 + len(bigNorm)/2
	// Snap mid to a rune boundary.
	for mid < len(oracle) && !utf8.RuneStart(oracle[mid]) {
		mid++
	}
	specs := []editSpec{{from: 6, to: mid, insert: []byte("replaced\r\nline\r")}}
	for i := range specs {
		specs[i].insert = normalizeInsert(specs[i].insert)
	}
	t2 := t1.edit(specs)
	oracle = applyOracle(oracle, specs)
	checkDocOracle(t, t2, oracle, rng, false)
	snaps = append(snaps, snapshotRecord{txt: t2, data: oracle, version: t2.Version()})

	// Delete everything, then insert back.
	t3 := t2.edit([]editSpec{{from: 0, to: t2.Len(), insert: nil}})
	oracle = ""
	checkDocOracle(t, t3, oracle, rng, true)
	if t3.Len() != 0 || t3.LineCount() != 1 {
		t.Fatalf("deleted document: len=%d lines=%d", t3.Len(), t3.LineCount())
	}
	snaps = append(snaps, snapshotRecord{txt: t3, data: oracle, version: t3.Version()})
	t4 := t3.edit([]editSpec{{from: 0, to: 0, insert: []byte("back é😀\n")}})
	oracle = "back é😀\n"
	checkDocOracle(t, t4, oracle, rng, true)
	snaps = append(snaps, snapshotRecord{txt: t4, data: oracle, version: t4.Version()})
	checkSnapshotsUnchanged(t, snaps)
}

func TestPropertyConsecutiveInsertsAndLeafBoundaries(t *testing.T) {
	rng := pct(0xC0A1, 42)
	cur := NewText([]byte(strings.Repeat("base\n", 30)))
	oracle := strings.Repeat("base\n", 30)
	snaps := []snapshotRecord{{txt: cur, data: oracle, version: cur.Version()}}
	// 60 consecutive inserts at the end exercise coalescing and add-chunk
	// boundaries.
	for i := 0; i < 60; i++ {
		ins := []byte(randomTokenString(rng, 1+rng.IntN(10)))
		if i%13 == 0 {
			ins = normalizeInsert([]byte("\r\nnext\r"))
		}
		specs := []editSpec{{from: len(oracle), to: len(oracle), insert: ins}}
		cur = cur.edit(specs)
		oracle = applyOracle(oracle, specs)
		checkDocOracle(t, cur, oracle, rng, i%20 == 0)
		snaps = append(snaps, snapshotRecord{txt: cur, data: oracle, version: cur.Version()})
	}
	// Edits exactly on piece boundaries.
	for i := 0; i < 20; i++ {
		pb := pieceBoundaries(cur)
		from := pb[rng.IntN(len(pb))]
		to := pb[rng.IntN(len(pb))]
		if from > to {
			from, to = to, from
		}
		specs := []editSpec{{from: from, to: to, insert: normalizeInsert(randomInsertBytes(rng))}}
		cur = cur.edit(specs)
		oracle = applyOracle(oracle, specs)
		checkDocOracle(t, cur, oracle, rng, true)
		snaps = append(snaps, snapshotRecord{txt: cur, data: oracle, version: cur.Version()})
	}
	checkSnapshotsUnchanged(t, snaps)
}

func TestPropertyTwoAppliesOnOneBase(t *testing.T) {
	rng := pct(0x2BA5E, 9)
	for i := 0; i < 30; i++ {
		raw := randomTokenString(rng, 20+rng.IntN(180))
		raw = strings.ReplaceAll(raw, "\r", "")
		base := NewText([]byte(raw))
		specsA := randomSpecs(rng, base, raw)
		specsB := randomSpecs(rng, base, raw)
		tA := base.edit(specsA)
		tB := base.edit(specsB)
		wantA := applyOracle(raw, specsA)
		wantB := applyOracle(raw, specsB)
		checkDocOracle(t, base, raw, rng, false)
		checkDocOracle(t, tA, wantA, rng, false)
		checkDocOracle(t, tB, wantB, rng, false)
		if tA.Version() == tB.Version() {
			t.Fatalf("two applies on one base got the same version %d", tA.Version())
		}
		if tA.Version() <= base.Version() || tB.Version() <= base.Version() {
			t.Fatalf("branch versions %d,%d not above base %d", tA.Version(), tB.Version(), base.Version())
		}
		if string(base.Bytes()) != raw {
			t.Fatal("base changed by branch applies")
		}
		// Both branches remain editable afterwards.
		tA2 := tA.edit([]editSpec{{from: 0, to: 0, insert: []byte("A")}})
		tB2 := tB.edit([]editSpec{{from: 0, to: 0, insert: []byte("B")}})
		checkDocOracle(t, tA2, "A"+wantA, rng, false)
		checkDocOracle(t, tB2, "B"+wantB, rng, false)
		if string(tA.Bytes()) != wantA || string(tB.Bytes()) != wantB {
			t.Fatal("branch changed by later apply")
		}
	}
}

func TestPropertyCompactLiveSnapshot(t *testing.T) {
	rng := pct(0xC04EA, 3)
	// Node-only compaction: random edits over a small document.
	raw := randomTokenString(rng, 80)
	raw = strings.ReplaceAll(raw, "\r", "")
	cur := NewText([]byte(raw))
	oracle := raw
	snaps := []snapshotRecord{{txt: cur, data: oracle, version: cur.Version()}}
	for i := 0; i < 80; i++ {
		specs := randomSpecs(rng, cur, oracle)
		cur = cur.edit(specs)
		oracle = applyOracle(oracle, specs)
		snaps = append(snaps, snapshotRecord{txt: cur, data: oracle, version: cur.Version()})
	}
	compacted := cur.Compact()
	if compacted.s != cur.s {
		t.Fatal("small garbage triggered byte compaction")
	}
	checkDocOracle(t, compacted, oracle, rng, true)
	if compacted.Version() != cur.Version() {
		t.Fatalf("compact changed version %d -> %d", cur.Version(), compacted.Version())
	}
	checkSnapshotsUnchanged(t, snaps)
	// Compacted snapshot stays editable and old snapshots stay valid.
	next := compacted.edit([]editSpec{{from: 0, to: 0, insert: []byte("Z")}})
	checkDocOracle(t, next, "Z"+oracle, rng, true)
	if next.Version() != cur.Version()+1 {
		t.Fatalf("post-compact edit version %d, want %d", next.Version(), cur.Version()+1)
	}
	checkSnapshotsUnchanged(t, snaps)
	checkDocOracle(t, cur, oracle, rng, true)

	// Byte-compaction path: a large insert deleted down to a live tail. The
	// insert exceeds byteCompactThreshold (1 MiB) so compaction also copies
	// bytes into a fresh store.
	base := NewText(nil)
	bigRaw := []byte(strings.Repeat("xé😀", 200000) + "\nlast\n") // 1.4 MB in add chunks
	bigNorm := normalizeInsert(bigRaw)
	t1 := base.edit([]editSpec{{from: 0, to: 0, insert: bigNorm}})
	checkDocOracle(t, t1, string(bigNorm), rng, false)
	keep := "live\r\ntext é😀\r"
	keepNorm := normalizeInsert([]byte(keep))
	keepStart := len(bigNorm) - len(keepNorm)
	for keepStart > 0 && !utf8.RuneStart(bigNorm[keepStart]) {
		keepStart--
	}
	t2 := t1.edit([]editSpec{{from: 0, to: keepStart, insert: nil}})
	liveOracle := string(bigNorm[keepStart:])
	checkDocOracle(t, t2, liveOracle, rng, true)
	oldSnaps := []snapshotRecord{
		{txt: base, data: "", version: base.Version()},
		{txt: t1, data: string(bigNorm), version: t1.Version()},
		{txt: t2, data: liveOracle, version: t2.Version()},
	}
	c2 := t2.Compact()
	if c2.s == t2.s {
		t.Fatal("expected byte compaction for a deleted large insert")
	}
	if c2.Version() != t2.Version() {
		t.Fatalf("byte compact changed version %d -> %d", t2.Version(), c2.Version())
	}
	checkDocOracle(t, c2, liveOracle, rng, true)
	checkSnapshotsUnchanged(t, oldSnaps)
	if c2.s.lin != t2.s.lin {
		t.Fatal("byte compaction changed the lineage")
	}
	c3 := c2.edit([]editSpec{{from: 0, to: 0, insert: []byte("!")}})
	if c3.Version() != c2.Version()+1 {
		t.Fatalf("post byte-compact version %d, want %d", c3.Version(), c2.Version()+1)
	}
	checkDocOracle(t, c3, "!"+liveOracle, rng, true)
	checkDocOracle(t, t2, liveOracle, rng, true)
}

// TestReturnedSlicesAppendSafe verifies that appending to every slice the
// public Text API returns never changes the document or another snapshot.
func TestReturnedSlicesAppendSafe(t *testing.T) {
	baseDoc := "alpha\nbéta\ncharlie 😀\ndelta\n"
	base := textFromPieces(t, baseDoc, runePieceLens(baseDoc))
	spec := []editSpec{{from: 2, to: 2, insert: []byte("INSERTED\n")}}
	edited := base.edit(spec)
	editedDoc := applyOracle(baseDoc, spec)
	snapshots := []struct {
		name string
		txt  *Text
		want string
	}{
		{"base", base, baseDoc},
		{"edited", edited, editedDoc},
	}
	for _, s := range snapshots {
		propMutateReturned(t, s.txt, s.want)
	}
	// Cross-check both snapshots after every append pass.
	for _, s := range snapshots {
		propMutateReturned(t, s.txt, s.want)
	}
}

// propMutateReturned writes to or appends to every value the public Text API
// returns and verifies the document content stays want.
func propMutateReturned(t *testing.T, txt *Text, want string) {
	t.Helper()
	propMutateStringViews(txt)
	for n := 0; n < txt.LineCount(); n++ {
		_ = append(txt.Line(n), 'Z')
		_ = append(txt.AppendLine(nil, n), 'Z')
	}
	_ = append(txt.Slice(0, txt.Len()), 'Z')
	_ = append(txt.Slice(0, 0), 'Z')
	_ = append(txt.Bytes(), 'Z')
	if got := string(txt.Bytes()); got != want {
		t.Fatalf("document changed after mutating returned data: %q, want %q", got, want)
	}
}

// propMutateStringViews writes to []byte copies of Chunks and Lines views;
// the immutable strings and the document must not change.
func propMutateStringViews(txt *Text) {
	for c := range txt.Chunks(0, txt.Len()) {
		b := []byte(c)
		for i := range b {
			b[i] = 'Z'
		}
	}
	for c := range txt.Chunks(1, txt.Len()-1) {
		b := []byte(c)
		for i := range b {
			b[i] = 'Z'
		}
	}
	for _, content := range txt.Lines(0, txt.LineCount()) {
		b := []byte(content)
		for i := range b {
			b[i] = 'Z'
		}
	}
}

// TestPropertyHeightGate runs long random edit sequences and enforces the ADR
// height gate height <= ceil(log6 N) + 2, where N is the number of reachable
// leaf nodes. Leaves are the unit minimum fill bounds: with 6 children per
// internal node a tree of N leaves has height <= ceil(log6 N); piece count
// would be a looser denominator because pieces >= leaves.
func TestPropertyHeightGate(t *testing.T) {
	seeds, ops := 4, 5000
	if raceEnabled {
		// The race detector runs the per-op tree walk an order of magnitude
		// slower; the full gate runs on the non-race CI legs. Under -race a
		// shorter growth and shrink run still checks the bound.
		seeds, ops = 1, 400
	}
	var total heightGateStats
	for seed := uint64(1); seed <= uint64(seeds); seed++ {
		st := runHeightGateSeed(t, seed, ops)
		if st.maxHeight > total.maxHeight {
			total.maxHeight = st.maxHeight
			total.worstBound = st.worstBound
		}
		total.maxLeaves = maxInt(total.maxLeaves, st.maxLeaves)
		total.maxPieces = maxInt(total.maxPieces, st.maxPieces)
	}
	t.Logf("height gate: max height=%d, max leaves=%d, max pieces=%d (bound at max height %d)",
		total.maxHeight, total.maxLeaves, total.maxPieces, total.worstBound)
}

// heightGateStats tracks the worst tree metrics observed during a seed run.
type heightGateStats struct {
	maxHeight, maxLeaves, maxPieces, worstBound int
}

func runHeightGateSeed(t *testing.T, seed uint64, ops int) heightGateStats {
	t.Helper()
	rng := pct(0x4E16, seed)
	raw := strings.ReplaceAll(randomTokenString(rng, 2000), "\r", "")
	cur := NewText([]byte(raw))
	oracle := raw
	var st heightGateStats
	for op := 0; op < ops; op++ {
		specs := heightGateSpecs(rng, oracle, op < ops/2)
		cur = cur.edit(specs)
		oracle = applyOracle(oracle, specs)
		if op%10 == 0 {
			if string(cur.Bytes()) != oracle {
				t.Fatalf("seed %d op %d: content diverged", seed, op)
			}
			checkInvariants(t, cur)
		}
		ts := collectTreeStats(cur)
		bound := ceilLog6(ts.leaves) + 2
		if ts.height > bound {
			t.Fatalf("seed %d op %d: height %d > ceil(log6 %d)+2 = %d (pieces %d)",
				seed, op, ts.height, ts.leaves, bound, ts.pieces)
		}
		if ts.height > st.maxHeight {
			st.maxHeight = ts.height
			st.worstBound = bound
		}
		st.maxLeaves = maxInt(st.maxLeaves, ts.leaves)
		st.maxPieces = maxInt(st.maxPieces, ts.pieces)
		if op%500 == 0 {
			checkDocOracle(t, cur, oracle, rng, false)
		}
	}
	checkHeightGateEnd(t, seed, cur, oracle, rng)
	return st
}

func checkHeightGateEnd(t *testing.T, seed uint64, cur *Text, oracle string, rng *rand.Rand) {
	t.Helper()
	checkDocOracle(t, cur, oracle, rng, true)
	st := collectTreeStats(cur)
	t.Logf("seed %d: final height=%d leaves=%d pieces=%d bound=%d", seed, st.height, st.leaves, st.pieces, ceilLog6(st.leaves)+2)
	// Compaction always restores a packed tree.
	packed := cur.Compact()
	checkDocOracle(t, packed, oracle, rng, true)
	pst := collectTreeStats(packed)
	packedBound := int(math.Ceil(math.Log(float64(maxInt(pst.leaves, 1)))/math.Log(12))) + 1
	if pst.height > packedBound {
		t.Fatalf("seed %d: compacted height %d > packed bound %d (leaves %d)", seed, pst.height, packedBound, pst.leaves)
	}
}

// heightGateSpecs builds an edit for the long height-gate run. The growth
// phase mostly inserts to build breadth and depth; the shrink phase mostly
// deletes to create underfull seams and root collapse. The document stays
// bounded so every step's invariant check remains affordable.
func heightGateSpecs(rng *rand.Rand, oracle string, grow bool) []editSpec {
	bounds := runeBoundaries(oracle)
	n := len(oracle)
	insertAt := func() editSpec {
		pos := bounds[rng.IntN(len(bounds))]
		return editSpec{from: pos, to: pos, insert: normalizeInsert(randomInsertBytes(rng))}
	}
	sortedRange := func() (int, int) {
		a := bounds[rng.IntN(len(bounds))]
		b := bounds[rng.IntN(len(bounds))]
		if a > b {
			a, b = b, a
		}
		return a, b
	}
	deleteRange := func() editSpec {
		a, b := sortedRange()
		return editSpec{from: a, to: b, insert: nil}
	}
	// Large deletes (up to 80% of the document) exercise multi-leaf seam
	// repair and root collapse.
	bigDelete := func() editSpec {
		if n == 0 {
			return editSpec{}
		}
		span := int(float64(n) * (0.2 + 0.6*rng.Float64()))
		start := bounds[rng.IntN(len(bounds))]
		end := start + span
		if end >= n {
			return editSpec{from: 0, to: n, insert: nil}
		}
		for end < n && !utf8.RuneStart(oracle[end]) {
			end++
		}
		return editSpec{from: start, to: end, insert: nil}
	}
	if n > 200<<10 {
		return []editSpec{bigDelete()}
	}
	if n < 1000 {
		return []editSpec{insertAt()}
	}
	if grow {
		switch rng.IntN(20) {
		case 0:
			// Consecutive end inserts exercise coalescing and add chunks.
			return []editSpec{{from: n, to: n, insert: normalizeInsert(randomInsertBytes(rng))}}
		case 1:
			a := bounds[rng.IntN(len(bounds))]
			insert := normalizeInsert([]byte(strings.Repeat("abc\n", 1+rng.IntN(40)) + randomTokenString(rng, 1+rng.IntN(40))))
			return []editSpec{{from: a, to: a, insert: insert}}
		default:
			// Fragmentation with a multi-byte insert.
			return []editSpec{insertAt()}
		}
	}
	switch rng.IntN(10) {
	case 0, 1, 2, 3:
		return []editSpec{deleteRange()}
	case 4, 5:
		return []editSpec{bigDelete()}
	case 6, 7:
		return []editSpec{insertAt()}
	case 8:
		sp := deleteRange()
		sp.insert = normalizeInsert(randomInsertBytes(rng))
		return []editSpec{sp}
	default:
		return []editSpec{{from: n, to: n, insert: normalizeInsert(randomInsertBytes(rng))}}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
