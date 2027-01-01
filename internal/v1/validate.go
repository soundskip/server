package v1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"unicode/utf8"
)

const maxDocumentBytes = 1 << 20

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type segment struct {
	startMs   int64
	endMs     int64
	algorithm string
	before    string
	after     string
}

// Validate enforces v1 wire rules plus the optional publication profile:
// ordered, nonoverlapping reference times and globally distinct anchor digests.
// It returns the validated episode key; it does not resolve local audio.
func Validate(data []byte) (string, error) {
	key, segments, err := parseDocument(data)
	if err != nil {
		return "", err
	}
	var previousEnd int64
	anchorsSeen := make(map[string]bool, 2*len(segments))
	for i, s := range segments {
		if i > 0 && s.startMs < previousEnd {
			return "", fmt.Errorf("segment %d: segments must be ordered and nonoverlapping", i)
		}
		if s.before == s.after || anchorsSeen[s.before] || anchorsSeen[s.after] {
			return "", fmt.Errorf("segment %d: duplicate anchor", i)
		}
		anchorsSeen[s.before] = true
		anchorsSeen[s.after] = true
		previousEnd = s.endMs
	}
	return key, nil
}

// ValidateWire validates generic v1 responses and returns the episode key.
// Annotation order and shared digests are allowed; occurrence uniqueness and
// candidate nonoverlap must be checked against the complete local audio.
func ValidateWire(data []byte) (string, error) {
	key, _, err := parseDocument(data)
	return key, err
}

func parseDocument(data []byte) (string, []segment, error) {
	if len(data) > maxDocumentBytes {
		return "", nil, fmt.Errorf("document exceeds %d bytes", maxDocumentBytes)
	}
	if !utf8.Valid(data) {
		return "", nil, fmt.Errorf("document must be UTF-8")
	}
	fields, err := object(data, "version", "episodeKey", "segments")
	if err != nil {
		return "", nil, err
	}
	if !bytes.Equal(fields["version"], []byte("1")) {
		return "", nil, fmt.Errorf("version must be the literal JSON token 1")
	}
	var key string
	if err := json.Unmarshal(fields["episodeKey"], &key); err != nil || !digestPattern.MatchString(key) {
		return "", nil, fmt.Errorf("episodeKey must be 64 lowercase hex characters")
	}
	var rawSegments []json.RawMessage
	if err := json.Unmarshal(fields["segments"], &rawSegments); err != nil || rawSegments == nil {
		return "", nil, fmt.Errorf("segments must be an array")
	}
	segments := make([]segment, 0, len(rawSegments))
	for i, raw := range rawSegments {
		s, err := parseSegment(raw)
		if err != nil {
			return "", nil, fmt.Errorf("segment %d: %w", i, err)
		}
		if i > 0 && s.algorithm != segments[0].algorithm {
			return "", nil, fmt.Errorf("segment %d: algorithms must be homogeneous", i)
		}
		segments = append(segments, s)
	}
	return key, segments, nil
}

func parseSegment(data []byte) (segment, error) {
	var s segment
	fields, err := object(data, "category", "startMs", "endMs", "algorithm", "before", "after")
	if err != nil {
		return s, err
	}
	var category string
	if err := json.Unmarshal(fields["category"], &category); err != nil || category != "sponsor" {
		return s, fmt.Errorf("category must be sponsor")
	}
	if err := json.Unmarshal(fields["algorithm"], &s.algorithm); err != nil {
		return s, fmt.Errorf("invalid algorithm")
	}
	minimum, grid := int64(1), int64(1)
	switch s.algorithm {
	case "pcm8k-sha256-v0":
		minimum, grid = 1000, 10
	case "mp3-frames-sha256-v1":
	default:
		return s, fmt.Errorf("unsupported algorithm")
	}
	s.startMs, err = integer(fields["startMs"])
	if err != nil || s.startMs < minimum || s.startMs > 86400000 || s.startMs%grid != 0 {
		return s, fmt.Errorf("startMs must be a multiple of %d in [%d, 86400000]", grid, minimum)
	}
	s.endMs, err = integer(fields["endMs"])
	if err != nil || s.endMs <= s.startMs || s.endMs > 86400000 || s.endMs%grid != 0 {
		return s, fmt.Errorf("endMs must be a multiple of %d greater than startMs and at most 86400000", grid)
	}
	if err := json.Unmarshal(fields["before"], &s.before); err != nil || !digestPattern.MatchString(s.before) {
		return s, fmt.Errorf("before must be 64 lowercase hex characters")
	}
	if err := json.Unmarshal(fields["after"], &s.after); err != nil || !digestPattern.MatchString(s.after) {
		return s, fmt.Errorf("after must be 64 lowercase hex characters")
	}
	return s, nil
}

func object(data []byte, names ...string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected an object")
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	fields := make(map[string]json.RawMessage, len(names))
	// Struct decoding accepts duplicate names and case-insensitive aliases.
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid object: %w", err)
		}
		name, ok := token.(string)
		if !ok || !allowed[name] {
			return nil, fmt.Errorf("unknown field %q", token)
		}
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("duplicate field %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("field %s: %w", name, err)
		}
		fields[name] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, fmt.Errorf("invalid object ending")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after object")
	}
	for _, name := range names {
		if _, exists := fields[name]; !exists {
			return nil, fmt.Errorf("missing field %q", name)
		}
	}
	return fields, nil
}

func integer(raw json.RawMessage) (int64, error) {
	for _, b := range raw {
		if b < '0' || b > '9' {
			return 0, fmt.Errorf("expected a decimal integer")
		}
	}
	return strconv.ParseInt(string(raw), 10, 64)
}
