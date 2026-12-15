package document

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"unicode/utf8"
)

// EOL is the line-ending style remembered from a loaded file and re-applied
// by Save.
type EOL uint8

const (
	// EOLLF saves line breaks as '\n' (the zero value).
	EOLLF EOL = iota
	// EOLCRLF saves line breaks as "\r\n".
	EOLCRLF
)

// Format records how a document was stored on disk: its line-ending style and
// whether a UTF-8 BOM preceded the content.
type Format struct {
	EOL EOL
	BOM bool
}

// LoadOptions selects the loading policy. The zero value is the Phase 1
// policy: UTF-8 only, invalid UTF-8 returns an error. Future policies are
// additive fields.
type LoadOptions struct{}

// utf8BOM is the byte order mark stripped on load and re-emitted on save.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// eolCounts counts raw line terminators before normalisation.
type eolCounts struct {
	cr   int64
	lf   int64
	crlf int64
}

// eol applies the VS Code _getEOL rule: more than half of all terminators
// being CR-based selects CRLF; a tie, zero terminators or mostly LF selects
// LF.
func (c eolCounts) eol() EOL {
	total := c.cr + c.lf + c.crlf
	if total == 0 {
		return EOLLF
	}
	totalCR := c.cr + c.crlf
	if totalCR > total/2 {
		return EOLCRLF
	}
	return EOLLF
}

// loadSink accumulates normalised bytes into fixed 64 KiB original chunks and
// records one piece per chunk. A chunk boundary that would split a UTF-8 rune
// is moved back to the previous rune boundary, leaving a few unused bytes
// instead of split runes.
type loadSink struct {
	chunks   []*chunk
	pieces   []piece
	lines    []*lineIndex
	cur      *chunk
	curLines *lineIndex
	fill     int
	curLF    int32
	total    int64
}

// writePlain appends non-newline valid UTF-8 bytes, respecting chunk and rune
// boundaries.
func (s *loadSink) writePlain(data []byte) error {
	for len(data) > 0 {
		if s.cur == nil {
			s.cur = new(chunk)
			s.curLines = nil
			s.fill = 0
			s.curLF = 0
		}
		rem := chunkSize - s.fill
		if len(data) <= rem {
			if s.total+int64(len(data)) > math.MaxInt32 {
				return fmt.Errorf("document: load: document exceeds the 2 GiB limit")
			}
			copy(s.cur[s.fill:s.fill+len(data)], data)
			s.fill += len(data)
			s.total += int64(len(data))
			if s.fill == chunkSize {
				s.finalize()
			}
			return nil
		}
		take := rem
		for take > 0 && !utf8.RuneStart(data[take]) {
			take--
		}
		if take == 0 {
			s.finalize()
			continue
		}
		if s.total+int64(take) > math.MaxInt32 {
			return fmt.Errorf("document: load: document exceeds the 2 GiB limit")
		}
		copy(s.cur[s.fill:s.fill+take], data[:take])
		s.fill += take
		s.total += int64(take)
		data = data[take:]
		s.finalize()
	}
	return nil
}

// writeLineFeed appends one normalised '\n'.
func (s *loadSink) writeLineFeed() error {
	if s.total+1 > math.MaxInt32 {
		return fmt.Errorf("document: load: document exceeds the 2 GiB limit")
	}
	if s.cur == nil {
		s.cur = new(chunk)
		s.curLines = nil
		s.fill = 0
		s.curLF = 0
	}
	if s.curLines == nil {
		s.curLines = &lineIndex{}
	}
	appendLineOffset(s.curLines, toUint16(toInt32(s.fill)))
	s.cur[s.fill] = '\n'
	s.fill++
	s.curLF++
	s.total++
	if s.fill == chunkSize {
		s.finalize()
	}
	return nil
}

// finalize closes the current chunk and records its piece.
func (s *loadSink) finalize() {
	if s.cur == nil || s.fill == 0 {
		s.cur = nil
		s.curLines = nil
		s.fill = 0
		s.curLF = 0
		return
	}
	s.chunks = append(s.chunks, s.cur)
	s.lines = append(s.lines, s.curLines)
	s.pieces = append(s.pieces, piece{
		chunkIdx: toUint32(toInt32(len(s.chunks) - 1)),
		offset:   0,
		length:   toInt32(s.fill),
		lfCount:  s.curLF,
		lfBefore: 0,
		kind:     kindText,
	})
	s.cur = nil
	s.curLines = nil
	s.fill = 0
	s.curLF = 0
}

