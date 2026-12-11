package linear

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

const (
	idField      = "id"
	maxMetaBytes = 1_000_000
)

// recommendedRoots are offered first and described when nothing was chosen.
var recommendedRoots = []string{"issues", "projects", "teams", "users"}

// label writes a camel-case API name as words: "issueLabels" is "Issue labels".
func label(name string) string {
	var words []rune
	runes := []rune(name)
	for i, c := range runes {
		if i > 0 && unicode.IsUpper(c) && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1])) {
			words = append(words, ' ')
		}
		words = append(words, c)
	}
	text := strings.ToLower(strings.ReplaceAll(string(words), "_", " "))
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

type root struct {
	name       string
	connection string
	args       map[string]string
}

// roots lists every object the schema offers: argument-free connections on Query.
func (r *reader) roots(ctx context.Context, token string) ([]root, error) {
	query, err := r.introspect(ctx, token, "Query")
	if err != nil {
		return nil, err
	}
	var found []root
	for _, field := range query {
		if connection, args, ok := connectionOf(field); ok {
			found = append(found, root{field.Name, connection, args})
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		a, b := slices.Index(recommendedRoots, found[i].name), slices.Index(recommendedRoots, found[j].name)
		if (a < 0) != (b < 0) {
			return a >= 0
		}
		if a >= 0 {
			return a < b
		}
		return label(found[i].name) < label(found[j].name)
	})
	return found, nil
}

func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	token, err := apiKey(request.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	roots, err := r.roots(ctx, token)
	if err != nil {
		return core.Catalog{}, err
	}
	chosen, err := choose(roots, request.Resources)
	if err != nil {
		return core.Catalog{}, err
	}
	catalog := core.Catalog{}
	organization := ""
	for _, rt := range roots {
		resource := core.Resource{Name: rt.name, Label: label(rt.name)}
		if chosen[rt.name] {
			if resource, organization, err = r.describeRoot(ctx, token, rt, organization); err != nil {
				return core.Catalog{}, err
			}
		}
		catalog.Resources = append(catalog.Resources, resource)
	}
	for _, name := range recommendedRoots {
		if _, ok := findRoot(roots, name); ok {
			catalog.Recommended = append(catalog.Recommended, name)
		}
	}
	return catalog, nil
}

func apiKey(credentials map[string]string) (string, error) {
	token := strings.TrimSpace(credentials["api_key"])
	if !crm.ValidToken(token) {
		return "", fmt.Errorf("%w: a valid Linear API key is required", core.ErrInvalidRequest)
	}
	return token, nil
}

// findRoot matches ignoring case: the ontology's key is lowercase, the API name camel case.
func findRoot(roots []root, name string) (root, bool) {
	for _, rt := range roots {
		if strings.EqualFold(rt.name, name) {
			return rt, true
		}
	}
	return root{}, false
}

func choose(roots []root, requested []string) (map[string]bool, error) {
	names := requested
	if len(names) == 0 {
		for _, name := range recommendedRoots {
			if _, ok := findRoot(roots, name); ok {
				names = append(names, name)
			}
		}
	}
	chosen := map[string]bool{}
	for _, name := range names {
		rt, ok := findRoot(roots, name)
		if !ok {
			return nil, fmt.Errorf("%w: some chosen objects were not found", core.ErrInvalidRequest)
		}
		chosen[rt.name] = true
	}
	return chosen, nil
}

func (r *reader) describeRoot(ctx context.Context, token string, rt root, organization string) (core.Resource, string, error) {
	spec, err := r.describe(ctx, token, rt.name)
	if err != nil {
		return core.Resource{}, organization, err
	}
	resource := core.Resource{
		Name: rt.name, Label: label(rt.name), Described: true, UniqueKeys: [][]string{{idField}},
		Fields: fieldsOf(spec), Revision: revision(spec),
		Sync: &core.Sync{Mode: core.SyncFull, Key: idField},
	}
	if _, hasModified := spec.columns[modified]; hasModified && spec.args["filter"] != "" {
		if organization == "" {
			if organization, err = r.organization(ctx, token); err != nil {
				return core.Resource{}, organization, err
			}
		}
		resource.Sync = &core.Sync{Mode: core.SyncWatermark, Key: idField, Format: format,
			Scope: fmt.Sprintf(`["linear", "%s", "%s"]`, organization, rt.name)}
	}
	return resource, organization, nil
}

func fieldsOf(spec object) []core.Field {
	out := make([]core.Field, 0, len(spec.order))
	for _, key := range spec.order {
		c := spec.columns[key]
		out = append(out, core.Field{
			Name: key, Type: c.typ, Description: c.description,
			Identifier: key == idField, Recommended: c.typ != core.TypeJSON,
		})
	}
	return out
}

// revision changes when a column is added, removed or retyped.
func revision(spec object) string {
	pairs := make([][2]string, len(spec.order))
	for i, key := range spec.order {
		pairs[i] = [2]string{key, spec.columns[key].typ}
	}
	data, _ := json.Marshal(pairs)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// organization is the workspace the key belongs to; asking proves the key works.
func (r *reader) organization(ctx context.Context, token string) (string, error) {
	var data struct {
		Organization struct {
			ID string `json:"id"`
		} `json:"organization"`
	}
	if err := r.graphql(ctx, token, "{ organization { id } }", nil, maxMetaBytes, &data); err != nil {
		return "", err
	}
	if data.Organization.ID == "" {
		return "", fmt.Errorf("linear returned an invalid workspace response")
	}
	return data.Organization.ID, nil
}

// Test checks that the key can reach its workspace.
func (r *reader) Test(ctx context.Context, credentials map[string]string) error {
	token, err := apiKey(credentials)
	if err != nil {
		return err
	}
	_, err = r.organization(ctx, token)
	return err
}
