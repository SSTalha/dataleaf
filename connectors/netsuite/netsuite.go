// Package netsuite reads NetSuite REST Record collections using token-based authentication.
package netsuite

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	checkpointFormat = "netsuite_watermark_v1"
	// filterLookback widens the date filter: NetSuite filters by day in an
	// account-specific time zone, so we ask a day and a half back and then
	// re-filter exactly by timestamp.
	filterLookback = 36 * time.Hour
	// keyField is the only supported key for watermark reads and is always present.
	keyField = "id"
)

var dateFormats = []string{"01/02/2006", "2006-01-02", "02/01/2006", "02.01.2006"}

type reader struct {
	client *http.Client
	cache  ttlCache
}

func New(client *http.Client) dataleaf.Reader {
	return &reader{client: upstream.Client(client)}
}

// plan is everything Read decides before streaming records.
type plan struct {
	target    credentials
	resource  string
	fields    []string // top-level source fields to request
	projected bool
	cursor    string // modification-time field; "" for full reads
	since     time.Time
	hash      string
	started   time.Time
	query     url.Values
}

func (r *reader) Read(ctx context.Context, req dataleaf.Request, emit func(dataleaf.Page) error) error {
	p, err := r.plan(ctx, req)
	if err != nil {
		return err
	}
	return r.stream(ctx, req, p, emit)
}

func (r *reader) plan(ctx context.Context, req dataleaf.Request) (*plan, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if !sourceName.MatchString(req.Resource) {
		return nil, fmt.Errorf("%w: invalid NetSuite record type", dataleaf.ErrInvalidRequest)
	}
	fields, projected, err := sourceFields(req.Fields)
	if err != nil {
		return nil, err
	}
	if req.StrictProjection && !projected {
		return nil, fmt.Errorf("%w: NetSuite returns the parent field for a nested selection", dataleaf.ErrProjection)
	}
	target, err := parseCredentials(req.Credentials)
	if err != nil {
		return nil, err
	}
	mode := req.Options["mode"]
	if mode != "" && mode != "watermark" && mode != "full" {
		return nil, fmt.Errorf("%w: choose full or watermark NetSuite mode", dataleaf.ErrInvalidRequest)
	}
	if mode == "full" && len(req.Checkpoint) != 0 {
		return nil, fmt.Errorf("%w: a full read does not accept a NetSuite checkpoint", dataleaf.ErrInvalidRequest)
	}
	meta, err := r.metadata(ctx, target, req.Resource)
	if err != nil {
		return nil, err
	}
	for _, head := range fields {
		if _, ok := meta.properties[head]; !ok && head != keyField {
			return nil, fmt.Errorf("%w: unknown NetSuite field %q", dataleaf.ErrInvalidRequest, head)
		}
	}
	p := &plan{
		target: target, resource: req.Resource, fields: fields, projected: projected,
		started: time.Now().UTC(), query: url.Values{"limit": {strconv.Itoa(pageSize)}},
	}
	if mode == "full" {
		return p, nil
	}
	if meta.cursor == "" {
		if len(req.Checkpoint) != 0 || mode == "watermark" {
			return nil, fmt.Errorf("%w: this NetSuite record type has no modification time", dataleaf.ErrInvalidRequest)
		}
		return p, nil
	}
	return p, r.planWatermark(ctx, req, p, meta.cursor)
}

func (r *reader) planWatermark(ctx context.Context, req dataleaf.Request, p *plan, cursor string) error {
	if req.Key != "" && req.Key != keyField {
		return fmt.Errorf("%w: NetSuite watermark reads use id as the key", dataleaf.ErrInvalidRequest)
	}
	var err error
	p.cursor = cursor
	if !slices.Contains(p.fields, cursor) {
		p.fields = append(p.fields, cursor)
	}
	p.since, p.hash, err = crm.Watermark(req.Checkpoint, checkpointFormat, req.Fields, p.started, 0)
	if err != nil {
		return err
	}
	if !p.since.IsZero() {
		format, err := r.dateFormat(ctx, p.target, p.resource, cursor)
		if err != nil {
			return err
		}
		p.query.Set("q", cursor+` AFTER "`+p.since.Add(-filterLookback).Format(format)+`"`)
	}
	return nil
}

