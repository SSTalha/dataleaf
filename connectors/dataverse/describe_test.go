package dataverse

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const metadataPath = apiPath + "EntityDefinitions"

// environment answers the sign-in, the table list and per-table metadata.
type environment struct {
	tables   string            // JSON array of the table list
	metadata map[string]string // logical name -> metadata JSON
	other    func(*http.Request) (int, string)
	reads    []string // logical names whose metadata was read
}

func (e *environment) client() *http.Client {
	return &http.Client{Transport: crmtest.Transport(func(req *http.Request) (int, string) {
		path := req.URL.Path
		switch {
		case req.URL.Host == "login.microsoftonline.com":
			return 200, `{"access_token":"tok","expires_in":"3600"}`
		case path == metadataPath && strings.HasPrefix(req.URL.Query().Get("$filter"), "EntitySetName eq "):
			return 200, `{"value":[{"EntitySetName":"accounts","PrimaryIdAttribute":"accountid","ChangeTrackingEnabled":true}]}`
		case path == metadataPath:
			return 200, `{"value":` + e.tables + `}`
		case strings.HasPrefix(path, metadataPath+"(LogicalName='") && strings.HasSuffix(path, "/Attributes/Microsoft.Dynamics.CRM.LookupAttributeMetadata"):
			return 200, `{"value":[]}`
		case strings.HasPrefix(path, metadataPath+"(LogicalName='") && !strings.Contains(path, "/Attributes"):
			logical := strings.TrimSuffix(strings.TrimPrefix(path, metadataPath+"(LogicalName='"), "')")
			e.reads = append(e.reads, logical)
			return 200, e.metadata[logical]
		}
		return e.other(req)
	})}
}

func credentialsMap() map[string]string {
	return map[string]string{
		"environment_url": "https://test.crm.dynamics.com/", "tenant_id": "example.onmicrosoft.com",
		"client_id": "a03ace70-754d-43b7-9379-0fe1bd10c659", "client_secret": "secret",
	}
}

func tracking(on bool) string { return fmt.Sprintf("%t", on) }

func listing(logical, set, id string, changeTracking string, extra string) string {
	return fmt.Sprintf(`{"LogicalName":%q,"EntitySetName":%q,"PrimaryIdAttribute":%q,"ChangeTrackingEnabled":%s%s}`, logical, set, id, changeTracking, extra)
}

const customTable = `{"LogicalName":"new_invoice","EntitySetName":"new_invoices","PrimaryIdAttribute":"new_invoiceid","PrimaryNameAttribute":"new_name",
 "DisplayName":{"UserLocalizedLabel":{"Label":"Invoice"}},"IsValidForAdvancedFind":{"Value":true},"ChangeTrackingEnabled":true}`

func baseEnvironment() *environment {
	curated := strings.Join([]string{
		listing("opportunity", "opportunities", "opportunityid", "true", ""),
		listing("account", "accounts", "accountid", "false", ""),
		listing("contact", "contacts", "contactid", "true", ""),
		listing("systemuser", "systemusers", "systemuserid", "true", ""),
		listing("opportunityproduct", "opportunityproducts", "opportunityproductid", "true", ""),
		listing("product", "products", "productid", "true", ""),
		listing("team", "teams", "teamid", "true", ""),
	}, ",")
	hidden := strings.Join([]string{
		`{"LogicalName":"asyncoperation","EntitySetName":"asyncoperations","IsValidForAdvancedFind":false}`,
		`{"LogicalName":"new_link","EntitySetName":"new_links","IsIntersect":true,"IsValidForAdvancedFind":true}`,
		`{"LogicalName":"internal","EntitySetName":"internals","IsPrivate":true,"IsValidForAdvancedFind":true}`,
		`{"LogicalName":"new_untracked","EntitySetName":"new_untrackeds","IsValidForAdvancedFind":true,"ChangeTrackingEnabled":false}`,
	}, ",")
	return &environment{
		tables: "[" + curated + "," + customTable + "," + hidden + "]",
		metadata: map[string]string{
			"new_invoice": `{"PrimaryIdAttribute":"new_invoiceid","PrimaryNameAttribute":"new_name","Attributes":[
				{"LogicalName":"new_invoiceid","AttributeType":"Uniqueidentifier","IsValidForRead":true},
				{"LogicalName":"new_name","AttributeType":"String","IsValidForRead":true,"Description":{"UserLocalizedLabel":{"Label":"Invoice name"}}},
				{"LogicalName":"new_total","AttributeType":"Money","IsValidForRead":true,"IsCustomAttribute":true},
				{"LogicalName":"new_notes","AttributeType":"Memo","IsValidForRead":true},
				{"LogicalName":"new_status","AttributeType":"Picklist","IsValidForRead":true},
				{"LogicalName":"createdon","AttributeType":"DateTime","IsValidForRead":true},
				{"LogicalName":"entityimage","AttributeType":"Virtual","IsValidForRead":true},
				{"LogicalName":"new_secret","AttributeType":"String","IsValidForRead":false}]}`,
		},
		other: func(req *http.Request) (int, string) { return 404, "{}" },
	}
}

