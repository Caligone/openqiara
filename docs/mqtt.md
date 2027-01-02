# MQTT — Intégration Home Assistant

## Configuration

```json
{
  "mqtt": {
    "broker": "tcp://192.168.1.42:1883",
    "username": "openqiara",
    "password": "openqiara123",
    "topic_prefix": "openqiara"
  }
}
```

Si `broker` est vide, MQTT est désactivé et openqiarad tourne sans.

### Plusieurs caméras sur le même broker

Chaque caméra a un `camera_id`, à la racine du fichier de config
(`/data/openqiara.json`, pas d'API ni d'UI) : des mots en minuscules et
chiffres, séparés par un seul `_`, 32 caractères au plus.

```json
{ "camera_id": "garage", "mqtt": { "broker": "tcp://192.168.1.42:1883" } }
```

Avec `camera_id` :
- les identifiants Home Assistant deviennent `openqiara_garage_…` au lieu
  de `openqiara_…` (entités, devices, topics de discovery), et les noms
  affichés finissent par ` (garage)`
- le client MQTT devient `openqiara_garage` : deux clients au même id se
  font couper l'un l'autre par le broker
- le `topic_prefix` par défaut devient `openqiara_garage`, sinon les
  commandes (alarme, cache) partiraient aux deux caméras. Un préfixe
  personnalisé est gardé tel quel : à toi qu'il soit différent par caméra

Le `topic_prefix` affiché par l'API et l'UI reste celui du fichier : avec
le préfixe par défaut, les topics réels sont sous `openqiara_<camera_id>/`.
Ajouter un `camera_id` à une caméra existante laisse ses anciens messages
retenus sous `openqiara/…` (dont `openqiara/status` à `online`) : à
effacer sur le broker, par exemple `mosquitto_pub -r -n -t openqiara/status`.

Sans `camera_id`, rien ne change pour une installation existante. Un
`camera_id` invalide est ignoré avec une erreur dans le log. Le changer
après coup crée de nouvelles entités : Alarmo et les automatisations sont
à repointer, et les anciennes entités à supprimer dans Home Assistant.

### TLS / mTLS

Pour chiffrer la connexion au broker, utiliser un schéma `ssl://` (ou `tls://`,
`mqtts://`) et le port TLS du broker (typiquement `8883`) :

```json
{
  "mqtt": {
    "broker": "ssl://192.168.1.42:8883",
    "username": "openqiara",
    "password": "openqiara123",
    "tls_ca_cert": "/data/mqtt/ca.pem",
    "tls_client_cert": "/data/mqtt/client.pem",
    "tls_client_key": "/data/mqtt/client.key",
    "tls_insecure": false
  }
}
```

- `tls_ca_cert` : chemin d'un bundle CA (PEM) pour valider le certificat du
  broker. Indispensable pour un broker auto-signé ou à CA privée (Mosquitto
  local). Absent → CA système, qui n'existent probablement pas sur la
  caméra : en pratique, à renseigner.
- `tls_client_cert` / `tls_client_key` : activent le **mTLS** (authentification
  par certificat client). Les deux sont requis ensemble.
- `tls_insecure` : désactive la vérification du certificat. **Test uniquement**,
  jamais en production.

Un fichier de certificat illisible ou invalide fait **échouer** le démarrage du
publisher MQTT (log `ERROR`) au lieu de retomber silencieusement en clair. Les
champs TLS ne sont lus qu'au démarrage : un redémarrage d'openqiarad est requis
pour les appliquer.

**Configuration par fichier uniquement.** Les champs `tls_*` se règlent dans
`openqiara.json` (avec les certificats sur le disque), **pas** via la web UI ni
l'API : le handler `PUT /api/v1/config/mqtt` les ignore, ce qui évite qu'un
formulaire web efface la configuration TLS ou repointe les certificats.

