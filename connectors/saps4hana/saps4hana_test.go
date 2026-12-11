package saps4hana

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/SSTalha/dataleaf/internal/upstream"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
)

const service = "/sap/opu/odata/sap/API_BUSINESS_PARTNER"
const metadata = `<edmx:Edmx Version="1.0" xmlns:edmx="http://schemas.microsoft.com/ado/2007/06/edmx" xmlns:sap="http://www.sap.com/Protocols/SAPData">
 <edmx:DataServices>
  <Schema Namespace="API_BUSINESS_PARTNER" Alias="BP" xmlns="http://schemas.microsoft.com/ado/2008/09/edm">
   <EntityType Name="PartnerType">
    <Key><PropertyRef Name="BusinessPartner"/><PropertyRef Name="AddressID"/></Key>
    <Property Name="BusinessPartner" Type="Edm.String"/>
    <Property Name="AddressID" Type="Edm.String"/>
    <Property Name="CreationDate" Type="Edm.DateTime" sap:display-format="Date"/>
    <Property Name="LastChangeDateTime" Type="Edm.DateTimeOffset"/>
    <Property Name="Balance" Type="Edm.Decimal"/>
    <Property Name="Counter" Type="Edm.Int64"/>
    <Property Name="Photo" Type="Edm.Binary"/>
   </EntityType>
   <EntityContainer Name="C">
    <EntitySet Name="Partners" EntityType="BP.PartnerType"/>
   </EntityContainer>
  </Schema>
 </edmx:DataServices>
</edmx:Edmx>`

func TestFetchUsesMetadataProjectionAndRebasesNativeLinks(t *testing.T) {
	calls := 0
	client := testsource.Client(func(request *http.Request) (int, string) {
		calls++
		username, password, ok := request.BasicAuth()
		if request.URL.Host != "example-api.s4hana.cloud.sap" || request.Method != "GET" || !ok || username != "u" || password != "mock" {
			t.Fatalf("unsafe or incorrect SAP request %s", request.URL)
		}
		var body string
		switch calls {
		case 1:
			if request.URL.Path != service+"/$metadata" {
				t.Fatalf("unexpected metadata path %s", request.URL.Path)
			}
			body = metadata
		case 2:
			query := request.URL.Query()
			if query.Get("$select") != "CreationDate,LastChangeDateTime,Balance,Counter,BusinessPartner,AddressID" || query.Get("$orderby") != "BusinessPartner,AddressID" || query.Get("$skip") != "0" {
				t.Fatalf("unexpected first query: %v", query)
			}
			body = `{"d":{"results":[{"BusinessPartner":"10","AddressID":"A","CreationDate":"/Date(1492041600000)/","LastChangeDateTime":"/Date(1492041600123+0000)/","Balance":"12.500001","Counter":"9007199254740993","Photo":"unrequested"}],"__next":"https://internal` + service + `/Partners?$skiptoken=1"}}`
		case 3:
			if request.URL.Query().Get("$skiptoken") != "1" {
				t.Fatalf("unexpected continuation %s", request.URL)
			}
			body = `{"d":[{"BusinessPartner":"11","AddressID":"B"}]}`
		default:
			t.Fatalf("unexpected request %s", request.URL)
		}
		return 200, body
	})
	var pages []dataleaf.Page
	err := New(client).Read(t.Context(), dataleaf.Request{
		Credentials: map[string]string{"host": "https://example.s4hana.cloud.sap/ui", "username": "u", "password": "mock"},
		Resource:    service + "/Partners", Fields: []string{"RecordKey", "CreationDate", "LastChangeDateTime", "Balance", "Counter"}, BatchSize: 1,
	}, func(page dataleaf.Page) error {
		pages = append(pages, page)
		return nil
	})
	if err != nil || calls != 3 || len(pages) != 3 || !pages[2].Complete {
		t.Fatalf("unexpected response: %v, %d calls, %v", pages, calls, err)
	}
	row := pages[0].Rows[0]
	if len(row) != 5 || row["RecordKey"] != "10|A" || row["CreationDate"] != "2017-04-13" ||
		row["LastChangeDateTime"] != "2017-04-13T00:00:00.123Z" || row["Balance"] != json.Number("12.500001") ||
		row["Counter"] != int64(9007199254740993) {
		t.Fatalf("unexpected SAP projection: %v", row)
	}
}

func TestContinuationStaysWithinCollection(t *testing.T) {
	for _, link := range []string{
		"https://internal" + service + "/Other?$skiptoken=1",
		"https://internal" + service + "/Partners#fragment",
		service + "/Partners/%2e%2e?$skiptoken=1",
	} {
		if _, err := continuation(service+"/Partners", link); err == nil {
			t.Errorf("accepted continuation %s", link)
		}
	}
}

