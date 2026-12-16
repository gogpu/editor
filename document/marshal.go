package document

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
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

// selectionRangeJSON is the JSON representation of one SelectionRange.
type selectionRangeJSON struct {
	Anchor int  `json:"anchor"`
	Head   int  `json:"head"`
	Assoc  int8 `json:"assoc"`
}

// selectionJSON is the JSON representation of a Selection.
type selectionJSON struct {
	Ranges []selectionRangeJSON `json:"ranges"`
	Main   int                  `json:"main"`
}

// checkCodecPosition validates a range position for encoding and decoding.
func checkCodecPosition(pos int, what string) error {
	if pos < 0 || pos > math.MaxInt32 {
		return fmt.Errorf("document: %s %d out of range", what, pos)
	}
	return nil
}

// encodeBinaryPos validates a position and converts it to an unsigned varint
// value.
func encodeBinaryPos(pos int, what string) (uint64, error) {
	if err := checkCodecPosition(pos, what); err != nil {
		return 0, err
	}
	return uint64(pos), nil //nolint:gosec // G115: checkCodecPosition ensures pos is non-negative and fits uint64.
}

// decodeBinaryPos validates an unsigned varint position and converts it to an
// int.
func decodeBinaryPos(raw uint64, what string) (int, error) {
	if raw > math.MaxInt32 {
		return 0, fmt.Errorf("document: %s %d exceeds the 2 GiB document limit", what, raw)
	}
	return int(int64(raw)), nil
}

// intFromUint64 checks that v fits [0, maxVal] and converts it to int.
func intFromUint64(v uint64, maxVal int, what string) (int, error) {
	if v > uint64(maxVal) { //nolint:gosec // G115: maxVal is a non-negative int.
		return 0, fmt.Errorf("document: %s %d out of range", what, v)
	}
	return int(int64(v)), nil //nolint:gosec // G115: v is bounded by maxVal, which fits int.
}

// readBinaryUvarint reads an unsigned varint at *off and advances it.
func readBinaryUvarint(data []byte, off *int, what string) (uint64, error) {
	v, n := binary.Uvarint(data[*off:])
	if n <= 0 {
		return 0, fmt.Errorf("document: invalid %s varint at offset %d", what, *off)
	}
	*off += n
	return v, nil
}

// nonNegUint64 converts a non-negative int to uint64, reporting false for a
// negative value.
func nonNegUint64(v int) (uint64, bool) {
	if v < 0 {
		return 0, false
	}
	return uint64(v), true
}

// takeLengthPrefixed reads a uvarint length followed by that many bytes at
// *off and advances it past the payload.
func takeLengthPrefixed(data []byte, off *int, what string) ([]byte, error) {
	ln, err := readBinaryUvarint(data, off, what+" length")
	if err != nil {
		return nil, err
	}
	rem, ok := nonNegUint64(len(data) - *off)
	if !ok || ln > rem {
		return nil, fmt.Errorf("document: truncated %s at offset %d", what, *off)
	}
	end := *off + int(ln) //nolint:gosec // G115: ln is bounded by remaining, which fits int.
	payload := data[*off:end]
	*off = end
	return payload, nil
}

// appendLengthPrefixed appends a uvarint length and payload bytes.
func appendLengthPrefixed(out, payload []byte) []byte {
	out = binary.AppendUvarint(out, uint64(len(payload)))
	return append(out, payload...)
}

// MarshalBinary serializes the selection to the versioned binary format: byte
// 0 is the format version 1, then uvarint range count, uvarint main index and
// for every range uvarint anchor, uvarint head and one byte assoc+1. The zero
// Selection encodes as its effective single cursor at 0.
func (s Selection) MarshalBinary() ([]byte, error) {
	ranges := s.Ranges()
	out := make([]byte, 0, 1+2+len(ranges)*6)
	out = append(out, binaryFormatVersion)
	mainIdx, ok := nonNegUint64(s.MainIndex())
	if !ok {
		return nil, fmt.Errorf("document: selection main index %d out of range", s.MainIndex())
	}
	out = binary.AppendUvarint(out, uint64(len(ranges)))
	out = binary.AppendUvarint(out, mainIdx)
	for _, r := range ranges {
		anchor, head, assocCode, err := encodeSelectionRange(r)
		if err != nil {
			return nil, err
		}
		out = binary.AppendUvarint(out, anchor)
		out = binary.AppendUvarint(out, head)
		out = append(out, assocCode)
	}
	return out, nil
}

