package document

import (
	"bytes"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

// selRange builds a SelectionRange with the default assoc for its direction.
func selRange(anchor, head int) SelectionRange {
	return selectionRangeWithAssoc(anchor, head)
}

// selExpectPanic fails unless fn panics with a message containing substr.
func selExpectPanic(t *testing.T, name, substr string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("%s: expected panic", name)
		}
		if substr != "" {
			if msg := fmt.Sprint(r); !strings.Contains(msg, substr) {
				t.Fatalf("%s: panic %q does not contain %q", name, msg, substr)
			}
		}
	}()
	fn()
}

// selAnchors formats ranges as "anchor/head" strings for comparison.
func selAnchors(ranges []SelectionRange) []string {
	out := make([]string, len(ranges))
	for i, r := range ranges {
		out[i] = fmt.Sprintf("%d/%d", r.Anchor, r.Head)
	}
	return out
}

func TestSelectionRangeFromToEmpty(t *testing.T) {
	tests := []struct {
		name          string
		r             SelectionRange
		from, to      int
		empty         bool
		assocFromHead int8
	}{
		{"empty", SelectionRange{Anchor: 5, Head: 5, Assoc: 0}, 5, 5, true, 0},
		{"forward", SelectionRange{Anchor: 2, Head: 7, Assoc: -1}, 2, 7, false, -1},
		{"reversed", SelectionRange{Anchor: 7, Head: 2, Assoc: 1}, 2, 7, false, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.r.From(); got != tt.from {
				t.Fatalf("From() = %d, want %d", got, tt.from)
			}
			if got := tt.r.To(); got != tt.to {
				t.Fatalf("To() = %d, want %d", got, tt.to)
			}
			if got := tt.r.Empty(); got != tt.empty {
				t.Fatalf("Empty() = %v, want %v", got, tt.empty)
			}
		})
	}
}

func TestSingleSelectionAndZeroSelection(t *testing.T) {
	fwd := SingleSelection(2, 7)
	if fwd.MainIndex() != 0 {
		t.Fatalf("MainIndex() = %d, want 0", fwd.MainIndex())
	}
	if got := fwd.Main(); got != (SelectionRange{Anchor: 2, Head: 7, Assoc: -1}) {
		t.Fatalf("forward Main() = %+v", got)
	}
	rev := SingleSelection(7, 2)
	if got := rev.Main(); got != (SelectionRange{Anchor: 7, Head: 2, Assoc: 1}) {
		t.Fatalf("reversed Main() = %+v", got)
	}
	empty := SingleSelection(4, 4)
	if got := empty.Main(); got != (SelectionRange{Anchor: 4, Head: 4, Assoc: 0}) {
		t.Fatalf("empty Main() = %+v", got)
	}

	var zero Selection
	if got := zero.Ranges(); !slices.Equal(got, []SelectionRange{{}}) {
		t.Fatalf("zero Ranges() = %+v", got)
	}
	if got := zero.Main(); got != (SelectionRange{}) {
		t.Fatalf("zero Main() = %+v", got)
	}
	if got := zero.MainIndex(); got != 0 {
		t.Fatalf("zero MainIndex() = %d", got)
	}

	// Ranges returns a fresh copy that caller mutation cannot affect.
	ranges := fwd.Ranges()
	ranges[0].Anchor = 99
	if got := fwd.Main(); got.Anchor != 2 {
		t.Fatalf("mutating Ranges() copy changed selection: %+v", got)
	}
}

// TestNewSelectionPrimaryRange ports "stores ranges with a primary range"
// from codemirror/state test/test-selection.ts (commit 821d9b7).
func TestNewSelectionPrimaryRange(t *testing.T) {
	sel := NewSelection([]SelectionRange{selRange(0, 1), selRange(3, 2), selRange(4, 5)}, 1)
	main := sel.Main()
	if main.From() != 2 || main.To() != 3 || main.Anchor != 3 || main.Head != 2 {
		t.Fatalf("main = %+v", main)
	}
	if got := strings.Join(selAnchors(sel.Ranges()), ","); got != "0/1,3/2,4/5" {
		t.Fatalf("ranges = %s", got)
	}
	if sel.MainIndex() != 1 {
		t.Fatalf("MainIndex() = %d, want 1", sel.MainIndex())
	}
}

