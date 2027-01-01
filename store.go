package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	errNotFound         = errors.New("produit introuvable")
	errInsufficient     = errors.New("stock insuffisant")
	errInsufficientHere = errors.New("stock insuffisant à cet emplacement")
	errBarcodeTaken     = errors.New("ce code-barres est déjà utilisé par un autre produit")
	errNotLast          = errors.New("seul le dernier mouvement peut être annulé")

	errTooManyDated = badRequest("le détail par emplacement et par date dépasse la quantité en stock")
)

const schema = `
CREATE TABLE IF NOT EXISTS products (
	id         INTEGER PRIMARY KEY,
	barcode    TEXT UNIQUE,
	name       TEXT NOT NULL,
	kind       TEXT NOT NULL,
	category   TEXT NOT NULL,
	unit       TEXT NOT NULL,
	quantity   REAL NOT NULL CHECK (quantity >= 0),
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted    INTEGER NOT NULL DEFAULT 0 -- conservé pour les statistiques
);
CREATE TABLE IF NOT EXISTS movements (
	id         INTEGER PRIMARY KEY,
	product_id INTEGER NOT NULL REFERENCES products(id),
	delta      REAL NOT NULL,
	quantity   REAL NOT NULL,
	unit       TEXT NOT NULL,
	correction INTEGER NOT NULL, -- inventaire corrigé à la main : ni entrée, ni consommation
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS movements_product ON movements(product_id, id);
CREATE INDEX IF NOT EXISTS movements_date ON movements(created_at);
CREATE TABLE IF NOT EXISTS photos (
	product_id INTEGER PRIMARY KEY REFERENCES products(id),
	mime       TEXT NOT NULL,
	hash       TEXT NOT NULL,
	data       BLOB NOT NULL
);`

// migrations s'appliquent dans l'ordre après schema ; PRAGMA user_version
// retient combien l'ont déjà été.
var migrations = []string{`
ALTER TABLE products ADD COLUMN net REAL NOT NULL DEFAULT 0;
ALTER TABLE products ADD COLUMN net_unit TEXT NOT NULL DEFAULT '';
ALTER TABLE products ADD COLUMN kcal REAL;
ALTER TABLE products ADD COLUMN nutriscore TEXT NOT NULL DEFAULT '';
ALTER TABLE products ADD COLUMN nutrition_checked INTEGER NOT NULL DEFAULT 0; -- déjà cherché dans Open Food Facts
`, `
ALTER TABLE products ADD COLUMN min_quantity REAL NOT NULL DEFAULT 0; -- à racheter en dessous ; 0 : non suivi
ALTER TABLE products ADD COLUMN location TEXT NOT NULL DEFAULT '';
ALTER TABLE products ADD COLUMN nova INTEGER NOT NULL DEFAULT 0;
ALTER TABLE products ADD COLUMN greenscore TEXT NOT NULL DEFAULT '';
ALTER TABLE movements ADD COLUMN wasted INTEGER NOT NULL DEFAULT 0; -- sortie jetée, et non consommée
ALTER TABLE movements ADD COLUMN lots TEXT NOT NULL DEFAULT '[]'; -- ce que le mouvement a changé aux lots, pour l'annuler
CREATE TABLE lots (
	product_id INTEGER NOT NULL REFERENCES products(id),
	expires_on TEXT NOT NULL, -- AAAA-MM-JJ
	quantity   REAL NOT NULL CHECK (quantity > 0),
	PRIMARY KEY (product_id, expires_on)
) WITHOUT ROWID;
`, `
CREATE TABLE off_products ( -- voir SaveOff
	barcode    TEXT PRIMARY KEY,
	fetched_at INTEGER NOT NULL,
	details    TEXT NOT NULL -- objet JSON ; vide si Open Food Facts ne connaît pas ce code
);
`, `
CREATE TABLE places (
	id   INTEGER PRIMARY KEY AUTOINCREMENT, -- jamais réutilisé : l'historique peut citer un emplacement supprimé
	name TEXT NOT NULL UNIQUE COLLATE NOCASE
);
INSERT OR IGNORE INTO places (name) SELECT DISTINCT location FROM products WHERE location <> '' AND NOT deleted;
INSERT OR IGNORE INTO places (name) VALUES ('Cave'), ('Congélateur'), ('Frigo'), ('Placard');
ALTER TABLE products ADD COLUMN place_id INTEGER NOT NULL DEFAULT 0; -- où va ce qui entre ; 0 : sans emplacement
UPDATE products SET place_id = COALESCE((SELECT id FROM places WHERE name = products.location), 0);

-- Les lots portent aussi l'emplacement, et couvrent désormais tout le stock.
ALTER TABLE lots RENAME TO old_lots;
CREATE TABLE lots (
	product_id INTEGER NOT NULL REFERENCES products(id),
	place_id   INTEGER NOT NULL, -- 0 : sans emplacement
	expires_on TEXT NOT NULL,    -- AAAA-MM-JJ, vide si sans date
	quantity   REAL NOT NULL CHECK (quantity > 0),
	PRIMARY KEY (product_id, place_id, expires_on)
) WITHOUT ROWID;
INSERT INTO lots SELECT l.product_id, p.place_id, l.expires_on, l.quantity FROM old_lots l JOIN products p ON p.id = l.product_id;
INSERT INTO lots SELECT id, place_id, '', undated FROM (
	SELECT id, place_id, round(quantity - COALESCE((SELECT SUM(quantity) FROM old_lots WHERE product_id = p.id), 0), 3) AS undated
	FROM products p WHERE NOT deleted
) WHERE undated > 0;
DROP TABLE old_lots;
UPDATE movements SET lots = (
	SELECT json_group_array(json_object('place', (SELECT place_id FROM products WHERE id = movements.product_id), 'expires', expires, 'quantity', quantity))
	FROM (
		SELECT value ->> 'expires' AS expires, value ->> 'quantity' AS quantity FROM json_each(movements.lots)
		UNION ALL
		SELECT '', round(movements.delta - COALESCE((SELECT SUM(value ->> 'quantity') FROM json_each(movements.lots)), 0), 3)
	) WHERE quantity <> 0
) WHERE NOT correction;
ALTER TABLE products DROP COLUMN location;
`}

