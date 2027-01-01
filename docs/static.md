# Static v0 server

`soundskip-server -dir DIRECTORY` loads v0 annotation files at startup and serves
an in-memory snapshot. It has no database, write API, audio upload, or hot reload.
The [quick start](../README.md#quick-start) and [Docker command](deploy.md#static-v0-server)
use the synthetic `examples/demo.json` fixture.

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
The default address is `127.0.0.1:8080`. There is no authentication or TLS;
keep it on a trusted local network.

Tests cover the shared fixture and its deterministic PCM digests, validation
failures, startup errors, HTTP responses, path rejection, symlink rejection,
size limits, and concurrent reads from a snapshot after its source is removed.
