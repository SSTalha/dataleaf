package sqlsource

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// systemSchemas are never offered. INFORMATION_SCHEMA is the same on both engines.
const (
	tablesQuery = `SELECT TABLE_SCHEMA, TABLE_NAME FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_TYPE = 'BASE TABLE' AND TABLE_SCHEMA NOT IN ('pg_catalog', 'information_schema', 'sys')
		ORDER BY TABLE_SCHEMA, TABLE_NAME`
	columnsQuery = `SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, DATA_TYPE FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_NAME IN (%s) ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION`
	primaryKeysQuery = `SELECT k.TABLE_SCHEMA, k.TABLE_NAME, k.COLUMN_NAME
		FROM INFORMATION_SCHEMA.TABLE_CONSTRAINTS c
		JOIN INFORMATION_SCHEMA.KEY_COLUMN_USAGE k
		  ON k.CONSTRAINT_SCHEMA = c.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		 AND k.TABLE_SCHEMA = c.TABLE_SCHEMA AND k.TABLE_NAME = c.TABLE_NAME
		WHERE c.CONSTRAINT_TYPE = 'PRIMARY KEY' AND k.TABLE_NAME IN (%s)`
)

// Engine catalog queries. Foreign keys return one row per column pair
// (name, schema, table, column, ref schema, ref table, ref column); unique keys one row
// per column (name, schema, table, column); comments (schema, table, column or null, text).
const (
	postgresForeignKeys = `
		SELECT c.conname, ns.nspname, t.relname, a.attname, rns.nspname, rt.relname, ra.attname
		FROM pg_constraint c
		JOIN pg_class t ON t.oid = c.conrelid
		JOIN pg_namespace ns ON ns.oid = t.relnamespace
		JOIN pg_class rt ON rt.oid = c.confrelid
		JOIN pg_namespace rns ON rns.oid = rt.relnamespace
		CROSS JOIN LATERAL unnest(c.conkey, c.confkey) WITH ORDINALITY AS k(attnum, ref_attnum, position)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		JOIN pg_attribute ra ON ra.attrelid = c.confrelid AND ra.attnum = k.ref_attnum
		WHERE c.contype = 'f' AND ns.nspname NOT LIKE 'pg\_%' AND ns.nspname <> 'information_schema'
		ORDER BY ns.nspname, t.relname, c.conname, k.position`
	// Deferrable constraints can be violated inside a transaction, so they prove nothing.
	postgresUniqueKeys = `
		SELECT c.conname, ns.nspname, t.relname, a.attname
		FROM pg_constraint c
		JOIN pg_class t ON t.oid = c.conrelid
		JOIN pg_namespace ns ON ns.oid = t.relnamespace
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS k(attnum, position)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		WHERE c.contype IN ('p', 'u') AND NOT c.condeferrable
		  AND ns.nspname NOT LIKE 'pg\_%' AND ns.nspname <> 'information_schema'
		ORDER BY ns.nspname, t.relname, c.conname, k.position`
	postgresComments = `
		SELECT ns.nspname, t.relname, a.attname, d.description
		FROM pg_description d
		JOIN pg_class t ON t.oid = d.objoid
		JOIN pg_namespace ns ON ns.oid = t.relnamespace
		LEFT JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.objsubid
		WHERE d.classoid = 'pg_class'::regclass AND t.relkind IN ('r', 'p')
		  AND ns.nspname NOT LIKE 'pg\_%' AND ns.nspname <> 'information_schema'`

	sqlServerForeignKeys = `
		SELECT fk.name, ps.name, pt.name, pc.name, rs.name, rt.name, rc.name
		FROM sys.foreign_key_columns fkc
		JOIN sys.foreign_keys fk ON fk.object_id = fkc.constraint_object_id
		JOIN sys.tables pt ON pt.object_id = fkc.parent_object_id
		JOIN sys.schemas ps ON ps.schema_id = pt.schema_id
		JOIN sys.columns pc ON pc.object_id = fkc.parent_object_id AND pc.column_id = fkc.parent_column_id
		JOIN sys.tables rt ON rt.object_id = fkc.referenced_object_id
		JOIN sys.schemas rs ON rs.schema_id = rt.schema_id
		JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
		ORDER BY ps.name, pt.name, fk.name, fkc.constraint_column_id`
	// Disabled or filtered backing indexes do not enforce uniqueness over every row.
	sqlServerUniqueKeys = `
		SELECT kc.name, s.name, t.name, c.name
		FROM sys.key_constraints kc
		JOIN sys.tables t ON t.object_id = kc.parent_object_id
		JOIN sys.schemas s ON s.schema_id = t.schema_id
		JOIN sys.indexes i ON i.object_id = kc.parent_object_id AND i.index_id = kc.unique_index_id
		JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id AND ic.is_included_column = 0
		JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
		WHERE kc.type IN ('PK', 'UQ') AND i.is_disabled = 0 AND i.has_filter = 0
		ORDER BY s.name, t.name, kc.name, ic.key_ordinal`
	sqlServerComments = `
		SELECT s.name, t.name, c.name, CAST(ep.value AS nvarchar(4000))
		FROM sys.extended_properties ep
		JOIN sys.tables t ON t.object_id = ep.major_id
		JOIN sys.schemas s ON s.schema_id = t.schema_id
		LEFT JOIN sys.columns c ON c.object_id = t.object_id AND c.column_id = ep.minor_id
		WHERE ep.class = 1 AND ep.name = 'MS_Description'`
)

