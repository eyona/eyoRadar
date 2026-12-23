# Guide

[English](../guide.md) · **Français**

Tout ce que fait eyoRadar, fonction par fonction. Vous découvrez ? Commencez par le
[README](../../README.fr.md).

## Types de sondes

| Type | Ce qui est vérifié |
|---|---|
| `http` | Requête HTTP/HTTPS : code de réponse (`expect_status`), expression régulière sur le corps, expiration du certificat TLS (`cert_expiry_warn`), ou aucune vérification du certificat (`insecure: true` : auto-signé, expiré, mauvais nom) ; mesures de performance web en option (`timings`, voir plus bas) |
| `websocket` | Échange websocket complet : ouverture avec `Sec-WebSocket-Accept` vérifié, ping/pong, fermeture propre (1000) ; `url` en `ws(s)://` ou `http(s)://`, `headers` en option, expiration du certificat TLS |
| `postgres` | Résultat d'une requête SQL comparé à une règle (pilote pgx, pur Go) |
| `oracle` | Résultat d'une requête SQL comparé à une règle (pilote go-ora, pur Go, sans client Oracle) |
| `ping` | Écho ICMP (privilégié ou non) |
| `tcp` | Un port TCP accepte une connexion (`host`, `port`) ; rien n'est envoyé. `ping` demande si la machine répond, `tcp` si ce port répond |
| `redis` | Connexion TCP, `AUTH` en option, puis `PING`/`+PONG` |
| `elasticsearch` | Fraîcheur : heures écoulées depuis `max(timestamp_field)` dans un index, comparées à une règle |
| `prometheus` | Lit une route `/metrics` et évalue une règle sur les valeurs, avec sélection par labels en option |
| `smtp` | Bannière SMTP et `EHLO`, `STARTTLS`/`smtps` en option, expression `expect_banner`, expiration du certificat TLS |
| `imap` | Bannière IMAP et `CAPABILITY`, vrai `LOGIN` en option (`username`/`password`), `tls` implicite (993), expiration du certificat |
| `pop` | Bannière POP3, `USER`/`PASS`/`STAT` en option, `tls` implicite (995), expiration du certificat |
| `dns` | Interroge un résolveur précis (`host`) pour un `record_type` ; règle sur le nombre de réponses ou la première valeur ; NXDOMAIN/SERVFAIL sont des échecs |
| `carp` | État d'une IP virtuelle CARP d'OPNsense par son API (`MASTER`/`BACKUP`/`any-consistent`), filtre `vhid` en option |
| `bgp` | État d'une session BGP par l'exporteur d'un démon de routage (par défaut), ou simple test d'accès à TCP:179 (`mode: active`) |

Règles : `> N`, `>= N`, `< N`, `<= N`, `== x`, `!= x`, `~ regex`, `rows > 0` (nombre de lignes).

## Alertes

