package document

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// binaryFormatVersion identifies the binary serialization format of ChangeDesc
// and ChangeSet.
const binaryFormatVersion byte = 1

// narrow32 converts v to int32, reporting whether it fits.
func narrow32(v int64) (int32, bool) {
	if v < math.MinInt32 || v > math.MaxInt32 {
		return 0, false
	}
	return int32(v), true
}

// encodeUvarint appends a non-negative value as an unsigned varint.
func encodeUvarint(out []byte, v int64) ([]byte, error) {
	if v < 0 {
		return nil, fmt.Errorf("document: negative varint value %d", v)
	}
	return binary.AppendUvarint(out, uint64(v)), nil
}

// appendSectionBinary encodes one section pair as two uvarints: len, and
// ins+1 (0 encodes unchanged -1).
func appendSectionBinary(out []byte, ln, ins int32) ([]byte, error) {
	var err error
	out, err = encodeUvarint(out, int64(ln))
	if err != nil {
		return nil, err
	}
	return encodeUvarint(out, int64(ins)+1)
}

// MarshalBinary serializes the change description to the versioned binary
// format: byte 0 is the format version 1, followed by uvarint(len),
// uvarint(ins+1) for every section pair. An empty description is [0x01].
func (cd ChangeDesc) MarshalBinary() ([]byte, error) {
	secs := cd.sections
	out := make([]byte, 0, 1+len(secs)*2)
	out = append(out, binaryFormatVersion)
	for i := 0; i < len(secs); i += 2 {
		var err error
		out, err = appendSectionBinary(out, secs[i], secs[i+1])
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MarshalBinary serializes the change set to the versioned binary format:
// byte 0 is the format version 1, followed for every section pair by
// uvarint(len), uvarint(ins+1) and, when ins > 0, the ins raw bytes of
// inserted text.
func (cs ChangeSet) MarshalBinary() ([]byte, error) {
	secs := cs.desc.sections
	out := make([]byte, 0, 1+len(secs)*2)
	out = append(out, binaryFormatVersion)
	for i := 0; i < len(secs); i += 2 {
		var err error
		out, err = appendSectionBinary(out, secs[i], secs[i+1])
		if err != nil {
			return nil, err
		}
		if ins := secs[i+1]; ins > 0 {
			text := insertedAt(cs.inserted, i>>1)
			if len(text) != int(ins) {
				return nil, fmt.Errorf("document: inserted text length %d does not match section length %d: %w",
					len(text), int(ins), ErrInvalidText)
			}
			out = append(out, text...)
		}
	}
	return out, nil
}

// decodeSectionPair reads one (len, ins) section pair at off and returns the
// offset just past the pair.
func decodeSectionPair(data []byte, off int) (ln, ins int32, next int, err error) {
	lnRaw, n := binary.Uvarint(data[off:])
	if n <= 0 {
		return 0, 0, 0, fmt.Errorf("document: invalid section length varint at offset %d", off)
	}
	off += n
	if off >= len(data) {
		return 0, 0, 0, fmt.Errorf("document: missing section replacement length at offset %d", off)
	}
	insRaw, n := binary.Uvarint(data[off:])
	if n <= 0 {
		return 0, 0, 0, fmt.Errorf("document: invalid section replacement varint at offset %d", off)
	}
	off += n
	if lnRaw > math.MaxInt32 {
		return 0, 0, 0, fmt.Errorf("document: section length %d exceeds the 2 GiB document limit", lnRaw)
	}
	if insRaw > math.MaxInt32+1 {
		return 0, 0, 0, fmt.Errorf("document: section replacement %d exceeds the 2 GiB document limit", insRaw)
	}
	lnV, ok := narrow32(int64(lnRaw))
	if !ok {
		return 0, 0, 0, fmt.Errorf("document: section length %d out of range", lnRaw)
	}
	insV, ok := narrow32(int64(insRaw) - 1)
	if !ok {
		return 0, 0, 0, fmt.Errorf("document: section replacement %d out of range", insRaw)
	}
	if lnV == 0 && insV < 0 {
		return 0, 0, 0, fmt.Errorf("document: zero-length unchanged section")
	}
	return lnV, insV, off, nil
}

// addSectionTotals accumulates section lengths, rejecting totals above the
// 2 GiB document limit.
func addSectionTotals(oldLen, newLen *int64, ln, ins int32) error {
	*oldLen += int64(ln)
	if *oldLen > math.MaxInt32 {
		return fmt.Errorf("document: accumulated document length exceeds the 2 GiB document limit")
	}
	if ins < 0 {
		*newLen += int64(ln)
	} else {
		*newLen += int64(ins)
	}
	if *newLen > math.MaxInt32 {
		return fmt.Errorf("document: accumulated new length exceeds the 2 GiB document limit")
	}
	return nil
}

// UnmarshalBinary decodes a ChangeDesc produced by MarshalBinary. It validates
// the version and bounds and leaves the receiver unchanged on error.
func (cd *ChangeDesc) UnmarshalBinary(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("document: empty change desc binary data")
	}
	if data[0] != binaryFormatVersion {
		return fmt.Errorf("document: unsupported change desc binary version %d", data[0])
	}
	secs, err := decodeDescSections(data[1:])
	if err != nil {
		return err
	}
	cd.sections = secs
	return nil
}

// decodeDescSections decodes section pairs until the end of data.
func decodeDescSections(data []byte) ([]int32, error) {
	var secs []int32
	var oldLen, newLen int64
	off := 0
	for off < len(data) {
		ln, ins, next, err := decodeSectionPair(data, off)
		if err != nil {
			return nil, err
		}
		off = next
		if err := addSectionTotals(&oldLen, &newLen, ln, ins); err != nil {
			return nil, err
		}
		secs = append(secs, ln, ins)
	}
	return secs, nil
}

// UnmarshalBinary decodes a ChangeSet produced by MarshalBinary. It validates
// the version, bounds, inserted text and leaves the receiver unchanged on
// error.
func (cs *ChangeSet) UnmarshalBinary(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("document: empty change set binary data")
	}
	if data[0] != binaryFormatVersion {
		return fmt.Errorf("document: unsupported change set binary version %d", data[0])
	}
	secs, inserted, err := decodeSetSections(data[1:])
	if err != nil {
		return err
	}
	cs.desc = ChangeDesc{sections: secs}
	cs.inserted = inserted
	return nil
}

