package fsbot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func cardDraft(t *testing.T) (*fakeFoods, *Draft) {
	t.Helper()
	f := &fakeFoods{food: testFood(), found: []Candidate{{FoodID: "9", Title: "Cheese", Food: testFood()}}}
	d := &Draft{Day: "2026-12-23", Meal: "lunch"}
	for _, name := range []string{"творог", "овсянка"} {
		i := &Item{Name: name, Amount: 200, Unit: "g", Status: "pending", Confidence: .9, Candidates: []Candidate{{FoodID: "1", Title: "Found " + name, Food: testFood()}}}
		if e := ApplyCandidate(context.Background(), f, i, 0); e != nil {
			t.Fatal(e)
		}
		d.Items = append(d.Items, i)
	}
	d.Refresh()
	return f, d
}
func TestCardWording(t *testing.T) {
	_, d := cardDraft(t)
	s := RenderDraft(d, "2026-12-23")
	for _, want := range []string{"1. <b>творог → Found творог</b> — 200 г", "Итого: 1600 ккал</b> · обед, сегодня"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "веренность") || strings.Contains(s, "2026") {
		t.Error("noise in the card", s)
	}
	if got := []string{dayLabel("2026-12-22", "2026-12-23"), dayLabel("2026-12-31", "2027-01-02")}; got[0] != "вчера" || got[1] != "31 декабря" {
		t.Error(got)
	}
	d.Items[0].Status, d.Items[1].Status = "written", "failed"
	if s = RenderWritten(d, "2026-12-23"); !strings.Contains(s, "• творог → Found творог — 200 г, 800 ккал") || strings.Contains(s, "овсянка") {
		t.Error(s)
	}
}
func keys(k Keyboard) string { b, _ := json.Marshal(k); return string(b) }
func TestAmountButtons(t *testing.T) {
	_, d := cardDraft(t)
	if strings.Contains(keys(DraftKeyboard(1, d)), ":a:") {
		t.Error("amounts belong to a single item card")
	}
	if !strings.Contains(keys(ItemKeyboard(1, 1, d)), "1:u:1") {
		t.Error("no remove button")
	}
	d.Items = d.Items[:1]
	i := d.Items[0]
	i.Amount = 100
	k := keys(DraftKeyboard(1, d))
	if !strings.Contains(k, `"1:a:0.150g"`) || !strings.Contains(k, "• 100 г") || !strings.Contains(k, "1:w:") || strings.Contains(keys(ItemKeyboard(1, 0, d)), "1:u:") {
		t.Error(k)
	}
	i.AskAmount = true
	if k = keys(DraftKeyboard(1, d)); strings.Contains(k, "1:w:") || strings.Contains(k, "•") {
		t.Error("nothing to write before the amount is known", k)
	}
	i.SetAmount(2, "piece")
	if k = keys(DraftKeyboard(1, d)); !strings.Contains(k, `"1:a:0.2"`) || !strings.Contains(k, "• 2 шт") {
		t.Error(k)
	}
	for _, row := range DraftKeyboard(1, d).Rows {
		for _, b := range row {
			if _, _, _, e := ParseCallback(b.Data); e != nil {
				t.Error(b, e)
			}
		}
	}
}
func TestParseUtterance(t *testing.T) {
	r, e := ParseUtterance(`{"kind":"edit","edits":[{"item":1,"action":"amount","amount":150,"unit":"g"},{"item":2,"action":"remove"}],"meal":"dinner"}`)
	if e != nil || r.Revision == nil || len(r.Revision.Changes) != 2 || r.Revision.Meal != "dinner" || r.Revision.Changes[0].Unit != "g" {
		t.Fatal(r, e)
	}
	if r, e = ParseUtterance(`{"kind":"text","items":[{"query_en":"tea","name_ru":"чай","amount":200,"unit":"ml"}]}`); e != nil || r.Revision != nil || len(r.Items) != 1 {
		t.Fatal(r, e)
	}
	for _, bad := range []string{`{"kind":"edit"}`, `{"kind":"edit","edits":[{"item":0,"action":"remove"}]}`, `{"kind":"edit","edits":[{"item":1,"action":"amount"}]}`, `{"kind":"edit","edits":[{"item":1,"action":"explode"}]}`} {
		if _, e = ParseUtterance(bad); e == nil {
			t.Error("accepted", bad)
		}
	}
	for _, schema := range []string{recognitionSchemaJSON, utteranceSchemaJSON} {
		if !json.Valid([]byte(schema)) {
			t.Error("invalid schema")
		}
	}
}
func TestApplyRevision(t *testing.T) {
	ctx := context.Background()
	f, d := cardDraft(t)
	v := &Revision{Meal: "dinner", Changes: []Change{{Index: 0, Action: "remove"}, {Index: 1, Action: "amount", Amount: 150, Unit: "g"}}, Add: []RecognizedItem{{Query: "cheese", Name: "сыр", Amount: 30, Unit: "g", Confidence: .9}}}
	if e := ApplyRevision(ctx, f, d, v, "UTC", nil); e != nil || len(d.Items) != 2 || d.Items[0].Name != "овсянка" || d.Items[0].Kcal != 600 || d.Items[1].Name != "сыр" || d.Items[1].Kcal != 120 || d.Meal != "dinner" {
		t.Fatal(d, e)
	}
	if e := ApplyRevision(ctx, f, d, &Revision{Changes: []Change{{Index: 0, Action: "replace", Query: "cheese", Name: "сыр"}}}, "UTC", nil); e != nil || d.Items[0].Name != "сыр" || d.Items[0].Amount != 150 {
		t.Fatal("replacement keeps the amount", d.Items[0], e)
	}
	if e := ApplyRevision(ctx, f, d, &Revision{Changes: []Change{{Index: 7, Action: "remove"}}}, "UTC", nil); !errors.Is(e, errRevision) {
		t.Fatal(e)
	}
}
func TestTimezoneButtonsAreValid(t *testing.T) {
	for _, tz := range timezones {
		if _, e := LoadTimezone(tz[1]); e != nil {
			t.Error(tz, e)
		}
	}
}
func TestCaptionOverridesEstimatedAmount(t *testing.T) {
	r := Recognition{Items: []RecognizedItem{{Name: "суп", Amount: 450, Unit: "g"}}}
	if applyCaption(&r, "съел 200 г на обед"); r.Items[0].Amount != 200 || r.Items[0].Meal != "lunch" {
		t.Fatal(r)
	}
	if applyCaption(&r, "вкусный"); r.Items[0].Amount != 200 {
		t.Fatal(r)
	}
}
func TestRepeatFromDiary(t *testing.T) {
	f := &fakeFoods{food: testFood()}
	entries := []DiaryEntry{{ID: "1", FoodID: "7", ServingID: "1", Meal: "lunch", Name: "Сыр", Units: 40}, {ID: "2", FoodID: "8", ServingID: "2", Meal: "lunch", Name: "Cookie", Units: 3}}
	d, e := DraftFromEntries(context.Background(), f, entries, "UTC")
	if e != nil || d.Items[0].Amount != 40 || d.Items[0].Kcal != 160 || d.Items[1].Kcal != 120 || d.NeedsReview || len(f.calls) != 0 {
		t.Fatal(d, e)
	}
	entries[0].ServingID = "gone"
	if d, e = DraftFromEntries(context.Background(), f, entries[:1], "UTC"); e != nil || !d.Items[0].AskAmount {
		t.Fatal("unknown serving must ask for the amount", d, e)
	}
	days := []string{"2026-12-23", "2026-12-22", "2026-12-21"}
	k := keys(RecentKeyboard(days, map[string][]DiaryEntry{"2026-12-22": entries, "2026-12-21": entries}, "lunch"))
	if !strings.Contains(k, "rep:m:2026-12-22:lunch") || strings.Count(k, "rep:e:") != 2 || strings.Index(k, "Cookie") > strings.Index(k, "Сыр") {
		t.Fatal(k)
	}
}
