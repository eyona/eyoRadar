# Contributing to eyoRadar

Thanks for your interest! eyoRadar is a **KISS** monitoring service — small,
static, dependency-light. Contributions are welcome; please keep that spirit.

## Ground rules

- **Stay KISS.** One static CGO-free binary, one YAML file for node identity, one
  SQLite file per node. Prefer the standard library and pure-Go dependencies (no
  cgo). New third-party dependencies need a good reason.
- **Match the surrounding code** — its naming, comment density and idioms.
- **Everything in the repository is in English** — code, comments, commits, issues.
  The user guides also exist in French ([`README.fr.md`](README.fr.md),
  [`docs/fr/`](docs/fr)); the English text is the reference, and a change to one
  should carry the other.
- **Every change ships with tests** and updates the docs / CHANGELOG when it
  changes behaviour.

## Building and testing

```sh
make build        # static binary, version from the top CHANGELOG heading
make test         # go test ./...
make vet fmt      # go vet + gofmt
go test -race ./... # run before sending a change that touches concurrency
```

Requires the Go version in [`go.mod`](go.mod). No cgo, no external services to
test against (checks are exercised with httptest servers and temp SQLite files).

## Making a change

1. Open an issue first for anything non-trivial, so we can agree on the approach.
2. Branch, implement, add tests, run `make test vet` and `go test -race ./...`.
3. Update `CHANGELOG.md` (a bullet under a new or the unreleased version) and any
   affected docs.
4. Open a PR with a clear description of the *why*, not just the *what*.

## Versioning

Releases use CalVer `YYYY.M.N` (year and month of the release, then a release
number). The version is the **first `## [...]` heading in `CHANGELOG.md`** — the
Makefile and Dockerfile read it into the build; there is nothing else to bump.

## Project layout

| Path | What |
|---|---|
| `main.go` | wiring: config, registry, supervisors, loops |
| `internal/config` | YAML config + validation |
| `internal/check` | the probe types and the checker supervisor |
| `internal/alert` | the alert engine and notifiers |
| `internal/hub` | agent pollers (hub side) |
| `internal/store` | SQLite storage and migrations |
| `internal/web` | HTTP server, admin UI, templates |
| `internal/export` | configuration snapshot/export |
| `docs/` | the guide, deployment and HA (French in `docs/fr/`) |

## Reporting security issues

Please do **not** open a public issue for vulnerabilities — see
[SECURITY.md](SECURITY.md).
