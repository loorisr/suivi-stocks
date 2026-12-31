package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxQuantity  = 1_000_000
	maxPhotoSize = 5 << 20
	historySize  = 30
)

var (
	kinds      = []string{"nourriture", "boisson"}
	photoTypes = []string{"image/jpeg", "image/png", "image/webp"}

	errBadQuantity = badRequest("quantité invalide")
)

// badRequest est une erreur de saisie, dont le message est montré à l'utilisateur.
type badRequest string

func (e badRequest) Error() string { return string(e) }

type API struct {
	store  *Store
	lookup *Lookup       // nil si Open Food Facts est désactivé
	wake   chan struct{} // réveille watchNutrition ; nil si elle ne tourne pas
}

func (a *API) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.store.db.PingContext(r.Context()); err != nil {
			http.Error(w, "base indisponible", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok")
	})
	handle := func(pattern string, h func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			v, err := h(r)
			if err != nil {
				writeError(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, v)
		})
	}
	handle("GET /api/products", a.list)
	handle("POST /api/products", a.create)
	handle("PATCH /api/products/{id}", a.update)
	handle("DELETE /api/products/{id}", a.delete)
	handle("GET /api/products/{id}/movements", a.movements)
	handle("POST /api/products/{id}/movements", a.move)
	handle("DELETE /api/products/{id}/movements/{movement}", a.undo)
	handle("PUT /api/products/{id}/photo", a.setPhoto)
	handle("DELETE /api/products/{id}/photo", a.deletePhoto)
	handle("GET /api/barcodes/{code}", a.barcode)
	handle("GET /api/stats", a.stats)
	mux.HandleFunc("GET /api/backup", a.backup)
	mux.HandleFunc("GET /api/export.csv", a.exportCSV)
	mux.HandleFunc("GET /api/products/{id}/photo", a.photo)
}

func (a *API) list(r *http.Request) (any, error) { return a.store.List(r.Context()) }

func (a *API) create(r *http.Request) (any, error) {
	var patch ProductPatch
	if err := readJSON(r, &patch); err != nil {
		return nil, err
	}
	if patch.Name == nil {
		return nil, badRequest("le nom est obligatoire")
	}
	if err := patch.normalize(); err != nil {
		return nil, err
	}
	p := Product{Kind: kinds[0]}
	patch.apply(&p)
	defer a.wakeNutrition()
	return a.store.Create(r.Context(), p)
}

func (a *API) update(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var patch ProductPatch
	if err := readJSON(r, &patch); err != nil {
		return nil, err
	}
	if err := patch.normalize(); err != nil {
		return nil, err
	}
	defer a.wakeNutrition()
	return a.store.Update(r.Context(), id, patch)
}

func (a *API) delete(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, a.store.Delete(r.Context(), id)
}

func (a *API) movements(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return a.store.Movements(r.Context(), id, historySize)
}

func (a *API) move(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in Move
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Delta = round3(in.Delta)
	switch {
	case in.Delta == 0 || math.Abs(in.Delta) > maxQuantity:
		return nil, errBadQuantity
	case in.Wasted && in.Delta > 0:
		return nil, badRequest("seule une sortie peut être jetée")
	case in.Expires != "" && in.Delta < 0:
		return nil, badRequest("la date de péremption est réservée aux entrées")
	case in.Expires != "":
		if err := checkExpires(in.Expires); err != nil {
			return nil, err
		}
	}
	p, movement, err := a.store.Move(r.Context(), id, in)
	return struct {
		Product
		Movement int64 `json:"movement"` // à annuler en cas d'erreur
	}{p, movement}, err
}

func (a *API) undo(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	movement, err := strconv.ParseInt(r.PathValue("movement"), 10, 64)
	if err != nil {
		return nil, errNotFound
	}
	return a.store.Undo(r.Context(), id, movement)
}

func (a *API) setPhoto(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxPhotoSize))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, badRequest("photo trop lourde (5 Mo maximum)")
		}
		return nil, badRequest("envoi de la photo interrompu")
	}
	mime := http.DetectContentType(data)
	if !slices.Contains(photoTypes, mime) {
		return nil, badRequest("format de photo non pris en charge (JPEG, PNG ou WebP)")
	}
	return a.store.SetPhoto(r.Context(), id, mime, data)
}

func (a *API) deletePhoto(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return a.store.DeletePhoto(r.Context(), id)
}

