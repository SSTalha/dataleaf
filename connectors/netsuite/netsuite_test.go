package netsuite

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func TestOAuthSignatureMatchesPythonFetcher(t *testing.T) {
	target := credentials{account: "1234567_SB1", consumerKey: "Consumer123", consumerSecret: "ConsumerSecret", tokenID: "Token123", tokenSecret: "TokenSecret"}
	endpoint := target.baseURL() + recordPath + "customer"
	query := url.Values{"limit": {"1000"}, "q": {`lastModifiedDate AFTER "12/31/2025"`}}
	header := target.authorization(endpoint, query, 1767225600, "fixednonce")
	const signature = `oauth_signature="564M5eGD35euy7bNsaMadx5d1%2BlIXU8XySaMn0cunG8%3D"`
	if !strings.Contains(header, signature) || !strings.Contains(header, `realm="1234567_SB1"`) {
		t.Fatalf("unexpected signature: %s", header)
	}
}

func TestWatermarkReadsProjectedFieldsAndCommitsAfterAllPages(t *testing.T) {
	client := testsource.Client(func(req *http.Request) (int, string) {
		if req.Method != http.MethodGet || req.URL.Host != "1234567-sb1.suitetalk.api.netsuite.com" ||
			!strings.Contains(req.Header.Get("Authorization"), `oauth_signature_method="HMAC-SHA256"`) {
			t.Error("unexpected NetSuite request")
			return 401, "{}"
		}
		switch req.URL.Path {
		case recordPath + "metadata-catalog/customer":
			return 200, `{"properties":{"lastModifiedDate":{},"id":{},"name":{},"subsidiary":{}}}`
		case recordPath + "customer":
			q := req.URL.Query()
			if q.Get("limit") == "1" {
				return 200, `{"items":[]}`
			}
			if q.Get("q") != `lastModifiedDate AFTER "12/31/2025"` {
				t.Error("missing expanded watermark window")
				return 400, "{}"
			}
			switch q.Get("offset") {
			case "0":
				return 200, `{"items":[{"id":"1"},{"id":"2"}],"count":2,"offset":0,"hasMore":true}`
			case "2":
				return 200, `{"items":[{"id":"3"}],"count":1,"offset":2,"hasMore":false}`
			}
		default:
			if req.URL.Query().Get("fields") != "id,name,lastModifiedDate" {
				t.Error("unexpected field projection")
				return 400, "{}"
			}
			switch req.URL.Path {
			case recordPath + "customer/1":
				return 200, `{"id":1,"name":"old","lastModifiedDate":"2026-01-02T02:54:00Z"}`
			case recordPath + "customer/2":
				return 200, `{"id":2,"name":"late","lastModifiedDate":"2026-01-02T02:56:00Z"}`
			case recordPath + "customer/3":
				return 200, `{"id":3,"name":"new","lastModifiedDate":"2026-01-02T03:10:00Z","extra":"omitted"}`
			}
		}
		t.Error("unexpected NetSuite path or offset")
		return 404, "{}"
	})
	req := request()
	req.BatchSize = 1
	req.Fields = []string{"id", "name"}
	req.StrictProjection = true
	req.Checkpoint = map[string]any{"format": checkpointFormat, "since": "2026-01-02T03:00:00.000Z"}
	var rows []map[string]any
	var checkpoint map[string]any
	err := New(client).Read(context.Background(), req, func(page dataleaf.Page) error {
		if !page.ProjectionAtSource || (page.Checkpoint != nil) != page.Complete || checkpoint != nil {
			t.Fatal("unexpected NetSuite page flags")
		}
		rows = append(rows, page.Rows...)
		checkpoint = page.Checkpoint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{"id": json.Number("2"), "name": "late"}, {"id": json.Number("3"), "name": "new"}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %v", rows)
	}
	if checkpoint["format"] != checkpointFormat || checkpoint["fields"] == nil || checkpoint["since"] == nil {
		t.Fatalf("unexpected checkpoint: %v", checkpoint)
	}
}

func TestStrictProjectionRefusesNetSuiteNestedFieldsBeforeNetwork(t *testing.T) {
	client := testsource.Client(func(*http.Request) (int, string) {
		t.Fatal("strict projection fetched the entire nested field")
		return 400, "{}"
	})
	req := request()
	req.Fields = []string{"subsidiary.refName"}
	req.StrictProjection = true
	if err := New(client).Read(context.Background(), req, nil); !errors.Is(err, dataleaf.ErrProjection) {
		t.Fatalf("expected projection error, got %v", err)
	}
}

func request() dataleaf.Request {
	return dataleaf.Request{
		Resource: "customer", BatchSize: 100,
		Credentials: map[string]string{
			"account_id": "1234567_SB1", "consumer_key": "Consumer123", "consumer_secret": "ConsumerSecret",
			"token_id": "Token123", "token_secret": "TokenSecret",
		},
	}
}

// site is a scripted NetSuite: handlers by path, optional per-path call counts.
type site struct {
	t        *testing.T
	list     func(q url.Values, n int) (int, string)
	record   func(id string) (int, string)
	meta     string
	calls    map[string]int
	metaCall int
}

func (s *site) client() *http.Client {
	s.calls = map[string]int{}
	return &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		path := req.URL.Path
		s.calls[path]++
		status, body := http.StatusNotFound, "{}"
		switch {
		case path == recordPath+"metadata-catalog/customer":
			s.metaCall++
			status, body = 200, s.meta
		case path == recordPath+"customer":
			status, body = s.list(req.URL.Query(), s.calls[path])
		case strings.HasPrefix(path, recordPath+"customer/"):
			status, body = s.record(strings.TrimPrefix(path, recordPath+"customer/"))
		}
		h := http.Header{"Retry-After": {"0"}}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const metaWithCursor = `{"properties":{"id":{},"name":{},"lastModifiedDate":{}}}`

func newSite(t *testing.T) *site {
	return &site{
		t: t, meta: metaWithCursor,
		list: func(q url.Values, n int) (int, string) {
			return 200, `{"items":[{"id":"1"},{"id":2}],"count":2,"offset":0,"hasMore":false}`
		},
		record: func(id string) (int, string) {
			return 200, `{"id":` + id + `,"name":"n` + id + `","lastModifiedDate":"2026-01-02T03:10:00Z"}`
		},
	}
}

func (s *site) read(req dataleaf.Request) ([]dataleaf.Page, error) {
	var pages []dataleaf.Page
	err := New(s.client()).Read(context.Background(), req, func(p dataleaf.Page) error {
		pages = append(pages, p)
		return nil
	})
	return pages, err
}

func lastPage(pages []dataleaf.Page) dataleaf.Page { return pages[len(pages)-1] }

func TestFullModeSkipsWatermark(t *testing.T) {
	s := newSite(t)
	req := request()
	req.Fields = []string{"id", "name"}
	req.Options = map[string]string{"mode": "full"}
	pages, err := s.read(req)
	if err != nil || len(lastPage(pages).Rows) != 2 || lastPage(pages).Checkpoint != nil {
		t.Fatalf("pages=%v err=%v", pages, err)
	}
	req.Checkpoint = map[string]any{"format": checkpointFormat}
	if _, err := s.read(req); !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatalf("full read accepted a checkpoint: %v", err)
	}
}

func TestNoCursorType(t *testing.T) {
	s := newSite(t)
	s.meta = `{"properties":{"id":{},"name":{}}}`
	req := request()
	req.Fields = []string{"id", "name"}
	pages, err := s.read(req)
	if err != nil || lastPage(pages).Checkpoint != nil || len(lastPage(pages).Rows) != 2 {
		t.Fatalf("pages=%v err=%v", pages, err)
	}
	req.Options = map[string]string{"mode": "watermark"}
	if _, err := s.read(req); !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatalf("expected invalid request, got %v", err)
	}
}

