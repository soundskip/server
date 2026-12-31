package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("SOUNDSKIP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SOUNDSKIP_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	suffix, err := randomHex(8)
	if err != nil {
		t.Fatal(err)
	}
	schema := "soundskip_test_" + suffix
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil || !strings.HasPrefix(u.Scheme, "postgres") {
		t.Fatal("test DSN must be a PostgreSQL URL")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	store, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		_, err := conn.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		_ = conn.Close(context.Background())
		if err != nil {
			t.Error(err)
		}
	})
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return store
}
func invited(t *testing.T, s *Store, trusted bool) (Credential, Actor) {
	t.Helper()
	ctx := context.Background()
	invite, err := s.Invite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := s.Redeem(ctx, invite)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, invite); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("reused invitation", err)
	}
	if trusted {
		if err := s.Grant(ctx, credential.ContributorID, true, false); err != nil {
			t.Fatal(err)
		}
	}
	actor, err := s.Authenticate(ctx, credential.Credential)
	if err != nil {
		t.Fatal(err)
	}
	return credential, actor
}
func submitTest(t *testing.T, s *Store, a Actor, idem string, doc []byte) string {
	t.Helper()
	id, _, err := s.Submit(context.Background(), a, idem, doc)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func drain(t *testing.T, s *Store) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for i := 0; i < 300; i++ {
		worked, err := s.PublishOne(context.Background(), func(key string, doc []byte) error { out[key] = doc; return nil })
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return out
		}
	}
	t.Fatal("outbox did not drain")
	return nil
}
func publicationAt(t *testing.T, s *Store, key string, want int) {
	t.Helper()
	out := drain(t, s)
	raw, ok := out[key]
	if !ok {
		t.Fatal("no publication job")
	}
	if want == 0 {
		if raw != nil {
			t.Fatalf("expected removal: %s", raw)
		}
		return
	}
	var doc annotation
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Segments) != want {
		t.Fatalf("wanted %d breaks: %s", want, raw)
	}
}
func shifted(raw []byte, start, end int64) []byte {
	var doc annotation
	_ = json.Unmarshal(raw, &doc)
	doc.Segments[0].StartMs = start
	doc.Segments[0].EndMs = end
	out, _ := json.Marshal(doc)
	return out
}
func TestStoreCredentialsAndScope(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	credential, actor := invited(t, s, false)
	other := testStore(t)
	if _, err := other.Authenticate(ctx, credential.Credential); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("cross-server credential accepted", err)
	}
	if actor.Trusted || actor.Admin {
		t.Fatal("invite grants authority")
	}
	if err := s.Disable(ctx, actor.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, credential.Credential); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, _, err := s.Submit(ctx, actor, "stale-actor", publicationFixture(strings.Repeat("c", 64))); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("stale actor accepted", err)
	}
}
func TestStoreCorroborationFeedbackAndModeration(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	adminCredential, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := s.Authenticate(ctx, adminCredential.Credential)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Bootstrap(ctx); !errors.Is(err, ErrConflict) {
		t.Fatal("second bootstrap", err)
	}
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	_, reporter := invited(t, s, true)
	_, untrusted := invited(t, s, false)
	key := strings.Repeat("c", 64)
	doc := publicationFixture(key)
	idA := submitTest(t, s, a, "one", doc)
	publicationAt(t, s, key, 0)
	idB := submitTest(t, s, b, "one", shifted(doc, 3000, 4000))
	publicationAt(t, s, key, 1)
	replay, replayed, err := s.Submit(ctx, a, "one", append([]byte(" \n"), doc...))
	if err != nil || !replayed || replay != idA {
		t.Fatal(replay, replayed, err)
	}
	if _, _, err := s.Submit(ctx, a, "one", shifted(doc, 1100, 2100)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := s.Vote(ctx, a, idA, 1); !errors.Is(err, ErrForbidden) {
		t.Fatal("self vote", err)
	}
	if err := s.Report(ctx, untrusted, idA, "abuse"); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 1)
	if err := s.Report(ctx, reporter, idA, "incorrect"); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
	if err := s.Moderate(ctx, reporter, idA, "dismiss-reports", "reviewed"); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	for _, step := range []struct {
		action string
		want   int
	}{{"dismiss-reports", 1}, {"restore-reports", 0}, {"dismiss-reports", 1}, {"hide", 0}, {"restore", 1}} {
		if err := s.Moderate(ctx, admin, idA, step.action, "reviewed synthetic evidence"); err != nil {
			t.Fatal(err)
		}
		publicationAt(t, s, key, step.want)
	}
	if err := s.Vote(ctx, reporter, idA, -1); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
	if err := s.Vote(ctx, reporter, idA, 1); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 1)
	if err := s.Grant(ctx, b.ID, false, false); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
	if err := s.Grant(ctx, b.ID, true, false); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 1)
	if err := s.Disable(ctx, b.ID, true); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
	if err := s.Disable(ctx, b.ID, false); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 1)
	if err := s.Grant(ctx, admin.ID, false, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Moderate(ctx, admin, idB, "hide", "stale admin"); !errors.Is(err, ErrForbidden) {
		t.Fatal("stale admin accepted", err)
	}
	var audits int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM ss_audit WHERE target=$1", idA).Scan(&audits); err != nil || audits != 5 {
		t.Fatal("audit missing", audits, err)
	}
}
func TestStoreDistinctBreaksAndConflicts(t *testing.T) {
	s := testStore(t)
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	_, c := invited(t, s, true)
	key := strings.Repeat("c", 64)
	first := publicationFixture(key)
	second := strings.ReplaceAll(strings.ReplaceAll(string(shifted(first, 5000, 6000)), strings.Repeat("a", 64), strings.Repeat("d", 64)), strings.Repeat("b", 64), strings.Repeat("e", 64))
	submitTest(t, s, a, "a1", first)
	submitTest(t, s, b, "b1", first)
	submitTest(t, s, a, "a2", []byte(second))
	submitTest(t, s, b, "b2", []byte(second))
	publicationAt(t, s, key, 2)
	conflict := strings.ReplaceAll(strings.ReplaceAll(string(shifted(first, 1500, 2500)), strings.Repeat("a", 64), strings.Repeat("f", 64)), strings.Repeat("b", 64), strings.Repeat("0", 64))
	submitTest(t, s, c, "conflict", []byte(conflict))
	publicationAt(t, s, key, 1)
	collision := strings.ReplaceAll(string(shifted([]byte(second), 9000, 10000)), strings.Repeat("e", 64), strings.Repeat("1", 64))
	submitTest(t, s, c, "collision", []byte(collision))
	publicationAt(t, s, key, 0)
}
func TestStoreIdempotencyQuotasAndRetries(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	_, a := invited(t, s, true)
	key := strings.Repeat("c", 64)
	doc := publicationFixture(key)
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, _, err := s.Submit(ctx, a, "concurrent", doc)
			if err != nil {
				t.Error(err)
			}
			ids <- id
		}()
	}
	wg.Wait()
	close(ids)
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatal("idempotency race")
		}
	}
	for i := 1; i < 20; i++ {
		submitTest(t, s, a, fmt.Sprint(i), doc)
	}
	if _, _, err := s.Submit(ctx, a, "over-quota", doc); !errors.Is(err, ErrLimited) {
		t.Fatal("quota", err)
	}
	worked, err := s.PublishOne(ctx, func(string, []byte) error { return errors.New("disk unavailable") })
	if !worked || err == nil {
		t.Fatal(worked, err)
	}
	var attempts int
	if err := s.pool.QueryRow(ctx, "SELECT attempts FROM ss_jobs WHERE episode_key=$1", key).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatal(attempts, err)
	}
	worked, err = s.PublishOne(ctx, func(string, []byte) error { t.Fatal("backoff ignored"); return nil })
	if err != nil || worked {
		t.Fatal(worked, err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	publicationAt(t, s, key, 0)
}
func TestStorePublisherSerializationAndRestartReads(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	key := strings.Repeat("c", 64)
	doc := publicationFixture(key)
	submitTest(t, s, a, "one", doc)
	submitTest(t, s, b, "one", doc)
	p, err := NewPublisher(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var active atomic.Int32
	var calls atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.PublishOne(ctx, func(key string, data []byte) error {
				if active.Add(1) != 1 {
					t.Error("concurrent publishers")
				}
				defer active.Add(-1)
				calls.Add(1)
				time.Sleep(10 * time.Millisecond)
				return p.Write(key, data)
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishOne(ctx, p.Write); err != nil {
		t.Fatal(err)
	}
	s.Close()
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "/v1/episodes/"+key+"/segments", nil))
	if w.Code != 200 {
		t.Fatal("reads depend on database", w.Code, w.Body.String())
	}
}