// encodeSelectionRange validates one range and returns its binary fields.
func encodeSelectionRange(r SelectionRange) (anchor, head uint64, assocCode byte, err error) {
	if r.Assoc < -1 || r.Assoc > 1 {
		return 0, 0, 0, fmt.Errorf("document: selection range assoc %d out of range", r.Assoc)
	}
	if anchor, err = encodeBinaryPos(r.Anchor, "selection anchor"); err != nil {
		return 0, 0, 0, err
	}
	if head, err = encodeBinaryPos(r.Head, "selection head"); err != nil {
		return 0, 0, 0, err
	}
	return anchor, head, byte(int(r.Assoc) + 1), nil
}

// UnmarshalBinary decodes a Selection produced by MarshalBinary. It validates
// the version, bounds, count and assoc codes, normalises through NewSelection
// and leaves the receiver unchanged on error.
func (s *Selection) UnmarshalBinary(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("document: empty selection binary data")
	}
	if data[0] != binaryFormatVersion {
		return fmt.Errorf("document: unsupported selection binary version %d", data[0])
	}
	off := 1
	countRaw, err := readBinaryUvarint(data, &off, "selection range count")
	if err != nil {
		return err
	}
	if countRaw == 0 {
		return fmt.Errorf("document: selection needs at least one range")
	}
	mainRaw, err := readBinaryUvarint(data, &off, "selection main index")
	if err != nil {
		return err
	}
	remaining := len(data) - off
	rem, ok := nonNegUint64(remaining / 3)
	if !ok || countRaw > rem {
		return fmt.Errorf("document: selection range count %d exceeds remaining data", countRaw)
	}
	if mainRaw >= countRaw {
		return fmt.Errorf("document: selection main index %d out of range", mainRaw)
	}
	count, err := intFromUint64(countRaw, math.MaxInt32, "selection range count")
	if err != nil {
		return err
	}
	mainIdx, err := intFromUint64(mainRaw, math.MaxInt32, "selection main index")
	if err != nil {
		return err
	}
	ranges := make([]SelectionRange, count)
	for i := range ranges {
		r, err := decodeSelectionRangeBinary(data, &off, i)
		if err != nil {
			return err
		}
		ranges[i] = r
	}
	if off != len(data) {
		return fmt.Errorf("document: trailing data after selection binary at offset %d", off)
	}
	*s = NewSelection(ranges, mainIdx)
	return nil
}

// decodeSelectionRangeBinary decodes one range at *off.
func decodeSelectionRangeBinary(data []byte, off *int, idx int) (SelectionRange, error) {
	anchorRaw, err := readBinaryUvarint(data, off, "selection anchor")
	if err != nil {
		return SelectionRange{}, fmt.Errorf("document: selection range %d: %w", idx, err)
	}
	headRaw, err := readBinaryUvarint(data, off, "selection head")
	if err != nil {
		return SelectionRange{}, fmt.Errorf("document: selection range %d: %w", idx, err)
	}
	anchor, err := decodeBinaryPos(anchorRaw, "selection anchor")
	if err != nil {
		return SelectionRange{}, fmt.Errorf("document: selection range %d: %w", idx, err)
	}
	head, err := decodeBinaryPos(headRaw, "selection head")
	if err != nil {
		return SelectionRange{}, fmt.Errorf("document: selection range %d: %w", idx, err)
	}
	if *off >= len(data) {
		return SelectionRange{}, fmt.Errorf("document: truncated selection range %d assoc", idx)
	}
	code := data[*off]
	*off++
	if code > 2 {
		return SelectionRange{}, fmt.Errorf("document: selection range %d invalid assoc code %d", idx, code)
	}
	return SelectionRange{Anchor: anchor, Head: head, Assoc: int8(code) - 1}, nil
}

