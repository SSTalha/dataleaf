package linear

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SSTalha/dataleaf/core"
)

const (
	typeFields  = "kind name ofType { kind name ofType { kind name ofType { kind name } } }"
	schemaQuery = "query($name: String!) { __type(name: $name) { fields { name description args { name type { " +
		typeFields + " } } type { " + typeFields + " } } } }"

	maxSchemaBytes = 8_000_000
	schemaTTL      = 5 * time.Minute
	schemaCacheMax = 64
)

type schemaType struct {
	Kind   string      `json:"kind"`
	Name   string      `json:"name"`
	OfType *schemaType `json:"ofType"`
}

func (t schemaType) unwrap() (schemaType, bool) {
	list := false
	for t.Kind == "NON_NULL" || t.Kind == "LIST" {
		list = list || t.Kind == "LIST"
		if t.OfType == nil {
			return schemaType{}, list
		}
		t = *t.OfType
	}
	return t, list
}

type schemaField struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Args        []struct {
		Name string     `json:"name"`
		Type schemaType `json:"type"`
	} `json:"args"`
	Type schemaType `json:"type"`
}

func (f schemaField) requiresArguments() bool {
	for _, arg := range f.Args {
		if arg.Type.Kind == "NON_NULL" {
			return true
		}
	}
	return false
}

type column struct {
	field       string
	reference   bool
	typ         string // the Dataleaf type of the column
	description string
}

type object struct {
	args    map[string]string
	columns map[string]column
	order   []string // column keys in the schema's order
}

// linearTypes maps Linear scalar names to Dataleaf types; everything else is text.
var linearTypes = map[string]string{
	"Int": core.TypeInteger, "Float": core.TypeDecimal, "Boolean": core.TypeBoolean,
	"DateTime": core.TypeDateTime, "DateTimeOrDuration": core.TypeDateTime,
	"TimelessDate": core.TypeDate, "JSON": core.TypeJSON,
}

type cachedSchema struct {
	fields []schemaField
	until  time.Time
}

// schemaCache holds introspection results briefly, keyed by hash(token, type).
type schemaCache struct {
	mu      sync.Mutex
	entries map[[32]byte]cachedSchema
}

func (c *schemaCache) get(key [32]byte) ([]schemaField, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry.fields, ok && entry.until.After(time.Now())
}

func (c *schemaCache) put(key [32]byte, fields []schemaField) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.entries == nil {
		c.entries = make(map[[32]byte]cachedSchema)
	}
	if len(c.entries) >= schemaCacheMax {
		for k, e := range c.entries {
			if !e.until.After(now) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= schemaCacheMax {
			clear(c.entries)
		}
	}
	c.entries[key] = cachedSchema{fields, now.Add(schemaTTL)}
}

func (r *reader) introspect(ctx context.Context, token, name string) ([]schemaField, error) {
	key := sha256.Sum256([]byte(token + "\x00" + name))
	if fields, ok := r.schemas.get(key); ok {
		return fields, nil
	}
	var data struct {
		Type struct {
			Fields []schemaField `json:"fields"`
		} `json:"__type"`
	}
	if err := r.graphql(ctx, token, schemaQuery, map[string]any{"name": name}, maxSchemaBytes, &data); err != nil {
		return nil, err
	}
	if len(data.Type.Fields) == 0 {
		return nil, errors.New("linear returned incomplete field metadata")
	}
	r.schemas.put(key, data.Type.Fields)
	return data.Type.Fields, nil
}

// connectionOf reports whether field is an argument-free connection, with its type name and arguments.
func connectionOf(field schemaField) (string, map[string]string, bool) {
	t, list := field.Type.unwrap()
	if list || t.Kind != "OBJECT" || !strings.HasSuffix(t.Name, "Connection") || field.requiresArguments() || !namePattern.MatchString(field.Name) {
		return "", nil, false
	}
	args := make(map[string]string)
	for _, arg := range field.Args {
		kind, _ := arg.Type.unwrap()
		if namePattern.MatchString(arg.Name) && namePattern.MatchString(kind.Name) {
			args[arg.Name] = kind.Name
		}
	}
	return t.Name, args, true
}

// collection finds the argument-free connection field for resource.
func collection(query []schemaField, resource string) (string, map[string]string) {
	for _, field := range query {
		if connection, args, ok := connectionOf(field); ok && field.Name == resource {
			return connection, args
		}
	}
	return "", nil
}

func nodeTypeOf(connectionFields []schemaField) string {
	for _, field := range connectionFields {
		if t, _ := field.Type.unwrap(); field.Name == "nodes" && t.Kind == "OBJECT" {
			return t.Name
		}
	}
	return ""
}

// columnsOf lists the scalar, enum and single-object fields; an object field
// is exposed as its "<name>Id" reference.
func columnsOf(nodeFields []schemaField) (map[string]column, []string) {
	columns := make(map[string]column, len(nodeFields))
	var order []string
	for _, field := range nodeFields {
		t, list := field.Type.unwrap()
		if list || t.Name == "" || field.requiresArguments() || !namePattern.MatchString(field.Name) {
			continue
		}
		key, typ := field.Name, linearTypes[t.Name]
		if typ == "" {
			typ = core.TypeText
		}
		isReference := t.Kind == "OBJECT" && !strings.HasSuffix(t.Name, "Connection")
		if isReference {
			key += "Id"
		} else if t.Kind != "SCALAR" && t.Kind != "ENUM" {
			continue
		}
		if _, exists := columns[key]; !exists {
			columns[key] = column{field: field.Name, reference: isReference, typ: typ, description: field.Description}
			order = append(order, key)
		}
	}
	return columns, order
}

func (r *reader) describe(ctx context.Context, token, resource string) (object, error) {
	query, err := r.introspect(ctx, token, "Query")
	if err != nil {
		return object{}, err
	}
	connection, args := collection(query, resource)
	if connection == "" {
		return object{}, fmt.Errorf("%w: linear has no readable collection for the object", core.ErrInvalidRequest)
	}
	connectionFields, err := r.introspect(ctx, token, connection)
	if err != nil {
		return object{}, err
	}
	nodeType := nodeTypeOf(connectionFields)
	if nodeType == "" {
		return object{}, errors.New("linear returned incomplete node metadata")
	}
	nodeFields, err := r.introspect(ctx, token, nodeType)
	if err != nil {
		return object{}, err
	}
	columns, order := columnsOf(nodeFields)
	return object{args: args, columns: columns, order: order}, nil
}
