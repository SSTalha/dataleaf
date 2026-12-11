package dataverse

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm/crmtest"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

type transport = crmtest.Transport

func reply(status int, body string) (int, string) { return status, body }

const collectionURL = "https://test.crm.dynamics.com/api/data/v9.2/accounts"

func request() dataleaf.Request {
	return dataleaf.Request{
		Credentials: map[string]string{
			"environment_url": "https://test.crm.dynamics.com/", "tenant_id": "example.onmicrosoft.com",
			"client_id": "a03ace70-754d-43b7-9379-0fe1bd10c659", "client_secret": "mock-secret",
		},
		Resource: "list_accounts", Fields: []string{"accountid", "balance", "balance_label"},
		Key: "accountid", BatchSize: 1, StrictProjection: true,
	}
}

func fixture(t *testing.T, read transport) *http.Client {
	t.Helper()
	return &http.Client{Transport: crmtest.Transport(func(req *http.Request) (int, string) {
		switch {
		case req.URL.Host == "login.microsoftonline.com":
			if err := req.ParseForm(); err != nil || req.Method != "POST" || req.Form.Get("scope") != "https://test.crm.dynamics.com/.default" || req.Form.Get("client_secret") != "mock-secret" {
				t.Fatalf("unexpected authentication request: %v", err)
			}
			return reply(200, `{"access_token":"mock-token","expires_in":"3600"}`)
		case req.URL.Path == apiPath+"EntityDefinitions":
			if req.Header.Get("Authorization") != "Bearer mock-token" || req.URL.Query().Get("$filter") != "EntitySetName eq 'accounts'" {
				t.Fatalf("unexpected metadata request: %s", req.URL)
			}
			return reply(200, `{"value":[{"EntitySetName":"accounts","PrimaryIdAttribute":"accountid","ChangeTrackingEnabled":true}]}`)
		default:
			if req.Method != "GET" || req.URL.Host != "test.crm.dynamics.com" || req.Header.Get("Authorization") != "Bearer mock-token" {
				t.Fatalf("unexpected data request: %s", req.URL)
			}
			return read(req)
		}
	})}
}

func TestChangeFeedProjectionPagingDeletesAndCheckpoint(t *testing.T) {
	calls := 0
	client := fixture(t, func(req *http.Request) (int, string) {
		calls++
		if !strings.Contains(req.Header.Get("Prefer"), "odata.track-changes") {
			t.Fatal("missing native change tracking request")
		}
		if calls == 1 {
			query := req.URL.Query()
			if query.Get("$select") != "accountid,balance" || query.Has("$orderby") {
				t.Fatalf("initial projection = %v", query)
			}
			return reply(200, `{"value":[{"accountid":"a","balance":9007199254740993,"unrequested":"hidden","balance@OData.Community.Display.V1.FormattedValue":"$9.00"},{"accountid":"b"}],"@odata.nextLink":"`+collectionURL+`?$skiptoken=1"}`)
		}
		if req.URL.Query().Get("$skiptoken") != "1" {
			t.Fatalf("unexpected second query: %s", req.URL)
		}
		return reply(200, `{"value":[{"@odata.context":"ctx/$deletedEntity","id":"A03ACE70-754D-43B7-9379-0FE1BD10C659","reason":"deleted"}],"@odata.deltaLink":"`+collectionURL+`?$deltatoken=2"}`)
	})
	var pages []dataleaf.Page
	err := New(client).Read(context.Background(), request(), func(p dataleaf.Page) error {
		pages = append(pages, p)
		return nil
	})
	if err != nil || calls != 2 || len(pages) != 4 {
		t.Fatalf("throws %v, makes %d reads, emitted %d pages", err, calls, len(pages))
	}
	first := pages[0].Rows[0]
	second := pages[1].Rows[0]
	if len(first) != 3 || first["balance"] != json.Number("9007199254740993") || first["balance_label"] != "$9.00" ||
		second["balance"] != nil || len(second) != 3 {
		t.Fatalf("unexpected projection: %v, %v", first, second)
	}
	deleted := pages[2].DeletedKeys
	last := pages[3]
	if len(deleted) != 1 || deleted[0] != "a03ace70-754d-43b7-9379-0fe1bd10c659" ||
		pages[2].Complete || pages[2].Checkpoint != nil || !last.Complete || last.Checkpoint["url"] != collectionURL+"?$deltatoken=2" || last.Checkpoint["format"] != deltaFormat {
		t.Fatalf("unexpected deletion or completion: %+v", pages)
	}
}

func TestChangeFeedRejectsForeignLinksAndReportsExpiredCursor(t *testing.T) {
	t.Run("foreign", func(t *testing.T) {
		client := fixture(t, func(_ *http.Request) (int, string) {
			return reply(200, `{"value":[],"@odata.nextLink":"https://other.crm.dynamics.com/api/data/v9.2/accounts?$skiptoken=1"}`)
		})
		err := New(client).Read(context.Background(), request(), func(dataleaf.Page) error {
			t.Fatal("emitted invalid continuation")
			return nil
		})
		if err == nil {
			t.Fatal("foreign continuation was accepted")
		}
	})
	t.Run("expired", func(t *testing.T) {
		client := fixture(t, func(_ *http.Request) (int, string) {
			return reply(400, `{"error":{"code":"0x80044352","message":"private information"}}`)
		})
		req := request()
		req.Checkpoint = map[string]any{"format": deltaFormat, "url": collectionURL + "?$deltatoken=1&$select=accountid,balance"}
		err := New(client).Read(context.Background(), req, func(dataleaf.Page) error {
			t.Fatal("emitted expired checkpoint")
			return nil
		})
		if !errors.Is(err, dataleaf.ErrCheckpointExpired) {
			t.Fatalf("checkpoint error = %v", err)
		}
	})
}

