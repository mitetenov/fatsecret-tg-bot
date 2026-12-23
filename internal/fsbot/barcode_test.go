package fsbot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

// A barcode costs at most one LLM request, and none when a database knows it.
func TestBarcodeSpendsAtMostOneRequest(t *testing.T) {
	const offKnown = `{"status":1,"product":{"product_name":"%","nutriments":{"energy-kcal_100g":60,"proteins_100g":3,"fat_100g":3.2,"carbohydrates_100g":4.7}}}`
	const web = `{"found":true,"name":"%","nutrition_basis":"100g","kcal_per_100":60,"protein_per_100":3,"fat_per_100":3.2,"carbs_per_100":4.7,"source":"example.org"}`
	name := func(template, s string) string {
		var out []byte
		for _, c := range []byte(template) {
			if c == '%' {
				out = append(out, s...)
			} else {
				out = append(out, c)
			}
		}
		return string(out)
	}
	const partial = `{"status":1,"product":{"product_name":"Oat Biscuit","brands":"Acme,Other","nutriments":{"energy-kcal_100g":400}}}`
	biscuit := func(title string, kcal int) string {
		b, _ := json.Marshal(Object{"foods_search": Object{"results": Object{"food": []Object{{"food_id": "9", "food_name": title, "servings": Object{"serving": Object{"serving_id": "1", "metric_serving_amount": 100, "metric_serving_unit": "g", "number_of_units": 100, "calories": kcal}}}}}}})
		return string(b)
	}
	for _, c := range []struct {
		title, off, llm, want string
		calls                 int
		fs                    string
	}{
		{"known", name(offKnown, "Milk"), "", "Milk", 0, `{}`},
		{"known, unreadable name", name(offKnown, "რძე"), `{"name":"Молоко"}`, "Молоко", 1, `{}`},
		{"known, translation failed", name(offKnown, "რძე"), `oops`, "", 1, `{}`},
		{"found in the web", `{"status":0}`, name(web, "Milk"), "Milk", 1, `{}`},
		{"found in the web, unreadable name", `{"status":0}`, name(web, "რძე"), "", 1, `{}`},
		{"name only, FatSecret has it", partial, "", "Oat Biscuit", 0, biscuit("Acme Oat Biscuit", 400)},
		{"name only, another product", partial, `{"found":false}`, "", 1, biscuit("Acme Chocolate Milk", 400)},
		{"name only, another brand", partial, `{"found":false}`, "", 1, biscuit("Other Oat Biscuit", 400)},
		{"name only, calories differ", partial, name(web, "Biscuit"), "Biscuit", 1, biscuit("Acme Oat Biscuit", 90)},
		{"not found anywhere", `{"status":0}`, `{"found":false}`, "", 1, `{}`},
	} {
		t.Run(c.title, func(t *testing.T) {
			calls := 0
			off := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, c.off) })
			llm := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": c.llm}}}})
			})
			fs := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, c.fs) })
			a := &App{FS: NewFatSecret("k", "s"), OFF: NewFoodFacts(), LLM: NewLLM(Config{TextModels: []string{"paid", "free"}})}
			a.FS.API, a.OFF.Endpoint, a.LLM.Endpoint = fs.URL, off.URL+"/", llm.URL
			d, e := a.productDraft(context.Background(), "4006381333931", "UTC", Note{Amount: 40})
			if e != nil {
				t.Fatal(e)
			}
			got := ""
			if d != nil {
				got = d.Items[0].Name
				if d.Items[0].Barcode != "4006381333931" {
					t.Error("barcode is lost")
				}
			}
			if got != c.want || calls != c.calls {
				t.Fatalf("name %q, calls %d", got, calls)
			}
		})
	}
}

func TestOpenFoodFactsRetriesOnlyFailures(t *testing.T) {
	for _, c := range []struct {
		title    string
		statuses []int
		calls    int
		found    bool
	}{
		{"recovers", []int{503, 200}, 2, true},
		{"down", []int{503, 503, 200}, 2, false},
		{"unknown code", []int{404, 200}, 1, false},
	} {
		t.Run(c.title, func(t *testing.T) {
			calls := 0
			server := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.statuses[calls])
				calls++
				io.WriteString(w, `{"status":1,"product":{"product_name":"Milk","nutriments":{"energy-kcal_100g":60,"proteins_100g":3,"fat_100g":3.2,"carbohydrates_100g":4.7}}}`)
			})
			off := &FoodFacts{HTTP: http.DefaultClient, Endpoint: server.URL + "/"}
			if p, _ := off.Lookup(context.Background(), "4006381333931"); (p != nil) != c.found || calls != c.calls {
				t.Fatal(p, calls)
			}
		})
	}
}
func TestOnlyConfirmedMatchIsRemembered(t *testing.T) {
	gap := .5
	d := &Draft{Items: []*Item{
		{FoodID: "1", Barcode: "111", Status: "written"},
		{FoodID: "2", Barcode: "222", Status: "written", Mismatch: &gap},
		{FoodID: "3", Barcode: "333", Status: "failed"},
		{FoodID: "4", Status: "written"},
	}}
	if got := confirmedBarcodes(d); len(got) != 1 || got[0].FoodID != "1" {
		t.Fatal(got)
	}
}
