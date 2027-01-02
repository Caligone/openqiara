# Accès à distance

**De dehors, passe par un VPN. N'ouvre jamais un port de ta box vers la page ou la
vidéo de la caméra.**

La page de la caméra est en HTTP : ouverte sur Internet, le mot de passe et la
vidéo circuleraient en clair, et le mot de passe suffit à désarmer l'alarme. Un
VPN chiffre tout et ne laisse entrer que tes appareils.

## Tu as peut-être déjà ce qu'il faut

- **iPhone avec un HomePod ou une Apple TV** : l'app Maison marche de partout,
  notifications comprises ([docs/homekit.md](homekit.md)).
- **Home Assistant accessible de dehors** : l'alarme et les capteurs y sont déjà
  ([docs/mqtt.md](mqtt.md)).

Sinon, le plus simple est le VPN de la caméra.

## Avec la caméra

Il ouvre la page et la vidéo de la caméra, et rien d'autre de la maison. Aucun
compte, aucun service au milieu.

1. Sur la page, à la maison : Réglages > Sécurité, choisis un mot de passe.
2. Réglages > Accès de dehors, touche « Activer ».
3. Donne un nom au téléphone, et scanne le QR code avec l'application
   [WireGuard](https://www.wireguard.com/install/).
4. Coupe le Wi-Fi du téléphone, active le tunnel, ouvre l'adresse affichée. C'est la
   même qu'à la maison.

De retour à la maison, coupe le tunnel.

**Si la box n'ouvre pas le passage toute seule**, la page donne le port UDP à
rediriger vers la caméra. C'est la seule redirection à faire : ce port ne
répond qu'aux téléphones que tu as ajoutés. Réserve aussi l'adresse IP de la caméra
dans la box.

**Si ton adresse Internet est partagée** avec d'autres abonnés, rien ne peut entrer.
En fibre et en ADSL, demande une adresse IPv4 dédiée à ton opérateur. Avec une box 4G
ou 5G, passe par Tailscale, plus bas.

**Si l'adresse de ta maison change**, le téléphone est marqué « à mettre à jour » : il
lui faut un nouveau QR code. Un nom de domaine qui suit ta box l'évite.

## Avec une Freebox

Le serveur VPN est dans la box, en IPv4.

1. Dans Freebox OS (`mafreebox.freebox.fr`), ouvre les paramètres de la Freebox,
   puis le serveur VPN, et active **WireGuard**.
2. Ajoute un utilisateur de type WireGuard, un par téléphone.
3. Sur le téléphone, installe l'app WireGuard et scanne le QR code de cet
   utilisateur.

Si le port est refusé, ta connexion partage son adresse IPv4 avec d'autres
abonnés : en fibre et en ADSL, demande une adresse dédiée dans ton espace abonné,
c'est gratuit. L'[aide de Free](https://assistance.free.fr/articles/1639) détaille
les étapes depuis son application.

## Avec une autre box

Il faut un appareil toujours allumé à la maison : Raspberry Pi, NAS, ordinateur.
[Tailscale](https://tailscale.com) évite de toucher à la box, avec un compte
gratuit pour un usage personnel.

1. Installe Tailscale sur cet appareil et sur ton téléphone, avec le même compte.
2. Fais-en un
   [routeur de sous-réseau](https://tailscale.com/docs/features/subnet-routers)
   pour ton réseau. Sous Linux, une fois l'IP forwarding activé comme indiqué
   sur cette page :

   ```bash
   sudo tailscale set --advertise-routes=192.168.1.0/24   # ton réseau
   ```

3. Accepte cette route dans la console de Tailscale, sinon rien ne passe.

## Vérifier

1. Coupe le Wi-Fi du téléphone et active le VPN.
2. Ouvre `http://` suivi de l'adresse IP de la caméra. `openqiara.local` ne marche
   qu'à la maison.

Réserve l'adresse IP de la caméra dans ta box pour qu'elle ne change pas. Avec le VPN
d'une box ou Tailscale, une caméra en plus s'ouvre pareil, avec la sienne. Garde aussi un mot de passe sur la
page (Réglages > Sécurité).

Si ça marche en 4G mais pas depuis un autre Wi-Fi, ce Wi-Fi utilise sans doute les
mêmes adresses que chez toi (`192.168.1.x`).

## Limites

- La page ne prévient pas quand elle est fermée : un VPN donne l'accès, pas les
  notifications ([#117](https://github.com/Caligone/openqiara/issues/117)).
- Le VPN de la caméra ne sert que l'IPv4.
