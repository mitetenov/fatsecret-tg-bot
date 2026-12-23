package fsbot

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"
)

// codeInvalidID is the documented FatSecret answer for a food that does not exist.
const codeInvalidID = 106

// PartialProduct is a product that Open Food Facts knows without full nutrition.
// It is enough to look for the same product in FatSecret, but not to create one.
type PartialProduct struct {
	Name, SearchName, Brand, BasisUnit string
	Kcal                               float64 // zero when unknown
}

func titleWords(s string) map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 3 {
			words[w] = true
		}
	}
	return words
}

// sameProduct keeps the fuzzy FatSecret search from offering an unrelated food:
// there is no nutrition to compare, so the names themselves must agree.
func sameProduct(title, name, brand string) bool {
	in, want := titleWords(title), titleWords(name)
	matched := 0
	for w := range want {
		if in[w] {
			matched++
		}
	}
	if matched == 0 || matched*3 < len(want)*2 {
		return false
	}
	brands := titleWords(brand)
	for w := range brands {
		if in[w] {
			return true
		}
	}
	return len(brands) == 0
}

// DraftFromPartial returns nil when FatSecret has no convincing match.
func DraftFromPartial(ctx context.Context, fs Foods, p PartialProduct, tz, barcode string, note Note) (*Draft, error) {
	day, meal, e := Resolve(tz, time.Now(), note.Meal, note.DateHint)
	if e != nil {
		return nil, e
	}
	// Below the review threshold: only the name is known to match.
	i := &Item{Name: p.Name, Query: p.SearchName, Amount: note.Amount, Unit: first(note.Unit, p.BasisUnit, "g"), AskAmount: note.Missing, Status: "pending", Source: "openfoodfacts.org", Confidence: .6, Barcode: barcode, LabelKcal: p.Kcal, LabelBasis: p.BasisUnit}
	for _, term := range []string{strings.TrimSpace(p.Brand + " " + p.SearchName), p.SearchName} {
		found, e := fs.Search(ctx, term)
		var fe *FSError
		if errors.As(e, &fe) {
			return nil, nil
		}
		if e != nil {
			return nil, e
		}
		for _, c := range found {
			if sameProduct(c.Title, p.SearchName, p.Brand) {
				i.Candidates = append(i.Candidates, c)
			}
		}
		if len(i.Candidates) > 0 {
			break
		}
	}
	if len(i.Candidates) == 0 {
		return nil, nil
	}
	if e = PickBest(ctx, fs, i); e != nil {
		return nil, e
	}
	if i.FoodID == "" || i.Mismatch != nil {
		return nil, nil
	}
	d := &Draft{Day: day, Meal: meal, Items: []*Item{i}, Kind: "barcode", Barcode: barcode}
	d.Refresh()
	return d, nil
}

// barcodeDraft asks the databases in order of cost: the user's own bindings,
// FatSecret, Open Food Facts. Only then it spends one LLM request on a web search.
// It returns nil when nobody knows the code.
func (a *App) barcodeDraft(ctx context.Context, u *User, code string, n Note) (*Draft, error) {
	bound, e := a.Store.BoundFood(u.ID, code)
	if e != nil {
		return nil, e
	}
	if d, e := a.knownDraft(ctx, bound, a.tz(u), code, n); d != nil || e != nil {
		return d, e
	}
	id, e := a.FS.Barcode(ctx, code)
	var fe *FSError
	if errors.As(e, &fe) {
		// The plan may not include barcodes; other sources can still know the product.
		slog.Warn("FatSecret отклонил поиск по штрих-коду", "code", fe.Code, "error", e)
	} else if e != nil {
		return nil, e
	}
	if d, e := a.knownDraft(ctx, id, a.tz(u), code, n); d != nil || e != nil {
		return d, e
	}
	return a.productDraft(ctx, code, a.tz(u), n)
}

// knownDraft returns nil if FatSecret no longer has the food, so the search goes on.
func (a *App) knownDraft(ctx context.Context, id, tz, code string, n Note) (*Draft, error) {
	if id == "" {
		return nil, nil
	}
	d, e := DraftFromFood(ctx, a.FS, id, tz, n)
	var fe *FSError
	if errors.As(e, &fe) && fe.Code == codeInvalidID {
		slog.Warn("продукт по штрих-коду недоступен в FatSecret", "code", fe.Code, "error", e)
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	d.Barcode, d.Items[0].Barcode = code, code
	return d, nil
}

// productDraft spends at most one LLM request: a translation of a name found in
// Open Food Facts or, if the product is not found there, a web search.
func (a *App) productDraft(ctx context.Context, code, tz string, n Note) (*Draft, error) {
	p, partial := a.OFF.Lookup(ctx, code)
	switch {
	case p != nil:
		if !Readable(p.Name) && !a.LLM.Translate(ctx, p) {
			return nil, nil
		}
	default:
		if partial != nil && Readable(partial.SearchName) {
			if d, e := DraftFromPartial(ctx, a.FS, *partial, tz, code, n); d != nil || e != nil {
				return d, e
			}
		}
		// The search prompt already asks for a readable name.
		if p = a.LLM.Lookup(ctx, code); p == nil || !Readable(p.Name) {
			return nil, nil
		}
	}
	return DraftFromProduct(ctx, a.FS, *p, tz, code, n)
}

// rememberBarcodes binds a code to the food the user confirmed, so that the next scan
// needs no search. A food marked as a mismatch is a stand-in, not the same product.
func (a *App) rememberBarcodes(user int64, d *Draft) {
	for _, i := range confirmedBarcodes(d) {
		if e := a.Store.BindBarcode(user, i.Barcode, i.FoodID); e != nil {
			slog.Error("не удалось запомнить штрих-код", "error", e)
		}
	}
}
func confirmedBarcodes(d *Draft) []*Item {
	var out []*Item
	for _, i := range d.Items {
		if i.Barcode != "" && i.Status == "written" && i.FoodID != "" && i.Mismatch == nil {
			out = append(out, i)
		}
	}
	return out
}
