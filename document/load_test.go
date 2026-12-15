package document

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// chunkReader delivers data in requested chunk sizes to exercise read-boundary
// hold-back.
type chunkReader struct {
	data  []byte
	pos   int
	sizes []int
	si    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	want := len(p)
	if len(r.sizes) > 0 {
		sz := r.sizes[r.si%len(r.sizes)]
		r.si++
		if sz < want {
			want = sz
		}
	}
	n := len(r.data) - r.pos
	if n > want {
		n = want
	}
	copy(p[:n], r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

// eofReader returns its data together with io.EOF in one call.
type eofReader struct {
	data []byte
	done bool
}

func (r *eofReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, r.data)
	return n, io.EOF
}

// errAfterReader returns prefix bytes then err.
type errAfterReader struct {
	data []byte
	pos  int
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if r.pos < len(r.data) {
		n := copy(p, r.data[r.pos:])
		r.pos += n
		return n, nil
	}
	return 0, r.err
}

func TestLoadBasic(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		eol  EOL
		bom  bool
	}{
		{"empty", "", "", EOLLF, false},
		{"ascii no break", "abc", "abc", EOLLF, false},
		{"lf", "a\nb", "a\nb", EOLLF, false},
		{"trailing lf", "a\n", "a\n", EOLLF, false},
		{"crlf", "a\r\nb\r\n", "a\nb\n", EOLCRLF, false},
		{"lone cr", "a\rb\r", "a\nb\n", EOLCRLF, false},
		{"crlf dominant", "a\r\nb\r\nc\nd", "a\nb\nc\nd", EOLCRLF, false},
		{"tie lf", "a\r\nb\nc\n", "a\nb\nc\n", EOLLF, false},
		{"two line tie", "\r\n\n", "\n\n", EOLLF, false},
		{"single lf ties crlf count", "a\r\nb\n", "a\nb\n", EOLLF, false},
		{"cr at eof", "abc\r", "abc\n", EOLCRLF, false},
		{"bom", "\xEF\xBB\xBFhello", "hello", EOLLF, true},
		{"bom crlf", "\xEF\xBB\xBFa\r\nb", "a\nb", EOLCRLF, true},
		{"bom only", "\xEF\xBB\xBF", "", EOLLF, true},
		{"unicode crlf", "aé€😀\r\n", "aé€😀\n", EOLCRLF, false},
		{"unusual terminators stay", "a b c\u0085d\n", "a b c\u0085d\n", EOLLF, false},
		{"mixed lone and crlf", "\r\r\n\r", "\n\n\n", EOLCRLF, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			txt, format, err := Load(strings.NewReader(tt.in), LoadOptions{})
			if err != nil {
				t.Fatalf("Load error: %v", err)
			}
			checkInvariants(t, txt)
			equalBytes(t, txt.Bytes(), tt.want)
			if format.EOL != tt.eol || format.BOM != tt.bom {
				t.Fatalf("format %+v, want EOL=%d BOM=%v", format, tt.eol, tt.bom)
			}
			if txt.Version() != 1 {
				t.Fatalf("fresh version %d, want 1", txt.Version())
			}
			if bytes.IndexByte(txt.Bytes(), '\r') >= 0 {
				t.Fatal("document contains carriage return")
			}
			if txt.LineCount() != strings.Count(tt.want, "\n")+1 {
				t.Fatalf("LineCount %d, want %d", txt.LineCount(), strings.Count(tt.want, "\n")+1)
			}
		})
	}
}

func TestLoadTinyReadsHoldBack(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		want  string
		eol   EOL
		bom   bool
		sizes []int
	}{
		{"bom byte by byte", "\xEF\xBB\xBFhello", "hello", EOLLF, true, []int{1}},
		{"bom split", "\xEF\xBB\xBFworld", "world", EOLLF, true, []int{2, 1}},
		{"crlf byte by byte", "a\r\nb\r\n", "a\nb\n", EOLCRLF, false, []int{1}},
		{"crlf split", "a\r\nb\rc", "a\nb\nc", EOLCRLF, false, []int{2}},
		{"lone cr at boundary", "ab\rcd", "ab\ncd", EOLCRLF, false, []int{3}},
		{"cr at eof one byte", "a\r", "a\n", EOLCRLF, false, []int{1}},
		{"multibyte byte by byte", "hé€😀\r\nnext", "hé€😀\nnext", EOLCRLF, false, []int{1}},
		{"mixed sizes", "aé€😀\r\nb\rc", "aé€😀\nb\nc", EOLCRLF, false, []int{2, 3, 1, 4}},
		{"trailing incomplete then valid", "a\xE2\x82\xACb", "a€b", EOLLF, false, []int{1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &chunkReader{data: []byte(tt.in), sizes: tt.sizes}
			txt, format, err := Load(r, LoadOptions{})
			if err != nil {
				t.Fatalf("Load error: %v", err)
			}
			checkInvariants(t, txt)
			equalBytes(t, txt.Bytes(), tt.want)
			if format.EOL != tt.eol || format.BOM != tt.bom {
				t.Fatalf("format %+v, want EOL=%d BOM=%v", format, tt.eol, tt.bom)
			}
		})
	}
}

