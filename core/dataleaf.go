// Package core defines the streaming contract for field-level source readers.
package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const (
	DefaultBatchSize = 500
	MaxBatchSize     = 5000
)

var (
	ErrInvalidRequest    = errors.New("invalid fetch request")
	ErrCheckpointExpired = errors.New("source checkpoint expired. Start a fresh baseline")
	ErrProjection        = errors.New("source cannot limit the response to the selected fields")
)

// Request selects source fields. Checkpoint is the last committed source position,
// and never a cursor used to page through the current read.
type Request struct {
	Credentials      map[string]string `json:"credentials"`
	Resource         string            `json:"resource"`
	Fields           []string          `json:"fields"`
	Key              string            `json:"key,omitempty"`
	BatchSize        int               `json:"batch_size,omitempty"`
	Checkpoint       map[string]any    `json:"checkpoint,omitempty"`
	Options          map[string]string `json:"options,omitempty"`
	StrictProjection bool              `json:"strict_projection,omitempty"`
	// Limit stops the read after that many rows and marks the final page Truncated
	// when the source had more. It is for samples; a limited read has no checkpoint.
	Limit int `json:"limit,omitempty"`
}

// Page carries source rows or explicit deletes. Only a complete page may carry a
// checkpoint. ProjectionAtSource reports whether upstream applied field selection.
type Page struct {
	Rows               []map[string]any `json:"rows"`
	DeletedKeys        []any            `json:"deleted_keys,omitempty"`
	Complete           bool             `json:"complete"`
	Checkpoint         map[string]any   `json:"checkpoint,omitempty"`
	ProjectionAtSource bool             `json:"projection_at_source"`
	Truncated          bool             `json:"truncated,omitempty"`
}

// Reader streams pages synchronously and stops on cancellation or emit failure.
type Reader interface {
	Read(ctx context.Context, request Request, emit func(Page) error) error
}

// Validate checks the required common fields before a connector makes a request.
func (r *Request) Validate() error {
	if strings.TrimSpace(r.Resource) == "" || len(r.Resource) > 1024 {
		return fmt.Errorf("%w: enter a resource", ErrInvalidRequest)
	}
	if len(r.Fields) == 0 || len(r.Fields) > 512 {
		return fmt.Errorf("%w: select between 1 and 512 fields", ErrInvalidRequest)
	}
	seen := make(map[string]struct{}, len(r.Fields))
	for _, field := range r.Fields {
		if strings.TrimSpace(field) == "" || len(field) > 512 || strings.ContainsRune(field, 0) {
			return fmt.Errorf("%w: invalid source field", ErrInvalidRequest)
		}
		if _, exists := seen[field]; exists {
			return fmt.Errorf("%w: duplicate source field", ErrInvalidRequest)
		}
		seen[field] = struct{}{}
	}
	if r.BatchSize < 0 || r.BatchSize > MaxBatchSize {
		return fmt.Errorf("%w: batch size must be between 1 and %d", ErrInvalidRequest, MaxBatchSize)
	}
	if r.Limit < 0 || r.Limit > MaxLimit {
		return fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidRequest, MaxLimit)
	}
	if r.BatchSize == 0 {
		r.BatchSize = DefaultBatchSize
	}
	return nil
}
