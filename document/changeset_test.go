package document

import (
	"bytes"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// parseUintPrefix parses a leading run of decimal digits in s.
func parseUintPrefix(s string) (int, string, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, s, false
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0, s, false
	}
	return n, s[i:], true
}

// mkDesc builds a ChangeDesc from CM6 test notation: "len" for an unchanged
// section, "len:ins" for a changed one, separated by spaces.
func mkDesc(t testing.TB, spec string) *ChangeDesc {
	t.Helper()
	var secs []int32
	s := spec
	for {
		s = strings.TrimLeft(s, " ")
		if s == "" {
			break
		}
		ln, rest, ok := parseUintPrefix(s)
		if !ok {
			t.Fatalf("bad section spec %q", spec)
		}
		s = rest
		ins := -1
		if strings.HasPrefix(s, ":") {
			var insOK bool
			ins, s, insOK = parseUintPrefix(s[1:])
			if !insOK {
				t.Fatalf("bad section replacement in %q", spec)
			}
		}
		secs = append(secs, narrowIns(int64(ln)), narrowIns(int64(ins)))
	}
	return newDesc(secs)
}

// descString renders a ChangeDesc in CM6 toString notation.
func descString(cd *ChangeDesc) string {
	secs := cd.sections
	parts := make([]string, 0, len(secs)/2)
	for i := 0; i < len(secs); i += 2 {
		if secs[i+1] >= 0 {
			parts = append(parts, fmt.Sprintf("%d:%d", secs[i], secs[i+1]))
		} else {
			parts = append(parts, strconv.Itoa(int(secs[i])))
		}
	}
	return strings.Join(parts, " ")
}

func TestNewChangeSetApply(t *testing.T) {
	tests := []struct {
		name     string
		initial  string
		specs    []ChangeSpec
		expected string
		newLen   int
	}{
		{
			name:     "insert at start",
			initial:  "hello",
			specs:    []ChangeSpec{{From: 0, To: 0, Insert: []byte("world ")}},
			expected: "world hello",
			newLen:   11,
		},
		{
			name:     "insert in middle",
			initial:  "0123456789",
			specs:    []ChangeSpec{{From: 2, To: 2, Insert: []byte("ok")}},
			expected: "01ok23456789",
			newLen:   12,
		},
		{
			name:     "delete range",
			initial:  "hello world",
			specs:    []ChangeSpec{{From: 5, To: 11}},
			expected: "hello",
			newLen:   5,
		},
		{
			name:     "delete almost all",
			initial:  "0123456789",
			specs:    []ChangeSpec{{From: 1, To: 9}},
			expected: "09",
			newLen:   2,
		},
		{
			name:     "replace",
			initial:  "hello",
			specs:    []ChangeSpec{{From: 0, To: 5, Insert: []byte("world")}},
			expected: "world",
			newLen:   5,
		},
		{
			name:     "multiple sorted specs",
			initial:  "0123456789",
			specs:    []ChangeSpec{{From: 1, To: 1, Insert: []byte("hi")}, {From: 6, To: 8}},
			expected: "0hi1234589",
			newLen:   10,
		},
		{
			name:    "unsorted overlapping specs",
			initial: "0123456789",
			specs: []ChangeSpec{
				{From: 2, To: 8},
				{From: 1, To: 1, Insert: []byte("hi")},
			},
			expected: "0hi189",
			newLen:   6,
		},
		{
			name:    "same position inserts concatenate in spec order",
			initial: "0123456789",
			specs: []ChangeSpec{
				{From: 5, To: 5, Insert: []byte("hi")},
				{From: 5, To: 5, Insert: []byte("ok")},
			},
			expected: "01234hiok56789",
			newLen:   14,
		},
		{
			name:    "overlapping replacement and delete",
			initial: "abcdef",
			specs: []ChangeSpec{
				{From: 1, To: 5, Insert: []byte("XYZ")},
				{From: 2, To: 4},
			},
			expected: "aXYZf",
			newLen:   5,
		},
		{
			name:     "CRLF insert normalised",
			initial:  "ab",
			specs:    []ChangeSpec{{From: 1, To: 1, Insert: []byte("\r\n")}},
			expected: "a\nb",
			newLen:   3,
		},
		{
			name:     "lone CR and trailing CR normalised",
			initial:  "x",
			specs:    []ChangeSpec{{From: 1, To: 1, Insert: []byte("a\rb\r\nc\r")}},
			expected: "xa\nb\nc\n",
			newLen:   7,
		},
		{
			name:     "empty insert skipped",
			initial:  "abc",
			specs:    []ChangeSpec{{From: 1, To: 1}},
			expected: "abc",
			newLen:   3,
		},
		{
			name:     "replace with empty text deletes",
			initial:  "abc",
			specs:    []ChangeSpec{{From: 1, To: 2, Insert: []byte{}}},
			expected: "ac",
			newLen:   2,
		},
		{
			name:     "delete multibyte rune",
			initial:  "aé日",
			specs:    []ChangeSpec{{From: 1, To: 3}},
			expected: "a日",
			newLen:   4,
		},
		{
			name:     "replace multibyte rune",
			initial:  "aé日",
			specs:    []ChangeSpec{{From: 1, To: 3, Insert: []byte("ø")}},
			expected: "aø日",
			newLen:   6,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text := NewText([]byte(tt.initial))
			cs := NewChangeSet(text, tt.specs...)
			if cs.Len() != len(tt.initial) {
				t.Fatalf("Len() = %d, want %d", cs.Len(), len(tt.initial))
			}
			if cs.NewLen() != tt.newLen {
				t.Fatalf("NewLen() = %d, want %d", cs.NewLen(), tt.newLen)
			}
			got := cs.Apply(text)
			equalBytes(t, got.Bytes(), tt.expected)
			equalBytes(t, text.Bytes(), tt.initial)
			if !cs.Empty() && got == text {
				t.Fatal("Apply returned the same Text for a non-empty change set")
			}
		})
	}
}

func TestNewChangeSetShape(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	cs := NewChangeSet(doc,
		ChangeSpec{From: 5, To: 5, Insert: []byte("hi")},
		ChangeSpec{From: 5, To: 5, Insert: []byte("ok")},
		ChangeSpec{From: 0, To: 3},
		ChangeSpec{From: 4, To: 6},
		ChangeSpec{From: 8, To: 8, Insert: []byte("boo")},
	)
	if got, want := descString(cs.Desc()), "3:0 1 1:0 0:4 1:0 2 0:3 2"; got != want {
		t.Fatalf("desc = %q, want %q", got, want)
	}
	if cs.Empty() {
		t.Fatal("non-empty change set reported Empty")
	}
	equalBytes(t, cs.Apply(doc).Bytes(), "3hiok67boo89")
}

func TestNewChangeSetEmpty(t *testing.T) {
	doc := NewText([]byte("hello"))
	cs := NewChangeSet(doc)
	if !cs.Empty() {
		t.Fatal("empty change set not Empty")
	}
	if cs.Len() != 5 || cs.NewLen() != 5 {
		t.Fatalf("lens = %d/%d, want 5/5", cs.Len(), cs.NewLen())
	}
	if got, want := fmt.Sprint(cs.desc.sections), "[5 -1]"; got != want {
		t.Fatalf("sections = %s, want %s", got, want)
	}
	if got := cs.Apply(doc); got != doc {
		t.Fatal("Apply of empty change set did not return the same Text pointer")
	}

	emptyDoc := NewText(nil)
	empty := NewChangeSet(emptyDoc)
	if !empty.Empty() || empty.Len() != 0 || len(empty.desc.sections) != 0 {
		t.Fatalf("empty doc change set: empty=%v len=%d sections=%v",
			empty.Empty(), empty.Len(), empty.desc.sections)
	}
	if got := empty.Apply(emptyDoc); got != emptyDoc {
		t.Fatal("Apply on empty document change set did not return same pointer")
	}
	if got := NewChangeSet(doc, ChangeSpec{From: 2, To: 2}); !got.Empty() {
		t.Fatal("no-op spec produced a non-empty change set")
	}
}

