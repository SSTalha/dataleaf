// Package fieldglass reads the Active Worker Download from SAP Fieldglass.
package fieldglass

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	// sandboxEndpoint is the only Fieldglass API host Python supports; it has no environment setting.
	sandboxEndpoint = "https://sandbox.api.sap.com/fieldglass/api/vc/connector/Active%20Worker%20Download"
	// downloadTimeout covers the whole streamed download, which can be large.
	downloadTimeout = 120 * time.Second
	maxDownloadSize = 50_000_000
	maxAttempts     = 3
	maxRetryWait    = 5 // seconds
)

type reader struct {
	client *http.Client
}

// New creates a Fieldglass reader.
func New(client *http.Client) core.Reader {
	c := upstream.Client(client)
	c.Timeout = downloadTimeout
	return &reader{client: c}
}

func (r *reader) Read(ctx context.Context, req core.Request, emit func(core.Page) error) error {
	if err := req.Validate(); err != nil {
		return err
	}
	if req.Resource != "active_workers" {
		return fmt.Errorf("%w: choose the Fieldglass active_workers resource", core.ErrInvalidRequest)
	}
	if req.StrictProjection {
		return fmt.Errorf("%w: Fieldglass sends the entire download", core.ErrProjection)
	}
	if err := enterprise.RequireFull(req); err != nil {
		return err
	}
	headers := make([]string, len(req.Fields))
	for i, field := range req.Fields {
		header, ok := workerFields[field]
		if !ok {
			return fmt.Errorf("%w: unsupported Fieldglass field", core.ErrInvalidRequest)
		}
		headers[i] = header
	}
	apiKey := strings.TrimSpace(req.Credentials["api_key"])
	if !enterprise.VisibleASCII(apiKey) {
		return fmt.Errorf("%w: invalid Fieldglass API key", core.ErrInvalidRequest)
	}
	var batch []map[string]any
	err := r.download(ctx, apiKey, func(raw map[string]any) error {
		row := make(map[string]any, len(headers))
		for i, header := range headers {
			row[req.Fields[i]] = raw[header]
		}
		if batch = append(batch, row); len(batch) < req.BatchSize {
			return nil
		}
		rows := batch
		batch = nil
		return emit(core.Page{Rows: rows})
	})
	if err != nil {
		return err
	}
	if len(batch) > 0 {
		if err := emit(core.Page{Rows: batch}); err != nil {
			return err
		}
	}
	return emit(core.Page{Complete: true})
}
