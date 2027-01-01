package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var jpeg = []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00")

type app struct {
	t   *testing.T
	url string
	api *API
}

func newApp(t *testing.T) *app {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "stocks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	api := &API{store: store}
	srv := httptest.NewServer(newHandler(api))
	t.Cleanup(srv.Close)
	return &app{t, srv.URL, api}
}

// call envoie body en JSON (ou tel quel si c'est un []byte), vérifie le statut
// et décode la réponse dans out.
func (a *app) call(method, path string, body any, wantStatus int, out any) {
	a.t.Helper()
	raw, ok := body.([]byte)
	if !ok && body != nil {
		raw, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, a.url+path, bytes.NewReader(raw))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		a.t.Fatalf("%s %s : statut %d, attendu %d (%s)", method, path, resp.StatusCode, wantStatus, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			a.t.Fatalf("%s %s : %v (%s)", method, path, err, data)
		}
	}
}

type obj = map[string]any

func (a *app) create(body obj) Product {
	a.t.Helper()
	var p Product
	a.call("POST", "/api/products", body, 200, &p)
	return p
}

func (a *app) move(p Product, delta float64, wantStatus int) Product {
	a.t.Helper()
	var out Product
	a.call("POST", fmt.Sprintf("/api/products/%d/movements", p.ID), obj{"delta": delta}, wantStatus, &out)
	return out
}

func TestStockMovements(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "  Lait   demi-écrémé ", "kind": "boisson", "quantity": 2})
	if p.Name != "Lait demi-écrémé" || p.Quantity != 2 {
		t.Fatalf("produit inattendu : %+v", p)
	}
	if got := a.move(p, 1.1, 200).Quantity; got != 3.1 {
		t.Errorf("après entrée : %v", got)
	}
	if got := a.move(p, -3, 200).Quantity; got != 0.1 {
		t.Errorf("après sortie : %v (arrondi attendu à 0,1)", got)
	}
	a.move(p, -1, 409) // plus que le stock
	a.move(p, 0, 400)
	a.move(Product{ID: 999}, 1, 404)

	path := fmt.Sprintf("/api/products/%d", p.ID)
	a.call("PATCH", path, obj{"quantity": 5}, 200, &p)
	if p.Quantity != 5 || p.Name != "Lait demi-écrémé" {
		t.Errorf("correction : %+v", p)
	}
	var history []Movement
	a.call("GET", path+"/movements", nil, 200, &history)
	if len(history) != 4 || !history[0].Correction || history[1].Correction || history[1].Delta != -3 {
		t.Errorf("historique inattendu : %+v", history)
	}
}

func TestConcurrentMovements(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Eau"})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { a.api.store.Move(context.Background(), p.ID, Move{Delta: 1}) })
	}
	wg.Wait()
	var list []Product
	a.call("GET", "/api/products", nil, 200, &list)
	if list[0].Quantity != 20 {
		t.Errorf("quantité %v, attendu 20", list[0].Quantity)
	}
}

func TestUndo(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Riz", "quantity": 3})
	a.move(p, -1, 200)
	path := fmt.Sprintf("/api/products/%d/movements", p.ID)
	var history []Movement
	a.call("GET", path, nil, 200, &history)

	a.call("DELETE", fmt.Sprintf("%s/%d", path, history[1].ID), nil, 409, nil) // pas le dernier
	a.call("DELETE", fmt.Sprintf("%s/%d", path, history[0].ID), nil, 200, &p)
	if p.Quantity != 3 {
		t.Errorf("quantité %v après annulation", p.Quantity)
	}
	a.call("DELETE", fmt.Sprintf("%s/%d", path, history[0].ID), nil, 409, nil) // déjà annulé
}

