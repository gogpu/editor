package document

import (
	"bytes"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// oracleEOL applies the VS Code EOL detection rule to raw bytes: CRLF when
// more than half of the terminators are CR-based, LF otherwise (including
// ties and no terminators).
func oracleEOL(body []byte) EOL {
	var cr, crlf, lf int
	for i := 0; i < len(body); {
		switch body[i] {
		case '\r':
			if i+1 < len(body) && body[i+1] == '\n' {
				crlf++
				i += 2
				continue
			}
			cr++
		case '\n':
			lf++
		}
		i++
	}
	total := cr + crlf + lf
	if total == 0 {
		return EOLLF
	}
	if cr+crlf > total/2 {
		return EOLCRLF
	}
	return EOLLF
}

// oracleLoad computes the expected normalised document and Format for raw
// bytes that are valid UTF-8.
func oracleLoad(raw []byte) (string, Format) {
	body := raw
	bom := bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if bom {
		body = raw[3:]
	}
	return string(normalizeInsert(body)), Format{EOL: oracleEOL(body), BOM: bom}
}

func FuzzLoad(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("hello"))
	f.Add([]byte("a\r\nb\rc\n"))
	f.Add([]byte("\xEF\xBB\xBFhéllo €😀\r\nnext"))
	f.Add([]byte("日本語 é \U0001F680\n \u0085"))
	f.Add([]byte("\xEF\xBB\xBF"))
	f.Add([]byte{0xFF})
	f.Add([]byte{0xE2, 0x82})
	f.Add([]byte("\xEF\xBB\xBF\xFF"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		// Bound per-iteration work; large documents are exercised by the
		// property tests. The cap is above one chunk so chunk-boundary
		// behavior is still fuzzed.
		if len(raw) > 8*chunkSize {
			return
		}
		txt, format, err := Load(bytes.NewReader(raw), LoadOptions{})
		if !utf8.Valid(raw) {
			checkInvalidLoad(t, raw, txt, format, err)
			return
		}
		checkValidLoad(t, raw, txt, format, err)
	})
}

func checkInvalidLoad(t testing.TB, raw []byte, txt *Text, format Format, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("Load(%q) accepted invalid UTF-8", raw)
	}
	if txt != nil {
		t.Fatal("Load returned a Text on error")
	}
	if format != (Format{}) {
		t.Fatalf("Load returned Format %+v on error", format)
	}
	if !strings.Contains(err.Error(), "invalid UTF-8") {
		t.Fatalf("error %q does not mention invalid UTF-8", err)
	}
}

func checkValidLoad(t testing.TB, raw []byte, txt *Text, format Format, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("Load(%q) of valid UTF-8 failed: %v", raw, err)
	}
	want, wantFormat := oracleLoad(raw)
	checkLoadedContent(t, raw, txt, format, want, wantFormat)
	checkLoadSaveRoundTrip(t, txt, format, want)
}

func checkLoadedContent(t testing.TB, raw []byte, txt *Text, format Format, want string, wantFormat Format) {
	t.Helper()
	if format != wantFormat {
		t.Fatalf("Load(%q) Format = %+v, want %+v", raw, format, wantFormat)
	}
	got := txt.Bytes()
	if string(got) != want {
		t.Fatalf("Load(%q) = %q, want %q", raw, got, want)
	}
	if bytes.IndexByte(got, '\r') >= 0 {
		t.Fatal("loaded document contains a carriage return")
	}
	if wantLines := strings.Count(want, "\n") + 1; txt.LineCount() != wantLines {
		t.Fatalf("LineCount = %d, want %d", txt.LineCount(), wantLines)
	}
	if txt.Len() != len(want) {
		t.Fatalf("Len = %d, want %d", txt.Len(), len(want))
	}
	checkInvariants(t, txt)
	if len(want) <= 64<<10 {
		checkDocOracle(t, txt, want, pct(0xF022, uint64(len(raw))+1), false)
	}
}

