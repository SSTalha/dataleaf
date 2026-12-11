package upstream

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestRetryWaitHandlesOnlyRetryableResponses(t *testing.T) {
	for _, tick := range []struct {
		status int
		retry  bool
	}{
		{http.StatusTooManyRequests, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusUnauthorized, false},
		{http.StatusBadRequest, false},
	} {
		got, err := RetryWait(t.Context(), &StatusError{Code: tick.status, RetryAfter: "0"}, 0, 5)
		if got != tick.retry || err != nil {
			t.Errorf("status %d: got %v, %v", tick.status, got, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := RetryWait(ctx, &StatusError{Code: http.StatusServiceUnavailable, RetryAfter: "10"}, 0, 5)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled retry error = %v", err)
	}
}
