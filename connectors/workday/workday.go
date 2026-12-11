// Package workday reads the supported Workday staffing collections.
package workday

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	pageSize     = 100
	maxPageBytes = 50_000_000
	maxAttempts  = 3
	maxRetryWait = 10 // seconds
)

var collections = map[string][]url.Values{
	"workers":     {{"includeTerminatedWorkers": {"true"}}},
	"jobFamilies": {{}, {"inactive": {"true"}}},
	"jobProfiles": {{"includeInactive": {"true"}}},
	"jobs":        {{}},
}

type reader struct {
	client *http.Client
	mu     sync.Mutex
	tokens map[[32]byte]token
}

// New creates a Workday reader that caches access tokens between reads.
func New(client *http.Client) dataleaf.Reader {
	return &reader{client: upstream.Client(client), tokens: make(map[[32]byte]token)}
}

func (r *reader) Read(ctx context.Context, req dataleaf.Request, emit func(dataleaf.Page) error) error {
	params, err := validate(&req)
	if err != nil {
		return err
	}
	target, err := parseCredentials(req.Credentials)
	if err != nil {
		return err
	}
	for _, extra := range params {
		if err := r.readCollection(ctx, target, req, extra, emit); err != nil {
			return err
		}
	}
	return emit(dataleaf.Page{Complete: true})
}

func validate(req *dataleaf.Request) ([]url.Values, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	params, ok := collections[req.Resource]
	if !ok {
		return nil, fmt.Errorf("%w: choose a supported Workday collection", dataleaf.ErrInvalidRequest)
	}
	if req.StrictProjection {
		return nil, fmt.Errorf("%w: Workday collections return all available fields", dataleaf.ErrProjection)
	}
	if err := enterprise.RequireFull(*req); err != nil {
		return nil, err
	}
	for _, field := range req.Fields {
		first, second, nested := strings.Cut(field, ".")
		if first == "" || nested && (second == "" || strings.Contains(second, ".")) {
			return nil, fmt.Errorf("%w: invalid Workday field", dataleaf.ErrInvalidRequest)
		}
	}
	return params, nil
}