// decodeSetSections decodes section pairs and their inline inserted text.
func decodeSetSections(data []byte) ([]int32, [][]byte, error) {
	var secs []int32
	var inserted [][]byte
	var oldLen, newLen int64
	off := 0
	for off < len(data) {
		ln, ins, next, err := decodeSectionPair(data, off)
		if err != nil {
			return nil, nil, err
		}
		off = next
		if err := addSectionTotals(&oldLen, &newLen, ln, ins); err != nil {
			return nil, nil, err
		}
		secs = append(secs, ln, ins)
		if ins > 0 {
			text, err := takeInsertedBytes(data, &off, int(ins))
			if err != nil {
				return nil, nil, err
			}
			inserted = addInsert(inserted, secs, text)
		}
	}
	return secs, inserted, nil
}

// takeInsertedBytes reads and copies n inserted bytes at *off.
func takeInsertedBytes(data []byte, off *int, n int) ([]byte, error) {
	if n > len(data)-*off {
		return nil, fmt.Errorf("document: truncated inserted text at offset %d", *off)
	}
	text := make([]byte, n)
	copy(text, data[*off:*off+n])
	*off += n
	if !utf8.Valid(text) || bytes.IndexByte(text, '\r') >= 0 {
		return nil, fmt.Errorf("document: inserted text is not valid UTF-8 or contains '\\r': %w", ErrInvalidText)
	}
	return text, nil
}

// MarshalJSON encodes the change description as a flat JSON array of integers
// [len, ins, len, ins, ...] (CM6 toJSON, codemirror/state src/change.ts:167,
// commit 821d9b7). An empty description encodes as [].
func (cd ChangeDesc) MarshalJSON() ([]byte, error) {
	secs := cd.sections
	out := make([]byte, 0, 2+len(secs)*4)
	out = append(out, '[')
	for i, v := range secs {
		if i > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendInt(out, int64(v), 10)
	}
	out = append(out, ']')
	return out, nil
}

