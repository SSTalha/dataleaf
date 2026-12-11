package velosity

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) { return t(req) }

func reply(status int, body string, headers ...string) *http.Response {
	h := make(http.Header)
	for _, c := range headers {
		h.Add("Set-Cookie", c)
	}
	h.Set("Retry-After", "0")
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func run(t *testing.T, fn func(int, *http.Request) *http.Response, req dataleaf.Request) ([]dataleaf.Page, int, error) {
	t.Helper()
	var calls int
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		return fn(calls, r), nil
	})}
	if req.Credentials == nil {
		req.Credentials = map[string]string{"api_key": "key"}
	}
	var pages []dataleaf.Page
	err := New(client).Read(t.Context(), req, func(p dataleaf.Page) error {
		pages = append(pages, p)
		return nil
	})
	return pages, calls, err
}

func TestNativePagesReuseCookiesAndProjectRows(t *testing.T) {
	req := dataleaf.Request{Resource: "list_quotes", Fields: []string{"salesQuoteID", "number"}}
	pages, _, err := run(t, func(n int, r *http.Request) *http.Response {
		if r.URL.Host != "api.velosity.one" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL)
		}
		switch n {
		case 1:
			if r.URL.Path != "/v1/salesquotes/pages/1" || r.Header.Get("X-APIKEY") != "key" {
				t.Fatalf("unexpected initial read: %s", r.URL)
			}
			return reply(200, `[{"salesQuoteID":"q1","number":9007199254740993,"unselected":"private"}]`, "Token1=a; Path=/", "Token2=b; Path=/")
		case 2:
			if r.URL.Path != "/v1/salesquotes/pages/2" || r.Header.Get("X-APIKEY") != "" || len(r.Cookies()) != 2 {
				t.Fatalf("unexpected follow-up read: %s", r.URL)
			}
			return reply(200, "[]")
		}
		t.Fatalf("unexpected page %d", n)
		return nil
	}, req)
	if err != nil || len(pages) != 2 || !pages[1].Complete || pages[0].ProjectionAtSource {
		t.Fatalf("unexpected result: %v, %v", pages, err)
	}
	if row := pages[0].Rows[0]; len(row) != 2 || row["number"] != json.Number("9007199254740993") {
		t.Fatalf("unexpected row: %v", row)
	}
}