func TestNewChangeSetPanics(t *testing.T) {
	doc := NewText([]byte("aé日")) // bytes: a(1) é(2) 日(3), len 6
	bad := [][]byte{{0xff}, {'a', 0xc3}, {0xc3, 0x28}}
	cases := []struct {
		name string
		fn   func()
	}{
		{"nil document", func() { NewChangeSet(nil) }},
		{"negative from", func() { NewChangeSet(doc, ChangeSpec{From: -1, To: 0}) }},
		{"to before from", func() { NewChangeSet(doc, ChangeSpec{From: 2, To: 1}) }},
		{"to past end", func() { NewChangeSet(doc, ChangeSpec{From: 0, To: 7}) }},
		{"from mid-rune", func() { NewChangeSet(doc, ChangeSpec{From: 2, To: 3}) }},
		{"to mid-rune", func() { NewChangeSet(doc, ChangeSpec{From: 0, To: 2}) }},
		{"no-op mid-rune", func() { NewChangeSet(doc, ChangeSpec{From: 2, To: 2}) }},
		{"invalid utf8 insert", func() { NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: bad[0]}) }},
		{"truncated utf8 insert", func() { NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: bad[1]}) }},
		{"invalid continuation insert", func() { NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: bad[2]}) }},
		{"merge overflow", func() {
			addSection([]int32{math.MaxInt32, -1}, 1, -1, false)
		}},
		{"negative section length", func() { addSection(nil, -1, 0, false) }},
		{"invalid section ins", func() { addSection(nil, 0, -2, false) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertPanics(t, tc.name, tc.fn)
		})
	}
	if strconv.IntSize == 64 {
		// Values above MaxInt32 do not fit in int on 32-bit platforms.
		one := 1
		over := math.MaxInt32 + one
		assertPanics(t, "section length overflow", func() { addSection(nil, over, -1, false) })
		assertPanics(t, "section insert overflow", func() { addSection(nil, 0, over, false) })
	}
}

func TestNewChangeSetCopiesInsert(t *testing.T) {
	text := NewText([]byte("ab"))
	buf := []byte("X\r\nY")
	cs := NewChangeSet(text, ChangeSpec{From: 1, To: 1, Insert: buf})
	buf[0] = 'Z'
	buf[1] = 'Q'
	buf[2] = 'R'
	buf[3] = 'S'
	equalBytes(t, cs.Apply(text).Bytes(), "aX\nYb")
	if cs.NewLen() != 1+3+1 {
		t.Fatalf("NewLen() = %d, want 5", cs.NewLen())
	}
}

func TestInvertManyChangedPairs(t *testing.T) {
	const pairs = 1000
	raw := bytes.Repeat([]byte("abcd"), pairs)
	doc := NewText(raw)
	specs := make([]ChangeSpec, pairs)
	for i := range specs {
		off := i * 4
		specs[i] = ChangeSpec{From: off + 1, To: off + 3, Insert: []byte("Z")}
	}
	cs := NewChangeSet(doc, specs...)
	edited := cs.Apply(doc)
	inv := cs.Invert(doc)
	if inv.Len() != cs.NewLen() || inv.NewLen() != cs.Len() {
		t.Fatalf("inverted lens %d/%d, want %d/%d", inv.Len(), inv.NewLen(), cs.NewLen(), cs.Len())
	}
	equalBytes(t, inv.Apply(edited).Bytes(), string(raw))
	if raceEnabled {
		return
	}
	var sink *ChangeSet
	allocs := testing.AllocsPerRun(3, func() { sink = cs.Invert(doc) })
	if sink == nil {
		t.Fatal("Invert returned nil")
	}
	// Linear in the changed pairs: one Slice copy per pair plus the sections,
	// inserted and ChangeSet allocations. Per-pair slice regrowth doubles it.
	if allocs > pairs+16 {
		t.Fatalf("Invert allocs/op = %.1f, want <= %d", allocs, pairs+16)
	}
}

func TestMarshalValueAndPointer(t *testing.T) {
	var (
		_ encoding.BinaryMarshaler = ChangeDesc{}
		_ encoding.BinaryMarshaler = ChangeSet{}
		_ json.Marshaler           = ChangeDesc{}
		_ json.Marshaler           = ChangeSet{}
	)
	doc := NewText([]byte("0123456789"))
	cs := NewChangeSet(doc, ChangeSpec{From: 2, To: 4, Insert: []byte("X\nY")})
	ptrJSON, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	valJSON, err := json.Marshal(*cs)
	if err != nil {
		t.Fatal(err)
	}
	equalBytes(t, valJSON, string(ptrJSON))
	ptrBin, err := cs.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	valBin, err := encoding.BinaryMarshaler(*cs).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	equalBytes(t, valBin, string(ptrBin))

	desc := cs.Desc()
	ptrDescJSON, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	valDescJSON, err := json.Marshal(*desc)
	if err != nil {
		t.Fatal(err)
	}
	equalBytes(t, valDescJSON, string(ptrDescJSON))
	ptrDescBin, err := desc.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	valDescBin, err := encoding.BinaryMarshaler(*desc).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	equalBytes(t, valDescBin, string(ptrDescBin))
}

func TestDecodedSetOperations(t *testing.T) {
	doc := NewText([]byte("01234"))
	// Flat ChangeDesc JSON with adjacent unchanged sections is accepted.
	var flat ChangeDesc
	if err := flat.UnmarshalJSON([]byte("[1,-1,1,-1,3,-1]")); err != nil {
		t.Fatalf("flat desc: %v", err)
	}
	if flat.Len() != 5 || flat.NewLen() != 5 {
		t.Fatalf("flat desc lens %d/%d, want 5/5", flat.Len(), flat.NewLen())
	}
	// ChangeSet JSON with adjacent unchanged numbers, a zero-length insertion
	// and a deletion.
	var a, b ChangeSet
	if err := a.UnmarshalJSON([]byte("[1,1,3]")); err != nil {
		t.Fatalf("set a: %v", err)
	}
	if err := b.UnmarshalJSON([]byte(`[[0,"Z"],2,[1],2]`)); err != nil {
		t.Fatalf("set b: %v", err)
	}
	if a.Len() != 5 || b.Len() != 5 {
		t.Fatalf("lens a=%d b=%d, want 5/5", a.Len(), b.Len())
	}
	if err := a.Validate(doc); err != nil {
		t.Fatalf("a.Validate: %v", err)
	}
	if err := b.Validate(doc); err != nil {
		t.Fatalf("b.Validate: %v", err)
	}
	// Map and Compose over equal-length decoded inputs must not panic.
	mapped := b.Map(a.Desc(), false)
	equalBytes(t, mapped.Apply(a.Apply(doc)).Bytes(), "Z0134")
	mappedBefore := b.Map(a.Desc(), true)
	equalBytes(t, mappedBefore.Apply(a.Apply(doc)).Bytes(), "Z0134")
	if got := flat.MapDesc(b.Desc(), false); got.Len() != b.NewLen() || got.NewLen() != 5 {
		t.Fatalf("flat.MapDesc lens %d/%d, want %d/5", got.Len(), got.NewLen(), b.NewLen())
	}
	composed := a.Compose(&b)
	equalBytes(t, composed.Apply(doc).Bytes(), "Z0134")
	if got := a.Desc().ComposeDesc(b.Desc()); got.Len() != 5 || got.NewLen() != b.NewLen() {
		t.Fatalf("ComposeDesc lens %d/%d, want 5/%d", got.Len(), got.NewLen(), b.NewLen())
	}
}

type mapPosCase struct {
	from  int
	to    int
	assoc int
	mode  MapMode
	ok    bool
}

func parseMapPosCase(from, to int, opt any) mapPosCase {
	c := mapPosCase{from: from, to: to, assoc: -1, mode: MapSimple, ok: to >= 0}
	switch v := opt.(type) {
	case int:
		c.assoc = v
	case string:
		switch v {
		case "D":
			c.mode = MapTrackDel
		case "B":
			c.mode = MapTrackBefore
		case "A":
			c.mode = MapTrackAfter
		}
	}
	return c
}

func checkMapPos(t *testing.T, spec string, cases []mapPosCase) {
	t.Helper()
	desc := mkDesc(t, spec)
	for _, c := range cases {
		got, ok := desc.MapPosMode(c.from, c.assoc, c.mode)
		if ok != c.ok || (ok && got != c.to) {
			t.Fatalf("MapPosMode(%d, %d, %v) = (%d, %v), want (%d, %v)",
				c.from, c.assoc, c.mode, got, ok, c.to, c.ok)
		}
		if c.mode != MapSimple {
			continue
		}
		if m := desc.MapPos(c.from, c.assoc); m != c.to {
			t.Fatalf("MapPos(%d, %d) = %d, want %d", c.from, c.assoc, m, c.to)
		}
	}
}