func TestCallerCheckpointCannotBroadenProjection(t *testing.T) {
	for _, query := range []string{
		"$select=accountid",
		"$deltatoken=1&$select=*",
		"$deltatoken=1&$select=accountid&$expand=customer",
		"$deltatoken=1&$select=accountid&$filter=x",
		"$deltatoken=1&$top=1",
		"$deltatoken=1",
	} {
		t.Run(query, func(t *testing.T) {
			client := fixture(t, func(_ *http.Request) (int, string) {
				t.Fatal("sent an invalid checkpoint to Dataverse")
				return 0, ""
			})
			req := request()
			req.Checkpoint = map[string]any{"format": deltaFormat, "url": collectionURL + "?" + query}
			err := New(client).Read(t.Context(), req, func(dataleaf.Page) error {
				t.Fatal("emitted an invalid checkpoint")
				return nil
			})
			if !errors.Is(err, dataleaf.ErrInvalidRequest) {
				t.Fatalf("expected invalid request, got %v", err)
			}
		})
	}
}

func TestRejectsNonDataverseHosts(t *testing.T) {
	for _, host := range []string{
		"https://evil.example.com", "https://x.dynamics.com.evil.com", "https://dynamics.com",
		"https://x.dynamics.com", "https://user@x.crm.dynamics.com", "https://x.crm.dynamics.com:8443",
	} {
		req := request()
		req.Credentials["environment_url"] = host
		client := fixture(t, func(*http.Request) (int, string) { t.Fatal("contacted " + host); return 0, "" })
		if err := New(client).Read(t.Context(), req, func(dataleaf.Page) error { return nil }); !errors.Is(err, dataleaf.ErrInvalidRequest) {
			t.Errorf("%s: got %v", host, err)
		}
	}
	for _, host := range []string{"a.crm.dynamics.com", "a.crm4.dynamics.com", "a.api.crm11.dynamics.com"} {
		if _, err := credentials(map[string]string{"environment_url": host, "tenant_id": "t", "client_id": "a03ace70-754d-43b7-9379-0fe1bd10c659", "client_secret": "s"}); err != nil {
			t.Errorf("%s rejected: %v", host, err)
		}
	}
}

func TestFullReadNullFillsMissingFields(t *testing.T) {
	client := fixture(t, func(*http.Request) (int, string) {
		return reply(200, `{"value":[{"accountid":"a"}]}`)
	})
	req := request()
	req.Options = map[string]string{"mode": "full"}
	req.BatchSize = 10
	var rows []map[string]any
	err := New(client).Read(t.Context(), req, func(p dataleaf.Page) error { rows = append(rows, p.Rows...); return nil })
	if err != nil || len(rows) != 1 || len(rows[0]) != 3 {
		t.Fatalf("err %v rows %v", err, rows)
	}
	if v, ok := rows[0]["balance"]; !ok || v != nil {
		t.Fatalf("balance not null-filled: %v", rows[0])
	}
}

func TestTrackingNeedsPrimaryKeyField(t *testing.T) {
	client := fixture(t, func(*http.Request) (int, string) { t.Fatal("read data"); return 0, "" })
	req := request()
	req.Key = ""
	if err := New(client).Read(t.Context(), req, func(dataleaf.Page) error { return nil }); !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}

func TestGoneWithoutCheckpointIsNotExpiry(t *testing.T) {
	client := fixture(t, func(*http.Request) (int, string) { return reply(410, `{}`) })
	err := New(client).Read(t.Context(), request(), func(dataleaf.Page) error { return nil })
	var status *upstream.StatusError
	if errors.Is(err, dataleaf.ErrCheckpointExpired) || !errors.As(err, &status) || status.Code != 410 {
		t.Fatalf("got %v", err)
	}
	req := request()
	req.Checkpoint = map[string]any{"format": deltaFormat, "url": collectionURL + "?$deltatoken=1&$select=accountid,balance"}
	err = New(client).Read(t.Context(), req, func(dataleaf.Page) error { return nil })
	if !errors.Is(err, dataleaf.ErrCheckpointExpired) {
		t.Fatalf("got %v", err)
	}
}

func TestRetriesAndTokenRefresh(t *testing.T) {
	for name, status := range map[string]int{"unauthorized": 401, "throttled": 429} {
		t.Run(name, func(t *testing.T) {
			tokens, hits := 0, 0
			client := &http.Client{Transport: crmtest.Transport(func(req *http.Request) (int, string) {
				switch {
				case req.URL.Host == "login.microsoftonline.com":
					tokens++
					return reply(200, `{"access_token":"tok`+strings.Repeat("x", tokens)+`","expires_in":"3600"}`)
				case req.URL.Path == apiPath+"EntityDefinitions":
					hits++
					if hits == 1 {
						return reply(status, `{}`)
					}
					return reply(200, `{"value":[{"EntitySetName":"accounts","PrimaryIdAttribute":"accountid"}]}`)
				}
				return reply(200, `{"value":[]}`)
			})}
			req := request()
			req.Options = map[string]string{"mode": "full"}
			if err := New(client).Read(t.Context(), req, func(dataleaf.Page) error { return nil }); err != nil || hits != 2 {
				t.Fatalf("err %v hits %d", err, hits)
			}
			if wantTokens := map[string]int{"unauthorized": 2, "throttled": 1}[name]; tokens != wantTokens {
				t.Fatalf("token requests = %d", tokens)
			}
		})
	}
}
