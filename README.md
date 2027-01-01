# Soundskip server

Soundskip annotation reads and an invited PostgreSQL-backed contribution service. Audio stays local.

This is the first end-to-end experiment, not a stable v1. It serves metadata for
an unchanged-PCM anchor-matching experiment; it does not process audio or decide
whether a listener should skip an ad.

## Quick start

Requires Go 1.24 or later and curl. From this repository:

```sh
go run ./cmd/soundskip-server -dir examples -addr 127.0.0.1:8080
```

In another terminal:

```sh
curl --fail http://127.0.0.1:8080/v0/episodes/demo/segments
```

Expect HTTP 200 with `Content-Type: application/json` and the document in
[examples/demo.json](examples/demo.json). Stop the server with Ctrl-C.

## Docker

Requires Docker Engine running Linux containers. Build and run locally; no
registry account is needed:

```sh
docker build --tag soundskip-server:local .
docker run --rm --name soundskip-server \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  --publish 127.0.0.1:8080:8080 \
  --mount "type=bind,src=$PWD/examples,dst=/annotations,readonly" \
  soundskip-server:local
```

Use the quick-start curl command in another terminal. Stop with
`docker stop soundskip-server`.

The scratch image contains `soundskip-server`, `soundskip-community`,
`soundskip-ctl`, `soundskip-sync`, and CA certificates for outbound HTTPS.
All commands run as UID/GID `65532:65532`. It listens on `:8080` inside the container; the command publishes
only to host loopback. The image contains no annotations. Replace
`$PWD/examples` with an existing absolute directory whose files are readable
by that UID and whose directories are searchable. Keep the bind mount
read-only. Restart the container after changing annotations.

The final image has no shell or health-check utility. For a database-free,
one-container mirror or a standalone private community service with PostgreSQL,
use the [homelab deployment examples](docs/deploy.md). CI checks both examples
with synthetic metadata and a local upstream, alongside the static v0 smoke.

## API

The [Soundskip protocol](https://github.com/soundskip/protocol) is the source of
truth for wire formats, validation rules, and conformance fixtures.

`GET /v0/episodes/{episodeKey}/segments` returns the complete annotation document.
The caller supplies the episode key; the server does not derive keys from URLs
or GUIDs. Use the literal key in the path; percent-escaped keys are rejected.
Query parameters are ignored.

Unknown valid keys return 404. Malformed keys on the endpoint return 400.
Other methods on a valid endpoint return 405 with `Allow: GET`, including HEAD
and OPTIONS. Other routes return 404; there are no redirects or upload routes.

## Annotation files

`-dir` is required. At startup, the server loads only top-level, lowercase `.json`
files from that directory, indexes them by their document's `episodeKey`, and
keeps an in-memory snapshot. Filenames need not match keys. Other files and
ordinary subdirectories are ignored. An empty directory is allowed.

Any invalid annotation, duplicate episode key, `.json` symlink or non-regular
file, read failure, or file larger than 1 MiB aborts startup before listening.
Requests never read files. Restart after changing annotations. Use a trusted
configuration directory; total snapshot size is not capped.

## Limitations

The server validates annotation syntax, not correspondence to audio. It does
not resolve anchors, enforce segment ordering across an array, or verify matches.

The static server defaults to `127.0.0.1:8080` and has no authentication or TLS;
keep it on a trusted local network. It has no audio upload or hot reload.

## Private community alpha

The separate `soundskip-community` command accepts invited pseudonymous
contributions in PostgreSQL and atomically publishes conservative v1 metadata.
`soundskip-ctl` provides identity derivation, submission, retrieval, voting, and
reporting. Writes require explicit `-enable-writes`; public reads need no database.
Use only invited, authorized synthetic annotations. Public contribution and
evidence export are outside this alpha.

See [community setup, API, trust policy, and recovery](docs/community.md).
The existing `soundskip-server -dir` mode and v0 responses remain unchanged.

## Checks

```sh
gofmt -w cmd internal
go vet ./...
go test ./...
```

Tests cover the shared fixture and its deterministic PCM digests, validation
failures, startup errors, HTTP responses, path rejection, symlink rejection,
size limits, and concurrent reads from a snapshot after its source is removed.

## License

Licensed under the GNU Affero General Public License, version 3 only
(`AGPL-3.0-only`). See [LICENSE](LICENSE).
