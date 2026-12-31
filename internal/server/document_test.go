package server

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func demo(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../examples/demo.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDemo(t *testing.T) {
	doc, err := parseDocument(demo(t))
	if err != nil {
		t.Fatal(err)
	}
	want := document{Version: 0, EpisodeKey: "demo", Segments: []segment{{
		Category: "sponsor", StartMs: 2000, EndMs: 4000, Algorithm: "pcm8k-sha256-v0",
		Before: "a31491cb4a5beaed1e1b4d985784e1a5280ad8fa4164786a18464deb72222ff3",
		After:  "92c22cbe4fee89b53a3c93fa9690b334e7637d5ff693f7db54e5e791b5d21546",
	}}}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("document = %#v, want %#v", doc, want)
	}
	for i, wantDigest := range []string{want.Segments[0].Before, want.Segments[0].After} {
		data := make([]byte, 16000)
		k := int64(i + 1)
		for j := int64(0); j < 8000; j++ {
			sample := ((j*j*k + 7919*j + 31*k) % 60001) - 30000
			binary.LittleEndian.PutUint16(data[j*2:], uint16(int16(sample)))
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != wantDigest {
			t.Fatalf("k=%d digest = %s, want %s", k, got, wantDigest)
		}
	}
}

func TestRejectInvalidDocuments(t *testing.T) {
	valid := string(demo(t))
	tests := map[string]string{
		"empty":                    "",
		"null":                     "null",
		"array":                    "[]",
		"malformed":                "{",
		"trailing value":           valid + "{}",
		"trailing garbage":         valid + "x",
		"trailing comma":           strings.Replace(valid, `"version":0,`, `"version":0,,`, 1),
		"unknown root field":       strings.Replace(valid, `"version":0`, `"version":0,"extra":true`, 1),
		"wrong case root field":    strings.Replace(valid, `"version"`, `"Version"`, 1),
		"duplicate root field":     strings.Replace(valid, `"version":0`, `"version":0,"version":0`, 1),
		"escaped duplicate field":  strings.Replace(valid, `"version":0`, `"version":0,"\u0076ersion":0`, 1),
		"missing root field":       strings.Replace(valid, `"version":0,`, "", 1),
		"wrong version":            strings.Replace(valid, `"version":0`, `"version":1`, 1),
		"null version":             strings.Replace(valid, `"version":0`, `"version":null`, 1),
		"fractional version":       strings.Replace(valid, `"version":0`, `"version":0.0`, 1),
		"exponent version":         strings.Replace(valid, `"version":0`, `"version":0e0`, 1),
		"string version":           strings.Replace(valid, `"version":0`, `"version":"0"`, 1),
		"null key":                 strings.Replace(valid, `"episodeKey":"demo"`, `"episodeKey":null`, 1),
		"null segments":            `{"version":0,"episodeKey":"demo","segments":null}`,
		"object segments":          `{"version":0,"episodeKey":"demo","segments":{}}`,
		"null segment":             `{"version":0,"episodeKey":"demo","segments":[null]}`,
		"array segment":            `{"version":0,"episodeKey":"demo","segments":[[]]}`,
		"unknown segment field":    strings.Replace(valid, `"category":"sponsor"`, `"category":"sponsor","extra":1`, 1),
		"wrong case segment field": strings.Replace(valid, `"category"`, `"Category"`, 1),
		"duplicate segment field":  strings.Replace(valid, `"category":"sponsor"`, `"category":"sponsor","category":"sponsor"`, 1),
		"missing segment field":    strings.Replace(valid, `"category":"sponsor",`, "", 1),
		"other category":           strings.Replace(valid, `"sponsor"`, `"intro"`, 1),
		"null category":            strings.Replace(valid, `"sponsor"`, `null`, 1),
		"other algorithm":          strings.Replace(valid, `"pcm8k-sha256-v0"`, `"sha256"`, 1),
		"null algorithm":           strings.Replace(valid, `"pcm8k-sha256-v0"`, `null`, 1),
		"invalid utf8":             valid + string([]byte{0xff}),
	}
	for _, field := range []string{"startMs", "endMs"} {
		old := `"` + field + `":2000`
		if field == "endMs" {
			old = `"endMs":4000`
		}
		for _, value := range []string{"null", `"4000"`, "true", "4000.0", "4e3", "-10", "1001", "86400010", "9223372036854775808", "04000", "+4000"} {
			tests[field+" "+value] = strings.Replace(valid, old, `"`+field+`":`+value, 1)
		}
	}
	for name, replacement := range map[string]string{
		"start before anchor": `"startMs":990`,
		"start zero":          `"startMs":0`,
		"start exceeds end":   `"startMs":5000`,
	} {
		tests[name] = strings.Replace(valid, `"startMs":2000`, replacement, 1)
	}
	for name, replacement := range map[string]string{
		"end equals start": `"endMs":2000`,
		"end before start": `"endMs":1000`,
	} {
		tests[name] = strings.Replace(valid, `"endMs":4000`, replacement, 1)
	}
	parsed, err := parseDocument([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	for field, digest := range map[string]string{"before": parsed.Segments[0].Before, "after": parsed.Segments[0].After} {
		old := `"` + field + `":"` + digest + `"`
		for _, value := range []string{"null", "123", `""`, `"` + strings.Repeat("a", 63) + `"`, `"` + strings.Repeat("a", 65) + `"`, `"` + strings.Repeat("A", 64) + `"`, `"` + strings.Repeat("g", 64) + `"`} {
			tests[field+" "+value] = strings.Replace(valid, old, `"`+field+`":`+value, 1)
		}
	}
	for _, key := range []string{"", "Demo", "_demo", "-demo", "../demo", "a/b", "a.b", "é", "a b", strings.Repeat("a", 65)} {
		encoded, err := json.Marshal(key)
		if err != nil {
			t.Fatal(err)
		}
		tests["key "+key] = strings.Replace(valid, `"demo"`, string(encoded), 1)
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parseDocument([]byte(data)); err == nil {
				t.Fatalf("accepted invalid document: %s", data)
			}
		})
	}
}

func TestAcceptValidDocuments(t *testing.T) {
	valid := string(demo(t))
	for name, data := range map[string]string{
		"empty segments": `{"version":0,"episodeKey":"demo","segments":[]}`,
		"minimum start":  strings.Replace(valid, `"startMs":2000`, `"startMs":1000`, 1),
		"maximum end":    strings.Replace(valid, `"endMs":4000`, `"endMs":86400000`, 1),
		"maximum start": strings.Replace(strings.Replace(valid,
			`"startMs":2000`, `"startMs":86399990`, 1), `"endMs":4000`, `"endMs":86400000`, 1),
		"one character key": strings.Replace(valid, `"demo"`, `"0"`, 1),
		"mixed key":         strings.Replace(valid, `"demo"`, `"a-b_c9"`, 1),
		"longest key":       strings.Replace(valid, `"demo"`, `"`+strings.Repeat("a", 64)+`"`, 1),
		"reordered fields":  `{"segments":[],"episodeKey":"demo","version":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseDocument([]byte(data)); err != nil {
				t.Fatalf("rejected valid document: %v", err)
			}
		})
	}
}
