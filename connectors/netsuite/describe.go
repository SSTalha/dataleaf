package netsuite

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	maxDefaultFields = 60
	standardFields   = 40
	refNameSuffix    = ".refName"
	fullScope        = "Records visible to the connected NetSuite token's role."
)

// defaults.json names the recommended starting record types.
//
//go:embed defaults.json
var defaultsJSON []byte

func recommendedRecords() []string {
	var defaults struct{ Recommended []string }
	if err := json.Unmarshal(defaultsJSON, &defaults); err != nil {
		panic("netsuite: invalid defaults.json: " + err.Error())
	}
	return defaults.Recommended
}

// Test lists the record types, which needs a valid signature and REST access.
func (r *reader) Test(ctx context.Context, values map[string]string) error {
	target, err := parseCredentials(values)
	if err != nil {
		return err
	}
	_, err = r.listRecords(ctx, target)
	return err
}

// listRecords returns every record type the account's REST API describes.
func (r *reader) listRecords(ctx context.Context, target credentials) ([]string, error) {
	var body struct{ Items []struct{ Name string } }
	if err := r.get(ctx, target, catalogPath, nil, "", maxMetaBytes, &body); err != nil {
		return nil, err
	}
	if body.Items == nil {
		return nil, fmt.Errorf("NetSuite returned an invalid record type list")
	}
	var names []string
	for _, item := range body.Items {
		if sourceName.MatchString(item.Name) {
			names = append(names, item.Name)
		}
	}
	return names, nil
}

// label turns "salesOrder" into "Sales order"; "customrecord_invoice" stays readable.
func label(record string) string {
	var words strings.Builder
	for i, c := range strings.ReplaceAll(record, "_", " ") {
		if i > 0 && c >= 'A' && c <= 'Z' {
			words.WriteByte(' ')
		}
		words.WriteRune(c)
	}
	text := strings.TrimSpace(words.String())
	if text == "" {
		return ""
	}
	return strings.ToUpper(text[:1]) + strings.ToLower(text[1:])
}

// Describe lists every record type and describes the chosen ones in full; with
// none chosen, the recommended starting set. Names match without regard to case.
func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	target, err := parseCredentials(request.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	records, err := r.listRecords(ctx, target)
	if err != nil {
		return core.Catalog{}, err
	}
	catalog := core.Catalog{Recommended: matching(records, recommendedRecords())}
	chosen := matching(records, request.Resources)
	if len(request.Resources) == 0 {
		chosen = catalog.Recommended
	}
	for _, record := range sortedRecords(records) {
		resource := core.Resource{Name: record, Label: label(record), UniqueKeys: [][]string{{keyField}}}
		if slices.Contains(chosen, record) {
			properties, err := r.schema(ctx, target, record)
			if err != nil {
				return core.Catalog{}, err
			}
			describeInto(&resource, target, properties)
		}
		catalog.Resources = append(catalog.Resources, resource)
	}
	return catalog, nil
}

// matching returns the listed record types named in wanted, in wanted's order.
func matching(records, wanted []string) []string {
	var found []string
	for _, name := range wanted {
		if i := slices.IndexFunc(records, func(r string) bool { return strings.EqualFold(r, name) }); i >= 0 {
			found = append(found, records[i])
		}
	}
	return found
}

// sortedRecords puts the recommended record types first, then sorts by label.
func sortedRecords(records []string) []string {
	recommended := recommendedRecords()
	rank := func(record string) int {
		if slices.ContainsFunc(recommended, func(r string) bool { return strings.EqualFold(r, record) }) {
			return 0
		}
		return 1
	}
	sorted := slices.Clone(records)
	slices.SortStableFunc(sorted, func(a, b string) int {
		if c := rank(a) - rank(b); c != 0 {
			return c
		}
		return strings.Compare(label(a), label(b))
	})
	return sorted
}

func describeInto(resource *core.Resource, target credentials, properties []property) {
	var selectable []property
	var types strings.Builder
	for _, p := range properties {
		if p.spec.selectable() {
			selectable = append(selectable, p)
			types.WriteString(p.name + ":" + p.spec.dataType() + "\n")
		}
	}
	recommended := recommendedFields(selectable)
	resource.Described = true
	for _, p := range selectable {
		resource.Fields = append(resource.Fields, fieldsOf(p, slices.Contains(recommended, p.name))...)
	}
	sum := sha256.Sum256([]byte(types.String()))
	resource.Revision = hex.EncodeToString(sum[:])
	resource.Sync = syncOf(target, resource.Name, cursorOf(properties))
}

// recommendedFields are the id and modification time, then standard fields,
// then custom fields, up to maxDefaultFields.
func recommendedFields(properties []property) []string {
	var chosen []string
	add := func(keep func(property) bool, limit int) {
		added := 0
		for _, p := range properties {
			if added < limit && !slices.Contains(chosen, p.name) && keep(p) {
				chosen = append(chosen, p.name)
				added++
			}
		}
	}
	add(func(p property) bool { return p.name == keyField || slices.Contains(cursorFields, p.name) }, len(properties))
	add(func(p property) bool { return !p.spec.custom() }, standardFields)
	add(func(p property) bool { return p.spec.custom() }, len(properties))
	return chosen[:min(len(chosen), maxDefaultFields)]
}

// fieldsOf gives one field per value. A reference is read as the other record's
// id, and also offered by its name (`<field>.refName`).
func fieldsOf(p property, recommended bool) []core.Field {
	title := p.spec.Title
	if title == "" {
		title = p.name
	}
	fields := []core.Field{{
		Name: p.name, Label: title, Type: p.spec.dataType(), Description: p.spec.Description,
		Identifier: p.name == keyField, Recommended: recommended,
	}}
	if p.spec.Ref != "" {
		fields = append(fields, core.Field{Name: p.name + refNameSuffix, Label: title + " (name)", Type: core.TypeText})
	}
	return fields
}

// syncOf is the tier a record type supports: a watermark when it has a
// modification time, otherwise a full refresh.
func syncOf(target credentials, record, cursor string) *core.Sync {
	if cursor == "" {
		return &core.Sync{Mode: core.SyncFull, Key: keyField, Scope: fullScope}
	}
	// NetSuite offers no deleted-record feed here, so a deleted record stays in the copy until a full refresh.
	scope := fmt.Sprintf(`["netsuite", "%s", "%s"]`, target.account, strings.ToLower(record))
	return &core.Sync{Mode: core.SyncWatermark, Key: keyField, Scope: scope, Format: checkpointFormat}
}
