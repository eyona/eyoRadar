<p align="center"><img src="internal/web/static/logo.svg" alt="" width="110"></p>
<h1 align="center">eyoRadar</h1>
<p align="center"><strong>Is your service down, or just unreachable from where you stand?</strong></p>
<p align="center">The open-source, self-hosted alternative to UptimeRobot:<br>your services as the outside world sees them, next to the monitoring you already run.<br>One binary, one SQLite file per node, nothing else to run.</p>
<p align="center"><b>English</b> · <a href="README.fr.md">Français</a></p>

<p align="center">
  <img src="https://img.shields.io/badge/license-MIT-8b8b95" alt="MIT">
  <img src="https://img.shields.io/badge/go-1.27-8b8b95" alt="Go 1.27">
  <img src="https://img.shields.io/badge/binary-static%20·%20CGO--free-8b8b95" alt="static binary, no CGO">
</p>

![Dashboard: a strip of figures, the nodes, and one compact card per probe; only the probe that is down is red](docs/images/dashboard.png)

Your monitoring stack knows your servers from the inside: load, disks, switches.
It is badly placed to say what your users see. eyoRadar checks your services **from
the outside**, from as many places as you want, and compares with the view from
inside. When the two disagree, you know where to look:

| Inside | Outside | What it means |
|---|---|---|
| up | up | all is well |
| **up** | **down** | it runs, but nobody can reach it: firewall, route, public DNS |
| **down** | **down** | it is dead |

## Where it fits

eyoRadar **does not replace Zabbix, Observium, Prometheus or whatever watches your
infrastructure**. It sits next to them and answers another question: "can people
reach it, from where, and since when?". That is the job usually given to
UptimeRobot or a similar service, on machines you choose and with data you keep.

| | Your monitoring stack | eyoRadar |
|---|---|---|
| Looks at | servers, network gear, metrics | services, as a user reaches them |
| From | inside | outside, and inside to compare |
| Says | why it is slow or full | whether it answers, for whom, since when |

## Why eyoRadar

- **Nothing to operate.** One static binary and one SQLite file per node. No
  broker, no external database; the hub and its agents are the same program.
- **Quiet when all is well.** The dashboard is grey until something is wrong, so
  orange and red mean something. Alerts wait for confirmation, warnings are not
  outages, and planned work has its maintenance windows.
- **Alerts that still arrive on a bad day.** Signal gateways on several nodes with
  failover, agents that alert when the hub itself disappears, and a heartbeat for an
  external dead-man's-switch.
- **Made to be shown to clients.** Each client sees only its own probes, gets alerts
  in its own channel, and can have a public status page and an SLA report whose
  hourly counters are there to check.

## What you get

- **15 probe types**: http, websocket, ping, tcp, dns, smtp, imap, pop, postgres, oracle,
  redis, elasticsearch, prometheus, carp, bgp. TLS expiry included.
