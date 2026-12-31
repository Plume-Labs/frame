# ISO graphique : rendre la page d'installation joignable

État : **arbitré le 30/12** : option **B** pour la page (« un installeur comme celui de Proxmox » :
graphique, sur l'écran de la machine, rien sur le réseau ; ni QR, ni page sur le LAN), option **2**
pour la console (nom saisi à l'installation, CA privée, publication réseau décochée par défaut).
B est livré par `hack/kiosk/` et `hack/build-installer-iso.sh --kiosk` (voir
`docs/install/README.md`). Le nom et le TLS de la console font l'objet d'une seconde PR. Le reste de
ce document est la proposition telle qu'elle a été soumise.

## Constat (essai du 27/12, refait en VM le 29/12)

La page de l'assistant (`cmd/installer`) n'est joignable par personne sur une image de
publication :

- elle n'écoute que sur `127.0.0.1:8099` du système live (`ListenLoopback` refuse toute autre
  adresse, `guard` refuse tout `Host` qui n'est pas une boucle locale) ;
- le système live est l'ISO Ubuntu *live-server* : ni navigateur, ni serveur graphique
  (ni Xorg, ni Wayland, ni session) ;
- l'image de publication n'a ni clé SSH ni console série : le seul moyen d'atteindre la page
  est le banc de test (`--test-ssh-key`, transfert SSH), c'est ainsi que les captures `web-*`
  du 27/12 ont été prises.

Ce qui marche sur l'écran de la machine, c'est l'assistant **texte** sur tty8. Le reste est un
choix : qui a le droit de joindre une page qui efface des disques.

## Options

| | Qui joint la page | Paquets à ajouter à l'ISO | Risque | Effort |
|---|---|---|---|---|
| A. Rien (texte sur tty8 seulement) | personne | aucun | aucun nouveau | nul |
| B. Kiosque local (navigateur plein écran sur la machine) | la personne devant l'écran | un compositeur (cage) + un navigateur (WebKit/cog ou Firefox) en couche squashfs, ~150-300 Mo ; pilotes : framebuffer simple, VGA de BMC souvent 800×600 | aucun accès réseau nouveau ; surface : un navigateur en root sur le live | moyen : couche casper à construire et tenir à jour |
| C. Page sur le réseau local, protégée par un jeton à usage unique affiché à l'écran (texte + QR) | quiconque sur le LAN **et** voit l'écran | un générateur de QR (Go pur, dans le binaire) | une page qui efface des disques sur le LAN : vol du jeton par qui voit l'écran, HTTP en clair (jeton lisible sur le fil), DNS rebinding à revoir | faible à moyen |
| D. C + TLS auto-signé dont l'empreinte est dans le QR | idem C | aucun | comme C sans l'écoute du jeton sur le fil ; alerte de certificat du navigateur | moyen |

Détails de C, si choisi :

- écoute sur l'adresse du port qui a un lien (pas `0.0.0.0` : pas sur une interface de
  stockage ou de BMC partagée) ;
- jeton de 128 bits, déjà fabriqué au démarrage ; exigé aussi en **lecture** (la page de
  matériel liste disques et numéros de série) ; durée de vie bornée (par exemple 2 h) ; usage
  unique pour `/api/install` ;
- affiché sur tty8 en clair et en QR (`http://<adresse>:8099/#<jeton>`) ;
- `guard` : accepter comme `Host` l'adresse d'écoute exacte, rien d'autre ;
- trois essais de jeton faux et la page se ferme jusqu'au redémarrage.

## Recommandation

**C maintenant, D ensuite si un client le demande, B jamais en premier.** B ne change pas qui
joint la page (la personne devant l'écran, comme aujourd'hui) mais n'est pas construit ici : il
faut une couche squashfs de plus, à tenir à jour avec les correctifs du navigateur. La personne qui
installe a presque toujours un téléphone ou un portable sur le même réseau ; le QR évite de
recopier 32 caractères ; le jeton affiché à l'écran garde la règle actuelle (« seul quelqu'un
devant la machine peut lancer un effacement »). B ajoute des centaines de mégaoctets et un
navigateur en root pour un écran de BMC qui l'affichera mal.

## Ce qui est fait sans attendre l'arbitrage (PR « ISO graphique »)

Neutre vis-à-vis de qui joint la page :

- tty8 dit qu'une installation a été lancée depuis la page (avant, il continuait à poser ses
  questions pendant l'effacement : capture `ecran-07` du 27/12) ;
- l'assistant propose, pour un rôle `control-plane`, de **démarrer un nouveau cluster** : le
  nœud installé lance k3s, l'opérateur et la console au premier démarrage (voir
  `docs/install/README.md`).

## Console du premier nœud : nom, TLS, accès

**Arbitré le 30/12 : option 2**, nom facultatif saisi à l'installation, CA privée limitée à ce nom,
publication réseau décochée par défaut. Livré par `hack/node-zero/console-tls.yaml` ; mode d'emploi
dans `docs/install/README.md`. La suite est la proposition telle qu'elle a été soumise.

Aujourd'hui (cette PR) la console n'écoute que sur `127.0.0.1:8080` du nœud, avec
`http://localhost:8080` comme origine des clés d'accès (passkeys) ; on la joint par
`ssh -L 8080:127.0.0.1:8080 frame@<nœud>`. Une clé d'accès est liée à son origine : il faut un
nom (pas une adresse IP) et un contexte sûr (HTTPS, ou `localhost`). Les clés enregistrées sur
`localhost` ne serviront pas sous un autre nom : le premier administrateur devra en enregistrer
de nouvelles le jour où le nom change.

| | Nom | Certificat | Risque | Effort |
|---|---|---|---|---|
| 1. `localhost` + `ssh -L` (état actuel) | aucun | aucun | aucun nouveau ; demande un client SSH et la clé SSH saisie à l'installation | nul |
| 2. Nom local demandé par l'assistant (`console.<domaine du site>`), CA privée cert-manager, ingress sur le nœud | à saisir à l'installation, DNS du site | CA du cluster, à installer sur les postes | console sur le LAN : authd et la page de connexion exposés ; erreur de certificat tant que la CA n'est pas installée | moyen |
| 3. Nom public + ACME (Let's Encrypt, défi DNS) | nom public | reconnu partout | dépend d'un fournisseur DNS et de ses jetons (secret sur le nœud) ; nom du site visible dans les journaux de transparence | moyen à fort |
| 4. `<nœud>.local` (mDNS) + CA privée | automatique | CA privée | mDNS absent de certains réseaux d'entreprise ; mêmes risques que 2 | moyen |

Recommandation : **garder 1 pour la première version publique, préparer 2** (le nom saisi dans
l'assistant, une case « publier la console sur le réseau » décochée par défaut). 3 seulement pour
un site qui a déjà un DNS public géré.

## Décisions à prendre (propriétaire)

1. Option A, B, C ou D pour la page d'installation.
2. Option 1, 2, 3 ou 4 pour la console du premier nœud, et le moment où le premier
   administrateur enregistre ses clés (avant ou après le choix du nom).
