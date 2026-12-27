# Discord : alertes et commandes

Un bot Discord, facultatif, prévient dans un salon quand l'alarme se
déclenche, avec une photo de la caméra, et prend des commandes depuis ce
salon.

C'est la caméra qui se connecte à Discord : aucun port à ouvrir sur la box.
Mais les alertes et les photos passent par les serveurs de Discord. Sans
Internet, l'alarme et la sirène marchent comme avant ; les alertes partent au
retour du réseau, avec l'heure à laquelle elles ont eu lieu.

> **Ne remplace pas la sirène.** Une coupure d'Internet ou de courant, une
> panne de Discord : le message n'arrive pas, ou tard.

## Créer le bot

1. Dans Discord, créer un serveur privé (ou en choisir un) et un salon réservé
   à l'alarme : tous ceux qui le voient verront les photos
2. Sur <https://discord.com/developers/applications>, **New Application**
3. Onglet **Bot**, **Reset Token**, et copier le jeton : il donne le contrôle
   du bot, ne le partager avec personne. Décocher **Public Bot**. Aucun
   « Privileged Gateway Intent » n'est nécessaire
4. Onglet **OAuth2**, **URL Generator** : cocher `bot` et
   `applications.commands`, puis les permissions **View Channels**,
   **Send Messages** et **Attach Files**. Ouvrir l'adresse obtenue et ajouter
   le bot au serveur
5. Dans Discord, **Paramètres → Avancés → Mode développeur**. Clic droit sur
   le salon, puis sur son propre nom, **Copier l'identifiant**
6. Dans la web UI, **Réglages → Discord** : jeton, identifiant du salon,
   identifiants des utilisateurs autorisés. Enregistrer et redémarrer

Le bot écrit « OpenQiara est en ligne » dans le salon. Sinon, la raison est
affichée à côté de **Discord** dans la web UI.

## Alertes

Les alertes **urgentes** (🔔) mentionnent les utilisateurs autorisés, pour que
leur téléphone sonne. Ce sont aussi celles envoyées [par SMS](sms.md) par
défaut. Pour n'être dérangé que par elles : dans Discord, notifications du
salon sur **@mentions seulement**.

| Message | Quand |
|---|---|
| 🔔 🚨 Alarme déclenchée | avec le capteur en cause et une photo |
| 🔔 ⚠️ Intrusion possible | début du délai d'entrée, avec une photo |
| 🔔 👤 Personne détectée | vue par la caméra, alarme armée en absence ; une par minute au plus, une mention toutes les 5 minutes |
| 🔔 📵 🪫 Capteur muet, batterie de sirène faible | |
| 🔒 🔓 Alarme armée, désarmée | d'où que vienne la commande ; 🔔 si elle est désarmée après une intrusion |
| 📶 Capteur de retour | |
| 🟢 En ligne | au démarrage : une coupure de courant se voit |

**Messages : Tout** ajoute chaque porte et mouvement, et les personnes vues
alarme désarmée.

Le cache de l'objectif fermé, il n'y a ni photo ni détection de personne. Le
réglage « Cache objectif : suit l'alarme » l'ouvre quand l'alarme est armée.

En mode Alarmo, l'état vient d'Alarmo et le capteur en cause n'est pas connu.

## Commandes

| Commande | Effet |
|---|---|
| `/etat` | l'alarme, le cache et chaque capteur |
| `/photo` | une photo, maintenant |
| `/armer absence` ou `nuit` | arme tout de suite, sans délai de sortie |
| `/desarmer` | si c'est autorisé dans la web UI |
| `/cache ouvert` ou `fermé` | le cache de l'objectif |
| `/sirene` | test, son discret, alarme désarmée |

Les alertes ont aussi un bouton **Photo**, et **Désarmer** s'il est autorisé.

## Qui peut commander

- Seulement les utilisateurs de la liste, et seulement dans le salon choisi.
  Liste vide : alertes seulement
- **Désarmer est interdit par défaut.** Autorisé, un compte Discord volé
  suffit à couper l'alarme : activer la double authentification sur chacun de
  ces comptes. Interdit, le cache ne se ferme pas non plus alarme armée
- Une commande dont Discord n'a pas eu l'accusé de réception à temps n'est pas
  exécutée, même au retour du réseau

Le jeton est gardé en clair dans `/data/openqiara.json`, comme le mot de passe
MQTT, et l'API ne le renvoie jamais. S'il a fuité : **Reset Token**, puis
mettre le nouveau dans la web UI.

## Fichier de config

```json
{
  "discord": {
    "enabled": true,
    "token": "…",
    "channel_id": "123456789012345678",
    "allowed_users": ["123456789012345678"],
    "allow_disarm": false,
    "events": "alarm"
  }
}
```

`events` : `alarm` (défaut) ou `all`. Lu au démarrage seulement.
