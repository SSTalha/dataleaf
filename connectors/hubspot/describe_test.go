package hubspot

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

const propertiesBody = `{"results":[
 {"name":"hs_object_id","label":"Record ID","type":"string"},
 {"name":"email","label":"Email","type":"string","description":"Primary email","hubspotDefined":true},
 {"name":"amount","label":"Amount","type":"number","hubspotDefined":true},
 {"name":"vip","label":"VIP","type":"bool","hubspotDefined":false},
 {"name":"lastmodifieddate","label":"Modified","type":"datetime","hubspotDefined":true}]}`

func hubspotTransport(t *testing.T, readable map[string]int, properties map[string]string) *http.Client {
	return &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		path := r.URL.Path
		switch {
		case path == "/account-info/v3/details":
			return 200, `{"portalId":42}`
		case path == "/crm/v3/schemas":
			return 200, `{"results":[{"name":"pets","objectTypeId":"2-9","labels":{"plural":"Pets"}}]}`
		case strings.HasPrefix(path, "/crm/v3/properties/"):
			body, ok := properties[strings.TrimPrefix(path, "/crm/v3/properties/")]
			if !ok {
				t.Fatalf("unexpected properties request %s", path)
			}
			return 200, body
		case strings.HasPrefix(path, "/crm/v3/objects/"):
			if code, ok := readable[strings.TrimPrefix(path, "/crm/v3/objects/")]; ok {
				return code, `{"results":[]}`
			}
			return 404, `{}`
		}
		t.Fatalf("unexpected request %s", path)
		return 500, ""
	})}
}

func describe(t *testing.T, client *http.Client, resources ...string) core.Catalog {
	t.Helper()
	catalog, err := New(client).(core.Describer).Describe(context.Background(), core.DescribeRequest{
		Credentials: map[string]string{"access_token": "private"}, Resources: resources,
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestDescribeListsAllAndDescribesRecommendedByDefault(t *testing.T) {
	readable := map[string]int{"contacts": 200, "companies": 200, "tasks": 200, "deals": 403}
	catalog := describe(t, hubspotTransport(t, readable, map[string]string{"contacts": propertiesBody, "companies": `{"results":[{"name":"name","type":"string"}]}`}))
	names := []string{}
	for _, r := range catalog.Resources {
		names = append(names, r.Name)
	}
	if got := strings.Join(names, ","); got != "companies,contacts,2-9,tasks" {
		t.Fatalf("resources %s", got)
	}
	if got := strings.Join(catalog.Recommended, ","); got != "contacts,companies" {
		t.Fatalf("recommended %s", got)
	}
	if !catalog.Resources[1].Described || catalog.Resources[3].Described || catalog.Resources[3].Fields != nil {
		t.Fatalf("described flags wrong %#v", catalog.Resources)
	}
}

func TestDescribeFieldsTypesAndSyncTier(t *testing.T) {
	readable := map[string]int{"contacts": 200, "tasks": 200}
	props := map[string]string{"contacts": propertiesBody, "tasks": `{"results":[{"name":"hs_object_id","type":"string"}]}`, "2-9": propertiesBody}
	catalog := describe(t, hubspotTransport(t, readable, props), "contacts", "tasks", "2-9")
	by := map[string]core.Resource{}
	for _, r := range catalog.Resources {
		by[r.Name] = r
	}
	contacts := by["contacts"]
	types := map[string]string{}
	for _, f := range contacts.Fields {
		types[f.Name] = f.Type
	}
	if types["hs_object_id"] != core.TypeText || types["amount"] != core.TypeDecimal || types["vip"] != core.TypeBoolean || types["lastmodifieddate"] != core.TypeDateTime {
		t.Fatalf("types %v", types)
	}
	if !contacts.Fields[0].Identifier || contacts.Fields[1].Description != "Primary email" || contacts.Fields[2].Description != "" {
		t.Fatalf("fields %#v", contacts.Fields)
	}
	// curated list for contacts: only listed names are recommended (email, lastmodifieddate, hs_object_id).
	if !contacts.Fields[1].Recommended || contacts.Fields[2].Recommended {
		t.Fatalf("curated recommended %#v", contacts.Fields)
	}
	// tasks has no curated list: the standard identity/date fields plus account-defined properties are recommended.
	if sync := contacts.Sync; sync == nil || sync.Mode != core.SyncWatermark || sync.Key != "hs_object_id" || sync.Format != format || !sync.ExplicitDeletes || sync.Scope != `["hubspot", "42", "contacts"]` {
		t.Fatalf("contacts sync %#v", contacts.Sync)
	}
	if sync := by["tasks"].Sync; sync.Mode != core.SyncFull || sync.Key != "hs_object_id" {
		t.Fatalf("tasks sync %#v", sync)
	}
	custom := by["2-9"]
	if !custom.Fields[3].Recommended || custom.Fields[2].Recommended || custom.Revision == "" || custom.Label != "Pets" {
		t.Fatalf("custom object %#v", custom)
	}
}

func TestDescribeUnknownObject(t *testing.T) {
	client := hubspotTransport(t, map[string]int{"contacts": 200}, nil)
	_, err := New(client).(core.Describer).Describe(context.Background(), core.DescribeRequest{
		Credentials: map[string]string{"access_token": "private"}, Resources: []string{"nope"},
	})
	if !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
}

func TestTest(t *testing.T) {
	for _, code := range []int{401, 403} {
		client := &http.Client{Transport: crmtest.Transport(func(*http.Request) (int, string) { return code, "{}" })}
		var status *upstream.StatusError
		err := New(client).(core.Tester).Test(context.Background(), map[string]string{"access_token": "private"})
		if !errors.As(err, &status) || status.Code != code {
			t.Fatalf("code %d: err = %v", code, err)
		}
	}
	if err := New(hubspotTransport(t, nil, nil)).(core.Tester).Test(context.Background(), map[string]string{"access_token": "private"}); err != nil {
		t.Fatal(err)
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
