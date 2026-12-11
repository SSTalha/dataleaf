package workday

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

type collectionPage struct {
	Data  []map[string]any
	Total *json.Number
}

// readCollection pages through one query variant of a collection.
func (r *reader) readCollection(ctx context.Context, target credentials, req dataleaf.Request, extra url.Values, emit func(dataleaf.Page) error) error {
	endpoint := "https://" + target.host + "/ccx/api/staffing/v7/" + target.tenant + "/" + req.Resource
	query := url.Values{"limit": {strconv.Itoa(pageSize)}}
	for name, values := range extra {
		query[name] = values
	}
	for offset := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		query.Set("offset", strconv.Itoa(offset))
		var page collectionPage
		if err := r.get(ctx, target, endpoint+"?"+query.Encode(), &page); err != nil {
			return err
		}
		if err := emitPage(page.Data, req, emit); err != nil {
			return err
		}
		count := len(page.Data)
		offset += count
		total, hasTotal := page.total()
		switch {
		case count == 0 && hasTotal && offset < total:
			return errors.New("Workday pagination ended before the reported total")
		case count == 0, hasTotal && offset >= total, !hasTotal && count < pageSize:
			return nil
		}
	}
}

func (p collectionPage) total() (int, bool) {
	if p.Total == nil {
		return 0, false
	}
	total, err := strconv.Atoi(p.Total.String())
	return total, err == nil
}

// emitPage validates the whole page before emitting any of its rows.
func emitPage(data []map[string]any, req dataleaf.Request, emit func(dataleaf.Page) error) error {
	if data == nil || len(data) > pageSize || slices.ContainsFunc(data, func(row map[string]any) bool { return row == nil }) {
		return errors.New("Workday returned an invalid record page")
	}
	for chunk := range slices.Chunk(data, req.BatchSize) {
		rows := make([]map[string]any, len(chunk))
		for i, raw := range chunk {
			rows[i] = enterprise.Project(raw, req.Fields, req.Options)
		}
		if err := emit(dataleaf.Page{Rows: rows}); err != nil {
			return err
		}
	}
	return nil
}

// get fetches an API page, signing in again once if Workday rejects the cached token.
func (r *reader) get(ctx context.Context, target credentials, endpoint string, dest any) error {
	for refreshed := false; ; refreshed = true {
		access, err := r.token(ctx, target)
		if err != nil {
			return err
		}
		err = upstream.Retry(ctx, maxAttempts, maxRetryWait, func() error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return errors.New("invalid Workday data endpoint")
			}
			req.Header.Set("Authorization", "Bearer "+access)
			return enterprise.JSON(r.client, req, dest, maxPageBytes)
		})
		var status *upstream.StatusError
		if !refreshed && errors.As(err, &status) && status.Code == http.StatusUnauthorized {
			r.forget(target, access)
			continue
		}
		return err
	}
}