- Toute URL [shoutrrr](https://shoutrrr.nickfedor.com/) : Telegram, e-mail/SMTP, ntfy,
  Discord, Slack, Gotify, Pushover, webhooks génériques…
- Slack par l'application Slack du client (`type: slack` : jeton de bot `xoxb-…` dans
  `pass`, identifiants de canaux dans `recipients` ; l'application a besoin de
  `chat:write` et d'une invitation dans le canal). Le formulaire d'administration
  vérifie les deux et propose un bouton **Send test**. Les alertes Slack sont mises en
  page : un titre coloré, une ligne par fait (nœud, URL vérifiée, heure de début,
  cause, durée) et un bouton **View probe**. Signal reçoit la même mise en page en
  texte, avec le lien vers la page de la sonde ; les autres canaux reçoivent le message
  simple.
- L'API SMS de Free Mobile (`type: freemobile`).
- Signal par une passerelle
  [signal-cli-rest-api](https://github.com/bbernhard/signal-cli-rest-api)
  (`type: signal` : `url` vers `/v2/send`, `number` de l'expéditeur, `recipients`).

Une sonde alerte après `failure_threshold` échecs consécutifs (pas de bruit dû aux
oscillations), puis de nouveau au rétablissement. Réglez `retries` (0 à 5, par sonde ou
par défaut) pour relancer une vérification en échec *avant de l'enregistrer* : un accroc
passager (résolveur capricieux, paquet perdu) n'entre alors jamais dans l'historique
comme une panne et ne fausse pas la disponibilité ; `failure_threshold` continue de
décider des alertes. Une sonde qui doit tout enregistrer tel quel peut refuser la valeur
globale avec `retries: 0`, et les relances ne dépassent jamais l'`interval` de la sonde.
Les incidents ouverts survivent aux redémarrages : pas d'alerte en double.

Certaines conditions **avertissent sans être des échecs** : un certificat TLS qui entre
dans sa fenêtre `cert_expiry_warn`, une perte partielle de paquets sur une sonde `ping`.
Le service reste **UP**, avec un état ambre `warn` sur les vues internes ; la condition
apparaît sur la carte, en bandeau sur la page de détail et dans l'historique. Il n'y a ni
incident, ni relance, ni **aucun effet sur les chiffres de disponibilité** : un
avertissement est un fait à traiter, pas une panne. Après `failure_threshold`
vérifications consécutives en avertissement, une seule notification `WARNING` part sur les
canaux de la sonde, puis `WARNING CLEARED` quand la condition disparaît. Il n'y a pas de
rappel périodique, et l'état est repris du dernier résultat enregistré : un redémarrage ne
notifie jamais deux fois. Une vraie panne l'emporte (DOWN/UP comme d'habitude ; un service
qui revient déjà en avertissement envoie un seul message UP qui le mentionne). Les pages
d'état publiques affichent simplement le service UP. Seul un certificat **expiré** ou
invalide fait échouer la vérification. Pour un service sur plusieurs nœuds, la page de
détail affiche un bandeau par condition distincte, et non par nœud : l'expiration d'un
certificat concerne la cible, et tous les nœuds rapportent le même texte. Les nœuds ne
sont nommés que si une partie seulement la signale. Si les messages diffèrent (un serveur
de bordure qui sert un ancien certificat), chacun garde son bandeau, et la divergence
reste visible.

Les canaux se gèrent dans **`/admin/alerts`**, avec un bouton **Send test** pour en
vérifier un de bout en bout. Rien ne part tant qu'un canal n'est pas *associé* à une
sonde : réglez les canaux par défaut dans `/admin/settings`, ou `alerts:` sur une sonde.
Une alerte qui n'atteint aucun canal est signalée au journal plutôt que perdue en silence.

**Routage par groupe.** Un client veut en général ses sondes dans son propre canal (son
Slack), pendant que les exploitants continuent de tout voir. Plutôt qu'une liste `alerts:`
sur chaque sonde, ajoutez une route dans `/admin/alerts` → *Routing by group* : un
sélecteur (un onglet du tableau de bord, `clients`, ou un groupe de cet onglet,
`clients/acme`, sans tenir compte de la casse ; `internal` pour les sondes sans catégorie)
et ses canaux, utilisés **en plus** des canaux par défaut ou **à leur place** (une route de
remplacement sans canal rend le groupe muet). La route d'un groupe l'emporte sur celle de
sa catégorie, et une sonde qui a sa propre liste `alerts:` la garde. Les alertes
consolidées d'un service (`DIVERGENCE`, `CONSOLIDATED …`) partent sur tous les canaux de
ses membres : le service multi-nœuds d'un client parvient donc aussi au client. Chaque
route indique combien de sondes elle couvre ; `0` trahit une faute de frappe. En YAML
(importé au premier démarrage) :

```yaml
alert_routes:
  - match: clients/acme
    alerts: [slack-acme]     # en plus des canaux par défaut
  - match: clients/test
    replace: true            # aucun canal : groupe muet
    alerts: []
```

Pour un acheminement à haute disponibilité (une passerelle Signal sur plusieurs nœuds avec
bascule automatique, un homme mort externe et des alertes qui renvoient vers le nœud qui a
vu le problème), voir **[HA.md](HA.md)**.

## Démarrage rapide

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"
cp eyoradar.example.yaml eyoradar.yaml   # à adapter
./eyoradar -config eyoradar.yaml
```

Ouvrez ensuite <http://localhost:8080>. Le tableau de bord se rafraîchit toutes les 10 s,
la page d'une sonde toutes les minutes. Ses graphiques sont dessinés dans le navigateur
(`static/charts.js`, sans dépendance) : survolez-en un pour lire la valeur de chaque nœud à
cet instant, marqué au même endroit sur tous les graphiques de la page ; cliquez sur une
entrée de la légende pour isoler un nœud. Les vérifications en échec apparaissent en rouge
sur l'axe du temps du graphique de latence.

### Déploiement (binaire natif et systemd)

La façon conseillée d'exploiter eyoRadar, surtout en **constellation** (un hub qui
interroge plusieurs agents), est un binaire statique par hôte, géré par systemd. Une unité
prête à l'emploi est fournie : [`deploy/eyoradar.service`](../../deploy/eyoradar.service).

Une compilation centralisée (pilotée par Ansible, par exemple) convient bien :

1. Compilez une fois sur un hôte de contrôle :
   `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"`.
2. Copiez le binaire sur chaque cible dans `/usr/local/bin/eyoradar`, installez
   `deploy/eyoradar.service` et déposez le `/etc/eyoradar/eyoradar.yaml` du nœud.
3. Les secrets référencés par `${VAR}` dans la configuration sont lus dans l'environnement
   du processus : un `EnvironmentFile=/etc/eyoradar/eyoradar.env` les garde hors du fichier.
4. Les données sont dans `/var/lib/eyoradar/eyoradar.db`.

Le fichier de configuration ne porte que l'**identité du nœud** (`listen`, `database`,
`site`, `role`, `agent_token`) et un amorçage pour le premier démarrage ; tout le reste
(sondes, alertes, agents, services, réglages) se gère dans l'administration et vit dans la
base SQLite du nœud. Redéployer un nœud ne réécrit jamais ses sondes.

Créez le premier administrateur (c'est ce qui active l'authentification) :

```sh
eyoradar -config /etc/eyoradar/eyoradar.yaml -adduser admin
```

`-adduser` n'a besoin que du chemin de la base : la commande marche avant même que les
secrets d'exécution soient en place.

### Docker (autre possibilité)

Un `Dockerfile` en plusieurs étapes et un `docker-compose.yaml` sont fournis. La
**configuration et les données restent sur le système de fichiers de l'hôte** (montages
directs, sans volume Docker) : vous modifiez la configuration sur place et sauvegardez la
base comme un fichier.

```sh
mkdir -p data                            # la base SQLite (persistante)
cp eyoradar.example.yaml eyoradar.yaml   # à adapter
```

Dans `eyoradar.yaml`, placez la base dans le répertoire monté :

```yaml
database: "/data/eyoradar.db"
```

Puis :

```sh
docker compose up -d --build
docker compose exec -u eyoradar eyoradar \
  eyoradar -config /etc/eyoradar/eyoradar.yaml -adduser admin   # premier administrateur
docker compose kill -s HUP eyoradar     # recharge la configuration après modification
```

Le conteneur tourne sous un utilisateur non root ; au démarrage, l'entrypoint corrige le
propriétaire du répertoire de données. Les sondes ping demandent des réglages
supplémentaires : voir les `sysctls` / `cap_add` commentés dans `docker-compose.yaml`.

Référence de configuration : [`eyoradar.example.yaml`](../../eyoradar.example.yaml), où chaque
champ est documenté.

### Secrets

Toute valeur de configuration peut référencer une variable d'environnement par `${VAR}` :