type Product struct {
	ID        int64   `json:"id"`
	Barcode   string  `json:"barcode"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`     // nourriture ou boisson
	Category  string  `json:"category"` // texte libre, vide si non précisée
	Place     int64   `json:"placeId"`  // où va ce qui entre, sauf indication contraire ; 0 si inconnu
	Unit      string  `json:"unit"`
	Quantity  float64 `json:"quantity"`
	Min       float64 `json:"minQuantity"` // à racheter en dessous ; 0 s'il n'est pas suivi
	Lots      Lots    `json:"lots"`        // tout le stock, par emplacement et date
	Photo     string  `json:"photo"`       // URL de la photo, vide s'il n'y en a pas
	UpdatedAt int64   `json:"updatedAt"`

	Nutrition Nutrition `json:"nutrition"`
}

// Movement est une ligne d'historique : une entrée (delta > 0) ou une sortie
// (delta < 0), avec la quantité restante juste après. Une correction est un
// changement de quantité fait dans la fiche.
type Movement struct {
	ID         int64   `json:"id"`
	Delta      float64 `json:"delta"`
	Quantity   float64 `json:"quantity"`
	Unit       string  `json:"unit"`
	Correction bool    `json:"correction"`
	Wasted     bool    `json:"wasted"` // jeté, et non consommé
	Lots       Lots    `json:"lots"`   // ce qui a changé ; un déplacement (delta nul) en ajoute et en retire autant
	At         int64   `json:"at"`
}

// Move est une entrée ou une sortie demandée.
type Move struct {
	Delta   float64 `json:"delta"`
	Expires string  `json:"expires"` // date de péremption de ce qui entre, facultative
	Wasted  bool    `json:"wasted"`  // sortie jetée, et non consommée
	Place   *int64  `json:"place"`   // où entrer ou prendre ; nil : l'emplacement du produit, ou n'importe où pour une sortie
}

// ProductPatch ne modifie que les champs non nil.
type ProductPatch struct {
	Barcode  *string  `json:"barcode"`
	Name     *string  `json:"name"`
	Kind     *string  `json:"kind"`
	Category *string  `json:"category"`
	Place    *int64   `json:"placeId"`
	Unit     *string  `json:"unit"`
	Quantity *float64 `json:"quantity"`
	Min      *float64 `json:"minQuantity"`

	Lots      *Lots      `json:"lots"`      // remplacés en bloc
	Nutrition *Nutrition `json:"nutrition"` // remplacée en bloc
}