func TestMapPosCM6Cases(t *testing.T) {
	tests := []struct {
		name  string
		spec  string
		cases []mapPosCase
	}{
		{
			name: "through insertion",
			spec: "4 0:2 4",
			cases: []mapPosCase{
				mc(0, 0, -1), mc(4, 4, -1), mc(4, 6, 1), mc(5, 7, -1), mc(8, 10, -1),
			},
		},
		{
			name: "through deletion",
			spec: "4 4:0 4",
			cases: []mapPosCase{
				mc(0, 0, -1),
				mc(4, 4, -1), mc(4, 4, "D"), mc(4, 4, "B"), mc(4, -1, "A"),
				mc(5, 4, -1), mc(5, -1, "D"), mc(5, -1, "B"), mc(5, -1, "A"),
				mc(7, 4, -1),
				mc(8, 4, -1), mc(8, 4, "D"), mc(8, -1, "B"), mc(8, 4, "A"),
				mc(9, 5, -1), mc(12, 8, -1),
			},
		},
		{
			name: "multiple insertion",
			spec: "0:2 2 0:2 2 0:2",
			cases: []mapPosCase{
				mc(0, 0, -1), mc(0, 2, 1), mc(1, 3, -1), mc(2, 4, -1),
				mc(2, 6, 1), mc(3, 7, -1), mc(4, 8, -1), mc(4, 10, 1),
			},
		},
		{
			name: "multiple deletions",
			spec: "2:0 2 2:0 2 2:0",
			cases: []mapPosCase{
				mc(0, 0, -1), mc(1, 0, -1), mc(2, 0, -1), mc(3, 1, -1), mc(4, 2, -1),
				mc(5, 2, -1), mc(6, 2, -1), mc(7, 3, -1), mc(8, 4, -1), mc(9, 4, -1), mc(10, 4, -1),
			},
		},
		{
			name: "mixed edits",
			spec: "2 0:2 2:0 0:2 2 2:0 0:2",
			cases: []mapPosCase{
				mc(0, 0, -1), mc(2, 2, -1), mc(2, 4, 1), mc(3, 4, -1), mc(4, 4, -1),
				mc(4, 6, 1), mc(5, 7, -1), mc(6, 8, -1), mc(7, 8, -1), mc(8, 8, -1), mc(8, 10, 1),
			},
		},
		{
			name: "replacement sides",
			spec: "2 2:2 2",
			cases: []mapPosCase{
				mc(2, 2, 1), mc(2, 2, -1), mc(2, 2, "D"), mc(2, 2, "B"), mc(2, -1, "A"),
				mc(3, 2, -1), mc(3, 4, 1), mc(3, -1, "D"), mc(3, -1, "B"), mc(3, -1, "A"),
				mc(4, 4, 1), mc(4, 4, -1), mc(4, 4, "D"), mc(4, -1, "B"), mc(4, 4, "A"),
			},
		},
		{
			name: "insertions around replacements",
			spec: "0:1 2:2 0:1",
			cases: []mapPosCase{
				mc(0, 0, -1), mc(0, 1, 1),
				mc(1, 1, -1), mc(1, 3, 1),
				mc(2, 3, -1), mc(2, 4, 1),
			},
		},
		{
			name: "between replacements",
			spec: "2:2 2:2",
			cases: []mapPosCase{
				mc(2, 2, -1), mc(2, 2, 1),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkMapPos(t, tt.spec, tt.cases)
		})
	}
}

func mc(from, to int, opt any) mapPosCase { return parseMapPosCase(from, to, opt) }

func TestMapPosPanics(t *testing.T) {
	cs := NewChangeSet(NewText([]byte("hello")), ChangeSpec{From: 1, To: 2})
	assertPanics(t, "negative pos", func() { cs.MapPos(-1, -1) })
	assertPanics(t, "past end", func() { cs.MapPos(6, -1) })
	assertPanics(t, "negative pos mode", func() { cs.MapPosMode(-1, 0, MapSimple) })
	assertPanics(t, "past end mode", func() { cs.MapPosMode(6, 0, MapTrackDel) })
}

func TestTouchesRange(t *testing.T) {
	tests := []struct {
		name string
		spec string
		from int
		to   int
		want Touch
	}{
		{"untouched before change", "4 4:0 4", 0, 3, TouchNone},
		{"untouched inside kept part", "4 4:0 4", 1, 2, TouchNone},
		{"partial touches start", "4 4:0 4", 0, 4, TouchPartial},
		{"partial overlaps deletion edge", "4 4:0 4", 2, 6, TouchPartial},
		{"cover deletion strictly", "4 4:0 4", 5, 7, TouchCover},
		{"cover exact deletion", "4 4:0 4", 4, 8, TouchPartial},
		{"zero length inside deletion", "4 4:0 4", 5, 5, TouchCover},
		{"insertion point exact", "4 0:2 4", 4, 4, TouchPartial},
		{"insertion point inside range", "4 0:2 4", 3, 5, TouchPartial},
		{"replacement zero length cover", "2 2:2 2", 3, 3, TouchCover},
		{"unchanged only", "10", 2, 8, TouchNone},
		{"empty desc", "", 0, 0, TouchNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc := mkDesc(t, tt.spec)
			if got := desc.TouchesRange(tt.from, tt.to); got != tt.want {
				t.Fatalf("TouchesRange(%d, %d) = %v, want %v", tt.from, tt.to, got, tt.want)
			}
		})
	}
	cs := NewChangeSet(NewText([]byte("12345678")), ChangeSpec{From: 4, To: 6})
	assertPanics(t, "negative from", func() { cs.TouchesRange(-1, 0) })
	assertPanics(t, "to before from", func() { cs.TouchesRange(5, 4) })
	assertPanics(t, "past end", func() { cs.TouchesRange(0, 9) })
}

func TestChangeDescShapeAndIterators(t *testing.T) {
	desc := mkDesc(t, "4 3:2 2 0:1 3:0 1")
	if desc.Len() != 4+3+2+0+3+1 {
		t.Fatalf("Len() = %d", desc.Len())
	}
	if desc.NewLen() != 4+2+2+1+0+1 {
		t.Fatalf("NewLen() = %d", desc.NewLen())
	}
	if desc.Empty() {
		t.Fatal("desc reported empty")
	}
	if !mkDesc(t, "7").Empty() || !mkDesc(t, "").Empty() {
		t.Fatal("unchanged desc not reported empty")
	}
	var gaps []Gap
	for g := range desc.Gaps() {
		gaps = append(gaps, g)
	}
	wantGaps := []Gap{{0, 0, 4}, {7, 6, 2}, {12, 9, 1}}
	if !slices.Equal(gaps, wantGaps) {
		t.Fatalf("Gaps = %v, want %v", gaps, wantGaps)
	}
	var ranges []ChangedRange
	for r := range desc.ChangedRanges(false) {
		ranges = append(ranges, r)
	}
	wantMerged := []ChangedRange{
		{4, 7, 4, 6},
		{9, 12, 8, 9},
	}
	if !slices.Equal(ranges, wantMerged) {
		t.Fatalf("ChangedRanges(false) = %v, want %v", ranges, wantMerged)
	}
	var individual []ChangedRange
	for r := range desc.ChangedRanges(true) {
		individual = append(individual, r)
	}
	wantIndividual := []ChangedRange{
		{4, 7, 4, 6},
		{9, 9, 8, 9},
		{9, 12, 9, 9},
	}
	if !slices.Equal(individual, wantIndividual) {
		t.Fatalf("ChangedRanges(true) = %v, want %v", individual, wantIndividual)
	}

	// Adjacent changed pairs are merged unless individual is true.
	adjacent := mkDesc(t, "2 1:1 2:2 4")
	if got := collectRanges(adjacent, false); !slices.Equal(got, []ChangedRange{{2, 5, 2, 5}}) {
		t.Fatalf("merged adjacent = %v", got)
	}
	if got := collectRanges(adjacent, true); !slices.Equal(got, []ChangedRange{{2, 3, 2, 3}, {3, 5, 3, 5}}) {
		t.Fatalf("individual adjacent = %v", got)
	}

	inverted := desc.InvertedDesc()
	if got, want := descString(inverted), "4 2:3 2 1:0 0:3 1"; got != want {
		t.Fatalf("InvertedDesc = %q, want %q", got, want)
	}
	if inverted.Len() != desc.NewLen() || inverted.NewLen() != desc.Len() {
		t.Fatalf("inverted lens = %d/%d, want %d/%d",
			inverted.Len(), inverted.NewLen(), desc.NewLen(), desc.Len())
	}
}

func collectRanges(d *ChangeDesc, individual bool) []ChangedRange {
	var out []ChangedRange
	for r := range d.ChangedRanges(individual) {
		out = append(out, r)
	}
	return out
}

func collectChanges(cs *ChangeSet, individual bool) []Change {
	var out []Change
	for ch := range cs.Changes(individual) {
		out = append(out, ch)
	}
	return out
}

func TestChangeSetChangesIterators(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	cs := NewChangeSet(doc,
		ChangeSpec{From: 4, To: 4, Insert: []byte("ok")},
		ChangeSpec{From: 6, To: 8},
	)
	check := func(individual bool) {
		t.Helper()
		got := make([]string, 0, 2)
		for _, ch := range collectChanges(cs, individual) {
			got = append(got, fmt.Sprintf("%d,%d,%d,%d,%s",
				ch.FromA, ch.ToA, ch.FromB, ch.ToB, ch.Inserted))
		}
		want := []string{"4,4,4,6,ok", "6,8,8,8,"}
		if !slices.Equal(got, want) {
			t.Fatalf("individual=%v changes = %v, want %v", individual, got, want)
		}
	}
	check(false)
	check(true)
	var gaps []Gap
	for g := range cs.Gaps() {
		gaps = append(gaps, g)
	}
	if !slices.Equal(gaps, []Gap{{0, 0, 4}, {4, 6, 2}, {8, 8, 2}}) {
		t.Fatalf("Gaps = %v", gaps)
	}
	var ranges []ChangedRange
	for r := range cs.ChangedRanges(false) {
		ranges = append(ranges, r)
	}
	if !slices.Equal(ranges, []ChangedRange{{4, 4, 4, 6}, {6, 8, 8, 8}}) {
		t.Fatalf("ChangedRanges = %v", ranges)
	}
	if n := lowCount(cs); n != 3 {
		t.Fatalf("early-stop counts = %d, want 3", n)
	}
}

