# Private community alpha

The community service stores invited contributors' observations in PostgreSQL and publishes conservative v1 annotation files. It accepts JSON metadata, never audio. Use only authorized synthetic annotations during this alpha. Do not invite public contributions, publish private evidence, or infer a community data license from the code license.

The [community contribution and privacy policy, version 1](community-data.md)
governs data handling. Public intake still requires separate approval,
contribution rights, explicit versioned opt-in, and defined retention/deletion
schedules. The current API does not implement that opt-in or a public-field
preview; invitation redemption is not consent to public redistribution.

## Local setup

Requires Go 1.25 or later and PostgreSQL. Create a dedicated empty database with a role allowed to create its schema. Supply the DSN through the environment, not shell arguments or tracked configuration:

```sh
export SOUNDSKIP_DATABASE_URL='postgresql:///soundskip?host=/path/to/private/socket'
go run ./cmd/soundskip-community -admin migrate
go run ./cmd/soundskip-community -admin bootstrap
```

`bootstrap` prints a private administrator credential once. Store it outside the repository. Bootstrap cannot create another administrator after one exists. Administrators provision one-use invitations locally:

```sh
go run ./cmd/soundskip-community -admin invite
```

Share the invitation privately. It grants a pseudonymous identity for this database only. Contributors exchange it for a credential after the operator explicitly enables writes:

```sh
go run ./cmd/soundskip-community -publish-dir /path/to/publications -enable-writes
# In another terminal, set SOUNDSKIP_INVITE privately, then:
go run ./cmd/soundskip-ctl redeem --url http://127.0.0.1:8081
```

Redeeming returns `credential` and `contributorId`. Save the credential privately as `SOUNDSKIP_CREDENTIAL`. Losing it requires a new invite; the service has no email, account recovery, or cross-server identity. Administrators grant or revoke trust locally:

```sh
go run ./cmd/soundskip-community -admin grant -contributor ID -trusted
# Omit -trusted to revoke corroboration eligibility. Set -administrator only
# for a separate moderator identity, not ordinary contributors.
```

`grant` replaces both trust and administrator flags; omitting either sets it to
false. Preserve the intended moderator flag when changing an existing moderator.

The listen default is loopback. Put a trusted HTTPS reverse proxy in front before any remote use, restrict admission to invited participants, and do not log authorization headers, invitation bodies, DSNs, or contribution bodies. The Go client permits plaintext HTTP only on loopback, has bounded responses, and refuses redirects. This service does not supply TLS or a public registration flow.

## Contributor commands

Identity derivation preserves exact input bytes. Use the public podcast GUID where available; otherwise preserve the publisher's original public feed URL across redirects. Never use a private or tokenized feed. An episode needs its exact RSS GUID; do not guess one.

```sh
go run ./cmd/soundskip-ctl identity --kind guid \
  --podcast 550e8400-e29b-41d4-a716-446655440000 --guid ep-1
```

The expected episode key is `0d8bc7f01150e89917e8e0e4de6cc4b425cf8780e0aa27a6866a5d8eeee0ca56`.
An optional `--audio FILE` hashes the entire local file for `renditionId`; the command never uploads it. Public retrieval does not require this digest.

```sh
go run ./cmd/soundskip-ctl submit --url http://127.0.0.1:8081 \
  --document examples/community/observation.json --idempotency-key my-stable-retry-key
go run ./cmd/soundskip-ctl retrieve --url http://127.0.0.1:8081 --episode EPISODE_KEY
go run ./cmd/soundskip-ctl vote --url http://127.0.0.1:8081 --observation ID --value -1
go run ./cmd/soundskip-ctl report --url http://127.0.0.1:8081 --observation ID --reason incorrect
```

The included observation is synthetic metadata with placeholder anchor hashes,
not a recording-derived annotation. It cannot establish a real audio match.
Keep the same idempotency key when retrying an uncertain submission. A key belongs to one contributor and one document; conflicting reuse returns 409. A successful write means durable acceptance, not publication. Contributors need the observation ID from a private exchange; there is no public evidence listing or identity search.

A moderator sets `SOUNDSKIP_CREDENTIAL` to an administrator credential and uses:

```sh
go run ./cmd/soundskip-ctl moderate --url http://127.0.0.1:8081 \
  --observation ID --action hide --reason 'Reviewed incorrect boundaries'
go run ./cmd/soundskip-ctl moderate --url http://127.0.0.1:8081 \
  --observation ID --action restore --reason 'Rechecked synthetic evidence'
```

Moderation retains the observation and appends a private audit entry. Restore reverses a hide; it does not bypass corroboration or unresolved report suppression. To resolve reviewed false reports, use `--action dismiss-reports`; `restore-reports` reverses that decision. A new independent report remains unresolved for fresh review; it does not reopen previously dismissed reports. Read-only publication files omit contributor identifiers, credentials, votes, reports, moderation reasons, and source identifiers.