// stream pages through the listing, reads each record and emits projected rows.
//
// Skip rule: a record that vanished (404) is benign. A record that answers 400
// (usually locked by a user workflow) is skipped for this run but may still
// exist, so the checkpoint is held at its previous value instead of advancing
// past it; the next run retries it. Any other record error fails the read.
func (r *reader) stream(ctx context.Context, req dataleaf.Request, p *plan, emit func(dataleaf.Page) error) error {
	out := crm.NewBatch(req.BatchSize, func(page dataleaf.Page) error {
		page.ProjectionAtSource = p.projected
		return emit(page)
	})
	mark := watermark{cursor: p.cursor, since: p.since, last: p.since}
	var skipped skips
	query := cloneValues(p.query)
	for offset := 0; ; {
		query.Set("offset", strconv.Itoa(offset))
		page, err := r.list(ctx, p.target, p.resource, query)
		if err != nil {
			return err
		}
		if err := r.readRecords(ctx, req, p, page, &mark, &skipped, out); err != nil {
			return err
		}
		if !page.HasMore {
			break
		}
		next := page.Offset + page.Count
		if page.Offset != offset || page.Count < 1 || page.Count > pageSize || next <= offset {
			return errors.New("NetSuite pagination did not advance")
		}
		offset = next
	}
	return out.Complete(p.checkpoint(mark.last, skipped.rejected.Load() > 0))
}

func (r *reader) readRecords(ctx context.Context, req dataleaf.Request, p *plan, page listing, mark *watermark, skipped *skips, out *crm.Batch) error {
	for start := 0; start < len(page.Items); start += recordBatchSize {
		ids, err := idsFrom(page.Items[start:min(start+recordBatchSize, len(page.Items))])
		if err != nil {
			return err
		}
		records, err := r.records(ctx, p.target, p.resource, ids, p.fields, skipped)
		if err != nil {
			return err
		}
		for _, row := range records {
			if row == nil {
				continue
			}
			keep, err := mark.admit(row)
			if err != nil {
				return err
			}
			if keep {
				if err := out.Add(enterprise.Project(row, req.Fields, req.Options)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (p *plan) checkpoint(last time.Time, held bool) map[string]any {
	if p.cursor == "" {
		return nil
	}
	if held {
		if p.since.IsZero() {
			return nil // nothing committed yet; the next run starts over
		}
		return map[string]any{"format": checkpointFormat, "since": crm.Stamp(p.since), "fields": p.hash}
	}
	return crm.Checkpoint(checkpointFormat, p.hash, last, p.started)
}

// watermark tracks the newest modification time seen and drops rows older
// than the overlap window.
type watermark struct {
	cursor      string
	since, last time.Time
}

func (w *watermark) admit(row map[string]any) (bool, error) {
	if w.cursor == "" || row[w.cursor] == nil || row[w.cursor] == "" {
		return true, nil
	}
	changed, err := parseSourceTime(row[w.cursor])
	if err != nil {
		return false, err
	}
	if !w.since.IsZero() && changed.Before(w.since.Add(-crm.Overlap)) {
		return false, nil
	}
	if changed.After(w.last) {
		w.last = changed
	}
	return true, nil
}

// sourceFields returns the top-level fields to request. NetSuite's `fields`
// parameter cannot select inside an object, so a nested selection such as
// "subsidiary.refName" fetches the whole parent ("subsidiary") and the
// connector trims it; that over-fetch is why ProjectionAtSource is false when
// the parent itself was not requested.
func sourceFields(fields []string) ([]string, bool, error) {
	heads := make([]string, 0, len(fields))
	projected := true
	for _, field := range fields {
		parent, part, nested := strings.Cut(field, ".")
		if !sourceName.MatchString(parent) || nested && !sourceName.MatchString(part) {
			return nil, false, fmt.Errorf("%w: invalid NetSuite field", dataleaf.ErrInvalidRequest)
		}
		if nested && !slices.Contains(fields, parent) {
			projected = false
		}
		if !slices.Contains(heads, parent) {
			heads = append(heads, parent)
		}
	}
	return heads, projected, nil
}

func parseSourceTime(raw any) (time.Time, error) {
	stamp, _ := raw.(string)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", time.DateOnly} {
		if parsed, err := time.Parse(layout, stamp); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, errors.New("NetSuite returned a record without a valid modification time")
}

func cloneValues(values url.Values) url.Values {
	clone := make(url.Values, len(values))
	for k, v := range values {
		clone[k] = slices.Clone(v)
	}
	return clone
}
