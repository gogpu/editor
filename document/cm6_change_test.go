// Ported CodeMirror 6 tests for ChangeDesc and ChangeSet.
//
// Cases are ported from codemirror/state test/test-change.ts, commit 821d9b7
// (tag 6.6.0). CM6 offsets are UTF-16 code units; our offsets are UTF-8 byte
// offsets. The fixtures below are ASCII, where the two are identical (which is
// what the original cases assume). Every it(...) case of both describe blocks
// is ported with the original name. The random generators replace
// Math.random with a fixed-seed math/rand/v2 PCG so failures reproduce.
// Where our API differs by design, it is noted at the test:
//   - Compose/ComposeDesc/Map/MapDesc panic up front on mismatched lengths
//     (CM6 checks lazily; the original's throws are ported as panics);
//   - MapPos panics on negative or out-of-range positions;
//   - ChangeSet exposes Desc().String-equivalent rendering through the
//     in-package descString helper, and JSON via MarshalJSON/UnmarshalJSON.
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

// mk parses the CM6 test notation "len[:ins] ..." into a ChangeDesc built
// directly from sections, mirroring MK in test-change.ts: "len" is an
// unchanged section, "len:ins" a changed one.
func mk(spec string) *ChangeDesc {
	secs := make([]int32, 0, 8)
	for spec != "" {
		ln, rest, ok := cm6UintPrefix(spec)
		if !ok {
			panic("cm6_change_test: bad section spec " + spec)
		}
		spec = rest
		ins := -1
		if strings.HasPrefix(spec, ":") {
			var insOK bool
			ins, spec, insOK = cm6UintPrefix(spec[1:])
			if !insOK {
				panic("cm6_change_test: bad replacement in spec " + spec)
			}
		}
		secs = append(secs, int32(ln), int32(ins))
		spec = strings.TrimLeft(spec, " \t")
	}
	return &ChangeDesc{sections: secs}
}

// cm6UintPrefix parses a leading decimal integer and returns the remainder.
func cm6UintPrefix(s string) (int, string, bool) {
	i := 0
	n := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n = n*10 + int(s[i]-'0')
		i++
	}
	if i == 0 {
		return 0, s, false
	}
	return n, s[i:], true
}

// cm6Rand mirrors r/rStr/rChange/rChanges of test-change.ts over a fixed-seed
// PCG generator.
type cm6Rand struct {
	rng *rand.Rand
}

func newCM6Rand(seed uint64) *cm6Rand {
	return &cm6Rand{rng: pct(seed, seed^0x9E3779B97F4A7C15)}
}

// r mirrors r(n) = floor(random * n); n == 0 yields 0 like the JS original.
func (g *cm6Rand) r(n int) int {
	if n <= 0 {
		return 0
	}
	return g.rng.IntN(n)
}

// rStr mirrors rStr(l): l lowercase ASCII letters.
func (g *cm6Rand) rStr(l int) string {
	b := make([]byte, l)
	for i := range b {
		b[i] = byte('a' + g.r(26))
	}
	return string(b)
}

// cm6Change is the test-side {from, to?, insert?} of rChange.
type cm6Change struct {
	from   int
	to     int
	insert string
}

// rChange mirrors rChange(len) of test-change.ts.
func (g *cm6Rand) rChange(length int) cm6Change {
	if length == 0 || g.r(3) == 0 {
		from := g.r(length)
		return cm6Change{from: from, to: from, insert: g.rStr(g.r(5) + 1)}
	}
	from := g.r(length - 1)
	to := min(from+g.r(5)+1, length)
	c := cm6Change{from: from, to: to}
	if g.r(2) == 0 {
		c.insert = g.rStr(g.r(2) + 1)
	}
	return c
}

// rChanges mirrors rChanges(len, count).
func (g *cm6Rand) rChanges(length, count int) []cm6Change {
	out := make([]cm6Change, count)
	for i := range out {
		out[i] = g.rChange(length)
	}
	return out
}

