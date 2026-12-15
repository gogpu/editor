// Ported CodeMirror 6 tests for the Text API.
//
// Cases are ported from codemirror/state test/test-text.ts, commit 821d9b7
// (tag 6.6.0). CM6 offsets are UTF-16 code units and its Text stores lines in
// leaves; our Text stores UTF-8 bytes in pieces. Offsets below are therefore
// UTF-8 byte offsets and the fixtures are ASCII where the original relies on
// UTF-16/UTF-8 equivalence (which holds for ASCII). Differences required by
// ADR-001 v2.2 are called out at the test that exercises them.
//
// CodeMirror 6 license notice, kept with the ported cases:
//
// MIT License
//
// Copyright (C) 2018-2021 by Marijn Haverbeke <marijn@haverbeke.berlin> and others
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.

package document

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
)

const (
	cm6Line = "1234567890"

	// cm6LineCount and cm6Lines build the fixture of test-text.ts:
	// 200 lines of 100 digits joined by '\n'.
	cm6Lines = 200
)

func cm6LineText() string {
	return strings.Repeat(cm6Line, 10)
}

func cm6Fixture() (string, *Text) {
	lines := make([]string, cm6Lines)
	for i := range lines {
		lines[i] = cm6LineText()
	}
	text0 := strings.Join(lines, "\n")
	return text0, NewText([]byte(text0))
}

// cm6Depth mirrors depth(node) of test-text.ts: a leaf counts as 1 and every
// internal level adds 1.
func cm6Depth(txt *Text) int {
	if txt.rootIsLeaf {
		return 1
	}
	return int(txt.view().internal(txt.root).height) + 1
}

// chunksString concatenates the chunks of [from, to).
func chunksString(txt *Text, from, to int) string {
	var b strings.Builder
	for c := range txt.Chunks(from, to) {
		b.Write(c)
	}
	return b.String()
}

func TestCM6TextPreservesLength(t *testing.T) {
	text0, doc0 := cm6Fixture()
	if doc0.Len() != len(text0) {
		t.Fatalf("Len = %d, want %d", doc0.Len(), len(text0))
	}
	if want := cm6Lines*100 + (cm6Lines - 1); doc0.Len() != want {
		t.Fatalf("Len = %d, want %d", doc0.Len(), want)
	}
	if doc0.LineCount() != cm6Lines {
		t.Fatalf("LineCount = %d, want %d", doc0.LineCount(), cm6Lines)
	}
}

// TestCM6TextCreatesBalancedTree ports "creates a balanced tree when loading a
// document". CM6 builds 2000 lines into leaves of 32 lines and asserts
// depth <= 2; our Load re-chunks the 2000-line document into 64 KiB original
// chunks (4 pieces here), so depth <= 2 is the same bound expressed against
// our leaf unit (pieces, not lines).
func TestCM6TextCreatesBalancedTree(t *testing.T) {
	line := cm6LineText()
	lines := make([]string, 0, 2000)
	for range 2000 {
		lines = append(lines, line)
	}
	raw := strings.Join(lines, "\n")
	txt, _, err := Load(strings.NewReader(raw), LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), raw)
	if d := cm6Depth(txt); d > 2 {
		t.Fatalf("depth = %d, want <= 2", d)
	}
}

func TestCM6TextSliceRandomRanges(t *testing.T) {
	text0, doc0 := cm6Fixture()
	rng := rand.New(rand.NewPCG(0xC0DE, 0x5217))
	for i := 0; i < 400; i++ {
		start := 4150
		end := 4160
		if i != 0 && i != 399 {
			start = rng.IntN(len(text0) + 1)
			end = start + rng.IntN(len(text0)-start+1)
		}
		want := text0[start:end]
		if got := string(doc0.Slice(start, end)); got != want {
			t.Fatalf("Slice(%d,%d) = %q, want %q", start, end, got, want)
		}
		if got := chunksString(doc0, start, end); got != want {
			t.Fatalf("Chunks(%d,%d) = %q, want %q", start, end, got, want)
		}
	}
}

