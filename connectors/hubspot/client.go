package hubspot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
)

type record struct {
	Properties map[string]any `json:"properties"`
	ArchivedAt any            `json:"archivedAt"`
}

type recordsPage struct {
	Results []record `json:"results"`
	Paging  struct {
		Next struct {
			After any `json:"after"`
		} `json:"next"`
	} `json:"paging"`
}

// each validates the page shape and visits its rows; list and search share it.
func (p recordsPage) each(visit func(record) error) error {
	if p.Results == nil {
		return errors.New("HubSpot returned an invalid record response")
	}
	for _, row := range p.Results {
		if row.Properties == nil {
			return errors.New("HubSpot returned an invalid record")
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return nil
}

// cursor returns the next page cursor, or "" at the end; a cursor seen before is an error.
func (p recordsPage) cursor(seen map[string]struct{}) (string, error) {
	var after string
	switch c := p.Paging.Next.After.(type) {
	case nil:
		return "", nil
	case string:
		after = c
	case json.Number:
		after = c.String()
	default:
		return "", errors.New("HubSpot returned an invalid continuation")
	}
	if after != "" && crm.Seen(seen, after) {
		return "", errors.New("HubSpot repeated a continuation")
	}
	return after, nil
}

func (r *reader) list(ctx context.Context, token, resource string, fields []string, archived bool, visit func(record) error) error {
	joined := strings.Join(fields, ",")
	if len(joined) > maxFieldChars {
		return fmt.Errorf("%w: too many fields for one HubSpot read", core.ErrInvalidRequest)
	}
	params := url.Values{"limit": {strconv.Itoa(listPageSize)}, "properties": {joined}, "archived": {strconv.FormatBool(archived)}}
	seen := make(map[string]struct{})
	for {
		var page recordsPage
		path := base + "/crm/v3/objects/" + resource + "?" + params.Encode()
		if err := crm.JSON(ctx, r.client, http.MethodGet, path, crm.Bearer(token), nil, maxPageBytes, &page); err != nil {
			return err
		}
		if err := page.each(visit); err != nil {
			return err
		}
		after, err := page.cursor(seen)
		if err != nil || after == "" {
			return err
		}
		params.Set("after", after)
	}
}

var errSearchLimit = errors.New("search result limit reached")

// search streams records modified at or after start, oldest first, and returns
// how many it visited (at most searchLimit).
func (r *reader) search(ctx context.Context, token, resource string, fields []string, modified string, start time.Time, visit func(record) error) (int, error) {
	query := map[string]any{
		"filterGroups": []map[string]any{{"filters": []map[string]string{{
			"propertyName": modified, "operator": "GTE", "value": strconv.FormatInt(start.UnixMilli(), 10),
		}}}},
		"sorts":      []map[string]string{{"propertyName": modified, "direction": "ASCENDING"}},
		"properties": fields,
		"limit":      searchPageSize,
	}
	header := crm.Bearer(token)
	header.Set("Content-Type", "application/json")
	seen := make(map[string]struct{})
	count := 0
	counted := func(row record) error {
		if err := visit(row); err != nil {
			return err
		}
		if count++; count == searchLimit {
			return errSearchLimit
		}
		return nil
	}
	for {
		if err := crm.Sleep(ctx, searchPeriod); err != nil {
			return count, err
		}
		body, err := json.Marshal(query)
		if err != nil {
			return count, err
		}
		var page recordsPage
		if err := crm.JSON(ctx, r.client, http.MethodPost, base+"/crm/v3/objects/"+resource+"/search", header, body, maxPageBytes, &page); err != nil {
			return count, err
		}
		if err := page.each(counted); err != nil {
			if errors.Is(err, errSearchLimit) {
				return count, nil
			}
			return count, err
		}
		after, err := page.cursor(seen)
		if err != nil || after == "" {
			return count, err
		}
		query["after"] = after
	}
}
