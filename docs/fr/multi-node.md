# Déploiement sur plusieurs nœuds

[English](../multi-node.md) · **Français**

eyoRadar est fait pour surveiller vos services depuis **plusieurs points de vue à
la fois**, dans votre réseau et sur Internet, et pour les réunir en un seul état.
Ce guide part de zéro et vous mène à une constellation **un hub + deux agents**
qui fonctionne, puis au déploiement de sondes sur l'ensemble.

Pour une instance unique, le [démarrage rapide du guide](guide.md#démarrage-rapide)
suffit ; revenez ici quand vous ajouterez un second nœud.

## Les notions en une minute

| Terme | Sens |
|---|---|
| **nœud** | un binaire eyoRadar en marche, avec sa base SQLite et son interface d'administration |
| **hub** (`role: hub`) | le maître : interroge les agents, consolide, fait tourner le moteur d'alertes |
| **agent** (`role: agent`) | un simple capteur : exécute des sondes, expose les résultats, n'envoie pas d'alerte sur ses sondes |
| **site** | l'étiquette qu'un nœud pose sur ses résultats (`site: edge1`) ; c'est elle qui relie une même cible entre les nœuds |
| **service** | une cible logique, consolidée à partir de membres situés sur plusieurs sites (interne + externes) |
| **consolidation** | la façon de combiner les membres d'un service : `all-up` / `any-up` / `quorum` |

Deux règles suffisent à comprendre le modèle :

1. **Chaque nœud s'administre séparément.** Sondes, alertes, agents, services et
   réglages vivent dans la base de ce nœud et se modifient depuis *son* `/admin`.
   Redéployer un nœud ne les réécrit jamais.
2. **Le fichier de configuration ne porte que l'identité du nœud** : `listen`,
   `database`, `site`, `role`, `agent_token`, `hub_url`, `public_url`,
   `heartbeat_url`, `secure_cookies`, `retention`. Tout le reste ne sert qu'à
   amorcer la base au premier démarrage, et est ignoré ensuite.

## Topologie

```mermaid
flowchart TB
  subgraph hubhost["Hôte du hub (dans le réseau)"]
    HUB["eyoradar · role: hub · site: hub"]
  end
  subgraph edge1["Hôte d'agent — machine hébergée ailleurs"]
    AG1["eyoradar · role: agent · site: edge1"]
  end
  subgraph ca["Hôte d'agent — VPS à l'étranger"]
    AG2["eyoradar · role: agent · site: edge2"]
  end

  HUB -->|"GET /api/results (jeton)"| AG1
  HUB -->|"GET /api/results (jeton)"| AG2
  AG1 -.->|"GET /api/assigned (passage)"| HUB
  AG2 -.->|"GET /api/assigned (passage)"| HUB
```

Flèches pleines : le hub **récupère les résultats** de chaque agent. Flèches
pointillées : chaque agent **se présente** au hub pour récupérer les sondes qui lui
sont confiées. Les deux utilisent le même jeton partagé, propre à chaque agent.

## Étape 1 — Compiler une fois

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o eyoradar .
```

Un seul binaire statique, sans CGO. Copiez le *même* binaire sur chaque hôte (un
hôte de contrôle avec Ansible convient bien ; voir le
[guide](guide.md#déploiement-binaire-natif-et-systemd)).

## Étape 2 — Générer un jeton par agent

Chaque agent a besoin d'un jeton, partagé avec le hub. Le hub le présente quand il
interroge l'agent, et l'agent quand il se présente au hub. **Un jeton par agent,
tous différents :**

```sh
openssl rand -hex 32     # une fois par agent ; conservez la sortie
```

> Gardez le jeton dans l'environnement, pas dans le YAML : référencez-le par
> `${AGENT_TOKEN}` et fournissez-le par un `EnvironmentFile` systemd. Un même jeton
> collé sur deux nœuds, ou différent entre le hub et l'agent, est la cause
> classique des « agent injoignable / 401 ».

## Étape 3 — Écrire les fichiers d'identité

Le fichier ne contient que l'identité. Le reste se gère ensuite dans `/admin`.

**Hub** — `/etc/eyoradar/eyoradar.yaml` :

```yaml
listen: ":8080"
database: "/var/lib/eyoradar/eyoradar.db"
site: "hub"
role: "hub"
public_url: "https://eyoradar.example.com"   # liens dans les alertes (facultatif)
```

**Agent `edge1`** — `/etc/eyoradar/eyoradar.yaml` :

```yaml
listen: ":8080"
database: "/var/lib/eyoradar/eyoradar.db"
site: "edge1"
role: "agent"
agent_token: "${AGENT_TOKEN}"               # depuis l'EnvironmentFile
hub_url: "https://eyoradar.example.com"       # pour récupérer les sondes confiées par le hub
public_url: "https://edge1.example.com"      # facultatif, pour les liens des alertes
```

Le second agent, `edge2`, est identique avec ses propres `site`, `agent_token` et
`public_url`. Un agent peut démarrer **sans aucun `monitors:`** et recevoir toutes
ses sondes du hub.

Installez `deploy/eyoradar.service`, puis créez le premier administrateur sur
chaque nœud (c'est ce qui active l'authentification) :

```sh
eyoradar -config /etc/eyoradar/eyoradar.yaml -adduser admin
```

## Étape 4 — Déclarer les agents sur le hub

Sur le **hub**, ouvrez **`/admin/agents`** et ajoutez chaque agent :

| Champ | Valeur |
|---|---|
| `site` | le `site` de l'agent (par exemple `edge1`), à l'identique |
| `url` | l'adresse de l'agent, par exemple `https://edge1.example.com` |
| `token` | le **même** jeton que l'`agent_token` de l'agent |
| `poll_interval` | la fréquence de récupération des résultats (par défaut : `defaults.interval`) |
| `stale_after` | le délai avant d'afficher le site `stale` (par défaut : 3 × l'intervalle) |

