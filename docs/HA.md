# High availability & alert delivery

**English** · [Français](fr/HA.md)

A monitoring system is only as good as its ability to *still alert you when part
of it is down*. eyoRadar follows the industry practice set by Prometheus
Alertmanager: **prefer a duplicate notification over a missed one** (availability
over consistency — no quorum), and lean on an **independent dead-man's-switch**
to answer "who watches the watcher".

This document describes the model and how to deploy it. It is written for a
hub + two agents, but the ideas scale to any number of nodes.

## Two independent failure domains

Alert delivery has two parts that fail independently — keep them separate in your
head:

| | Role | Fails when | Symptom |
|---|---|---|---|
| **Brain** | detects a problem and *decides* to alert | the hub (the only alerter) dies | no alert at all — nobody knows |
| **Mouth** | *delivers* the message | the node hosting the Signal gateway dies | the hub detects but cannot send |

You need HA for both. The mouth is simpler, so do it first.

```mermaid
flowchart LR
  HUB["HUB · alerting brain"]
  GW1["Signal gateway<br/>on agent edge1"]
  GW2["Signal gateway<br/>on agent edge2"]
  OPS(["📱 on-call"])
  DMS["External dead-man's-switch<br/>(healthchecks.io)"]

  HUB ==>|"1) try primary"| GW1
  HUB -.->|"2) failover"| GW2
  GW1 --> OPS
  GW2 --> OPS
  HUB -->|"heartbeat every 60s"| DMS
  DMS -.->|"pings stop → the hub is down"| OPS
```

## Layer 1 — Gateway HA (the mouth) — available now

Run a Signal gateway (`signal-cli-rest-api`) on **more than one node**, and give
the alert channel an ordered list of gateway endpoints. The sender tries them in
order and stops at the first that accepts the message, so a dead gateway host
never swallows an alert.

```yaml
alerts:
  ops:
    type: signal
    url:  "https://api:${SIGNAL_TOKEN}@gw-edge1.example.com/v2/send"   # primary
    fallback_urls:                                                   # tried in order
      - "https://api:${SIGNAL_TOKEN}@gw-ca.example.com/v2/send"
    number: "+33600000000"
    recipients: ["+33611111111"]
```

Also settable per channel in **/admin/alerts** ("Fallback gateways").

### One Signal account, two devices (no second phone number)

