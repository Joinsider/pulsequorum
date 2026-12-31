// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// segment is one step of a path: an object key or an array index.
type segment struct {
	key   string
	index int
	isIdx bool
}

// parsePath parses a small JSONPath subset: $.a.b[0].c, a.b[0] or $["key"].
func parsePath(p string) ([]segment, error) {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, "$")
	if len(p) > 0 && p[0] != '.' && p[0] != '[' {
		p = "." + p // allow "a.b" without leading "$."
	}
	var segs []segment
	for len(p) > 0 {
		var seg segment
		var err error
		switch p[0] {
		case '.':
			seg, p, err = parseDotSegment(p[1:])
		case '[':
			seg, p, err = parseBracketSegment(p[1:])
		default:
			return nil, fmt.Errorf("unexpected %q in path", p[0])
		}
		if err != nil {
			return nil, err
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return nil, errors.New("empty path")
	}
	return segs, nil
}

func parseDotSegment(p string) (segment, string, error) {
	end := strings.IndexAny(p, ".[")
	if end < 0 {
		end = len(p)
	}
	if end == 0 {
		return segment{}, "", errors.New("empty key in path")
	}
	return segment{key: p[:end]}, p[end:], nil
}

func parseBracketSegment(p string) (segment, string, error) {
	end := strings.IndexByte(p, ']')
	if end < 0 {
		return segment{}, "", errors.New("missing ] in path")
	}
	inner := p[:end]
	rest := p[end+1:]
	if strings.HasPrefix(inner, `"`) || strings.HasPrefix(inner, `'`) {
		if len(inner) < 2 || inner[len(inner)-1] != inner[0] {
			return segment{}, "", errors.New("unterminated quoted key in path")
		}
		return segment{key: inner[1 : len(inner)-1]}, rest, nil
	}
	idx, err := strconv.Atoi(inner)
	if err != nil || idx < 0 {
		return segment{}, "", fmt.Errorf("invalid array index %q", inner)
	}
	return segment{index: idx, isIdx: true}, rest, nil
}

const (
	maxJSONDepth          = 128
	maxFormattedJSONBytes = 4096
)

// lookup evaluates the path on a JSON document using a streaming decoder so
// unrelated fields are skipped without materializing the full object tree.
func lookup(body []byte, path string) (string, error) {
	segs, err := parsePath(path)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return "", fmt.Errorf("response is not JSON: %w", err)
	}
	for i, s := range segs {
		if i > maxJSONDepth {
			return "", errors.New("JSON nesting depth exceeded")
		}
		tok, err = stepStreamSegment(dec, tok, s, i+1)
		if err != nil {
			return "", err
		}
	}
	return formatStreamedValue(dec, tok, len(segs))
}

func stepStreamSegment(dec *json.Decoder, tok json.Token, s segment, depth int) (json.Token, error) {
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil, errors.New("path continues below a scalar value")
	}
	switch delim {
	case '{':
		return stepObjectSegment(dec, s, depth)
	case '[':
		return stepArraySegment(dec, s, depth)
	default:
		return nil, errors.New("response is not JSON")
	}
}

func stepObjectSegment(dec *json.Decoder, s segment, depth int) (json.Token, error) {
	if s.isIdx {
		return nil, fmt.Errorf("index [%d] used on an object", s.index)
	}
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("response is not JSON: %w", err)
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, errors.New("response is not JSON: expected object key")
		}
		if key == s.key {
			return nextJSONToken(dec)
		}
		if err := skipJSONValue(dec, depth); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("key %q not found", s.key)
}

func stepArraySegment(dec *json.Decoder, s segment, depth int) (json.Token, error) {
	if !s.isIdx {
		return nil, fmt.Errorf("key %q used on an array", s.key)
	}
	idx := 0
	for dec.More() {
		if idx == s.index {
			return nextJSONToken(dec)
		}
		if err := skipJSONValue(dec, depth); err != nil {
			return nil, err
		}
		idx++
	}
	return nil, fmt.Errorf("index [%d] out of range (length %d)", s.index, idx)
}

func nextJSONToken(dec *json.Decoder) (json.Token, error) {
	next, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("response is not JSON: %w", err)
	}
	return next, nil
}