func TestUnknownFieldRejectedBeforeRecords(t *testing.T) {
	s := newSite(t)
	req := request()
	req.Fields = []string{"id", "nope.x"}
	_, err := s.read(req)
	if !errors.Is(err, dataleaf.ErrInvalidRequest) || !strings.Contains(err.Error(), `"nope"`) || s.calls[recordPath+"customer"] != 0 {
		t.Fatalf("err=%v calls=%v", err, s.calls)
	}
}

func TestCheckpointErrors(t *testing.T) {
	hash := func() string {
		s := newSite(t)
		req := request()
		req.Fields = []string{"id", "name"}
		pages, _ := s.read(req)
		return lastPage(pages).Checkpoint["fields"].(string)
	}()
	tests := map[string]struct {
		checkpoint map[string]any
		want       error
	}{
		"hash mismatch": {map[string]any{"format": checkpointFormat, "fields": "other", "since": "2026-01-02T03:00:00.000Z"}, dataleaf.ErrCheckpointExpired},
		"bad format":    {map[string]any{"format": "v0", "since": "2026-01-02T03:00:00.000Z"}, dataleaf.ErrInvalidRequest},
		"bad date":      {map[string]any{"format": checkpointFormat, "fields": hash, "since": "yesterday"}, dataleaf.ErrInvalidRequest},
		"no fraction":   {map[string]any{"format": checkpointFormat, "fields": hash, "since": "2026-01-02T03:00:00Z"}, dataleaf.ErrInvalidRequest},
	}
	for name, tc := range tests {
		req := request()
		req.Fields = []string{"id", "name"}
		req.Checkpoint = tc.checkpoint
		if _, err := newSite(t).read(req); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestInvalidAccountAndResource(t *testing.T) {
	req := request()
	req.Credentials["account_id"] = "bad account!"
	if _, err := newSite(t).read(req); !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Errorf("account: %v", err)
	}
	req = request()
	req.Resource = "customer/../x"
	if _, err := newSite(t).read(req); !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Errorf("resource: %v", err)
	}
}