// TestNewSelectionMergeAndSort ports "merges and sorts ranges when
// normalizing" from codemirror/state test/test-selection.ts (commit 821d9b7).
func TestNewSelectionMergeAndSort(t *testing.T) {
	sel := NewSelection([]SelectionRange{
		selRange(10, 12),
		selRange(6, 7),
		selRange(4, 5),
		selRange(3, 4),
		selRange(0, 6),
		selRange(7, 8),
		selRange(9, 13),
		selRange(13, 14),
	}, 0)
	if got := strings.Join(selAnchors(sel.Ranges()), ","); got != "0/6,6/7,7/8,9/13,13/14" {
		t.Fatalf("ranges = %s", got)
	}
	for _, r := range sel.Ranges() {
		if r.Assoc != -1 {
			t.Fatalf("merged forward range %+v has assoc %d, want -1", r, r.Assoc)
		}
	}
}

// TestNewSelectionMergeAdjacentPoints ports "merges adjacent point ranges
// when normalizing" from codemirror/state test/test-selection.ts (commit
// 821d9b7).
func TestNewSelectionMergeAdjacentPoints(t *testing.T) {
	sel := NewSelection([]SelectionRange{
		selRange(10, 12),
		selRange(12, 12),
		selRange(12, 12),
		selRange(10, 10),
		selRange(8, 10),
	}, 0)
	if got := strings.Join(selAnchors(sel.Ranges()), ","); got != "8/10,10/12" {
		t.Fatalf("ranges = %s", got)
	}
}

// TestNewSelectionPreserveDirection ports "preserves the direction of the
// last range when merging" from codemirror/state test/test-selection.ts
// (commit 821d9b7).
func TestNewSelectionPreserveDirection(t *testing.T) {
	sel := NewSelection([]SelectionRange{selRange(0, 2), selRange(10, 1)}, 0)
	ranges := sel.Ranges()
	if len(ranges) != 1 {
		t.Fatalf("ranges = %+v", ranges)
	}
	if got := ranges[0]; got.Anchor != 10 || got.Head != 0 || got.Assoc != 1 {
		t.Fatalf("merged = %+v, want anchor 10 head 0 assoc 1", got)
	}
}

func TestNewSelectionMainTracking(t *testing.T) {
	// Main is the later range and is merged with an earlier one.
	merged := NewSelection([]SelectionRange{
		{Anchor: 5, Head: 10, Assoc: -1},
		{Anchor: 0, Head: 8, Assoc: -1},
	}, 0)
	if merged.MainIndex() != 0 || merged.Main().Anchor != 0 || merged.Main().Head != 10 {
		t.Fatalf("merged main index=%d main=%+v", merged.MainIndex(), merged.Main())
	}

	// Main survives an earlier pair merging.
	sel := NewSelection([]SelectionRange{
		{Anchor: 0, Head: 5, Assoc: -1},
		{Anchor: 6, Head: 10, Assoc: -1},
		{Anchor: 3, Head: 4, Assoc: -1},
	}, 1)
	if sel.MainIndex() != 1 || sel.Main().Anchor != 6 || sel.Main().Head != 10 {
		t.Fatalf("main index=%d main=%+v", sel.MainIndex(), sel.Main())
	}
	if got := strings.Join(selAnchors(sel.Ranges()), ","); got != "0/5,6/10" {
		t.Fatalf("ranges = %s", got)
	}
}

func TestNewSelectionFastPathAndCopy(t *testing.T) {
	input := []SelectionRange{{Anchor: 0, Head: 1, Assoc: -1}, {Anchor: 3, Head: 4, Assoc: -1}}
	sel := NewSelection(input, 1)
	if sel.MainIndex() != 1 {
		t.Fatalf("fast path MainIndex() = %d, want 1", sel.MainIndex())
	}
	if !slices.Equal(sel.Ranges(), input) {
		t.Fatalf("fast path ranges = %+v, want %+v", sel.Ranges(), input)
	}
	input[0].Anchor = 42
	if got := sel.Ranges()[0].Anchor; got != 0 {
		t.Fatalf("selection aliases caller slice: anchor = %d", got)
	}

	// Non-empty ranges touching at a boundary stay separate in the fast path.
	touching := NewSelection([]SelectionRange{{Anchor: 0, Head: 2, Assoc: -1}, {Anchor: 2, Head: 4, Assoc: -1}}, 0)
	if len(touching.Ranges()) != 2 {
		t.Fatalf("touching ranges merged: %+v", touching.Ranges())
	}
}

