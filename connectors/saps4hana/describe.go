package saps4hana

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const defaultFields = 40 // the first properties of an object are recommended

var fieldTypes = map[string]string{
	"Edm.Boolean": core.TypeBoolean,
	"Edm.Byte":    core.TypeInteger, "Edm.SByte": core.TypeInteger, "Edm.Int16": core.TypeInteger,
	"Edm.Int32": core.TypeInteger, "Edm.Int64": core.TypeInteger,
	"Edm.Decimal": core.TypeDecimal, "Edm.Double": core.TypeDecimal, "Edm.Single": core.TypeDecimal,
	"Edm.DateTime": core.TypeDateTime, "Edm.DateTimeOffset": core.TypeDateTime,
	"Edm.Guid": core.TypeText,
}

// Describe lists every service the user can reach as a group. A service named in Resources is opened and lists
// its entity sets (names only); an entity set named as `<service path>/<set>` is described in full. Only the
// services asked for are read. Nothing is recommended: the user chooses.
func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	t, err := parseCredentials(request.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	listed, err := r.services(ctx, t)
	if err != nil {
		return core.Catalog{}, err
	}
	catalog := core.Catalog{}
	for _, info := range listed {
		description := info.description
		if description == "" {
			description = "SAP service " + info.name + "."
		}
		catalog.Resources = append(catalog.Resources, core.Resource{
			Name: info.path, Label: info.name, Description: description, Group: true,
		})
	}
	opened, chosen, err := splitRequest(request.Resources)
	if err != nil {
		return core.Catalog{}, err
	}
	loaded, err := r.loadServices(ctx, t, opened, chosen)
	if err != nil {
		return core.Catalog{}, err
	}
	for _, path := range slices.Sorted(keysOf(loaded)) {
		for _, set := range sortedByLabel(loaded[path]) {
			catalog.Resources = append(catalog.Resources, resourceOf(path, set, slices.Contains(chosen, path+"/"+set.name)))
		}
	}
	for _, name := range chosen {
		if !slices.ContainsFunc(catalog.Resources, func(r core.Resource) bool { return r.Name == name }) {
			return core.Catalog{}, fmt.Errorf("%w: SAP collection is unavailable", core.ErrInvalidRequest)
		}
	}
	return catalog, nil
}

func keysOf[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}

// splitRequest separates services to open from entity sets (`<service path>/<set>`) to describe.
func splitRequest(names []string) (opened, chosen []string, err error) {
	for _, name := range names {
		cut := strings.LastIndexByte(name, '/')
		switch {
		case servicePattern.MatchString(name):
			opened = append(opened, name)
		case cut > 0 && servicePattern.MatchString(name[:cut]) && namePattern.MatchString(name[cut+1:]):
			chosen = append(chosen, name)
		default:
			return nil, nil, fmt.Errorf("%w: enter an SAP OData V2 service or collection path", core.ErrInvalidRequest)
		}
	}
	return opened, chosen, nil
}

// loadServices reads the metadata of every service that was opened or holds a chosen set. A service the user
// cannot read is skipped when it came from SAP's catalog and several were asked for; otherwise it is an error.
func (r *reader) loadServices(ctx context.Context, t target, opened, chosen []string) (map[string][]namedEntity, error) {
	paths := slices.Clone(opened)
	for _, name := range chosen {
		paths = append(paths, name[:strings.LastIndexByte(name, '/')])
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	loaded := make(map[string][]namedEntity, len(paths))
	for _, path := range paths { // ponytail: one service at a time; fan out if opening many services is common
		sets, err := r.sets(ctx, t, path)
		if err != nil {
			var status *upstream.StatusError
			unreadable := errors.As(err, &status) && status.Code != http.StatusUnauthorized && status.Code != http.StatusServiceUnavailable
			if len(t.services) > 0 || len(paths) == 1 || !unreadable {
				return nil, fmt.Errorf("%s: %w", serviceName(path), err)
			}
			continue
		}
		loaded[path] = sets
	}
	return loaded, nil
}

func sortedByLabel(sets []namedEntity) []namedEntity {
	sets = slices.Clone(sets)
	slices.SortStableFunc(sets, func(a, b namedEntity) int { return strings.Compare(setLabel(a), setLabel(b)) })
	return sets
}

// setLabel is SAP's own label, or the set name made readable ('A_SalesOrderItem' is 'Sales order item').
func setLabel(set namedEntity) string {
	if set.label != "" {
		return set.label
	}
	return readable(strings.TrimPrefix(set.name, "A_"))
}

// readable turns a camel-case API name into words: 'Sales_OrderItem' is 'Sales order item'.
func readable(name string) string {
	var words []rune
	runes := []rune(name)
	for i, c := range runes {
		if unicode.IsUpper(c) && i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1])) {
			words = append(words, ' ')
		}
		words = append(words, c)
	}
	text := strings.ReplaceAll(string(words), "_", " ")
	if text == "" {
		return text
	}
	first, rest := []rune(text)[:1], []rune(text)[1:]
	return strings.ToUpper(string(first)) + strings.ToLower(string(rest))
}

func resourceOf(service string, set namedEntity, described bool) core.Resource {
	resource := core.Resource{
		Name: service + "/" + set.name, Label: setLabel(set),
		Description: "SAP " + set.name + " from " + serviceName(service) + ".",
		UniqueKeys:  uniqueKeys(set.entity), Sync: &core.Sync{Mode: core.SyncFull},
	}
	if described {
		resource.Described, resource.Fields, resource.Revision = true, fieldsOf(set.entity), revision(set.entity)
	}
	return resource
}

func uniqueKeys(spec entity) [][]string {
	if len(spec.keys) == 1 {
		return [][]string{spec.keys}
	}
	return [][]string{{recordKey}, spec.keys}
}

func fieldsOf(spec entity) []core.Field {
	single := len(spec.keys) == 1
	var fields []core.Field
	if !single {
		fields = append(fields, core.Field{
			Name: recordKey, Label: "Record key", Type: core.TypeText, Identifier: true,
			Description: "Identifies one record: " + strings.Join(spec.keys, ", ") + " joined with '|'.",
		})
	}
	for i, name := range spec.order {
		prop, isKey := spec.properties[name], slices.Contains(spec.keys, name)
		field := core.Field{
			Name: name, Label: first(prop.Label, name), Type: fieldType(prop),
			Description: first(prop.Info, prop.Label, name+" of this record."),
			Identifier:  single && isKey, Recommended: isKey || i < defaultFields,
		}
		if prop.Kind == "Edm.Guid" {
			field.Comparison = "uuid"
		}
		fields = append(fields, field)
	}
	return fields
}

func fieldType(prop property) string {
	if prop.Kind == "Edm.DateTime" && prop.Display == "Date" {
		return core.TypeDate
	}
	if kind, ok := fieldTypes[prop.Kind]; ok {
		return kind
	}
	return core.TypeText
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// revision hashes the property names and source types, so it changes when either does.
func revision(spec entity) string {
	pairs := make([]string, len(spec.order))
	for i, name := range spec.order {
		pairs[i] = fmt.Sprintf("[%q, %q]", name, spec.properties[name].Kind)
	}
	sum := sha256.Sum256([]byte("[" + strings.Join(pairs, ", ") + "]"))
	return hex.EncodeToString(sum[:])
}
