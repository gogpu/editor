package document

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// raceCheckSnapshot verifies, without locks, that a Text snapshot read while
// the Model's writer is publishing new versions stays self-consistent and that
// caller mutation of returned slices never touches shared storage.
func raceCheckSnapshot(txt *Text) error {
	if txt == nil {
		return errors.New("nil snapshot")
	}
	data := txt.Bytes()
	if txt.Len() != len(data) {
		return fmt.Errorf("Len %d != bytes %d", txt.Len(), len(data))
	}
	if !utf8.Valid(data) {
		return errors.New("snapshot bytes are not valid UTF-8")
	}
	if err := raceCheckLines(txt, data); err != nil {
		return err
	}
	if err := raceCheckSlices(txt, data); err != nil {
		return err
	}
	return raceCheckPositions(txt)
}

// raceCheckLines verifies line access and the Lines iterator of a snapshot.
func raceCheckLines(txt *Text, data []byte) error {
	lines := strings.Split(string(data), "\n")
	if txt.LineCount() != len(lines) {
		return fmt.Errorf("LineCount %d != %d", txt.LineCount(), len(lines))
	}
	for _, i := range []int{0, len(lines) / 2, len(lines) - 1} {
		if i < 0 || i >= len(lines) {
			continue
		}
		if got := string(txt.Line(i)); got != lines[i] {
			return fmt.Errorf("Line(%d) = %q, want %q", i, got, lines[i])
		}
	}
	count := 0
	for _, content := range txt.Lines(0, txt.LineCount()) {
		if bytes.IndexByte(content, '\n') >= 0 {
			return errors.New("Lines yielded a newline inside a line")
		}
		count++
	}
	if count != len(lines) {
		return fmt.Errorf("Lines yielded %d lines, want %d", count, len(lines))
	}
	return nil
}

// raceCheckSlices verifies Slice and Chunks and that appending to every
// returned slice never touches shared storage.
func raceCheckSlices(txt *Text, data []byte) error {
	if len(data) > 0 {
		mid := nextRuneStart(string(data), len(data)/2)
		if !bytes.Equal(txt.Slice(0, mid), data[:mid]) {
			return errors.New("Slice changed under concurrent reads")
		}
	}
	line := txt.Line(0)
	line = append(line, 'Q')
	if len(line) == 0 {
		return errors.New("Line(0) unexpectedly empty")
	}
	var joined []byte
	for c := range txt.Chunks(0, txt.Len()) {
		if cap(c) != len(c) {
			return fmt.Errorf("chunk cap %d != len %d", cap(c), len(c))
		}
		_ = append(c, 'Z')
		joined = append(joined, c...)
	}
	if !bytes.Equal(joined, data) {
		return errors.New("Chunks changed under concurrent reads")
	}
	return nil
}

// raceCheckPositions checks PositionOf/OffsetOf round trips of a snapshot.
func raceCheckPositions(txt *Text) error {
	if pos := txt.PositionOf(0, EncUTF16); pos != (Position{}) {
		return fmt.Errorf("PositionOf(0) = %+v", pos)
	}
	end := txt.PositionOf(txt.Len(), EncUTF16)
	if off := txt.OffsetOf(end, EncUTF16); off != txt.Len() {
		return fmt.Errorf("OffsetOf(PositionOf(end)) = %d, want %d", off, txt.Len())
	}
	return nil
}

// raceEditStep builds one deterministic edit on oracle, applies it through the
// Model, and returns the new snapshot and oracle (or an error, so the caller
// can stop its reader goroutines before failing).
func raceEditStep(m *Model, cur *Text, oracle string, i int) (*Text, string, error) {
	bounds := runeBoundaries(oracle)
	var from, to int
	var ins []byte
	switch i % 4 {
	case 0:
		from = bounds[(i*37)%len(bounds)]
		to = from
		ins = normalizeInsert([]byte(strings.Repeat("xé😀\n", 180+i%220)))
	case 1:
		a := (i * 13) % len(bounds)
		b := (i * 17) % len(bounds)
		if a > b {
			a, b = b, a
		}
		from, to = bounds[a], bounds[b]
	case 2:
		a := (i * 29) % len(bounds)
		b := (i*29 + 2) % len(bounds)
		if a > b {
			a, b = b, a
		}
		from, to = bounds[a], bounds[b]
		ins = []byte("REPLACE")
	default:
		from = bounds[(i*7)%len(bounds)]
		to = from
		ins = []byte("z")
	}
	spec := ChangeSpec{From: from, To: to, Insert: ins}
	edit := propEdit{from: from, to: to, insert: ins}
	want := string(propSplice([]byte(oracle), []propEdit{edit}))
	cs := NewChangeSet(cur, spec)
	tx := &Transaction{Changes: cs, BaseVersion: cur.Version(), UserEvent: "race.edit"}
	if i%3 == 0 {
		wb := runeBoundaries(want)
		pos := wb[(i*11)%len(wb)]
		sel := SingleSelection(pos, pos)
		tx.Selection = &sel
	}
	next, err := m.Apply(tx)
	if err != nil {
		return nil, "", fmt.Errorf("step %d Apply: %w", i, err)
	}
	if got := string(next.Bytes()); got != want {
		return nil, "", fmt.Errorf("step %d Apply result = %q, want %q", i, got, want)
	}
	return next, want, nil
}

