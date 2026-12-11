package sqlsource

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	lookupBatch     = 25 // key tuples per query
	lookupPage      = 26 // groups read per query; a full page means the batch may be undercounted
	maxEvidenceRows = 3
	evidenceNote    = "Record examples could not be read within source access or check limits."
)

// Lookup counts, per requested key tuple, the rows that match it. Values are always
// bound parameters; identifiers are quoted.
func (r reader) Lookup(ctx context.Context, req core.LookupRequest) (core.LookupResult, error) {
	table, err := r.quotedTable(req.Resource)
	if err != nil {
		return core.LookupResult{}, err
	}
	connection, closeAll, err := r.session(ctx, req.Credentials)
	if err != nil {
		return core.LookupResult{}, err
	}
	defer closeAll()
	result := core.LookupResult{Matches: make([]core.Match, 0, len(req.Values))}
	for start := 0; start < len(req.Values); start += lookupBatch {
		tuples := req.Values[start:min(start+lookupBatch, len(req.Values))]
		matches, err := r.countBatch(ctx, connection, table, req.Keys, tuples)
		if err != nil {
			return core.LookupResult{}, err
		}
		result.Matches = append(result.Matches, matches...)
		if len(result.Rows) < maxEvidenceRows && result.Note == "" && len(req.Fields) > 0 {
			rows, err := r.evidence(ctx, connection, table, req, matches, maxEvidenceRows-len(result.Rows))
			if err != nil {
				result.Note = evidenceNote
			}
			result.Rows = append(result.Rows, rows...)
		}
	}
	return result, nil
}

func (r reader) quotedTable(resource string) (string, error) {
	statement, err := r.selectStatement(resource, []string{"x"})
	if err != nil {
		return "", err
	}
	return statement[strings.Index(statement, " FROM ")+len(" FROM "):], nil
}

// limit is the engine's row cap: a TOP clause for SQL Server, a LIMIT suffix for PostgreSQL.
func (r reader) limit(n int) (top, tail string) {
	if r.postgres {
		return "", " LIMIT " + strconv.Itoa(n)
	}
	return "TOP (" + strconv.Itoa(n) + ") ", ""
}

func (r reader) quoteAll(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = r.quote(name)
	}
	return strings.Join(quoted, ", ")
}

// tupleFilter is `(k1 = $1 AND k2 = $2) OR ...` with the values as parameters.
func (r reader) tupleFilter(keys []string, tuples [][]any) (string, []any) {
	var clauses []string
	var args []any
	for _, tuple := range tuples {
		parts := make([]string, len(keys))
		for i, key := range keys {
			args = append(args, parameter(tuple[i]))
			parts[i] = r.quote(key) + " = " + r.placeholder(len(args))
		}
		clauses = append(clauses, "("+strings.Join(parts, " AND ")+")")
	}
	return strings.Join(clauses, " OR "), args
}

// parameter turns JSON numbers that are whole into integers so integer columns accept them.
func parameter(value any) any {
	if f, ok := value.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return int64(f)
	}
	return value
}

func hasNull(tuple []any) bool {
	for _, value := range tuple {
		if value == nil {
			return true
		}
	}
	return false
}

// countBatch returns one Match per tuple. Exact is false when the page was full, or when a
// returned group matched no requested value (a collation or format difference).
func (r reader) countBatch(ctx context.Context, connection *sql.Conn, table string, keys []string, tuples [][]any) ([]core.Match, error) {
	matches := make([]core.Match, len(tuples))
	var searchable [][]any
	for i, tuple := range tuples {
		matches[i] = core.Match{Key: tuple, Exact: true}
		if !hasNull(tuple) {
			searchable = append(searchable, tuple)
		}
	}
	if len(searchable) == 0 {
		return matches, nil
	}
	where, args := r.tupleFilter(keys, searchable)
	top, tail := r.limit(lookupPage)
	quoted := r.quoteAll(keys)
	query := fmt.Sprintf("SELECT %s%s, COUNT(*) FROM %s WHERE %s GROUP BY %s%s", top, quoted, table, where, quoted, tail)
	groups, err := r.readGroups(ctx, connection, query, args, len(keys))
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for i, tuple := range tuples {
		if !hasNull(tuple) {
			index[r.canonical(tuple)] = i
		}
	}
	unmatched := false
	for _, group := range groups {
		i, found := index[r.canonical(group.key)]
		if found {
			matches[i].Count = group.count
		}
		unmatched = unmatched || !found
	}
	for i := range matches {
		if len(groups) >= lookupPage || (unmatched && matches[i].Count == 0 && !hasNull(tuples[i])) {
			matches[i].Exact = false
		}
	}
	return matches, nil
}

