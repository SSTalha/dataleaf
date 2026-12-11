package salesforce

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const (
	maxDefaultFields  = 100 // keeps the sync query inside Salesforce's URL length limit
	maxReferenceKinds = 16
	idField           = "Id"
	modifiedField     = "SystemModstamp"
	deletedField      = "IsDeleted"
)

//go:embed defaults.json
var defaultsJSON []byte

// standardFields are selected by default for an object with no curated list, plus every custom field.
var standardFields = []string{"Id", "Name", "OwnerId", "CreatedDate", "LastModifiedDate"}

// unselectable types cannot be selected as a plain value (compound or binary).
var unselectable = []string{"address", "location", "base64", "complexvalue", "anyType"}

var sfTypes = map[string]string{
	"int": core.TypeInteger, "double": core.TypeDecimal, "currency": core.TypeDecimal, "percent": core.TypeDecimal,
	"boolean": core.TypeBoolean, "date": core.TypeDate, "datetime": core.TypeDateTime,
}

type curated struct {
	Recommended []string
	Fields      map[string][]string // by API name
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

type sobject struct {
	Name          string `json:"name"`
	Label         string `json:"label"`
	Queryable     bool   `json:"queryable"`
	Replicateable bool   `json:"replicateable"`
	CustomSetting bool   `json:"customSetting"`
}

type sfield struct {
	Name             string   `json:"name"`
	Label            string   `json:"label"`
	Type             string   `json:"type"`
	InlineHelpText   string   `json:"inlineHelpText"`
	DeprecatedHidden bool     `json:"deprecatedAndHidden"`
	ReferenceTo      []string `json:"referenceTo"`
}

func (o sobject) title() string {
	if o.Label != "" {
		return o.Label
	}
	return o.Name
}

func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	s, err := r.session(request.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	defaults, err := loadCurated()
	if err != nil {
		return core.Catalog{}, err
	}
	objects, err := s.objects(ctx, defaults)
	if err != nil {
		return core.Catalog{}, err
	}
	chosen, err := choose(objects, request.Resources, defaults)
	if err != nil {
		return core.Catalog{}, err
	}
	catalog := core.Catalog{}
	for _, o := range objects {
		resource := core.Resource{Name: o.Name, Label: o.title()}
		if chosen[o.Name] {
			if resource, err = s.describeObject(ctx, o, objects, defaults); err != nil {
				return core.Catalog{}, err
			}
		}
		catalog.Resources = append(catalog.Resources, resource)
	}
	for _, name := range defaults.Recommended {
		if o, ok := find(objects, name); ok {
			catalog.Recommended = append(catalog.Recommended, o.Name)
		}
	}
	return catalog, nil
}

// find matches an API name ignoring case: Salesforce object names are case-insensitive, and the
// ontology's lowercase key is all a caller may have to name it.
func find(objects []sobject, name string) (sobject, bool) {
	for _, o := range objects {
		if strings.EqualFold(o.Name, name) {
			return o, true
		}
	}
	return sobject{}, false
}

// choose names the objects to describe in full: the requested ones, else the recommended set.
func choose(objects []sobject, requested []string, defaults curated) (map[string]bool, error) {
	names := requested
	if len(names) == 0 {
		for _, name := range defaults.Recommended {
			if _, ok := find(objects, name); ok {
				names = append(names, name)
			}
		}
	}
	chosen := map[string]bool{}
	for _, name := range names {
		o, ok := find(objects, name)
		if !ok {
			return nil, fmt.Errorf("%w: some chosen objects were not found", core.ErrInvalidRequest)
		}
		chosen[o.Name] = true
	}
	return chosen, nil
}

// objects lists every offered object, curated ones first. Queryable and
// replicateable drops event, feed and history objects.
func (s *session) objects(ctx context.Context, defaults curated) ([]sobject, error) {
	var payload struct {
		Objects []sobject `json:"sobjects"`
	}
	if err := s.get(ctx, apiPath+"/sobjects", maxMetaBytes, &payload); err != nil {
		return nil, err
	}
	var out []sobject
	for _, o := range payload.Objects {
		if o.Name == "" {
			return nil, errors.New("Salesforce returned an invalid object list")
		}
		if _, curated := defaults.Fields[o.Name]; curated || (o.Queryable && o.Replicateable && !o.CustomSetting) {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		_, a := defaults.Fields[out[i].Name]
		_, b := defaults.Fields[out[j].Name]
		if a != b {
			return a
		}
		return out[i].title() < out[j].title()
	})
	return out, nil
}

func (s *session) describeObject(ctx context.Context, o sobject, offered []sobject, defaults curated) (core.Resource, error) {
	var metadata struct {
		Fields []sfield `json:"fields"`
	}
	if err := s.get(ctx, apiPath+"/sobjects/"+o.Name+"/describe", maxMetaBytes, &metadata); err != nil {
		return core.Resource{}, err
	}
	var props []sfield
	for _, f := range metadata.Fields {
		if f.Name == "" {
			return core.Resource{}, errors.New("Salesforce returned incomplete object metadata")
		}
		if !slices.Contains(unselectable, f.Type) && !f.DeprecatedHidden {
			props = append(props, f)
		}
	}
	recommended := recommendedFields(o.Name, props, defaults)
	resource := core.Resource{
		Name: o.Name, Label: o.title(), Described: true, UniqueKeys: [][]string{{idField}},
		Fields: fields(props, recommended), References: references(props, recommended, offered),
		Revision: revision(props), Sync: s.syncTier(metadata.Fields, o.Name),
	}
	return resource, nil
}

// syncTier is watermark when the object has SystemModstamp, otherwise a full copy.
func (s *session) syncTier(all []sfield, name string) *core.Sync {
	has := func(field string) bool {
		return slices.ContainsFunc(all, func(f sfield) bool { return f.Name == field })
	}
	if !has(modifiedField) {
		return &core.Sync{Mode: core.SyncFull, Key: idField}
	}
	scope := fmt.Sprintf(`["%s", "%s", "%s"]`, strings.TrimPrefix(s.host, "https://"), s.id, name)
	return &core.Sync{Mode: core.SyncWatermark, Key: idField, Scope: scope, Format: format, ExplicitDeletes: has(deletedField)}
}

func recommendedFields(name string, props []sfield, defaults curated) map[string]bool {
	picked := map[string]bool{}
	if list, ok := defaults.Fields[name]; ok {
		for _, f := range props {
			picked[f.Name] = slices.Contains(list, f.Name)
		}
		return picked
	}
	count := 0
	for _, f := range props {
		if count < maxDefaultFields && (slices.Contains(standardFields, f.Name) || strings.HasSuffix(f.Name, "__c")) {
			picked[f.Name] = true
			count++
		}
	}
	return picked
}

func fields(props []sfield, recommended map[string]bool) []core.Field {
	out := make([]core.Field, 0, len(props))
	for _, f := range props {
		typ, ok := sfTypes[f.Type]
		if !ok {
			typ = core.TypeText
		}
		out = append(out, core.Field{
			Name: f.Name, Label: f.Label, Type: typ, Description: f.InlineHelpText,
			Identifier: f.Name == idField, Recommended: recommended[f.Name],
		})
	}
	return out
}

// references declares one foreign key per kind of record a recommended field can point at. The
// kinds we offer come first; the rest stay unresolved until that object is added.
func references(props []sfield, recommended map[string]bool, offered []sobject) []core.Reference {
	var out []core.Reference
	for _, f := range props {
		if !recommended[f.Name] {
			continue
		}
		targets := slices.Clone(f.ReferenceTo)
		sort.SliceStable(targets, func(i, j int) bool {
			_, a := find(offered, targets[i])
			_, b := find(offered, targets[j])
			if a != b {
				return a
			}
			return targets[i] < targets[j]
		})
		name := "belongs to"
		if f.Name == "OwnerId" {
			name = "is owned by"
		}
		for _, target := range targets[:min(len(targets), maxReferenceKinds)] {
			out = append(out, core.Reference{Name: name, Fields: []string{f.Name}, Target: target, TargetFields: []string{idField}, TargetUnique: true})
		}
	}
	return out
}

// revision changes when a field is added, removed or retyped.
func revision(props []sfield) string {
	pairs := make([][2]string, len(props))
	for i, f := range props {
		pairs[i] = [2]string{f.Name, f.Type}
	}
	data, _ := json.Marshal(pairs)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Test signs in and reads the org's API limits.
func (r *reader) Test(ctx context.Context, credentials map[string]string) error {
	s, err := r.session(credentials)
	if err != nil {
		return err
	}
	var limits map[string]any
	return s.get(ctx, apiPath+"/limits", maxMetaBytes, &limits)
}