func TestValidation(t *testing.T) {
	a := newApp(t)
	for _, body := range []obj{
		{},
		{"name": "   "},
		{"name": strings.Repeat("é", 201)},
		{"name": "x", "quantity": -1},
		{"name": "x", "quantity": 1e12},
		{"name": "x", "kind": "autre"},
		{"name": "x", "unit": "livre"},
		{"name": "x", "barcode": "é"},
		{"name": "x", "inconnu": 1},
		{"name": "x", "nutrition": obj{"net": -1, "netUnit": "g"}},
		{"name": "x", "nutrition": obj{"net": 400}},
		{"name": "x", "nutrition": obj{"kcal": 901}},
		{"name": "x", "nutrition": obj{"score": "f"}},
		{"name": "x", "nutrition": obj{"nova": 5}},
		{"name": "x", "nutrition": obj{"green": "g"}},
		{"name": "x", "minQuantity": -1},
		{"name": "x", "placeId": 999},
		{"name": "x", "quantity": 1, "lots": []obj{{"place": 999, "quantity": 1}}},
		{"name": "x", "quantity": 1, "lots": []obj{{"expires": "2026-02-30", "quantity": 1}}},
		{"name": "x", "quantity": 1, "lots": []obj{{"expires": "0026-02-03", "quantity": 1}}},
		{"name": "x", "quantity": 1, "lots": []obj{{"expires": "2026-02-03", "quantity": 0}}},
		{"name": "x", "quantity": 1, "lots": []obj{{"expires": "2026-02-03", "quantity": 2}}},
	} {
		a.call("POST", "/api/products", body, 400, nil)
	}
}

func TestBarcode(t *testing.T) {
	a := newApp(t)
	// UPC-A et EAN-13 désignent le même article.
	p := a.create(obj{"name": "Sauce", "barcode": "036000 291452"})
	if p.Barcode != "0036000291452" {
		t.Errorf("code-barres %q", p.Barcode)
	}
	a.call("POST", "/api/products", obj{"name": "Doublon", "barcode": "0036000291452"}, 409, nil)
	a.create(obj{"name": "Sans code"})
	a.create(obj{"name": "Sans code non plus"})

	var found struct {
		Barcode string
		Product *Product
	}
	a.call("GET", "/api/barcodes/036000291452", nil, 200, &found)
	if found.Product == nil || found.Product.ID != p.ID {
		t.Errorf("produit non retrouvé : %+v", found)
	}

	// Un produit supprimé libère son code-barres.
	a.call("DELETE", fmt.Sprintf("/api/products/%d", p.ID), nil, 200, nil)
	a.call("DELETE", fmt.Sprintf("/api/products/%d", p.ID), nil, 404, nil)
	found.Product = nil
	a.call("GET", "/api/barcodes/036000291452", nil, 200, &found)
	if found.Product != nil {
		t.Error("produit supprimé encore trouvé")
	}
	a.create(obj{"name": "Sauce", "barcode": "0036000291452"})
}

func TestPhoto(t *testing.T) {
	a := newApp(t)
	p := a.create(obj{"name": "Thon"})
	path := fmt.Sprintf("/api/products/%d/photo", p.ID)
	a.call("GET", path, nil, 404, nil)
	a.call("PUT", path, []byte("<svg onload=alert(1)>"), 400, nil)
	a.call("PUT", path, append(slices.Clone(jpeg), make([]byte, maxPhotoSize)...), 400, nil)
	a.call("PUT", "/api/products/999/photo", jpeg, 404, nil)
	a.call("PUT", path, jpeg, 200, &p)

	resp, err := http.Get(a.url + p.Photo)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(data, jpeg) || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("photo %q, type %s", data, resp.Header.Get("Content-Type"))
	}
	a.call("DELETE", path, nil, 200, &p)
	if p.Photo != "" {
		t.Errorf("photo encore présente : %s", p.Photo)
	}
}

func TestCrossSiteWritesAreRefused(t *testing.T) {
	a := newApp(t)
	req, _ := http.NewRequest("POST", a.url+"/api/products", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Origin", "https://autre-site.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("statut %d, attendu 403", resp.StatusCode)
	}
}

