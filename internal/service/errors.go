package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func readError(err error) (int, string) {
	var status *upstream.StatusError
	switch {
	case errors.Is(err, dataleaf.ErrInvalidRequest):
		return http.StatusUnprocessableEntity, "invalid source settings, resource, or fields"
	case errors.Is(err, dataleaf.ErrProjection):
		return http.StatusUnprocessableEntity, dataleaf.ErrProjection.Error()
	case errors.Is(err, dataleaf.ErrCheckpointExpired):
		return http.StatusConflict, dataleaf.ErrCheckpointExpired.Error()
	case errors.As(err, &status):
		return sourceStatus(status.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "source read timed out"
	default:
		return http.StatusBadGateway, "source read failed or ended before completion"
	}
}

// sourceStatus tells callers why the source refused, without echoing its body.
func sourceStatus(code int) (int, string) {
	switch code {
	case http.StatusUnauthorized:
		return http.StatusUnprocessableEntity, "source rejected the credentials"
	case http.StatusForbidden:
		return http.StatusUnprocessableEntity, "source denied access: check scopes or permissions"
	case http.StatusNotFound:
		return http.StatusUnprocessableEntity, "source object or endpoint was not found"
	case http.StatusBadRequest:
		return http.StatusUnprocessableEntity, "source rejected the request: check the selected fields"
	case http.StatusTooManyRequests:
		return http.StatusServiceUnavailable, "source rate limit reached: retry later"
	default:
		return http.StatusBadGateway, "source read failed or ended before completion"
	}
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(frame{Type: "error", Error: message, Status: status})
}