func checkLoadSaveRoundTrip(t testing.TB, txt *Text, format Format, want string) {
	t.Helper()
	// Save with EOLLF must reproduce Bytes() exactly.
	var buf bytes.Buffer
	n, err := Save(&buf, txt, Format{EOL: EOLLF})
	if err != nil {
		t.Fatalf("Save EOLLF: %v", err)
	}
	if buf.String() != want || int(n) != len(want) {
		t.Fatalf("Save EOLLF wrote %d bytes %q, want %d bytes %q", n, buf.String(), len(want), want)
	}
	// Saving with the detected format and loading again restores both content
	// and format.
	var round bytes.Buffer
	if _, err := Save(&round, txt, format); err != nil {
		t.Fatalf("Save detected format: %v", err)
	}
	back, backFormat, err := Load(bytes.NewReader(round.Bytes()), LoadOptions{})
	if err != nil {
		t.Fatalf("reload after Save: %v", err)
	}
	if string(back.Bytes()) != want {
		t.Fatalf("reloaded content %q, want %q", back.Bytes(), want)
	}
	if backFormat != format {
		t.Fatalf("reloaded format %+v, want %+v", backFormat, format)
	}
	checkInvariants(t, back)
}

func FuzzEdit(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("hello world\nsecond line"))
	f.Add([]byte("aé€😀\nline\n"))
	f.Add([]byte("a\r\nb\rc\n"))
	f.Add([]byte("\xEF\xBB\xBFhéllo €😀\r\n"))
	f.Add([]byte("日本語 line é \U0001F680\n"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 64<<10 || !utf8.Valid(raw) {
			return
		}
		runFuzzEdit(t, raw)
	})
}

func runFuzzEdit(t testing.TB, raw []byte) {
	t.Helper()
	txt, _, err := Load(bytes.NewReader(raw), LoadOptions{})
	if err != nil {
		t.Fatalf("Load(%q): %v", raw, err)
	}
	oracle, _ := oracleLoad(raw)
	if string(txt.Bytes()) != oracle {
		t.Fatalf("Load(%q) = %q, want %q", raw, txt.Bytes(), oracle)
	}
	checkInvariants(t, txt)
	rng := pct(fnv64(raw), 0xED17)
	snaps := make([]snapshotRecord, 0, 9)
	snaps = append(snaps, snapshotRecord{txt: txt, data: oracle, version: txt.Version()})
	cur := txt
	for i := 0; i < 1+rng.IntN(8); i++ {
		cur, oracle = fuzzEditStep(t, rng, cur, oracle, i)
		snaps = append(snaps, snapshotRecord{txt: cur, data: oracle, version: cur.Version()})
		checkSnapshotsUnchanged(t, snaps)
	}
}

func fuzzEditStep(t testing.TB, rng *rand.Rand, cur *Text, oracle string, step int) (*Text, string) {
	t.Helper()
	specs := fuzzSpecs(t, rng, cur, oracle, step)
	want := applyOracle(oracle, specs)
	next := cur.edit(specs)
	if string(next.Bytes()) != want {
		t.Fatalf("edit %v produced %q, want %q", specs, next.Bytes(), want)
	}
	checkInvariants(t, next)
	if len(want) <= 8<<10 {
		checkDocOracle(t, next, want, rng, false)
	}
	return next, want
}

func fuzzSpecs(t testing.TB, rng *rand.Rand, cur *Text, oracle string, step int) []editSpec {
	t.Helper()
	specs := randomSpecs(rng, cur, oracle)
	if step == 0 && rng.IntN(15) == 0 {
		bounds := runeBoundaries(oracle)
		pos := bounds[rng.IntN(len(bounds))]
		big := normalizeInsert([]byte(strings.Repeat("€😀a\n", chunkSize/9+1)))
		specs = []editSpec{{from: pos, to: pos, insert: big}}
	}
	for _, sp := range specs {
		if bytes.IndexByte(sp.insert, '\r') >= 0 || !utf8.Valid(sp.insert) {
			t.Fatalf("generated insert not normalised: %q", sp.insert)
		}
	}
	return specs
}

// fnv64 hashes bytes to a seed for the deterministic edit generator.
func fnv64(data []byte) uint64 {
	h := uint64(14695981039346656037)
	for _, b := range data {
		h ^= uint64(b)
		h *= 1099511628211
	}
	return h
}

