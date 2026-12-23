# Changelog

All notable changes to eyoRadar are documented in this file.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
Versions from `2026.7.0` on use CalVer `YYYY.M.N` — the year and month of the
release, then a release number bumped for each version. Earlier `0.x` entries
used SemVer.

## [2026.12.5] - 2026-12-23

### Added

- **Import from Uptime Kuma** (`-import-kuma kuma.db`, then `-apply`): probes and all the history Kuma kept, up to a year. Reads 1.x and 2.x SQLite databases; shows what it would do before writing anything.
- **`tcp` probe type**: a port accepts a connection. Deployable to agents, once they run this version.

### Fixed

- Links to a probe or service whose name holds `/`, `?` or `#`.

## [2026.12.4] - 2026-12-22

### Changed

- The README is a short introduction; the reference moved to [`docs/guide.md`](docs/guide.md) (French: `docs/fr/guide.md`).
- License: the fork's copyright holder is Eyona, Gjallar's line is back word for word, the README says what a copy must keep, and the Docker image carries `LICENSE` and `NOTICE`.

## [2026.12.3] - 2026-12-22

### Added

- **Status modules** (`/admin/embeds`): a small status panel other sites show in an iframe, only the sites each module names. Four looks, dark or light, an accent color, English or French. An outage shows after 15 minutes by default; a line without a recent measurement never says ok.
- French documentation: `README.fr.md`, `docs/fr/HA.md`, `docs/fr/multi-node.md`. Screenshots in the README.

### Changed

- The figures on the dashboard cards are no longer bold.
- Ready to be published: examples and tests use made-up names, numbers and hosts only; private notes are no longer tracked; issue templates point to the project.
- CI: actions pinned to a commit, read-only token, `gofmt` and the race detector.

## [2026.12.2] - 2026-12-22

### Changed

- **New look, "Graphite"**: neutral near-black, more compact, and no green outside the logo and the chart series. A healthy probe is a grey dot and a grey history; only amber (warning) and red (down) carry color. Cards take two lines, the headline figures one strip.
- The history on a card draws 25 bars of whole pixels instead of 50 hairlines: each covers two checks and shows the worse one, so a single failure stays visible.
- On the dashboard, a service lists its nodes only when one of them is not up; their latencies are on its page.

## [2026.12.1] - 2026-12-22

### Changed

- **The web UI is restyled** — dashboard, detail, status, login and admin pages, same dark theme. Healthy is quiet: on the cards, an uptime that is fine is no longer green, so probes in warning (orange border) or down (red tint) stand out. The status panel of a detail page is a light tint, solid red only when down. More spacing, rounder panels, higher contrast on secondary text, one style for selects, buttons and inputs, admin cards clickable as a whole.
- Charts: lighter fills, so overlapping lines and stacked phases read apart. Series colors are unchanged.

### Fixed

- The login box was squashed to its content's width instead of 340px.
- The last time label of a chart ran past its right edge.

## [2026.12.0] - 2026-12-02

### Security

- **Built with Go 1.27.4** (was 1.26): it fixes an HTTP/1 server crash in `net/http` (GO-2026-6859) the web UI and the hub API were exposed to, and carries 1.27.3's `crypto/x509` fixes to the certificate checks every HTTPS probe makes.
- **pgx 5.13.0** (was 5.10.0), the PostgreSQL probe's driver: a server could skip authentication despite `require_auth` or `channel_binding=require` in a DSN without `sslmode=verify-full` (GHSA-95fj-3fxw-g62g), and a malformed server reply could panic the process (GHSA-w9rp-vfrh-q8vv). A connection lost mid-reply is no longer retried, so a probe query is never run twice.
- **golang.org/x/text 0.44.0**: an infinite loop and a panic on crafted input (GO-2026-5970, GO-2026-6629), reached through pgx's password normalization.
- **gorilla/websocket** moves to its `main` branch (no release since 1.5.3): the masking key of the websocket probe's frames came from a weak PRNG (GO-2026-6278).
- **golang.org/x/net 0.63.0**: eight advisories (HTTP/2, HTML parser, IDNA) in code eyoRadar does not call; `govulncheck` is now clean.
- The Docker images are pinned by digest: `golang:1.27.4-alpine` to build, and the runtime moves from `alpine:3.22` (unpinned) to `alpine:3.24.4`.

### Changed

- SQLite driver `modernc.org/sqlite` 1.63.0 (was 1.53.0): SQLite 3.54.1, faster row scans. Also miekg/dns 1.1.73, prometheus/common 0.74.0, client_model 0.6.3, x/term 0.48.0. Every version was published at least 8 days before it was taken.

## [2026.10.10] - 2026-10-18

### Fixed

- The header's "N down" flag stayed as the page was loaded: the dashboard and detail pages refreshed their body, never the header, so "2 down" lingered after the probes were back. Each refresh now updates it too.

## [2026.10.9] - 2026-10-15

### Fixed

- An agent logged "skipping master-assigned probe: a local probe of the same name exists" at every check-in, every 30s for each such name: about 14,000 lines a day on each probe node. It is now logged once per name, and again only if the clash comes back after it was gone.

## [2026.10.8] - 2026-10-13

### Changed

- **Signal alerts are laid out like Slack's**, as text: the same headline with its emoji, one line per fact (node, checked URL, start time in the hub's time zone, root cause, duration), and the link goes to the probe's page instead of the dashboard. The agents' hub watch alerts too.

### Fixed

- The Slack headline of an agent's hub watch read "Hub unreachable from seen from edge1".

## [2026.10.7] - 2026-10-13

### Changed

- **Slack alerts are laid out**, like a status page's: a headline with a coloured emoji (🔴 incident started, 🟢 resolved, 🟠 warning or drift, 🔧 maintenance), a coloured bar, one line per fact — node, checked URL, start time in the reader's own time zone, root cause as code, duration — and a **View probe** button to its detail page (View service for a service). The text channels (Signal, SMS, shoutrrr) get the same text as before.
  - Slack is now posted straight to `chat.postMessage` instead of through shoutrrr, which only sends text. Same configuration: the `xoxb-` token and channel IDs. A Slack refusal names the fix (`not_in_channel`: invite the app; `missing_scope`: `chat:write`…), never the token.

