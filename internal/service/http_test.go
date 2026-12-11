package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

type readerFunc func(context.Context, core.Request, func(core.Page) error) error

func (f readerFunc) Read(ctx context.Context, r core.Request, emit func(core.Page) error) error {
	return f(ctx, r, emit)
}

func TestStreamsPagesAndTerminalCheckpoint(t *testing.T) {
	read := readerFunc(func(_ context.Context, r core.Request, emit func(core.Page) error) error {
		if r.BatchSize != core.DefaultBatchSize || r.Fields[0] != "id" {
			t.Fatalf("invalid request passed to reader: %v", r.Fields)
		}
		if err := emit(core.Page{Rows: []map[string]any{{"id": json.Number("9007199254740993")}}, ProjectionAtSource: true}); err != nil {
			return err
		}
		return emit(core.Page{Complete: true, ProjectionAtSource: true, Checkpoint: map[string]any{"since": "now"}})
	})
	recorder := perform(t, read, "test-secret", `"strict_projection":true`)
	if recorder.Code != http.StatusOK || !recorder.Flushed || recorder.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("unexpected stream response: %d %v %s", recorder.Code, recorder.Header(), recorder.Body)
	}
	decoder := json.NewDecoder(recorder.Body)
	decoder.UseNumber()
	var first, last frame
	if err := decoder.Decode(&first); err != nil || first.Type != "page" || first.Page.Complete || first.Page.Rows[0]["id"] != json.Number("9007199254740993") {
		t.Fatalf("unexpected first page: %+v %v", first.Page, err)
	}
	if err := decoder.Decode(&last); err != nil || last.Type != "page" || !last.Page.Complete || last.Page.Checkpoint["since"] != "now" {
		t.Fatalf("unexpected terminal page: %+v %v", last.Page, err)
	}
	if err := decoder.Decode(new(frame)); err != io.EOF {
		t.Fatalf("expected end of stream, got %v", err)
	}
}

func TestWithholdsCheckpointAfterSourceFailure(t *testing.T) {
	read := readerFunc(func(_ context.Context, _ core.Request, emit func(core.Page) error) error {
		if err := emit(core.Page{Rows: []map[string]any{{"id": 1}}}); err != nil {
			return err
		}
		if err := emit(core.Page{Complete: true, Checkpoint: map[string]any{"token": "unsafe-token"}}); err != nil {
			return err
		}
		return errors.New("credential in internal error")
	})
	response := perform(t, read, "test-secret", "")
	body := response.Body.String()
	if !strings.Contains(body, `"type":"error"`) || strings.Contains(body, "unsafe-token") || strings.Contains(body, "credential") {
		t.Fatalf("unexpected failure stream: %s", body)
	}
}

func TestCheckpointExpiryAfterStreamingStarts(t *testing.T) {
	read := readerFunc(func(_ context.Context, _ core.Request, emit func(core.Page) error) error {
		if err := emit(core.Page{Rows: []map[string]any{{"id": 1}}}); err != nil {
			return err
		}
		return core.ErrCheckpointExpired
	})
	response := perform(t, read, "test-secret", "")
	decoder := json.NewDecoder(response.Body)
	var first, last frame
	if err := decoder.Decode(&first); err != nil || first.Type != "page" {
		t.Fatalf("expected a page, got %v, %v", first, err)
	}
	if err := decoder.Decode(&last); err != nil || last.Type != "error" || last.Status != http.StatusConflict {
		t.Fatalf("expected a 409 error frame, got %v, %v", last, err)
	}
}

func TestRejectsUnauthorizedAndInvalidRequestsBeforeReading(t *testing.T) {
	read := readerFunc(func(_ context.Context, _ core.Request, _ func(core.Page) error) error {
		t.Fatal("reader invoked for rejected request")
		return nil
	})
	if res := perform(t, read, "wrong", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", res.Code)
	}
	if res := perform(t, read, "test-secret", `"unknown":true`); res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", res.Code)
	}
}

func TestErrorCodes(t *testing.T) {
	for _, test := range []struct {
		err  error
		code int
	}{
		{core.ErrProjection, http.StatusUnprocessableEntity},
		{core.ErrCheckpointExpired, http.StatusConflict},
		{nil, http.StatusBadGateway},
	} {
		res := perform(t, readerFunc(func(context.Context, core.Request, func(core.Page) error) error { return test.err }), "test-secret", "")
		if res.Code != test.code {
			t.Fatalf("expected %d for %v, got %d", test.code, test.err, res.Code)
		}
	}
}