// MarshalJSON encodes the selection as {"ranges":[{"anchor":…,"head":…,
// "assoc":…},…],"main":…}. The zero Selection encodes as its effective single
// cursor at 0.
func (s Selection) MarshalJSON() ([]byte, error) {
	ranges := s.Ranges()
	out := selectionJSON{Ranges: make([]selectionRangeJSON, len(ranges)), Main: s.MainIndex()}
	for i, r := range ranges {
		if r.Assoc < -1 || r.Assoc > 1 {
			return nil, fmt.Errorf("document: selection range %d assoc %d out of range", i, r.Assoc)
		}
		if err := checkCodecPosition(r.Anchor, "selection anchor"); err != nil {
			return nil, err
		}
		if err := checkCodecPosition(r.Head, "selection head"); err != nil {
			return nil, err
		}
		out.Ranges[i] = selectionRangeJSON(r)
	}
	return json.Marshal(out)
}

// UnmarshalJSON decodes the JSON object produced by MarshalJSON. It rejects
// invalid UTF-8, null, non-objects, unknown fields, non-integer or negative
// positions, assoc outside {-1, 0, 1}, empty ranges, an invalid main index and
// trailing data, and normalises the selection through NewSelection. The
// receiver is left unchanged on error.
func (s *Selection) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("document: selection JSON is not valid UTF-8")
	}
	fields, err := decodeJSONObject(data, "selection")
	if err != nil {
		return err
	}
	if err := rejectUnknownJSONFields(fields, "selection", "ranges", "main"); err != nil {
		return err
	}
	rawRanges, ok := fields["ranges"]
	if !ok {
		return fmt.Errorf("document: selection JSON is missing ranges")
	}
	rawMain, ok := fields["main"]
	if !ok {
		return fmt.Errorf("document: selection JSON is missing main")
	}
	ranges, err := decodeSelectionRangesJSON(rawRanges)
	if err != nil {
		return err
	}
	mainIdx, err := decodeJSONPositionIndex(rawMain, len(ranges))
	if err != nil {
		return err
	}
	*s = NewSelection(ranges, mainIdx)
	return nil
}

// decodeSelectionRangesJSON decodes the ranges array of a selection.
func decodeSelectionRangesJSON(raw json.RawMessage) ([]SelectionRange, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("document: selection ranges must be an array")
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return nil, fmt.Errorf("document: invalid selection ranges JSON: %w", err)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("document: selection needs at least one range")
	}
	ranges := make([]SelectionRange, len(parts))
	for i, part := range parts {
		r, err := decodeSelectionRangeJSON(part)
		if err != nil {
			return nil, fmt.Errorf("document: selection range %d: %w", i, err)
		}
		ranges[i] = r
	}
	return ranges, nil
}

// decodeSelectionRangeJSON decodes one range object.
func decodeSelectionRangeJSON(raw json.RawMessage) (SelectionRange, error) {
	fields, err := decodeJSONObject(raw, "selection range")
	if err != nil {
		return SelectionRange{}, err
	}
	if err := rejectUnknownJSONFields(fields, "selection range", "anchor", "head", "assoc"); err != nil {
		return SelectionRange{}, err
	}
	rawAnchor, ok := fields["anchor"]
	if !ok {
		return SelectionRange{}, fmt.Errorf("document: selection range is missing anchor")
	}
	rawHead, ok := fields["head"]
	if !ok {
		return SelectionRange{}, fmt.Errorf("document: selection range is missing head")
	}
	anchor, err := decodeJSONPosition(rawAnchor, "selection anchor")
	if err != nil {
		return SelectionRange{}, err
	}
	head, err := decodeJSONPosition(rawHead, "selection head")
	if err != nil {
		return SelectionRange{}, err
	}
	assoc, err := decodeJSONAssoc(fields)
	if err != nil {
		return SelectionRange{}, err
	}
	return SelectionRange{Anchor: anchor, Head: head, Assoc: assoc}, nil
}

