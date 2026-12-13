# Sécurité : détection et blocage des attaques (CrowdSec) et panneau Sécurité : spécification

**Date :** 2026-12-11 · **Issue :** #241
**Statut :** décisions de Romuald du 13/12 prises (§6), relevé de l'existant fait (§7). Aucun code avant la validation finale.
**Demande :** détecter et bloquer ce qui frappe les services exposés (80/443), et montrer l'état de sécurité dans la console, sans embarquer un Wazuh complet (manager, indexeur et tableau de bord : trop lourd pour un cluster de trois nœuds).

## 1. Constat

- Falco tourne déjà dans le cluster (valeurs d'exemple sous `deploy/samples/test-cluster/falco-*`) et envoie ses détections à Falcosidekick. **La console a déjà un écran Sécurité** (`src/components/SecurityView.tsx`) : il lit les compteurs Prometheus de Falco (par priorité et par règle), Tetragon et les rapports trivy-operator. Falco n'a donc pas de base ni de fichier d'événements à relire : seuls des compteurs existent. Ce que cet écran ne montre pas, c'est CrowdSec.
- Rien ne bloque une IP qui balaie les services exposés.
- Je n'ai **pas** vérifié ce que le cluster réel fait tourner : cette spec décrit le dépôt, pas un site.

## 2. Objectif et non-objectifs

**Objectif.** Une IP qui balaie les services exposés est décidée, bloquée à l'entrée, visible dans la console, et débloquée à l'expiration de la décision.

**Non-objectifs (v1).** Pare-feu du routeur et DDoS (suivis dans le dépôt maint) ; réponse automatique aux alertes Falco (elles ne sont que **montrées**) ; blocage au niveau du nœud (iptables) ; SIEM.

## 3. Design

### 3.1 CrowdSec

- Un **LAPI** (déploiement unique, état sur un volume) et un **agent** qui lit les journaux d'accès du contrôleur d'entrée (Traefik) et applique les scénarios HTTP du hub.
- Un **bouncer** sous forme de plugin Traefik, qui interroge le LAPI et refuse les IP décidées. Clé du bouncer : un Secret, jamais une valeur dans le dépôt.
- **Fail-open** : si le LAPI est injoignable, Traefik continue de servir (réglage du plugin, à documenter et à tester). Le bouncer ne doit pas devenir un point de défaillance.
- **Partage des signaux vers le réseau central de CrowdSec : désactivé par défaut** (vie privée). L'activer est un choix explicite du site.
- **Liste blanche obligatoire** (LAN, VPN) pour ne pas se bloquer soi-même. Le dépôt livre le mécanisme et un exemple vide ; les plages réelles restent dans l'overlay privé du site.

### 3.2 Livraison

Manifestes sous `deploy/kubernetes/security/` (kustomize), **hors du chemin par défaut** : un site les active en connaissance de cause. Rien de propre à un site dans ce dépôt public : domaines, plages réseau et clés restent dans l'overlay privé.

### 3.3 Écran « Sécurité » de la console : on l'étend, on n'en crée pas un autre

- **Décisions CrowdSec** : IP bloquées, scénario déclenché, origine, date d'expiration. Lecture seule en v1 ; débloquer à la main est un choix de §6.
- **Alertes Falco** : déjà affichées par l'écran existant, sous forme de compteurs. En v1 on n'y touche pas. Si l'on veut les événements eux-mêmes (règle, charge de travail), Falcosidekick devra les garder (sortie vers un stockage) : hors périmètre.
- La console ne parle pas au LAPI : une lecture côté serveur (un lecteur à clé de lecture seule, par nom de Secret, borné et testé comme les autres lectures de Secret du dépôt) expose une liste courte et déjà filtrée. Aucune clé n'atteint le navigateur.

## 4. Sécurité du dispositif lui-même

- Le LAPI n'est joignable que depuis l'agent, le bouncer et le lecteur de la console (NetworkPolicy).
- Une décision sur l'IP du proxy amont bloquerait tout le trafic : la liste blanche doit l'inclure, et un test doit le vérifier.
- La liste d'IP bloquées est une donnée d'entrée non fiable : elle est affichée échappée, et sa taille est plafonnée.
- Un faux positif sur une adresse d'administration est le risque principal : d'où la liste blanche obligatoire et l'expiration de toute décision.

## 5. Test (critère de clôture)

Requêtes de balayage depuis un hôte contrôlé : l'IP est décidée, bloquée, visible dans la console, puis débloquée à l'expiration. Test du fail-open : LAPI arrêté, le service répond encore.

## 7. Relevé de l'existant (cluster de référence, le 13/12)

- Traefik 3.x est déployé par le chart de k3s, surchargé par une `HelmChartConfig`, en **DaemonSet** (un pod par nœud, `maxUnavailable: 1`). Providers `kubernetescrd` et `kubernetesingress`.
- **Journaux d'accès : non configurés.** Il faut activer `accesslog` (format JSON, sur la sortie standard ou un fichier lu par l'agent CrowdSec). C'est une modification de la configuration du contrôleur d'entrée : écriture réseau, à faire passer par Romuald.
- **Aucun plugin Traefik** n'est chargé. Le bouncer en est un : l'activer demande `experimental.plugins` dans la configuration statique, donc un redémarrage des pods Traefik, un nœud à la fois.
- **Adresse IP des clients** : les ports 80 et 443 sont publiés en `hostPort` derrière une adresse virtuelle, sans SNAT, et un seul proxy amont est déclaré de confiance pour `X-Forwarded-For` (`forwardedHeaders.trustedIPs`). La vraie IP d'un client arrive donc par `X-Forwarded-For`, pas par l'adresse source de la connexion. **L'agent CrowdSec et le bouncer doivent lire l'IP depuis cet en-tête** (et le bouncer s'appuyer sur la même liste de confiance), sinon ils décideraient sur l'adresse du proxy amont et bloqueraient tout le monde, ou personne.

## 6. Décisions de Romuald (13/12)

1. **Lecture seule en v1.** Lever une décision depuis la console viendra plus tard.
2. **Traefik** est le contrôleur d'entrée, à confirmer avec le relevé du site (journaux d'accès activés).
3. **Falco** : pas de base d'événements, seulement des compteurs Prometheus lus par l'écran existant. Rien à changer pour la v1.
4. **Décision CrowdSec : 4 h par défaut** (le défaut de CrowdSec) ; **200 IP affichées au plus**.
