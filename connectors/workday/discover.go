package workday

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/core"
)

const (
	maxShape      = 900
	idField       = "id"
	quietField    = "href"
	readableField = "descriptor" // the readable name inside a reference object
)

// found is a field learned from sample records.
type found struct {
	name, description string
	kind              string
	recommended       bool
}

// discover offers the fields a user can choose, learned from sample records. A plain value is one field, a list is
// one json field, and an object is offered whole (json) and by every key at its root (`name.part`); nothing
// deeper is offered. Plain values, the `descriptor` of an object and every list are recommended.
func discover(rows []map[string]any, label string) []found {
	var fields []found
	for _, name := range fieldNames(rows) {
		var values []any
		for _, row := range rows {
			if v := row[name]; v != nil {
				values = append(values, v)
			}
		}
		objects := ofKind[map[string]any](values)
		lists := ofKind[[]any](values)
		switch {
		case len(objects) > 0:
			fields = append(fields, found{name, wholeDescription(name, label, objects), core.TypeJSON, false})
			fields = append(fields, parts(name, label, objects)...)
		case len(lists) > 0:
			fields = append(fields, found{name, listDescription(name, label, lists), core.TypeJSON, true})
		default:
			fields = append(fields, found{name, name + " of this " + label + ".", inferType(values), name != quietField})
		}
	}
	return fields
}

func parts(name, label string, objects []map[string]any) []found {
	var fields []found
	for _, part := range keysOf(objects) {
		var inside []any
		var kinds []any
		for _, o := range objects {
			kinds = append(kinds, o[part])
			if v := o[part]; v != nil {
				inside = append(inside, v)
			}
		}
		field, what := name+"."+part, part+" of the "+name
		switch nested, lists := ofKind[map[string]any](inside), ofKind[[]any](inside); {
		case len(nested) > 0:
			fields = append(fields, found{field, wholeDescription(what, label, nested), core.TypeJSON, false})
		case len(lists) > 0:
			fields = append(fields, found{field, listDescription(what, label, lists), core.TypeJSON, false})
		default:
			fields = append(fields, found{field, part + " of the " + name + " of this " + label + ".", inferType(kinds), part == readableField})
		}
	}
	return fields
}

// fieldNames is the identifier first, then every key seen, in a stable order.
func fieldNames(rows []map[string]any) []string {
	names := keysOf(rows)
	names = slices.DeleteFunc(names, func(n string) bool { return n == idField })
	return append([]string{idField}, names...)
}

func keysOf(maps []map[string]any) []string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range maps {
		for key := range m {
			if !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

func ofKind[T any](values []any) []T {
	var out []T
	for _, v := range values {
		if typed, ok := v.(T); ok {
			out = append(out, typed)
		}
	}
	return out
}

func contents(objects []map[string]any) string {
	text := strings.Join(keysOf(objects), ", ")
	if len(text) <= maxShape {
		return text
	}
	cut := text[:maxShape]
	if i := strings.LastIndex(cut, ","); i >= 0 {
		cut = cut[:i]
	}
	return cut + ", ..."
}

func wholeDescription(name, label string, objects []map[string]any) string {
	return fmt.Sprintf("The %s of this %s, stored whole as JSON. It has: %s.", name, label, contents(objects))
}

func listDescription(name, label string, lists [][]any) string {
	var items []any
	for _, list := range lists {
		items = append(items, list...)
	}
	what := "a list of values"
	if objects := ofKind[map[string]any](items); len(objects) > 0 {
		what = "a list of objects, each with: " + contents(objects)
	}
	return fmt.Sprintf("The %s of this %s, stored whole as JSON: %s.", name, label, what)
}

// inferType is the column type that fits every value seen; mixed values are text.
func inferType(values []any) string {
	seen := map[string]bool{}
	for _, v := range values {
		if v != nil {
			seen[valueType(v)] = true
		}
	}
	switch {
	case len(seen) == 1:
		for kind := range seen {
			return kind
		}
	case len(seen) == 2 && seen[core.TypeInteger] && seen[core.TypeDecimal]:
		return core.TypeDecimal
	}
	return core.TypeText
}

var datetimeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"}

func valueType(v any) string {
	switch value := v.(type) {
	case bool:
		return core.TypeBoolean
	case json.Number:
		if _, err := value.Int64(); err == nil {
			return core.TypeInteger
		}
		return core.TypeDecimal
	case string:
		return textType(value)
	}
	return core.TypeText
}

func textType(value string) string {
	if len(value) < 10 || value[4] != '-' {
		return core.TypeText
	}
	if len(value) == 10 {
		if _, err := time.Parse(time.DateOnly, value); err == nil {
			return core.TypeDate
		}
		return core.TypeText
	}
	for _, layout := range datetimeLayouts {
		if _, err := time.Parse(layout, value); err == nil {
			return core.TypeDateTime
		}
	}
	return core.TypeText
}
