package document

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// vwChunksTo returns every chunk view of [0, to).
func vwChunksTo(txt *Text, to int) []string {
	var out []string
	for c := range txt.Chunks(0, to) {
		out = append(out, c)
	}
	return out
}

// vwAllChunks returns every chunk view of the whole document.
func vwAllChunks(txt *Text) []string {
	return vwChunksTo(txt, txt.Len())
}

// vwAllLines returns every line content of the whole document in order.
func vwAllLines(txt *Text) []string {
	var out []string
	for n, content := range txt.Lines(0, txt.LineCount()) {
		if n != len(out) {
			panic(fmt.Sprintf("vwAllLines: yielded line %d at position %d", n, len(out)))
		}
		out = append(out, content)
	}
	return out
}

// vwChunkBoundaryText loads a document whose first line spans two chunks (and
// two pieces): chunk 0 is filled to chunkSize and the line continues in chunk 1.
func vwChunkBoundaryText(t *testing.T) (*Text, string) {
	t.Helper()
	long := strings.Repeat("a", chunkSize-8) + "é" + strings.Repeat("b", 24)
	doc := long + "\nsecond line\nthird"
	txt, _, err := Load(strings.NewReader(doc), LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	checkInvariants(t, txt)
	if len(txt.chunks) < 2 {
		t.Fatalf("chunks = %d, want >= 2 for a chunk-boundary fixture", len(txt.chunks))
	}
	return txt, doc
}

// vwEqualChanges fails when got and want differ field by field.
func vwEqualChanges(t *testing.T, label string, got, want []Change) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d changes, want %d (%+v vs %+v)", label, len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: change %d = %+v, want %+v", label, i, got[i], want[i])
		}
	}
}

// TestImmutableViewChunksZeroAlloc verifies that Chunks yields immutable string views
// without allocating per view.
func TestImmutableViewChunksZeroAlloc(t *testing.T) {
	doc := "alpha\nbeta gamma\ndelta\nepsilon\n"
	txt := textFromPieces(t, doc, pieceLensByRunes(doc, 2))
	var built strings.Builder
	count := 0
	for c := range txt.Chunks(0, txt.Len()) {
		built.WriteString(c)
		count++
	}
	if count < 3 || built.String() != doc {
		t.Fatalf("Chunks = %d views, content %q; want >= 3 views of %q", count, built.String(), doc)
	}
	var sink int
	allocs := testing.AllocsPerRun(200, func() {
		total := 0
		for c := range txt.Chunks(0, txt.Len()) {
			total += len(c)
		}
		sink = total
	})
	if sink != len(doc) {
		t.Fatalf("measured loop summed %d bytes, want %d", sink, len(doc))
	}
	if allocs != 0 {
		t.Fatalf("Chunks allocated %.0f times per iteration, want 0", allocs)
	}
}

// TestImmutableViewLinesSinglePieceZeroAlloc verifies that a Lines view of a line held
// by one piece (including the final line without a newline) allocates nothing.
func TestImmutableViewLinesSinglePieceZeroAlloc(t *testing.T) {
	doc := "alpha\nbeta\ngamma\ndelta"
	// Each line, including its '\n', lies in one piece.
	txt := textFromPieces(t, doc, []int{6, 5, 6, 5})
	wantLines := strings.Split(doc, "\n")
	got := vwAllLines(txt)
	if len(got) != len(wantLines) {
		t.Fatalf("Lines yielded %d lines, want %d", len(got), len(wantLines))
	}
	wantLen := 0
	for i := range wantLines {
		if got[i] != wantLines[i] {
			t.Fatalf("Lines[%d] = %q, want %q", i, got[i], wantLines[i])
		}
		wantLen += len(wantLines[i])
	}
	var sink int
	allocs := testing.AllocsPerRun(200, func() {
		total := 0
		for _, content := range txt.Lines(0, txt.LineCount()) {
			total += len(content)
		}
		sink = total
	})
	if sink != wantLen {
		t.Fatalf("measured loop summed %d bytes, want %d", sink, wantLen)
	}
	if allocs != 0 {
		t.Fatalf("single-piece Lines allocated %.0f times per iteration, want 0", allocs)
	}
}

