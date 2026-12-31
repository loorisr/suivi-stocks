package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOffNutrition(t *testing.T) {
	for _, c := range []struct{ product, want string }{
		{`{"product_quantity":400,"product_quantity_unit":"g","nutriscore_grade":"e","nova_group":4,"ecoscore_grade":"f","nutriments":{"energy-kcal_100g":539,"energy_100g":2252}}`,
			`{"net":400,"netUnit":"g","kcal":539,"score":"e","nova":4,"green":"f"}`},
		{`{"product_quantity":"1500","product_quantity_unit":"ml","nutriscore_grade":"a","nova_group":"1","ecoscore_grade":"a-plus","nutriments":{}}`,
			`{"net":1.5,"netUnit":"L","kcal":null,"score":"a","nova":1,"green":"a-plus"}`},
		{`{"product_quantity":330,"product_quantity_unit":"ml","nutriscore_grade":"unknown","ecoscore_grade":"unknown","nutriments":{"energy_100g":"180"}}`,
			`{"net":33,"netUnit":"cl","kcal":43,"score":"","nova":0,"green":""}`}, // kJ convertis
		{`{"product_quantity":1000,"nutriscore_grade":"not-applicable","ecoscore_grade":"not-applicable","nutriments":{"energy-kcal_100g":0}}`,
			`{"net":0,"netUnit":"","kcal":0,"score":"","nova":0,"green":""}`},
		{`{"product_quantity":0,"product_quantity_unit":"g","nova_group":7,"nutriments":{"energy-kcal_100g":5390}}`,
			`{"net":0,"netUnit":"","kcal":null,"score":"","nova":0,"green":""}`}, // valeurs absurdes
		{`{"nutriments":[]}`, `{"net":0,"netUnit":"","kcal":null,"score":"","nova":0,"green":""}`},
	} {
		var p offProduct
		if err := json.Unmarshal([]byte(c.product), &p); err != nil {
			t.Fatal(err)
		}
		n := p.nutrition()
		if got, _ := json.Marshal(n); string(got) != c.want {
			t.Errorf("%s : %s, attendu %s", c.product, got, c.want)
		}
		if err := n.normalize(); err != nil {
			t.Errorf("%s : %v", c.product, err)
		}
	}
}

// Une base d'avant la nutrition est complétée sans rien perdre.
func TestMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stocks.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(schema + `INSERT INTO products (barcode, name, kind, category, unit, quantity, created_at, updated_at)
		VALUES ('3017620422003', 'Nutella', 'nourriture', '', '', 2, 1, 1)`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // la seconde ouverture ne refait rien
		store, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		list, err := store.List(context.Background())
		todo, _ := store.Unchecked(context.Background())
		store.Close()
		if err != nil || len(list) != 1 || list[0].Quantity != 2 || list[0].Nutrition != (Nutrition{}) || len(todo) != 1 {
			t.Fatalf("%+v, à chercher %v, %v", list, todo, err)
		}
	}
}

