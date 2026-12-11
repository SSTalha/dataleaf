package linear

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	rootsSchema = `{"data":{"__type":{"fields":[
	 {"name":"issues","args":[{"name":"filter","type":{"kind":"INPUT_OBJECT","name":"IssueFilter"}}],"type":{"kind":"OBJECT","name":"IssueConnection"}},
	 {"name":"issueLabels","args":[],"type":{"kind":"OBJECT","name":"LabelConnection"}},
	 {"name":"teams","args":[],"type":{"kind":"OBJECT","name":"TeamConnection"}},
	 {"name":"issue","args":[{"name":"id","type":{"kind":"NON_NULL","ofType":{"kind":"SCALAR","name":"String"}}}],"type":{"kind":"OBJECT","name":"Issue"}},
	 {"name":"viewer","args":[],"type":{"kind":"OBJECT","name":"User"}}]}}}`
	issueNodes = `{"data":{"__type":{"fields":[
	 {"name":"id","type":{"kind":"NON_NULL","ofType":{"kind":"SCALAR","name":"ID"}},"description":"The id"},
	 {"name":"estimate","type":{"kind":"SCALAR","name":"Float"}},
	 {"name":"priority","type":{"kind":"SCALAR","name":"Int"}},
	 {"name":"createdAt","type":{"kind":"SCALAR","name":"DateTime"}},
	 {"name":"updatedAt","type":{"kind":"SCALAR","name":"DateTime"}},
	 {"name":"dueDate","type":{"kind":"SCALAR","name":"TimelessDate"}},
	 {"name":"meta","type":{"kind":"SCALAR","name":"JSON"}},
	 {"name":"team","type":{"kind":"OBJECT","name":"Team"}},
	 {"name":"comments","type":{"kind":"OBJECT","name":"CommentConnection"}}]}}}`
	teamNodes = `{"data":{"__type":{"fields":[{"name":"id","type":{"kind":"SCALAR","name":"ID"}},{"name":"name","type":{"kind":"SCALAR","name":"String"}}]}}}`
)

func linearClient(t *testing.T) *http.Client {
	return &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		var c call
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.Contains(c.Query, "organization"):
			return 200, `{"data":{"organization":{"id":"org-1"}}}`
		}
		switch string(c.Variables["name"]) {
		case `"Query"`:
			return 200, rootsSchema
		case `"IssueConnection"`, `"TeamConnection"`:
			return 200, linkSchema
		case `"Issue"`:
			return 200, issueNodes
		case `"Team"`:
			return 200, teamNodes
		}
		t.Fatalf("unexpected query %s", c.Query)
		return 500, ""
	})}
}

func linearDescribe(t *testing.T, resources ...string) core.Catalog {
	t.Helper()
	catalog, err := New(linearClient(t)).(core.Describer).Describe(context.Background(), core.DescribeRequest{
		Credentials: map[string]string{"api_key": "linear-token"}, Resources: resources,
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestDescribeListsAllAndDescribesRecommended(t *testing.T) {
	catalog := linearDescribe(t)
	names := []string{}
	for _, r := range catalog.Resources {
		names = append(names, r.Name)
	}
	if got := strings.Join(names, ","); got != "issues,teams,issueLabels" { // recommended first, no required-argument roots
		t.Fatalf("resources %s", got)
	}
	if got := strings.Join(catalog.Recommended, ","); got != "issues,teams" {
		t.Fatalf("recommended %s", got)
	}
	if !catalog.Resources[0].Described || catalog.Resources[2].Described || catalog.Resources[2].Label != "Issue labels" {
		t.Fatalf("resources %#v", catalog.Resources)
	}
}

func TestDescribeFieldsAndSyncTier(t *testing.T) {
	catalog := linearDescribe(t, "issues", "TEAMS")
	issues, teams := catalog.Resources[0], catalog.Resources[1]
	types := map[string]string{}
	for _, f := range issues.Fields {
		types[f.Name] = f.Type
	}
	want := map[string]string{"id": "text", "estimate": "decimal", "priority": "integer", "createdAt": "datetime", "dueDate": "date", "meta": "json", "teamId": "text"}
	for name, typ := range want {
		if types[name] != typ {
			t.Fatalf("%s is %q, want %q", name, types[name], typ)
		}
	}
	if _, ok := types["comments"]; ok || len(issues.Fields) != len(want)+1 {
		t.Fatalf("fields %v", types)
	}
	if f := issues.Fields[0]; !f.Identifier || f.Description != "The id" || !f.Recommended || issues.Fields[6].Recommended {
		t.Fatalf("fields %#v", issues.Fields)
	}
	if s := issues.Sync; s.Mode != core.SyncWatermark || s.Key != "id" || s.Format != format || s.Scope != `["linear", "org-1", "issues"]` || issues.Revision == "" {
		t.Fatalf("issues sync %#v", s)
	}
	if teams.Sync.Mode != core.SyncFull || teams.Sync.Key != "id" {
		t.Fatalf("teams sync %#v", teams.Sync)
	}
}

func TestDescribeUnknownObjectAndTest(t *testing.T) {
	_, err := New(linearClient(t)).(core.Describer).Describe(context.Background(), core.DescribeRequest{
		Credentials: map[string]string{"api_key": "linear-token"}, Resources: []string{"viewer"},
	})
	if !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	if err := New(linearClient(t)).(core.Tester).Test(context.Background(), map[string]string{"api_key": "linear-token"}); err != nil {
		t.Fatal(err)
	}
	for code, body := range map[int]string{401: "AUTHENTICATION_ERROR", 403: "FORBIDDEN"} {
		client := &http.Client{Transport: crmtest.Transport(func(*http.Request) (int, string) {
			return 200, `{"errors":[{"extensions":{"code":"` + body + `"}}]}`
		})}
		var status *upstream.StatusError
		if err := New(client).(core.Tester).Test(context.Background(), map[string]string{"api_key": "linear-token"}); !errors.As(err, &status) || status.Code != code {
			t.Fatalf("code %d: %v", code, err)
		}
	}
}

func TestReadOptionsMapsDescribeNames(t *testing.T) {
	for _, tick := range []struct {
		options map[string]string
		key     string
		want    string
	}{
		{map[string]string{"mode": "watermark"}, "id", "incremental"},
		{nil, "id", ""}, // a keyed read decides by what the object supports
		{map[string]string{"mode": "full"}, "id", "full"},
	} {
		if got := readOptions(core.Request{Options: tick.options, Key: tick.key})["mode"]; got != tick.want {
			t.Fatalf("%v key %q: mode %q, want %q", tick.options, tick.key, got, tick.want)
		}
	}
}
