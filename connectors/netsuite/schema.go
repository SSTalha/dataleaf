package netsuite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const catalogPath = recordPath + "metadata-catalog/"

// Properties NetSuite uses for the modification time: standard records and
// custom records name it differently.
var cursorFields = []string{"lastModifiedDate", "lastmodified"}

// spec is one property of a record type's JSON schema.
type spec struct {
	Type        any    `json:"type"`
	Format      string `json:"format"`
	Ref         string `json:"$ref"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Custom      any    `json:"x-ns-custom-field"`
}

type property struct {
	name string
	spec spec
}

func (s spec) kinds() []any {
	if list, ok := s.Type.([]any); ok {
		return list
	}
	return []any{s.Type}
}

func (s spec) custom() bool { return s.Custom != nil && s.Custom != false && s.Custom != "" }

func (s spec) has(kind string) bool { return slices.Contains(s.kinds(), any(kind)) }

// reference is a link to another record. A link to a sublist or sub-record (an
// address, the item lines) is not a plain value.
func (s spec) reference() bool {
	target := s.Ref[strings.LastIndex(strings.TrimRight(s.Ref, "/"), "/")+1:]
	target = strings.TrimRight(target, "/")
	return target != "" && !strings.HasSuffix(target, "Collection") && !strings.ContainsAny(target, "-.")
}

func (s spec) selectable() bool {
	if s.Ref != "" {
		return s.reference()
	}
	return s.has("string") || s.has("number") || s.has("integer") || s.has("boolean")
}

func (s spec) dataType() string {
	switch {
	case s.Ref != "":
		return core.TypeText
	case s.has("boolean"):
		return core.TypeBoolean
	case s.has("integer"):
		return core.TypeInteger
	case s.has("number"):
		return core.TypeDecimal
	case s.Format == "date":
		return core.TypeDate
	case s.Format == "date-time":
		return core.TypeDateTime
	}
	return core.TypeText
}

// schema reads a record type's properties in the order NetSuite lists them.
func (r *reader) schema(ctx context.Context, target credentials, record string) ([]property, error) {
	var body struct{ Properties json.RawMessage }
	if err := r.get(ctx, target, catalogPath+record, nil, "application/schema+json", maxMetaBytes, &body); err != nil {
		return nil, err
	}
	properties, err := orderedProperties(body.Properties)
	if err != nil {
		return nil, errors.New("NetSuite returned incomplete record metadata")
	}
	return properties, nil
}

// orderedProperties decodes a JSON object keeping key order, which decides the
// default field selection. A property that is not a schema object is skipped.
func orderedProperties(raw json.RawMessage) ([]property, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("not an object")
	}
	var properties []property
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var item json.RawMessage
		if err := decoder.Decode(&item); err != nil {
			return nil, err
		}
		var s spec
		if json.Unmarshal(item, &s) == nil {
			properties = append(properties, property{key.(string), s})
		}
	}
	return properties, nil
}

// cursorOf is the property holding the modification time, or "".
func cursorOf(properties []property) string {
	for _, field := range cursorFields {
		if slices.ContainsFunc(properties, func(p property) bool { return p.name == field }) {
			return field
		}
	}
	return ""
}