// TestImmutableViewMultiPieceLineAcrossChunkBoundary verifies that a line spanning two
// pieces and a chunk boundary yields the right content from Lines, Line,
// AppendLine and Chunks.
func TestImmutableViewMultiPieceLineAcrossChunkBoundary(t *testing.T) {
	chunkTxt, chunkDoc := vwChunkBoundaryText(t)

	smallDoc := "alpha\nbeta gamma\ndelta"
	smallTxt := textFromPieces(t, smallDoc, pieceLensByRunes(smallDoc, 2))

	cases := []struct {
		name string
		txt  *Text
		doc  string
	}{
		{"chunk boundary", chunkTxt, chunkDoc},
		{"pieces in one chunk", smallTxt, smallDoc},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vwCheckLinesAndChunks(t, tc.txt, tc.doc)
		})
	}

	// The long line crosses the chunk boundary inside the first line.
	long := strings.Split(chunkDoc, "\n")[0]
	chunks := vwChunksTo(chunkTxt, len(long))
	if len(chunks) < 2 {
		t.Fatalf("long line yielded %d chunks, want >= 2 (it crosses a chunk boundary)", len(chunks))
	}
	if strings.Join(chunks, "") != long {
		t.Fatal("long line chunks do not reassemble to the line")
	}
}

// vwCheckLinesAndChunks verifies Lines, Line, AppendLine and Chunks of a
// document against doc.
func vwCheckLinesAndChunks(t *testing.T, txt *Text, doc string) {
	t.Helper()
	wantLines := strings.Split(doc, "\n")
	got := vwAllLines(txt)
	if len(got) != len(wantLines) {
		t.Fatalf("Lines yielded %d lines, want %d", len(got), len(wantLines))
	}
	for i := range wantLines {
		if got[i] != wantLines[i] {
			t.Fatalf("Lines[%d] mismatch: got %d bytes, want %d bytes", i, len(got[i]), len(wantLines[i]))
		}
		if string(txt.Line(i)) != wantLines[i] {
			t.Fatalf("Line(%d) mismatch: got %d bytes, want %d bytes", i, len(txt.Line(i)), len(wantLines[i]))
		}
		if string(txt.AppendLine(nil, i)) != wantLines[i] {
			t.Fatalf("AppendLine(%d) mismatch", i)
		}
	}
	if got := strings.Join(vwAllChunks(txt), ""); got != doc {
		t.Fatalf("Chunks over whole document mismatch: got %d bytes, want %d bytes", len(got), len(doc))
	}
}

