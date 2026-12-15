package document

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func lineStartsOracle(doc string) []int {
	starts := []int{0}
	for i := 0; i < len(doc); i++ {
		if doc[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func posOracle(doc string, off int, enc Encoding) Position {
	prefix := doc[:off]
	line := strings.Count(prefix, "\n")
	start := strings.LastIndexByte(prefix, '\n') + 1
	part := doc[start:off]
	var col int
	switch enc {
	case EncUTF8:
		col = len(part)
	case EncUTF16:
		for _, r := range part {
			if r >= 0x10000 {
				col += 2
			} else {
				col++
			}
		}
	case EncUTF32:
		col = utf8.RuneCountInString(part)
	}
	return Position{Line: line, Column: col}
}

func pieceLensByRunes(s string, step int) []int {
	var lens []int
	count := 0
	cur := 0
	for _, r := range s {
		n := utf8.RuneLen(r)
		cur += n
		count++
		if count == step {
			lens = append(lens, cur)
			cur = 0
			count = 0
		}
	}
	if cur > 0 {
		lens = append(lens, cur)
	}
	return lens
}

func TestTextBasics(t *testing.T) {
	docs := []string{"", "a", "a\n", "a\nb", "line0\nline1\n", "é€😀\nfoo"}
	for _, doc := range docs {
		t.Run(strings.ReplaceAll(doc, "\n", "\\n"), func(t *testing.T) {
			txt := NewText([]byte(doc))
			checkInvariants(t, txt)
			if txt.Len() != len(doc) {
				t.Fatalf("Len %d, want %d", txt.Len(), len(doc))
			}
			equalBytes(t, txt.Bytes(), doc)
			checkTextLineAccess(t, txt, doc)
			checkTextLinesIterator(t, txt, doc)
			checkTextRanges(t, txt, doc)
			checkTextPositions(t, txt, doc)
		})
	}
}

func checkTextLineAccess(t *testing.T, txt *Text, doc string) {
	t.Helper()
	lines := strings.Split(doc, "\n")
	if txt.LineCount() != len(lines) {
		t.Fatalf("LineCount %d, want %d", txt.LineCount(), len(lines))
	}
	starts := lineStartsOracle(doc)
	for n, wantLine := range lines {
		if got := txt.LineStart(n); got != starts[n] {
			t.Fatalf("LineStart(%d) = %d, want %d", n, got, starts[n])
		}
		lb := txt.Line(n)
		if string(lb) != wantLine {
			t.Fatalf("Line(%d) = %q, want %q", n, lb, wantLine)
		}
		if len(lb) > 0 {
			lb[0] ^= 0xFF
			equalBytes(t, txt.Bytes(), doc)
		}
		got := txt.AppendLine([]byte("pre:"), n)
		if string(got) != "pre:"+wantLine {
			t.Fatalf("AppendLine(%d) = %q", n, got)
		}
	}
}

func checkTextLinesIterator(t *testing.T, txt *Text, doc string) {
	t.Helper()
	lines := strings.Split(doc, "\n")
	var gotLines []string
	var gotNums []int
	for i, l := range txt.Lines(0, txt.LineCount()) {
		gotNums = append(gotNums, i)
		gotLines = append(gotLines, string(l))
	}
	if len(gotLines) != len(lines) {
		t.Fatalf("Lines yielded %d, want %d", len(gotLines), len(lines))
	}
	for i := range lines {
		if gotNums[i] != i || gotLines[i] != lines[i] {
			t.Fatalf("Lines[%d] = (%d,%q), want (%d,%q)", i, gotNums[i], gotLines[i], i, lines[i])
		}
	}
}

func checkTextRanges(t *testing.T, txt *Text, doc string) {
	t.Helper()
	bounds := runeBoundaries(doc)
	for _, from := range bounds {
		for _, to := range bounds {
			if to >= from {
				checkTextRange(t, txt, doc, from, to)
			}
		}
	}
}

func checkTextRange(t *testing.T, txt *Text, doc string, from, to int) {
	t.Helper()
	sl := txt.Slice(from, to)
	if string(sl) != doc[from:to] {
		t.Fatalf("Slice(%d,%d) = %q, want %q", from, to, sl, doc[from:to])
	}
	if len(sl) > 0 {
		sl[0] ^= 0xFF
		equalBytes(t, txt.Bytes(), doc)
	}
	var builder strings.Builder
	chunks := 0
	for c := range txt.Chunks(from, to) {
		if len(c) == 0 {
			t.Fatalf("Chunks(%d,%d) yielded empty chunk", from, to)
		}
		if cap(c) != len(c) {
			t.Fatalf("Chunks(%d,%d) chunk cap %d != len %d", from, to, cap(c), len(c))
		}
		chunks++
		builder.Write(c)
	}
	if builder.String() != doc[from:to] {
		t.Fatalf("Chunks(%d,%d) = %q, want %q", from, to, builder.String(), doc[from:to])
	}
	if from == to && chunks != 0 {
		t.Fatalf("Chunks(%d,%d) yielded %d chunks", from, to, chunks)
	}
}

func checkTextPositions(t *testing.T, txt *Text, doc string) {
	t.Helper()
	bounds := runeBoundaries(doc)
	for _, enc := range []Encoding{EncUTF8, EncUTF16, EncUTF32} {
		for _, off := range bounds {
			pos := txt.PositionOf(off, enc)
			if want := posOracle(doc, off, enc); pos != want {
				t.Fatalf("PositionOf(%d,%d) = %+v, want %+v", off, enc, pos, want)
			}
			if back := txt.OffsetOf(pos, enc); back != off {
				t.Fatalf("OffsetOf(%+v,%d) = %d, want %d", pos, enc, back, off)
			}
		}
	}
}

func TestTextAppendDoesNotTouchSharedChunk(t *testing.T) {
	txt := NewText([]byte("abcdef"))
	chunks := 0
	for c := range txt.Chunks(0, txt.Len()) {
		chunks++
		if cap(c) != len(c) {
			t.Fatalf("chunk cap %d != len %d", cap(c), len(c))
		}
		_ = append(c, 'Z')
	}
	if chunks == 0 {
		t.Fatal("no chunks yielded")
	}
	equalBytes(t, txt.Bytes(), "abcdef")
}

func TestTextMultiPieceLines(t *testing.T) {
	doc := "alpha\nbeta gamma\ndelta\n\nepsilon é€😀"
	lens := pieceLensByRunes(doc, 2)
	if len(lens) < 5 {
		t.Fatalf("expected many pieces, got %d", len(lens))
	}
	txt := textFromPieces(t, doc, lens)
	lines := strings.Split(doc, "\n")
	starts := lineStartsOracle(doc)
	for n, want := range lines {
		if got := string(txt.Line(n)); got != want {
			t.Fatalf("Line(%d)=%q want %q", n, got, want)
		}
		if got := string(txt.AppendLine(nil, n)); got != want {
			t.Fatalf("AppendLine(%d)=%q want %q", n, got, want)
		}
		if got := txt.LineStart(n); got != starts[n] {
			t.Fatalf("LineStart(%d)=%d want %d", n, got, starts[n])
		}
	}
	var got []string
	for _, l := range txt.Lines(0, txt.LineCount()) {
		got = append(got, string(l))
	}
	if strings.Join(got, "|") != strings.Join(lines, "|") {
		t.Fatalf("Lines = %q, want %q", got, lines)
	}
	// Multi-piece line content is joined from several pieces and copied.
	if string(txt.Line(1)) != "beta gamma" {
		t.Fatalf("Line(1)=%q", txt.Line(1))
	}
	for _, enc := range []Encoding{EncUTF8, EncUTF16, EncUTF32} {
		for _, off := range runeBoundaries(doc) {
			pos := txt.PositionOf(off, enc)
			if pos != posOracle(doc, off, enc) {
				t.Fatalf("PositionOf(%d,%d)=%+v want %+v", off, enc, pos, posOracle(doc, off, enc))
			}
			if txt.OffsetOf(pos, enc) != off {
				t.Fatalf("roundtrip failed at %d enc %d", off, enc)
			}
		}
	}
	equalBytes(t, txt.Bytes(), doc)
}

func TestTextLinesAndChunksEarlyStop(t *testing.T) {
	txt := textFromPieces(t, "l0\nl1\nl2\nl3\n", []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1})
	count := 0
	for line, content := range txt.Lines(0, txt.LineCount()) {
		if count == 0 && (line != 0 || string(content) != "l0") {
			t.Fatalf("first line (%d,%q)", line, content)
		}
		count++
		if count == 2 {
			break
		}
	}
	if count != 2 {
		t.Fatalf("Lines early stop yielded %d", count)
	}
	chunkCount := 0
	for range txt.Chunks(0, txt.Len()) {
		chunkCount++
		break
	}
	if chunkCount != 1 {
		t.Fatalf("Chunks early stop yielded %d", chunkCount)
	}
	if got := txt.Lines(txt.LineCount(), txt.LineCount()); got != nil {
		for range got {
			t.Fatal("empty line range yielded content")
		}
	}
	for range txt.Lines(2, 2) {
		t.Fatal("empty line range yielded content")
	}
}

func TestTextLineRanges(t *testing.T) {
	txt := NewText([]byte("a\nb\nc"))
	for from := 0; from <= txt.LineCount(); from++ {
		for to := from; to <= txt.LineCount(); to++ {
			var got []string
			var nums []int
			for n, l := range txt.Lines(from, to) {
				nums = append(nums, n)
				got = append(got, string(l))
			}
			wantCount := to - from
			if len(got) != wantCount {
				t.Fatalf("Lines(%d,%d) yielded %d, want %d", from, to, len(got), wantCount)
			}
			for i := range got {
				if nums[i] != from+i {
					t.Fatalf("Lines(%d,%d) number %d, want %d", from, to, nums[i], from+i)
				}
			}
		}
	}
}

func TestTextPositionEncodings(t *testing.T) {
	emoji := NewText([]byte("😀"))
	checkEmojiEncodingTable(t, emoji)
	checkEmojiPanics(t, emoji)
	checkTrailingAndEmptyPositions(t)
}

func checkEmojiEncodingTable(t *testing.T, emoji *Text) {
	t.Helper()
	tests := []struct {
		enc Encoding
		col int
		off int
	}{
		{EncUTF8, 4, 4},
		{EncUTF16, 2, 4},
		{EncUTF32, 1, 4},
	}
	for _, tt := range tests {
		if got := emoji.PositionOf(tt.off, tt.enc); got != (Position{0, tt.col}) {
			t.Fatalf("PositionOf(%d,%d)=%+v, want col %d", tt.off, tt.enc, got, tt.col)
		}
		if got := emoji.OffsetOf(Position{0, tt.col}, tt.enc); got != tt.off {
			t.Fatalf("OffsetOf(%d,%d)=%d, want %d", tt.col, tt.enc, got, tt.off)
		}
	}
	if got := emoji.OffsetOf(Position{0, 0}, EncUTF16); got != 0 {
		t.Fatalf("OffsetOf(0,0)=%d", got)
	}
}

func checkEmojiPanics(t *testing.T, emoji *Text) {
	t.Helper()
	for _, enc := range []Encoding{EncUTF8, EncUTF16} {
		assertPanics(t, "mid-rune column", func() { emoji.OffsetOf(Position{0, 1}, enc) })
	}
	for _, off := range []int{1, 2, 3} {
		assertPanics(t, "mid-rune offset", func() { emoji.PositionOf(off, EncUTF8) })
	}
	for _, enc := range []Encoding{EncUTF8, EncUTF16, EncUTF32} {
		assertPanics(t, "column past line end", func() { emoji.OffsetOf(Position{0, 5}, enc) })
	}
}

func checkTrailingAndEmptyPositions(t *testing.T) {
	t.Helper()
	txt := NewText([]byte("a\n"))
	if got := txt.PositionOf(2, EncUTF8); got != (Position{1, 0}) {
		t.Fatalf("trailing newline position %+v", got)
	}
	if got := txt.OffsetOf(Position{1, 0}, EncUTF8); got != 2 {
		t.Fatalf("trailing newline offset %d", got)
	}
	if got := string(txt.Line(1)); got != "" {
		t.Fatalf("last empty line %q", got)
	}
	empty := NewText(nil)
	for _, enc := range []Encoding{EncUTF8, EncUTF16, EncUTF32} {
		if got := empty.PositionOf(0, enc); got != (Position{}) {
			t.Fatalf("empty PositionOf %+v", got)
		}
		if got := empty.OffsetOf(Position{}, enc); got != 0 {
			t.Fatalf("empty OffsetOf %d", got)
		}
	}
	if empty.LineCount() != 1 || empty.LineStart(0) != 0 || len(empty.Line(0)) != 0 {
		t.Fatal("empty document line access")
	}
}

func encodingUnits(s string, enc Encoding) int {
	switch enc {
	case EncUTF8:
		return len(s)
	case EncUTF16:
		units := 0
		for _, r := range s {
			if r >= 0x10000 {
				units += 2
			} else {
				units++
			}
		}
		return units
	case EncUTF32:
		return utf8.RuneCountInString(s)
	default:
		panic("unexpected encoding")
	}
}

func TestTextLinePositionAllColumns(t *testing.T) {
	doc := "aé\n€😀b\n\nlast"
	txt := NewText([]byte(doc))
	lines := strings.Split(doc, "\n")
	starts := lineStartsOracle(doc)
	encs := []Encoding{EncUTF8, EncUTF16, EncUTF32}
	for li, line := range lines {
		for _, rel := range runeBoundaries(line) {
			for _, enc := range encs {
				col := encodingUnits(line[:rel], enc)
				got := txt.OffsetOf(Position{Line: li, Column: col}, enc)
				if want := starts[li] + rel; got != want {
					t.Fatalf("OffsetOf(line %d col %d enc %d)=%d, want %d", li, col, enc, got, want)
				}
			}
		}
	}
}

func TestTextPanics(t *testing.T) {
	txt := NewText([]byte("aé\nb"))
	doc := "aé\nb"
	mid := 2 // second byte of 'é'
	if utf8.RuneStart(doc[mid]) {
		t.Fatal("test expects mid-rune offset")
	}
	tests := []struct {
		name string
		fn   func()
	}{
		{"Line negative", func() { txt.Line(-1) }},
		{"Line past end", func() { txt.Line(txt.LineCount()) }},
		{"LineStart negative", func() { txt.LineStart(-1) }},
		{"LineStart past end", func() { txt.LineStart(txt.LineCount()) }},
		{"AppendLine bad", func() { txt.AppendLine(nil, 99) }},
		{"Slice negative", func() { txt.Slice(-1, 1) }},
		{"Slice to past end", func() { txt.Slice(0, txt.Len()+1) }},
		{"Slice reversed", func() { txt.Slice(3, 1) }},
		{"Slice mid-rune from", func() { txt.Slice(mid, txt.Len()) }},
		{"Slice mid-rune to", func() { txt.Slice(0, mid) }},
		{"Chunks negative", func() { txt.Chunks(-1, 1) }},
		{"Chunks reversed", func() { txt.Chunks(3, 1) }},
		{"Chunks past end", func() { txt.Chunks(0, txt.Len()+1) }},
		{"Chunks mid-rune", func() { txt.Chunks(mid, txt.Len()) }},
		{"Lines negative from", func() { txt.Lines(-1, 1) }},
		{"Lines to past end", func() { txt.Lines(0, txt.LineCount()+1) }},
		{"Lines reversed", func() { txt.Lines(1, 0) }},
		{"PositionOf negative", func() { txt.PositionOf(-1, EncUTF8) }},
		{"PositionOf past end", func() { txt.PositionOf(txt.Len()+1, EncUTF8) }},
		{"PositionOf mid-rune", func() { txt.PositionOf(mid, EncUTF8) }},
		{"PositionOf bad encoding", func() { txt.PositionOf(0, Encoding(7)) }},
		{"OffsetOf bad line", func() { txt.OffsetOf(Position{Line: 99}, EncUTF8) }},
		{"OffsetOf negative line", func() { txt.OffsetOf(Position{Line: -1}, EncUTF8) }},
		{"OffsetOf negative column", func() { txt.OffsetOf(Position{Line: 0, Column: -1}, EncUTF8) }},
		{"OffsetOf bad encoding", func() { txt.OffsetOf(Position{}, Encoding(7)) }},
		{"OffsetOf mid rune UTF8", func() { txt.OffsetOf(Position{Line: 0, Column: 2}, EncUTF8) }},
		{"OffsetOf column past line", func() { txt.OffsetOf(Position{Line: 0, Column: 50}, EncUTF8) }},
		{"OffsetOf column past line utf16", func() { txt.OffsetOf(Position{Line: 0, Column: 50}, EncUTF16) }},
		{"OffsetOf column past line utf32", func() { txt.OffsetOf(Position{Line: 0, Column: 50}, EncUTF32) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s did not panic", tt.name)
				}
			}()
			tt.fn()
		})
	}
}