func TestContinuationAcceptsEquivalentPaths(t *testing.T) {
	resource := service + "/Partners"
	for link, want := range map[string]string{
		"https://internal" + service + "/Partners":              resource,
		"https://internal" + service + "/Partners?$skiptoken=1": resource + "?$skiptoken=1",
		service + "/Partner%73?$skiptoken=1":                    resource + "?$skiptoken=1",
		"Partners?$skiptoken=2":                                 resource + "?$skiptoken=2",
		"?$skiptoken=3":                                         resource + "?$skiptoken=3",
	} {
		if got, err := continuation(resource, link); err != nil || got != want {
			t.Errorf("%s: %q %v", link, got, err)
		}
	}
}

func TestParseCredentials(t *testing.T) {
	good := map[string]string{
		"example.s4hana.cloud.sap":                  "https://example-api.s4hana.cloud.sap",
		"https://Example-API.s4hana.cloud.sap/ui#x": "https://example-api.s4hana.cloud.sap",
		"my300.s4hana.ondemand.com":                 "https://my300-api.s4hana.ondemand.com",
	}
	for host, origin := range good {
		got, err := parseCredentials(map[string]string{"host": host, "username": "u", "password": "p"})
		if err != nil || got.origin != origin {
			t.Errorf("%s: %+v %v", host, got, err)
		}
	}
	for _, host := range []string{"", "evil.com", "example.s4hana.cloud.sap.evil.com", "s4hana.cloud.sap", "a@b.s4hana.cloud.sap", "http://x.s4hana.cloud.sap:99"} {
		if _, err := parseCredentials(map[string]string{"host": host, "username": "u", "password": "p"}); err == nil {
			t.Errorf("accepted host %q", host)
		}
	}
	for _, c := range []map[string]string{{"username": "", "password": "p"}, {"username": "u", "password": ""}} {
		c["host"] = "example.s4hana.cloud.sap"
		if _, err := parseCredentials(c); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
}

func TestValue(t *testing.T) {
	tests := []struct {
		name string
		raw  any
		prop property
		want any
	}{
		{"empty string is null", "", property{Kind: "Edm.String"}, nil},
		{"non-string passes through", true, property{Kind: "Edm.Boolean"}, true},
		{"date only", "/Date(1492041600000)/", property{Kind: "Edm.DateTime", Display: "Date"}, "2017-04-13"},
		{"datetime", "/Date(1492041600123)/", property{Kind: "Edm.DateTime"}, "2017-04-13T00:00:00.123Z"},
		{"negative epoch", "/Date(-1000)/", property{Kind: "Edm.DateTimeOffset"}, "1969-12-31T23:59:59.000Z"},
		{"malformed date kept", "2017-04-13", property{Kind: "Edm.DateTime"}, "2017-04-13"},
		{"out of range date kept", "/Date(99999999999999999)/", property{Kind: "Edm.DateTime"}, "/Date(99999999999999999)/"},
		{"int", "42", property{Kind: "Edm.Int32"}, int64(42)},
		{"bad int kept", "4x", property{Kind: "Edm.Int32"}, "4x"},
		{"decimal", "1.50", property{Kind: "Edm.Decimal"}, json.Number("1.50")},
		{"bad decimal kept", "1,5", property{Kind: "Edm.Decimal"}, "1,5"},
		{"string untouched", "007", property{Kind: "Edm.String"}, "007"},
	}
	for _, tc := range tests {
		if got := value(tc.raw, tc.prop); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %#v want %#v", tc.name, got, tc.want)
		}
	}
}

func TestMetadataEntitiesAreNotExpanded(t *testing.T) {
	doc := `<!DOCTYPE x [<!ENTITY a "boom">]>` + strings.Replace(metadata, `Name="Partners"`, `Name="&a;"`, 1)
	if _, err := collection([]byte(doc), "Partners"); err == nil {
		t.Fatal("accepted metadata with a custom entity")
	}
}

type sap struct {
	t         *testing.T
	metadata  string
	data      func(query url.Values) (int, string)
	metaCalls int
	queries   []url.Values
}

func (s *sap) client() *http.Client {
	return testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/$metadata") {
			s.metaCalls++
			return 200, s.metadata
		}
		s.queries = append(s.queries, req.URL.Query())
		return s.data(req.URL.Query())
	})
}

func (s *sap) read(r dataleaf.Reader, fields ...string) ([]dataleaf.Page, error) {
	var pages []dataleaf.Page
	err := r.Read(context.Background(), dataleaf.Request{
		Credentials: map[string]string{"host": "example.s4hana.cloud.sap", "username": "u", "password": "p"},
		Resource:    service + "/Partners", Fields: fields,
	}, func(p dataleaf.Page) error { pages = append(pages, p); return nil })
	return pages, err
}

func rowCount(pages []dataleaf.Page) (n int) {
	for _, p := range pages {
		n += len(p.Rows)
	}
	return n
}

