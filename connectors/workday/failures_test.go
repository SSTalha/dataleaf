package workday_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/connectors/workday"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func request(fields ...string) dataleaf.Request {
	return dataleaf.Request{
		Resource: "jobs", Fields: fields,
		Credentials: map[string]string{
			"host": "wd1.workday.com", "tenant": "test", "client_id": "c",
			"client_secret": "s", "refresh_token": "r",
		},
	}
}

func run(r dataleaf.Reader, req dataleaf.Request) ([]map[string]any, error) {
	var rows []map[string]any
	err := r.Read(context.Background(), req, func(p dataleaf.Page) error {
		rows = append(rows, p.Rows...)
		return nil
	})
	return rows, err
}

func TestUnauthorizedTokenIsDroppedAndRetriedOnce(t *testing.T) {
	signIns := 0
	client := testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			signIns++
			return 200, `{"access_token":"t` + string(rune('0'+signIns)) + `","expires_in":3600}`
		}
		if req.Header.Get("Authorization") == "Bearer t1" {
			return 401, "{}"
		}
		return 200, `{"data":[{"id":"a"}]}`
	})
	rows, err := run(workday.New(client), request("id"))
	if err != nil || len(rows) != 1 || signIns != 2 {
		t.Fatalf("rows %v, sign-ins %d, err %v", rows, signIns, err)
	}
}

func TestPersistentUnauthorizedStopsAfterOneRefresh(t *testing.T) {
	signIns := 0
	client := testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			signIns++
			return 200, `{"access_token":"t","expires_in":3600}`
		}
		return 401, "{}"
	})
	_, err := run(workday.New(client), request("id"))
	var status *upstream.StatusError
	if !errors.As(err, &status) || status.Code != 401 || signIns != 2 {
		t.Fatalf("sign-ins %d, err %v", signIns, err)
	}
}

func TestTokenIsReusedAcrossReads(t *testing.T) {
	signIns := 0
	client := testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			signIns++
			return 200, `{"access_token":"t","expires_in":3600}`
		}
		return 200, `{"data":[{"id":"a"}]}`
	})
	r := workday.New(client)
	for range 2 {
		if _, err := run(r, request("id")); err != nil {
			t.Fatal(err)
		}
	}
	if signIns != 1 {
		t.Fatalf("expected one sign-in, got %d", signIns)
	}
}

func TestTooManyRequestsIsRetried(t *testing.T) {
	calls := 0
	client := testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			return 200, `{"access_token":"t"}`
		}
		if calls++; calls == 1 {
			return 429, "{}"
		}
		return 200, `{"data":[{"id":"a"}]}`
	})
	rows, err := run(workday.New(client), request("id"))
	if err != nil || len(rows) != 1 || calls != 2 {
		t.Fatalf("rows %v, calls %d, err %v", rows, calls, err)
	}
}

func TestSignInFailureKeepsStatus(t *testing.T) {
	client := testsource.Client(func(*http.Request) (int, string) { return 403, "{}" })
	_, err := run(workday.New(client), request("id"))
	var status *upstream.StatusError
	if !errors.As(err, &status) || status.Code != 403 {
		t.Fatalf("got %v", err)
	}
}

func TestBadCredentialsAndFieldsNeverReachNetwork(t *testing.T) {
	client := testsource.Client(func(*http.Request) (int, string) {
		t.Fatal("request reached Workday")
		return 400, "{}"
	})
	cases := map[string]func(*dataleaf.Request){
		"host not workday": func(r *dataleaf.Request) { r.Credentials["host"] = "evil.example.com" },
		"host injection":   func(r *dataleaf.Request) { r.Credentials["host"] = "a.workday.com@evil.com" },
		"bad tenant":       func(r *dataleaf.Request) { r.Credentials["tenant"] = "a/b" },
		"empty secret":     func(r *dataleaf.Request) { r.Credentials["client_secret"] = " " },
		"unknown resource": func(r *dataleaf.Request) { r.Resource = "payroll" },
		"checkpoint":       func(r *dataleaf.Request) { r.Checkpoint = map[string]any{"a": 1} },
		"too deep field":   func(r *dataleaf.Request) { r.Fields = []string{"a.b.c"} },
		"empty head":       func(r *dataleaf.Request) { r.Fields = []string{".b"} },
		"empty tail":       func(r *dataleaf.Request) { r.Fields = []string{"a."} },
	}
	for name, mutate := range cases {
		req := request("id")
		mutate(&req)
		if _, err := run(workday.New(client), req); !errors.Is(err, dataleaf.ErrInvalidRequest) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestPageShapes(t *testing.T) {
	for name, body := range map[string]string{
		"null row":    `{"data":[{"id":"a"},null]}`,
		"scalar row":  `{"data":["x"]}`,
		"missing":     `{"total":1}`,
		"short total": `{"data":[],"total":3}`,
	} {
		client := testsource.Client(func(req *http.Request) (int, string) {
			if strings.HasSuffix(req.URL.Path, "/token") {
				return 200, `{"access_token":"t"}`
			}
			return 200, body
		})
		rows, err := run(workday.New(client), request("id"))
		if err == nil || len(rows) != 0 {
			t.Errorf("%s: rows %v, err %v", name, rows, err)
		}
	}
}

func TestMissingTotalEndsOnShortPage(t *testing.T) {
	calls := 0
	client := testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			return 200, `{"access_token":"t"}`
		}
		calls++
		return 200, `{"data":[{"id":"a"}]}`
	})
	rows, err := run(workday.New(client), request("id"))
	if err != nil || len(rows) != 1 || calls != 1 {
		t.Fatalf("rows %v, calls %d, err %v", rows, calls, err)
	}
}

func TestCancellationStopsPaging(t *testing.T) {
	calls := 0
	client := testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			return 200, `{"access_token":"t"}`
		}
		calls++
		return 200, `{"data":[{"id":"a"}],"total":500}`
	})
	ctx, cancel := context.WithCancel(context.Background())
	err := workday.New(client).Read(ctx, request("id"), func(dataleaf.Page) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls %d, err %v", calls, err)
	}
}