func describe(t *testing.T, env *environment, resources ...string) core.Catalog {
	t.Helper()
	catalog, err := New(env.client()).(core.Describer).Describe(context.Background(),
		core.DescribeRequest{Credentials: credentialsMap(), Resources: resources})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func find(t *testing.T, catalog core.Catalog, name string) core.Resource {
	t.Helper()
	for _, r := range catalog.Resources {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("resource %s not listed", name)
	return core.Resource{}
}

func TestDescribeListsVisibleTablesAndDescribesOnlyTheChosen(t *testing.T) {
	env := baseEnvironment()
	catalog := describe(t, env, "new_invoice")
	names := map[string]bool{}
	for _, r := range catalog.Resources {
		names[r.Name] = true
		if r.Name != "new_invoice" && (r.Described || len(r.Fields) > 0) {
			t.Errorf("%s was described but not chosen", r.Name)
		}
	}
	for _, want := range []string{"list_accounts", "new_invoice", "new_untracked"} {
		if !names[want] {
			t.Errorf("%s is not listed", want)
		}
	}
	for _, hidden := range []string{"asyncoperation", "new_link", "internal"} {
		if names[hidden] {
			t.Errorf("%s should not be offered", hidden)
		}
	}
	if fmt.Sprint(env.reads) != "[new_invoice]" {
		t.Fatalf("metadata read for %v", env.reads)
	}
	if len(catalog.Recommended) != 7 || catalog.Recommended[0] != "list_opportunities" {
		t.Fatalf("recommended = %v", catalog.Recommended)
	}
	if c := catalog.Resources[0]; c.Name != "list_accounts" || c.Label != "Account" {
		t.Fatalf("recommended tables come first, by label, got %s", c.Name)
	}
}

func TestDescribeTypesRecommendedAndSyncTierPerTable(t *testing.T) {
	catalog := describe(t, baseEnvironment(), "new_invoice")
	invoice := find(t, catalog, "new_invoice")
	got := map[string]core.Field{}
	var recommended []string
	for _, f := range invoice.Fields {
		got[f.Name] = f
		if f.Recommended {
			recommended = append(recommended, f.Name)
		}
	}
	if fmt.Sprint(recommended) != "[new_invoiceid new_name createdon new_total]" {
		t.Fatalf("recommended = %v", recommended)
	}
	cases := map[string]string{"new_invoiceid": core.TypeText, "new_total": core.TypeDecimal, "new_status": core.TypeInteger,
		"new_status_label": core.TypeText, "createdon": core.TypeDateTime, "new_notes": core.TypeText}
	for name, want := range cases {
		if got[name].Type != want {
			t.Errorf("%s type = %q, want %q", name, got[name].Type, want)
		}
	}
	for _, absent := range []string{"entityimage", "new_secret"} {
		if _, ok := got[absent]; ok {
			t.Errorf("%s should not be offered", absent)
		}
	}
	id := got["new_invoiceid"]
	if !id.Identifier || id.Comparison != "uuid" || got["new_name"].Description != "Invoice name" || invoice.Label != "Invoice" {
		t.Fatalf("unexpected identifier or labels: %+v", id)
	}
	if invoice.Revision == "" || fmt.Sprint(invoice.UniqueKeys) != "[[new_invoiceid]]" {
		t.Fatalf("unexpected revision or keys: %+v", invoice)
	}
	sync := invoice.Sync
	if sync.Mode != core.SyncChangeFeed || sync.Key != "new_invoiceid" || sync.Format != deltaFormat || !sync.ExplicitDeletes ||
		sync.Scope != `["test.crm.dynamics.com", "example.onmicrosoft.com", "a03ace70-754d-43b7-9379-0fe1bd10c659", "new_invoices"]` {
		t.Fatalf("sync = %+v", sync)
	}
	untracked := find(t, catalog, "new_untracked")
	if untracked.Sync.Mode != core.SyncFull || untracked.Sync.Scope != fullScope || !strings.Contains(untracked.Notice, "Change tracking is off") {
		t.Fatalf("untracked = %+v", untracked)
	}
	if find(t, catalog, "list_accounts").Notice == "" || invoice.Notice != "" {
		t.Fatal("only tables without change tracking carry the notice")
	}
}

func TestDescribeWithNothingChosenDescribesTheRecommendedTables(t *testing.T) {
	env := baseEnvironment()
	attributes := func(fields string) string {
		return `{"PrimaryIdAttribute":"x","Attributes":[` + fields + `],"ManyToOneRelationships":[%s]}`
	}
	plain := fmt.Sprintf(attributes(`{"LogicalName":"x","AttributeType":"String","IsValidForRead":true}`), "")
	for _, c := range curatedTables {
		env.metadata[c.Table] = plain
	}
	catalog := describe(t, env)
	for _, c := range curatedTables {
		if !find(t, catalog, c.Resource).Described {
			t.Errorf("%s was not described", c.Resource)
		}
	}
	if find(t, catalog, "new_invoice").Described {
		t.Fatal("a custom table is described only when chosen")
	}
}

func TestDescribeDeclaresOwnerLinksAndResolvesTargets(t *testing.T) {
	env := baseEnvironment()
	account := `{"PrimaryIdAttribute":"accountid","Attributes":[
		{"LogicalName":"accountid","AttributeType":"Uniqueidentifier"},
		{"LogicalName":"ownerid","AttributeType":"Owner","DisplayName":{"UserLocalizedLabel":{"Label":"Owner"}}},
		{"LogicalName":"parentaccountid","AttributeType":"Lookup"}],
		"ManyToOneRelationships":[
		 {"ReferencingAttribute":"ownerid","ReferencedEntity":"owner","ReferencedAttribute":"ownerid"},
		 {"ReferencingAttribute":"parentaccountid","ReferencedEntity":"account","ReferencedAttribute":"accountid"}]}`
	env.metadata["account"] = account
	catalog := describe(t, env, "list_accounts")
	refs := find(t, catalog, "list_accounts").References
	var owner []string
	for _, ref := range refs {
		if ref.Name == "is owned by" {
			owner = append(owner, ref.Target+"."+ref.TargetFields[0])
			if ref.Fields[0] != "_ownerid_value" || !ref.TargetUnique {
				t.Errorf("owner reference = %+v", ref)
			}
		}
	}
	if fmt.Sprint(owner) != "[list_users.systemuserid list_teams.teamid]" {
		t.Fatalf("owner targets = %v (all %+v)", owner, refs)
	}
	if len(refs) != 3 || refs[2].Name != "belongs to" || refs[2].Target != "list_accounts" {
		t.Fatalf("references = %+v", refs)
	}
}

func TestDescribeFailsWhenMetadataCannotBeRead(t *testing.T) {
	env := baseEnvironment()
	env.metadata["new_invoice"] = `{"PrimaryIdAttribute":"new_invoiceid","Attributes":[]}`
	_, err := New(env.client()).(core.Describer).Describe(context.Background(),
		core.DescribeRequest{Credentials: credentialsMap(), Resources: []string{"new_invoice"}})
	if err == nil {
		t.Fatal("incomplete metadata was accepted")
	}
}

func TestTestSucceedsAndKeepsUpstreamStatuses(t *testing.T) {
	for _, status := range []int{200, 401, 403} {
		env := baseEnvironment()
		env.other = func(req *http.Request) (int, string) {
			if !strings.HasSuffix(req.URL.Path, "/WhoAmI") {
				t.Errorf("unexpected request %s", req.URL)
			}
			return status, `{"UserId":"x"}`
		}
		err := New(env.client()).(core.Tester).Test(context.Background(), credentialsMap())
		var upstreamErr *upstream.StatusError
		switch {
		case status == 200 && err != nil:
			t.Errorf("test failed: %v", err)
		case status != 200 && (!errors.As(err, &upstreamErr) || upstreamErr.Code != status):
			t.Errorf("status %d: err = %v", status, err)
		}
	}
	if err := New(nil).(core.Tester).Test(context.Background(), map[string]string{}); !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("empty credentials: %v", err)
	}
}

// lookupEnvironment serves attribute kinds and the filtered reads of accounts.
func lookupEnvironment(read func(*url.URL) (int, string)) *environment {
	env := baseEnvironment()
	env.other = func(req *http.Request) (int, string) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/Attributes"):
			return 200, `{"value":[{"LogicalName":"accountid","AttributeType":"Uniqueidentifier"},{"LogicalName":"accountnumber","AttributeType":"String"},{"LogicalName":"revenue","AttributeType":"Money"}]}`
		case req.URL.Path == apiPath+"accounts":
			return read(req.URL)
		}
		return 404, "{}"
	}
	return env
}

