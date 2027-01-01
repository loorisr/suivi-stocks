# Suivi des stocks

Application pour suivre la nourriture et les boissons que l'on a chez soi, depuis un téléphone.

- **Entrées et sorties** en scannant le code-barres, ou à la main avec les boutons − et + de la liste. Un mouvement s'annule d'une touche.
- **Scan en rafale** : +1 ou −1 à chaque code lu, sans ouvrir la fiche.
- **Liste de courses** : les produits passés sous leur stock minimum, à cocher ou à partager, même sans réseau.
- **Emplacements** (frigo, cave…) choisis dans une liste que l'on règle soi-même. Un produit peut être rangé à plusieurs endroits, et se déplace de l'un à l'autre.
- **Dates de péremption** par lot, et filtre « À consommer vite » (7 jours).
- **Gaspillage** : ce qui est jeté est compté à part de ce qui est consommé.
- **Fiche produit** : nom, photo, quantité (unités, kg, g, L, cl), type, catégorie, emplacement, code-barres.
- **Préremplissage** du nom, de la catégorie, de la photo et de la nutrition d'un article inconnu grâce à [Open Food Facts](https://fr.openfoodfacts.org).
- **Nutrition et environnement** : contenu d'une unité, kcal, Nutri-Score, groupe NOVA et Green-Score de chaque article, repris d'Open Food Facts ou saisis à la main.
- **Statistiques** : contenu par catégorie, poids total et calories, produits épuisés, répartition par Nutri-Score et Green-Score, consommation par jour, semaine ou mois, produits les plus consommés ou jetés et durée de stock restante.
- **PWA** installable sur Android et iPhone. Hors ligne, les dernières quantités restent consultables.

Un seul binaire en pur Go (sans CGO, SQLite compris) dans une image `scratch` d'environ 6 Mo, pour amd64, arm64 et arm/v7.

## Déployer

```sh
# seulement si le paquet est privé : jeton GitHub avec le droit read:packages
docker login ghcr.io -u loorisr

docker compose up -d
```

L'application répond sur <http://localhost:8080>. Mettre à jour : `docker compose pull && docker compose up -d`.

### HTTPS

Les navigateurs n'autorisent **la caméra et l'installation de la PWA qu'en HTTPS**. Sans HTTPS, l'application reste utilisable : on photographie le code-barres ou on le saisit.

- **Vous avez déjà un reverse proxy** (Traefik, Caddy, Nginx…) : faites-le pointer vers le port 8080.
- **Vous avez un nom de domaine** qui pointe vers le serveur, ports 80 et 443 ouverts. Caddy obtient le certificat tout seul :

  ```sh
  SITE=stocks.example.com docker compose --profile https up -d
  ```

- **Réseau local seulement** : même commande avec l'adresse IP du serveur (`SITE=192.168.1.10`). Le certificat est alors signé par Caddy, et il faut installer son certificat racine sur chaque téléphone :

  ```sh
  docker compose --profile https cp caddy:/data/caddy/pki/authorities/local/root.crt .
  ```

### Accès

L'application **n'a pas de mot de passe** : toute personne qui peut l'ouvrir peut modifier les stocks et télécharger la base. Gardez-la sur le réseau local ou derrière un VPN, ou ajoutez une authentification dans le reverse proxy.

### Réglages