// decodeJSONAssoc reads the optional assoc field, defaulting to 0.
func decodeJSONAssoc(fields map[string]json.RawMessage) (int8, error) {
	raw, ok := fields["assoc"]
	if !ok {
		return 0, nil
	}
	n, err := decodeJSONInt(raw)
	if err != nil {
		return 0, fmt.Errorf("document: selection assoc: %w", err)
	}
	if n < -1 || n > 1 {
		return 0, fmt.Errorf("document: selection assoc %d out of range", n)
	}
	return int8(n), nil
}

// decodeJSONPosition decodes a non-negative position bounded by the document
// limit.
func decodeJSONPosition(raw json.RawMessage, what string) (int, error) {
	n, err := decodeJSONInt(raw)
	if err != nil {
		return 0, fmt.Errorf("document: %s: %w", what, err)
	}
	if n < 0 || n > math.MaxInt32 {
		return 0, fmt.Errorf("document: %s %d out of range", what, n)
	}
	v, ok := narrow32(n)
	if !ok {
		return 0, fmt.Errorf("document: %s %d out of range", what, n)
	}
	return int(v), nil
}

// decodeJSONPositionIndex decodes a main index that must be below count.
func decodeJSONPositionIndex(raw json.RawMessage, count int) (int, error) {
	n, err := decodeJSONInt(raw)
	if err != nil {
		return 0, fmt.Errorf("document: selection main: %w", err)
	}
	if n < 0 || n >= int64(count) {
		return 0, fmt.Errorf("document: selection main index %d out of range", n)
	}
	v, ok := narrow32(n)
	if !ok {
		return 0, fmt.Errorf("document: selection main index %d out of range", n)
	}
	return int(v), nil
}

// decodeJSONObject parses data as a JSON object into raw field values. It
// rejects invalid JSON, non-object roots including null and trailing data.
func decodeJSONObject(data []byte, what string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("document: %s JSON must be an object", what)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, fmt.Errorf("document: invalid %s JSON: %w", what, err)
	}
	return fields, nil
}

// rejectUnknownJSONFields rejects any key not listed in allowed.
func rejectUnknownJSONFields(fields map[string]json.RawMessage, what string, allowed ...string) error {
	for key := range fields {
		if !jsonFieldAllowed(key, allowed) {
			return fmt.Errorf("document: unknown %s JSON field %q", what, key)
		}
	}
	return nil
}

// jsonFieldAllowed reports whether key is present in allowed.
func jsonFieldAllowed(key string, allowed []string) bool {
	for _, a := range allowed {
		if key == a {
			return true
		}
	}
	return false
}

// decodeJSONStringField decodes a JSON string value with context.
func decodeJSONStringField(raw json.RawMessage, what string) (string, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] != '"' {
		return "", fmt.Errorf("document: %s must be a JSON string", what)
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("document: invalid %s JSON string: %w", what, err)
	}
	return s, nil
}

// decodeJSONUint decodes a non-negative JSON integer into a uint64.
func decodeJSONUint(raw json.RawMessage, what string) (uint64, error) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return 0, fmt.Errorf("document: empty %s", what)
	}
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("document: %s is not a non-negative integer", what)
		}
	}
	v, err := strconv.ParseUint(string(b), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("document: invalid %s: %w", what, err)
	}
	return v, nil
}

// decodeJSONBool decodes a JSON boolean literal.
func decodeJSONBool(raw json.RawMessage, what string) (bool, error) {
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("document: %s is not a boolean", what)
	}
}

