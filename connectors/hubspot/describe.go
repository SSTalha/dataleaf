package hubspot

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	probeWorkers     = 4
	maxDefaultFields = 100 // keeps a list read's URL inside HubSpot's length limit
	maxProbeBytes    = 2_000_000
)

//go:embed defaults.json
var defaultsJSON []byte

// standardObjects are candidates: HubSpot cannot list its standard objects, so
// one is offered only when the token can read it.
var standardObjects = []string{
	"contacts", "companies", "deals", "tickets", "leads", "products", "line_items", "quotes", "orders", "invoices",
	"subscriptions", "carts", "appointments", "services", "listings", "courses", "calls", "emails", "meetings",
	"notes", "tasks",
}

// standardFields are selected by default for an object with no curated list.
var standardFields = []string{"hs_object_id", "createdate", "hs_createdate", "lastmodifieddate", "hs_lastmodifieddate"}

// curated holds the recommended objects (by API name) and their default fields.
type curated struct {
	Recommended []string
	Fields      map[string][]string
}

func loadCurated() (curated, error) {
	var file struct {
		Recommended []string `json:"recommended"`
		Objects     map[string]struct {
			API    string   `json:"api"`
			Fields []string `json:"fields"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(defaultsJSON, &file); err != nil {
		return curated{}, err
	}
	c := curated{Fields: map[string][]string{}}
	for _, o := range file.Objects {
		c.Fields[o.API] = o.Fields
	}
	for _, key := range file.Recommended {
		c.Recommended = append(c.Recommended, file.Objects[key].API)
	}
	return c, nil
}

type object struct {
	name, label, ref string
}

type property struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Defined     *bool  `json:"hubspotDefined"`
}

// label makes a standard object's type name readable ("line_items" is "Line items").
func (o object) title() string {
	text := o.label
	if text == "" {
		text = strings.ReplaceAll(o.name, "_", " ")
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	token := strings.TrimSpace(request.Credentials["access_token"])
	if !crm.ValidToken(token) {
		return core.Catalog{}, fmt.Errorf("%w: a valid HubSpot private app token is required", core.ErrInvalidRequest)
	}
	defaults, err := loadCurated()
	if err != nil {
		return core.Catalog{}, err
	}
	objects, err := r.objects(ctx, token)
	if err != nil {
		return core.Catalog{}, err
	}
	chosen, err := choose(objects, request.Resources, defaults)
	if err != nil {
		return core.Catalog{}, err
	}
	sortObjects(objects, defaults)
	catalog := core.Catalog{}
	portal := ""
	for _, o := range objects {
		resource := core.Resource{Name: o.ref, Label: o.title()}
		if chosen[o.ref] {
			if resource, portal, err = r.describeObject(ctx, token, o, defaults, portal); err != nil {
				return core.Catalog{}, err
			}
		}
		catalog.Resources = append(catalog.Resources, resource)
	}
	for _, name := range defaults.Recommended {
		if hasRef(objects, name) {
			catalog.Recommended = append(catalog.Recommended, name)
		}
	}
	return catalog, nil
}

func hasRef(objects []object, ref string) bool {
	for _, o := range objects {
		if o.ref == ref {
			return true
		}
	}
	return false
}

// choose is the set of refs to describe in full: the requested ones, or the
// recommended starting set when none were requested.
func choose(objects []object, requested []string, defaults curated) (map[string]bool, error) {
	chosen := map[string]bool{}
	names := requested
	if len(names) == 0 {
		for _, name := range defaults.Recommended {
			if hasRef(objects, name) {
				names = append(names, name)
			}
		}
	}
	for _, name := range names {
		if !hasRef(objects, name) {
			return nil, fmt.Errorf("%w: some chosen objects were not found", core.ErrInvalidRequest)
		}
		chosen[name] = true
	}
	return chosen, nil
}

// sortObjects puts the curated objects first, then orders by label.
func sortObjects(objects []object, defaults curated) {
	custom := func(o object) bool { _, ok := defaults.Fields[o.ref]; return !ok }
	sort.SliceStable(objects, func(i, j int) bool {
		a, b := objects[i], objects[j]
		if custom(a) != custom(b) {
			return custom(b)
		}
		return a.title() < b.title()
	})
}

func (r *reader) describeObject(ctx context.Context, token string, o object, defaults curated, portal string) (core.Resource, string, error) {
	var metadata struct {
		Results []property `json:"results"`
	}
	path := base + "/crm/v3/properties/" + url.PathEscape(o.ref)
	if err := crm.JSON(ctx, r.client, http.MethodGet, path, crm.Bearer(token), nil, maxMetadataBytes, &metadata); err != nil {
		return core.Resource{}, portal, err
	}
	props := metadata.Results
	for _, p := range props {
		if p.Name == "" {
			return core.Resource{}, portal, errors.New("HubSpot returned incomplete property metadata")
		}
	}
	resource := core.Resource{
		Name: o.ref, Label: o.title(), Described: true,
		Fields: fields(props, recommendedFields(o.ref, props, defaults)), UniqueKeys: [][]string{{idField}},
		Revision: revision(props),
	}
	names := map[string]bool{}
	for _, p := range props {
		names[p.Name] = true
	}
	sync := core.Sync{Mode: core.SyncFull, Key: idField}
	if modifiedProperty(names) != "" {
		if portal == "" {
			var err error
			if portal, err = r.portal(ctx, token); err != nil {
				return core.Resource{}, portal, err
			}
		}
		sync = core.Sync{Mode: core.SyncWatermark, Key: idField, Format: format, ExplicitDeletes: true,
			Scope: fmt.Sprintf(`["hubspot", "%s", "%s"]`, portal, o.ref)}
	}
	resource.Sync = &sync
	return resource, portal, nil
}

// modifiedProperty is the property that holds when a record last changed.
func modifiedProperty(names map[string]bool) string {
	for _, name := range modifiedNames {
		if names[name] {
			return name
		}
	}
	return ""
}

func recommendedFields(ref string, props []property, defaults curated) map[string]bool {
	picked := map[string]bool{}
	if list, ok := defaults.Fields[ref]; ok {
		for _, p := range props {
			picked[p.Name] = slices.Contains(list, p.Name)
		}
		return picked
	}
	count := 0
	for _, p := range props {
		custom := p.Defined != nil && !*p.Defined
		if count < maxDefaultFields && (custom || slices.Contains(standardFields, p.Name)) {
			picked[p.Name] = true
			count++
		}
	}
	return picked
}

var hubspotTypes = map[string]string{"number": core.TypeDecimal, "bool": core.TypeBoolean, "date": core.TypeDate, "datetime": core.TypeDateTime}

func fields(props []property, recommended map[string]bool) []core.Field {
	out := make([]core.Field, 0, len(props))
	for _, p := range props {
		typ, ok := hubspotTypes[p.Type]
		if !ok || p.Name == idField {
			typ = core.TypeText
		}
		out = append(out, core.Field{
			Name: p.Name, Label: p.Label, Type: typ, Description: p.Description,
			Identifier: p.Name == idField, Recommended: recommended[p.Name],
		})
	}
	return out
}

// revision changes when a property is added, removed or retyped.
func revision(props []property) string {
	pairs := make([][2]string, len(props))
	for i, p := range props {
		pairs[i] = [2]string{p.Name, p.Type}
	}
	data, _ := json.Marshal(pairs)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// objects lists what the token can read: readable standard objects and custom ones.
func (r *reader) objects(ctx context.Context, token string) ([]object, error) {
	readable := make([]bool, len(standardObjects))
	errs := make([]error, len(standardObjects))
	slots := make(chan struct{}, probeWorkers)
	var wg sync.WaitGroup
	for i, name := range standardObjects {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			readable[i], errs[i] = r.readable(ctx, token, name)
		}()
	}
	wg.Wait()
	var found []object
	for i, name := range standardObjects {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if readable[i] {
			found = append(found, object{name: name, ref: name})
		}
	}
	custom, err := r.custom(ctx, token)
	return append(found, custom...), err
}

// statusIn reports an upstream status among the given codes.
func statusIn(err error, codes ...int) bool {
	var status *upstream.StatusError
	return errors.As(err, &status) && slices.Contains(codes, status.Code)
}

// readable asks for one record; no access or no such object means not offered,
// while a bad token or any other failure still surfaces.
func (r *reader) readable(ctx context.Context, token, name string) (bool, error) {
	var page recordsPage
	err := crm.JSON(ctx, r.client, http.MethodGet, base+"/crm/v3/objects/"+name+"?limit=1", crm.Bearer(token), nil, maxProbeBytes, &page)
	if statusIn(err, http.StatusForbidden, http.StatusNotFound, http.StatusBadRequest, http.StatusUnprocessableEntity) {
		return false, nil
	}
	return err == nil, err
}

func (r *reader) custom(ctx context.Context, token string) ([]object, error) {
	var schemas struct {
		Results []struct {
			Name         string `json:"name"`
			ObjectTypeID string `json:"objectTypeId"`
			Labels       struct {
				Plural string `json:"plural"`
			} `json:"labels"`
		} `json:"results"`
	}
	err := crm.JSON(ctx, r.client, http.MethodGet, base+"/crm/v3/schemas", crm.Bearer(token), nil, maxMetadataBytes, &schemas)
	if statusIn(err, http.StatusForbidden) { // no custom-object scope: only the standard objects are visible
		return nil, nil
	}
	var out []object
	for _, s := range schemas.Results {
		if s.Name != "" && s.ObjectTypeID != "" {
			out = append(out, object{name: s.Name, label: s.Labels.Plural, ref: s.ObjectTypeID})
		}
	}
	return out, err
}

// portal is the account the token belongs to; asking proves the token works.
func (r *reader) portal(ctx context.Context, token string) (string, error) {
	var details struct {
		PortalID json.Number `json:"portalId"`
	}
	if err := crm.JSON(ctx, r.client, http.MethodGet, base+"/account-info/v3/details", crm.Bearer(token), nil, maxProbeBytes, &details); err != nil {
		return "", err
	}
	if details.PortalID == "" {
		return "", errors.New("HubSpot returned an invalid account response")
	}
	return details.PortalID.String(), nil
}

// Test checks that the token can reach the account.
func (r *reader) Test(ctx context.Context, credentials map[string]string) error {
	token := strings.TrimSpace(credentials["access_token"])
	if !crm.ValidToken(token) {
		return fmt.Errorf("%w: a valid HubSpot private app token is required", core.ErrInvalidRequest)
	}
	_, err := r.portal(ctx, token)
	return err
}
