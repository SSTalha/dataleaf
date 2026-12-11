// Package crmtest provides an in-memory HTTP transport for connector tests.
package crmtest

import (
	"io"
	"net/http"
	"strings"
)

type Transport func(*http.Request) (int, string)

func (f Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	status, body := f(request)
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}, nil
}
