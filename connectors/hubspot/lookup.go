package hubspot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

const (
	filterGroupsPerSearch = 5 // HubSpot allows five filter groups per search
	lookupPageSize        = 200
	maxEvidenceRows       = 3
	maxLookupBytes        = 2_000_000
)

// Lookup finds records by key values with bounded searches. Exact is false for
// the tuples of a search whose result had more pages than the one read.
func (r *reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	token := strings.TrimSpace(request.Credentials["access_token"])
	if !crm.ValidToken(token) {
		return core.LookupResult{}, fmt.Errorf("%w: a valid HubSpot private app token is required", core.ErrInvalidRequest)
	}
	if !namePattern.MatchString(request.Resource) {
		return core.LookupResult{}, fmt.Errorf("%w: invalid HubSpot object", core.ErrInvalidRequest)
	}
	names := append(append([]string{}, request.Keys...), request.Fields...)
	for _, name := range names {
		if !namePattern.MatchString(name) {
			return core.LookupResult{}, fmt.Errorf("%w: invalid HubSpot property", core.ErrInvalidRequest)
		}
	}
	s, err := r.schema(ctx, token, request.Resource)
	if err != nil {
		return core.LookupResult{}, err
	}
	result := core.LookupResult{Matches: make([]core.Match, len(request.Values))}
	for start := 0; start < len(request.Values); start += filterGroupsPerSearch {
		end := min(start+filterGroupsPerSearch, len(request.Values))
		if err := r.lookupBatch(ctx, token, request, s, names, start, end, &result); err != nil {
			return core.LookupResult{}, err
		}
	}
	return result, nil
}

func (r *reader) lookupBatch(ctx context.Context, token string, request core.LookupRequest, s schema, names []string, start, end int, result *core.LookupResult) error {
	groups := make([]map[string]any, 0, end-start)
	for _, tuple := range request.Values[start:end] {
		filters := make([]map[string]string, len(tuple))
		for i, value := range tuple {
			filters[i] = map[string]string{"propertyName": request.Keys[i], "operator": "EQ", "value": text(value)}
		}
		groups = append(groups, map[string]any{"filters": filters})
	}
	body, err := json.Marshal(map[string]any{"filterGroups": groups, "limit": lookupPageSize, "properties": names})
	if err != nil {
		return err
	}
	header := crm.Bearer(token)
	header.Set("Content-Type", "application/json")
	var page recordsPage
	path := base + "/crm/v3/objects/" + request.Resource + "/search"
	if err := crm.JSON(ctx, r.client, http.MethodPost, path, header, body, maxLookupBytes, &page); err != nil {
		return err
	}
	if err := page.each(func(record) error { return nil }); err != nil {
		return err
	}
	more := page.Paging.Next.After != nil
	for i := start; i < end; i++ {
		result.Matches[i] = core.Match{Key: request.Values[i], Exact: !more}
	}
	first := map[int]map[string]any{}
	for _, row := range page.Results {
		converted := s.convert(row.Properties, names)
		i := matching(request, start, end, converted)
		if i < 0 {
			continue
		}
		if result.Matches[i].Count++; result.Matches[i].Count == 1 {
			first[i] = converted
		}
	}
	for i := start; i < end; i++ { // evidence only for tuples that matched exactly once
		if row, ok := first[i]; ok && result.Matches[i].Count == 1 && len(result.Rows) < maxEvidenceRows {
			result.Rows = append(result.Rows, row)
		}
	}
	return nil
}

// matching is the index of the requested tuple a row belongs to, or -1.
func matching(request core.LookupRequest, start, end int, row map[string]any) int {
	for i := start; i < end; i++ {
		equal := true
		for k, name := range request.Keys {
			equal = equal && canon(row[name]) == canon(request.Values[i][k])
		}
		if equal {
			return i
		}
	}
	return -1
}

// text is how a requested value is sent to HubSpot, which takes strings only.
func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

// canon compares values the way HubSpot filters do: text ignoring case and
// surrounding space, numbers by value.
func canon(value any) string {
	s := strings.TrimSpace(text(value))
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return strconv.FormatFloat(n, 'g', -1, 64)
	}
	return strings.ToLower(s)
}