func TestNewSelectionPanics(t *testing.T) {
	selExpectPanic(t, "empty ranges", "at least one range", func() {
		NewSelection(nil, 0)
	})
	selExpectPanic(t, "negative main", "main index", func() {
		NewSelection([]SelectionRange{{Anchor: 0, Head: 0}}, -1)
	})
	selExpectPanic(t, "main too large", "main index", func() {
		NewSelection([]SelectionRange{{Anchor: 0, Head: 0}}, 1)
	})
	selExpectPanic(t, "assoc too large", "assoc", func() {
		NewSelection([]SelectionRange{{Anchor: 0, Head: 0, Assoc: 2}}, 0)
	})
	selExpectPanic(t, "assoc too small", "assoc", func() {
		NewSelection([]SelectionRange{{Anchor: 0, Head: 0, Assoc: -2}}, 0)
	})
}

func TestSelectionRangeMap(t *testing.T) {
	doc := NewText([]byte("abcdefghij"))
	cdIns := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: []byte("ZZ")}).Desc()
	cdDel := NewChangeSet(doc, ChangeSpec{From: 2, To: 5}).Desc()

	tests := []struct {
		name string
		cd   *ChangeDesc
		in   SelectionRange
		want SelectionRange
	}{
		{"insert empty assoc -1", cdIns, SelectionRange{Anchor: 0, Head: 0, Assoc: -1}, SelectionRange{Anchor: 0, Head: 0, Assoc: -1}},
		{"insert empty assoc 0", cdIns, SelectionRange{Anchor: 0, Head: 0, Assoc: 0}, SelectionRange{Anchor: 2, Head: 2, Assoc: 0}},
		{"insert empty assoc 1", cdIns, SelectionRange{Anchor: 0, Head: 0, Assoc: 1}, SelectionRange{Anchor: 2, Head: 2, Assoc: 1}},
		{"insert forward", cdIns, SelectionRange{Anchor: 1, Head: 4, Assoc: -1}, SelectionRange{Anchor: 3, Head: 6, Assoc: -1}},
		{"insert forward keeps assoc", cdIns, SelectionRange{Anchor: 1, Head: 4, Assoc: 0}, SelectionRange{Anchor: 3, Head: 6, Assoc: 0}},
		{"insert reversed", cdIns, SelectionRange{Anchor: 4, Head: 1, Assoc: 1}, SelectionRange{Anchor: 6, Head: 3, Assoc: 1}},
		{"delete forward", cdDel, SelectionRange{Anchor: 1, Head: 8, Assoc: -1}, SelectionRange{Anchor: 1, Head: 5, Assoc: -1}},
		{"delete empty assoc -1", cdDel, SelectionRange{Anchor: 3, Head: 3, Assoc: -1}, SelectionRange{Anchor: 2, Head: 2, Assoc: -1}},
		{"delete empty assoc 0", cdDel, SelectionRange{Anchor: 3, Head: 3, Assoc: 0}, SelectionRange{Anchor: 2, Head: 2, Assoc: 0}},
		{"delete empty assoc 1", cdDel, SelectionRange{Anchor: 3, Head: 3, Assoc: 1}, SelectionRange{Anchor: 2, Head: 2, Assoc: 1}},
		{"delete collapsed forward", cdDel, SelectionRange{Anchor: 2, Head: 5, Assoc: -1}, SelectionRange{Anchor: 2, Head: 2, Assoc: -1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.in.Map(tt.cd); got != tt.want {
				t.Fatalf("Map() = %+v, want %+v", got, tt.want)
			}
		})
	}
	selExpectPanic(t, "nil change desc", "nil change desc", func() {
		SelectionRange{Anchor: 0, Head: 1, Assoc: -1}.Map(nil)
	})
}

