package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"
	_ "time/tzdata" // fuseaux horaires : absents de l'image scratch
)

// units associe chaque unité à celle dans laquelle on l'additionne : des
// grammes et des kilos se cumulent, des kilos et des litres non.
var units = map[string]struct {
	base   string
	factor float64
}{
	"":   {"", 1},
	"kg": {"kg", 1},
	"g":  {"kg", 0.001},
	"L":  {"L", 1},
	"cl": {"L", 0.01},
}

// amounts cumule des quantités par unité de base ("", "kg" ou "L").
type amounts map[string]float64

func (a amounts) add(quantity float64, unit string) {
	u := units[unit]
	a[u.base] = round3(a[u.base] + quantity*u.factor)
}

type Stats struct {
	Stock      []StockStat   `json:"stock"`
	Buckets    []Bucket      `json:"buckets"`
	Categories []CategoryOut `json:"categories"`
	Products   []ProductOut  `json:"products"`
	Days       float64       `json:"days"` // durée réellement observée, pour les moyennes
}

// StockStat décrit le contenu actuel d'une catégorie.
type StockStat struct {
	Kind       string  `json:"kind"`
	Category   string  `json:"category"`
	Products   int     `json:"products"` // produits en stock
	Empty      int     `json:"empty"`    // produits épuisés
	Quantities amounts `json:"quantities"`
}

// Bucket cumule les entrées et sorties d'un jour, d'une semaine ou d'un mois.
type Bucket struct {
	Start string  `json:"start"` // AAAA-MM-JJ
	In    amounts `json:"in"`
	Out   amounts `json:"out"`
}

type CategoryOut struct {
	Kind     string  `json:"kind"`
	Category string  `json:"category"`
	Out      amounts `json:"out"`
}

type ProductOut struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Unit     string   `json:"unit"` // unité de base
	Out      float64  `json:"out"`
	Stock    *float64 `json:"stock"`    // nil si le produit a été supprimé
	DaysLeft *float64 `json:"daysLeft"` // nil s'il est trop tôt pour estimer
}

const (
	topProducts     = 10
	minDaysObserved = 7 // en dessous, un rythme de consommation ne veut rien dire
)

func (a *API) stats(r *http.Request) (any, error) {
	loc, err := time.LoadLocation(r.FormValue("tz"))
	if err != nil {
		return nil, badRequest("fuseau horaire inconnu")
	}
	now := time.Now()
	starts := bucketStarts(r.FormValue("period"), now.In(loc))
	if starts == nil {
		return nil, badRequest("période inconnue")
	}
	return a.store.Stats(r.Context(), starts, now)
}

// bucketStarts renvoie le début de chaque tranche, de la plus ancienne à celle
// en cours : 30 jours, 13 semaines (du lundi) ou 12 mois.
func bucketStarts(period string, now time.Time) []time.Time {
	y, m, d := now.Date()
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, now.Location()) }
	var starts []time.Time
	switch period {
	case "30d":
		for i := 29; i >= 0; i-- {
			starts = append(starts, day(y, m, d-i))
		}
	case "13w":
		monday := d - (int(now.Weekday())+6)%7
		for i := 12; i >= 0; i-- {
			starts = append(starts, day(y, m, monday-7*i))
		}
	case "12m":
		for i := 11; i >= 0; i-- {
			starts = append(starts, day(y, m-time.Month(i), 1))
		}
	}
	return starts
}

