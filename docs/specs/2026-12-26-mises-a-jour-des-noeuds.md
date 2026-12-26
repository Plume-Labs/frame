# Mises à jour en attente des nœuds

État : **proposée, à valider**.

## But

Voir dans la console, par nœud, ce qui attend d'être mis à jour et s'il faut redémarrer, et
publier la même chose en métriques pour les outils extérieurs (Fusora). Lecture seule : cette
spec ne met rien à jour.

## Ce qui est relevé

| Donnée | Source sur le nœud |
| --- | --- |
| Paquets en attente : nom, version installée, version proposée, dépôt de sécurité ou non | `/var/lib/dpkg`, `/var/lib/apt`, `/etc/apt` |
| Paquets figés (`hold`) | `/var/lib/dpkg` |
| Redémarrage requis | `/var/run/reboot-required` |
| Âge des listes apt | `/var/lib/apt/lists` |
| Noyau, système, k3s | déjà dans `Node.status.nodeInfo` |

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