func TestStaticFiles(t *testing.T) {
	a := newApp(t)
	for path, want := range map[string]string{
		"/":                               "text/html",
		"/app.js":                         "text/javascript",
		"/style.css":                      "text/css",
		"/manifest.webmanifest":           "application/manifest+json",
		"/icons/icon-192.png":             "image/png",
		"/vendor/zxing/zxing_reader.wasm": "application/wasm",
		"/sw.js":                          "text/javascript",
	} {
		resp, err := http.Get(a.url + path)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), want) {
			t.Errorf("%s : %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if path == "/sw.js" && bytes.Contains(data, []byte("'shell-__VERSION__'")) {
			t.Error("version non remplacée dans sw.js")
		}
	}
}

func TestStats(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC)
	starts := bucketStarts("30d", now)

	pasta := a.create(obj{"name": "Pâtes", "category": "Épicerie", "unit": "g", "quantity": 1000})
	rice := a.create(obj{"name": "Riz", "category": "Épicerie", "unit": "kg", "quantity": 2})
	water := a.create(obj{"name": "Eau", "kind": "boisson", "quantity": 6})
	a.create(obj{"name": "Vide", "kind": "boisson"})

	// Historique écrit directement, pour choisir les dates.
	db := a.api.store.db
	for _, q := range []string{"DELETE FROM movements", fmt.Sprintf("UPDATE products SET created_at = %d", now.AddDate(0, 0, -10).Unix())} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	add := func(p Product, daysAgo int, delta float64, unit string, correction bool) {
		_, err := db.Exec("INSERT INTO movements (product_id, delta, quantity, unit, correction, created_at) VALUES (?, ?, 0, ?, ?, ?)",
			p.ID, delta, unit, correction, now.AddDate(0, 0, -daysAgo).Unix())
		if err != nil {
			t.Fatal(err)
		}
	}
	add(pasta, 1, -500, "g", false)
	add(rice, 1, -1, "kg", false)
	add(rice, 0, 3, "kg", false)
	add(water, 2, -4, "", false)
	add(water, 2, -100, "", true)   // correction : ignorée
	add(water, 40, -100, "", false) // hors période
	add(pasta, 1, -250, "g", false)
	if _, err := db.Exec("UPDATE movements SET wasted = 1 WHERE delta = -250"); err != nil {
		t.Fatal(err)
	}
	a.call("DELETE", fmt.Sprintf("/api/products/%d", rice.ID), nil, 200, nil)

	s, err := a.api.store.Stats(ctx, starts, now)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.Buckets); n != 30 || s.Buckets[29].Start != "2026-06-17" {
		t.Fatalf("%d tranches, dernière %s", n, s.Buckets[n-1].Start)
	}
	if got := s.Buckets[28].Out["kg"]; got != 1.5 { // 500 g + 1 kg
		t.Errorf("sorties de la veille : %v kg", got)
	}
	if got := s.Buckets[28].Wasted["kg"]; got != 0.25 { // jeté : à part
		t.Errorf("jeté la veille : %v kg", got)
	}
	if len(s.Wasted) != 1 || s.Wasted[0].Name != "Pâtes" || s.Wasted[0].Out != 0.25 {
		t.Errorf("produits jetés : %+v", s.Wasted)
	}
	if got := s.Buckets[29].In["kg"]; got != 3 {
		t.Errorf("entrées du jour : %v kg", got)
	}
	if got := s.Buckets[27].Out[""]; got != 4 {
		t.Errorf("sorties d'avant-hier : %v", got)
	}

	// Contenu : le riz supprimé n'est plus en stock, l'eau et « Vide » sont dans la même catégorie.
	want := []StockStat{
		{"boisson", "", 1, 1, amounts{"": 6}, amounts{"": 6}, 1, 1},
		{"nourriture", "Épicerie", 1, 0, amounts{"kg": 1}, amounts{"kg": 1}, 0, 1},
	}
	if fmt.Sprint(s.Stock) != fmt.Sprint(want) {
		t.Errorf("stock %v, attendu %v", s.Stock, want)
	}

	// Consommation : le riz supprimé compte toujours.
	byName := map[string]ProductOut{}
	for _, p := range s.Products {
		byName[p.Name] = p
	}
	if p := byName["Riz"]; p.Out != 1 || p.Stock != nil {
		t.Errorf("riz : %+v", p)
	}
	// 4 sortis en 10 jours, 6 restants : 15 jours.
	if p := byName["Eau"]; p.DaysLeft == nil || *p.DaysLeft != 15 {
		t.Errorf("eau : %+v", p)
	}
	a.call("GET", "/api/stats?period=12m&tz=Europe/Paris", nil, 200, nil)
	a.call("GET", "/api/stats?period=siecle&tz=Europe/Paris", nil, 400, nil)
	a.call("GET", "/api/stats?period=30d&tz=Lune", nil, 400, nil)
}

