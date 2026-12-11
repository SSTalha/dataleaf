package salesforce

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
)

func TestExtractAndResume(t *testing.T) {
	stamp := crm.Stamp(time.Now().Add(-time.Hour))
	var queries []string
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			if r.URL.Host != "acme.my.salesforce.com" || r.ParseForm() != nil || r.Form.Get("client_secret") != "secret" {
				t.Fatal("invalid token request")
			}
			return 200, `{"access_token":"token"}`
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Fatalf("authorization = %q", got)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/describe"):
			return 200, `{"fields":[{"name":"SystemModstamp"},{"name":"IsDeleted"}]}`
		case strings.HasSuffix(r.URL.Path, "/query/page-2"):
			return 200, `{"done":true,"records":[]}`
		case strings.HasSuffix(r.URL.Path, "/queryAll"):
			queries = append(queries, r.URL.Query().Get("q"))
			return 200, `{"done":true,"records":[{"Id":"gone","SystemModstamp":"` + stamp + `"}]}`
		case strings.HasSuffix(r.URL.Path, "/query"):
			queries = append(queries, r.URL.Query().Get("q"))
			return 200, `{"done":false,"nextRecordsUrl":"/services/data/v62.0/query/page-2","records":[{"Amount":9007199254740993,"SystemModstamp":"` + stamp + `","hidden":"remove"}]}`
		default:
			t.Fatalf("unexpected request %s", r.URL.Path)
			return 500, ""
		}
	})}
	reader := New(client)
	req := dataleaf.Request{
		Resource: "Opportunity", Fields: []string{"Id", "Amount"}, Key: "Id", BatchSize: 1,
		Credentials: map[string]string{"instance_url": "https://ACME.my.salesforce.com/", "client_id": "app-main", "client_secret": "secret"},
	}
	var pages []dataleaf.Page
	collect := func(page dataleaf.Page) error { pages = append(pages, page); return nil }
	if err := reader.Read(context.Background(), req, collect); err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || len(pages[0].Rows) != 1 || !pages[0].ProjectionAtSource || pages[0].Complete || pages[0].Checkpoint != nil ||
		len(pages[0].Rows[0]) != 2 || pages[0].Rows[0]["Amount"] != json.Number("9007199254740993") ||
		!pages[1].Complete || pages[1].Checkpoint["since"] == nil { // idle objects advance to started-Overlap, not to the row time
		t.Fatalf("unexpected baseline pages %#v", pages)
	}
	req.Checkpoint = pages[1].Checkpoint
	pages = nil
	if err := reader.Read(context.Background(), req, collect); err != nil {
		t.Fatal(err)
	}
	if len(queries) != 3 || queries[0] != "SELECT Id, Amount, SystemModstamp FROM Opportunity ORDER BY SystemModstamp ASC" ||
		!strings.Contains(queries[1], " WHERE SystemModstamp >= ") || !strings.HasSuffix(queries[2], " AND IsDeleted = true") {
		t.Fatalf("unexpected queries %#v", queries)
	}
	if len(pages) != 3 || len(pages[1].DeletedKeys) != 1 || pages[1].DeletedKeys[0] != "gone" || !pages[2].Complete {
		t.Fatalf("deleted records %#v", pages[1])
	}
	req.Fields = []string{"Id", "Name"}
	if err := reader.Read(context.Background(), req, collect); !errors.Is(err, dataleaf.ErrCheckpointExpired) {
		t.Fatalf("changed projection returned %v", err)
	}
}

func TestForeignContinuationNeverGetsCredentials(t *testing.T) {
	var reads int
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.URL.Host != "acme.my.salesforce.com" {
			t.Fatalf("sent credentials to %s", r.URL.Host)
		}
		reads++
		if r.Method == http.MethodPost {
			return 200, `{"access_token":"token"}`
		}
		return 200, `{"done":false,"nextRecordsUrl":"https://outside.test/page","records":[{"Id":"one"}]}`
	})}
	req := dataleaf.Request{
		Resource: "Account", Fields: []string{"Id"}, BatchSize: 1, Options: map[string]string{"mode": "full"},
		Credentials: map[string]string{"instance_url": "acme.my.salesforce.com", "client_id": "app-foreign", "client_secret": "secret"},
	}
	emits := 0
	err := New(client).Read(context.Background(), req, func(page dataleaf.Page) error {
		if page.Complete || page.Checkpoint != nil {
			t.Fatal("incomplete read reported a checkpoint")
		}
		emits++
		return nil
	})
	if err == nil || reads != 2 || emits != 1 {
		t.Fatalf("foreign continuation returned %v after %d requests, %d pages", err, reads, emits)
	}
}

func creds(id string) map[string]string {
	return map[string]string{"instance_url": "acme.my.salesforce.com", "client_id": id, "client_secret": "secret"}
}