func TestAppendLineZeroAlloc(t *testing.T) {
	small := NewText([]byte("hello\nworld\n"))
	dst := make([]byte, 0, 64)
	_ = small.AppendLine(dst[:0], 1)
	allocs := testing.AllocsPerRun(100, func() {
		dst = small.AppendLine(dst[:0], 1)
	})
	if allocs != 0 {
		t.Fatalf("small AppendLine allocs = %v, want 0", allocs)
	}
	if string(dst) != "world" {
		t.Fatalf("AppendLine content %q", dst)
	}

	doc := strings.Repeat("alpha\nbeta\n", 30)
	lens := pieceLensByRunes(doc, 1)
	big := textFromPieces(t, doc, lens)
	if big.rootIsLeaf {
		t.Fatal("expected multi-level tree")
	}
	_ = big.AppendLine(dst[:0], 31)
	allocs = testing.AllocsPerRun(100, func() {
		dst = big.AppendLine(dst[:0], 31)
	})
	if allocs != 0 {
		t.Fatalf("multi-level AppendLine allocs = %v, want 0", allocs)
	}
	if string(dst) != "beta" {
		t.Fatalf("AppendLine content %q", dst)
	}
}

func TestTextVersionsAndSnapshots(t *testing.T) {
	t0 := NewText([]byte("hello\nworld"))
	if t0.Version() != 1 {
		t.Fatalf("t0 version %d", t0.Version())
	}
	t1 := t0.edit([]editSpec{{from: 5, to: 5, insert: []byte(",")}})
	t2 := t0.edit([]editSpec{{from: 5, to: 5, insert: []byte("!")}})
	if t1.Version() != 2 || t2.Version() != 3 {
		t.Fatalf("branch versions %d %d, want 2 3", t1.Version(), t2.Version())
	}
	t3 := t1.edit([]editSpec{{from: t1.Len(), to: t1.Len(), insert: []byte("\nend")}})
	if t3.Version() != 4 {
		t.Fatalf("t3 version %d, want 4", t3.Version())
	}
	equalBytes(t, t0.Bytes(), "hello\nworld")
	equalBytes(t, t1.Bytes(), "hello,\nworld")
	equalBytes(t, t2.Bytes(), "hello!\nworld")
	equalBytes(t, t3.Bytes(), "hello,\nworld\nend")
	if string(t0.Line(0)) != "hello" || string(t1.Line(0)) != "hello," {
		t.Fatal("old snapshot lines changed")
	}
	if t0.PositionOf(6, EncUTF8) != (Position{1, 0}) {
		t.Fatalf("old snapshot position %+v", t0.PositionOf(6, EncUTF8))
	}
}

