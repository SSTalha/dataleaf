package sqlsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	defaultDescribed   = 200 // tables described when none are chosen
	recommendedTables  = 5
	maxDescribedTables = 1000
)

// typeFamilies maps the engines' type names onto dataleaf families; unknown types are "other".
var typeFamilies = map[string][]string{
	core.TypeInteger:  {"smallint", "integer", "int", "bigint", "tinyint", "smallserial", "serial", "bigserial"},
	core.TypeDecimal:  {"numeric", "decimal", "real", "double precision", "double", "smalldecimal", "float", "money", "smallmoney"},
	core.TypeBoolean:  {"boolean", "bit"},
	core.TypeDate:     {"date"},
	core.TypeDateTime: {"timestamp", "seconddate", "timestamp without time zone", "timestamp with time zone", "datetime", "datetime2", "smalldatetime", "datetimeoffset"},
	core.TypeTime:     {"time without time zone", "time with time zone", "time"},
	core.TypeText:     {"character varying", "character", "varchar", "char", "text", "nvarchar", "nchar", "ntext", "nclob", "clob", "alphanum", "shorttext"},
	core.TypeUUID:     {"uuid", "uniqueidentifier"},
}

var familyByType = func() map[string]string {
	index := map[string]string{}
	for family, names := range typeFamilies {
		for _, name := range names {
			index[name] = family
		}
	}
	return index
}()

func typeFamily(dataType string) string {
	if family, ok := familyByType[strings.ToLower(dataType)]; ok {
		return family
	}
	return core.TypeOther
}

// Describe lists every table and describes the requested ones in full, or the first
// 200 when none are requested.
func (r reader) Describe(ctx context.Context, req core.DescribeRequest) (core.Catalog, error) {
	if len(req.Resources) > maxDescribedTables {
		return core.Catalog{}, fmt.Errorf("%w: choose at most %d tables", core.ErrInvalidRequest, maxDescribedTables)
	}
	connection, closeAll, err := r.session(ctx, req.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	defer closeAll()
	// Column names are read for the chosen table names only; schemas are matched afterwards.
	data, err := r.loadCatalog(ctx, connection, tableNames(req.Resources))
	if err != nil {
		return core.Catalog{}, err
	}
	return buildCatalog(data, req.Resources), nil
}

func tableNames(resources []string) []string {
	var names []string
	for _, resource := range resources {
		if i := strings.LastIndexByte(resource, '.'); i > 0 && i < len(resource)-1 {
			names = append(names, resource[i+1:])
		}
	}
	return names
}

func buildCatalog(data catalogData, requested []string) core.Catalog {
	available := map[string]bool{}
	for _, table := range data.tables {
		available[table.String()] = true
	}
	var chosen []string
	for _, name := range requested {
		if available[name] && !slices.Contains(chosen, name) {
			chosen = append(chosen, name)
		}
	}
	var catalog core.Catalog
	if len(requested) == 0 {
		chosen = firstTables(data.tables)
		if len(data.tables) > defaultDescribed {
			catalog.Warnings = []string{"Showing the first 200 tables. Select others from the connection catalog."}
		}
	}
	catalog.Recommended = chosen[:min(recommendedTables, len(chosen))]
	for _, table := range data.tables {
		resource := core.Resource{Name: table.String()}
		if slices.Contains(chosen, resource.Name) {
			resource = describeTable(data, table)
		}
		catalog.Resources = append(catalog.Resources, resource)
	}
	return catalog
}

func firstTables(tables []tableKey) []string {
	var names []string
	for _, table := range tables[:min(defaultDescribed, len(tables))] {
		names = append(names, table.String())
	}
	sort.Strings(names)
	return names
}

func describeTable(data catalogData, table tableKey) core.Resource {
	resource := core.Resource{Name: table.String(), Described: true, Description: data.comments[[3]string{table.schema, table.name, ""}]}
	hash := sha256.New()
	for _, column := range data.columns[table] {
		family := typeFamily(column.dataType)
		field := core.Field{
			Name: column.name, Type: family,
			Description: data.comments[[3]string{table.schema, table.name, column.name}],
			Identifier:  data.primary[[3]string{table.schema, table.name, column.name}],
		}
		if family == core.TypeUUID {
			field.Comparison = "uuid"
		}
		resource.Fields = append(resource.Fields, field)
		fmt.Fprintf(hash, "%s\x00%s\n", column.name, family)
	}
	resource.Revision = hex.EncodeToString(hash.Sum(nil))
	resource.Sync = &core.Sync{Mode: core.SyncFull}
	for _, key := range data.uniqueKeys {
		if key.table == table {
			resource.UniqueKeys = append(resource.UniqueKeys, key.columns)
		}
	}
	for _, key := range data.foreignKeys {
		if key.table == table {
			resource.References = append(resource.References, core.Reference{
				Fields: key.columns, Target: key.target.String(), TargetFields: key.targetCols,
				TargetUnique: targetUnique(data.uniqueKeys, key),
			})
		}
	}
	return resource
}

// targetUnique reports whether the foreign key's target columns include a whole unique key,
// so each referencing row points at exactly one target row.
func targetUnique(uniqueKeys []constraint, foreign constraint) bool {
	for _, key := range uniqueKeys {
		if key.table != foreign.target {
			continue
		}
		covered := true
		for _, column := range key.columns {
			covered = covered && slices.Contains(foreign.targetCols, column)
		}
		if covered {
			return true
		}
	}
	return false
}