// lowCount verifies every iterator stops on the first yield.
func lowCount(cs *ChangeSet) int {
	count := 0
	for range cs.Changes(false) {
		count++
		break
	}
	for range cs.Gaps() {
		count++
		break
	}
	for range cs.ChangedRanges(false) {
		count++
		break
	}
	return count
}

func TestChangeSetMultiPairChanges(t *testing.T) {
	// Multi-pair runs concatenate inserted text; Inserted is an immutable
	// string view, so mutating a []byte copy cannot touch stored text.
	multi := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{2, 1, 3, 2, 5, -1}},
		inserted: [][]byte{[]byte("a"), []byte("bc")},
	}
	merged := collectChanges(multi, false)
	if len(merged) != 1 || merged[0].FromA != 0 || merged[0].ToA != 5 ||
		merged[0].FromB != 0 || merged[0].ToB != 3 || merged[0].Inserted != "abc" {
		t.Fatalf("merged multi-pair changes = %+v", merged)
	}
	split := collectChanges(multi, true)
	if len(split) != 2 || split[0].Inserted != "a" || split[1].Inserted != "bc" {
		t.Fatalf("individual multi-pair changes = %+v", split)
	}
	edited := []byte(split[0].Inserted)
	if len(edited) != 1 {
		t.Fatalf("individual Inserted len %d, want 1", len(edited))
	}
	edited[0] = 'X'
	if string(edited) != "X" {
		t.Fatalf("mutated copy = %q, want %q", edited, "X")
	}
	if string(multi.inserted[0]) != "a" {
		t.Fatalf("mutating a copy of Inserted changed stored text: %q", multi.inserted[0])
	}
	// Missing inserted entries are treated as empty text.
	missing := &ChangeSet{desc: ChangeDesc{sections: []int32{0, 2, 1, -1}}}
	missChanges := collectChanges(missing, false)
	if len(missChanges) != 1 || missChanges[0].Inserted != "" {
		t.Fatalf("missing inserted entry changes = %+v", missChanges)
	}
}

func TestComposeDescCM6(t *testing.T) {
	tests := []struct {
		name   string
		specs  []string
		expect string
	}{
		{"unrelated changes", []string{"5 0:2", "1 2:0 4"}, "1 2:0 2 0:2"},
		{"cancels insertion with deletion", []string{"2 0:2 2", "2 2:0 2"}, "4"},
		{"joins adjacent insertions", []string{"2 0:2 2", "4 0:3 2"}, "2 0:5 2"},
		{"joins adjacent deletions", []string{"2 5:0", "1 1:0"}, "1 6:0"},
		{"delete shadows multiple", []string{"2 2:0 0:3", "5:0"}, "4:0"},
		{"empty sets", []string{"", "0:8", "8:0", "", ""}, ""},
		{"join multiple replaces 1", []string{"2 2:2 2:2 2", "1 2:2 2:2 2:2 1"}, "1 6:6 1"},
		{"join multiple replaces 2", []string{"1 2:2 2:2 2:2 1", "2 2:2 2:2 2"}, "1 6:6 1"},
		{"join multiple replaces 3", []string{"1 2:3 3:2 1", "2 3:1 2"}, "1 5:3 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			acc := mkDesc(t, tt.specs[0])
			for _, spec := range tt.specs[1:] {
				other := mkDesc(t, spec)
				if acc.NewLen() != other.Len() {
					t.Fatalf("test table mismatch: %d != %d", acc.NewLen(), other.Len())
				}
				acc = acc.ComposeDesc(other)
			}
			if got := descString(acc); got != tt.expect {
				t.Fatalf("composed = %q, want %q", got, tt.expect)
			}
		})
	}

	a := mkDesc(t, "2 0:2 2")
	b := mkDesc(t, "4 0:3 2")
	if got := a.ComposeDesc(b); got.Len() != 4 || got.NewLen() != 9 {
		t.Fatalf("composed lens = %d/%d", got.Len(), got.NewLen())
	}
	// Length mismatch panics, including when an empty shortcut would apply.
	assertPanics(t, "compose mismatch short", func() { mkDesc(t, "2 0:2").ComposeDesc(mkDesc(t, "1 0:1")) })
	assertPanics(t, "compose mismatch long", func() { mkDesc(t, "2 0:2").ComposeDesc(mkDesc(t, "30 0:1")) })
	assertPanics(t, "compose mismatch overlapped", func() { mkDesc(t, "2 2:0 0:3").ComposeDesc(mkDesc(t, "7:0")) })
	assertPanics(t, "compose mismatch empty shortcuts", func() {
		mkDesc(t, "5").ComposeDesc(mkDesc(t, "6"))
	})
	// Empty shortcuts return the same pointers.
	emptyDesc := mkDesc(t, "6")
	if got := emptyDesc.ComposeDesc(b); got != b {
		t.Fatal("empty.ComposeDesc did not return other")
	}
	keep := mkDesc(t, "4 1:2 1")
	emptySame := mkDesc(t, "7")
	if got := keep.ComposeDesc(emptySame); got != keep {
		t.Fatal("ComposeDesc with empty other did not return receiver")
	}
	if got := descString(mkDesc(t, "0:8").ComposeDesc(mkDesc(t, "8:0"))); got != "" {
		t.Fatalf("0:8 compose 8:0 = %q, want empty", got)
	}
}

func TestMapDescCM6(t *testing.T) {
	over := func(a, b, want string) {
		t.Helper()
		got := descString(mkDesc(t, a).MapDesc(mkDesc(t, b), false))
		if got != want {
			t.Fatalf("over(%q, %q) = %q, want %q", a, b, got, want)
		}
	}
	under := func(a, b, want string) {
		t.Helper()
		got := descString(mkDesc(t, a).MapDesc(mkDesc(t, b), true))
		if got != want {
			t.Fatalf("under(%q, %q) = %q, want %q", a, b, got, want)
		}
	}
	over("4 0:1", "0:3 4", "7 0:1")
	over("4 0:1", "2:0 2", "2 0:1")
	over("2 0:1 2", "2 0:1 2", "3 0:1 2")
	under("2 0:1 2", "2 0:1 2", "2 0:1 3")
	over("2 2:0", "2 1:2 1", "4 1:0")
	under("2 2:0", "2 1:2 1", "4 1:0")
	over("0:1 2:0 8", "6 1:0 0:5 3", "0:1 2:0 12")
	over("5:0 2 3:0 2", "4 4:0 4", "6:0 2")
	under("2 0:1 2", "4:0", "0:1")
	over("4 0:1 4", "2 4:0 2", "2 0:1 2")
	over("2 2:2 2", "0:2 6", "4 2:2 2")
	over("2 2:2 2", "3:0 3", "1:2 2")
	over("1 4:4 1", "3 0:2 3", "1 2:4 2 2:0 1")
	over("1 4:4 1", "2 2:0 2", "1 2:4 1")
	over("2 2:2 2", "3 2:0 1", "2 1:2 1")
	over("2:2 2 2:2", "2 2:0 2", "2:2 2:2")
	under("2 2:0 2", "2 2:0 2", "4")
	over("2 2:0 2", "2 2:0 2", "4")
	over("1 1:2 1", "1 1:1 1", "2 0:2 1")
	under("1 1:2 1", "1 1:1 1", "1 0:2 2")
	over("1 1:2 2", "1 2:1 1", "1 0:2 2")
	over("2 1:2 1", "1 2:1 1", "2 0:2 1")
	over("2:1 1", "1 2:2", "1:1 2")
	over("1 2:1", "2:2 1", "2 1:1")

	assertPanics(t, "map desc mismatch", func() {
		mkDesc(t, "4 0:1").MapDesc(mkDesc(t, "5"), false)
	})
	assertPanics(t, "map desc mismatch empty other", func() {
		mkDesc(t, "5").MapDesc(mkDesc(t, "6"), false)
	})
	base := mkDesc(t, "4 0:1")
	empty := mkDesc(t, "4")
	if got := base.MapDesc(empty, false); got != base {
		t.Fatal("MapDesc with empty other did not return receiver")
	}
}