// TestImmutableViewChangesJoinedAndIndividual verifies Inserted strings for joined and
// individual change runs, including Compose, Map and decode paths.
func TestImmutableViewChangesJoinedAndIndividual(t *testing.T) {
	multi := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{2, 1, 3, 2, 5, -1}},
		inserted: [][]byte{[]byte("a"), []byte("bc")},
	}
	vwEqualChanges(t, "joined", collectChanges(multi, false), []Change{
		{FromA: 0, ToA: 5, FromB: 0, ToB: 3, Inserted: "abc"},
	})
	vwEqualChanges(t, "individual", collectChanges(multi, true), []Change{
		{FromA: 0, ToA: 2, FromB: 0, ToB: 1, Inserted: "a"},
		{FromA: 2, ToA: 5, FromB: 1, ToB: 3, Inserted: "bc"},
	})

	doc := NewText([]byte("0123456789"))
	a := NewChangeSet(doc,
		ChangeSpec{From: 4, To: 4, Insert: []byte("ok")},
		ChangeSpec{From: 6, To: 8},
	)
	vwEqualChanges(t, "new changes joined", collectChanges(a, false), []Change{
		{FromA: 4, ToA: 4, FromB: 4, ToB: 6, Inserted: "ok"},
		{FromA: 6, ToA: 8, FromB: 8, ToB: 8, Inserted: ""},
	})
	vwEqualChanges(t, "new changes individual", collectChanges(a, true), []Change{
		{FromA: 4, ToA: 4, FromB: 4, ToB: 6, Inserted: "ok"},
		{FromA: 6, ToA: 8, FromB: 8, ToB: 8, Inserted: ""},
	})

	// Empty inserted text stays "".
	del := NewChangeSet(doc, ChangeSpec{From: 2, To: 5})
	vwEqualChanges(t, "deletion", collectChanges(del, true), []Change{
		{FromA: 2, ToA: 5, FromB: 2, ToB: 2, Inserted: ""},
	})

	// Compose keeps inserted text intact.
	first := NewChangeSet(doc, ChangeSpec{From: 2, To: 2, Insert: []byte("AB")})
	mid := first.Apply(doc)
	second := NewChangeSet(mid, ChangeSpec{From: 4, To: 4, Insert: []byte("CD")})
	composed := first.Compose(second)
	vwEqualChanges(t, "composed", collectChanges(composed, false), []Change{
		{FromA: 2, ToA: 2, FromB: 2, ToB: 6, Inserted: "ABCD"},
	})
	if got := string(composed.Apply(doc).Bytes()); got != "01ABCD23456789" {
		t.Fatalf("composed apply = %q", got)
	}

	// Map keeps inserted text intact.
	other := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: []byte("XY")})
	mapped := first.Map(other.Desc(), false)
	otherApplied := other.Apply(doc)
	equalBytes(t, mapped.Apply(otherApplied).Bytes(), "XY01AB23456789")
	vwEqualChanges(t, "mapped", collectChanges(mapped, true), []Change{
		{FromA: 4, ToA: 4, FromB: 4, ToB: 6, Inserted: "AB"},
	})

	// Binary and JSON decode keep inserted text intact.
	for _, mode := range []string{"binary", "json"} {
		var data []byte
		var err error
		decoded := new(ChangeSet)
		if mode == "binary" {
			data, err = first.MarshalBinary()
			if err == nil {
				err = decoded.UnmarshalBinary(data)
			}
		} else {
			data, err = first.MarshalJSON()
			if err == nil {
				err = decoded.UnmarshalJSON(data)
			}
		}
		if err != nil {
			t.Fatalf("%s round trip: %v", mode, err)
		}
		vwEqualChanges(t, mode+" decoded", collectChanges(decoded, true), []Change{
			{FromA: 2, ToA: 2, FromB: 2, ToB: 4, Inserted: "AB"},
		})
	}
}

// TestImmutableViewStringsStableAcrossReads verifies that repeated reads and later
// edits never change strings already handed out.
func TestImmutableViewStringsStableAcrossReads(t *testing.T) {
	txt, doc := vwChunkBoundaryText(t)
	wantLines := strings.Split(doc, "\n")
	chunks := vwAllChunks(txt)
	lines := vwAllLines(txt)
	for i := 0; i < 5; i++ {
		if got := strings.Join(vwAllChunks(txt), ""); got != doc {
			t.Fatalf("read %d: Chunks content changed", i)
		}
		if got := vwAllLines(txt); len(got) != len(wantLines) {
			t.Fatalf("read %d: Lines count %d, want %d", i, len(got), len(wantLines))
		} else {
			for n := range wantLines {
				if got[n] != wantLines[n] {
					t.Fatalf("read %d: Lines[%d] changed", i, n)
				}
			}
		}
	}
	next := NewChangeSet(txt, ChangeSpec{From: txt.Len(), To: txt.Len(), Insert: []byte("\nfourth")}).Apply(txt)
	equalBytes(t, next.Bytes(), doc+"\nfourth")
	if got := strings.Join(chunks, ""); got != doc {
		t.Fatal("retained chunk views changed after Apply")
	}
	for n := range wantLines {
		if lines[n] != wantLines[n] {
			t.Fatalf("retained line view %d changed after Apply", n)
		}
	}
}

