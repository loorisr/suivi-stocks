package main

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// moved envoie un mouvement et renvoie le produit et l'identifiant à annuler.
func (a *app) moved(p Product, body obj, wantStatus int) (Product, int64) {
	a.t.Helper()
	var out struct {
		Product
		Movement int64
	}
	a.call("POST", fmt.Sprintf("/api/products/%d/movements", p.ID), body, wantStatus, &out)
	return out.Product, out.Movement
}

func (a *app) undo(p Product, movement int64) Product {
	a.t.Helper()
	var out Product
	a.call("DELETE", fmt.Sprintf("/api/products/%d/movements/%d", p.ID, movement), nil, 200, &out)
	return out
}

func (a *app) wantStock(p Product, quantity float64, lots string) {
	a.t.Helper()
	if got := p.Lots.encode(); p.Quantity != quantity || got != strings.ReplaceAll(lots, "'", `"`) {
		a.t.Errorf("stock %v, lots %s ; attendu %v, %s", p.Quantity, got, quantity, lots)
	}
}

func TestLots(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Lait", "quantity": 3, "lots": []obj{
		{"expires": "2027-02-10", "quantity": 1}, {"expires": "2027-01-05", "quantity": 0.5}, {"expires": "2027-01-05", "quantity": 0.5}}})
	a.wantStock(p, 3, `[{'expires':'2027-01-05','quantity':1},{'expires':'2027-02-10','quantity':1}]`)

	p, _ = a.moved(p, obj{"delta": 2, "expires": "2027-01-20"}, 200)
	a.wantStock(p, 5, `[{'expires':'2027-01-05','quantity':1},{'expires':'2027-01-20','quantity':2},{'expires':'2027-02-10','quantity':1}]`)

	// Une sortie commence par la date la plus proche, et s'annule entièrement.
	before := p
	p, movement := a.moved(p, obj{"delta": -2, "wasted": true}, 200)
	a.wantStock(p, 3, `[{'expires':'2027-01-20','quantity':1},{'expires':'2027-02-10','quantity':1}]`)
	var history []Movement
	a.call("GET", fmt.Sprintf("/api/products/%d/movements", p.ID), nil, 200, &history)
	if !history[0].Wasted || history[1].Wasted || history[0].ID != movement {
		t.Errorf("historique inattendu : %+v", history)
	}
	p = a.undo(p, movement)
	a.wantStock(p, 5, before.Lots.encode())

	// Ce qui n'a pas de date sort en dernier.
	p, _ = a.moved(p, obj{"delta": -4}, 200)
	a.wantStock(p, 1, `[]`)

	a.moved(p, obj{"delta": -1, "expires": "2027-01-20"}, 400)
	a.moved(p, obj{"delta": 1, "expires": "20/01/2027"}, 400)
	a.moved(p, obj{"delta": 1, "wasted": true}, 400)
}

func TestLotsCorrection(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Farine", "unit": "g", "quantity": 1500, "lots": []obj{
		{"expires": "2027-01-05", "quantity": 500}, {"expires": "2027-02-10", "quantity": 1000}}})
	path := fmt.Sprintf("/api/products/%d", p.ID)
	patch := func(body obj, status int) {
		t.Helper()
		a.call("PATCH", path, body, status, &p)
	}
	patch(obj{"unit": "kg", "quantity": 1.5}, 200) // les dates suivent l'unité
	a.wantStock(p, 1.5, `[{'expires':'2027-01-05','quantity':0.5},{'expires':'2027-02-10','quantity':1}]`)
	patch(obj{"quantity": 1.2}, 200) // il en reste moins : les dates proches d'abord
	a.wantStock(p, 1.2, `[{'expires':'2027-01-05','quantity':0.2},{'expires':'2027-02-10','quantity':1}]`)
	patch(obj{"lots": []obj{{"expires": "2027-03-01", "quantity": 2}}}, 400)
	patch(obj{"name": "Farine T55"}, 200) // le reste ne touche pas aux dates
	a.wantStock(p, 1.2, `[{'expires':'2027-01-05','quantity':0.2},{'expires':'2027-02-10','quantity':1}]`)

	// Date corrigée entre un mouvement et son annulation : jamais plus de
	// dates que de stock.
	p, movement := a.moved(p, obj{"delta": 1, "expires": "2027-04-01"}, 200)
	patch(obj{"lots": []obj{{"expires": "2027-05-01", "quantity": 2.2}}}, 200)
	p = a.undo(p, movement)
	a.wantStock(p, 1.2, `[{'expires':'2027-05-01','quantity':1.2}]`)

	patch(obj{"quantity": 0}, 200)
	a.wantStock(p, 0, `[]`)
	a.call("DELETE", path, nil, 200, nil)
}

