# Vidéo

## Architecture

```
hlcamd (encodeur H.264 hardware + micro)
   │  multicast local 224.0.0.1 : :9600 H.264 1080p, :9700 PCM 16 kHz
   ▼
openqiarad (mediahub) ──→ HomeKit (SRTP, AAC-ELD)
                     ├─→ RTSP :8554 (H.264 + AAC-LC)
                     ├─→ MP4 /stream/live.mp4 (H.264 + AAC-LC) → web UI, VLC
                     └─→ HLS /stream/ (MPEG-TS, H.264 + AAC-LC) → Safari, Home Assistant
```

Le SoC Sigmastar encode en H.264 via son encodeur hardware (`hlcamd --use-h264 --no-720p --no-360p`, cf [`../scripts/camera_boot.sh`](../scripts/camera_boot.sh)) : seul le flux principal 1080p sert, couper les deux autres encodages économise environ un quart de cœur et 14 Mo. `hlcamd` envoie ses flux en multicast sur le loopback ; openqiarad les lit et sert lui-même le HLS. Le segmenteur `hls` du constructeur ne tourne plus, sauf avec la source de secours `homekit.camera.source: "hls"`.

## Activation du flux

Le flux démarre à la demande : la première requête MP4, HLS, RTSP ou HomeKit lance le pipeline, qui s'arrête quand plus personne ne regarde. Le clapet fermé met `hlcamd` en pause : aucune image ne sort tant qu'il reste fermé.

```bash
# Ouvre le clapet et relance hlcamd
POST http://<camera>/api/v1/commands/stream/start
# Retourne: {"ok": true, "hls": "/stream/HLS_TEST.m3u8", "720": "/stream/720p/HLS_TEST.m3u8"}
```

La web UI le fait : onglet **Caméra**, **Démarrer**. Le cache reste ouvert
ensuite. L'objectif juste ouvert, la première image peut mettre 20 s à venir.

## MP4 en direct

`http://<camera>/stream/live.mp4` est un MP4 fragmenté sans fin : le même
1080p et le son, un fragment par IDR (0,5 s). C'est ce que lit la web UI dans
Chrome, Edge et Firefox (Media Source Extensions), avec environ 1 s de retard.
C'est aussi le lien à ouvrir dans VLC (Média → Ouvrir un flux réseau).

Avec un mot de passe admin : `http://admin:MOT_DE_PASSE@<camera>/stream/live.mp4`,
ou le saisir quand le lecteur le demande.

Une caméra en plus : `http://<camera>/stream/camera/<id>/live.mp4`, transmis par la
principale.

4 spectateurs au plus, chacun avec son propre encodeur de son. Le flux se
termine si l'encodeur vidéo redémarre : la web UI se reconnecte d'elle-même.

## URLs HLS

| URL | Contenu |
|-----|---------|
| `http://<camera>/stream/HLS_TEST.m3u8` | 1080p + son |
| `http://<camera>/stream/720p/HLS_TEST.m3u8` | le même flux (URL historique de `hls`, gardée) |
| `http://<camera>/stream/camera/<id>/HLS_TEST.m3u8` | une caméra en plus, transmise par la principale |

## Segments

- Format : MPEG-TS (`.ts`), H.264 Constrained Baseline 1920×1080 30 i/s + AAC-LC 16 kHz mono
- Durée : ~1 s par segment (une IDR toutes les 0,5 s)
- Le muxer démarre à la première requête (~1-2 s avant le premier segment) et s'arrête 30 s après la dernière
- Latence : ~3-4 s (inhérente au HLS)

## Compatibilité

| Lecteur | Support |
|---------|---------|
| Web UI dans Chrome, Edge, Firefox | ✅ MP4 en direct |
| Web UI dans Safari (Mac/iOS) | ✅ HLS natif |
| VLC | ✅ MP4 en direct ; le HLS a échoué avec VLC 3 sous Ubuntu (2026-12-27) |
| Apple Home (HomeKit) | ✅ via SRTP (voir [`homekit.md`](homekit.md)) |

## RTSP (recommandé pour NVR / détection)

Pour les consommateurs vidéo standard (Scrypted, Frigate, VLC, Home
Assistant), openqiarad expose un serveur **RTSP** natif : le 1080p de
`hlcamd` et le micro en **AAC-LC 16 kHz mono** (RFC 3640), encodé par
openqiarad avec la libfdk-aac de la caméra. La latence est bien plus faible
qu'en HLS (~5 s) : les NAL H.264 partent en RTP dès que `hlcamd` les émet.
Sans libfdk-aac, le flux est vidéo seule.

Activation dans `openqiara.json` :

```json
{
  "rtsp": {
    "enabled": true,
    "listen": ":8554",
    "path": "openqiara"
  }
}
```

URL : `rtsp://<camera>:8554/openqiara`

Le flux n'a pas de mot de passe : il n'est servi qu'au réseau de la maison et
aux VPN de type Tailscale, une autre adresse voit sa connexion coupée. Pour
l'ouvrir quand même à tout Internet, `"remote_video": true` à la racine de
`openqiara.json`, puis redémarrer. Déconseillé.
Une caméra satellite a son propre `openqiara.json` : le réglage s'y écrit aussi.

