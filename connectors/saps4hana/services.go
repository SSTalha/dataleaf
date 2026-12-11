package saps4hana

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	catalogPath        = "/sap/opu/odata/IWFND/CATALOGSERVICE;v=2/ServiceCollection"
	catalogPrefix      = "/sap/opu/odata/IWFND/"
	maxCatalogBytes    = 20_000_000
	maxCatalogPages    = 100
	maxDescription     = 300
	catalogCacheMarker = "\x00catalog"
)

// serviceInfo is one OData service the user can read.
type serviceInfo struct{ path, name, description string }

func serviceName(path string) string {
	name := path[strings.LastIndexByte(path, '/')+1:]
	name, _, _ = strings.Cut(name, ";")
	return name
}

// services returns the services to offer: the connection's own list, or else SAP's service catalog.
func (r *reader) services(ctx context.Context, t target) ([]serviceInfo, error) {
	if len(t.services) > 0 {
		listed := make([]serviceInfo, len(t.services))
		for i, path := range t.services {
			listed[i] = serviceInfo{path: path, name: serviceName(path)}
		}
		return listed, nil
	}
	key := sha256.Sum256([]byte(strings.Join([]string{t.host, t.user, t.password, catalogCacheMarker}, "\x00")))
	r.mu.Lock()
	hit := r.cache[key]
	r.mu.Unlock()
	if time.Now().Before(hit.expires) {
		return hit.services, nil
	}
	found, err := r.readCatalog(ctx, t)
	if err != nil {
		return nil, err
	}
	r.remember(key, cachedSets{services: found, expires: time.Now().Add(metadataTTL)})
	return found, nil
}

// readCatalog pages through SAP's service catalog. A user without access to it is told by a 403.
func (r *reader) readCatalog(ctx context.Context, t target) ([]serviceInfo, error) {
	found := map[string]serviceInfo{}
	next := catalogPath + "?$format=json"
	for range maxCatalogPages {
		data, err := r.get(ctx, t, next, "application/json", maxCatalogBytes)
		var status *upstream.StatusError
		if errors.As(err, &status) && (status.Code == http.StatusForbidden || status.Code == http.StatusNotFound) {
			return nil, &upstream.StatusError{Code: http.StatusForbidden}
		}
		if err != nil {
			return nil, err
		}
		rows, link, err := parseRows(data)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			addCatalogRow(found, row)
		}
		if link == "" {
			break
		}
		if next, err = continuation(catalogPath, link); err != nil {
			return nil, err
		}
	}
	list := make([]serviceInfo, 0, len(found))
	for _, info := range found {
		list = append(list, info)
	}
	slices.SortFunc(list, func(a, b serviceInfo) int {
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	return list, nil
}

func addCatalogRow(found map[string]serviceInfo, row map[string]any) {
	raw, _ := row["ServiceUrl"].(string)
	link, err := url.Parse(raw)
	if err != nil {
		return
	}
	path := strings.TrimRight(link.Path, "/")
	if !servicePattern.MatchString(path) || strings.HasPrefix(path, catalogPrefix) {
		return
	}
	text, _ := row["Description"].(string)
	if text == "" {
		text, _ = row["Title"].(string)
	}
	if runes := []rune(text); len(runes) > maxDescription {
		text = string(runes[:maxDescription])
	}
	if _, exists := found[path]; !exists {
		found[path] = serviceInfo{path, serviceName(path), text}
	}
}