// FuzzChangeSetDecode feeds arbitrary bytes to all four change unmarshal
// functions. Decoding must never panic; a successful decode must yield a value
// that obeys the ChangeSet invariants.
func FuzzChangeSetDecode(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0})
	f.Add([]byte{1})                             // binary: empty desc
	f.Add([]byte{1, 2, 1})                       // binary: deletion of 2
	f.Add([]byte{1, 0, 3, 'h', 'i', 3, 0})       // binary: insert "hi" at 0, keep 3
	f.Add([]byte{1, 0, 2, 'a', 0, 2, 'b', 3, 0}) // binary: same-position inserts
	f.Add([]byte{1, 2, 1, 0xff})                 // binary: truncated/malformed
	f.Add([]byte{1, 0})                          // binary: truncated pair
	f.Add([]byte("[]"))                          // empty JSON
	f.Add([]byte("null"))
	f.Add([]byte("[[0,\"hi\"],3]"))          // insert "hi" at 0, keep 3
	f.Add([]byte("[2,[1]]"))                 // delete 1, keep 2
	f.Add([]byte("[[2,\"a\",\"b\"]]"))       // replacement with two lines
	f.Add([]byte("[[0,\"a\"],[0,\"b\"],3]")) // same-position inserts
	f.Add([]byte("[[0,\"é€😀\"],0]"))         // multi-byte inserted text
	f.Add([]byte("[5,-1,0,2]"))              // valid ChangeDesc JSON, invalid ChangeSet
	f.Add([]byte("[2]"))                     // odd-length ChangeDesc JSON
	f.Add([]byte("[[5,[]]]"))                // empty inner part
	f.Add([]byte("[0,\"hi\",3]"))            // malformed: bare string part
	f.Add([]byte("[2,\"a\"\r\n]"))           // invalid UTF-8/control
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4<<10 {
			return
		}
		var cs ChangeSet
		if err := cs.UnmarshalBinary(data); err == nil {
			propCheckDecodedSet(t, &cs, 0, "fuzz binary")
		}
		var csJSON ChangeSet
		if err := csJSON.UnmarshalJSON(data); err == nil {
			propCheckDecodedSet(t, &csJSON, 0, "fuzz json")
		}
		var cd ChangeDesc
		if err := cd.UnmarshalBinary(data); err == nil {
			propCheckDecodedDesc(t, &cd, 0)
		}
		var cdJSON ChangeDesc
		if err := cdJSON.UnmarshalJSON(data); err == nil {
			propCheckDecodedDesc(t, &cdJSON, 0)
		}
	})
}

// FuzzChangeSetApply turns fuzz bytes into a valid document and random valid
// edits on rune boundaries, then checks Apply, Invert, Compose, Map and the
// JSON/binary round trips against the independent byte oracle.
func FuzzChangeSetApply(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("hello"))
	f.Add([]byte("a\r\nb\rc\n"))
	f.Add([]byte("héllo €😀\r\nnext"))
	f.Add([]byte("日本語 é \U0001F680\n"))
	f.Add([]byte("\xEF\xBB\xBFhéllo €😀\r\n"))
	f.Add([]byte("0123456789"))
	f.Add([]byte{0xFF}) // invalid UTF-8 is skipped
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 4096 || !utf8.Valid(raw) {
			return
		}
		runFuzzChangeSet(t, raw)
	})
}

