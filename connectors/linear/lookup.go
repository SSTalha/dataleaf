package linear

import (
	"context"
	"fmt"
	"strings"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

const (
	idsPerQuery     = 100 // Linear's page size, so one query holds every match
	maxEvidenceRows = 3
)

// Lookup finds records by id: Linear filters every object by id and by little else.
func (r *reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	token, err := apiKey(request.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	if len(request.Keys) != 1 || request.Keys[0] != idField {
		return core.LookupResult{}, fmt.Errorf("%w: Linear can only check links to the id field", core.ErrInvalidRequest)
	}
	if !namePattern.MatchString(request.Resource) {
		return core.LookupResult{}, fmt.Errorf("%w: invalid Linear object", core.ErrInvalidRequest)
	}
	spec, err := r.describe(ctx, token, request.Resource)
	if err != nil {
		return core.LookupResult{}, err
	}
	names := append([]string{idField}, request.Fields...)
	for _, name := range names {
		if _, ok := spec.columns[name]; !ok {
			return core.LookupResult{}, fmt.Errorf("%w: linear object does not expose one or more selected fields", core.ErrInvalidRequest)
		}
	}
	if spec.args["filter"] == "" {
		return core.LookupResult{}, fmt.Errorf("%w: Linear cannot filter this object", core.ErrInvalidRequest)
	}
	result := core.LookupResult{Matches: make([]core.Match, len(request.Values))}
	for start := 0; start < len(request.Values); start += idsPerQuery {
		end := min(start+idsPerQuery, len(request.Values))
		if err := r.lookupBatch(ctx, token, request, spec, names, start, end, &result); err != nil {
			return core.LookupResult{}, err
		}
	}
	return result, nil
}

func (r *reader) lookupBatch(ctx context.Context, token string, request core.LookupRequest, spec object, names []string, start, end int, result *core.LookupResult) error {
	ids := make([]string, 0, end-start)
	for _, tuple := range request.Values[start:end] {
		ids = append(ids, fmt.Sprint(tuple[0]))
	}
	query := fmt.Sprintf("query($first: Int!, $filter: %s) { %s(first: $first, filter: $filter%s) { nodes { %s } pageInfo { hasNextPage endCursor } } }",
		spec.args["filter"], request.Resource, archived(spec), strings.Join(selectionsOf(spec, names), " "))
	vars := map[string]any{"first": len(ids), "filter": map[string]any{idField: map[string]any{"in": ids}}}
	var data map[string]connection
	if err := r.graphql(ctx, token, query, vars, maxPageBytes, &data); err != nil {
		return err
	}
	page := data[request.Resource]
	if page.Nodes == nil || page.Page == nil {
		return fmt.Errorf("linear returned an invalid record page")
	}
	byID := map[string][]map[string]any{}
	for _, row := range page.Nodes {
		spec.flatten(row)
		id := fmt.Sprint(row[idField])
		byID[id] = append(byID[id], crm.Project(row, names))
	}
	for i := start; i < end; i++ {
		rows := byID[ids[i-start]]
		result.Matches[i] = core.Match{Key: request.Values[i], Count: len(rows), Exact: !page.Page.More}
		if len(rows) == 1 && len(result.Rows) < maxEvidenceRows {
			result.Rows = append(result.Rows, rows[0])
		}
	}
	return nil
}

func archived(spec object) string {
	if spec.args["includeArchived"] != "" {
		return ", includeArchived: true"
	}
	return ""
}