func TestCompactNodeOnly(t *testing.T) {
	doc := strings.Repeat("abcdefghij\n", 15)
	base := textFromPieces(t, doc, repeatLens(len(doc), 1))
	if base.rootIsLeaf {
		t.Fatal("expected multi-level tree")
	}
	oldBytes := base.Bytes()
	oldVersion := base.Version()
	oldArena := base.a
	oldStore := base.s
	c := base.Compact()
	checkInvariants(t, c)
	if c.Version() != oldVersion {
		t.Fatalf("compact changed version %d -> %d", oldVersion, c.Version())
	}
	if c.a == oldArena {
		t.Fatal("node compaction reused the arena")
	}
	if c.s != oldStore {
		t.Fatal("node-only compaction replaced the store")
	}
	equalBytes(t, c.Bytes(), string(oldBytes))
	equalBytes(t, base.Bytes(), string(oldBytes))
	// Packed tree: ceil(165/12)=14 leaves in the fresh arena.
	if c.a.nLeaves != 14 {
		t.Fatalf("fresh arena leaves %d, want 14", c.a.nLeaves)
	}
	// Old Text stays readable and lineage continues.
	if string(base.Line(1)) != "abcdefghij" {
		t.Fatal("old snapshot degraded")
	}
	c2 := c.edit([]editSpec{{from: 0, to: 0, insert: []byte("X")}})
	b2 := base.edit([]editSpec{{from: 0, to: 0, insert: []byte("Y")}})
	if c2.Version() != oldVersion+1 || b2.Version() != oldVersion+2 {
		t.Fatalf("post-compact versions %d %d, want %d %d", c2.Version(), b2.Version(), oldVersion+1, oldVersion+2)
	}
	equalBytes(t, c2.Bytes(), "X"+string(oldBytes))
	equalBytes(t, b2.Bytes(), "Y"+string(oldBytes))
	equalBytes(t, c.Bytes(), string(oldBytes))
}