## [2026.10.6] - 2026-10-10

### Added

- **Maintenance windows.** From a probe's detail page, any signed-in user who can see the probe (a scoped client too) opens a window of 1h to 6h with a reason, then moves its end or ends it now.
  - The checks keep running but alert nobody, on every node, and no incident is opened. If the probe is still down when the window ends, the DOWN alert goes out then.
  - Start, change and end are announced on the probe's channels; the end message gives the probe's state on each node.
  - Checks inside a window are left out of the 24h, 30d and 1y uptime and of the SLA report, which lists the windows. The page lists them with who opened them and why, and marks the checks inside; the dashboard card and the "down now" bar say *maintenance*.
  - The windows live in their own table and are subtracted by time range, so the covering results index keeps uptime queries index-only.

### Changed

- **A user without a scope now sees nothing** (it used to see everything, like an admin). It saw every client's probes, and could change any of them: drift threshold, drift reference and now maintenance windows. A plain account sees and changes only its scope.
  - Creating a user now requires a scope.
  - The users list flags an account without one ("sees nothing").
  - At startup, the hub's log names every such account.
  - The account's dashboard says it has nothing to show.
  - Admins are unchanged.

### Fixed

- **A detail page's minute refresh no longer wipes a form being filled in** (a maintenance reason, a drift threshold). It waits until the reader leaves the form.

## [2026.10.5] - 2026-10-09

### Added

- **Agents alert when the hub is gone.** Until now nothing alerted when the hub died: an agent has no notifiers (the hub owns alerting), and no `heartbeat_url` was set.
  - An agent that cannot check in for 3 minutes sends **HUB UNREACHABLE** on its own `defaults.alerts`, then **HUB BACK** once the hub has answered twice in a row.
  - It is on by default wherever `hub_url` is set, and is tuned with `hub_watch` (`after`, `alerts`, `disabled`).
  - It stays quiet:
    - a deploy restart is shorter than the delay;
    - there is no reminder;
    - a lone answer between failures does not end the outage;
    - a 4xx means the hub is alive and refusing, not gone.
  - A message the agent could not send is retried at each check-in, so an agent cut off from everything reports once it is back.

## [2026.10.4] - 2026-10-09

### Fixed

- **The probe editor's reference was missing or wrong in places.**
  - `insecure` is now listed for `http`.
  - `websocket` is now among the types that can be deployed to agents.
  - The `bgp` and `carp` defaults are stated, and `bgp` says which fields are required.
  - A note says a page behind a login cannot be measured by `vitals`.
  - The postgres, oracle, redis and carp starters no longer suggest `${VAR}`. A probe saved in the admin is used as written, so `${PG_PASSWORD}` reached the database as literal text. The editor and the README now say so.
  - `docs/multi-node.md` also omitted `websocket` from the deployable types.

## [2026.10.3] - 2026-10-09

### Added

- **`insecure: true` on an `http` probe** ignores the certificate:
  self-signed, expired or issued for another name. Until now the option was
  only read by `carp`, and an `http` probe accepted it without effect. The
  status code and `body_regex` are still checked; the expiry warning is off,
  since the certificate is what the probe asked not to look at; `timings`
  measure the same way. Agents need the new build to honour it.
- **Several lab workers.** Each worker now asks for its own pages
  (`?worker=<name>`), and the hub gives every page to one of them: a new page
  to a live worker that measured it before, else to the least loaded, by the
  measured cost of its pages (`took_ms`, sent by pagespeed 0.4). A page stays
  with its worker — the CPU slowdown is relative to that machine — and moves
  only when the worker has not polled for 2 hours (a redeploy never moves
  anything), or is forgotten from `/admin/perf`. Without a name, a worker is
  `lab`, as before: an older pagespeed keeps working unchanged.
- **Lab workers on `/admin/perf`**: each worker's planned share of its hour,
  its busy time over the last hour, and each page's real interval,
  measurement time and lateness. Measured on 2026-10-08: 18 pages, 31 min of
  measuring per hour, 105 s per page on average, from 15 s (a light site) to
  4 min (tereos, 7.9 MB over slow 4G); one worker holds about 25 pages
  hourly.

- **Vitals baseline message.** Vitals warnings compare a page with itself:
  learned at LCP 47.9 s, charlesheidsieck.com would never alert, and neither
  would leblob at 10 MB. Once a page's reference is learned, one message now
  says where it stands, with Google's verdict (good, needs improvement,
  poor), its images without dimensions and its heaviest image, and what will
  alert from then on. It goes to the probe's channels — the client sees its
  own pages, the defaults see all — between 8:00 and 20:00 hub time: the
  references of every page started together, and are learned together, at
  2 a.m. References learned before this version count as announced. The probe
  page shows the rating, whether the baseline went out, and the learning as
  "time of 24h · runs of 18" — failed runs (a worker down for 9 h on
  2026-10-08) do not count, and stretch the learning.

- **Slack alert type** (`type: slack`): a client's Slack app, given as its
  bot token (`xoxb-…`) and the channel ID. A shoutrrr URL already reached
  Slack, but it had to be written by hand — `slack://xoxb:<token without
  its prefix>@<channel>` — and the usual mistakes (the `#name` instead of the
  ID, a user token, a webhook URL) only surfaced as an obscure
  `channel_not_found` at the first alert. They are now refused on save with
  what to do instead, and **Send test** posts to the channel before anything
  routes to it. In YAML: `pass` is the token (or `${VAR}`), `recipients` the
  channel IDs.

### Changed

- **Vitals are judged on the last three good runs**, however long they took
  (within six intervals), instead of the runs of the last three intervals.
  When a worker fell behind by more than half an interval, that window held
  two runs, too few to judge, and the warnings stopped without a word.
- **Saved tokens are no longer shown.** The alert editor sent the stored
  password back in the form, and the alerts list printed whole shoutrrr URLs,
  token included (`telegram://TOKEN@…`). The password and token fields now
  stay empty once saved — left empty, they keep the stored value — and the
  list masks a URL's credentials and query. The editor only shows the fields
  of the chosen type.