func TestChangeSetComposeApply(t *testing.T) {
	doc10 := NewText([]byte("0123456789"))
	tests := []struct {
		name string
		a    *ChangeSet
		b    *ChangeSet
		want string
	}{
		{
			name: "compose delete after insert",
			a:    NewChangeSet(doc10, ChangeSpec{From: 8, To: 8, Insert: []byte("ABCD")}),
			b:    NewChangeSet(NewText([]byte("01234567ABCD89")), ChangeSpec{From: 8, To: 11}),
			want: "01234567D89",
		},
		{
			name: "compose multiple",
			a: NewChangeSet(doc10,
				ChangeSpec{From: 2, To: 2, Insert: []byte("hi")},
				ChangeSpec{From: 8, To: 8, Insert: []byte("ok")},
			),
			b: NewChangeSet(NewText([]byte("01hi234567ok89")),
				ChangeSpec{From: 4, To: 4, Insert: []byte("!")},
				ChangeSpec{From: 6, To: 8},
				ChangeSpec{From: 12, To: 12, Insert: []byte("?")},
			),
			want: "01hi!2367ok?89",
		},
		{
			name: "clip inserted strings on compose",
			a: NewChangeSet(doc10,
				ChangeSpec{From: 2, To: 2, Insert: []byte("abc")},
				ChangeSpec{From: 4, To: 4, Insert: []byte("def")},
			),
			b:    NewChangeSet(NewText([]byte("01abc23def456789")), ChangeSpec{From: 4, To: 8}),
			want: "01abef456789",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.a.Compose(tt.b).Apply(doc10)
			equalBytes(t, got.Bytes(), tt.want)
			equalBytes(t, doc10.Bytes(), "0123456789")
			// ComposeDesc agrees on the shape.
			d := tt.a.ComposeDesc(tt.b.Desc())
			if d.Len() != tt.a.Len() || d.NewLen() != tt.b.NewLen() {
				t.Fatalf("composed desc lens = %d/%d", d.Len(), d.NewLen())
			}
		})
	}
}

func TestComposeAndMapShortcuts(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	cs := NewChangeSet(doc, ChangeSpec{From: 2, To: 4, Insert: []byte("X")})
	empty := NewChangeSet(doc)
	afterLen := NewText([]byte("01X456789")) // len 9 = cs.NewLen()
	after10 := NewChangeSet(doc, ChangeSpec{From: 0, To: 1})
	if got := cs.Compose(NewChangeSet(afterLen)); got != cs {
		t.Fatal("Compose with empty other did not return receiver")
	}
	if got := NewChangeSet(doc).Compose(after10); got != after10 {
		t.Fatal("empty.Compose did not return other")
	}
	if got := cs.Map(empty.Desc(), false); got != cs {
		t.Fatal("Map with empty other did not return receiver")
	}
	if d := cs.ComposeDesc(NewChangeSet(afterLen).Desc()); d != &cs.desc {
		t.Fatal("ComposeDesc with empty other did not return receiver desc")
	}
	otherDesc := cs.Desc()
	if got := empty.ComposeDesc(otherDesc); got != otherDesc {
		t.Fatal("empty.ComposeDesc did not return other")
	}
	if d := cs.MapDesc(empty.Desc(), false); d != &cs.desc {
		t.Fatal("MapDesc with empty other did not return receiver desc")
	}
	// Up-front length checks fire even when a shortcut would apply.
	assertPanics(t, "compose empty mismatch", func() {
		NewChangeSet(doc).Compose(NewChangeSet(NewText([]byte("01234")), ChangeSpec{From: 0, To: 1}))
	})
	assertPanics(t, "compose mismatch", func() {
		cs.Compose(NewChangeSet(NewText([]byte("01234")), ChangeSpec{From: 0, To: 1}))
	})
	assertPanics(t, "compose desc mismatch", func() {
		cs.ComposeDesc(NewChangeSet(NewText([]byte("01234"))).Desc())
	})
	assertPanics(t, "map mismatch", func() {
		cs.Map(NewChangeSet(NewText([]byte("01234"))).Desc(), false)
	})
	assertPanics(t, "map empty mismatch", func() {
		cs.Map(NewChangeSet(NewText([]byte("01234"))).Desc(), true)
	})
	assertPanics(t, "map desc mismatch", func() {
		cs.MapDesc(NewChangeSet(NewText([]byte("01234"))).Desc(), false)
	})
}

func TestChangeSetMapConvergence(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	set0 := NewChangeSet(doc,
		ChangeSpec{From: 5, To: 5, Insert: []byte("hi")},
		ChangeSpec{From: 8, To: 10},
	)
	set1 := NewChangeSet(doc,
		ChangeSpec{From: 10, To: 10, Insert: []byte("ok")},
		ChangeSpec{From: 6, To: 7},
	)
	got := set0.Compose(set1.Map(set0.Desc(), false)).Apply(doc)
	equalBytes(t, got.Bytes(), "01234hi57ok")

	// A.Compose(B.Map(A)) and B.Compose(A.Map(B, true)) produce the same doc.
	cases := []struct {
		name string
		a, b []ChangeSpec
	}{
		{
			name: "disjoint insertions",
			a:    []ChangeSpec{{From: 2, To: 2, Insert: []byte("A")}},
			b:    []ChangeSpec{{From: 7, To: 7, Insert: []byte("B")}},
		},
		{
			name: "same position insertions",
			a:    []ChangeSpec{{From: 4, To: 4, Insert: []byte("A")}},
			b:    []ChangeSpec{{From: 4, To: 4, Insert: []byte("BB")}},
		},
		{
			name: "overlapping replacements",
			a:    []ChangeSpec{{From: 1, To: 5, Insert: []byte("XY")}},
			b:    []ChangeSpec{{From: 3, To: 8, Insert: []byte("Z")}},
		},
		{
			name: "insertion inside deletion",
			a:    []ChangeSpec{{From: 2, To: 6}},
			b:    []ChangeSpec{{From: 4, To: 4, Insert: []byte("mid")}},
		},
		{
			name: "multiple edits",
			a: []ChangeSpec{
				{From: 0, To: 2, Insert: []byte("a")},
				{From: 6, To: 6, Insert: []byte("b")},
			},
			b: []ChangeSpec{
				{From: 3, To: 5},
				{From: 8, To: 10, Insert: []byte("c")},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := NewChangeSet(doc, tc.a...)
			b := NewChangeSet(doc, tc.b...)
			ab := a.Compose(b.Map(a.Desc(), false))
			ba := b.Compose(a.Map(b.Desc(), true))
			equalBytes(t, ab.Apply(doc).Bytes(), string(ba.Apply(doc).Bytes()))
		})
	}

	// Same-position insert tie-break: before=false treats the other set as
	// coming first (A's text, then B's); before=true puts the mapped text
	// first (B's text, then A's).
	a := NewChangeSet(doc, ChangeSpec{From: 1, To: 1, Insert: []byte("A")})
	b := NewChangeSet(doc, ChangeSpec{From: 1, To: 1, Insert: []byte("B")})
	equalBytes(t, a.Compose(b.Map(a.Desc(), false)).Apply(doc).Bytes(), "0AB123456789")
	equalBytes(t, b.Compose(a.Map(b.Desc(), true)).Apply(doc).Bytes(), "0AB123456789")
	equalBytes(t, a.Compose(b.Map(a.Desc(), true)).Apply(doc).Bytes(), "0BA123456789")
	equalBytes(t, b.Compose(a.Map(b.Desc(), false)).Apply(doc).Bytes(), "0BA123456789")
}

func TestInvert(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	cs := NewChangeSet(doc,
		ChangeSpec{From: 5, To: 5, Insert: []byte("hi")},
		ChangeSpec{From: 8, To: 10},
	)
	changed := cs.Apply(doc)
	inv := cs.Invert(doc)
	restored := inv.Apply(changed)
	equalBytes(t, restored.Bytes(), "0123456789")
	equalBytes(t, doc.Bytes(), "0123456789")
	if got, want := descString(inv.Desc()), descString(cs.InvertedDesc()); got != want {
		t.Fatalf("invert desc = %q, want %q", got, want)
	}
	if inv.Len() != cs.NewLen() || inv.NewLen() != cs.Len() {
		t.Fatalf("inverted lens = %d/%d", inv.Len(), inv.NewLen())
	}

	// Delete inverted inserts the deleted text.
	del := NewChangeSet(NewText([]byte("hello world")), ChangeSpec{From: 5, To: 11})
	invDel := del.Invert(NewText([]byte("hello world")))
	equalBytes(t, invDel.Apply(NewText([]byte("hello"))).Bytes(), "hello world")

	// Pure insert inverted is a deletion with no inserted text.
	ins := NewChangeSet(NewText([]byte("ab")), ChangeSpec{From: 1, To: 1, Insert: []byte("XYZ")})
	invIns := ins.Invert(NewText([]byte("ab")))
	if got, want := descString(invIns.Desc()), "1 3:0 1"; got != want {
		t.Fatalf("inverted insert desc = %q, want %q", got, want)
	}
	if len(invIns.inserted) != 0 {
		t.Fatalf("inverted insert inserted = %v, want none", invIns.inserted)
	}
	equalBytes(t, invIns.Apply(NewText([]byte("aXYZb"))).Bytes(), "ab")

	// Empty set inverts to empty.
	empty := NewChangeSet(doc)
	invEmpty := empty.Invert(doc)
	if !invEmpty.Empty() || invEmpty.Len() != 10 {
		t.Fatalf("inverted empty: empty=%v len=%d", invEmpty.Empty(), invEmpty.Len())
	}

	assertPanics(t, "invert length mismatch", func() { cs.Invert(NewText([]byte("short"))) })
	assertPanics(t, "invert nil doc", func() { cs.Invert(nil) })
}

