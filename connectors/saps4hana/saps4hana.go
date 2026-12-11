// Package saps4hana reads explicitly selected SAP S/4HANA Cloud OData V2 collections.
package saps4hana

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	recordKey       = "RecordKey"
	clientTimeout   = 120 * time.Second
	maxMetadata     = 30_000_000
	maxPageBytes    = 50_000_000
	maxAttempts     = 4
	maxRetryWait    = 10 // seconds
	maxHostLength   = 255
	maxUserLength   = 128
	metadataTTL     = 5 * time.Minute
	metadataEntries = 128
)

var (
	hostPattern    = regexp.MustCompile(`^(?:[a-z0-9-]+\.)+s4hana\.(?:cloud\.sap|ondemand\.com|sapcloud\.cn)$`)
	servicePattern = regexp.MustCompile(`^/sap/opu/odata/[A-Za-z0-9_]+/[A-Za-z0-9_]+(?:;v=[0-9]+)?$`)
	namePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type reader struct {
	client *http.Client
	mu     sync.Mutex
	cache  map[[32]byte]cachedEntity
}

// New creates an SAP S/4HANA reader with a reusable HTTP transport and metadata cache.
func New(client *http.Client) dataleaf.Reader {
	c := upstream.Client(client)
	c.Timeout = clientTimeout
	return &reader{client: c, cache: make(map[[32]byte]cachedEntity)}
}

func (r *reader) Read(ctx context.Context, request dataleaf.Request, emit func(dataleaf.Page) error) error {
	if err := request.Validate(); err != nil {
		return err
	}
	if err := enterprise.RequireFull(request); err != nil {
		return err
	}
	cut := strings.LastIndexByte(request.Resource, '/')
	if cut < 0 || !servicePattern.MatchString(request.Resource[:cut]) || !namePattern.MatchString(request.Resource[cut+1:]) {
		return fmt.Errorf("%w: enter an SAP OData V2 collection path", dataleaf.ErrInvalidRequest)
	}
	t, err := parseCredentials(request.Credentials)
	if err != nil {
		return err
	}
	spec, err := r.entity(ctx, t, request.Resource[:cut], request.Resource[cut+1:])
	if err != nil {
		return err
	}
	fields, err := selectFields(request.Fields, spec)
	if err != nil {
		return err
	}
	return r.pages(ctx, t, request, spec, fields, emit)
}

// selectFields returns the properties to $select; RecordKey adds the key properties.
func selectFields(requested []string, spec entity) ([]string, error) {
	fields := make([]string, 0, len(requested))
	composite := false
	for _, field := range requested {
		if field == recordKey {
			composite = true
			continue
		}
		if _, exists := spec.properties[field]; !exists {
			return nil, fmt.Errorf("%w: field is unavailable in this SAP collection", dataleaf.ErrInvalidRequest)
		}
		fields = append(fields, field)
	}
	if composite {
		for _, key := range spec.keys {
			if !slices.Contains(fields, key) {
				fields = append(fields, key)
			}
		}
	}
	return fields, nil
}