| Variable | Défaut | Rôle |
|---|---|---|
| `PORT` | `8080` | Port publié par `compose.yaml` |
| `SITE` | `localhost` | Adresse servie par Caddy (profil `https`) |
| `OPENFOODFACTS` | `on` | `off` pour n'envoyer aucun code-barres à Open Food Facts |
| `OPENFOODFACTS_CONTACT` | adresse de ce dépôt | E-mail joint aux requêtes : [Open Food Facts le demande](https://openfoodfacts.github.io/documentation/docs/Product-Opener/api/#authentication) pour prévenir avant de bloquer une application |
| `ADDR` | `:8080` | Adresse d'écoute du binaire |
| `DATA_DIR` | `/data` | Dossier de la base (`data` hors Docker) |

### Sauvegarder

En bas de l'écran Stats, « Base complète » télécharge tout, photos comprises, dans un seul fichier, sans arrêter l'application. Pour une sauvegarde automatique :

```sh
curl -fsS -o stocks.db http://localhost:8080/api/backup
```

« Liste en CSV » exporte les produits pour un tableur ; elle ne permet pas de restaurer.

Pour restaurer, ce qui remplace les données actuelles :

```sh
docker compose stop app
docker compose cp stocks.db app:/data/stocks.db
# sans quoi la base reste en lecture seule
docker run --rm --volumes-from "$(docker compose ps -aq app)" alpine chown 65532:65532 /data/stocks.db
docker compose start app
```

Le conteneur tourne avec l'utilisateur 65532. Si vous remplacez le volume par un dossier, donnez-lui les droits : `chown 65532:65532 dossier`.

## Courses et péremption

- Un produit entre dans la liste de courses quand il passe **en dessous** de son stock minimum. Sans stock minimum, il n'y figure jamais. Les cases cochées restent sur le téléphone.
- La date se donne à l'entrée, ou plus tard dans « Modifier la fiche ». Un même produit peut avoir plusieurs dates, et une partie sans date.
- Une sortie prend d'abord la date la plus proche, puis ce qui n'a pas de date.
- En rafale, les articles entrent sans date. Ceux comptés en kg, g, L ou cl ouvrent toujours la fiche, pour indiquer combien.

## Emplacements

- « Gérer les emplacements », au bout des filtres de l'écran Stocks, permet d'en ajouter, d'en renommer et d'en supprimer. Supprimer un emplacement ne sort rien du stock : ce qui s'y trouvait devient « sans emplacement ».
- Dans la fiche, chaque ligne de stock a une quantité, un emplacement et, si l'on veut, une date.
- « Déplacer… » transfère tout ou partie d'un endroit à un autre, dates comprises. C'est un mouvement qui s'annule comme les autres, mais qui ne compte ni en entrée, ni en sortie.
- Une entrée va par défaut à l'emplacement du produit. Pour sortir un produit rangé à plusieurs endroits, l'application demande où le prendre, même en rafale, sauf si la liste est déjà filtrée sur un emplacement.
- Avec ce filtre, la liste affiche la quantité présente à cet endroit, et − et + agissent là.

## Ce que comptent les statistiques

- Une sortie est une consommation, sauf avec « Jeter » : elle est alors comptée à part. Kilos et grammes s'additionnent, litres et centilitres aussi, mais jamais des kilos avec des litres ou des unités.
- Un article compté à l'unité figure aussi dans les kilos ou les litres si sa fiche indique son contenu, et dans les calories si elle indique aussi ses kcal. Les articles à qui il manque ces valeurs sont signalés à côté des totaux.
- Une sortie passée est convertie avec les valeurs actuelles de la fiche, et comptée avec sa note actuelle.
- La répartition par Nutri-Score et Green-Score compte les produits en stock, puis ce qui est consommé dans la mesure choisie. Les pourcentages ne portent que sur ce qui a une note ; le reste est indiqué en dessous.
- Une quantité corrigée dans la fiche est un ajustement d'inventaire : ni entrée, ni sortie.
- Pour rattraper une erreur, utilisez « Annuler » juste après, ou dans les derniers mouvements du produit : l'erreur disparaît aussi des statistiques.
- La consommation d'un produit supprimé reste comptée.

## Nutri-Score, NOVA et Green-Score

Ils viennent d'Open Food Facts ou de l'emballage, et manquent pour certains articles. L'application ne calcule pas le Nutri-Score, car il faudrait connaître les sucres, le sel, les graisses saturées, les fibres, les protéines et la part de fruits et légumes de chaque article.

Les articles enregistrés avec un code-barres mais jamais cherchés sont complétés en arrière-plan, un toutes les dix secondes, sans toucher aux valeurs saisies à la main. Ceux déjà cherchés avant l'ajout de NOVA et du Green-Score ne reçoivent que ces deux valeurs. Rien n'est envoyé avec `OPENFOODFACTS=off`.

### Licence des données

Ces données viennent d'[Open Food Facts](https://fr.openfoodfacts.org) : la base est sous licence [ODbL](https://opendatacommons.org/licenses/odbl/1.0/), son contenu sous [DbCL](https://opendatacommons.org/licenses/dbcl/1.0/) et les photos sous [CC BY-SA 3.0](https://creativecommons.org/licenses/by-sa/3.0/deed.fr). L'application le rappelle en bas de l'écran Stats, et chaque article qui a un code-barres renvoie à sa fiche. Si vous publiez ces données ailleurs, citez aussi la source et la licence.

L'application utilise l'API v3.6, en lecture seule. Pour de futures fonctions, elle garde aussi, dans la table `off_products`, la marque, les ingrédients, les allergènes et traces, les additifs, le caractère végétarien ou végétalien, l'huile de palme, les labels, l'origine, les conseils de conservation et de préparation, et les principaux nutriments. Rien de cela n'est encore affiché.

## Développer

```sh
go run .        # http://localhost:8080, données dans ./data
go test ./...
docker build -t ghcr.io/loorisr/suivi-stocks .
```

L'interface est dans `web/`, sans étape de build. Le décodeur de codes-barres `web/vendor/zxing` est [zxing-wasm](https://github.com/Sec-ant/zxing-wasm) 3.1.9 (licence MIT) : `reader.js` vient de `dist/iife/reader/index.js` et `zxing_reader.wasm` de `dist/reader/`. Les deux fichiers doivent être de la même version.

Chaque push lance les tests et compile l'image. Un push sur `main` publie `ghcr.io/loorisr/suivi-stocks:latest`, un tag `v1.2.3` publie `:1.2.3` et `:1.2`.
