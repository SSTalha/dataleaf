package hubspot

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/core"
)

func TestLookupBatchesExactnessAndEvidence(t *testing.T) {
	var groupCounts []int
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.URL.Path == "/crm/v3/properties/contacts" {
			return 200, `{"results":[{"name":"email","type":"string"},{"name":"age","type":"number"}]}`
		}
		var body struct {
			Groups []struct {
				Filters []map[string]string `json:"filters"`
			} `json:"filterGroups"`
			Limit int `json:"limit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Limit != 200 {
			t.Fatalf("bad search %v %#v", err, body)
		}
		groupCounts = append(groupCounts, len(body.Groups))
		if body.Groups[0].Filters[0]["operator"] != "EQ" || body.Groups[0].Filters[0]["propertyName"] != "email" {
			t.Fatalf("filters %#v", body.Groups[0].Filters)
		}
		if body.Groups[0].Filters[0]["value"] == "a@x.io" { // first batch: one hit for a, two for b, page full
			return 200, `{"results":[{"properties":{"email":"A@x.io","age":"7"}},{"properties":{"email":"b@x.io","age":"1"}},{"properties":{"email":"b@x.io","age":"2"}}],"paging":{"next":{"after":"x"}}}`
		}
		return 200, `{"results":[]}`
	})}
	values := [][]any{{"a@x.io"}, {"b@x.io"}}
	for i := 0; i < 5; i++ {
		values = append(values, []any{"z" + strconv.Itoa(i)})
	}
	result, err := New(client).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: map[string]string{"access_token": "private"}, Resource: "contacts",
		Keys: []string{"email"}, Values: values, Fields: []string{"age"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(groupCounts) != 2 || groupCounts[0] != 5 || groupCounts[1] != 2 {
		t.Fatalf("batches %v", groupCounts)
	}
	m := result.Matches
	if m[0].Count != 1 || m[1].Count != 2 || m[0].Exact || m[2].Count != 0 || m[2].Exact || !m[5].Exact || !m[6].Exact {
		t.Fatalf("matches %#v", m)
	}
	if len(result.Rows) != 1 || result.Rows[0]["age"] != json.Number("7") {
		t.Fatalf("evidence %#v", result.Rows)
	}
}

func TestLookupRejectsUnsafeNames(t *testing.T) {
	_, err := New(nil).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: map[string]string{"access_token": "private"}, Resource: "contacts",
		Keys: []string{"a/b"}, Values: [][]any{{"x"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}