- **Probe page charts are drawn in the browser, Grafana-style.** The
  server-side SVGs were scaled to the page width, so they grew with the
  screen — a wide monitor showed five charts of 300+ px — and their only
  hover was the browser's native title. The server now sends each chart's
  data (`internal/web/chart.go`) and `static/charts.js` draws it at the size
  it is shown (180 px for latency, 150 px per node for web performance,
  140 px for the vitals): a crosshair with a dot on every series and a
  tooltip listing their values (phases and their total on the stacked
  chart), the same crosshair echoed on every chart of the page, a legend
  with mean, max and last that isolates a series on click, time ticks on
  round local hours, and breaks where data is missing. The hover and the
  isolated series survive the refresh. No dependency: a few
  hundred lines of plain JavaScript.
- **Failed checks show on the latency chart** as red ticks on the time axis
  — an outage was invisible there, since a failed check has no latency.
  The tooltip folds identical failures ("×5 · 23:18–23:26").
- **An agent can be renamed** from its admin form, with its history: results,
  incidents, rollups, timings, references, vitals, service membership and
  deployments move to the new name in one transaction (a name already used,
  or with history, is refused). The hub tags an agent's results with this
  name, so nothing changes on the agent. Agents now list without regard to
  case, after this node — "Paris DC" no longer sorts before "hub".
- The chart tooltip keeps the legend's order (this node first) instead of
  sorting nodes by value, which shuffled them as the pointer moved.
- **Detail pages refresh every minute** instead of every 10 seconds, and no
  longer jump: the fragment keeps its height until the new charts are drawn
  (a page that shrank for a frame made the browser move the scroll), and
  open or closed `<details>` stay as the reader left them.
- **Auto-services list their nodes in node order** — this node first, then
  its agents — instead of a byte sort that put "Paris DC" before "hub".
- Web performance shows its nodes side by side when there is room; panel
  explanations moved behind an (i) next to the title; tables are denser.

### Fixed

- **The hub had become slow: its database was never analysed.** Without
  SQLite's statistics, every "latest result per probe" or DISTINCT query read
  the whole results index — 250 ms for the down-now count on every page,
  100 ms per node on every dashboard refresh (every 10 s, per open tab),
  450 ms for the auto-services every 30 s — and all of it on the single
  connection, so inserts and other requests queued behind. Measured on a
  30-day copy of 6M results: the dashboard fragment went from 480 to 55 ms,
  a detail page from 260 to 5 ms, an insert's worst wait under load from
  440 to 19 ms. The database is now analysed when it opens (sampled: 0.2 s;
  a failure only logs) and after each hourly prune. The duplicate `stats_hourly` index (same
  columns as its primary key) is dropped.
- **A database error on the hub could wipe probes on an agent.** The hub
  dropped from an agent's probe set any probe it failed to read, as if
  deleted, and the agent removes a dropped probe with its history. Only a
  probe that is really gone is dropped now; any other error fails the
  request, and the agent keeps what it runs.
- **An agent checks the YAML it is pushed, not only its envelope**: the
  probe that runs is the YAML's, so its type and name must be the ones the
  agent accepted (a postgres probe announced as http is refused). A refused
  probe already on the agent is kept as it was.
- Expired sessions are pruned hourly (they were never removed); a
  Prometheus check reads at most 32 MB of metrics and says so when an
  exporter sends more, rather than reporting a missing series.
- **Login is throttled.** Each attempt costs a PBKDF2 run, and nothing
  bounded them: parallel POSTs could guess passwords and saturate the hub's
  CPU at once. At most two verifications now run at a time; an account that
  failed 10 times in 15 minutes is refused (429) until the window passes,
  without affecting other accounts — the hub is behind a proxy and does not
  see client addresses, so the limit is per account. The block is checked
  again once a verification slot is held, so a burst of parallel guesses
  gets no more through than the cap plus the two in progress. Failures are
  logged (`login failed`; `login refused` once per block), and the form's
  body is capped at 4 KiB. The flip side: anyone can lock an account for 15
  minutes with 10 wrong passwords; open sessions and API tokens keep working.
- **A service mixing clients' probes showed them all to each client.** A
  service is placed under the group of its first local member, and its card
  and page list every member: one made of an acme probe, a foo probe and an
  internal one was visible to acme, with foo's and the internal probe's
  names, errors and incidents. A scoped account now sees a service only if it
  may see every member — a member the hub does not define, such as an
  agent's own probe or a disabled one, counts as outside. The client's own
  probes in a hidden service then show on their own.
- **A drift form's return path could leave the site**: `back=/\t/evil.example`
  passed the check, and browsers, which drop tabs from a Location, went to
  `//evil.example`. Control characters are refused, and the path must parse
  with no scheme and no host. The agent token of `/api/results` is compared
  in constant time.
- **Public status pages showed the checks' error messages** in the bars'
  tooltips, to anyone: a failed HTTP check's error holds its URL with the
  query, an internal address and port (`dial tcp 10.…`), a database's error.
  A public tick now says when and how fast, not why.
- **A failed alert could write its key to the journal.** On a network error,
  Go's HTTP client reports the whole URL — and Free Mobile's API key travels
  in its query (`?pass=…`), a Signal gateway may hold `user:password@`, the
  heartbeat URL is the dead-man's-switch secret. These errors now say what
  went wrong without the URL, in the journal and in the admin's "Send test".
  A shoutrrr service's error (telegram, Slack, webhooks) may quote the
  request with the token in its path or query: what came from the alert
  URL's userinfo, path segments and query values is masked in it.
- **Saved URLs holding a credential are no longer shown**, like tokens: a
  shoutrrr URL (`telegram://TOKEN@…`) or a fallback gateway with a user or a
  query is held back by the alert editor, shown masked as the placeholder,
  and kept when saved empty — a box removes saved fallback gateways. The
  agent editor no longer writes the agent's token into the page either.
  Admin pages are sent `Cache-Control: no-store`.
- **Cross-site requests are refused.** A page on another site could make an
  admin's browser post to eyoRadar with their session — create a user, a
  probe, change an alert — since nothing but the cookie's SameSite=Lax stood
  in the way (any host of the same domain counts as the same site). The hub now
  refuses a cross-origin POST (Go's `CrossOriginProtection`, on
  `Sec-Fetch-Site` and `Origin`); agents and API clients send neither and are
  unaffected. No page can be framed any more (`X-Frame-Options`,
  `frame-ancestors`), public status pages included: a site showing our status
  will read it through the API with a token, not frame the page. Pages also
  send `nosniff` and a same-origin referrer.
