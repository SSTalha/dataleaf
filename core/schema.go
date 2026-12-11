package core

import (
	"context"
	"fmt"
	"strings"
)

// Value types a Field can report. Connectors map their source types onto these.
const (
	TypeText     = "text"
	TypeInteger  = "integer"
	TypeDecimal  = "decimal"
	TypeBoolean  = "boolean"
	TypeDate     = "date"
	TypeDateTime = "datetime"
	TypeTime     = "time"
	TypeUUID     = "uuid"
	TypeJSON     = "json"
	TypeOther    = "other"
)

// Sync modes a resource can be read in.
const (
	SyncFull       = "full"        // every read returns the whole resource
	SyncWatermark  = "watermark"   // changes since a last-modified checkpoint
	SyncChangeFeed = "change_feed" // the source's own change tracking
)

// Lookup limits.
const (
	MaxLookupKeys   = 200
	MaxLookupFields = 16
	MaxLimit        = 10_000
)

// Describer lists the resources and fields a source exposes.
type Describer interface {
	Describe(ctx context.Context, request DescribeRequest) (Catalog, error)
}

// Tester checks that credentials work and the source is reachable.
type Tester interface {
	Test(ctx context.Context, credentials map[string]string) error
}

// Looker finds records by key values without reading whole resources.
type Looker interface {
	Lookup(ctx context.Context, request LookupRequest) (LookupResult, error)
}

// DescribeRequest asks for a source's catalog. Resources names the resources to
// describe in full; when empty the connector describes its recommended starting set.
// Every resource is still listed, so a caller can offer the rest.
type DescribeRequest struct {
	Credentials map[string]string `json:"credentials"`
	Resources   []string          `json:"resources,omitempty"`
	Options     map[string]string `json:"options,omitempty"`
}

// Catalog is what a source offers. Resources that were not described have no Fields.
type Catalog struct {
	Resources   []Resource `json:"resources"`
	Recommended []string   `json:"recommended,omitempty"`
	Warnings    []string   `json:"warnings,omitempty"`
}

// Resource is a table, object, collection or entity set.
type Resource struct {
	Name        string      `json:"name"`
	Label       string      `json:"label,omitempty"`
	Description string      `json:"description,omitempty"`
	Notice      string      `json:"notice,omitempty"` // something to tell a user before syncing, e.g. "copied in full each run"
	Group       bool        `json:"group,omitempty"`  // a group of resources (such as an OData service) that is described on demand
	Described   bool        `json:"described"`
	Fields      []Field     `json:"fields,omitempty"`
	UniqueKeys  [][]string  `json:"unique_keys,omitempty"`
	References  []Reference `json:"references,omitempty"`
	Sync        *Sync       `json:"sync,omitempty"`
	Revision    string      `json:"revision,omitempty"` // changes when the field list or types change
}

// Field is one column or property.
type Field struct {
	Name        string `json:"name"`
	Label       string `json:"label,omitempty"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Identifier  bool   `json:"identifier,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
	Comparison  string `json:"comparison,omitempty"` // "uuid" when identifiers compare case-insensitively
}

// Reference is a relationship the source itself declares, such as a foreign key.
type Reference struct {
	Name         string   `json:"name,omitempty"`
	Fields       []string `json:"fields"`
	Target       string   `json:"target"`
	TargetFields []string `json:"target_fields"`
	TargetUnique bool     `json:"target_unique,omitempty"`
}

// Sync describes how a resource can be read repeatedly.
type Sync struct {
	Mode            string `json:"mode"`
	Key             string `json:"key,omitempty"`    // the field that identifies a record when Mode tracks changes
	Scope           string `json:"scope,omitempty"`  // what the read covers, for display and checkpoint scoping
	Format          string `json:"format,omitempty"` // the checkpoint format a tracking read produces
	ExplicitDeletes bool   `json:"explicit_deletes,omitempty"`
}

// LookupRequest finds records whose Keys fields equal each tuple in Values.
// Fields are extra fields returned for matched records as evidence.
type LookupRequest struct {
	Credentials map[string]string `json:"credentials"`
	Resource    string            `json:"resource"`
	Keys        []string          `json:"keys"`
	Values      [][]any           `json:"values"`
	Fields      []string          `json:"fields,omitempty"`
	Options     map[string]string `json:"options,omitempty"`
}

// LookupResult reports one Match per requested tuple. Count is capped by the
// source page size; Exact is false when it may be an undercount. Rows holds at
// most three records for tuples that matched exactly once.
type LookupResult struct {
	Matches []Match          `json:"matches"`
	Rows    []map[string]any `json:"rows,omitempty"`
	Note    string           `json:"note,omitempty"`
}

// Match is the outcome for one requested tuple.
type Match struct {
	Key   []any `json:"key"`
	Count int   `json:"count"`
	Exact bool  `json:"exact"`
}

// Validate checks the lookup shape before a connector builds a query.
func (r *LookupRequest) Validate() error {
	if strings.TrimSpace(r.Resource) == "" || len(r.Resource) > 1024 {
		return fmt.Errorf("%w: enter a resource", ErrInvalidRequest)
	}
	if n := len(r.Keys); n == 0 || n > 16 {
		return fmt.Errorf("%w: select between 1 and 16 key fields", ErrInvalidRequest)
	}
	if len(r.Values) == 0 || len(r.Values) > MaxLookupKeys {
		return fmt.Errorf("%w: look up between 1 and %d keys", ErrInvalidRequest, MaxLookupKeys)
	}
	if len(r.Fields) > MaxLookupFields {
		return fmt.Errorf("%w: at most %d evidence fields", ErrInvalidRequest, MaxLookupFields)
	}
	for _, name := range append(append([]string{}, r.Keys...), r.Fields...) {
		if strings.TrimSpace(name) == "" || len(name) > 512 || strings.ContainsRune(name, 0) {
			return fmt.Errorf("%w: invalid source field", ErrInvalidRequest)
		}
	}
	for _, tuple := range r.Values {
		if len(tuple) != len(r.Keys) {
			return fmt.Errorf("%w: every key needs one value per key field", ErrInvalidRequest)
		}
	}
	return nil
}
