package main

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func (a *app) placeName(id int64) string {
	a.t.Helper()
	list, err := a.api.store.Places(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	for _, p := range list {
		if p.ID == id {
			return p.Name
		}
	}
	a.t.Fatalf("emplacement %d inconnu", id)
	return ""
}

func (a *app) place(name string) int64 {
	a.t.Helper()
	var list []Place
	a.call("GET", "/api/places", nil, 200, &list)
	for _, p := range list {
		if p.Name == name {
			return p.ID
		}
	}
	a.t.Fatalf("emplacement %q absent de %v", name, list)
	return 0
}

func (a *app) transfer(p Product, from, to int64, quantity float64, wantStatus int) (Product, int64) {
	a.t.Helper()
	var out struct {
		Product
		Movement int64
	}
	a.call("POST", fmt.Sprintf("/api/products/%d/transfers", p.ID), obj{"from": from, "to": to, "quantity": quantity}, wantStatus, &out)
	return out.Product, out.Movement
}

func TestPlaces(t *testing.T) {
	a := newApp(t)
	var p Place
	a.call("POST", "/api/places", obj{"name": "  Étagère   du haut "}, 200, &p)
	if p.Name != "Étagère du haut" || p.ID != a.place("Étagère du haut") {
		t.Errorf("emplacement inattendu : %+v", p)
	}
	path := fmt.Sprintf("/api/places/%d", p.ID)
	a.call("POST", "/api/places", obj{"name": "étagère du haut"}, 409, nil)
	a.call("POST", "/api/places", obj{"name": " "}, 400, nil)
	a.call("POST", "/api/places", obj{"name": strings.Repeat("é", 61)}, 400, nil)
	a.call("PATCH", path, obj{"name": "frigo"}, 409, nil)
	a.call("PATCH", path, obj{"name": "étagère du haut"}, 200, &p) // changer la casse reste permis
	a.call("PATCH", path, obj{"name": "Garage"}, 200, &p)
	a.place("Garage")
	a.call("DELETE", path, nil, 200, nil)
	a.call("DELETE", path, nil, 404, nil)
	a.call("DELETE", "/api/places/0", nil, 404, nil)
	a.call("PATCH", path, obj{"name": "Garage"}, 404, nil)
}

func TestTransfer(t *testing.T) {
	a := newApp(t)
	fridge, freezer := a.place("Frigo"), a.place("Congélateur")
	p := a.create(obj{"name": "Steak", "quantity": 4, "placeId": fridge, "lots": []obj{
		{"place": fridge, "expires": "2027-01-05", "quantity": 1}, {"place": fridge, "expires": "2027-01-09", "quantity": 2}}})
	a.wantStock(p, 4, "1@Frigo:2027-01-05 2@Frigo:2027-01-09 1@Frigo")

	p, movement := a.transfer(p, fridge, freezer, 2, 200) // les dates suivent
	a.wantStock(p, 4, "1@Congélateur:2027-01-05 1@Congélateur:2027-01-09 1@Frigo:2027-01-09 1@Frigo")
	a.transfer(p, fridge, freezer, 3, 409)
	a.transfer(p, fridge, fridge, 1, 400)
	a.transfer(p, fridge, freezer, 0, 400)
	a.transfer(p, fridge, 999, 1, 400)

	var history []Movement
	a.call("GET", fmt.Sprintf("/api/products/%d/movements", p.ID), nil, 200, &history)
	if len(history) != 2 || history[0].Delta != 0 || history[0].Quantity != 4 || len(history[0].Lots) != 4 {
		t.Errorf("historique inattendu : %+v", history)
	}
	var stats Stats
	a.call("GET", "/api/stats?period=30d&tz=UTC", nil, 200, &stats)
	if len(stats.Categories) != 0 {
		t.Errorf("un déplacement n'est pas une consommation : %+v", stats.Categories)
	}

	// Sortir d'un endroit précis, entrer à l'emplacement du produit ou ailleurs.
	p, _ = a.moved(p, obj{"delta": -2, "place": freezer}, 200)
	a.wantStock(p, 2, "1@Frigo:2027-01-09 1@Frigo")
	p, out := a.moved(p, obj{"delta": 1}, 200)
	a.wantStock(p, 3, "1@Frigo:2027-01-09 2@Frigo")
	a.moved(p, obj{"delta": -1, "place": freezer}, 409)
	a.moved(p, obj{"delta": 1, "place": 999}, 400)
	a.call("DELETE", fmt.Sprintf("/api/products/%d/movements/%d", p.ID, movement), nil, 409, nil)
	a.undo(p, out)
	p = a.undo(p, out-1)
	p = a.undo(p, movement)
	a.wantStock(p, 4, "1@Frigo:2027-01-05 2@Frigo:2027-01-09 1@Frigo")
}

// Ce qui était dans un emplacement supprimé reste en stock, et l'historique
// peut encore être annulé.
func TestDeletePlace(t *testing.T) {
	a := newApp(t)
	cellar := a.place("Cave")
	p := a.create(obj{"name": "Vin", "quantity": 1})
	p, _ = a.moved(p, obj{"delta": 5, "place": cellar}, 200)
	if p.Place != cellar {
		t.Errorf("premier emplacement non retenu : %+v", p)
	}
	p, movement := a.moved(p, obj{"delta": -2, "place": cellar}, 200)
	a.wantStock(p, 4, "1 3@Cave")
	a.call("DELETE", fmt.Sprintf("/api/places/%d", cellar), nil, 200, nil)
	p = a.undo(p, movement)
	a.wantStock(p, 6, "6")
	if p.Place != 0 {
		t.Errorf("emplacement supprimé encore attribué : %+v", p)
	}
}

// Les emplacements écrits à la main deviennent une liste, et les mouvements
// d'avant restent annulables.
func TestMigrationFromLocations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stocks.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(schema + strings.Join(migrations[:3], "") + `PRAGMA user_version = 3;
		INSERT INTO products (id, name, kind, category, unit, quantity, created_at, updated_at, location, deleted) VALUES
			(1, 'Lait', 'boisson', '', '', 3, 1, 1, 'frigo', 0),
			(2, 'Riz', 'nourriture', '', 'kg', 1.5, 1, 1, 'Étagère', 0),
			(3, 'Sel', 'nourriture', '', '', 2, 1, 1, '', 0),
			(4, 'Vieux', 'nourriture', '', '', 2, 1, 1, 'Grenier', 1);
		INSERT INTO lots VALUES (1, '2027-01-05', 1);
		INSERT INTO movements (id, product_id, delta, quantity, unit, correction, lots, created_at)
			VALUES (1, 1, -3, 3, '', 0, '[{"expires":"2027-01-02","quantity":-2}]', 1)`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	a := &app{t: t, api: &API{store: store}}
	ctx := context.Background()
	if places, err := store.Places(ctx); err != nil || len(places) != 5 {
		t.Errorf("%v, %v", places, err)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("%v, %v", list, err)
	}
	a.wantStock(list[0], 3, "1@frigo:2027-01-05 2@frigo")
	a.wantStock(list[1], 1.5, "1.5@Étagère")
	a.wantStock(list[2], 2, "2")
	p, err := store.Undo(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	a.wantStock(p, 6, "2@frigo:2027-01-02 1@frigo:2027-01-05 3@frigo")
}
