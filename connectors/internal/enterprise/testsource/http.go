// Package testsource creates an HTTP client for connector tests without network access.
package testsource

import (
	"io"
	"net/http"
	"strings"
)

type transport func(*http.Request) (*http.Response, error)

func (fn transport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func Client(fn func(*http.Request) (int, string)) *http.Client {
	return &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		status, body := fn(req)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}
