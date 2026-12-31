# Soundskip server

Read-only HTTP API for local Soundskip annotation files, using only the Go standard library.

This is the first end-to-end experiment, not a stable v1. It serves metadata for
an unchanged-PCM anchor-matching experiment; it does not process audio or decide
whether a listener should skip an ad.

## Quick start

Requires Go 1.24 or later and curl. On Nix, obtain Go without changing the system:

```sh
GO_ROOT=$(nix-build '<nixpkgs>' -A go --no-out-link)
export PATH="$GO_ROOT/bin:$PATH"
```

From this repository:

```sh
export CGO_ENABLED=0
go run ./cmd/soundskip-server -dir examples -addr 127.0.0.1:8080
```

In another terminal:

```sh
curl --fail http://127.0.0.1:8080/v0/episodes/demo/segments
```

Response: HTTP 200, `Content-Type: application/json`, and:

```json
{"version":0,"episodeKey":"demo","segments":[{"category":"sponsor","startMs":2000,"endMs":4000,"algorithm":"pcm8k-sha256-v0","before":"a31491cb4a5beaed1e1b4d985784e1a5280ad8fa4164786a18464deb72222ff3","after":"92c22cbe4fee89b53a3c93fa9690b334e7637d5ff693f7db54e5e791b5d21546"}]}
```

`CGO_ENABLED=0` avoids needing a C compiler. Stop the server with Ctrl-C.
The quick start was tested on Linux arm64 with Go 1.27.4 obtained through Nix.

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

The image contains only the static server binary and runs as UID/GID
`65532:65532`. It listens on `:8080` inside the container; the command publishes
only to host loopback. The image contains no annotations. Replace
`$PWD/examples` with an existing absolute directory whose files are readable
by that UID and whose directories are searchable. Keep the bind mount
read-only. Restart the container after changing annotations.

The builder pins Go 1.27.5 and an official multi-platform image digest;
Dependabot checks Docker updates weekly. The final image has no shell or
health-check utility. CI builds the image and checks the demo response over
HTTP from the host.

## API

`GET /v0/episodes/{episodeKey}/segments` returns the complete annotation document.
The caller supplies an opaque ASCII key matching `[a-z0-9][a-z0-9_-]{0,63}`;
the server does not derive keys from URLs or GUIDs. Use the literal key in the
path; percent-escaped keys are rejected. Query parameters are ignored.

Unknown valid keys return 404. Malformed keys on the endpoint return 400.
Other methods on a valid endpoint return 405 with `Allow: GET`, including HEAD
and OPTIONS. Other routes return 404; there are no redirects or upload routes.

## Annotation files

`-dir` is required. At startup, the server loads only top-level, lowercase `.json`
files from that directory, indexes them by their document's `episodeKey`, and
keeps an in-memory snapshot. Filenames need not match keys. Other files and
ordinary subdirectories are ignored. An empty directory is allowed.

Every annotation must be UTF-8 JSON with exactly the fields shown in the demo.
Duplicate, unknown, missing, and differently cased field names are rejected.
`version` must be integer 0; `segments` must be an array and may be empty.
Each segment requires category `sponsor`, algorithm `pcm8k-sha256-v0`, and lowercase
64-hex `before` and `after` digests. Times must be decimal integers without
fractions or exponents, multiples of 10, and at most 86400000 ms, with
`startMs >= 1000` and `endMs > startMs`.

Any invalid annotation, duplicate episode key, `.json` symlink or non-regular
file, read failure, or file larger than 1 MiB aborts startup before listening.
Requests never read files. Restart after changing annotations. Use a trusted
configuration directory; total snapshot size is not capped.

## Limitations

The digests describe one second (8000 signed 16-bit little-endian mono samples
at 8 kHz) immediately before and after a reference `[startMs,endMs)` interval.
The server checks their syntax, not their correspondence to audio. It does not
resolve anchors, enforce segment ordering across an array, or verify matches.
The experiment requires unique exact matches on a 10 ms grid and is not intended
for transcoded audio or a production skip policy.

The default address is `127.0.0.1:8080`. There is no authentication or TLS; keep
this experiment on a trusted local network. It has no database, write API,
audio upload or hot reload.

## Checks

```sh
gofmt -w cmd internal
go vet ./...
go test ./...
```

Tests cover the shared fixture and its deterministic PCM digests, validation
failures, startup errors, HTTP responses, path rejection, symlink rejection,
size limits, and concurrent reads from a snapshot after its source is removed.