// cm6Specs converts test-side changes into ChangeSpecs.
func cm6Specs(changes []cm6Change) []ChangeSpec {
	out := make([]ChangeSpec, len(changes))
	for i, c := range changes {
		out[i] = ChangeSpec{From: c.from, To: c.to, Insert: []byte(c.insert)}
	}
	return out
}

// cm6AsciiDoc returns an ASCII document of n bytes of random letters.
func cm6AsciiDoc(g *cm6Rand, n int) *Text {
	return NewText([]byte(g.rStr(n)))
}

// cm6ApplyChanges applies test-side changes to a document via NewChangeSet.
func cm6ApplyChanges(doc *Text, changes []cm6Change) *ChangeSet {
	return NewChangeSet(doc, cm6Specs(changes)...)
}

func TestCM6ChangeDescComposition(t *testing.T) {
	comp := func(t *testing.T, specs ...string) string {
		t.Helper()
		acc := mk(specs[0])
		for _, s := range specs[1:] {
			acc = acc.ComposeDesc(mk(s))
		}
		return descString(acc)
	}
	check := func(t *testing.T, want string, specs ...string) {
		t.Helper()
		if got := comp(t, specs...); got != want {
			t.Fatalf("compose = %q, want %q", got, want)
		}
	}

	t.Run("can compose unrelated changes", func(t *testing.T) {
		check(t, "1 2:0 2 0:2", "5 0:2", "1 2:0 4")
	})

	t.Run("cancels insertions with deletions", func(t *testing.T) {
		check(t, "4", "2 0:2 2", "2 2:0 2")
	})

	t.Run("joins adjacent insertions", func(t *testing.T) {
		check(t, "2 0:5 2", "2 0:2 2", "4 0:3 2")
	})

	t.Run("joins adjacent deletions", func(t *testing.T) {
		check(t, "1 6:0", "2 5:0", "1 1:0")
	})

	t.Run("allows a delete to shadow multiple operations", func(t *testing.T) {
		check(t, "4:0", "2 2:0 0:3", "5:0")
	})

	t.Run("can handle empty sets", func(t *testing.T) {
		check(t, "", "", "0:8", "8:0", "")
	})

	t.Run("can join multiple replaces", func(t *testing.T) {
		check(t, "1 6:6 1", "2 2:2 2:2 2", "1 2:2 2:2 2:2 1")
		check(t, "1 6:6 1", "1 2:2 2:2 2:2 1", "2 2:2 2:2 2")
		check(t, "1 5:3 1", "1 2:3 3:2 1", "2 3:1 2")
	})

	t.Run("throws for inconsistent lengths", func(t *testing.T) {
		// Our ComposeDesc panics up front on a length mismatch.
		assertPanics(t, "short compose", func() { mk("2 0:2").ComposeDesc(mk("1 0:1")) })
		assertPanics(t, "long compose", func() { mk("2 0:2").ComposeDesc(mk("30 0:1")) })
		assertPanics(t, "overlapped compose", func() {
			mk("2 2:0 0:3").ComposeDesc(mk("7:0"))
		})
	})
}