func TestValidate(t *testing.T) {
	doc := NewText([]byte("hello world"))
	cs := NewChangeSet(doc,
		ChangeSpec{From: 0, To: 5, Insert: []byte("HELLO")},
		ChangeSpec{From: 6, To: 11},
	)
	if err := cs.Validate(doc); err != nil {
		t.Fatalf("valid change set returned %v", err)
	}
	if err := NewChangeSet(doc).Validate(doc); err != nil {
		t.Fatalf("empty change set returned %v", err)
	}
	var nilDoc *Text
	if err := cs.Validate(nilDoc); !errors.Is(err, ErrLengthMismatch) {
		t.Fatalf("nil doc error = %v, want ErrLengthMismatch", err)
	}

	err := cs.Validate(NewText([]byte("short")))
	if !errors.Is(err, ErrLengthMismatch) {
		t.Fatalf("length mismatch error = %v", err)
	}
	if !strings.Contains(err.Error(), "11") || !strings.Contains(err.Error(), "5") {
		t.Fatalf("length mismatch error lacks lengths: %v", err)
	}

	// Mid-rune boundaries constructed through JSON decoding.
	multi := NewText([]byte("aé")) // len 3: 'a' at 0, 'é' at 1..3
	midEnd := new(ChangeSet)
	if err := midEnd.UnmarshalJSON([]byte("[[2,\"x\"],1]")); err != nil {
		t.Fatalf("unmarshal mid-rune end set: %v", err)
	}
	if err := midEnd.Validate(multi); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("mid-rune end error = %v", err)
	}
	midStart := new(ChangeSet)
	if err := midStart.UnmarshalJSON([]byte("[2,[1]]")); err != nil {
		t.Fatalf("unmarshal mid-rune start set: %v", err)
	}
	if err := midStart.Validate(multi); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("mid-rune start error = %v", err)
	}

	// Invalid inserted text built directly (decoders reject these inputs).
	badUTF8 := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{0, 1}},
		inserted: [][]byte{{0xff}},
	}
	if err := badUTF8.Validate(NewText(nil)); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("invalid UTF-8 error = %v", err)
	}
	withCR := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{0, 1}},
		inserted: [][]byte{[]byte("\r")},
	}
	if err := withCR.Validate(NewText(nil)); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("CR error = %v", err)
	}
	missing := &ChangeSet{desc: ChangeDesc{sections: []int32{0, 2}}}
	if err := missing.Validate(NewText(nil)); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("missing text error = %v", err)
	}
	wrongLen := &ChangeSet{
		desc:     ChangeDesc{sections: []int32{0, 2}},
		inserted: [][]byte{[]byte("x")},
	}
	if err := wrongLen.Validate(NewText(nil)); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("wrong text length error = %v", err)
	}
}

func TestShapeForwarding(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	cs := NewChangeSet(doc,
		ChangeSpec{From: 4, To: 4, Insert: []byte("ok")},
		ChangeSpec{From: 6, To: 8},
	)
	desc := cs.Desc()
	if cs.Len() != desc.Len() || cs.NewLen() != desc.NewLen() || cs.Empty() != desc.Empty() {
		t.Fatal("shape mismatch between ChangeSet and Desc")
	}
	if cs.Len() != 10 || cs.NewLen() != 10 || cs.Empty() {
		t.Fatalf("shape = %d/%d/%v", cs.Len(), cs.NewLen(), cs.Empty())
	}
	if got, want := cs.MapPos(5, -1), desc.MapPos(5, -1); got != want {
		t.Fatalf("MapPos = %d, want %d", got, want)
	}
	m1, ok1 := cs.MapPosMode(5, 1, MapTrackDel)
	m2, ok2 := desc.MapPosMode(5, 1, MapTrackDel)
	if m1 != m2 || ok1 != ok2 {
		t.Fatalf("MapPosMode = (%d,%v), want (%d,%v)", m1, ok1, m2, ok2)
	}
	if cs.TouchesRange(0, 10) != desc.TouchesRange(0, 10) {
		t.Fatal("TouchesRange mismatch")
	}
	if descString(cs.InvertedDesc()) != descString(desc.InvertedDesc()) {
		t.Fatal("InvertedDesc mismatch")
	}
	if descString(cs.ComposeDesc(mkDesc(t, "10"))) != descString(cs.Desc()) {
		t.Fatal("ComposeDesc with no-op desc mismatch")
	}
	if descString(cs.MapDesc(mkDesc(t, "10"), false)) != descString(cs.Desc()) {
		t.Fatal("MapDesc with no-op desc mismatch")
	}
	var g1, g2 []Gap
	for g := range cs.Gaps() {
		g1 = append(g1, g)
	}
	for g := range desc.Gaps() {
		g2 = append(g2, g)
	}
	if !slices.Equal(g1, g2) {
		t.Fatalf("Gaps mismatch: %v vs %v", g1, g2)
	}
	var r1, r2 []ChangedRange
	for r := range cs.ChangedRanges(false) {
		r1 = append(r1, r)
	}
	for r := range desc.ChangedRanges(false) {
		r2 = append(r2, r)
	}
	if !slices.Equal(r1, r2) {
		t.Fatalf("ChangedRanges mismatch: %v vs %v", r1, r2)
	}
	if _, ok := cs.MapPosMode(0, 0, MapSimple); !ok {
		t.Fatal("MapPosMode Simple returned !ok")
	}
}

func TestMapModesZeroValue(t *testing.T) {
	var mm MapMode
	if mm != MapTrackDel {
		t.Fatalf("zero MapMode = %v, want MapTrackDel", mm)
	}
	desc := mkDesc(t, "4 4:0 4")
	if _, ok := desc.MapPosMode(5, 0, mm); ok {
		t.Fatal("zero MapMode did not track deletion")
	}
	if _, ok := desc.MapPosMode(4, 0, MapSimple); !ok {
		t.Fatal("MapSimple dropped position")
	}
	// Unknown mode behaves like Simple in the initial guard.
	if got, ok := desc.MapPosMode(4, 0, MapMode(99)); !ok || got != 4 {
		t.Fatalf("unknown mode = (%d,%v)", got, ok)
	}
}

func TestBinaryRoundTrip(t *testing.T) {
	doc := NewText([]byte("0123456789\nabc\n"))
	cs := NewChangeSet(doc,
		ChangeSpec{From: 0, To: 3, Insert: []byte("hi\nthere")},
		ChangeSpec{From: 7, To: 9},
		ChangeSpec{From: 12, To: 12, Insert: []byte("é")},
	)
	desc := cs.Desc()
	data, err := desc.MarshalBinary()
	if err != nil {
		t.Fatalf("Desc.MarshalBinary: %v", err)
	}
	if len(data) == 0 || data[0] != binaryFormatVersion {
		t.Fatalf("desc binary header = %v", data)
	}
	var gotDesc ChangeDesc
	if err := gotDesc.UnmarshalBinary(data); err != nil {
		t.Fatalf("Desc.UnmarshalBinary: %v", err)
	}
	if descString(&gotDesc) != descString(desc) {
		t.Fatalf("desc round trip = %q, want %q", descString(&gotDesc), descString(desc))
	}

	setData, err := cs.MarshalBinary()
	if err != nil {
		t.Fatalf("Set.MarshalBinary: %v", err)
	}
	var gotSet ChangeSet
	if err := gotSet.UnmarshalBinary(setData); err != nil {
		t.Fatalf("Set.UnmarshalBinary: %v", err)
	}
	if descString(gotSet.Desc()) != descString(cs.Desc()) {
		t.Fatalf("set desc round trip = %q, want %q",
			descString(gotSet.Desc()), descString(cs.Desc()))
	}
	equalBytes(t, gotSet.Apply(doc).Bytes(), string(cs.Apply(doc).Bytes()))

	// Empty desc/set encodings.
	emptyDescBytes, err := mkDesc(t, "").MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(emptyDescBytes, []byte{binaryFormatVersion}) {
		t.Fatalf("empty desc binary = %v, want [1]", emptyDescBytes)
	}
	emptySet := NewChangeSet(NewText(nil))
	emptySetBytes, err := emptySet.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(emptySetBytes, []byte{binaryFormatVersion}) {
		t.Fatalf("empty set binary = %v, want [1]", emptySetBytes)
	}
	var decodedEmpty ChangeSet
	if err := decodedEmpty.UnmarshalBinary(emptySetBytes); err != nil {
		t.Fatalf("empty round trip: %v", err)
	}
	if !decodedEmpty.Empty() || decodedEmpty.Len() != 0 {
		t.Fatal("decoded empty set is not empty")
	}

	// Unchanged set keeps its length.
	unchanged := NewChangeSet(doc)
	uData, err := unchanged.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(uData, []byte{binaryFormatVersion, 15, 0}) {
		t.Fatalf("unchanged binary = %v", uData)
	}
	var gotUnchanged ChangeSet
	if err := gotUnchanged.UnmarshalBinary(uData); err != nil {
		t.Fatal(err)
	}
	if !gotUnchanged.Empty() || gotUnchanged.Len() != doc.Len() {
		t.Fatalf("decoded unchanged: empty=%v len=%d", gotUnchanged.Empty(), gotUnchanged.Len())
	}
}

