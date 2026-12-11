// Package velosity reads allowlisted Velosity operations.
package velosity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const maxPages = 100_000

type reader struct{ client *http.Client }

// New creates a Velosity reader with a reusable HTTP transport.
func New(client *http.Client) dataleaf.Reader {
	return reader{client: upstream.Client(client)}
}

func (r reader) Read(ctx context.Context, request dataleaf.Request, emit func(dataleaf.Page) error) error {
	op, key, err := plan(&request)
	if err != nil {
		return err
	}
	s := newSession(r.client, key)
	for page := 1; page <= maxPages; page++ {
		path := strings.ReplaceAll(op.path, "{page}", strconv.Itoa(page))
		data, err := s.get(ctx, op, path)
		if err != nil {
			return err
		}
		rows, err := decodeRows(op.shape, data)
		if err != nil {
			return err
		}
		for i, row := range rows {
			rows[i] = project(row, request.Fields)
		}
		for chunk := range slices.Chunk(rows, request.BatchSize) {
			if err := emit(dataleaf.Page{Rows: chunk}); err != nil {
				return err
			}
		}
		if op.shape != shapePage || len(rows) == 0 {
			return emit(dataleaf.Page{Complete: true})
		}
	}
	return errors.New("Velosity exceeded the page limit")
}

// plan validates the request: operation, key, then full-read guard and fields.
// Strict projection is unsupported because Velosity returns whole records.
func plan(request *dataleaf.Request) (operation, string, error) {
	if err := request.Validate(); err != nil {
		return operation{}, "", err
	}
	op, ok := operations[request.Resource]
	if !ok {
		return operation{}, "", fmt.Errorf("%w: choose a supported Velosity collection", dataleaf.ErrInvalidRequest)
	}
	if request.StrictProjection {
		return operation{}, "", dataleaf.ErrProjection
	}
	key := strings.TrimSpace(request.Credentials["api_key"])
	if !enterprise.VisibleASCII(key) {
		return operation{}, "", fmt.Errorf("%w: enter a printable Velosity API key", dataleaf.ErrInvalidRequest)
	}
	if err := enterprise.RequireFull(*request); err != nil {
		return operation{}, "", err
	}
	for _, field := range request.Fields {
		if _, ok := op.fields[field]; !ok {
			return operation{}, "", fmt.Errorf("%w: field is unavailable in this Velosity collection", dataleaf.ErrInvalidRequest)
		}
	}
	return op, key, nil
}

func decodeRows(s shape, data []byte) ([]map[string]any, error) {
	var rows []map[string]any
	if s == shapeRecord {
		var row map[string]any
		if err := upstream.Decode(data, &row); err != nil || row == nil {
			return nil, errors.New("Velosity returned an invalid record")
		}
		return []map[string]any{row}, nil
	}
	if err := upstream.Decode(data, &rows); err != nil || rows == nil {
		return nil, errors.New("Velosity returned an invalid collection")
	}
	if slices.ContainsFunc(rows, func(row map[string]any) bool { return row == nil }) {
		return nil, errors.New("Velosity returned an invalid record")
	}
	return rows, nil
}

func project(row map[string]any, fields []string) map[string]any {
	projected := make(map[string]any, len(fields))
	for _, field := range fields {
		if value, ok := row[field]; ok {
			projected[field] = value
		}
	}
	return projected
}
