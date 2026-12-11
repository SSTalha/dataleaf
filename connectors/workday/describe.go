package workday

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const learnRows = 100

func endpointURL(target credentials, resource string) string {
	return "https://" + target.host + "/ccx/api/staffing/v7/" + target.tenant + "/" + resource
}

// firstPage reads the first records of one query variant of a collection.
func (r *reader) firstPage(ctx context.Context, target credentials, resource string, extra url.Values, limit int) ([]map[string]any, error) {
	query := url.Values{"limit": {strconv.Itoa(min(limit, pageSize))}, "offset": {"0"}}
	for name, values := range extra {
		query[name] = values
	}
	var page collectionPage
	if err := r.get(ctx, target, endpointURL(target, resource)+"?"+query.Encode(), &page); err != nil {
		return nil, err
	}
	if page.Data == nil || slices.ContainsFunc(page.Data, func(row map[string]any) bool { return row == nil }) {
		return nil, errors.New("Workday returned an invalid record page")
	}
	return page.Data[:min(limit, len(page.Data))], nil
}

// Test signs in and reads one record of the first collection, which also proves the API client has its scope.
func (r *reader) Test(ctx context.Context, values map[string]string) error {
	target, err := parseCredentials(values)
	if err != nil {
		return err
	}
	first := collectionList[0]
	_, err = r.firstPage(ctx, target, first.api, first.params[0], 1)
	return err
}

// Describe lists the supported collections and learns the fields of the chosen ones from their first records
// (the recommended collection when none is chosen). Workday has no metadata call, and reads are always full.
func (r *reader) Describe(ctx context.Context, request core.DescribeRequest) (core.Catalog, error) {
	chosen := request.Resources
	if len(chosen) == 0 {
		chosen = []string{collectionList[0].api}
	}
	for _, name := range chosen {
		if _, ok := collections[name]; !ok {
			return core.Catalog{}, fmt.Errorf("%w: choose a supported Workday collection", core.ErrInvalidRequest)
		}
	}
	target, err := parseCredentials(request.Credentials)
	if err != nil {
		return core.Catalog{}, err
	}
	catalog := core.Catalog{Recommended: []string{collectionList[0].api}}
	for _, c := range collectionList {
		resource := core.Resource{
			Name: c.api, Label: c.label, Description: "Workday " + strings.ToLower(c.label) + ".",
			UniqueKeys: [][]string{{idField}}, Sync: &core.Sync{Mode: core.SyncFull},
		}
		if slices.Contains(chosen, c.api) {
			if err := r.learn(ctx, target, c, &resource); err != nil {
				return core.Catalog{}, err
			}
		}
		catalog.Resources = append(catalog.Resources, resource)
	}
	return catalog, nil
}

// learn fills the resource's fields from the first records of every query variant.
func (r *reader) learn(ctx context.Context, target credentials, c collection, resource *core.Resource) error {
	var rows []map[string]any
	for _, extra := range c.params {
		page, err := r.firstPage(ctx, target, c.api, extra, learnRows)
		if err != nil {
			return err
		}
		rows = append(rows, page...)
	}
	hash := sha256.New()
	resource.Described = true
	for _, f := range discover(rows, "Workday "+c.singular) {
		resource.Fields = append(resource.Fields, core.Field{
			Name: f.name, Label: f.name, Type: f.kind, Description: f.description,
			Identifier: f.name == idField, Recommended: f.recommended,
		})
		hash.Write([]byte(f.name + "\x00" + f.kind + "\x00"))
	}
	resource.Revision = hex.EncodeToString(hash.Sum(nil))
	return nil
}
