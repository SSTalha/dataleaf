package velosity

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func newReader(fn func(*http.Request) *http.Response) reader {
	return New(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) { return fn(r), nil })}).(reader)
}

func TestDescribeExposesEveryExtractableOperationWithItsFields(t *testing.T) {
	catalog, err := reader{}.Describe(t.Context(), core.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Resources) != 10 || !slices.Contains(catalog.Recommended, "list_customers") {
		t.Fatalf("resources %d, recommended %v", len(catalog.Resources), catalog.Recommended)
	}
	for _, resource := range catalog.Resources {
		op, ok := operations[resource.Name]
		if !ok || !resource.Described || resource.Sync.Mode != core.SyncFull || resource.Label == "" {
			t.Fatalf("%s is not described as a full-refresh operation", resource.Name)
		}
		seen := map[string]bool{}
		for _, field := range resource.Fields {
			if _, ok := op.fields[field.Name]; !ok || seen[field.Name] {
				t.Fatalf("%s.%s is unknown or repeated", resource.Name, field.Name)
			}
			if strings.TrimSpace(field.Description) == "" {
				t.Fatalf("%s.%s has no description; a tool cannot expose a property without one", resource.Name, field.Name)
			}
			seen[field.Name] = true
		}
	}
}

func TestDescribeLinksSharedIdentifiersAndDeclaredOddities(t *testing.T) {
	catalog, _ := reader{}.Describe(t.Context(), core.DescribeRequest{})
	links := map[string]string{}
	for _, resource := range catalog.Resources {
		for _, ref := range resource.References {
			links[resource.Name+">"+ref.Target] = strings.Join(ref.Fields, ",") + "=" + strings.Join(ref.TargetFields, ",")
		}
	}
	want := map[string]string{
		"list_quotes>list_customers":           "customerID=customerID",
		"list_invoices>list_sales_orders":      "salesOrderID=salesOrderID",
		"list_products>list_product_families":  "familyID=familyID",
		"get_quote_status_history>list_quotes": "primaryKeyID=salesQuoteID",
	}
	for link, keys := range want {
		if links[link] != keys {
			t.Errorf("%s: got %q want %q", link, links[link], keys)
		}
	}
}

func TestTestReportsStatuses(t *testing.T) {
	for _, status := range []int{200, 401, 403} {
		err := newReader(func(r *http.Request) *http.Response {
			if r.URL.Path != "/v1/products" {
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			return reply(status, `[]`)
		}).Test(t.Context(), map[string]string{"api_key": " key "})
		var got *upstream.StatusError
		if status == 200 && err != nil || status != 200 && (!errors.As(err, &got) || got.Code != status) {
			t.Fatalf("status %d: %v", status, err)
		}
	}
	if err := (reader{}).Test(t.Context(), map[string]string{"api_key": "two words"}); !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}

func lookup(t *testing.T, fn func(*http.Request) *http.Response, resource string, keys []string, values [][]any, fields ...string) core.LookupResult {
	t.Helper()
	result, err := newReader(fn).Lookup(t.Context(), core.LookupRequest{
		Credentials: map[string]string{"api_key": "key"}, Resource: resource, Keys: keys, Values: values, Fields: fields,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLookupFetchesRecordsByIdentifier(t *testing.T) {
	var paths []string
	result := lookup(t, func(r *http.Request) *http.Response {
		paths = append(paths, r.URL.EscapedPath())
		switch r.URL.Path {
		case "/v1/customers/c1":
			return reply(200, `{"customerID":"C1","name":"Acme"}`)
		case "/v1/customers/gone":
			return reply(404, ``)
		case "/v1/customers/empty":
			return reply(200, ``)
		case "/v1/customers/other":
			return reply(200, `{"customerID":"different"}`)
		}
		return reply(200, `{"customerID":"a/b"}`)
	}, "list_customers", []string{"customerID"}, [][]any{{"c1"}, {"gone"}, {"empty"}, {"other"}, {".."}, {"a/b"}}, "name")
	want := []core.Match{
		{Key: []any{"c1"}, Count: 1, Exact: true}, {Key: []any{"gone"}, Exact: true}, {Key: []any{"empty"}, Exact: true},
		{Key: []any{"other"}, Exact: true}, {Key: []any{".."}}, {Key: []any{"a/b"}, Count: 1, Exact: true},
	}
	if !slices.EqualFunc(result.Matches, want, func(a, b core.Match) bool {
		return a.Count == b.Count && a.Exact == b.Exact && a.Key[0] == b.Key[0]
	}) {
		t.Fatalf("matches %+v", result.Matches)
	}
	if !slices.Contains(paths, "/v1/customers/a%2Fb") || len(result.Rows) != 2 || result.Rows[0]["name"] != "Acme" {
		t.Fatalf("paths %v rows %v", paths, result.Rows)
	}
}

func TestLookupByOtherKeysUsesTheListing(t *testing.T) {
	list := func(body string) func(*http.Request) *http.Response {
		return func(r *http.Request) *http.Response { return reply(200, body) }
	}
	body := `[{"customerID":"1","country":"DE"},{"customerID":"2","country":"DE"},{"customerID":"3","country":"FR"}]`
	keys, values := []string{"country"}, [][]any{{"FR"}, {"DE"}, {"US"}}
	paged := lookup(t, list(body), "list_customers", keys, values, "customerID")
	if paged.Matches[0].Count != 1 || paged.Matches[1].Count != 2 || paged.Matches[2].Count != 0 {
		t.Fatalf("counts %+v", paged.Matches)
	}
	if paged.Matches[0].Exact || paged.Note == "" || len(paged.Rows) != 1 || paged.Rows[0]["customerID"] != "3" {
		t.Fatalf("a paged listing cannot prove absence; evidence is for single matches: %+v", paged)
	}
	whole := lookup(t, list(body), "list_products", []string{"customerID"}, [][]any{{"2"}, {"9"}})
	if !whole.Matches[0].Exact || !whole.Matches[1].Exact || whole.Matches[0].Count != 1 {
		t.Fatalf("a whole listing is exact: %+v", whole.Matches)
	}
}
