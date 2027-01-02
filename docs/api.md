# API HTTP

`openqiarad` expose une API REST sur le port du serveur web (`-web`, `:80`
par défaut). C'est la seule interface programmatique : l'UI embarquée ne
fait rien qu'un client tiers ne puisse faire.

Toutes les réponses sont en JSON, y compris les erreurs :

```json
{"error": "le code doit être composé de 4 chiffres"}
```

Le corps d'une requête est limité à 64 Kio (la caméra a 128 Mo de RAM, sans
swap) : au-delà, la réponse est un `400`.

> **Spécification machine** — [`openapi.json`](openapi.json) (OpenAPI 3.1)
> décrit les mêmes routes avec leurs schémas complets : de quoi générer un
> client, alimenter Postman ou Bruno, ou produire une page de documentation :
>
> ```console
> $ npx @redocly/cli@latest build-docs docs/openapi.json -o /tmp/api.html
> ```
>
> Cette page-ci reste la lecture de départ : elle déroule les cas d'usage dans
> l'ordre où on les rencontre, là où la spécification est organisée par route.

## Versionnage

Tout est sous **`/api/v1`**. Deux réponses distinguent une route disparue
d'une route inexistante :

- **`410 Gone`** — une route non versionnée, retirée définitivement. Les
  correspondances sont dans les tableaux ci-dessous ; elles ne sont pas
  calculables mécaniquement (`/api/alarm` est devenu
  `/api/v1/commands/alarm`, `/api/codes` est devenu `/api/v1/kpd/codes`).
- **`404 Not Found`** — une route `/api/v1/…` absente de cette version :
  faute de frappe, méthode non supportée, ou route plus récente que le
  daemon installé. Réessayer après mise à jour a du sens, là où un `410`
  est définitif.

```console
$ curl -s http://camera/api/status
{"error":"API non versionnée supprimée, voir /api/v1","path":"/api/status","see":"docs/api.md","version":"v1"}

$ curl -s http://camera/api/v1/typo
{"error":"route inconnue","path":"/api/v1/typo","method":"GET","see":"docs/api.md"}
```

## Authentification

HTTP Basic, utilisateur fixe `admin`, mot de passe défini via
`PUT /api/v1/config/admin` et supprimé via `DELETE /api/v1/config/admin`.
**Tant qu'aucun mot de passe n'est configuré, l'API est ouverte** — y compris
les commandes qui pilotent le matériel.

```console
$ curl -u admin:motdepasse http://camera/api/v1/status
```

L'auth couvre tout le serveur, catch-all `410` compris, sauf la session
ci-dessous et ce qu'il faut pour afficher la page de connexion (`/admin.css`,
`/icons/`).

Un navigateur a une page de connexion à la place, servie en `401` à toute
adresse qu'il ouvre (`Accept: text/html`) :

| Méthode | Chemin | Corps | Effet |
|---|---|---|---|
| `POST` | `/api/v1/session` | `{password}` | pose un cookie valable 90 jours, `401` si le mot de passe est faux |
| `DELETE` | `/api/v1/session` | — | efface le cookie de ce navigateur |

La caméra ne retient aucune session : le cookie est signé avec une clé à elle,
gardée dans `openqiara.json`. Il survit donc à un redémarrage, et on ne peut pas
déconnecter un seul appareil à distance : changer le mot de passe les déconnecte
tous, sauf celui qui le change. Les scripts et les applications n'ont pas besoin
de cookie, Basic reste fait pour eux.

Avec `allow_framing` (plus bas), le navigateur garde sa propre fenêtre de mot de
passe : il n'envoie pas le cookie dans le cadre d'un autre site.

Hors du réseau de la maison (adresse publique, IPv6 compris), la caméra répond
`403` tant qu'aucun mot de passe n'est réglé. Avec un mot de passe, tout répond
sauf la vidéo (`/stream/`), qui reste réservée à la maison, sauf si
`"remote_video": true` est écrit dans `openqiara.json`. Un VPN de type Tailscale
compte comme la maison, un reverse proxy installé chez vous aussi.

