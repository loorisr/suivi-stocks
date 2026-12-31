package main

import (
	"context"
	"log"
	"math"
	"strconv"
	"strings"
	"time"
)

// Nutrition regroupe ce qui permet de convertir un article en poids et en
// calories. Chaque valeur peut manquer.
type Nutrition struct {
	Net     float64  `json:"net"`     // contenu d'une unité ; 0 s'il est inconnu
	NetUnit string   `json:"netUnit"` // g, kg, cl ou L
	Kcal    *float64 `json:"kcal"`    // pour 100 g ou 100 ml ; nil si inconnu (0 pour de l'eau)
	Score   string   `json:"score"`   // Nutri-Score, de a à e, ou vide
	Nova    int      `json:"nova"`    // degré de transformation, de 1 à 4 ; 0 s'il est inconnu
	Green   string   `json:"green"`   // Green-Score, de a-plus à f, ou vide
}

const (
	maxKcal = 900 // pour 100 g : de la matière grasse pure

	// nutritionLevel est noté dans nutrition_checked après une recherche. Le
	// niveau 1 date d'avant NOVA et le Green-Score : seuls eux sont alors cherchés.
	nutritionLevel = 2

	// Open Food Facts accepte 15 lectures par minute : on en laisse pour les scans.
	nutritionPause = 10 * time.Second
	nutritionRetry = time.Hour
)

func (n *Nutrition) normalize() error {
	n.Net = round3(n.Net)
	if n.Net < 0 || n.Net > maxQuantity {
		return badRequest("contenu d'une unité invalide")
	}
	if n.Net == 0 {
		n.NetUnit = ""
	} else if _, ok := units[n.NetUnit]; !ok || n.NetUnit == "" {
		return badRequest("unité de contenu inconnue")
	}
	if n.Kcal != nil {
		kcal := round3(*n.Kcal)
		if kcal < 0 || kcal > maxKcal {
			return badRequest("calories invalides (de 0 à 900 kcal pour 100 g)")
		}
		n.Kcal = &kcal
	}
	n.Score = strings.ToLower(n.Score)
	if n.Score != "" && !isScore(n.Score) {
		return badRequest("Nutri-Score inconnu (de A à E)")
	}
	if n.Nova < 0 || n.Nova > 4 {
		return badRequest("groupe NOVA inconnu (de 1 à 4)")
	}
	n.Green = strings.ToLower(n.Green)
	if n.Green != "" && !isGreenScore(n.Green) {
		return badRequest("Green-Score inconnu (de A+ à F)")
	}
	return nil
}

func isScore(s string) bool { return len(s) == 1 && s[0] >= 'a' && s[0] <= 'e' }

func isGreenScore(s string) bool { return s == "a-plus" || s == "f" || isScore(s) }

// addProduct ajoute une quantité d'un article telle qu'elle est comptée, plus,
// quand on les connaît, son poids (ou son volume) et ses calories ("kcal").
func (a amounts) addProduct(quantity float64, unit string, n Nutrition) {
	a.add(quantity, unit)
	if unit == "" {
		if n.Net == 0 {
			return
		}
		quantity, unit = quantity*n.Net, n.NetUnit
		a.add(quantity, unit)
	}
	if n.Kcal != nil {
		// 1 kg ou 1 L vaut dix fois 100 g ou 100 ml.
		a["kcal"] = round3(a["kcal"] + quantity*units[unit].factor*10**n.Kcal)
	}
}