Le hub commence aussitôt à interroger l'agent, sans redémarrage. En moins d'un
intervalle, l'agent apparaît `connected` dans la section **Nodes** du hub.

### Vérifier l'appairage

Depuis l'hôte du hub :

```sh
curl -H "Authorization: Bearer $AGENT_TOKEN" https://edge1.example.com/api/results
```

- **200** et un contenu JSON → appairé. Le tableau de bord du hub affiche `edge1`.
- **401** → le jeton saisi sur le hub diffère de l'`agent_token` de l'agent.
  Alignez l'un sur l'autre : c'est un seul secret partagé.
- **connexion refusée / délai dépassé** → réseau ou pare-feu entre le hub et
  l'agent, ou agent qui n'écoute pas. C'est le hub qui doit joindre l'agent.

## Étape 5 — Déployer des sondes sur la constellation

Il y a deux façons de faire vérifier une cible depuis plusieurs sites.

### A. Confier une sonde du hub aux agents (conseillé pour les cibles publiques)

Créez la sonde sur le hub et, dans la case **Deploy to external nodes** de
l'éditeur, cochez `edge1` et `edge2`. À leur prochain passage, les agents la créent
et l'exécutent, et le hub réunit les trois points de vue en un **service** : une
cible publique est couverte de l'intérieur et de l'extérieur en quelques clics.

Seuls `http`, `websocket`, `imap`, `smtp`, `pop`, `ping` et `tcp` peuvent être confiés aux
agents, et tout mot de passe est retiré avant que la sonde ne quitte le hub. Les
sondes purement internes (bases de données, services privés) ne sortent **jamais**
du réseau. Voir la frontière de confiance dans
[HA.md](HA.md#une-contrainte-forte--ce-qui-est-joignable-de-lintérieur-et-de-lextérieur).

### B. Définir des sondes localement sur chaque nœud

Donnez à chaque nœud ses propres sondes (dans son `/admin/probes`), puis laissez le
hub les réunir en un **service** dans `/admin/services`. Vous pouvez aussi activer
`auto_service_by_name` (`/admin/settings` du hub) pour consolider d'office tout nom
de sonde vu sur au moins deux sites.

### Lire un service consolidé

```mermaid
flowchart LR
  I["sonde interne<br/>site: hub"] --> S{{"service : payments"}}
  E1["sonde externe<br/>site: edge1"] --> S
  E2["sonde externe<br/>site: edge2"] --> S
  S --> V["état consolidé<br/>+ alerte de divergence"]
```

- interne **UP**, externe **DOWN** → le service tourne mais n'est pas joignable de
  l'extérieur (réseau, pare-feu, DNS externe). Le hub envoie une alerte de
  **divergence**, souvent le signal le plus utile.
- interne **DOWN**, externe **DOWN** → le service est mort.

## Docker plutôt que systemd

Chaque nœud peut tourner avec le `Dockerfile` et le `docker-compose.yaml` fournis
(configuration et SQLite restent sur l'hôte par montage). Le fichier d'identité, les
jetons et la création de l'administrateur sont les mêmes ; voir la
[section Docker du guide](guide.md#docker-autre-possibilité). Les sondes
`ping` ont besoin des `sysctls` / `cap_add` indiqués dans `docker-compose.yaml`.

## Haute disponibilité

Une fois la constellation en place, rendez l'**acheminement des alertes** robuste :
une passerelle Signal par nœud avec bascule, un homme mort externe, et des agents
qui alertent quand le hub lui-même est en panne (`hub_watch`, actif par défaut).
C'est l'objet d'un guide à part : **[HA.md](HA.md)**.

## Dépannage

Les problèmes que vous avez le plus de chances de rencontrer, et leur sens :

| Symptôme | Cause | Remède |
|---|---|---|
| L'agent répond `401` au hub | jeton enregistré sur le hub ≠ `agent_token` de l'agent | mettre le même secret des deux côtés (un par agent, dans `${AGENT_TOKEN}`) |
| `connection refused` sur l'agent | l'agent n'écoute pas, ou un pare-feu bloque le hub | ouvrir le port hub → agent ; vérifier `listen` |
| Une sonde `ping` confiée échoue avec `socket: permission denied` | le processus de l'agent ne peut pas ouvrir de socket ICMP | accorder `CAP_NET_RAW` (systemd `AmbientCapabilities=CAP_NET_RAW`) ou régler le sysctl ; voir le [guide](guide.md#droits-pour-le-ping) |
| Une sonde SMTP (`:25`) expire depuis un VPS | l'hébergeur bloque le port 25 en sortie (anti-spam) | lui demander de l'ouvrir, ou vérifier le MX depuis un nœud où le port 25 passe |
| Une sonde désactivée ou supprimée reste « down » | (corrigé) elle laissait un incident ouvert | sur les versions actuelles, la désactivation le clôt et le hub nettoie les sondes d'agent disparues |
| Une alerte n'arrive jamais alors que le bouton de test marche | aucun canal n'est *associé* à la sonde | régler les canaux par défaut dans `/admin/settings`, ou `alerts:` sur la sonde |