func TestLoadReaderReturnsDataWithEOF(t *testing.T) {
	r := &eofReader{data: []byte("\xEF\xBB\xBFa\r\nb\r")}
	txt, format, err := Load(r, LoadOptions{})
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), "a\nb\n")
	if format.EOL != EOLCRLF || !format.BOM {
		t.Fatalf("format %+v", format)
	}
}

func TestLoadInvalidUTF8(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"0xff", "abc\xFF"},
		{"truncated 2-byte at eof", "a\xC3"},
		{"truncated 3-byte", "abc\xE2\x82"},
		{"truncated at boundary", "ab\xE2"},
		{"surrogate", "\xED\xA0\x80"},
		{"overlong", "\xC0\xAF"},
		{"beyond max", "\xF4\x90\x80\x80"},
		{"continuation alone", "a\x80b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkLoadInvalidUTF8(t, c.in, false)
			checkLoadInvalidUTF8(t, c.in, true)
		})
	}
}

func checkLoadInvalidUTF8(t *testing.T, in string, tiny bool) {
	t.Helper()
	var r io.Reader = strings.NewReader(in)
	if tiny {
		r = &chunkReader{data: []byte(in), sizes: []int{1}}
	}
	txt, format, err := Load(r, LoadOptions{})
	if err == nil {
		t.Fatalf("tiny=%v: expected error", tiny)
	}
	if txt != nil {
		t.Fatal("expected nil Text on error")
	}
	if format != (Format{}) {
		t.Fatalf("expected zero Format on error, got %+v", format)
	}
	if !strings.Contains(err.Error(), "invalid UTF-8") {
		t.Fatalf("error %q does not mention invalid UTF-8", err)
	}
}

func TestNewTextPanicsOnInvalidUTF8(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("NewText did not panic on invalid UTF-8")
		}
	}()
	NewText([]byte{0xE2, 0x82})
}

func TestNewTextNormalisesAndCopies(t *testing.T) {
	src := []byte("a\r\nb\rc")
	txt := NewText(src)
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), "a\nb\nc")
	if txt.Version() != 1 {
		t.Fatalf("version %d", txt.Version())
	}
	src[0] = 'Z'
	equalBytes(t, txt.Bytes(), "a\nb\nc")
}

func TestLoadLargeRuneAtChunkBoundary(t *testing.T) {
	content := strings.Repeat("a", chunkSize-1) + "é" + "tail"
	txt, _, err := Load(strings.NewReader(content), LoadOptions{})
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), content)
	pieces := txt.collectPieces()
	if len(pieces) != 2 {
		t.Fatalf("pieces %d, want 2", len(pieces))
	}
	if pieces[0].length != chunkSize-1 || pieces[1].length != 6 {
		t.Fatalf("piece lengths %d, %d; want %d, 6", pieces[0].length, pieces[1].length, chunkSize-1)
	}
}

func TestLoadLargeCRLFRechunk(t *testing.T) {
	raw := strings.Repeat("line\r\n", 20000)
	want := strings.Repeat("line\n", 20000)
	txt, format, err := Load(strings.NewReader(raw), LoadOptions{})
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	checkInvariants(t, txt)
	equalBytes(t, txt.Bytes(), want)
	if format.EOL != EOLCRLF || format.BOM {
		t.Fatalf("format %+v", format)
	}
	if len(txt.collectPieces()) != 2 {
		t.Fatalf("pieces %d, want 2", len(txt.collectPieces()))
	}
	lineCount := strings.Count(want, "\n") + 1
	if txt.LineCount() != lineCount {
		t.Fatalf("LineCount %d, want %d", txt.LineCount(), lineCount)
	}
	equalBytes(t, txt.Line(150), "line")
}