type Store struct{ db *sql.DB }

func openStore(path string) (*Store, error) {
	// temp_store=MEMORY : l'image scratch n'a pas de répertoire /tmp.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=temp_store(MEMORY)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// Une seule connexion : les écritures sont sérialisées, pas de SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("ouverture de la base %s : %w", path, err)
	}
	return &Store{db}, nil
}

func migrate(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	var done int
	if err := db.QueryRow("PRAGMA user_version").Scan(&done); err != nil {
		return err
	}
	for i := done; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		_, err = tx.Exec(migrations[i] + fmt.Sprintf("PRAGMA user_version = %d;", i+1))
		if err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// querier est satisfait par *sql.DB et *sql.Tx.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

const selectProduct = `
SELECT p.id, COALESCE(p.barcode, ''), p.name, p.kind, p.category, p.unit, p.quantity, p.updated_at, COALESCE(ph.hash, ''),
	p.net, p.net_unit, p.kcal, p.nutriscore, p.nova, p.greenscore, p.place_id, p.min_quantity,
	(SELECT json_group_array(json_object('place', place_id, 'expires', expires_on, 'quantity', quantity) ORDER BY expires_on = '', expires_on, place_id) FROM lots WHERE product_id = p.id)
FROM products p LEFT JOIN photos ph ON ph.product_id = p.id `

func scanProduct(row interface{ Scan(...any) error }) (Product, error) {
	var p Product
	var hash string
	var lots []byte
	err := row.Scan(&p.ID, &p.Barcode, &p.Name, &p.Kind, &p.Category, &p.Unit, &p.Quantity, &p.UpdatedAt, &hash,
		&p.Nutrition.Net, &p.Nutrition.NetUnit, &p.Nutrition.Kcal, &p.Nutrition.Score, &p.Nutrition.Nova, &p.Nutrition.Green,
		&p.Place, &p.Min, &lots)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errNotFound
	}
	if err == nil {
		err = json.Unmarshal(lots, &p.Lots)
	}
	if hash != "" {
		// Le hash change avec le contenu : l'URL peut être mise en cache sans limite.
		p.Photo = fmt.Sprintf("/api/products/%d/photo?v=%s", p.ID, hash)
	}
	return p, err
}

func getProduct(ctx context.Context, q querier, id int64) (Product, error) {
	return scanProduct(q.QueryRowContext(ctx, selectProduct+"WHERE p.id = ? AND NOT p.deleted", id))
}

func (s *Store) ByBarcode(ctx context.Context, code string) (Product, error) {
	return scanProduct(s.db.QueryRowContext(ctx, selectProduct+"WHERE p.barcode = ?", code))
}