func TestCM6ChangeDescMapping(t *testing.T) {
	over := func(t *testing.T, a, b, want string) {
		t.Helper()
		if got := descString(mk(a).MapDesc(mk(b), false)); got != want {
			t.Fatalf("over(%q, %q) = %q, want %q", a, b, got, want)
		}
	}
	under := func(t *testing.T, a, b, want string) {
		t.Helper()
		if got := descString(mk(a).MapDesc(mk(b), true)); got != want {
			t.Fatalf("under(%q, %q) = %q, want %q", a, b, got, want)
		}
	}

	t.Run("can map over an insertion", func(t *testing.T) {
		over(t, "4 0:1", "0:3 4", "7 0:1")
	})

	t.Run("can map over a deletion", func(t *testing.T) {
		over(t, "4 0:1", "2:0 2", "2 0:1")
	})

	t.Run("orders insertions", func(t *testing.T) {
		over(t, "2 0:1 2", "2 0:1 2", "3 0:1 2")
		under(t, "2 0:1 2", "2 0:1 2", "2 0:1 3")
	})

	t.Run("can map a deletion over an overlapping replace", func(t *testing.T) {
		over(t, "2 2:0", "2 1:2 1", "4 1:0")
		under(t, "2 2:0", "2 1:2 1", "4 1:0")
	})

	t.Run("can handle changes after", func(t *testing.T) {
		over(t, "0:1 2:0 8", "6 1:0 0:5 3", "0:1 2:0 12")
	})

	t.Run("joins deletions", func(t *testing.T) {
		over(t, "5:0 2 3:0 2", "4 4:0 4", "6:0 2")
	})

	t.Run("keeps insertions in deletions", func(t *testing.T) {
		under(t, "2 0:1 2", "4:0", "0:1")
		over(t, "4 0:1 4", "2 4:0 2", "2 0:1 2")
	})

	t.Run("keeps replacements", func(t *testing.T) {
		over(t, "2 2:2 2", "0:2 6", "4 2:2 2")
		over(t, "2 2:2 2", "3:0 3", "1:2 2")
		over(t, "1 4:4 1", "3 0:2 3", "1 2:4 2 2:0 1")
		over(t, "1 4:4 1", "2 2:0 2", "1 2:4 1")
		over(t, "2 2:2 2", "3 2:0 1", "2 1:2 1")
	})

	t.Run("doesn't join replacements", func(t *testing.T) {
		over(t, "2:2 2 2:2", "2 2:0 2", "2:2 2:2")
	})

	t.Run("drops duplicate deletion", func(t *testing.T) {
		under(t, "2 2:0 2", "2 2:0 2", "4")
		over(t, "2 2:0 2", "2 2:0 2", "4")
	})

	t.Run("handles overlapping replaces", func(t *testing.T) {
		over(t, "1 1:2 1", "1 1:1 1", "2 0:2 1")
		under(t, "1 1:2 1", "1 1:1 1", "1 0:2 2")
		over(t, "1 1:2 2", "1 2:1 1", "1 0:2 2")
		over(t, "2 1:2 1", "1 2:1 1", "2 0:2 1")
		over(t, "2:1 1", "1 2:2", "1:1 2")
		over(t, "1 2:1", "2:2 1", "2 1:1")
	})
}

// cm6MapPosCase is one ported mapPos assertion: from maps to to (-1 stands
// for null, i.e. !ok). opt is nil (assoc -1, simple), an int assoc, or
// "D"/"A"/"B" for the tracking MapModes.
type cm6MapPosCase struct {
	from int
	to   int
	opt  any
}

func cm6MC(from, to int, opt any) cm6MapPosCase {
	return cm6MapPosCase{from: from, to: to, opt: opt}
}

func cm6MapModeOpt(t *testing.T, opt any) (int, MapMode) {
	t.Helper()
	switch v := opt.(type) {
	case nil:
		return -1, MapSimple
	case int:
		return v, MapSimple
	case string:
		switch v {
		case "D":
			return -1, MapTrackDel
		case "A":
			return -1, MapTrackAfter
		case "B":
			return -1, MapTrackBefore
		}
	}
	t.Fatalf("bad mapPos option %v", opt)
	return 0, MapSimple
}

func cm6MapPosCheck(t *testing.T, spec string, cases ...cm6MapPosCase) {
	t.Helper()
	set := mk(spec)
	for _, c := range cases {
		assoc, mode := cm6MapModeOpt(t, c.opt)
		mapped, ok := set.MapPosMode(c.from, assoc, mode)
		wantOK := c.to >= 0
		if ok != wantOK || (ok && mapped != c.to) {
			t.Fatalf("spec %q MapPosMode(%d, %d, %v) = (%d, %v), want (%d, %v)",
				spec, c.from, assoc, mode, mapped, ok, c.to, wantOK)
		}
		if mode == MapSimple {
			if got := set.MapPos(c.from, assoc); got != c.to {
				t.Fatalf("spec %q MapPos(%d, %d) = %d, want %d", spec, c.from, assoc, got, c.to)
			}
		}
	}
}

