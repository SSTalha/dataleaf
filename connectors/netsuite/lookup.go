package netsuite

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/core"
)

const maxEvidence = 3

// Lookup finds records by id only: NetSuite has no cheap lookup by another
// field. Each id is read as a record; a record that is gone is simply not found.
func (r *reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	if err := request.Validate(); err != nil {
		return core.LookupResult{}, err
	}
	if len(request.Keys) != 1 || request.Keys[0] != keyField || !sourceName.MatchString(request.Resource) {
		return core.LookupResult{}, fmt.Errorf("%w: NetSuite records can only be looked up by their id", core.ErrInvalidRequest)
	}
	target, err := parseCredentials(request.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	rowFields := slices.Compact(append([]string{keyField}, request.Fields...))
	heads, _, err := sourceFields(rowFields)
	if err != nil {
		return core.LookupResult{}, err
	}
	ids, err := lookupIDs(request.Values)
	if err != nil {
		return core.LookupResult{}, err
	}
	var skipped skips
	var result core.LookupResult
	for start := 0; start < len(ids); start += recordBatchSize {
		batch := ids[start:min(start+recordBatchSize, len(ids))]
		records, err := r.records(ctx, target, request.Resource, batch, heads, &skipped)
		if err != nil {
			return core.LookupResult{}, err
		}
		for i, record := range records {
			result.Matches = append(result.Matches, core.Match{Key: request.Values[start+i], Count: boolInt(record != nil), Exact: true})
			if record != nil && len(result.Rows) < maxEvidence {
				result.Rows = append(result.Rows, enterprise.Project(record, rowFields, nil))
			}
		}
	}
	if skipped.rejected.Load() > 0 {
		// A record locked by a workflow answers 400 and may still exist: every not-found answer is a maybe.
		for i := range result.Matches {
			result.Matches[i].Exact = result.Matches[i].Count > 0
		}
		result.Note = "NetSuite refused to return some records; they may exist."
	}
	return result, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func lookupIDs(values [][]any) ([]string, error) {
	ids := make([]string, len(values))
	for i, tuple := range values {
		switch v := tuple[0].(type) {
		case string:
			ids[i] = v
		case json.Number:
			ids[i] = v.String()
		case float64:
			ids[i] = strconv.FormatFloat(v, 'f', -1, 64)
		}
		if ids[i] == "" || ids[i] == "." || ids[i] == ".." {
			return nil, fmt.Errorf("%w: invalid NetSuite record id", core.ErrInvalidRequest)
		}
	}
	return ids, nil
}