Le pipeline (mediahub) est partagé avec la sortie HomeKit et le HLS ; seul
le transport diffère. Le flux
démarre à la demande (première connexion RTSP) et s'arrête quand le dernier
client se déconnecte. Implémenté en Go pur via `bluenviron/gortsplib`, sans
ffmpeg.

## Shutter

Le cache objectif doit être ouvert pour voir l'image :

```
POST http://<camera>:8080/api/v1/commands/shutter
{"open": true}   # ouvrir
{"open": false}  # fermer
```

Le shutter est contrôlé via le canal charmux Shutter (port 8006).

### Cache qui suit l'alarme

Avec l'option `alarm.shutter_follows` (onglet Config, « Cache objectif »),
le cache s'ouvre quand l'alarme est armée et se ferme quand elle est
désarmée. `hlcamd` tourne donc seulement quand la maison est sous
surveillance : cache fermé, il passe d'environ 68 % d'un cœur à 5 %
(mesuré le 2026-11-19 sur rc.25, #50).

| Option | Interface | Cache ouvert |
|---|---|---|
| `none` (défaut) | Manuel | jamais par l'alarme |
| `away` | Suit l'alarme en mode absence | en absence (`armed_away`, et `armed_vacation` d'Alarmo) ; fermé en nuit, `armed_home` et `armed_custom_bypass` |
| `all` | Suit l'alarme dans tous les modes | dans tous les modes armés |

- Délai de sortie : avec `all`, ouvert dès son début, pour que `hlcamd`
  ait repris avant sa fin. Avec `away`, ouvert dès son début si le moteur
  autonome arme l'absence ; en mode Alarmo, qui ne dit pas quel mode il
  arme, le cache attend l'état armé (la détection met alors une quinzaine
  de secondes à revenir).
- Alarme déclenchée (délai d'entrée, alerte) : ouvert avec `away` comme
  avec `all`, quel que soit le mode armé.
- Fermé au désarmement, y compris après un déclenchement.
- Seuls ces changements bougent le cache : ouvert ou fermé à la main (web,
  HA, HomeKit), il reste ainsi jusqu'au prochain.
- Au démarrage, rien ne bouge : le cache garde son dernier état. Avec
  `alarm.shutter_at_start: "closed"` (« Cache au démarrage »), il se ferme si
  l'alarme est désarmée, et reprend sa position d'avant si elle était armée,
  en délai d'entrée ou déclenchée : la caméra continue de surveiller après une
  coupure de courant.
- Fonctionne en mode autonome comme en mode Alarmo, appliqué sans
  redémarrage.

Alarme désarmée, plus d'image ni de détection de personnes : les capteurs
de détection (HA, HomeKit) et l'enregistrement HomeKit Secure Video ne
voient plus rien.

### Caméra qui déclenche l'alarme

En mode autonome, chaque caméra peut déclencher l'alarme comme un
détecteur de mouvement (#120). Rien ne la déclenche par défaut : cocher
« Une personne déclenche l'alarme » ou « Un animal déclenche l'alarme »
sur la caméra, dans la liste des capteurs (`detect` dans l'API).

- Une personne qui entre dans le champ lance le délai d'entrée, puis
  l'alarme. `night_allowed` ignore la caméra la nuit, `instant` supprime
  le délai.
- Une personne compte une fois, à son arrivée. Déjà en vue quand l'alarme
  s'arme, ou vue pendant le délai de sortie, elle ne déclenche rien.
- Clapet fermé, la caméra ne voit personne : le laisser ouvert, ou le
  faire suivre l'alarme (ci-dessus) dans les modes à surveiller.
- La sirène ne connaît pas les caméras : si la caméra principale tombe,
  seuls les détecteurs radio la déclenchent encore.
- En mode Alarmo, `detect` est sans effet : ajouter l'entité « Humain
  détecté » aux capteurs d'Alarmo.

## Détection de personnes

`hlcamd` détecte les personnes et les animaux, mais ne dit ce qu'il a vu que
s'il est sûr à 100 % de suivre l'objet : sur une vraie caméra, 7 entrées sur
20 arrivaient sans détail, et ni Home Assistant ni HomeKit ne les voyaient
(mesuré le 2026-12-28). `boot.sh` lance donc une copie de `hlcamd`, dans
`/media/hlcamd/`, où ce seuil passe à 50 % : deux octets changés, vérifiés
par somme de contrôle. Le `hlcamd` d'origine n'est pas modifié, et c'est lui
qui tourne si sa version n'est pas celle attendue ou si la copie ne démarre
pas.

## Limitations

- **Latence HLS ~3-4 s** : inhérente au protocole ; RTSP et HomeKit sont bien plus réactifs
- **Son** : demande la libfdk-aac de la caméra et un binaire compilé avec CGo (release, `make daemon`)
- **Shutter + hlcamd conflit** : hlcamd occupe le port Shutter 8007. openqiarad contourne en envoyant via UDP sans bind.
