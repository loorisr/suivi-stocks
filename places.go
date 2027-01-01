package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errPlaceTaken   = errors.New("cet emplacement existe déjà")
	errNoPlace      = errors.New("emplacement introuvable")
	errUnknownPlace = badRequest("cet emplacement n'existe plus")
)

// Place est un endroit où ranger les produits : frigo, cave… Partout ailleurs,
// l'identifiant 0 signifie « sans emplacement ».
type Place struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Transfer déplace une partie du stock, sans changer la quantité totale.
type Transfer struct {
	From     int64   `json:"from"`
	To       int64   `json:"to"`
	Quantity float64 `json:"quantity"`
}

func (s *Store) Places(ctx context.Context) ([]Place, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name FROM places ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Place{}
	for rows.Next() {
		var p Place
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// SavePlace renomme un emplacement, ou en crée un si son identifiant est 0.
func (s *Store) SavePlace(ctx context.Context, p Place) (Place, error) {
	list, err := s.Places(ctx)
	if err != nil {
		return p, err
	}
	// SQLite ne rapproche pas « É » et « é ».
	for _, other := range list {
		if other.ID != p.ID && strings.EqualFold(other.Name, p.Name) {
			return p, errPlaceTaken
		}
	}
	if p.ID == 0 {
		res, err := s.db.ExecContext(ctx, "INSERT INTO places (name) VALUES (?)", p.Name)
		if err != nil {
			return p, err
		}
		p.ID, err = res.LastInsertId()
		return p, err
	}
	res, err := s.db.ExecContext(ctx, "UPDATE places SET name = ? WHERE id = ?", p.Name, p.ID)
	if err != nil {
		return p, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return p, errors.Join(err, errNoPlace)
	}
	return p, nil
}

// DeletePlace supprime un emplacement. Ce qui s'y trouve reste en stock, sans
// emplacement.
func (s *Store) DeletePlace(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "DELETE FROM places WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, errNoPlace)
	}
	for _, query := range []string{
		"UPDATE products SET place_id = 0 WHERE place_id = ?",
		`INSERT INTO lots (product_id, place_id, expires_on, quantity)
			SELECT product_id, 0, expires_on, quantity FROM lots WHERE place_id = ?
			ON CONFLICT DO UPDATE SET quantity = round(quantity + excluded.quantity, 3)`,
		"DELETE FROM lots WHERE place_id = ?",
	} {
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Transfer range ailleurs une partie du stock, en commençant par ce qui périme
// le plus tôt. Le mouvement créé, de quantité nulle, peut être annulé.
func (s *Store) Transfer(ctx context.Context, id int64, t Transfer) (Product, int64, error) {
	var movement int64
	p, err := s.inTx(ctx, func(tx *sql.Tx) (int64, error) {
		p, err := getProduct(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		if err := checkPlaces(ctx, tx, t.To); err != nil {
			return 0, err
		}
		if p.Lots.at(t.From).total() < t.Quantity {
			return 0, errInsufficientHere
		}
		lots := p.Lots.take(t.Quantity, &t.From)
		for _, moved := range p.Lots.diff(lots) {
			lots = lots.add(t.To, moved.Expires, moved.Quantity)
		}
		if err := adoptPlace(ctx, tx, p, t.To); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE products SET updated_at = ? WHERE id = ?", time.Now().Unix(), id); err != nil {
			return 0, err
		}
		movement, err = setStock(ctx, tx, p, p.Quantity, lots, Movement{})
		return id, err
	})
	return p, movement, err
}

// adoptPlace retient le premier emplacement connu d'un produit : les entrées
// suivantes y vont par défaut.
func adoptPlace(ctx context.Context, tx *sql.Tx, p Product, place int64) error {
	if p.Place != 0 || place == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, "UPDATE products SET place_id = ? WHERE id = ?", place, p.ID)
	return err
}

func placeExists(ctx context.Context, q querier, id int64) (ok bool, err error) {
	if id == 0 {
		return true, nil
	}
	err = q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM places WHERE id = ?)", id).Scan(&ok)
	return ok, err
}

func checkPlaces(ctx context.Context, q querier, ids ...int64) error {
	for _, id := range ids {
		if ok, err := placeExists(ctx, q, id); err != nil {
			return err
		} else if !ok {
			return errUnknownPlace
		}
	}
	return nil
}

func (a *API) places(r *http.Request) (any, error) { return a.store.Places(r.Context()) }

func (a *API) createPlace(r *http.Request) (any, error) { return a.savePlace(r, 0) }

func (a *API) renamePlace(r *http.Request) (any, error) {
	id, err := placeID(r)
	if err != nil {
		return nil, err
	}
	return a.savePlace(r, id)
}

func (a *API) savePlace(r *http.Request, id int64) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Name = squeeze(in.Name)
	if in.Name == "" {
		return nil, badRequest("donnez un nom à l'emplacement")
	}
	if utf8.RuneCountInString(in.Name) > 60 {
		return nil, badRequest("emplacement trop long (60 caractères maximum)")
	}
	return a.store.SavePlace(r.Context(), Place{ID: id, Name: in.Name})
}

func (a *API) deletePlace(r *http.Request) (any, error) {
	id, err := placeID(r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, a.store.DeletePlace(r.Context(), id)
}

func (a *API) transfer(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in Transfer
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Quantity = round3(in.Quantity)
	switch {
	case in.Quantity <= 0 || in.Quantity > maxQuantity:
		return nil, errBadQuantity
	case in.From == in.To:
		return nil, badRequest("choisissez deux emplacements différents")
	}
	return moved(a.store.Transfer(r.Context(), id, in))
}

// moved ajoute au produit le mouvement à annuler en cas d'erreur.
func moved(p Product, movement int64, err error) (any, error) {
	return struct {
		Product
		Movement int64 `json:"movement"`
	}{p, movement}, err
}

func placeID(r *http.Request) (int64, error) {
	id, err := pathID(r)
	if err != nil || id <= 0 {
		return 0, errNoPlace
	}
	return id, nil
}
