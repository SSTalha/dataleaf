package netsuite

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const catalogJSON = `{"items":[{"name":"customer"},{"name":"salesOrder"},{"name":"customrecord_invoice"},{"name":"bad-name"},{"name":"note"}]}`

const customerSchema = `{"properties":{
 "companyName":{"type":"string","title":"Company name","description":"Legal name"},
 "id":{"type":"string"},
 "x_custom":{"type":"string","x-ns-custom-field":true},
 "balance":{"type":["number","null"]},
 "isInactive":{"type":"boolean"},
 "count":{"type":"integer"},
 "created":{"type":"string","format":"date-time"},
 "birth":{"type":"string","format":"date"},
 "subsidiary":{"$ref":"/services/rest/record/v1/metadata-catalog/subsidiary"},
 "addressBook":{"$ref":"#/components/schemas/addressBookCollection"},
 "contacts":{"type":"array"},
 "lastModifiedDate":{"type":"string","format":"date-time"}}}`

type fakeNetSuite struct {
	schemas map[string]string
	other   func(*http.Request) (int, string)
	reads   []string
}

func (f *fakeNetSuite) client(t *testing.T) *http.Client {
	return testsource.Client(func(req *http.Request) (int, string) {
		path := req.URL.Path
		switch {
		case path == catalogPath:
			return 200, catalogJSON
		case strings.HasPrefix(path, catalogPath):
			name := strings.TrimPrefix(path, catalogPath)
			if req.Header.Get("Accept") != "application/schema+json" {
				t.Errorf("schema requested as %q", req.Header.Get("Accept"))
			}
			f.reads = append(f.reads, name)
			return 200, f.schemas[name]
		}
		if f.other != nil {
			return f.other(req)
		}
		return 404, "{}"
	})
}

func credentialMap() map[string]string {
	return request().Credentials
}

