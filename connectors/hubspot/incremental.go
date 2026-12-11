package hubspot

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

var (
	errModified = errors.New("HubSpot returned a record without a valid modification time")
	errArchived = errors.New("HubSpot returned an invalid archive timestamp")
)

// tracker follows the newest change time while rows are streamed.
type tracker struct {
	schema schema
	fields []string
	output *crm.Batch
	last   time.Time
}

func (t *tracker) add(row record, changed time.Time) error {
	if changed.After(t.last) {
		t.last = changed
	}
	return t.output.Add(t.schema.convert(row.Properties, t.fields))
}

// baseline lists every record. Records with no modification time are still
// emitted; they just do not move the watermark.
func (t *tracker) baseline(row record) error {
	var changed time.Time
	if raw := row.Properties[t.schema.modified]; raw != nil && raw != "" {
		var err error
		if changed, err = crm.SourceTime(raw); err != nil {
			return errModified
		}
	}
	return t.add(row, changed)
}

func (t *tracker) changed(row record) (time.Time, error) {
	changed, err := crm.SourceTime(row.Properties[t.schema.modified])
	if err != nil {
		return time.Time{}, errModified
	}
	return changed, nil
}

func (t *tracker) archived(since time.Time) func(record) error {
	return func(row record) error {
		if row.ArchivedAt == nil || row.ArchivedAt == "" {
			return nil
		}
		gone, err := crm.SourceTime(row.ArchivedAt)
		if err != nil {
			return errArchived
		}
		if gone.Before(since.Add(-crm.Overlap)) {
			return nil
		}
		id, ok := row.Properties[idField].(string)
		if !ok || id == "" {
			return errors.New("HubSpot returned an archived record without an id")
		}
		if gone.After(t.last) {
			t.last = gone
		}
		return t.output.Delete(id)
	}
}

func (r *reader) readIncremental(ctx context.Context, token string, request core.Request, s schema, output *crm.Batch) error {
	if err := crm.RequireKey(request, idField); err != nil {
		return err
	}
	started := time.Now().UTC()
	since, hash, err := crm.Watermark(request.Checkpoint, format, request.Fields, started, retention)
	if err != nil {
		return err
	}
	selected := slices.Clone(request.Fields)
	if !slices.Contains(selected, s.modified) {
		selected = append(selected, s.modified)
	}
	t := &tracker{schema: s, fields: request.Fields, output: output, last: since}
	if since.IsZero() {
		if err := r.list(ctx, token, request.Resource, selected, false, t.baseline); err != nil {
			return err
		}
	} else {
		if err := r.catchUp(ctx, token, request.Resource, selected, t, since); err != nil {
			return err
		}
		if err := r.list(ctx, token, request.Resource, []string{idField}, true, t.archived(since)); err != nil {
			return err
		}
	}
	return output.Complete(crm.Checkpoint(format, hash, t.last, started))
}

// catchUp searches for records modified since the watermark. HubSpot search
// stops at searchLimit results, so a full round restarts from the newest time
// seen. That re-reads records sharing that exact timestamp (duplicates are
// harmless for a keyed sink); if a whole round shares one timestamp it cannot
// advance and fails.
func (r *reader) catchUp(ctx context.Context, token, resource string, selected []string, t *tracker, since time.Time) error {
	start := since.Add(-crm.Overlap)
	for {
		newest := start
		count, err := r.search(ctx, token, resource, selected, t.schema.modified, start, func(row record) error {
			changed, err := t.changed(row)
			if err != nil {
				return err
			}
			if changed.After(newest) {
				newest = changed
			}
			return t.add(row, changed)
		})
		if err != nil {
			return err
		}
		if count < searchLimit {
			return nil
		}
		if !newest.After(start) {
			return errors.New("10,000 HubSpot records may share one modification time")
		}
		start = newest
	}
}
