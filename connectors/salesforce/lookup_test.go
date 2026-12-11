package salesforce

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/core"
)

func TestLookupBatchesEscapesAndExactness(t *testing.T) {
	var queries []string
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			return 200, `{"access_token":"token"}`
		}
		q := r.URL.Query().Get("q")
		queries = append(queries, q)
		if len(queries) == 1 {
			return 200, `{"done":true,"records":[{"Email":"o'brien@x.io","Amount":5},{"Email":"dup@x.io","Amount":1},{"Email":"dup@x.io","Amount":2}]}`
		}
		return 200, `{"done":false,"records":[]}`
	})}
	values := [][]any{{`o'brien@x.io`}, {"dup@x.io"}}
	for i := 0; i < 20; i++ {
		values = append(values, []any{"z" + strconv.Itoa(i)})
	}
	result, err := New(client).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: credentials, Resource: "Contact", Keys: []string{"Email"}, Values: values, Fields: []string{"Amount"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 || strings.Count(queries[0], " OR ") != 19 || strings.Count(queries[1], " OR ") != 1 ||
		!strings.Contains(queries[0], `Email = 'o\'brien@x.io'`) || !strings.HasSuffix(queries[0], " LIMIT 501") ||
		!strings.HasPrefix(queries[0], "SELECT Email, Amount FROM Contact WHERE (") {
		t.Fatalf("queries %q", queries)
	}
	m := result.Matches
	if m[0].Count != 1 || !m[0].Exact || m[1].Count != 2 || m[2].Count != 0 || !m[2].Exact || m[20].Exact || m[21].Exact {
		t.Fatalf("matches %#v", m)
	}
	if len(result.Rows) != 1 || result.Rows[0]["Amount"] != json.Number("5") {
		t.Fatalf("evidence %#v", result.Rows)
	}
}

func TestLookupLiteralsAndIDs(t *testing.T) {
	for value, want := range map[any]string{"a\\b\n": `'a\\b\n'`, true: "true", float64(3): "3", json.Number("1.50"): "1.50", nil: "null"} {
		if got, err := soqlLiteral(value); err != nil || got != want {
			t.Fatalf("%#v -> %q %v", value, got, err)
		}
	}
	if _, err := soqlLiteral(json.Number("1; DROP")); err == nil {
		t.Fatal("expected invalid number")
	}
	if !sameValue("001xx000003DGb2AAG", "001xx000003DGb2") {
		t.Fatal("15 and 18 character ids should match")
	}
	_, err := New(nil).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: credentials, Resource: "Contact", Keys: []string{"Email = 1 OR Id"}, Values: [][]any{{"x"}},
	})
	if err == nil {
		t.Fatal("expected invalid name error")
	}
}