func TestSelectionMap(t *testing.T) {
	doc := NewText([]byte("abcdefghij"))
	cdIns := NewChangeSet(doc, ChangeSpec{From: 0, To: 0, Insert: []byte("ZZ")}).Desc()

	// Main index is preserved through mapping without merging.
	sel := NewSelection([]SelectionRange{
		{Anchor: 0, Head: 1, Assoc: -1},
		{Anchor: 3, Head: 4, Assoc: -1},
	}, 1)
	mapped := sel.Map(cdIns)
	if mapped.MainIndex() != 1 {
		t.Fatalf("MainIndex() = %d, want 1", mapped.MainIndex())
	}
	want := []SelectionRange{{Anchor: 2, Head: 3, Assoc: -1}, {Anchor: 5, Head: 6, Assoc: -1}}
	if got := mapped.Ranges(); !slices.Equal(got, want) {
		t.Fatalf("Ranges() = %+v, want %+v", got, want)
	}

	// Mapping can merge ranges; main follows the merged range.
	cdDel := NewChangeSet(doc, ChangeSpec{From: 1, To: 2}).Desc()
	cursors := NewSelection([]SelectionRange{
		{Anchor: 1, Head: 1, Assoc: -1},
		{Anchor: 2, Head: 2, Assoc: -1},
	}, 1)
	merged := cursors.Map(cdDel)
	if merged.MainIndex() != 0 {
		t.Fatalf("merged MainIndex() = %d, want 0", merged.MainIndex())
	}
	if got := merged.Ranges(); !slices.Equal(got, []SelectionRange{{Anchor: 1, Head: 1, Assoc: 0}}) {
		t.Fatalf("merged Ranges() = %+v", got)
	}

	// Zero Selection maps as a cursor at 0.
	var zero Selection
	zeroMapped := zero.Map(cdIns)
	if got := zeroMapped.Main(); got != (SelectionRange{Anchor: 2, Head: 2, Assoc: 0}) {
		t.Fatalf("zero Map Main() = %+v", got)
	}

	// Empty change returns the receiver unchanged.
	emptyCd := NewChangeSet(doc).Desc()
	same := sel.Map(emptyCd)
	if same.MainIndex() != sel.MainIndex() || !slices.Equal(same.Ranges(), sel.Ranges()) {
		t.Fatalf("Map(empty) changed selection: %+v", same.Ranges())
	}

	selExpectPanic(t, "nil change desc", "nil change desc", func() { sel.Map(nil) })
}

func TestSelectionMarshalBinary(t *testing.T) {
	sel := NewSelection([]SelectionRange{
		{Anchor: 1, Head: 4, Assoc: -1},
		{Anchor: 9, Head: 6, Assoc: 1},
		{Anchor: 12, Head: 12, Assoc: 0},
	}, 1)
	var marshaler encoding.BinaryMarshaler = sel
	data, err := marshaler.MarshalBinary()
	if err != nil {
		t.Fatalf("MarshalBinary: %v", err)
	}
	var decoded Selection
	if err := decoded.UnmarshalBinary(data); err != nil {
		t.Fatalf("UnmarshalBinary: %v", err)
	}
	if decoded.MainIndex() != sel.MainIndex() || !slices.Equal(decoded.Ranges(), sel.Ranges()) {
		t.Fatalf("round trip = %+v main %d, want %+v main %d", decoded.Ranges(), decoded.MainIndex(), sel.Ranges(), sel.MainIndex())
	}

	var zero Selection
	zeroData, err := zero.MarshalBinary()
	if err != nil {
		t.Fatalf("zero MarshalBinary: %v", err)
	}
	var zeroDecoded Selection
	if err := zeroDecoded.UnmarshalBinary(zeroData); err != nil {
		t.Fatalf("zero UnmarshalBinary: %v", err)
	}
	if got := zeroDecoded.Ranges(); !slices.Equal(got, []SelectionRange{{}}) {
		t.Fatalf("zero round trip Ranges() = %+v", got)
	}

	// Normalisation on decode: unordered non-overlapping ranges are sorted.
	raw := []byte{1, 2, 1} // version 1, count 2, main 1
	raw = binary.AppendUvarint(raw, 10)
	raw = binary.AppendUvarint(raw, 12)
	raw = append(raw, 0) // assoc -1
	raw = binary.AppendUvarint(raw, 0)
	raw = binary.AppendUvarint(raw, 5)
	raw = append(raw, 0)
	var unsorted Selection
	if err := unsorted.UnmarshalBinary(raw); err != nil {
		t.Fatalf("unordered UnmarshalBinary: %v", err)
	}
	if unsorted.MainIndex() != 0 {
		t.Fatalf("unordered MainIndex() = %d, want 0", unsorted.MainIndex())
	}
	if got := selAnchors(unsorted.Ranges()); !slices.Equal(got, []string{"0/5", "10/12"}) {
		t.Fatalf("unordered Ranges() = %v", got)
	}
}