func TestCM6ChangeDescMapPos(t *testing.T) {
	t.Run("maps through an insertion", func(t *testing.T) {
		cm6MapPosCheck(t, "4 0:2 4", cm6MC(0, 0, nil), cm6MC(4, 4, nil), cm6MC(4, 6, 1), cm6MC(5, 7, nil), cm6MC(8, 10, nil))
	})

	t.Run("maps through deletion", func(t *testing.T) {
		cm6MapPosCheck(t, "4 4:0 4",
			cm6MC(0, 0, nil),
			cm6MC(4, 4, nil), cm6MC(4, 4, "D"), cm6MC(4, 4, "B"), cm6MC(4, -1, "A"),
			cm6MC(5, 4, nil), cm6MC(5, -1, "D"), cm6MC(5, -1, "B"), cm6MC(5, -1, "A"),
			cm6MC(7, 4, nil),
			cm6MC(8, 4, nil), cm6MC(8, 4, "D"), cm6MC(8, -1, "B"), cm6MC(8, 4, "A"),
			cm6MC(9, 5, nil), cm6MC(12, 8, nil))
	})

	t.Run("maps through multiple insertions", func(t *testing.T) {
		cm6MapPosCheck(t, "0:2 2 0:2 2 0:2",
			cm6MC(0, 0, nil), cm6MC(0, 2, 1), cm6MC(1, 3, nil), cm6MC(2, 4, nil),
			cm6MC(2, 6, 1), cm6MC(3, 7, nil), cm6MC(4, 8, nil), cm6MC(4, 10, 1))
	})

	t.Run("maps through multiple deletions", func(t *testing.T) {
		cm6MapPosCheck(t, "2:0 2 2:0 2 2:0",
			cm6MC(0, 0, nil), cm6MC(1, 0, nil), cm6MC(2, 0, nil), cm6MC(3, 1, nil), cm6MC(4, 2, nil),
			cm6MC(5, 2, nil), cm6MC(6, 2, nil), cm6MC(7, 3, nil), cm6MC(8, 4, nil), cm6MC(9, 4, nil), cm6MC(10, 4, nil))
	})

	t.Run("maps through mixed edits", func(t *testing.T) {
		cm6MapPosCheck(t, "2 0:2 2:0 0:2 2 2:0 0:2",
			cm6MC(0, 0, nil), cm6MC(2, 2, nil), cm6MC(2, 4, 1), cm6MC(3, 4, nil), cm6MC(4, 4, nil),
			cm6MC(4, 6, 1), cm6MC(5, 7, nil), cm6MC(6, 8, nil), cm6MC(7, 8, nil), cm6MC(8, 8, nil), cm6MC(8, 10, 1))
	})

	t.Run("stays on its own side of replacements", func(t *testing.T) {
		cm6MapPosCheck(t, "2 2:2 2",
			cm6MC(2, 2, 1), cm6MC(2, 2, -1), cm6MC(2, 2, "D"), cm6MC(2, 2, "B"), cm6MC(2, -1, "A"),
			cm6MC(3, 2, -1), cm6MC(3, 4, 1), cm6MC(3, -1, "D"), cm6MC(3, -1, "B"), cm6MC(3, -1, "A"),
			cm6MC(4, 4, 1), cm6MC(4, 4, -1), cm6MC(4, 4, "D"), cm6MC(4, -1, "B"), cm6MC(4, 4, "A"))
	})

	t.Run("maps through insertions around replacements", func(t *testing.T) {
		cm6MapPosCheck(t, "0:1 2:2 0:1",
			cm6MC(0, 0, -1), cm6MC(0, 1, 1),
			cm6MC(1, 1, -1), cm6MC(1, 3, 1),
			cm6MC(2, 3, -1), cm6MC(2, 4, 1))
	})

	t.Run("stays in between replacements", func(t *testing.T) {
		cm6MapPosCheck(t, "2:2 2:2", cm6MC(2, 2, -1), cm6MC(2, 2, 1))
	})
}

