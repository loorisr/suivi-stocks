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

// amounts cumule des quantités par unité de base ("", "kg" ou "L"), et des
// calories sous la clé "kcal" (voir addProduct).
type amounts map[string]float64

func (a amounts) add(quantity float64, unit string) {
	u := units[unit]
	a[u.base] = round3(a[u.base] + quantity*u.factor)
}

type Stats struct {
	Stock      []StockStat   `json:"stock"`
	Buckets    []Bucket      `json:"buckets"`
	Categories []CategoryOut `json:"categories"`
	Products   []ProductOut  `json:"products"` // les plus consommés
	Wasted     []ProductOut  `json:"wasted"`   // les plus jetés
	NutriScore ScoreStat     `json:"nutriScore"`
	GreenScore ScoreStat     `json:"greenScore"`
	Days       float64       `json:"days"` // durée réellement observée, pour les moyennes
}

// StockStat décrit le contenu actuel d'une catégorie.
type StockStat struct {
	Kind       string  `json:"kind"`
	Category   string  `json:"category"`
	Products   int     `json:"products"` // produits en stock
	Empty      int     `json:"empty"`    // produits épuisés
	Quantities amounts `json:"quantities"`

	Totals   amounts `json:"totals"`   // avec le poids des articles comptés à l'unité, et les calories
	NoWeight int     `json:"noWeight"` // produits en stock dont le poids est inconnu
	NoKcal   int     `json:"noKcal"`   // et dont les calories sont inconnues
}

// Bucket cumule les mouvements d'un jour, d'une semaine ou d'un mois.
type Bucket struct {
	Start  string  `json:"start"` // AAAA-MM-JJ
	In     amounts `json:"in"`
	Out    amounts `json:"out"`    // consommé
	Wasted amounts `json:"wasted"` // jeté : n'est pas dans Out
}

type CategoryOut struct {
	Kind     string  `json:"kind"`
	Category string  `json:"category"`
	Out      amounts `json:"out"`
}

// ScoreStat répartit les articles selon leur note ; "" regroupe ceux sans note.
type ScoreStat struct {
	Stock map[string]int     `json:"stock"` // produits en stock
	Out   map[string]amounts `json:"out"`   // consommé sur la période
}

func (s ScoreStat) addOut(score string, quantity float64, unit string, n Nutrition) {
	if s.Out[score] == nil {
		s.Out[score] = amounts{}
	}
	s.Out[score].addProduct(quantity, unit, n)
}

