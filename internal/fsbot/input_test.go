package fsbot

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSplitBarcode(t *testing.T) {
	for in, want := range map[string][2]string{
		"4006381333931":              {"4006381333931", ""},
		"4006381333932":              {"4006381333932", ""}, // a typo is reported, not sent to the LLM
		"4 006381 333931":            {"4006381333931", ""},
		"4006381333931 50 г":         {"4006381333931", "50 г"},
		"4006381333931, 40г на обед": {"4006381333931", "40г на обед"},
		"4006381333932 50 г":         {},
		"20261223 овсянка":           {},
		"10 200 300":                 {},
		"овсянка 60 г":               {},
	} {
		if code, note := SplitBarcode(in); code != want[0] || note != want[1] {
			t.Errorf("%q: %q %q", in, code, note)
		}
	}
}
func TestParseNote(t *testing.T) {
	for in, want := range map[string]Note{
		"":                       {Amount: 100, Missing: true},
		"40":                     {Amount: 40},
		"40 грамм":               {Amount: 40, Unit: "g"},
		"Съел 37,5 г на завтрак": {Amount: 37.5, Unit: "g", Meal: "breakfast"},
		"вчера 200мл":            {Amount: 200, Unit: "ml", DateHint: "yesterday"},
		"2 шт.":                  {Amount: 2, Unit: "piece"},
		"половина":               {Amount: 100, Missing: true},
		"пачка 200 г, съел 50 г": {Amount: 100, Missing: true},
		"жирность 5%":            {Amount: 100, Missing: true},
		"2 гранолы":              {Amount: 100, Missing: true},
		"0 г":                    {Amount: 100, Missing: true},
	} {
		if got := ParseNote(in); got != want {
			t.Errorf("%q: %+v", in, got)
		}
	}
}
func testFood() Object {
	return Object{"food_name": "Cookie", "servings": Object{"serving": []any{
		Object{"serving_id": "1", "serving_description": "100 g", "metric_serving_amount": 100, "metric_serving_unit": "g", "number_of_units": 100, "calories": 400},
		Object{"serving_id": "2", "serving_description": "1 cookie", "metric_serving_amount": 10, "metric_serving_unit": "g", "number_of_units": 1, "calories": 40}}}}
}
func TestBarcodeNoteReachesDraft(t *testing.T) {
	f := &fakeFoods{food: testFood()}
	d, e := DraftFromFood(context.Background(), f, "42", "UTC", ParseNote("40 г на обед"))
	if e != nil || d.Items[0].Units != 40 || d.Items[0].Kcal != 160 || d.Meal != "lunch" || d.NeedsReview {
		t.Fatal(d, e)
	}
	d, e = DraftFromFood(context.Background(), f, "42", "UTC", ParseNote("половина пачки"))
	if e != nil || !d.Items[0].AskAmount {
		t.Fatal("unread amount must be asked", d, e)
	}
	r, e := WriteDraft(context.Background(), f, d, &User{}, func() error { return nil }, func(string) error { return nil })
	if e != nil || len(r.Failed) != 1 || len(f.calls) != 0 {
		t.Fatal("a guessed amount must never be written", r, e)
	}
}
func TestPiecesPreferCountableServing(t *testing.T) {
	food := testFood()
	i := &Item{Amount: 2, Unit: "piece", Confidence: .9, Candidates: []Candidate{{FoodID: "42", Food: food}}}
	if e := ApplyCandidate(context.Background(), &fakeFoods{}, i, 0); e != nil || i.Kcal != 80 || i.PieceGuess {
		t.Fatal(i, e)
	}
	obj(food["servings"])["serving"] = list(obj(food["servings"])["serving"])[0]
	if e := ApplyCandidate(context.Background(), &fakeFoods{}, i, 0); e != nil || !i.PieceGuess {
		t.Fatal(i, e)
	}
	d := &Draft{Items: []*Item{i}}
	d.Refresh()
	if !d.NeedsReview || !strings.Contains(RenderDraft(d, "2026-12-23"), "вес одной штуки") {
		t.Fatal(d)
	}
}
func TestPendingQuestionDoesNotSwallowFood(t *testing.T) {
	photo := &Message{Photos: []Photo{{FileID: "x"}}}
	for _, c := range []struct {
		kind, text string
		m          *Message
		linked     bool
		want       bool
	}{
		{"amount", "150 г", &Message{}, true, false},
		{"amount", "-5", &Message{}, true, false},
		{"amount", "творог и чай", &Message{}, true, true},
		{"amount", "4006381333931", &Message{}, true, true},
		{"portions", "", photo, true, true},
		{"tz", "по умолчанию", &Message{}, true, false},
		{"tz", "Europe/Berlin", &Message{}, true, false},
		{"tz", "творог 200 г", &Message{}, true, true},
		{"tz", "4006381333931", &Message{}, true, true},
		{"pin", "123456", &Message{}, true, false},
		{"pin", "", photo, false, false},
		{"label", "", photo, true, false}, // the pending barcode must stay attached
	} {
		if got := startsNewFood(dialogue{Kind: c.kind}, c.m, c.text, c.linked); got != c.want {
			t.Errorf("%s %q: %v", c.kind, c.text, got)
		}
	}
}
func TestImageID(t *testing.T) {
	for raw, want := range map[string]string{
		`{"photo":[{"file_id":"small"},{"file_id":"big"}]}`:            "big",
		`{"document":{"file_id":"doc","mime_type":"image/png"}}`:       "doc",
		`{"document":{"file_id":"doc","mime_type":"application/pdf"}}`: "",
		`{"text":"чай"}`: "",
	} {
		var m Message
		if e := json.Unmarshal([]byte(raw), &m); e != nil || m.ImageID() != want {
			t.Errorf("%s: %q %v", raw, m.ImageID(), e)
		}
	}
}
func TestAnswerIgnoresExpiredQuery(t *testing.T) {
	code := 400
	s := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(Object{"ok": false, "error_code": code, "description": "Bad Request: query is too old"})
	})
	tg := NewTelegram("token")
	tg.Base = s.URL
	if e := tg.Answer(context.Background(), &Callback{ID: "1"}, ""); e != nil {
		t.Fatal(e)
	}
	code = 401
	if tg.Answer(context.Background(), &Callback{ID: "1"}, "") == nil {
		t.Fatal("other failures must stay visible")
	}
}
