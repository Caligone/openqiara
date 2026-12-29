# Accès à distance

**De dehors, passe par un VPN. N'ouvre jamais un port de ta box vers la
caméra.**

La page de la caméra est en HTTP : ouverte sur Internet, le mot de passe et la
vidéo circuleraient en clair, et le mot de passe suffit à désarmer l'alarme. Un
VPN chiffre tout et ne laisse entrer que tes appareils.

## Tu as peut-être déjà ce qu'il faut

- **iPhone avec un HomePod ou une Apple TV** : l'app Maison marche de partout,
  notifications comprises ([docs/homekit.md](homekit.md)).
- **Home Assistant accessible de dehors** : l'alarme et les capteurs y sont déjà
  ([docs/mqtt.md](mqtt.md)).

Sinon, le VPN se met à la maison, pas sur la caméra.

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

Réserve l'adresse IP de la caméra dans ta box pour qu'elle ne change pas. Une
caméra en plus s'ouvre pareil, avec la sienne. Garde aussi un mot de passe sur la
page (Réglages > Sécurité).

Si ça marche en 4G mais pas depuis un autre Wi-Fi, ce Wi-Fi utilise sans doute les
mêmes adresses que chez toi (`192.168.1.x`).

## Limites

- La page ne prévient pas quand elle est fermée : un VPN donne l'accès, pas les
  notifications ([#117](https://github.com/Caligone/openqiara/issues/117)).
- Il n'y a pas de VPN dans la caméra elle-même
  ([#98](https://github.com/Caligone/openqiara/issues/98)).