// UnmarshalJSON decodes the flat JSON array produced by MarshalJSON. It rejects
// null, non-arrays, non-integers, odd lengths, negative lengths, replacements
// below -1 and lengths above the 2 GiB document limit. The receiver is left
// unchanged on error.
func (cd *ChangeDesc) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("document: change desc JSON is not valid UTF-8")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return fmt.Errorf("document: change desc JSON must be an array")
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(data, &parts); err != nil {
		return fmt.Errorf("document: invalid change desc JSON: %w", err)
	}
	if len(parts)%2 != 0 {
		return fmt.Errorf("document: change desc JSON has odd length %d", len(parts))
	}
	secs := make([]int32, 0, len(parts))
	var oldLen, newLen int64
	for i := 0; i < len(parts); i += 2 {
		ln, err := jsonInt32(parts[i], 0, "section length")
		if err != nil {
			return err
		}
		ins, err := jsonInt32(parts[i+1], -1, "section replacement")
		if err != nil {
			return err
		}
		if ln == 0 && ins < 0 {
			return fmt.Errorf("document: zero-length unchanged section")
		}
		if err := addSectionTotals(&oldLen, &newLen, ln, ins); err != nil {
			return err
		}
		secs = append(secs, ln, ins)
	}
	cd.sections = secs
	return nil
}

// decodeJSONInt parses a raw JSON integer literal, rejecting fractions,
// exponents, strings, booleans, null and containers.
func decodeJSONInt(raw []byte) (int64, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return 0, fmt.Errorf("document: empty JSON integer")
	}
	for i, c := range b {
		if c == '-' && i == 0 {
			continue
		}
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("document: JSON value is not an integer")
		}
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("document: invalid JSON integer: %w", err)
	}
	return n, nil
}

// jsonInt32 parses a raw JSON integer and checks it lies in [minVal, MaxInt32].
func jsonInt32(raw []byte, minVal int64, what string) (int32, error) {
	n, err := decodeJSONInt(raw)
	if err != nil {
		return 0, err
	}
	if n < minVal || n > math.MaxInt32 {
		return 0, fmt.Errorf("document: %s %d out of range", what, n)
	}
	v, ok := narrow32(n)
	if !ok {
		return 0, fmt.Errorf("document: %s %d out of range", what, n)
	}
	return v, nil
}

// MarshalJSON encodes the change set in CM6's JSON shape
// (codemirror/state src/change.ts:299-308, commit 821d9b7): a bare integer len
// for an unchanged section, [len] for a deletion, and [len, line, ...] with the
// inserted text split on '\n' for a replacement.
func (cs ChangeSet) MarshalJSON() ([]byte, error) {
	secs := cs.desc.sections
	out := make([]byte, 0, 2+len(secs)*4)
	out = append(out, '[')
	for i := 0; i < len(secs); i += 2 {
		if i > 0 {
			out = append(out, ',')
		}
		var err error
		out, err = appendChangeSetJSONPart(out, secs[i], secs[i+1], cs.inserted, i>>1)
		if err != nil {
			return nil, err
		}
	}
	out = append(out, ']')
	return out, nil
}

// appendChangeSetJSONPart appends one section pair to the JSON output.
func appendChangeSetJSONPart(out []byte, ln, ins int32, inserted [][]byte, pair int) ([]byte, error) {
	if ins < 0 {
		return strconv.AppendInt(out, int64(ln), 10), nil
	}
	out = append(out, '[')
	out = strconv.AppendInt(out, int64(ln), 10)
	if ins == 0 {
		return append(out, ']'), nil
	}
	text := insertedAt(inserted, pair)
	if len(text) != int(ins) {
		return nil, fmt.Errorf("document: inserted text length %d does not match section length %d: %w",
			len(text), int(ins), ErrInvalidText)
	}
	for _, line := range bytes.Split(text, []byte{'\n'}) {
		out = append(out, ',')
		quoted, err := json.Marshal(string(line))
		if err != nil {
			return nil, fmt.Errorf("document: marshal inserted line: %w", err)
		}
		out = append(out, quoted...)
	}
	return append(out, ']'), nil
}

