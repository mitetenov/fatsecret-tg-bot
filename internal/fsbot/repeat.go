package fsbot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const recentLimit = 8

// RecentKeyboard offers foods from the last days, newest first, and a whole meal
// eaten yesterday at this time. The diary itself is the only source: no copy is kept.
func RecentKeyboard(days []string, diary map[string][]DiaryEntry, meal string) Keyboard {
	k := Keyboard{Rows: [][]Button{}}
	if len(days) > 1 {
		same := 0
		for _, entry := range diary[days[1]] {
			if entry.Meal == meal {
				same++
			}
		}
		if same > 1 {
			k.Rows = append(k.Rows, []Button{{Text: fmt.Sprintf("🔁 Вчера, %s: всё сразу (%d)", MealRU[meal], same), Data: "rep:m:" + days[1] + ":" + meal}})
		}
	}
	seen := map[string]bool{}
	for _, day := range days {
		entries := diary[day]
		for p := len(entries) - 1; p >= 0; p-- {
			entry := entries[p]
			if seen[entry.FoodID] || len(seen) == recentLimit {
				continue
			}
			seen[entry.FoodID] = true
			k.Rows = append(k.Rows, []Button{{Text: short(first(entry.Name, "без названия"), 40), Data: "rep:e:" + day + ":" + entry.ID}})
		}
	}
	return k
}

// repeatItem restores the eaten amount of a diary entry as an editable draft item.
func repeatItem(ctx context.Context, fs Foods, entry DiaryEntry) (*Item, error) {
	i := &Item{Name: entry.Name, Query: entry.Name, Amount: 100, Unit: "g", Status: "pending", Confidence: 1, Candidates: []Candidate{{FoodID: entry.FoodID, Title: entry.Name}}}
	food, e := fs.Food(ctx, entry.FoodID)
	if e != nil {
		var fe *FSError
		if errors.As(e, &fe) {
			i.Error = "этот продукт больше недоступен в FatSecret"
			return i, nil
		}
		return nil, e
	}
	i.Candidates[0].Food = food
	i.AskAmount = true
	for _, s := range ParseServings(food) {
		if s.ID != entry.ServingID {
			continue
		}
		times := entry.Units / s.Units
		if grams := round(times*s.MetricAmount, 2); s.Metric() && grams > 0 {
			i.Amount, i.Unit = grams, s.MetricUnit
		} else {
			i.Amount, i.Unit, i.ManualServingID = round(times, 4), "piece", s.ID
		}
		i.AskAmount = false
	}
	return i, ApplyCandidate(ctx, fs, i, 0)
}

// DraftFromEntries repeats old entries today; nothing is written without a confirmation.
func DraftFromEntries(ctx context.Context, fs Foods, entries []DiaryEntry, tz string) (*Draft, error) {
	day, meal, e := Resolve(tz, time.Now(), "", "")
	if e != nil {
		return nil, e
	}
	d := &Draft{Day: day, Meal: meal, Kind: "repeat"}
	for _, entry := range entries {
		i, e := repeatItem(ctx, fs, entry)
		if e != nil {
			return nil, e
		}
		// Only a one-item card can ask for the amount; otherwise it needs a review.
		if i.AskAmount && len(entries) > 1 {
			i.AskAmount, i.Confidence = false, .6
		}
		d.Items = append(d.Items, i)
	}
	d.Refresh()
	return d, nil
}

func (a *App) recent(ctx context.Context, chat int64, u *User) error {
	today, meal, e := Resolve(a.tz(u), time.Now(), "", "")
	if e != nil {
		return e
	}
	start, e := time.Parse(time.DateOnly, today)
	if e != nil {
		return e
	}
	days, diary := []string{}, map[string][]DiaryEntry{}
	for back := range 3 {
		day := start.AddDate(0, 0, -back).Format(time.DateOnly)
		entries, e := a.FS.Entries(ctx, u, day)
		if e != nil {
			return a.diaryUnavailable(ctx, chat, u, e)
		}
		days, diary[day] = append(days, day), entries
	}
	k := RecentKeyboard(days, diary, meal)
	if len(k.Rows) == 0 {
		_, e = a.TG.Send(ctx, chat, "За последние три дня в дневнике пусто. Напиши или сфотографируй, что съел.", nil)
		return e
	}
	_, e = a.TG.Send(ctx, chat, "Что повторить? Покажу карточку, перед записью можно поправить.", k)
	return e
}
func (a *App) diaryUnavailable(ctx context.Context, chat int64, u *User, cause error) error {
	var fe *FSError
	if errors.As(cause, &fe) && fe.TokenInvalid() {
		if e := a.Store.InvalidateLink(u.ID); e != nil {
			return e
		}
		return a.askLink(ctx, chat, "FatSecret отозвал доступ к дневнику. Привяжи аккаунт заново — это минута.")
	}
	_, e := a.TG.Send(ctx, chat, "FatSecret сейчас не отдаёт дневник. Попробуй через минуту.", nil)
	return e
}

// repeat handles "m:<day>:<meal>" and "e:<day>:<entry id>".
func (a *App) repeat(ctx context.Context, chat int64, u *User, arg string) error {
	parts := strings.Split(arg, ":")
	if len(parts) != 3 {
		return nil
	}
	entries, e := a.FS.Entries(ctx, u, parts[1])
	if e != nil {
		return a.diaryUnavailable(ctx, chat, u, e)
	}
	picked := []DiaryEntry{}
	for _, entry := range entries {
		if parts[0] == "m" && entry.Meal == parts[2] || parts[0] == "e" && entry.ID == parts[2] {
			picked = append(picked, entry)
		}
	}
	if len(picked) == 0 {
		_, e = a.TG.Send(ctx, chat, "Этой записи в дневнике уже нет. Обновить список: /recent", nil)
		return e
	}
	note, e := a.TG.Send(ctx, chat, "Собираю…", nil)
	if e != nil {
		return e
	}
	d, e := DraftFromEntries(ctx, a.FS, picked, a.tz(u))
	if e != nil {
		return e
	}
	return a.show(ctx, chat, note, u, d)
}
