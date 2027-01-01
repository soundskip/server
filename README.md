# Soundskip server

Soundskip serves annotation metadata and accepts invited contributions. Audio stays local.

The experimental v1 service stores private evidence in PostgreSQL and publishes
resolved files for database-free playback and mirrors. It does not process audio
or decide whether a listener should skip an ad. The static v0 server remains
unchanged. Public writes and community-data publication are not approved; use
only invited participants' own authorized synthetic annotations.

## Quick start

Requires Go 1.25 or later and curl. From this repository:

```sh
go run ./cmd/soundskip-server -dir examples -addr 127.0.0.1:8080
```

In another terminal:

```sh
curl --fail http://127.0.0.1:8080/v0/episodes/demo/segments
```

Expect HTTP 200 with `Content-Type: application/json` and the document in
[examples/demo.json](examples/demo.json). Stop the server with Ctrl-C.

## Documentation

- [v1 clients, identity, and validation profiles](docs/v1.md); the
  [SDK](https://github.com/soundskip/sdk) performs local audio matching.
- [Private community setup, contributor commands, and recovery](docs/community.md).
- [Community contribution and privacy policy, version 1](docs/community-data.md):
  governing data boundaries and opt-in requirements; public intake remains
  unapproved and contribution rights remain undecided.
- [Snapshot publishing, database-free mirrors, and retention](docs/sync.md).
- [Docker and private homelab deployment](docs/deploy.md), including the
  [static v0 Docker command](docs/deploy.md#static-v0-server).
- [Optional S3/R2 upload and Cloudflare Worker](docs/edge.md).
- [Static v0 API, annotation files, and limitations](docs/static.md).

The [protocol](https://github.com/soundskip/protocol) defines the wire contract.
All v1 components remain experimental. No audio upload is supported.

## Checks

Requires Go and Node.js 24. PostgreSQL enables the optional database tests; use
a disposable private database as described in [community checks](docs/community.md#checks).

```sh
go vet ./...
go test ./...
node --test deploy/cloudflare/*.test.mjs
```

The required CI `check` job also checks Go formatting and workflow syntax with
[actionlint](https://github.com/rhysd/actionlint), runs race tests against isolated
PostgreSQL, and exercises Docker publication and offline mirror reads.

## License

Licensed under the GNU Affero General Public License, version 3 only
(`AGPL-3.0-only`). See [LICENSE](LICENSE).