func TestCM6TextCompareByContent(t *testing.T) {
	lines := make([]string, cm6Lines)
	for i := range lines {
		lines[i] = cm6LineText()
	}
	raw := strings.Join(lines, "\n")
	text0, doc0 := cm6Fixture()
	doc2 := NewText([]byte(text0))
	if doc0 == doc2 {
		t.Fatal("expected two distinct snapshots")
	}
	if !bytes.Equal(doc0.Bytes(), doc2.Bytes()) {
		t.Fatal("identical content must compare equal")
	}
	if !bytes.Equal(doc2.Bytes(), doc0.Bytes()) {
		t.Fatal("comparison must be symmetric")
	}
	// CM6 compares after replace(...); replace is Phase 1b, so the changed
	// documents are built through Load here. The content differs by one byte.
	edited := []byte(text0[:5000] + "y" + text0[5000:])
	doc3 := NewText(edited)
	if bytes.Equal(doc0.Bytes(), doc3.Bytes()) {
		t.Fatal("documents differing by an insertion must compare unequal")
	}
	edited2 := []byte(text0[:5000] + "y" + text0[5001:])
	doc4 := NewText(edited2)
	if bytes.Equal(doc0.Bytes(), doc4.Bytes()) {
		t.Fatal("documents differing by a replacement must compare unequal")
	}
	if !bytes.Equal(doc4.Bytes(), edited2) {
		t.Fatal("replacement fixture mismatch")
	}
	// doc.eq(doc.replace(5000, 5001, doc.slice(5000, 5001))) is identity of
	// content: the slice copied back equals the original document.
	part := doc0.Slice(5000, 5001)
	if string(part) != text0[5000:5001] {
		t.Fatalf("Slice(5000,5001) = %q", part)
	}
	roundTrip := NewText([]byte(text0[:5000] + string(part) + text0[5001:]))
	if !bytes.Equal(doc0.Bytes(), roundTrip.Bytes()) {
		t.Fatal("copying a slice back must preserve content")
	}
	if !bytes.Equal(doc0.Bytes(), []byte(raw)) {
		t.Fatal("doc0 fixture mismatch")
	}
}

// TestCM6TextCompareDifferentTreeShape ports "can be compared despite
// different tree shape". The original creates the second document with
// replace; here the two shapes come from Load (a few 64 KiB pieces) and
// textFromPieces (one piece per rune), and the content must compare equal.
func TestCM6TextCompareDifferentTreeShape(t *testing.T) {
	line := cm6LineText()
	lines := make([]string, cm6Lines)
	lines[0] = line + "abc"
	for i := 1; i < cm6Lines; i++ {
		lines[i] = line
	}
	raw := strings.Join(lines, "\n")
	loaded := NewText([]byte(raw))
	fragmented := textFromPieces(t, raw, runePieceLens(raw))
	if loaded.rootIsLeaf && fragmented.rootIsLeaf && loaded.a.nLeaves == fragmented.a.nLeaves {
		t.Fatal("expected different tree shapes")
	}
	if !bytes.Equal(loaded.Bytes(), fragmented.Bytes()) {
		t.Fatal("same content in different tree shapes must compare equal")
	}
	other := NewText([]byte(strings.Replace(raw, "abc", "abd", 1)))
	if bytes.Equal(loaded.Bytes(), other.Bytes()) {
		t.Fatal("different content must compare unequal")
	}
}

// runePieceLens returns one byte length per rune of s.
func runePieceLens(s string) []int {
	lens := make([]int, 0, len(s))
	for i := range s {
		if i == 0 {
			continue
		}
		lens = append(lens, i)
	}
	if s != "" {
		lens = append(lens, len(s))
	}
	out := make([]int, 0, len(lens))
	prev := 0
	for _, x := range lens {
		out = append(out, x-prev)
		prev = x
	}
	return out
}

func TestCM6TextCompareSmall(t *testing.T) {
	a := NewText([]byte("foo\nbar"))
	b := NewText([]byte("foo\nbar"))
	c := NewText([]byte("foo\nbaz"))
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("equal small documents compared unequal")
	}
	if bytes.Equal(a.Bytes(), c.Bytes()) {
		t.Fatal("different small documents compared equal")
	}
}

// TestCM6TextIterable ports "is iterable": iterating yields lines without a
// newline, and rebuilding with '\n' reproduces the document. Chunks cover the
// same bytes zero-copy.
func TestCM6TextIterable(t *testing.T) {
	text0, doc0 := cm6Fixture()
	var build strings.Builder
	for line, value := range doc0.Lines(0, doc0.LineCount()) {
		if bytes.IndexByte(value, '\n') >= 0 {
			t.Fatalf("line %d content contains a newline", line)
		}
		if line > 0 {
			build.WriteByte('\n')
		}
		build.Write(value)
	}
	if build.String() != text0 {
		t.Fatalf("rebuilt document differs from fixture (len %d vs %d)", build.Len(), len(text0))
	}
	if got := chunksString(doc0, 0, doc0.Len()); got != text0 {
		t.Fatalf("Chunks over the whole document differ from fixture")
	}
}

// TestCM6TextPartiallyIterable ports "is partially iterable".
func TestCM6TextPartiallyIterable(t *testing.T) {
	text0, doc0 := cm6Fixture()
	want := text0[500 : len(text0)-500]
	if got := chunksString(doc0, 500, doc0.Len()-500); got != want {
		t.Fatalf("Chunks(500,len-500) differs: got %d bytes, want %d", len(got), len(want))
	}
	if got := string(doc0.Slice(500, doc0.Len()-500)); got != want {
		t.Fatalf("Slice(500,len-500) differs")
	}
}