// transactionJSON is the JSON representation of a Transaction. Optional and
// zero fields are omitted; baseVersion is emitted whenever it is non-zero.
type transactionJSON struct {
	Changes        json.RawMessage `json:"changes,omitempty"`
	Selection      json.RawMessage `json:"selection,omitempty"`
	StartSelection json.RawMessage `json:"startSelection,omitempty"`
	BaseVersion    uint64          `json:"baseVersion,omitempty"`
	Time           string          `json:"time,omitempty"`
	UserEvent      string          `json:"userEvent,omitempty"`
	SkipHistory    bool            `json:"skipHistory,omitempty"`
	Isolate        Isolate         `json:"isolate,omitempty"`
	Remote         bool            `json:"remote,omitempty"`
	SiteID         uint32          `json:"siteId,omitempty"`
	SeqNo          uint64          `json:"seqNo,omitempty"`
}

// marshalNestedJSON marshals a nested value with transaction context.
func marshalNestedJSON(v json.Marshaler, what string) (json.RawMessage, error) {
	data, err := v.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("document: transaction %s: %w", what, err)
	}
	return json.RawMessage(data), nil
}

// checkTransactionIsolate validates an Isolate value for encoding.
func checkTransactionIsolate(v Isolate) error {
	switch v {
	case IsolateNone, IsolateBefore, IsolateAfter, IsolateFull:
		return nil
	default:
		return fmt.Errorf("document: invalid transaction isolate %d", v)
	}
}

// validateTransactionTime reports whether t is zero or representable as an
// RFC3339 timestamp that parses back to the same instant. RFC3339 limits the
// year to four digits and zone offsets to whole minutes within ±24 hours, so
// times outside that range cannot round-trip through the JSON form.
func validateTransactionTime(t time.Time) error {
	if t.IsZero() {
		return nil
	}
	s := t.Format(time.RFC3339Nano)
	back, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !back.Equal(t) {
		return fmt.Errorf("document: transaction time %q is not representable in RFC3339", s)
	}
	return nil
}

// transactionFlags encodes the presence and boolean flags of a transaction.
func transactionFlags(tx Transaction) byte {
	var flags byte
	if tx.Changes != nil {
		flags |= 1 << 0
	}
	if tx.Selection != nil {
		flags |= 1 << 1
	}
	if tx.StartSelection != nil {
		flags |= 1 << 2
	}
	if !tx.Time.IsZero() {
		flags |= 1 << 3
	}
	if tx.SkipHistory {
		flags |= 1 << 4
	}
	if tx.Remote {
		flags |= 1 << 5
	}
	return flags
}

// MarshalBinary serializes the transaction to the versioned binary format:
// byte 0 is the format version 1, byte 1 is the flags byte, then
// length-prefixed nested payloads for changes, selection, startSelection and
// time when present, followed by uvarint baseVersion, length-prefixed
// userEvent, one byte isolate, uvarint siteId and uvarint seqNo. The unexported
// origin field is never serialized.
func (tx Transaction) MarshalBinary() ([]byte, error) {
	if err := checkTransactionIsolate(tx.Isolate); err != nil {
		return nil, err
	}
	if !utf8.ValidString(tx.UserEvent) {
		return nil, fmt.Errorf("document: transaction user event is not valid UTF-8")
	}
	if err := validateTransactionTime(tx.Time); err != nil {
		return nil, err
	}
	out := make([]byte, 0, 64)
	out = append(out, binaryFormatVersion, transactionFlags(tx))
	var err error
	if out, err = appendTransactionPayloads(out, tx); err != nil {
		return nil, err
	}
	out = binary.AppendUvarint(out, tx.BaseVersion)
	out = appendLengthPrefixed(out, []byte(tx.UserEvent))
	out = append(out, byte(tx.Isolate))
	out = binary.AppendUvarint(out, uint64(tx.SiteID))
	out = binary.AppendUvarint(out, tx.SeqNo)
	return out, nil
}

