package community

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type advisoryStartTrace struct{ started chan uint32 }

func (a advisoryStartTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_advisory_xact_lock") {
		a.started <- conn.PgConn().PID()
	}
	return ctx
}

func (advisoryStartTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAdvisoryWaitUsesPostCommitState(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, actor := invited(t, s, true)
	holder, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "UPDATE ss_contributors SET disabled=true WHERE id=$1", actor.ID); err != nil {
		t.Fatal(err)
	}
	trace := advisoryStartTrace{started: make(chan uint32, 1)}
	configured := tracedStore(t, s, trace, "repeatable read")
	done := make(chan error, 1)
	go func() {
		tx, err := configured.begin(ctx)
		if err == nil {
			defer tx.Rollback(ctx)
			_, err = currentActor(ctx, tx, actor)
		}
		done <- err
	}()
	var pid uint32
	select {
	case pid = <-trace.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Wait for PostgreSQL to establish the advisory-lock statement's snapshot.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE pid=$1 AND locktype='advisory' AND NOT granted)", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatal("used pre-lock privilege snapshot", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestPublicationLockCoversDatabaseAcknowledgement(t *testing.T) {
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
	trace := &publicationTrace{match: "DELETE FROM ss_jobs", reached: make(chan uint32, 1), resume: make(chan struct{})}
	first := tracedStore(t, s, trace, "")
	done := make(chan error, 1)
	go func() {
		_, err := first.PublishOne(ctx, p)
		done <- err
	}()
	var release sync.Once
	defer release.Do(func() { close(trace.resume) })
	select {
	case <-trace.reached:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var jobs int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM ss_jobs").Scan(&jobs); err != nil || jobs != 1 {
		t.Fatal("acknowledgement unexpectedly committed", jobs, err)
	}
	if worked, err := s.PublishOne(ctx, p); worked || err == nil {
		t.Fatal("filesystem lock released before commit", worked, err)
	}
	release.Do(func() { close(trace.resume) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if worked, err := s.PublishOne(ctx, p); worked || err != nil {
		t.Fatal("acknowledged job replayed or lock retained", worked, err)
	}
}
