// Package linear reads projected records from the Linear GraphQL API.
package linear

import (
	"context"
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
	endpoint     = "https://api.linear.app/graphql"
	format       = "linear_watermark_v1"
	modified     = "updatedAt"
	pageSize     = 100 // Linear's `first` argument
	maxPageBytes = 50_000_000
)

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type reader struct {
	client  *http.Client
	schemas schemaCache
}

func New(client *http.Client) core.Reader {
	return &reader{client: upstream.Client(client)}
}

// plan is a validated read: the columns to fetch and whether it resumes by watermark.
type plan struct {
	fields      []string // requested plus updatedAt when incremental
	incremental bool
	last        time.Time
	hash        string
}

// readOptions maps the Sync.Mode name Describe reports ("watermark") to the tracking read.
func readOptions(request core.Request) map[string]string {
	if request.Options["mode"] != core.SyncWatermark {
		return request.Options
	}
	out := map[string]string{}
	for k, v := range request.Options {
		out[k] = v
	}
	out["mode"] = "incremental"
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
	token := strings.TrimSpace(request.Credentials["api_key"])
	if !crm.ValidToken(token) {
		return fmt.Errorf("%w: a valid Linear API key is required", core.ErrInvalidRequest)
	}
	spec, err := r.describe(ctx, token, request.Resource)
	if err != nil {
		return err
	}
	started := time.Now().UTC()
	p, err := makePlan(request, mode, spec, started)
	if err != nil {
		return err
	}
	query, vars := buildQuery(request.Resource, spec, p)
	out := crm.NewBatch(request.BatchSize, emit)
	last, err := r.readPages(ctx, scan{token, request, spec, p, query, vars}, out)
	if err != nil {
		return err
	}
	var checkpoint map[string]any
	if p.incremental {
		checkpoint = crm.Checkpoint(format, p.hash, last, started)
	}
	return out.Complete(checkpoint)
}