// appendTransactionPayloads appends the length-prefixed optional payloads of
// a transaction in the documented order.
func appendTransactionPayloads(out []byte, tx Transaction) ([]byte, error) {
	payloads := make([][]byte, 0, 4)
	if tx.Changes != nil {
		b, err := tx.Changes.MarshalBinary()
		if err != nil {
			return nil, fmt.Errorf("document: transaction changes: %w", err)
		}
		payloads = append(payloads, b)
	}
	if tx.Selection != nil {
		b, err := tx.Selection.MarshalBinary()
		if err != nil {
			return nil, fmt.Errorf("document: transaction selection: %w", err)
		}
		payloads = append(payloads, b)
	}
	if tx.StartSelection != nil {
		b, err := tx.StartSelection.MarshalBinary()
		if err != nil {
			return nil, fmt.Errorf("document: transaction start selection: %w", err)
		}
		payloads = append(payloads, b)
	}
	if !tx.Time.IsZero() {
		b, err := tx.Time.MarshalBinary()
		if err != nil {
			return nil, fmt.Errorf("document: transaction time: %w", err)
		}
		payloads = append(payloads, b)
	}
	for _, payload := range payloads {
		out = appendLengthPrefixed(out, payload)
	}
	return out, nil
}

// UnmarshalBinary decodes a Transaction produced by MarshalBinary. It validates
// the version, flags, payloads, bounds and UTF-8 and leaves the receiver
// unchanged on error.
func (tx *Transaction) UnmarshalBinary(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("document: empty transaction binary data")
	}
	if data[0] != binaryFormatVersion {
		return fmt.Errorf("document: unsupported transaction binary version %d", data[0])
	}
	if len(data) < 2 {
		return fmt.Errorf("document: truncated transaction flags")
	}
	flags := data[1]
	if flags&^byte(0x3F) != 0 {
		return fmt.Errorf("document: unknown transaction flags 0x%02x", flags)
	}
	off := 2
	var out Transaction
	if err := readTransactionPayloads(&out, data, &off, flags); err != nil {
		return err
	}
	out.SkipHistory = flags&(1<<4) != 0
	out.Remote = flags&(1<<5) != 0
	if err := readTransactionTail(&out, data, &off); err != nil {
		return err
	}
	if off != len(data) {
		return fmt.Errorf("document: trailing data after transaction binary at offset %d", off)
	}
	*tx = out
	return nil
}

// readTransactionPayloads decodes the optional nested payloads selected by
// flags.
func readTransactionPayloads(tx *Transaction, data []byte, off *int, flags byte) error {
	if flags&(1<<0) != 0 {
		cs, err := readTransactionChanges(data, off)
		if err != nil {
			return err
		}
		tx.Changes = cs
	}
	if flags&(1<<1) != 0 {
		sel, err := readTransactionSelection(data, off, "selection")
		if err != nil {
			return err
		}
		tx.Selection = sel
	}
	if flags&(1<<2) != 0 {
		sel, err := readTransactionSelection(data, off, "start selection")
		if err != nil {
			return err
		}
		tx.StartSelection = sel
	}
	if flags&(1<<3) != 0 {
		t, err := readTransactionTime(data, off)
		if err != nil {
			return err
		}
		tx.Time = t
	}
	return nil
}

// readTransactionChanges reads the nested ChangeSet payload.
func readTransactionChanges(data []byte, off *int) (*ChangeSet, error) {
	payload, err := takeLengthPrefixed(data, off, "transaction changes")
	if err != nil {
		return nil, err
	}
	var cs ChangeSet
	if err := cs.UnmarshalBinary(payload); err != nil {
		return nil, fmt.Errorf("document: transaction changes: %w", err)
	}
	return &cs, nil
}

// readTransactionSelection reads a nested Selection payload.
func readTransactionSelection(data []byte, off *int, what string) (*Selection, error) {
	payload, err := takeLengthPrefixed(data, off, "transaction "+what)
	if err != nil {
		return nil, err
	}
	var sel Selection
	if err := sel.UnmarshalBinary(payload); err != nil {
		return nil, fmt.Errorf("document: transaction %s: %w", what, err)
	}
	return &sel, nil
}

// readTransactionTime reads the nested time payload.
func readTransactionTime(data []byte, off *int) (time.Time, error) {
	payload, err := takeLengthPrefixed(data, off, "transaction time")
	if err != nil {
		return time.Time{}, err
	}
	var t time.Time
	if err := t.UnmarshalBinary(payload); err != nil {
		return time.Time{}, fmt.Errorf("document: transaction time: %w", err)
	}
	if err := validateTransactionTime(t); err != nil {
		return time.Time{}, err
	}
	return t, nil
}