func TestReauthAndRetry(t *testing.T) {
	var signIns, queries int
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			signIns++
			return 200, `{"access_token":"t` + strings.Repeat("x", signIns) + `"}`
		}
		queries++
		switch {
		case queries == 1 && r.Header.Get("Authorization") != "Bearer tx":
			t.Fatal("first query must use first token")
		case queries == 1:
			return 401, `{}`
		case queries == 2 && r.Header.Get("Authorization") != "Bearer txx":
			t.Fatalf("not re-authenticated: %q", r.Header.Get("Authorization"))
		case queries == 2:
			return 429, `{}`
		}
		return 200, `{"done":true,"records":[{"Id":"1"}]}`
	})}
	req := dataleaf.Request{Resource: "Account", Fields: []string{"Id"}, BatchSize: 10,
		Options: map[string]string{"mode": "full"}, Credentials: creds("app-reauth")}
	var rows int
	err := New(client).Read(context.Background(), req, func(p dataleaf.Page) error { rows += len(p.Rows); return nil })
	if err != nil || rows != 1 || signIns != 2 || queries != 3 {
		t.Fatalf("err=%v rows=%d signIns=%d queries=%d", err, rows, signIns, queries)
	}
	// The second read reuses the cached token.
	if err := New(client).Read(context.Background(), req, func(dataleaf.Page) error { return nil }); err != nil || signIns != 2 {
		t.Fatalf("cache miss: err=%v signIns=%d", err, signIns)
	}
}

func TestPagination(t *testing.T) {
	cases := map[string]struct {
		body string
		ok   bool
	}{
		"next page":       {`{"done":false,"nextRecordsUrl":"/services/data/v62.0/query/p2","records":[]}`, true},
		"done false only": {`{"done":false,"records":[]}`, false},
		"repeat":          {`{"done":false,"nextRecordsUrl":"/services/data/v62.0/query/p2","records":[]}`, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			pages := 0
			client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
				if r.Method == http.MethodPost {
					return 200, `{"access_token":"token"}`
				}
				pages++
				if c.ok && pages == 2 {
					return 200, `{"done":true,"records":[]}`
				}
				return 200, c.body
			})}
			req := dataleaf.Request{Resource: "Account", Fields: []string{"Id"}, BatchSize: 1,
				Options: map[string]string{"mode": "full"}, Credentials: creds("app-page-" + strings.ReplaceAll(name, " ", ""))}
			err := New(client).Read(context.Background(), req, func(dataleaf.Page) error { return nil })
			if (err == nil) != c.ok {
				t.Fatalf("err=%v after %d pages", err, pages)
			}
		})
	}
}

func TestBadInput(t *testing.T) {
	describe := func(body string) *http.Client {
		return &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
			if r.Method == http.MethodPost {
				return 200, `{"access_token":"token"}`
			}
			return 200, body
		})}
	}
	withModstamp := describe(`{"fields":[{"name":"SystemModstamp"}]}`)
	noModstamp := describe(`{"fields":[{"name":"Name"}]}`)
	base := func(mutate func(*dataleaf.Request)) dataleaf.Request {
		r := dataleaf.Request{Resource: "Account", Fields: []string{"Id"}, Key: "Id", BatchSize: 1, Credentials: creds("app-bad")}
		mutate(&r)
		return r
	}
	cases := map[string]struct {
		client *http.Client
		req    dataleaf.Request
		want   error
	}{
		"unknown mode":             {withModstamp, base(func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "bogus"} }), dataleaf.ErrInvalidRequest},
		"wrong key":                {withModstamp, base(func(r *dataleaf.Request) { r.Key = "Name" }), dataleaf.ErrInvalidRequest},
		"id not selected":          {withModstamp, base(func(r *dataleaf.Request) { r.Fields = []string{"Name"} }), dataleaf.ErrInvalidRequest},
		"no modstamp, incremental": {noModstamp, base(func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "incremental"} }), dataleaf.ErrInvalidRequest},
		"expired checkpoint": {withModstamp, base(func(r *dataleaf.Request) {
			r.Checkpoint = map[string]any{"format": format, "since": crm.Stamp(time.Now().Add(-30 * 24 * time.Hour))}
		}), nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := New(c.client).Read(context.Background(), c.req, func(dataleaf.Page) error { return nil })
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("got %v", err)
			}
			if c.want == nil && err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestExpiredCheckpoint(t *testing.T) {
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			return 200, `{"access_token":"token"}`
		}
		return 200, `{"fields":[{"name":"SystemModstamp"},{"name":"IsDeleted"}]}`
	})}
	req := dataleaf.Request{Resource: "Account", Fields: []string{"Id"}, Key: "Id", BatchSize: 1, Credentials: creds("app-expired"),
		Checkpoint: map[string]any{"format": format, "since": crm.Stamp(time.Now().Add(-30 * 24 * time.Hour))}}
	if err := New(client).Read(context.Background(), req, func(dataleaf.Page) error { return nil }); !errors.Is(err, dataleaf.ErrCheckpointExpired) {
		t.Fatalf("got %v", err)
	}
}

func TestMissingModstampOnRow(t *testing.T) {
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		switch {
		case r.Method == http.MethodPost:
			return 200, `{"access_token":"token"}`
		case strings.HasSuffix(r.URL.Path, "/describe"):
			return 200, `{"fields":[{"name":"SystemModstamp"}]}`
		}
		return 200, `{"done":true,"records":[{"Id":"1"}]}`
	})}
	req := dataleaf.Request{Resource: "Account", Fields: []string{"Id"}, Key: "Id", BatchSize: 1, Credentials: creds("app-nomod")}
	if err := New(client).Read(context.Background(), req, func(dataleaf.Page) error { return nil }); err == nil {
		t.Fatal("expected error")
	}
}

func TestQueryLengthCheckedAfterEncoding(t *testing.T) {
	s := &session{}
	// 6000 characters that each encode to three: under the limit raw, over it encoded.
	err := s.query(context.Background(), strings.Repeat("<", 6000), false, nil)
	if !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}
