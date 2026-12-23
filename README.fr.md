<p align="center"><img src="internal/web/static/logo.svg" alt="" width="110"></p>
<h1 align="center">eyoRadar</h1>
<p align="center"><strong>Votre service est-il en panne, ou seulement injoignable d'ici ?</strong></p>
<p align="center">L'alternative libre et auto-hébergée à UptimeRobot :<br>vos services tels qu'on les voit de l'extérieur, à côté de votre supervision en place.<br>Un binaire, un fichier SQLite par nœud, rien d'autre à faire tourner.</p>
<p align="center"><a href="README.md">English</a> · <b>Français</b></p>

<p align="center">
  <img src="https://img.shields.io/badge/license-MIT-8b8b95" alt="MIT">
  <img src="https://img.shields.io/badge/go-1.27-8b8b95" alt="Go 1.27">
  <img src="https://img.shields.io/badge/binary-static%20·%20CGO--free-8b8b95" alt="static binary, no CGO">
</p>

![Tableau de bord : un bandeau de chiffres, les nœuds et une carte compacte par sonde ; seule la sonde en panne est rouge](docs/images/dashboard.png)

Votre supervision connaît vos serveurs de l'intérieur : charge, disques, commutateurs. Elle est mal
placée pour dire ce que voient vos utilisateurs. eyoRadar vérifie vos services **depuis
l'extérieur**, d'autant d'endroits que vous voulez, et compare avec la vue de l'intérieur. Quand les
deux ne sont pas d'accord, vous savez où chercher :

| Dedans | Dehors | Ce que cela veut dire |
|---|---|---|
| up | up | tout va bien |
| **up** | **down** | il tourne, mais personne ne peut le joindre : pare-feu, route, DNS public |
| **down** | **down** | il est mort |

## Sa place

eyoRadar **ne remplace pas Zabbix, Observium, Prometheus ou l'outil qui surveille votre
infrastructure**. Il se place à côté et répond à une autre question : « peut-on le joindre, d'où, et
depuis quand ? ». C'est le travail qu'on confie d'habitude à UptimeRobot ou à un service semblable,
mais sur des machines que vous choisissez et avec des données que vous gardez.

| | Votre supervision en place | eyoRadar |
|---|---|---|
| Regarde | les serveurs, le réseau, les métriques | les services, comme un utilisateur les atteint |
| Depuis | l'intérieur | l'extérieur, et l'intérieur pour comparer |
| Dit | pourquoi c'est lent ou plein | si ça répond, pour qui, et depuis quand |

## Pourquoi eyoRadar

- **Rien à exploiter.** Un binaire statique et un fichier SQLite par nœud. Ni broker, ni base
  externe ; le hub et ses agents sont le même programme.
- **Discret quand tout va bien.** Le tableau de bord reste gris tant qu'il n'y a pas de problème :
  l'orange et le rouge veulent donc dire quelque chose. Les alertes attendent confirmation, un
  avertissement n'est pas une panne, et les travaux prévus ont leurs fenêtres de maintenance.
- **Des alertes qui arrivent même les mauvais jours.** Des passerelles Signal sur plusieurs nœuds
  avec bascule, des agents qui alertent quand le hub lui-même disparaît, et un battement pour un
  homme mort externe.
- **Fait pour être montré aux clients.** Chaque client ne voit que ses sondes, reçoit ses alertes
  dans son canal, et peut avoir une page d'état publique et un rapport SLA dont les compteurs
  horaires sont vérifiables.

## Ce que vous avez

- **15 types de sondes** : http, websocket, ping, tcp, dns, smtp, imap, pop, postgres, oracle, redis,
  elasticsearch, prometheus, carp, bgp. Expiration TLS comprise.
