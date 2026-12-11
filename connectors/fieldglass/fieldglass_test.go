package fieldglass_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/fieldglass"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func TestDownloadKeepsRequestedFields(t *testing.T) {
	client := testsource.Client(func(req *http.Request) (int, string) {
		const path = "/fieldglass/api/vc/connector/Active Worker Download"
		if req.Method != http.MethodGet || req.URL.Host != "sandbox.api.sap.com" || req.URL.Path != path || req.Header.Get("apikey") != "test-key" {
			t.Fatal("unexpected Fieldglass request")
		}
		return 200, `{"data":[{"Worker ID":"abc","Bill Rate":42.50,"Person ID":"hidden"},{"Worker ID":"def"}]}`
	})
	request := dataleaf.Request{
		Resource: "active_workers", Fields: []string{"worker_id", "bill_rate"}, BatchSize: 1,
		Credentials: map[string]string{"api_key": "test-key"},
	}
	var pages []dataleaf.Page
	err := fieldglass.New(client).Read(context.Background(), request, func(page dataleaf.Page) error {
		pages = append(pages, page)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []dataleaf.Page{
		{Rows: []map[string]any{{"worker_id": "abc", "bill_rate": json.Number("42.50")}}},
		{Rows: []map[string]any{{"worker_id": "def", "bill_rate": nil}}},
		{Complete: true},
	}
	if !reflect.DeepEqual(pages, want) {
		t.Fatalf("pages %+v", pages)
	}
}

func TestStrictProjectionRefusesFieldglassBeforeDownload(t *testing.T) {
	client := testsource.Client(func(*http.Request) (int, string) {
		t.Fatal("strict projection downloaded the entire file")
		return 400, "{}"
	})
	req := dataleaf.Request{Resource: "active_workers", Fields: []string{"worker_id"}, StrictProjection: true}
	if err := fieldglass.New(client).Read(context.Background(), req, nil); !errors.Is(err, dataleaf.ErrProjection) {
		t.Fatalf("expected projection error, got %v", err)
	}
}

func read(status int, body string, mutate func(*dataleaf.Request)) ([]dataleaf.Page, error) {
	client := testsource.Client(func(*http.Request) (int, string) { return status, body })
	req := dataleaf.Request{Resource: "active_workers", Fields: []string{"worker_id"}, Credentials: map[string]string{"api_key": "k"}}
	if mutate != nil {
		mutate(&req)
	}
	var pages []dataleaf.Page
	err := fieldglass.New(client).Read(context.Background(), req, func(p dataleaf.Page) error {
		pages = append(pages, p)
		return nil
	})
	return pages, err
}

func TestRejectedRequestsNeverDownload(t *testing.T) {
	cases := map[string]func(*dataleaf.Request){
		"unsupported field": func(r *dataleaf.Request) { r.Fields = []string{"nope"} },
		"checkpoint":        func(r *dataleaf.Request) { r.Checkpoint = map[string]any{"a": 1} },
		"incremental":       func(r *dataleaf.Request) { r.Options = map[string]string{"mode": "incremental"} },
		"blank key":         func(r *dataleaf.Request) { r.Credentials["api_key"] = " " },
		"resource":          func(r *dataleaf.Request) { r.Resource = "other" },
	}
	for name, mutate := range cases {
		pages, err := read(500, "", mutate)
		if !errors.Is(err, dataleaf.ErrInvalidRequest) || pages != nil {
			t.Errorf("%s: %v %v", name, pages, err)
		}
	}
}

func TestEmptyDownloadSendsOnlyCompletePage(t *testing.T) {
	pages, err := read(200, `{"meta":{"x":[1]},"data":[]}`, nil)
	if err != nil || !reflect.DeepEqual(pages, []dataleaf.Page{{Complete: true}}) {
		t.Fatalf("%+v %v", pages, err)
	}
}

func TestStatusErrorsKeepCode(t *testing.T) {
	for _, code := range []int{401, 403} {
		_, err := read(code, "{}", nil)
		var status *upstream.StatusError
		if !errors.As(err, &status) || status.Code != code {
			t.Errorf("%d: %v", code, err)
		}
	}
}

func TestTransientStatusIsRetried(t *testing.T) {
	for _, code := range []int{429, 503} {
		calls := 0
		client := testsource.Client(func(*http.Request) (int, string) {
			if calls++; calls == 1 {
				return code, "{}"
			}
			return 200, `{"data":[{"Worker ID":"a"}]}`
		})
		req := dataleaf.Request{Resource: "active_workers", Fields: []string{"worker_id"}, Credentials: map[string]string{"api_key": "k"}}
		var rows int
		err := fieldglass.New(client).Read(context.Background(), req, func(p dataleaf.Page) error { rows += len(p.Rows); return nil })
		if err != nil || calls != 2 || rows != 1 {
			t.Errorf("%d: calls %d rows %d err %v", code, calls, rows, err)
		}
	}
}

func TestInvalidBodies(t *testing.T) {
	for name, body := range map[string]string{
		"truncated":     `{"data":[{"Worker ID":"a"}`,
		"not json":      `<html>`,
		"data null":     `{"data":null}`,
		"data missing":  `{"other":[]}`,
		"data object":   `{"data":{}}`,
		"null row":      `{"data":[null]}`,
		"scalar row":    `{"data":["x"]}`,
		"trailing junk": `{"data":[]} x`,
		"top array":     `[]`,
	} {
		if _, err := read(200, body, nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