func TestShoppingFields(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Riz", "minQuantity": 2, "location": "  Placard  "})
	if p.Min != 2 || p.Location != "Placard" {
		t.Errorf("produit inattendu : %+v", p)
	}
	a.call("PATCH", fmt.Sprintf("/api/products/%d", p.ID), obj{"minQuantity": 0, "location": ""}, 200, &p)
	if p.Min != 0 || p.Location != "" {
		t.Errorf("produit inattendu : %+v", p)
	}
}

func (a *app) download(path, ext string) []byte {
	a.t.Helper()
	resp, err := http.Get(a.url + path)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if cd := resp.Header.Get("Content-Disposition"); resp.StatusCode != 200 || !strings.HasPrefix(cd, `attachment; filename="stocks-`) || !strings.HasSuffix(cd, ext+`"`) {
		a.t.Fatalf("%s : %d, %q", path, resp.StatusCode, cd)
	}
	return data
}

// La base téléchargée se rouvre telle quelle, photos et dates comprises.
func TestBackup(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Thon", "quantity": 2, "lots": []obj{{"expires": "2027-01-05", "quantity": 2}}})
	a.call("PUT", fmt.Sprintf("/api/products/%d/photo", p.ID), jpeg, 200, nil)

	path := filepath.Join(t.TempDir(), "copie.db")
	if err := os.WriteFile(path, a.download("/api/backup", ".db"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	list, err := store.List(context.Background())
	if err != nil || len(list) != 1 || list[0].Photo == "" {
		t.Fatalf("%+v, %v", list, err)
	}
	a.wantStock(list[0], 2, `[{'expires':'2027-01-05','quantity':2}]`)
	if _, _, err := store.Move(context.Background(), p.ID, Move{Delta: -1}); err != nil {
		t.Errorf("copie non modifiable : %v", err)
	}
}

func TestExportCSV(t *testing.T) {
	a := newApp(t)
	a.create(obj{"name": "=HYPERLINK(1);x", "unit": "kg", "quantity": 1.5, "barcode": "3017620422003", "location": "Placard",
		"lots":      []obj{{"expires": "2027-01-05", "quantity": 1}},
		"nutrition": obj{"kcal": 0, "score": "a", "nova": 1, "green": "a-plus"}})
	data := string(a.download("/api/export.csv", ".csv"))
	text, ok := strings.CutPrefix(data, "\ufeff")
	if !ok {
		t.Error("marque UTF-8 absente")
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = ';'
	rows, err := r.ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v, %v", rows, err)
	}
	want := "'=HYPERLINK(1);x|nourriture||Placard|1,5|kg||2027-01-05|3017620422003|||0|A|1|A+"
	if got := strings.Join(rows[1], "|"); got != want {
		t.Errorf("ligne %s, attendu %s", got, want)
	}
}

// Une base de la version précédente garde son stock, son historique et sa nutrition.
func TestMigrationFromNutrition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stocks.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(schema + migrations[0] + `PRAGMA user_version = 1;
		INSERT INTO products (id, barcode, name, kind, category, unit, quantity, created_at, updated_at, kcal, nutrition_checked)
			VALUES (1, '3017620422003', 'Nutella', 'nourriture', '', '', 2, 1, 1, 539, 1);
		INSERT INTO movements (product_id, delta, quantity, unit, correction, created_at) VALUES (1, 3, 3, '', 0, 1), (1, -1, 2, '', 0, 2)`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if todo, err := store.Unchecked(ctx); err != nil || len(todo) != 1 {
		t.Errorf("à chercher pour NOVA et le Green-Score : %v, %v", todo, err)
	}
	p, err := store.Undo(ctx, 1, 2) // mouvement d'avant les lots
	if err != nil || p.Quantity != 3 || len(p.Lots) != 0 || *p.Nutrition.Kcal != 539 {
		t.Errorf("%+v, %v", p, err)
	}
}