// readTransactionTail decodes baseVersion, userEvent, isolate, siteId and
// seqNo.
func readTransactionTail(tx *Transaction, data []byte, off *int) error {
	var err error
	if tx.BaseVersion, err = readBinaryUvarint(data, off, "transaction baseVersion"); err != nil {
		return err
	}
	payload, err := takeLengthPrefixed(data, off, "transaction user event")
	if err != nil {
		return err
	}
	if !utf8.Valid(payload) {
		return fmt.Errorf("document: transaction user event is not valid UTF-8")
	}
	tx.UserEvent = string(payload)
	if *off >= len(data) {
		return fmt.Errorf("document: truncated transaction isolate")
	}
	isolate, err := decodeBinaryIsolate(data[*off])
	if err != nil {
		return err
	}
	*off++
	tx.Isolate = isolate
	siteRaw, err := readBinaryUvarint(data, off, "transaction siteId")
	if err != nil {
		return err
	}
	if siteRaw > math.MaxUint32 {
		return fmt.Errorf("document: transaction siteId %d out of range", siteRaw)
	}
	tx.SiteID = uint32(siteRaw)
	if tx.SeqNo, err = readBinaryUvarint(data, off, "transaction seqNo"); err != nil {
		return err
	}
	return nil
}

// decodeBinaryIsolate validates and converts an Isolate byte.
func decodeBinaryIsolate(b byte) (Isolate, error) {
	v := Isolate(b)
	if err := checkTransactionIsolate(v); err != nil {
		return 0, err
	}
	return v, nil
}

// MarshalJSON encodes the transaction as a JSON object with camelCase fields.
// Nil pointers and zero optional fields are omitted; origin is never
// serialized.
func (tx Transaction) MarshalJSON() ([]byte, error) {
	if err := checkTransactionIsolate(tx.Isolate); err != nil {
		return nil, err
	}
	if !utf8.ValidString(tx.UserEvent) {
		return nil, fmt.Errorf("document: transaction user event is not valid UTF-8")
	}
	if err := validateTransactionTime(tx.Time); err != nil {
		return nil, err
	}
	out := transactionJSON{
		BaseVersion: tx.BaseVersion,
		UserEvent:   tx.UserEvent,
		SkipHistory: tx.SkipHistory,
		Isolate:     tx.Isolate,
		Remote:      tx.Remote,
		SiteID:      tx.SiteID,
		SeqNo:       tx.SeqNo,
	}
	var err error
	if tx.Changes != nil {
		if out.Changes, err = marshalNestedJSON(tx.Changes, "changes"); err != nil {
			return nil, err
		}
	}
	if tx.Selection != nil {
		if out.Selection, err = marshalNestedJSON(tx.Selection, "selection"); err != nil {
			return nil, err
		}
	}
	if tx.StartSelection != nil {
		if out.StartSelection, err = marshalNestedJSON(tx.StartSelection, "start selection"); err != nil {
			return nil, err
		}
	}
	if !tx.Time.IsZero() {
		out.Time = tx.Time.Format(time.RFC3339Nano)
	}
	return json.Marshal(out)
}

// UnmarshalJSON decodes the JSON object produced by MarshalJSON. It rejects
// invalid UTF-8, null and non-object roots, unknown fields, wrong types,
// negative or overflowing counters, an invalid isolate, an unparseable time,
// nested validation errors and trailing data. A null optional pointer field
// decodes to nil. The receiver is left unchanged on error.
func (tx *Transaction) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("document: transaction JSON is not valid UTF-8")
	}
	fields, err := decodeJSONObject(data, "transaction")
	if err != nil {
		return err
	}
	if err := rejectUnknownJSONFields(fields, "transaction",
		"changes", "selection", "startSelection", "baseVersion", "time",
		"userEvent", "skipHistory", "isolate", "remote", "siteId", "seqNo"); err != nil {
		return err
	}
	var out Transaction
	if err := decodeTransactionOptionalJSON(&out, fields); err != nil {
		return err
	}
	if err := decodeTransactionScalarJSON(&out, fields); err != nil {
		return err
	}
	*tx = out
	return nil
}

