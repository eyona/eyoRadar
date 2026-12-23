# Security policy

## Reporting a vulnerability

Please report security issues **privately** — do not open a public issue.

Use GitHub's [private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability)
("Report a vulnerability" on the Security tab), or contact the maintainer
directly. Please include a description, affected version, and steps to reproduce.
We aim to acknowledge within a few days.

## Security model

Understanding the trust boundaries helps you deploy eyoRadar safely.

### Authentication

- The web UI and dashboard require a login once the first admin exists
  (`-adduser`). Passwords are hashed with PBKDF2-SHA256; sessions are server-side
  (SQLite) behind an `HttpOnly`, `SameSite=Lax` cookie.
- `/status/<slug>` public pages, `/embed/<slug>` status modules, `/static`,
  `/healthz` are intentionally open.
- No page may be framed, except a status module by the sites it names
  (`frame-ancestors`). That list limits where it is shown, not who can read it.

### Hub ⇄ agent

- An agent exposes `GET /api/results` protected by a shared bearer token
  (`agent_token`). The hub sends that token to poll; the agent sends it to check
  in (`GET /api/assigned`). Use **one strong, unique token per agent**, provided
  via the environment (`${AGENT_TOKEN}`), never committed.
- Terminate TLS in front of each node (a reverse proxy); tokens travel in the
  `Authorization` header.

### The internal/external trust boundary

The hub sits inside your network and may monitor internal-only resources
(databases, private services). **These never cross to an external agent:**

- Only `http`, `websocket`, `imap`, `smtp`, `pop`, `ping` and `tcp` probes are deployable to agents —
  never `postgres`, `oracle`, `redis`, `carp`, `bgp`, `prometheus` or
  `elasticsearch`, which carry credentials or internal-infrastructure coupling.
- Any password on a deployed probe is stripped before it leaves the hub.
- The rule is enforced on **both** ends (the hub won't serve it, the agent won't
  run it).

See [docs/HA.md](docs/HA.md#a-hard-constraint-internal-vs-external-reachability)
for the full rationale.

### Secrets

- Config values may reference environment variables (`${VAR}`); keep secrets in a
  systemd `EnvironmentFile`, not in the YAML.
- A **full** configuration export (`eyoradar -export full`) contains whatever
  secrets the database holds. Treat the output as sensitive; a value stored as
  `${VAR}` stays a reference rather than being expanded.

### Signal gateway

`signal-cli-rest-api` has no built-in authentication — run it on a trusted
network and/or put an authenticating proxy in front (credentials embed in the
gateway URL as HTTP Basic). See [`eyoradar.example.yaml`](eyoradar.example.yaml).
