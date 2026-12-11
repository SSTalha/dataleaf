package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

// fullReader implements every optional operation.
type fullReader struct {
	readerFunc
	testErr error
}

func (f fullReader) Test(_ context.Context, c map[string]string) error {
	if c["key"] != "good" {
		return &upstream.StatusError{Code: 401}
	}
	return f.testErr
}

func (fullReader) Describe(_ context.Context, r core.DescribeRequest) (core.Catalog, error) {
	return core.Catalog{Resources: []core.Resource{{Name: "orders", Described: len(r.Resources) > 0}}}, nil
}

func (fullReader) Lookup(_ context.Context, r core.LookupRequest) (core.LookupResult, error) {
	return core.LookupResult{Matches: []core.Match{{Key: r.Values[0], Count: 1, Exact: true}}}, nil
}

func post(t *testing.T, readers map[string]core.Reader, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	res := httptest.NewRecorder()
	Handler(Config{Tokens: []string{"tok"}}, readers).ServeHTTP(res, req)
	return res
}

func TestOperations(t *testing.T) {
	readers := map[string]core.Reader{"full": fullReader{}, "plain": readerFunc(nil)}
	cases := []struct {
		name, path, body string
		status           int
		contains         string
	}{
		{"test ok", "/v1/test", `{"connector":"full","credentials":{"key":"good"}}`, 200, `"ok":true`},
		{"test refused keeps the source status", "/v1/test", `{"connector":"full","credentials":{"key":"bad"}}`, 422, "rejected the credentials"},
		{"describe", "/v1/describe", `{"connector":"full","credentials":{},"resources":["orders"]}`, 200, `"described":true`},
		{"lookup", "/v1/lookup", `{"connector":"full","credentials":{},"resource":"orders","keys":["id"],"values":[["1"]]}`, 200, `"exact":true`},
		{"lookup validates", "/v1/lookup", `{"connector":"full","credentials":{},"resource":"orders","keys":["id","b"],"values":[["1"]]}`, 422, "invalid source settings"},
		{"unsupported operation", "/v1/describe", `{"connector":"plain","credentials":{}}`, 501, "does not support"},
		{"unknown connector", "/v1/test", `{"connector":"nope","credentials":{}}`, 404, "unavailable"},
		{"unknown field", "/v1/test", `{"connector":"full","credentials":{},"extra":1}`, 400, "invalid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := post(t, readers, c.path, c.body)
			if res.Code != c.status || !strings.Contains(res.Body.String(), c.contains) {
				t.Fatalf("got %d %s, want %d containing %q", res.Code, res.Body, c.status, c.contains)
			}
		})
	}
}

func TestOperationsRequireTheServiceToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(`{"connector":"full"}`))
	res := httptest.NewRecorder()
	Handler(Config{Tokens: []string{"tok"}}, map[string]core.Reader{"full": fullReader{}}).ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", res.Code)
	}
}

func TestLimitStopsTheReadAndMarksTruncation(t *testing.T) {
	rows := func(n int) []map[string]any {
		out := make([]map[string]any, n)
		for i := range out {
			out[i] = map[string]any{"id": i}
		}
		return out
	}
	cases := []struct {
		name      string
		pages     []core.Page
		wantRows  int
		truncated bool
	}{
		{"more rows than the limit in one page", []core.Page{{Rows: rows(5)}, {Complete: true}}, 3, true},
		{"limit hit exactly then more pages", []core.Page{{Rows: rows(3)}, {Rows: rows(2)}, {Complete: true}}, 3, true},
		{"exactly the limit and nothing more", []core.Page{{Rows: rows(3)}, {Complete: true}}, 3, false},
		{"fewer than the limit", []core.Page{{Rows: rows(2)}, {Complete: true}}, 2, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			read := readerFunc(func(ctx context.Context, _ core.Request, emit func(core.Page) error) error {
				for _, p := range c.pages {
					if err := emit(p); err != nil {
						return err
					}
					if ctx.Err() != nil {
						return ctx.Err()
					}
				}
				return nil
			})
			res := perform(t, read, "test-secret", `"limit":3`)
			dec := json.NewDecoder(res.Body)
			got, last := 0, frame{}
			for dec.More() {
				if err := dec.Decode(&last); err != nil {
					t.Fatal(err)
				}
				if last.Type == "error" {
					t.Fatalf("unexpected error frame: %+v", last)
				}
				got += len(last.Page.Rows)
			}
			if got != c.wantRows || !last.Page.Complete || last.Page.Truncated != c.truncated || last.Page.Checkpoint != nil {
				t.Fatalf("rows=%d last=%+v, want rows=%d truncated=%v", got, last.Page, c.wantRows, c.truncated)
			}
		})
	}
}

func TestLimitSourceErrorsStillSurface(t *testing.T) {
	read := readerFunc(func(context.Context, core.Request, func(core.Page) error) error {
		return errors.New("boom")
	})
	if res := perform(t, read, "test-secret", `"limit":3`); res.Code != http.StatusBadGateway {
		t.Fatalf("got %d", res.Code)
	}
}
