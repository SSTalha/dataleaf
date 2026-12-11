package salesforce

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

var credentials = map[string]string{"instance_url": "https://acme.my.salesforce.com", "client_id": "app", "client_secret": "secret"}

const sobjectsBody = `{"sobjects":[
 {"name":"Opportunity","label":"Opportunity","queryable":true,"replicateable":true},
 {"name":"Account","label":"Account","queryable":true,"replicateable":true},
 {"name":"Thing__c","label":"Thing","queryable":true,"replicateable":true},
 {"name":"AccountHistory","label":"History","queryable":true,"replicateable":false},
 {"name":"User","label":"User","queryable":true,"replicateable":true},
 {"name":"Setting__c","label":"Setting","queryable":true,"replicateable":true,"customSetting":true}]}`

const accountBody = `{"fields":[
 {"name":"Id","label":"Account ID","type":"id"},
 {"name":"Name","label":"Name","type":"string","inlineHelpText":"Company name"},
 {"name":"AnnualRevenue","label":"Revenue","type":"currency"},
 {"name":"NumberOfEmployees","label":"Employees","type":"int"},
 {"name":"BillingAddress","type":"address"},
 {"name":"OwnerId","label":"Owner","type":"reference","referenceTo":["Group","User"]},
 {"name":"SystemModstamp","type":"datetime"},{"name":"IsDeleted","type":"boolean"}]}`

func salesforceClient(t *testing.T, describes map[string]string) *http.Client {
	return &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		path := r.URL.Path
		switch {
		case r.Method == http.MethodPost:
			return 200, `{"access_token":"token"}`
		case path == apiPath+"/sobjects":
			return 200, sobjectsBody
		case path == apiPath+"/limits":
			return 200, `{}`
		case strings.HasPrefix(path, apiPath+"/sobjects/"):
			body, ok := describes[strings.TrimSuffix(strings.TrimPrefix(path, apiPath+"/sobjects/"), "/describe")]
			if !ok {
				t.Fatalf("unexpected describe %s", path)
			}
			return 200, body
		}
		t.Fatalf("unexpected request %s", path)
		return 500, ""
	})}
}

func describeWith(t *testing.T, client *http.Client, resources ...string) core.Catalog {
	t.Helper()
	catalog, err := New(client).(core.Describer).Describe(context.Background(), core.DescribeRequest{Credentials: credentials, Resources: resources})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestDescribeListsOfferedAndDescribesRecommended(t *testing.T) {
	catalog := describeWith(t, salesforceClient(t, map[string]string{"Account": accountBody, "Opportunity": `{"fields":[{"name":"Id","type":"id"}]}`, "User": `{"fields":[{"name":"Id","type":"id"}]}`}))
	names := []string{}
	for _, r := range catalog.Resources {
		names = append(names, r.Name)
	}
	if got := strings.Join(names, ","); got != "Account,Opportunity,User,Thing__c" {
		t.Fatalf("resources %s", got) // history and custom settings are not offered
	}
	if got := strings.Join(catalog.Recommended, ","); got != "Account,Opportunity,User" {
		t.Fatalf("recommended %s", got)
	}
	if catalog.Resources[3].Described || catalog.Resources[3].Fields != nil || !catalog.Resources[0].Described {
		t.Fatalf("described flags %#v", catalog.Resources)
	}
}

func TestDescribeFieldsReferencesAndSync(t *testing.T) {
	noStamp := `{"fields":[{"name":"Id","type":"id"},{"name":"Flag__c","type":"boolean"},{"name":"Other","type":"string"}]}`
	catalog := describeWith(t, salesforceClient(t, map[string]string{"Account": accountBody, "Thing__c": noStamp}), "account", "Thing__c")
	account, thing := catalog.Resources[0], catalog.Resources[3]
	types := map[string]string{}
	for _, f := range account.Fields {
		types[f.Name] = f.Type
	}
	if _, ok := types["BillingAddress"]; ok || types["AnnualRevenue"] != core.TypeDecimal || types["NumberOfEmployees"] != core.TypeInteger || types["SystemModstamp"] != core.TypeDateTime || types["Name"] != core.TypeText {
		t.Fatalf("types %v", types)
	}
	if !account.Fields[0].Identifier || account.Fields[1].Description != "Company name" || account.Fields[2].Description != "" {
		t.Fatalf("fields %#v", account.Fields)
	}
	if !account.Fields[1].Recommended || account.Fields[3].Recommended || !account.Fields[4].Recommended { // curated list: Name, OwnerId yes; NumberOfEmployees no
		t.Fatalf("recommended %#v", account.Fields)
	}
	if len(account.References) != 2 || account.References[0].Target != "User" || account.References[1].Target != "Group" || account.References[0].Name != "is owned by" {
		t.Fatalf("references %#v", account.References) // offered kinds first
	}
	if s := account.Sync; s.Mode != core.SyncWatermark || s.Key != "Id" || s.Format != format || !s.ExplicitDeletes || s.Scope != `["acme.my.salesforce.com", "app", "Account"]` {
		t.Fatalf("account sync %#v", s)
	}
	if thing.Sync.Mode != core.SyncFull || !thing.Fields[1].Recommended || thing.Fields[2].Recommended {
		t.Fatalf("thing %#v", thing)
	}
}

func TestDescribeUnknownObject(t *testing.T) {
	_, err := New(salesforceClient(t, nil)).(core.Describer).Describe(context.Background(), core.DescribeRequest{Credentials: credentials, Resources: []string{"Nope"}})
	if !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
}

func TestTestMapsStatuses(t *testing.T) {
	if err := New(salesforceClient(t, nil)).(core.Tester).Test(context.Background(), credentials); err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{401, 403} {
		client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
			if r.Method == http.MethodPost {
				return 200, `{"access_token":"token"}`
			}
			return code, `{}`
		})}
		var status *upstream.StatusError
		err := New(client).(core.Tester).Test(context.Background(), credentials)
		if !errors.As(err, &status) || status.Code != code {
			t.Fatalf("code %d: %v", code, err)
		}
	}
	rejected := &http.Client{Transport: crmtest.Transport(func(*http.Request) (int, string) { return 400, `{"error":"invalid_client"}` })}
	var status *upstream.StatusError
	other := map[string]string{"instance_url": credentials["instance_url"], "client_id": "other", "client_secret": "bad"} // not the cached sign-in
	if err := New(rejected).(core.Tester).Test(context.Background(), other); !errors.As(err, &status) || status.Code != 401 {
		t.Fatalf("sign-in refusal: %v", err)
	}
}

func TestReadOptionsMapsDescribeNames(t *testing.T) {
	for _, tick := range []struct {
		options map[string]string
		key     string
		want    string
	}{
		{map[string]string{"mode": "watermark"}, "id", "incremental"},
		{nil, "", "full"}, // a sample has no key to track by
		{nil, "id", ""},   // a keyed read decides by what the object supports
		{map[string]string{"mode": "full"}, "id", "full"},
	} {
		if got := readOptions(core.Request{Options: tick.options, Key: tick.key})["mode"]; got != tick.want {
			t.Fatalf("%v key %q: mode %q, want %q", tick.options, tick.key, got, tick.want)
		}
	}
}
