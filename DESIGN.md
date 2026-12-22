# eyoRadar — Design notes for the multi-site + new-probes extension

This document freezes the design decisions for the extension work. It is a
living record of the *why*; the *what* lives in the code, `README.md` and
`CHANGELOG.md`.

## Guiding constraint

Stay KISS: one static CGO-free binary, one YAML file, one SQLite file. No
broker, no networked shared database, no ORM, no external router. The only new
external dependency introduced is `github.com/miekg/dns` (pure Go), required by
the `dns` probe to query an arbitrary resolver for arbitrary record types.

Backward compatibility is absolute: a config with no `role`, no `agents`, no
`site` behaves exactly like the pre-extension Gjallar.

## 1. Multi-site: hub / agent model

The same binary runs in one of two roles, selected by the top-level `role:`
field (default `hub` = today's behavior).

- **agent** — runs its monitors locally as today, and additionally exposes the
  latest result per monitor as JSON on `GET /api/results`, protected by a
  shared bearer token (`agent_token`). An agent is a pure sensor: in
  `role: agent` it does **not** send alerts (the hub is the single alerting
  brain), avoiding duplicate notifications.
- **hub** — runs its own monitors (optional), and polls the declared `agents:`
  at an interval, ingesting their results into its SQLite tagged with the
  agent's `site`, then consolidates. `role: hub` with no `agents` = standalone
  eyoRadar, alerts normally.

### Site as the extra dimension

Every result and incident carries a `site` string (default `"local"`). The
logical identity of a consolidated check is the pair **(monitor, site)**; the
same monitor `name:` may exist across several sites.

### Unified pipeline (the KISS win)

The hub poller is *just another producer* on the existing
`results chan check.Result`. `check.Result` gains a `Site` field. Local monitor
goroutines stamp `Site = cfg.Site`; each hub poller stamps `Site = agent.site`.
Both flow through the same single consumer → single SQLite writer → alert
engine. No new pipeline, no second writer.

### JSON contract of `GET /api/results`

```json
{
  "site": "inside",
  "generated_at": "2026-07-08T12:00:00Z",
  "results": [
    {"monitor": "payments-api", "checked_at": "2026-07-08T11:59:50Z",
     "ok": true, "latency_ms": 12, "message": ""}
  ]
}
```

- Auth: `Authorization: Bearer <agent_token>`. Missing/wrong token → 401.
- The endpoint is mounted only when `agent_token` is set (feature off otherwise).
- `checked_at` is the agent's original check time, preserved on ingest so timing
  stays truthful.
- Hub dedups by `(monitor, site, checked_at)`: it forwards a polled result only
  if its `checked_at` is newer than the last one ingested for that pair, so a
  poll interval shorter than the agent's check interval never creates
  duplicate rows.

### Hub `agents:` config

```yaml
agents:
  - site: edge
    url: "https://probe-ext.example.com"
    token: "${AGENT_TOKEN}"
    poll_interval: 30s        # default: defaults.interval
    stale_after: 90s          # default: 3 × poll_interval
```

The hub tags ingested results with the entry's `site`. An agent's
self-reported `site` in the JSON is informational only; the hub entry is
authoritative for tagging and display order.

### Staleness

No shared mutable poller state is needed: the UI derives staleness from data. A
site's status for a monitor is rendered `stale` when its newest stored result
is older than that agent's `stale_after`. An unreachable agent thus fades to
`stale` without taking anything else down; the hub logs poll errors and retries.

## 2. Consolidation

Top-level `consolidation:` policy (default `all-up`), applied per logical
monitor across the sites that report it:

- `all-up` — consolidated UP iff **every** reporting site is UP. Catches any
  partial problem.
- `any-up` — UP iff **at least one** site is UP. Distinguishes "local network
  glitch" from "service actually dead".
- `quorum` — UP iff a strict majority of sites are UP.

A `stale`/`unknown` site is excluded from the numerator and denominator (we
don't count what we can't see); if *all* sites are stale the consolidated
status is `pending`.

**Diagnostic story (documented in README):** internal UP + external DOWN ⇒ the
service runs but is unreachable from outside (network / firewall / external
DNS). Internal DOWN + external DOWN ⇒ the service is dead. The consolidated
badge plus the per-site detail make this obvious at a glance.

## 3. Alerting

The **hub owns all alerting**. The alert engine keys its state machine on
`(monitor, site)`:

- Per-site DOWN/UP alerts are prefixed with the site: `[edge] payments-api
  DOWN — …`. State for an agent-sourced `(monitor, site)` is created lazily on
  first sight, seeded from any open incident (so a restart neither re-fires nor
  misses recovery). Threshold / realert / notifiers are taken from the hub's
  matching `monitors:` entry (join on monitor name); if the hub has no such
  entry, the hub `defaults` apply.
- **Consolidation alerts** (recommended, distinct): the engine tracks the
  aggregated status per monitor under the policy and emits a separate alert
  when it flips, including the actionable divergence case:
  `payments-api: sites diverge — inside UP, edge DOWN`.

An agent (`role: agent`) suppresses its own alerting. A standalone hub (no
agents) alerts exactly as today.

## 4. Storage / migration

`results` and `incidents` gain `site TEXT NOT NULL DEFAULT 'local'`. Migration
is idempotent: after `CREATE TABLE IF NOT EXISTS`, we inspect
`PRAGMA table_info` and `ALTER TABLE … ADD COLUMN site …` when missing, so
existing databases upgrade in place (old rows become `'local'`). The
per-monitor index becomes `(site, monitor, checked_at DESC)`.

All store methods gain a leading `site` parameter. `Incident` gains a `Site`
field. New helpers: `LatestResult(site, monitor)` and `Sites()`.

## 5. New probe types

Each is a `type:` value, a `internal/check/<type>.go` + `<type>_test.go`, a
`case` in `check.New`, fields on the flat `config.Monitor`, an entry in
`monitorTypes` + a `Monitor.validate()` case, and docs. Config fields (all on
the single flat struct, decoded strictly):

| Type | Reused fields | New fields |
|---|---|---|
| `smtp` | host, port, cert_expiry_warn | `starttls` bool, `smtps` bool, `expect_banner` string |
| `imap` | host, port, password, cert_expiry_warn | `tls` bool, `username` string |
| `pop`  | host, port, password, cert_expiry_warn | `tls` bool, `username` string |
| `dns`  | host (resolver), port, query (name), rule | `record_type` string, `protocol` string (udp/tcp) |
| `carp` | url | `api_key`, `api_secret`, `insecure` bool, `vhid` int, `expect_state` string |
| `bgp`  | host, metric, labels | `peer`, `local_as` int, `peer_as` int, `expect_state` string, `mode` string, `source_url` string |

Notes:
- `smtp`/`imap`/`pop` speak the protocol line-by-line over raw TCP (or
  `crypto/tls`), modelled on `redis.go`. Default ports: smtp 25 (587 if starttls,
  465 if smtps), imap 143 (993 if tls), pop 110 (995 if tls). `cert_expiry_warn`
  reuses the http probe's expiry logic once a TLS connection exists.
- `dns` uses `miekg/dns` to query a specific resolver; the rule applies to the
  answer count (`rows > 0`) or the first answer's value (`== x` / `~ regex`).
  `rcode != NOERROR` fails with a diagnostic message (NXDOMAIN/SERVFAIL/timeout).
- `carp` reads OPNsense `/api/diagnostics/interface/getVip` (falls back to
  `/api/diagnostics/interface/carp`) with Basic auth `api_key:api_secret`,
  optional `insecure` TLS. `expect_state` MASTER/BACKUP, or `any-consistent`
  (default): OK unless a watched VHID is INIT or two are MASTER (split-brain).
- `bgp` default `mode: exporter` reuses the Prometheus engine internally against
  `source_url` (`metric`/`labels` select the peer series; `expect_state` mapped
  to the exporter's state value). `mode: active` is a minimal TCP:179 reachability
  probe only — **not** a BGP stack. iBGP vs eBGP is classified by
  `local_as == peer_as`, surfaced in the message.

## 7. Users, auth & status pages (0.9)

A deliberate pivot from the zero-auth, YAML-only origin: accounts, sessions, and
runtime probe management. Still one binary / one SQLite file / pure Go.

### Roles & access
- Two roles: `user` (read-only authenticated dashboard) and `admin` (manages
  users, probes and status pages).
- `/` and its fragments require a valid session; `/admin/**` requires `admin`.
- `/status/{slug}` public status pages, `/static/**`, `/healthz` and the
  token-authenticated `/api/results` are exempt from user auth.
- **Backward compatibility:** auth is dormant while the `users` table is empty —
  `/` stays public exactly like before. Creating the first admin (`-adduser`)
  turns auth on. No config flag needed; upgrades don't break.

### Auth mechanics (no new dependency)
- Passwords hashed with stdlib `crypto/pbkdf2` (Go 1.24+), SHA-256, per-user
  random salt, stored as `pbkdf2$<iter>$<salt_b64>$<hash_b64>`; verified with
  `subtle.ConstantTimeCompare`.
- Server-side sessions in SQLite (`sessions` table): the cookie
  `eyoradar_session` holds a 256-bit random token; the row carries user_id and
  expiry. Cookie is HttpOnly, `SameSite=Lax` (the CSRF mitigation for our POST
  forms), Path=/.
- First admin bootstrapped by the CLI: `eyoradar -adduser <name>` reads the
  password without echo (`golang.org/x/term`, already an indirect dep) and
  upserts an admin. Regular users are created from the admin UI.

### Probes in SQLite (runtime CRUD)
- Monitors become rows in a `monitors` table (`id, name UNIQUE, type,
  group_name, enabled, yaml_text`). `yaml_text` is the monitor's own YAML — the
  same syntax as the config file — so the create/edit UI is a YAML textarea
  parsed and validated by the existing `config` machinery. Every type is
  supported with no per-type form code.
- YAML `monitors:` are **imported once** at startup into any name not already
  present (seed/import). The DB is authoritative thereafter; SIGHUP still
  reloads global settings and imports newly-added YAML monitors.
- A `Supervisor` owns the running checker goroutines and `Reconcile`s them
  against the DB set on every change (create/update/delete/SIGHUP): new/changed
  names (re)start a `check.Run` producer on the shared results channel, removed
  names are cancelled. It touches only producers — the single consumer, the one
  SQLite writer and the HTTP/DB lifecycle are unchanged. The alert engine's
  per-monitor config map is refreshed under a lock on each reconcile
  (`Engine.SetMonitors`); the web layer reads the live monitor list from the
  store instead of static `cfg.Monitors`.

### Status pages
- `status_pages` (`id, slug UNIQUE, title`) + `status_page_monitors`
  (`page_id, monitor_name, position`). Admin-only CRUD under `/admin/pages`.
- `GET /status/{slug}` is public and renders the selected monitors' cards
  (consolidated where multi-site), reusing the overview view models. Slugs match
  `^[a-z0-9-]+$`.

## 8. Config in the database & service associations (0.10)

Extends the runtime-management model (0.9) from probes to the rest of the config,
and replaces name-based multi-site consolidation with explicit service links.

### Node identity (file) vs managed config (DB)

The YAML file now carries only the **node identity** — the parts that define this
process and can't safely change without a restart: `listen`, `database`, `site`,
`role`, `agent_token`, `retention`. Everything else is **managed in the database
and edited from the admin UI**: `site_title`, `consolidation`, `defaults`,
`alerts` (notifiers), `agents` (peer nodes to poll), `monitors`, and `services`.

The YAML values for the managed parts are a **first-run seed**: each managed
table is populated from the file only when empty. The database is authoritative
afterwards; editing the file's managed sections has no effect (edit them in
`/admin`). The file's node-identity section still reloads on `SIGHUP`.

The runtime "effective config" is rebuilt from `node identity (file) + managed
(DB)` on startup and after every admin mutation. `registry.reload` reconciles
all dynamic parts from it: monitors → the check supervisor; notifiers →
`Engine.SetNotifiers`; peer nodes → a poller supervisor (same reconcile pattern
as the checkers); `site_title`/`consolidation`/`defaults` → engine + web read
them live. Each node has its own database, users and admin, so a node is
administered independently — appropriate because the internal and external
vantage points run different probe sets.

### Services (explicit associations)

A **service** is a named logical target that groups probe **members**, each a
`(site, monitor)` pair — typically one internal probe plus one or more external
probes, even when they have different names. Membership is explicit; the old
"same monitor name across sites" join is removed.

Tables: `services(id, name, title)` and `service_members(service_id, site,
monitor, position)`. External members are chosen from the `(site, monitor)`
pairs the hub has observed in polled results (agent sites); internal members
from the local monitors.

Consolidation now operates per service: the configured policy (`all-up` /
`any-up` / `quorum`) is applied across a service's members, the dashboard and
public status pages render a service as one consolidated card with a per-member
badge, and the divergence alert fires when a service's members disagree. Local
monitors not attached to any service are shown standalone.

## 6. Test strategy

Every probe ships a unit test with a local fake server (`net.Listen` /
`httptest`), no external network. Heavy integration paths (real TLS mail
servers, live BGP) are gated behind `EYORADAR_TEST_*` env vars, with fixture-based
unit tests for the parsing/logic. `Check()` messages are diagnostic (say *why*).
