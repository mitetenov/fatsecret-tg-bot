package fsbot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// An open card older than this is treated as abandoned: a phrase starts a new one.
const revisableFor = time.Hour

// Change corrects one item of the open card. Index counts from zero.
type Change struct {
	Index                     int
	Action, Unit, Query, Name string
	Amount                    float64
}
type Revision struct {
	Meal, DateHint string
	Changes        []Change
	Add            []RecognizedItem
}

var errRevision = errors.New("правка не подходит к черновику")

// ParseUtterance reads an answer given with an open card: a correction or new food.
func ParseUtterance(raw string) (Recognition, error) {
	p, e := ExtractJSON(raw)
	if e != nil {
		return Recognition{}, e
	}
	if str(p["kind"]) != "edit" {
		return ParseRecognition(raw)
	}
	v := &Revision{Meal: strings.ToLower(str(p["meal"])), DateHint: strings.ToLower(str(p["date_hint"]))}
	if MealRU[v.Meal] == "" {
		v.Meal = ""
	}
	if v.DateHint != "today" && v.DateHint != "yesterday" {
		v.DateHint = ""
	}
	for _, raw := range list(p["edits"]) {
		m := obj(raw)
		c := Change{Index: int(num(m["item"])) - 1, Action: str(m["action"]), Query: strings.TrimSpace(str(m["query_en"])), Name: strings.TrimSpace(str(m["name_ru"]))}
		if n := round(num(m["amount"]), 2); n > 0 && n <= 100000 {
			c.Amount = n
			if unit := str(m["unit"]); unit != "" {
				c.Unit = normalizeUnit(unit)
			}
		}
		if c.Index < 0 || c.Action != "remove" && (c.Action != "amount" || c.Amount == 0) && (c.Action != "replace" || first(c.Query, c.Name) == "") {
			return Recognition{}, fmt.Errorf("модель вернула непонятную правку")
		}
		v.Changes = append(v.Changes, c)
	}
	if entries, ok := p["items"].([]any); ok {
		v.Add = recognizedItems(entries, "text")
	}
	if len(v.Changes) == 0 && len(v.Add) == 0 && v.Meal == "" && v.DateHint == "" {
		return Recognition{}, fmt.Errorf("модель вернула пустую правку")
	}
	return Recognition{Kind: "edit", Revision: v}, nil
}

// ApplyRevision changes the card only; the diary is still written by the button.
func ApplyRevision(ctx context.Context, fs Foods, d *Draft, v *Revision, tz string, recent []Candidate) error {
	removed := map[int]bool{}
	for _, c := range v.Changes {
		if c.Index < 0 || c.Index >= len(d.Items) {
			return errRevision
		}
		i := d.Items[c.Index]
		switch c.Action {
		case "remove":
			removed[c.Index] = true
		case "amount":
			i.SetAmount(c.Amount, c.Unit)
			if e := ApplyCandidate(ctx, fs, i, i.Chosen); e != nil {
				return e
			}
		case "replace":
			ri := RecognizedItem{Query: first(c.Query, c.Name), Name: first(c.Name, c.Query), Amount: i.Amount, Unit: i.Unit, Confidence: .8}
			if c.Amount > 0 {
				ri.Amount, ri.Unit = c.Amount, first(c.Unit, i.Unit)
			}
			next, e := BuildItem(ctx, fs, ri, recent)
			if e != nil {
				return e
			}
			next.AskAmount = i.AskAmount && c.Amount == 0
			next.Barcode = i.Barcode // the user corrects what the scanned product is
			d.Items[c.Index] = next
		}
	}
	kept := []*Item{}
	for p, i := range d.Items {
		if !removed[p] {
			kept = append(kept, i)
		}
	}
	for _, ri := range v.Add {
		i, e := BuildItem(ctx, fs, ri, recent)
		if e != nil {
			return e
		}
		kept = append(kept, i)
	}
	d.Items = kept
	d.Meal = first(v.Meal, d.Meal)
	if v.DateHint != "" {
		return ShiftDay(d, v.DateHint, tz)
	}
	return nil
}

// describeDraft tells the model what the open card contains.
func describeDraft(d *Draft) string {
	lines := []string{}
	for p, i := range d.Items {
		amount := fmt.Sprintf("%g %s", i.Amount, i.Unit)
		if i.AskAmount {
			amount = "количество ещё не указано"
		}
		lines = append(lines, fmt.Sprintf("%d. %s — %s", p+1, i.Label(), amount))
	}
	return strings.Join(lines, "\n") + "\nПриём пищи: " + d.Meal
}

func (a *App) openDraft(user int64) (int64, *Draft, error) {
	id, d, e := a.Store.LastDraft(user, time.Now().Add(-revisableFor).Unix())
	if e != nil || d == nil || !d.CanShift() {
		return 0, nil, e
	}
	return id, d, nil
}
func (a *App) revise(ctx context.Context, chat, note int64, u *User, id int64, v *Revision) error {
	d, e := a.Store.ClaimDraft(id, u.ID)
	if e != nil {
		return e
	}
	if d == nil || !d.CanShift() {
		if d != nil {
			a.releaseDraft(id, u.ID)
		}
		return a.TG.Edit(ctx, chat, note, "Эту карточку уже нельзя поправить. Напиши еду заново.", nil)
	}
	defer a.releaseDraft(id, u.ID)
	var recent []Candidate
	if len(v.Add) > 0 {
		recent = a.recentFoods(ctx, u)
	}
	if e = ApplyRevision(ctx, a.FS, d, v, a.tz(u), recent); errors.Is(e, errRevision) {
		return a.TG.Edit(ctx, chat, note, "Не понял, что поправить. Напиши, например: «творога 150 г», «убери овсянку» или «это был ужин».", nil)
	}
	if e != nil {
		return e
	}
	if len(d.Items) == 0 {
		if e = a.Store.DeleteDraft(id, u.ID); e == nil {
			e = a.TG.Edit(ctx, chat, d.CardMessageID, cancelled, Keyboard{Rows: [][]Button{}})
		}
	} else {
		e = a.saveCard(ctx, chat, id, u, d)
	}
	if e != nil {
		return e
	}
	if e = a.TG.Delete(ctx, chat, note); e != nil {
		slog.Warn("не удалось убрать служебное сообщение", "error", e)
	}
	return nil
}