type group struct {
	key   []any
	count int
}

func (r reader) readGroups(ctx context.Context, connection *sql.Conn, query string, args []any, width int) ([]group, error) {
	rows, done, err := r.query(ctx, connection, query, args...)
	if err != nil {
		return nil, err
	}
	defer done()
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil || len(types) != width+1 {
		return nil, errors.New("database response does not match the selected fields")
	}
	var groups []group
	for rows.Next() {
		values := make([]any, width+1)
		targets := make([]any, width+1)
		for i := range targets {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, safeError(ctx, "could not decode a database row")
		}
		for i := 0; i < width; i++ {
			if values[i], err = normalize(values[i], strings.ToUpper(types[i].DatabaseTypeName())); err != nil {
				return nil, err
			}
		}
		count, _ := values[width].(int64)
		groups = append(groups, group{key: values[:width], count: int(count)})
	}
	if rows.Err() != nil {
		return nil, safeError(ctx, "database read ended before completion")
	}
	return groups, nil
}

// canonical makes requested and returned key values comparable: whole numbers as integers,
// bytes as text, and (SQL Server, whose default collation ignores case) lower-cased text.
func (r reader) canonical(tuple []any) string {
	parts := make([]string, len(tuple))
	for i, value := range tuple {
		switch v := parameter(value).(type) {
		case []byte:
			parts[i] = string(v)
		case float64:
			parts[i] = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			parts[i] = fmt.Sprint(v)
		}
		if !r.postgres {
			parts[i] = strings.ToLower(parts[i])
		}
	}
	return strings.Join(parts, "\x00")
}

// evidence reads up to limit rows, with the key and evidence fields, of the tuples that matched once.
func (r reader) evidence(ctx context.Context, connection *sql.Conn, table string, req core.LookupRequest, matches []core.Match, limit int) ([]map[string]any, error) {
	var once [][]any
	for _, match := range matches {
		if match.Count == 1 {
			once = append(once, match.Key)
		}
	}
	if len(once) == 0 {
		return nil, nil
	}
	fields := uniqueNames(req.Keys, req.Fields)
	where, args := r.tupleFilter(req.Keys, once)
	top, tail := r.limit(limit)
	query := fmt.Sprintf("SELECT %s%s FROM %s WHERE %s%s", top, r.quoteAll(fields), table, where, tail)
	rows, done, err := r.query(ctx, connection, query, args...)
	if err != nil {
		return nil, err
	}
	defer done()
	defer rows.Close()
	return scanMaps(ctx, rows, fields)
}

func uniqueNames(lists ...[]string) []string {
	seen := map[string]bool{}
	var names []string
	for _, list := range lists {
		for _, name := range list {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

// scanMaps reads rows into maps keyed by field, normalising driver values like a read does.
func scanMaps(ctx context.Context, rows *sql.Rows, fields []string) ([]map[string]any, error) {
	types, err := rows.ColumnTypes()
	if err != nil || len(types) != len(fields) {
		return nil, errors.New("database response does not match the selected fields")
	}
	databaseTypes := make([]string, len(types))
	for i, kind := range types {
		databaseTypes[i] = strings.ToUpper(kind.DatabaseTypeName())
	}
	var out []map[string]any
	for rows.Next() {
		values := make([]any, len(fields))
		targets := make([]any, len(fields))
		for i := range targets {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, safeError(ctx, "could not decode a database row")
		}
		row, err := buildRow(fields, values, databaseTypes)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if rows.Err() != nil {
		return nil, safeError(ctx, "database read ended before completion")
	}
	return out, nil
}
