# Optional S3 and Cloudflare delivery

`soundskip-upload` copies a completed distribution snapshot into an S3-compatible bucket, including Cloudflare R2. The optional Worker serves playback and mirror artifacts from that bucket without a database or a playback origin. Neither component uploads audio or private contribution evidence.

This infrastructure is experimental. Keep writes private to invited participants using their own authorized synthetic annotations. Follow the [community contribution and privacy policy, version 1](community-data.md). Publication of community data, public writes, and a public service launch require separate owner approval. The commands below are operator templates, not deployment instructions that have been executed.

## Upload

Build with Go 1.25 or later. Only `soundskip-upload` requires a separately installed AWS CLI v2 with `s3api put-object --if-none-match` and `--if-match` support. Static serving, the community service, mirrors, and Worker tests need no AWS CLI. The scratch Docker image includes the uploader binary but not AWS tooling; use an operator host or a separately prepared runtime with a writable temporary directory. The S3 adapter delegates authentication and signing to AWS tooling rather than adding an AWS SDK.

```sh
go build -o /tmp/soundskip-upload ./cmd/soundskip-upload
/tmp/soundskip-upload -help
```

The input is the distribution root produced by the snapshot publisher or a verified mirror. It must contain `current.json` and its complete `snapshots/{snapshot}/` directory. A flat directory of `{episodeKey}.json` files is not an upload input; generate a distribution snapshot first. No duplicate `v1/episodes/...` objects are needed.

Configure credentials with the AWS CLI credential chain, using a private profile or environment supplied by your secret manager. Do not put secrets in command flags, repository files, terminal transcripts, or shell history. Use a bucket-scoped credential with read and conditional-write access to only the selected prefix. The uploader requires no list, delete, or bucket-administration privileges.

After reviewing the bucket, endpoint, and input, an authorized operator can run:

```sh
/tmp/soundskip-upload \
  -dir /srv/soundskip/distribution \
  -bucket soundskip-distribution \
  -endpoint-url https://ACCOUNT_ID.r2.cloudflarestorage.com \
  -region auto \
  -prefix distribution \
  -confirm-upload
```

For AWS S3, omit `-endpoint-url` and choose the bucket's region. Other S3-compatible endpoints must use HTTPS; HTTP is accepted only for loopback testing. Prefixes contain slash-separated letters, digits, underscores, and hyphens, with no leading or trailing slash. Use the same prefix in the Worker. `-aws` selects an AWS CLI executable, and `-timeout` bounds each subprocess (default 60 seconds), with up to one additional second to close inherited output pipes. Credential-helper descendants are not managed as a process group and may require operator cleanup. No writes occur without `-confirm-upload`; its absence is an error, not a dry run.

The uploader captures a private temporary copy, checks metadata, bounds, byte sizes, and SHA-256 hashes, and rechecks the local pointer before any network writes. Use a trusted `soundskip-sync` producer or verified mirror: the uploader is not a standalone conformance checker for independently assembled trees. The producer remains responsible for full v1 document validation and the correctness of changes relative to the immediate parent. Uploads preserve every document byte, the complete manifest, and `changes.json`, including its deletion tombstones.

Immutable objects use conditional create. Existing objects must have identical bytes. The uploader uploads the complete selected snapshot before replacing `current.json`, using the prior pointer ETag as a conditional write, or conditional create for the first pointer. Older revisions and equal-revision forks fail. Unsupported conditional writes, an inaccessible remote pointer, corruption, or concurrent activation fail closed. A retry can reuse identical immutable objects after a partial failure. Inspect the remote revision before retrying a failed pointer activation.

Run one publication lineage per bucket prefix. Keep the input directory and its ancestors operator-controlled, and never modify immutable local snapshots. Source pointer updates may run concurrently through atomic rename; hostile filesystem mutation is outside the uploader's threat model. Avoid changing a snapshot's files while an upload is capturing it.

## Worker configuration

`deploy/cloudflare/worker.mjs` uses the `PUBLICATIONS` R2 binding. Start from `deploy/cloudflare/wrangler.example.toml`, select a private test bucket, and review every setting before using Wrangler. The Worker needs no S3 credentials: the R2 binding supplies bucket access. Keep the bucket's public-development URL disabled so callers cannot bypass the Worker policy.

Set `OBJECT_PREFIX` to the uploader's prefix, or leave it empty for bucket-root objects. The Worker keeps its HTTP paths at the root regardless of this storage prefix. `POINTER_TTL_SECONDS` accepts an integer from 0 to 30, defaults to 30, and fails closed on invalid values. Zero disables pointer reuse. Playback and `current.json` responses use `Cache-Control: no-store`; immutable artifact successes use `public, max-age=31536000, immutable`. Errors, including 404, are never negatively cached.

Pointer cache hits do not extend expiry. A request uses one pinned pointer, checks its age again before returning playback bytes, and fails if reads outlast the freshness window. Consequently a withdrawn skip can remain selectable for at most 30 seconds after the new pointer becomes consistently readable from R2, or the lower configured positive TTL. This bound concerns server selection, not network transit or a client that saves and reuses a prior response. Do not add Cloudflare cache-everything rules, stale-on-error policies, or downstream caches that override `no-store`. Provider inconsistency before R2 exposes the new pointer is outside this bound. The Worker never falls back to an expired pointer after an upstream error.