func (s *Store) List(ctx context.Context) ([]Product, error) {
	rows, err := s.db.QueryContext(ctx, selectProduct+"WHERE NOT p.deleted ORDER BY p.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Product{}
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *Store) Movements(ctx context.Context, id int64, limit int) ([]Movement, error) {
	if _, err := getProduct(ctx, s.db, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, delta, quantity, unit, correction, wasted, lots, created_at FROM movements WHERE product_id = ? ORDER BY id DESC LIMIT ?", id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Movement{}
	for rows.Next() {
		var m Movement
		var lots []byte
		if err := rows.Scan(&m.ID, &m.Delta, &m.Quantity, &m.Unit, &m.Correction, &m.Wasted, &lots, &m.At); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(lots, &m.Lots); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

func (s *Store) Create(ctx context.Context, p Product) (Product, error) {
	if p.Lots.total() > p.Quantity {
		return Product{}, errTooManyDated
	}
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		if err := checkPlaces(ctx, tx, append(p.Lots.places(), p.Place)...); err != nil {
			return 0, err
		}
		checked := 0
		if p.Nutrition != (Nutrition{}) {
			checked = nutritionLevel
		}
		now := time.Now().Unix()
		res, err := tx.ExecContext(ctx,
			`INSERT INTO products (barcode, name, kind, category, place_id, unit, quantity, min_quantity, created_at, updated_at,
				net, net_unit, kcal, nutriscore, nova, greenscore, nutrition_checked)
			 VALUES (NULLIF(?, ''), ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Barcode, p.Name, p.Kind, p.Category, p.Place, p.Unit, p.Min, now, now,
			p.Nutrition.Net, p.Nutrition.NetUnit, p.Nutrition.Kcal, p.Nutrition.Score, p.Nutrition.Nova, p.Nutrition.Green, checked)
		if err != nil {
			return 0, barcodeErr(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, err
		}
		_, err = setStock(ctx, tx, Product{ID: id, Unit: p.Unit}, p.Quantity, p.Lots.fit(p.Quantity, p.Place), Movement{})
		return id, err
	})
}

func (s *Store) Update(ctx context.Context, id int64, patch ProductPatch) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		before, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		p := before
		patch.apply(&p)
		if patch.Place != nil || patch.Lots != nil {
			if err := checkPlaces(ctx, tx, append(p.Lots.places(), p.Place)...); err != nil {
				return 0, err
			}
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE products SET barcode = NULLIF(?1, ''), name = ?2, kind = ?3, category = ?4, unit = ?5, updated_at = ?6,
				net = ?7, net_unit = ?8, kcal = ?9, nutriscore = ?10, nova = ?11, greenscore = ?12, place_id = ?13, min_quantity = ?14,
				nutrition_checked = CASE WHEN barcode IS NULLIF(?1, '') THEN nutrition_checked ELSE 0 END
			 WHERE id = ?15`,
			p.Barcode, p.Name, p.Kind, p.Category, p.Unit, time.Now().Unix(),
			p.Nutrition.Net, p.Nutrition.NetUnit, p.Nutrition.Kcal, p.Nutrition.Score, p.Nutrition.Nova, p.Nutrition.Green,
			p.Place, p.Min, id)
		if err != nil {
			return 0, barcodeErr(err)
		}
		switch {
		case patch.Lots != nil:
			if p.Lots.total() > p.Quantity {
				return 0, errTooManyDated
			}
		case p.Unit != before.Unit && before.Quantity > 0:
			p.Lots = p.Lots.scale(p.Quantity / before.Quantity)
		}
		before.Unit = p.Unit
		_, err = setStock(ctx, tx, before, p.Quantity, p.Lots.fit(p.Quantity, p.Place), Movement{Correction: true})
		return id, err
	})
}

// Move ajoute au stock, ou en retire si Delta est négatif, sans jamais passer
// sous zéro. Le mouvement créé est renvoyé pour pouvoir être annulé.
func (s *Store) Move(ctx context.Context, id int64, m Move) (Product, int64, error) {
	var movement int64
	p, err := s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		p, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		after := round3(p.Quantity + m.Delta)
		if after < 0 {
			return 0, errInsufficient
		}
		if after > maxQuantity {
			return 0, errBadQuantity
		}
		lots := p.Lots
		if m.Delta < 0 {
			if m.Place != nil && lots.at(*m.Place).total() < -m.Delta {
				return 0, errInsufficientHere
			}
			lots = lots.take(-m.Delta, m.Place)
		} else {
			place := p.Place
			if m.Place != nil {
				place = *m.Place
			}
			if err := checkPlaces(ctx, tx, place); err != nil {
				return 0, err
			}
			if err := adoptPlace(ctx, tx, p, place); err != nil {
				return 0, err
			}
			lots = lots.add(place, m.Expires, m.Delta)
		}
		movement, err = setStock(ctx, tx, p, after, lots, Movement{Wasted: m.Wasted})
		return id, err
	})
	return p, movement, err
}

// Undo efface le dernier mouvement et rétablit la quantité et les dates
// d'avant : une erreur de manipulation ne doit pas fausser les statistiques.
func (s *Store) Undo(ctx context.Context, id, movement int64) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		p, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		var m Movement
		var data []byte
		err = tx.QueryRowContext(ctx,
			"SELECT id, delta, correction, lots FROM movements WHERE product_id = ? ORDER BY id DESC LIMIT 1", id).
			Scan(&m.ID, &m.Delta, &m.Correction, &data)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (m.ID != movement || m.Correction)) {
			return 0, errNotLast
		}
		if err != nil {
			return 0, err
		}
		var changes Lots
		if err := json.Unmarshal(data, &changes); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM movements WHERE id = ?", m.ID); err != nil {
			return 0, err
		}
		quantity := round3(p.Quantity - m.Delta)
		if _, err := tx.ExecContext(ctx, "UPDATE products SET quantity = ?, updated_at = ? WHERE id = ?",
			quantity, time.Now().Unix(), id); err != nil {
			return 0, err
		}
		// Les lots ont pu être corrigés depuis dans la fiche : add et fit évitent
		// alors un lot négatif, ou un total différent du stock.
		for _, c := range changes {
			ok, err := placeExists(ctx, tx, c.Place)
			if err != nil {
				return 0, err
			}
			if !ok {
				c.Place = 0 // supprimé depuis, voir DeletePlace
			}
			p.Lots = p.Lots.add(c.Place, c.Expires, -c.Quantity)
		}
		return id, saveLots(ctx, tx, id, p.Lots.fit(quantity, p.Place))
	})
}