- **Des alertes** vers Slack, Signal, SMS (Free Mobile) et tout ce que
  [shoutrrr](https://shoutrrr.nickfedor.com/) connaît : Telegram, e-mail, ntfy, Discord, webhooks…
- **Une performance web qui connaît votre normale** : chaque page apprend sa propre référence, puis
  avertit quand le serveur ralentit. DNS, TLS, serveur et transfert séparés, par nœud.
- **Import depuis Uptime Kuma** : les sondes, et jusqu'à un an de leur
  [historique](docs/fr/guide.md#venir-duptime-kuma).
- **Des modules d'état** que d'autres sites peuvent afficher, seulement ceux que vous nommez.
- **Des changements appliqués à chaud** : sondes, alertes, agents et utilisateurs se modifient dans
  l'administration, sans redémarrage. Une API à jetons nommés fait de même pour vos scripts.

<details>
<summary><strong>Plus de captures</strong></summary>

Un service, vu de deux nœuds :

![Page d'un service : état, disponibilité, latence vue de chaque nœud, performance web par phase](docs/images/detail.png)

Le module d'état dans trois looks, et pendant une panne :

![Modules d'état : terminal, le même pendant une panne, panneau clair, badge d'une ligne](docs/images/modules.png)

</details>

## Venir d'Uptime Kuma

Emportez vos sondes et leur passé :

```sh
eyoradar -config eyoradar.yaml -import-kuma kuma.db          # montre ce qui serait importé, n'écrit rien
eyoradar -config eyoradar.yaml -import-kuma kuma.db -apply   # importe
```

Disponibilité, latence et pannes suivent, aussi loin que Kuma les a gardées : jusqu'à un
an. Le fichier de Kuma est seulement lu, et rien de ce qui est déjà dans eyoRadar n'est
modifié. Une sonde dont un réglage n'a pas d'équivalent arrive en pause, avec la raison.
Les notifications, les pages de statut et les sondes Docker ne sont pas reprises. Bases
SQLite de Kuma 1.x et 2.x ; [tous les détails](docs/fr/guide.md#venir-duptime-kuma).

## L'essayer en une minute

Il faut [Go](https://go.dev/dl/) 1.27 ou plus récent. Ceci ouvre la vraie interface sur des données
inventées, sans rien sonder :

```sh
git clone https://github.com/eyona/eyoRadar && cd eyoRadar
go test -tags demo -run TestDemoServe -timeout 0 ./internal/web/   # http://127.0.0.1:8099
```

Puis pour de vrai :

```sh
make build

cat > eyoradar.yaml <<'EOF'
database: "eyoradar.db"
monitors:
  - name: example
    type: http
    url: "https://example.com"
EOF

./eyoradar -config eyoradar.yaml -adduser admin   # demande un mot de passe
./eyoradar -config eyoradar.yaml                  # http://localhost:8080
```

Ajoutez vos sondes depuis `/admin`. Docker, systemd et l'exploitation sont dans le
[guide](docs/fr/guide.md#démarrage-rapide) ; pour un second point de vue, il suffit d'un
[agent](docs/fr/multi-node.md).

## Comment ça s'organise

```mermaid
flowchart LR
  ops(["📱 astreinte"])

  subgraph LAN["Réseau interne"]
    HUB["HUB · maître<br/>consolidation · alertes · administration"]
    PRIV["Cibles internes<br/>bases de données · services privés"]
  end

  subgraph EXT["Points de vue externes (VPS)"]
    A1["Agent · site edge1<br/>sondes + passerelle Signal"]
    A2["Agent · site edge2<br/>sondes + passerelle Signal"]
  end

  PUB["Cibles publiques<br/>sites web · mail · DNS"]

  HUB -->|sondes| PRIV
  HUB -->|sondes| PUB
  A1 -->|sondes| PUB
  A2 -->|sondes| PUB

  HUB -->|interroge /api/results| A1
  HUB -->|interroge /api/results| A2
  A1 -.->|passage : récupère ses sondes| HUB
  A2 -.->|passage : récupère ses sondes| HUB

  HUB ==>|alertes · bascule de passerelle| A1
  HUB ==>|alertes · bascule de passerelle| A2
  A1 --> ops
  A2 --> ops
```

Le hub interroge ses agents, consolide et alerte. Les agents appellent le hub pour récupérer les
sondes publiques qu'il leur confie. Les sondes internes, et leurs mots de passe,
[ne quittent jamais le hub](docs/fr/HA.md#une-contrainte-forte--ce-qui-est-joignable-de-lintérieur-et-de-lextérieur).

## Documentation

| | |
|---|---|
| **[Guide](docs/fr/guide.md)** | toutes les fonctions, installation, sauvegarde, API |
| **[Plusieurs nœuds](docs/fr/multi-node.md)** | un hub et deux agents, pas à pas |
| **[Haute disponibilité](docs/fr/HA.md)** | des alertes qui arrivent quand un nœud est en panne |
| [Configuration](eyoradar.example.yaml) (en anglais) | chaque champ, commenté |
| [Changelog](CHANGELOG.md) · [Contribuer](CONTRIBUTING.md) · [Sécurité](SECURITY.md) (en anglais) | |

La documentation anglaise fait référence en cas de différence.

## Bon à savoir

- eyoRadar tourne en production chez [Eyona](https://eyona.com), hébergeur infogérant français, qui
  surveille ses services et ceux de ses clients.
- Vous venez d'UptimeRobot ? Vous l'hébergez vous-même : pas de quota de sondes, et vos données
  restent chez vous, mais les points de vue sont les machines où vous placez des agents. eyoRadar
  n'est pas affilié à UptimeRobot.
- Il est petit, et c'est voulu : ni métriques, ni journaux, ni inventaire.
- Le hub est un nœud unique. Les agents vous préviennent s'il disparaît, mais ne prennent pas encore
  le relais.
- L'interface est en anglais ; la documentation est en anglais et en français.

## Licence

MIT, voir [`LICENSE`](LICENSE). eyoRadar est un fork de
[Gjallar](https://github.com/brvier/Gjallar), Copyright (c) 2026 Benoît HERVIER, lui aussi sous
licence MIT : gardez les deux lignes de copyright et le texte de la licence dans toute copie,
binaires et images compris. Voir [`NOTICE`](NOTICE).