- **Alerts** to Slack, Signal, SMS (Free Mobile) and everything
  [shoutrrr](https://shoutrrr.nickfedor.com/) speaks: Telegram, email, ntfy, Discord,
  webhooks…
- **Web performance that knows your normal**: each page learns its own reference, then
  warns when the server gets slower. DNS, TLS, server and transfer time apart, per node.
- **Import from Uptime Kuma**: probes, and up to a year of their
  [history](docs/guide.md#coming-from-uptime-kuma).
- **Status modules** other sites can show, only the ones you name.
- **Changes apply live**: probes, alerts, agents and users are edited in the admin
  UI, without a restart. An API with named tokens does the same for your scripts.

<details>
<summary><strong>More screenshots</strong></summary>

A service, seen from two nodes:

![Service page: status, uptime, latency seen from each node, web performance per phase](docs/images/detail.png)

The status module in three looks, and during an outage (here in French):

![Status modules: terminal, the same during an outage, light panel, one-line badge](docs/images/modules.png)

</details>

## Coming from Uptime Kuma

Bring your probes and their past with you:

```sh
eyoradar -config eyoradar.yaml -import-kuma kuma.db          # shows what would be imported, writes nothing
eyoradar -config eyoradar.yaml -import-kuma kuma.db -apply   # imports
```

Uptime, latency and outages come along, as far back as Kuma kept them: up to a year.
Kuma's file is only read, and nothing already in eyoRadar is changed. A probe whose
settings have no equivalent arrives paused, with the reason. Notifications, status
pages and Docker monitors stay behind. SQLite databases of Kuma 1.x and 2.x;
[all the details](docs/guide.md#coming-from-uptime-kuma).

## Try it in a minute

You need [Go](https://go.dev/dl/) 1.27 or later. This opens the real interface on made-up data,
and probes nothing:

```sh
git clone https://github.com/eyona/eyoRadar && cd eyoRadar
go test -tags demo -run TestDemoServe -timeout 0 ./internal/web/   # http://127.0.0.1:8099
```

Then for real:

```sh
make build

cat > eyoradar.yaml <<'EOF'
database: "eyoradar.db"
monitors:
  - name: example
    type: http
    url: "https://example.com"
EOF

./eyoradar -config eyoradar.yaml -adduser admin   # asks for a password
./eyoradar -config eyoradar.yaml                  # http://localhost:8080
```

Add your probes from `/admin`. Docker, systemd and upgrades are in the
[guide](docs/guide.md#quick-start); a second point of view is one
[agent](docs/multi-node.md) away.

## How it fits together

```mermaid
flowchart LR
  ops(["📱 on-call"])

  subgraph LAN["Internal network"]
    HUB["HUB · master<br/>consolidation · alert engine · admin UI"]
    PRIV["Internal-only targets<br/>databases · private services"]
  end

  subgraph EXT["External vantage points (VPS)"]
    A1["Agent · site edge1<br/>probes + Signal gateway"]
    A2["Agent · site edge2<br/>probes + Signal gateway"]
  end

  PUB["Public targets<br/>websites · mail · DNS"]

  HUB -->|probes| PRIV
  HUB -->|probes| PUB
  A1 -->|probes| PUB
  A2 -->|probes| PUB

  HUB -->|poll /api/results| A1
  HUB -->|poll /api/results| A2
  A1 -.->|check-in: pull assigned probes| HUB
  A2 -.->|check-in: pull assigned probes| HUB

  HUB ==>|alerts · gateway failover| A1
  HUB ==>|alerts · gateway failover| A2
  A1 --> ops
  A2 --> ops
```

The hub polls its agents, consolidates and alerts. Agents call the hub to fetch the
public probes it gives them. Internal probes, and their passwords,
[never leave the hub](docs/HA.md#a-hard-constraint-internal-vs-external-reachability).

## Documentation

| | |
|---|---|
| **[Guide](docs/guide.md)** | every feature, installation, backup, API |
| **[Several nodes](docs/multi-node.md)** | a hub and two agents, step by step |
| **[High availability](docs/HA.md)** | alerts that arrive when a node is down |
| [Configuration](eyoradar.example.yaml) | every field, commented |
| [Changelog](CHANGELOG.md) · [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) | |

## Good to know

- eyoRadar runs in production at [Eyona](https://eyona.com), a French managed-hosting
  company that watches its own services and its clients' with it.
- Coming from UptimeRobot: you host it, so there is no quota on probes and your data
  stays with you, but the points of view are the machines you put agents on.
  eyoRadar is not affiliated with UptimeRobot.
- It is deliberately small: no metrics, no logs, no inventory.
- The hub is a single node. Agents tell you when it is gone, but they do not take over
  its work yet.
- The interface is in English; the documentation is in English and French.

## License

MIT, see [`LICENSE`](LICENSE). eyoRadar is a fork of
[Gjallar](https://github.com/brvier/Gjallar), Copyright (c) 2026 Benoît HERVIER,
also MIT: keep both copyright lines and the license text in any copy, binaries
and images included. See [`NOTICE`](NOTICE).