## Trust and abuse limits

Invitations grant no trust. The local operator explicitly grants corroboration
eligibility after private verification; activity and votes never earn automatic
trust. A break needs matching **algorithm, before anchor, and after anchor** from
at least two distinct active trusted contributors. Reference milliseconds can
shift between renditions and do not affect corroboration. The earliest trusted
supporting observation supplies deterministic reference times. Repeated
submissions from one identity still count once.

Any trusted conflicting overlap, shared anchor (including cross-role reuse),
trusted negative vote, or unresolved trusted report suppresses affected
candidates. Even a singly supported trusted conflict withholds coverage.
Untrusted feedback remains private for operator review and cannot automatically
remove coverage or manufacture support. Distinct unconflicted breaks publish
independently; mixed accepted algorithms withhold the complete document.
Positive votes do not add observations. Report dismissal never bypasses
corroboration. This policy favors missing annotations over wrong skips; it is
not a public anti-Sybil or reputation system.

Each contributor can submit 20 new observations and make 100 feedback changes
per UTC day; each administrator can make 100 moderation actions per UTC day.
Each episode retains at most 256 observations, each containing 1..64 breaks.
More than 256 distinct trusted candidate breaks withholds the whole episode.
Documents are at most 1 MiB. Submission keys use 1..128 printable nonspace ASCII
bytes. Idempotent submissions, unchanged votes, and duplicate reports do not
consume those quotas. The HTTP process caps writes at 120 per minute and 16
concurrent slots, including invite exchanges. Quotas and trust decisions persist
in PostgreSQL; process admission limits reset on restart.

To revoke a compromised contributor and remove their support and feedback:

```sh
go run ./cmd/soundskip-community -admin disable -contributor ID
# Restore only after private review:
go run ./cmd/soundskip-community -admin disable -contributor ID -disabled=false
```

Disabling preserves private evidence and audit history. Trust grants, revocations,
and disable/restore operations append a local-operator audit record and enqueue
republication.

## HTTP

