# Sovrel Console

**Guide d’installation et d’utilisation** · Console 2.0.10 · Agent 0.9.0 · Décembre 2026

Depuis le navigateur, suivez les sauvegardes de vos machines Windows, macOS et Linux. Pour valider une première installation, allez jusqu’à la restauration d’un fichier témoin.

## Par où commencer ?

| Votre situation | Parcours conseillé |
| --- | --- |
| La console est déjà en ligne | [Associer une machine](#association) puis [lancer une sauvegarde](#sauvegarde) |
| Vous installez le serveur | [Préparer le réseau](#reseau), [installer la console](#installation) et [ouvrir la première session](#connexion) |
| Vous devez retrouver un fichier | [Choisir un point et restaurer](#restauration) |
| Un voyant vous inquiète | [Comprendre les alertes](#alertes) ou [diagnostiquer un incident](#diagnostic) |

### Où vont vos données ?

L’**agent** lit les sources et envoie les sauvegardes directement à son dépôt local, S3 ou SMB. La **console** reçoit les états et les compteurs. Elle peut demander certaines actions selon les permissions accordées sur la machine. Si la liaison est coupée, la planification locale continue.

Un **plan** regroupe une destination, des sources et des horaires. Une **source** est par exemple un dossier ou une base. Une exécution peut créer plusieurs **points de restauration**, chacun associé à une source et à un identifiant.

### Pour administrer la console

- [Gérer les accès](#acces) et [programmer les sauvegardes](#planning)
- [Mettre à jour les agents](#agents) et [entretenir le serveur](#maintenance)
- [Sauvegarder et tester la reprise de la console](#reprise)

> **Repère de lecture** · Les exemples utilisent des adresses et des données fictives. Les commandes Docker s’exécutent sur le serveur de console. Les commandes `sovrel` s’exécutent sur la machine qui possède le plan.

<a id="reseau"></a>

## Préparer le serveur et le réseau

### Ce qu’il faut obtenir avant de commencer

- Un hôte Linux avec IP fixe, accès administrateur, Docker Engine et Compose v2, Bash, OpenSSL et Python 3. Utilisez un stockage persistant pour les volumes et prévoyez un support de secours distinct.
- Le **kit de déploiement privé** fourni par l’équipe qui distribue la console. Vérifiez la provenance et les empreintes des fichiers avec le bordereau de livraison. Les [versions publiques de Sovrel](https://github.com/crdffrance/Sovrel/releases) fournissent les agents.
- Les fichiers `compose.yaml`, `.env.example`, `bootstrap.sh`, `install.sh` et `renew.sh`, plus les trois images compatibles avec le processeur du serveur, pour la console, PostgreSQL et l’export chiffré.
- Un navigateur compatible TLS 1.3 avec le groupe `X25519MLKEM768`, un authentificateur TOTP et des horloges synchronisées.

```bash
uname -m
docker version
docker compose version
command -v bash openssl python3
```

`x86_64` correspond à `linux/amd64` et `aarch64` à `linux/arm64`. Une archive de mise à jour contenant uniquement l’image de la console ne suffit pas pour initialiser un serveur vierge.

### Autoriser uniquement les flux utiles

| Origine → serveur de console | TCP | Usage |
| --- | --- | --- |
| Navigateur d’administration | 9443 | Interface web et API |
| Agent | 9445 | Association initiale ou nouvelle association |
| Agent | 9444 | Synchronisation authentifiée et suivi des tâches |

Limitez ces ports au réseau privé ou au VPN. Les agents initient les connexions. Gardez PostgreSQL interne et laissez les échanges TLS des agents aller directement à la console. L’autorité web sert au navigateur. Les agents vérifient une autorité distincte à l’aide de l’empreinte fournie lors de l’association.

> **Exemple** · Le serveur possède l’IP `10.20.30.5`. Les agents résident dans `10.20.30.0/24` et les administrateurs dans `10.20.40.0/24`. Créez si besoin un enregistrement DNS privé `sovrel.home.arpa` vers cette IP. Vérifiez que chaque agent peut joindre l’IP utilisée dans l’invitation.

<a id="installation"></a>

## Installer la console avec Docker Compose

**Sur un serveur neuf uniquement.** Ouvrez un terminal Bash administrateur avec `sudo -i`. Les exemples supposent le kit extrait dans `/root/kit-console`. Remplacez les noms des archives par ceux de la livraison. Vérifiez que le répertoire cible est vierge et arrêtez-vous à la première erreur.

### 1. Préparer les fichiers et charger les images

```bash
cd /root/kit-console
umask 077
install -d -m 700 /opt/sovrel-console
install -m 600 compose.yaml .env.example /opt/sovrel-console/
install -m 755 bootstrap.sh install.sh renew.sh /opt/sovrel-console/
docker load -i console.tar.gz
docker load -i postgres.tar.gz
docker load -i db-backup.tar.gz
cd /opt/sovrel-console
cp -n .env.example .env
chmod 600 .env
```

Notez les références affichées par `docker load` sous la forme `nom:étiquette`. Si le fournisseur livre un seul fichier regroupant les trois images, chargez ce fichier une seule fois.

### 2. Adapter le fichier .env

Éditez `/opt/sovrel-console/.env` avant le premier démarrage. Remplacez les valeurs du modèle. Reportez les références complètes, étiquettes comprises, dans `CONSOLE_IMAGE`, `POSTGRES_IMAGE` et `BACKUP_IMAGE`. Pour le réseau de l’exemple, utilisez les lignes suivantes.

```ini
CONSOLE_IP=10.20.30.5
CONSOLE_NAME=sovrel.home.arpa
ALLOW_CIDRS=10.20.30.0/24
WEB_ALLOW_CIDRS=10.20.40.0/24
```

`WEB_ALLOW_CIDRS` remplace la liste générale pour le seul port 9443. Laissez cette variable vide si les mêmes réseaux doivent joindre les trois ports. Tenez compte de l’adresse source après traduction réseau.

### 3. Vérifier les références puis initialiser

```bash
docker compose config -q
docker compose config --images
docker compose config --images | while read -r image; do
  docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image"
done
```

Si les trois images sont présentes et adaptées au serveur, initialisez la pile une seule fois. Si des secrets ou volumes existent déjà, identifiez l’installation et consultez la [maintenance](#maintenance) avant toute autre action.

```bash
./install.sh
```

<a id="connexion"></a>

## Ouvrir la première session

Sur le serveur, avec les droits d’administration, contrôlez d’abord le démarrage. Ces vérifications peuvent être répétées.

```bash
cd /opt/sovrel-console
docker compose ps -a
docker compose exec -T console sovrel-console health
docker compose logs --tail 10 db-backup
```

Attendez que `postgres` et `console` soient sains et que `db-backup` tourne. Le service `migrate` se termine normalement avec le code 0. La commande `health` peut réussir sans rien afficher. Elle contrôle la connexion TLS locale. Testez aussi le navigateur depuis le réseau d’administration.

### Faire confiance au bon certificat

```bash
openssl x509 -in offline/web-ca.crt -noout -fingerprint -sha256
```

1. Transférez uniquement le certificat public `offline/web-ca.crt` au poste d’administration. Comparez son empreinte SHA-256 à celle du serveur par un canal indépendant.
2. Importez l’autorité vérifiée dans le profil du navigateur réservé à l’administration. Gardez `web-ca.key` privée.
3. Ouvrez `https://sovrel.home.arpa:9443` ou `https://10.20.30.5:9443` en adaptant l’adresse. En cas d’alerte, contrôlez le nom, l’heure et le certificat avant de poursuivre.

### Créer le premier administrateur

Remplacez `alice` par votre identifiant nominatif. Utilisez un terminal privé, sans enregistrement de session.

```bash
docker compose exec -T console sovrel-console user admin alice
```

1. Enregistrez le mot de passe généré dans votre gestionnaire. Ajoutez la clé TOTP dans votre authentificateur avec SHA-1, six chiffres et une période de 30 secondes.
2. Rangez les codes de secours à usage unique séparément. Connectez-vous avec votre identifiant, le mot de passe et le code courant. Attendez le code suivant pour une seconde validation.
3. Contrôlez la version sous le logo. Sur un petit écran, ouvrez **Mon compte**. Le numéro affiché sur une fiche machine est celui de son agent.

> **Avant de continuer** · Mettez les clés et l’identité à l’abri en suivant la [procédure de sauvegarde de la console](#reprise). La création du compte seule ne protège pas la base de la console.


<a id="association"></a>

## Associer une machine

### Préparer le profil local

Sur une nouvelle machine, installez l’[agent Sovrel](https://github.com/crdffrance/Sovrel/releases/tag/v0.9.0) pour votre système et votre architecture. Sur Windows et macOS, ouvrez **Plans → Nouveau plan**, choisissez un petit dossier contenant un fichier témoin, testez la destination et réglez la protection et la fréquence. Sur Debian, l’assistant `sudo sovrel setup` permet de créer le plan.

Conservez les moyens de récupération hors du poste. Si le plan existe, utilisez son profil d’origine. Vérifiez `sovrel version`, `sovrel plan list` et `sovrel agent status` avec le compte qui gère le plan. Recherchez `daemon=running`. Sur une installation Linux neuve et configurée, utilisez `sudo sovrel agent enable` si nécessaire. L’activation peut démarrer une sauvegarde.

### Choisir le mode avant l’invitation

- **Supervision** · Ajoutez `--monitor` à la commande courte pour commencer sans droits de commande ni modification du plan.
- **Gestion standard** · Sans option, l’agent 0.9.0 propose les cinq [permissions locales](#acces) et les changements de planning des plans sélectionnés.
- **Délégation de dossiers** · Ajoutez `--manage` pour choisir explicitement des racines dans lesquelles des sous-dossiers pourront être proposés.

### Associer et vérifier

1. Dans **Serveurs → Associer un agent**, choisissez le système et copiez l’invitation. Elle est à usage unique et expire après cinq minutes.
2. Sur la machine, lancez uniquement la commande courte ci-dessous, avec l’option choisie. Pour un profil personnalisé, insérez `--config CHEMIN` avant `agent`.
3. Collez l’invitation complète à l’invite masquée de Sovrel. Évitez l’historique du terminal. Vérifiez l’adresse et l’empreinte de l’autorité des agents avec l’administrateur, puis choisissez les plans.
4. Comparez les **12 caractères** affichés des deux côtés. Confirmez dans le navigateur uniquement s’ils correspondent. Videz le presse-papiers.

| Profil | Commande courte |
| --- | --- |
| Linux système | `sudo sovrel agent pair` |
| Windows, PowerShell administrateur | `& "$env:ProgramFiles\Sovrel\sovrel.exe" agent pair` |
| macOS système | `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' agent pair` |
| Profil personnel Linux ou Mac | `sovrel agent pair` sous le compte propriétaire |

> **Contrôle** · Lancez `sovrel agent connection --test` puis `sovrel agent permissions` avec le même exécutable et le même compte. Dans **Serveurs → Machines → Ouvrir**, vérifiez le dernier contact et les plans remontés.

<a id="acces"></a>

## Gérer les accès et les permissions

### Donner accès à une personne

Dans **Paramètres → Utilisateurs → Ajouter un utilisateur**, choisissez un identifiant nominatif. Un lecteur peut être limité à un projet. Un administrateur gère tout le parc. Affectez les machines dans **Serveurs → Accès**. L’affectation donne aussi accès à leur historique.

1. Confirmez avec votre mot de passe et un code encore inutilisé. Remettez le code d’activation au destinataire par un canal privé dans les 15 minutes.
2. Le destinataire ouvre **Activer mon compte** et dispose ensuite de 10 minutes pour choisir un mot de passe d’au moins 15 caractères, enregistrer le TOTP et le confirmer.
3. Il conserve les codes de secours hors de la console et utilise le TOTP suivant pour se connecter. En cas d’interruption, ouvrez **Gérer → Réinitialiser les accès** après vérification de son identité.

### Définir ce que l’agent accepte

Sur la machine, `sovrel agent control` répertorie les droits. Ils s’appliquent aux plans associés du profil. Par exemple, `sovrel agent control immediate off` retire le lancement manuel. Remplacez `off` par `on` pour le réautoriser.

| Autorisation | Action permise |
| --- | --- |
| `immediate` | Lancer une sauvegarde sur une sélection existante |
| `schedules` | Demander des horaires par tâche et des déclenchements sur changement |
| `protection` | Avec `immediate`, protéger de la purge les nouveaux points pendant 24 h |
| `discovery` | Signaler des indices de présence de services locaux |
| `updates` | Demander une mise à jour signée sur le canal de la machine |

### Afficher un chemin ou une base

Par défaut, un nom comme **Dossier 1** peut remplacer un chemin. Pour partager avec les administrateurs les chemins complets et les noms de bases, utilisez `sovrel agent control names full`. Avec `names on`, seuls les noms courts sont partagés. Avec `names off`, le partage s’arrête.

`sovrel agent control tables on` ajoute les noms de tables admissibles. `sovrel agent control explore on` autorise l’exploration des métadonnées. Ces choix restent distincts des cinq droits standard. Une révocation ne retire pas les informations déjà transmises.

> **Retirer une machine** · Révoquez son certificat dans **Serveurs → Accès**, puis lancez `sovrel agent unpair` sur la machine. Examinez les horaires et les dossiers déjà appliqués, qui peuvent rester actifs.

<a id="sauvegarde"></a>

## Lancer et suivre une sauvegarde

Dans **Serveurs → Machines → Ouvrir → Sauvegardes**, vérifiez la machine, le plan et les sources. Dans l’exemple, le plan Documents couvre un dossier de photos et une base PostgreSQL.

![Plan Documents avec deux sources et leurs résultats sur 30 jours. Données fictives.](images/plan.png)

### Choisir la bonne portée

- **Sauvegarder maintenant** en haut de la fiche lance le plan entier.
- **Sauvegarder** sur une ligne lance cette source. Pour en regrouper plusieurs, cochez les lignes puis choisissez **Sauvegarder la sélection**.
- Pour cette première validation, choisissez uniquement le dossier témoin. Confirmez avec un TOTP neuf dans une session administrateur ouverte depuis moins de dix minutes. La demande expire après 60 secondes. Après le démarrage, la console ne peut plus interrompre la sauvegarde.

### Suivre l’exécution

Ouvrez **CLI en direct** pour suivre les étapes et **Détails du transfert** pour les compteurs. Une commande lancée dans un terminal du même profil associé remonte aussi dans la fiche. Le flux est filtré et en lecture seule. Les opérations courtes peuvent apparaître directement dans l’historique.

**0 octet envoyé** peut être normal si les données sont déjà dans le dépôt. Regardez aussi les fichiers traités et le volume réutilisé. Le temps restant apparaît quand le total et le débit permettent une estimation.

> **Résultat attendu** · Dans **Activité du plan**, vérifiez la source, la date, le résultat et l’identifiant du point. Une sauvegarde ciblée ne valide pas le cycle complet. [Restaurez le fichier témoin](#restauration) avant d’étendre le plan.

<a id="planning"></a>

## Programmer les sauvegardes

### Distinguer trois types de demande

| Besoin | Où agir | Ce qui se passe |
| --- | --- | --- |
| Sauvegarder tout le plan chaque nuit | Planning de base sur la machine ou proposition autorisée | L’agent applique le cycle local, même hors connexion. |
| Sauvegarder un dossier plus souvent | Ligne de la source → **••• → Planifier** | La règle complète le cycle de base. |
| Faire une copie ponctuelle | **Sauvegarder** | L’horaire habituel est conservé. |

### Exemple pour un dossier de photos

1. Ouvrez le plan. Sur la ligne du dossier, choisissez **••• → Planifier**, puis la fréquence et l’heure. Une expression CRON numérique comme `0 3 * * 1` signifie lundi à 03 h, dans le fuseau de l’agent.
2. Pour un dossier, vous pouvez aussi choisir **Sur changement de fichier**. L’agent regroupe les événements pendant dix secondes. Conservez un horaire de base pour couvrir les éventuels changements manqués.
3. Enregistrez. Contrôlez le passage de **En attente** à **Appliqué** et la prochaine échéance, affichée dans le fuseau du navigateur. Les exécutions automatiques d’une même règle sont espacées d’au moins 15 minutes.
4. Après le premier passage, ouvrez **Activité** et vérifiez que le cycle planifié a produit le point attendu. Pour retirer la règle, choisissez **Sans horaire supplémentaire**, décochez la surveillance et enregistrez.

### Ajouter un dossier

**Depuis la machine**, utilisez par exemple `sudo sovrel source add /srv/photos` sous Linux système pour enregistrer une source dans le plan par défaut. `sudo sovrel backup files --path /srv/photos` l’ajoute si nécessaire et déclenche une sauvegarde. Ces commandes conservent les droits existants sur un plan approuvé.

**Depuis la console**, le propriétaire doit avoir autorisé une racine lors de l’association avec `--manage`. Pour `media=/srv/media`, choisissez **Ajouter une source → Dossiers → media** puis saisissez `photos/2026`. Le dossier doit exister. Vérifiez `sovrel agent permissions` après le cycle réussi qui valide la proposition, puis contrôlez son point au prochain cycle complet planifié.

> **À retenir** · Un `sovrel backup --all` manuel utilise les sources du fichier de configuration local. Pour valider un dossier délégué, contrôlez son inclusion dans un cycle planifié.

<a id="restauration"></a>

## Restaurer et contrôler un fichier

### 1. Choisir le bon point

Dans **Serveurs → Ouvrir**, cliquez sur **Restaurer** à côté de la source, ou ouvrez **Historique → Examiner → Préparer la restauration locale**. Vérifiez la machine, le plan, la source, la date et les omissions. Copiez l’identifiant complet.

La console prépare la commande. Vous l’exécutez sur la machine qui a accès au dépôt. L’historique peut encore mentionner un point expiré. Vérifiez sa présence avant de commencer.

### 2. Explorer le contenu sur la machine

Exemple sous Linux avec le plan par défaut. Sur un autre plan, insérez `--plan NOM` juste après `sovrel` dans chaque commande. Gardez le même terminal pour conserver les variables.

```bash
sudo sovrel restore list
read -r -p "Identifiant complet du point choisi > " POINT
sudo sovrel restore browse "$POINT"
```

Repérez le chemin **dans l’archive**, racine incluse. Adaptez `photos/temoin.txt` à la sortie obtenue. Choisissez un emplacement privé disposant d’assez d’espace, hors des sources et du dépôt.

### 3. Extraire une copie séparée

```bash
FICHIER='photos/temoin.txt'
BASE=$(mktemp -d) || exit 1
DEST="$BASE/temoin-restaure.txt"
sudo sovrel restore "$POINT" --path "$FICHIER" --save-as "$DEST"
echo "$DEST"
```

Pour un dossier, utilisez `sudo sovrel restore "$POINT" --path photos --to "$BASE/dossier"`. Pour le point entier, omettez `--path photos` et choisissez une nouvelle destination. Sous Windows et macOS, utilisez l’onglet **Restauration** du même plan, la même date et un nouveau dossier vide.

### 4. Prouver que la copie est bonne

Si l’original témoin n’a pas changé, comparez son contenu avec la copie restaurée. Adaptez les deux chemins. Sous Linux, `cmp` renvoie le code 0 si les fichiers sont identiques.

```bash
sudo cmp /srv/photos/temoin.txt "$DEST" && echo "Identiques"
```

> **Contrôle périodique** · `sovrel verify --restore-test` teste un échantillon. `sovrel verify --full --restore-test` relit aussi toutes les données. Pour une base SQL, restaurez le fichier d’export puis testez son import dans une instance isolée avant toute reprise.


<a id="alertes"></a>

## Comprendre les alertes

Ouvrez **Alertes** dans le menu principal. Sur chaque fiche, repérez la machine, le plan et la source, puis ouvrez **Détails**. Un même incident peut regrouper plusieurs signaux.

### Interpréter le dernier résultat

| Signal | Vérification à faire |
| --- | --- |
| Agent en ligne, dernier point ancien | Comparez le dernier cycle complet, les tâches ciblées et la prochaine échéance. |
| Sauvegarde réussie avec fichiers ignorés | Ouvrez **Activité → Partielle**. Les fichiers signalés manquent dans ce point. Consultez le journal local pour les noms exacts. |
| Partielle ou interrompue | Vérifiez quels points ont été créés. Relancez la source concernée après avoir corrigé la cause. |
| Accès refusé, transfert ou vérification en échec | Contrôlez les droits du compte de service, le stockage et le premier message d’erreur local. |
| Sauvegarde en retard | Cherchez un cycle encore actif, une pause, une machine hors ligne ou un objectif de point complet dépassé. |
| Changements inhabituels | Comparez les points récents et les changements attendus avant tout nettoyage. |

Le calendrier couvre 30 jours **UTC**. Cliquez sur un jour pour en voir les passages. Le vert correspond à une réussite, l’orange à un passage partiel ou interrompu et le rouge à un échec. Le gris signale l’absence de données. Une journée peut contenir plusieurs tentatives.

### Réduire les notifications inutiles

Les fichiers `.tmp` ou `.log` encore instables après nouvelle tentative et les fichiers disparus pendant la lecture peuvent rester informatifs. Un résultat vert avec omissions ne fait pas avancer la date du dernier point complet.

Pour les verrous, ouvrez **Alertes du plan → Ignorer les alertes de fichiers et dossiers verrouillés → Enregistrer les objectifs**. Le réglage s’applique à tous les utilisateurs du plan. Les refus d’accès identifiés restent prioritaires. Sur un ancien agent sans détail des causes, cette option peut masquer toutes les alertes partielles.

> **Résolution automatique** · **Prendre en charge** indique qui suit l’incident. La console réévalue les alertes chaque minute. Elle attend une preuve de reprise sur la source concernée. Un nouveau contact valide résout l’alerte de déconnexion. Effacer l’alerte ne recrée aucun fichier.

<a id="agents"></a>

## Mettre à jour les agents

L’agent système choisit la dernière version signée compatible avec son canal. Vérifiez le droit `updates` et la politique locale. L’autorisation de la console est indépendante du calendrier des mises à jour automatiques.

### Une machine ou plusieurs vagues

Pour une machine, ouvrez **Serveurs → Ouvrir → Paramètres → Mise à jour → Vérifier et mettre à jour**. Vérifiez le canal et confirmez avec un TOTP neuf. Si la machine est occupée, utilisez **Planifier** quand ce choix est proposé.

Pour un groupe, ouvrez **Serveurs → Mises à jour → Mettre à jour tous les agents**. Contrôlez la sélection, commencez par une machine et choisissez une fenêtre de 5 minutes à 24 heures. Le départ peut être immédiat ou prévu dans les sept prochains jours. La programmation reste active après déconnexion.

![Suivi de quatre agents fictifs. Deux sont à jour, un termine un nettoyage et le dernier attend son prochain contact.](images/deploiement.png)

### Lire « Suivre les agents »

- **En attente** · Une opération locale peut retarder l’envoi. Les agents disponibles peuvent passer en premier. **Annuler l’attente** retire les demandes non envoyées.
- **En attente de confirmation** · La demande est partie. Attendez la reconnexion. Un échec suspend les nouveaux envois. Consultez l’historique avant de reprogrammer.
- **Version modifiée hors déploiement** · La machine a changé de version avant l’envoi. Vérifiez `sovrel version` et la version remontée. Cette installation ne compte pas comme confirmation du déploiement. Reprogrammez uniquement les machines restantes.

<a id="maintenance"></a>

## Entretenir le serveur de console

### Mettre à jour la console elle-même

Les boutons du navigateur mettent à jour les agents. Pour le serveur de console, prévoyez une fenêtre de maintenance, terminez les déploiements en attente et [sauvegardez la pile](#reprise). Conservez les références des images, les fichiers de déploiement et une copie cohérente des volumes.

1. Consultez les instructions de la livraison. Vérifiez les images et leur architecture. Chargez chaque image fournie avec `docker load -i ARCHIVE`.
2. Depuis `/opt/sovrel-console`, remplacez les références concernées dans `.env`. Conservez les valeurs réseau et l’identité. Ne relancez jamais `install.sh` sur cette pile.
3. Vérifiez les images puis appliquez le déploiement. Compose attend la migration de la base avant de démarrer la console.

```bash
cd /opt/sovrel-console
docker compose config -q
docker compose config --images
docker compose up -d
docker compose ps -a
docker compose exec -T console sovrel-console health
```

Vérifiez la version sous le logo, la connexion avec TOTP, le retour d’un agent et la présence de son historique. Si la migration échoue, examinez les journaux. Un retour arrière demande un ensemble compatible d’images, de schéma, de secrets et d’identité. Préservez les volumes.

### Recevoir les alertes

Dans **Alertes**, autorisez les notifications du navigateur sur le poste voulu. Pour le courriel, renseignez `SMTP_HOST` (nom seul), `SMTP_FROM`, `SMTP_TO` (une adresse) et, si nécessaire, `SMTP_USER` dans `.env`. Le relais doit accepter TLS implicite sur le port 465. Placez le mot de passe dans `secrets/smtp_password` en conservant les droits des secrets de la pile. `DAILY_REPORT=1` active aussi le bilan quotidien.

Pour appliquer une modification de SMTP ou des réseaux autorisés, recréez le seul service web pendant la maintenance, puis contrôlez sa santé.

```bash
docker compose up -d --force-recreate --no-deps console
docker compose exec -T console sovrel-console health
```

### Anticiper l’expiration des certificats

Les agents connectés renouvellent leur certificat de 90 jours pendant les 30 derniers jours. Pour les certificats serveur de 365 jours, remettez temporairement `offline/web-ca.key` auprès de `offline/web-ca.crt`, exécutez `./renew.sh`, vérifiez l’accès et archivez la nouvelle identité chiffrée. Replacez la clé privée hors ligne.

<a id="reprise"></a>

## Sauvegarder la console et tester sa reprise

Le service `db-backup` exporte PostgreSQL au démarrage puis toutes les 24 heures. Il conserve environ 30 jours d’exports chiffrés sur le serveur. Ces exports contiennent l’état de la console. Les fichiers des postes restent dans leurs dépôts.

### Préparer une copie hors de l’hôte

| À conserver | Rôle |
| --- | --- |
| Export `*.dump.age` et dernière `offline/identity*.json.age` | Base et identité de la console |
| `.env`, `secrets/`, `offline/web-ca.crt`, kit et références des images | Configuration à restaurer sous accès restreint |
| `offline/backup.key` | Déchiffrement des archives de la console |
| `offline/web-ca.key` | Renouvellement des certificats web |

Conservez les deux clés privées hors ligne, séparées des archives. Avant de les retirer de l’hôte, vérifiez vos copies et la capacité à déchiffrer un export. Les phrases et kits de récupération des plans agents doivent être conservés séparément.

### Exporter à la demande

Exécutez ce bloc dans un nouveau terminal Bash administrateur. Transférez ensuite le dossier indiqué vers le support de secours protégé avec les autres éléments du tableau.

```bash
set -euo pipefail
cd /opt/sovrel-console
umask 077
COPIE=$(mktemp -d /root/sovrel-export.XXXXXXXX)
docker compose run --rm -T --no-deps db-backup once
docker compose exec -T db-backup sh -ec \
  'cat "$(ls /backups/*.dump.age | tail -1)"' > "$COPIE/console.dump.age"
test -s "$COPIE/console.dump.age"
echo "$COPIE"
```

### Tester sur une pile de secours isolée

Sur cet autre hôte uniquement, placez-vous dans le dossier Compose. Adaptez les chemins aux copies de test. Utilisez `age` et une base `drill` neuve. Ce test contrôle la lisibilité de l’export et le nombre d’agents. Il reste à valider l’identité et les connexions lors d’un exercice complet.

```bash
set -euo pipefail
docker compose exec -T -u postgres postgres createdb -U postgres drill
age -d -i /support/backup.key /support/console.dump.age | \
  docker compose exec -T -u postgres postgres pg_restore -U postgres \
    -d drill --no-owner --no-acl --exit-on-error
docker compose exec -T -u postgres postgres psql -U postgres -d drill \
  -c 'SELECT count(*) FROM agents'
```

<a id="diagnostic"></a>

## Diagnostiquer un incident

### Sur le serveur de console

```bash
cd /opt/sovrel-console
docker compose ps -a
docker compose logs --tail 50 console migrate postgres db-backup
docker compose exec -T console sovrel-console health
```

**Page inaccessible** · Vérifiez le port 9443, le DNS, le nom couvert par le certificat et le réseau autorisé par `WEB_ALLOW_CIDRS`. Si le test local passe, vérifiez aussi le trajet depuis le navigateur et sa prise en charge du groupe TLS requis.

**TOTP refusé** · Synchronisez l’horloge et attendez un nouveau code. Si vous avez perdu l’authentificateur, utilisez vos codes de secours et ouvrez **Mon compte**. En dernier recours, un opérateur local peut lancer `docker compose exec -T console sovrel-console user reset-totp alice` après vérification d’identité. Cela invalide les sessions et les anciens facteurs de vérification. Le mot de passe reste inchangé.

### Sur la machine sauvegardée

Sous Linux système, exécutez les commandes suivantes. Pour Windows et macOS, reprenez le préfixe et les droits de la [commande d’association](#association) pour les commandes Sovrel.

```bash
sudo sovrel version
sudo sovrel agent status
sudo sovrel agent connection --test
sudo sovrel agent permissions
sudo sovrel plan list
sudo journalctl -u sovrel-daemon.service -n 50 --no-pager
```

| Symptôme | Action suivante |
| --- | --- |
| Machine hors ligne | Après cinq minutes sans contact, vérifiez le service, le VPN, le port 9444 et le certificat. Le port 9445 sert à l’association. |
| Plan introuvable ou configuration indisponible | Vérifiez le profil et les plans approuvés. Examinez les changements locaux avant une nouvelle autorisation. |
| Bouton grisé ou agent occupé | Vérifiez le rôle, la fraîcheur de la session, l’opération active et les droits locaux. Après une demande de sauvegarde, attendez cinq minutes avant un nouvel envoi. |
| Mise à jour indisponible | Vérifiez le profil système, le canal, la politique locale, `sovrel update --check` et le droit `updates`. Le catalogue de la console est actualisé toutes les heures. |
| Point introuvable | Vérifiez le bon plan avec `sovrel restore list`. Cherchez une version antérieure si le point a expiré ou si le fichier était omis. |

> **Pour demander de l’aide** · Relevez les versions de la console et de l’agent, l’heure avec son fuseau, le plan et le premier message d’erreur. Retirez les secrets, les invitations et les chemins sensibles avant de transmettre les extraits.
