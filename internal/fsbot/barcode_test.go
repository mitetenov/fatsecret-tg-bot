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
	for _, c := range []struct {
		title, off, llm, want string
		calls                 int
	}{
		{"known", name(offKnown, "Milk"), "", "Milk", 0},
		{"known, unreadable name", name(offKnown, "რძე"), `{"name":"Молоко"}`, "Молоко", 1},
		{"known, translation failed", name(offKnown, "რძე"), `oops`, "", 1},
		{"found in the web", `{"status":0}`, name(web, "Milk"), "Milk", 1},
		{"found in the web, unreadable name", `{"status":0}`, name(web, "რძე"), "", 1},
		{"not found anywhere", `{"status":0}`, `{"found":false}`, "", 1},
	} {
		t.Run(c.title, func(t *testing.T) {
			calls := 0
			off := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, c.off) })
			llm := testHTTP(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": c.llm}}}})
			})
			a := &App{OFF: NewFoodFacts(), LLM: NewLLM(Config{TextModels: []string{"paid", "free"}})}
			a.OFF.Endpoint, a.LLM.Endpoint = off.URL+"/", llm.URL
			p := a.product(context.Background(), "4006381333931")
			got := ""
			if p != nil {
				got = p.Name
			}
			if got != c.want || calls != c.calls {
				t.Fatalf("name %q, calls %d", got, calls)
			}
		})
	}
}
