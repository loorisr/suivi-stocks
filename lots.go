package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

// Lot est la part du stock d'un produit rangée au même endroit et qui périme à
// la même date. En base, la somme des lots est toujours la quantité en stock.
type Lot struct {
	Place    int64   `json:"place"`   // 0 : sans emplacement
	Expires  string  `json:"expires"` // AAAA-MM-JJ, vide si sans date
	Quantity float64 `json:"quantity"`
}

// Lots est trié par date, sans date à la fin, puis par emplacement, avec un seul
// lot par couple.
type Lots []Lot

func (l Lot) compare(other Lot) int {
	if (l.Expires == "") != (other.Expires == "") {
		return -cmp.Compare(l.Expires, other.Expires)
	}
	return cmp.Or(cmp.Compare(l.Expires, other.Expires), cmp.Compare(l.Place, other.Place))
}

// at renvoie ce qui est rangé à cet endroit.
func (l Lots) at(place int64) Lots {
	return slices.DeleteFunc(slices.Clone(l), func(lot Lot) bool { return lot.Place != place })
}

// places renvoie l'emplacement de chaque lot.
func (l Lots) places() []int64 {
	var ids []int64
	for _, lot := range l {
		ids = append(ids, lot.Place)
	}
	return ids
}

func (l Lots) total() float64 {
	var sum float64
	for _, lot := range l {
		sum += lot.Quantity
	}
	return round3(sum)
}

// add ajoute une quantité au lot de cet endroit et de cette date, ou l'en retire si elle est
// négative. Un lot vide disparaît.
func (l Lots) add(place int64, expires string, quantity float64) Lots {
	out := slices.Clone(l)
	wanted := Lot{Place: place, Expires: expires}
	i, found := slices.BinarySearchFunc(out, wanted, Lot.compare)
	if !found {
		out = slices.Insert(out, i, wanted)
	}
	out[i].Quantity = round3(out[i].Quantity + quantity)
	if out[i].Quantity <= 0 {
		out = slices.Delete(out, i, i+1)
	}
	return out
}

// take sort une quantité en commençant par ce qui périme le plus tôt, et en
// finissant par ce qui n'a pas de date. Sans emplacement donné, on prend partout.
func (l Lots) take(quantity float64, place *int64) Lots {
	out := slices.Clone(l)
	for _, lot := range l {
		if quantity <= 0 {
			break
		}
		if place != nil && lot.Place != *place {
			continue
		}
		used := min(quantity, lot.Quantity)
		quantity = round3(quantity - used)
		out = out.add(lot.Place, lot.Expires, -used)
	}
	return out
}

// fit ramène les lots à la quantité en stock : l'excédent sort comme avec take,
// ce qui manque est ajouté sans date à l'emplacement donné.
func (l Lots) fit(stock float64, place int64) Lots {
	extra := round3(l.total() - stock)
	if extra < 0 {
		return l.add(place, "", -extra)
	}
	return l.take(extra, nil)
}

// scale convertit les lots quand l'unité du produit change (500 g → 0,5 kg).
func (l Lots) scale(factor float64) Lots {
	out := Lots{}
	for _, lot := range l {
		out = out.add(lot.Place, lot.Expires, lot.Quantity*factor)
	}
	return out
}

// diff renvoie ce qu'il faut ajouter à before pour obtenir l.
func (l Lots) diff(before Lots) Lots {
	changes := slices.Clone(l)
	for _, lot := range before {
		lot.Quantity = -lot.Quantity
		changes = append(changes, lot)
	}
	slices.SortFunc(changes, Lot.compare)
	out := Lots{}
	for _, c := range changes {
		if n := len(out); n > 0 && out[n-1].compare(c) == 0 {
			out[n-1].Quantity = round3(out[n-1].Quantity + c.Quantity)
		} else {
			out = append(out, c)
		}
	}
	return slices.DeleteFunc(out, func(c Lot) bool { return c.Quantity == 0 })
}

// normalize valide des lots saisis, les trie et réunit ceux de même endroit et de même date.
func (l Lots) normalize() (Lots, error) {
	out := Lots{}
	for _, lot := range l {
		if lot.Expires != "" {
			if err := checkExpires(lot.Expires); err != nil {
				return nil, err
			}
		}
		q := round3(lot.Quantity)
		if q <= 0 || q > maxQuantity {
			return nil, errBadQuantity
		}
		out = out.add(lot.Place, lot.Expires, q)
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
		if _, err := tx.ExecContext(ctx, "INSERT INTO lots (product_id, place_id, expires_on, quantity) VALUES (?, ?, ?, ?)",
			id, lot.Place, lot.Expires, lot.Quantity); err != nil {
			return err
		}
	}
	return nil
}
