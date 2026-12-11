# Sécurité : détection et blocage des attaques (CrowdSec) et panneau Sécurité : spécification

**Date :** 2026-12-11 · **Issue :** #241
**Statut :** **à valider par Romuald** avant tout code.
**Demande :** détecter et bloquer ce qui frappe les services exposés (80/443), et montrer l'état de sécurité dans la console, sans embarquer un Wazuh complet (manager, indexeur et tableau de bord : trop lourd pour un cluster de trois nœuds).

## 1. Constat

- Falco tourne déjà dans le cluster (valeurs d'exemple sous `deploy/samples/test-cluster/falco-*`), mais personne ne regarde ses alertes dans la console.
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

### 3.3 Panneau « Sécurité » de la console

- **Décisions CrowdSec** : IP bloquées, scénario déclenché, origine, date d'expiration. Lecture seule en v1 ; débloquer à la main est un choix de §6.
- **Alertes Falco** : les dernières, par priorité, avec la règle et la charge de travail concernée.
- La console ne parle pas au LAPI : une lecture côté serveur (un lecteur à clé de lecture seule, par nom de Secret, borné et testé comme les autres lectures de Secret du dépôt) expose une liste courte et déjà filtrée. Aucune clé n'atteint le navigateur.

## 4. Sécurité du dispositif lui-même

- Le LAPI n'est joignable que depuis l'agent, le bouncer et le lecteur de la console (NetworkPolicy).
- La liste d'IP bloquées est une donnée d'entrée non fiable : elle est affichée échappée, et sa taille est plafonnée.
- Un faux positif sur une adresse d'administration est le risque principal : d'où la liste blanche obligatoire et l'expiration de toute décision.

## 5. Test (critère de clôture)

Requêtes de balayage depuis un hôte contrôlé : l'IP est décidée, bloquée, visible dans la console, puis débloquée à l'expiration. Test du fail-open : LAPI arrêté, le service répond encore.

## 6. Questions pour Romuald

1. Le panneau est-il en lecture seule, ou un administrateur peut-il lever une décision depuis la console ?
2. Le contrôleur d'entrée réel est-il bien Traefik, avec des journaux d'accès activés ? (à confirmer sur le site : le dépôt n'en dit rien.)
3. Où vivent les alertes Falco aujourd'hui (journaux, Falcosidekick, autre) ? Cela décide du lecteur du §3.3.
4. Durée par défaut d'une décision, et plafond du nombre d'IP affichées.
