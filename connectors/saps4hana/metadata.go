package saps4hana

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf"
)

type property struct {
	Name    string `xml:"Name,attr"`
	Kind    string `xml:"Type,attr"`
	Display string `xml:"http://www.sap.com/Protocols/SAPData display-format,attr"`
}

type entity struct {
	keys       []string
	properties map[string]property
	pageable   bool
}

type entityType struct {
	Name       string `xml:"Name,attr"`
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

func collection(data []byte, requested string) (entity, error) {
	// encoding/xml never expands custom entities, so DOCTYPE/ENTITY need no pre-scan.
	var document struct {
		XMLName xml.Name `xml:"Edmx"`
		Version string   `xml:"Version,attr"`
		Schemas []schema `xml:"DataServices>Schema"`
	}
	if err := xml.Unmarshal(data, &document); err != nil {
		return entity{}, errors.New("SAP returned invalid service metadata")
	}
	if document.Version == "4.0" {
		return entity{}, fmt.Errorf("%w: use SAP OData V2", dataleaf.ErrInvalidRequest)
	}
	types := make(map[string]entityType)
	var matched *entitySet
	for _, schema := range document.Schemas {
		for _, item := range schema.Types {
			if schema.Namespace != "" {
				types[schema.Namespace+"."+item.Name] = item
			}
			if schema.Alias != "" {
				types[schema.Alias+"."+item.Name] = item
			}
		}
		for _, set := range schema.Sets {
			if set.Name == requested && set.Addressable != "false" {
				matched = &set
			}
		}
	}
	if matched == nil {
		return entity{}, fmt.Errorf("%w: SAP collection is unavailable", dataleaf.ErrInvalidRequest)
	}
	typ := types[matched.EntityType]
	if len(typ.References) == 0 {
		return entity{}, errors.New("SAP collection does not have a readable key")
	}
	result := entity{properties: make(map[string]property), pageable: matched.Pageable != "false"}
	for _, prop := range typ.Properties {
		if namePattern.MatchString(prop.Name) && strings.HasPrefix(prop.Kind, "Edm.") && prop.Kind != "Edm.Binary" {
			result.properties[prop.Name] = prop
		}
	}
	for _, key := range typ.References {
		if _, ok := result.properties[key.Name]; !ok {
			return entity{}, errors.New("SAP collection does not have a readable key")
		}
		result.keys = append(result.keys, key.Name)
	}
	return result, nil
}

type cachedEntity struct {
	spec    entity
	expires time.Time
}

// entity returns the parsed collection metadata, cached for metadataTTL per credentials and collection.
func (r *reader) entity(ctx context.Context, t target, service, set string) (entity, error) {
	key := sha256.Sum256([]byte(strings.Join([]string{t.host, t.user, t.password, service, set}, "\x00")))
	r.mu.Lock()
	hit := r.cache[key]
	r.mu.Unlock()
	if time.Now().Before(hit.expires) {
		return hit.spec, nil
	}
	data, err := r.get(ctx, t, service+"/$metadata", "application/xml", maxMetadata)
	if err != nil {
		return entity{}, err
	}
	spec, err := collection(data, set)
	if err != nil {
		return entity{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= metadataEntries {
		for old := range r.cache { // bounded map; any entry may go, it only costs one refetch
			delete(r.cache, old)
			break
		}
	}
	r.cache[key] = cachedEntity{spec, time.Now().Add(metadataTTL)}
	return spec, nil
}