func runFuzzChangeSet(t testing.TB, raw []byte) {
	t.Helper()
	txt, _, err := Load(bytes.NewReader(raw), LoadOptions{})
	if err != nil {
		t.Fatalf("Load(%q): %v", raw, err)
	}
	want, _ := oracleLoad(raw)
	if string(txt.Bytes()) != want {
		t.Fatalf("Load(%q) = %q, want %q", raw, txt.Bytes(), want)
	}
	checkInvariants(t, txt)
	rng := pct(fnv64(raw), 0xC5A9)
	edits := randomPropEdits(rng, want, 1+rng.IntN(4))
	cs := NewChangeSet(txt, propSpecs(edits)...)
	oracle := propSplice([]byte(want), edits)
	applied := cs.Apply(txt)
	if !bytes.Equal(applied.Bytes(), oracle) {
		t.Fatalf("Apply(%q, %+v) = %q, want %q", want, edits, applied.Bytes(), oracle)
	}
	if string(txt.Bytes()) != want {
		t.Fatalf("old snapshot changed to %q", txt.Bytes())
	}
	if err := cs.Validate(txt); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	checkInvariants(t, applied)
	if got := cs.Invert(txt).Apply(applied).Bytes(); !bytes.Equal(got, []byte(want)) {
		t.Fatalf("Invert round trip = %q, want %q", got, want)
	}

	// Invalid UTF-8 in an insert is a programmer error (panic).
	assertPanics(t, "invalid UTF-8 insert", func() {
		NewChangeSet(txt, ChangeSpec{From: 0, To: 0, Insert: []byte{0xff}})
	})
	// CR and CRLF in an insert are normalised.
	bounds := runeBoundaries(want)
	crPos := bounds[rng.IntN(len(bounds))]
	crCS := NewChangeSet(txt, ChangeSpec{From: crPos, To: crPos, Insert: []byte("a\r\nb\rc")})
	crWant := want[:crPos] + "a\nb\nc" + want[crPos:]
	if got := crCS.Apply(txt).Bytes(); string(got) != crWant {
		t.Fatalf("CR insert at %d = %q, want %q", crPos, got, crWant)
	}
	// Same-position inserts concatenate in spec order.
	sp := bounds[rng.IntN(len(bounds))]
	samePos := NewChangeSet(txt,
		ChangeSpec{From: sp, To: sp, Insert: []byte("X")},
		ChangeSpec{From: sp, To: sp, Insert: []byte("Y")},
	)
	if got := samePos.Apply(txt).Bytes(); string(got) != want[:sp]+"XY"+want[sp:] {
		t.Fatalf("same-position inserts at %d = %q, want %q", sp, got, want[:sp]+"XY"+want[sp:])
	}

	// Compose and Map convergence on the generated sets.
	base := applied.Bytes()
	edits2 := randomPropEdits(rng, string(base), 1+rng.IntN(3))
	cs2 := NewChangeSet(applied, propSpecs(edits2)...)
	both := propSplice(base, edits2)
	if got := cs.Compose(cs2).Apply(txt).Bytes(); !bytes.Equal(got, both) {
		t.Fatalf("Compose = %q, want %q", got, both)
	}
	other := NewChangeSet(txt, propSpecs(randomPropEdits(rng, want, 1+rng.IntN(3)))...)
	ab := cs.Compose(other.Map(cs.Desc(), false)).Apply(txt).Bytes()
	ba := other.Compose(cs.Map(other.Desc(), true)).Apply(txt).Bytes()
	if !bytes.Equal(ab, ba) {
		t.Fatalf("Map convergence failed: %q vs %q", ab, ba)
	}

	// Binary and JSON round trips preserve the applied document.
	binData, err := cs.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary: %v", err)
	}
	var binBack ChangeSet
	if err := binBack.UnmarshalBinary(binData); err != nil {
		t.Fatalf("UnmarshalBinary: %v", err)
	}
	if !bytes.Equal(binBack.Apply(txt).Bytes(), applied.Bytes()) {
		t.Fatalf("binary round trip apply = %q, want %q", binBack.Apply(txt).Bytes(), applied.Bytes())
	}
	jsonData, err := cs.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	var jsonBack ChangeSet
	if err := jsonBack.UnmarshalJSON(jsonData); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if !bytes.Equal(jsonBack.Apply(txt).Bytes(), applied.Bytes()) {
		t.Fatalf("JSON round trip apply = %q, want %q", jsonBack.Apply(txt).Bytes(), applied.Bytes())
	}
}

