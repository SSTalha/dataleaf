// Package hubspot reads projected CRM records from the HubSpot API.
//
// Rows are cut down to the requested fields before they are emitted, so
// ProjectionAtSource holds. In incremental mode extra properties (the
// modification time) are fetched only to track the watermark and are stripped.
package hubspot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	base             = "https://api.hubapi.com"
	format           = "hubspot_watermark_v1"
	idField          = "hs_object_id"
	searchLimit      = 10_000 // HubSpot search returns at most this many results per query
	searchPeriod     = 220 * time.Millisecond
	searchPageSize   = 200
	listPageSize     = 100
	maxFieldChars    = 6000 // joined property names must fit in one GET URL
	maxPageBytes     = 50_000_000
	maxMetadataBytes = 8_000_000
	retention        = 80 * 24 * time.Hour
)

var (
	namePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	numberPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	modifiedNames = []string{"lastmodifieddate", "hs_lastmodifieddate"}
)

type reader struct{ client *http.Client }

func New(client *http.Client) core.Reader {
	return &reader{client: upstream.Client(client)}
}

// schema maps property names to HubSpot types; modified names the
// last-modified property, or "" when the object has none.
type schema struct {
	types    map[string]string
	modified string
}

func (r *reader) schema(ctx context.Context, token, resource string) (schema, error) {
	var metadata struct {
		Results []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"results"`
	}
	err := crm.JSON(ctx, r.client, http.MethodGet, base+"/crm/v3/properties/"+resource, crm.Bearer(token), nil, maxMetadataBytes, &metadata)
	if err != nil {
		return schema{}, err
	}
	if metadata.Results == nil {
		return schema{}, errors.New("HubSpot returned incomplete property metadata")
	}
	s := schema{types: make(map[string]string, len(metadata.Results))}
	for _, field := range metadata.Results {
		if field.Name == "" {
			return schema{}, errors.New("HubSpot returned incomplete property metadata")
		}
		s.types[field.Name] = field.Type
	}
	for _, name := range modifiedNames {
		if _, ok := s.types[name]; ok {
			s.modified = name
			break
		}
	}
	return s, nil
}

// convert projects a row and turns HubSpot's string values into typed ones.
// The id stays a string so it matches the keys of deleted records.
func (s schema) convert(row map[string]any, fields []string) map[string]any {
	out := crm.Project(row, fields)
	for field, raw := range out {
		value, ok := raw.(string)
		switch {
		case !ok:
		case value == "":
			out[field] = nil
		case field == idField:
		case s.types[field] == "number" && numberPattern.MatchString(value):
			out[field] = json.Number(value)
		case s.types[field] == "bool":
			out[field] = strings.EqualFold(value, "true")
		}
	}
	return out
}

// readOptions maps the Sync.Mode name Describe reports ("watermark") to the tracking read, and reads
// in full when no mode, key or checkpoint was given (a sample has no identifier to track by).
func readOptions(request core.Request) map[string]string {
	mode := request.Options["mode"]
	switch {
	case mode == core.SyncWatermark:
		mode = "incremental"
	case mode == "" && request.Key == "" && len(request.Checkpoint) == 0:
		mode = "full"
	default:
		return request.Options
	}
	out := map[string]string{}
	for k, v := range request.Options {
		out[k] = v
	}
	out["mode"] = mode
	return out
}

func (r *reader) Read(ctx context.Context, request core.Request, emit func(core.Page) error) error {
	if err := crm.Validate(&request, namePattern, namePattern); err != nil {
		return err
	}
	request.Options = readOptions(request)
	mode, err := crm.Mode(request)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(request.Credentials["access_token"])
	if !crm.ValidToken(token) {
		return fmt.Errorf("%w: a valid HubSpot private app token is required", core.ErrInvalidRequest)
	}
	s, err := r.schema(ctx, token, request.Resource)
	if err != nil {
		return err
	}
	output := crm.NewBatch(request.BatchSize, emit)
	if mode == "full" || (s.modified == "" && len(request.Checkpoint) == 0 && mode != "incremental") {
		return r.readFull(ctx, token, request, s, output)
	}
	if s.modified == "" {
		return fmt.Errorf("%w: HubSpot object does not support incremental reads", core.ErrInvalidRequest)
	}
	return r.readIncremental(ctx, token, request, s, output)
}

func (r *reader) readFull(ctx context.Context, token string, request core.Request, s schema, output *crm.Batch) error {
	err := r.list(ctx, token, request.Resource, request.Fields, false, func(row record) error {
		return output.Add(s.convert(row.Properties, request.Fields))
	})
	if err != nil {
		return err
	}
	return output.Complete(nil)
}