// nutrition reprend les valeurs d'Open Food Facts. La base est collaborative :
// une valeur absente ou absurde est ignorée. Les nombres y sont parfois du texte.
func (p *offProduct) nutrition() Nutrition {
	var n Nutrition
	nutriments, _ := p.Nutriments.(map[string]any)
	unit := p.QuantityUnit
	if q, ok := toFloat(p.NetQuantity); ok && round3(q/1000) > 0 && q <= 100_000 {
		switch large := q >= 1000; {
		case unit == "g" && large:
			n.Net, n.NetUnit = round3(q/1000), "kg"
		case unit == "g":
			n.Net, n.NetUnit = round3(q), "g"
		case unit == "ml" && large:
			n.Net, n.NetUnit = round3(q/1000), "L"
		case unit == "ml":
			n.Net, n.NetUnit = round3(q/10), "cl"
		}
	}
	kcal, ok := toFloat(nutriments["energy-kcal_100g"])
	if !ok {
		if kcal, ok = toFloat(nutriments["energy_100g"]); ok { // en kJ
			kcal = math.Round(kcal / 4.184)
		}
	}
	if ok && kcal >= 0 && kcal <= maxKcal {
		kcal = round3(kcal)
		n.Kcal = &kcal
	}
	if isScore(p.Score) { // sinon « unknown » ou « not-applicable »
		n.Score = p.Score
	}
	if nova, ok := toFloat(p.Nova); ok && nova >= 1 && nova <= 4 {
		n.Nova = int(nova)
	}
	if isGreenScore(p.Green) {
		n.Green = p.Green
	}
	return n
}

func toFloat(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(v, 64)
		return f, err == nil
	}
	return 0, false
}

// watchNutrition complète en arrière-plan les articles qui ont un code-barres
// mais n'ont pas encore été cherchés : ceux créés avant l'ajout de ces valeurs,
// ou dont le code-barres vient d'être saisi à la main.
func (a *API) watchNutrition(ctx context.Context) {
	for {
		a.fillNutrition(ctx, nutritionPause)
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-time.After(nutritionRetry):
		}
	}
}

func (a *API) fillNutrition(ctx context.Context, pause time.Duration) {
	todo, err := a.store.Unchecked(ctx)
	if err != nil && ctx.Err() == nil {
		log.Printf("valeurs nutritionnelles : %v", err)
	}
	failures := 0
	for i, p := range todo {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
		}
		n, err := a.lookup.Nutrition(ctx, p.Barcode)
		if err == nil {
			err = a.store.FillNutrition(ctx, p.ID, p.Barcode, n)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("valeurs nutritionnelles de %s : %v", p.Barcode, err)
			if failures++; failures == 3 {
				return // panne ou limite atteinte : on réessaiera plus tard
			}
		}
	}
}

// wakeNutrition signale qu'un code-barres a pu être ajouté.
func (a *API) wakeNutrition() {
	select {
	case a.wake <- struct{}{}:
	default: // déjà signalé, ou recherche désactivée
	}
}

// Unchecked liste les articles à chercher (seuls ID et Barcode sont remplis).
func (s *Store) Unchecked(ctx context.Context) ([]Product, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, barcode FROM products WHERE nutrition_checked < ? AND NOT deleted AND barcode IS NOT NULL ORDER BY id", nutritionLevel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Product
	for rows.Next() {
		var p Product
		if err := rows.Scan(&p.ID, &p.Barcode); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// FillNutrition remplit seulement ce qui manque : une valeur saisie à la main
// l'emporte, et une valeur effacée après une première recherche ne revient pas.
// Rien n'est fait si le code-barres a changé entre-temps.
func (s *Store) FillNutrition(ctx context.Context, id int64, barcode string, n Nutrition) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE products SET
	net        = CASE WHEN nutrition_checked = 0 AND net = 0 THEN ? ELSE net END,
	net_unit   = CASE WHEN nutrition_checked = 0 AND net = 0 THEN ? ELSE net_unit END,
	kcal       = CASE WHEN nutrition_checked = 0 AND kcal IS NULL THEN ? ELSE kcal END,
	nutriscore = CASE WHEN nutrition_checked = 0 AND nutriscore = '' THEN ? ELSE nutriscore END,
	nova       = CASE WHEN nova = 0 THEN ? ELSE nova END,
	greenscore = CASE WHEN greenscore = '' THEN ? ELSE greenscore END,
	nutrition_checked = ?
WHERE id = ? AND barcode = ?`, n.Net, n.NetUnit, n.Kcal, n.Score, n.Nova, n.Green, nutritionLevel, id, barcode)
	return err
}
