package velosity

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/SSTalha/dataleaf/core"
)

// catalog.json is Velosity's business wording: the extractable operations as resources, their fields, and the
// references that cannot be inferred from names. Operation ids are the resource names.
//
//go:embed catalog.json
var catalogJSON []byte

const belongsTo = "belongs to"

type catalogFile struct {
	Recommended []string `json:"recommended"`
	Objects     []struct {
		core.Resource
		Fields []core.Field `json:"fields"`
	} `json:"objects"`
	References []struct {
		From string `json:"from"`
		core.Reference
	} `json:"references"`
}

// Describe lists every extractable operation with its fields. A field named like another resource's identifier
// refers to it; the few that are named differently are declared in catalog.json.
func (reader) Describe(context.Context, core.DescribeRequest) (core.Catalog, error) {
	var file catalogFile
	if err := json.Unmarshal(catalogJSON, &file); err != nil {
		return core.Catalog{}, fmt.Errorf("velosity catalog: %w", err)
	}
	owner := map[string]string{} // identifier field -> the resource it identifies
	resources := make([]core.Resource, len(file.Objects))
	for i, object := range file.Objects {
		resources[i] = object.Resource
		resources[i].Fields, resources[i].Described = object.Fields, true
		resources[i].Sync = &core.Sync{Mode: core.SyncFull}
		for _, field := range object.Fields {
			if field.Identifier {
				owner[field.Name] = object.Name
			}
		}
	}
	for _, declared := range file.References {
		attach(resources, declared.From, declared.Reference)
	}
	for _, resource := range resources {
		for _, field := range resource.Fields {
			if target, ok := owner[field.Name]; ok && target != resource.Name {
				attach(resources, resource.Name, core.Reference{
					Name: belongsTo, Fields: []string{field.Name}, Target: target, TargetFields: []string{field.Name},
				})
			}
		}
	}
	return core.Catalog{Resources: resources, Recommended: file.Recommended}, nil
}

func attach(resources []core.Resource, from string, ref core.Reference) {
	i := slices.IndexFunc(resources, func(r core.Resource) bool { return r.Name == from })
	if i >= 0 {
		resources[i].References = append(resources[i].References, ref)
	}
}