func TestSelectionMarshalBinaryErrors(t *testing.T) {
	valid := SingleSelection(2, 5)
	data, err := valid.MarshalBinary()
	if err != nil {
		t.Fatalf("valid MarshalBinary: %v", err)
	}

	// Every proper prefix of a valid encoding must be rejected.
	for i := 0; i < len(data); i++ {
		var dst Selection
		if err := dst.UnmarshalBinary(data[:i]); err == nil {
			t.Fatalf("prefix %d/%d decoded without error", i, len(data))
		}
	}

	overPos := []byte{1, 1, 0}
	overPos = binary.AppendUvarint(overPos, math.MaxInt32+1)
	overPos = binary.AppendUvarint(overPos, 0)
	overPos = append(overPos, 1)

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"bad version", []byte{2, 1, 0, 0, 0, 1}},
		{"zero count", []byte{1, 0, 0}},
		{"truncated main", []byte{1, 1}},
		{"main out of range", []byte{1, 1, 1}},
		{"count exceeds remaining", []byte{1, 10, 0}},
		{"trailing data", append(append([]byte(nil), data...), 0)},
		{"invalid assoc code", []byte{1, 1, 0, 0, 0, 3}},
		{"position above MaxInt32", overPos},
	}
	unchanged := SingleSelection(1, 3)
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dst := unchanged
			if err := dst.UnmarshalBinary(tt.data); err == nil {
				t.Fatalf("UnmarshalBinary(%v) = nil error", tt.data)
			}
			if !slices.Equal(dst.Ranges(), unchanged.Ranges()) || dst.MainIndex() != unchanged.MainIndex() {
				t.Fatalf("receiver changed on error: %+v", dst.Ranges())
			}
		})
	}

	neg := NewSelection([]SelectionRange{{Anchor: -1, Head: 0, Assoc: -1}}, 0)
	if _, err := neg.MarshalBinary(); err == nil {
		t.Fatalf("negative position MarshalBinary = nil error")
	}
	if _, err := neg.MarshalJSON(); err == nil {
		t.Fatalf("negative position MarshalJSON = nil error")
	}
}

func TestSelectionMarshalJSON(t *testing.T) {
	cases := []struct {
		name string
		sel  Selection
		want string
	}{
		{"forward", SingleSelection(1, 3), `{"ranges":[{"anchor":1,"head":3,"assoc":-1}],"main":0}`},
		{"reversed", SingleSelection(5, 2), `{"ranges":[{"anchor":5,"head":2,"assoc":1}],"main":0}`},
		{"empty range", SingleSelection(4, 4), `{"ranges":[{"anchor":4,"head":4,"assoc":0}],"main":0}`},
		{"zero", Selection{}, `{"ranges":[{"anchor":0,"head":0,"assoc":0}],"main":0}`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var marshaler json.Marshaler = tt.sel
			data, err := marshaler.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON: %v", err)
			}
			if string(data) != tt.want {
				t.Fatalf("MarshalJSON = %s, want %s", data, tt.want)
			}
			var decoded Selection
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatalf("UnmarshalJSON: %v", err)
			}
			if decoded.MainIndex() != tt.sel.MainIndex() || !slices.Equal(decoded.Ranges(), tt.sel.Ranges()) {
				t.Fatalf("round trip = %+v, want %+v", decoded.Ranges(), tt.sel.Ranges())
			}
		})
	}

	// Missing assoc defaults to 0.
	var defaultAssoc Selection
	if err := json.Unmarshal([]byte(`{"ranges":[{"anchor":0,"head":1}],"main":0}`), &defaultAssoc); err != nil {
		t.Fatalf("UnmarshalJSON missing assoc: %v", err)
	}
	if got := defaultAssoc.Main(); got != (SelectionRange{Anchor: 0, Head: 1, Assoc: 0}) {
		t.Fatalf("missing assoc range = %+v", got)
	}

	// Unordered overlapping input is normalised and main follows its range.
	var merged Selection
	payload := `{"ranges":[{"anchor":0,"head":2,"assoc":-1},{"anchor":10,"head":1,"assoc":1}],"main":1}`
	if err := json.Unmarshal([]byte(payload), &merged); err != nil {
		t.Fatalf("UnmarshalJSON merged: %v", err)
	}
	if merged.MainIndex() != 0 {
		t.Fatalf("merged MainIndex() = %d, want 0", merged.MainIndex())
	}
	if got := merged.Main(); got != (SelectionRange{Anchor: 10, Head: 0, Assoc: 1}) {
		t.Fatalf("merged Main() = %+v", got)
	}
}