All write requests use `Content-Type: application/json`. Except invitation redemption, they require `Authorization: Bearer CREDENTIAL`. Unknown, missing, duplicate, or incorrectly cased top-level fields are rejected. Bodies and v1 documents are bounded; documents require exact lowercase keys/hashes, ordered nonoverlapping sponsor intervals, globally distinct anchor digests, and one anchor algorithm. This is the stricter [publication profile](v1.md#wire-validation-and-publication-policy), not a generic v1 ordering requirement. The service validates metadata, not correspondence to audio. An MP3 annotation must be produced from the encoded frame clock and independently verified by local matching.

| Method and path | JSON request | Success |
| --- | --- | --- |
| POST `/v1/community/credentials` | `{"invite":"..."}` | 201 `{"credential":"...","contributorId":"..."}` |
| POST `/v1/community/observations` | `{"idempotencyKey":"...","document":{...}}` | 201 `{"observationId":"..."}`; replay 200 |
| POST `/v1/community/votes` | `{"observationId":"...","value":1}` (or -1) | 200 `{"ok":true}` |
| POST `/v1/community/reports` | `{"observationId":"...","reason":"incorrect"}` (`privacy` or `abuse` also allowed) | 200 `{"ok":true}` |
| POST `/v1/community/moderation` | `{"observationId":"...","action":"hide","reason":"..."}` (`restore`, `dismiss-reports`, `restore-reports` also allowed) | 200 `{"ok":true}` |
| GET `/v1/episodes/{episodeKey}/segments` | None; no authentication or database access | 200 complete v1 document; absent coverage 404 |

Failures return `{"error":"..."}` with 400 invalid input, 401 unauthorized, 403 forbidden, 404 absent target, 405 wrong method, 409 idempotency conflict, 429 quota, or 503 temporarily unavailable. Responses do not expose database errors. Reports and votes have one current entry per contributor/observation; self-votes are forbidden. Positive votes do not create independent observations or increase trust.

## Publication and recovery

The output is a flat directory of `{64-lowercase-hex-episodeKey}.json`. Every file is a complete validated v1 document and has only public matching metadata. The publisher and sync capture exclusively acquire `mkdir .soundskip-publish.lock` with mode 0700 inside that directory; capture therefore needs write access. An existing lock causes failure/retry, never automatic removal. Capture ignores only this control entry.

Within the lock, updates stage `.publish-<32-lowercase-hex-nonce>` files, fsync them, rename atomically to KEY.json, then fsync the directory. Temporary cleanup runs before deferred lock release on normal and error returns. Removals delete the per-key file within the same lock and fsync the directory. Reads open the current file and validate it without connecting to PostgreSQL; malformed, symlinked, or oversized publications fail closed. Use a dedicated trusted publication directory, keep its pathname fixed while serving, and do not combine independent databases' publishers in one directory.

After a crash, stop all publishers and captures before inspecting a surviving lock. Establish that no owner remains, review interrupted work and ownership, remove orphan `.publish-*` files and the empty `.soundskip-publish.lock` directory, then run recovery and restart. Never remove a live lock. Retaining a stale lock requires operator attention but prevents capture of an interrupted mutation.

PostgreSQL stores publication work in the same transaction as contributions, votes, reports, trust changes, and moderation. Each publisher acquires the filesystem lock before opening its database transaction or reading publication state, then acquires the global database advisory transaction lock. It releases the filesystem lock only after publication and database commit or rollback. Losing a database connection therefore cannot let another publisher write concurrently with a stale writer. Transactions explicitly use read committed isolation, regardless of the database's configured default, so reads after advisory-lock acquisition see the previous writer's commit. No database-lock holder waits for a filesystem lock.

A failed filesystem operation retains retry state. Crashes between rename and database acknowledgement replay current state. Startup and `-admin recover` enqueue keys known to the database, including keys whose last accepted break was removed. These operations do not inspect the publication directory or remove orphan files left by a database restore.

### Offline reconciliation after restore

A restored database may no longer know every published key. Keep restored publications and downstream distribution offline until reconciliation completes; otherwise stale annotations can remain available. This operation overwrites or deletes managed files to match the current database. Use a dedicated publication directory: every regular file named exactly `{64-lowercase-hex-episodeKey}.json` is managed, including malformed documents. Other names are untouched. A managed name that is a symlink, directory, or other nonregular entry causes an error before reconciliation starts; inspect it manually.

1. Stop every community writer, database administrator changing annotation state, snapshot capture, sync/edge distributor, and reader serving this directory. Back up the database and publication directory privately. Verify the database URL and publication path belong together.
2. Inspect any stale lock and temporary files using the crash procedure above. Never remove a live lock.
3. With `SOUNDSKIP_DATABASE_URL` set privately, run:

   ```sh
   go run ./cmd/soundskip-community -admin reconcile -offline -publish-dir /path/to/publications
   ```

4. Require successful completion before restarting services. Verify expected GET results and deletions, then generate and distribute a fresh snapshot. Existing distributed copies are not erased by local reconciliation.

`-offline` confirms the operator has stopped these services; it does not stop them automatically. The command holds the filesystem lock throughout directory inspection, durable enqueue, publication, and transaction completion. It enqueues both managed filenames and database keys, resets pending retries, and drains them. Unknown or unsupported keys are unpublished; supported keys are rebuilt. On failure, keep services stopped, correct the cause, and rerun the same command. Committed jobs retain unfinished work, and replay is idempotent. This is an explicit destructive operator action, never a startup or `-admin recover` side effect.

PostgreSQL remains the private source of truth; back it up securely along with any required audit-retention policy. Filesystem deletion is an eventual publication change, not erasure of private evidence or already distributed copies.

Serve an existing publication directory without a DSN or write API:

```sh
go run ./cmd/soundskip-community -publish-dir /path/to/publications
```

This read-only mode ignores a configured DSN, does not migrate the database, and
runs neither startup recovery nor the publisher. Pending publication jobs remain
pending. The legacy `soundskip-server -dir examples` command and
`/v0/episodes/.../segments` are unchanged. v0 startup snapshots and v1 live per-key
reads are separate modes.

## Checks

```sh
go test ./...
go vet ./...
# Set SOUNDSKIP_TEST_DATABASE_URL privately to a disposable test database DSN.
go test ./internal/community -count=1
```

Database tests skip when `SOUNDSKIP_TEST_DATABASE_URL` is absent. Set it to a
disposable dedicated PostgreSQL database; tests create and drop random schemas.
For socket-only testing, initialize a cluster under a private 0700 temporary
directory, set `listen_addresses=''`, and use a private Unix socket in the DSN
(`postgresql:///soundskip_test?host=/private/test/socket`). Stop and delete the
cluster afterward. Never run tests against live annotation data.

Tests cover invitation scoping, concurrent idempotency, corroboration and
conflicts, report review, stale privileges, quotas, durable retries, filesystem
and database lock ordering, connection loss, read committed isolation under a
repeatable-read default, offline restore reconciliation and orphan deletion,
unrelated-file preservation, and reads after database closure. CI runs
`go test -race ./...` against isolated PostgreSQL 18 and separately checks the
Docker deployments. Run [Worker tests](edge.md#offline-checks) for optional edge
delivery; those tests use no database or live bucket.