Each isolate keeps a playback LRU of at most 64 verified results and 4 MiB of document bytes total, shared across bucket bindings and prefixes. Entries are keyed by bucket binding identity, object prefix, snapshot ID, and episode key. Admission requires a hash- and size-verified, strictly validated manifest, a hash- and size-verified document, and a still-fresh pointer. Only document bytes and bounded lookup metadata are retained; an up-to-8-MiB manifest is read and parsed on a miss, then discarded. The cache never stores forwarded writes, errors, or missing coverage.

A hot playback lookup still pins the current pointer under its original TTL rules, but skips both manifest and document R2 reads. Results can survive pointer refresh when the snapshot and verified manifest size match. A new snapshot cannot select an old result, including after a withdrawal. Eviction returns the lookup to full validation; there is no unverified or stale-on-error fallback. Historical artifact routes retain their independent R2 reads and validation. Concurrent cold lookups may duplicate reads and transient manifest parsing; there is no in-flight request cache.

The playback cache is isolate-local and best-effort, with no shared-cache hit-rate or cross-isolate monotonic-state guarantee. A fresh isolate relies on the configured trusted bucket's current pointer; hashes detect corrupted bytes, not an authorized publisher's malicious rollback.

### Private write forwarding

Write forwarding defaults off. Only an explicitly trusted HTTPS origin in `WRITE_ORIGIN`, together with `ENABLE_WRITE_FORWARDING = "true"`, permits these POST paths:

```text
/v1/community/credentials
/v1/community/observations
/v1/community/votes
/v1/community/reports
```

The Worker never forwards moderation, administrator, arbitrary proxy, GET contribution, or unknown endpoints, even when enabled. It rejects query strings and ambiguous encoded paths. The trusted origin must enforce invitation, authentication, quotas, contributor authorization, and the private-alpha policy itself. This forwarding switch is not public-write approval or a replacement for access control. Put private access controls in front of any exposed write route.

Forwarding copies only JSON content type, caller authorization, and accept headers. It strips cookies, caller proxy headers, and unrelated headers; it injects no Worker secrets or origin credential. Redirects are not followed. Request and response sizes and I/O time are bounded. Responses are never cached, and origin response headers cannot publish cookies or redirect locations. The implementation emits no request, body, credential, or private-data logs; review platform-level request tracing separately.

## Distribution paths

The bucket keys are relative to the configured prefix:

```text
current.json
snapshots/{snapshot}/manifest.json
snapshots/{snapshot}/changes.json
snapshots/{snapshot}/documents/{episodeKey}.json
```

`episodeKey` is exactly 64 lowercase hexadecimal characters. `snapshot` is the decimal revision, a hyphen, and the 64-character lowercase manifest SHA-256 digest. The Worker exposes those same paths at its HTTP root, plus:

```text
GET /v1/episodes/{episodeKey}/segments
```

Playback resolves the active pointer and returns the selected snapshot document's original bytes. GET and HEAD support mirror artifact downloads; no bucket listing or query API exists. Missing coverage is 404. The default service's v0 behavior remains unchanged.

## Deletions and retention

A withdrawal disappears from the next snapshot's manifest and documents, and appears in `changes.json` as a tombstone. Activating that snapshot withdraws its playback path after the Worker's bounded pointer cache expires. The uploader never bulk-syncs a flat export, issues object deletions, or rewrites a historical snapshot. This avoids accidentally deleting an unrelated prefix or objects still in use by mirrors.

Historical immutable artifact URLs remain readable. A playback withdrawal is not an erasure promise. For urgent privacy erasure, stop delivery and coordinate object removal and cache purges with every operator and mirror; downloaded copies cannot be recalled. Do not publish sensitive data in the first place.

Retain all snapshots referenced by active or in-flight pointers. The provided uploader performs no garbage collection. Immutable HTTP caches can retain artifacts for a year; paused mirrors may need older generations or a full-current fallback. Keep historical objects unless a separately reviewed retention policy accounts for these consumers. Never use an S3 lifecycle rule that can delete the current snapshot or unexpired referenced artifacts.

Upload order alone does not establish global object-store visibility. If the selected pointer references an unavailable object, playback fails closed rather than serving an older skip. Mirrors must verify a complete generation before switching their own active pointer and keep their prior verified generation on errors.

## Offline checks

Requires Go and Node.js 24, without AWS CLI, Wrangler, or cloud credentials.

```sh
go test ./...
go vet ./...
node --test deploy/cloudflare/*.test.mjs
```

The Go tests exercise the uploader against an in-memory store and a subprocess-backed fake S3-compatible store, including snapshot ordering, tombstones, empty snapshots, conditional pointer races, immutable conflicts, rollback rejection, bounded reads, special-file rejection, inherited-pipe timeout handling, and sanitized command errors. They never contact a live bucket. Both Go and Worker tests also consume `internal/upload/testdata/sync-withdrawal`, generated by `soundskip-sync publish` from synthetic documents followed by a removal. The Worker tests use a fake R2 binding and check hot-read R2 counts, pointer refresh and withdrawals, namespace isolation, failed-validation retries, LRU entry and byte limits, and 8-MiB manifest handling. The required CI `check` job runs these Node tests alongside Go checks and Docker integration.

The AWS adapter requests a bounded byte range before reading a temporary download file. It trusts the configured S3 service and AWS tooling to honor that range; a noncompliant service can spool more data to disk before the adapter rejects its oversized response. Use an operator-controlled temporary volume with a disk quota when testing an unfamiliar endpoint.

Actual R2/S3 conditional-write interoperability, Wrangler deployment, Cloudflare cache behavior in production, and provider-specific IAM configuration require operator validation before use. No real deployment or live data collection forms part of these tests.