func (a *API) photo(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	mime, data, err := a.store.Photo(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Write(data)
}

// barcode dit à quel produit correspond un code scanné ou, s'il est inconnu,
// ce qu'Open Food Facts propose pour préremplir la fiche.
func (a *API) barcode(r *http.Request) (any, error) {
	code, err := normalizeBarcode(r.PathValue("code"))
	if err != nil {
		return nil, err
	}
	if code == "" {
		return nil, badRequest("code-barres vide")
	}
	out := struct {
		Barcode    string      `json:"barcode"`
		Product    *Product    `json:"product"`
		Suggestion *Suggestion `json:"suggestion"`
	}{Barcode: code}

	p, err := a.store.ByBarcode(r.Context(), code)
	switch {
	case err == nil:
		out.Product = &p
	case !errors.Is(err, errNotFound):
		return nil, err
	case a.lookup != nil:
		// Une panne d'Open Food Facts ne doit pas empêcher la saisie à la main.
		p, err := a.lookup.Fetch(r.Context(), code)
		if err == nil && p != nil {
			out.Suggestion = a.lookup.Suggest(r.Context(), p)
			err = a.store.SaveOff(r.Context(), code, p.details())
		}
		if err != nil {
			log.Printf("open food facts : %v", err)
		}
	}
	return out, nil
}

// normalize nettoie et valide les champs présents.
func (patch *ProductPatch) normalize() error {
	if patch.Name != nil {
		name := squeeze(*patch.Name)
		if name == "" {
			return badRequest("le nom est obligatoire")
		}
		if utf8.RuneCountInString(name) > 200 {
			return badRequest("nom trop long (200 caractères maximum)")
		}
		patch.Name = &name
	}
	if patch.Barcode != nil {
		code, err := normalizeBarcode(*patch.Barcode)
		if err != nil {
			return err
		}
		patch.Barcode = &code
	}
	if patch.Kind != nil && !slices.Contains(kinds, *patch.Kind) {
		return badRequest("type de produit inconnu")
	}
	if patch.Category != nil {
		category := squeeze(*patch.Category)
		if utf8.RuneCountInString(category) > 60 {
			return badRequest("catégorie trop longue (60 caractères maximum)")
		}
		patch.Category = &category
	}
	if patch.Location != nil {
		location := squeeze(*patch.Location)
		if utf8.RuneCountInString(location) > 60 {
			return badRequest("emplacement trop long (60 caractères maximum)")
		}
		patch.Location = &location
	}
	if patch.Unit != nil {
		if _, ok := units[*patch.Unit]; !ok {
			return badRequest("unité inconnue")
		}
	}
	if patch.Quantity != nil {
		q := round3(*patch.Quantity)
		if q < 0 || q > maxQuantity {
			return errBadQuantity
		}
		patch.Quantity = &q
	}
	if patch.Min != nil {
		q := round3(*patch.Min)
		if q < 0 || q > maxQuantity {
			return badRequest("stock minimum invalide")
		}
		patch.Min = &q
	}
	if patch.Lots != nil {
		lots, err := patch.Lots.normalize()
		if err != nil {
			return err
		}
		patch.Lots = &lots
	}
	if patch.Nutrition != nil {
		return patch.Nutrition.normalize()
	}
	return nil
}

// normalizeBarcode supprime les espaces et ramène un UPC-A (12 chiffres) à son
// équivalent EAN-13, pour qu'un même article ne soit pas créé deux fois.
func normalizeBarcode(s string) (string, error) {
	s = strings.Join(strings.Fields(s), "")
	if len(s) > 64 {
		return "", badRequest("code-barres trop long")
	}
	for _, c := range s {
		if c < '!' || c > '~' {
			return "", badRequest("code-barres invalide")
		}
	}
	if len(s) == 12 && isDigits(s) {
		s = "0" + s
	}
	return s, nil
}

// squeeze supprime les espaces superflus.
func squeeze(s string) string { return strings.Join(strings.Fields(s), " ") }

func isDigits(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, errNotFound
	}
	return id, nil
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return badRequest("requête invalide")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var bad badRequest
	status, msg := http.StatusInternalServerError, "erreur interne du serveur"
	switch {
	case errors.As(err, &bad):
		status, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, errNotFound):
		status, msg = http.StatusNotFound, err.Error()
	case errors.Is(err, errInsufficient), errors.Is(err, errBarcodeTaken), errors.Is(err, errNotLast):
		status, msg = http.StatusConflict, err.Error()
	default:
		log.Printf("%s %s : %v", r.Method, r.URL.Path, err)
	}
	writeJSON(w, status, map[string]string{"error": msg})
}