```yaml
dsn: "postgres://monitor:${PG_PASSWORD}@db1:5432/app"
```

Le démarrage échoue avec une erreur claire si une variable référencée n'est pas définie. Un
`$` seul (dans une règle `~ ^OPEN$`, par exemple) est laissé tel quel.

Cela vaut pour le fichier de configuration. Les sondes en sont importées une seule fois,
valeurs remplacées, et vivent ensuite en base : une sonde enregistrée dans l'éditeur est
utilisée telle qu'écrite, `${VAR}` compris. Les canaux d'alerte et les agents modifiés dans
l'administration, eux, remplacent bien `${VAR}`.

### Rechargement

eyoRadar recharge sa configuration sur `SIGHUP` (`systemctl reload eyoradar`). La nouvelle
configuration est d'abord entièrement validée : si elle est incorrecte, celle en cours est
conservée et l'erreur est inscrite au journal.

### Groupes

Donnez à vos sondes un `group: "Billing"` et la page d'état les réunit sous un même titre,
avec un compte `up/total`. Les sondes sans groupe viennent en premier, sans titre. Les
groupes suivent l'ordre de la configuration.

### Rappels d'alerte

Par défaut, une sonde alerte une fois quand elle tombe et une fois quand elle revient.
Réglez `realert: 1h` (dans `defaults` ou par sonde) pour recevoir aussi un rappel « toujours
en panne » à cet intervalle pendant les longues interruptions.

### Fenêtres de maintenance

Avant une intervention prévue sur une cible, ouvrez une **fenêtre de maintenance** depuis la
page de la sonde : choisissez une durée (1 h à 6 h) et dites pourquoi. Tout utilisateur
connecté qui voit la sonde peut le faire, clients à périmètre limité compris. Elle commence
aussitôt ; le même encadré permet d'en changer la fin (plus tard ou plus tôt) ou de
l'arrêter.

- **Les vérifications continuent** sur chaque nœud : les graphiques restent remplis et vous
  voyez la cible revenir. Mais **personne n'est alerté** : ni DOWN, ni UP, ni avertissement,
  rappel, alerte de consolidation ou de dérive, et aucun incident n'est ouvert.
- **Elle est annoncée** : un message MAINTENANCE sur les canaux de la sonde à l'ouverture et
  à chaque changement, puis MAINTENANCE ENDED à la fin, avec l'état de la sonde sur chaque
  nœud. Personne ne peut donc rendre une sonde muette sans que cela se voie.
- **Toujours en panne à la fin ?** L'alerte DOWN part à ce moment-là, et l'incident commence
  là.
- **Elle ne compte ni dans la disponibilité ni dans le SLA.** Les vérifications faites
  pendant la fenêtre sont exclues des chiffres 24 h, 30 j et 1 an ainsi que du rapport SLA,
  qui liste les fenêtres. La page marque ces vérifications et indique qui a ouvert chaque
  fenêtre et pourquoi ; la carte du tableau de bord affiche *maintenance*.

Une fenêtre couvre la sonde, par son nom, sur tous les nœuds. Seul le hub la propose :
c'est lui qui alerte.

## Plusieurs sites et consolidation

eyoRadar peut surveiller les mêmes cibles depuis plusieurs points de vue, par exemple une
sonde **interne** dans le réseau local et une sonde **externe** sur Internet, et afficher un
seul état consolidé par cible. Cela reste simple : ni broker, ni base partagée, juste le
même binaire dans deux rôles.

### Rôles

Chaque nœud a un `role` (identité du nœud, dans le fichier de configuration) :

- **`agent`** : exécute ses sondes localement et expose ses derniers résultats en JSON sur
  `GET /api/results`, protégé par un jeton partagé (`agent_token`). C'est un simple capteur :
  il n'envoie pas d'alerte sur ses sondes (c'est le rôle du hub).
- **`hub`** : exécute ses propres sondes (facultatif) et interroge les **agents** déclarés
  (gérés dans `/admin/agents`), range leurs résultats sous le `site` de chacun, puis
  consolide. Ajouter, modifier ou supprimer un agent prend effet à chaud. **Renommer** un
  agent (dans son formulaire) emporte son historique : résultats, incidents, références,
  appartenance aux services. C'est en effet le hub, et non l'agent, qui étiquette ces
  résultats ; rien ne change sur l'agent. Les pages listent d'abord ce nœud, puis les agents
  par nom.

Chaque nœud étiquette ses résultats avec `site:` et possède sa base, ses utilisateurs et son
administration : les nœuds s'administrent séparément, ce qui convient à des points de vue
interne et externe qui n'exécutent pas les mêmes sondes.

### Services et consolidation

Vous associez des sondes de plusieurs nœuds en un **service**, une cible logique, dans
`/admin/services`. Un service réunit une sonde interne et une ou plusieurs sondes externes,
même si leurs noms diffèrent. Le hub consolide ses membres selon la politique
`consolidation` :

- `all-up` (par défaut) : UP seulement si **tous** les membres sont UP (révèle toute panne
  partielle).
- `any-up` : UP si **au moins un** membre est UP (panne totale ou simple accroc local).
- `quorum` : UP si une majorité des membres est UP.

Un membre dont le dernier résultat est plus ancien que le `stale_after` de son agent est
affiché `stale` et exclu du compte. Activez `auto_service_by_name` (dans `/admin/settings`)
pour créer d'office un service pour chaque nom de sonde vu sur au moins deux sites. La page
d'un service (`/service/<nom>`) détaille l'historique, la latence et les incidents par nœud.

**La disponibilité du service, pas celle d'un point de vue.** La page d'un service commence
par une ligne **service**, dont la disponibilité est consolidée entre ses membres avec la
même politique que son état : l'accroc d'un seul nœud ne passe plus pour une panne du
service. Les lignes par nœud restent en dessous, pour ce qu'elles sont : la disponibilité
*vue de ce nœud*, qui distingue une panne du service d'un problème de chemin réseau.

**Lire le résultat :** interne UP + externe DOWN ⇒ le service tourne mais n'est pas joignable
de l'extérieur (réseau, pare-feu, DNS externe). Interne DOWN + externe DOWN ⇒ le service est
mort. Le tableau de bord affiche une carte consolidée, qui détaille les membres dès que l'un
d'eux n'est pas UP, et le hub envoie une alerte de **divergence** distincte
(`payments: members diverge — inside/pay UP, edge/pay-ext DOWN`), souvent le signal le plus
utile. Les alertes d'un membre sont préfixées par le site (`[edge] …`).

### Confier une sonde aux agents externes

Pour surveiller une même cible **publique** depuis plusieurs points de vue, créez la sonde
sur le hub et, dans la case **Deploy to external nodes** de l'éditeur, cochez les agents qui
doivent aussi l'exécuter ; un service consolidé se forme alors tout seul. Chaque agent se
présente au hub (`hub_url`) et récupère les sondes qui lui sont confiées ; rien n'est poussé
vers lui. Seuls `http`, `websocket`, `imap`, `smtp`, `pop`, `ping` et `tcp` peuvent l'être, et tout
mot de passe est d'abord retiré. Les sondes purement internes (bases de données, services
privés) ne quittent jamais le hub. Voir la frontière de confiance dans
[HA.md](HA.md).