func skipJSONValue(dec *json.Decoder, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("response is not JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	for dec.More() {
		if delim == '{' {
			if _, err := dec.Token(); err != nil {
				return fmt.Errorf("response is not JSON: %w", err)
			}
		}
		if err := skipJSONValue(dec, depth+1); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("response is not JSON: %w", err)
	}
	return nil
}

func formatStreamedValue(dec *json.Decoder, tok json.Token, depth int) (string, error) {
	switch val := tok.(type) {
	case string:
		if len(val) > maxFormattedJSONBytes {
			return "", errors.New("JSON value exceeds maximum size")
		}
		return val, nil
	case json.Number:
		s := val.String()
		if len(s) > maxFormattedJSONBytes {
			return "", errors.New("JSON value exceeds maximum size")
		}
		return s, nil
	case bool:
		return strconv.FormatBool(val), nil
	case nil:
		return "null", nil
	case json.Delim:
		if val != '{' && val != '[' {
			return "", errors.New("response is not JSON")
		}
		var buf bytes.Buffer
		if err := writeCompactJSON(&buf, dec, val, depth); err != nil {
			return "", err
		}
		return buf.String(), nil
	default:
		return "", errors.New("response is not JSON")
	}
}

func writeCompactJSON(buf *bytes.Buffer, dec *json.Decoder, tok json.Token, depth int) error {
	if buf.Len() > maxFormattedJSONBytes {
		return errors.New("JSON value exceeds maximum size")
	}
	if err := writeCompactToken(buf, dec, tok, depth); err != nil {
		return err
	}
	if buf.Len() > maxFormattedJSONBytes {
		return errors.New("JSON value exceeds maximum size")
	}
	return nil
}

func writeCompactToken(buf *bytes.Buffer, dec *json.Decoder, tok json.Token, depth int) error {
	switch val := tok.(type) {
	case json.Delim:
		return writeCompactContainer(buf, dec, val, depth)
	case json.Number:
		return writeBoundedRaw(buf, val.String())
	case string:
		if buf.Len()+len(val) > maxFormattedJSONBytes {
			return errors.New("JSON value exceeds maximum size")
		}
		return writeMarshaledToken(buf, val)
	default:
		return writeMarshaledToken(buf, val)
	}
}

func writeCompactContainer(buf *bytes.Buffer, dec *json.Decoder, open json.Delim, depth int) error {
	if open != '{' && open != '[' {
		return errors.New("response is not JSON")
	}
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	buf.WriteRune(rune(open))
	for first := true; dec.More(); first = false {
		if err := writeCompactEntry(buf, dec, open == '{', first, depth+1); err != nil {
			return err
		}
	}
	closeTok, err := nextJSONToken(dec)
	if err != nil {
		return err
	}
	closeDelim, ok := closeTok.(json.Delim)
	if !ok {
		return errors.New("response is not JSON")
	}
	buf.WriteRune(rune(closeDelim))
	return nil
}

func writeCompactEntry(buf *bytes.Buffer, dec *json.Decoder, isObject, first bool, depth int) error {
	if !first {
		buf.WriteByte(',')
	}
	if isObject {
		if err := writeCompactObjectKey(buf, dec); err != nil {
			return err
		}
	}
	next, err := nextJSONToken(dec)
	if err != nil {
		return err
	}
	return writeCompactJSON(buf, dec, next, depth)
}

func writeCompactObjectKey(buf *bytes.Buffer, dec *json.Decoder) error {
	kTok, err := nextJSONToken(dec)
	if err != nil {
		return err
	}
	if ks, ok := kTok.(string); ok && buf.Len()+len(ks) > maxFormattedJSONBytes {
		return errors.New("JSON value exceeds maximum size")
	}
	if err := writeMarshaledToken(buf, kTok); err != nil {
		return err
	}
	buf.WriteByte(':')
	return nil
}

func writeBoundedRaw(buf *bytes.Buffer, s string) error {
	if buf.Len()+len(s) > maxFormattedJSONBytes {
		return errors.New("JSON value exceeds maximum size")
	}
	buf.WriteString(s)
	return nil
}

func writeMarshaledToken(buf *bytes.Buffer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	buf.Write(b)
	return nil
}