func mustUvarints(t *testing.T, first []byte, vals ...uint64) []byte {
	t.Helper()
	out := append([]byte(nil), first...)
	for _, v := range vals {
		out = binary.AppendUvarint(out, v)
	}
	return out
}

type binCase struct {
	name     string
	data     []byte
	sentinel error
}

func checkDescBinaryError(t *testing.T, data []byte, want error) {
	t.Helper()
	const before = "3 2:1 5"
	d := mkDesc(t, before)
	err := d.UnmarshalBinary(data)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	if got := descString(d); got != before {
		t.Fatalf("receiver changed on error: %q, want %q", got, before)
	}
}

func checkSetBinaryError(t *testing.T, data []byte, want error) {
	t.Helper()
	s := NewChangeSet(NewText([]byte("0123456789")), ChangeSpec{From: 2, To: 4, Insert: []byte("xy")})
	before := descString(s.Desc())
	err := s.UnmarshalBinary(data)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	if got := descString(s.Desc()); got != before {
		t.Fatalf("receiver changed on error: %q, want %q", got, before)
	}
}

func TestBinaryMalformedDesc(t *testing.T) {
	cases := []binCase{
		{"empty", nil, nil},
		{"wrong version", mustUvarints(t, []byte{2}, 1, 0), nil},
		{"truncated length varint", []byte{binaryFormatVersion, 0x80}, nil},
		{"missing ins varint", []byte{binaryFormatVersion, 5}, nil},
		{"invalid ins varint", []byte{binaryFormatVersion, 5, 0x80}, nil},
		{"length overflow", mustUvarints(t, []byte{binaryFormatVersion}, math.MaxInt32+1, 0), nil},
		{"ins overflow", mustUvarints(t, []byte{binaryFormatVersion}, 0, math.MaxInt32+2), nil},
		{"zero-length unchanged section", []byte{binaryFormatVersion, 5, 0, 0, 0}, nil},
		{"uvarint overflow", []byte{binaryFormatVersion, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x02, 0}, nil},
		{"cumulative old overflow", mustUvarints(t, []byte{binaryFormatVersion}, math.MaxInt32, 0, 1, 0), nil},
		{"cumulative new overflow", mustUvarints(t, []byte{binaryFormatVersion}, 1, math.MaxInt32+1, 1, 0), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkDescBinaryError(t, tc.data, tc.sentinel)
		})
	}
}

func TestBinaryMalformedSet(t *testing.T) {
	cases := []binCase{
		{"empty", nil, nil},
		{"wrong version", mustUvarints(t, []byte{9}, 1, 0), nil},
		{"truncated length varint", []byte{binaryFormatVersion, 0x80}, nil},
		{"missing ins varint", []byte{binaryFormatVersion, 5}, nil},
		{"length overflow", mustUvarints(t, []byte{binaryFormatVersion}, math.MaxInt32+1, 0), nil},
		{"zero-length unchanged section", []byte{binaryFormatVersion, 5, 0, 0, 0}, nil},
		{"truncated inserted text", []byte{binaryFormatVersion, 0, 3, 'a'}, nil},
		{"invalid utf8 inserted", []byte{binaryFormatVersion, 0, 2, 0xff}, ErrInvalidText},
		{"CR in inserted", []byte{binaryFormatVersion, 0, 2, '\r'}, ErrInvalidText},
		{"cumulative old overflow", mustUvarints(t, []byte{binaryFormatVersion}, math.MaxInt32, 0, 1, 0), nil},
		{"cumulative new overflow", mustUvarints(t, []byte{binaryFormatVersion, 0, 2, 'a'}, math.MaxInt32, 0), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkSetBinaryError(t, tc.data, tc.sentinel)
		})
	}
}

func TestBinaryRoundTripUnicode(t *testing.T) {
	// Round trip preserves non-ASCII and multi-line inserted text exactly.
	text := NewText([]byte("héllo\nwörld"))
	cs := NewChangeSet(text, ChangeSpec{From: 1, To: 3, Insert: []byte("é\n日")})
	data, err := cs.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	var got ChangeSet
	if err := got.UnmarshalBinary(data); err != nil {
		t.Fatal(err)
	}
	equalBytes(t, got.Apply(text).Bytes(), string(cs.Apply(text).Bytes()))
}

func TestJSONChangeDesc(t *testing.T) {
	desc := mkDesc(t, "5 3:5 12")
	data, err := desc.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if string(data) != "[5,-1,3,5,12,-1]" {
		t.Fatalf("JSON = %s", data)
	}
	var got ChangeDesc
	if err := got.UnmarshalJSON(data); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if descString(&got) != descString(desc) {
		t.Fatalf("round trip = %q, want %q", descString(&got), descString(desc))
	}
	emptyJSON, err := mkDesc(t, "").MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if string(emptyJSON) != "[]" {
		t.Fatalf("empty JSON = %s", emptyJSON)
	}
	var gotEmpty ChangeDesc
	if err := gotEmpty.UnmarshalJSON(emptyJSON); err != nil {
		t.Fatal(err)
	}
	if !gotEmpty.Empty() {
		t.Fatal("decoded empty desc is not Empty")
	}
	// Whitespace around the array is accepted.
	var spaced ChangeDesc
	if err := spaced.UnmarshalJSON([]byte(" [ 1 , 2 ] ")); err != nil {
		t.Fatalf("spaced JSON: %v", err)
	}
	if got, want := descString(&spaced), "1:2"; got != want {
		t.Fatalf("spaced = %q, want %q", got, want)
	}

	bad := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"null", []byte("null")},
		{"object", []byte("{}")},
		{"string", []byte(`"x"`)},
		{"number", []byte("123")},
		{"bool", []byte("true")},
		{"odd length", []byte("[1]")},
		{"trailing comma", []byte("[1,2,]")},
		{"float", []byte("[1.5,2]")},
		{"exponent", []byte("[1e2,-1]")},
		{"string element", []byte(`["1",2]`)},
		{"bool element", []byte("[1,true]")},
		{"null element", []byte("[1,null]")},
		{"nested array element", []byte("[[1],2]")},
		{"negative length", []byte("[-1,2]")},
		{"replacement below -1", []byte("[1,-2]")},
		{"length overflow", []byte("[2147483648,-1]")},
		{"replacement overflow", []byte("[1,2147483648]")},
		{"cumulative old overflow", []byte("[2147483647,-1,1,-1]")},
		{"cumulative new overflow", []byte("[1,2147483647,0,1]")},
		{"zero-length unchanged section", []byte("[5,-1,0,-1]")},
		{"trailing garbage", []byte("[1,2]x")},
		{"invalid utf8", append([]byte("[1,2]"), 0xff)},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			d := mkDesc(t, "3 2:1 5")
			if err := d.UnmarshalJSON(tc.data); err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := descString(d); got != descString(mkDesc(t, "3 2:1 5")) {
				t.Fatalf("receiver changed on error: %q", got)
			}
		})
	}
}

func TestJSONChangeSetMarshal(t *testing.T) {
	doc20 := NewText(bytes.Repeat([]byte("x"), 20))
	doc10 := NewText([]byte("0123456789"))
	tests := []struct {
		name     string
		doc      *Text
		specs    []ChangeSpec
		wantJSON string
	}{
		{
			name:     "replace",
			doc:      doc20,
			specs:    []ChangeSpec{{From: 5, To: 8, Insert: []byte("hello")}},
			wantJSON: `[5,[3,"hello"],12]`,
		},
		{
			name:     "insert multi-line",
			doc:      doc10,
			specs:    []ChangeSpec{{From: 5, To: 5, Insert: []byte("a\nb")}},
			wantJSON: `[5,[0,"a","b"],5]`,
		},
		{
			name:     "delete",
			doc:      doc10,
			specs:    []ChangeSpec{{From: 5, To: 7}},
			wantJSON: `[5,[2],3]`,
		},
		{
			name:     "unchanged",
			doc:      doc10,
			wantJSON: `[10]`,
		},
		{
			name:     "empty document",
			doc:      NewText(nil),
			wantJSON: `[]`,
		},
		{
			name:     "escaped text",
			doc:      NewText([]byte("ab")),
			specs:    []ChangeSpec{{From: 1, To: 1, Insert: []byte(`"q\z` + "\n" + `x`)}},
			wantJSON: `[1,[0,"\"q\\z","x"],1]`,
		},
		{
			name:     "unicode",
			doc:      NewText([]byte("ab")),
			specs:    []ChangeSpec{{From: 1, To: 1, Insert: []byte("é\n日本")}},
			wantJSON: `[1,[0,"é","日本"],1]`,
		},
		{
			name:     "insert with trailing newline",
			doc:      NewText([]byte("ab")),
			specs:    []ChangeSpec{{From: 2, To: 2, Insert: []byte("x\n")}},
			wantJSON: `[2,[0,"x",""]]`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs := NewChangeSet(tt.doc, tt.specs...)
			data, err := cs.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON: %v", err)
			}
			if string(data) != tt.wantJSON {
				t.Fatalf("JSON = %s, want %s", data, tt.wantJSON)
			}
			var got ChangeSet
			if err := got.UnmarshalJSON(data); err != nil {
				t.Fatalf("UnmarshalJSON: %v", err)
			}
			if descString(got.Desc()) != descString(cs.Desc()) {
				t.Fatalf("desc round trip = %q, want %q",
					descString(got.Desc()), descString(cs.Desc()))
			}
			if got.Len() != cs.Len() || got.NewLen() != cs.NewLen() {
				t.Fatalf("lens = %d/%d, want %d/%d", got.Len(), got.NewLen(), cs.Len(), cs.NewLen())
			}
			equalBytes(t, got.Apply(tt.doc).Bytes(), string(cs.Apply(tt.doc).Bytes()))
		})
	}
}