func TestBucketStarts(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	// Dimanche 29 mars 2026 : passage à l'heure d'été.
	now := time.Date(2026, 3, 29, 23, 30, 0, 0, paris)
	for period, want := range map[string][3]string{
		"30d": {"2026-02-28", "2026-03-29", "30"},
		"13w": {"2025-12-29", "2026-03-23", "13"},
		"12m": {"2025-04-01", "2026-03-01", "12"},
	} {
		s := bucketStarts(period, now)
		got := [3]string{s[0].Format(time.DateOnly), s[len(s)-1].Format(time.DateOnly), fmt.Sprint(len(s))}
		if got != want {
			t.Errorf("%s : %v, attendu %v", period, got, want)
		}
		for _, d := range s {
			if d.Hour() != 0 {
				t.Errorf("%s : %v ne commence pas à minuit", period, d)
			}
		}
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLookup(t *testing.T) {
	a := newApp(t)
	a.api.lookup = newLookup("moi@example.org")
	var requests []string
	a.api.lookup.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.URL.Host+r.URL.Path)
		if ua := r.UserAgent(); ua != "suivi-stocks/1.0 (moi@example.org)" {
			t.Errorf("User-Agent %q", ua)
		}
		status, body := 200, ""
		switch {
		case r.URL.Host == "images.openfoodfacts.org":
			body = string(jpeg)
		case strings.Contains(r.URL.Path, "3017620422003"):
			body = `{"status":"success","product":{"product_name":"Nutella","brands":"Ferrero, Nutella","quantity":"400 g e",
				"categories_tags":["en:breakfasts"],"image_front_url":"https://images.openfoodfacts.org/n.jpg"}}`
		case strings.Contains(r.URL.Path, "3000000000007"):
			body = `{"status":"success","product":{"product_name":"X","product_name_fr":"Limonade","brands":"Bulle","quantity":"1 L",
				"categories_tags":["en:beverages","en:sodas"],"image_front_url":"http://169.254.169.254/secret"}}`
		case strings.Contains(r.URL.Path, "3000000000014"):
			return nil, fmt.Errorf("panne")
		default:
			status, body = 404, `{"status":"failure","result":{"id":"product_not_found"}}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	find := func(code string) *Suggestion {
		t.Helper()
		var out struct{ Suggestion *Suggestion }
		a.call("GET", "/api/barcodes/"+code, nil, 200, &out)
		return out.Suggestion
	}

	if s := find("3017620422003"); s == nil || s.Name != "Nutella 400 g" || s.Category != "Petit-déjeuner" || !bytes.Equal(s.Photo, jpeg) {
		t.Errorf("suggestion inattendue : %+v", s)
	}
	requests = nil
	if s := find("3000000000007"); s == nil || s.Name != "Limonade Bulle 1 L" || s.Kind != "boisson" || s.Category != "Sodas" || s.Photo != nil {
		t.Errorf("suggestion inattendue : %+v", s)
	}
	if len(requests) != 1 {
		t.Errorf("une image hors d'Open Food Facts ne doit pas être téléchargée : %v", requests)
	}
	// Code inconnu, panne : pas de suggestion, mais pas d'erreur non plus.
	for _, code := range []string{"3999999999999", "3000000000014"} {
		if s := find(code); s != nil {
			t.Errorf("%s : %+v", code, s)
		}
	}
	// Code interne à un magasin ou non numérique : rien n'est demandé.
	requests = nil
	find("2000000000015")
	find("BOCAL-12")
	if len(requests) != 0 {
		t.Errorf("requêtes inutiles : %v", requests)
	}
}
