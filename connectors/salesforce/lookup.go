package salesforce

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

const (
	lookupBatch     = 20  // tuples per query
	lookupRows      = 501 // rows read per query; a full page may hide more matches
	maxEvidenceRows = 3
	maxLookupBytes  = 2_000_000
	shortIDLength   = 15 // Salesforce accepts 15-character Ids and answers with the 18-character form
)

// Lookup finds records by key values with bounded SOQL. Values are escaped as
// literals and names must match namePattern, so nothing is interpolated raw.
func (r *reader) Lookup(ctx context.Context, request core.LookupRequest) (core.LookupResult, error) {
	s, err := r.session(request.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	names := uniqueNames(request.Keys, request.Fields)
	for _, name := range append([]string{request.Resource}, names...) {
		if !namePattern.MatchString(name) {
			return core.LookupResult{}, fmt.Errorf("%w: invalid Salesforce object or field name", core.ErrInvalidRequest)
		}
	}
	result := core.LookupResult{Matches: make([]core.Match, len(request.Values))}
	for start := 0; start < len(request.Values); start += lookupBatch {
		end := min(start+lookupBatch, len(request.Values))
		if err := s.lookupBatch(ctx, request, names, start, end, &result); err != nil {
			return core.LookupResult{}, err
		}
	}
	return result, nil
}

func uniqueNames(groups ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, group := range groups {
		for _, name := range group {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func (s *session) lookupBatch(ctx context.Context, request core.LookupRequest, names []string, start, end int, result *core.LookupResult) error {
	clauses := make([]string, 0, end-start)
	for _, tuple := range request.Values[start:end] {
		terms := make([]string, len(tuple))
		for i, value := range tuple {
			literal, err := soqlLiteral(value)
			if err != nil {
				return err
			}
			terms[i] = request.Keys[i] + " = " + literal
		}
		clauses = append(clauses, "("+strings.Join(terms, " AND ")+")")
	}
	query := selectRows(request.Resource, names) + " WHERE " + strings.Join(clauses, " OR ") + " LIMIT " + strconv.Itoa(lookupRows)
	var page struct {
		Rows []map[string]any `json:"records"`
		Done *bool            `json:"done"`
	}
	if err := s.get(ctx, apiPath+"/query?"+url.Values{"q": {query}}.Encode(), maxLookupBytes, &page); err != nil {
		return err
	}
	if page.Rows == nil {
		return fmt.Errorf("Salesforce returned an invalid record response")
	}
	exact := len(page.Rows) < lookupRows && (page.Done == nil || *page.Done)
	first := map[int]map[string]any{}
	for i := start; i < end; i++ {
		result.Matches[i] = core.Match{Key: request.Values[i], Exact: exact}
	}
	for _, row := range page.Rows {
		i := matching(request, start, end, row)
		if i < 0 {
			continue
		}
		if result.Matches[i].Count++; result.Matches[i].Count == 1 {
			first[i] = crm.Project(row, names)
		}
	}
	for i := start; i < end; i++ { // evidence only for tuples that matched exactly once
		if row, ok := first[i]; ok && result.Matches[i].Count == 1 && len(result.Rows) < maxEvidenceRows {
			result.Rows = append(result.Rows, row)
		}
	}
	return nil
}

func matching(request core.LookupRequest, start, end int, row map[string]any) int {
	for i := start; i < end; i++ {
		equal := true
		for k, name := range request.Keys {
			equal = equal && sameValue(row[name], request.Values[i][k])
		}
		if equal {
			return i
		}
	}
	return -1
}

// soqlLiteral writes a value as a SOQL literal: text is quoted and escaped.
func soqlLiteral(value any) (string, error) {
	switch v := value.(type) {
	case nil:
		return "null", nil
	case bool:
		return strconv.FormatBool(v), nil
	case json.Number:
		return numberLiteral(v.String())
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fmt.Errorf("%w: invalid numeric key", core.ErrInvalidRequest)
		}
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case int, int64:
		return fmt.Sprint(v), nil
	}
	return quote(fmt.Sprint(value)), nil
}

func numberLiteral(text string) (string, error) {
	if _, err := strconv.ParseFloat(text, 64); err != nil {
		return "", fmt.Errorf("%w: invalid numeric key", core.ErrInvalidRequest)
	}
	return text, nil
}

var soqlEscapes = strings.NewReplacer(
	`\`, `\\`, `'`, `\'`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "\b", `\b`, "\f", `\f`,
)

func quote(text string) string { return "'" + soqlEscapes.Replace(text) + "'" }

// sameValue compares a returned value with a requested key. Text matches ignoring
// case, as SOQL does; a 15-character Id matches its 18-character form.
func sameValue(got, want any) bool {
	a, b := text(got), text(want)
	if a == b || strings.EqualFold(a, b) {
		return true
	}
	if x, err := strconv.ParseFloat(a, 64); err == nil {
		y, err := strconv.ParseFloat(b, 64)
		return err == nil && x == y
	}
	return len(a) == 18 && len(b) == shortIDLength && a[:shortIDLength] == b ||
		len(b) == 18 && len(a) == shortIDLength && b[:shortIDLength] == a
}

func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprint(value)
}
