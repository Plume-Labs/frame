# Mises à jour en attente des nœuds

État : **validée** (26/12).

## But

Voir dans la console, par nœud, ce qui attend d'être mis à jour et s'il faut redémarrer, et
publier la même chose en métriques pour les outils extérieurs (Fusora). Lecture seule : cette
spec ne met rien à jour.

## Ce qui est relevé

| Donnée | Source sur le nœud |
| --- | --- |
| Paquets en attente : nom, version installée, version proposée, dépôt de sécurité ou non | `/var/lib/dpkg`, `/var/lib/apt`, `/etc/apt/sources.list`, `/etc/apt/sources.list.d`, `/etc/apt/preferences.d` |
| Paquets figés (`hold`) | `/var/lib/dpkg` |
| Redémarrage requis | déduit de `/var/lib/dpkg` et de `/proc` (voir ci-dessous) |
| Âge des listes apt | l'index `-security` le plus ancien dans `/var/lib/apt/lists` |
| Noyau, système, k3s | déjà dans `Node.status.nodeInfo` |

**Redémarrage requis, sans `/run`.** `/var/run/reboot-required` vit dans `/run`, qui contient
aussi les sockets de l'hôte : un montage en lecture seule n'empêche pas de s'y connecter, ce qui
contredirait « sans accès réseau ». Le relevé ne monte donc pas `/run` et déduit le besoin de
redémarrer de ce qu'il lit déjà : un noyau installé plus récent que celui qui tourne
(`/proc/sys/kernel/osrelease`), ou un paquet dont la mise à jour fait demander un redémarrage à
Ubuntu, installé ou mis à jour depuis le démarrage (date de `info/<paquet>.list` de dpkg comparée
au `btime` de `/proc/stat`). Ces paquets, relevés dans les scripts des paquets d'Ubuntu 24.04 :
`libc6` et `dbus` (à chaque mise à jour), `apparmor`, `libpam0g` et `podman` (sous conditions :
version de départ, mise à niveau de version, conteneurs en marche), les images du noyau (crochet
`/etc/kernel/postinst.d` d'unattended-upgrades) et les microcodes (needrestart). Toute mise à jour
de l'un d'eux depuis le démarrage compte, sans ses conditions : pour `apparmor`, `libpam0g` et
`podman`, le relevé demande un redémarrage plus souvent qu'Ubuntu, ce qui est le côté sûr. Écarts
avec `update-notifier` : un noyau
plus récent installé mais volontairement non démarré compte comme « redémarrage requis » ; un
`/run/reboot-required` posé à la main ou par un autre outil n'est pas vu. Si le noyau, l'heure de
démarrage ou les listes de dpkg ne se lisent pas, la valeur est « inconnu », et le nœud n'est
jamais « à jour ».

**Âge des listes, par dépôt de sécurité.** C'est l'âge de l'index `-security` le plus ancien parmi
les suites de sécurité activées dans les sources (apt date un index de sa publication) : un index
`-updates` récent ne masque pas un index de sécurité périmé. Une suite de sécurité activée sans
index, ou aucune suite de sécurité, donne « inconnu ».

L'âge des listes est toujours affiché : le relevé ne télécharge rien, il lit ce que le nœud a
déjà. Des listes vieilles donnent « inconnu », jamais « à jour ».

## Qui relève

Un DaemonSet `node-updates`, **distinct de l'agent de réglage** : sa frontière de sécurité
(`internal/agent/`) ne change pas.

- Non privilégié, sans accès au réseau sortant, sans jeton d'API Kubernetes.
- Montages en lecture seule des seuls chemins du tableau.
- Calcul par simulation (`apt-get -s upgrade` pointé sur ces chemins), une fois par heure.
- Publie `/metrics` ; Prometheus le collecte.

Écarté : un timer systemd posé sur chaque hôte. Il faudrait l'installer nœud par nœud et le
maintenir hors du produit.

## Métriques

- `frame_node_update_pending{package,installed,candidate,security}` (une série par paquet en attente)
- `frame_node_update_held{package}`
- `frame_node_package_watched{package}` : chaque nom de la liste surveillée que le relevé a cherché, installé ou non
- `frame_node_package_installed{package,version}` : seulement pour les paquets d'une liste surveillée
- `frame_node_reboot_required` (0 ou 1)
- `frame_node_apt_lists_age_seconds`
- `frame_node_updates_read_success` (0 quand le relevé a échoué)

La liste surveillée est une ConfigMap (noms de paquets), vide par défaut : un outil qui suit des
avis de sécurité y met les paquets concernés, et lit leur version installée même quand aucune mise
à jour n'attend. Sans elle, « corrigé » et « inconnu » se confondraient. Un paquet surveillé et non
installé n'a pas de série.

La cardinalité suit le nombre de paquets en attente et surveillés, pas le nombre de paquets
installés.

## Console

L'écran Mises à jour gagne un tableau par nœud : en attente (dont sécurité), redémarrage requis,
paquets figés, âge des listes. Une ligne s'ouvre sur la liste des paquets. Recherche et repli
au-delà de 10 nœuds, lecture par requêtes Prometheus (aucune lecture directe des nœuds).

## Hors périmètre

- Appliquer une mise à jour ou redémarrer.
- Les failles (CVE) des paquets installés : seconde étape, à concevoir (les paquets en attente du
  dépôt de sécurité en donnent déjà une première vue).
- Les hyperviseurs hors cluster. Leur relevé, fait ailleurs, peut reprendre les mêmes noms de métriques.

## Vérification

- Tests sur des arbres `dpkg`/`apt` d'exemple : rien en attente, mise à jour de sécurité, paquet
  figé, listes périmées, fichiers illisibles.
- Essai sur un nœud réel avant de généraliser, comparé à `apt list --upgradable`.