func TestReauthenticatesOnceOn401(t *testing.T) {
	req := dataleaf.Request{Resource: "list_products", Fields: []string{"productID"}}
	pages, calls, err := run(t, func(n int, r *http.Request) *http.Response {
		if n == 1 {
			return reply(401, "{}")
		}
		return reply(200, `[{"productID":1}]`)
	}, req)
	if err != nil || calls != 2 || len(pages) != 2 {
		t.Fatalf("calls=%d pages=%d err=%v", calls, len(pages), err)
	}
	_, calls, err = run(t, func(int, *http.Request) *http.Response { return reply(401, "{}") }, req)
	var status *upstream.StatusError
	if !errors.As(err, &status) || status.Code != 401 || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestRetriesTransientStatuses(t *testing.T) {
	req := dataleaf.Request{Resource: "list_products", Fields: []string{"productID"}}
	for _, code := range []int{429, 503} {
		pages, calls, err := run(t, func(n int, r *http.Request) *http.Response {
			if n < 3 {
				return reply(code, "{}")
			}
			return reply(200, `[]`)
		}, req)
		if err != nil || calls != 3 || len(pages) != 1 {
			t.Fatalf("%d: calls=%d err=%v", code, calls, err)
		}
	}
	_, calls, err := run(t, func(int, *http.Request) *http.Response { return reply(503, "{}") }, req)
	if err == nil || calls != maxAttempts {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestRequestValidation(t *testing.T) {
	good := map[string]string{"api_key": "key"}
	tests := map[string]dataleaf.Request{
		"field outside allowlist": {Resource: "list_products", Fields: []string{"secret"}, Credentials: good},
		"unknown operation":       {Resource: "nope", Fields: []string{"a"}, Credentials: good},
		"blank key":               {Resource: "list_products", Fields: []string{"productID"}, Credentials: map[string]string{"api_key": " "}},
		"key with space":          {Resource: "list_products", Fields: []string{"productID"}, Credentials: map[string]string{"api_key": "a b"}},
		"checkpoint":              {Resource: "list_products", Fields: []string{"productID"}, Credentials: good, Checkpoint: map[string]any{"x": 1}},
		"watermark mode":          {Resource: "list_products", Fields: []string{"productID"}, Credentials: good, Options: map[string]string{"mode": "watermark"}},
	}
	for name, req := range tests {
		_, calls, err := run(t, func(int, *http.Request) *http.Response { return reply(200, "[]") }, req)
		if !errors.Is(err, dataleaf.ErrInvalidRequest) || calls != 0 {
			t.Errorf("%s: calls=%d err=%v", name, calls, err)
		}
	}
}

func TestStrictProjectionRejectsBeforeAnyRequest(t *testing.T) {
	_, calls, err := run(t, func(int, *http.Request) *http.Response { return reply(200, "[]") },
		dataleaf.Request{Resource: "list_invoices", Fields: []string{"invoiceID"}, StrictProjection: true})
	if !errors.Is(err, dataleaf.ErrProjection) || calls != 0 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestOperationShapes(t *testing.T) {
	record, _, err := run(t, func(int, *http.Request) *http.Response { return reply(200, `{"quoteCount":3,"x":1}`) },
		dataleaf.Request{Resource: "get_quote_conversion", Fields: []string{"quoteCount"}})
	if err != nil || len(record) != 2 || len(record[0].Rows) != 1 || !record[1].Complete {
		t.Fatalf("record: %v %v", record, err)
	}
	list, calls, err := run(t, func(int, *http.Request) *http.Response { return reply(200, `[{"personID":1},{"personID":2}]`) },
		dataleaf.Request{Resource: "list_people", Fields: []string{"personID"}})
	if err != nil || calls != 1 || len(list[0].Rows) != 2 || !list[len(list)-1].Complete {
		t.Fatalf("list: %v %v", list, err)
	}
}

func TestInvalidBodies(t *testing.T) {
	for name, tc := range map[string]struct{ resource, body string }{
		"null collection": {"list_people", "null"},
		"null record":     {"get_quote_conversion", "null"},
		"bad json":        {"list_people", "{"},
		"null element":    {"list_people", "[null]"},
		"trailing data":   {"get_quote_aging", `{} {}`},
	} {
		_, _, err := run(t, func(int, *http.Request) *http.Response { return reply(200, tc.body) },
			dataleaf.Request{Resource: tc.resource, Fields: []string{"personID"}})
		if err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestBatchSizeChunking(t *testing.T) {
	pages, _, err := run(t, func(int, *http.Request) *http.Response {
		return reply(200, `[{"personID":1},{"personID":2},{"personID":3}]`)
	}, dataleaf.Request{Resource: "list_people", Fields: []string{"personID"}, BatchSize: 2})
	if err != nil || len(pages) != 3 || len(pages[0].Rows) != 2 || len(pages[1].Rows) != 1 {
		t.Fatalf("pages=%v err=%v", pages, err)
	}
}

func TestPageLimit(t *testing.T) {
	_, calls, err := run(t, func(int, *http.Request) *http.Response { return reply(200, `[{"customerID":1}]`) },
		dataleaf.Request{Resource: "list_customers", Fields: []string{"customerID"}})
	if err == nil || !strings.Contains(err.Error(), "page limit") || calls != maxPages {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestOperationFieldsNonEmptyAndUnique(t *testing.T) {
	// Duplicates collapse in the set, so compare against the source text.
	for name, op := range operations {
		if len(op.fields) == 0 {
			t.Errorf("%s has no fields", name)
		}
	}
	src := mustRead(t, "operations.go")
	for _, line := range strings.Split(src, "\n") {
		_, rest, ok := strings.Cut(line, `fieldSet("`)
		if !ok || strings.HasPrefix(strings.TrimSpace(line), "func") {
			continue
		}
		names := strings.Fields(strings.SplitN(rest, `"`, 2)[0])
		sorted := slices.Clone(names)
		slices.Sort(sorted)
		if len(slices.Compact(sorted)) != len(names) {
			t.Errorf("duplicate field in %q", line[:30])
		}
	}
}

func mustRead(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
