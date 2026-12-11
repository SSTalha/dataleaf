package saps4hana

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	otherService = "/sap/opu/odata/sap/API_OTHER"
	describeMeta = `<edmx:Edmx Version="1.0" xmlns:edmx="x" xmlns:sap="http://www.sap.com/Protocols/SAPData">
 <edmx:DataServices><Schema Namespace="N" xmlns="http://schemas.microsoft.com/ado/2008/09/edm">
  <EntityType Name="T" sap:label="Business partner">
   <Key><PropertyRef Name="Id"/></Key>
   <Property Name="Id" Type="Edm.Guid" sap:label="Identifier" sap:quickinfo="The partner id"/>
   <Property Name="Name" Type="Edm.String" sap:filterable="false"/>
   <Property Name="Born" Type="Edm.DateTime" sap:display-format="Date"/>
   <Property Name="Amount" Type="Edm.Decimal"/>
   <Property Name="Count" Type="Edm.Int32"/>
  </EntityType>
  <EntityType Name="I"><Key><PropertyRef Name="A"/><PropertyRef Name="B"/></Key>
   <Property Name="A" Type="Edm.String"/><Property Name="B" Type="Edm.Int64"/></EntityType>
  <EntityContainer Name="C">
   <EntitySet Name="A_Partner" EntityType="N.T"/>
   <EntitySet Name="A_SalesOrderItem" EntityType="N.I"/>
   <EntitySet Name="Hidden" EntityType="N.T" sap:addressable="false"/>
  </EntityContainer></Schema></edmx:DataServices></edmx:Edmx>`
	catalogBody = `{"d":{"results":[
	 {"ServiceUrl":"https://h/sap/opu/odata/sap/API_BUSINESS_PARTNER/","Description":"Partners"},
	 {"ServiceUrl":"https://h/sap/opu/odata/IWFND/CATALOGSERVICE;v=2","Title":"internal"},
	 {"ServiceUrl":"https://h/sap/opu/odata/sap/API_OTHER","Title":"Other"}],"__next":"ServiceCollection?$skiptoken=2"}}`
)

type fake struct {
	calls   []string
	queries []url.Values
	status  map[string]int
}

func (f *fake) reader() *reader {
	return New(testsource.Client(func(req *http.Request) (int, string) {
		f.calls = append(f.calls, req.URL.Path)
		f.queries = append(f.queries, req.URL.Query())
		if code := f.status[req.URL.Path]; code != 0 {
			return code, "{}"
		}
		switch {
		case strings.HasSuffix(req.URL.Path, "/$metadata"):
			return 200, describeMeta
		case strings.HasSuffix(req.URL.Path, "/ServiceCollection") && req.URL.Query().Get("$skiptoken") == "":
			return 200, catalogBody
		case strings.HasSuffix(req.URL.Path, "/ServiceCollection"):
			return 200, `{"d":{"results":[{"ServiceUrl":"/sap/opu/odata/sap/API_A"}]}}`
		}
		return 200, `{"d":{"results":[]}}`
	})).(*reader)
}

func creds(extra ...string) map[string]string {
	values := map[string]string{"host": "example.s4hana.cloud.sap", "username": "u", "password": "p"}
	for i := 0; i+1 < len(extra); i += 2 {
		values[extra[i]] = extra[i+1]
	}
	return values
}

func resourceNames(c core.Catalog) (names []string) {
	for _, r := range c.Resources {
		names = append(names, r.Name)
	}
	return names
}

func TestDescribeListsCatalogServicesAsGroupsAndReadsNoMetadata(t *testing.T) {
	f := &fake{}
	catalog, err := f.reader().Describe(t.Context(), core.DescribeRequest{Credentials: creds()})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(resourceNames(catalog), " ")
	if got != "/sap/opu/odata/sap/API_A /sap/opu/odata/sap/API_BUSINESS_PARTNER /sap/opu/odata/sap/API_OTHER" {
		t.Fatalf("services %s (the internal catalog is hidden, pages are followed, names sort)", got)
	}
	if first := catalog.Resources[1]; !first.Group || first.Described || first.Description != "Partners" || catalog.Resources[0].Description != "SAP service API_A." {
		t.Fatalf("%+v", catalog.Resources[:2])
	}
	if strings.Contains(strings.Join(f.calls, " "), "$metadata") || len(catalog.Recommended) != 0 {
		t.Fatal("nothing is read or recommended until the user chooses")
	}
}

