package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Suggestion préremplit la fiche d'un produit encore inconnu.
type Suggestion struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Category string `json:"category"`
	Photo    []byte `json:"photo"` // encodée en base64 dans le JSON

	Nutrition Nutrition `json:"nutrition"`
}

// repository sert de contact si OPENFOODFACTS_CONTACT n'est pas réglé.
const repository = "https://github.com/loorisr/suivi-stocks"

// Lookup interroge la base publique Open Food Facts.
type Lookup struct {
	client    *http.Client
	userAgent string
}

// Open Food Facts demande à chaque application de s'identifier, avec un contact.
func newLookup(contact string) *Lookup {
	return &Lookup{userAgent: "suivi-stocks/1.0 (" + contact + ")", client: &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 3 || !isOpenFoodFacts(r.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}}
}

type offProduct struct {
	Name         string          `json:"product_name"`
	NameFr       string          `json:"product_name_fr"`
	Brands       string          `json:"brands"`
	Quantity     string          `json:"quantity"`
	Categories   []string        `json:"categories_tags"`
	Image        string          `json:"image_front_url"`
	NetQuantity  any             `json:"product_quantity"`
	QuantityUnit string          `json:"product_quantity_unit"`
	Score        string          `json:"nutriscore_grade"`
	Nova         any             `json:"nova_group"`
	Green        string          `json:"environmental_score_grade"` // Green-Score
	Nutrition    json.RawMessage `json:"nutrition"`                 // voir offProduct.nutrients

	fields map[string]json.RawMessage // tous les champs demandés, voir details
}

// La marque est dans offDetails.
const offFields = "product_name,product_name_fr,quantity,categories_tags,image_front_url," +
	"product_quantity,product_quantity_unit,nutriscore_grade,nova_group,environmental_score_grade,nutrition"

// offDetails liste ce qui est gardé en plus pour de futures fonctions (voir
// SaveOff). Après un ajout ici, vider off_products pour tout redemander.
var offDetails = []string{
	"brands", "ingredients_text_fr", "ingredients_text", "allergens_tags", "traces_tags", "additives_tags",
	"ingredients_analysis_tags", // végétarien, végétalien, huile de palme
	"labels_tags", "origins_tags", "conservation_conditions_fr", "preparation_fr",
}

// La version est fixée en entier : la structure des réponses change d'une
// version mineure à l'autre.
const offAPI = "https://world.openfoodfacts.org/api/v3.6/product/"

