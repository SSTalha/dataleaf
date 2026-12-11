package dataverse

import (
	"slices"

	"github.com/SSTalha/dataleaf/core"
)

// Dataverse's generic owner and principal are represented by a concrete user or
// team at runtime, never a third importable object.
var genericOwners = []string{"owner", "principal"}

// linkGroup is one lookup field and the tables it can point at, in the order found.
type linkGroup struct {
	field   string
	targets []string
	keys    map[string]string // target logical name -> referenced attribute, "" when unknown
}

func (g *linkGroup) add(target, key string, override bool) {
	if _, seen := g.keys[target]; !seen {
		g.targets = append(g.targets, target)
	}
	if override || g.keys[target] == "" {
		g.keys[target] = key
	}
}

// linkGroups collects, for the recommended lookup fields only, the targets that
// relationships and lookup metadata declare.
func linkGroups(meta tableMetadata, recommended []string) []*linkGroup {
	var groups []*linkGroup
	group := func(column string) *linkGroup {
		field := "_" + column + valueSuffix
		if !slices.Contains(recommended, field) {
			return nil
		}
		for _, g := range groups {
			if g.field == field {
				return g
			}
		}
		g := &linkGroup{field: field, keys: map[string]string{}}
		groups = append(groups, g)
		return g
	}
	for _, rel := range meta.Relationships {
		if g := group(rel.ReferencingAttribute); g != nil {
			g.add(rel.ReferencedEntity, rel.ReferencedAttribute, true)
		}
	}
	for _, lookup := range meta.Lookups {
		if g := group(lookup.LogicalName); g != nil {
			for _, target := range lookup.Targets {
				g.add(target, "", false)
			}
		}
	}
	return groups
}

// references turns the groups into declared references. primaryKey and resource
// say how to name a target table and find its primary key.
func references(meta tableMetadata, recommended []string, primaryKey func(string) string, resource func(string) string) []core.Reference {
	var out []core.Reference
	for _, g := range linkGroups(meta, recommended) {
		owner := columnOf(g.field) == "ownerid"
		targets, keys := g.targets, g.keys
		if owner {
			targets, keys = concreteOwners(g)
		}
		name := "belongs to"
		if owner {
			name = "is owned by"
		}
		for _, target := range targets {
			key := keys[target]
			if primary := primaryKey(target); primary != "" && (owner || key == "") {
				key = primary
			}
			if key == "" {
				continue
			}
			out = append(out, core.Reference{
				Name: name, Fields: []string{g.field}, Target: resource(target), TargetFields: []string{key}, TargetUnique: true,
			})
		}
	}
	return out
}

func concreteOwners(g *linkGroup) ([]string, map[string]string) {
	var targets []string
	keys := map[string]string{}
	generic := false
	for _, target := range g.targets {
		if slices.Contains(genericOwners, target) {
			generic = true
			continue
		}
		targets = append(targets, target)
		keys[target] = g.keys[target]
	}
	if generic && len(targets) == 0 {
		return []string{"systemuser", "team"}, map[string]string{}
	}
	return targets, keys
}
