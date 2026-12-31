package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"unicode/utf8"
)

var (
	episodeKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	digestPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type document struct {
	Version    int64     `json:"version"`
	EpisodeKey string    `json:"episodeKey"`
	Segments   []segment `json:"segments"`
}

type segment struct {
	Category  string `json:"category"`
	StartMs   int64  `json:"startMs"`
	EndMs     int64  `json:"endMs"`
	Algorithm string `json:"algorithm"`
	Before    string `json:"before"`
	After     string `json:"after"`
}

func parseDocument(data []byte) (document, error) {
	var doc document
	if !utf8.Valid(data) {
		return doc, fmt.Errorf("document must be UTF-8")
	}
	fields, err := object(data, "version", "episodeKey", "segments")
	if err != nil {
		return doc, err
	}
	doc.Version, err = integer(fields["version"])
	if err != nil || doc.Version != 0 {
		return doc, fmt.Errorf("version must be the integer 0")
	}
	if err := json.Unmarshal(fields["episodeKey"], &doc.EpisodeKey); err != nil || !episodeKeyPattern.MatchString(doc.EpisodeKey) {
		return doc, fmt.Errorf("invalid episodeKey")
	}
	var segments []json.RawMessage
	if err := json.Unmarshal(fields["segments"], &segments); err != nil || segments == nil {
		return doc, fmt.Errorf("segments must be an array")
	}
	doc.Segments = make([]segment, 0, len(segments))
	for i, raw := range segments {
		s, err := parseSegment(raw)
		if err != nil {
			return doc, fmt.Errorf("segment %d: %w", i, err)
		}
		doc.Segments = append(doc.Segments, s)
	}
	return doc, nil
}

func parseSegment(data []byte) (segment, error) {
	var s segment
	fields, err := object(data, "category", "startMs", "endMs", "algorithm", "before", "after")
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(fields["category"], &s.Category); err != nil || s.Category != "sponsor" {
		return s, fmt.Errorf("category must be sponsor")
	}
	if err := json.Unmarshal(fields["algorithm"], &s.Algorithm); err != nil || s.Algorithm != "pcm8k-sha256-v0" {
		return s, fmt.Errorf("algorithm must be pcm8k-sha256-v0")
	}
	s.StartMs, err = integer(fields["startMs"])
	if err != nil || s.StartMs < 1000 || s.StartMs > 86400000 || s.StartMs%10 != 0 {
		return s, fmt.Errorf("startMs must be a multiple of 10 in [1000, 86400000]")
	}
	s.EndMs, err = integer(fields["endMs"])
	if err != nil || s.EndMs <= s.StartMs || s.EndMs > 86400000 || s.EndMs%10 != 0 {
		return s, fmt.Errorf("endMs must be a multiple of 10 greater than startMs and at most 86400000")
	}
	if err := json.Unmarshal(fields["before"], &s.Before); err != nil || !digestPattern.MatchString(s.Before) {
		return s, fmt.Errorf("before must be 64 lowercase hex characters")
	}
	if err := json.Unmarshal(fields["after"], &s.After); err != nil || !digestPattern.MatchString(s.After) {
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
	// Struct decoding alone accepts duplicate keys and case-insensitive field names.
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
	for i, b := range raw {
		if b == '-' && i == 0 {
			continue
		}
		if b < '0' || b > '9' {
			return 0, fmt.Errorf("expected a decimal integer")
		}
	}
	return strconv.ParseInt(string(raw), 10, 64)
}
