package saps4hana

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	keysPerQuery = 15  // keeps a lookup's $filter inside URL length limits
	lookupTop    = 200 // rows one lookup query may return
	maxEvidence  = 3
	lookupBytes  = 5_000_000
)

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Lookup finds records by key with a $filter of exact matches, a few keys per query. A count is a lower bound
// (and not Exact) when a query's result page was full or SAP split it.
func (r *reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	t, err := parseCredentials(request.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	service, set, err := splitResource(request.Resource)
	if err != nil {
		return core.LookupResult{}, err
	}
	spec, err := r.entity(ctx, t, service, set)
	if err != nil {
		return core.LookupResult{}, err
	}
	for _, key := range request.Keys {
		if prop, ok := spec.properties[key]; !ok || prop.Filterable == "false" {
			return core.LookupResult{}, fmt.Errorf("%w: SAP cannot look records up by this field", core.ErrInvalidRequest)
		}
	}
	fields, err := selectFields(append(append([]string{}, request.Keys...), request.Fields...), spec)
	if err != nil {
		return core.LookupResult{}, err
	}
	var result core.LookupResult
	for start := 0; start < len(request.Values); start += keysPerQuery {
		batch := request.Values[start:min(start+keysPerQuery, len(request.Values))]
		if err := r.lookupBatch(ctx, t, request, spec, fields, batch, &result); err != nil {
			return core.LookupResult{}, err
		}
	}
	return result, nil
}

func splitResource(resource string) (string, string, error) {
	cut := strings.LastIndexByte(resource, '/')
	if cut < 0 || !servicePattern.MatchString(resource[:cut]) || !namePattern.MatchString(resource[cut+1:]) {
		return "", "", fmt.Errorf("%w: enter an SAP OData V2 collection path", core.ErrInvalidRequest)
	}
	return resource[:cut], resource[cut+1:], nil
}

func (r *reader) lookupBatch(ctx context.Context, t target, request core.LookupRequest, spec entity, fields []string, batch [][]any, result *core.LookupResult) error {
	filter, err := keyFilter(request.Keys, batch, spec)
	if err != nil {
		return err
	}
	params := url.Values{"$format": {"json"}, "$select": {strings.Join(fields, ",")}, "$top": {strconv.Itoa(lookupTop)}, "$filter": {filter}}
	data, err := r.get(ctx, t, request.Resource+"?"+params.Encode(), "application/json", lookupBytes)
	if err != nil {
		return err
	}
	rows, link, err := parseRows(data)
	if err != nil {
		return err
	}
	exact := link == "" && len(rows) < lookupTop
	counts := map[string]int{}
	converted := make([]map[string]any, len(rows))
	for i, raw := range rows {
		converted[i] = record(raw, append(append([]string{}, request.Keys...), request.Fields...), spec)
		counts[tupleKey(converted[i], request.Keys)]++
	}
	for _, tuple := range batch {
		count := counts[tupleKey(rowOf(request.Keys, tuple), request.Keys)]
		result.Matches = append(result.Matches, core.Match{Key: tuple, Count: count, Exact: exact})
	}
	for _, row := range converted {
		if len(result.Rows) < maxEvidence && counts[tupleKey(row, request.Keys)] == 1 && requested(batch, row, request.Keys) {
			result.Rows = append(result.Rows, row)
		}
	}
	return nil
}

func rowOf(keys []string, tuple []any) map[string]any {
	row := make(map[string]any, len(keys))
	for i, key := range keys {
		row[key] = tuple[i]
	}
	return row
}

func requested(batch [][]any, row map[string]any, keys []string) bool {
	want := tupleKey(row, keys)
	for _, tuple := range batch {
		if tupleKey(rowOf(keys, tuple), keys) == want {
			return true
		}
	}
	return false
}

// tupleKey is a comparable form of a row's key values; text compares case-insensitively, as GUIDs do.
func tupleKey(row map[string]any, keys []string) string {
	parts := make([]string, len(keys))
	for i, key := range keys {
		switch v := row[key].(type) {
		case float64:
			parts[i] = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			parts[i] = strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
		}
	}
	return strings.Join(parts, "\x00")
}

// keyFilter is `(A eq 'x' and B eq 1) or (...)`. Values are written as typed OData literals, never raw text.
func keyFilter(keys []string, batch [][]any, spec entity) (string, error) {
	groups := make([]string, len(batch))
	for i, tuple := range batch {
		terms := make([]string, len(keys))
		for j, key := range keys {
			literal, err := odataLiteral(tuple[j], spec.properties[key].Kind)
			if err != nil {
				return "", err
			}
			terms[j] = key + " eq " + literal
		}
		groups[i] = "(" + strings.Join(terms, " and ") + ")"
	}
	return strings.Join(groups, " or "), nil
}

// odataLiteral writes a key value for a $filter. Only text, whole numbers and GUIDs can be looked up.
func odataLiteral(value any, kind string) (string, error) {
	text := scalarText(value)
	switch kind {
	case "Edm.String":
		return "'" + strings.ReplaceAll(text, "'", "''") + "'", nil
	case "Edm.Byte", "Edm.SByte", "Edm.Int16", "Edm.Int32", "Edm.Int64":
		if n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
			return strconv.FormatInt(n, 10) + map[bool]string{true: "L"}[kind == "Edm.Int64"], nil
		}
	case "Edm.Guid":
		if guid := strings.Trim(strings.TrimSpace(text), "{}"); guidPattern.MatchString(guid) {
			return "guid'" + strings.ToLower(guid) + "'", nil
		}
	}
	return "", fmt.Errorf("%w: SAP cannot look records up by this field", core.ErrInvalidRequest)
}

// scalarText is a request value as text; a whole float such as 7 is "7".
func scalarText(value any) string {
	if f, ok := value.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	return fmt.Sprint(value)
}