func (s *Store) Stats(ctx context.Context, starts []time.Time, now time.Time) (*Stats, error) {
	type category struct{ kind, name string }
	type product struct {
		name, unit string
		quantity   float64
		created    time.Time
		deleted    bool
		category   category
	}
	products := map[int64]product{}
	stock := map[category]*StockStat{}

	rows, err := s.db.QueryContext(ctx, "SELECT id, name, kind, category, unit, quantity, created_at, deleted FROM products")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, created int64
		var p product
		if err := rows.Scan(&id, &p.name, &p.category.kind, &p.category.name, &p.unit, &p.quantity, &created, &p.deleted); err != nil {
			return nil, err
		}
		p.created = time.Unix(created, 0)
		products[id] = p
		if p.deleted {
			continue
		}
		st := stock[p.category]
		if st == nil {
			st = &StockStat{Kind: p.category.kind, Category: p.category.name, Quantities: amounts{}}
			stock[p.category] = st
		}
		if p.quantity == 0 {
			st.Empty++
			continue
		}
		st.Products++
		st.Quantities.add(p.quantity, p.unit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &Stats{Stock: []StockStat{}, Categories: []CategoryOut{}, Products: []ProductOut{}}
	for _, t := range starts {
		res.Buckets = append(res.Buckets, Bucket{Start: t.Format(time.DateOnly), In: amounts{}, Out: amounts{}})
	}
	for _, st := range stock {
		res.Stock = append(res.Stock, *st)
	}
	slices.SortFunc(res.Stock, func(a, b StockStat) int {
		return cmp.Or(b.Products-a.Products, cmp.Compare(a.Category, b.Category), cmp.Compare(a.Kind, b.Kind))
	})

	type productUnit struct {
		id   int64
		base string
	}
	byCategory := map[category]amounts{}
	byProduct := map[productUnit]float64{}

	rows, err = s.db.QueryContext(ctx,
		"SELECT product_id, delta, unit, created_at FROM movements WHERE NOT correction AND created_at >= ?", starts[0].Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, at int64
		var delta float64
		var unit string
		if err := rows.Scan(&id, &delta, &unit, &at); err != nil {
			return nil, err
		}
		i, found := slices.BinarySearchFunc(starts, time.Unix(at, 0), time.Time.Compare)
		if !found {
			i--
		}
		if delta > 0 {
			res.Buckets[i].In.add(delta, unit)
			continue
		}
		res.Buckets[i].Out.add(-delta, unit)
		c := products[id].category
		if byCategory[c] == nil {
			byCategory[c] = amounts{}
		}
		byCategory[c].add(-delta, unit)
		u := units[unit]
		byProduct[productUnit{id, u.base}] += -delta * u.factor
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for c, out := range byCategory {
		res.Categories = append(res.Categories, CategoryOut{c.kind, c.name, out})
	}
	slices.SortFunc(res.Categories, func(a, b CategoryOut) int {
		return cmp.Or(cmp.Compare(a.Category, b.Category), cmp.Compare(a.Kind, b.Kind))
	})

	// observed : jours écoulés depuis le début de la période, ou depuis t si c'est plus récent.
	observed := func(t time.Time) float64 {
		if t.Before(starts[0]) {
			t = starts[0]
		}
		return now.Sub(t).Hours() / 24
	}
	for key, out := range byProduct {
		p := products[key.id]
		po := ProductOut{ID: key.id, Name: p.name, Unit: key.base, Out: round3(out)}
		if u := units[p.unit]; !p.deleted && u.base == key.base {
			left := round3(p.quantity * u.factor)
			po.Stock = &left
			if days := observed(p.created); days >= minDaysObserved {
				daysLeft := left / (out / days)
				po.DaysLeft = &daysLeft
			}
		}
		res.Products = append(res.Products, po)
	}
	slices.SortFunc(res.Products, func(a, b ProductOut) int {
		return cmp.Or(cmp.Compare(b.Out, a.Out), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	// Les dix premiers de chaque unité.
	seen := map[string]int{}
	res.Products = slices.DeleteFunc(res.Products, func(p ProductOut) bool {
		seen[p.Unit]++
		return seen[p.Unit] > topProducts
	})

	var first *int64
	if err := s.db.QueryRowContext(ctx, "SELECT MIN(created_at) FROM movements").Scan(&first); err != nil {
		return nil, err
	}
	if first != nil {
		res.Days = observed(time.Unix(*first, 0))
	}
	return res, nil
}
