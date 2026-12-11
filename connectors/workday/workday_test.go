package workday_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/connectors/workday"
)

func TestJobFamiliesReadsActiveAndInactiveWithProjectedResult(t *testing.T) {
	var calls []string
	client := testsource.Client(func(req *http.Request) (int, string) {
		if req.URL.Host != "wd1.workday.com" {
			t.Errorf("unexpected host %q", req.URL.Host)
		}
		switch req.URL.Path {
		case "/ccx/oauth2/test/token":
			user, password, ok := req.BasicAuth()
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if req.Method != http.MethodPost || !ok || user != "test-client" || password != "test-secret" ||
				req.Form.Get("grant_type") != "refresh_token" || req.Form.Get("refresh_token") != "test-refresh" {
				t.Fatal("unexpected Workday authentication request")
			}
			return 200, `{"access_token":"working-token","expires_in":3600}`
		case "/ccx/api/staffing/v7/test/jobFamilies":
			if req.Header.Get("Authorization") != "Bearer working-token" {
				t.Fatal("missing bearer token")
			}
			query := req.URL.Query()
			if query.Get("limit") != "100" {
				t.Fatal("missing pagination")
			}
			calls = append(calls, query.Get("inactive")+":"+query.Get("offset"))
			switch {
			case query.Get("inactive") == "true":
				return 200, `{"data":[{"id":"old"}],"total":1}`
			case query.Get("offset") == "0":
				return 200, `{"data":[{"id":"one","job":{"descriptor":"Family"},"extra":"omitted"}],"total":2}`
			default:
				return 200, `{"data":[{"id":"two"}],"total":2}`
			}
		default:
			t.Fatalf("unexpected path %q", req.URL.Path)
			return 400, "{}"
		}
	})
	req := dataleaf.Request{
		Resource: "jobFamilies", Fields: []string{"id", "job.descriptor"},
		Credentials: map[string]string{
			"host": "wd1.workday.com", "tenant": "test", "client_id": "test-client",
			"client_secret": "test-secret", "refresh_token": "test-refresh",
		},
	}
	var rows []map[string]any
	var complete bool
	err := workday.New(client).Read(context.Background(), req, func(page dataleaf.Page) error {
		if page.ProjectionAtSource || page.Checkpoint != nil || complete {
			t.Fatal("unexpected Workday page flags")
		}
		rows = append(rows, page.Rows...)
		complete = page.Complete
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{"id": "one", "job.descriptor": "Family"}, {"id": "two", "job.descriptor": nil}, {"id": "old", "job.descriptor": nil}}
	if !complete || !reflect.DeepEqual(rows, want) || !reflect.DeepEqual(calls, []string{":0", ":1", "true:0"}) {
		t.Fatalf("rows %v, calls %v, complete %v", rows, calls, complete)
	}
}

func TestStrictProjectionRefusesWorkdayBeforeNetwork(t *testing.T) {
	client := testsource.Client(func(*http.Request) (int, string) {
		t.Fatal("strict projection reached Workday")
		return 400, "{}"
	})
	req := dataleaf.Request{Resource: "workers", Fields: []string{"id"}, StrictProjection: true}
	if err := workday.New(client).Read(context.Background(), req, nil); !errors.Is(err, dataleaf.ErrProjection) {
		t.Fatalf("expected projection error, got %v", err)
	}
}