func TestCM6ChangeSet(t *testing.T) {
	doc10 := NewText([]byte("0123456789"))

	t.Run("can create change sets", func(t *testing.T) { cm6ChangeSetCreate(t, doc10) })
	t.Run("can apply change sets", func(t *testing.T) { cm6ChangeSetApply(t, doc10) })
	t.Run("can apply composed sets", func(t *testing.T) { cm6ChangeSetCompose(t, doc10) })
	t.Run("can clip inserted strings on compose", func(t *testing.T) { cm6ChangeSetClip(t, doc10) })
	t.Run("can apply mapped sets", func(t *testing.T) { cm6ChangeSetMapped(t, doc10) })
	t.Run("can apply inverted sets", func(t *testing.T) { cm6ChangeSetInverted(t, doc10) })

	t.Run("can be iterated", func(t *testing.T) { cm6ChangeSetIterated(t, doc10) })
	t.Run("mapping before produces the same result as mapping the other after", func(t *testing.T) {
		cm6ChangeSetMappingBefore(t)
	})
	t.Run("mapping still converges when mapping through multiple changes", func(t *testing.T) {
		cm6ChangeSetMultiConverges(t)
	})
	t.Run("compose produces the same result as individual changes", func(t *testing.T) {
		cm6ChangeSetComposeSame(t)
	})
	t.Run("composing is associative", func(t *testing.T) { cm6ChangeSetAssociative(t) })
	t.Run("survives random sequences of changes", func(t *testing.T) { cm6ChangeSetRandomSequences(t, doc10) })
	t.Run("can be serialized to JSON", func(t *testing.T) { cm6ChangeSetJSON(t) })
}

func cm6ChangeSetCreate(t *testing.T, doc10 *Text) {
	t.Helper()
	cases := []struct {
		name  string
		specs []ChangeSpec
		want  string
	}{
		{
			name:  "insert",
			specs: []ChangeSpec{{From: 5, To: 5, Insert: []byte("hi")}},
			want:  "5 0:2 5",
		},
		{
			name:  "delete",
			specs: []ChangeSpec{{From: 5, To: 7}},
			want:  "5 2:0 3",
		},
		{
			name: "several unsorted specs",
			specs: []ChangeSpec{
				{From: 5, To: 5, Insert: []byte("hi")},
				{From: 5, To: 5, Insert: []byte("ok")},
				{From: 0, To: 3},
				{From: 4, To: 6},
				{From: 8, To: 8, Insert: []byte("boo")},
			},
			want: "3:0 1 1:0 0:4 1:0 2 0:3 2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := NewChangeSet(doc10, tc.specs...)
			if got := descString(cs.Desc()); got != tc.want {
				t.Fatalf("desc = %q, want %q", got, tc.want)
			}
			if cs.Len() != 10 {
				t.Fatalf("Len() = %d, want 10", cs.Len())
			}
		})
	}
}

func cm6ChangeSetApply(t *testing.T, doc10 *Text) {
	t.Helper()
	cases := []struct {
		name  string
		specs []ChangeSpec
		want  string
	}{
		{
			name:  "insert",
			specs: []ChangeSpec{{From: 2, To: 2, Insert: []byte("ok")}},
			want:  "01ok23456789",
		},
		{
			name:  "delete",
			specs: []ChangeSpec{{From: 1, To: 9}},
			want:  "09",
		},
		{
			name: "delete and insert unsorted",
			specs: []ChangeSpec{
				{From: 2, To: 8},
				{From: 1, To: 1, Insert: []byte("hi")},
			},
			want: "0hi189",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NewChangeSet(doc10, tc.specs...).Apply(doc10)
			equalBytes(t, got.Bytes(), tc.want)
			equalBytes(t, doc10.Bytes(), "0123456789")
		})
	}
}

