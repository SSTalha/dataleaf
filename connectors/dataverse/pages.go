package dataverse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	maxPages    = 100_000
	deletedType = "/$deletedEntity"
)

type payload struct {
	Rows  []map[string]any `json:"value"`
	Next  string           `json:"@odata.nextLink"`
	Delta string           `json:"@odata.deltaLink"`
}

// job is one resolved read: where to start and how to project.
type job struct {
	t        target
	request  dataleaf.Request
	path     string
	start    string
	digest   string
	labels   bool
	tracking bool
}

func (j job) prefer() string {
	preferences := []string{fmt.Sprintf("odata.maxpagesize=%d", j.request.BatchSize)}
	if j.labels {
		preferences = append(preferences, "odata.include-annotations=\""+strings.TrimPrefix(formattedValue, "@")+"\"")
	}
	if j.tracking {
		preferences = append(preferences, "odata.track-changes")
	}
	return strings.Join(preferences, ",")
}

func (r *reader) readPages(ctx context.Context, j job, emit func(dataleaf.Page) error) error {
	resumed := len(j.request.Checkpoint) > 0
	prefer := j.prefer()
	seen := make(map[string]struct{})
	next := j.start
	for index := 0; index < maxPages; index++ {
		if crm.Seen(seen, next) {
			return errors.New("dataverse repeated a continuation link")
		}
		data, err := r.get(ctx, j.t, next, prefer)
		if err != nil {
			if resumed && j.tracking && expired(err) {
				return dataleaf.ErrCheckpointExpired
			}
			return err
		}
		var body payload
		if err := upstream.Decode(data, &body); err != nil {
			return errors.New("dataverse returned an invalid record collection")
		}
		// Dataverse answers an unchanged feed with an empty object.
		if index == 0 && resumed && j.tracking && body.Rows == nil && body.Next == "" && body.Delta == "" {
			return emit(dataleaf.Page{Complete: true, Checkpoint: j.request.Checkpoint, ProjectionAtSource: true})
		}
		if body.Rows == nil {
			return errors.New("dataverse returned an invalid record collection")
		}
		if err := j.checkLinks(body); err != nil {
			return err
		}
		if err := emitRows(j, body.Rows, emit); err != nil {
			return err
		}
		if body.Next == "" {
			last := dataleaf.Page{Complete: true, ProjectionAtSource: true}
			if j.tracking {
				last.Checkpoint = map[string]any{"format": deltaFormat, "url": body.Delta, "fields": j.digest}
			}
			return emit(last)
		}
		next = body.Next
	}
	return errors.New("dataverse exceeded the page limit")
}

func (j job) checkLinks(body payload) error {
	if body.Next != "" && (body.Delta != "" || sourceLink(body.Next, j.t.host, j.path) == nil) {
		return errors.New("dataverse returned an invalid continuation link")
	}
	if body.Next == "" && j.tracking && sourceLink(body.Delta, j.t.host, j.path) == nil {
		return errors.New("dataverse ended without a valid change checkpoint")
	}
	return nil
}

func emitRows(j job, raw []map[string]any, emit func(dataleaf.Page) error) error {
	for chunk := range slices.Chunk(raw, j.request.BatchSize) {
		page := dataleaf.Page{ProjectionAtSource: true}
		for _, record := range chunk {
			if record == nil {
				return errors.New("dataverse returned an invalid record")
			}
			if context, _ := record["@odata.context"].(string); j.tracking && strings.HasSuffix(context, deletedType) {
				id, _ := record["id"].(string)
				if record["reason"] != "deleted" || !uuid.MatchString(id) {
					return errors.New("dataverse returned an invalid deletion event")
				}
				page.DeletedKeys = append(page.DeletedKeys, strings.ToLower(id))
				continue
			}
			page.Rows = append(page.Rows, projectRow(record, j.request.Fields, j.labels))
		}
		if err := emit(page); err != nil {
			return err
		}
	}
	return nil
}

// projectRow sets every requested field, nil when missing (Python's null-fill).
func projectRow(record map[string]any, fields []string, labels bool) map[string]any {
	row := make(map[string]any, len(fields))
	for _, field := range fields {
		name := field
		if labels && strings.HasSuffix(field, labelSuffix) {
			name = strings.TrimSuffix(field, labelSuffix) + formattedValue
		}
		row[field] = record[name]
	}
	return row
}
