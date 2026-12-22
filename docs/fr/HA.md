# Haute disponibilité et acheminement des alertes

[English](../HA.md) · **Français**

Une supervision ne vaut que par sa capacité à *vous alerter encore quand une
partie d'elle-même est en panne*. eyoRadar suit la pratique établie par
Alertmanager (Prometheus) : **mieux vaut une notification en double qu'une
notification manquée** (la disponibilité avant la cohérence, sans quorum), avec
un **dispositif de l'homme mort indépendant** pour répondre à la question « qui
surveille le surveillant ? ».

Ce document décrit le modèle et son déploiement. Il prend pour exemple un hub et
deux agents, mais le principe vaut pour n'importe quel nombre de nœuds.

## Deux domaines de panne indépendants

L'alerte repose sur deux éléments qui tombent en panne séparément. Il faut bien
les distinguer :

| | Rôle | Tombe quand | Symptôme |
|---|---|---|---|
| **Le cerveau** | détecte un problème et *décide* d'alerter | le hub (seul à alerter) meurt | aucune alerte : personne ne sait |
| **La bouche** | *achemine* le message | le nœud qui héberge la passerelle Signal meurt | le hub détecte mais ne peut rien envoyer |

Il faut de la haute disponibilité pour les deux. La bouche est la plus simple :
commencez par elle.

```mermaid
flowchart LR
  HUB["HUB · cerveau des alertes"]
  GW1["Passerelle Signal<br/>sur l'agent edge1"]
  GW2["Passerelle Signal<br/>sur l'agent edge2"]
  OPS(["📱 astreinte"])
  DMS["Homme mort externe<br/>(healthchecks.io)"]

  HUB ==>|"1) passerelle principale"| GW1
  HUB -.->|"2) bascule"| GW2
  GW1 --> OPS
  GW2 --> OPS
  HUB -->|"battement toutes les 60 s"| DMS
  DMS -.->|"plus de battement → le hub est mort"| OPS
```

## Couche 1 — Plusieurs passerelles (la bouche) — disponible

Faites tourner une passerelle Signal (`signal-cli-rest-api`) sur **plusieurs
nœuds**, et donnez au canal d'alerte une liste ordonnée de passerelles. L'envoi
les essaie dans l'ordre et s'arrête à la première qui accepte le message : une
passerelle morte n'avale donc jamais une alerte.

```yaml
alerts:
  ops:
    type: signal
    url:  "https://api:${SIGNAL_TOKEN}@gw-edge1.example.com/v2/send"   # principale
    fallback_urls:                                                     # essayées dans l'ordre
      - "https://api:${SIGNAL_TOKEN}@gw-ca.example.com/v2/send"
    number: "+33600000000"
    recipients: ["+33611111111"]
```

Cela se règle aussi par canal dans **/admin/alerts** (« Fallback gateways »).

### Un compte Signal, deux appareils (pas de second numéro)

Signal n'a **pas de compte sans numéro** : l'inscription en demande toujours un
(les noms d'utilisateur ne font que *masquer* le numéro, ils ne le remplacent
pas). Mais deux passerelles ne demandent pas *deux* comptes : un compte Signal
peut avoir **plusieurs appareils liés**, exactement comme Signal Desktop.

1. Inscrivez le numéro une fois sur la première passerelle (ou réutilisez votre
   compte existant).
2. Sur la seconde, **liez-la comme appareil** (`signal-cli link`, puis scannez le
   QR code depuis l'application Signal principale). Pas de second numéro.

Un appareil lié peut envoyer même quand le principal est hors ligne, ce qui est
tout l'intérêt ici. (Si vous préférez des expéditeurs totalement isolés, prenez
deux numéros et déclarez les deux passerelles ; seul change le numéro d'où
viennent les messages.)

## Couche 2 — L'homme mort (le cerveau est-il en vie ?) — disponible

La meilleure réponse à « et si tout le hub est mort ? » est un surveillant
**indépendant**, qui attend un battement régulier et donne l'alarme s'il cesse.
Indépendant, parce qu'un autre nœud peut mourir dans le même incident (panne
corrélée), ce qui n'est pas le cas d'un service extérieur.