func TestDescribeUsesTheListedServicesWithoutTheCatalog(t *testing.T) {
	f := &fake{}
	catalog, err := f.reader().Describe(t.Context(), core.DescribeRequest{
		Credentials: creds("services", service+","+otherService+","+service)})
	if err != nil || len(catalog.Resources) != 2 || len(f.calls) != 0 {
		t.Fatalf("%v %v %v", err, resourceNames(catalog), f.calls)
	}
	if _, err := f.reader().Describe(t.Context(), core.DescribeRequest{Credentials: creds("services", "nonsense")}); !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}

func TestDescribeOpensServicesAndDescribesChosenSetsInFull(t *testing.T) {
	f := &fake{}
	catalog, err := f.reader().Describe(t.Context(), core.DescribeRequest{
		Credentials: creds("services", service), Resources: []string{service, service + "/A_Partner"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(resourceNames(catalog), " "); got != service+" "+service+"/A_Partner "+service+"/A_SalesOrderItem" {
		t.Fatalf("hidden sets are left out and sets sort by label: %s", got)
	}
	partner, item := catalog.Resources[1], catalog.Resources[2]
	if !partner.Described || item.Described || len(item.Fields) != 0 || partner.Label != "Business partner" || item.Label != "Sales order item" {
		t.Fatalf("%+v %+v", partner, item)
	}
	if partner.Sync.Mode != core.SyncFull || partner.Revision == "" || len(partner.UniqueKeys) != 1 || item.UniqueKeys[0][0] != "RecordKey" {
		t.Fatalf("%+v", partner)
	}
	want := map[string]struct {
		kind, comparison string
		identifier       bool
	}{"Id": {"text", "uuid", true}, "Name": {"text", "", false}, "Born": {"date", "", false}, "Amount": {"decimal", "", false}, "Count": {"integer", "", false}}
	for _, field := range partner.Fields {
		w := want[field.Name]
		if field.Type != w.kind || field.Comparison != w.comparison || field.Identifier != w.identifier || !field.Recommended {
			t.Errorf("%s: %+v", field.Name, field)
		}
	}
	if partner.Fields[0].Label != "Identifier" || partner.Fields[0].Description != "The partner id" || partner.Fields[1].Description != "Name of this record." {
		t.Fatalf("labels and descriptions: %+v", partner.Fields[:2])
	}
}

func TestDescribeCompositeKeysGetARecordKeyField(t *testing.T) {
	f := &fake{}
	catalog, err := f.reader().Describe(t.Context(), core.DescribeRequest{
		Credentials: creds("services", service), Resources: []string{service + "/A_SalesOrderItem"}})
	if err != nil {
		t.Fatal(err)
	}
	fields := catalog.Resources[2].Fields
	if fields[0].Name != "RecordKey" || !fields[0].Identifier || fields[1].Identifier || fields[2].Type != "integer" {
		t.Fatalf("%+v", fields)
	}
	if _, err := f.reader().Describe(t.Context(), core.DescribeRequest{
		Credentials: creds("services", service), Resources: []string{service + "/Missing"}}); !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}

func TestUnreadableServicesAreSkippedOnlyWhenTheyCameFromTheCatalog(t *testing.T) {
	ask := []string{"/sap/opu/odata/sap/API_A", otherService}
	f := &fake{status: map[string]int{ask[0] + "/$metadata": 403}}
	catalog, err := f.reader().Describe(t.Context(), core.DescribeRequest{Credentials: creds(), Resources: ask})
	if err != nil || !strings.Contains(strings.Join(resourceNames(catalog), " "), otherService+"/A_Partner") {
		t.Fatalf("catalog services skip an unreadable one: %v", err)
	}
	_, err = f.reader().Describe(t.Context(), core.DescribeRequest{Credentials: creds("services", strings.Join(ask, ",")), Resources: ask})
	var status *upstream.StatusError
	if !errors.As(err, &status) || status.Code != 403 || !strings.Contains(err.Error(), "API_A") {
		t.Fatalf("listed services must answer: %v", err)
	}
}

func TestTestChecksServicesAndAccess(t *testing.T) {
	for name, tc := range map[string]struct {
		status map[string]int
		extra  []string
		want   int
	}{
		"catalog ok":      {nil, nil, 0},
		"bad password":    {map[string]int{catalogPath: 401}, nil, 401},
		"no catalog":      {map[string]int{catalogPath: 404}, nil, 403},
		"listed ok":       {nil, []string{"services", service}, 0},
		"listed rejected": {map[string]int{service + "/$metadata": 403}, []string{"services", service}, 403},
	} {
		f := &fake{status: tc.status}
		err := f.reader().Test(t.Context(), creds(tc.extra...))
		var status *upstream.StatusError
		if tc.want == 0 && err != nil || tc.want != 0 && (!errors.As(err, &status) || status.Code != tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := (&fake{}).reader().Test(t.Context(), creds("host", "evil.example.com")); !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}

func lookup(t *testing.T, rows func(url.Values) string, request core.LookupRequest) (core.LookupResult, []url.Values) {
	t.Helper()
	var filters []url.Values
	r := New(testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/$metadata") {
			return 200, describeMeta
		}
		filters = append(filters, req.URL.Query())
		return 200, rows(req.URL.Query())
	})).(*reader)
	request.Credentials, request.Resource = creds(), service+"/A_Partner"
	result, err := r.Lookup(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return result, filters
}

func TestLookupBatchesKeysAndQuotesValues(t *testing.T) {
	var values [][]any
	for i := 0; i < 16; i++ {
		values = append(values, []any{"0a0a0a0a-0000-0000-0000-00000000000" + string(rune('a'+i%6))})
	}
	result, queries := lookup(t, func(url.Values) string {
		return `{"d":{"results":[{"Id":"0A0A0A0A-0000-0000-0000-00000000000a","Count":"7"}]}}`
	}, core.LookupRequest{Keys: []string{"Id"}, Values: values, Fields: []string{"Count"}})
	if len(queries) != 2 || len(result.Matches) != 16 || strings.Count(queries[0].Get("$filter"), " or ") != 14 {
		t.Fatalf("%d queries, %d matches", len(queries), len(result.Matches))
	}
	if !strings.HasPrefix(queries[0].Get("$filter"), "(Id eq guid'0a0a0a0a-") || queries[0].Get("$select") != "Id,Count" {
		t.Fatalf("filter %q select %q", queries[0].Get("$filter"), queries[0].Get("$select"))
	}
	first := result.Matches[0]
	if first.Count != 1 || !first.Exact || result.Matches[1].Count != 0 || !result.Matches[1].Exact {
		t.Fatalf("%+v", result.Matches[:2])
	}
	if len(result.Rows) != 1 || result.Rows[0]["Count"] != int64(7) {
		t.Fatalf("evidence %v", result.Rows)
	}
}

func TestLookupLiteralsAreEscapedAndTyped(t *testing.T) {
	for _, test := range []struct {
		value any
		kind  string
		want  string
	}{
		{"O'Brien", "Edm.String", "'O''Brien'"}, {float64(7), "Edm.Int32", "7"}, {"9", "Edm.Int64", "9L"},
		{"{0A0A0A0A-0000-0000-0000-00000000000A}", "Edm.Guid", "guid'0a0a0a0a-0000-0000-0000-00000000000a'"},
	} {
		if got, err := odataLiteral(test.value, test.kind); err != nil || got != test.want {
			t.Errorf("%v: %q %v", test.value, got, err)
		}
	}
	for _, bad := range [][2]any{{"x", "Edm.Int32"}, {"not-a-guid", "Edm.Guid"}, {"1.5", "Edm.Decimal"}} {
		if _, err := odataLiteral(bad[0], bad[1].(string)); !errors.Is(err, core.ErrInvalidRequest) {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestLookupIsNotExactWhenTheResultPageIsFullAndRefusesUnfilterableFields(t *testing.T) {
	full := `{"d":{"results":[{"Id":"1"}],"__next":"A_Partner?$skiptoken=1"}}`
	result, _ := lookup(t, func(url.Values) string { return full },
		core.LookupRequest{Keys: []string{"Id"}, Values: [][]any{{"0a0a0a0a-0000-0000-0000-00000000000a"}}})
	if result.Matches[0].Exact {
		t.Fatal("a split result cannot prove absence")
	}
	r := New(testsource.Client(func(*http.Request) (int, string) { return 200, describeMeta })).(*reader)
	_, err := r.Lookup(t.Context(), core.LookupRequest{
		Credentials: creds(), Resource: service + "/A_Partner", Keys: []string{"Name"}, Values: [][]any{{"x"}}})
	if !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}
