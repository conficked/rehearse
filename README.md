# Rehearse

Single static Linux binary that backs up Docker Compose stacks, proves they boot in an isolated network namespace, and rehearses image upgrades against restored copies before touching live services.

## Build

```sh
CGO_ENABLED=0 go build -o rehearse ./cmd/rehearse
```

## Quickstart

```sh
rehearse init /srv/stacks
rehearse discover /srv/stacks
rehearse backup --all
rehearse verify --all
rehearse upgrade myapp --image app=ghcr.io/example/app:2.0.0
rehearse upgrade myapp --image app=ghcr.io/example/app:2.0.0 --apply
rehearse status
```

## Architecture

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the threat model, isolation invariants, adapter lifecycle, Restic store design, and upgrade-gating flow.