func cm6ChangeSetCompose(t *testing.T, doc10 *Text) {
	t.Helper()
	first := NewChangeSet(doc10, ChangeSpec{From: 8, To: 8, Insert: []byte("ABCD")})
	mid := first.Apply(doc10)
	second := NewChangeSet(mid, ChangeSpec{From: 8, To: 11})
	equalBytes(t, first.Compose(second).Apply(doc10).Bytes(), "01234567D89")

	first = NewChangeSet(doc10,
		ChangeSpec{From: 2, To: 2, Insert: []byte("hi")},
		ChangeSpec{From: 8, To: 8, Insert: []byte("ok")},
	)
	mid = first.Apply(doc10)
	second = NewChangeSet(mid,
		ChangeSpec{From: 4, To: 4, Insert: []byte("!")},
		ChangeSpec{From: 6, To: 8},
		ChangeSpec{From: 12, To: 12, Insert: []byte("?")},
	)
	equalBytes(t, first.Compose(second).Apply(doc10).Bytes(), "01hi!2367ok?89")
}

func cm6ChangeSetClip(t *testing.T, doc10 *Text) {
	t.Helper()
	first := NewChangeSet(doc10,
		ChangeSpec{From: 2, To: 2, Insert: []byte("abc")},
		ChangeSpec{From: 4, To: 4, Insert: []byte("def")},
	)
	mid := first.Apply(doc10)
	second := NewChangeSet(mid, ChangeSpec{From: 4, To: 8})
	equalBytes(t, first.Compose(second).Apply(doc10).Bytes(), "01abef456789")
}

func cm6ChangeSetMapped(t *testing.T, doc10 *Text) {
	t.Helper()
	set0 := NewChangeSet(doc10,
		ChangeSpec{From: 5, To: 5, Insert: []byte("hi")},
		ChangeSpec{From: 8, To: 10},
	)
	set1 := NewChangeSet(doc10,
		ChangeSpec{From: 10, To: 10, Insert: []byte("ok")},
		ChangeSpec{From: 6, To: 7},
	)
	got := set0.Compose(set1.Map(set0.Desc(), false)).Apply(doc10)
	equalBytes(t, got.Bytes(), "01234hi57ok")
}

func cm6ChangeSetInverted(t *testing.T, doc10 *Text) {
	t.Helper()
	set0 := NewChangeSet(doc10,
		ChangeSpec{From: 5, To: 5, Insert: []byte("hi")},
		ChangeSpec{From: 8, To: 10},
	)
	restored := set0.Invert(doc10).Apply(set0.Apply(doc10))
	equalBytes(t, restored.Bytes(), "0123456789")
}

func cm6ChangeSetIterated(t *testing.T, doc10 *Text) {
	t.Helper()
	set := NewChangeSet(doc10,
		ChangeSpec{From: 4, To: 4, Insert: []byte("ok")},
		ChangeSpec{From: 6, To: 8},
	)
	var changes []Change
	for ch := range set.Changes(false) {
		changes = append(changes, ch)
	}
	if len(changes) != 2 {
		t.Fatalf("Changes count = %d, want 2", len(changes))
	}
	wantChanges := []Change{
		{FromA: 4, ToA: 4, FromB: 4, ToB: 6, Inserted: []byte("ok")},
		{FromA: 6, ToA: 8, FromB: 8, ToB: 8, Inserted: []byte{}},
	}
	for i, want := range wantChanges {
		got := changes[i]
		if got.FromA != want.FromA || got.ToA != want.ToA || got.FromB != want.FromB ||
			got.ToB != want.ToB || !bytes.Equal(got.Inserted, want.Inserted) {
			t.Fatalf("change %d = {%d,%d,%d,%d,%q}, want {%d,%d,%d,%d,%q}", i,
				got.FromA, got.ToA, got.FromB, got.ToB, got.Inserted,
				want.FromA, want.ToA, want.FromB, want.ToB, want.Inserted)
		}
	}
	var gaps []Gap
	for g := range set.Gaps() {
		gaps = append(gaps, g)
	}
	wantGaps := []Gap{{PosA: 0, PosB: 0, Len: 4}, {PosA: 4, PosB: 6, Len: 2}, {PosA: 8, PosB: 8, Len: 2}}
	if len(gaps) != len(wantGaps) {
		t.Fatalf("Gaps = %+v, want %+v", gaps, wantGaps)
	}
	for i, want := range wantGaps {
		if gaps[i] != want {
			t.Fatalf("gap %d = %+v, want %+v", i, gaps[i], want)
		}
	}
}

