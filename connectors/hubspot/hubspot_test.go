package hubspot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func TestBaselineAndIncrementalArchive(t *testing.T) {
	changed := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	stamp := crm.Stamp(changed)
	var wantOverlap string // set once the baseline checkpoint exists
	gone := crm.Stamp(time.Now().Add(-time.Minute))
	var searched, archived bool
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.URL.Host != "api.hubapi.com" || r.Header.Get("Authorization") != "Bearer private" {
			t.Fatal("wrong upstream request")
		}
		switch {
		case r.URL.Path == "/crm/v3/properties/contacts":
			return 200, `{"results":[{"name":"amount","type":"number"},{"name":"active","type":"bool"},{"name":"lastmodifieddate","type":"datetime"}]}`
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/search"):
			var query struct {
				Properties []string `json:"properties"`
				Groups     []struct {
					Filters []map[string]string `json:"filters"`
				} `json:"filterGroups"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				t.Fatal(err)
			}
			if strings.Join(query.Properties, ",") != "hs_object_id,amount,active,lastmodifieddate" ||
				query.Groups[0].Filters[0]["value"] != wantOverlap || query.Groups[0].Filters[0]["operator"] != "GTE" {
				t.Fatalf("unexpected incremental body %#v", query)
			}
			searched = true
			return 200, `{"results":[]}`
		case r.URL.Query().Get("archived") == "true":
			if got := r.URL.Query().Get("properties"); got != "hs_object_id" {
				t.Fatalf("archive fields = %q", got)
			}
			archived = true
			return 200, `{"results":[{"properties":{"hs_object_id":"gone"},"archivedAt":"` + gone + `"}]}`
		default:
			if got := r.URL.Query().Get("properties"); got != "hs_object_id,amount,active,lastmodifieddate" {
				t.Fatalf("baseline fields = %q", got)
			}
			return 200, `{"results":[{"properties":{"hs_object_id":"1","amount":"9007199254740993.25","active":"true","lastmodifieddate":"` + stamp + `","extra":"ignore"}}]}`
		}
	})}
	reader := New(client)
	req := dataleaf.Request{Resource: "contacts", Fields: []string{"hs_object_id", "amount", "active"}, Key: "hs_object_id", StrictProjection: true, Credentials: map[string]string{"access_token": " private "}}
	var final dataleaf.Page
	collect := func(page dataleaf.Page) error { final = page; return nil }
	if err := reader.Read(context.Background(), req, collect); err != nil {
		t.Fatal(err)
	}
	if !final.Complete || !final.ProjectionAtSource || final.Checkpoint["since"] == nil || len(final.Rows) != 1 ||
		len(final.Rows[0]) != 3 || final.Rows[0]["hs_object_id"] != "1" || final.Rows[0]["amount"] != json.Number("9007199254740993.25") || final.Rows[0]["active"] != true {
		t.Fatalf("unexpected baseline %#v", final)
	}
	req.Checkpoint = final.Checkpoint
	since, err := time.Parse(time.RFC3339Nano, final.Checkpoint["since"].(string))
	if err != nil {
		t.Fatal(err)
	}
	wantOverlap = strconv.FormatInt(since.Add(-crm.Overlap).UnixMilli(), 10)
	if err := reader.Read(context.Background(), req, collect); err != nil {
		t.Fatal(err)
	}
	if !searched || !archived || !final.Complete || len(final.DeletedKeys) != 1 || final.DeletedKeys[0] != "gone" {
		t.Fatalf("unexpected incremental state %#v", final)
	}
}

func request(mutate func(*dataleaf.Request)) dataleaf.Request {
	r := dataleaf.Request{Resource: "contacts", Fields: []string{"hs_object_id"}, Key: "hs_object_id", BatchSize: 10,
		Credentials: map[string]string{"access_token": "private"}}
	mutate(&r)
	return r
}

func read(client *http.Client, req dataleaf.Request) ([]dataleaf.Page, error) {
	var pages []dataleaf.Page
	err := New(&http.Client{Transport: client.Transport}).Read(context.Background(), req, func(p dataleaf.Page) error { pages = append(pages, p); return nil })
	return pages, err
}

const withModified = `{"results":[{"name":"lastmodifieddate","type":"datetime"}]}`

func TestRetriesAndAuthErrors(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if strings.HasPrefix(r.URL.Path, "/crm/v3/properties") {
			return 200, withModified
		}
		if calls++; calls == 1 {
			return 429, `{}`
		}
		return 200, `{"results":[{"properties":{"hs_object_id":"1"}}]}`
	})}
	pages, err := read(client, request(func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "full"} }))
	if err != nil || calls != 2 || len(pages) != 1 || len(pages[0].Rows) != 1 {
		t.Fatalf("err=%v calls=%d pages=%v", err, calls, pages)
	}
	unauthorized := &http.Client{Transport: crmtest.Transport(func(*http.Request) (int, string) { return 401, `{}` })}
	_, err = read(unauthorized, request(func(*dataleaf.Request) {}))
	var status *upstream.StatusError
	if !errors.As(err, &status) || status.Code != 401 {
		t.Fatalf("got %v", err)
	}
}

func TestPaginationAfter(t *testing.T) {
	cases := map[string]struct {
		pages []string
		ok    bool
	}{
		"two pages": {[]string{`{"results":[],"paging":{"next":{"after":"2"}}}`, `{"results":[]}`}, true},
		"numeric":   {[]string{`{"results":[],"paging":{"next":{"after":2}}}`, `{"results":[]}`}, true},
		"repeat":    {[]string{`{"results":[],"paging":{"next":{"after":"2"}}}`, `{"results":[],"paging":{"next":{"after":"2"}}}`, `{"results":[]}`}, false},
		"bad type":  {[]string{`{"results":[],"paging":{"next":{"after":true}}}`}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			n := 0
			client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
				if strings.HasPrefix(r.URL.Path, "/crm/v3/properties") {
					return 200, withModified
				}
				if n > 0 && r.URL.Query().Get("after") != "2" {
					t.Fatalf("after = %q", r.URL.Query().Get("after"))
				}
				body := c.pages[min(n, len(c.pages)-1)]
				n++
				return 200, body
			})}
			_, err := read(client, request(func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "full"} }))
			if (err == nil) != c.ok {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestBadInputAndExpiry(t *testing.T) {
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) { return 200, withModified })}
	old := map[string]any{"format": format, "since": crm.Stamp(time.Now().Add(-100 * 24 * time.Hour))}
	cases := map[string]struct {
		mutate func(*dataleaf.Request)
		want   error
	}{
		"bad mode":  {func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "x"} }, dataleaf.ErrInvalidRequest},
		"wrong key": {func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "incremental"}; r.Key = "name" }, dataleaf.ErrInvalidRequest},
		"id missing": {func(r *dataleaf.Request) {
			r.Options = map[string]string{"mode": "incremental"}
			r.Fields = []string{"name"}
		}, dataleaf.ErrInvalidRequest},
		"expired": {func(r *dataleaf.Request) { r.Checkpoint = old }, dataleaf.ErrCheckpointExpired},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := read(client, request(c.mutate)); !errors.Is(err, c.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestIncrementalNeedsModifiedProperty(t *testing.T) {
	client := &http.Client{Transport: crmtest.Transport(func(*http.Request) (int, string) { return 200, `{"results":[{"name":"name","type":"string"}]}` })}
	_, err := read(client, request(func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "incremental"} }))
	if !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}