func TestFillNutrition(t *testing.T) {
	a := newApp(t)
	a.api.lookup = newLookup()
	requests := 0
	a.api.lookup.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		status, body := 200, `{"status":1,"product":{"product_quantity":400,"product_quantity_unit":"g","nutriscore_grade":"e","nova_group":4,"ecoscore_grade":"f","nutriments":{"energy-kcal_100g":539}}}`
		switch {
		case strings.Contains(r.URL.Path, "3000000000007"):
			status = 503
		case strings.Contains(r.URL.Path, "3000000000014"):
			status, body = 404, `{"status":0}`
		case !strings.Contains(r.URL.RawQuery, "=quantity,"): // comme le vrai serveur
			body = strings.ReplaceAll(body, "product_quantity", "absent")
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	fill := func(want int) {
		t.Helper()
		requests = 0
		a.api.fillNutrition(context.Background(), 0)
		if requests != want {
			t.Errorf("%d requêtes, attendu %d", requests, want)
		}
	}
	get := func(id int64) string {
		t.Helper()
		var list []Product
		a.call("GET", "/api/products", nil, 200, &list)
		for _, p := range list {
			if p.ID == id {
				s, _ := json.Marshal(p.Nutrition)
				return string(s)
			}
		}
		return ""
	}

	down := a.create(obj{"name": "Panne", "barcode": "3000000000007"})
	a.create(obj{"name": "Inconnu", "barcode": "3000000000014"})
	old := a.create(obj{"name": "Nutella", "barcode": "3017620422003"})
	a.create(obj{"name": "Sans code"})
	a.create(obj{"name": "Déjà rempli", "barcode": "3000000000021", "nutrition": obj{"score": "A"}})
	fill(3)
	if got := get(old.ID); got != `{"net":400,"netUnit":"g","kcal":539,"score":"e","nova":4,"green":"f"}` {
		t.Errorf("nutrition %s", got)
	}
	fill(1) // seulement celui en panne
	a.call("DELETE", fmt.Sprintf("/api/products/%d", down.ID), nil, 200, nil)

	// Une valeur effacée à la main ne revient pas ; une autre saisie est gardée.
	path := fmt.Sprintf("/api/products/%d", old.ID)
	a.call("PATCH", path, obj{"barcode": "3017620422003", "nutrition": obj{"kcal": 500}}, 200, nil)
	fill(0)
	if got := get(old.ID); got != `{"net":0,"netUnit":"","kcal":500,"score":"","nova":0,"green":""}` {
		t.Errorf("nutrition %s", got)
	}
	// Un article cherché avant NOVA et le Green-Score ne reçoit que ces deux-là.
	if _, err := a.api.store.db.Exec("UPDATE products SET nutrition_checked = 1 WHERE id = ?", old.ID); err != nil {
		t.Fatal(err)
	}
	fill(1)
	if got := get(old.ID); got != `{"net":0,"netUnit":"","kcal":500,"score":"","nova":4,"green":"f"}` {
		t.Errorf("nutrition %s", got)
	}
	// Nouveau code-barres : ce qui manque est cherché, le reste est gardé.
	a.call("PATCH", path, obj{"barcode": "3017620422010"}, 200, nil)
	fill(1)
	if got := get(old.ID); got != `{"net":400,"netUnit":"g","kcal":500,"score":"e","nova":4,"green":"f"}` {
		t.Errorf("nutrition %s", got)
	}
}

func TestNutritionStats(t *testing.T) {
	a := newApp(t)
	jar := a.create(obj{"name": "Nutella", "quantity": 3, "nutrition": obj{"net": 400, "netUnit": "g", "kcal": 539}})
	water := a.create(obj{"name": "Eau", "quantity": 6, "nutrition": obj{"net": 1.5, "netUnit": "L", "kcal": 0}})
	a.create(obj{"name": "Pâtes", "unit": "g", "quantity": 500, "nutrition": obj{"kcal": 350}})
	a.create(obj{"name": "Riz", "unit": "kg", "quantity": 1})
	a.create(obj{"name": "Bocal", "quantity": 1, "nutrition": obj{"kcal": 100}})
	a.move(jar, -1, 200)
	a.move(water, -2, 200)

	now := time.Now()
	s, err := a.api.store.Stats(context.Background(), bucketStarts("30d", now.UTC()), now)
	if err != nil {
		t.Fatal(err)
	}
	st := s.Stock[0]
	// 2 pots de 400 g + 500 g + 1 kg ; 4 bouteilles ; 2 × 2156 + 1750 kcal.
	if want := (amounts{"": 7, "kg": 2.3, "L": 6, "kcal": 6062}); !reflect.DeepEqual(st.Totals, want) {
		t.Errorf("totaux %v, attendu %v", st.Totals, want)
	}
	if want := (amounts{"": 7, "kg": 1.5}); !reflect.DeepEqual(st.Quantities, want) {
		t.Errorf("quantités %v, attendu %v", st.Quantities, want)
	}
	if st.NoWeight != 1 || st.NoKcal != 2 {
		t.Errorf("sans poids %d, sans kcal %d", st.NoWeight, st.NoKcal)
	}
	if out, want := s.Buckets[29].Out, (amounts{"": 3, "kg": 0.4, "L": 3, "kcal": 2156}); !reflect.DeepEqual(out, want) {
		t.Errorf("sorties %v, attendu %v", out, want)
	}
	for _, p := range s.Products {
		if p.Unit == "kcal" && (p.Name != "Nutella" || p.Out != 2156 || *p.Stock != 4312) {
			t.Errorf("calories : %+v", p)
		}
	}
	a.call("GET", "/api/stats?period=30d&tz=UTC", nil, 200, nil) // 0 kcal d'eau : pas de division par zéro
}
