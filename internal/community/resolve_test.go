package community

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func evidenceFixture(t *testing.T, actor string, raw []byte) evidence {
	t.Helper()
	var doc annotation
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return evidence{actor: actor, document: doc}
}
func TestResolveAnchorIdentityAndBootstrap(t *testing.T) {
	key := strings.Repeat("c", 64)
	raw := publicationFixture(key)
	one := evidenceFixture(t, "a", raw)
	duplicate := evidenceFixture(t, "a", shifted(raw, 3000, 4000))
	other := evidenceFixture(t, "b", shifted(raw, 5000, 6000))
	out, err := resolveEvidence(key, []evidence{one, duplicate})
	if err != nil || out != nil {
		t.Fatal("one contributor bootstrapped", err, string(out))
	}
	out, err = resolveEvidence(key, []evidence{one, duplicate, other})
	if err != nil {
		t.Fatal(err)
	}
	var doc annotation
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Segments) != 1 || doc.Segments[0].StartMs != 1000 || doc.Segments[0].EndMs != 2000 {
		t.Fatalf("reference times participated in identity: %s", out)
	}
}
func TestResolveCollisionAndAlgorithmAmbiguity(t *testing.T) {
	key := strings.Repeat("c", 64)
	raw := publicationFixture(key)
	first := evidenceFixture(t, "a", raw)
	second := evidenceFixture(t, "b", raw)
	cross := evidenceFixture(t, "c", shifted(raw, 5000, 6000))
	cross.document.Segments[0].Before = strings.Repeat("b", 64)
	cross.document.Segments[0].After = strings.Repeat("d", 64)
	out, err := resolveEvidence(key, []evidence{first, second, cross})
	if err != nil || out != nil {
		t.Fatal("cross-role collision published", err, string(out))
	}
	mp3 := evidenceFixture(t, "c", shifted(raw, 5000, 6000))
	mp3.document.Segments[0].Algorithm = "mp3-frames-sha256-v1"
	mp3.document.Segments[0].Before = strings.Repeat("d", 64)
	mp3.document.Segments[0].After = strings.Repeat("e", 64)
	mp3Other := mp3
	mp3Other.actor = "d"
	out, err = resolveEvidence(key, []evidence{first, second, mp3, mp3Other})
	if err != nil || out != nil {
		t.Fatal("mixed algorithm publication", err, string(out))
	}
	var many []evidence
	for i := 0; i < 257; i++ {
		e := evidenceFixture(t, "a", raw)
		e.document.Segments[0].Before = fmt.Sprintf("%064x", i+1)
		e.document.Segments[0].After = fmt.Sprintf("%064x", i+1000)
		many = append(many, e)
	}
	out, err = resolveEvidence(key, many)
	if err != nil || out != nil {
		t.Fatal("candidate bound ignored", err)
	}
}
func TestMigrateRefusesNewerSchema(t *testing.T) {
	s := testStore(t)
	if _, err := s.pool.Exec(t.Context(), "INSERT INTO ss_migrations(version) VALUES(2)"); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(t.Context()); err == nil {
		t.Fatal("accepted unknown future migration")
	}
}
