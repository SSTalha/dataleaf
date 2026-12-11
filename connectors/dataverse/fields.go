package dataverse

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	// maxDefaultFields keeps a sync's $select inside Dataverse's URL length limit.
	maxDefaultFields = 100
	valueSuffix      = "_value"
)

// Column types $select cannot return as a value of their own.
var unselectable = []string{"Virtual", "EntityName", "PartyList", "ManagedProperty", "CalendarRules"}

var (
	lookupKinds = []string{"Lookup", "Customer", "Owner"}
	choiceKinds = []string{"Picklist", "State", "Status", "Boolean"}
)

// fieldTypes maps a Dataverse column type onto Dataleaf's families. Identifiers
// and lookups stay text (compared as uuid) so existing ontologies do not change.
var fieldTypes = map[string]string{
	"Integer": core.TypeInteger, "BigInt": core.TypeInteger, "Picklist": core.TypeInteger,
	"State": core.TypeInteger, "Status": core.TypeInteger,
	"Boolean": core.TypeBoolean,
	"Decimal": core.TypeDecimal, "Double": core.TypeDecimal, "Money": core.TypeDecimal,
	"DateTime": core.TypeDateTime,
}

// fieldKeys are the fields one column gives: a lookup is read as _<name>_value;
// lookups and choices also carry a label.
func fieldKeys(a attribute) []string {
	name := a.LogicalName
	switch {
	case slices.Contains(lookupKinds, a.AttributeType):
		return []string{"_" + name + valueSuffix, "_" + name + valueSuffix + labelSuffix}
	case slices.Contains(choiceKinds, a.AttributeType):
		return []string{name, name + labelSuffix}
	}
	return []string{name}
}

// columnOf is the column a field reads: "_ownerid_value_label" is "ownerid".
func columnOf(field string) string {
	base := strings.TrimSuffix(field, labelSuffix)
	if strings.HasPrefix(base, "_") && strings.HasSuffix(base, valueSuffix) {
		return strings.TrimSuffix(strings.TrimPrefix(base, "_"), valueSuffix)
	}
	return base
}

// recommendedFields are selected by default: the curated list, or for any other
// table its id, name, owner, dates and custom columns.
func recommendedFields(e entity, meta tableMetadata) []string {
	if c, ok := curatedByTable[e.LogicalName]; ok {
		return slices.Clone(c.Fields)
	}
	attributes := meta.attributes()
	var chosen []string
	for _, name := range []string{meta.PrimaryIDAttribute, meta.PrimaryNameAttribute, "createdon", "modifiedon", "ownerid"} {
		if _, ok := attributes[name]; ok && !slices.Contains(chosen, name) {
			chosen = append(chosen, name)
		}
	}
	for _, a := range meta.Attributes {
		if a.IsCustomAttribute && a.IsValidForRead && !slices.Contains(chosen, a.LogicalName) {
			chosen = append(chosen, a.LogicalName)
		}
	}
	var fields []string
	for _, name := range chosen {
		fields = append(fields, fieldKeys(attributes[name])...)
	}
	return fields[:min(len(fields), maxDefaultFields)]
}

// allFields is the recommended fields followed by every other readable column.
func allFields(recommended []string, meta tableMetadata) []string {
	covered := map[string]bool{}
	for _, f := range recommended {
		covered[columnOf(f)] = true
	}
	fields := slices.Clone(recommended)
	for _, a := range meta.Attributes {
		if a.IsValidForRead && a.AttributeOf == "" && !slices.Contains(unselectable, a.AttributeType) && !covered[a.LogicalName] {
			fields = append(fields, fieldKeys(a)...)
		}
	}
	return fields
}

func fieldType(field string, a attribute) string {
	if strings.HasSuffix(field, labelSuffix) {
		return core.TypeText
	}
	if t, ok := fieldTypes[a.AttributeType]; ok {
		return t
	}
	return core.TypeText
}

// describeFields lists the table's fields. A field whose column the metadata no
// longer has is left out; refresh keeps such fields as attention items.
func describeFields(recommended []string, meta tableMetadata) []core.Field {
	attributes := meta.attributes()
	chosen := map[string]bool{}
	for _, f := range recommended {
		chosen[f] = true
	}
	var fields []core.Field
	for _, field := range allFields(recommended, meta) {
		a, ok := attributes[columnOf(field)]
		if !ok {
			continue
		}
		label := a.DisplayName.text()
		if label == "" {
			label = friendly(columnOf(field))
		}
		isLabel := strings.HasSuffix(field, labelSuffix)
		identifier := field == meta.PrimaryIDAttribute
		uuidKind := slices.Contains(lookupKinds, a.AttributeType) || a.AttributeType == "Uniqueidentifier"
		out := core.Field{
			Name: field, Label: label, Type: fieldType(field, a), Description: a.Description.text(),
			Identifier: identifier, Recommended: chosen[field],
		}
		if !isLabel && (identifier || uuidKind) {
			out.Comparison = "uuid"
		}
		fields = append(fields, out)
	}
	return fields
}

// revision changes when the field list or types change.
func revision(fields []core.Field) string {
	sum := sha256.New()
	for _, f := range fields {
		sum.Write([]byte(f.Name + ":" + f.Type + "\n"))
	}
	return hex.EncodeToString(sum.Sum(nil))
}
