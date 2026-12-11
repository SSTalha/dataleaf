package sqlsource

import (
	"reflect"
	"testing"

	"github.com/SSTalha/dataleaf/core"
)

func TestTypeFamily(t *testing.T) {
	for in, want := range map[string]string{
		"INT": "integer", "bigint": "integer", "character varying": "text", "nvarchar": "text",
		"money": "decimal", "bit": "boolean", "uniqueidentifier": "uuid", "datetimeoffset": "datetime",
		"time without time zone": "time", "geography": "other", "jsonb": "other",
	} {
		if got := typeFamily(in); got != want {
			t.Errorf("typeFamily(%q) = %q, want %q", in, got, want)
		}
	}
}

func sampleData() catalogData {
	data := catalogData{
		tables:   []tableKey{{"public", "child"}, {"public", "other"}, {"public", "parent"}},
		columns:  map[tableKey][]columnRow{},
		primary:  map[[3]string]bool{{"public", "parent", "a"}: true},
		comments: map[[3]string]string{{"public", "child", ""}: "Customer records.", {"public", "child", "pa"}: "The parent number."},
	}
	data.columns[tableKey{"public", "child"}] = []columnRow{{"pa", "integer"}, {"pb", "uuid"}}
	data.columns[tableKey{"public", "parent"}] = []columnRow{{"a", "integer"}, {"b", "text"}}
	data.uniqueKeys = addUnique(addUnique(nil, []string{"pk", "public", "parent", "a"}), []string{"pk", "public", "parent", "b"})
	foreign := addForeign(nil, []string{"fk", "public", "child", "pa", "public", "parent", "a"})
	data.foreignKeys = addForeign(foreign, []string{"fk", "public", "child", "pb", "public", "parent", "b"})
	return data
}

func TestDescribeChosenTableInFull(t *testing.T) {
	catalog := buildCatalog(sampleData(), []string{"public.child", "public.missing"})
	if len(catalog.Resources) != 3 || !reflect.DeepEqual(catalog.Recommended, []string{"public.child"}) {
		t.Fatalf("catalog = %+v", catalog)
	}
	other := catalog.Resources[1]
	if other.Described || other.Fields != nil {
		t.Fatalf("unchosen table was described: %+v", other)
	}
	child := catalog.Resources[0]
	if !child.Described || child.Description != "Customer records." || child.Sync.Mode != core.SyncFull || child.Revision == "" {
		t.Fatalf("child = %+v", child)
	}
	if child.Fields[0].Description != "The parent number." || child.Fields[1].Comparison != "uuid" || child.Fields[1].Type != "uuid" {
		t.Fatalf("fields = %+v", child.Fields)
	}
	want := core.Reference{Fields: []string{"pa", "pb"}, Target: "public.parent", TargetFields: []string{"a", "b"}, TargetUnique: true}
	if len(child.References) != 1 || !reflect.DeepEqual(child.References[0], want) {
		t.Fatalf("references = %+v", child.References)
	}
}

func TestDescribeWithNothingChosenDescribesFirstTablesAndMarksPrimaryKeys(t *testing.T) {
	catalog := buildCatalog(sampleData(), nil)
	described := 0
	for _, resource := range catalog.Resources {
		if resource.Described {
			described++
		}
	}
	if described != 3 || len(catalog.Warnings) != 0 {
		t.Fatalf("described %d, warnings %v", described, catalog.Warnings)
	}
	parent := catalog.Resources[2]
	if !parent.Fields[0].Identifier || parent.Fields[1].Identifier || len(parent.UniqueKeys) != 1 {
		t.Fatalf("parent = %+v", parent)
	}
}

func TestTargetUniqueNeedsAWholeUniqueKey(t *testing.T) {
	target := tableKey{"s", "t"}
	composite := []constraint{{table: target, columns: []string{"a", "b"}}}
	if targetUnique(composite, constraint{target: target, targetCols: []string{"a"}}) {
		t.Fatal("part of a composite key is not unique")
	}
	if !targetUnique(composite, constraint{target: target, targetCols: []string{"b", "a"}}) {
		t.Fatal("the whole key is unique")
	}
}