La page refuse de s'afficher dans le cadre d'un autre site. Pour la carte « page
web » de Home Assistant : `"web": {"allow_framing": true}` dans
`openqiara.json`. Ce fichier n'est lu qu'au démarrage : redémarrer juste après
l'avoir modifié, sinon le prochain enregistrement depuis la page l'écrase.

Un mot de passe que la caméra n'a pas encore vérifié prend environ 1 s, un
seul à la fois. Après un mauvais, le suivant attend 1 s, puis 2, puis 4,
jusqu'à 30 s, d'où qu'il vienne : la réponse arrive plus tard, sans code
d'erreur particulier. Un client dont le mot de passe a déjà été accepté
n'attend jamais, sauf après un redémarrage ou un changement de mot de passe.

## Appels depuis un navigateur

Seule la page de la caméra peut piloter l'API depuis un navigateur : un ordre
(`POST`, `PUT`, `DELETE`) venant d'un autre site répond `403`, et aucun
en-tête CORS ne laisse un autre site lire les réponses. Les scripts et les
applications n'envoient pas d'en-tête `Origin` : rien ne change pour eux.

Sans mot de passe, la caméra ne répond en outre qu'à son adresse IP, à un nom
sans point ou à un nom de réseau domestique (`.local`, `.lan`, `.home`,
`.internal`, `.localdomain`, `.home.arpa`). Derrière un reverse proxy avec
votre propre domaine, configurez un mot de passe.

## Ressources et commandes

L'API distingue deux familles, et la distinction n'est pas cosmétique.

| | Ressources | Commandes |
|---|---|---|
| Chemins | `/sensors`, `/config`, `/alarm`, `/kpd`, `/status`, `/update` | `/commands/*` |
| Sémantique | un état qu'on lit et qu'on écrit | un effet matériel qu'on déclenche |
| `GET` sûr, `PUT` idempotent | oui | sans objet |
| Ce que signifie `200` | l'état est celui décrit | la commande est **acceptée** |

**Une commande qui répond `200` n'a pas forcément été exécutée.** Elle a été
acceptée. Trois cas où l'écart est visible :

- `POST /commands/reboot` répond **avant** de redémarrer. Un échec de
  `reboot` n'est jamais remonté.
- `POST /commands/alarm` renvoie un état *optimiste*. En mode `alarmo`, la
  vérité arrive quelques centaines de ms plus tard via MQTT et peut
  contredire la réponse. Pour l'état réel, lire `GET /api/v1/alarm` ou
  s'abonner au flux SSE. `502` si Home Assistant est injoignable (l'ordre
  n'est pas transmis) ou ne répond pas (il a pu passer ou non) : le message
  dit lequel.
- `PUT /kpd/codes` persiste les codes ; ils partent au prochain réveil du
  clavier. Le `200` ne dit rien du clavier, seulement de la config.

Ne « corrigez » pas les commandes en ressources REST : elles ne modélisent
pas un état, elles déclenchent un effet.

---

## Ressources

### État

| Méthode | Chemin | Réponse |
|---|---|---|
| `GET` | `/api/v1/status` | `{uptime, mqtt_connected, sensor_count, version}` |
| `GET` | `/api/v1/alarm` | `{state, armed_at?, triggered_by?, previous_state?, timer_remaining?}` |

`state` ∈ `disarmed`, `armed_away`, `armed_night`, `arming`, `pending`,
`triggered`.

### Capteurs

| Méthode | Chemin | Corps | Réponse |
|---|---|---|---|
| `GET` | `/api/v1/sensors` | — | tableau de capteurs + `label`, `night_allowed`, `instant`, `detect` (caméras) |
| `PUT` | `/api/v1/sensors/{id}` | au moins un champ parmi `label`, `night_allowed`, `instant`, `detect` (caméras) | `{ok:true}` |
| `DELETE` | `/api/v1/sensors/{id}` | — | `{ok:true}`, `409` pour la caméra principale |

