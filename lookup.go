package main

import (
	"context"
	"encoding/json"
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

// Lookup interroge la base publique Open Food Facts.
type Lookup struct{ client *http.Client }

func newLookup() *Lookup {
	return &Lookup{&http.Client{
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
	Name         string   `json:"product_name"`
	NameFr       string   `json:"product_name_fr"`
	Brands       string   `json:"brands"`
	Quantity     string   `json:"quantity"`
	Categories   []string `json:"categories_tags"`
	Image        string   `json:"image_front_url"`
	NetQuantity  any      `json:"product_quantity"`
	QuantityUnit string   `json:"product_quantity_unit"`
	Score        string   `json:"nutriscore_grade"`
	Nutriments   any      `json:"nutriments"`
}

func (p *offProduct) nutrition() Nutrition {
	nutriments, _ := p.Nutriments.(map[string]any)
	return offNutrition(p.NetQuantity, p.QuantityUnit, p.Score, nutriments)
}

// fetch renvoie nil, nil si le code est inconnu.
func (l *Lookup) fetch(ctx context.Context, code, fields string) (*offProduct, error) {
	// Les codes commençant par 2 sont internes aux magasins (poids variable) :
	// ils ne désignent pas le même article d'une enseigne à l'autre.
	if !isDigits(code) || len(code) < 8 || len(code) > 14 || (len(code) == 13 && code[0] == '2') {
		return nil, nil
	}
	body, status, err := l.get(ctx, "https://world.openfoodfacts.org/api/v2/product/"+code+".json?fields="+fields, 1<<20)
	if err != nil || status == http.StatusNotFound {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("réponse HTTP %d", status)
	}
	var res struct {
		Status  int        `json:"status"`
		Product offProduct `json:"product"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	if res.Status != 1 {
		return nil, nil
	}
	return &res.Product, nil
}

// Sans quantity, Open Food Facts omet product_quantity dès que nutriments est demandé.
const nutritionFields = "quantity,product_quantity,product_quantity_unit,nutriscore_grade,nutriments"

// Nutrition renvoie des valeurs vides si le code est inconnu.
func (l *Lookup) Nutrition(ctx context.Context, code string) (Nutrition, error) {
	p, err := l.fetch(ctx, code, nutritionFields)
	if p == nil {
		return Nutrition{}, err
	}
	return p.nutrition(), nil
}

// Find renvoie nil, nil si le code est inconnu.
func (l *Lookup) Find(ctx context.Context, code string) (*Suggestion, error) {
	p, err := l.fetch(ctx, code, "product_name,product_name_fr,brands,categories_tags,image_front_url,"+nutritionFields)
	if p == nil {
		return nil, err
	}
	name := productName(p.NameFr, p.Name, p.Brands, p.Quantity)
	if name == "" {
		return nil, nil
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
	return s, nil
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
	req.Header.Set("User-Agent", "food-stock-tracker/1.0")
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
