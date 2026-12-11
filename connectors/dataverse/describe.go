package dataverse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/SSTalha/dataleaf/core"
)

const (
	metadataWorkers = 4 // each table takes a couple of seconds to read
	fullScope       = "Records visible to the connected Dataverse application"
	noTrackingText  = "Change tracking is off in Dataverse, so each sync copies the whole table. Turn it on there for faster, incremental syncs."
)

// resource is the name Dataleaf and Foundry use for the table.
func (e entity) resource() string {
	if c, ok := curatedByTable[e.LogicalName]; ok {
		return c.Resource
	}
	return e.LogicalName
}

// offered reports the recommended tables, and every table users can see
// (Advanced Find) that is not private plumbing. A table without change tracking
// is still offered: it is copied in full on each sync.
func (e entity) offered() bool {
	if _, ok := curatedByTable[e.LogicalName]; ok {
		return true
	}
	return e.EntitySetName != "" && !bool(e.IsPrivate) && !bool(e.IsIntersect) && bool(e.IsValidForAdvancedFind)
}

func (e entity) label() string {
	if text := e.DisplayName.text(); text != "" {
		return text
	}
	if c, ok := curatedByTable[e.LogicalName]; ok {
		return c.Name
	}
	return friendly(e.LogicalName)
}

func (e entity) sync(t target) *core.Sync {
	if e.ChangeTrackingEnabled == nil || !*e.ChangeTrackingEnabled {
		return &core.Sync{Mode: core.SyncFull, Key: e.PrimaryIDAttribute, Scope: fullScope}
	}
	// Turning tracking on or off changes the scope, so the next sync starts a fresh baseline by itself.
	scope := fmt.Sprintf(`["%s", "%s", "%s", "%s"]`, t.host, t.tenant, t.clientID, e.EntitySetName)
	return &core.Sync{
		Mode: core.SyncChangeFeed, Key: e.PrimaryIDAttribute, Scope: scope, Format: deltaFormat, ExplicitDeletes: true,
	}
}

func (e entity) listed(t target) core.Resource {
	out := core.Resource{Name: e.resource(), Label: e.label(), Sync: e.sync(t)}
	if c, ok := curatedByTable[e.LogicalName]; ok {
		out.Description = c.Description
	}
	if e.ChangeTrackingEnabled != nil && !*e.ChangeTrackingEnabled {
		out.Notice = noTrackingText
	}
	if e.PrimaryIDAttribute != "" {
		out.UniqueKeys = [][]string{{e.PrimaryIDAttribute}}
	}
	return out
}

// Describe lists every offered table and describes the chosen ones in full; with
// none chosen, the recommended starting tables. It fails when Dataverse cannot
// be read: offering fields that were never confirmed would promise a sync of them.
func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	t, err := credentials(request.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	all, err := r.listTables(ctx, t)
	if err != nil {
		return core.Catalog{}, err
	}
	tables := offeredTables(all)
	catalog := core.Catalog{Recommended: recommendedNames(tables)}
	chosen := chosenTables(tables, request.Resources, catalog.Recommended)
	metadata, err := r.readAll(ctx, t, chosen)
	if err != nil {
		return core.Catalog{}, err
	}
	known := knownTables(all, metadata)
	for _, e := range tables {
		out := e.listed(t)
		if meta, ok := metadata[e.LogicalName]; ok {
			describeInto(&out, e, meta, known)
		}
		catalog.Resources = append(catalog.Resources, out)
	}
	return catalog, nil
}

// offeredTables are the offered tables, recommended ones first, then by label.
func offeredTables(all []entity) []entity {
	var tables []entity
	for _, e := range all {
		if e.offered() {
			tables = append(tables, e)
		}
	}
	rank := func(e entity) int {
		if _, ok := curatedByTable[e.LogicalName]; ok {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(tables, func(a, b entity) int {
		if c := rank(a) - rank(b); c != 0 {
			return c
		}
		return strings.Compare(a.label(), b.label())
	})
	return tables
}

func recommendedNames(tables []entity) []string {
	var names []string
	for _, c := range curatedTables {
		if slices.ContainsFunc(tables, func(e entity) bool { return e.LogicalName == c.Table }) {
			names = append(names, c.Resource)
		}
	}
	return names
}

// chosenTables are the tables named in requested (ones not offered are ignored,
// the caller checks for them), or the recommended ones when nothing is named.
func chosenTables(tables []entity, requested, recommended []string) []entity {
	names := requested
	if len(names) == 0 {
		names = recommended
	}
	var chosen []entity
	for _, e := range tables {
		if slices.Contains(names, e.resource()) {
			chosen = append(chosen, e)
		}
	}
	return chosen
}

// readAll reads the chosen tables' metadata a few at a time.
func (r *reader) readAll(ctx context.Context, t target, chosen []entity) (map[string]tableMetadata, error) {
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
		result   = make(map[string]tableMetadata, len(chosen))
		slots    = make(chan struct{}, metadataWorkers)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, e := range chosen {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			meta, err := r.readMetadata(ctx, t, e.LogicalName)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				return
			}
			result[e.LogicalName] = meta
		})
	}
	wg.Wait()
	return result, firstErr
}

// knownTables maps a table's logical name to what is known of it: its primary
// key, and its resource name.
type knownTable struct{ primaryKey, resource string }

func knownTables(all []entity, metadata map[string]tableMetadata) map[string]knownTable {
	known := make(map[string]knownTable, len(all))
	for _, e := range all {
		known[e.LogicalName] = knownTable{e.PrimaryIDAttribute, e.resource()}
	}
	for logical, meta := range metadata {
		k := known[logical]
		k.primaryKey = meta.PrimaryIDAttribute
		known[logical] = k
	}
	return known
}

func describeInto(out *core.Resource, e entity, meta tableMetadata, known map[string]knownTable) {
	recommended := recommendedFields(e, meta)
	out.Described = true
	out.Fields = describeFields(recommended, meta)
	out.Revision = revision(out.Fields)
	if label := meta.DisplayName.text(); label != "" {
		out.Label = label
	}
	if text := meta.Description.text(); text != "" {
		out.Description = text
	}
	out.UniqueKeys = [][]string{{meta.PrimaryIDAttribute}}
	out.References = references(meta, recommended,
		func(logical string) string { return known[logical].primaryKey },
		func(logical string) string {
			if k, ok := known[logical]; ok {
				return k.resource
			}
			return logical
		})
	if out.Sync != nil {
		out.Sync.Key = meta.PrimaryIDAttribute
	}
}
