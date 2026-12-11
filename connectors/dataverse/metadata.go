package dataverse

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	listSelect = "LogicalName,DisplayName,Description,EntitySetName,PrimaryIdAttribute,PrimaryNameAttribute," +
		"IsPrivate,IsIntersect,IsCustomEntity,IsValidForAdvancedFind,ChangeTrackingEnabled"
	tableSelect = "LogicalName,DisplayName,Description,PrimaryIdAttribute,PrimaryNameAttribute,MetadataId"
	tableExpand = "Attributes($select=LogicalName,DisplayName,Description,AttributeType,IsValidForRead,AttributeOf,IsCustomAttribute)," +
		"ManyToOneRelationships($select=ReferencingAttribute,ReferencedEntity,ReferencedAttribute)"
	englishLanguage = "1033"
)

// labelText is a Dataverse localized label.
type labelText struct {
	UserLocalizedLabel *struct{ Label string }
	LocalizedLabels    []struct{ Label string }
}

func (l *labelText) text() string {
	switch {
	case l == nil:
		return ""
	case l.UserLocalizedLabel != nil && l.UserLocalizedLabel.Label != "":
		return l.UserLocalizedLabel.Label
	case len(l.LocalizedLabels) > 0:
		return l.LocalizedLabels[0].Label
	}
	return ""
}

// flag is a boolean, or a managed property that wraps one as {"Value": ...}.
type flag bool

func (f *flag) UnmarshalJSON(data []byte) error {
	var plain bool
	if err := json.Unmarshal(data, &plain); err == nil {
		*f = flag(plain)
		return nil
	}
	var wrapped struct{ Value bool }
	if err := json.Unmarshal(data, &wrapped); err != nil {
		return err
	}
	*f = flag(wrapped.Value)
	return nil
}

// entity is one row of the environment's table list.
type entity struct {
	LogicalName            string
	EntitySetName          string
	PrimaryIDAttribute     string `json:"PrimaryIdAttribute"`
	PrimaryNameAttribute   string
	DisplayName            *labelText
	Description            *labelText
	IsPrivate              flag
	IsIntersect            flag
	IsValidForAdvancedFind flag
	ChangeTrackingEnabled  *bool
}

type attribute struct {
	LogicalName       string
	AttributeType     string
	AttributeOf       string
	DisplayName       *labelText
	Description       *labelText
	IsValidForRead    bool
	IsCustomAttribute bool
}

type relationship struct {
	ReferencingAttribute string
	ReferencedEntity     string
	ReferencedAttribute  string
}

type lookupAttribute struct {
	LogicalName string
	Targets     []string
}

// tableMetadata is a chosen table's columns and declared links.
type tableMetadata struct {
	PrimaryIDAttribute   string `json:"PrimaryIdAttribute"`
	PrimaryNameAttribute string
	DisplayName          *labelText
	Description          *labelText
	Attributes           []attribute
	Relationships        []relationship    `json:"ManyToOneRelationships"`
	Lookups              []lookupAttribute `json:"-"`
}

func (r *reader) getJSON(ctx context.Context, t target, path string, query url.Values, destination any) error {
	data, err := r.get(ctx, t, t.origin()+apiPath+path+"?"+query.Encode(), "")
	if err != nil {
		return err
	}
	return upstream.Decode(data, destination)
}

// listTables returns every table in the environment, in the order Dataverse gives them.
func (r *reader) listTables(ctx context.Context, t target) ([]entity, error) {
	query := url.Values{
		"$select":        {listSelect},
		"LabelLanguages": {englishLanguage},
		// Dataverse leaves out private and intersect tables itself, which is faster than sending them.
		"$filter": {"IsPrivate eq false and IsIntersect eq false"},
	}
	var body struct{ Value []entity }
	if err := r.getJSON(ctx, t, "EntityDefinitions", query, &body); err != nil {
		return nil, err
	}
	if body.Value == nil {
		return nil, errors.New("dataverse returned an invalid table list")
	}
	tables := body.Value[:0]
	for _, table := range body.Value {
		if entityName.MatchString(table.LogicalName) {
			tables = append(tables, table)
		}
	}
	return tables, nil
}

// readMetadata reads one table's columns, links and lookup targets.
func (r *reader) readMetadata(ctx context.Context, t target, logical string) (tableMetadata, error) {
	if !entityName.MatchString(logical) {
		return tableMetadata{}, errors.New("invalid table metadata name")
	}
	path := "EntityDefinitions(LogicalName='" + logical + "')"
	var meta tableMetadata
	query := url.Values{"$select": {tableSelect}, "$expand": {tableExpand}, "LabelLanguages": {englishLanguage}}
	if err := r.getJSON(ctx, t, path, query, &meta); err != nil {
		return tableMetadata{}, err
	}
	var lookups struct{ Value []lookupAttribute }
	query = url.Values{"$select": {"LogicalName,Targets"}}
	if err := r.getJSON(ctx, t, path+"/Attributes/Microsoft.Dynamics.CRM.LookupAttributeMetadata", query, &lookups); err != nil {
		return tableMetadata{}, err
	}
	if len(meta.Attributes) == 0 || meta.PrimaryIDAttribute == "" || lookups.Value == nil {
		return tableMetadata{}, errors.New("dataverse returned incomplete table metadata")
	}
	meta.Lookups = lookups.Value
	return meta, nil
}

func (m tableMetadata) attributes() map[string]attribute {
	byName := make(map[string]attribute, len(m.Attributes))
	for _, a := range m.Attributes {
		byName[a.LogicalName] = a
	}
	return byName
}

// friendly turns a logical name into readable words: "new_invoiceLine" is "New invoice line".
func friendly(name string) string {
	var words strings.Builder
	for i, c := range name {
		switch {
		case c == '_':
			words.WriteByte(' ')
		case i > 0 && c >= 'A' && c <= 'Z' && name[i-1] >= 'a' && name[i-1] <= 'z':
			words.WriteByte(' ')
			words.WriteRune(c)
		default:
			words.WriteRune(c)
		}
	}
	text := strings.TrimSpace(words.String())
	if text == "" {
		return ""
	}
	return strings.ToUpper(text[:1]) + strings.ToLower(text[1:])
}
