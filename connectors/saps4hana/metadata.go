package saps4hana

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/core"
)

type property struct {
	Name       string `xml:"Name,attr"`
	Kind       string `xml:"Type,attr"`
	Display    string `xml:"http://www.sap.com/Protocols/SAPData display-format,attr"`
	Label      string `xml:"http://www.sap.com/Protocols/SAPData label,attr"`
	Info       string `xml:"http://www.sap.com/Protocols/SAPData quickinfo,attr"`
	Filterable string `xml:"http://www.sap.com/Protocols/SAPData filterable,attr"`
}

type entity struct {
	label      string
	keys       []string
	order      []string // property names as the service lists them
	properties map[string]property
	pageable   bool
}

type entityType struct {
	Name       string `xml:"Name,attr"`
	Label      string `xml:"http://www.sap.com/Protocols/SAPData label,attr"`
	References []struct {
		Name string `xml:"Name,attr"`
	} `xml:"Key>PropertyRef"`
	Properties []property `xml:"Property"`
}

type entitySet struct {
	Name        string `xml:"Name,attr"`
	EntityType  string `xml:"EntityType,attr"`
	Addressable string `xml:"http://www.sap.com/Protocols/SAPData addressable,attr"`
	Pageable    string `xml:"http://www.sap.com/Protocols/SAPData pageable,attr"`
}

type schema struct {
	Namespace string       `xml:"Namespace,attr"`
	Alias     string       `xml:"Alias,attr"`
	Types     []entityType `xml:"EntityType"`
	Sets      []entitySet  `xml:"EntityContainer>EntitySet"`
}

// namedEntity is an entity set with the name it is read by.
type namedEntity struct {
	name string
	entity
}

// parseSets reads every addressable entity set of an OData V2 $metadata document. Sets whose key or properties
// cannot be read are left out, and so are properties that are not plain values (complex types, binary).
func parseSets(data []byte) ([]namedEntity, error) {
	// encoding/xml never expands custom entities, so DOCTYPE/ENTITY need no pre-scan.
	var document struct {
		XMLName xml.Name `xml:"Edmx"`
		Version string   `xml:"Version,attr"`
		Schemas []schema `xml:"DataServices>Schema"`
	}
	if err := xml.Unmarshal(data, &document); err != nil {
		return nil, errors.New("SAP returned invalid service metadata")
	}
	if document.Version == "4.0" {
		return nil, fmt.Errorf("%w: use SAP OData V2", core.ErrInvalidRequest)
	}
	types := make(map[string]entityType)
	for _, schema := range document.Schemas {
		for _, item := range schema.Types {
			for _, prefix := range []string{schema.Namespace, schema.Alias} {
				if prefix != "" {
					types[prefix+"."+item.Name] = item
				}
			}
		}
	}
	var found []namedEntity
	for _, schema := range document.Schemas {
		for _, set := range schema.Sets {
			if set.Addressable == "false" || !namePattern.MatchString(set.Name) {
				continue
			}
			if spec, ok := readableEntity(set, types[set.EntityType]); ok {
				found = append(found, namedEntity{set.Name, spec})
			}
		}
	}
	return found, nil
}

func readableEntity(set entitySet, typ entityType) (entity, bool) {
	result := entity{label: typ.Label, properties: make(map[string]property), pageable: set.Pageable != "false"}
	for _, prop := range typ.Properties {
		if namePattern.MatchString(prop.Name) && strings.HasPrefix(prop.Kind, "Edm.") && prop.Kind != "Edm.Binary" {
			result.properties[prop.Name] = prop
			result.order = append(result.order, prop.Name)
		}
	}
	for _, key := range typ.References {
		if _, ok := result.properties[key.Name]; !ok {
			return entity{}, false
		}
		result.keys = append(result.keys, key.Name)
	}
	return result, len(result.keys) > 0
}

// collection is one entity set of a $metadata document.
func collection(data []byte, requested string) (entity, error) {
	sets, err := parseSets(data)
	if err != nil {
		return entity{}, err
	}
	for _, set := range sets {
		if set.name == requested {
			return set.entity, nil
		}
	}
	return entity{}, fmt.Errorf("%w: SAP collection is unavailable", core.ErrInvalidRequest)
}

type cachedSets struct {
	sets     []namedEntity // a service's entity sets
	services []serviceInfo // or the services the user can reach
	expires  time.Time
}

// sets returns the parsed entity sets of a service, cached for metadataTTL per credentials and service.
func (r *reader) sets(ctx context.Context, t target, service string) ([]namedEntity, error) {
	key := sha256.Sum256([]byte(strings.Join([]string{t.host, t.user, t.password, service}, "\x00")))
	r.mu.Lock()
	hit := r.cache[key]
	r.mu.Unlock()
	if time.Now().Before(hit.expires) {
		return hit.sets, nil
	}
	data, err := r.get(ctx, t, service+"/$metadata", "application/xml", maxMetadata)
	if err != nil {
		return nil, err
	}
	sets, err := parseSets(data)
	if err != nil {
		return nil, err
	}
	r.remember(key, cachedSets{sets: sets, expires: time.Now().Add(metadataTTL)})
	return sets, nil
}

func (r *reader) remember(key [32]byte, value cachedSets) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= metadataEntries {
		for old := range r.cache { // bounded map; any entry may go, it only costs one refetch
			delete(r.cache, old)
			break
		}
	}
	r.cache[key] = value
}

// entity returns one entity set of a service.
func (r *reader) entity(ctx context.Context, t target, service, set string) (entity, error) {
	sets, err := r.sets(ctx, t, service)
	if err != nil {
		return entity{}, err
	}
	for _, found := range sets {
		if found.name == set {
			return found.entity, nil
		}
	}
	return entity{}, fmt.Errorf("%w: SAP collection is unavailable", core.ErrInvalidRequest)
}