// FuzzSelectionCodec feeds arbitrary bytes to Selection.UnmarshalBinary and
// UnmarshalJSON. Decoding must never panic; a successful decode must yield a
// normalised selection that round-trips through both codecs, whose Ranges()
// copy cannot mutate it, and which maps through a fuzz-built ChangeDesc
// without panicking or leaving the new document.
func FuzzSelectionCodec(f *testing.F) {
	// Malformed and edge-case seeds.
	f.Add([]byte{})
	f.Add([]byte{0})                                           // wrong version
	f.Add([]byte{1})                                           // truncated after version
	f.Add([]byte{1, 0})                                        // zero count
	f.Add([]byte{1, 1, 1})                                     // main out of range
	f.Add([]byte{1, 1, 0})                                     // truncated range
	f.Add([]byte{1, 1, 0, 0, 0, 0})                            // valid single cursor, assoc -1
	f.Add([]byte{1, 1, 0, 0, 0, 3})                            // invalid assoc code
	f.Add([]byte{1, 0xff, 0xff, 0xff, 0xff, 0x0f, 0})          // huge count
	f.Add([]byte{1, 1, 0, 0xff, 0xff, 0xff, 0xff, 0x0f, 0, 0}) // anchor above MaxInt32
	f.Add([]byte("{}"))
	f.Add([]byte("null"))
	f.Add([]byte("[]"))
	f.Add([]byte(`{"ranges":[],"main":0}`))
	f.Add([]byte(`{"ranges":[{"anchor":0,"head":0,"assoc":0}],"main":0}`))
	f.Add([]byte(`{"ranges":[{"anchor":1,"head":4,"assoc":-1},{"anchor":9,"head":6,"assoc":1}],"main":1}`))
	f.Add([]byte(`{"ranges":[{"anchor":0,"head":0,"assoc":2}],"main":0}`)) // invalid assoc
	f.Add([]byte(`{"ranges":[{"anchor":-1,"head":0,"assoc":0}],"main":0}`))
	f.Add([]byte(`{"ranges":[{"anchor":0,"head":0}],"main":0}`)) // missing assoc defaults 0
	f.Add([]byte(`{"ranges":[{"anchor":0,"head":0,"assoc":0}],"main":0,"extra":1}`))
	f.Add([]byte(`{"ranges":[{"anchor":0,"head":0,"assoc":0}],"main":0} trailing`))
	f.Add([]byte{0xff, 0xfe}) // invalid UTF-8 JSON

	// Valid encodings of representative selections.
	selections := []Selection{
		SingleSelection(0, 0),
		SingleSelection(1, 5),
		NewSelection([]SelectionRange{
			{Anchor: 1, Head: 4, Assoc: -1},
			{Anchor: 9, Head: 6, Assoc: 1},
			{Anchor: 12, Head: 12, Assoc: 0},
		}, 1),
		NewSelection([]SelectionRange{{Anchor: math.MaxInt32, Head: math.MaxInt32, Assoc: 1}}, 0),
	}
	for _, sel := range selections {
		if data, err := sel.MarshalBinary(); err == nil {
			f.Add(data)
		}
		if data, err := sel.MarshalJSON(); err == nil {
			f.Add(data)
		}
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		var selBin Selection
		if err := selBin.UnmarshalBinary(data); err == nil {
			fuzzCheckDecodedSelection(t, &selBin, data)
		}
		var selJSON Selection
		if err := selJSON.UnmarshalJSON(data); err == nil {
			fuzzCheckDecodedSelection(t, &selJSON, data)
		}
	})
}

// fuzzCheckDecodedSelection checks the invariants and round trips of a decoded
// Selection.
func fuzzCheckDecodedSelection(t *testing.T, sel *Selection, data []byte) {
	t.Helper()
	ranges := sel.Ranges()
	propCheckSelectionInvariants(t, ranges, sel.MainIndex(), "fuzz selection")
	saved := append([]SelectionRange(nil), ranges...)
	mutated := sel.Ranges()
	mutated[0].Anchor = -999999
	_ = append(mutated, SelectionRange{Anchor: 123456, Head: 123456})
	if got := sel.Ranges(); !slices.Equal(got, saved) {
		t.Fatalf("Ranges() copy mutation changed the selection: %+v", got)
	}
	propCheckDecodedSelection(t, sel, "fuzz selection")
	fuzzCheckSelectionMap(t, sel, data)
}

// fuzzCheckSelectionMap maps sel through a fuzz-built ChangeDesc and checks
// that no panic occurs and every mapped position stays in the new document.
func fuzzCheckSelectionMap(t *testing.T, sel *Selection, data []byte) {
	t.Helper()
	maxPos := 0
	for _, r := range sel.Ranges() {
		if r.Anchor > maxPos {
			maxPos = r.Anchor
		}
		if r.Head > maxPos {
			maxPos = r.Head
		}
	}
	if maxPos > 1<<20 {
		return
	}
	docLen := maxPos + 1 + len(data)%5
	doc := NewText(bytes.Repeat([]byte("a"), docLen))
	positions := make([]int, 0, 4)
	for i := 0; i < len(data) && len(positions) < 4; i++ {
		positions = append(positions, int(data[i])*docLen/255)
	}
	for len(positions) < 4 {
		positions = append(positions, 0)
	}
	slices.Sort(positions)
	insertAt := 0
	if len(data) > 0 {
		insertAt = int(data[len(data)-1]) * docLen / 255
	}
	cs := NewChangeSet(doc,
		ChangeSpec{From: insertAt, To: insertAt, Insert: []byte("b")},
		ChangeSpec{From: positions[0], To: positions[1]},
	)
	cd := cs.Desc()
	mapped := sel.Map(cd)
	mappedRanges := mapped.Ranges()
	propCheckSelectionInvariants(t, mappedRanges, mapped.MainIndex(), "fuzz mapped selection")
	for _, r := range mappedRanges {
		for _, p := range []int{r.Anchor, r.Head} {
			if p < 0 || p > cd.NewLen() {
				t.Fatalf("fuzz mapped position %d outside [0, %d]", p, cd.NewLen())
			}
		}
	}
}

