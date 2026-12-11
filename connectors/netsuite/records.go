package netsuite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pageSize        = 1000
	maxWorkers      = 3
	recordBatchSize = 30
	maxListBytes    = 50_000_000
	maxRecordBytes  = 50_000_000
	maxMetaBytes    = 8_000_000
)

type listing struct {
	Items   []struct{ ID any }
	HasMore bool
	Offset  int
	Count   int
}

type metadata struct {
	cursor     string
	properties map[string]struct{}
}

var errRecordGone = errors.New("NetSuite record no longer exists")
var errRecordRejected = errors.New("NetSuite rejected the record request")

// skips counts records that could not be read. Gone (404) records were
// deleted between listing and reading and are benign. Rejected (400) records
// are typically locked by a user workflow; they may still exist, so the read
// must not advance its watermark past them.
type skips struct{ gone, rejected atomic.Int64 }

// metadata returns the record's property names and modification-time field,
// cached briefly per account, token and record type.
func (r *reader) metadata(ctx context.Context, target credentials, resource string) (metadata, error) {
	key := cacheKey(target, "metadata", resource)
	if cached, ok := r.cache.get(key); ok {
		return cached.(metadata), nil
	}
	var body struct {
		Properties map[string]json.RawMessage
	}
	if err := r.get(ctx, target, recordPath+"metadata-catalog/"+resource, nil, "application/schema+json", maxMetaBytes, &body); err != nil {
		return metadata{}, err
	}
	if body.Properties == nil {
		return metadata{}, errors.New("NetSuite returned incomplete record metadata")
	}
	meta := metadata{properties: make(map[string]struct{}, len(body.Properties))}
	for name := range body.Properties {
		meta.properties[name] = struct{}{}
	}
	for _, field := range []string{"lastModifiedDate", "lastmodified"} {
		if _, ok := meta.properties[field]; ok {
			meta.cursor = field
			break
		}
	}
	r.cache.put(key, meta)
	return meta, nil
}

// dateFormat finds the account's date filter format, cached briefly.
func (r *reader) dateFormat(ctx context.Context, target credentials, resource, cursor string) (string, error) {
	key := cacheKey(target, "date", resource, cursor)
	if cached, ok := r.cache.get(key); ok {
		return cached.(string), nil
	}
	for _, format := range dateFormats {
		query := url.Values{"limit": {"1"}, "q": {cursor + ` AFTER "` + time.Now().UTC().Format(format) + `"`}}
		var page listing
		err := r.get(ctx, target, recordPath+resource, query, "", maxListBytes, &page)
		switch statusOf(err) {
		case 0:
			if err != nil {
				return "", err
			}
			r.cache.put(key, format)
			return format, nil
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			continue
		default:
			return "", err
		}
	}
	return "", errors.New("NetSuite accepted none of the supported date filter formats")
}

func (r *reader) list(ctx context.Context, target credentials, resource string, query url.Values) (listing, error) {
	var page listing
	if err := r.get(ctx, target, recordPath+resource, query, "", maxListBytes, &page); err != nil {
		return listing{}, err
	}
	if page.Items == nil || len(page.Items) > pageSize {
		return listing{}, errors.New("NetSuite returned an unexpected record list")
	}
	return page, nil
}

func idsFrom(items []struct{ ID any }) ([]string, error) {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		switch id := item.ID.(type) {
		case string:
			ids = append(ids, id)
		case json.Number:
			ids = append(ids, id.String())
		default:
			return nil, fmt.Errorf("NetSuite returned a record id of unexpected type %T", item.ID)
		}
	}
	return ids, nil
}

func (r *reader) records(ctx context.Context, target credentials, resource string, ids, fields []string, skipped *skips) ([]map[string]any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	batch := make([]map[string]any, len(ids))
	jobs := make(chan int)
	query := url.Values{"fields": {strings.Join(fields, ",")}}
	var firstErr error
	var once sync.Once
	var workers sync.WaitGroup
	for range min(maxWorkers, len(ids)) {
		workers.Go(func() {
			for index := range jobs {
				row, err := r.record(ctx, target, resource, ids[index], query)
				switch {
				case errors.Is(err, errRecordGone):
					skipped.gone.Add(1)
				case errors.Is(err, errRecordRejected):
					skipped.rejected.Add(1)
				case err != nil:
					once.Do(func() {
						firstErr = err
						cancel()
					})
					return
				default:
					batch[index] = row
				}
			}
		})
	}
send:
	for index := range ids {
		select {
		case <-ctx.Done():
			break send
		case jobs <- index:
		}
	}
	close(jobs)
	workers.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return batch, ctx.Err()
}

func (r *reader) record(ctx context.Context, target credentials, resource, id string, query url.Values) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("NetSuite returned an invalid record identifier")
	}
	var row map[string]any
	err := r.get(ctx, target, recordPath+resource+"/"+escape(id), query, "", maxRecordBytes, &row)
	switch statusOf(err) {
	case 0:
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, errors.New("NetSuite returned an invalid record")
		}
		return row, nil
	case http.StatusNotFound:
		return nil, errRecordGone
	case http.StatusBadRequest:
		return nil, errRecordRejected
	default:
		return nil, err
	}
}