// TestCM6TextSubsections ports "can partially iter over subsections at the
// start and end".
func TestCM6TextSubsections(t *testing.T) {
	text0, doc0 := cm6Fixture()
	cases := []struct {
		from, to int
		want     string
	}{
		{0, 1, text0[0:1]},
		{1, 2, text0[1:2]},
		{doc0.Len() - 1, doc0.Len(), text0[len(text0)-1:]},
		{doc0.Len() - 2, doc0.Len() - 1, text0[len(text0)-2 : len(text0)-1]},
	}
	for _, tc := range cases {
		var first string
		for c := range doc0.Chunks(tc.from, tc.to) {
			first = string(c)
			break
		}
		if first != tc.want {
			t.Fatalf("Chunks(%d,%d) first = %q, want %q", tc.from, tc.to, first, tc.want)
		}
		if got := string(doc0.Slice(tc.from, tc.to)); got != tc.want {
			t.Fatalf("Slice(%d,%d) = %q, want %q", tc.from, tc.to, got, tc.want)
		}
	}
}

// TestCM6TextIterateLines ports "can iterate over lines". CM6 line numbers are
// 1-based and its get(from, to) is [from, to); our Lines is 0-based [from, to)
// over line indexes with to exclusive. CM6's get(2, 1) yields "" for a reversed
// range while ADR-001 v2.2 requires a panic, which is asserted instead.
func TestCM6TextIterateLines(t *testing.T) {
	txt := NewText([]byte("ab\ncde\n\n\nf\n\ng"))
	get := func(from, to int) string {
		var parts []string
		for _, content := range txt.Lines(from, to) {
			parts = append(parts, string(content))
		}
		return strings.Join(parts, "\n")
	}
	lineCount := txt.LineCount()
	if lineCount != 7 {
		t.Fatalf("LineCount = %d, want 7", lineCount)
	}
	if got := get(0, lineCount); got != "ab\ncde\n\n\nf\n\ng" {
		t.Fatalf("full Lines = %q", got)
	}
	if got := get(0, lineCount); got != "ab\ncde\n\n\nf\n\ng" {
		t.Fatalf("second full Lines = %q", got)
	}
	if got := get(1, 2); got != "cde" {
		t.Fatalf("Lines(1,2) = %q, want %q", got, "cde")
	}
	if got := get(0, 4); got != "ab\ncde\n\n" {
		t.Fatalf("Lines(0,4) = %q, want %q", got, "ab\ncde\n\n")
	}
	assertPanics(t, "reversed line range", func() { txt.Lines(1, 0) })
	if got := get(2, lineCount); got != "\n\nf\n\ng" {
		t.Fatalf("Lines(2,end) = %q, want %q", got, "\\n\\nf\\n\\ng")
	}
}

// TestCM6TextLineInfoByNumber ports "can get line info by line number". CM6
// lines are 1-based and line(n) throws on an invalid index; our Line and
// LineStart are 0-based and panic by ADR-001 v2.2.
func TestCM6TextLineInfoByNumber(t *testing.T) {
	_, doc0 := cm6Fixture()
	line := cm6LineText()
	assertPanics(t, "line before first", func() { doc0.Line(-1) })
	assertPanics(t, "line past last", func() { doc0.Line(doc0.LineCount()) })
	for i := 1; i < doc0.LineCount(); i += 5 {
		from := doc0.LineStart(i - 1)
		if from != (i-1)*101 {
			t.Fatalf("LineStart(%d) = %d, want %d", i-1, from, (i-1)*101)
		}
		content := doc0.Line(i - 1)
		if from+len(content) != i*101-1 {
			t.Fatalf("line %d ends at %d, want %d", i, from+len(content), i*101-1)
		}
		if string(content) != line {
			t.Fatalf("Line(%d) = %q, want %q", i-1, content, line)
		}
		if typed := doc0.AppendLine(nil, i-1); string(typed) != line {
			t.Fatalf("AppendLine(%d) = %q", i-1, typed)
		}
	}
}