func lookup(t *testing.T, env *environment, keys []string, values [][]any, fields ...string) (core.LookupResult, error) {
	t.Helper()
	return New(env.client()).(core.Looker).Lookup(context.Background(), core.LookupRequest{
		Credentials: credentialsMap(), Resource: "list_accounts", Keys: keys, Values: values, Fields: fields,
	})
}

func TestLookupBatchesEscapesAndReportsCountsAndEvidence(t *testing.T) {
	var filters []string
	env := lookupEnvironment(func(u *url.URL) (int, string) {
		filters = append(filters, u.Query().Get("$filter"))
		if u.Query().Get("$top") != "501" || u.Query().Get("$select") != "accountnumber,name" {
			t.Errorf("unexpected query %v", u.Query())
		}
		return 200, `{"value":[{"accountnumber":"O'Brien","name":"One"},{"accountnumber":"dup","name":"A"},{"accountnumber":"dup","name":"B"}]}`
	})
	values := [][]any{{"O'Brien"}, {"dup"}, {"none"}}
	for i := range 20 {
		values = append(values, []any{fmt.Sprint("k", i)})
	}
	result, err := lookup(t, env, []string{"accountnumber"}, values, "name")
	if err != nil {
		t.Fatal(err)
	}
	if len(filters) != 2 || !strings.HasPrefix(filters[0], "(accountnumber eq 'O''Brien') or (accountnumber eq 'dup')") {
		t.Fatalf("filters = %q", filters)
	}
	counts := []int{}
	for _, m := range result.Matches[:3] {
		counts = append(counts, m.Count)
		if !m.Exact {
			t.Errorf("a short page is exact: %+v", m)
		}
	}
	if fmt.Sprint(counts) != "[1 2 0]" || len(result.Matches) != 23 {
		t.Fatalf("matches = %+v", result.Matches)
	}
	if len(result.Rows) != 1 || result.Rows[0]["name"] != "One" || result.Rows[0]["accountnumber"] != "O'Brien" {
		t.Fatalf("evidence only for a tuple matched once: %v", result.Rows)
	}
}

