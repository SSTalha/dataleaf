package dataverse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	lookupBatch = 20 // key tuples per request, so a filter stays inside the URL length limit
	lookupTop   = 501
	maxEvidence = 3
)

var numberLiteral = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

var numericKinds = []string{"Integer", "BigInt", "Picklist", "State", "Status", "Decimal", "Double", "Money"}

// keyColumn is one key field and how its values are written in a filter.
type keyColumn struct {
	name string
	kind string
}

func (k keyColumn) guid() bool {
	return k.kind == "Uniqueidentifier" || slices.Contains(lookupKinds, k.kind)
}

// Lookup finds records whose key fields equal each requested tuple. Values are
// never put into the filter unchecked: GUIDs are parsed, numbers match a number
// literal and text is quoted with doubled quotes.
func (r *reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	if err := request.Validate(); err != nil {
		return core.LookupResult{}, err
	}
	t, err := credentials(request.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	table, err := r.resolve(ctx, t, request.Resource)
	if err != nil {
		return core.LookupResult{}, err
	}
	columns, err := r.keyColumns(ctx, t, logicalName(request.Resource), request.Keys)
	if err != nil {
		return core.LookupResult{}, err
	}
	rowFields := slices.Compact(append(slices.Clone(request.Keys), request.Fields...))
	selected, _, labels, err := projection(rowFields)
	if err != nil {
		return core.LookupResult{}, err
	}
	var result core.LookupResult
	for batch := range slices.Chunk(request.Values, lookupBatch) {
		query := url.Values{"$select": {strings.Join(selected, ",")}, "$top": {strconv.Itoa(lookupTop)}}
		filter, err := lookupFilter(columns, batch)
		if err != nil {
			return core.LookupResult{}, err
		}
		query.Set("$filter", filter)
		address := t.origin() + apiPath + table.EntitySetName + "?" + query.Encode()
		if err := r.lookupPage(ctx, t, address, columns, batch, rowFields, labels, &result); err != nil {
			return core.LookupResult{}, err
		}
	}
	return result, nil
}

func (r *reader) lookupPage(ctx context.Context, t target, address string, columns []keyColumn, batch [][]any, rowFields []string, labels bool, result *core.LookupResult) error {
	prefer := ""
	if labels {
		prefer = `odata.include-annotations="` + strings.TrimPrefix(formattedValue, "@") + `"`
	}
	data, err := r.get(ctx, t, address, prefer)
	if err != nil {
		return err
	}
	var body payload
	if err := upstream.Decode(data, &body); err != nil || body.Rows == nil {
		return errors.New("dataverse returned an invalid lookup response")
	}
	full := len(body.Rows) >= lookupTop || body.Next != ""
	counts := make([]int, len(batch))
	firsts := make([]map[string]any, len(batch))
	index := make(map[string]int, len(batch))
	for i, tuple := range batch {
		index[tupleKey(columns, tuple)] = i
	}
	for _, record := range body.Rows {
		values := make([]any, len(columns))
		for i, c := range columns {
			values[i] = record[c.name]
		}
		if slices.Contains(values, nil) {
			continue
		}
		if i, ok := index[tupleKey(columns, values)]; ok {
			counts[i]++
			firsts[i] = record
		}
	}
	for i, tuple := range batch {
		result.Matches = append(result.Matches, core.Match{Key: tuple, Count: counts[i], Exact: !full})
		if counts[i] == 1 && len(result.Rows) < maxEvidence {
			result.Rows = append(result.Rows, projectRow(firsts[i], rowFields, labels))
		}
	}
	return nil
}

// keyColumns finds each key field's column type from the table's metadata.
func (r *reader) keyColumns(ctx context.Context, t target, logical string, keys []string) ([]keyColumn, error) {
	if !entityName.MatchString(logical) {
		return nil, fmt.Errorf("%w: choose a Dataverse table", core.ErrInvalidRequest)
	}
	var body struct{ Value []attribute }
	path := "EntityDefinitions(LogicalName='" + logical + "')/Attributes"
	if err := r.getJSON(ctx, t, path, url.Values{"$select": {"LogicalName,AttributeType"}}, &body); err != nil {
		return nil, err
	}
	kinds := make(map[string]string, len(body.Value))
	for _, a := range body.Value {
		kinds[a.LogicalName] = a.AttributeType
	}
	columns := make([]keyColumn, len(keys))
	for i, key := range keys {
		kind, ok := kinds[columnOf(key)]
		if !fieldName.MatchString(key) || strings.HasSuffix(key, labelSuffix) || !ok {
			return nil, fmt.Errorf("%w: unknown Dataverse key field", core.ErrInvalidRequest)
		}
		columns[i] = keyColumn{key, kind}
	}
	return columns, nil
}

func lookupFilter(columns []keyColumn, batch [][]any) (string, error) {
	clauses := make([]string, len(batch))
	for i, tuple := range batch {
		parts := make([]string, len(columns))
		for j, c := range columns {
			literal, err := odataLiteral(c, tuple[j])
			if err != nil {
				return "", err
			}
			parts[j] = c.name + " eq " + literal
		}
		clauses[i] = "(" + strings.Join(parts, " and ") + ")"
	}
	return strings.Join(clauses, " or "), nil
}

func odataLiteral(c keyColumn, value any) (string, error) {
	text := scalarText(value)
	bad := fmt.Errorf("%w: invalid value for Dataverse field %s", core.ErrInvalidRequest, c.name)
	switch {
	case c.guid():
		if !uuid.MatchString(text) {
			return "", bad
		}
		return strings.ToLower(text), nil
	case c.kind == "Boolean":
		if text != "true" && text != "false" {
			return "", bad
		}
		return text, nil
	case slices.Contains(numericKinds, c.kind):
		if !numberLiteral.MatchString(text) {
			return "", bad
		}
		return text, nil
	}
	if _, isText := value.(string); !isText && !numberLiteral.MatchString(text) {
		return "", bad
	}
	return "'" + strings.ReplaceAll(text, "'", "''") + "'", nil
}

// scalarText is a JSON scalar as text; anything else is empty and fails validation.
func scalarText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	}
	return ""
}

// tupleKey is a comparable form of one key tuple: GUIDs ignore case and numbers
// ignore how they are written.
func tupleKey(columns []keyColumn, values []any) string {
	parts := make([]string, len(columns))
	for i, c := range columns {
		text := scalarText(values[i])
		switch {
		case c.guid():
			text = strings.ToLower(text)
		case numberLiteral.MatchString(text) && c.kind != "String" && c.kind != "Memo":
			if n, ok := new(big.Rat).SetString(text); ok {
				text = n.RatString()
			}
		}
		parts[i] = text
	}
	return strings.Join(parts, "\x00")
}
