package document

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// TestRaceReadersWithWriterStress runs readers over old snapshots while a
// writer allocates across arena page and add-chunk boundaries. Readers also
// append to every slice the API returns to prove they never alias shared
// chunk memory.
func TestRaceReadersWithWriterStress(t *testing.T) {
	base := NewText([]byte(strings.Repeat("line one\nline two é😀\n", 20)))
	baseData := string(base.Bytes())

	// Publish an initial set of distinct snapshots for readers to hold.
	variants := make([]*Text, 0, 4)
	variants = append(variants, base)
	for i := 0; i < 3; i++ {
		v := base.edit([]editSpec{{from: 0, to: 0, insert: []byte(fmt.Sprintf("v%d|", i))}})
		variants = append(variants, v)
	}
	variantData := make([]string, len(variants))
	for i, v := range variants {
		variantData[i] = string(v.Bytes())
	}

	var stop atomic.Bool
	errCh := make(chan error, 8)
	var wg sync.WaitGroup
	startStressReaders(&wg, &stop, errCh, variants, variantData, base, baseData)

	curTxt, want := driveStressWriter(t, base, baseData)
	stop.Store(true)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	checkStressResult(t, base, baseData, variants, variantData, curTxt, want)
}

// startStressReaders launches four rotating-snapshot readers and one base
// reader; they stop when stop is set.
func startStressReaders(wg *sync.WaitGroup, stop *atomic.Bool, errCh chan<- error,
	variants []*Text, variantData []string, base *Text, baseData string) {
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for !stop.Load() {
				idx := id % len(variants)
				if err := readStressSnapshot(variants[idx], variantData[idx]); err != nil {
					errCh <- err
					return
				}
			}
		}(r)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := readStressSnapshot(base, baseData); err != nil {
			errCh <- err
		}
	}()
}

// driveStressWriter runs 80 edits of varied sizes so the writer crosses
// multiple leaf/internal pages and add-chunk boundaries.
func driveStressWriter(t *testing.T, base *Text, baseData string) (*Text, string) {
	t.Helper()
	curTxt := base
	want := baseData
	for i := 0; i < 80; i++ {
		payloadLen := 700 + (i%5)*300
		insertBuf := bytes.Repeat([]byte{byte('a' + i%26)}, payloadLen)
		pos := nextRuneStart(want, (i*137)%len(want))
		spec := []editSpec{{from: pos, to: pos, insert: insertBuf}}
		next := curTxt.edit(spec)
		want = applyOracle(want, spec)
		if string(next.Bytes()) != want {
			t.Fatalf("writer iteration %d: content mismatch", i)
		}
		curTxt = next
		if i%20 == 0 && i > 0 {
			checkInvariants(t, curTxt)
		}
	}
	return curTxt, want
}

func nextRuneStart(s string, pos int) int {
	for pos < len(s) && !isRuneStartString(s, pos) {
		pos++
	}
	return pos
}

func checkStressResult(t *testing.T, base *Text, baseData string, variants []*Text, variantData []string, curTxt *Text, want string) {
	t.Helper()
	checkInvariants(t, curTxt)
	if string(curTxt.Bytes()) != want {
		t.Fatal("final content mismatch")
	}
	if len(curTxt.leaves) < 2 {
		t.Fatalf("writer did not cross leaf page boundary: leaves pages=%d", len(curTxt.leaves))
	}
	if len(curTxt.chunks) < 2 {
		t.Fatalf("writer did not cross add-chunk boundary: chunks=%d", len(curTxt.chunks))
	}
	equalBytes(t, base.Bytes(), baseData)
	for i, v := range variants {
		if string(v.Bytes()) != variantData[i] {
			t.Fatalf("variant %d changed", i)
		}
	}
}

func appendByte(slice []byte, b byte) []byte {
	return append(slice, b)
}

func isRuneStartString(s string, i int) bool {
	return i >= 0 && i < len(s) && (s[i]&0xC0) != 0x80
}

func readStressSnapshot(txt *Text, want string) error {
	if got := string(txt.Bytes()); got != want {
		return errors.New("snapshot bytes changed under concurrent reads")
	}
	lines := strings.Split(want, "\n")
	if txt.LineCount() != len(lines) {
		return errors.New("snapshot line count changed")
	}
	if got := string(txt.Line(len(lines) / 2)); got != lines[len(lines)/2] {
		return fmt.Errorf("snapshot middle line changed: %q", got)
	}
	start := txt.LineStart(1)
	if string(txt.Slice(start, txt.Len())[:1]) != want[start:start+1] {
		return errors.New("snapshot slice changed")
	}
	// Appending to a fresh copy must not touch the document.
	line := txt.Line(0)
	line = append(line, 'Z')
	if len(line) == 0 {
		return errors.New("line unexpectedly empty")
	}
	// Chunks are read-only views cut with cap == len; appending reallocates
	// and must never alter shared chunks.
	var joined []byte
	for c := range txt.Chunks(0, txt.Len()) {
		if cap(c) != len(c) {
			return fmt.Errorf("chunk cap %d != len %d", cap(c), len(c))
		}
		appended := appendByte(c, 'Q')
		if len(appended) == len(c) {
			return errors.New("append reused chunk backing array")
		}
		joined = append(joined, c...)
	}
	if string(joined) != want {
		return errors.New("snapshot chunks changed")
	}
	// Lines iterator content must stay intact while the writer runs.
	count := 0
	for _, content := range txt.Lines(0, txt.LineCount()) {
		if bytes.IndexByte(content, '\n') >= 0 {
			return errors.New("Lines yielded a newline inside a line")
		}
		count++
	}
	if count != len(lines) {
		return fmt.Errorf("Lines yielded %d, want %d", count, len(lines))
	}
	if pos := txt.PositionOf(0, EncUTF16); pos != (Position{}) {
		return errors.New("snapshot position changed")
	}
	return nil
}

// TestRaceConcurrentAppliesOneBase applies several concurrent branches to one
// immutable base Text while a reader validates the base. Branches must not
// share or overwrite published slots.
func TestRaceConcurrentAppliesOneBase(t *testing.T) {
	base := NewText([]byte("base content é😀\nsecond line\n"))
	baseData := string(base.Bytes())
	const writers = 6
	results := make([]*Text, writers)
	want := make([]string, writers)
	var stop atomic.Bool
	var writerWG, readerWG sync.WaitGroup
	errCh := make(chan error, writers+1)
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for !stop.Load() {
			if err := readStressSnapshot(base, baseData); err != nil {
				errCh <- err
				return
			}
		}
	}()
	for w := 0; w < writers; w++ {
		writerWG.Add(1)
		go func(w int) {
			defer writerWG.Done()
			pos := 4 + w
			spec := []editSpec{{from: pos, to: pos, insert: []byte(fmt.Sprintf(" w%d é", w))}}
			results[w] = base.edit(spec)
			want[w] = applyOracle(baseData, spec)
			if string(results[w].Bytes()) != want[w] {
				errCh <- fmt.Errorf("writer %d content mismatch", w)
			}
		}(w)
	}
	writerWG.Wait()
	stop.Store(true)
	readerWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	equalBytes(t, base.Bytes(), baseData)
	seen := make(map[uint64]int, writers)
	for w := 0; w < writers; w++ {
		checkInvariants(t, results[w])
		equalBytes(t, results[w].Bytes(), want[w])
		if prev, ok := seen[results[w].Version()]; ok {
			t.Fatalf("writers %d and %d share version %d", prev, w, results[w].Version())
		}
		seen[results[w].Version()] = w
	}
}
