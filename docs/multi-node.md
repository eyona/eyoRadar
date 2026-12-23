# Multi-node deployment

**English** · [Français](fr/multi-node.md)

eyoRadar is built to watch your services from **several vantage points at
once** — inside your network and out on the Internet — and fold them into one
status. This guide takes you from nothing to a working **hub + two agents**
constellation, then to deploying probes across it.

If you only need a single instance, the [quick start](guide.md#quick-start)
is enough; come back here when you add a second node.

## Concepts in one minute

| Term | Meaning |
|---|---|
| **node** | one running eyoRadar binary, with its own SQLite database and admin UI |
| **hub** (`role: hub`) | the master: polls agents, consolidates, runs the alert engine |
| **agent** (`role: agent`) | a pure sensor: runs probes, exposes results, sends no alerts |
| **site** | the label a node tags its own results with (`site: edge1`) — the key that ties a target across nodes |
| **service** | one logical target consolidated from members at several sites (internal + external) |
| **consolidation** | how a service's members combine: `all-up` / `any-up` / `quorum` |

Two rules make the whole model click:

1. **Each node is administered on its own.** Probes, alerts, agents, services and
   settings live in that node's database and are edited from *its* `/admin`.
   Redeploying a node never rewrites them.
2. **The config file carries only node identity.** `listen`, `database`, `site`,
   `role`, `agent_token`, `hub_url`, `public_url`, `heartbeat_url`,
   `secure_cookies`, `retention`.
   Everything else is a first-run seed, ignored afterwards.

## Topology

```mermaid
flowchart TB
  subgraph hubhost["Hub host (inside the network)"]
    HUB["eyoradar · role: hub · site: hub"]
  end
  subgraph edge1["Agent host — e.g. a home/colo box"]
    AG1["eyoradar · role: agent · site: edge1"]
  end
  subgraph ca["Agent host — e.g. an overseas VPS"]
    AG2["eyoradar · role: agent · site: edge2"]
  end

  HUB -->|"GET /api/results (bearer token)"| AG1
  HUB -->|"GET /api/results (bearer token)"| AG2
  AG1 -.->|"GET /api/assigned (check-in)"| HUB
  AG2 -.->|"GET /api/assigned (check-in)"| HUB
```

Solid arrows = the hub **pulling results** from each agent. Dashed arrows = each
agent **checking in** to pull the probes the hub deploys to it. Both use the same
per-agent shared token.

## Step 1 — Build once

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o eyoradar .
```

One static, CGO-free binary. Copy the *same* binary to every host (a control host
+ Ansible works well; see [guide](guide.md#deploy-native-binary--systemd)).

## Step 2 — Generate a token per agent

Each agent needs a bearer token, shared with the hub. It is the credential the
hub sends when polling, and the agent sends when checking in. **One token per
agent, all different:**

```sh
openssl rand -hex 32     # run once per agent, keep the output
```

> Keep the token in the environment, not the YAML: reference it as
> `${AGENT_TOKEN}` and provide it via a systemd `EnvironmentFile`. A token pasted
> identically onto two nodes, or drifting between the hub's record and the agent,
> is the classic "agent unreachable / 401" bug.

## Step 3 — Write the node-identity files

Only identity goes in the file. Everything else is managed in `/admin` later.

**Hub** — `/etc/eyoradar/eyoradar.yaml`:

```yaml
listen: ":8080"
database: "/var/lib/eyoradar/eyoradar.db"
site: "hub"
role: "hub"
public_url: "https://eyoradar.example.com"   # links appear in alerts (optional)
```

**Agent `edge1`** — `/etc/eyoradar/eyoradar.yaml`:

```yaml
listen: ":8080"
database: "/var/lib/eyoradar/eyoradar.db"
site: "edge1"
role: "agent"
agent_token: "${AGENT_TOKEN}"               # from EnvironmentFile
hub_url: "https://eyoradar.example.com"       # to pull probes the hub deploys
public_url: "https://edge1.example.com"        # optional, for alert links
```

The second agent `edge2` is identical with its own `site`, `agent_token` and
`public_url`. An agent may start with **no `monitors:` at all** — it can receive
every probe from the hub.

Install `deploy/eyoradar.service`, then create the first admin on each node (this
turns on authentication):

```sh
eyoradar -config /etc/eyoradar/eyoradar.yaml -adduser admin
```

## Step 4 — Register the agents on the hub

On the **hub**, go to **`/admin/agents`** and add each agent:

| Field | Value |
|---|---|
| `site` | the agent's own `site` (e.g. `edge1`) — must match exactly |
| `url` | the agent's base URL, e.g. `https://edge1.example.com` |
| `token` | the **same** token the agent has as `agent_token` |
| `poll_interval` | how often to pull results (default: `defaults.interval`) |
| `stale_after` | when to fade the site to `stale` (default: 3 × poll interval) |

The hub starts polling immediately — no restart. Within a poll interval the agent
appears in the hub's **Nodes** strip as `connected`.

### Verify the pairing

From the hub host:

```sh
curl -H "Authorization: Bearer $AGENT_TOKEN" https://edge1.example.com/api/results
```

- **200** + a JSON payload → paired. The hub's dashboard shows `edge1`.
- **401** → the token on the hub's agent entry ≠ the agent's `agent_token`. Fix
  one to match the other (they are a single shared secret).
- **connection refused / timeout** → network/firewall between hub and agent, or
  the agent isn't listening. The hub can reach the agent, remember — not
  necessarily the reverse.

## Step 5 — Deploy probes across the constellation

You now have two ways to get a target checked from several sites.

### A. Deploy a hub probe to agents (recommended for public targets)

Create the probe on the hub, and in the editor's **Deploy to external nodes** box
tick `edge1` and `edge2`. On their next check-in the agents create and run it, the
hub consolidates the three views into a **service**, and you have inside +
outside coverage of one public target in a few clicks.

Only `http`, `websocket`, `imap`, `smtp`, `pop`, `ping` and `tcp` are deployable, and any password is
stripped before the probe leaves the hub — internal-only probes (databases,
private services) **never** leave the network. See the trust boundary in
[HA.md](HA.md#a-hard-constraint-internal-vs-external-reachability).

### B. Define probes locally on each node

Give each node its own probes (via its `/admin/probes`) and let the hub tie them
together into a **service** in `/admin/services`, or turn on `auto_service_by_name`
(hub `/admin/settings`) to auto-consolidate every probe name seen at ≥ 2 sites.

### Reading a consolidated service

```mermaid
flowchart LR
  I["internal probe<br/>site: hub"] --> S{{"service: payments"}}
  E1["external probe<br/>site: edge1"] --> S
  E2["external probe<br/>site: edge2"] --> S
  S --> V["consolidated status<br/>+ divergence alert"]
```

- internal **UP**, external **DOWN** → the service runs but is unreachable from
  outside (network / firewall / external DNS). The hub emits a **divergence**
  alert — often the most actionable signal.
- internal **DOWN**, external **DOWN** → the service is dead.

## Docker instead of systemd

Every node can run from the included `Dockerfile` / `docker-compose.yaml` (config
and SQLite stay on the host via bind mounts). The identity file, tokens and admin
bootstrap are the same; see the [Docker section](guide.md#docker-alternative).
`ping` monitors need the `sysctls` / `cap_add` shown in `docker-compose.yaml`.

## High availability

Once the constellation is up, make **alert delivery** resilient — a Signal
gateway per node with failover, an external dead-man's-switch, and agents that
alert when the hub itself is down (`hub_watch`, on by default). That is its own guide:
**[docs/HA.md](HA.md)**.

## Troubleshooting

Real issues you are likely to hit, and what they mean:

| Symptom | Cause | Fix |
|---|---|---|
| Agent shows `401` when polled | hub's stored token ≠ agent's `agent_token` | make them the same secret (one per agent, in `${AGENT_TOKEN}`) |
| Agent `connection refused` | agent not listening / firewalled from the hub | open the port hub→agent; check `listen` |
| A pushed `ping` probe fails with `socket: permission denied` | the agent process can't open an ICMP socket | grant `CAP_NET_RAW` (systemd `AmbientCapabilities=CAP_NET_RAW`) or set the sysctl — see [guide](guide.md#ping-permissions) |
| SMTP (`:25`) probe times out from a cloud VPS | the provider blocks outbound port 25 (anti-spam) | ask the provider to lift it, or check the MX from a node that allows 25 |
| A disabled/removed probe stays "down" forever | (fixed) it left a dangling incident | on current versions disabling resolves it and the hub reaps stale agent monitors |
| An alert never arrives, but the test button works | no channel is *routed* to the probe | set default channels in `/admin/settings` or `alerts:` on the probe |