// TestCM6TextLineInfoByPosition ports "can get line info by position". CM6
// lineAt throws on out-of-range positions; our PositionOf panics on offsets
// outside [0, Len].
func TestCM6TextLineInfoByPosition(t *testing.T) {
	_, doc0 := cm6Fixture()
	line := cm6LineText()
	assertPanics(t, "position before start", func() { doc0.PositionOf(-10, EncUTF8) })
	assertPanics(t, "position past end", func() { doc0.PositionOf(doc0.Len()+1, EncUTF8) })
	for i := 0; i < doc0.Len(); i += 5 {
		from := i - (i % 101)
		pos := doc0.PositionOf(i, EncUTF8)
		if doc0.LineStart(pos.Line) != from {
			t.Fatalf("offset %d: LineStart(%d) = %d, want %d", i, pos.Line, doc0.LineStart(pos.Line), from)
		}
		if from+len(doc0.Line(pos.Line)) != from+100 {
			t.Fatalf("offset %d: line %d length %d, want 100", i, pos.Line, len(doc0.Line(pos.Line)))
		}
		if pos.Line != i/101 {
			t.Fatalf("offset %d: line = %d, want %d", i, pos.Line, i/101)
		}
		if pos.Column != i-from {
			t.Fatalf("offset %d: column = %d, want %d", i, pos.Column, i-from)
		}
		if string(doc0.Line(pos.Line)) != line {
			t.Fatalf("offset %d: Line(%d) content mismatch", i, pos.Line)
		}
	}
}

// TestCM6TextRetrievePiecesOfText ports "can retrieve pieces of text" with a
// fixed seed instead of Math.random.
func TestCM6TextRetrievePiecesOfText(t *testing.T) {
	text0, doc0 := cm6Fixture()
	rng := rand.New(rand.NewPCG(0x7E57, 0x0F1237))
	for i := 0; i < 500; i++ {
		from := rng.IntN(len(text0) - 1)
		var to int
		if rng.Float64() < 0.5 {
			to = from + 2
		} else {
			to = from + rng.IntN(len(text0)-1-from) + 1
		}
		want := text0[from:to]
		if got := string(doc0.Slice(from, to)); got != want {
			t.Fatalf("Slice(%d,%d) = %q, want %q", from, to, got, want)
		}
		if got := chunksString(doc0, from, to); got != want {
			t.Fatalf("Chunks(%d,%d) = %q, want %q", from, to, got, want)
		}
	}
}

// TestCM6TextOutOfRangePanics covers "clips out-of-range boundaries". CM6's
// Text.slice clamps an out-of-range request to an empty string; ADR-001 v2.2
// requires Slice (and Chunks) to panic on a bad range, so the ported
// expectation is the documented panic.
func TestCM6TextOutOfRangePanics(t *testing.T) {
	_, doc0 := cm6Fixture()
	empty := NewText(nil)
	cases := []struct {
		name string
		fn   func()
	}{
		{"slice to negative", func() { doc0.Slice(0, -10) }},
		{"empty slice past end", func() { empty.Slice(0, 10) }},
		{"empty slice far past end", func() { empty.Slice(1000, 1100) }},
		{"slice reversed", func() { doc0.Slice(5, 0) }},
		{"slice negative from", func() { doc0.Slice(-5, 0) }},
		{"chunks to negative", func() { doc0.Chunks(0, -10) }},
		{"chunks past end", func() { empty.Chunks(0, 10) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertPanics(t, tc.name, tc.fn)
		})
	}
}

// TestCM6TextNotApplicable records the upstream cases that do not apply to
// Phase 1a, each with its reason. Phase 1b adds ChangeSet (replace/apply) and
// Phase 1c adds serialization; reverse iteration and skip values are not part
// of the Text API in ADR-001 v2.2.
func TestCM6TextNotApplicable(t *testing.T) {
	skipped := []struct {
		name   string
		reason string
	}{
		{"handles basic replacement", "Text.replace is Phase 1b (ChangeSet)"},
		{"can append documents", "Text.append is Phase 1b (ChangeSet)"},
		{"rebalances on insert", "Text.replace is Phase 1b (ChangeSet)"},
		{"collapses on delete", "Text.replace is Phase 1b (ChangeSet)"},
		{"handles deleting at start", "Text.replace is Phase 1b (ChangeSet)"},
		{"handles deleting at end", "Text.replace is Phase 1b (ChangeSet)"},
		{"can handle deleting the entire document", "Text.replace is Phase 1b (ChangeSet)"},
		{"can insert on node boundaries", "Text.replace is Phase 1b (ChangeSet)"},
		{"can build up a doc by repeated appending", "Text.replace/Text.append are Phase 1b (ChangeSet)"},
		{"properly maintains content during editing", "Text.replace is Phase 1b (ChangeSet)"},
		{"can delete a range at the start of a child node", "Text.replace is Phase 1b (ChangeSet)"},
		{"is iterable in reverse", "ADR-001 v2.2 Text API has no reverse iterator (Chunks/Lines are forward-only)"},
		{"allows negative skip values in iteration", "CM6's iter.next(skip) API has no equivalent; Lines/Chunks take ranges"},
		{"is partially iterable in reverse", "Chunks requires from <= to and panics on a reversed range (ADR-001 v2.2)"},
		{"can convert to JSON", "Text JSON serialization of ChangeSet/Selection is Phase 1c (marshal.go)"},
	}
	for _, tc := range skipped {
		t.Run(tc.name, func(t *testing.T) {
			t.Skip(tc.reason)
		})
	}
}