// Fetch renvoie nil, nil si le code est inconnu.
func (l *Lookup) Fetch(ctx context.Context, code string) (*offProduct, error) {
	// Les codes commençant par 2 sont internes aux magasins (poids variable) :
	// ils ne désignent pas le même article d'une enseigne à l'autre.
	if !isDigits(code) || len(code) < 8 || len(code) > 14 || (len(code) == 13 && code[0] == '2') {
		return nil, nil
	}
	body, status, err := l.get(ctx, offAPI+code+".json?fields="+offFields+","+strings.Join(offDetails, ","), 1<<20)
	if err != nil || status == http.StatusNotFound {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("réponse HTTP %d", status)
	}
	var res struct {
		Product json.RawMessage `json:"product"` // absent si le code est inconnu
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Product == nil {
		return nil, err
	}
	var p offProduct
	if err := errors.Join(json.Unmarshal(res.Product, &p), json.Unmarshal(res.Product, &p.fields)); err != nil {
		return nil, err
	}
	return &p, nil
}

// Suggest renvoie nil si le produit n'a pas de nom.
func (l *Lookup) Suggest(ctx context.Context, p *offProduct) *Suggestion {
	name := productName(p.NameFr, p.Name, p.Brands, p.Quantity)
	if name == "" {
		return nil
	}
	s := &Suggestion{Name: name, Nutrition: p.nutrition()}
	s.Kind, s.Category = classify(p.Categories)
	// La photo est un plus : son absence ne fait pas échouer la recherche.
	if u, err := url.Parse(p.Image); err == nil && isOpenFoodFacts(u) {
		img, status, err := l.get(ctx, p.Image, maxPhotoSize)
		if err == nil && status == http.StatusOK && slices.Contains(photoTypes, http.DetectContentType(img)) {
			s.Photo = img
		}
	}
	return s
}

// Correspondance entre les catégories d'Open Food Facts et celles proposées par
// l'application (voir CATEGORIES dans app.js). La première qui convient gagne.
var categoryTags = []struct{ kind, category, tags string }{
	{"boisson", "Bières", "beers"},
	{"boisson", "Vins", "wines"},
	{"boisson", "Spiritueux", "hard-liquors distilled-beverages"},
	{"boisson", "Café & thé", "coffees teas herbal-teas"},
	{"boisson", "Eaux", "waters"},
	{"boisson", "Jus", "fruit-juices juices-and-nectars fruit-nectars"},
	{"boisson", "Sodas", "sodas carbonated-drinks"},
	{"boisson", "", "beverages"},
	{"nourriture", "Surgelés", "frozen-foods"},
	{"nourriture", "Conserves", "canned-foods"},
	{"nourriture", "Plats préparés", "meals"},
	{"nourriture", "Petit-déjeuner", "breakfasts breakfast-cereals"},
	{"nourriture", "Gâteaux & sucré", "sweet-snacks biscuits-and-cakes confectioneries desserts sugars"},
	{"nourriture", "Apéritif", "salty-snacks appetizers"},
	{"nourriture", "Laitages & œufs", "dairies eggs"},
	{"nourriture", "Viandes & poissons", "meats meats-and-their-products seafood fishes"},
	{"nourriture", "Sauces & condiments", "sauces condiments fats vinegars spices"},
	{"nourriture", "Pâtes, riz & céréales", "pastas rices cereals-and-their-products legumes breads"},
	{"nourriture", "Fruits & légumes", "fruits vegetables fruits-and-vegetables-based-foods"},
}

func classify(offTags []string) (kind, category string) {
	for _, c := range categoryTags {
		for tag := range strings.FieldsSeq(c.tags) {
			if slices.Contains(offTags, "en:"+tag) {
				return c.kind, c.category
			}
		}
	}
	return kinds[0], ""
}

func (l *Lookup) get(ctx context.Context, url string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", l.userAgent)
	resp, err := l.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return body, resp.StatusCode, err
}

func isOpenFoodFacts(u *url.URL) bool {
	return u.Scheme == "https" && strings.HasSuffix(u.Hostname(), ".openfoodfacts.org")
}

// productName compose « Lait demi-écrémé Lactel 1 L » à partir des champs
// d'Open Food Facts, sans répéter une marque déjà présente dans le nom.
func productName(fr, name, brands, quantity string) string {
	parts := []string{}
	if fr = strings.TrimSpace(fr); fr != "" {
		name = fr
	}
	if name = strings.TrimSpace(name); name != "" {
		parts = append(parts, name)
	}
	brand, _, _ := strings.Cut(brands, ",")
	brand = strings.TrimSpace(brand)
	known := false
	for b := range strings.SplitSeq(brands, ",") {
		b = strings.ToLower(strings.TrimSpace(b))
		n := strings.ToLower(name)
		known = known || (b != "" && n != "" && (strings.Contains(n, b) || strings.Contains(b, n)))
	}
	if brand != "" && !known {
		parts = append(parts, brand)
	}
	if len(parts) == 0 {
		return ""
	}
	// « 400 g e » : le « e » est le symbole métrologique ℮, pas une unité.
	quantity = strings.TrimSpace(strings.TrimRight(strings.TrimSuffix(strings.TrimSpace(quantity), " e"), "℮"))
	if quantity != "" && !strings.Contains(name, quantity) {
		parts = append(parts, quantity)
	}
	return strings.Join(parts, " ")
}