Réglez `heartbeat_url` sur le hub (et idéalement sur chaque nœud) vers un service
du type [healthchecks.io](https://healthchecks.io). eyoRadar l'appelle chaque
minute tant qu'il est en vie ; s'il meurt ou se fige, les appels cessent et ce
service externe donne l'alerte.

```yaml
heartbeat_url: "https://hc-ping.com/<votre-uuid>"
```

## Chaque alerte nomme sa source

Donnez à `public_url` l'adresse du nœud : chaque alerte qu'il envoie se termine
alors par un lien vers lui. Vous savez *quel nœud a vu le problème* et vous
arrivez directement sur son tableau de bord :

```yaml
public_url: "https://eyoradar.example.com"
```

## Une contrainte forte : ce qui est joignable de l'intérieur et de l'extérieur

Le hub est placé **dans** le réseau et surveille à dessein des ressources que les
agents externes **ne peuvent pas** joindre (bases de données, services privés,
interfaces d'administration), justement parce qu'elles sont fermées de
l'extérieur. Cette asymétrie est une frontière de sécurité, et la bascule doit la
respecter :

- **La bascule ne copie jamais les sondes du hub vers un nœud externe.** Un nœud
  de secours alerte **uniquement avec ses propres sondes**. Envoyer dehors les
  sondes internes du hub serait inutile (les cibles sont filtrées) *et*
  affaiblirait la sécurité (topologie et identifiants internes franchissant la
  frontière de confiance). Chaque nœud vérifie ce que lui seul peut joindre.
- **Tant que le hub est en panne, ses sondes purement internes ne sont donc plus
  surveillées.** Cet angle mort est inévitable : rien, dehors, ne voit dedans. Le
  message « hub injoignable » ne dit donc pas seulement « un nœud est tombé »,
  mais aussi **« la supervision interne est aveugle, allez voir »**. C'est ce qui
  le rend plus important encore que la bascule sonde par sonde.
- **Un service qui a un membre interne se dégrade, sans fausse alerte.** Un
  service qui regroupe une sonde interne (hub) et des sondes externes (agents)
  perd les données du membre interne quand le hub tombe. L'agent alerte sur les
  membres qu'il voit encore et ne doit **pas** prendre le membre absent pour une
  panne : l'absence de données à travers la frontière ne prouve rien.

## Les agents surveillent le hub — disponible

Chaque agent se présente à son hub toutes les 30 secondes (`hub_url`). Quand le
hub ne répond plus depuis 3 minutes, l'agent envoie **HUB UNREACHABLE** sur ses
propres canaux d'alerte, puis **HUB BACK** quand le hub a répondu deux fois de
suite. C'est actif par défaut dès que `hub_url` est réglé, sur les canaux de
`defaults.alerts` de l'agent, sauf si `hub_watch.alerts` en nomme d'autres.

```yaml
hub_watch:
  after: 3m          # par défaut ; au moins 1m
  alerts: [signal]   # par défaut : defaults.alerts
  # disabled: true
```

Le mécanisme est conçu pour rester discret :

- **Un déploiement ne déclenche rien.** Redémarrer le hub prend quelques secondes,
  bien moins que `after`.
- **Un message par panne, un autre à la fin.** Il n'y a pas de rappel, et une
  réponse isolée au milieu des échecs ne met pas fin à la panne.
- **Seul le silence compte.** Une erreur réseau, un délai dépassé ou une réponse
  5xx du proxy veulent dire que le hub n'est plus là. Une réponse 4xx est un refus
  du hub lui-même, un mauvais jeton par exemple : elle apparaît au journal, mais
  ne déclenche pas l'alerte.
- **Un agent coupé du réseau attend.** Si c'est son propre réseau qui est en
  panne, il retente l'envoi à chaque passage jusqu'à ce qu'un canal l'accepte.

Chaque agent alerte pour son compte : avec deux agents, vous recevez deux
messages, donc deux points de vue qui concordent. Pour n'en recevoir qu'un, mettez
`hub_watch.disabled: true` sur tous les agents sauf un. Un agent dont seul le
chemin vers le hub est coupé le dira aussi ; comme le message nomme l'agent, un
signalement isolé se lit comme un problème de chemin.

L'agent n'a sinon aucun canal d'alerte (c'est le hub qui alerte) : les
identifiants de ses canaux doivent donc figurer dans sa propre configuration.
L'homme mort (couche 2) couvre le cas restant, celui où tous les agents tombent
en même temps.

## Couche 3 — Bascule de l'alerteur (le cerveau) — prévue

Quand le hub lui-même est en panne, un nœud de secours prend le relais des
alertes. Voici la conception, qui respecte déjà la contrainte ci-dessus : chaque
nœud n'alerte que sur ses propres sondes.

- **La détection reste redondante** grâce aux *services* (la même cible vérifiée
  par le nœud interne et par un nœud externe) : vous avez déjà deux points de vue.
- **La bascule parle plutôt que de se taire, sans quorum.** Un quorum rendrait une
  minorité *muette*, exactement la panne à éviter (si 2 nœuds sur 3 sont perdus,
  le survivant doit encore pouvoir donner l'alarme). Un survivant alerte donc,
  quitte à produire un doublon.
- **La surveillance du hub sert de déclencheur.** Un agent qui n'arrive plus à se
  présenter au hub (voir plus haut, il envoie déjà « hub injoignable ») passe en
  bascule.
- **Pas d'avalanche d'alertes.** Chaque agent n'alerte que sur *ses* sondes, et
  celles-ci sont distinctes d'un site à l'autre : pas de doublon par sonde. Le
  message unique « hub injoignable » est dédoublonné au mieux (le nœud vivant le
  plus prioritaire l'envoie) et ses rappels sont espacés ; si le réseau est coupé
  en deux, vous pouvez le recevoir deux fois, et c'est voulu.

La bascule sera à activer nœud par nœud.

## Qui alerte dans chaque panne — comportement visé

| Panne | Qui détecte | Qui achemine |
|---|---|---|
| Une sonde tombe | le hub | hub → liste de passerelles (couche 1) |
| Un nœud passerelle meurt | le hub | hub → passerelle suivante (couche 1) |
| Le hub meurt | chaque agent (surveillance du hub) + homme mort externe (couche 2) | les canaux propres à chaque agent |
| Le hub et un agent meurent | homme mort + agent survivant | l'agent survivant |
| Tout meurt | homme mort externe | le service externe |

## Référence de configuration

Ces clés relèvent de l'**identité du nœud** (dans le fichier YAML de chaque nœud,
jamais importées en base ni exportées) :

| Clé | Rôle |
|---|---|
| `public_url` | adresse de ce nœud, ajoutée aux alertes qu'il envoie |
| `heartbeat_url` | homme mort externe à appeler chaque minute |
| `hub_watch` | agent seulement : alerter quand le hub ne répond plus (`after`, `alerts`, `disabled`) |

Par canal d'alerte (configuration gérée en base, dans `/admin/alerts`) :

| Clé | Rôle |
|---|---|
| `fallback_urls` | passerelles Signal supplémentaires, dans l'ordre de bascule |