func TestStatusErrorsAndRetry(t *testing.T) {
	for _, code := range []int{401, 403} {
		s := newSite(t)
		s.list = func(url.Values, int) (int, string) { return code, "{}" }
		req := request()
		req.Fields = []string{"id"}
		_, err := s.read(req)
		var status *upstream.StatusError
		if !errors.As(err, &status) || status.Code != code || s.calls[recordPath+"customer"] != 1 {
			t.Errorf("%d: err=%v calls=%v", code, err, s.calls)
		}
	}
	s := newSite(t)
	base := s.list
	s.list = func(q url.Values, n int) (int, string) {
		if n < 3 {
			return 429, "{}"
		}
		return base(q, n)
	}
	req := request()
	req.Fields = []string{"id"}
	if pages, err := s.read(req); err != nil || len(lastPage(pages).Rows) != 2 {
		t.Fatalf("429 retry: %v %v", pages, err)
	}
}

func TestRecordSkipRules(t *testing.T) {
	since := "2026-01-02T03:00:00.000Z"
	run := func(status int) ([]dataleaf.Page, error) {
		s := newSite(t)
		inner := s.record
		s.record = func(id string) (int, string) {
			if id == "2" {
				return status, "{}"
			}
			return inner(id)
		}
		req := request()
		req.Fields = []string{"id", "name"}
		req.Checkpoint = map[string]any{"format": checkpointFormat, "since": since}
		return s.read(req)
	}
	gone, err := run(404)
	if err != nil || len(lastPage(gone).Rows) != 1 || lastPage(gone).Checkpoint["since"] == since {
		t.Fatalf("404 should skip and advance: %v %v", lastPage(gone), err)
	}
	locked, err := run(400)
	if err != nil || len(lastPage(locked).Rows) != 1 || lastPage(locked).Checkpoint["since"] != since {
		t.Fatalf("400 should skip and hold the checkpoint: %v %v", lastPage(locked), err)
	}
	if _, err := run(422); err == nil {
		t.Fatal("422 must fail the read")
	}
	// A first run (no checkpoint) that skips a 400 record commits nothing.
	s := newSite(t)
	s.record = func(id string) (int, string) { return 400, "{}" }
	req := request()
	req.Fields = []string{"id"}
	pages, err := s.read(req)
	if err != nil || lastPage(pages).Checkpoint != nil {
		t.Fatalf("first run: %v %v", pages, err)
	}
}

func TestDateFormatFallbackAndCache(t *testing.T) {
	s := newSite(t)
	s.list = func(q url.Values, n int) (int, string) {
		if q.Get("limit") == "1" {
			if strings.Contains(q.Get("q"), "/") {
				return 400, "{}"
			}
			return 200, `{"items":[]}`
		}
		if q.Get("q") != `lastModifiedDate AFTER "2025-12-31"` {
			t.Errorf("unexpected q %q", q.Get("q"))
		}
		return 200, `{"items":[],"count":0,"offset":0,"hasMore":false}`
	}
	req := request()
	req.Fields = []string{"id"}
	req.Checkpoint = map[string]any{"format": checkpointFormat, "since": "2026-01-02T03:00:00.000Z"}
	reader := New(s.client())
	for range 2 {
		if err := reader.Read(context.Background(), req, func(dataleaf.Page) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	// Probes: one rejected format and one accepted, on the first read only.
	if s.metaCall != 1 || s.calls[recordPath+"customer"] != 2+2 {
		t.Fatalf("cache not used: meta=%d list=%d", s.metaCall, s.calls[recordPath+"customer"])
	}
}

func TestPaginationAndIDErrors(t *testing.T) {
	tests := map[string]string{
		"offset mismatch": `{"items":[{"id":1}],"count":1,"offset":5,"hasMore":true}`,
		"no advance":      `{"items":[{"id":1}],"count":0,"offset":0,"hasMore":true}`,
		"bad id type":     `{"items":[{"id":true}],"count":1,"offset":0,"hasMore":false}`,
		"missing id":      `{"items":[{}],"count":1,"offset":0,"hasMore":false}`,
		"empty id":        `{"items":[{"id":""}],"count":1,"offset":0,"hasMore":false}`,
		"null items":      `{"count":0}`,
	}
	for name, body := range tests {
		s := newSite(t)
		s.list = func(url.Values, int) (int, string) { return 200, body }
		req := request()
		req.Fields = []string{"id"}
		if _, err := s.read(req); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