type ProductOut struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Unit     string   `json:"unit"` // unité de base, ou kcal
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
		nutrition  Nutrition
	}
	products := map[int64]product{}
	stock := map[category]*StockStat{}
	nutri := ScoreStat{map[string]int{}, map[string]amounts{}}
	green := ScoreStat{map[string]int{}, map[string]amounts{}}

	rows, err := s.db.QueryContext(ctx, `SELECT id, name, kind, category, unit, quantity, created_at, deleted,
		net, net_unit, kcal, nutriscore, greenscore FROM products`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, created int64
		var p product
		if err := rows.Scan(&id, &p.name, &p.category.kind, &p.category.name, &p.unit, &p.quantity, &created, &p.deleted,
			&p.nutrition.Net, &p.nutrition.NetUnit, &p.nutrition.Kcal, &p.nutrition.Score, &p.nutrition.Green); err != nil {
			return nil, err
		}
		p.created = time.Unix(created, 0)
		products[id] = p
		if p.deleted {
			continue
		}
		st := stock[p.category]
		if st == nil {
			st = &StockStat{Kind: p.category.kind, Category: p.category.name, Quantities: amounts{}, Totals: amounts{}}
			stock[p.category] = st
		}
		if p.quantity == 0 {
			st.Empty++
			continue
		}
		st.Products++
		nutri.Stock[p.nutrition.Score]++
		green.Stock[p.nutrition.Green]++
		st.Quantities.add(p.quantity, p.unit)
		st.Totals.addProduct(p.quantity, p.unit, p.nutrition)
		noWeight := p.unit == "" && p.nutrition.Net == 0
		if noWeight {
			st.NoWeight++
		}
		if noWeight || p.nutrition.Kcal == nil {
			st.NoKcal++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &Stats{Stock: []StockStat{}, Categories: []CategoryOut{}, NutriScore: nutri, GreenScore: green}
	for _, t := range starts {
		res.Buckets = append(res.Buckets, Bucket{Start: t.Format(time.DateOnly), In: amounts{}, Out: amounts{}, Wasted: amounts{}})
	}
	for _, st := range stock {
		res.Stock = append(res.Stock, *st)
	}
	slices.SortFunc(res.Stock, func(a, b StockStat) int {
		return cmp.Or(b.Products-a.Products, cmp.Compare(a.Category, b.Category), cmp.Compare(a.Kind, b.Kind))
	})

	byCategory := map[category]amounts{}
	byProduct := map[int64]amounts{}
	wasted := map[int64]amounts{}

	rows, err = s.db.QueryContext(ctx,
		"SELECT product_id, delta, unit, wasted, created_at FROM movements WHERE NOT correction AND delta <> 0 AND created_at >= ?", starts[0].Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, at int64
		var delta float64
		var unit string
		var thrown bool
		if err := rows.Scan(&id, &delta, &unit, &thrown, &at); err != nil {
			return nil, err
		}
		i, found := slices.BinarySearchFunc(starts, time.Unix(at, 0), time.Time.Compare)
		if !found {
			i--
		}
		p := products[id]
		if delta > 0 {
			res.Buckets[i].In.addProduct(delta, unit, p.nutrition)
			continue
		}
		if thrown {
			res.Buckets[i].Wasted.addProduct(-delta, unit, p.nutrition)
			if wasted[id] == nil {
				wasted[id] = amounts{}
			}
			wasted[id].addProduct(-delta, unit, p.nutrition)
			continue
		}
		res.Buckets[i].Out.addProduct(-delta, unit, p.nutrition)
		nutri.addOut(p.nutrition.Score, -delta, unit, p.nutrition)
		green.addOut(p.nutrition.Green, -delta, unit, p.nutrition)
		c := p.category
		if byCategory[c] == nil {
			byCategory[c] = amounts{}
		}
		byCategory[c].addProduct(-delta, unit, p.nutrition)
		if byProduct[id] == nil {
			byProduct[id] = amounts{}
		}
		byProduct[id].addProduct(-delta, unit, p.nutrition)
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
	// rank donne les dix premiers produits de chaque unité.
	rank := func(byProduct map[int64]amounts) []ProductOut {
		list := []ProductOut{}
		for id, outs := range byProduct {
			p := products[id]
			stock := amounts{}
			stock.addProduct(p.quantity, p.unit, p.nutrition)
			for base, out := range outs {
				if out == 0 { // de l'eau n'a pas sa place parmi les calories
					continue
				}
				po := ProductOut{ID: id, Name: p.name, Unit: base, Out: out}
				if left, ok := stock[base]; ok && !p.deleted {
					po.Stock = &left
					if days := observed(p.created); days >= minDaysObserved {
						daysLeft := left / (out / days)
						po.DaysLeft = &daysLeft
					}
				}
				list = append(list, po)
			}
		}
		slices.SortFunc(list, func(a, b ProductOut) int {
			return cmp.Or(cmp.Compare(b.Out, a.Out), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		seen := map[string]int{}
		return slices.DeleteFunc(list, func(p ProductOut) bool {
			seen[p.Unit]++
			return seen[p.Unit] > topProducts
		})
	}
	res.Products, res.Wasted = rank(byProduct), rank(wasted)

	var first *int64
	if err := s.db.QueryRowContext(ctx, "SELECT MIN(created_at) FROM movements").Scan(&first); err != nil {
		return nil, err
	}
	if first != nil {
		res.Days = observed(time.Unix(*first, 0))
	}
	return res, nil
}