func cm6ChangeSetMappingBefore(t *testing.T) {
	t.Helper()
	const total = 100
	g := newCM6Rand(0xC6A1)
	for i := 0; i < total; i++ {
		size := g.r(20)
		count := i/(total/10) + 1
		a := g.rChanges(size, count)
		b := g.rChanges(size, count)
		docText := g.rStr(size)
		doc := NewText([]byte(docText))
		setA := cm6ApplyChanges(doc, a)
		setB := cm6ApplyChanges(doc, b)
		setA1 := setA.Map(setB.Desc(), true)
		setB1 := setB.Map(setA.Desc(), false)
		setAB := setA.Compose(setB1)
		setBA := setB.Compose(setA1)
		gotAB := setAB.Apply(doc).Bytes()
		gotBA := setBA.Apply(doc).Bytes()
		if !bytes.Equal(gotAB, gotBA) {
			t.Fatalf("iteration %d: size=%d a=%+v b=%+v doc=%q: AB=%q BA=%q",
				i, size, a, b, docText, gotAB, gotBA)
		}
	}
}

func cm6ChangeSetMultiConverges(t *testing.T) {
	t.Helper()
	const total = 100
	g := newCM6Rand(0xC6A2)
	for i := 0; i < total; i++ {
		size := g.r(20)
		count := i/(total/10) + 1
		docText := g.rStr(size)
		doc := NewText([]byte(docText))
		a := cm6ApplyChanges(doc, g.rChanges(size, count))
		midDoc := NewText([]byte(strings.Repeat("a", a.NewLen())))
		b := cm6ApplyChanges(midDoc, g.rChanges(a.NewLen(), count))
		c := cm6ApplyChanges(doc, g.rChanges(size, count))
		cA := c.Map(a.Desc(), false)
		cAB := cA.Map(b.Desc(), false)
		aC := a.Map(c.Desc(), true)
		bCA := b.Map(cA.Desc(), true)
		left := a.Compose(b).Compose(cAB).Apply(doc).Bytes()
		right := c.Compose(aC).Compose(bCA).Apply(doc).Bytes()
		if !bytes.Equal(left, right) {
			t.Fatalf("iteration %d: size=%d doc=%q left=%q right=%q", i, size, docText, left, right)
		}
	}
}

func cm6ChangeSetComposeSame(t *testing.T) {
	t.Helper()
	g := newCM6Rand(0xC6A3)
	for i := 0; i < 100; i++ {
		size := g.r(20)
		docText := g.rStr(size)
		doc := NewText([]byte(docText))
		a := cm6ApplyChanges(doc, g.rChanges(size, g.r(5)+1))
		mid := a.Apply(doc)
		b := NewChangeSet(mid, cm6Specs(g.rChanges(a.NewLen(), g.r(6)))...)
		got := b.Apply(mid).Bytes()
		want := a.Compose(b).Apply(doc).Bytes()
		if !bytes.Equal(got, want) {
			t.Fatalf("iteration %d: sequential=%q composed=%q", i, got, want)
		}
	}
}

