# Experimental snapshots and mirrors

`soundskip-sync` publishes resolved v1 annotations, mirrors them without a database, and serves both playback documents and immutable distribution artifacts. Audio stays local. The existing `soundskip-server` v0 command is unchanged.

Keep the write service private to invited participants using their own authorized synthetic annotations. Follow the [community contribution and privacy policy, version 1](community-data.md). This experiment does not authorize a public launch, public evidence export, or a community data license grant. Never publish credentials, private feed URLs, contribution records, or audio through a snapshot.

## Commands

```sh
go build -o soundskip-sync ./cmd/soundskip-sync

# Read the community publisher's flat directory of resolved v1 KEY.json files.
./soundskip-sync publish -source ./resolved-v1 -root ./publication
./soundskip-sync serve -root ./publication -addr 127.0.0.1:8081

# Run once, or keep the last successful generation and repeat after each attempt.
./soundskip-sync mirror -upstream http://127.0.0.1:8081 -root ./mirror
./soundskip-sync mirror -upstream https://trusted.example/distribution \
  -root ./mirror -interval 1m -timeout 10m -attempts 3
./soundskip-sync serve -root ./mirror -addr 127.0.0.1:8082

# Synchronize and serve in one process (or one scratch container).
./soundskip-sync mirror -upstream https://trusted.example/distribution \
  -root ./mirror -interval 1m -timeout 30s -addr 127.0.0.1:8082

# A mirror is also a complete upstream for another independent host.
./soundskip-sync mirror -upstream http://127.0.0.1:8082 -root ./second-mirror
```

Commands print the active pointer as one JSON line after each successful publication or synchronization. A once-only mirror exits with an error on failure. Recurring mode reports errors to stderr, preserves the last active generation, and retries at the configured interval. Interrupt or SIGTERM stops the loop; the HTTP server allows a bounded graceful shutdown. The repeat interval must be between one second and 24 hours. A synchronization timeout must be between one millisecond and one hour; the default is ten minutes. Artifact attempts must be between one and five; the default is three.

