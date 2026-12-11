package enterprise

import (
	"errors"
	"reflect"
	"testing"

	"github.com/SSTalha/dataleaf"
)

func TestProject(t *testing.T) {
	raw := map[string]any{
		"id":    "w1",
		"empty": "",
		"n":     float64(3),
		"ref":   map[string]any{"id": "r1", "descriptor": "Ref", "blank": ""},
		"list":  []any{"a"},
		"nil":   nil,
	}
	tests := []struct {
		name    string
		field   string
		options map[string]string
		want    any
	}{
		{"string", "id", nil, "w1"},
		{"empty string is null", "empty", nil, nil},
		{"number", "n", nil, float64(3)},
		{"object collapses to id", "ref", nil, "r1"},
		{"list is null", "list", nil, nil},
		{"null", "nil", nil, nil},
		{"missing", "absent", nil, nil},
		{"nested", "ref.descriptor", nil, "Ref"},
		{"nested empty is null", "ref.blank", nil, nil},
		{"nested missing parent", "absent.x", nil, nil},
		{"json type keeps object", "ref", map[string]string{"type.ref": "json"}, raw["ref"]},
		{"json type keeps list", "list", map[string]string{"type.list": "json"}, raw["list"]},
		{"json nested empty is null", "ref.blank", map[string]string{"type.ref.blank": "json"}, nil},
	}
	for _, tc := range tests {
		got := Project(raw, []string{tc.field}, tc.options)
		if !reflect.DeepEqual(got, map[string]any{tc.field: tc.want}) {
			t.Errorf("%s: got %#v want %#v", tc.name, got, tc.want)
		}
	}
}

func TestRequireFull(t *testing.T) {
	tests := []struct {
		name string
		req  dataleaf.Request
		ok   bool
	}{
		{"default", dataleaf.Request{}, true},
		{"explicit full", dataleaf.Request{Options: map[string]string{"mode": "full"}}, true},
		{"incremental", dataleaf.Request{Options: map[string]string{"mode": "incremental"}}, false},
		{"checkpoint", dataleaf.Request{Checkpoint: map[string]any{"cursor": 1}}, false},
	}
	for _, tc := range tests {
		err := RequireFull(tc.req)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, dataleaf.ErrInvalidRequest)) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