// raceReaderLoop validates current and held snapshots until stop is set.
func raceReaderLoop(m *Model, stop *atomic.Bool, id int, report func(error)) {
	var held *Text
	for !stop.Load() {
		cur := m.Text()
		if id%2 == 0 || held == nil {
			held = cur
		}
		if err := raceCheckSnapshot(cur); err != nil {
			report(fmt.Errorf("reader %d current snapshot: %w", id, err))
			return
		}
		if err := raceCheckSnapshot(held); err != nil {
			report(fmt.Errorf("reader %d held snapshot: %w", id, err))
			return
		}
	}
}

// raceSubChurn subscribes and unsubscribes concurrently with applies.
func raceSubChurn(m *Model, stop *atomic.Bool, wg *sync.WaitGroup, report func(error)) {
	defer wg.Done()
	for !stop.Load() {
		unsub := m.Subscribe(func(prev, next *Text, tx Transaction) {
			if prev == nil || next == nil {
				report(errors.New("subscriber saw nil snapshot"))
				return
			}
			_ = prev.Len()
			_ = next.Version()
			_ = tx.BaseVersion
		})
		unsub()
		unsub()
	}
}

// raceDriveWriter applies deterministic edits and periodic Compact calls,
// returning the last snapshot and the independent oracle.
func raceDriveWriter(m *Model, base *Text, oracle string, edits int) (*Text, string, error) {
	cur := base
	for i := 0; i < edits; i++ {
		next, nextOracle, err := raceEditStep(m, cur, oracle, i)
		if err != nil {
			return nil, "", err
		}
		cur, oracle = next, nextOracle
		if i%25 != 0 {
			continue
		}
		m.Compact()
		cur = m.Text()
		if got := string(cur.Bytes()); got != oracle {
			return nil, "", fmt.Errorf("after Compact step %d content = %q, want %q", i, got, oracle)
		}
	}
	return cur, oracle, nil
}

// TestRaceModelReadersWriterCompact runs readers over Model.Text() snapshots
// while the single writer applies edits that grow and shrink the document
// across chunk and node-page boundaries, compacts periodically, and another
// goroutine subscribes and unsubscribes concurrently.
func TestRaceModelReadersWriterCompact(t *testing.T) {
	baseDoc := strings.Repeat("alpha beta é😀\nsecond line\n", 40)
	base := NewText([]byte(baseDoc))
	m := NewModel(base)

	var stop atomic.Bool
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raceReaderLoop(m, &stop, id, report)
		}(r)
	}
	wg.Add(1)
	go raceSubChurn(m, &stop, &wg, report)

	edits := 2500
	if raceEnabled {
		edits = 250
	}
	cur, oracle, err := raceDriveWriter(m, base, baseDoc, edits)
	if err != nil {
		stop.Store(true)
		wg.Wait()
		t.Fatal(err)
	}
	stop.Store(true)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := string(m.Text().Bytes()); got != oracle {
		t.Fatalf("final content = %q, want %q", got, oracle)
	}
	checkInvariants(t, m.Text())
	if m.Text().Version() != cur.Version() {
		t.Fatalf("final version = %d, want %d", m.Text().Version(), cur.Version())
	}
}

// raceReentrantModel holds the subscribers of the re-entrant race scenario.
type raceReentrantModel struct {
	m         *Model
	log       []string
	nestedErr error
}

// onA re-enters Apply on an outer transaction.
func (h *raceReentrantModel) onA(prev, next *Text, tx Transaction) {
	h.log = append(h.log, "A:"+tx.UserEvent)
	if tx.UserEvent != "outer" {
		return
	}
	_ = string(prev.Bytes())
	_ = string(next.Bytes())
	innerCS := NewChangeSet(next, ChangeSpec{From: 0, To: 0, Insert: []byte("n")})
	sel := SingleSelection(0, 0)
	_, h.nestedErr = h.m.Apply(&Transaction{
		Changes:     innerCS,
		Selection:   &sel,
		BaseVersion: next.Version(),
		UserEvent:   "inner",
	})
}

