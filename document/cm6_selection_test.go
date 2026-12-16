// Ported CodeMirror 6 tests for Selection.
//
// Cases are ported from codemirror/state test/test-selection.ts, commit
// 821d9b7 (tag 6.6.0). CM6 offsets are UTF-16 code units; our offsets are
// UTF-8 byte offsets. The fixtures below are ASCII, where the two are
// identical (which is what the original cases assume). Every it(...) case of
// describe("EditorSelection") is ported with the original name as a subtest.
//
// Where our API differs by design:
//   - EditorSelection.range(anchor, head) becomes a SelectionRange with the
//     constructor's direction-derived Assoc (0 for empty, -1 for forward, 1
//     for reversed), built here by cm6SelRange;
//   - EditorSelection.create(ranges, main) becomes NewSelection(ranges, main);
//   - sel.ranges becomes sel.Ranges(), sel.main becomes sel.Main() and
//     mainIndex becomes MainIndex().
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
	"fmt"
	"strings"
	"testing"
)

// cm6SelRange mirrors EditorSelection.range(anchor, head) with the default
// association: 0 for an empty range, -1 forward and 1 reversed.
func cm6SelRange(anchor, head int) SelectionRange {
	return SelectionRange{Anchor: anchor, Head: head, Assoc: assocFor(anchor, head)}
}

// cm6SelString formats selection ranges as "anchor/head" strings.
func cm6SelString(ranges []SelectionRange) string {
	parts := make([]string, len(ranges))
	for i, r := range ranges {
		parts[i] = fmt.Sprintf("%d/%d", r.Anchor, r.Head)
	}
	return strings.Join(parts, ",")
}

// cm6CheckSelectionMain asserts the main range and main index of a selection.
func cm6CheckSelectionMain(t *testing.T, sel Selection, wantAnchor, wantHead, wantMain, wantFrom, wantTo int) {
	t.Helper()
	main := sel.Main()
	if main.Anchor != wantAnchor || main.Head != wantHead {
		t.Fatalf("main anchor/head = %d/%d, want %d/%d", main.Anchor, main.Head, wantAnchor, wantHead)
	}
	if main.From() != wantFrom || main.To() != wantTo {
		t.Fatalf("main From/To = %d/%d, want %d/%d", main.From(), main.To(), wantFrom, wantTo)
	}
	if sel.MainIndex() != wantMain {
		t.Fatalf("MainIndex() = %d, want %d", sel.MainIndex(), wantMain)
	}
}

// TestCM6Selection ports describe("EditorSelection") of codemirror/state
// test/test-selection.ts (commit 821d9b7).
func TestCM6Selection(t *testing.T) {
	t.Run("stores ranges with a primary range", func(t *testing.T) {
		sel := NewSelection([]SelectionRange{cm6SelRange(0, 1), cm6SelRange(3, 2), cm6SelRange(4, 5)}, 1)
		cm6CheckSelectionMain(t, sel, 3, 2, 1, 2, 3)
		if got := cm6SelString(sel.Ranges()); got != "0/1,3/2,4/5" {
			t.Fatalf("ranges = %s, want 0/1,3/2,4/5", got)
		}
	})

	t.Run("merges and sorts ranges when normalizing", func(t *testing.T) {
		sel := NewSelection([]SelectionRange{
			cm6SelRange(10, 12),
			cm6SelRange(6, 7),
			cm6SelRange(4, 5),
			cm6SelRange(3, 4),
			cm6SelRange(0, 6),
			cm6SelRange(7, 8),
			cm6SelRange(9, 13),
			cm6SelRange(13, 14),
		}, 0)
		cm6CheckSelectionMain(t, sel, 9, 13, 3, 9, 13)
		if got := cm6SelString(sel.Ranges()); got != "0/6,6/7,7/8,9/13,13/14" {
			t.Fatalf("ranges = %s, want 0/6,6/7,7/8,9/13,13/14", got)
		}
	})

	t.Run("merges adjacent point ranges when normalizing", func(t *testing.T) {
		sel := NewSelection([]SelectionRange{
			cm6SelRange(10, 12),
			cm6SelRange(12, 12),
			cm6SelRange(12, 12),
			cm6SelRange(10, 10),
			cm6SelRange(8, 10),
		}, 0)
		cm6CheckSelectionMain(t, sel, 10, 12, 1, 10, 12)
		if got := cm6SelString(sel.Ranges()); got != "8/10,10/12" {
			t.Fatalf("ranges = %s, want 8/10,10/12", got)
		}
	})

	t.Run("preserves the direction of the last range when merging ranges", func(t *testing.T) {
		sel := NewSelection([]SelectionRange{cm6SelRange(0, 2), cm6SelRange(10, 1)}, 0)
		cm6CheckSelectionMain(t, sel, 10, 0, 0, 0, 10)
		if got := cm6SelString(sel.Ranges()); got != "10/0" {
			t.Fatalf("ranges = %s, want 10/0", got)
		}
	})
}