`GET /sensors` renvoie l'état connu de chaque capteur, sans interroger la
radio : les capteurs le signalent eux-mêmes, et les changements arrivent
par le flux SSE. `night_allowed` : capteur ignoré quand l'alarme est
armée pour la nuit. `instant` : capteur qui déclenche l'alarme sans
délai d'entrée (une fenêtre). Les deux sont transmis à la sirène, qui
tient l'alarme. `siren_state` (sirène) : l'état qu'elle rapporte, pas
celui qu'on lui a demandé. Après un armement sans réponse, il garde sa
valeur d'avant alors que l'alarme est armée. Absent tant qu'elle n'a rien
rapporté depuis le démarrage.
`battery_low` (sirène) : pile faible, seuil fixé par le serveur (20 %).
Absent pour les autres capteurs, dont on ne sait pas si ce seuil leur
convient, et pour une sirène qui n'a pas encore envoyé de niveau.

Chaque caméra est un capteur de type `CAM` : `shutter_open` (clapet),
`human` et `pet` (une personne, un animal en vue). La caméra principale,
celle qui répond à cette API, porte `main: true` et ne se supprime pas.
`air` : dernier relevé de son capteur d'air, toutes les 5 minutes,
`{quality, eco2, tvoc}`. `quality` ∈ `excellent`, `good`, `moderate`,
`poor`, `unhealthy`. `eco2` (ppm) est estimé d'après les composés
organiques volatils (`tvoc`, ppb), ce n'est pas une mesure de CO₂.
`health`, lu en même temps : `cpu_temp` (°C), `memory_mb` (disponible),
`data_used` et `media_used` (% occupés), `booted_at`, `old_recordings_mb`
(anciennes vidéos de l'application Qiara, absent s'il n'y en a pas).

`detect` dit ce qui déclenche l'alarme autonome en entrant dans le champ
d'une caméra : `["human"]`, `["pet"]`, les deux, ou `[]` (défaut) pour
rien. `night_allowed` et `instant` s'y appliquent comme aux autres
capteurs. La sirène ne connaît pas les caméras : si la caméra principale
tombe, seuls les détecteurs radio la déclenchent encore.

Une caméra en plus donne aussi `host` (l'adresse où elle sert elle-même sa vidéo, sur
`/stream/index.m3u8`) et `version`. `host` est absent tant qu'elle ne s'est
pas annoncée sur le réseau.

### Appairage

| Méthode | Chemin | Corps | Réponse |
|---|---|---|---|
| `POST` | `/api/v1/sensors/pair` | `{type}` | `{session}` |
| `GET` | `/api/v1/sensors/pair/{session}` | — | `{done, sensor?}` |
| `DELETE` | `/api/v1/sensors/pair/{session}` | — | `{ok:true}` |

`type` ∈ `DWS`, `PIR`, `SRN`, `KPD`, `CAM` : le premier capteur de ce type qui se
met en mode appairage est retenu. Après 3 appairages ratés d'affilée, la
route répond `500` jusqu'au redémarrage de la caméra (au-delà, le MCU
radio cesse de répondre).

`DELETE /sensors/{id}` arrête de servir le capteur mais ne le retire pas
du MCU, qui n'a aucun moyen d'oublier un capteur : le réinitialiser pour
qu'il se taise.

Une caméra en plus n'a pas de bouton d'appairage : installée comme telle,
elle attend un hub dès qu'elle est allumée. Une fois appairée, elle reçoit
par radio l'adresse du hub et une clé, puis s'annonce chaque minute sur
`POST /api/v1/satellites/announce`, réservé aux caméras. La clé ne circule pas :
chacune des deux prouve à l'autre qu'elle l'a, en signant ce qu'elle envoie
(`internal/satellite/proof.go`). Le contenu est signé, pas chiffré.

