package sqlsource

import (
	"reflect"
	"testing"
)

func TestTupleFilterBindsValuesAndQuotesNames(t *testing.T) {
	tuples := [][]any{{float64(1), "x'; DROP"}, {float64(2), "y"}}
	where, args := (reader{postgres: true}).tupleFilter([]string{"id", `a"b`}, tuples)
	if want := `("id" = $1 AND "a""b" = $2) OR ("id" = $3 AND "a""b" = $4)`; where != want {
		t.Fatalf("where = %s", where)
	}
	if want := []any{int64(1), "x'; DROP", int64(2), "y"}; !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %#v", args)
	}
	where, _ = (reader{}).tupleFilter([]string{"id"}, tuples[:1])
	if where != "([id] = @p1)" {
		t.Fatalf("where = %s", where)
	}
}

func TestLimitIsEngineSpecific(t *testing.T) {
	if top, tail := (reader{postgres: true}).limit(26); top != "" || tail != " LIMIT 26" {
		t.Fatal(top, tail)
	}
	if top, tail := (reader{}).limit(26); top != "TOP (26) " || tail != "" {
		t.Fatal(top, tail)
	}
}

func TestCanonicalComparesAcrossDriverTypes(t *testing.T) {
	sameKey := func(r reader, a, b []any) bool { return r.canonical(a) == r.canonical(b) }
	if !sameKey(reader{postgres: true}, []any{float64(7), "a"}, []any{int64(7), []byte("a")}) {
		t.Fatal("JSON number and driver integer must match")
	}
	if sameKey(reader{postgres: true}, []any{"A"}, []any{"a"}) {
		t.Fatal("PostgreSQL text is case sensitive")
	}
	if !sameKey(reader{}, []any{"A"}, []any{"a"}) {
		t.Fatal("SQL Server text ignores case")
	}
}

func TestQuotedTableRejectsUnqualifiedNames(t *testing.T) {
	if got, err := (reader{}).quotedTable("dbo.orders"); err != nil || got != "[dbo].[orders]" {
		t.Fatal(got, err)
	}
	if _, err := (reader{}).quotedTable("orders"); err == nil {
		t.Fatal("expected an error")
	}
}