func decodeSetAndApply(t *testing.T, jsonText, initial, want string, wantLen, wantNewLen int) {
	t.Helper()
	var cs ChangeSet
	if err := cs.UnmarshalJSON([]byte(jsonText)); err != nil {
		t.Fatalf("UnmarshalJSON(%s): %v", jsonText, err)
	}
	if cs.Len() != wantLen || cs.NewLen() != wantNewLen {
		t.Fatalf("%s lens = %d/%d, want %d/%d", jsonText, cs.Len(), cs.NewLen(), wantLen, wantNewLen)
	}
	doc := NewText([]byte(initial))
	equalBytes(t, cs.Apply(doc).Bytes(), want)
}

func TestJSONChangeSetDecode(t *testing.T) {
	decodeSetAndApply(t, `[2,[1,"a","b"],2]`, "01234", "01a\nb34", 5, 7)
	decodeSetAndApply(t, `[5,[2],3]`, "0123456789", "01234789", 10, 8)
	decodeSetAndApply(t, `[10]`, "0123456789", "0123456789", 10, 10)
	decodeSetAndApply(t, `[]`, "", "", 0, 0)
	decodeSetAndApply(t, `[1,[0,""],2]`, "abc", "abc", 3, 3)
	decodeSetAndApply(t, `[1,2]`, "abc", "abc", 3, 3)
}

func checkSetJSONError(t *testing.T, data []byte, want error) {
	t.Helper()
	cs := NewChangeSet(NewText([]byte("0123456789")), ChangeSpec{From: 2, To: 4, Insert: []byte("xy")})
	before := descString(cs.Desc())
	err := cs.UnmarshalJSON(data)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	if got := descString(cs.Desc()); got != before {
		t.Fatalf("receiver changed on error: %q, want %q", got, before)
	}
}

func TestJSONChangeSetMalformed(t *testing.T) {
	cases := []binCase{
		{"empty", nil, nil},
		{"null", []byte("null"), nil},
		{"object", []byte("{}"), nil},
		{"string", []byte(`"x"`), nil},
		{"number", []byte("123"), nil},
		{"float part", []byte("[1.5]"), nil},
		{"exponent part", []byte("[1e2]"), nil},
		{"negative part", []byte("[-1]"), nil},
		{"overflow part", []byte("[2147483648]"), nil},
		{"null part", []byte("[null]"), nil},
		{"bool part", []byte("[true]"), nil},
		{"string part", []byte(`["x"]`), nil},
		{"empty inner", []byte("[[]]"), nil},
		{"empty inner with others", []byte("[1,[]]"), nil},
		{"non-string line", []byte("[[1,2]]"), nil},
		{"bool line", []byte("[[1,true]]"), nil},
		{"array line", []byte("[[1,[2]]]"), nil},
		{"negative inner length", []byte("[[-1]]"), nil},
		{"overflow inner length", []byte("[[2147483648]]"), nil},
		{"newline in line", []byte(`[[1,"a\nb"]]`), ErrInvalidText},
		{"CR in line", []byte(`[[1,"a\rb"]]`), ErrInvalidText},
		{"empty inner element", []byte("[[1,]]"), nil},
		{"cumulative old overflow", []byte("[2147483647,1]"), nil},
		{"zero-length unchanged section", []byte("[5,0]"), nil},
		{"trailing garbage", []byte("[1] x"), nil},
		{"invalid utf8 outside string", append([]byte("[]"), 0xff), nil},
		{"invalid utf8 inside string", append(append([]byte(`[[0,"`), 0xff), '"', ']', ']'), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkSetJSONError(t, tc.data, tc.sentinel)
		})
	}
}

func TestImmutabilityAliasing(t *testing.T) {
	doc := NewText([]byte("0123456789"))
	a := NewChangeSet(doc, ChangeSpec{From: 2, To: 2, Insert: []byte("abc")})
	b := NewChangeSet(doc, ChangeSpec{From: 2, To: 2, Insert: []byte("def")})
	// Result slices do not share storage with inputs.
	mapped := b.Map(a.Desc(), false)
	composed := a.Compose(mapped)
	equalBytes(t, composed.Apply(doc).Bytes(), "01abcdef23456789")
	other := b.Compose(a.Map(b.Desc(), true))
	equalBytes(t, other.Apply(doc).Bytes(), "01abcdef23456789")

	// Mutating a spec buffer after construction does not affect the set.
	buf := []byte("hello")
	cs := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: buf})
	buf[0] = 'J'
	equalBytes(t, cs.Apply(doc).Bytes(), "hello0123456789")

	// Mutating a []byte copy of text returned by Changes does not corrupt the
	// set: Inserted is an immutable string view.
	var first Change
	for ch := range cs.Changes(false) {
		first = ch
		break
	}
	copied := []byte(first.Inserted)
	if len(copied) != len("hello") {
		t.Fatalf("Inserted len %d != %d", len(copied), len("hello"))
	}
	copied[0] = 'J'
	var again Change
	for ch := range cs.Changes(false) {
		again = ch
		break
	}
	if again.Inserted != "hello" {
		t.Fatalf("stored inserted text mutated: %q", again.Inserted)
	}

	// Desc() shares sections read-only; mutating the source change set is
	// impossible because it is immutable.
	d1 := cs.Desc()
	d2 := cs.Desc()
	if len(d1.sections) != len(d2.sections) {
		t.Fatal("Desc sections differ in length")
	}
	if descString(d1) != descString(cs.Desc()) {
		t.Fatal("Desc changed between calls")
	}

	// Invert of an insertion is a deletion with no inserted text.
	inv := a.Invert(doc)
	for ch := range inv.Changes(false) {
		if ch.Inserted != "" {
			t.Fatalf("inverted insertion inserted = %q, want empty", ch.Inserted)
		}
	}
	equalBytes(t, inv.Apply(a.Apply(doc)).Bytes(), "0123456789")

	// Invert of a replacement inserts the deleted bytes taken from doc.Slice.
	rep := NewChangeSet(doc, ChangeSpec{From: 2, To: 5, Insert: []byte("X")})
	invRep := rep.Invert(doc)
	var repChange Change
	for ch := range invRep.Changes(false) {
		repChange = ch
		break
	}
	if repChange.Inserted != "234" {
		t.Fatalf("inverted replacement inserted = %q, want %q", repChange.Inserted, "234")
	}
	equalBytes(t, invRep.Apply(rep.Apply(doc)).Bytes(), "0123456789")
}

func TestChangeSetValidateBoundaryCases(t *testing.T) {
	// Empty change set against empty and non-empty documents.
	doc := NewText(nil)
	cs := NewChangeSet(doc)
	if err := cs.Validate(doc); err != nil {
		t.Fatalf("empty validate: %v", err)
	}
	// A change set with only unchanged sections touches no boundaries.
	noop := mkDesc(t, "4")
	_ = noop
	unchanged := new(ChangeSet)
	if err := unchanged.UnmarshalJSON([]byte("[4]")); err != nil {
		t.Fatalf("unmarshal unchanged: %v", err)
	}
	if err := unchanged.Validate(NewText([]byte("abcd"))); err != nil {
		t.Fatalf("unchanged validate: %v", err)
	}
}

func TestComposeDescRoundTripConsistency(t *testing.T) {
	// Composition result applies the same as applying both change sets.
	doc := NewText([]byte("abcdefghij"))
	first := NewChangeSet(doc,
		ChangeSpec{From: 1, To: 4, Insert: []byte("XY")},
		ChangeSpec{From: 7, To: 7, Insert: []byte("ZZ")},
	)
	mid := first.Apply(doc)
	second := NewChangeSet(mid,
		ChangeSpec{From: 0, To: 2},
		ChangeSpec{From: 5, To: 9, Insert: []byte("Q")},
	)
	want := second.Apply(mid)
	got := first.Compose(second).Apply(doc)
	equalBytes(t, got.Bytes(), string(want.Bytes()))
}