// maxCatalogRows bounds every catalog query, so a hostile or huge database cannot exhaust memory.
const maxCatalogRows = 2_000_000

// catalogStep is one catalog query and what to do with each of its rows.
type catalogStep struct {
	query string
	width int
	args  []any
	add   func([]string)
}

type tableKey struct{ schema, name string }

func (k tableKey) String() string { return k.schema + "." + k.name }

type columnRow struct{ name, dataType string }

// constraint is a foreign or unique key: its columns in order and, for foreign keys, the target.
type constraint struct {
	table      tableKey
	name       string
	columns    []string
	target     tableKey
	targetCols []string
}

// catalogData is everything the catalog queries return.
type catalogData struct {
	tables      []tableKey
	columns     map[tableKey][]columnRow
	primary     map[[3]string]bool
	comments    map[[3]string]string // column is "" for a table comment
	foreignKeys []constraint
	uniqueKeys  []constraint
}

func (r reader) placeholders(count int) string {
	marks := make([]string, count)
	for i := range marks {
		marks[i] = r.placeholder(i + 1)
	}
	return strings.Join(marks, ", ")
}

func (r reader) placeholder(n int) string {
	if r.postgres {
		return "$" + strconv.Itoa(n)
	}
	return "@p" + strconv.Itoa(n)
}

// scanRows runs a catalog query and hands each row's text columns to add.
func scanRows(ctx context.Context, connection *sql.Conn, query string, width int, args []any, add func([]string)) error {
	rows, err := connection.QueryContext(ctx, query, args...)
	if err != nil {
		return safeError(ctx, "could not read the database catalog")
	}
	defer rows.Close()
	cells := make([]sql.NullString, width)
	targets := make([]any, width)
	for i := range targets {
		targets[i] = &cells[i]
	}
	for count := 0; rows.Next(); count++ {
		if count >= maxCatalogRows {
			return safeError(ctx, "the database catalog is too large")
		}
		if err := rows.Scan(targets...); err != nil {
			return safeError(ctx, "could not decode the database catalog")
		}
		values := make([]string, width)
		for i, cell := range cells {
			values[i] = cell.String
		}
		add(values)
	}
	if rows.Err() != nil {
		return safeError(ctx, "could not read the database catalog")
	}
	return nil
}

// loadCatalog reads every table and its keys, and the columns of the chosen table names only.
func (r reader) loadCatalog(ctx context.Context, connection *sql.Conn, chosen []string) (catalogData, error) {
	data := catalogData{columns: map[tableKey][]columnRow{}, primary: map[[3]string]bool{}, comments: map[[3]string]string{}}
	foreign, unique, comments := postgresForeignKeys, postgresUniqueKeys, postgresComments
	if !r.postgres {
		foreign, unique, comments = sqlServerForeignKeys, sqlServerUniqueKeys, sqlServerComments
	}
	steps := []catalogStep{
		{tablesQuery, 2, nil, func(v []string) { data.tables = append(data.tables, tableKey{v[0], v[1]}) }},
		{comments, 4, nil, func(v []string) { data.comments[[3]string{v[0], v[1], v[2]}] = v[3] }},
		{foreign, 7, nil, func(v []string) { data.foreignKeys = addForeign(data.foreignKeys, v) }},
		{unique, 4, nil, func(v []string) { data.uniqueKeys = addUnique(data.uniqueKeys, v) }},
	}
	if len(chosen) > 0 {
		args := make([]any, len(chosen))
		for i, name := range chosen {
			args[i] = name
		}
		marks := r.placeholders(len(chosen))
		steps = append(steps,
			catalogStep{strings.Replace(columnsQuery, "%s", marks, 1), 4, args, func(v []string) {
				key := tableKey{v[0], v[1]}
				data.columns[key] = append(data.columns[key], columnRow{v[2], v[3]})
			}},
			catalogStep{strings.Replace(primaryKeysQuery, "%s", marks, 1), 3, args, func(v []string) { data.primary[[3]string{v[0], v[1], v[2]}] = true }},
		)
	}
	for _, step := range steps {
		if err := scanRows(ctx, connection, step.query, step.width, step.args, step.add); err != nil {
			return data, err
		}
	}
	return data, nil
}

// addForeign appends a column pair to the last foreign key when it continues it.
func addForeign(keys []constraint, v []string) []constraint {
	table, target := tableKey{v[1], v[2]}, tableKey{v[4], v[5]}
	if n := len(keys); n > 0 && keys[n-1].table == table && keys[n-1].name == v[0] {
		keys[n-1].columns = append(keys[n-1].columns, v[3])
		keys[n-1].targetCols = append(keys[n-1].targetCols, v[6])
		return keys
	}
	return append(keys, constraint{table: table, name: v[0], columns: []string{v[3]}, target: target, targetCols: []string{v[6]}})
}

func addUnique(keys []constraint, v []string) []constraint {
	table := tableKey{v[1], v[2]}
	if n := len(keys); n > 0 && keys[n-1].table == table && keys[n-1].name == v[0] {
		keys[n-1].columns = append(keys[n-1].columns, v[3])
		return keys
	}
	return append(keys, constraint{table: table, name: v[0], columns: []string{v[3]}})
}
