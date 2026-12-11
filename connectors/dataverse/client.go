package dataverse

import (
	"context"
	"errors"
	"net/http"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	maxResponseBytes = 50_000_000
	getAttempts      = 3
	// Dataverse throttles with long Retry-After values; the wait is still bounded by ctx.
	maxRetryWait = 60
)

func (r *reader) fetchOnce(ctx context.Context, token, address, preference string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("OData-Version", "4.0")
	request.Header.Set("OData-MaxVersion", "4.0")
	if preference != "" {
		request.Header.Set("Prefer", preference)
	}
	return upstream.Read(r.client, request, maxResponseBytes)
}

// get retries transient failures, and once more with a fresh token after a 401.
func (r *reader) get(ctx context.Context, t target, address, preference string) ([]byte, error) {
	for refreshed := false; ; refreshed = true {
		var token string
		var data []byte
		err := upstream.Retry(ctx, getAttempts, maxRetryWait, func() (err error) {
			if token, err = r.accessToken(ctx, t); err != nil {
				return err
			}
			data, err = r.fetchOnce(ctx, token, address, preference)
			return err
		})
		if err == nil {
			return data, nil
		}
		var status *upstream.StatusError
		if refreshed || !errors.As(err, &status) || status.Code != http.StatusUnauthorized {
			return nil, err
		}
		r.tokens.drop(t.cacheKey(), token)
	}
}
