package linear

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

type connection struct {
	Nodes []map[string]any `json:"nodes"`
	Page  *struct {
		More bool   `json:"hasNextPage"`
		End  string `json:"endCursor"`
	} `json:"pageInfo"`
}

// makePlan decides between a full and a watermark read and validates the checkpoint.
func makePlan(request core.Request, mode string, spec object, started time.Time) (plan, error) {
	for _, name := range request.Fields {
		if _, ok := spec.columns[name]; !ok {
			return plan{}, fmt.Errorf("%w: linear object does not expose one or more selected fields", core.ErrInvalidRequest)
		}
	}
	_, hasModified := spec.columns[modified]
	p := plan{fields: slices.Clone(request.Fields), incremental: mode != "full" && spec.args["filter"] != "" && hasModified}
	if !p.incremental {
		if len(request.Checkpoint) != 0 || mode == "incremental" {
			return plan{}, fmt.Errorf("%w: linear object does not support incremental reads", core.ErrInvalidRequest)
		}
		return p, nil
	}
	if request.Key != "" && request.Key != "id" {
		return plan{}, fmt.Errorf("%w: linear incremental reads require the id key", core.ErrInvalidRequest)
	}
	var err error
	if p.last, p.hash, err = crm.Watermark(request.Checkpoint, format, request.Fields, started, 0); err != nil {
		return plan{}, err
	}
	if !slices.Contains(p.fields, modified) {
		p.fields = append(p.fields, modified)
	}
	return p, nil
}

// selectionsOf is the GraphQL selection for each column; every name must be a known column.
func selectionsOf(spec object, names []string) []string {
	selections := make([]string, 0, len(names))
	for _, name := range names {
		column := spec.columns[name]
		selection := column.field
		if column.reference {
			selection += " { id }"
		}
		selections = append(selections, selection)
	}
	return selections
}

// buildQuery returns the GraphQL document and its initial variables.
func buildQuery(resource string, spec object, p plan) (string, map[string]any) {
	selections := selectionsOf(spec, p.fields)
	declared, used := "$first: Int!, $after: String", "first: $first, after: $after"
	vars := map[string]any{"first": pageSize, "after": nil}
	if !p.last.IsZero() {
		vars["filter"] = map[string]any{modified: map[string]string{"gte": crm.Stamp(p.last.Add(-crm.Overlap))}}
		declared += ", $filter: " + spec.args["filter"]
		used += ", filter: $filter"
	}
	if spec.args["includeArchived"] != "" {
		used += ", includeArchived: true"
	}
	if spec.args["orderBy"] != "" {
		used += ", orderBy: " + modified
	}
	return fmt.Sprintf("query(%s) { %s(%s) { nodes { %s } pageInfo { hasNextPage endCursor } } }",
		declared, resource, used, strings.Join(selections, " ")), vars
}

// scan is everything the page loop needs.
type scan struct {
	token   string
	request core.Request
	spec    object
	plan    plan
	query   string
	vars    map[string]any
}

// flatten turns reference objects into their id under the "<name>Id" key.
func (s scan) flatten(row map[string]any) { s.spec.flatten(row) }

func (o object) flatten(row map[string]any) {
	for key, column := range o.columns {
		if column.reference {
			if ref, ok := row[column.field].(map[string]any); ok {
				row[key] = ref["id"]
			} else if _, present := row[column.field]; present {
				row[key] = nil
			}
		}
	}
}

// readPages streams all pages and returns the newest modification time seen.
func (r *reader) readPages(ctx context.Context, s scan, out *crm.Batch) (time.Time, error) {
	last := s.plan.last
	seen := make(map[string]struct{})
	for {
		var data map[string]connection
		if err := r.graphql(ctx, s.token, s.query, s.vars, maxPageBytes, &data); err != nil {
			return last, err
		}
		page := data[s.request.Resource]
		if page.Nodes == nil || page.Page == nil {
			return last, errors.New("linear returned an invalid record page")
		}
		for _, row := range page.Nodes {
			if row == nil {
				return last, errors.New("linear returned an invalid record")
			}
			if s.plan.incremental && row[modified] != nil && row[modified] != "" {
				changed, err := crm.SourceTime(row[modified])
				if err != nil {
					return last, errors.New("linear returned a record with an invalid modification time")
				}
				if changed.After(last) {
					last = changed
				}
			}
			s.flatten(row)
			if err := out.Add(crm.Project(row, s.request.Fields)); err != nil {
				return last, err
			}
		}
		if !page.Page.More {
			return last, nil
		}
		if page.Page.End == "" || crm.Seen(seen, page.Page.End) {
			return last, errors.New("linear returned an invalid or repeated continuation")
		}
		s.vars["after"] = page.Page.End
	}
}