// decodeTransactionOptionalJSON decodes changes, selection, startSelection,
// time and userEvent.
func decodeTransactionOptionalJSON(tx *Transaction, fields map[string]json.RawMessage) error {
	if err := decodeOptionalJSONValue(fields, "changes", "changes", &tx.Changes); err != nil {
		return err
	}
	if err := decodeOptionalJSONValue(fields, "selection", "selection", &tx.Selection); err != nil {
		return err
	}
	if err := decodeOptionalJSONValue(fields, "startSelection", "start selection", &tx.StartSelection); err != nil {
		return err
	}
	if raw, ok := fields["time"]; ok {
		rawTime, err := decodeJSONStringField(raw, "transaction time")
		if err != nil {
			return err
		}
		t, err := time.Parse(time.RFC3339Nano, rawTime)
		if err != nil {
			return fmt.Errorf("document: invalid transaction time: %w", err)
		}
		if err := validateTransactionTime(t); err != nil {
			return err
		}
		tx.Time = t
	}
	if raw, ok := fields["userEvent"]; ok {
		event, err := decodeJSONStringField(raw, "transaction userEvent")
		if err != nil {
			return err
		}
		tx.UserEvent = event
	}
	return nil
}

// decodeOptionalJSONValue decodes an optional pointer field into *out; a
// missing or null value yields nil.
func decodeOptionalJSONValue[T any](fields map[string]json.RawMessage, key, what string, out **T) error {
	raw, ok := fields[key]
	if !ok || isJSONNull(raw) {
		*out = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("document: transaction %s: %w", what, err)
	}
	*out = &v
	return nil
}

// isJSONNull reports whether raw is the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// decodeTransactionScalarJSON decodes baseVersion, skipHistory, isolate,
// remote, siteId and seqNo.
func decodeTransactionScalarJSON(tx *Transaction, fields map[string]json.RawMessage) error {
	if raw, ok := fields["baseVersion"]; ok {
		v, err := decodeJSONUint(raw, "transaction baseVersion")
		if err != nil {
			return err
		}
		tx.BaseVersion = v
	}
	if raw, ok := fields["skipHistory"]; ok {
		v, err := decodeJSONBool(raw, "transaction skipHistory")
		if err != nil {
			return err
		}
		tx.SkipHistory = v
	}
	if raw, ok := fields["isolate"]; ok {
		v, err := decodeJSONIsolate(raw)
		if err != nil {
			return err
		}
		tx.Isolate = v
	}
	if raw, ok := fields["remote"]; ok {
		v, err := decodeJSONBool(raw, "transaction remote")
		if err != nil {
			return err
		}
		tx.Remote = v
	}
	if raw, ok := fields["siteId"]; ok {
		v, err := decodeJSONUint(raw, "transaction siteId")
		if err != nil {
			return err
		}
		if v > math.MaxUint32 {
			return fmt.Errorf("document: transaction siteId %d out of range", v)
		}
		tx.SiteID = uint32(v)
	}
	if raw, ok := fields["seqNo"]; ok {
		v, err := decodeJSONUint(raw, "transaction seqNo")
		if err != nil {
			return err
		}
		tx.SeqNo = v
	}
	return nil
}

// decodeJSONIsolate decodes the JSON isolate field.
func decodeJSONIsolate(raw json.RawMessage) (Isolate, error) {
	n, err := decodeJSONInt(raw)
	if err != nil {
		return 0, fmt.Errorf("document: transaction isolate: %w", err)
	}
	switch n {
	case 0:
		return IsolateNone, nil
	case 1:
		return IsolateBefore, nil
	case 2:
		return IsolateAfter, nil
	case 3:
		return IsolateFull, nil
	default:
		return 0, fmt.Errorf("document: invalid transaction isolate %d", n)
	}
}