func TestLoadReaderErrorPropagates(t *testing.T) {
	boom := errors.New("boom")
	_, _, err := Load(&errAfterReader{data: []byte("abc"), err: boom}, LoadOptions{})
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("error %v does not wrap boom", err)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	docs := []string{"", "abc", "a\nb\n", "a\n", "é€😀\nline2", "line1\nline2\nline3"}
	for _, doc := range docs {
		checkSaveAllFormats(t, NewText([]byte(doc)), doc)
	}
	piecesDocs := []struct {
		doc  string
		lens []int
	}{
		{"line1\nline2\nline3", []int{2, 4, 2, 5, 1, 3}},
		{"a\n\nb\n", []int{1, 1, 1, 1, 1}},
	}
	for _, pd := range piecesDocs {
		checkSaveAllFormats(t, textFromPieces(t, pd.doc, pd.lens), pd.doc)
	}
}

func checkSaveAllFormats(t *testing.T, txt *Text, doc string) {
	t.Helper()
	formats := []Format{{EOL: EOLLF}, {EOL: EOLCRLF}, {EOL: EOLLF, BOM: true}, {EOL: EOLCRLF, BOM: true}}
	for _, f := range formats {
		checkSaveRoundTrip(t, txt, doc, f)
	}
}

func checkSaveRoundTrip(t *testing.T, txt *Text, doc string, f Format) {
	t.Helper()
	var buf bytes.Buffer
	n, err := Save(&buf, txt, f)
	if err != nil {
		t.Fatalf("Save(%q, %+v) error: %v", doc, f, err)
	}
	if int(n) != buf.Len() {
		t.Fatalf("count %d != written %d", n, buf.Len())
	}
	body := doc
	if f.EOL == EOLCRLF {
		body = strings.ReplaceAll(body, "\n", "\r\n")
	}
	want := body
	if f.BOM {
		want = "\xEF\xBB\xBF" + body
	}
	if buf.String() != want {
		t.Fatalf("Save(%q, %+v) = %q, want %q", doc, f, buf.String(), want)
	}
	back, gotF, err := Load(bytes.NewReader(buf.Bytes()), LoadOptions{})
	if err != nil {
		t.Fatalf("reload error: %v", err)
	}
	equalBytes(t, back.Bytes(), doc)
	wantF := f
	if !strings.Contains(doc, "\n") {
		wantF.EOL = EOLLF
	}
	if gotF != wantF {
		t.Fatalf("format roundtrip %+v != %+v", gotF, wantF)
	}
}

type failWriter struct {
	limit int
	n     int
	err   error
	short bool
}

func (w *failWriter) Write(p []byte) (int, error) {
	if w.n >= w.limit {
		return 0, w.err
	}
	allow := w.limit - w.n
	if allow > len(p) {
		allow = len(p)
	}
	w.n += allow
	if allow < len(p) {
		if w.short {
			return allow, nil
		}
		return allow, w.err
	}
	return allow, nil
}

func TestSaveWriterErrorsAndValidation(t *testing.T) {
	txt := NewText([]byte("abcdef"))
	boom := errors.New("disk full")
	w := &failWriter{limit: 2, err: boom}
	n, err := Save(w, txt, Format{EOL: EOLLF})
	if !errors.Is(err, boom) {
		t.Fatalf("error %v does not wrap boom", err)
	}
	if n != 2 {
		t.Fatalf("written %d, want 2", n)
	}
	sw := &failWriter{limit: 2, short: true}
	n, err = Save(sw, txt, Format{EOL: EOLLF})
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write error %v, want ErrShortWrite", err)
	}
	if n != 2 {
		t.Fatalf("short write count %d, want 2", n)
	}
	var buf bytes.Buffer
	n, err = Save(&buf, NewText(nil), Format{EOL: EOLLF, BOM: true})
	if err != nil || n != 3 || buf.String() != "\xEF\xBB\xBF" {
		t.Fatalf("BOM-only save: n=%d err=%v buf=%q", n, err, buf.String())
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Save with invalid EOL did not panic")
			}
		}()
		_, _ = Save(&buf, txt, Format{EOL: EOL(9)})
	}()
}

func TestSaveCRLFAcrossPieceBoundaries(t *testing.T) {
	doc := "ab\ncd\nef\n"
	lens := []int{2, 1, 2, 1, 2, 1}
	txt := textFromPieces(t, doc, lens)
	var buf bytes.Buffer
	if _, err := Save(&buf, txt, Format{EOL: EOLCRLF}); err != nil {
		t.Fatalf("Save error: %v", err)
	}
	if buf.String() != "ab\r\ncd\r\nef\r\n" {
		t.Fatalf("saved %q", buf.String())
	}
}
