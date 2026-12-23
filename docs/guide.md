# Guide

**English** · [Français](fr/guide.md)

Everything eyoRadar does, feature by feature. New here? Start with the
[README](../README.md).

## Monitor types

| Type | What it checks |
|---|---|
| `http` | HTTP/HTTPS request: status code (`expect_status`), body regex, TLS certificate expiry (`cert_expiry_warn`), or no certificate check at all (`insecure: true`: self-signed, expired, wrong name); optional web-performance `timings` (see below) |
| `websocket` | Full websocket exchange: handshake with a verified `Sec-WebSocket-Accept`, ping/pong, clean close (1000); `url` as `ws(s)://` or `http(s)://`, optional `headers`, TLS cert expiry |
| `postgres` | SQL query result against a rule (pure-Go pgx driver) |
| `oracle` | SQL query result against a rule (pure-Go go-ora driver, no Oracle client needed) |
| `ping` | ICMP echo (privileged or unprivileged) |
| `tcp` | A TCP port accepts a connection (`host`, `port`); nothing is sent. `ping` asks whether the machine answers, `tcp` whether that port does |
| `redis` | TCP connect + optional `AUTH` + `PING`/`+PONG` |
| `elasticsearch` | freshness: hours since `max(timestamp_field)` in an index, checked against a rule |
| `prometheus` | Fetches a `/metrics` route and evaluates a rule against metric values, with optional label selectors |
| `smtp` | SMTP banner + `EHLO`, optional `STARTTLS`/`smtps`, `expect_banner` regex, TLS cert expiry |
| `imap` | IMAP banner + `CAPABILITY`, optional real `LOGIN` (`username`/`password`), implicit `tls` (993), cert expiry |
| `pop` | POP3 banner + optional `USER`/`PASS`/`STAT`, implicit `tls` (995), cert expiry |
| `dns` | Queries a specific resolver (`host`) for a `record_type`; rule on the answer count or first value; NXDOMAIN/SERVFAIL fail |
| `carp` | OPNsense CARP virtual-IP state via its API (`MASTER`/`BACKUP`/`any-consistent`), optional `vhid` filter |
| `bgp` | BGP session state via a routing-daemon exporter (default) or a minimal TCP:179 reachability probe (`mode: active`) |

Rules: `> N`, `>= N`, `< N`, `<= N`, `== x`, `!= x`, `~ regex`, `rows > 0` (row count).

## Alerting

- Any [shoutrrr](https://shoutrrr.nickfedor.com/) URL: Telegram, email/SMTP, ntfy,
  Discord, Slack, Gotify, Pushover, generic webhooks, ...
- Slack through the client's own Slack app (`type: slack`: bot token `xoxb-…` in
  `pass`, channel IDs in `recipients`; the app needs `chat:write` and an invite
  to the channel). The admin form checks both and has a **Send test** button.
  Slack alerts are laid out: a coloured headline, one line per fact (node,
  checked URL, start time, root cause, duration) and a **View probe** button.
  Signal gets the same layout as text, with the probe's page as a link; the
  other channels get the plain message.
