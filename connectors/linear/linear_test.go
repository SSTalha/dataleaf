package linear

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	querySchema = `{"data":{"__type":{"fields":[{"name":"issues","args":[{"name":"filter","type":{"kind":"INPUT_OBJECT","name":"IssueFilter"}},{"name":"orderBy","type":{"kind":"ENUM","name":"PaginationOrderBy"}},{"name":"includeArchived","type":{"kind":"SCALAR","name":"Boolean"}}],"type":{"kind":"OBJECT","name":"IssueConnection"}}]}}}`
	plainSchema = `{"data":{"__type":{"fields":[{"name":"issues","args":[],"type":{"kind":"OBJECT","name":"IssueConnection"}}]}}}`
	linkSchema  = `{"data":{"__type":{"fields":[{"name":"nodes","type":{"kind":"LIST","ofType":{"kind":"OBJECT","name":"Issue"}}}]}}}`
	nodeSchema  = `{"data":{"__type":{"fields":[{"name":"team","type":{"kind":"OBJECT","name":"Team"}},{"name":"updatedAt","type":{"kind":"SCALAR","name":"DateTime"}},{"name":"estimate","type":{"kind":"SCALAR","name":"Float"}}]}}}`
	plainNode   = `{"data":{"__type":{"fields":[{"name":"estimate","type":{"kind":"SCALAR","name":"Float"}}]}}}`
	empty       = `{"data":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}`
)

type call struct {
	Query     string                     `json:"query"`
	Variables map[string]json.RawMessage `json:"variables"`
}

// serve answers schema queries from the given documents and data queries from data.
func serve(t *testing.T, query, node string, data func(call) (int, string)) *http.Client {
	t.Helper()
	return &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		if r.URL.Host != "api.linear.app" || r.Header.Get("Authorization") != "linear-token" || r.Method != http.MethodPost {
			t.Fatal("wrong upstream request")
		}
		var c call
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Fatal(err)
		}
		switch string(c.Variables["name"]) {
		case `"Query"`:
			return 200, query
		case `"IssueConnection"`:
			return 200, linkSchema
		case `"Issue"`:
			return 200, node
		}
		return data(c)
	})}
}

func request(fields ...string) dataleaf.Request {
	return dataleaf.Request{Resource: "issues", Fields: fields, BatchSize: 10, Credentials: map[string]string{"api_key": "linear-token"}}
}

func run(t *testing.T, client *http.Client, req dataleaf.Request) ([]dataleaf.Page, error) {
	var pages []dataleaf.Page
	err := New(client).Read(t.Context(), req, func(p dataleaf.Page) error { pages = append(pages, p); return nil })
	return pages, err
}

func TestProjectionPaginationAndResume(t *testing.T) {
	stamp := crm.Stamp(time.Now().Add(-time.Minute))
	var continued, filtered bool
	client := serve(t, querySchema, nodeSchema, func(c call) (int, string) {
		if !strings.Contains(c.Query, "nodes { team { id } estimate updatedAt }") || !strings.Contains(c.Query, "includeArchived: true") {
			t.Fatalf("unexpected projection %q", c.Query)
		}
		if filter := string(c.Variables["filter"]); filter != "" {
			if !strings.Contains(c.Query, "$filter: IssueFilter") {
				t.Fatalf("unexpected filter %s", filter)
			}
			filtered = true
			return 200, empty
		}
		if string(c.Variables["after"]) == `"cursor"` {
			continued = true
			return 200, empty
		}
		return 200, `{"data":{"issues":{"nodes":[{"team":{"id":"team-1"},"estimate":9007199254740993,"updatedAt":"` + stamp + `"}],"pageInfo":{"hasNextPage":true,"endCursor":"cursor"}}}}`
	})
	req := request("teamId", "estimate")
	pages, err := run(t, client, req)
	final := pages[len(pages)-1]
	if err != nil || !continued || !final.ProjectionAtSource || !final.Complete || final.Checkpoint["since"] != stamp ||
		len(final.Rows) != 1 || len(final.Rows[0]) != 2 || final.Rows[0]["teamId"] != "team-1" || final.Rows[0]["estimate"] != json.Number("9007199254740993") {
		t.Fatalf("unexpected baseline %v %#v", err, final)
	}
	req.Checkpoint = final.Checkpoint
	pages, err = run(t, client, req)
	final = pages[len(pages)-1]
	if err != nil || !filtered || !final.Complete || len(final.Rows) != 0 {
		t.Fatalf("unexpected incremental page %v %#v", err, final)
	}
}

func TestMultiPageFlush(t *testing.T) {
	client := serve(t, querySchema, nodeSchema, func(c call) (int, string) {
		if string(c.Variables["after"]) == `"c1"` {
			return 200, `{"data":{"issues":{"nodes":[{"estimate":3,"updatedAt":"2026-01-02T03:04:05.000Z"}],"pageInfo":{"hasNextPage":false}}}}`
		}
		return 200, `{"data":{"issues":{"nodes":[{"estimate":1,"updatedAt":"2026-01-02T03:04:05.000Z"},{"estimate":2,"updatedAt":"2026-01-02T03:04:05.000Z"}],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}`
	})
	req := request("estimate")
	req.BatchSize = 2
	pages, err := run(t, client, req)
	if err != nil || len(pages) != 2 || len(pages[0].Rows) != 2 || pages[0].Complete || len(pages[1].Rows) != 1 || !pages[1].Complete {
		t.Fatalf("pages %v err %v", pages, err)
	}
}