func repeatLens(total, each int) []int {
	lens := make([]int, 0, total/each)
	for i := 0; i < total; i += each {
		lens = append(lens, each)
	}
	return lens
}

func TestCompactEmptyNodeOnly(t *testing.T) {
	base := NewText(nil)
	edited := base.edit([]editSpec{{from: 0, to: 0, insert: []byte("abc")}})
	empty := edited.edit([]editSpec{{from: 0, to: 3, insert: nil}})
	c := empty.Compact()
	checkInvariants(t, c)
	if c.Len() != 0 || c.LineCount() != 1 {
		t.Fatalf("compacted empty doc len=%d lines=%d", c.Len(), c.LineCount())
	}
	if c.Version() != empty.Version() {
		t.Fatalf("version changed %d -> %d", empty.Version(), c.Version())
	}
	if c.s != empty.s {
		t.Fatal("small garbage must not trigger byte compaction")
	}
}

func TestCompactByteThreshold(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+(1<<16))
	t0 := NewText(nil)
	t1 := t0.edit([]editSpec{{from: 0, to: 0, insert: []byte(big)}})
	if t1.Len() != len(big) {
		t.Fatalf("inserted len %d, want %d", t1.Len(), len(big))
	}
	t2 := t1.edit([]editSpec{{from: 0, to: len(big), insert: []byte("live")}})
	checkInvariants(t, t2)
	equalBytes(t, t2.Bytes(), "live")
	oldStore := t2.s
	oldArena := t2.a
	version := t2.Version()
	c := t2.Compact()
	checkInvariants(t, c)
	if c.Version() != version {
		t.Fatalf("compact changed version %d -> %d", version, c.Version())
	}
	if c.s == oldStore {
		t.Fatal("expected byte compaction to create a fresh store")
	}
	if c.a == oldArena {
		t.Fatal("expected fresh arena on compact")
	}
	if len(c.s.chunks) != 1 || c.s.origChunks != 1 || c.s.addChunk != -1 || c.s.used != 0 {
		t.Fatalf("compacted store state: chunks=%d orig=%d addChunk=%d used=%d",
			len(c.s.chunks), c.s.origChunks, c.s.addChunk, c.s.used)
	}
	if c.s.lin != oldStore.lin {
		t.Fatal("byte compaction did not keep the lineage")
	}
	equalBytes(t, c.Bytes(), "live")
	equalBytes(t, t2.Bytes(), "live")
	if t1.Len() != len(big) || t0.Len() != 0 {
		t.Fatal("old snapshots corrupted")
	}
	c2 := c.edit([]editSpec{{from: 4, to: 4, insert: []byte("!")}})
	t2b := t2.edit([]editSpec{{from: 4, to: 4, insert: []byte("?")}})
	if c2.Version() != version+1 || t2b.Version() != version+2 {
		t.Fatalf("post byte-compact versions %d %d", c2.Version(), t2b.Version())
	}
	equalBytes(t, c2.Bytes(), "live!")
	equalBytes(t, t2b.Bytes(), "live?")
	equalBytes(t, t2.Bytes(), "live")
	// A second compact without garbage stays node-only.
	c3 := c.Compact()
	if c3.s != c.s {
		t.Fatal("clean compact replaced the store")
	}
	if c3.Version() != c.Version() {
		t.Fatal("clean compact changed version")
	}
}