**Cohérence schéma/TLS.** Si un champ `tls_*` est renseigné mais que le broker
n'utilise pas un schéma TLS (`ssl://`, `tls://`, `mqtts://`, `mqtt+ssl://`,
`tcps://`, `wss://`), le publisher MQTT **ne démarre pas** (log `ERROR`, le reste
d'openqiarad tourne) au lieu de se connecter en clair — paho ignorerait sinon la
configuration TLS silencieusement. Pour la même raison, `PUT /api/v1/config/mqtt`
refuse (`400`) un broker sans schéma TLS quand des `tls_*` sont configurés.

## Auto-discovery HA

OpenQiara publie des configs auto-discovery sur les topics `homeassistant/...` au démarrage.

### Disponibilité de la caméra

`<prefix>/status` vaut `online` (retenu) à chaque connexion au broker et
`offline` quand la caméra tombe sans prévenir (dernière volonté / LWT : Wi-Fi
perdu, coupure de courant) ou s'arrête proprement. Les entités de la caméra
(volet, détection humain/animal) l'utilisent comme `availability` : elles
passent « indisponibles » quand la caméra n'est plus sur le broker.

Les capteurs d'alarme (DWS, PIR, SRN et leurs batterie/température) **n'ont
pas** de `availability`, volontairement : un broker qui tousse ne doit pas les
rendre indisponibles dans Alarmo.

### Broker injoignable

- **États et configs** : seul le dernier message de chaque topic est publié au
  retour du broker. Une porte ouverte puis refermée pendant la coupure n'est
  donc pas vue par Alarmo.
- **Ordre vers Alarmo** (clavier, page web) : il échoue tout de suite et n'est
  pas envoyé au retour. Il faut le redonner. Tant que la coupure n'est pas
  détectée (45 s au plus), il échoue après 5 s, et le réseau peut encore le
  livrer s'il revient.
- **Ordre vers la caméra** (alarme, sirène, volet) : le broker ne le garde pas
  pendant l'absence de la caméra, et un ordre publié avec `retain` est ignoré
  quand le broker le redonne à la connexion. Publier les ordres sans `retain`.
- **Sirène en mode autonome** : elle n'attend jamais le broker.
- **Ce que Home Assistant a manqué** : au retour du broker, l'entité
  « Manqué pendant une coupure » prend la date du moment. Son attribut `missed`
  liste ce qui n'a pas pu être dit : une porte ouverte puis refermée, un
  mouvement, une personne vue, une alarme déclenchée, un ordre non transmis.
  Rien n'est rejoué, et la date ne change pas si rien n'a été manqué. La liste
  est perdue si la caméra redémarre pendant la coupure. Une porte ouverte quand
  la coupure commence et quand elle finit n'y est pas, même refermée entre-temps.

Pour en faire une notification dans Home Assistant (l'identifiant de l'entité
peut différer) :

```yaml
triggers:
  - trigger: state
    entity_id: sensor.openqiara_camera_manque_pendant_une_coupure
    not_to: [unknown, unavailable]
conditions:
  # Home Assistant redonne l'ancienne date à chaque retour du broker.
  - "{{ now() - as_datetime(trigger.to_state.state) < timedelta(minutes=10) }}"
actions:
  - action: notify.notify
    data:
      title: "Pendant la coupure"
      message: >-
        {{ state_attr('sensor.openqiara_camera_manque_pendant_une_coupure', 'missed')
           | map(attribute='what') | join(', ') }}
```

### Device

Les capteurs sont des devices reliés à la caméra (`via_device: openqiara_camera`),
et le device de la caméra porte `sw_version` (la version d'openqiarad). Les
entités batterie et température d'un capteur s'appellent `Batterie` et
`Température` : Home Assistant préfixe lui-même le nom du device.

### DWS (binary_sensor)

```
Topic:   homeassistant/binary_sensor/openqiara_<ID>/config
Payload: {
  "name": "OpenQiara DWS <ID>",
  "unique_id": "openqiara_dws_<ID>",
  "device_class": "opening",
  "state_topic": "openqiara/sensor/<ID>/state",
  "value_template": "{{ value_json.open | lower if value_json.open is defined else '' }}",
  "payload_on": "true",
  "payload_off": "false",
  "device": { "identifiers": ["openqiara_<ID>"], ... }
}
```

State : `{"open": true, "battery": 100, "reachable": true, "temperature": 21}`

Après un démarrage d'openqiarad, une porte n'a pas d'état tant qu'elle n'a
rien rapporté : une porte laissée ouverte n'envoie rien de plus. Jusque-là :

- à la (re)connexion MQTT, son état n'est pas republié : celui retenu sur le
  broker reste, et Home Assistant le relit après son propre redémarrage ;
- sa pile ou sa joignabilité partent sans `open`
  (`{"battery": 100, "reachable": false}`) : le `value_template` ne rend
  rien et Home Assistant garde l'état qu'il avait.

### PIR (binary_sensor)

```
Topic:   homeassistant/binary_sensor/openqiara_<ID>/config
State:   {"motion": true, "battery": 100, "reachable": true}
```

Même règle que la porte : `motion` est absent tant que le détecteur n'a rien
rapporté depuis le démarrage.

### SRN (siren)

```
Topic:     homeassistant/siren/openqiara_<ID>/config
Command:   openqiara/siren/<ID>/set   (payload: "true"/"false" ou "ON"/"OFF")
State:     openqiara/sensor/<ID>/state  {"active": false, "state": "armed", "battery": 81, "battery_low": false, "reachable": true}
```

La sirène lit son état par `state_value_template` (l'entité MQTT `siren`
ignore `value_template`).

`active` est vrai quand la sirène hurle, quel que soit le déclencheur :
openqiara, Alarmo, ou la sirène elle-même pendant une panne de la caméra.
`state` (attribut) est l'état qu'elle rapporte : `off`, `test`,
`exit_delay`, `armed`, `entry_delay`, `alert`, `alert_over` (alarme
déclenchée qui ne hurle plus, jusqu'au désarmement). Une automatisation
HA peut s'en servir pour apprendre une intrusion vue pendant une panne.

HA envoie `true`/`ON` → son de test à pleine puissance, si la sirène n'est
pas armée. HA envoie `false`/`OFF` → désarme la sirène (openqiara la
réarme si l'alarme l'est encore).

### Alarme (alarm_control_panel)

Publiée en mode `standalone` uniquement (en mode `alarmo`, c'est Alarmo
qui publie sa propre entité `alarm_control_panel`).

```
Topic:     homeassistant/alarm_control_panel/openqiara_alarm/config
State:     openqiara/alarm/state        ("disarmed", "armed_away", "armed_night", "pending", "triggered", "arming")
Command:   openqiara/alarm/set          ("ARM_AWAY", "ARM_NIGHT", "DISARM")
```

Publiée avec ou sans clavier. Avec un clavier au démarrage, `openqiara_alarm`
est remplacé dans le topic de discovery par `openqiara_<id du clavier>`.
Device "OpenQiara Alarm" séparé du KPD physique. Les commandes reçues
sur `openqiara/alarm/set` portent `Source=Remote` côté engine.

### Mode Alarmo bridge

Quand `alarm.mode = "alarmo"` (lu au démarrage : un changement attend le
redémarrage, l'ancien mode reste en service d'ici là) :

- openqiarad subscribe `alarmo/state` (configurable via `alarm.alarmo_state_topic`)
- openqiarad publie sur `alarmo/command` (configurable via `alarm.alarmo_command_topic`)
- Pas d'entité `alarm_control_panel` propre côté openqiarad
- La sirène suit les transitions `alarmo/state`, armée en miroir (voir
  [sensors.md](sensors.md), « La sirène tient l'alarme »)

### Entités supplémentaires

`reachable` passe à `false` quand le capteur se tait trop longtemps :
30 min pour la sirène (keepalive toutes les 10 min), 26 h pour les autres
(heartbeat toutes les ~12 h). Une porte dont la pile est morte est donc
signalée au plus tard le lendemain.

Toutes les entités d'un capteur (état, batterie, température) suivent
`reachable` comme disponibilité : un capteur muet passe `unavailable`
dans Home Assistant. Une sirène aux piles mortes ne sonnera pas (#90),
une automatisation sur `unavailable` permet d'être prévenu. Elles ne
suivent pas `openqiara/status` : une cam qui perd le broker ferait sinon
passer tous les capteurs `unavailable` d'un coup.

Alarmo ignore un capteur `unavailable`, sauf si l'option « Trigger when
unavailable » du capteur est cochée (décochée par défaut) : armé, il
déclenche alors l'alarme, et désarmé, il bloque l'armement.

Pour chaque capteur, une entité batterie, et une entité température créée
au premier relevé (un capteur qui n'en envoie jamais n'en a pas) :
```
homeassistant/sensor/openqiara_<ID>_battery/config
homeassistant/sensor/openqiara_<ID>_temperature/config
```

La sirène a en plus une entité
`Pile faible` (`binary_sensor`, `device_class: battery`) qui lit
`battery_low` : seuil fixé par le serveur, 20 %. Pas de `battery_low` ni
d'entité pour les autres capteurs : ils envoient leur niveau, mais on ne sait
pas si ce seuil leur convient. Tant que la sirène n'a pas envoyé de niveau, l'entité reste inconnue :
```
homeassistant/binary_sensor/openqiara_<ID>_battery_low/config
```

La batterie est en pourcentage, calculé comme fbxhome le faisait à partir
du niveau que le capteur envoie dans ses heartbeats. Les capteurs envoient
leur température d'eux-mêmes, rarement : l'entité n'existe pas avant le
premier envoi, puis la dernière valeur est gardée même après un
redémarrage.

### Relevés de la caméra

Toutes les 5 minutes, la caméra lit son capteur d'air (ENS160) et son propre
état, publiés sur `{prefix}/camera/state` :

```json
{"air": {"quality": "good", "eco2": 672, "tvoc": 183},
 "health": {"cpu_temp": 61, "memory_mb": 64, "data_used": 59, "media_used": 2, "booted_at": "2026-12-28T13:03:10Z"}}
```

`health` porte aussi `old_recordings_mb` si l'application Qiara a laissé des
vidéos sur la carte.

Huit entités `sensor` sur le device de la caméra :

- `Qualité de l'air`, `CO₂ équivalent` (ppm), `Composés organiques volatils`
  (ppb). Le CO₂ est estimé d'après les composés volatils, ce n'est pas une
  mesure : à ne pas utiliser comme alarme de sécurité.
- en diagnostic : `Température du processeur`, `Mémoire disponible`,
  `Place occupée (/data)`, `Place occupée (/media)`, `Dernier démarrage`

### Mise à jour disponible

L'entité `update` « Mise à jour », sur le device de la caméra, signale une
nouvelle release dans Home Assistant (Paramètres → Système → Mises à jour) :

```
Topic:   homeassistant/update/openqiara_camera_update/config
State:   openqiara/update/state
```

```json
{"installed_version": "v0.1.0", "latest_version": "v0.2.0", "release_url": "https://github.com/Caligone/openqiara/releases/tag/v0.2.0"}
```

- **Lecture seule** : pas de bouton « Installer », donc pas de
  `command_topic`. Un accès au broker ne permet pas de lancer une mise à
  jour : elle s'installe depuis la page de la caméra, ou toute seule si la
  mise à jour automatique est activée.
- Avec MQTT, la caméra interroge donc GitHub d'elle-même, même quand la mise
  à jour automatique est coupée : 1 min après le démarrage, puis toutes les
  6 h. Après un échec, elle réessaie au bout de 1 min, puis 2, 4, 8…, 6 h au
  plus. Sans broker configuré, non.
- `latest_version` est absent tant que rien n'a été vérifié, et quand la
  version en service ne peut pas être comparée : build local, release retirée
  ou plus vieille que les 30 dernières. L'entité garde alors ce qu'elle
  affichait, ou reste inconnue si Home Assistant a redémarré depuis.

### Caméra en plus

Le hub publie pour elle, elle ne parle pas au broker. Son device (`OpenQiara
Caméra <id>`, ou le nom donné dans l'UI) porte trois entités, créées à
l'appairage, et les huit relevés ci-dessus :

| Entité | Domaine | Commande |
|---|---|---|
| Cache | `switch` | `{prefix}/camera/{id}/shutter/set` : `open` ou `closed` |
| Humain détecté | `binary_sensor` (`motion`) | |
| Animal détecté | `binary_sensor` (`occupancy`) | |

Leur état est dans `{prefix}/sensor/{id}/state`, comme pour un capteur :

```json
{"shutter": "open", "human": false, "pet": false, "reachable": true, "host": "192.168.1.21", "version": "v0.1.0"}
```

## Sync bidirectionnelle

- **Capteur → HA** : openqiarad publie l'état sur le state topic à chaque event
- **HA → OpenQiara** : openqiarad subscribe aux command topics (alarme, sirène)
- **Web UI → HA** : les changements d'état alarme depuis la web UI sont publiés sur MQTT
- **HA → Web UI** : les commandes HA mettent à jour l'état dans la web UI via le callback
