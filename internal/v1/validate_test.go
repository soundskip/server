package v1

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

var testKey = strings.Repeat("a", 64)

var validators = map[string]func([]byte) (string, error){
	"publication": Validate,
	"wire":        ValidateWire,
}

func wireDocument(segments ...string) string {
	return `{"version":1,"episodeKey":"` + testKey + `","segments":[` + strings.Join(segments, ",") + `]}`
}

func wireSegment(algorithm string, start, end int64, before, after string) string {
	return fmt.Sprintf(`{"category":"sponsor","startMs":%d,"endMs":%d,"algorithm":%q,"before":%q,"after":%q}`,
		start, end, algorithm, strings.Repeat(before, 64), strings.Repeat(after, 64))
}

func TestAcceptValidDocuments(t *testing.T) {
	pcm := wireSegment("pcm8k-sha256-v0", 2000, 4000, "0", "1")
	mp3 := wireSegment("mp3-frames-sha256-v1", 104, 731, "0", "1")
	for name, data := range map[string]string{
		"empty":                  wireDocument(),
		"pcm":                    wireDocument(pcm),
		"mp3 nongrid":            wireDocument(mp3),
		"pcm minimum start":      wireDocument(wireSegment("pcm8k-sha256-v0", 1000, 1010, "0", "1")),
		"pcm maximum end":        wireDocument(wireSegment("pcm8k-sha256-v0", 86399990, 86400000, "0", "1")),
		"mp3 minimum start":      wireDocument(wireSegment("mp3-frames-sha256-v1", 1, 2, "0", "1")),
		"mp3 maximum end":        wireDocument(wireSegment("mp3-frames-sha256-v1", 86399999, 86400000, "0", "1")),
		"pcm adjacent":           wireDocument(pcm, wireSegment("pcm8k-sha256-v0", 4000, 6000, "2", "3")),
		"mp3 adjacent":           wireDocument(mp3, wireSegment("mp3-frames-sha256-v1", 731, 1501, "2", "3")),
		"pcm separated":          wireDocument(pcm, wireSegment("pcm8k-sha256-v0", 5000, 6000, "2", "3")),
		"whitespace":             " \t\r\n" + wireDocument(pcm) + " \t\r\n",
		"version whitespace":     strings.Replace(wireDocument(pcm), `"version":1`, "\"version\": \t1 \r\n", 1),
		"time whitespace":        strings.Replace(wireDocument(pcm), `"startMs":2000`, "\"startMs\": \t2000 \r\n", 1),
		"reordered fields":       `{"segments":[],"episodeKey":"` + testKey + `","version":1}`,
		"escaped field":          strings.Replace(wireDocument(pcm), `"episodeKey"`, `"episode\u004bey"`, 1),
		"escaped category value": strings.Replace(wireDocument(pcm), `"sponsor"`, `"spon\u0073or"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			input := []byte(data)
			original := bytes.Clone(input)
			for profile, validate := range validators {
				key, err := validate(input)
				if err != nil || key != testKey {
					t.Fatalf("%s: got %q, %v; want %q, nil", profile, key, err, testKey)
				}
				if !bytes.Equal(input, original) {
					t.Fatalf("%s mutated input", profile)
				}
			}
		})
	}
}

func TestRejectInvalidDocuments(t *testing.T) {
	pcm := wireSegment("pcm8k-sha256-v0", 2000, 4000, "0", "1")
	valid := wireDocument(pcm)
	tests := map[string]string{
		"empty":                    "",
		"null":                     "null",
		"array":                    "[]",
		"scalar":                   "1",
		"malformed":                "{",
		"missing object ending":    `{"version":1`,
		"trailing value":           valid + "{}",
		"trailing garbage":         valid + "x",
		"trailing comma":           strings.Replace(valid, `"version":1,`, `"version":1,,`, 1),
		"unknown root field":       strings.Replace(valid, `"version":1`, `"version":1,"extra":true`, 1),
		"wrong case root field":    strings.Replace(valid, `"version"`, `"Version"`, 1),
		"duplicate root field":     strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1),
		"escaped duplicate root":   strings.Replace(valid, `"version":1`, `"version":1,"\u0076ersion":1`, 1),
		"null segments":            strings.Replace(valid, `[`+pcm+`]`, `null`, 1),
		"object segments":          strings.Replace(valid, `[`+pcm+`]`, `{}`, 1),
		"string segments":          strings.Replace(valid, `[`+pcm+`]`, `"[]"`, 1),
		"null segment":             wireDocument("null"),
		"array segment":            wireDocument("[]"),
		"number segment":           wireDocument("1"),
		"unknown segment field":    wireDocument(strings.Replace(pcm, `"category":"sponsor"`, `"category":"sponsor","extra":1`, 1)),
		"wrong case segment field": wireDocument(strings.Replace(pcm, `"category"`, `"Category"`, 1)),
		"duplicate segment field":  wireDocument(strings.Replace(pcm, `"category":"sponsor"`, `"category":"sponsor","category":"sponsor"`, 1)),
		"escaped duplicate segment": wireDocument(strings.Replace(pcm, `"category":"sponsor"`,
			`"category":"sponsor","\u0063ategory":"sponsor"`, 1)),
		"unknown nested object": strings.Replace(valid, `"version":1`, `"version":1,"extra":{"a":1,"a":2}`, 1),
		"invalid utf8":          strings.Replace(valid, `"sponsor"`, "\"spon"+string([]byte{0xff})+"sor\"", 1),
		"utf8 bom":              "\xef\xbb\xbf" + valid,
		"unpaired surrogate":    strings.Replace(valid, `"sponsor"`, `"spon\ud800sor"`, 1),
	}
	for _, version := range []string{"0", "2", "-1", "null", "true", `"1"`, "1.0", "1e0", "01", "+1", "NaN", "Infinity"} {
		tests["version "+version] = strings.Replace(valid, `"version":1`, `"version":`+version, 1)
	}
	for _, field := range []string{"version", "episodeKey", "segments"} {
		switch field {
		case "version":
			tests["missing "+field] = strings.Replace(valid, `"version":1,`, "", 1)
		case "episodeKey":
			tests["missing "+field] = strings.Replace(valid, `"episodeKey":"`+testKey+`",`, "", 1)
		case "segments":
			tests["missing "+field] = `{"version":1,"episodeKey":"` + testKey + `"}`
		}
	}
	for field, value := range map[string]string{
		"category": `"sponsor"`, "algorithm": `"pcm8k-sha256-v0"`, "startMs": "2000", "endMs": "4000",
		"before": `"` + strings.Repeat("0", 64) + `"`, "after": `"` + strings.Repeat("1", 64) + `"`,
	} {
		if field == "after" {
			tests["missing "+field] = strings.Replace(valid, `,"after":`+value, "", 1)
		} else {
			tests["missing "+field] = strings.Replace(valid, `"`+field+`":`+value+`,`, "", 1)
		}
		tests["null "+field] = strings.Replace(valid, `"`+field+`":`+value, `"`+field+`":null`, 1)
	}
	for _, key := range []string{`""`, `"demo"`, `"` + strings.Repeat("a", 63) + `"`, `"` + strings.Repeat("a", 65) + `"`, `"` + strings.Repeat("A", 64) + `"`, `"` + strings.Repeat("g", 64) + `"`, "null", "1", "true", "{}", "[]"} {
		tests["key "+key] = strings.Replace(valid, `"episodeKey":"`+testKey+`"`, `"episodeKey":`+key, 1)
	}
	for _, field := range []string{"before", "after"} {
		old := `"` + field + `":"` + strings.Repeat("0", 64) + `"`
		if field == "after" {
			old = `"after":"` + strings.Repeat("1", 64) + `"`
		}
		for _, value := range []string{"null", "1", "true", "{}", "[]", `""`, `"` + strings.Repeat("a", 63) + `"`, `"` + strings.Repeat("a", 65) + `"`, `"` + strings.Repeat("A", 64) + `"`, `"` + strings.Repeat("g", 64) + `"`} {
			tests[field+" "+value] = strings.Replace(valid, old, `"`+field+`":`+value, 1)
		}
	}
	for _, category := range []string{`"intro"`, `"Sponsor"`, `""`, "1", "true", "{}", "[]"} {
		tests["category "+category] = strings.Replace(valid, `"sponsor"`, category, 1)
	}
	for _, algorithm := range []string{`"sha256"`, `"mp3-frames-sha256-v0"`, `""`, "1", "true", "{}", "[]"} {
		tests["algorithm "+algorithm] = strings.Replace(valid, `"pcm8k-sha256-v0"`, algorithm, 1)
	}
	for _, algorithm := range []string{"pcm8k-sha256-v0", "mp3-frames-sha256-v1"} {
		data := strings.Replace(valid, "pcm8k-sha256-v0", algorithm, 1)
		for field, old := range map[string]string{"startMs": "2000", "endMs": "4000"} {
			for _, value := range []string{"null", `"4000"`, "true", "{}", "[]", "4000.0", "4e3", "-1", "-0", "0", "86400001", "9223372036854775808", "04000", "+4000", "NaN", "Infinity"} {
				tests[algorithm+" "+field+" "+value] = strings.Replace(data, `"`+field+`":`+old, `"`+field+`":`+value, 1)
			}
		}
		for _, end := range []string{"1000", "2000"} {
			tests[algorithm+" end before or equals start "+end] = strings.Replace(data, `"endMs":4000`, `"endMs":`+end, 1)
		}
	}
	for _, start := range []string{"1", "990", "1001", "5000", "86400000"} {
		tests["pcm invalid start "+start] = strings.Replace(valid, `"startMs":2000`, `"startMs":`+start, 1)
	}
	tests["pcm nongrid end"] = strings.Replace(valid, `"endMs":4000`, `"endMs":4001`, 1)
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			for profile, validate := range validators {
				if key, err := validate([]byte(data)); err == nil || key != "" {
					t.Fatalf("%s: got %q, %v; want empty key and error; input %s", profile, key, err, data)
				}
			}
		})
	}
}

func TestPublicationRejectsSegmentSets(t *testing.T) {
	for _, algorithm := range []string{"pcm8k-sha256-v0", "mp3-frames-sha256-v1"} {
		first := wireSegment(algorithm, 2000, 4000, "0", "1")
		otherAlgorithm := "pcm8k-sha256-v0"
		if algorithm == otherAlgorithm {
			otherAlgorithm = "mp3-frames-sha256-v1"
		}
		for name, segments := range map[string][]string{
			"reversed order":     {wireSegment(algorithm, 5000, 6000, "2", "3"), first},
			"reversed adjacent":  {wireSegment(algorithm, 4000, 6000, "2", "3"), first},
			"overlap":            {first, wireSegment(algorithm, 3000, 5000, "2", "3")},
			"same interval":      {first, wireSegment(algorithm, 2000, 4000, "2", "3")},
			"nested interval":    {first, wireSegment(algorithm, 2500, 3000, "2", "3")},
			"mixed algorithms":   {first, wireSegment(otherAlgorithm, 5000, 6000, "2", "3")},
			"duplicate before":   {first, wireSegment(algorithm, 5000, 6000, "0", "3")},
			"duplicate after":    {first, wireSegment(algorithm, 5000, 6000, "2", "1")},
			"same anchors":       {wireSegment(algorithm, 2000, 4000, "0", "0")},
			"after as before":    {first, wireSegment(algorithm, 5000, 6000, "1", "2")},
			"before as after":    {first, wireSegment(algorithm, 5000, 6000, "2", "0")},
			"later same anchors": {first, wireSegment(algorithm, 5000, 6000, "2", "2")},
			"repeated third segment": {first, wireSegment(algorithm, 5000, 6000, "2", "3"),
				wireSegment(algorithm, 7000, 8000, "4", "0")},
		} {
			t.Run(algorithm+"/"+name, func(t *testing.T) {
				input := []byte(wireDocument(segments...))
				original := bytes.Clone(input)
				if key, err := Validate(input); err == nil || key != "" {
					t.Fatalf("Validate() = %q, %v; want empty key and error", key, err)
				}
				key, err := ValidateWire(input)
				if name == "mixed algorithms" {
					if err == nil || key != "" {
						t.Fatalf("ValidateWire() = %q, %v; want empty key and error", key, err)
					}
				} else if err != nil || key != testKey {
					t.Fatalf("ValidateWire() = %q, %v; want %q, nil", key, err, testKey)
				}
				if !bytes.Equal(input, original) {
					t.Fatal("validation mutated input")
				}
			})
		}
	}
}

func TestDocumentSizeBoundary(t *testing.T) {
	valid := []byte(wireDocument())
	data := append(valid, bytes.Repeat([]byte(" "), maxDocumentBytes-len(valid))...)
	for profile, validate := range validators {
		if key, err := validate(data); err != nil || key != testKey {
			t.Fatalf("%s size limit: got %q, %v", profile, key, err)
		}
		if key, err := validate(append(data, ' ')); err == nil || key != "" || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("%s oversize: got %q, %v", profile, key, err)
		}
	}
}

func FuzzValidate(f *testing.F) {
	f.Add([]byte(wireDocument()))
	f.Add([]byte(wireDocument(wireSegment("pcm8k-sha256-v0", 2000, 4000, "0", "1"))))
	f.Add([]byte(wireDocument(wireSegment("mp3-frames-sha256-v1", 104, 731, "0", "1"))))
	f.Add([]byte(wireDocument(
		wireSegment("mp3-frames-sha256-v1", 1253, 1828, "1", "2"),
		wireSegment("mp3-frames-sha256-v1", 522, 1044, "0", "1"),
	)))
	f.Add([]byte(`{"version":1,"version":1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		for profile, validate := range validators {
			key, err := validate(data)
			if err != nil && key != "" {
				t.Fatalf("%s: invalid input returned key %q", profile, key)
			}
			if err == nil && !digestPattern.MatchString(key) {
				t.Fatalf("%s: valid input returned invalid key %q", profile, key)
			}
		}
		if key, err := Validate(data); err == nil {
			if wireKey, wireErr := ValidateWire(data); wireErr != nil || wireKey != key {
				t.Fatalf("publication accepted but wire returned %q, %v", wireKey, wireErr)
			}
		}
	})
}