func TestFailurePaths(t *testing.T) {
	loop := `{"data":{"issues":{"nodes":[{"estimate":1}],"pageInfo":{"hasNextPage":true,"endCursor":"same"}}}}`
	badTime := `{"data":{"issues":{"nodes":[{"estimate":1,"updatedAt":"yesterday"}],"pageInfo":{"hasNextPage":false}}}}`
	for _, tick := range []struct {
		name         string
		query, node  string
		mutate       func(*dataleaf.Request)
		answer       string
		status       int
		wantInvalid  bool
		wantExpired  bool
		wantStatus   int
		wantContains string
	}{
		{name: "unknown field", mutate: func(r *dataleaf.Request) { r.Fields = []string{"nope"} }, wantInvalid: true},
		{name: "incremental unsupported", query: plainSchema, node: plainNode, mutate: func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "incremental"} }, wantInvalid: true},
		{name: "checkpoint without filter", query: plainSchema, node: plainNode, mutate: func(r *dataleaf.Request) { r.Checkpoint = map[string]any{"format": format} }, wantInvalid: true},
		{name: "bad checkpoint format", mutate: func(r *dataleaf.Request) { r.Checkpoint = map[string]any{"format": "other"} }, wantInvalid: true},
		{name: "bad checkpoint time", mutate: func(r *dataleaf.Request) { r.Checkpoint = map[string]any{"format": format, "since": "yesterday"} }, wantInvalid: true},
		{name: "hash mismatch", mutate: func(r *dataleaf.Request) {
			r.Checkpoint = map[string]any{"format": format, "fields": "stale", "since": crm.Stamp(time.Now())}
		}, wantExpired: true},
		{name: "repeated cursor", answer: loop, wantContains: "repeated"},
		{name: "invalid time", answer: badTime, wantContains: "modification time"},
		{name: "unauthenticated", answer: `{"errors":[{"extensions":{"code":"AUTHENTICATION_ERROR"}}]}`, wantStatus: 401},
		{name: "forbidden", answer: `{"errors":[{"extensions":{"code":"FORBIDDEN"}}]}`, wantStatus: 403},
		{name: "forbidden under 400", status: 400, answer: `{"errors":[{"extensions":{"code":"FORBIDDEN"}}]}`, wantStatus: 403},
		{name: "rate limited under 400", status: 400, answer: `{"errors":[{"extensions":{"code":"RATELIMITED"}}]}`, wantStatus: 429},
		{name: "validation", status: 400, answer: `{"errors":[{"extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}]}`, wantInvalid: true},
		{name: "unknown graphql error", answer: `{"errors":[{"message":"boom"}]}`, wantContains: "could not complete"},
		{name: "http unauthorized", status: 401, answer: `{}`, wantStatus: 401},
	} {
		t.Run(tick.name, func(t *testing.T) {
			q, n := tick.query, tick.node
			if q == "" {
				q, n = querySchema, nodeSchema
			}
			client := serve(t, q, n, func(call) (int, string) {
				if tick.answer == "" {
					t.Fatal("reached the data query")
				}
				if tick.status != 0 {
					return tick.status, tick.answer
				}
				return 200, tick.answer
			})
			req := request("estimate")
			if tick.mutate != nil {
				tick.mutate(&req)
			}
			_, err := run(t, client, req)
			var status *upstream.StatusError
			switch {
			case err == nil:
				t.Fatal("expected an error")
			case tick.wantInvalid && !errors.Is(err, dataleaf.ErrInvalidRequest),
				tick.wantExpired && !errors.Is(err, dataleaf.ErrCheckpointExpired),
				tick.wantStatus != 0 && (!errors.As(err, &status) || status.Code != tick.wantStatus),
				tick.wantContains != "" && !strings.Contains(err.Error(), tick.wantContains):
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestSchemaIsCachedPerToken(t *testing.T) {
	schemaCalls := 0
	client := &http.Client{Transport: crmtest.Transport(func(r *http.Request) (int, string) {
		var c call
		_ = json.NewDecoder(r.Body).Decode(&c)
		switch string(c.Variables["name"]) {
		case `"Query"`:
			schemaCalls++
			return 200, querySchema
		case `"IssueConnection"`:
			return 200, linkSchema
		case `"Issue"`:
			return 200, nodeSchema
		}
		return 200, empty
	})}
	reader := New(client)
	for _, key := range []string{"a", "a", "b"} {
		req := request("estimate")
		req.Credentials["api_key"] = key
		if err := reader.Read(t.Context(), req, func(dataleaf.Page) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if schemaCalls != 2 {
		t.Fatalf("introspected %d times, want 2", schemaCalls)
	}
}
