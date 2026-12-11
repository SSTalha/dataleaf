package linear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/SSTalha/dataleaf/connectors/internal/crm"
	"github.com/SSTalha/dataleaf/core"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

type graphqlError struct {
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

type graphqlReply struct {
	Data   json.RawMessage `json:"data"`
	Errors []graphqlError  `json:"errors"`
}

// classify maps Linear's GraphQL error codes to errors the service understands
// (*upstream.StatusError for auth and limits, ErrInvalidRequest for bad queries).
func classify(problems []graphqlError) error {
	for _, problem := range problems {
		switch problem.Extensions.Code {
		case "AUTHENTICATION_ERROR":
			return &upstream.StatusError{Code: http.StatusUnauthorized}
		case "FORBIDDEN":
			return &upstream.StatusError{Code: http.StatusForbidden}
		case "RATELIMITED":
			return &upstream.StatusError{Code: http.StatusTooManyRequests}
		case "GRAPHQL_VALIDATION_FAILED", "BAD_USER_INPUT", "INVALID_INPUT":
			return fmt.Errorf("%w: linear rejected the query", core.ErrInvalidRequest)
		}
	}
	return nil
}

// graphql runs one query. crm.JSON is the only retry layer; Linear signals
// auth, permission and rate limits in the body, often under HTTP 400.
func (r *reader) graphql(ctx context.Context, token, query string, vars map[string]any, maxBytes int64, target any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	header := http.Header{"Authorization": {token}, "Content-Type": {"application/json"}}
	var reply graphqlReply
	if err := crm.JSON(ctx, r.client, http.MethodPost, endpoint, header, body, maxBytes, &reply); err != nil {
		var status *upstream.StatusError
		if errors.As(err, &status) {
			var failed graphqlReply
			if upstream.Decode(status.Body, &failed) == nil {
				if mapped := classify(failed.Errors); mapped != nil {
					return mapped
				}
			}
		}
		return err
	}
	if mapped := classify(reply.Errors); mapped != nil {
		return mapped
	}
	if len(reply.Errors) != 0 || len(reply.Data) == 0 || string(reply.Data) == "null" {
		return errors.New("linear could not complete the query")
	}
	return upstream.Decode(reply.Data, target)
}
