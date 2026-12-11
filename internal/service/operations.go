package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/SSTalha/dataleaf/core"
)

const operationTimeout = 90 * time.Second

var errUnsupported = errors.New("operation not supported")

type testRequest struct {
	Connector   string            `json:"connector"`
	Credentials map[string]string `json:"credentials"`
}

type describeRequest struct {
	Connector string `json:"connector"`
	core.DescribeRequest
}

type lookupRequest struct {
	Connector string `json:"connector"`
	core.LookupRequest
}

// operate runs one bounded request/response operation against a connector that
// supports it: auth, a concurrency slot, a connector, a deadline, a JSON answer.
func operate[B any, R any](s *server, w http.ResponseWriter, r *http.Request, connector func(B) string, call func(context.Context, core.Reader, B) (R, error)) {
	release, ok := s.admit(w, r)
	if !ok {
		return
	}
	defer release()
	body, ok := decode[B](w, r)
	if !ok {
		return
	}
	name := connector(body)
	setConnector(r, name)
	reader, ok := s.readers[name]
	if !ok {
		fail(w, http.StatusNotFound, "connector unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	result, err := call(ctx, reader, body)
	if errors.Is(err, errUnsupported) {
		fail(w, http.StatusNotImplemented, "this connector does not support that operation")
		return
	}
	if err != nil {
		s.log.Debug("operation failed", "error", err)
		status, message := readError(err)
		fail(w, status, message)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *server) test(w http.ResponseWriter, r *http.Request) {
	operate(s, w, r, func(b testRequest) string { return b.Connector },
		func(ctx context.Context, reader core.Reader, b testRequest) (map[string]bool, error) {
			tester, ok := reader.(core.Tester)
			if !ok {
				return nil, errUnsupported
			}
			if err := tester.Test(ctx, b.Credentials); err != nil {
				return nil, err
			}
			return map[string]bool{"ok": true}, nil
		})
}

func (s *server) describe(w http.ResponseWriter, r *http.Request) {
	operate(s, w, r, func(b describeRequest) string { return b.Connector },
		func(ctx context.Context, reader core.Reader, b describeRequest) (core.Catalog, error) {
			describer, ok := reader.(core.Describer)
			if !ok {
				return core.Catalog{}, errUnsupported
			}
			catalog, err := describer.Describe(ctx, b.DescribeRequest)
			return catalog, err
		})
}

func (s *server) lookup(w http.ResponseWriter, r *http.Request) {
	operate(s, w, r, func(b lookupRequest) string { return b.Connector },
		func(ctx context.Context, reader core.Reader, b lookupRequest) (core.LookupResult, error) {
			looker, ok := reader.(core.Looker)
			if !ok {
				return core.LookupResult{}, errUnsupported
			}
			if err := b.Validate(); err != nil {
				return core.LookupResult{}, err
			}
			result, err := looker.Lookup(ctx, b.LookupRequest)
			return result, err
		})
}