Les agents surveillent aussi le hub. Un agent qui ne parvient plus à se présenter depuis
3 minutes envoie **HUB UNREACHABLE** sur ses propres `defaults.alerts`, puis **HUB BACK**
quand le hub répond de nouveau, sans rappel entre les deux (`hub_watch`, voir
[HA.md](HA.md#les-agents-surveillent-le-hub--disponible)).

## Performance web (`timings`)

La latence d'une sonde `http` répond à « est-ce en ligne, et à peu près à quelle vitesse ? » :
elle réutilise sa connexion et ne lit le corps que pour vérifier `body_regex`. Pour suivre la
performance d'un site, et voir si une mise en production l'a ralenti, ajoutez `timings` :

```yaml
- name: shop-home
  type: http
  url: "https://shop.example.com/"
  timings: 15m        # une mesure détaillée toutes les 15 minutes (minimum 1m)
  cache_bust: true    # atteindre l'application derrière Varnish / CDN / cache de page
```

À cet intervalle, en plus de la vérification de disponibilité, la sonde prend une **mesure à
froid** : nouvelle connexion, en-têtes `Accept` d'un navigateur, page lue en entier,
redirections suivies. La mesure se décompose en **DNS**, **connect**, **TLS**, **server** (de
la requête envoyée au premier octet : le travail de l'application) et **transfer**, avec le
code final, le protocole, la taille de la page et les en-têtes de cache (`X-Drupal-Cache`,
`X-Cache`, `Age`, `CF-Cache-Status`…). La page de détail montre les phases empilées dans le
temps et leurs p50/p95 par nœud. Avec plusieurs nœuds, on distingue un chemin lent
(connect/TLS en hausse sur un nœud) d'une application lente (server en hausse partout). Ces
mesures n'influent jamais sur l'état ni sur la disponibilité, et suivent la durée de
conservation des résultats.

Sans `cache_bust`, une page en cache répond en quelques millisecondes quoi que fasse
l'application ; avec, chaque mesure porte un paramètre `_eyoradar` unique. Les agents mesurent
aussi : **mettez-les à jour avant de leur confier une sonde avec `timings`**, car un agent
plus ancien refuse ce champ inconnu.

Derrière un cache, `cache_bust` crée un objet par mesure, gardé pendant la durée normale de la
page : quelques centaines par jour et par site, jamais réutilisés. Demandez à qui gère le
cache de laisser passer ces requêtes, par exemple dans le `vcl_recv` de Varnish :
`if (req.url ~ "[?&]_eyoradar=") { return (pass); }`. Pointez la sonde vers l'**URL finale** :
la mesure suit les redirections et additionne chaque saut (une nouvelle connexion à chaque
fois) ; la page de détail le signale.

### Alertes de dérive

Personne n'a à définir ce que « lent » veut dire pour un site : chaque sonde **apprend sa
propre référence**, la médiane de chaque phase sur une première **observation de 24 h**. Elle
ne retient que les mesures dans l'état de cache habituel (mélanger des HIT et des MISS ne
donne pas de médiane stable) et note le bruit du temps serveur (p90 − médiane). Ensuite, à
chaque mesure, le **temps serveur médian des 2 dernières heures** lui est comparé. Une dérive
de plus de **+20 %** envoie un **avertissement** `PERF DRIFT` sur les canaux de la sonde
(route de son groupe comprise), puis `PERF DRIFT CLEARED` au retour. Ce n'est jamais un
incident et cela ne touche jamais la disponibilité. La dérive doit aussi dépasser deux fois le
bruit mesuré et 10 ms : une page en cache servie en 4 ms n'alerte donc pas pour 1 ms. Elle se
referme sous 80 % de ce qui l'a déclenchée, pour ne pas osciller autour du seuil.

La dérive est **jugée depuis le nœud le plus proche du site** (temps de connexion le plus
court dans sa référence). Depuis un nœud lointain, le temps serveur est surtout du réseau
(263 ms depuis le Canada pour une page servie en 4 ms à côté) et une régression s'y noie. Les
autres nœuds affichent leur référence, sans verdict, et une régression envoie un seul
avertissement, pas un par nœud.

**Le client règle lui-même ces 20 %** : sur la page de la sonde, toute personne qui la voit
(compte client à périmètre limité compris) les fixe pour la sonde ou pour tout son groupe, et
la page indique qui l'a fait et quand. **Réinitialisez la référence** après un changement
accepté (une page plus lourde qui devient la norme) : elle est réapprise, et l'avertissement
ouvert se ferme en citant l'auteur. Changer l'URL ou `cache_bust` relance l'observation. Les
administrateurs règlent les valeurs par défaut (durée d'observation, nombre minimal de mesures,
fenêtre récente, plancher, hystérésis) et voient toutes les références et tous les seuils dans
**`/admin/perf`**.

### Core Web Vitals (worker de labo)

LCP et CLS n'existent que dans un navigateur, et eyoRadar reste un unique binaire léger. Un
**worker séparé** (le projet `pagespeed`, pas encore publié), dans son propre conteneur et
jamais sur les sondes, charge donc les pages dans Chrome sans interface et envoie ses mesures
ici. Réglez `vitals` sur une sonde http :

```yaml
- name: shop-home
  type: http
  url: "https://shop.example.com/"
  vitals: 1h          # une mesure de labo par heure (minimum 15m)
```

Le worker lit `GET /api/vitals/targets` (les sondes avec `vitals`, et celles qui sont dues),
charge chaque page trois fois avec le profil mobile de Lighthouse (téléphone de milieu de
gamme, 4G lente, cache vide), relève **LCP, CLS, FCP, TTFB** avec la bibliothèque
`web-vitals` de Google, liste les images réellement téléchargées et envoie les médianes en
`POST` à `/api/vitals/results`, avec un jeton d'API limité à la portée `vitals` (voir
[API d'administration](#api-dadministration)). eyoRadar les enregistre, les affiche et les
juge ; sans worker, rien n'est mesuré et la section le dit.

La page de la sonde gagne une section **Core Web Vitals** : les chiffres situés dans les
seuils de Google (LCP bon ≤ 2,5 s, mauvais > 4 s ; CLS bon ≤ 0,1, mauvais > 0,25), le LCP de
chaque mesure dans le temps, l'image la plus lourde, les images sans `width`/`height`. Elle
suit la même logique d'apprentissage puis de comparaison que le temps serveur : après
l'observation, un avertissement part sur les canaux de la sonde quand

- le **LCP** dépasse le pourcentage de dérive de la sonde (et 250 ms, et deux fois son bruit
  d'une mesure à l'autre) ;
- le **CLS** sort de la bonne plage (0,1) ou monte de 0,05 au-dessus de sa référence ;
- le **poids de la page** dépasse le pourcentage de dérive (et 250 Ko), typiquement à cause
  d'une image lourde non optimisée ;
- les **images sans dimensions** sont plus nombreuses que dans la référence, dès la mesure
  suivante : le navigateur ne peut pas réserver leur place et la page saute.

Ces avertissements comparent une page à elle-même : une page déjà lente pendant
l'apprentissage n'en déclenche jamais. D'où le **bilan de référence** : une fois celle-ci
apprise, un message par page la donne avec le verdict de Google (« LCP 7.10s, poor (Google:
good under 2.50s, poor over 4.00s) · CLS 0.004, good · page 10.0 MB · 2 image(s) without
width/height · heaviest image … »), sur les mêmes canaux, entre 8 h et 20 h à l'heure du hub
(les références apprises la nuit sont annoncées à 8 h, pas à 2 h du matin). L'apprentissage
demande à la fois la durée d'observation et assez de mesures réussies (18 à raison d'une par
heure) : les échecs ne comptent pas et le prolongent, et la page affiche les deux compteurs.

Les valeurs actuelles sont les médianes des **trois dernières mesures réussies**, quel que
soit le temps qu'elles ont mis à venir (dans la limite de six intervalles) : un worker en
retard ralentit les alertes au lieu de les faire taire.

**Plusieurs workers.** Chaque worker demande ses propres pages
(`/api/vitals/targets?worker=<nom>` ; un worker qui ne se nomme pas est `lab`). Une page
appartient à un seul worker : le ralentissement ×4 du processeur dépend de la machine, et une
page mesurée sur deux donnerait deux séries incomparables. Une nouvelle page va à un worker
actif qui l'a déjà mesurée, sinon au moins chargé, d'après le coût mesuré de ses pages
(`took_ms` dans chaque résultat). Une page ne change de worker que si le sien n'a rien demandé
depuis 2 heures ou a été oublié dans `/admin/perf` ; elle réapprend alors sa référence.
`/admin/perf` → *Lab workers* répond à « est-ce que ça tient ? » : la part prévue de l'heure de
chaque worker (à garder sous 75 %), le temps réellement passé dans la dernière heure, et pour
chaque page son intervalle réel et sa durée de mesure, celles qui attendent depuis plus de deux
intervalles en premier. Un worker qui dépasse son heure n'échoue pas, ses pages arrivent en
retard : ajoutez un worker, ou espacez les pages les moins critiques (`vitals: 4h`).

Le pourcentage de dérive, la réinitialisation et l'explication sont ceux de la sonde (voir
[Alertes de dérive](#alertes-de-dérive)). `vitals` n'est jamais envoyé aux agents.

## Utilisateurs et accès

eyoRadar a deux rôles : **admin** (gère utilisateurs, sondes et pages d'état) et **user**
(consulte le tableau de bord). L'authentification est **inactive tant qu'aucun compte
n'existe** : une installation neuve a un tableau de bord public. **Créez donc le premier
administrateur avant d'exposer un nœud.**

Créez-le depuis le terminal (cela active l'authentification) :

```sh
./eyoradar -config eyoradar.yaml -adduser alice   # demande un mot de passe
```

Dès lors, `/` et les pages de détail demandent une connexion ; les pages publiques
`/status/<nom>`, `/static`, `/healthz` et le point d'accès `/api/results` des agents restent
ouverts. Les administrateurs gèrent tout depuis **`/admin`** (Users, Probes, Settings, Alerts,
Web performance, Agents, Services, Status pages, SLA report et Export de la configuration).
Les mots de passe sont hachés en PBKDF2-SHA256 ; les sessions sont côté serveur (SQLite),
derrière un cookie `HttpOnly` et `SameSite=Lax`.

Un **user** ne voit que son **périmètre**, réglé dans `/admin/users`, par exemple les sondes
d'un client. C'est une liste, séparée par des virgules, d'onglets ou de paires `onglet/groupe`,
sans tenir compte de la casse : `clients/acme, clients/foo` montre deux groupes de l'onglet
Clients, `clients` tout l'onglet, `internal` les sondes sans catégorie. Tout le reste disparaît
pour cet utilisateur (cartes, totaux, indicateur « down now », incidents, pages des nœuds) et
les pages de détail correspondantes répondent 404. **Un user sans périmètre ne voit rien** : un
compte créé sans périmètre ne doit pas voir tous les clients. Le formulaire l'exige donc, et le
journal du hub nomme les anciens comptes qui n'en ont pas. Les administrateurs ne sont jamais
limités. Un user est en lecture seule dans son périmètre, à deux exceptions près. Sur ses
sondes avec `timings`, il règle le seuil de l'alerte de dérive et réinitialise la référence
(voir [Alertes de dérive](#alertes-de-dérive)) : un client maîtrise ainsi la sensibilité de ses
alertes. Et sur toutes ses sondes, il peut ouvrir une
[fenêtre de maintenance](#fenêtres-de-maintenance). La page indique qui a changé quoi et quand.

## Gérer les sondes à chaud

Les sondes vivent dans la base SQLite et se gèrent dans **`/admin/probes`** : ajoutez,
modifiez, activez, désactivez, **dupliquez** ou supprimez une sonde, et elle démarre ou
s'arrête **aussitôt**, sans redémarrage. Chaque sonde se modifie comme un petit document YAML,
avec la même syntaxe que le fichier de configuration : tous les types sont donc pris en charge.
Dupliquer ouvre une copie sous un nom libre (`<nom>-copy`), sans rien ressaisir. La liste montre
la catégorie (l'onglet du tableau de bord) et le groupe de chaque sonde, et se trie d'un clic
sur un en-tête (un second clic inverse l'ordre, qui est mémorisé).

Deux niveaux facultatifs organisent le tableau de bord : `group` réunit des sondes sous un titre
(DNS, Web, Mail…) et `category`, un niveau au-dessus, le découpe en **onglets** (Internal,
Clients…), pour qu'une longue liste reste lisible. Chaque onglet porte un indicateur de santé ;
celui de l'en-tête et le bandeau « down now » restent globaux : un problème n'est jamais caché
derrière un onglet que vous ne regardez pas. Les sondes sans catégorie vont dans un onglet par
défaut ; les onglets n'apparaissent que si vous catégorisez une sonde.

La configuration gérée (sondes, `defaults`, `alerts` et leur routage par groupe, `agents`,
`services`, pages d'état, consolidation, conservation et paramètres de dérive) vit en base et se
modifie dans `/admin` (`/admin/probes`, `/admin/settings`, `/admin/alerts`, `/admin/perf`,
`/admin/agents`, `/admin/services`, `/admin/pages`), avec effet immédiat. Le fichier YAML ne
porte que l'**identité du nœud** (`listen`, `database`, `site`, `role`, `agent_token`,
`retention` et les champs de haute disponibilité, voir [HA.md](HA.md)) ; ses
sections gérées amorcent la base **une seule fois**, au premier démarrage (base vide), et sont
ignorées ensuite.

### API d'administration

Les automatisations (CI, script, assistant) gèrent les sondes avec un **jeton nommé** plutôt
qu'une session de navigateur. Un administrateur le crée dans **`/admin/tokens`** (nom, portées) ;
il n'est affiché **qu'une fois**, seul son SHA-256 est enregistré, chaque appel est inscrit au
journal avec le nom du jeton, et le révoquer le refuse aussitôt. La portée `probes` donne :

```sh
H="Authorization: Bearer $EYORADAR_TOKEN"
curl -H "$H" https://eyoradar.example.com/api/admin/probes            # toutes les sondes : nom, activée, yaml
curl -H "$H" https://eyoradar.example.com/api/admin/probes/shop-home  # une sonde
# définir (ou retirer, avec null) des champs de premier niveau en gardant le reste :
curl -X PATCH -H "$H" -d '{"set": {"cache_bust": true, "url": "https://shop.example.com/fr"}}' \
     https://eyoradar.example.com/api/admin/probes/shop-home
# créer ou remplacer à partir d'un document complet (son nom doit correspondre au chemin) :
curl -X PUT -H "$H" -d '{"yaml": "name: shop-home\ntype: http\nurl: https://shop.example.com/\n"}' \
     https://eyoradar.example.com/api/admin/probes/shop-home
```

Une écriture suit le même chemin que le formulaire : même validation (un document refusé répond
`422` avec la raison et ne change rien), effet immédiat, et un changement d'URL ou de
`cache_bust` relance l'observation de la dérive. Renommer, activer et supprimer restent dans
l'interface d'administration.

## Pages d'état

Une **description du projet** en une ligne (`/admin/settings`) s'affiche sous le titre de la
page d'accueil anonyme et de chaque page d'état publique.

Les administrateurs composent les pages publiques dans **`/admin/pages`**. Créez une page, puis
ajoutez-y des sondes **et des services** existants ; elle est servie sans connexion à
**`/status/<slug>`** (minuscules, chiffres, tirets). Sur une page publique, un service ne montre
que son historique consolidé (gris quand tout va bien, moitié rouge si une partie des membres
est en panne, rouge si tous le sont) ; les nœuds et les noms de sondes restent privés. C'est
utile pour partager une partie de votre supervision sans exposer tout le tableau de bord.

### Modules d'état pour d'autres sites

**`/admin/embeds`** compose un petit panneau d'état qu'un site affiche dans ses propres pages,
par une iframe. Choisissez ses lignes (votre libellé, un détail, et le service ou la sonde qui la
mesure), son look (panel, terminal, minimal, badge d'une ligne), ses couleurs (sombre, clair,
celles du visiteur), son accent et sa langue, puis collez le code donné par l'éditeur.

- **Seuls les sites que vous nommez peuvent l'afficher.** Chaque module liste des adresses exactes
  (`https://example.com`, sans joker) ; les navigateurs refusent de l'afficher ailleurs, et un
  nouveau module n'est autorisé nulle part. Toutes les autres pages d'eyoRadar refusent toujours
  d'être intégrées.
- **Il est public.** La liste dit où le module peut être *affiché* ; quiconque ouvre son adresse
  peut le lire. Il ne contient donc que vos libellés, un état et la disponibilité sur 30 jours :
  jamais le nom d'une sonde, une adresse ou une erreur.
- **Il n'affirme pas « ok » sans mesure.** Une ligne sans résultat récent indique *indisponible*,
  et une ligne dont la sonde a disparu s'efface. Si le nœud ne répond plus, le module se masque.
- **Une panne s'affiche après 15 minutes** (de 0 à 120, par module) ; d'ici là, la ligne reste
  « ok ». Une fenêtre de maintenance est affichée comme telle.

Quel que soit le trafic de ces sites, un module est calculé au plus une fois toutes les 30 secondes.
Les modules font partie de `-backup`, pas de l'export YAML.

## Rapports SLA

**`/admin/sla`** établit un rapport mensuel de disponibilité pour un **service** ou un **groupe
de sondes** (celles d'un client). Choisissez la cible et un mois civil (heure du serveur) pour
obtenir : le pourcentage consolidé, calculé avec la **même politique que l'état affiché** à
partir des compteurs horaires exacts `ok_count`/`total` ; les chiffres par nœud ; les incidents
qui touchent la période ; et la couverture des mesures (heures mesurées sur heures de la
période, pour qu'un trou soit signalé et non compté comme disponible). Pour un groupe, les nœuds
de chaque sonde sont d'abord consolidés selon la politique configurée, puis le groupe n'est
disponible que si toutes ses sondes le sont. Un export CSV contient les compteurs horaires
eux-mêmes : le destinataire peut toujours recalculer le pourcentage livré, et c'est ce qui le
rend défendable dans une discussion de SLA. L'effacement des succès bruts (voir plus bas) ne
change jamais ces chiffres. Les vérifications faites pendant une
[fenêtre de maintenance](#fenêtres-de-maintenance) sont exclues des chiffres comme des
compteurs, et le rapport liste les fenêtres.

## Droits pour le ping

Le ping non privilégié (`privileged: false`, par défaut) demande :

```sh
sudo sysctl -w net.ipv4.ping_group_range="0 2147483647"
```

Le ping privilégié (`privileged: true`) demande des sockets bruts :

```sh
sudo setcap cap_net_raw+ep ./eyoradar
```

ou `AmbientCapabilities=CAP_NET_RAW` dans l'unité systemd (voir
[`deploy/eyoradar.service`](../../deploy/eyoradar.service)). eyoRadar teste le ping au démarrage et
s'arrête en indiquant la correction si les droits manquent.

## Stockage et conservation

Les résultats et les incidents sont dans un seul fichier SQLite (`database`). Les données
suivent trois durées indépendantes, réglables dans **`/admin/settings`** ; le nettoyage a lieu
chaque heure, par petits lots, pour ne jamais bloquer le nœud :

- **Succès bruts** (`success_retention`, 30 jours par défaut). Au-delà de quelques semaines, ils
  ne servent à aucune vue (les longues périodes lisent l'agrégat horaire), alors qu'ils
  représentent presque toute la base. Les effacer garde le fichier autour de 100 Mo au lieu de
  plusieurs gigaoctets par an, **sans toucher aucun chiffre SLA** : la disponibilité se calcule
  à partir des compteurs exacts `ok_count`/`total` de l'agrégat, jamais des lignes brutes. Vide
  = pas de distinction (les succès suivent les statistiques).
- **Statistiques** (`results_retention`, par défaut la `retention` du nœud, 1 an). Les *échecs*
  bruts, avec leur date et leur message d'erreur (la preuve pour le SLA), sont gardés aussi
  longtemps et alimentent le tableau Errors de la page de détail (toutes les périodes, au moins
  les dernières 24 h).
- **Historique des incidents** (`incidents_retention`, par défaut la `retention` du nœud). Le
  registre des pannes : gardez-le un an ou plus pour une trace légale ou contractuelle. Les
  incidents ouverts ne sont jamais effacés.

Les compteurs horaires sont gardés aussi longtemps que la *plus longue* des durées statistiques
et incidents, et jamais moins d'un an : les graphiques sur de longues périodes et tous les
pourcentages survivent à l'effacement des lignes brutes. Les durées utilisent le format de Go
(`720h` ; un an vaut `8760h`).

L'espace libéré est rendu au système de fichiers sur les bases créées par cette version
(`auto_vacuum` incrémental). Une base créée par une version antérieure réutilise les pages
libérées mais garde sa taille maximale jusqu'à un `VACUUM` ponctuel ; le plus simple est de
restaurer une copie faite par `-backup`, qui est compactée.

## Sauvegarde et amorçage d'un nœud

Deux outils complémentaires. Pour les **données** (résultats, agrégats, incidents, utilisateurs :
toute la base) :

```sh
eyoradar -config eyoradar.yaml -backup /var/backups/eyoradar-$(date +%F).db
```

La commande écrit une copie cohérente et compactée avec `VACUUM INTO` de SQLite, **sans risque
pendant que le nœud tourne**, alors que copier le fichier `.db` oublie le WAL sans prévenir.
Elle refuse d'écraser un fichier existant : elle se place telle quelle dans une ligne cron.

Pour la **configuration gérée** (dont la base fait foi), réécrivez-la en YAML, comme sauvegarde
ou point de départ d'un autre nœud :

```sh
eyoradar -config eyoradar.yaml -export full    # réglages, alertes et routes, agents, sondes, services, pages
eyoradar -config eyoradar.yaml -export probes  # sondes seulement (sans le routage des alertes)
```

Les deux se téléchargent aussi depuis **`/admin`**. Le résultat a la forme attendue pour amorcer
un nœud : **restaurer revient à pointer un nœud à la base vide vers ce fichier**. L'identité du
nœud (`listen`, `database`, `site`, `role`, `agent_token`) n'est jamais exportée : elle est
propre à chaque nœud et relève du déploiement. `-export` n'a besoin que du chemin de la base et
fonctionne donc sans les secrets d'exécution. Un export **full** contient les secrets présents en
base (une URL d'alerte enregistrée avec `${VAR}` reste une référence) : traitez-le en
conséquence. L'état de la dérive de performance (paramètres, seuils fixés par les clients,
références apprises) n'en fait pas partie, et les références se réapprennent en un jour ;
`-backup` copie toute la base, cet état compris.

## Venir d'Uptime Kuma

```sh
eyoradar -config eyoradar.yaml -import-kuma kuma.db          # montre ce qui serait importé, n'écrit rien
eyoradar -config eyoradar.yaml -import-kuma kuma.db -apply   # importe
```

Démarrez d'abord eyoRadar une fois, pour que sa base existe, puis redémarrez-le (ou
envoyez-lui `SIGHUP`) après l'import. Le fichier de Kuma est ouvert en lecture seule. Pour
travailler sur une copie, arrêtez Kuma ou utilisez `sqlite3 kuma.db ".backup copie.db"` :
copier le fichier d'un Kuma en marche peut manquer ses dernières données. Seul SQLite est lu,
pas MariaDB. Ce fichier contient des mots de passe, et la base d'eyoRadar en contiendra aussi
après l'import.

**Sondes.** Les types `http`, `keyword`, `ping`, `port` (notre `tcp`), `dns`,
`websocket-upgrade`, `postgres`, `redis` et `smtp` sont traduits, avec leur groupe, leur
intervalle, leur délai maximal, leurs en-têtes et leur authentification basique ou par jeton ;
les essais de Kuma deviennent `failure_threshold`. Une sonde en pause dans Kuma, ou dans un
groupe en pause, arrive en pause. De même si un réglage sans équivalent changerait son verdict
(mode inversé, mot-clé inversé, corps de requête, plusieurs codes HTTP acceptés, proxy,
conditions…) : le rapport la nomme, à vous de vérifier. Les autres types sont listés mais pas
importés. Les notifications, pages d'état, étiquettes et fenêtres de maintenance ne sont pas
reprises : les sondes alertent sur vos canaux par défaut.

**Historique.** Tout ce que Kuma a gardé (un an par défaut en 2.x, 180 jours en 1.x) :
disponibilité, latence et pannes. Kuma 2.x garde des chiffres par heure pendant 30 jours, et un
seul total par jour au-delà ; les échecs d'une telle journée sont placés aux heures de ses pannes
connues, et sa latence est la moyenne du jour. Une panne ne dure que tant que
Kuma mesurait : si Kuma ou la sonde a été arrêté entre-temps, elle s'arrête là. Comme dans
Kuma, un essai raté avant une nouvelle tentative réussie compte comme un échec. Les dernières 24 heures et les barres se remplissent
avec les contrôles d'eyoRadar.

Un import ne modifie jamais l'existant : une sonde du même nom garde sa définition et ne reçoit
que l'historique antérieur au sien, ou rien si elle surveille une autre cible. Relancer le même
import n'ajoute rien.

## Tests

```sh
go test ./...
```

Les tests d'intégration avec une base sont ignorés, sauf si vous indiquez un serveur :

```sh
docker run --rm -e POSTGRES_PASSWORD=secret -p 5432:5432 postgres:16
EYORADAR_TEST_PG_DSN="postgres://postgres:secret@localhost:5432/postgres?sslmode=disable" go test ./internal/check/

docker run --rm -p 1521:1521 -e ORACLE_PASSWORD=secret gvenzl/oracle-free:23-slim
EYORADAR_TEST_ORA_DSN="oracle://system:secret@localhost:1521/FREEPDB1" go test ./internal/check/
```

### Serveur de démonstration (travail sur l'interface, captures)

```sh
go test -tags demo -run TestDemoServe -timeout 0 ./internal/web/   # http://127.0.0.1:8099
```

`internal/web/demo_test.go` sert la vraie interface sur une base jetable préremplie : deux nœuds,
des onglets Internal et Clients, une sonde en panne, un avertissement, des incidents, une page
d'état publique et des mesures de performance web, avec une régression simulée après une mise en
production. Aucune sonde ne s'exécute : c'est sans risque partout. Chaque requête est connectée
comme `?as=admin` (par défaut) ou `?as=acme` (un user limité à `clients/acme`) ; `?as=anon` reste
anonyme. Un navigateur sans interface peut ainsi capturer les pages connectées :

```sh
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new \
  --window-size=1440,1300 --screenshot=dash.png "http://127.0.0.1:8099/?as=acme"
```

Chrome sans interface ne descend pas sous environ 500 px de large ; pour vérifier l'affichage sur
téléphone, chargez la page dans une `<iframe>` de 375 px depuis un fichier HTML local et capturez
celui-ci. `DEMO_ADDR` change l'adresse d'écoute.

## Conception

- Une goroutine par sonde → un canal de résultats → un seul consommateur (un seul écrivain
  SQLite, un automate d'alertes sans verrou).
- Tout est embarqué : gabarits, htmx, CSS, logo. Ni CDN, ni CGO, ni ORM, ni dépendance de
  routage.