func TestSelectionUnmarshalJSONErrors(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"invalid utf8", []byte{'{', 0xff, '}'}},
		{"null", []byte(`null`)},
		{"array", []byte(`[]`)},
		{"string", []byte(`"x"`)},
		{"missing ranges", []byte(`{"main":0}`)},
		{"missing main", []byte(`{"ranges":[{"anchor":0,"head":1}]}`)},
		{"unknown root field", []byte(`{"ranges":[{"anchor":0,"head":1}],"main":0,"extra":1}`)},
		{"snake_case field", []byte(`{"ranges":[{"anchor":0,"head":1}],"main":0,"main_index":1}`)},
		{"ranges null", []byte(`{"ranges":null,"main":0}`)},
		{"ranges not array", []byte(`{"ranges":{},"main":0}`)},
		{"empty ranges", []byte(`{"ranges":[],"main":0}`)},
		{"range not object", []byte(`{"ranges":[1],"main":0}`)},
		{"range unknown field", []byte(`{"ranges":[{"anchor":0,"head":1,"extra":0}],"main":0}`)},
		{"missing anchor", []byte(`{"ranges":[{"head":1}],"main":0}`)},
		{"missing head", []byte(`{"ranges":[{"anchor":0}],"main":0}`)},
		{"null anchor", []byte(`{"ranges":[{"anchor":null,"head":1}],"main":0}`)},
		{"negative anchor", []byte(`{"ranges":[{"anchor":-1,"head":1}],"main":0}`)},
		{"fractional anchor", []byte(`{"ranges":[{"anchor":1.5,"head":1}],"main":0}`)},
		{"string anchor", []byte(`{"ranges":[{"anchor":"0","head":1}],"main":0}`)},
		{"anchor above MaxInt32", []byte(`{"ranges":[{"anchor":2147483648,"head":1}],"main":0}`)},
		{"assoc too large", []byte(`{"ranges":[{"anchor":0,"head":1,"assoc":2}],"main":0}`)},
		{"assoc too small", []byte(`{"ranges":[{"anchor":0,"head":1,"assoc":-2}],"main":0}`)},
		{"assoc fractional", []byte(`{"ranges":[{"anchor":0,"head":1,"assoc":1.0}],"main":0}`)},
		{"assoc null", []byte(`{"ranges":[{"anchor":0,"head":1,"assoc":null}],"main":0}`)},
		{"negative main", []byte(`{"ranges":[{"anchor":0,"head":1}],"main":-1}`)},
		{"main out of range", []byte(`{"ranges":[{"anchor":0,"head":1}],"main":2}`)},
		{"main fractional", []byte(`{"ranges":[{"anchor":0,"head":1}],"main":0.5}`)},
		{"trailing data", []byte(`{"ranges":[{"anchor":0,"head":1}],"main":0} x`)},
	}
	unchanged := SingleSelection(1, 3)
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dst := unchanged
			err := dst.UnmarshalJSON(tt.data)
			if err == nil {
				t.Fatalf("UnmarshalJSON(%s) = nil error", tt.data)
			}
			if !slices.Equal(dst.Ranges(), unchanged.Ranges()) || dst.MainIndex() != unchanged.MainIndex() {
				t.Fatalf("receiver changed on error: %+v", dst.Ranges())
			}
		})
	}
}

func TestSelectionJSONByteLevelErrors(t *testing.T) {
	// Ensure whitespace-padded valid input still decodes.
	var padded Selection
	if err := json.Unmarshal(bytes.Join([][]byte{
		[]byte(`  `),
		[]byte(`{"ranges":[{"anchor":0,"head":1,"assoc":-1}],"main":0}`),
		[]byte(`  `),
	}, nil), &padded); err != nil {
		t.Fatalf("padded UnmarshalJSON: %v", err)
	}
	if got := padded.Main(); got != (SelectionRange{Anchor: 0, Head: 1, Assoc: -1}) {
		t.Fatalf("padded Main() = %+v", got)
	}
}