// onB records notifications and checks the snapshots are non-nil.
func (h *raceReentrantModel) onB(prev, next *Text, tx Transaction) {
	h.log = append(h.log, "B:"+tx.UserEvent)
	if prev == nil || next == nil {
		h.nestedErr = errors.New("subscriber saw nil snapshot")
	}
}

// raceReentrantOuterStep performs one outer edit and checks the outer snapshot
// and the model state after the nested edit.
func raceReentrantOuterStep(m *Model, cur *Text, oracle string, i int,
	wantLog []string) (*Text, string, []string, error) {
	bounds := runeBoundaries(oracle)
	pos := bounds[(i*23)%len(bounds)]
	ins := fmt.Sprintf("e%d", i)
	outerWant := oracle[:pos] + ins + oracle[pos:]
	cs := NewChangeSet(cur, ChangeSpec{From: pos, To: pos, Insert: []byte(ins)})
	next, err := m.Apply(&Transaction{
		Changes:     cs,
		BaseVersion: cur.Version(),
		UserEvent:   "outer",
	})
	if err != nil {
		return nil, "", nil, fmt.Errorf("step %d outer Apply: %w", i, err)
	}
	if got := string(next.Bytes()); got != outerWant {
		return nil, "", nil, fmt.Errorf("step %d outer snapshot = %q, want %q", i, got, outerWant)
	}
	oracle = "n" + outerWant
	cur = m.Text()
	if got := string(cur.Bytes()); got != oracle {
		return nil, "", nil, fmt.Errorf("step %d model text = %q, want %q", i, got, oracle)
	}
	wantLog = append(wantLog, "A:outer", "B:outer", "A:inner", "B:inner")
	return cur, oracle, wantLog, nil
}

// raceRunReentrantWriter drives the re-entrant writer loop.
func raceRunReentrantWriter(m *Model, h *raceReentrantModel, oracle string,
	iterations int) (string, []string, error) {
	cur := m.Text()
	var wantLog []string
	for i := 0; i < iterations; i++ {
		if i%4 == 3 {
			sel := SingleSelection(0, 0)
			if _, err := m.Apply(&Transaction{
				Selection:   &sel,
				BaseVersion: cur.Version(),
				UserEvent:   "select",
			}); err != nil {
				return "", nil, fmt.Errorf("step %d selection Apply: %w", i, err)
			}
			wantLog = append(wantLog, "A:select", "B:select")
			continue
		}
		var err error
		cur, oracle, wantLog, err = raceReentrantOuterStep(m, cur, oracle, i, wantLog)
		if err != nil {
			return "", nil, err
		}
		if h.nestedErr != nil {
			return "", nil, fmt.Errorf("step %d nested Apply: %w", i, h.nestedErr)
		}
	}
	return oracle, wantLog, nil
}

// TestRaceModelReentrantApplyUnderRace exercises re-entrant Apply from a
// subscriber while readers load snapshots of the Model.
func TestRaceModelReentrantApplyUnderRace(t *testing.T) {
	iterations := 60
	if raceEnabled {
		iterations = 16
	}
	for seed := 0; seed < 2; seed++ {
		raceReentrantSeed(t, seed, iterations)
	}
}

// raceReentrantSeed runs one seeded re-entrant race scenario.
func raceReentrantSeed(t *testing.T, seed, iterations int) {
	t.Helper()
	baseDoc := "base é😀\nline\n"
	m := NewModel(NewText([]byte(baseDoc)))
	var stop atomic.Bool
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raceReaderLoop(m, &stop, id, func(err error) {
				report(fmt.Errorf("reader %d: %w", id, err))
			})
		}(r)
	}

	h := &raceReentrantModel{m: m}
	m.Subscribe(h.onA)
	m.Subscribe(h.onB)
	oracle, wantLog, err := raceRunReentrantWriter(m, h, baseDoc, iterations)
	if err != nil {
		stop.Store(true)
		wg.Wait()
		t.Fatalf("seed %d: %v", seed, err)
	}
	stop.Store(true)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got, want := strings.Join(h.log, ","), strings.Join(wantLog, ","); got != want {
		t.Fatalf("seed %d notification log mismatch:\n got %s\nwant %s", seed, got, want)
	}
	if got := string(m.Text().Bytes()); got != oracle {
		t.Fatalf("seed %d final text = %q, want %q", seed, got, oracle)
	}
	checkInvariants(t, m.Text())
}