func perform(t *testing.T, read core.Reader, token, additional string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"connector":"test","resource":"items","fields":["id"]`
	if additional != "" {
		body += "," + additional
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/read", strings.NewReader(body+"}"))
	req.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	Handler(Config{Tokens: []string{"old", "test-secret"}}, map[string]core.Reader{"test": read}).ServeHTTP(response, req)
	return response
}

func TestAuthAcceptsAnyRotatedTokenAndRejectsEmpty(t *testing.T) {
	ok := readerFunc(func(context.Context, core.Request, func(core.Page) error) error { return nil })
	for token, code := range map[string]int{"old": http.StatusBadGateway, "test-secret": http.StatusBadGateway, "": http.StatusUnauthorized, "nope": http.StatusUnauthorized} {
		if res := perform(t, ok, token, ""); res.Code != code {
			t.Fatalf("token %q: got %d want %d", token, res.Code, code)
		}
	}
	h := Handler(Config{Tokens: []string{""}}, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/read", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer ")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("empty configured token must not authenticate, got %d", res.Code)
	}
}

func TestBodySizeLimitAndUnknownConnector(t *testing.T) {
	h := Handler(Config{Tokens: []string{"t"}}, map[string]core.Reader{})
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/read", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer t")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res.Code
	}
	if code := post(`{"connector":"x","resource":"` + strings.Repeat("a", maxBodyBytes) + `"}`); code != http.StatusBadRequest {
		t.Fatalf("oversized body: %d", code)
	}
	if code := post(`{"connector":"sap_s4hana","resource":"r","fields":["id"]}`); code != http.StatusNotFound {
		t.Fatalf("unavailable connector: %d", code)
	}
}

func TestUpstreamStatusMapping(t *testing.T) {
	for _, test := range []struct{ upstream, want int }{
		{400, 422}, {401, 422}, {403, 422}, {404, 422}, {429, 503}, {500, 502},
	} {
		err := fmt.Errorf("wrapped: %w", &upstream.StatusError{Code: test.upstream})
		res := perform(t, readerFunc(func(context.Context, core.Request, func(core.Page) error) error { return err }), "test-secret", "")
		if res.Code != test.want || strings.Contains(res.Body.String(), "wrapped") {
			t.Fatalf("upstream %d: got %d %s", test.upstream, res.Code, res.Body)
		}
	}
	for _, test := range []struct {
		err  error
		code int
	}{
		{core.ErrInvalidRequest, 422}, {context.DeadlineExceeded, 504}, {errors.New("x"), 502},
	} {
		if status, _ := readError(test.err); status != test.code {
			t.Fatalf("%v: %d", test.err, status)
		}
	}
}

func TestSemaphoreReturns503WhenFull(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	block := readerFunc(func(context.Context, core.Request, func(core.Page) error) error {
		close(started)
		<-release
		return nil
	})
	h := Handler(Config{Tokens: []string{"t"}, MaxConcurrent: 1}, map[string]core.Reader{"test": block})
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/read", strings.NewReader(`{"connector":"test","resource":"r","fields":["id"]}`))
		req.Header.Set("Authorization", "Bearer t")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res
	}
	done := make(chan struct{})
	go func() { call(); close(done) }()
	<-started
	if res := call(); res.Code != http.StatusServiceUnavailable || res.Header().Get("X-Request-Id") == "" {
		t.Fatalf("expected 503 with request id, got %d", res.Code)
	}
	close(release)
	<-done
}

func TestNoAuthAcceptsRequestsWithoutAToken(t *testing.T) {
	read := readerFunc(func(context.Context, core.Request, func(core.Page) error) error {
		return nil
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/read", strings.NewReader(`{"connector":"test","resource":"items","fields":["id"]}`))
	res := httptest.NewRecorder()
	Handler(Config{NoAuth: true}, map[string]core.Reader{"test": read}).ServeHTTP(res, req)
	if res.Code == http.StatusUnauthorized {
		t.Fatalf("no-auth mode must not demand a token, got %d", res.Code)
	}
	res = httptest.NewRecorder()
	Handler(Config{}, map[string]core.Reader{"test": read}).ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/read", strings.NewReader("{}")))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("without NoAuth a missing token must be refused, got %d", res.Code)
	}
}