// TestImmutableViewStringsAcrossNodePageBoundary verifies views over a tree that spans
// several arena pages stay valid across further edits and compaction.
func TestImmutableViewStringsAcrossNodePageBoundary(t *testing.T) {
	cur := NewText([]byte("header\n"))
	oracle := "header\n"
	for i := 0; i < 100; i++ {
		ins := fmt.Sprintf("line%02d é😀\n", i)
		// Prepend so the tree grows into many leaves and internal nodes.
		cs := NewChangeSet(cur, ChangeSpec{From: 0, To: 0, Insert: []byte(ins)})
		cur = cs.Apply(cur)
		oracle = ins + oracle
	}
	checkInvariants(t, cur)
	if len(cur.leaves) < 2 || len(cur.internals) < 1 {
		t.Fatalf("tree did not cross an arena page boundary: leaf pages=%d internal pages=%d",
			len(cur.leaves), len(cur.internals))
	}
	chunks := vwAllChunks(cur)
	lines := vwAllLines(cur)
	wantLines := strings.Split(oracle, "\n")
	retainedDoc := oracle
	if len(lines) != len(wantLines) {
		t.Fatalf("Lines yielded %d lines, want %d", len(lines), len(wantLines))
	}
	for n := range wantLines {
		if lines[n] != wantLines[n] {
			t.Fatalf("Lines[%d] mismatch", n)
		}
	}
	if got := strings.Join(chunks, ""); got != oracle {
		t.Fatal("Chunks do not reassemble to the document")
	}

	// More edits and compaction must not touch the retained views.
	for i := 0; i < 40; i++ {
		ins := fmt.Sprintf("more%02d\n", i)
		cs := NewChangeSet(cur, ChangeSpec{From: 0, To: 0, Insert: []byte(ins)})
		cur = cs.Apply(cur)
		oracle = ins + oracle
	}
	cur = cur.Compact()
	checkInvariants(t, cur)
	if got := strings.Join(chunks, ""); got != retainedDoc {
		t.Fatal("retained chunk views changed after more edits and Compact")
	}
	for n := range wantLines {
		if lines[n] != wantLines[n] {
			t.Fatalf("retained line view %d changed after more edits and Compact", n)
		}
	}
	if got := strings.Join(vwAllChunks(cur), ""); got != oracle {
		t.Fatal("compacted snapshot chunks do not reassemble to the document")
	}
	if got := vwAllLines(cur); strings.Join(got, "\n") != oracle {
		t.Fatal("compacted snapshot lines do not reassemble to the document")
	}
}

// TestImmutableViewStringsSurviveSnapshotDrop retains strings, drops every snapshot and
// forces GC: the content must remain valid because strings keep their backing
// allocation reachable.
func TestImmutableViewStringsSurviveSnapshotDrop(t *testing.T) {
	long := strings.Repeat("a", chunkSize-8) + "é" + strings.Repeat("b", 24)
	doc := long + "\nsecond line\nthird"
	wantLines := strings.Split(doc, "\n")
	var retainedChunks, retainedLines []string
	var singleInserted, joinedInserted string
	func() {
		txt, _, err := Load(strings.NewReader(doc), LoadOptions{})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		retainedChunks = vwAllChunks(txt)
		retainedLines = vwAllLines(txt)
		cs := NewChangeSet(txt, ChangeSpec{From: 0, To: 0, Insert: []byte("inserted-é😀")})
		for ch := range cs.Changes(true) {
			singleInserted = ch.Inserted
			break
		}
		multi := &ChangeSet{
			desc:     ChangeDesc{sections: []int32{2, 1, 3, 2, 5, -1}},
			inserted: [][]byte{[]byte("a"), []byte("bc")},
		}
		for ch := range multi.Changes(false) {
			joinedInserted = ch.Inserted
			break
		}
	}()
	// Churn allocations between GCs so freed chunk memory would be reused and
	// overwritten if the retained strings did not keep their backing arrays
	// reachable.
	for range 6 {
		churn := make([][]byte, 0, 512)
		for i := range 512 {
			buf := make([]byte, 8192)
			for j := range buf {
				buf[j] = byte(i + j)
			}
			churn = append(churn, buf)
		}
		runtime.GC()
		runtime.KeepAlive(churn)
	}
	if got := strings.Join(retainedChunks, ""); got != doc {
		t.Fatalf("retained chunks changed after GC: got %d bytes, want %d", len(got), len(doc))
	}
	if len(retainedLines) != len(wantLines) {
		t.Fatalf("retained lines = %d, want %d", len(retainedLines), len(wantLines))
	}
	for n := range wantLines {
		if retainedLines[n] != wantLines[n] {
			t.Fatalf("retained line %d mismatch after GC", n)
		}
	}
	if singleInserted != "inserted-é😀" {
		t.Fatalf("retained single-pair Inserted = %q", singleInserted)
	}
	if joinedInserted != "abc" {
		t.Fatalf("retained joined Inserted = %q", joinedInserted)
	}
}