Boucler sur `GET` jusqu'à `done:true`, puis `DELETE` pour libérer la session
si l'utilisateur abandonne.

### Codes clavier (KPD)

| Méthode | Chemin | Corps | Réponse |
|---|---|---|---|
| `GET` | `/api/v1/kpd/codes[?sensor_id=N]` | — | `{sensor_id, codes: [{password, label?}]}` |
| `PUT` | `/api/v1/kpd/codes[?sensor_id=N]` | `{codes: [{password, label?}]}` | `{ok:true}` |

`sensor_id` désigne le clavier. Facultatif avec un seul clavier appairé ;
s'il y en a plusieurs, sans lui la réponse est `409`. Chaque clavier a sa
propre liste.

`PUT` remplace la liste entière : relire, modifier, renvoyer. Le clavier
reçoit la liste à chaque réveil et vérifie lui-même le code tapé.

- `password` = exactement 4 chiffres, sans doublon dans la liste.
- Au plus 10 codes. Ce n'est pas une limite connue du clavier (deux codes
  vérifiés sur le matériel), mais une marge prudente.
- Une liste vide est acceptée : le clavier n'est alors plus servi, il ne
  peut plus ni armer ni désarmer (sans code, sa touche OFF suffirait à
  désarmer).
- Une liste refusée (`400`) n'est pas enregistrée, même en partie.

Le modèle assume **un seul clavier** :

- `404` — aucun clavier appairé.
- `409` — plusieurs claviers appairés. L'API refuse de choisir plutôt que
  d'écrire sur l'un des deux au hasard.

### Configuration

| Chemin | `GET` renvoie | `PUT` accepte |
|---|---|---|
| `/api/v1/config` | agrégat de tout | — (lecture seule) |
| `/api/v1/config/mqtt` | idem, `password` masqué, `tls_*` en lecture seule | `{broker, username?, password?, topic_prefix?}` |
| `/api/v1/config/homekit` | idem, `pin` masqué | `{enabled, pin?, name?, camera?}` |
| `/api/v1/config/admin` | `{password_set}` — **jamais** le mot de passe ni son hash | `{password}` (8 caractères min., vide refusé) — `DELETE` désactive l'auth |
| `/api/v1/config/alarm` | idem, plus `mode_in_service` (lecture seule) | `{mode?, alarmo_command_topic?, alarmo_state_topic?, siren_sounds?, arming_delay_seconds?, pending_delay_seconds?, wail_duration_seconds?, shutter_follows?, shutter_at_start?}` — `shutter_follows` : `none`, `away` ou `all` ; `shutter_at_start` : `keep` ou `closed` |
| `/api/v1/config/web` | `{enabled}` | `{enabled}` |
| `/api/v1/config/update` | `{auto}` | `{auto}` |
| `/api/v1/config/camera` | `{upside_down, bitrate, day_night, brightness, contrast, lightness, saturation, night_max_shutter_us, night_max_sensor_gain, night_max_isp_gain}` | Les mêmes champs, optionnels — au moins un. `upside_down` tourne l'image de 180°, `bitrate` (`normal`, `high`) vise 1 ou 4 Mbit/s, `day_night` (`auto`, `day`, `night`) choisit la bascule infrarouge, `brightness`, `contrast`, `lightness` et `saturation` (0 à 100) règlent l'image de jour, les trois `night_*` plafonnent l'exposition en infrarouge (pose en µs de 1000 à 100000, gain capteur de 1024 à 8192000, gain ISP de 1 à 16383). Appliqué tout de suite, sur tous les flux, sauf `bitrate` : `hlcamd` ne le lit qu'à son lancement, la réponse porte alors `"reboot_required":true`. Gardé par `hlcamd`, donc absent de l'agrégat `/api/v1/config` |

Contraintes validées côté serveur (`400` sinon) :