// FuzzTransactionCodec feeds arbitrary bytes to Transaction.UnmarshalBinary
// and UnmarshalJSON. Decoding must never panic; a successful decode must
// satisfy the field invariants and round-trip through both codecs.
func FuzzTransactionCodec(f *testing.F) {
	// Malformed and edge-case seeds.
	f.Add([]byte{})
	f.Add([]byte{0})       // wrong version
	f.Add([]byte{1})       // truncated flags
	f.Add([]byte{1, 0})    // truncated tail
	f.Add([]byte{1, 0, 0}) // truncated tail
	f.Add([]byte{1, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{1, 0x40, 0, 0, 0, 0, 0})    // unknown flag bit
	f.Add([]byte{1, 0, 0, 0, 4, 0, 0})       // isolate out of range
	f.Add([]byte{1, 0x01, 0, 0, 0, 0, 0, 0}) // changes flag with empty payload
	f.Add([]byte{1, 0x02, 0, 0, 0, 0})       // selection flag truncated payload
	f.Add([]byte{1, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01})
	f.Add([]byte("{}"))
	f.Add([]byte("null"))
	f.Add([]byte("[]"))
	f.Add([]byte(`{"baseVersion":1}`))
	f.Add([]byte(`{"isolate":4}`))
	f.Add([]byte(`{"isolate":-1}`))
	f.Add([]byte(`{"userEvent":"\ud800"}`))
	f.Add([]byte(`{"userEvent":"input.type","changes":null,"selection":null,"startSelection":null}`))
	f.Add([]byte(`{"userEvent":"input.type","changes":[],"selection":{"ranges":[{"anchor":0,"head":0,"assoc":0}],"main":0},"baseVersion":1,"time":"2026-01-02T03:04:05Z","skipHistory":true,"isolate":3,"remote":true,"siteId":7,"seqNo":9}`))
	f.Add([]byte(`{"userEvent":"input.type","snake_case":1}`))
	f.Add([]byte(`{"time":"not-a-time"}`))
	f.Add([]byte{0xff, 0xfe})

	// Valid encodings of representative transactions.
	doc := NewText([]byte("hello world"))
	cs := NewChangeSet(doc, ChangeSpec{From: 5, To: 5, Insert: []byte(", big")})
	next := cs.Apply(doc)
	sel := SingleSelection(next.Len(), next.Len())
	start := SingleSelection(5, 5)
	txs := []Transaction{
		{},
		{Selection: &sel, BaseVersion: doc.Version()},
		{
			Changes:        cs,
			Selection:      &sel,
			StartSelection: &start,
			BaseVersion:    doc.Version(),
			Time:           time.Date(2026, 12, 16, 10, 11, 12, 123456789, time.FixedZone("UTC+3", 3*3600)),
			UserEvent:      "input.type",
			SkipHistory:    true,
			Isolate:        IsolateAfter,
			Remote:         true,
			SiteID:         7,
			SeqNo:          99,
		},
		{UserEvent: "日本語 é😀", Isolate: IsolateFull},
		{Time: time.Date(9999, time.December, 31, 23, 59, 59, 999999999, time.UTC)},
	}
	// Binary transaction whose time payload is year 10000, outside the RFC3339
	// range every codec must reject.
	badTimePacked, err := time.Date(10000, time.March, 19, 13, 34, 56, 0, time.UTC).MarshalBinary()
	if err != nil {
		f.Fatalf("time.MarshalBinary: %v", err)
	}
	badTimeBin := []byte{binaryFormatVersion, 0x08} // time present
	badTimeBin = appendLengthPrefixed(badTimeBin, badTimePacked)
	badTimeBin = append(badTimeBin, 0, 0, 0, 0, 0) // baseVersion, userEvent, isolate, siteId, seqNo
	f.Add(badTimeBin)
	for _, tx := range txs {
		if data, err := tx.MarshalBinary(); err == nil {
			f.Add(data)
		}
		if data, err := tx.MarshalJSON(); err == nil {
			f.Add(data)
		}
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		var txBin Transaction
		if err := txBin.UnmarshalBinary(data); err == nil {
			propCheckDecodedTransaction(t, &txBin, "fuzz tx binary")
		}
		var txJSON Transaction
		if err := txJSON.UnmarshalJSON(data); err == nil {
			propCheckDecodedTransaction(t, &txJSON, "fuzz tx JSON")
		}
	})
}
