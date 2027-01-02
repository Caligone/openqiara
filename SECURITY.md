# Politique de sécurité

OpenQiara est un projet **alpha** maintenu par une seule personne sur son
temps libre. Le périmètre de sécurité visé est aujourd'hui **un LAN de
confiance**, pas une exposition Internet.

## Modèle de menace

Ce qui est considéré _hors périmètre_ aujourd'hui :

- Exposition de la caméra sur Internet (port-forwarding, reverse proxy
  public, etc.). **Ne fais pas ça.** Les protections actuelles ne sont
  pas suffisantes pour un attaquant non-LAN.
  De dehors, l'accès passe par un VPN : [`docs/remote.md`](docs/remote.md).
- Attaque depuis un autre appareil malveillant déjà présent sur le même
  réseau Wi-Fi. La caméra accepte des commandes via MQTT, HomeKit et son
  API HTTP locale ; un attaquant LAN actif peut potentiellement piloter
  l'alarme, redémarrer la caméra, ou (avec le flag `-debug`) envoyer des
  paquets bruts au MCU.

Le trafic MQTT peut être **chiffré (TLS/mTLS)** contre l'écoute et
l'usurpation sur le LAN : utiliser un schéma de broker `ssl://` et les
options `tls_*`. Configuration par fichier uniquement — voir
[`docs/mqtt.md`](docs/mqtt.md) § « TLS / mTLS ».

Ce qui est considéré _dans périmètre_ :

- Les credentials du repo (clés vendor, etc.) — il n'y en a aucun par
  conception.
- L'intégrité du firmware constructeur sous-jacent — `openqiarad` est un
  overlay, il ne re-flashe pas le firmware MCU.
- La récupération en cas de bricolage utilisateur (backups SD documentés
  dans le README).

## Limitations sécurité connues (à corriger)

Toutes documentées dans [`README.md`](README.md) § "Limitations connues",
listées ici pour référence :

- Pas de mot de passe par défaut : sans lui, tout appareil du réseau local
  pilote l'alarme. Les ordres venant d'un autre site web sont refusés, avec ou
  sans mot de passe (`internal/web/cross_site.go`)
- Hors du réseau de la maison, IPv6 compris, la page est refusée sans mot de
  passe et la vidéo aussi, sauf réglage `remote_video` (`internal/homenet`).
  C'est un garde-fou, pas une raison de l'exposer : un reverse proxy installé à
  la maison compte comme la maison, et la plage `100.64.0.0/10` (Tailscale) est
  aussi celle du CGNAT, donc des voisins d'opérateur si un port est ouvert. Une
  box qui remplace l'adresse source sur une redirection de port fait passer
  tout Internet pour la maison
- HTTP sans HTTPS : le mot de passe et le cookie de session circulent en clair sur
  le réseau
- Une session dure 90 jours et ne se ferme pas à distance, sauf en changeant le
  mot de passe (`internal/web/session.go`)
- La caméra principale transmet la vidéo des autres sans leur envoyer le mot de
  passe ni le cookie du visiteur : elle signe un cookie de 5 min avec une clé
  tirée de leur secret commun, reçu par radio. Écouté sur le Wi-Fi, il ouvre
  d'ici là la vidéo et l'état de cette caméra, rien sur la principale
- Essais de mot de passe ralentis (30 s au plus entre deux), jamais bloqués
- Web UI : certains points d'injection HTML non échappés systématiquement
- Endpoints `/api/v1/commands/debug/pkt` et `/api/v1/commands/debug/siren/sequence` activables
  via `-debug` — peuvent brick le MCU (opcodes `0x03`, `0x08`)
- Le boot script ouvre tous les ports en INPUT (politique ACCEPT all). Restreignable
  via `/data/post_boot.sh` (voir [`docs/install.md`](docs/install.md)), IPv4 seulement

Le durcissement est planifié mais ne doit pas être considéré comme acquis.

## Signaler une vulnérabilité

Pour les questions de sécurité sensibles, préférer un canal privé :

1. **Issue GitHub privée** : ouvrir une advisory via
   [GitHub Security Advisories](https://github.com/Caligone/openqiara/security/advisories/new).
2. **Sinon, issue publique** sur https://github.com/Caligone/openqiara/issues
   en commençant le titre par `[security]`.

Les vulnérabilités triviales (cf. liste "Limitations sécurité connues"
ci-dessus) sont déjà connues — pas la peine de les signaler. En revanche,
**tout chemin d'exploitation distant non documenté** (ex : RCE via une
requête HTTP, exploit non-LAN, exfiltration de credentials) mérite un
report rapide.

## Pas de support stable

Tant que le projet est en alpha, il n'y a pas d'engagement de réponse
sous délai, ni de release de sécurité tagguée. Les correctifs sont
poussés directement sur `master`.