- `broker` — schéma parmi `tcp`, `ssl`, `tls`, `mqtt`, `mqtts`, `ws`, `wss`
  (ou aucun), hôte non vide, port numérique dans `1..65535`. Schéma TLS
  obligatoire si des `tls_*` sont configurés (fichier uniquement, cf.
  [mqtt.md](mqtt.md)). Changer d'adresse demande de renvoyer aussi `password`
  si un mot de passe est enregistré : il n'est jamais envoyé à un autre broker.
- `pin` HomeKit — 8 chiffres, codes triviaux refusés (Apple les rejette de
  toute façon à l'appairage).
- `password` admin — 8 caractères minimum, ou chaîne vide pour **désactiver
  l'authentification**.
- `mode` ∈ `standalone`, `alarmo` · `siren_sounds` ∈ `all`, `alarm_only`,
  `none` · délais `0..255 s` (comptés par la sirène) · alarme `1..510 s`.

Notes :

- Les secrets sont masqués en lecture (`********`) : mot de passe MQTT et
  setup code HomeKit. Renvoyer cette valeur telle quelle en écriture laisse
  le secret stocké intact, ce qui permet à un client de relire la config et
  de la réécrire sans effacer ce qu'il n'a pas vu.
- **Les codes du clavier font exception** : `GET /api/v1/kpd/codes` les
  renvoie en clair, parce que l'UI les affiche pour que l'utilisateur les
  retrouve. Ce sont les codes qui désarment l'alarme — ne pas exposer cette
  API hors du réseau local, et configurer un mot de passe admin.
- `PUT /config/mqtt` répond `{"reboot_required":true}` : le broker n'est lu
  qu'au boot. `PUT /config/web` répond `{"restart_required":true}`.
- `PUT /config/alarm` porte `"reboot_required":true` tant que le `mode`
  enregistré n'est pas celui en service. D'ici au redémarrage, l'ancien mode
  continue : une maison armée reste surveillée, et `GET /alarm` en donne
  l'état.

### Mise à jour

| Méthode | Chemin | Réponse |
|---|---|---|
| `GET` | `/api/v1/update` | `{current, latest, update_needed, checked_at}` |
| `GET` | `/api/v1/update/status` | `{step, version?, progress?, bytes?, total_bytes?, error?}` |

`503` si l'OTA n'est pas configuré (build local sans `-ldflags`), `502` si
GitHub est injoignable.

Installation automatique (`PUT /config/update {"auto":true}`, coupée par
défaut) : check toutes les 6 h, le premier 10 min après le démarrage, et
install seulement alarme désarmée, d'une release plus récente (jamais de
retour à une version antérieure). Toute install OTA, manuelle comprise,
attend que l'alarme soit désarmée pour rebooter (état inconnu compris).

Une caméra en plus suit la version du hub : une fois la mise à jour de
celui-ci adoptée (essai compris), elle installe la même, avec le même essai
et le même retour arrière, et redémarre alarme désarmée. Rien à faire pour
elle dans l'UI.

Seules les 30 dernières releases servent à juger « plus récente » : une
caméra plus en retard que ça n'est plus mise à jour automatiquement.