// finish flushes the final partial chunk and returns chunks and pieces.
func (s *loadSink) finish() ([]*chunk, []piece) {
	s.finalize()
	return s.chunks, s.pieces
}

// loader streams raw bytes through hold-back, normalisation and validation.
type loader struct {
	sink      *loadSink
	counts    eolCounts
	rawOffset int64
	pending   []byte
}

// feed processes one read chunk. At EOF all held bytes are processed too, so a
// trailing '\r' becomes a line break and an incomplete UTF-8 sequence errors.
func (ld *loader) feed(data []byte, eof bool) error {
	if len(ld.pending) > 0 {
		merged := make([]byte, 0, len(ld.pending)+len(data))
		merged = append(merged, ld.pending...)
		merged = append(merged, data...)
		data = merged
		ld.pending = ld.pending[:0]
	}
	if len(data) == 0 {
		return nil
	}
	if eof {
		return ld.process(data)
	}
	hold := holdBack(data)
	if err := ld.process(data[:len(data)-hold]); err != nil {
		return err
	}
	ld.pending = append(ld.pending[:0], data[len(data)-hold:]...)
	return nil
}

// process normalizes complete UTF-8 content and counts raw terminators.
func (ld *loader) process(data []byte) error {
	base := ld.rawOffset
	i := 0
	for i < len(data) {
		next := nextTerminator(data, i)
		if next > i {
			if err := ld.processText(data[i:next], base+int64(i)); err != nil {
				return err
			}
		}
		if next == len(data) {
			break
		}
		i = ld.consumeTerminator(data, next)
		if err := ld.sink.writeLineFeed(); err != nil {
			return err
		}
	}
	ld.rawOffset += int64(len(data))
	return nil
}

// processText validates one CR/LF-free segment and writes it normalized.
func (ld *loader) processText(seg []byte, base int64) error {
	if !utf8.Valid(seg) {
		off := base + int64(firstInvalidByte(seg))
		return fmt.Errorf("document: load: invalid UTF-8 at byte offset %d", off)
	}
	return ld.sink.writePlain(seg)
}

// nextTerminator returns the index of the next '\r' or '\n' at or after start,
// or len(data) when none exists.
func nextTerminator(data []byte, start int) int {
	for j := start; j < len(data); j++ {
		if data[j] == '\r' || data[j] == '\n' {
			return j
		}
	}
	return len(data)
}

// consumeTerminator counts one raw terminator at data[j] and returns the
// index just past it.
func (ld *loader) consumeTerminator(data []byte, j int) int {
	if data[j] == '\r' {
		if j+1 < len(data) && data[j+1] == '\n' {
			ld.counts.crlf++
			return j + 2
		}
		ld.counts.cr++
		return j + 1
	}
	ld.counts.lf++
	return j + 1
}

// firstInvalidByte returns the offset of the first invalid UTF-8 byte in data.
func firstInvalidByte(data []byte) int {
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			return i
		}
		i += size
	}
	return 0
}

// holdBack returns the length of the trailing bytes that must wait for the
// next read: an incomplete UTF-8 sequence at the end and, before it, a
// trailing '\r'.
func holdBack(data []byte) int {
	k := incompleteUTF8Suffix(data)
	headEnd := len(data) - k
	if headEnd > 0 && data[headEnd-1] == '\r' {
		return k + 1
	}
	return k
}

// incompleteUTF8Suffix returns the length of an incomplete UTF-8 sequence at
// the end of data, or 0 when the tail is complete or not a rune start.
func incompleteUTF8Suffix(data []byte) int {
	limit := 4
	if len(data) < limit {
		limit = len(data)
	}
	for back := 1; back <= limit; back++ {
		b := data[len(data)-back]
		if b&0xC0 == 0x80 {
			continue
		}
		if !utf8.FullRune(data[len(data)-back:]) {
			return back
		}
		return 0
	}
	return 0
}

