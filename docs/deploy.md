# Homelab deployment

Build from this repository with Docker Engine (Linux containers) and Docker
Compose v2. No hosted database, object store, or account is required. The
[snapshot protocol](sync.md) uses an optional trusted upstream; the
[private community service](community.md) uses its own PostgreSQL container.

Use only invited participants and authorized synthetic annotations. Consent,
retention, and community data licensing remain unresolved. Do not enable public
writes, launch a public service, or export private evidence.

## Database-free mirror

`compose.yaml` runs synchronization and playback reads in one nonroot
container with one named volume:

```sh
export SOUNDSKIP_UPSTREAM=https://your-trusted-host.example/distribution
docker compose -f compose.yaml config --quiet
docker compose -f compose.yaml up -d --build
curl --fail http://127.0.0.1:8080/current.json
```

Set the URL to an existing Soundskip distribution root, not a community API or
an audio feed. HTTP supports a local upstream on a trusted private network;
use HTTPS across untrusted networks. The image includes CA certificates.
No default upstream is configured. An empty mirror returns unavailable until
its first verified snapshot; later failures preserve the last active snapshot,
including after restart. Synchronization repeats every minute with a 30-second
attempt timeout. See [sync commands and recovery](sync.md) for limits and stale
lock handling.

The example publishes HTTP only on host loopback. Use an existing trusted HTTPS
reverse proxy for remote access; restrict access to your invited group.
The mirror has no database or contribution credentials.

## Standalone private community

`compose.community.yaml` is independent of the mirror example. PostgreSQL has
no host port and uses an internal Docker network. Writes stay disabled until
you explicitly opt in.

Create private credentials outside the checkout. This setup command requires
Python 3 and generates a fresh password; it refuses to overwrite existing files:

```sh
python3 - <<'PY'
import os
import pathlib
import secrets

root = pathlib.Path.home() / '.config' / 'soundskip'
root.mkdir(mode=0o700, parents=True, exist_ok=True)
root.chmod(0o700)
password = secrets.token_hex(32)
files = {
    'postgres_password': password + '\n',
    'community.env': f'SOUNDSKIP_DATABASE_URL=postgres://soundskip:{password}@postgres:5432/soundskip?sslmode=disable\n',
}
for name, data in files.items():
    with open(root / name, 'x', opener=lambda path, flags: os.open(path, flags, 0o600)) as target:
        target.write(data)
PY
export SOUNDSKIP_POSTGRES_PASSWORD_FILE="$HOME/.config/soundskip/postgres_password"
export SOUNDSKIP_COMMUNITY_ENV_FILE="$HOME/.config/soundskip/community.env"
docker compose -f compose.community.yaml config --quiet
docker compose -f compose.community.yaml up -d --build --wait --wait-timeout 60
```

The DSN uses plaintext only within the isolated, same-host database network.
The database stores private evidence; never attach untrusted containers to that
network. The env file becomes the community process environment, visible to
Docker administrators. PostgreSQL reads its password from a Compose secret.
Keep both files, Docker access, database backups, and admin outputs private.
Avoid bare `docker compose config` or `docker inspect` in shared logs because
they can disclose the DSN. Never put secrets in command arguments or commit them.

For invited synthetic testing, enable writes and provision locally:

```sh
export SOUNDSKIP_ENABLE_WRITES=true
docker compose -f compose.community.yaml up -d --no-build
# Store these private outputs securely; do not paste them into logs or issues.
docker compose -f compose.community.yaml exec -T community /soundskip-community -admin bootstrap
docker compose -f compose.community.yaml exec -T community /soundskip-community -admin invite
```

The API listens at `http://127.0.0.1:8081`. Follow the
[credential, trust, and contribution instructions](community.md) for the
remaining steps. For example, run `/soundskip-ctl` via
`docker compose -f compose.community.yaml exec -T community`; it can contact
the API on container loopback. Use a trusted HTTPS reverse proxy and restrict
admission before remote use. Unset `SOUNDSKIP_ENABLE_WRITES` and run `up -d`
again to disable the write API.

The community service publishes flat resolved v1 files. To produce a distribution
snapshot from the same volume:

```sh
docker compose -f compose.community.yaml run --rm --no-deps \
  --entrypoint /soundskip-sync community publish \
  -source /data/resolved -root /data/distribution
```

Serving or mirroring that snapshot is optional; see [distribution serving](sync.md).
Playback reads use published files without querying PostgreSQL.

## Storage and operations

The application image runs all commands as UID/GID `65532:65532`, with a
read-only root filesystem, dropped capabilities, and no shell. Docker initializes
new named volumes from the image's owned `/data` directory; no root init
container or world-writable mount is needed. Existing volumes retain ownership.
For bind mounts, create a dedicated directory owned by `65532:65532` with mode
0700 before starting. Never solve permission failures with `chmod 777`.
Keep the static v0 annotation bind mount read-only; its
[original Docker command](../README.md#docker) remains available.

Use `docker compose -f FILE logs` and `docker compose -f FILE down` to inspect
and stop either example. `down` preserves named volumes; `down --volumes`
destroys them. Back up PostgreSQL privately and preserve mirror state for
offline reads. Keep one writer per publication root. Password changes require
a coordinated database role change; editing the initial secret does not rotate
an existing PostgreSQL volume.

CI's required `check` job validates both Compose files, runs the Go tests with
an isolated PostgreSQL container, builds and runs the scratch image, preserves
the static v0 smoke, and checks synthetic community publication through a local
mirror and an offline mirror restart. Docker is unavailable in the local
development environment; these container commands must be verified on a Docker
runner before merge.
