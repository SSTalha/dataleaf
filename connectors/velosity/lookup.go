package velosity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	sampleRows       = 500 // rows a listing-based lookup may look through
	maxEvidence      = 3
	ordersPageParam  = "?RecordsPerPage=500"
	salesOrders      = "list_sales_orders"
	invoices         = "list_invoices"
	lookupLimitNote  = "The check reached its time limit after looking up %d of %d records."
	listingLookupMsg = "Matched against the first %d visible records only."
)

// byID is how Velosity fetches one record of a list by its identifier: the ID goes into the path.
type byID struct{ path, field, placeholder string }

var fetchByID = map[string]byID{
	"list_customers":    {"/v1/customers/{CustomerID}", "customerID", "{CustomerID}"},
	"list_quotes":       {"/v1/salesquotes/{SalesQuoteID}", "salesQuoteID", "{SalesQuoteID}"},
	"list_products":     {"/v1/products/{ProductID}", "productID", "{ProductID}"},
	"list_sales_orders": {"/v1/salesorders/{SalesOrderID}", "salesOrderID", "{SalesOrderID}"},
}

// Lookup finds records by key. A record that Velosity can fetch by its identifier is fetched one request per key;
// anything else is matched against the first page of the listing, and is exact only when that page held everything.
func (r reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	op, ok := operations[request.Resource]
	if !ok {
		return core.LookupResult{}, fmt.Errorf("%w: choose a supported Velosity collection", core.ErrInvalidRequest)
	}
	key, err := apiKey(request.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	s := newSession(r.client, key)
	if fetch, ok := fetchByID[request.Resource]; ok && len(request.Keys) == 1 && request.Keys[0] == fetch.field {
		return lookupByID(ctx, s, fetch, request)
	}
	return lookupInListing(ctx, s, op, request)
}

func lookupByID(ctx context.Context, s *session, fetch byID, request core.LookupRequest) (core.LookupResult, error) {
	var result core.LookupResult
	for i, tuple := range request.Values {
		match := core.Match{Key: tuple}
		if ctx.Err() != nil { // keep what was looked up; the rest stays unchecked
			result.Matches = append(result.Matches, match)
			result.Note = fmt.Sprintf(lookupLimitNote, i, len(request.Values))
			continue
		}
		row, exact, err := fetchOne(ctx, s, fetch, fmt.Sprint(tuple[0]))
		if err != nil {
			return core.LookupResult{}, err
		}
		match.Exact = exact
		if row != nil && sameValue(row[fetch.field], tuple[0]) { // the response must prove the key, not just be a record
			match.Count = 1
			addEvidence(&result, row, request)
		}
		result.Matches = append(result.Matches, match)
	}
	return result, nil
}

// fetchOne reads one record by ID. A missing record is a definite answer (exact, none); a skipped ID is not.
func fetchOne(ctx context.Context, s *session, fetch byID, id string) (map[string]any, bool, error) {
	if id == "." || id == ".." || id == "" {
		return nil, false, nil
	}
	path := strings.ReplaceAll(fetch.path, fetch.placeholder, url.PathEscape(id))
	data, err := s.get(ctx, operation{method: http.MethodGet}, path)
	var status *upstream.StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(strings.TrimSpace(string(data))) == 0 { // Velosity answers an unknown ID with an empty reply
		return nil, true, nil
	}
	rows, err := decodeRows(shapeRecord, data)
	if err != nil {
		return nil, false, err
	}
	return rows[0], true, nil
}

func lookupInListing(ctx context.Context, s *session, op operation, request core.LookupRequest) (core.LookupResult, error) {
	path := strings.ReplaceAll(op.path, "{page}", "1")
	if request.Resource == salesOrders {
		path += ordersPageParam
	}
	data, err := s.get(ctx, op, path)
	if err != nil {
		return core.LookupResult{}, err
	}
	rows, err := decodeRows(op.shape, data)
	if err != nil {
		return core.LookupResult{}, err
	}
	complete := op.shape != shapePage && request.Resource != invoices && len(rows) <= sampleRows
	counts := map[string]int{}
	var result core.LookupResult
	for _, row := range rows[:min(len(rows), sampleRows)] {
		counts[tupleKey(row, request.Keys)]++
	}
	for _, tuple := range request.Values {
		count := counts[tupleKey(valuesAsRow(request.Keys, tuple), request.Keys)]
		result.Matches = append(result.Matches, core.Match{Key: tuple, Count: count, Exact: complete})
	}
	for _, row := range rows[:min(len(rows), sampleRows)] {
		if counts[tupleKey(row, request.Keys)] == 1 && matchesAny(result.Matches, row, request.Keys) {
			addEvidence(&result, row, request)
		}
	}
	if !complete {
		result.Note = fmt.Sprintf(listingLookupMsg, sampleRows)
	}
	return result, nil
}

func valuesAsRow(keys []string, tuple []any) map[string]any {
	row := make(map[string]any, len(keys))
	for i, key := range keys {
		row[key] = tuple[i]
	}
	return row
}

func matchesAny(matches []core.Match, row map[string]any, keys []string) bool {
	want := tupleKey(row, keys)
	for _, m := range matches {
		if tupleKey(valuesAsRow(keys, m.Key), keys) == want {
			return true
		}
	}
	return false
}

// tupleKey is a comparable form of a row's key values.
func tupleKey(row map[string]any, keys []string) string {
	parts := make([]string, len(keys))
	for i, key := range keys {
		parts[i] = normalize(row[key])
	}
	return strings.Join(parts, "\x00")
}

func normalize(value any) string {
	if value == nil {
		return "\x01"
	}
	return strings.ToLower(strings.TrimSpace(fmt.Sprint(value)))
}

func sameValue(a, b any) bool { return normalize(a) == normalize(b) }

// addEvidence keeps the requested fields of up to maxEvidence matched records.
func addEvidence(result *core.LookupResult, row map[string]any, request core.LookupRequest) {
	if len(result.Rows) >= maxEvidence {
		return
	}
	evidence := make(map[string]any, len(request.Keys)+len(request.Fields))
	for _, name := range append(append([]string{}, request.Keys...), request.Fields...) {
		evidence[name] = row[name]
	}
	result.Rows = append(result.Rows, evidence)
}
