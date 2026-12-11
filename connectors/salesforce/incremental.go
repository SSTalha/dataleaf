package salesforce

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

const deletedRetention = 14 * 24 * time.Hour // Salesforce keeps deleted records this long

// tracker follows the newest SystemModstamp seen while rows are streamed.
type tracker struct {
	fields []string
	output *crm.Batch
	last   time.Time
}

func (t *tracker) advance(row map[string]any) error {
	modified, err := crm.SourceTime(row["SystemModstamp"])
	if err != nil {
		return errors.New("Salesforce returned a record without a valid modification time")
	}
	if modified.After(t.last) {
		t.last = modified
	}
	return nil
}

func (t *tracker) addRow(row map[string]any) error {
	if err := t.advance(row); err != nil {
		return err
	}
	return t.output.Add(crm.Project(row, t.fields))
}

func (t *tracker) addDeleted(row map[string]any) error {
	if err := t.advance(row); err != nil {
		return err
	}
	id, ok := row["Id"].(string)
	if !ok || id == "" {
		return errors.New("Salesforce returned a deleted record without an Id")
	}
	return t.output.Delete(id)
}

func (s *session) readIncremental(ctx context.Context, request core.Request, output *crm.Batch, canDelete bool) error {
	if err := crm.RequireKey(request, "Id"); err != nil {
		return err
	}
	started := time.Now().UTC()
	var retention time.Duration
	if canDelete {
		retention = deletedRetention
	}
	last, hash, err := crm.Watermark(request.Checkpoint, format, request.Fields, started, retention)
	if err != nil {
		return err
	}
	where := ""
	if !last.IsZero() {
		where = " WHERE SystemModstamp >= " + crm.Stamp(last.Add(-crm.Overlap))
	}
	selected := slices.Clone(request.Fields)
	if !slices.Contains(selected, "SystemModstamp") {
		selected = append(selected, "SystemModstamp")
	}
	t := &tracker{fields: request.Fields, output: output, last: last}
	query := selectRows(request.Resource, selected) + where + " ORDER BY SystemModstamp ASC"
	if err := s.query(ctx, query, false, t.addRow); err != nil {
		return err
	}
	if where != "" && canDelete {
		query := selectRows(request.Resource, []string{"Id", "SystemModstamp"}) + where + " AND IsDeleted = true"
		if err := s.query(ctx, query, true, t.addDeleted); err != nil {
			return err
		}
	}
	return output.Complete(crm.Checkpoint(format, hash, t.last, started))
}