Adding `mirror -addr ADDRESS` starts the HTTP listener alongside recurring
synchronization; it requires a nonzero `-interval`. Reads remain available from
the last verified snapshot while upstream requests are slow or unavailable,
including after restart. Before its first successful synchronization, playback
returns 404 for an absent snapshot or 503 for an unavailable root. Bind failures abort before synchronization begins.
Cancellation stops both activities, and a terminal HTTP or output-write error
stops the other activity. The default without `-addr` remains sync-only; the
separate `serve` command remains read-only. See the
[one-container Compose example](deploy.md#database-free-mirror).

The package accepts a `Validator func([]byte) (string, error)` and requires the returned episode key to match the manifest and source filename. The CLI uses `soundskip/server/internal/v1.Validate`, the community's strict publication profile, rather than generic wire validation. It requires ordered, nonoverlapping reference intervals and globally distinct anchor digests; some valid generic v1 responses are therefore not mirror inputs. See [v1 validation profiles](v1.md#wire-validation-and-publication-policy). Distribution does not maintain a second annotation validator. Tests can inject a validator, and a nil validator fails closed.

## Publication files and HTTP

Every publication root has one mutable pointer and self-contained immutable generations:

```text
current.json
snapshots/
  REVISION-MANIFEST_SHA256/
    manifest.json
    changes.json
    documents/
      EPISODE_KEY.json
```

Mirrors additionally store a local `upstream.json` binding. The HTTP handler never exposes it, lock files, staging files, or directory listings. Only GET and HEAD are supported:

| Path | Result |
| --- | --- |
| `/current.json` | Active pointer |
| `/snapshots/{snapshot}/manifest.json` | Complete generation inventory |
| `/snapshots/{snapshot}/changes.json` | Direct-parent upserts and deletion tombstones |
| `/snapshots/{snapshot}/documents/{episodeKey}.json` | Original resolved v1 bytes |
| `/v1/episodes/{episodeKey}/segments` | Original resolved v1 bytes from one pinned active pointer |

All paths are relative to the upstream base URL, which may include a prefix. A removed or unknown playback key returns 404. Exact paths prevent traversal and directory access. The local root must belong to the service account and must not be writable by untrusted users. Regular files and directories are required; symlinks and special files are rejected. Filesystem confinement is not protection against an attacker who can change the service's own root or mounts.

Metadata contains exact camelCase names, rejects unknown/duplicate names and trailing JSON, and uses `format: "soundskip-distribution-v1"`. Checksums cover exact bytes, including whitespace and final newlines. SHA-256 values and episode keys are 64 lowercase hexadecimal characters. Revisions are integers from 1 through 9007199254740991. Snapshot IDs are canonical decimal revision, `-`, and the manifest digest.

Pointer:

```json
{"format":"soundskip-distribution-v1","revision":1,"snapshot":"1-MANIFEST_SHA256","manifestSha256":"MANIFEST_SHA256","manifestSize":1234}
```

Manifest:

```json
{"format":"soundskip-distribution-v1","revision":1,"parent":"","entries":[{"episodeKey":"EPISODE_KEY","sha256":"DOCUMENT_SHA256","size":123}],"changesSha256":"CHANGES_SHA256","changesSize":123}
```

Changes:

```json
{"format":"soundskip-distribution-v1","revision":1,"parent":"","upserts":[{"episodeKey":"EPISODE_KEY","sha256":"DOCUMENT_SHA256","size":123}],"deletes":[]}
```

These examples use placeholders rather than valid digests. `parent` is empty for the initial generation and identifies the immediately preceding snapshot otherwise. Entries and upserts are strictly sorted by episode key; deletes are strictly sorted keys. Arrays are present even when empty. Duplicate entries and overlapping upserts/deletes are invalid. Upserts are exactly new or changed entries; deletes are exactly keys absent from the next inventory.

Hard caps apply before allocation or download:

| Resource | Limit |
| --- | --- |
| Document | 1 MiB |
| Metadata artifact | 8 MiB |
| Inventory/upserts/tombstones | 10,000 entries per list |
| Total document bytes per snapshot | 256 MiB |
| Retained complete generations per root | 16 |
| Requests per artifact | At most five, default three |
| One HTTP request | At most 15 seconds |
| Default HTTP response headers | 16 KiB |
| Concurrent artifact-handler requests | 8 |
| One synchronization | At most one hour, default ten minutes |

The implementation holds a bounded complete generation in memory before installation. Allow additional memory for JSON decoding and staging buffers. Downloads are sequential; there are at most three metadata requests plus one per document before retries. There is no archive extraction, upstream-provided URL, recursive change-chain replay, or unbounded worker pool.

## Consistency and activation

The publisher captures a sorted flat directory, validates every document, and verifies the captured names and bytes before committing. An unchanged inventory keeps the existing revision; it does not consume a retention slot. Cooperating writers must hold the source directory's `.soundskip-publish.lock` directory lock while changing resolved files, including removals. The publisher holds the same lock during capture, so the source directory must be writable by the snapshot process. The lock is created with mode 0700, and each owner defers removal on both success and error. Capture ignores only this control entry. Without this shared transaction boundary, a writer can expose mixed logical revisions; per-file atomic rename alone cannot make a multi-file update transactional.

Online capture is the default: `publish` retries a busy source directory lock every 100 milliseconds for up to 30 seconds. Set `-source-lock-wait 0..5m` to change that budget; zero fails immediately. Interrupt or SIGTERM cancels the wait. Only source directory contention is retryable: root-lock contention, non-directory source lock markers, permissions, validation errors, and changing source data fail without retry. A timeout or cancellation preserves the active snapshot and the other writer's lock. The library's `Publish` remains single-attempt; `PublishContext` accepts a cancellation context and explicit source-lock wait. The budget covers lock acquisition, not the subsequent capture and installation.

Schedule repeated captures to include new changes and withdrawals; unchanged data retains its revision. Never auto-remove a presumed stale lock. After a crash, stop all source writers and capture jobs, confirm no owner remains, and only then remove an abandoned `.soundskip-publish.lock` directory manually. Restart writers after recovery; ordinary online capture requires no shutdown.

On Linux and macOS, publishers and mirrors serialize changes with a nonblocking OS advisory lock on the open output-root directory. Closing the directory releases ownership after success, error, or graceful cancellation; process death, including SIGKILL, also releases it. Restarting a mirror on the same volume can therefore resume synchronization and receive withdrawals without clearing a lock. The filesystem must support advisory directory locks; acquisition errors fail the synchronization attempt rather than falling back to an unprotected write. Keep the root directory in place while any process uses it.

An existing legacy output-root `.lock` entry still blocks acquisition, regardless of its type. Nothing deletes it automatically. Stop all old writers before upgrading, inspect any legacy marker, and remove it manually only after confirming no owner remains. Do not mix legacy and advisory-lock writers on one root. Platforms other than Linux and macOS retain the exclusive `.lock` directory protocol, which needs the same manual recovery after a crash. This output-root lock is separate from the source directory's `.soundskip-publish.lock`; the source protocol and its manual crash recovery remain unchanged.

A publisher refuses a mirror-bound root. A mirror binds a fresh root to one canonical configured upstream URL before using any cursor. Switching origins requires a fresh root; equal revision with different content and revision rollback both fail closed. Independent hosts can mirror the same service without sharing local state.

A complete generation is written to a private staging directory, synced, and renamed into `snapshots/`. Only then is `current.json` replaced atomically. A reader pins one pointer and reads immutable files beneath it. Failed staging is removed. A crash can leave an ignored staging directory or pointer temporary file; these require manual inspection. Stop all writers before removing confirmed unused staging or control entries. Do not remove the active generation.

For the immediately following revision, the parent must match the pinned snapshot even if local generation files are unavailable. A different parent is a history conflict, and the mirror rejects it without changing its active pointer. With usable local metadata, a direct-parent update also verifies that changes exactly match the old and new inventories. It reuses unchanged local documents only after checking their sizes, digests, and annotation validation. Tombstones disappear from the new generation rather than deleting files out of a live generation. If the mirror genuinely skipped revisions or local metadata is unusable, it downloads the complete current snapshot instead of replaying a chain. A corrupt local reused document is fetched again. The complete inventory determines activation. An already existing target generation is verified rather than overwritten; if that immutable target itself is corrupt or incomplete, stop serving it and recover it manually or rebuild into a fresh mirror root.

Managed roots can publish and mirror beyond 16 lifetime revisions while retaining up to 16 complete generations (at most 4.25 GiB of managed generation data, plus one bounded staging generation). Before installing a new generation at that limit, the writer removes the oldest eligible history. The active generation and the four most recent recorded historical generations are always protected. Each candidate must have a locally recorded former active pointer, valid metadata and checksums, and exactly the files in its inventory. Pruning removes only those verified paths, never a directory recursively. A local `.retention.json` file records observed active pointers under the root lock; the HTTP handler does not expose it.

Unknown generations, incomplete or corrupt generations, unexpected files, symlinks, and generations installed but never observed as active remain untouched. Snapshot entries consume generation slots: if no safe candidate remains, installation fails without changing the active pointer. Interrupted staging directories outside `snapshots/` also require manual inspection and consume disk beyond the managed-generation bound. Existing roots without retention records begin recording their current pointer but do not adopt unknown historical directories. At capacity, stop writers, inspect those directories, and prune only confirmed unused history manually, or rebuild in a fresh root. Installing a new generation into a root with more than 16 snapshot entries fails before automatic pruning; inspect it offline rather than expecting the next update to repair it. Keep the retention file with the volume; deleting it loses permission to prune previously recorded history.

Retention counts generations, not elapsed time. A reader or cache holding an old pointer can receive 404 after pruning and must retry from `/current.json`; mirrors recover through the latest full snapshot. A failed installation can already have pruned eligible old history, but leaves the active generation intact. For manual pruning, stop writers and readers and account for cache retention. Deleting or modifying the current generation is an operator error.

## Edge storage and untrusted upstreams

Upload the complete selected snapshot directory and preserve bytes, then publish its pointer. **Upload order does not guarantee visibility order.** A pointer may become visible before its objects at an independent host, CDN, or object store. Mirrors retry missing, truncated, or corrupt artifacts boundedly and retain the previous active pointer until the whole generation verifies. A failed run can succeed on the next interval. Never overwrite files under an existing snapshot ID.

An edge must retain the active directory and expose the same artifact routes to support independent mirrors. For atomic playback, resolve the pointer and immutable document path. An optional flat export at `v1/episodes/{key}/segments` must propagate deletions, but does not replace the snapshot contract or provide atomic multi-file visibility.

Hashes detect corruption; they do not authenticate a publisher. Configure a trusted HTTPS base URL. HTTP is available for local testing. Mirror requests carry no cookie jar, follow no redirects, request identity encoding, and accept no upstream-selected file paths or hosts. The default transport uses no environment proxy. Credentials, query strings, fragments, and escaped or noncanonical base paths are rejected. Retryable status codes include 404/410, 429, and server errors; permanent HTTP errors fail immediately. Retry counts and total deadlines bound an upstream that never becomes consistent.
