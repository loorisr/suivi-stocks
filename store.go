package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	errNotFound     = errors.New("produit introuvable")
	errInsufficient = errors.New("stock insuffisant")
	errBarcodeTaken = errors.New("ce code-barres est déjà utilisé par un autre produit")
	errNotLast      = errors.New("seul le dernier mouvement peut être annulé")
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
`}

type Product struct {
	ID        int64   `json:"id"`
	Barcode   string  `json:"barcode"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`     // nourriture ou boisson
	Category  string  `json:"category"` // texte libre, vide si non précisée
	Unit      string  `json:"unit"`
	Quantity  float64 `json:"quantity"`
	Photo     string  `json:"photo"` // URL de la photo, vide s'il n'y en a pas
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
	At         int64   `json:"at"`
}

// ProductPatch ne modifie que les champs non nil.
type ProductPatch struct {
	Barcode  *string  `json:"barcode"`
	Name     *string  `json:"name"`
	Kind     *string  `json:"kind"`
	Category *string  `json:"category"`
	Unit     *string  `json:"unit"`
	Quantity *float64 `json:"quantity"`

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
	p.net, p.net_unit, p.kcal, p.nutriscore
FROM products p LEFT JOIN photos ph ON ph.product_id = p.id `

func scanProduct(row interface{ Scan(...any) error }) (Product, error) {
	var p Product
	var hash string
	err := row.Scan(&p.ID, &p.Barcode, &p.Name, &p.Kind, &p.Category, &p.Unit, &p.Quantity, &p.UpdatedAt, &hash,
		&p.Nutrition.Net, &p.Nutrition.NetUnit, &p.Nutrition.Kcal, &p.Nutrition.Score)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errNotFound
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
		"SELECT id, delta, quantity, unit, correction, created_at FROM movements WHERE product_id = ? ORDER BY id DESC LIMIT ?", id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Movement{}
	for rows.Next() {
		var m Movement
		if err := rows.Scan(&m.ID, &m.Delta, &m.Quantity, &m.Unit, &m.Correction, &m.At); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

func (s *Store) Create(ctx context.Context, p Product) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		now := time.Now().Unix()
		res, err := tx.ExecContext(ctx,
			`INSERT INTO products (barcode, name, kind, category, unit, quantity, created_at, updated_at,
				net, net_unit, kcal, nutriscore, nutrition_checked)
			 VALUES (NULLIF(?, ''), ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?)`,
			p.Barcode, p.Name, p.Kind, p.Category, p.Unit, now, now,
			p.Nutrition.Net, p.Nutrition.NetUnit, p.Nutrition.Kcal, p.Nutrition.Score, p.Nutrition != Nutrition{})
		if err != nil {
			return 0, barcodeErr(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, err
		}
		return id, setQuantity(ctx, tx, id, p.Unit, 0, p.Quantity, false)
	})
}

func (s *Store) Update(ctx context.Context, id int64, patch ProductPatch) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		p, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		before := p.Quantity
		patch.apply(&p)
		_, err = tx.ExecContext(ctx,
			`UPDATE products SET barcode = NULLIF(?1, ''), name = ?2, kind = ?3, category = ?4, unit = ?5, updated_at = ?6,
				net = ?7, net_unit = ?8, kcal = ?9, nutriscore = ?10,
				nutrition_checked = nutrition_checked AND barcode IS NULLIF(?1, '')
			 WHERE id = ?11`,
			p.Barcode, p.Name, p.Kind, p.Category, p.Unit, time.Now().Unix(),
			p.Nutrition.Net, p.Nutrition.NetUnit, p.Nutrition.Kcal, p.Nutrition.Score, id)
		if err != nil {
			return 0, barcodeErr(err)
		}
		return id, setQuantity(ctx, tx, id, p.Unit, before, p.Quantity, true)
	})
}

// Move ajoute delta au stock (négatif pour une sortie), sans jamais passer sous zéro.
func (s *Store) Move(ctx context.Context, id int64, delta float64) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		p, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		after := round3(p.Quantity + delta)
		if after < 0 {
			return 0, errInsufficient
		}
		if after > maxQuantity {
			return 0, errBadQuantity
		}
		return id, setQuantity(ctx, tx, id, p.Unit, p.Quantity, after, false)
	})
}

// Undo efface le dernier mouvement et rétablit la quantité d'avant : une erreur
// de manipulation ne doit pas fausser les statistiques de consommation.
func (s *Store) Undo(ctx context.Context, id, movement int64) (Product, error) {
	return s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		p, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		var m Movement
		err = tx.QueryRowContext(ctx,
			"SELECT id, delta, correction FROM movements WHERE product_id = ? ORDER BY id DESC LIMIT 1", id).
			Scan(&m.ID, &m.Delta, &m.Correction)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (m.ID != movement || m.Correction)) {
			return 0, errNotLast
		}
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM movements WHERE id = ?", m.ID); err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE products SET quantity = ?, updated_at = ? WHERE id = ?",
			round3(p.Quantity-m.Delta), time.Now().Unix(), id)
		return id, err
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
	if _, err := tx.ExecContext(ctx, "DELETE FROM photos WHERE product_id = ?", id); err != nil {
		return err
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

// setQuantity enregistre la nouvelle quantité et le mouvement correspondant.
func setQuantity(ctx context.Context, tx *sql.Tx, id int64, unit string, before, after float64, correction bool) error {
	delta := round3(after - before)
	if delta == 0 {
		return nil
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, "UPDATE products SET quantity = ?, updated_at = ? WHERE id = ?", after, now, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		"INSERT INTO movements (product_id, delta, quantity, unit, correction, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		id, delta, after, unit, correction, now)
	return err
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
	if patch.Unit != nil {
		p.Unit = *patch.Unit
	}
	if patch.Quantity != nil {
		p.Quantity = *patch.Quantity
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