func (f *fakeNetSuite) describe(t *testing.T, resources ...string) core.Catalog {
	t.Helper()
	catalog, err := New(f.client(t)).(core.Describer).Describe(context.Background(),
		core.DescribeRequest{Credentials: credentialMap(), Resources: resources})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func resourceNamed(t *testing.T, catalog core.Catalog, name string) core.Resource {
	t.Helper()
	for _, r := range catalog.Resources {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("%s not listed", name)
	return core.Resource{}
}

func TestDescribeListsEveryRecordTypeAndDescribesOnlyTheChosen(t *testing.T) {
	fake := &fakeNetSuite{schemas: map[string]string{"salesOrder": `{"properties":{"id":{"type":"string"}}}`}}
	catalog := fake.describe(t, "salesorder") // matched without regard to case
	if fmt.Sprint(fake.reads) != "[salesOrder]" {
		t.Fatalf("schemas read: %v", fake.reads)
	}
	var names []string
	for _, r := range catalog.Resources {
		names = append(names, r.Name)
		if r.Described != (r.Name == "salesOrder") || fmt.Sprint(r.UniqueKeys) != "[[id]]" {
			t.Errorf("unexpected resource %+v", r)
		}
	}
	if fmt.Sprint(names) != "[customer salesOrder customrecord_invoice note]" {
		t.Fatalf("names = %v (invalid names are dropped, recommended first)", names)
	}
	if fmt.Sprint(catalog.Recommended) != "[customer salesOrder]" || catalog.Resources[1].Label != "Sales order" {
		t.Fatalf("recommended = %v, label = %q", catalog.Recommended, catalog.Resources[1].Label)
	}
}

func TestDescribeWithNothingChosenDescribesTheRecommendedRecordTypes(t *testing.T) {
	fake := &fakeNetSuite{schemas: map[string]string{
		"customer": customerSchema, "salesOrder": `{"properties":{"id":{"type":"string"}}}`,
	}}
	catalog := fake.describe(t)
	if !resourceNamed(t, catalog, "customer").Described || !resourceNamed(t, catalog, "salesOrder").Described ||
		resourceNamed(t, catalog, "note").Described {
		t.Fatal("only the recommended record types are described")
	}
}

func TestDescribeFieldsTypesReferencesAndRecommended(t *testing.T) {
	fake := &fakeNetSuite{schemas: map[string]string{"customer": customerSchema}}
	customer := resourceNamed(t, fake.describe(t, "customer"), "customer")
	types := map[string]string{}
	var recommended, order []string
	for _, f := range customer.Fields {
		types[f.Name] = f.Type
		order = append(order, f.Name)
		if f.Recommended {
			recommended = append(recommended, f.Name)
		}
	}
	want := map[string]string{
		"companyName": core.TypeText, "balance": core.TypeDecimal, "isInactive": core.TypeBoolean,
		"count": core.TypeInteger, "created": core.TypeDateTime, "birth": core.TypeDate,
		"subsidiary": core.TypeText, "subsidiary.refName": core.TypeText,
	}
	for name, kind := range want {
		if types[name] != kind {
			t.Errorf("%s: type %q, want %q", name, types[name], kind)
		}
	}
	for _, skipped := range []string{"addressBook", "contacts"} {
		if _, ok := types[skipped]; ok {
			t.Errorf("%s is a sublist, not a value", skipped)
		}
	}
	if !slices.Contains(recommended, "id") || !slices.Contains(recommended, "lastModifiedDate") ||
		slices.Contains(recommended, "subsidiary.refName") || !slices.Contains(recommended, "x_custom") {
		t.Fatalf("recommended = %v", recommended)
	}
	if customer.Fields[0].Label != "Company name" || customer.Fields[0].Description != "Legal name" || customer.Revision == "" {
		t.Fatalf("first field = %+v", customer.Fields[0])
	}
	if i := slices.Index(order, "subsidiary"); order[i+1] != "subsidiary.refName" {
		t.Fatalf("a reference is followed by its name: %v", order)
	}
}

func TestDescribeCapsTheDefaultSelection(t *testing.T) {
	var properties []string
	for i := range 100 {
		properties = append(properties, fmt.Sprintf(`"f%03d":{"type":"string"}`, i))
	}
	fake := &fakeNetSuite{schemas: map[string]string{"customer": `{"properties":{` + strings.Join(properties, ",") + `,"id":{"type":"string"}}}`}}
	count := 0
	for _, f := range resourceNamed(t, fake.describe(t, "customer"), "customer").Fields {
		if f.Recommended {
			count++
		}
	}
	if count != 41 { // id, then 40 standard fields
		t.Fatalf("recommended = %d", count)
	}
}

func TestSyncTierIsWatermarkOnlyWithAModificationTime(t *testing.T) {
	for _, test := range []struct {
		name, schema, mode, scope string
	}{
		{"customer", customerSchema, core.SyncWatermark, `["netsuite", "1234567_SB1", "customer"]`},
		{"customrecord_invoice", `{"properties":{"id":{"type":"string"},"lastmodified":{"type":"string"}}}`, core.SyncWatermark, `["netsuite", "1234567_SB1", "customrecord_invoice"]`},
		{"note", `{"properties":{"id":{"type":"string"}}}`, core.SyncFull, fullScope},
	} {
		fake := &fakeNetSuite{schemas: map[string]string{test.name: test.schema}}
		sync := resourceNamed(t, fake.describe(t, test.name), test.name).Sync
		if sync == nil || sync.Mode != test.mode || sync.Key != "id" || sync.Scope != test.scope {
			t.Errorf("%s: sync = %+v", test.name, sync)
		}
		if test.mode == core.SyncWatermark && (sync.Format != checkpointFormat || sync.ExplicitDeletes) {
			t.Errorf("%s: sync = %+v", test.name, sync)
		}
	}
}

func TestDescribeFailsOnIncompleteMetadata(t *testing.T) {
	fake := &fakeNetSuite{schemas: map[string]string{"customer": `{}`}}
	_, err := New(fake.client(t)).(core.Describer).Describe(context.Background(),
		core.DescribeRequest{Credentials: credentialMap(), Resources: []string{"customer"}})
	if err == nil {
		t.Fatal("metadata without properties was accepted")
	}
}

func TestTestListsRecordTypesAndKeepsUpstreamStatuses(t *testing.T) {
	for _, status := range []int{200, 401, 403} {
		client := testsource.Client(func(req *http.Request) (int, string) {
			if req.URL.Path != catalogPath {
				t.Errorf("unexpected path %s", req.URL.Path)
			}
			return status, catalogJSON
		})
		err := New(client).(core.Tester).Test(context.Background(), credentialMap())
		var failure *upstream.StatusError
		switch {
		case status == 200 && err != nil:
			t.Errorf("test failed: %v", err)
		case status != 200 && (!errors.As(err, &failure) || failure.Code != status):
			t.Errorf("status %d: err = %v", status, err)
		}
	}
}

func lookupFake(t *testing.T, records map[string]string) *fakeNetSuite {
	return &fakeNetSuite{other: func(req *http.Request) (int, string) {
		id := strings.TrimPrefix(req.URL.Path, recordPath+"customer/")
		if req.URL.Query().Get("fields") != "id,companyName" {
			t.Errorf("fields = %q", req.URL.Query().Get("fields"))
		}
		if body, ok := records[id]; ok {
			return 200, body
		}
		if id == "locked" {
			return 400, "{}"
		}
		return 404, "{}"
	}}
}

func lookupRequest(values ...any) core.LookupRequest {
	tuples := make([][]any, len(values))
	for i, v := range values {
		tuples[i] = []any{v}
	}
	return core.LookupRequest{Credentials: credentialMap(), Resource: "customer", Keys: []string{"id"}, Values: tuples, Fields: []string{"companyName"}}
}

func TestLookupFindsRecordsByIdWithEvidence(t *testing.T) {
	fake := lookupFake(t, map[string]string{"1": `{"id":"1","companyName":"Acme","other":"x"}`, "2": `{"id":"2","companyName":"Beta"}`})
	result, err := New(fake.client(t)).(core.Looker).Lookup(context.Background(), lookupRequest("1", "9", 2.0))
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, m := range result.Matches {
		got = append(got, fmt.Sprint(m.Count, m.Exact))
	}
	if fmt.Sprint(got) != "[1 true 0 true 1 true]" {
		t.Fatalf("matches = %+v", result.Matches)
	}
	if len(result.Rows) != 2 || result.Rows[0]["companyName"] != "Acme" || len(result.Rows[0]) != 2 {
		t.Fatalf("rows = %v", result.Rows)
	}
}

func TestLookupMarksRejectedRecordsAsNotExact(t *testing.T) {
	fake := lookupFake(t, map[string]string{"1": `{"id":"1","companyName":"Acme"}`})
	result, err := New(fake.client(t)).(core.Looker).Lookup(context.Background(), lookupRequest("1", "locked"))
	if err != nil || !result.Matches[0].Exact || result.Matches[1].Exact || result.Note == "" {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

func TestLookupRefusesOtherKeysAndUnsafeIds(t *testing.T) {
	fake := lookupFake(t, nil)
	looker := New(fake.client(t)).(core.Looker)
	other := lookupRequest("1")
	other.Keys = []string{"companyName"}
	if _, err := looker.Lookup(context.Background(), other); !errors.Is(err, core.ErrInvalidRequest) {
		t.Errorf("other key: %v", err)
	}
	for _, id := range []any{"..", "", map[string]any{}} {
		if _, err := looker.Lookup(context.Background(), lookupRequest(id)); !errors.Is(err, core.ErrInvalidRequest) {
			t.Errorf("id %v: %v", id, err)
		}
	}
}
