package fieldglass_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/SSTalha/dataleaf/connectors/fieldglass"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise/testsource"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func TestDescribeOffersWorkerColumns(t *testing.T) {
	catalog, err := fieldglass.New(nil).(core.Describer).Describe(context.Background(), core.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	resource := catalog.Resources[0]
	if resource.Name != "active_workers" || !resource.Described || len(resource.Fields) != 31 || resource.Sync.Mode != core.SyncFull {
		t.Fatalf("unexpected resource %+v", resource)
	}
	if first := resource.Fields[0]; first.Name != "bill_rate" || first.Label != "Bill Rate" || first.Type != core.TypeText {
		t.Fatalf("columns are ordered by header: %+v", first)
	}
	for _, field := range resource.Fields {
		if field.Identifier != (field.Name == "worker_id") {
			t.Fatalf("only worker_id identifies a worker, got %+v", field)
		}
	}
	if len(catalog.Recommended) != 1 {
		t.Fatalf("missing revision or recommendation: %+v", catalog)
	}
}

func TestTestChecksTheKey(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		key    string
		want   int
	}{{"ok", 200, "k", 0}, {"rejected", 401, "k", 401}, {"forbidden", 403, "k", 403}} {
		t.Run(test.name, func(t *testing.T) {
			client := testsource.Client(func(*http.Request) (int, string) { return test.status, "{}" })
			err := fieldglass.New(client).(core.Tester).Test(context.Background(), map[string]string{"api_key": test.key})
			var status *upstream.StatusError
			if test.want == 0 && err != nil || test.want != 0 && (!errors.As(err, &status) || status.Code != test.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
	err := fieldglass.New(nil).(core.Tester).Test(context.Background(), map[string]string{"api_key": "bad key"})
	if !errors.Is(err, core.ErrInvalidRequest) {
		t.Fatalf("got %v", err)
	}
}
