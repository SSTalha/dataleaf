// Package workday reads the supported Workday staffing collections.
package workday

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	pageSize     = 100
	maxPageBytes = 50_000_000
	maxAttempts  = 3
	maxRetryWait = 10 // seconds
)

// collection is a supported Workday collection of the staffing API. Several params mean several reads whose
// results are combined: `inactive=true` on job families returns only the inactive ones.
type collection struct {
	api, label, singular string
	params               []url.Values
}

// collectionList is in the order Describe offers the collections; the first is the recommended starting set.
var collectionList = []collection{
	{"workers", "Workers", "worker", []url.Values{{"includeTerminatedWorkers": {"true"}}}},
	{"jobFamilies", "Job families", "job family", []url.Values{{}, {"inactive": {"true"}}}},
	{"jobProfiles", "Job profiles", "job profile", []url.Values{{"includeInactive": {"true"}}}},
	{"jobs", "Jobs", "job", []url.Values{{}}},
}

var collections = func() map[string][]url.Values {
	byAPI := make(map[string][]url.Values, len(collectionList))
	for _, c := range collectionList {
		byAPI[c.api] = c.params
	}
	return byAPI
}()

type reader struct {
	client *http.Client
	mu     sync.Mutex
	tokens map[[32]byte]token
}

// New creates a Workday reader that caches access tokens between reads.
func New(client *http.Client) core.Reader {
	return &reader{client: upstream.Client(client), tokens: make(map[[32]byte]token)}
}

func (r *reader) Read(ctx context.Context, req core.Request, emit func(core.Page) error) error {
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
	return emit(core.Page{Complete: true})
}

func validate(req *core.Request) ([]url.Values, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	params, ok := collections[req.Resource]
	if !ok {
		return nil, fmt.Errorf("%w: choose a supported Workday collection", core.ErrInvalidRequest)
	}
	if req.StrictProjection {
		return nil, fmt.Errorf("%w: Workday collections return all available fields", core.ErrProjection)
	}
	if err := enterprise.RequireFull(*req); err != nil {
		return nil, err
	}
	for _, field := range req.Fields {
		first, second, nested := strings.Cut(field, ".")
		if first == "" || nested && (second == "" || strings.Contains(second, ".")) {
			return nil, fmt.Errorf("%w: invalid Workday field", core.ErrInvalidRequest)
		}
	}
	return params, nil
}
