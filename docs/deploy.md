# Homelab deployment

Build from this repository with Docker Engine (Linux containers) and Docker
Compose v2. No hosted database, object store, or account is required. The
[snapshot protocol](sync.md) uses an optional trusted upstream; the
[private community service](community.md) uses its own PostgreSQL container.

Use only invited participants and authorized synthetic annotations under the
[community contribution and privacy policy, version 1](community-data.md).
Public intake still requires explicit opt-in, defined retention/deletion
schedules, and a contribution rights decision. Do not enable public writes,
launch a public service, or export private evidence.

## Static v0 server

Build and run the synthetic v0 example locally; no registry account is needed:

```sh
docker build --tag soundskip-server:local .
docker run --rm --name soundskip-server \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  --publish 127.0.0.1:8080:8080 \
  --mount "type=bind,src=$PWD/examples,dst=/annotations,readonly" \
  soundskip-server:local
```

Run the [quick-start curl command](../README.md#quick-start) in another terminal;
stop with `docker stop soundskip-server`. Replace `$PWD/examples` with an existing
absolute directory whose files are readable by UID `65532` and whose directories
are searchable. Keep this bind mount read-only. The image has no annotations;
restart after changing the files. See [static v0 behavior](static.md).

The scratch image contains `soundskip-server`, `soundskip-community`,
`soundskip-ctl`, `soundskip-sync`, `soundskip-upload`, and CA certificates for
outbound HTTPS. It has no shell or health-check utility. Only `soundskip-upload`
requires a separately installed AWS CLI v2; the scratch image does not include
it. Run uploads on an operator host with AWS tooling and a private writable
temporary directory, or supply an appropriate separate runtime. Static serving,
community publication, and mirroring need no AWS CLI or cloud account.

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
no host port and uses only an internal Docker network. The community service
also joins a regular bridge network so Docker can publish its loopback HTTP
port; an internal-only network does not support that publication. Writes stay
disabled until you explicitly opt in.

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

Starting without writes serves existing files only; it does not connect to or
migrate PostgreSQL, run publication recovery, or drain pending publication jobs.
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
again to disable the write API and publisher. See
[offline reconciliation](community.md#offline-reconciliation-after-restore)
after a database restore; ordinary startup recovery cannot remove orphan files.

Capture a distribution snapshot while the community service stays online:

```sh
docker compose -f compose.community.yaml run --rm --no-deps \
  --entrypoint /soundskip-sync community publish \
  -source /data/resolved -root /data/distribution
```

Capture waits up to 30 seconds for the community publisher's source lock. Use
`-source-lock-wait 1m` for longer contention, up to five minutes, or `0` to fail
immediately. Interrupt or SIGTERM cancels the wait. Other failures, including a
busy distribution-root lock, fail immediately; inspect the error and retry on the
next scheduled run. Capture never removes another writer's lock. After a crash,
follow [source and legacy lock recovery](sync.md#consistency-and-activation);
stop all source writers before removing a confirmed abandoned source lock.

This command captures once. Schedule it every minute with cron or a systemd
oneshot service and timer to include later changes and withdrawals. Run one job
per distribution root as the volume's service account. A host-installed binary
can use a crontab entry like this, with paths adjusted to its writable volumes:

```cron
* * * * * /usr/local/bin/soundskip-sync publish -source /srv/soundskip/resolved -root /srv/soundskip/distribution -source-lock-wait 30s
```

For Compose, schedule the command above from a private wrapper that sets the same
credential-file environment variables and repository working directory. Keep
cron mail or service logs enabled and alert on repeated failures. Avoid overlapping
jobs; a busy root fails rather than bypassing the active capture. Unchanged data
keeps the current revision. A first capture activates a snapshot; ongoing changes
require repeated capture and mirror synchronization. `changes.json` describes a
captured revision, not a live replication feed.

The community volume stores flat documents at `/data/resolved` and snapshots at
`/data/distribution`; the mirror example uses a separate volume and
`/data/mirror`. The community HTTP listener exposes flat playback reads, not
snapshot artifact routes. Run `soundskip-sync serve -root /data/distribution`
with the community volume mounted read-only in a separate container to offer
that root to mirrors, or use the [optional uploader and Worker](edge.md).
Serving or mirroring is optional; see [distribution serving](sync.md).
Playback reads use published files without querying PostgreSQL.

## Storage and operations

The application image runs all commands as UID/GID `65532:65532`, with a
read-only root filesystem, dropped capabilities, and no shell. Docker initializes
new named volumes from the image's owned `/data` directory; no root init
container or world-writable mount is needed. Existing volumes retain ownership.
For bind mounts, create a dedicated directory owned by `65532:65532` with mode
0700 before starting. Never solve permission failures with `chmod 777`.
Keep the static v0 annotation bind mount read-only; its
[static v0 Docker command](#static-v0-server) remains available.

Use `docker compose -f FILE logs` and `docker compose -f FILE down` to inspect
and stop either example. `down` preserves named volumes; `down --volumes`
destroys them. Back up PostgreSQL privately and preserve mirror state for
offline reads. Keep one writer per publication root. Password changes require
a coordinated database role change; editing the initial secret does not rotate
an existing PostgreSQL volume.

CI's required `check` job runs actionlint and Node.js Worker tests, validates
both Compose files, runs Go race tests with an isolated PostgreSQL container,
builds and runs the scratch image, and checks static v0 reads, synthetic community
publication captured while the service stays online, playback through a local
mirror, and an offline mirror restart. Its container
IP and bridge-network checks require a Linux Docker Engine on the runner;
Docker Desktop host networking is not assumed. Require this job to pass before
merge; non-container tests do not establish that the deployment examples work.