- **`/static/` served the whole embedded tree**: `/static/%2e%2e/templates/…`
  returned the templates' source, and `/static/` listed the directory. It now
  serves the static directory only, without listings.
- **Changing the time window twice on a detail page** did nothing the second
  time, until the next minute's refresh: the window menu is inside the
  fragment htmx replaces, and the trigger stayed bound to the replaced menu.
  The page now listens on its container, for changes of that menu only (an
  edit in the drift form still never refreshes the page under the reader).

## [2026.10.2] - 2026-10-07

### Added

- **Core Web Vitals from an external lab worker** (`vitals: 1h` on an http
  probe; `GET /api/vitals/targets`, `POST /api/vitals/results`, token scope
  `vitals`). A client asked to catch a release that ships a huge unoptimised
  image or images without dimensions — invisible to the server time, since
  LCP and CLS only exist in a browser. Rather than weigh eyoRadar down with
  Chrome, a separate worker (the `pagespeed` project, in a container beside
  the hub, never on probes) loads each page three times with Lighthouse's mobile
  profile and Google's `web-vitals`, and reports medians, page weight, the
  heaviest image and the images without width/height. eyoRadar learns a
  reference and warns on LCP drift, CLS leaving the good band, page-weight
  drift, and — from the very next run — new images without dimensions. The
  probe page shows the figures in Google's bands, the LCP over time and the
  culprits; a reset restarts both the server-time and the vitals references.
  API token scopes are no longer pre-checked: a worker's token gets `vitals`
  only.

### Fixed

- `make build` with macOS make (3.81): before GNU make 4.3, a `#` inside
  `$(shell …)` starts a comment, so the version extraction broke the build.

## [2026.10.1] - 2026-10-07

### Added

- **Admin API with named tokens** (`/admin/tokens`, `GET/PUT/PATCH
  /api/admin/probes`). Bulk changes — `cache_bust` on fourteen client probes —
  meant fourteen trips through the admin form, and the only scriptable path
  was editing the YAML stored in SQLite by hand, which skips validation and
  the live reload. A token (shown once, stored as a SHA-256, scoped, logged by
  name, revocable) now drives the admin form's own path: a `PATCH` sets or
  removes top-level fields and keeps the rest of the document (order,
  comments, quoting), a refused document answers 422 and changes nothing.
  The same tokens will carry the release markers a client's CI sends.
- **The running release in the footer**, for logged-in users only (a public
  page has no reason to tell which build it runs). A build between releases
  shows the commit Go embeds from the git checkout — `Unreleased (dd28cbb)` —
  so what a node runs is read, not guessed; `-version` and the startup log
  line say the same.

## [2026.10.0] - 2026-10-07

### Added

