// Package dataverse reads Dataverse objects and their native change feeds.
package dataverse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	apiPath        = "/api/data/v9.2/"
	formattedValue = "@OData.Community.Display.V1.FormattedValue"
	deltaFormat    = "dataverse_delta_v1"
	// labelSuffix asks for a column's formatted value. Limitation: a real column
	// whose logical name ends in "_label" cannot be requested.
	labelSuffix = "_label"
)

var (
	entityName = regexp.MustCompile("^[a-z][a-z0-9_]*$")
	fieldName  = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
)

type table struct {
	EntitySetName         string
	PrimaryIDAttribute    string `json:"PrimaryIdAttribute"`
	ChangeTrackingEnabled bool
}

var curated = map[string]string{
	"list_products":             "products",
	"list_teams":                "teams",
	"list_contacts":             "contacts",
	"list_users":                "systemusers",
	"list_opportunities":        "opportunities",
	"list_opportunity_products": "opportunityproducts",
	"list_accounts":             "accounts",
}

type reader struct {
	client *http.Client
	tokens tokenCache
}

// New creates a Dataverse reader with a reusable HTTP transport and token cache.
func New(client *http.Client) dataleaf.Reader {
	return &reader{client: upstream.Client(client)}
}

// projection returns the distinct base columns (request order), their sorted
// form, and whether any formatted-value label is requested.
func projection(fields []string) (selected, canonical []string, labels bool, err error) {
	for _, field := range fields {
		base := strings.TrimSuffix(field, labelSuffix)
		if !fieldName.MatchString(base) {
			return nil, nil, false, fmt.Errorf("%w: invalid Dataverse field", dataleaf.ErrInvalidRequest)
		}
		if !slices.Contains(selected, base) {
			selected = append(selected, base)
		}
		labels = labels || base != field
	}
	canonical = slices.Clone(selected)
	slices.Sort(canonical)
	return selected, canonical, labels, nil
}

func fieldsDigest(canonical []string) string {
	sum := sha256.Sum256([]byte(strings.Join(canonical, ",")))
	return hex.EncodeToString(sum[:])
}

// checkResume rejects checkpoints that cannot be used with this request.
func checkResume(request dataleaf.Request, mode, digest string) error {
	if len(request.Checkpoint) == 0 {
		return nil
	}
	if mode == "full" {
		return fmt.Errorf("%w: a full read cannot resume a checkpoint", dataleaf.ErrInvalidRequest)
	}
	format, _ := request.Checkpoint["format"].(string)
	previous, hasDigest := request.Checkpoint["fields"]
	if format != deltaFormat || (hasDigest && previous != digest) {
		return dataleaf.ErrCheckpointExpired
	}
	return nil
}

func (r *reader) Read(ctx context.Context, request dataleaf.Request, emit func(dataleaf.Page) error) error {
	if err := request.Validate(); err != nil {
		return err
	}
	t, err := credentials(request.Credentials)
	if err != nil {
		return err
	}
	mode := request.Options["mode"]
	if mode != "" && mode != "full" && mode != "change_feed" {
		return fmt.Errorf("%w: unsupported Dataverse read mode", dataleaf.ErrInvalidRequest)
	}
	selected, canonical, labels, err := projection(request.Fields)
	if err != nil {
		return err
	}
	digest := fieldsDigest(canonical)
	if err := checkResume(request, mode, digest); err != nil {
		return err
	}
	table, err := r.resolve(ctx, t, request.Resource)
	if err != nil {
		return err
	}
	tracking := table.ChangeTrackingEnabled && mode != "full"
	switch {
	case request.Key != "" && request.Key != table.PrimaryIDAttribute:
		return fmt.Errorf("%w: use the Dataverse primary ID as the sync key", dataleaf.ErrInvalidRequest)
	case !tracking && len(request.Checkpoint) > 0:
		return dataleaf.ErrCheckpointExpired
	case !tracking && mode == "change_feed":
		return fmt.Errorf("%w: Dataverse change tracking is disabled for this object", dataleaf.ErrInvalidRequest)
	}
	if tracking {
		if err := crm.RequireKey(request, table.PrimaryIDAttribute); err != nil {
			return err
		}
	}
	path := apiPath + table.EntitySetName
	query := url.Values{"$select": {strings.Join(selected, ",")}}
	if !tracking {
		query.Set("$orderby", table.PrimaryIDAttribute+" asc")
	}
	start := t.origin() + path + "?" + query.Encode()
	if len(request.Checkpoint) > 0 {
		start, _ = request.Checkpoint["url"].(string)
		if !validCheckpointLink(start, t.host, path, canonical) {
			return fmt.Errorf("%w: invalid Dataverse checkpoint link", dataleaf.ErrInvalidRequest)
		}
	}
	return r.readPages(ctx, job{t, request, path, start, digest, labels, tracking}, emit)
}

func (r *reader) resolve(ctx context.Context, t target, resource string) (table, error) {
	entity, known := curated[resource]
	if !known && (!entityName.MatchString(resource) || strings.HasPrefix(resource, "get_")) {
		return table{}, fmt.Errorf("%w: choose a Dataverse collection", dataleaf.ErrInvalidRequest)
	}
	selection := url.Values{"$select": {"EntitySetName,PrimaryIdAttribute,ChangeTrackingEnabled"}}
	filter := "LogicalName eq '" + resource + "'"
	if known {
		filter = "EntitySetName eq '" + entity + "'"
	}
	selection.Set("$filter", filter)
	var response struct{ Value []table }
	data, err := r.get(ctx, t, t.origin()+apiPath+"EntityDefinitions?"+selection.Encode(), "")
	if err != nil {
		return table{}, err
	}
	if err := upstream.Decode(data, &response); err != nil || len(response.Value) != 1 ||
		!entityName.MatchString(response.Value[0].EntitySetName) || !fieldName.MatchString(response.Value[0].PrimaryIDAttribute) {
		return table{}, errors.New("could not verify the dataverse collection and its primary id")
	}
	return response.Value[0], nil
}