// TestImmutableViewByteAPIsReturnFreshCopies mutates every byte returned by the []byte
// APIs and verifies the Text never changes.
func TestImmutableViewByteAPIsReturnFreshCopies(t *testing.T) {
	doc := "alpha\nbéta\ncharlie 😀\ndelta\n"
	txt := textFromPieces(t, doc, pieceLensByRunes(doc, 2))
	spec := []editSpec{{from: 2, to: 2, insert: []byte("INSERTED\n")}}
	edited := txt.edit(spec)
	editedDoc := applyOracle(doc, spec)
	cases := []struct {
		name string
		txt  *Text
		want string
	}{
		{"original chunk", txt, doc},
		{"add chunk", edited, editedDoc},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vwCheckFreshCopies(t, tc.txt, tc.want)
		})
	}

	// Two Bytes() calls never share storage.
	a := txt.Bytes()
	b := txt.Bytes()
	if len(a) != len(b) || &a[0] == &b[0] {
		t.Fatal("Bytes returned aliased storage")
	}
	a[0] ^= 0xFF
	if string(b) != doc {
		t.Fatal("mutating one Bytes result changed another")
	}
}

// vwCheckFreshCopies mutates every byte of the []byte API outputs and checks
// that txt still holds want.
func vwCheckFreshCopies(t *testing.T, txt *Text, want string) {
	t.Helper()
	sl := txt.Slice(0, txt.Len())
	if len(sl) != len(want) {
		t.Fatalf("Slice len = %d, want %d", len(sl), len(want))
	}
	for i := range sl {
		sl[i] ^= 0xFF
	}
	b := txt.Bytes()
	for i := range b {
		b[i] ^= 0xFF
	}
	wantLines := strings.Split(want, "\n")
	for n := range wantLines {
		vwCheckLineCopy(t, txt, n, wantLines[n])
	}
	equalBytes(t, txt.Bytes(), want)
	if got := string(txt.Slice(0, txt.Len())); got != want {
		t.Fatalf("Slice changed after mutating outputs: got %d bytes, want %d", len(got), len(want))
	}
}

// vwCheckLineCopy checks Line and AppendLine outputs of line n and verifies
// mutating them never changes the Text.
func vwCheckLineCopy(t *testing.T, txt *Text, n int, want string) {
	t.Helper()
	line := txt.Line(n)
	if string(line) != want {
		t.Fatalf("Line(%d) = %q, want %q", n, line, want)
	}
	for i := range line {
		line[i] ^= 0xFF
	}
	if string(txt.Line(n)) != want {
		t.Fatalf("Line(%d) changed after mutating its output", n)
	}
	dst := make([]byte, 0, 64)
	out := txt.AppendLine(dst, n)
	if string(out) != want {
		t.Fatalf("AppendLine(%d) into dst = %q, want %q", n, out, want)
	}
	for i := range out {
		out[i] ^= 0xFF
	}
	if string(txt.AppendLine(nil, n)) != want {
		t.Fatalf("AppendLine(%d) changed after mutating dst", n)
	}
	fromNil := txt.AppendLine(nil, n)
	for i := range fromNil {
		fromNil[i] ^= 0xFF
	}
	if string(txt.Line(n)) != want {
		t.Fatalf("Line(%d) changed after mutating AppendLine(nil) output", n)
	}
}

// TestImmutableViewChangeSetCopiesSpecInsert verifies NewChangeSet copies
// ChangeSpec.Insert on both the plain and the EOL-normalising copy paths.
func TestImmutableViewChangeSetCopiesSpecInsert(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	insert := []byte("hello")
	cs := NewChangeSet(doc, ChangeSpec{From: 2, To: 2, Insert: insert})
	for i := range insert {
		insert[i] = 'X'
	}
	equalBytes(t, cs.Apply(doc).Bytes(), "01hello23456789")
	vwEqualChanges(t, "copied insert", collectChanges(cs, true), []Change{
		{FromA: 2, ToA: 2, FromB: 2, ToB: 7, Inserted: "hello"},
	})

	crlf := []byte("a\r\nb")
	cs2 := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: crlf})
	for i := range crlf {
		crlf[i] = 'Z'
	}
	equalBytes(t, cs2.Apply(doc).Bytes(), "a\nb0123456789")
	vwEqualChanges(t, "copied normalized insert", collectChanges(cs2, true), []Change{
		{FromA: 0, ToA: 0, FromB: 0, ToB: 3, Inserted: "a\nb"},
	})
}