func TestLookupFullPageIsNotExactAndGuidsMatchIgnoringCase(t *testing.T) {
	rows := make([]string, 501)
	for i := range rows {
		rows[i] = `{"accountid":"A03ACE70-754D-43B7-9379-0FE1BD10C659"}`
	}
	env := lookupEnvironment(func(u *url.URL) (int, string) {
		if !strings.Contains(u.Query().Get("$filter"), "accountid eq a03ace70-754d-43b7-9379-0fe1bd10c659") {
			t.Errorf("guid must be unquoted and lower case: %s", u.Query().Get("$filter"))
		}
		return 200, `{"value":[` + strings.Join(rows, ",") + `]}`
	})
	result, err := lookup(t, env, []string{"accountid"}, [][]any{{"a03ace70-754d-43b7-9379-0fe1bd10c659"}})
	if err != nil || result.Matches[0].Count != 501 || result.Matches[0].Exact || len(result.Rows) != 0 {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

func TestLookupRefusesValuesThatAreNotLiterals(t *testing.T) {
	env := lookupEnvironment(func(*url.URL) (int, string) {
		t.Fatal("an invalid lookup reached Dataverse")
		return 0, ""
	})
	for _, test := range []struct {
		key   string
		value any
	}{
		{"accountid", "x') or (1 eq 1"}, {"revenue", "5 or true"}, {"accountnumber", map[string]any{"a": 1}}, {"missing", "x"},
	} {
		_, err := lookup(t, env, []string{test.key}, [][]any{{test.value}})
		if !errors.Is(err, core.ErrInvalidRequest) {
			t.Errorf("%s=%v: err = %v", test.key, test.value, err)
		}
	}
}

func TestSyncTierFallsBackToFullWhenTrackingFlagIsMissing(t *testing.T) {
	env := baseEnvironment()
	env.tables = `[{"LogicalName":"account","EntitySetName":"accounts","PrimaryIdAttribute":"accountid"}]`
	env.metadata["account"] = `{"PrimaryIdAttribute":"accountid","Attributes":[{"LogicalName":"accountid"}]}`
	sync := find(t, describe(t, env, "list_accounts"), "list_accounts").Sync
	if sync.Mode != core.SyncFull {
		t.Fatalf("sync = %+v", sync)
	}
}
