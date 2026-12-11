package linear

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/core"
)

const lookupNode = `{"data":{"__type":{"fields":[{"name":"id","type":{"kind":"SCALAR","name":"ID"}},{"name":"team","type":{"kind":"OBJECT","name":"Team"}},{"name":"estimate","type":{"kind":"SCALAR","name":"Float"}}]}}}`

func lookupClient(t *testing.T, more bool, batches *[]int) *http.Client {
	return &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		var c call
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Fatal(err)
		}
		switch string(c.Variables["name"]) {
		case `"Query"`:
			return 200, querySchema
		case `"IssueConnection"`:
			return 200, linkSchema
		case `"Issue"`:
			return 200, lookupNode
		}
		var first int
		_ = json.Unmarshal(c.Variables["first"], &first)
		var filter struct {
			ID struct {
				In []string `json:"in"`
			} `json:"id"`
		}
		_ = json.Unmarshal(c.Variables["filter"], &filter)
		if first != len(filter.ID.In) || !strings.Contains(c.Query, "$filter: IssueFilter") || !strings.Contains(c.Query, "nodes { id team { id } }") {
			t.Fatalf("bad lookup %s %v", c.Query, c.Variables)
		}
		*batches = append(*batches, first)
		if filter.ID.In[0] != "id-0" {
			return 200, `{"data":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}`
		}
		return 200, fmt.Sprintf(`{"data":{"issues":{"nodes":[{"id":"id-0","team":{"id":"t1"}},{"id":"id-1","team":null}],"pageInfo":{"hasNextPage":%t}}}}`, more)
	})}
}

func TestLookupBatchesExactnessAndEvidence(t *testing.T) {
	var batches []int
	values := make([][]any, 150)
	for i := range values {
		values[i] = []any{fmt.Sprintf("id-%d", i)}
	}
	result, err := New(lookupClient(t, false, &batches)).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: map[string]string{"api_key": "linear-token"}, Resource: "issues", Keys: []string{"id"}, Values: values, Fields: []string{"teamId"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 || batches[0] != 100 || batches[1] != 50 {
		t.Fatalf("batches %v", batches)
	}
	m := result.Matches
	if m[0].Count != 1 || !m[0].Exact || m[1].Count != 1 || m[2].Count != 0 || !m[2].Exact || m[120].Count != 0 {
		t.Fatalf("matches %#v", m[:3])
	}
	if len(result.Rows) != 2 || result.Rows[0]["teamId"] != "t1" || result.Rows[1]["teamId"] != nil {
		t.Fatalf("evidence %#v", result.Rows)
	}
}

func TestLookupFullPageIsNotExact(t *testing.T) {
	var batches []int
	result, err := New(lookupClient(t, true, &batches)).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: map[string]string{"api_key": "linear-token"}, Resource: "issues", Keys: []string{"id"}, Values: [][]any{{"id-0"}}, Fields: []string{"teamId"},
	})
	if err != nil || result.Matches[0].Exact {
		t.Fatalf("%v %#v", err, result.Matches)
	}
}

func TestLookupOnlyById(t *testing.T) {
	_, err := New(nil).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: map[string]string{"api_key": "linear-token"}, Resource: "issues", Keys: []string{"name"}, Values: [][]any{{"x"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}
