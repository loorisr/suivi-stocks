package main

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// backup envoie une copie cohérente de toute la base, photos comprises, sans
// arrêter l'application.
func (a *API) backup(w http.ResponseWriter, r *http.Request) {
	data, err := a.store.Backup(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	attachment(w, "application/vnd.sqlite3", "db", len(data))
	w.Write(data)
}

// Backup lit la base en mémoire : l'image scratch n'a pas de dossier temporaire.
func (s *Store) Backup(ctx context.Context) ([]byte, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var data []byte
	err = conn.Raw(func(c any) error {
		db, ok := c.(interface{ Serialize() ([]byte, error) })
		if !ok {
			return errors.New("sauvegarde non prise en charge par le pilote SQLite")
		}
		data, err = db.Serialize()
		return err
	})
	return data, err
}

// exportCSV liste les produits pour un tableur réglé en français :
// point-virgule entre les colonnes, virgule décimale.
func (a *API) exportCSV(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.List(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	places, err := a.store.Places(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	names := map[int64]string{0: "Sans emplacement"}
	for _, p := range places {
		names[p.ID] = p.Name
	}
	var out strings.Builder
	out.WriteString("\ufeff") // sans quoi Excel ne reconnaît pas l'UTF-8
	csvw := csv.NewWriter(&out)
	csvw.Comma = ';'
	csvw.UseCRLF = true
	csvw.Write([]string{"Nom", "Type", "Catégorie", "Emplacement", "Quantité", "Unité", "Stock minimum",
		"Prochaine péremption", "Code-barres", "Contenu d'une unité", "Mesure", "kcal pour 100 g ou ml",
		"Nutri-Score", "NOVA", "Green-Score"})
	for _, p := range list {
		n := p.Nutrition
		var expires, kcal string
		if len(p.Lots) > 0 {
			expires = p.Lots[0].Expires
		}
		if n.Kcal != nil {
			kcal = decimal(*n.Kcal)
		}
		csvw.Write([]string{cell(p.Name), p.Kind, cell(p.Category), cell(whereabouts(p, names)), decimal(p.Quantity), p.Unit, known(p.Min),
			expires, cell(p.Barcode), known(n.Net), n.NetUnit, kcal,
			strings.ToUpper(n.Score), known(float64(n.Nova)), strings.ToUpper(strings.Replace(n.Green, "-plus", "+", 1))})
	}
	csvw.Flush() // vers la mémoire : pas d'erreur possible
	attachment(w, "text/csv; charset=utf-8", "csv", out.Len())
	io.WriteString(w, out.String())
}

// whereabouts nomme l'emplacement d'un produit, ou les détaille s'il y en a
// plusieurs : « Cave (3), Frigo (1,5) ».
func whereabouts(p Product, names map[int64]string) string {
	stock := map[int64]float64{}
	for _, lot := range p.Lots {
		stock[lot.Place] = round3(stock[lot.Place] + lot.Quantity)
	}
	if len(stock) == 0 {
		stock[p.Place] = 0 // épuisé : là où il était
	}
	var parts []string
	for id, quantity := range stock {
		switch {
		case len(stock) > 1:
			parts = append(parts, names[id]+" ("+decimal(quantity)+")")
		case id != 0:
			parts = append(parts, names[id])
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ", ")
}

func attachment(w http.ResponseWriter, mime, ext string, size int) {
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Length", strconv.Itoa(size))
	h.Set("Content-Disposition", `attachment; filename="stocks-`+time.Now().Format(time.DateOnly)+"."+ext+`"`)
	h.Set("Cache-Control", "no-store")
}

func decimal(f float64) string {
	return strings.Replace(strconv.FormatFloat(f, 'f', -1, 64), ".", ",", 1)
}

// known laisse vide une valeur inconnue, notée 0.
func known(f float64) string {
	if f == 0 {
		return ""
	}
	return decimal(f)
}

// cell empêche un tableur de prendre un texte pour une formule : un nom peut
// venir d'Open Food Facts, que tout le monde peut modifier.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@", rune(s[0])) {
		return "'" + s
	}
	return s
}