func TestNonPageableEntityIsReadWithoutWindow(t *testing.T) {
	s := &sap{metadata: strings.Replace(metadata, `EntityType="BP.PartnerType"`, `EntityType="BP.PartnerType" sap:pageable="false"`, 1),
		data: func(url.Values) (int, string) { return 200, `{"d":{"results":[{"BusinessPartner":"1"}]}}` }}
	pages, err := s.read(New(s.client()), "BusinessPartner")
	q := s.queries[0]
	if err != nil || len(s.queries) != 1 || q.Has("$top") || q.Has("$skip") || q.Has("$orderby") || !pages[len(pages)-1].Complete {
		t.Fatalf("%v %v %v", pages, s.queries, err)
	}
}

func TestSkipWindowAdvancesUntilShortPage(t *testing.T) {
	s := &sap{metadata: metadata, data: func(q url.Values) (int, string) {
		if q.Get("$skip") == "1000" {
			return 200, `{"d":{"results":[{"BusinessPartner":"x"}]}}`
		}
		return 200, `{"d":{"results":[` + strings.TrimSuffix(strings.Repeat(`{"BusinessPartner":"x"},`, 1000), ",") + `]}}`
	}}
	pages, err := s.read(New(s.client()), "BusinessPartner")
	if err != nil || rowCount(pages) != 1001 || len(s.queries) != 2 || s.queries[1].Get("$skip") != "1000" {
		t.Fatalf("rows %d queries %v err %v", rowCount(pages), s.queries, err)
	}
}

func TestRecordKeyWithNonKeyFieldSelectsKeys(t *testing.T) {
	s := &sap{metadata: metadata, data: func(url.Values) (int, string) {
		return 200, `{"d":{"results":[{"Balance":"1","BusinessPartner":"1","AddressID":"A"}]}}`
	}}
	pages, err := s.read(New(s.client()), "RecordKey", "Balance")
	if err != nil || s.queries[0].Get("$select") != "Balance,BusinessPartner,AddressID" ||
		!reflect.DeepEqual(pages[0].Rows[0], map[string]any{"RecordKey": "1|A", "Balance": json.Number("1")}) {
		t.Fatalf("%v %v %v", pages, s.queries, err)
	}
}

func TestMetadataIsCachedAcrossReads(t *testing.T) {
	s := &sap{metadata: metadata, data: func(url.Values) (int, string) { return 200, `{"d":{"results":[]}}` }}
	r := New(s.client())
	for range 2 {
		if _, err := s.read(r, "BusinessPartner"); err != nil {
			t.Fatal(err)
		}
	}
	if s.metaCalls != 1 {
		t.Fatalf("metadata fetched %d times", s.metaCalls)
	}
}

func TestRejectedMetadataAndFields(t *testing.T) {
	data := func(url.Values) (int, string) { return 200, `{"d":[]}` }
	for name, tc := range map[string]struct {
		metadata string
		fields   []string
	}{
		"unknown field":  {metadata, []string{"Nope"}},
		"binary field":   {metadata, []string{"Photo"}},
		"OData V4":       {strings.Replace(metadata, `Version="1.0"`, `Version="4.0"`, 1), []string{"BusinessPartner"}},
		"unknown entity": {strings.Replace(metadata, `Name="Partners"`, `Name="Other"`, 1), []string{"BusinessPartner"}},
		"bad XML":        {"<html>", []string{"BusinessPartner"}},
	} {
		s := &sap{metadata: tc.metadata, data: data}
		if _, err := s.read(New(s.client()), tc.fields...); err == nil {
			t.Errorf("%s accepted", name)
		}
		if len(s.queries) != 0 {
			t.Errorf("%s reached data", name)
		}
	}
}

func TestSourceStatuses(t *testing.T) {
	for _, code := range []int{401, 403} {
		client := testsource.Client(func(*http.Request) (int, string) { return code, "" })
		s := &sap{}
		_, err := s.read(New(client), "BusinessPartner")
		var status *upstream.StatusError
		if !errors.As(err, &status) || status.Code != code {
			t.Errorf("%d: %v", code, err)
		}
	}
	calls := 0
	s := &sap{metadata: metadata, data: func(url.Values) (int, string) {
		if calls++; calls == 1 {
			return 429, ""
		}
		return 200, `{"d":{"results":[]}}`
	}}
	if _, err := s.read(New(s.client()), "BusinessPartner"); err != nil || calls != 2 {
		t.Fatalf("429 not retried: calls %d err %v", calls, err)
	}
}

func TestBadHostNeverReachesNetwork(t *testing.T) {
	client := testsource.Client(func(*http.Request) (int, string) {
		t.Fatal("request reached the network")
		return 500, ""
	})
	err := New(client).Read(context.Background(), dataleaf.Request{
		Credentials: map[string]string{"host": "evil.example.com", "username": "u", "password": "p"},
		Resource:    service + "/Partners", Fields: []string{"BusinessPartner"},
	}, nil)
	if !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatal(err)
	}
}