func TestCompactByteThresholdRuneBoundary(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+(1<<16))
	live := strings.Repeat("a", chunkSize-1) + "é" + "tail"
	t0 := NewText(nil)
	t1 := t0.edit([]editSpec{{from: 0, to: 0, insert: []byte(big)}})
	t2 := t1.edit([]editSpec{{from: 0, to: len(big), insert: []byte(live)}})
	checkInvariants(t, t2)
	equalBytes(t, t2.Bytes(), live)
	c := t2.Compact()
	checkInvariants(t, c)
	equalBytes(t, c.Bytes(), live)
	if c.s == t2.s {
		t.Fatal("expected byte compaction")
	}
	pieces := c.collectPieces()
	if len(pieces) != 2 {
		t.Fatalf("compacted pieces %d, want 2", len(pieces))
	}
	if pieces[0].length != chunkSize-1 || pieces[1].length != 6 {
		t.Fatalf("compacted piece lengths %d, %d; want %d, 6", pieces[0].length, pieces[1].length, chunkSize-1)
	}
	equalBytes(t, c.Slice(0, c.Len()), live)
}

func TestConcurrentReadsDuringWrites(t *testing.T) {
	base := NewText([]byte(strings.Repeat("line\n", 40) + "tail"))
	want := base.Bytes()
	wantLines := strings.Split(string(want), "\n")
	pos0 := base.PositionOf(10, EncUTF16)
	errCh := make(chan error, 8)
	var wg sync.WaitGroup
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := readSnapshotLoop(base, want, wantLines, pos0); err != nil {
				errCh <- err
			}
		}()
	}
	cur := base
	chunk := strings.Repeat("z", 1024)
	for i := 0; i < 80; i++ {
		cur = cur.edit([]editSpec{{from: cur.Len(), to: cur.Len(), insert: []byte(chunk)}})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	checkInvariants(t, cur)
	if cur.Len() != len(want)+80*1024 {
		t.Fatalf("final len %d", cur.Len())
	}
	equalBytes(t, base.Bytes(), string(want))
	if len(cur.leaves) < 2 {
		t.Fatalf("writer did not cross leaf page boundary: pages=%d", len(cur.leaves))
	}
}