Le nouveau binaire est en essai 40 min (la santé du watchdog MCU ne voit
une radio muette qu'après 30 min), puis adopté au premier contrôle de santé
OK. Au-delà de 4 démarrages avant ça, plantage ou reboot, `boot.sh` remet
l'ancien binaire et l'ancien `boot.sh`, reboote, et l'auto-update ne
repropose plus ce tag (`/data/ota_failed`). Une bascule ratée au boot
(/data plein) fait de même. Deux coupures de courant pendant l'essai
suffisent à rejeter une bonne release : la réinstaller à la main. Tag perdu
(`unknown`) : l'auto-update s'arrête jusqu'à ce qu'on supprime
`/data/ota_failed`. Pendant l'essai, ou tant qu'une install attend son
reboot, une nouvelle install répond `409` ; `scripts/deploy.sh` met fin à
l'essai.

---

## Commandes

| Méthode | Chemin | Corps | Effet |
|---|---|---|---|
| `POST` | `/api/v1/commands/alarm` | `{action}` | `arm_away`, `arm_night` ou `disarm` |
| `POST` | `/api/v1/commands/reboot` | — | redémarre la caméra |
| `POST` | `/api/v1/commands/recordings/erase` | `{sensor_id}` | efface **définitivement** les anciennes vidéos de l'application Qiara (`/media/720p`) de cette caméra, en arrière-plan |
| `POST` | `/api/v1/commands/shutter` | `{open, sensor_id?}` | ouvre/ferme le cache objectif ; `sensor_id` : la caméra visée, la principale sans lui |
| `POST` | `/api/v1/commands/siren/test` | — | son de test discret (sirène désarmée) |
| `POST` | `/api/v1/commands/siren/alarm_test` | — | son de test à pleine puissance, 63 s au plus (sirène désarmée) |
| `POST` | `/api/v1/commands/stream/start` | `{sensor_id?}` | ouvre le cache **et** relance HLS. `sensor_id` : celui d'une caméra, la principale sans lui |
| `POST` | `/api/v1/commands/update/install` | `{tag?}` | `202 Accepted`, suivre `/update/status` |

`404` si aucune sirène n'est appairée. `409` si une installation OTA est
déjà en cours.

`stream/start` ouvre le cache *et* relance le pipeline : un échec du cache
est loggué sans être fatal, un échec du pipeline renvoie `500`.

### Commandes de debug

Montées uniquement avec le flag `-debug` ; sinon `410`.

| Méthode | Chemin | Corps |
|---|---|---|
| `POST` | `/api/v1/commands/debug/pkt` | `{hex}` |
| `POST` | `/api/v1/commands/debug/siren/sequence` | `{payload, addr, handshake?, stop?, hold_ms?}` |

> **Ces endpoints envoient des trames brutes au MCU.** Certains opcodes
> (`0x03`, `0x08`) le font planter, et une remise en service demande un
> rootfs stock. Hors contrat, aucune validation métier, à n'activer qu'en
> développement.

---

## Flux d'événements (SSE)

```
GET /api/v1/events
```

Flux `text/event-stream`. Quatre types :

| Type | Charge utile |
|---|---|
| `status` | `{mqtt_connected, sensor_count, uptime, version}`, toutes les 5 s |
| `alarm` | même forme que `GET /api/v1/alarm` |
| `sensor` | un capteur, poussé à chaque event radio |
| `sensors` | nombre de capteurs, après une mutation de la liste |

**À la connexion, le dernier événement de chaque type est rejoué** — un
client qui se (re)connecte obtient immédiatement l'état courant sans
attendre le prochain push ni faire de `GET` de rattrapage.

Un commentaire `: connected` est envoyé à l'ouverture, puis un ping toutes
les 30 s pour tenir la connexion à travers les proxies.

```console
$ curl -N http://camera/api/v1/events
: connected

event: status
data: {"mqtt_connected":false,"sensor_count":3,"uptime":45,"version":"dev"}

event: alarm
data: {"state":"armed_away","armed_at":1789891779}
```

---

## Flux vidéo

```
GET /stream/{fichier}
```

Sert le flux en HLS (MPEG-TS, 1080p + AAC-LC), muxé par openqiarad à la
demande. `HLS_TEST.m3u8`, à la racine ou sous `720p/`, est la playlist
principale. `503` si aucune image n'arrive en 25 s (clapet fermé).

`/stream/live.mp4` est le même flux en MP4 fragmenté sans fin, celui de la web
UI et de VLC ; `503` aussi au-delà de 4 spectateurs. Voir [video.md](video.md).

Si `hlcamd` se fige pendant qu'on regarde, openqiarad le relance de lui-même
(plus d'image depuis 10 s) : la lecture reprend après quelques secondes.

