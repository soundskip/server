package community

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"soundskip/server/internal/v1"
)

var (
	ErrInvalid      = errors.New("invalid request")
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrLimited      = errors.New("limit exceeded")
	idPattern       = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

//go:embed migrations/001_initial.sql
var migration string

const transactionLock int64 = 7367635034129

type Actor struct {
	ID      string
	Admin   bool
	Trusted bool
}
type Credential struct {
	Credential    string `json:"credential"`
	ContributorID string `json:"contributorId"`
}
type Store struct{ pool *pgxpool.Pool }
type annotation struct {
	Version    int            `json:"version"`
	EpisodeKey string         `json:"episodeKey"`
	Segments   []breakSegment `json:"segments"`
}
type breakSegment struct {
	Category  string `json:"category"`
	StartMs   int64  `json:"startMs"`
	EndMs     int64  `json:"endMs"`
	Algorithm string `json:"algorithm"`
	Before    string `json:"before"`
	After     string `json:"after"`
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}
func (s *Store) Close() { s.pool.Close() }
func (s *Store) begin(ctx context.Context) (pgx.Tx, error) {
	// Advisory-lock acquisition must not pin a snapshot before the previous writer commits.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", transactionLock); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('ss_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return err
	}
	if exists {
		var version int
		if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version),0) FROM ss_migrations").Scan(&version); err != nil {
			return err
		}
		if version > 1 {
			return fmt.Errorf("database schema is newer than this binary")
		}
		if version == 1 {
			return tx.Commit(ctx)
		}
	}
	if _, err := tx.Exec(ctx, migration); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func randomHex(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func (s *Store) Invite(ctx context.Context) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "INSERT INTO ss_invites(token_hash,expires_at) VALUES($1,now()+interval '7 days')", tokenHash(token)); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ss_audit(actor,target,action,reason) VALUES('local-admin','invite','invite','private admission')"); err != nil {
		return "", err
	}
	return token, tx.Commit(ctx)
}
func (s *Store) Redeem(ctx context.Context, invite string) (Credential, error) {
	if !keyPattern.MatchString(invite) {
		return Credential{}, ErrUnauthorized
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return Credential{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, "UPDATE ss_invites SET redeemed=true WHERE token_hash=$1 AND NOT redeemed AND expires_at>now()", tokenHash(invite))
	if err != nil {
		return Credential{}, err
	}
	if tag.RowsAffected() != 1 {
		return Credential{}, ErrUnauthorized
	}
	credential, err := createContributor(ctx, tx, false, false)
	if err != nil {
		return Credential{}, err
	}
	return credential, tx.Commit(ctx)
}
func createContributor(ctx context.Context, tx pgx.Tx, trusted, admin bool) (Credential, error) {
	token, err := randomHex(32)
	if err != nil {
		return Credential{}, err
	}
	id, err := randomHex(16)
	if err != nil {
		return Credential{}, err
	}
	_, err = tx.Exec(ctx, "INSERT INTO ss_contributors(id,token_hash,trusted,admin) VALUES($1,$2,$3,$4)", id, tokenHash(token), trusted, admin)
	return Credential{Credential: token, ContributorID: id}, err
}
func (s *Store) Bootstrap(ctx context.Context) (Credential, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return Credential{}, err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM ss_contributors WHERE admin)").Scan(&exists); err != nil {
		return Credential{}, err
	}
	if exists {
		return Credential{}, ErrConflict
	}
	credential, err := createContributor(ctx, tx, false, true)
	if err != nil {
		return Credential{}, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ss_audit(actor,target,action,reason) VALUES('local-admin',$1,'bootstrap','private administrator')", credential.ContributorID); err != nil {
		return Credential{}, err
	}
	return credential, tx.Commit(ctx)
}
func (s *Store) Authenticate(ctx context.Context, token string) (Actor, error) {
	if !keyPattern.MatchString(token) {
		return Actor{}, ErrUnauthorized
	}
	var a Actor
	err := s.pool.QueryRow(ctx, "SELECT id,admin,trusted FROM ss_contributors WHERE token_hash=$1 AND NOT disabled", tokenHash(token)).Scan(&a.ID, &a.Admin, &a.Trusted)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrUnauthorized
	}
	return a, err
}
func currentActor(ctx context.Context, tx pgx.Tx, a Actor) (Actor, error) {
	var fresh Actor
	err := tx.QueryRow(ctx, "SELECT id,admin,trusted FROM ss_contributors WHERE id=$1 AND NOT disabled", a.ID).Scan(&fresh.ID, &fresh.Admin, &fresh.Trusted)
	if errors.Is(err, pgx.ErrNoRows) {
		return fresh, ErrUnauthorized
	}
	return fresh, err
}
func (s *Store) Grant(ctx context.Context, id string, trusted, admin bool) error {
	return s.setContributor(ctx, id, &trusted, &admin, nil, "grant")
}
func (s *Store) Disable(ctx context.Context, id string, disabled bool) error {
	return s.setContributor(ctx, id, nil, nil, &disabled, "disable")
}
func (s *Store) setContributor(ctx context.Context, id string, trusted, admin, disabled *bool, action string) error {
	if !idPattern.MatchString(id) {
		return ErrInvalid
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, "UPDATE ss_contributors SET trusted=COALESCE($2,trusted),admin=COALESCE($3,admin),disabled=COALESCE($4,disabled) WHERE id=$1", id, trusted, admin, disabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	detail, _ := json.Marshal(map[string]any{"trusted": trusted, "admin": admin, "disabled": disabled})
	if _, err := tx.Exec(ctx, "INSERT INTO ss_audit(actor,target,action,reason) VALUES('local-admin',$1,$2,$3)", id, action, string(detail)); err != nil {
		return err
	}
	if err := enqueueAll(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func quota(ctx context.Context, tx pgx.Tx, id, kind string, max int) error {
	var count int
	err := tx.QueryRow(ctx, `INSERT INTO ss_usage(contributor_id,day,kind,amount) VALUES($1,(now() AT TIME ZONE 'UTC')::date,$2,1) ON CONFLICT(contributor_id,day,kind) DO UPDATE SET amount=ss_usage.amount+1 RETURNING amount`, id, kind).Scan(&count)
	if err != nil {
		return err
	}
	if count > max {
		return ErrLimited
	}
	return nil
}
func enqueue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, "INSERT INTO ss_jobs(episode_key) VALUES($1) ON CONFLICT(episode_key) DO UPDATE SET attempts=0,available_at=now()", key)
	return err
}
func enqueueAll(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "INSERT INTO ss_jobs(episode_key) SELECT DISTINCT episode_key FROM ss_observations ON CONFLICT(episode_key) DO UPDATE SET attempts=0,available_at=now()")
	return err
}
func (s *Store) Recover(ctx context.Context) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := enqueueAll(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Reconcile rebuilds managed publications from the database; all other writers and
// snapshot captures must be stopped before this destructive offline operation.
func (s *Store) Reconcile(ctx context.Context, publisher *Publisher) error {
	return publisher.withLock(func() error {
		keys, err := publisher.managedKeys()
		if err != nil {
			return err
		}
		if err := s.enqueueReconciliation(ctx, keys); err != nil {
			return err
		}
		for {
			worked, err := s.publishOne(ctx, publisher.writeLocked)
			if err != nil || !worked {
				return err
			}
		}
	})
}

func (s *Store) enqueueReconciliation(ctx context.Context, keys []string) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := enqueueAll(ctx, tx); err != nil {
		return err
	}
	for _, key := range keys {
		if err := enqueue(ctx, tx, key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE ss_jobs SET attempts=0,available_at=now()"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func canonicalDocument(raw []byte) (annotation, []byte, error) {
	var doc annotation
	if _, err := v1.Validate(raw); err != nil {
		return doc, nil, ErrInvalid
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, nil, ErrInvalid
	}
	if len(doc.Segments) < 1 || len(doc.Segments) > 64 {
		return doc, nil, ErrInvalid
	}
	canonical, err := json.Marshal(doc)
	return doc, canonical, err
}
func (s *Store) Submit(ctx context.Context, a Actor, idem string, raw []byte) (string, bool, error) {
	if len(idem) < 1 || len(idem) > 128 {
		return "", false, ErrInvalid
	}
	for _, c := range idem {
		if c < 33 || c > 126 {
			return "", false, ErrInvalid
		}
	}
	doc, canonical, err := canonicalDocument(raw)
	if err != nil {
		return "", false, err
	}
	hash := tokenHash(string(canonical))
	tx, err := s.begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(ctx)
	if _, err := currentActor(ctx, tx, a); err != nil {
		return "", false, err
	}
	var id, previous string
	err = tx.QueryRow(ctx, "SELECT id,payload_hash FROM ss_observations WHERE contributor_id=$1 AND idempotency_key=$2", a.ID, idem).Scan(&id, &previous)
	if err == nil {
		if hash != previous {
			return "", false, ErrConflict
		}
		return id, true, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM ss_observations WHERE episode_key=$1", doc.EpisodeKey).Scan(&count); err != nil {
		return "", false, err
	}
	if count >= 256 {
		return "", false, ErrLimited
	}
	if err := quota(ctx, tx, a.ID, "submission", 20); err != nil {
		return "", false, err
	}
	id, err = randomHex(16)
	if err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ss_observations(id,contributor_id,episode_key,idempotency_key,payload_hash,document) VALUES($1,$2,$3,$4,$5,$6::jsonb)", id, a.ID, doc.EpisodeKey, idem, hash, string(canonical)); err != nil {
		return "", false, err
	}
	if err := enqueue(ctx, tx, doc.EpisodeKey); err != nil {
		return "", false, err
	}
	return id, false, tx.Commit(ctx)
}
func observationTarget(ctx context.Context, tx pgx.Tx, id string) (key, owner string, err error) {
	if !idPattern.MatchString(id) {
		return "", "", ErrInvalid
	}
	err = tx.QueryRow(ctx, "SELECT episode_key,contributor_id FROM ss_observations WHERE id=$1", id).Scan(&key, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return
}
func (s *Store) Vote(ctx context.Context, a Actor, id string, value int) error {
	if value != 1 && value != -1 {
		return ErrInvalid
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := currentActor(ctx, tx, a); err != nil {
		return err
	}
	key, owner, err := observationTarget(ctx, tx, id)
	if err != nil {
		return err
	}
	if owner == a.ID {
		return ErrForbidden
	}
	var previous int
	err = tx.QueryRow(ctx, "SELECT value FROM ss_votes WHERE contributor_id=$1 AND observation_id=$2", a.ID, id).Scan(&previous)
	if err == nil && previous == value {
		return tx.Commit(ctx)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := quota(ctx, tx, a.ID, "feedback", 100); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ss_votes(contributor_id,observation_id,value) VALUES($1,$2,$3) ON CONFLICT(contributor_id,observation_id) DO UPDATE SET value=EXCLUDED.value", a.ID, id, value); err != nil {
		return err
	}
	if err := enqueue(ctx, tx, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s *Store) Report(ctx context.Context, a Actor, id, reason string) error {
	if reason != "incorrect" && reason != "privacy" && reason != "abuse" {
		return ErrInvalid
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := currentActor(ctx, tx, a); err != nil {
		return err
	}
	key, _, err := observationTarget(ctx, tx, id)
	if err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM ss_reports WHERE contributor_id=$1 AND observation_id=$2)", a.ID, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return tx.Commit(ctx)
	}
	if err := quota(ctx, tx, a.ID, "feedback", 100); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ss_reports(contributor_id,observation_id,reason) VALUES($1,$2,$3)", a.ID, id, reason); err != nil {
		return err
	}
	if err := enqueue(ctx, tx, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s *Store) Moderate(ctx context.Context, a Actor, id, action, reason string) error {
	if !utf8.ValidString(reason) || len(reason) < 1 || len(reason) > 500 || strings.ContainsRune(reason, 0) {
		return ErrInvalid
	}
	var query string
	switch action {
	case "hide":
		query = "UPDATE ss_observations SET hidden=true WHERE id=$1"
	case "restore":
		query = "UPDATE ss_observations SET hidden=false WHERE id=$1"
	case "dismiss-reports":
		query = "UPDATE ss_reports SET dismissed=true WHERE observation_id=$1"
	case "restore-reports":
		query = "UPDATE ss_reports SET dismissed=false WHERE observation_id=$1"
	default:
		return ErrInvalid
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	fresh, err := currentActor(ctx, tx, a)
	if err != nil {
		return err
	}
	if !fresh.Admin {
		return ErrForbidden
	}
	key, _, err := observationTarget(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := quota(ctx, tx, a.ID, "moderation", 100); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, query, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ss_audit(actor,target,action,reason) VALUES($1,$2,$3,$4)", a.ID, id, action, reason); err != nil {
		return err
	}
	if err := enqueue(ctx, tx, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s *Store) PublishOne(ctx context.Context, publisher *Publisher) (worked bool, err error) {
	// The filesystem lock must outlive the transaction, even if its connection dies.
	err = publisher.withLock(func() error {
		var publishErr error
		worked, publishErr = s.publishOne(ctx, publisher.writeLocked)
		return publishErr
	})
	return worked, err
}

// Real filesystem writes require the caller to hold the publication lock.
func (s *Store) publishOne(ctx context.Context, write func(string, []byte) error) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var key string
	var attempts int
	err = tx.QueryRow(ctx, "SELECT episode_key,attempts FROM ss_jobs WHERE available_at<=now() ORDER BY available_at,episode_key LIMIT 1 FOR UPDATE").Scan(&key, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	doc, err := resolve(ctx, tx, key)
	if err == nil {
		err = write(key, doc)
	}
	if err != nil {
		delay := 1 << min(attempts, 8)
		if _, updateErr := tx.Exec(ctx, "UPDATE ss_jobs SET attempts=LEAST(attempts+1,1000000),available_at=now()+$2*interval '1 second' WHERE episode_key=$1", key, delay); updateErr != nil {
			return true, updateErr
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return true, commitErr
		}
		return true, fmt.Errorf("publication failed: %w", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM ss_jobs WHERE episode_key=$1", key); err != nil {
		return true, err
	}
	return true, tx.Commit(ctx)
}