// Load reads and validates a UTF-8 document from r. It strips a leading UTF-8
// BOM, normalizes \r\n and lone \r to \n, detects the saved EOL style, holds
// back a trailing \r and an incomplete UTF-8 sequence across read boundaries,
// and re-chunks the normalized text into fixed 64 KiB original chunks.
func Load(r io.Reader, opt LoadOptions) (*Text, Format, error) {
	_ = opt // Phase 1 policy is the zero value; future policies add fields.
	br := bufio.NewReaderSize(r, chunkSize)
	hasBOM, err := stripUTF8BOM(br)
	if err != nil {
		return nil, Format{}, err
	}
	ld := &loader{sink: &loadSink{}}
	if err := readAll(br, ld); err != nil {
		return nil, Format{}, err
	}
	return ld.text(), Format{EOL: ld.counts.eol(), BOM: hasBOM}, nil
}

// stripUTF8BOM consumes a leading UTF-8 BOM when present.
func stripUTF8BOM(br *bufio.Reader) (bool, error) {
	peek, err := br.Peek(3)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("document: load: %w", err)
	}
	if len(peek) != 3 || !bytes.Equal(peek, utf8BOM) {
		return false, nil
	}
	if _, derr := br.Discard(3); derr != nil {
		return false, fmt.Errorf("document: load: %w", derr)
	}
	return true, nil
}

// readAll feeds buffered reads into the loader until EOF.
func readAll(br *bufio.Reader, ld *loader) error {
	buf := make([]byte, 32<<10)
	for {
		n, rerr := br.Read(buf)
		if n > 0 {
			if ferr := ld.feed(buf[:n], errors.Is(rerr, io.EOF)); ferr != nil {
				return ferr
			}
		}
		if rerr == nil {
			continue
		}
		if !errors.Is(rerr, io.EOF) {
			return fmt.Errorf("document: load: %w", rerr)
		}
		if n == 0 {
			return ld.feed(nil, true)
		}
		return nil
	}
}

// text builds the immutable Text snapshot from the accumulated chunks.
func (ld *loader) text() *Text {
	chunks, pieces := ld.sink.finish()
	st := newStore(nil)
	st.chunks = chunks
	st.lineIdx = ld.sink.lines
	st.origChunks = toInt32(len(chunks))
	st.used = 0
	st.addChunk = -1
	ar := newArena()
	o := treeOps{s: st, a: ar}
	tree := o.build(pieces)
	version := st.lin.next.Add(1)
	return newTextLocked(st, ar, tree, version)
}

// NewText creates a Text from a byte slice through the Load pipeline and drops
// the Format. Invalid UTF-8 panics.
func NewText(content []byte) *Text {
	t, _, err := Load(bytes.NewReader(content), LoadOptions{})
	if err != nil {
		panic("document: NewText: " + err.Error())
	}
	return t
}

// Save writes t to w, re-applying the EOL style and leading BOM described by
// f. It returns the number of bytes written.
func Save(w io.Writer, t *Text, f Format) (int64, error) {
	if f.EOL != EOLLF && f.EOL != EOLCRLF {
		panic("document: invalid EOL")
	}
	var written int64
	if f.BOM {
		if err := writeAll(w, utf8BOM, &written); err != nil {
			return written, fmt.Errorf("document: save: %w", err)
		}
	}
	wkr := newPieceWalker(t.view(), t.chunks, t.root, t.rootIsLeaf, 0)
	crlf := []byte("\r\n")
	for wkr.valid {
		data := wkr.data()
		if f.EOL == EOLLF {
			if err := writeAll(w, data, &written); err != nil {
				return written, fmt.Errorf("document: save: %w", err)
			}
		} else {
			if err := writeCRLF(w, data, crlf, &written); err != nil {
				return written, fmt.Errorf("document: save: %w", err)
			}
		}
		wkr.next()
	}
	return written, nil
}

// writeCRLF writes data replacing every '\n' with crlf.
func writeCRLF(w io.Writer, data, crlf []byte, written *int64) error {
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			return writeAll(w, data, written)
		}
		if idx > 0 {
			if err := writeAll(w, data[:idx], written); err != nil {
				return err
			}
		}
		if err := writeAll(w, crlf, written); err != nil {
			return err
		}
		data = data[idx+1:]
	}
	return nil
}

// writeAll writes b to w completely, counting written bytes.
func writeAll(w io.Writer, b []byte, written *int64) error {
	n, err := w.Write(b)
	*written += int64(n)
	if err != nil {
		return err
	}
	if n != len(b) {
		return io.ErrShortWrite
	}
	return nil
}
