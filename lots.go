package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

// Lot est la part du stock d'un produit qui périme à une date donnée. Ce qui
// n'est dans aucun lot est sans date : la somme des lots ne dépasse jamais la
// quantité en stock.
type Lot struct {
	Expires  string  `json:"expires"` // AAAA-MM-JJ
	Quantity float64 `json:"quantity"`
}

// Lots est trié par date, avec un seul lot par date.
type Lots []Lot

func (l Lots) total() float64 {
	var sum float64
	for _, lot := range l {
		sum += lot.Quantity
	}
	return round3(sum)
}

// add ajoute une quantité au lot de cette date, ou l'en retire si elle est
// négative. Un lot vide disparaît.
func (l Lots) add(expires string, quantity float64) Lots {
	out := slices.Clone(l)
	i, found := slices.BinarySearchFunc(out, expires, func(lot Lot, date string) int { return cmp.Compare(lot.Expires, date) })
	if !found {
		out = slices.Insert(out, i, Lot{Expires: expires})
	}
	out[i].Quantity = round3(out[i].Quantity + quantity)
	if out[i].Quantity <= 0 {
		out = slices.Delete(out, i, i+1)
	}
	return out
}

// take sort une quantité en commençant par ce qui périme le plus tôt. Au-delà
// des lots, on puise dans ce qui n'a pas de date.
func (l Lots) take(quantity float64) Lots {
	out := slices.Clone(l)
	for len(out) > 0 && quantity > 0 {
		used := min(quantity, out[0].Quantity)
		quantity = round3(quantity - used)
		out = out.add(out[0].Expires, -used)
	}
	return out
}

// fit ramène les lots à la quantité en stock s'ils la dépassent.
func (l Lots) fit(stock float64) Lots { return l.take(round3(l.total() - stock)) }

// scale convertit les lots quand l'unité du produit change (500 g → 0,5 kg).
func (l Lots) scale(factor float64) Lots {
	out := Lots{}
	for _, lot := range l {
		out = out.add(lot.Expires, lot.Quantity*factor)
	}
	return out
}

// diff renvoie ce qu'il faut ajouter à before pour obtenir l.
func (l Lots) diff(before Lots) Lots {
	changes := Lots{}
	for _, lot := range l {
		changes = append(changes, lot)
	}
	for _, lot := range before {
		changes = append(changes, Lot{lot.Expires, -lot.Quantity})
	}
	slices.SortFunc(changes, func(a, b Lot) int { return cmp.Compare(a.Expires, b.Expires) })
	out := Lots{}
	for _, c := range changes {
		if n := len(out); n > 0 && out[n-1].Expires == c.Expires {
			out[n-1].Quantity = round3(out[n-1].Quantity + c.Quantity)
		} else {
			out = append(out, c)
		}
	}
	return slices.DeleteFunc(out, func(c Lot) bool { return c.Quantity == 0 })
}

// normalize valide des lots saisis, les trie et réunit ceux de même date.
func (l Lots) normalize() (Lots, error) {
	out := Lots{}
	for _, lot := range l {
		if err := checkExpires(lot.Expires); err != nil {
			return nil, err
		}
		q := round3(lot.Quantity)
		if q <= 0 || q > maxQuantity {
			return nil, errBadQuantity
		}
		out = out.add(lot.Expires, q)
	}
	return out, nil
}

func checkExpires(date string) error {
	// L'année limite les fautes de frappe : « 0026 » ou « 20266 ».
	if t, err := time.Parse(time.DateOnly, date); err != nil || t.Year() < 2000 || t.Year() > 2100 {
		return badRequest("date de péremption invalide")
	}
	return nil
}

func (l Lots) encode() string {
	if len(l) == 0 {
		return "[]"
	}
	data, _ := json.Marshal(l) // des textes et des nombres finis : pas d'erreur possible
	return string(data)
}

func saveLots(ctx context.Context, tx *sql.Tx, id int64, l Lots) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM lots WHERE product_id = ?", id); err != nil {
		return err
	}
	for _, lot := range l {
		if _, err := tx.ExecContext(ctx, "INSERT INTO lots (product_id, expires_on, quantity) VALUES (?, ?, ?)",
			id, lot.Expires, lot.Quantity); err != nil {
			return err
		}
	}
	return nil
}