Signal has **no numberless accounts** — registration always needs a phone number
(usernames only *hide* your number, they don't replace it). But you don't need
*two* accounts for two gateways: a Signal account can have **several linked
devices**, exactly like Signal Desktop.

1. Register the number once on the first gateway (or reuse your existing account).
2. On the second gateway, **link it as a device** (`signal-cli link`, scan the QR
   from the primary Signal app). No second number.

A linked device can send even while the primary is offline — which is the whole
point for HA. (If you prefer fully isolated senders, use two numbers instead and
list both gateways; the only difference is which number the messages come from.)

## Layer 2 — Dead-man's-switch (is the brain alive at all?) — available now

The gold-standard answer to "what if the whole hub is dead" is an **independent**
watcher that expects a regular heartbeat and shouts if it stops — independent,
because a peer node can die in the same incident (correlated failure), an
external service can't.

Set `heartbeat_url` on the hub (and ideally each node) to a
[healthchecks.io](https://healthchecks.io)-style endpoint. eyoRadar pings it every
minute while alive; if eyoRadar dies or hangs, the pings stop and that external
service raises the alert.

```yaml
heartbeat_url: "https://hc-ping.com/<your-uuid>"
```

## Every alert names its source

Set `public_url` to a node's own base URL and every alert it sends ends with a
link back to it — so an alert tells you *which node observed it* and takes you
straight to that node's dashboard:

```yaml
public_url: "https://eyoradar.example.com"
```

## A hard constraint: internal vs external reachability

The hub sits **inside** the network and deliberately monitors resources that the
external agents **cannot** reach — databases, private services, management
interfaces — because those resources are firewalled off from the outside on
purpose. This asymmetry is a security boundary, and failover must respect it:

- **Failover never copies the hub's probes to an external node.** A backup node
  alerts using **only its own** probes. Pushing the hub's internal probe
  definitions to an outside box would be useless (the targets are firewalled)
  *and* a security regression (internal topology and credentials leaking across
  the trust boundary). Each node checks what it — and only it — can reach.
- **Therefore, while the hub is down, its internal-only probes are unmonitored.**
  That blind spot is unavoidable: nothing outside can see inside. So the
  "hub unreachable" meta-alert is not just "a node is down" — it also means
  **"internal-only monitoring is now dark; investigate"**. This is why the
  meta-alert matters even more than per-probe failover.
- **Services with an internal member degrade, they don't false-alarm.** A service
  that consolidates an internal probe (hub) with external probes (agents) loses
  the internal member's data when the hub is down. The agent alerts on the
  members it can still see and must **not** read the missing internal member as
  DOWN — absence of data across the boundary is not evidence of failure.

## The agents watch the hub — available now

Every agent checks in with its hub every 30 seconds (`hub_url`). When the hub
stops answering for 3 minutes, the agent sends **HUB UNREACHABLE** on its own
alert channels, then **HUB BACK** once the hub has answered twice in a row.
It is on by default wherever `hub_url` is set, and uses the agent's
`defaults.alerts` unless `hub_watch.alerts` names other channels.

```yaml
hub_watch:
  after: 3m          # default; at least 1m
  alerts: [signal]   # default: defaults.alerts
  # disabled: true
```

It is built to stay quiet:

- **A deploy says nothing.** A hub restart takes seconds, far below `after`.
- **One message per outage, one when it ends.** There is no reminder, and a lone
  answer in the middle of failures does not end the outage.
- **Only silence counts.** A network error, a timeout or a proxy's 5xx means the
  hub is gone. A 4xx is the hub itself refusing, for example a wrong token; the
  check-in log shows it, but it does not raise the alert.
- **A cut-off agent waits.** If the agent's own network is down, the message is
  retried at each check-in until a channel takes it.

Each agent alerts on its own, so with two agents you get the message twice: that
is two vantage points agreeing. To get it once, set `hub_watch.disabled: true` on
all but one. An agent whose path to the hub alone breaks will say so too; the
message names the agent, so a lone report reads as a path problem.

The agent keeps no notifiers otherwise (the hub owns alerting), so its channels
need their credentials in its own config. A dead-man's-switch (Layer 2) still
covers what this does not: every agent down at once.

## Layer 3 — Alerter failover (the brain) — planned

When the hub itself is down, a backup node takes over alerting. Design (which
already honours the reachability constraint above — each node only ever alerts on
its own probes):

- **Detection stays redundant** by using *services* (the same target checked from
  the internal node and an external one) — you already get two viewpoints.
- **Failover is fail-loud, not quorum.** A quorum would make a minority *go
  silent* — the exact failure we're trying to avoid (lose 2 of 3 nodes and the
  survivor must still be able to shout). So a surviving node alerts even at the
  risk of a duplicate.
- **The hub watch is the trigger.** An agent that can no longer check in with
  the hub (see above, already sending the "hub unreachable" message) enters
  failover.
- **No alert storms.** Each agent alerts only on *its own* probes, and agents'
  probes are disjoint by site → no duplicate per-probe alerts. The single
  "hub unreachable" meta-alert is de-duplicated best-effort (the highest-priority
  live node sends it) and reminds slowly; under a partition you may get it twice,
  which is intended.

Per-node failover alerting will be opt-in.

## Who alerts in each failure — target behaviour

| Failure | Who detects | Who delivers |
|---|---|---|
| A probe goes down | hub | hub → gateway list (Layer 1) |
| A gateway node dies | hub | hub → next gateway in the list (Layer 1) |
| The hub dies | every agent (hub watch) + external dead-man's-switch (Layer 2) | each agent's own channels |
| Hub + one agent die | dead-man's-switch + surviving agent | surviving agent (fail-loud) |
| Everything dies | external dead-man's-switch | the external service |

## Configuration reference

These are **node identity** (in the YAML file, per node — never seeded or
exported):

| Key | Purpose |
|---|---|
| `public_url` | this node's base URL; appended to alerts it sends |
| `heartbeat_url` | external dead-man's-switch to ping every minute |
| `hub_watch` | agent only: alert when the hub stops answering (`after`, `alerts`, `disabled`) |

Per alert channel (managed config, in the database / `/admin/alerts`):

| Key | Purpose |
|---|---|
| `fallback_urls` | ordered extra Signal gateway endpoints for failover |