- **Drift alerts on web performance.** Each http probe with `timings` learns
  its own reference over a 24h observation (medians per phase, on its usual
  cache state, with the server time's noise); then the median server time of
  the last 2h is compared to it and a drift beyond +20% sends a `PERF DRIFT`
  warning — no incident, no uptime impact — and `PERF DRIFT CLEARED` when it
  returns. No absolute threshold to invent per site. Calibrated on the first
  day of production timings: no day/night effect (day/night medians within
  0.92–1.03), p90 within 10% of the median, hence a plain median. The drift
  must also exceed twice the measured noise and 10 ms (on a 4 ms cached page,
  +20% is noise) and clears under 80% of its trigger (no flapping). It is
  judged from the node closest to the site only: from a far node the server
  time is mostly network (museum: 4 ms from the hub, 263 ms from Canada) and
  one regression would warn once per node. The percentage is tunable per group
  or per probe by anyone who can see the probe — a client account owns its
  thresholds — with who and when shown; a reset relearns the reference after
  an accepted change. Admins tune every parameter in `/admin/perf`, which also
  lists the references and thresholds. The detail page shows the reference per
  phase, the current drift, and warns when the measurement goes through
  redirects (each hop adds a connection and a server time). A "How this
  alert works" box spells out the four steps with the probe's live values
  (interval, cache_bust, observation, recent window, judged node, threshold,
  floor, hysteresis), so a client reads what its alert actually does.
- **Alert routing by group** (`/admin/alerts` → *Routing by group*,
  `alert_routes:` in YAML). A route sends the alerts of a category, or of one
  group in it (`clients/globex`), to its channels — in addition to the default
  channels, or instead of them. A client's probes reach the client's Slack
  without an `alerts:` list on each probe, which nobody keeps up to date as
  probes come and go. Precedence: the probe's own list (even `[]`), then the
  group's route, then the category's, then the defaults. Selectors are the
  ones of the user scope (the same tab and group a client account is limited
  to). Checked against the live channels before saving, and the page counts
  the probes each route covers so a misspelled group shows `0`. On the
  production hub no probe carried its own list, so a route applies to all of
  a group's probes as soon as it is saved.
- **Admin probe list: category column and sortable columns.** Click Name,
  Type, Category, Group or State to sort (again to reverse); the choice
  survives the reload that follows enable, disable and delete.

- **Web-performance timings on `http` probes** (`timings: 15m`, optional
  `cache_bust: true`). At that interval, apart from the availability check, a
  cold measurement — new connection, whole page read, redirects followed —
  broken down into DNS, connect, TLS, server time and transfer, with status,
  protocol, size and cache headers (`X-Drupal-Cache`, `X-Cache`, `Age`…). The
  detail page stacks the phases over time per node, with p50/p95. Stored in
  their own table (results retention), never touching status, uptime or
  alerts. Agents measure and report them; **upgrade agents before deploying a
  probe with `timings`** — an older agent rejects the unknown field.

- **`websocket` probe type**. It speaks the protocol end to end:
  a handshake whose `Sec-WebSocket-Accept` is verified against the key sent,
  a ping that must be answered by a pong, then a clean close (1000). An
  `http` probe forging the upgrade headers only saw the `101`, then dropped
  the TCP connection — the server logged an abnormal closure (`1006`) on
  every check, and a proxy relaying the upgrade to a backend that never
  speaks websocket went unnoticed. `url` takes `ws(s)://` or its `http(s)://`
  spelling, handshake headers left over from an `http` probe are ignored, and
  `cert_expiry_warn` behaves as for `http`. Deployable to agents; **upgrade
  the agents before switching a deployed probe to this type** — an older
  agent refuses the unknown type.
- **Per-user scope.** A plain user can be restricted to categories or single
  groups — `clients/acme, clients/foo`, `internal` for probes without a
  category — from `/admin/users`. Everything the dashboard shows goes through
  it: cards, tab and banner tallies, the header "down now" flag, incidents,
  node pages (the nodes strip is hidden), and detail pages, which answer 404
  rather than 403 so a probe's existence is not confirmed. A probe the scope
  cannot place (an agent's own probe, not defined on the hub) stays hidden.
  Empty scope = everything, so existing accounts are unchanged; admins always
  see everything. Takes effect on the user's next request.

### Changed

- **Consolidated service alerts follow their members' channels.**
  `DIVERGENCE` and `CONSOLIDATED UP/DOWN` went to the default channels,
  whatever the members used: a client's multi-node service alerted the
  operators but never the client. They now go to the union of the members'
  channels (the defaults only when no member is configured on the hub).
- **Dashboard redesign, in the spirit of Grafana.** Full-width layout on a
  near-black canvas with flat panels: a stat row atop the dashboard (probes,
  up, warnings, down, open incidents), groups as collapsible rows (a collapsed
  row stays collapsed across refreshes) over a responsive grid of panels, each
  showing its 24h uptime colored by threshold (green from 99.9%, orange from
  99%, red below), its latency and a contiguous state timeline. Services now
  carry their consolidated 24h uptime. Detail pages open on a stat row
  (status, latency, 24h/30d/1y uptime) with the time window picker top right,
  and the latency chart gains a gradient fill. Sans-serif UI with tabular
  figures; color is reserved for state, blue for actions. The public status
  pages, login and admin follow the same look, and narrow screens get a
  single-column layout.
- **The detail page always lists the failed checks.** A service at 99.58%
  over 24h showed its last 25 checks — all successes — under "Recent checks",
  so nothing explained the dent in the uptime. An **Errors** table now leads
  on every window: the failed checks with their message, over the chart
  window but never less than the 24h of the uptime figure (a 6h window still
  shows the night's failures). "Recent checks" moves below it, folded, on
  short windows only. Same partial index as before, so no extra cost.
- **One warning banner per condition, not per node.** A multi-node service
  whose three probes all saw the same near-expiry certificate showed three
  identical banners. The detail page now groups warnings by message: a
  condition shared by every node shows once without node names; a subset is
  named after the message (`… · hub, ns`); messages that differ between nodes
  keep their own banner, so an edge serving an older certificate stands out.

## [2026.9.1] - 2026-09-10

### Changed

- **Warnings, aligned with upstream Gjallar 0.11** (its fix of the issue we
  reported): `WARNING` is now notified after `failure_threshold` consecutive
  warning checks and `WARNING CLEARED` on the first clean pass — a flapping
  condition no longer spams, a stable one is notified once. Partial packet
  loss on a `ping` probe is a warning (amber, notified) instead of a silent
  message. The state is seeded from the last stored result, so a restart or
  reload never notifies a warning twice while a warning that began during the
  downtime is still notified. A service coming back already in a warning
  sends one `UP` message carrying it. The condition is shown on the dashboard
  card, as a banner on the detail page, in amber history ticks, and group /
  category tallies count warnings apart ("3/3 up · 1 warning").

### Fixed

- A probe in the `warn` state was counted neither up nor down in the group
  and category tallies, so a group with a warning read "2/3 up" in red as if
  something were down. A warning is up.

## [2026.9.0] - 2026-09-08

### Fixed

- **A certificate nearing expiry warns instead of failing**.
  `cert_expiry_warn` said "warn" but declared a working service DOWN on every
  node, opened incidents, burned retries on a condition no retry can fix and
  dented the availability figures. Results now carry a **warning** flag
  (additive column, history preserved): a certificate inside the window keeps
  the service **UP** — amber `warn` state on the internal views, one
  notification when the warning starts and one when it clears, no incident,
  no retries, and no impact on any availability figure (raw, rollup, SLA
  report). Public status pages show the service simply up. Only an
  **expired** or invalid certificate fails the check — including, new, an
  expired one reached with relaxed verification. Agents report the flag in
  `/api/results` (older agents stay compatible).

## [2026.8.2] - 2026-08-22

### Added

- **SLA report on a probe group.** The `/admin/sla` target picker now offers
  the probe groups (a client's probes — e.g. one group per customer) next to
  the services. A group consolidates on two levels: within one probe, its
  nodes combine under the configured policy (a single vantage point's blip is
  not group downtime); across the group's probes it is **all-up** — the group
  counts as available only while every probe in it is, which is what a
  client-facing SLA means. Member rows, overlapping incidents and the
  auditable counters CSV work the same as for a service.

## [2026.8.1] - 2026-08-22

### Added

- **SLA report** (`/admin/sla`): consolidated availability per service and
  calendar month, computed with the **same policy as the live badge** from the
  exact hourly counters — plus per-node figures, the incidents overlapping the
  window, the measurement coverage (hours measured vs hours in the window), and
  a **CSV of the hourly counters** so every delivered percentage can be
  re-derived by its recipient.
- **`success_retention`** (default 30 days on fresh installs): raw successful
  checks are trimmed early — past a few weeks they serve no view yet are nearly
  all of the database. Raw failures keep the full stats window and the hourly
  SLA counters are retained as long as the longest of the stats and incident
  windows (never under a year), so **no uptime figure moves**. Existing
  databases keep the old behaviour until the setting is filled in.
- **`-backup <path>`**: a consistent, compacted copy of the whole database via
  `VACUUM INTO` — safe while the node runs (copying the file live silently
  misses the WAL), refuses to overwrite, cron-friendly.

### Fixed

- An explicit `retries: 0` on a probe now opts out of a non-zero global
  default instead of silently inheriting it (`retries` follows the `enabled`
  pattern: omitted = inherit).
- The retry sequence is bounded by the probe's interval, so a hard outage no
  longer stretches the recording cadence — which inflated count-based uptime
  and delayed threshold alerts. A sequence cancelled mid-retry (shutdown,
  reload, probe edit) is dropped instead of recording the very blip retries
  exist to absorb.
- The probe form kept losing the rename context after a validation error, so
  fixing the error and resubmitting created a duplicate probe (or silently
  overwrote an unrelated one).
- A probe rename and its definition upsert now commit as one transaction, the
  rename merges into leftover rows under the target name instead of aborting
  on a constraint error, and it no longer full-scans the results table while
  holding the write lock. Deletes purge every referencing table (hourly
  rollups, service memberships, status-page entries) instead of orphaning them.
- The configuration export omitted the new default retries and description, so
  a backup/restore silently disabled retries and blanked the description.
- The consolidated uptime window no longer folds pre-window minutes into its
  first hour bucket, which could make a service's 24h figure read worse than
  its worst member's.
- The nodes view counts a site's probes from the rollup plus recent raw
  results: probes on intervals above 6h no longer vanish from an active node's
  count, and deleted probes no longer linger in a silent node's count.
- A white-labeled `site_title` now replaces the hardcoded wordmark on the
  anonymous landing page.

### Changed

- The all-up/any-up/quorum consolidation policy is now implemented once
  (`config.ConsolidateRatios`); the live badge, the alert engine and every
  uptime figure resolve through it, so they can never disagree.
- Pruning runs in small batches with a WAL checkpoint after each pass, and
  databases created from this version on hand freed space back to the
  filesystem (`auto_vacuum` incremental; existing databases need a one-off
  `VACUUM` — restoring from `-backup` does it implicitly).
- Wide-window pages got cheaper: a partial index serves the Errors table
  (previously a walk over the whole healthy window), the per-node latency cell
  no longer fetches 100 raw rows to use one field, and the three service
  uptime windows are computed in a single rollup scan.
- Prometheus probes now show their target URL on detail pages, like http.
- The product name renders as written — **eyoRadar** — in the header and the
  landing hero (CSS no longer forces upper/lowercase), so a white-labeled site
  title keeps its casing too.

## [2026.8.0] - 2026-08-09

### Added

- **Consolidated availability on a service page**. The per-node rates
  answered "was it reachable from there?", never "was the service available?" —
  so a single transatlantic timeout read as service downtime. The Measurements
  table now leads with a **service** row: for each hour, every member's success
  ratio is combined with the **same policy as the live badge** (all-up / any-up /
  quorum), then averaged over the window, so the figure and the badge can no
  longer tell different stories. Node rows stay, relabelled as what they are —
  availability seen from that vantage point.
- **A project description** (`/admin/settings`), shown under the title on the
  anonymous landing page and on public status pages.

- **`retries` on a probe** (0-5, also as a global default in `/admin/settings`):
  a failing check is re-run before the failure is recorded, so a transient blip
  — a flaky resolver, a dropped packet — no longer lands in the history as
  downtime and skews the uptime figures used as SLA evidence. Only the final
  attempt is recorded; a failure that survives every retry says so in its
  message. `failure_threshold` still governs alerting, unchanged.

- On a **month/year window**, the detail page's "Recent checks" table becomes
  **Errors** — the failed checks of that window, with their message. Listing the
  last hundred checks only covers a few minutes, which says nothing over a long
  window; what matters there is when it broke and why. Windows up to 7 days keep
  the recent-checks list.

- **Renaming a probe keeps its history.** The probe name is the key everywhere,
  so renaming used to create a second probe and strand the old one's history.
  The editor now carries the probe being edited, and a name change renames it in
  one transaction — results, incidents, hourly rollups, service membership,
  status-page entries and agent deployments all follow. The name stays the
  cross-node correlation key, so multi-node consolidation is unaffected.
- Probe detail shows the target URL as a clickable link (http probes), to check
  the site by hand from the page.

- Fast wide chart/uptime windows via an **hourly rollup** table (`stats_hourly`)
  maintained by a background job, plus a **covering index** on results. A 1-year
  window on a 4-node service dropped from ~180 ms to ~1 ms of query time (and
  stays flat as data grows, instead of climbing into seconds at a year of raw
  results). Windows ≤ 24h still read raw data (always fresh); 7d/30d/1y read the
  rollup. Rollups are kept at least a year even if raw stats are trimmed shorter.

### Changed

- **New look: graphite & radar green.** Red is now reserved for trouble (down,
  alerts, failures); the brand, links, actions, active tab and focus use the
  logo's green on a neutral graphite ground.
- The anonymous landing page leads with the logo, the product name and a
  tagline, above the sign-in form, and credits Eyona, the GitHub source and the
  Gjallar fork in the footer.

### Fixed

- **The dashboard was scanning the whole results table on every refresh.** The
  node summary ran `COUNT(DISTINCT monitor), MAX(checked_at) GROUP BY site` over
  every row — ~1M rows on a live node, every 10 seconds, and growing with the
  one-year retention. It now asks per node over a bounded window, backed by a new
  `(site, checked_at)` index, with an exact fallback for a silent node.
  Dashboard render measured on a live database: **154 ms → 12 ms**.

Correctness and hardening from a code review.

- **Alert config is applied live.** The alert state cached each monitor's failure
  threshold, realert interval and channel routing at its first observation, so
  admin edits had no effect until restart. Threshold/realert/routing are now
  resolved from the live config on every result; a removed channel stops being
  used and a new one takes effect at once.
- **Incident duration after restart.** A restored open incident measured its
  outage from the restart time; it now uses the incident's real start.
- **Atomic store mutations.** Multi-statement admin changes (set-default-page,
  probe deletion, data purge) now run in a transaction, so a mid-operation
  failure or a bad target can't leave partial state.
- **HTTP hardening.** Server timeouts (Slowloris), bounded decoding of remote
  responses (poller, agent check-in, elasticsearch/carp) and a body-size cap on
  admin forms.
- **Login hardening.** Session cookie gets `Secure` on https (or via
  `secure_cookies`); login is constant-time whether or not the username exists;
  changing a password invalidates that user's existing sessions.
- **Ping latency** now records the actual round-trip time, not the wall-clock of
  the whole check. A `ping` with `count: 3` and `interval: 200ms` was reporting
  ~450 ms (2×200 ms of inter-probe spacing) instead of the real sub-millisecond
  RTT. Checks may now report a truer latency than the measured wall-clock
  (`check.LatencyReporter`); ping reports its average RTT. Existing history keeps
  the old inflated values until it ages out.

## [2026.7.0] - 2026-07-29

### Added

- Default retention is now **1 year** (was 30 days) for both stats and the
  incident history — Uptime-Robot-like SLA/legal evidence out of the box, still
  editable per node in `/admin/settings`. At a few dozen probes a year of raw
  results is well within SQLite's comfort zone. Existing databases keep their
  configured value; set it in `/admin/settings` to change it.
- Detail page: latency over time as one line **per node**. A multi-site target
  (service, or a probe deployed to agents) now shows a single latency chart with
  a colored line per node — y-axis in ms, time ticks, a legend and an
  end-of-line label — instead of a sparkline per site. The per-node measurements
  (status, latency, 24h/30d/1y uptime) are folded into **one compact table**, and
  incidents/recent-checks merge into single tables with a Node column, so the
  page stays short as nodes are added. Series colors are a colorblind-safe
  categorical palette validated against the dark surface.
- Category tabs on the dashboard. An optional `category` field on a probe (one
  level above `group`) splits the dashboard into top-level tabs — e.g. Internal,
  Clients — so only one category shows at a time. Each tab carries a health chip
  (green "N up" / red "⚠ N"); the header flag and the "down now" banner stay
  global so a problem is never hidden behind a tab. The active tab lives in the
  URL hash and survives the auto-refresh. Uncategorized probes fall into a
  default tab, and tabs appear only once a probe is categorized (existing
  dashboards are unchanged).
- Deploy a probe to external agents. In the probe editor, tick which agents
  should also run a probe, to watch the same public target from several vantage
  points (a consolidated service forms automatically). Agents pull their
  assigned probes on a check-in they initiate (`GET /api/assigned`, authenticated
  with the token the master already uses to poll them), and reconcile a managed
  probe set without touching their own local probes. Only `http`, `imap`, `smtp`,
  `pop` and `ping` are deployable — never types carrying credentials or internal
  coupling — and any password is stripped before the probe leaves the network;
  enforced on both ends. Agents gain a `hub_url`, and may now start with no local
  probes of their own.
- Highly-available alert delivery (part A), see [docs/HA.md](docs/HA.md):
  - Signal gateway failover — an alert channel takes `fallback_urls`, alternate
    gateways tried in order, so a dead gateway host never swallows an alert.
  - Every alert links back to its source node when `public_url` is set.
  - An external dead-man's-switch — set `heartbeat_url` and the node pings it
    every minute; if eyoRadar dies, that independent watcher raises the alarm.

### Docs

- `docs/HA.md` documents the HA model: the brain/mouth failure domains, why
  alert failover is fail-loud (not quorum), a per-scenario "who alerts" table,
  the internal/external reachability constraint on failover, and the planned
  part B (an agent takes over the alert engine when the master is unreachable).

## [0.11.0] - 2026-07-24

### Added

- Configuration export (`eyoradar -export full|probes`, and a download from
  `/admin`). **full** snapshots the managed configuration — settings, alert
  channels, agents, probes, services and status pages — as YAML in the shape the
  loader seeds from, so restoring is just pointing a node with an empty database
  at the file. **probes** exports the probe definitions only (alert routing
  stripped), to bring up another node with a ready-made probe set. Node identity
  (listen, database, site, role, agent_token) is never exported: it is per-node.
  Services and status pages gained a YAML representation and a first-run seed so
  a snapshot is complete.
- Configurable, split retention. Raw check results (stats) and resolved
  incidents (the outage history) are now pruned on independent schedules, edited
  in `/admin/settings` — e.g. keep incidents a year (`8760h`) for a legal record
  while trimming raw stats shorter. Empty falls back to the node's `retention`.
- One-year uptime on the probe detail page, alongside 24h and 30d.
- "Down now" indicators: a compact header flag and a top-of-dashboard banner list
  probes whose latest check failed — catching a flapping probe that is down right
  now even when it never crosses the failure threshold to open an incident.
- Service detail page (`/service/{name}`): per-node history, latency and
  incidents for each member of a consolidated service.
- A **Send test** button in the alert editor delivers a test notification through
  the channel as configured.
- A **Duplicate** button in the probe editor opens a copy under a free name
  (`<name>-copy`), preserving the document; nothing is stored until saved.
- Opt-in auto-consolidation: `auto_service_by_name` derives a service for every
  probe name seen at two or more sites, without declaring each one.

### Changed

- Services on a public status page now show only the consolidated bar (green /
  split green-red / red); the member nodes and probe names stay private.
- Alert messages always name the originating node (`[site] monitor`).

### Fixed

- Disabling or deleting a probe no longer leaves its incident ONGOING forever: a
  disabled probe produces no "ok" to close it, so disabling now resolves its open
  incident. A hub reaps its copy of any monitor an agent stops reporting
  (disabled or deleted there), gated on staleness so a transient agent restart
  never wipes live data.
- An alert that reaches no notifier — empty default alerts and no per-probe
  `alerts`, or a reference to a channel that no longer exists — is logged as a
  warning instead of being dropped silently.

## [0.10.0] - 2026-07-22

### Added

- Runtime-managed configuration. The YAML file now carries only node identity
  (listen, database, site, role, agent_token, retention); everything else —
  site title, consolidation policy, defaults, alert notifiers, peer agents,
  probes and services — lives in the database and is edited from the admin UI
  (/admin/settings, /admin/alerts, /admin/agents, /admin/services), applied live
  with no restart. The file's managed sections seed the database on first run.
- Services: explicit cross-node associations. A service groups probe members
  (one internal plus external probes, even with different names) into a
  consolidated logical target. Consolidation and divergence alerts operate on
  services; the old "same monitor name across sites" join is removed.
- A poller supervisor reconciles hub→agent pollers live (add/edit/remove an
  agent from the UI without a restart), mirroring the checker supervisor.
- The anonymous home is now the default public status page (choose it from
  /admin/pages), with a nav to the other pages; with no status page it is the
  login screen. The dashboard is always private (no more public dashboard).
- Nodes view: a hub's dashboard shows each node (itself + polled agents) with
  connectivity (connected/stale), probe count and last-seen; a node page
  (/node/{site}) lists that node's probes with the access time (latency) and
  uptime measured from it. Service member badges show each member's latency.
- Per-monitor `enabled` (`enabled: false` imports a probe disabled), matching
  Benoît's native fork. Probe editor gains a per-type reference panel.

### Changed

- The project is now **eyoRadar**, a fork of Gjallar (see NOTICE). The alert
  engine and web layer read a live effective-config snapshot (atomic pointer);
  Engine.SetConfig/SetNotifiers apply changes under lock.

## [0.9.0] - 2026-07-08

### Added

- User accounts with two roles (`user`, `admin`) and cookie sessions. Passwords
  are hashed with the standard library `crypto/pbkdf2`; sessions live in SQLite.
  The first admin is created with `eyoradar -adduser <name>`. Authentication is
  dormant until the first account exists, so upgrades keep the public dashboard.
- Admin UI at `/admin`: manage users (create, reset password, change role,
  delete — with last-admin and self-delete guards) and manage probes.
- Runtime probe management: monitors are now stored in SQLite and can be added,
  edited (as a YAML document), enabled/disabled or deleted from `/admin/probes`,
  taking effect immediately without a restart. The config `monitors:` block is
  imported once on first run; the database is authoritative thereafter.
- Public status pages: admins curate pages at `/admin/pages`, each served at
  `/status/<slug>` (no login) showing a chosen subset of probes.
- Docker deployment: a multi-stage `Dockerfile` (static CGO-free binary on a
  minimal alpine runtime, non-root, `/healthz` healthcheck) and a
  `docker-compose.yaml` that keeps both the config and the SQLite data on the
  host filesystem via bind mounts (no docker volume).

### Changed

- The check pipeline is driven by a supervisor that reconciles running checker
  goroutines against the database on every change (and on SIGHUP).
- Ping self-test at startup is now a warning rather than fatal, since probes are
  dynamic.

### Dependencies

- Promoted `golang.org/x/term` to a direct dependency (masked password entry for
  `-adduser`); it was already present transitively.

## [0.8.0] - 2026-07-08

### Added

- Multi-site monitoring. The same binary runs as a `hub` (default) or an
  `agent` (`role`). Every result and incident carries a `site` (default
  `local`). An agent exposes its latest results on an authenticated
  `GET /api/results` (`agent_token`, bearer); a hub polls declared `agents:`
  and ingests their results tagged with each `site`.
- Consolidation per monitor across sites (`consolidation`: `all-up` default,
  `any-up`, `quorum`), with per-site badges on the overview and per-site
  sections on the detail page. Unreachable agents fade to `stale` after
  `stale_after` without affecting the rest.
- Consolidated alerting: per-site alerts are prefixed `[site]`, and the hub
  emits a distinct divergence / consolidated-status alert when sites disagree.
- New probe types: `smtp` (banner/EHLO, STARTTLS/SMTPS, `expect_banner`, cert
  expiry), `imap` and `pop` (banner + optional login, implicit TLS, cert
  expiry), `dns` (query a specific resolver for any record type; rule on answer
  count or first value), `carp` (OPNsense CARP VIP state via its API), and
  `bgp` (session state via a routing-daemon exporter, or a minimal TCP:179
  reachability probe in `mode: active`).

### Changed

- SQLite schema gains a `site` column on `results` and `incidents`, migrated
  idempotently in place; existing databases keep working (old rows are `local`).

Backward compatible: a config with no `role`/`site`/`agents` behaves exactly
like the previous single-instance eyoRadar.

### Dependencies

- Added `github.com/miekg/dns` (pure Go), used by the `dns` probe.

## [0.7.0] - 2026-07-06

### Added

- Elasticsearch check type (`type: elasticsearch`): index freshness measured
  as hours since `max(timestamp_field)`, evaluated against a rule (e.g. "< 3").
  Fields: `url`, `index`, `timestamp_field`, `rule`.

## [0.6.0] - 2026-07-06

### Added

- `-check` flag: validate the configuration (monitors, rules, alert URLs)
  and exit without running any check or sending any alert.

## [0.5.0] - 2026-07-05

### Added

- Redis check type (`type: redis`): TCP connect, optional `AUTH`, `PING`
  must answer `+PONG`. Fields: `host`, `port` (default 6379), `password`.

## [0.4.0] - 2026-07-05

### Added

- Signal alerts (`type: signal`) through any signal-cli-rest-api compatible
  gateway: POST to `/v2/send` with sender `number` and `recipients`.

## [0.3.0] - 2026-07-04

### Added

- Monitor groups: an optional `group` field on monitors; the status page
  shows grouped monitors under a header with an up/total count.

## [0.2.0] - 2026-07-04

### Added

- `${VAR}` environment variable expansion in the config file, for secrets.
  Startup fails if a referenced variable is undefined.
- `realert` option (defaults or per monitor): "still down" reminder alerts at
  the given interval during long outages.
- Configuration reload on SIGHUP (`systemctl reload eyoradar`). A broken new
  config is rejected and the running configuration is kept.
- GitHub Actions CI (vet, test, build).

### Changed

- The embedded logo is now 128 px (~14 KB instead of ~1 MB), shrinking the
  binary and the page weight.

## [0.1.0] - 2026-07-04

### Added

- Monitors: HTTP/HTTPS (status code, body regex, TLS certificate expiry),
  PostgreSQL, Oracle, ICMP ping, Prometheus metrics.
- Rule language: `> N`, `>= N`, `< N`, `<= N`, `== x`, `!= x`, `~ regex`, `rows > 0`.
- Status page (html/template + HTMX, black & red theme) with uptime bars,
  latency sparkline and incident history.
- SQLite storage with configurable retention.
- Alerting via shoutrrr (Telegram, SMTP, ntfy, Discord, Slack, webhooks, ...)
  and the Free Mobile SMS API, with failure thresholds and recovery notifications.
- Single static CGO-free binary; YAML configuration; systemd unit example.