// TestImmutableViewStringsSurviveByteCompaction retains views across a byte compaction
// that rebuilds the store into fresh chunks.
func TestImmutableViewStringsSurviveByteCompaction(t *testing.T) {
	doc := "alpha\nbeta\ngamma\n"
	txt := textFromPieces(t, doc, pieceLensByRunes(doc, 2))
	retainedChunks := vwAllChunks(txt)
	retainedLines := vwAllLines(txt)
	big := strings.Repeat("g", byteCompactThreshold+chunkSize)
	cur := NewChangeSet(txt, ChangeSpec{From: 0, To: 0, Insert: []byte(big)}).Apply(txt)
	cur = NewChangeSet(cur, ChangeSpec{From: 0, To: len(big)}).Apply(cur)
	compacted := cur.Compact()
	if compacted.s == cur.s {
		t.Fatal("Compact did not rebuild the byte store")
	}
	if compacted.Version() != cur.Version() {
		t.Fatalf("compacted version = %d, want %d", compacted.Version(), cur.Version())
	}
	equalBytes(t, compacted.Bytes(), doc)
	if got := strings.Join(retainedChunks, ""); got != doc {
		t.Fatal("retained chunk views changed after byte compaction")
	}
	wantLines := strings.Split(doc, "\n")
	if len(retainedLines) != len(wantLines) {
		t.Fatalf("retained lines = %d, want %d", len(retainedLines), len(wantLines))
	}
	for n := range wantLines {
		if retainedLines[n] != wantLines[n] {
			t.Fatalf("retained line %d changed after byte compaction", n)
		}
	}
	if got := strings.Join(vwAllChunks(compacted), ""); got != doc {
		t.Fatal("compacted snapshot chunks do not reassemble to the document")
	}
	gotLines := vwAllLines(compacted)
	if len(gotLines) != len(wantLines) {
		t.Fatalf("compacted Lines yielded %d lines, want %d", len(gotLines), len(wantLines))
	}
	for n := range wantLines {
		if gotLines[n] != wantLines[n] {
			t.Fatalf("compacted Lines[%d] mismatch", n)
		}
	}
}

