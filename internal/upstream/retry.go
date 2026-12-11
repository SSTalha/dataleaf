package upstream

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// ErrReachSource marks a transport failure; RetryWait treats it as retryable.
var ErrReachSource = errors.New("could not reach the source")

// RetryWait waits before retrying a transport failure or a transient source
// status. Retry-After seconds and exponential backoff are both capped.
func RetryWait(ctx context.Context, err error, attempt, maxSeconds int) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil || maxSeconds < 1 || attempt < 0 {
		return false, nil
	}
	seconds := min(1<<min(attempt, 30), maxSeconds)
	var status *StatusError
	if errors.As(err, &status) {
		switch status.Code {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		default:
			return false, nil
		}
		if retryAfter, parseErr := strconv.ParseUint(status.RetryAfter, 10, 64); parseErr == nil {
			seconds = int(min(retryAfter, uint64(maxSeconds)))
		}
	} else if !errors.Is(err, ErrReachSource) {
		return false, nil
	}
	if seconds == 0 {
		return true, nil
	}
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return true, ctx.Err()
	case <-timer.C:
		return true, nil
	}
}

// Retry runs fn up to attempts times, waiting between tries only for transport
// failures and transient statuses. maxSeconds caps each wait.
func Retry(ctx context.Context, attempts, maxSeconds int, fn func() error) error {
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if err = fn(); err == nil {
			return nil
		}
		if attempt == attempts-1 {
			break
		}
		retry, waitErr := RetryWait(ctx, err, attempt, maxSeconds)
		if waitErr != nil {
			return waitErr
		}
		if !retry {
			break
		}
	}
	return err
}
