package hookbase

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
)

// The field names PATCH /api/filters/:id reads (api/src/routes/filters.ts). The handler has no
// strict schema: a key it does not read is dropped without an error.
var updateFilterFields = []string{"name", "description", "conditions", "logic", "isActive"}

func TestUpdateFilterParamsFieldNames(t *testing.T) {
	params := &UpdateFilterParams{
		Name: Ptr("n"), Description: Ptr("d"), Logic: Ptr("AND"), IsActive: Ptr(true),
		Conditions: []FilterCondition{{Field: "type", Operator: "equals", Value: "push"}},
	}
	want := append([]string(nil), updateFilterFields...)
	sort.Strings(want)
	if got := jsonKeys(t, params); !equalStrings(got, want) {
		t.Errorf("UpdateFilterParams sends %v, want %v", got, want)
	}
}

// isActive must be a boolean: the API answers 400 to anything else, null included. So false has
// to travel (it is how a filter is turned off) and nil has to be left out.
func TestUpdateFilterParamsIsActive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params UpdateFilterParams
		want   string
	}{
		{"false", UpdateFilterParams{IsActive: Ptr(false)}, `{"isActive":false}`},
		{"true", UpdateFilterParams{IsActive: Ptr(true)}, `{"isActive":true}`},
		{"nil", UpdateFilterParams{Name: Ptr("n")}, `{"name":"n"}`},
	} {
		b, err := json.Marshal(tc.params)
		if err != nil {
			t.Fatalf("%s: marshal: %v", tc.name, err)
		}
		if string(b) != tc.want {
			t.Errorf("%s: sent %s, want %s", tc.name, b, tc.want)
		}
	}
}

func TestFilterIsActiveRoundTrip(t *testing.T) {
	var patched string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "PATCH":
			b, _ := io.ReadAll(r.Body)
			patched = string(b)
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.URL.Path == "/api/filters":
			_, _ = w.Write([]byte(`{"filters":[{"id":"f_1","conditions":"[]","logic":"AND","isActive":false}],` +
				`"pagination":{"total":1,"page":1,"pageSize":20}}`))
		default:
			_, _ = w.Write([]byte(`{"filter":{"id":"f_1","conditions":"[]","logic":"AND","isActive":true}}`))
		}
	}))
	defer server.Close()
	client := New("test_key", WithBaseURL(server.URL))
	ctx := context.Background()

	page, err := client.Filters.List(ctx, nil)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Data) != 1 || page.Data[0].IsActive.Bool() {
		t.Fatalf("List decoded %+v, want one filter with IsActive false", page.Data)
	}
	got, err := client.Filters.Get(ctx, "f_1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !got.IsActive.Bool() {
		t.Fatalf("Get decoded IsActive false, want true")
	}
	if err := client.Filters.Update(ctx, "f_1", &UpdateFilterParams{IsActive: Ptr(false)}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if patched != `{"isActive":false}` {
		t.Fatalf("Update sent %s, want {\"isActive\":false}", patched)
	}
}