// TestImmutableViewStringsConcurrentWriterAndCompact reads retained and fresh views
// while a writer applies edits and compacts the model.
func TestImmutableViewStringsConcurrentWriterAndCompact(t *testing.T) {
	prefix := "stable line α 😀\nsecond line\n"
	prefixLines := []string{"stable line α 😀", "second line", ""}
	model := NewModel(NewText([]byte(prefix)))
	initial := model.Text()
	retainedChunks := vwAllChunks(initial)
	retainedLines := vwAllLines(initial)
	cs0 := NewChangeSet(initial, ChangeSpec{From: initial.Len(), To: initial.Len(), Insert: []byte("tail-é😀")})
	var retainedInserted string
	for ch := range cs0.Changes(true) {
		retainedInserted = ch.Inserted
		break
	}

	var stop atomic.Bool
	var reads atomic.Int64
	var readers sync.WaitGroup
	errCh := make(chan error, 8)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	for id := 0; id < 4; id++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !stop.Load() {
				reads.Add(1)
				if err := vwReaderPass(model, prefix, prefixLines, retainedChunks, retainedLines, retainedInserted); err != nil {
					report(err)
					return
				}
				runtime.Gosched()
			}
		}()
	}

	writerErr := make(chan error, 1)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		if err := vwWriterRun(model, prefix, &reads); err != nil {
			writerErr <- err
		}
	}()
	<-writerDone
	stop.Store(true)
	readers.Wait()
	select {
	case err := <-writerErr:
		t.Fatalf("writer: %v", err)
	default:
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// vwReaderPass validates the retained views and the current snapshot of model
// once.
func vwReaderPass(model *Model, prefix string, prefixLines, retainedChunks, retainedLines []string, retainedInserted string) error {
	if strings.Join(retainedChunks, "") != prefix {
		return fmt.Errorf("retained chunks changed under writer")
	}
	for n := range retainedLines {
		if retainedLines[n] != prefixLines[n] {
			return fmt.Errorf("retained line %d changed under writer", n)
		}
	}
	if retainedInserted != "tail-é😀" {
		return fmt.Errorf("retained Inserted = %q", retainedInserted)
	}
	cur := model.Text()
	if cur.Len() < len(prefix) {
		return fmt.Errorf("current snapshot shorter than prefix: %d", cur.Len())
	}
	var b strings.Builder
	for c := range cur.Chunks(0, len(prefix)) {
		b.WriteString(c)
	}
	if b.String() != prefix {
		return fmt.Errorf("fresh chunks of prefix = %q", b.String())
	}
	n := 0
	for line, content := range cur.Lines(0, 2) {
		if line != n || content != prefixLines[n] {
			return fmt.Errorf("fresh line %d = %q, want %q", line, content, prefixLines[n])
		}
		n++
	}
	if n != 2 {
		return fmt.Errorf("fresh Lines(0,2) yielded %d lines", n)
	}
	return nil
}

// vwWriterRun waits for every reader to validate the initial snapshot, then
// applies edits and compactions while the readers keep running.
func vwWriterRun(model *Model, prefix string, reads *atomic.Int64) error {
	for reads.Load() < 4 {
		runtime.Gosched()
	}
	big := strings.Repeat("g", byteCompactThreshold+chunkSize)
	cur := model.Text()
	cs := NewChangeSet(cur, ChangeSpec{From: cur.Len(), To: cur.Len(), Insert: []byte(big)})
	next, err := model.Apply(&Transaction{Changes: cs, BaseVersion: cur.Version(), UserEvent: "view.big"})
	if err != nil {
		return err
	}
	cs = NewChangeSet(next, ChangeSpec{From: len(prefix), To: next.Len()})
	if _, err := model.Apply(&Transaction{Changes: cs, BaseVersion: next.Version(), UserEvent: "view.del"}); err != nil {
		return err
	}
	model.Compact()
	for i := 0; i < 60; i++ {
		cur := model.Text()
		cs := NewChangeSet(cur, ChangeSpec{From: cur.Len(), To: cur.Len(), Insert: []byte("|step")})
		if _, err := model.Apply(&Transaction{Changes: cs, BaseVersion: cur.Version(), UserEvent: "view.step"}); err != nil {
			return err
		}
		if i%10 == 0 {
			model.Compact()
		}
		runtime.Gosched()
	}
	return nil
}

var (
	vwBenchChunks int
	vwBenchLines  int
)

// BenchmarkChunksViews measures the zero-copy Chunks iterator over a
// multi-piece document.
func BenchmarkChunksViews(b *testing.B) {
	doc := "alpha\nbeta gamma\ndelta\nepsilon\n"
	// Replace spans with their own bytes from right to left: the replacements
	// cannot coalesce with the end of the add chunk, so the document becomes a
	// multi-piece tree while keeping its content.
	txt := NewText([]byte(doc))
	for i := len(doc) - 1; i >= 1; i -= 3 {
		end := min(i+3, len(doc))
		txt = NewChangeSet(txt, ChangeSpec{From: i, To: end, Insert: []byte(doc[i:end])}).Apply(txt)
	}
	if got := string(txt.Bytes()); got != doc {
		b.Fatalf("fragmented document = %q, want %q", got, doc)
	}
	pieces := 0
	w := newPieceWalker(txt.view(), txt.chunks, txt.root, txt.rootIsLeaf, 0)
	for w.valid {
		pieces++
		w.next()
	}
	if pieces < 8 {
		b.Fatalf("fragmented document has %d pieces, want >= 8", pieces)
	}
	b.ReportAllocs()
	total := 0
	b.ResetTimer()
	for b.Loop() {
		for c := range txt.Chunks(0, txt.Len()) {
			total += len(c)
		}
	}
	b.StopTimer()
	vwBenchChunks = total
}

// BenchmarkLinesViews measures the zero-copy Lines iterator when every line
// lies within one piece.
func BenchmarkLinesViews(b *testing.B) {
	doc := strings.Repeat("alpha beta gamma\n", 4)
	txt := NewText([]byte(doc))
	b.ReportAllocs()
	total := 0
	b.ResetTimer()
	for b.Loop() {
		for _, content := range txt.Lines(0, txt.LineCount()) {
			total += len(content)
		}
	}
	b.StopTimer()
	vwBenchLines = total
}