- Free Mobile SMS API (`type: freemobile`).
- Signal via a [signal-cli-rest-api](https://github.com/bbernhard/signal-cli-rest-api)
  gateway (`type: signal`: `url` to `/v2/send`, sender `number`, `recipients`).

A monitor alerts after `failure_threshold` consecutive failures (no flapping noise),
and again on recovery. Set `retries` (0-5, per probe or as a default) to re-run a
failing check *before recording it*, so a transient blip — a flaky resolver, a
dropped packet — never enters the history as downtime and never skews the uptime
figures; `failure_threshold` still governs alerting. A probe that must record
every blip raw can opt out of the global default with an explicit `retries: 0`,
and the retry sequence never outlives the probe's `interval`. Open incidents survive restarts: no duplicate alerts.

Some conditions **warn without failing**: a TLS certificate entering its
`cert_expiry_warn` window, partial packet loss on a `ping` probe. The service
stays **UP** — amber `warn` state on the internal views, with the condition
shown on the card, as a banner on the detail page and in the check history —
with no incident, no retries and **no impact on any availability figure** (a
warning is a fact to act on, not an outage). After `failure_threshold`
consecutive warning checks a single `WARNING` notification goes to the probe's
channels, and a `WARNING CLEARED` follows when the condition goes away; there
is no periodic reminder, and the state is seeded from the last stored result so
a restart or reload never notifies a warning twice. A real failure takes
precedence (DOWN/UP as usual; a service coming back already in a warning sends
one UP message carrying it). Public status pages show the service simply up.
Only an **expired** or invalid certificate fails the check. On a multi-node
service the detail page shows one banner per distinct condition, not per node:
a certificate expiry is the target's, and every node reports the same text.
Nodes are named only when a subset reports it — and when the messages differ
(an edge serving an older certificate) each keeps its own banner, so the
divergence is visible instead of drowned in repetition.
Channels are managed in **`/admin/alerts`**, with a **Send test** button to verify
one end to end. Nothing fires until a channel is *routed* to a probe — set default
channels in `/admin/settings` or `alerts:` on a probe; an alert that reaches no
notifier is logged as a warning rather than dropped silently.

**Routing by group.** A client usually wants its own probes in its own channel
(its Slack) while the operators keep seeing everything. Instead of an `alerts:`
list on every probe, add a route in `/admin/alerts` → *Routing by group*: a
selector — a dashboard tab, `clients`, or a group in it, `clients/acme`, matched
case-insensitively, `internal` for probes without a category — and its channels,
sent **in addition to** the default channels or **instead of** them (a replace
route with no channel mutes the group). A group route beats its category's; a
probe with its own `alerts:` list keeps it. Consolidated service alerts
(`DIVERGENCE`, `CONSOLIDATED …`) go to every channel of the service's members,
so a client's multi-node service reaches the client too. Each route shows how
many probes it covers — `0` flags a typo. In YAML (seeded on first run):

```yaml
alert_routes:
  - match: clients/acme
    alerts: [slack-acme]     # plus the defaults
  - match: clients/test
    replace: true            # no channel: silence the group
    alerts: []
```

For highly-available delivery — a Signal gateway on more than one node with
automatic failover, an external dead-man's-switch, and alerts that link back to
the node that observed them — see **[HA.md](HA.md)**.

## Quick start

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"
cp eyoradar.example.yaml eyoradar.yaml   # edit to taste
./eyoradar -config eyoradar.yaml
```

Then open <http://localhost:8080>. The dashboard auto-refreshes every 10 s, a probe's
page every minute. Its charts are drawn in the browser (`static/charts.js`, no
dependency): hover one for the values of every node at that instant — the same
instant is marked on every chart of the page — and click a legend entry to
isolate a node. Failed checks show as red ticks on the latency chart's time axis.

### Deploy (native binary + systemd)

The recommended way to run eyoRadar — especially as a **constellation of
nodes** (one hub polling several agent probes) — is a single static binary per
host managed by systemd. A ready-to-use unit ships at
[`deploy/eyoradar.service`](../deploy/eyoradar.service).

A central-build pattern (e.g. driven by Ansible) works well:

1. Build once on a control host: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"`.
2. Copy the binary to each target as `/usr/local/bin/eyoradar`, install
   `deploy/eyoradar.service`, and place the node's `/etc/eyoradar/eyoradar.yaml`.
3. Secrets referenced as `${VAR}` in the config are read from the process
   environment — a systemd `EnvironmentFile=/etc/eyoradar/eyoradar.env` keeps them
   out of the config file.
4. Data lives in `/var/lib/eyoradar/eyoradar.db`.

The config file carries only **node identity** (`listen`, `database`, `site`,
`role`, `agent_token`) plus a first-run seed; everything else (probes, alerts,
agents, services, settings) is managed from the admin UI and stored per node in
SQLite. Redeploying a node never rewrites its probes.

Create the first admin (this turns on authentication):

```sh
eyoradar -config /etc/eyoradar/eyoradar.yaml -adduser admin
```

`-adduser` needs only the database path, so it works before runtime secrets are
present.

### Docker (alternative)

A multi-stage `Dockerfile` and a `docker-compose.yaml` are included. Both the
**config and the data stay on the host filesystem** (bind mounts, no docker
volume), so you edit the config directly and back up the database by copying a
file.

```sh
mkdir -p data                          # SQLite lives here (persistent)
cp eyoradar.example.yaml eyoradar.yaml   # edit to taste
```

In `eyoradar.yaml`, point the database into the mounted data dir:

```yaml
database: "/data/eyoradar.db"
```

Then:

```sh
docker compose up -d --build
docker compose exec -u eyoradar eyoradar \
  eyoradar -config /etc/eyoradar/eyoradar.yaml -adduser admin   # first admin
docker compose kill -s HUP eyoradar     # reload the config after editing it
```

The container runs as a non-root user; the entrypoint fixes the data-dir
ownership on start. Ping monitors need extra container settings — see the
commented `sysctls` / `cap_add` in `docker-compose.yaml`.

Configuration reference: see [`eyoradar.example.yaml`](../eyoradar.example.yaml) —
every field is documented there.

### Secrets

Any config value may reference an environment variable with `${VAR}` syntax:

```yaml
dsn: "postgres://monitor:${PG_PASSWORD}@db1:5432/app"
```

Startup fails with a clear error if a referenced variable is undefined. A bare
`$` (e.g. in a `~ ^OPEN$` regex rule) is left untouched.

This holds for the config file. Probes are seeded from it once, with the
values expanded, and live in the database afterwards: a probe saved in the
admin editor is used as written, `${VAR}` included. Alert channels and agents
edited in the admin do expand `${VAR}`.

### Reload

eyoRadar reloads its configuration on `SIGHUP` (`systemctl reload eyoradar`).
The new config is fully validated first — if it is broken, the running
configuration is kept and the error is logged.

### Groups

Give monitors an optional `group: "Billing"` and the status page shows them
under a common header with an `up/total` count. Monitors without a group are
listed first, without a header. Groups appear in config order.

### Re-alerts

By default a monitor alerts once when it goes down and once when it recovers.
Set `realert: 1h` (globally in `defaults` or per monitor) to also get a
"still down" reminder at that interval during long outages.

### Maintenance windows

Before planned work on a target, open a **maintenance window** from the probe's
detail page: pick a length (1h to 6h) and say why. Any signed-in user who can
see the probe may do it, scoped clients included; it starts at once, and the
same box sets a new end (longer or shorter) or ends it now.

- **The checks keep running** on every node, so the charts stay filled and you
  see the target come back. But **nobody is alerted**: no DOWN, UP, warning,
  reminder, consolidation or drift alert, and no incident is opened.
- **It is announced**: a MAINTENANCE message on the probe's channels when it
  opens or changes, a MAINTENANCE ENDED message with the probe's state on each
  node when it ends. A user who mutes a probe never does it unseen.
- **Still down at the end?** The DOWN alert goes out then, and the incident
  starts there.
- **It is left out of uptime and SLA.** Checks inside the window count for
  nothing in the 24h, 30d and 1y figures or in the SLA report, which lists the
  windows. The page marks those checks and lists the windows with who opened
  them and why; the dashboard card says *maintenance*.

A window covers the probe by name on every node. Only the hub offers it: it is
the node that alerts.

## Multi-site & consolidation

eyoRadar can watch the same targets from several vantage points — say an
**internal** probe inside the LAN and an **external** probe out on the Internet —
and show a single consolidated status per target. It stays KISS: no broker, no
shared database, just the same binary in two roles.

### Roles

Each node is set to a `role` (node identity, in the config file):

- **`agent`** — runs its probes locally and exposes its latest results as JSON on
  `GET /api/results`, protected by a shared bearer token (`agent_token`). An
  agent is a pure sensor: it does not send alerts (the hub is the alerting brain).
- **`hub`** — runs its own probes (optional) and polls the declared **agents**
  (managed from `/admin/agents`), ingesting their results tagged with each
  agent's `site`, then consolidates. Adding, editing or removing an agent takes
  effect live, no restart. **Renaming** an agent (its admin form) carries its
  history along — results, incidents, references, service membership — since
  the hub, not the agent, labels those results; nothing changes on the agent.
  Pages list this node first, then the agents by name.

Each node labels its own results with `site:` and has its own database, users
and admin — nodes are administered independently, which fits the internal and
external vantage points running different probe sets.

### Services & consolidation

You associate probes across nodes into a **service** — a logical target — from
`/admin/services`. A service groups one internal probe with one or more external
probes (even when they have different names). The hub consolidates a service's
members under the `consolidation` policy:

- `all-up` (default) — UP only if **every** member is UP (catches any partial fault).
- `any-up` — UP if **at least one** member is UP (a total outage vs. a local glitch).
- `quorum` — UP if a majority of members are UP.

A member whose newest result is older than its agent's `stale_after` is shown
`stale` and excluded from the tally. Set `auto_service_by_name` (in
`/admin/settings`) to derive a service automatically for every probe name seen at
two or more sites, without declaring each one. A service's detail page
(`/service/<name>`) breaks down per-node history, latency and incidents.

**Availability of the service, not of a vantage point.** A service's detail page
leads with a **service** row whose uptime is consolidated across its members with
the same policy as the badge — so a single node's blip no longer reads as service
downtime. The per-node rows remain below, as what they are: availability *as seen
from that node*, which is what separates a service fault from a network-path one.

**Reading the result:** internal UP + external DOWN ⇒ the service runs but is
unreachable from outside (network / firewall / external DNS). Internal DOWN +
external DOWN ⇒ the service is dead. The dashboard shows a consolidated card, which
lists the members as soon as one is not UP, and the hub emits a distinct **divergence** alert
(`payments: members diverge — inside/pay UP, edge/pay-ext DOWN`) — often the
most actionable signal. Per-member alerts are prefixed with the site
(`[edge] …`).

### Deploying a probe to external agents

To watch the same **public** target from several vantage points, create the probe
on the hub and, in the editor's **Deploy to external nodes** box, tick the agents
that should also run it — a consolidated service then forms on its own. Each agent
checks in with the hub (`hub_url`) and pulls the probes assigned to it; nothing is
pushed inbound. Only `http`, `websocket`, `imap`, `smtp`, `pop`, `ping` and `tcp` are deployable, and
any password is stripped first — internal-only probes (databases, private
services) never leave the hub. See [HA.md](HA.md) for the trust boundary.

Agents also watch the hub. One that cannot check in for 3 minutes sends
**HUB UNREACHABLE** on its own `defaults.alerts`, then **HUB BACK** when it
answers again, with no reminder in between (`hub_watch`, see
[HA.md](HA.md#the-agents-watch-the-hub--available-now)).

## Web performance (`timings`)

An `http` probe's latency answers "is it up, and roughly how fast": it reuses
its connection and reads the body only when matching `body_regex`. To follow
the performance of a site — and see whether a release slowed it down — add
`timings`:

```yaml
- name: shop-home
  type: http
  url: "https://shop.example.com/"
  timings: 15m        # a detailed measurement every 15 minutes (min 1m)
  cache_bust: true    # reach the application behind Varnish / CDN / page cache
```

At that interval, apart from the availability check, the probe takes a **cold
measurement**: a new connection, browser-like `Accept` headers, the whole page
read, redirects followed. It is broken down into **DNS**, **connect**, **TLS**,
**server** (request sent → first byte: the application's work) and
**transfer**, with the final status, protocol, page size and the cache headers
(`X-Drupal-Cache`, `X-Cache`, `Age`, `CF-Cache-Status`…). The detail page shows
the phases stacked over time and their p50/p95 per node — from several nodes,
a slow path (connect/TLS up on one node) reads apart from a slow application
(server up everywhere). Timings never affect status or uptime, and follow
the results retention.

Without `cache_bust`, a cached page answers in milliseconds whatever the
application does; with it, each measurement carries a unique `_eyoradar`
query parameter. Agents measure and report timings too — **upgrade the agents
before deploying a probe with `timings` to them**: an older agent rejects the
unknown field.

Behind a cache, `cache_bust` creates one cache object per measurement, kept
for the page's normal TTL — a few hundred per day and per site, never reused.
Ask whoever runs the cache to pass these requests through, e.g. in Varnish's
`vcl_recv`: `if (req.url ~ "[?&]_eyoradar=") { return (pass); }`. Point the
probe at the **final URL**: the measurement follows redirects and adds up every
hop (a new connection each), and the detail page warns when it does.

### Drift alerts

Nobody has to say what "slow" means for a site: each probe **learns its own
reference** — the median of every phase over a first **24h of observation**,
on the measurements of its usual cache state (a reference mixing cache HITs
and MISSes has no stable median), with the noise of the server time
(p90 − median). Then, at each measurement, the **median server time of the
last 2 hours** is compared to it, and a drift beyond **+20%** sends a
`PERF DRIFT` **warning** to the probe's channels (its group's route included),
then `PERF DRIFT CLEARED` when it goes back — never an incident, never an
uptime figure. The drift must also exceed twice the measured noise and 10 ms,
so a 4 ms cached page never alerts on a 1 ms blip; it clears under 80% of what
triggered it, so a value hovering at the threshold does not flap.

The drift is **judged from the node closest to the site** (shortest connect
time in its reference): from a far node the server time is mostly network —
263 ms from Canada for a page served in 4 ms next door — and a backend
regression drowns in it. Other nodes show their reference, not a verdict, and
a regression sends one warning, not one per node.

The **20% is the client's to tune**: from the probe's page, anyone who can see
the probe (a scoped client account included) sets it for the probe or for its
whole group, and the page shows who set it and when. **Reset the reference**
after an accepted change (a heavier page that is the new normal): it is learned
again, and an open warning clears with who reset it. Changing the probe's URL
or `cache_bust` restarts the observation by itself. Admins tune the defaults —
observation length, minimum samples, recent window, floor, hysteresis — and see
every reference and threshold in **`/admin/perf`**.

### Core Web Vitals (lab worker)

LCP and CLS only exist in a browser, and eyoRadar stays a single light binary:
a **separate worker** — the `pagespeed` project, not published yet, in its own
container, never on the probes — loads the pages in headless Chrome and reports here. Set
`vitals` on an http probe:

```yaml
- name: shop-home
  type: http
  url: "https://shop.example.com/"
  vitals: 1h          # a lab run every hour (min 15m)
```

The worker fetches `GET /api/vitals/targets` (the probes with `vitals`, and
which are due), loads each page three times with Lighthouse's mobile profile
(mid-range phone, slow 4G, empty cache), reads **LCP, CLS, FCP, TTFB** with
Google's `web-vitals` library, lists the images actually downloaded, and
`POST`s the medians to `/api/vitals/results` — with an API token holding the
`vitals` scope only (see [Admin API](#admin-api)). eyoRadar stores, shows and
judges them; without a worker nothing is measured and the section says so.

The probe page gets a **Core Web Vitals** section — the figures placed in
Google's bands (LCP good ≤ 2.5 s, poor > 4 s; CLS good ≤ 0.1, poor > 0.25),
the LCP of each run over time, the heaviest image, the images without
`width`/`height` — and the same learn-then-compare logic as the server time:
after the observation period, a warning goes to the probe's channels when

- **LCP** drifts past the probe's drift percentage (and 250 ms, and twice its
  run-to-run noise);
- **CLS** leaves the good band (0.1) or rises by 0.05 over its reference;
- **page weight** drifts past the drift percentage (and 250 KB) — typically a
  heavy, unoptimised image;
- **images without dimensions** outnumber the reference's — from the very
  next run: the browser cannot reserve their space, the page jumps.

These warnings compare a page with itself, so a page already slow when its
reference is learned never raises one. Hence the **baseline**: once learned,
one message per page gives the reference with Google's verdict — "LCP 7.10s,
poor (Google: good under 2.50s, poor over 4.00s) · CLS 0.004, good · page
10.0 MB · 2 image(s) without width/height · heaviest image …" — sent to the
same channels, between 8:00 and 20:00 hub time (references learned together
at night are announced at 8, not at 2 a.m.). Learning needs both the
observation period and enough good runs (18 at 1h): failed runs do not count
and stretch it, and the probe page shows both counters.

The current values are the medians of the **last three good runs**, however
long they took to come (within six intervals): a worker running late slows
the alerts down instead of silencing them.

**Several workers.** Each worker asks for its own pages
(`/api/vitals/targets?worker=<name>`; a worker that does not say is `lab`).
Every page belongs to one worker — the 4× CPU slowdown is relative to its
machine, so a page measured on two would have two incomparable series. A new
page goes to a live worker that measured it before, else to the least loaded
one, by the measured cost of its pages (`took_ms` in each result). A page
moves only when its worker has not polled for 2 hours, or is forgotten in
`/admin/perf`, and then learns its reference anew. `/admin/perf` → *Lab
workers* answers "does it hold?": each worker's planned share of its hour
(keep it under 75 %), the time it actually spent in the last hour, and each
page's real interval and measurement time, the pages waiting more than two
intervals first. A worker past its hour does not fail — its pages come late:
add a worker, or space the less critical pages (`vitals: 4h`).

The drift percentage, the reset and the explanation are the probe's (see
[Drift alerts](#drift-alerts)). `vitals` is never sent to agents.

## Users & access control

eyoRadar has two roles: **admin** (manages users, probes and status pages) and
**user** (read-only access to the dashboard). Authentication is **dormant until
the first account exists**: a fresh install has a public dashboard. **Create the
first admin before exposing a node.**

Create the first admin from the terminal (this turns authentication on):

```sh
./eyoradar -config eyoradar.yaml -adduser alice   # prompts for a password
```

From then on, `/` and the detail pages require a login; `/status/<name>` public
pages, `/static`, `/healthz` and the agent `/api/results` endpoint stay open.
Admins manage everything from **`/admin`** (Users, Probes, Settings, Alerts,
Web performance, Agents, Services, Status pages, SLA report, and configuration
Export).
Passwords are hashed with PBKDF2-SHA256; sessions are server-side (SQLite) behind
an HttpOnly, `SameSite=Lax` cookie.

A **user** sees only its **scope**, set in `/admin/users` — say, one client's
probes. It is a comma-separated list of tab
labels or `tab/group` pairs, case-insensitive: `clients/acme, clients/foo` shows
two groups of the Clients tab, `clients` the whole tab, `internal` the probes
without a category. Everything outside it disappears for that user — cards,
tallies, the "down now" flag, incidents, node pages — and its detail pages answer
404. **A user without a scope sees nothing**: an account created without one
must not see every client, so the form requires it and the hub's log names any
older account left without one. Admins are never scoped. A user is read-only
within its scope, with two exceptions. On its probes with `timings`, it tunes
the drift alert threshold and resets the reference (see
[Drift alerts](#drift-alerts)), so a client owns the sensitivity of its own
alerts. On any of its probes, it opens a
[maintenance window](#maintenance-windows). The page shows who changed what and when.

## Managing monitors at runtime

Monitors live in the SQLite database and are managed from **`/admin/probes`**:
add, edit, enable/disable, **duplicate** or delete a probe and it starts/stops
**immediately**, no restart. Each probe is edited as a small YAML document — the
same syntax as the config file — so every monitor type is supported. Duplicate
opens a copy under a free name (`<name>-copy`) without retyping it. The list
shows each probe's category (its dashboard tab) and group, and sorts by any
column on a click on its header (again to reverse; the order is remembered).

Two optional levels organise the dashboard: `group` gathers probes under a header
(DNS, Web, Mail…), and `category` — one level up — splits the dashboard into
top-level **tabs** (e.g. Internal, Clients), so a long list stays scannable. Each
tab shows a health chip, and the header flag and "down now" banner stay global, so
a problem is never hidden behind a tab you aren't looking at. Uncategorized probes
sit in a default tab; tabs appear only once you categorise a probe.

The managed configuration — probes, `defaults`, `alerts` and their routing by
group, `agents`, `services`, status pages, consolidation, retention and the
web-performance drift parameters — lives in the database and is edited from
`/admin` (`/admin/probes`, `/admin/settings`, `/admin/alerts`, `/admin/perf`,
`/admin/agents`, `/admin/services`, `/admin/pages`), applied live. The YAML file
carries only **node identity** (`listen`, `database`, `site`, `role`,
`agent_token`, `retention`, and HA fields — see [HA.md](HA.md)); its
managed sections seed the database **once**, on first run (empty database), and
are ignored thereafter.


### Admin API

Automations — a CI, a script, an assistant — manage probes with a **named
token** instead of a browser session. An admin creates it in
**`/admin/tokens`** (name, scopes); it is shown **once**, only its SHA-256 is
stored, every call is logged with the token's name, and revoking it refuses it
at once. The `probes` scope gives:

```sh
H="Authorization: Bearer $EYORADAR_TOKEN"
curl -H "$H" https://eyoradar.example.com/api/admin/probes            # every probe: name, enabled, yaml
curl -H "$H" https://eyoradar.example.com/api/admin/probes/shop-home  # one probe
# set (or, with null, remove) top-level fields, keeping the rest of the document:
curl -X PATCH -H "$H" -d '{"set": {"cache_bust": true, "url": "https://shop.example.com/fr"}}' \
     https://eyoradar.example.com/api/admin/probes/shop-home
# create or replace from a whole document (its name must match the path):
curl -X PUT -H "$H" -d '{"yaml": "name: shop-home\ntype: http\nurl: https://shop.example.com/\n"}' \
     https://eyoradar.example.com/api/admin/probes/shop-home
```

A write goes through the admin form's path: the same validation (a refused
document answers `422` with the reason and changes nothing), applied live, and
a changed URL or `cache_bust` restarts the probe's drift observation. Renaming,
enabling and deleting stay in the admin UI.

## Status pages

A one-line **project description** (`/admin/settings`) is shown under the title on
the anonymous landing page and on every public status page.

Admins curate public status pages at **`/admin/pages`**. Create a page, then add
existing probes **and services** to it; it is served at **`/status/<slug>`**
(slug: lowercase letters, digits, hyphens) with no login required. A service on a
public page shows only its consolidated bar (grey when fine, half red when some members are down, red when all are) — the
member nodes and probe names stay private. Useful for sharing a subset of your
monitoring publicly without exposing the full dashboard.

### Status modules for other sites

**`/admin/embeds`** builds a small status panel that a site shows in its own
pages through an iframe. Pick its lines (your label, a detail, and the service or
probe that measures it), its look (panel, terminal, minimal, one-line badge), its
colors (dark, light, the visitor's), accent and language, then paste the code the
editor gives.

- **Only the sites you name may show it.** Each module lists exact addresses
  (`https://example.com`, no wildcard); browsers refuse to frame it anywhere else,
  and a new module is allowed nowhere. Every other page of eyoRadar still refuses
  to be framed.
- **It is public.** The list says where the module may be *shown*; anyone who
  opens its address can read it. So it carries only your labels, a state and the
  30-day availability: never a probe's name, address or error.
- **It does not claim "ok" without a measurement.** A line without a recent result
  reads *no data*, and one whose probe is gone disappears. If the node stops
  answering, the module hides.
- **An outage shows after 15 minutes** (0 to 120, per module); until then the line
  keeps saying ok. A maintenance window shows as such.

Whatever the traffic of those sites, a module is computed at most once every 30
seconds. Modules are part of `-backup`, not of the YAML export.

## SLA reports

**`/admin/sla`** builds a monthly availability report for a **service** or a
**probe group** (a client's probes): pick the target and a calendar month
(server time) and get the consolidated percentage — computed with the **same
policy as the live badge**, from the exact hourly `ok_count`/`total` counters —
the per-node figures, the incidents overlapping the window, and the measurement
coverage (hours measured vs hours in the window, so a gap is disclosed rather
than counted as uptime). For a group, each probe's nodes consolidate under the
configured policy first, then the group counts as available only while every
probe in it is (all-up across probes). A CSV download
carries the hourly counters themselves: a delivered percentage is always
re-derivable by its recipient, which is what makes the figure defensible in an
SLA conversation. Raw-success trimming (see below) never affects these numbers.
Checks inside a [maintenance window](#maintenance-windows) are left out of the
figures and the counters alike, and the report lists the windows.

## Ping permissions

Unprivileged ping (`privileged: false`, the default) needs:

```sh
sudo sysctl -w net.ipv4.ping_group_range="0 2147483647"
```

Privileged ping (`privileged: true`) needs raw sockets:

```sh
sudo setcap cap_net_raw+ep ./eyoradar
```

or the systemd unit's `AmbientCapabilities=CAP_NET_RAW` (see
[`deploy/eyoradar.service`](../deploy/eyoradar.service)). eyoRadar self-tests ping at
startup and exits with the fix if permissions are missing.

## Storage & retention

Check results and incidents live in a single SQLite file (`database`). Data ages
through three independent windows, all configurable in **`/admin/settings`** and
pruned hourly, in small batches so the node never stalls:

- **Raw successful checks** (`success_retention`, default 30 days). Past a few
  weeks they serve no view — wide windows read the hourly rollup — yet they are
  nearly all of the database. Trimming them keeps the file around ~100 MB
  instead of gigabytes per year, **without touching any SLA figure**: uptime
  over any window is computed from the rollup's exact `ok_count`/`total`
  counters, never from raw rows. Empty = no split (successes follow stats).
- **Stats window** (`results_retention`, default = node `retention`, 1 year).
  Raw *failures* — timestamps and error messages, the SLA evidence — live this
  long, feeding the detail page's Errors table (every window, at least the
  last 24h).
- **Incident history** (`incidents_retention`, default = node `retention`).
  The outage record: keep it a year or more for a legal/SLA trail. Open
  incidents are never pruned.

The hourly counters themselves are kept as long as the *longest* of the stats
and incident windows, never less than a year, so long-window charts and every
uptime percentage survive raw trimming. Durations use Go's format (`720h`; a
year is `8760h`).

Space freed by pruning is handed back to the filesystem on databases created
by this version (`auto_vacuum` incremental). A database created by an earlier
version reuses freed pages but keeps its high-water file size until a one-off
`VACUUM` — the simplest way to get one is restoring from `-backup`, whose copy
comes out compacted.

## Backup & bootstrapping a node

Two complementary tools. For the **data** (results, rollups, incidents, users —
the whole database):

```sh
eyoradar -config eyoradar.yaml -backup /var/backups/eyoradar-$(date +%F).db
```

It writes a consistent, compacted copy via SQLite's `VACUUM INTO`, **safe while
the node is running** — unlike copying the `.db` file, which silently misses
the WAL. It refuses to overwrite an existing file, so it drops into a cron line
as-is.

For the **managed configuration** (authoritative in the database), snapshot it
back to YAML — a backup, or a starting point for another node:

```sh
eyoradar -config eyoradar.yaml -export full    # settings, alerts + routes, agents, probes, services, pages
eyoradar -config eyoradar.yaml -export probes  # probe definitions only (alert routing stripped)
```

Both are also downloadable from **`/admin`**. The output is the shape the loader
seeds from, so **restoring is just pointing a node with an empty database at the
file**. Node identity (`listen`, `database`, `site`, `role`, `agent_token`) is
never exported — it is per-node and belongs to the deployment. `-export` needs
only the database path, so it works without runtime secrets in the environment.
A **full** snapshot contains whatever secrets the database holds (an alert URL
stored as `${VAR}` stays a reference); treat it accordingly. The
web-performance drift state — its parameters, the thresholds clients set and
the learned references — is not part of the snapshot (references are relearned
in a day anyway); `-backup` copies the whole database, that state included.

## Coming from Uptime Kuma

```sh
eyoradar -config eyoradar.yaml -import-kuma kuma.db          # shows what would be imported, writes nothing
eyoradar -config eyoradar.yaml -import-kuma kuma.db -apply   # imports
```

Start eyoRadar once first, so that its database exists, then restart it (or send it
`SIGHUP`) after the import. Kuma's file is opened read-only. To work on a copy, stop
Kuma first or use `sqlite3 kuma.db ".backup copy.db"`: copying the file of a running
Kuma can miss its latest data. Only SQLite is read, not MariaDB. The file holds
passwords, and so will eyoRadar's database after the import.

**Probes.** `http`, `keyword`, `ping`, `port` (our `tcp`), `dns`, `websocket-upgrade`,
`postgres`, `redis` and `smtp` monitors are translated, with their group, interval,
timeout, headers, basic or bearer authentication; Kuma's retries become
`failure_threshold`. A probe paused in Kuma, or in a paused group, arrives paused. So
does one with a setting that has no equivalent and would change its verdict
(upside-down mode, inverted keyword, request body, several accepted status codes,
proxy, conditions…): the report names it, for you to check. Other types are listed and
not imported. Notifications, status pages, tags and maintenance windows are not
imported: the probes alert on your default channels.

**History.** All that Kuma kept (a year by default on 2.x, 180 days on 1.x): uptime,
latency and outages. Kuma 2.x keeps hourly figures for 30 days and one total per day
before that; the failures of such a day are placed on the hours of its known outages,
and its latency is the day's average. An outage lasts only as long as Kuma was
measuring: if Kuma or the probe was stopped meanwhile, it ends there. As in Kuma, an
attempt that failed before a successful retry counts as a failed check. The last 24 hours and the bars fill up with
eyoRadar's own checks.

An import never changes what is already there: a probe of the same name keeps its
definition and only receives the history older than its own, or nothing if it watches
another target. Running the same import twice adds nothing.

## Tests

```sh
go test ./...
```

Database integration tests are skipped unless pointed at a server:

```sh
docker run --rm -e POSTGRES_PASSWORD=secret -p 5432:5432 postgres:16
EYORADAR_TEST_PG_DSN="postgres://postgres:secret@localhost:5432/postgres?sslmode=disable" go test ./internal/check/

docker run --rm -p 1521:1521 -e ORACLE_PASSWORD=secret gvenzl/oracle-free:23-slim
EYORADAR_TEST_ORA_DSN="oracle://system:secret@localhost:1521/FREEPDB1" go test ./internal/check/
```

### Demo server (UI work, screenshots)

```sh
go test -tags demo -run TestDemoServe -timeout 0 ./internal/web/   # http://127.0.0.1:8099
```

`internal/web/demo_test.go` serves the real UI on a seeded throwaway database:
two nodes, Internal and Clients tabs, a down probe, a warning, incidents, a
public status page, and web-performance timings including a simulated
post-release regression. No probe ever runs, so it is safe anywhere. Every
request is logged in as `?as=admin` (default) or `?as=acme` (a user scoped to
`clients/acme`), `?as=anon` stays anonymous — which lets a headless browser
screenshot authenticated pages:

```sh
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new \
  --window-size=1440,1300 --screenshot=dash.png "http://127.0.0.1:8099/?as=acme"
```

Headless Chrome will not go below ~500px wide; to check a phone layout, load
the page in a 375px `<iframe>` from a local HTML file and screenshot that.
`DEMO_ADDR` changes the listen address.

## Design

- One goroutine per monitor → one results channel → one consumer
  (single SQLite writer, lock-free alert state machine).
- Everything embedded: templates, htmx, CSS, logo. No CDN, no CGO, no ORM,
  no router dependency.