func cm6ChangeSetAssociative(t *testing.T) {
	t.Helper()
	g := newCM6Rand(0xC6A4)
	for i := 0; i < 100; i++ {
		size := g.r(20)
		docText := g.rStr(size)
		doc := NewText([]byte(docText))
		a := cm6ApplyChanges(doc, g.rChanges(size, g.r(5)+1))
		mid := a.Apply(doc)
		b := NewChangeSet(mid, cm6Specs(g.rChanges(a.NewLen(), g.r(6)))...)
		mid2 := b.Apply(mid)
		c := NewChangeSet(mid2, cm6Specs(g.rChanges(b.NewLen(), g.r(5)+1))...)
		left := a.Compose(b).Compose(c).Apply(doc).Bytes()
		right := a.Compose(b.Compose(c)).Apply(doc).Bytes()
		if !bytes.Equal(left, right) {
			t.Fatalf("iteration %d: left=%q right=%q", i, left, right)
		}
	}
}

func cm6ChangeSetRandomSequences(t *testing.T, doc10 *Text) {
	t.Helper()
	g := newCM6Rand(0xC6A5)
	for i := 0; i < 50; i++ {
		doc := doc10
		txt := "0123456789"
		all := make([]*ChangeSet, 0, 50)
		inv := make([]*ChangeSet, 0, 50)
		for j := 0; j < 50; j++ {
			change := g.rChange(doc.Len())
			txt = txt[:change.from] + change.insert + txt[change.to:]
			set := NewChangeSet(doc, ChangeSpec{
				From: change.from, To: change.to, Insert: []byte(change.insert),
			})
			all = append(all, set)
			inv = append(inv, set.Invert(doc))
			doc = set.Apply(doc)
			if string(doc.Bytes()) != txt {
				t.Fatalf("sequence %d step %d: doc = %q, want %q", i, j, doc.Bytes(), txt)
			}
		}
		composed := NewChangeSet(doc10)
		for _, set := range all {
			composed = composed.Compose(set)
		}
		if got := composed.Apply(doc10).Bytes(); string(got) != txt {
			t.Fatalf("sequence %d: composed = %q, want %q", i, got, txt)
		}
		if got := composed.Invert(doc10).Apply(doc).Bytes(); string(got) != "0123456789" {
			t.Fatalf("sequence %d: composed invert = %q, want doc10", i, got)
		}
		for k := len(inv) - 1; k >= 0; k-- {
			doc = inv[k].Apply(doc)
		}
		if got := doc.Bytes(); string(got) != "0123456789" {
			t.Fatalf("sequence %d: inverted apply = %q, want doc10", i, got)
		}
	}
}

func cm6ChangeSetJSON(t *testing.T) {
	t.Helper()
	g := newCM6Rand(0xC6A6)
	for i := 0; i < 100; i++ {
		size := g.r(20) + 1
		doc := cm6AsciiDoc(g, size)
		set := NewChangeSet(doc, cm6Specs(g.rChanges(size, g.r(4)))...)
		data, err := set.MarshalJSON()
		if err != nil {
			t.Fatalf("iteration %d: MarshalJSON: %v", i, err)
		}
		var back ChangeSet
		if err := back.UnmarshalJSON(data); err != nil {
			t.Fatalf("iteration %d: UnmarshalJSON(%s): %v", i, data, err)
		}
		if descString(back.Desc()) != descString(set.Desc()) {
			t.Fatalf("iteration %d: desc %q != %q", i, descString(back.Desc()), descString(set.Desc()))
		}
		again, err := back.MarshalJSON()
		if err != nil {
			t.Fatalf("iteration %d: re-MarshalJSON: %v", i, err)
		}
		if !bytes.Equal(again, data) {
			t.Fatalf("iteration %d: re-marshaled JSON %s != %s", i, again, data)
		}
		if !bytes.Equal(back.Apply(doc).Bytes(), set.Apply(doc).Bytes()) {
			t.Fatalf("iteration %d: apply after JSON round trip differs", i)
		}
	}
}