// UnmarshalJSON decodes the CM6 JSON shape produced by MarshalJSON. It rejects
// invalid UTF-8, null, non-arrays, non-integer lengths, negative lengths,
// nested or unknown shapes, empty inner arrays and line breaks inside lines.
// The receiver is left unchanged on error.
func (cs *ChangeSet) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("document: change set JSON is not valid UTF-8")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return fmt.Errorf("document: change set JSON must be an array")
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(data, &parts); err != nil {
		return fmt.Errorf("document: invalid change set JSON: %w", err)
	}
	var b setJSONBuilder
	for _, part := range parts {
		if err := b.processPart(part); err != nil {
			return err
		}
	}
	cs.desc = ChangeDesc{sections: b.sections}
	cs.inserted = b.inserted
	return nil
}

// setJSONBuilder accumulates decoded ChangeSet JSON parts.
type setJSONBuilder struct {
	sections       []int32
	inserted       [][]byte
	oldLen, newLen int64
}

// processPart decodes one JSON part.
func (b *setJSONBuilder) processPart(part []byte) error {
	p := bytes.TrimSpace(part)
	if len(p) == 0 {
		return fmt.Errorf("document: empty change set JSON part")
	}
	if p[0] != '[' {
		ln, err := jsonInt32(p, 0, "section length")
		if err != nil {
			return err
		}
		return b.appendPair(ln, -1, nil)
	}
	var inner []json.RawMessage
	if err := json.Unmarshal(p, &inner); err != nil {
		return fmt.Errorf("document: invalid change set JSON part: %w", err)
	}
	if len(inner) == 0 {
		return fmt.Errorf("document: change set JSON part must not be empty")
	}
	ln, err := jsonInt32(inner[0], 0, "section length")
	if err != nil {
		return err
	}
	if len(inner) == 1 {
		return b.appendPair(ln, 0, nil)
	}
	text, err := decodeJSONLines(inner[1:])
	if err != nil {
		return err
	}
	if len(text) > math.MaxInt32 {
		return fmt.Errorf("document: inserted text exceeds the 2 GiB document limit")
	}
	ins, ok := narrow32(int64(len(text)))
	if !ok {
		return fmt.Errorf("document: inserted text exceeds the 2 GiB document limit")
	}
	return b.appendPair(ln, ins, text)
}

// appendPair validates the cumulative lengths and appends one section pair.
func (b *setJSONBuilder) appendPair(ln, ins int32, text []byte) error {
	if ln == 0 && ins < 0 {
		return fmt.Errorf("document: zero-length unchanged section")
	}
	if err := addSectionTotals(&b.oldLen, &b.newLen, ln, ins); err != nil {
		return err
	}
	b.sections = append(b.sections, ln, ins)
	if ins > 0 {
		b.inserted = addInsert(b.inserted, b.sections, text)
	}
	return nil
}

// decodeJSONLines joins JSON string elements with '\n', enforcing that each
// element is a valid UTF-8 line without '\r' or '\n'.
func decodeJSONLines(parts []json.RawMessage) ([]byte, error) {
	var sb strings.Builder
	for i, raw := range parts {
		line, err := decodeJSONStringValue(raw)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(line, "\r\n") {
			return nil, fmt.Errorf("document: inserted line contains a line break: %w", ErrInvalidText)
		}
		if !utf8.ValidString(line) {
			return nil, fmt.Errorf("document: inserted line is not valid UTF-8: %w", ErrInvalidText)
		}
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(line)
	}
	return []byte(sb.String()), nil
}

// decodeJSONStringValue parses a raw JSON string element.
func decodeJSONStringValue(raw []byte) (string, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] != '"' {
		return "", fmt.Errorf("document: change set JSON part element must be a string")
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("document: invalid JSON string: %w", err)
	}
	return s, nil
}
