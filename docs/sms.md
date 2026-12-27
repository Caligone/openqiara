# SMS : alertes avec Free Mobile

Free Mobile offre à ses abonnés l'envoi de SMS vers **leur propre numéro**.
OpenQiara s'en sert pour prévenir quand l'alarme se déclenche. Un seul
téléphone, celui de l'abonné, et aucune commande par SMS.

> **Ne remplace pas la sirène.** Le SMS part par la box : sans Internet ou sans
> courant, il n'arrive pas, ou tard.

## Activer

1. Dans l'Espace Abonné Free Mobile (<https://mobile.free.fr>), **Mes options →
   Notifications par SMS** : activer, et copier la clé d'identification
2. Dans la web UI, **Réglages → SMS (Free Mobile)** : l'identifiant de l'Espace
   Abonné (des chiffres, pas le numéro de téléphone), la clé, et **Activés**
3. **Enregistrer et envoyer un SMS de test**. Pas besoin de redémarrer

## Alertes

Par défaut, les alertes urgentes, les mêmes que les mentions
[Discord](discord.md) :

| SMS | Quand |
|---|---|
| Alarme déclenchée, intrusion possible | avec le capteur en cause s'il est connu ; « possible » au début du délai d'entrée |
| Alarme désarmée | après une intrusion |
| Personne détectée | vue par la caméra, alarme armée en absence ; un SMS toutes les 5 minutes au plus |
| Capteur muet, batterie de sirène faible | |

Rentrer chez soi par une porte à délai d'entrée envoie donc « intrusion
possible », puis « alarme désarmée ».

**Messages : Aussi l'armement…** ajoute chaque armement, chaque désarmement et
les démarrages de la caméra.

Free limite le nombre de SMS envoyés à la suite, sans dire combien. Refusé
pour cela, ou sans réseau, un SMS d'alarme est réessayé pendant 24 h, avec
l'heure de l'événement dans le texte. Les autres le sont 10 minutes, et
laissent passer ceux de l'alarme.

## Erreurs

La raison du dernier échec est affichée à côté de **SMS** dans la web UI.

| Réponse de Free | Sens |
|---|---|
| 400 | identifiant ou clé manquant |
| 402 | trop de SMS en trop peu de temps |
| 403 | identifiant ou clé incorrect, ou option non activée |
| 500 | panne chez Free |

La clé est gardée en clair dans `/data/openqiara.json`, comme le jeton Discord ;
l'API ne la renvoie jamais et elle n'est pas écrite dans les journaux. Elle ne
permet que d'envoyer des SMS à l'abonné. Si elle a fuité, la régénérer dans
l'Espace Abonné.

## Fichier de config

```json
{
  "sms": {
    "enabled": true,
    "user": "12345678",
    "pass": "…",
    "events": "urgent"
  }
}
```

`events` : `urgent` (défaut) ou `all`.
