package document

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

const (
	// benchLineCount is the line count of the ADR's 1M-line benchmark
	// document. Each line is the 12-byte payload below plus a newline.
	benchLineCount = 1_000_000
	benchLineText  = "0123456789ab\n"
	// benchFragEdits fragments the loaded document with 20,000 single-point
	// inserts spread evenly across it, producing ~40,000 pieces (average piece
	// about 25 lines, well below one 64 KiB chunk).
	benchFragEdits = 20_000
)

var (
	fragOnce     sync.Once
	fragDoc      *Text
	errFrag      error
	benchTextOut *Text
	benchIntOut  int
)

// fragmented1MDoc builds the fragmented 1M-line document used by the ADR
// benchmark and timing gates: 1,000,000 lines loaded through Load and then
// fragmented by benchFragEdits inserts at evenly spaced byte offsets. The
// fixture is ASCII, so every byte offset is a rune boundary.
func fragmented1MDoc() (*Text, error) {
	fragOnce.Do(func() {
		var sb strings.Builder
		sb.Grow(benchLineCount * len(benchLineText))
		for range benchLineCount {
			sb.WriteString(benchLineText)
		}
		txt, _, err := Load(strings.NewReader(sb.String()), LoadOptions{})
		if err != nil {
			errFrag = err
			return
		}
		baseLen := txt.Len()
		specs := make([]editSpec, 0, benchFragEdits)
		for i := 0; i < benchFragEdits; i++ {
			pos := int(int64(i) * int64(baseLen) / int64(benchFragEdits))
			if pos >= baseLen {
				pos = baseLen - 1
			}
			specs = append(specs, editSpec{from: pos, to: pos, insert: []byte("frag")})
		}
		// One multi-spec edit (a ChangeSet-style bulk apply) fragments the
		// whole document in one left-to-right pass.
		txt = txt.edit(specs)
		fragDoc = txt
	})
	return fragDoc, errFrag
}

// insertOffsets returns n evenly spaced byte offsets inside txt.
func insertOffsets(txt *Text, n int) []int {
	length := txt.Len()
	out := make([]int, n)
	for i := range out {
		pos := int(int64(i) * int64(length) / int64(n))
		if pos >= length {
			pos = length - 1
		}
		out[i] = pos
	}
	return out
}

// lookupLines returns n line numbers spread across the document.
func lookupLines(txt *Text, n int) []int {
	lines := txt.LineCount()
	out := make([]int, n)
	for i := range out {
		out[i] = int((int64(i) * 104729) % int64(lines))
	}
	return out
}

// BenchmarkInsert1M_Fragmented measures the mean single insert on the
// fragmented 1M-line document (ADR-001 v2.2 Validation Criteria).
func BenchmarkInsert1M_Fragmented(b *testing.B) {
	txt, err := fragmented1MDoc()
	if err != nil {
		b.Fatal(err)
	}
	positions := insertOffsets(txt, 1024)
	insert := []byte("x")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pos := positions[i&1023]
		benchTextOut = txt.edit([]editSpec{{from: pos, to: pos, insert: insert}})
	}
}

// BenchmarkLineLookup1M measures LineStart on the fragmented 1M-line document
// (ADR-001 v2.2 Validation Criteria).
func BenchmarkLineLookup1M(b *testing.B) {
	txt, err := fragmented1MDoc()
	if err != nil {
		b.Fatal(err)
	}
	lines := lookupLines(txt, 4096)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchIntOut = txt.LineStart(lines[i&4095])
	}
}

var (
	cm6BenchOnce sync.Once
	cm6BenchDoc  *Text
	cm6BenchSet  *ChangeSet
	benchSetOut  *ChangeSet
)

// changeSetBenchFixture builds a 1 MiB ASCII document and a single-edit
// ChangeSet replacing 16 bytes in the middle of it.
func changeSetBenchFixture() (*Text, *ChangeSet) {
	cm6BenchOnce.Do(func() {
		data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
		cm6BenchDoc = NewText(data)
		mid := cm6BenchDoc.Len() / 2
		cm6BenchSet = NewChangeSet(cm6BenchDoc, ChangeSpec{
			From: mid, To: mid + 16, Insert: []byte("REPLACEMENT"),
		})
	})
	return cm6BenchDoc, cm6BenchSet
}

// mapPosTarget is one sampled MapPos call: position and assoc.
type mapPosTarget struct {
	pos   int
	assoc int
}

// makeMapPosTargets samples 1024 positions covering before, inside and after
// the single edit of cs, alternating both assoc signs.
func makeMapPosTargets(cs *ChangeSet) []mapPosTarget {
	length := cs.Len()
	from, to := 0, 0
	for ch := range cs.Changes(false) {
		from, to = ch.FromA, ch.ToA
		break
	}
	const count = 1024
	targets := make([]mapPosTarget, count)
	for i := range targets {
		var pos int
		switch i & 3 {
		case 0:
			pos = from * i / count
		case 1:
			pos = from + (to-from)*i/count
		case 2:
			pos = to + (length-to)*i/count
		default:
			pos = length * i / count
		}
		assoc := -1
		if i&1 == 1 {
			assoc = 1
		}
		targets[i] = mapPosTarget{pos: pos, assoc: assoc}
	}
	return targets
}

// BenchmarkMapPos measures ChangeDesc.MapPos on a single-edit ChangeSet
// (ADR-001 v2.2 Validation Criteria: < 100 ns).
func BenchmarkMapPos(b *testing.B) {
	_, cs := changeSetBenchFixture()
	targets := makeMapPosTargets(cs)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := targets[i&1023]
		benchIntOut = cs.MapPos(t.pos, t.assoc)
	}
}

// BenchmarkInvert measures ChangeSet.Invert on a single-edit ChangeSet
// (ADR-001 v2.2 Validation Criteria: < 1 us).
func BenchmarkInvert(b *testing.B) {
	doc, cs := changeSetBenchFixture()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSetOut = cs.Invert(doc)
	}
}
