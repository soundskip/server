package community

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type publicationTrace struct {
	match   string
	reached chan uint32
	resume  chan struct{}
	once    sync.Once
}

func (p *publicationTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, p, data.SQL)
}

func (p *publicationTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(p).(string)
	if strings.Contains(sql, p.match) {
		p.once.Do(func() {
			p.reached <- conn.PgConn().PID()
			<-p.resume
		})
	}
}

func tracedStore(t *testing.T, s *Store, tracer pgx.QueryTracer, isolation string) *Store {
	t.Helper()
	cfg := s.pool.Config()
	cfg.ConnConfig.Tracer = tracer
	if isolation != "" {
		cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = isolation
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool}
}

func TestPublicationRetainsFilesystemLockAfterConnectionLoss(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	key := strings.Repeat("c", 64)
	submitTest(t, s, a, "one", publicationFixture(key))
	submitTest(t, s, b, "one", publicationFixture(key))
	p, err := NewPublisher(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	other, err := NewPublisher(p.root.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	trace := &publicationTrace{match: "SELECT o.contributor_id,o.document", reached: make(chan uint32, 1), resume: make(chan struct{})}
	first := tracedStore(t, s, trace, "")
	done := make(chan error, 1)
	go func() {
		_, err := first.PublishOne(ctx, p)
		done <- err
	}()
	var release sync.Once
	defer release.Do(func() { close(trace.resume) })
	var pid uint32
	select {
	case pid = <-trace.reached:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var terminated bool
	if err := s.pool.QueryRow(ctx, "SELECT pg_terminate_backend($1)", pid).Scan(&terminated); err != nil || !terminated {
		t.Fatal("terminate disposable test connection", terminated, err)
	}
	if err := s.Grant(ctx, b.ID, false, false); err != nil {
		t.Fatal(err)
	}
	if worked, err := s.PublishOne(ctx, other); worked || err == nil {
		t.Fatal("second publisher bypassed filesystem lock after database lock loss", worked, err)
	}
	if _, err := os.Stat(filepath.Join(p.root.Name(), ".soundskip-publish.lock")); err != nil {
		t.Fatal("lost filesystem lock", err)
	}
	release.Do(func() { close(trace.resume) })
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("lost transaction acknowledged publication")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if worked, err := s.PublishOne(ctx, other); !worked || err != nil {
		t.Fatal("retry lost durable work", worked, err)
	}
	if _, err := os.Stat(filepath.Join(p.root.Name(), key+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retry retained stale publication", err)
	}
}

func TestPublicationLocksBeforeDatabaseAccess(t *testing.T) {
	s := testStore(t)
	p, err := NewPublisher(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := os.Mkdir(filepath.Join(p.root.Name(), ".soundskip-publish.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if worked, err := s.PublishOne(context.Background(), p); worked || err == nil || !strings.Contains(err.Error(), "directory locked") {
		t.Fatal("database accessed before filesystem lock", worked, err)
	}
	if err := s.Reconcile(context.Background(), p); err == nil || !strings.Contains(err.Error(), "directory locked") {
		t.Fatal("reconciliation bypassed capture lock", err)
	}
	lock := filepath.Join(p.root.Name(), ".soundskip-publish.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if worked, err := s.PublishOne(context.Background(), p); worked || err == nil {
		t.Fatal("closed database accepted work", worked, err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("database failure leaked filesystem lock", err)
	}
}

func TestTransactionsOverrideRepeatableReadDefault(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	_, actor := invited(t, s, true)
	configured := tracedStore(t, s, nil, "repeatable read")
	var isolation string
	if err := configured.pool.QueryRow(ctx, "SHOW default_transaction_isolation").Scan(&isolation); err != nil || isolation != "repeatable read" {
		t.Fatal(isolation, err)
	}
	tx, err := configured.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, "SHOW transaction_isolation").Scan(&isolation); err != nil || isolation != "read committed" {
		t.Fatal("transaction inherited unsafe isolation", isolation, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Disable(ctx, actor.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := configured.Submit(ctx, actor, "stale", publicationFixture(strings.Repeat("c", 64))); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("stale privilege accepted", err)
	}
}

func TestOfflineReconciliationAfterDatabaseRestore(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	dir := t.TempDir()
	p, err := NewPublisher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	known, orphan, missing, retracted := strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64)
	for _, key := range []string{known, orphan, missing, retracted} {
		submitTest(t, s, a, key, publicationFixture(key))
		submitTest(t, s, b, key, publicationFixture(key))
		if worked, err := s.PublishOne(ctx, p); !worked || err != nil {
			t.Fatal(worked, err)
		}
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM ss_observations WHERE episode_key=$1", orphan); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE ss_observations SET hidden=true WHERE episode_key=$1", retracted); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, known+".json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, missing+".json")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"notes.json", strings.Repeat("A", 64) + ".json", ".publish-operator-note"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("untouched"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, orphan+".json")); err != nil {
		t.Fatal("ordinary recovery removed orphan", err)
	}
	if err := s.Reconcile(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{known, missing} {
		data, err := os.ReadFile(filepath.Join(dir, key+".json"))
		if err != nil || string(data) != string(publicationFixture(key))+"\n" {
			t.Fatal("not rebuilt", key, string(data), err)
		}
	}
	for _, key := range []string{orphan, retracted} {
		if _, err := os.Stat(filepath.Join(dir, key+".json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("not unpublished", key, err)
		}
	}
	for _, name := range []string{"notes.json", strings.Repeat("A", 64) + ".json", ".publish-operator-note"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != "untouched" {
			t.Fatal("unrelated file changed", name, err)
		}
	}
	if err := s.Reconcile(ctx, p); err != nil {
		t.Fatal("reconciliation not idempotent", err)
	}
	var jobs int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM ss_jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatal("reconciliation left jobs", jobs, err)
	}
}