func readSnapshotLoop(base *Text, want []byte, wantLines []string, pos0 Position) error {
	for i := 0; i < 100; i++ {
		if err := checkSnapshotRead(base, want, wantLines, pos0, i%len(wantLines)); err != nil {
			return err
		}
	}
	return nil
}

func checkSnapshotRead(base *Text, want []byte, wantLines []string, pos0 Position, line int) error {
	if !bytes.Equal(base.Bytes(), want) {
		return errors.New("snapshot bytes changed")
	}
	if string(base.Line(line)) != wantLines[line] {
		return errors.New("snapshot line changed")
	}
	if base.PositionOf(10, EncUTF16) != pos0 {
		return errors.New("snapshot position changed")
	}
	for range base.Chunks(0, base.Len()) {
	}
	for _, l := range base.Lines(0, len(wantLines)) {
		_ = l
	}
	_ = base.LineStart(1)
	return nil
}

func TestConcurrentAppliesOnSameBase(t *testing.T) {
	base := NewText([]byte("base"))
	results := make([]*Text, 2)
	versions := make([]uint64, 2)
	inserts := []string{"A", "B"}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = base.edit([]editSpec{{from: 4, to: 4, insert: []byte(inserts[i])}})
			versions[i] = results[i].Version()
		}(i)
	}
	wg.Wait()
	equalBytes(t, base.Bytes(), "base")
	for i := 0; i < 2; i++ {
		checkInvariants(t, results[i])
		equalBytes(t, results[i].Bytes(), "base"+inserts[i])
	}
	if versions[0] == versions[1] {
		t.Fatalf("concurrent applies got equal version %d", versions[0])
	}
}
