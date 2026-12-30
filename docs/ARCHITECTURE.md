# Rehearse Architecture

Rehearse solves two chronic self-hosting and homelab failure modes with a single mechanism:

1. **Untested backups** — Tools like Restic and Borg verify repository checksums, not whether a stack actually boots from its restored data.
2. **Risky image upgrades** — Blind updaters pull new tags straight into live containers, where a broken database migration or config change takes production down.

Rehearse treats both as the same operation: **restore a consistent snapshot into a disposable, strictly isolated Docker Compose environment and prove the services start healthy.**

## High-Level Flow

```text
[Live Compose Stack] --> discover --> adapters (SQLite VACUUM INTO / pg_dump / mysqldump)
                                              |
                                              v
                                   rehearse-manifest.json (SHA-256)
                                              |
                                              v
                                   Store (Restic CLI or LocalDir)
                                              |
                          +-------------------+-------------------+
                          |                                       |
                          v                                       v
                  rehearse verify                         rehearse upgrade
          (restore -> verify SHA-256 ->           (restore -> verify SHA-256 ->
           isolate Compose -> boot ->              swap candidate --image tags ->
           probes -> guaranteed teardown)          isolate -> boot -> probes -> teardown)
                          |                                       |
                          v                                       v
                .rehearse/state.json                  only if PASS && --apply:
                  (rehearse status)                   update live Compose + up -d
```

## Design Decisions

### Why Restic (Plus a Local Store) Instead of a New Backup Format
Encryption, deduplication, compression, retention policies, and S3/B2/SFTP backends are solved problems. Rehearse delegates storage through a minimal `store.Store` interface:

- **ResticStore** (`internal/store/restic.go`): wraps the `restic` CLI with `RESTIC_REPOSITORY` and `RESTIC_PASSWORD` / `RESTIC_PASSWORD_FILE`, tagging snapshots with `rehearse` and `stack:<name>`.
- **LocalStore** (`internal/store/local.go`): zero-dependency filesystem snapshot store for local development, CI, and single-host testing.

### Pure-Go Static Binary
Rehearse builds with `CGO_ENABLED=0` using `gopkg.in/yaml.v3` and `modernc.org/sqlite` (pure-Go SQLite). No system `libsqlite3` or CGO toolchain is required on the target Linux host.

## Isolation Guarantees & Threat Model

Booting a restored copy of a production stack on the same host is dangerous if the restored containers can bind live ports, collide with live container names, reach external networks (e.g., webhooks, SMTP, payment APIs), or mount live host directories.

Docker Compose override files merge `ports:` lists instead of clearing them, so Rehearse does **not** rely on partial overrides. Instead, `internal/isolate` generates a standalone sanitized `compose.rehearse.yaml` and runs `isolate.Validate` before `docker compose up` is ever invoked:

1. **Zero host port bindings**: all `ports` and `network_mode` directives are stripped.
2. **Internal-only networking**: all external and custom networks are removed and replaced with a single bridge network configured with `internal: true` (no default route to the internet or LAN).
3. **Zero container name collisions**: `container_name` is stripped and every rehearsal runs under a unique project name (`rehearse-verify-<id>`).
4. **Zero live data mounts**: every bind mount and named volume is remapped to its restored copy inside the ephemeral temp workspace; `isolate.Validate` rejects any volume source that escapes the restored directory or points inside the live stack directory.
5. **No lingering restarts**: `restart` is forced to `"no"`.
6. **Guaranteed teardown**: `docker compose -p <project> down -v --remove-orphans` and workspace deletion execute in a `defer` block with a dedicated teardown timeout context, even when probes fail or `SIGINT`/`SIGTERM` is received.

## Adapter Lifecycle

`internal/discover` inspects Compose services and bind-mounted host paths to auto-detect stateful components:

- **SQLite** (`internal/adapter`): detects `.db`/`.sqlite`/`.sqlite3` files and `SQLite format 3\x00` magic headers. Uses `VACUUM INTO` for a transactionally consistent hot snapshot (WAL-safe) and runs `PRAGMA integrity_check` during restore verification.
- **PostgreSQL**: runs `docker compose exec -T <svc> pg_dump` (or `pg_dumpall`) into `adapters/<svc>-postgres.sql`.
- **MySQL / MariaDB**: runs `mysqldump` or `mariadb-dump --single-transaction` into `adapters/<svc>-mysql.sql`.
- **ZFS / Btrfs detection**: checks host filesystem type via `stat -f -c %T` and records it in `rehearse-manifest.json`.

Every staged bundle is hashed into `rehearse-manifest.json` (SHA-256 + byte size per file). On restore, `manifest.Verify` validates every file and rejects path traversal before anything boots.

## Upgrade-Gating Flow

`rehearse upgrade <stack> --image svc=repo:newtag` runs the exact same restore + isolation + probe pipeline with the candidate image tag(s) substituted into `compose.rehearse.yaml`.

- Without `--apply`: dry run only; reports pass/fail and container logs on failure.
- With `--apply`: if **any** checksum, SQLite integrity check, container readiness check, or custom probe fails, Rehearse exits non-zero and **never** modifies the live Compose file or runs `docker compose up` against live services. Only a fully passing rehearsal promotes the new tag(s).

## Configuration Reference (`rehearse.yaml`)

```yaml
version: 1
root_dir: /srv/stacks
state_file: .rehearse/state.json
store:
  type: restic
  repo: s3:s3.amazonaws.com/my-homelab-backups/rehearse
  password_env: RESTIC_PASSWORD
defaults:
  verify_timeout: 90s
  probe_interval: 2s
stacks:
  notes:
    path: notes
    compose_file: compose.yaml
    verify_timeout: 60s
    probes:
      - type: http
        service: web
        target: http://localhost:8080/health
```

## Roadmap

- Automatic Postgres/MySQL dump replay into empty restored volumes during `verify`
- ZFS/Btrfs copy-on-write snapshot creation and cleanup hooks
- Built-in systemd timer / cron notification hooks (webhook / Gotify / ntfy)
- Named Docker volume archival via helper container
