# Alertes sur le téléphone — ntfy

La caméra prévient les téléphones elle-même, sans Home Assistant ni HomeKit, où
qu'ils soient. Elle passe par [ntfy](https://ntfy.sh), un service libre : le
serveur public est gratuit et sans compte, et on peut
[installer le sien](https://docs.ntfy.sh/install/).

## Mise en route

1. Sur le téléphone à prévenir, ouvre la page de la caméra : **Réglages >
   Alertes sur le téléphone**.
2. Choisis quand être prévenu. Un sujet long est tiré au hasard : c'est
   l'adresse de tes alertes, et un **secret**. Qui le connaît les lit, et peut en
   envoyer de fausses.
3. Reçois-les :
   - Android : installe l'appli ntfy (Play Store ou F-Droid), puis touche
     **Recevoir dans l'appli ntfy**.
   - iPhone : installe l'appli ntfy, et ajoutes-y le sujet à la main.
   - Sans appli : **Recevoir dans le navigateur**, puis active les notifications
     en arrière-plan. Sur iPhone, il faut d'abord ajouter la page de ntfy à
     l'écran d'accueil (iOS 16.4 minimum).
4. **Enregistrer**, puis **Envoyer un essai**.

Le sujet est masqué une fois enregistré. Pour un téléphone de plus, lis-le dans
l'appli du premier.

## Ce qui prévient

| Réglage | Alarme déclenchée, caméra débranchée | Porte, mouvement, personne ou animal en vue |
|---|---|---|
| Jamais (par défaut) | non | non |
| Quand l'alarme se déclenche | oui | non |
| À chaque détection, alarme armée | oui | alarme armée. En mode nuit, pas les capteurs « autorisés en mode nuit » |
| À chaque détection, tout le temps | oui | toujours |

- **Alarme déclenchée** : l'alerte dit ce que les détecteurs viennent de voir. Un
  autre message dit quand l'alarme est désarmée.
- **Caméra débranchée** : voir plus bas. À son retour, un message sans sonnerie dit
  qu'elle a démarré.
- **Détections** : un mouvement ou une personne ne prévient qu'une fois, tant que
  ça n'a pas été calme cinq minutes. Une porte prévient à chaque ouverture. Un
  message sans sonnerie dit aussi qu'un capteur ne répond plus.

## Coupure de courant ou d'Internet

- **La caméra ne peut plus prévenir.** Un message attend donc déjà chez ntfy,
  prêt à partir dans 45 minutes, et la caméra le repousse toutes les
  demi-heures. Quand elle ne le peut plus, il part tout seul : « Plus de
  nouvelles de la caméra », 15 à 45 minutes après la coupure. Débrancher la
  caméra exprès le fait partir aussi.
- **Les alertes de pendant la coupure** partent à son retour, l'alarme d'abord,
  et disent de quand elles sont. Elles sont perdues si la caméra redémarre
  entre-temps.

## Limites

- ntfy.sh accepte 250 messages par jour et par adresse Internet. La caméra en
  prend une cinquantaine pour signaler qu'elle est là. Au-delà, les alertes
  attendent.
- Le message qui part tout seul demande un serveur ntfy 2.16 ou plus récent.
  Avec un plus ancien, les autres alertes marchent, et le journal le signale.
- Les messages passent en clair par le serveur ntfy : ils disent quel capteur a
  vu quoi, avec le nom que tu lui as donné. Jamais d'image.
- Dans le navigateur, ntfy met les notifications en pause si sa page n'a pas été
  ouverte depuis une semaine. Il prévient avant. L'appli n'a pas cette limite.
- Sur iPhone, avec un serveur personnel, les alertes n'arrivent tout de suite que
  s'il s'appuie sur ntfy.sh ([`upstream-base-url`](https://docs.ntfy.sh/config/#ios-instant-notifications)).
- Un serveur personnel en HTTPS doit avoir un certificat reconnu (Let's Encrypt
  convient).

## Configuration

Dans `/data/openqiara.json`. Un changement fait dans la page est pris en compte
tout de suite, sans redémarrage.

```json
{
  "ntfy": {
    "events": "armed",
    "server": "https://ntfy.sh",
    "topic": "<16 caractères au hasard, ou plus>",
    "token": ""
  }
}
```

`events` : `none` (par défaut), `alarm`, `armed` ou `all`, dans l'ordre du
tableau. `token` : le jeton d'accès, si le serveur en demande un.
