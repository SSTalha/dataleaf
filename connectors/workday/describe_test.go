package workday_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/connectors/workday"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

var credentialValues = map[string]string{
	"host": "wd1.workday.com", "tenant": "test", "client_id": "c", "client_secret": "s", "refresh_token": "r",
}

func workdayClient(t *testing.T, tokenStatus int, data func(*http.Request) (int, string)) *http.Client {
	return testsource.Client(func(req *http.Request) (int, string) {
		if strings.HasSuffix(req.URL.Path, "/token") {
			return tokenStatus, `{"access_token":"t","expires_in":3600}`
		}
		return data(req)
	})
}

func TestDescribeListsEverythingAndLearnsOnlyTheChosen(t *testing.T) {
	var paths []string
	client := workdayClient(t, 200, func(req *http.Request) (int, string) {
		paths = append(paths, req.URL.Path+"?"+req.URL.Query().Get("inactive"))
		return 200, `{"data":[
			{"id":"a","count":3,"ratio":1.5,"born":"2020-01-31","at":"2020-01-31T10:00:00Z","ok":true,"href":"x","name":"n",
			 "tags":["p"],"manager":{"id":"m","descriptor":"Mia","extra":{"deep":1},"list":[1]}},
			{"id":"b","count":4.5,"name":7}]}`
	})
	catalog, err := workday.New(client).(core.Describer).Describe(context.Background(),
		core.DescribeRequest{Credentials: credentialValues, Resources: []string{"jobFamilies"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Resources) != 4 || catalog.Recommended[0] != "workers" {
		t.Fatalf("catalog %+v", catalog)
	}
	if len(paths) != 2 || !strings.HasSuffix(paths[1], "jobFamilies?true") {
		t.Fatalf("both job family variants are read: %v", paths)
	}
	for _, resource := range catalog.Resources {
		if (resource.Name == "jobFamilies") != resource.Described || resource.Sync.Mode != core.SyncFull {
			t.Fatalf("only the chosen resource is described: %+v", resource)
		}
	}
	got := map[string]core.Field{}
	for _, f := range catalog.Resources[1].Fields {
		got[f.Name] = f
	}
	want := map[string]struct {
		kind string
		rec  bool
	}{
		"id": {"text", true}, "count": {"decimal", true}, "ratio": {"decimal", true}, "born": {"date", true},
		"at": {"datetime", true}, "ok": {"boolean", true}, "href": {"text", false}, "name": {"text", true},
		"tags": {"json", true}, "manager": {"json", false}, "manager.id": {"text", false},
		"manager.descriptor": {"text", true}, "manager.extra": {"json", false}, "manager.list": {"json", false},
	}
	for name, w := range want {
		if f, ok := got[name]; !ok || f.Type != w.kind || f.Recommended != w.rec {
			t.Errorf("%s: got %+v", name, f)
		}
	}
	if !got["id"].Identifier || catalog.Resources[1].Fields[0].Name != "id" || catalog.Resources[1].Revision == "" {
		t.Fatalf("identifier or revision wrong: %+v", catalog.Resources[1])
	}
	if !strings.Contains(got["manager"].Description, "descriptor, extra, id, list") {
		t.Fatalf("description %q", got["manager"].Description)
	}
}

func TestDescribeDefaultsToTheRecommendedCollection(t *testing.T) {
	client := workdayClient(t, 200, func(*http.Request) (int, string) { return 200, `{"data":[{"id":"a"}]}` })
	catalog, err := workday.New(client).(core.Describer).Describe(context.Background(), core.DescribeRequest{Credentials: credentialValues})
	if err != nil || !catalog.Resources[0].Described || catalog.Resources[1].Described {
		t.Fatalf("%v %+v", err, catalog)
	}
	_, err = workday.New(client).(core.Describer).Describe(context.Background(),
		core.DescribeRequest{Credentials: credentialValues, Resources: []string{"nope"}})
	if !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}

func TestTestReadsOneRecordAndReportsRefusals(t *testing.T) {
	for _, test := range []struct {
		name              string
		token, data, want int
	}{
		{"ok", 200, 200, 0}, {"bad client", 401, 200, 401}, {"missing scope", 200, 403, 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := workdayClient(t, test.token, func(req *http.Request) (int, string) {
				if req.URL.Query().Get("limit") != "1" {
					t.Error("the check reads a single record")
				}
				return test.data, `{"data":[{"id":"a"}]}`
			})
			err := workday.New(client).(core.Tester).Test(context.Background(), credentialValues)
			var status *upstream.StatusError
			if test.want == 0 && err != nil || test.want != 0 && (!errors.As(err, &status) || status.Code != test.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
