package saps4hana

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	windowSize = 1000
	maxPages   = 100_000
)

func (r *reader) pages(ctx context.Context, t target, request dataleaf.Request, spec entity, fields []string, emit func(dataleaf.Page) error) error {
	params := url.Values{"$format": {"json"}, "$select": {strings.Join(fields, ",")}}
	if spec.pageable {
		params.Set("$top", strconv.Itoa(windowSize))
		params.Set("$orderby", strings.Join(spec.keys, ","))
		params.Set("$skip", "0")
	}
	next := request.Resource + "?" + params.Encode()
	window, offset := 0, 0
	seen := make(map[string]struct{})
	for range maxPages {
		if _, exists := seen[next]; exists {
			return errors.New("SAP repeated a continuation link")
		}
		seen[next] = struct{}{}
		data, err := r.get(ctx, t, next, "application/json", maxPageBytes)
		if err != nil {
			return err
		}
		rows, link, err := parseRows(data)
		if err != nil {
			return err
		}
		if link != "" {
			if next, err = continuation(request.Resource, link); err != nil {
				return err
			}
		}
		for i, row := range rows {
			rows[i] = record(row, request.Fields, spec)
		}
		for chunk := range slices.Chunk(rows, request.BatchSize) {
			if err := emit(dataleaf.Page{Rows: chunk, ProjectionAtSource: true}); err != nil {
				return err
			}
		}
		window += len(rows)
		if link != "" {
			continue
		}
		if !spec.pageable || window < windowSize {
			return emit(dataleaf.Page{Complete: true, ProjectionAtSource: true})
		}
		offset += window
		window = 0
		params.Set("$skip", strconv.Itoa(offset))
		next = request.Resource + "?" + params.Encode()
	}
	return errors.New("SAP exceeded the page limit")
}

// continuation rebases an SAP-provided next link onto the requested collection path.
// SAP sometimes sends an internal host, so only the decoded path and query are used.
func continuation(resource, raw string) (string, error) {
	link, err := url.Parse(raw)
	if err != nil || (link.Scheme != "" && link.Scheme != "https") || link.User != nil || link.Fragment != "" {
		return "", errors.New("SAP returned an invalid continuation link")
	}
	path := link.Path
	if path == "" {
		path = resource
	} else if !strings.HasPrefix(path, "/") {
		path = resource[:strings.LastIndexByte(resource, '/')+1] + path
	}
	if path != resource {
		return "", errors.New("SAP continuation leaves the requested collection")
	}
	if link.RawQuery == "" {
		return path, nil
	}
	return path + "?" + link.RawQuery, nil
}

func parseRows(data []byte) ([]map[string]any, string, error) {
	var envelope struct {
		Data any `json:"d"`
	}
	if err := upstream.Decode(data, &envelope); err != nil {
		return nil, "", err
	}
	var values []any
	var next string
	switch body := envelope.Data.(type) {
	case []any:
		values = body
	case map[string]any:
		values, _ = body["results"].([]any)
		next, _ = body["__next"].(string)
	}
	if values == nil {
		return nil, "", errors.New("SAP returned an invalid record collection")
	}
	rows := make([]map[string]any, 0, len(values))
	for _, item := range values {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, "", errors.New("SAP returned an invalid record")
		}
		rows = append(rows, row)
	}
	return rows, next, nil
}

func (r *reader) get(ctx context.Context, t target, path, accept string, limit int64) ([]byte, error) {
	var data []byte
	err := upstream.Retry(ctx, maxAttempts, maxRetryWait, func() error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, t.origin+path, nil)
		if err != nil {
			return err
		}
		request.SetBasicAuth(t.user, t.password)
		request.Header.Set("Accept", accept)
		data, err = upstream.Read(r.client, request, limit)
		return err
	})
	return data, err
}