// Delete retire le produit des stocks et libère son code-barres. Ses mouvements
// passés restent comptés dans les statistiques.
func (s *Store) Delete(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := getProduct(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE products SET deleted = 1, barcode = NULL, updated_at = ? WHERE id = ?", time.Now().Unix(), id); err != nil {
		return err
	}
	for _, table := range []string{"photos", "lots"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE product_id = ?", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) SetPhoto(ctx context.Context, id int64, mime string, data []byte) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		if _, err := getProduct(ctx, tx, id); err != nil {
			return 0, err
		}
		sum := sha256.Sum256(data)
		_, err := tx.ExecContext(ctx,
			"INSERT OR REPLACE INTO photos (product_id, mime, hash, data) VALUES (?, ?, ?, ?)",
			id, mime, hex.EncodeToString(sum[:8]), data)
		return id, err
	})
}

func (s *Store) DeletePhoto(ctx context.Context, id int64) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		_, err := tx.ExecContext(ctx, "DELETE FROM photos WHERE product_id = ?", id)
		return id, err
	})
}

func (s *Store) Photo(ctx context.Context, id int64) (mime string, data []byte, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT mime, data FROM photos WHERE product_id = ?", id).Scan(&mime, &data)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return mime, data, err
}

// inTx exécute fn dans une transaction et renvoie le produit tel qu'il est
// après modification.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) (int64, error)) (Product, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Product{}, err
	}
	defer tx.Rollback()
	id, err := fn(tx)
	if err != nil {
		return Product{}, err
	}
	p, err := getProduct(ctx, tx, id)
	if err != nil {
		return Product{}, err
	}
	return p, tx.Commit()
}

// setStock enregistre la quantité et les lots d'un produit, et le mouvement qui
// y mène, dont kind donne la nature. Il renvoie l'identifiant du mouvement, ou 0
// s'il n'y a rien à retenir : stock inchangé, ou lots corrigés à quantité égale.
func setStock(ctx context.Context, tx *sql.Tx, before Product, quantity float64, lots Lots, kind Movement) (int64, error) {
	changes := lots.diff(before.Lots)
	if len(changes) > 0 {
		if err := saveLots(ctx, tx, before.ID, lots); err != nil {
			return 0, err
		}
	}
	delta := round3(quantity - before.Quantity)
	if delta == 0 && (kind.Correction || len(changes) == 0) {
		return 0, nil
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, "UPDATE products SET quantity = ?, updated_at = ? WHERE id = ?", quantity, now, before.ID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		"INSERT INTO movements (product_id, delta, quantity, unit, correction, wasted, lots, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		before.ID, delta, quantity, before.Unit, kind.Correction, kind.Wasted, changes.encode(), now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (patch ProductPatch) apply(p *Product) {
	if patch.Barcode != nil {
		p.Barcode = *patch.Barcode
	}
	if patch.Name != nil {
		p.Name = *patch.Name
	}
	if patch.Kind != nil {
		p.Kind = *patch.Kind
	}
	if patch.Category != nil {
		p.Category = *patch.Category
	}
	if patch.Place != nil {
		p.Place = *patch.Place
	}
	if patch.Unit != nil {
		p.Unit = *patch.Unit
	}
	if patch.Quantity != nil {
		p.Quantity = *patch.Quantity
	}
	if patch.Min != nil {
		p.Min = *patch.Min
	}
	if patch.Lots != nil {
		p.Lots = *patch.Lots
	}
	if patch.Nutrition != nil {
		p.Nutrition = *patch.Nutrition
	}
}

func barcodeErr(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return errBarcodeTaken
	}
	return err
}

// round3 évite les 0,30000000000000004 : trois décimales suffisent (1 g en kg).
func round3(f float64) float64 { return math.Round(f*1000) / 1000 }
