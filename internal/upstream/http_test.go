package upstream

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDoesNotFollowRedirects(t *testing.T) {
	calls := 0
	client := Client(&http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: 302,
			Header:     http.Header{"Location": {"https://other.example/redirect"}},
			Body:       io.NopCloser(strings.NewReader("secret upstream body")),
		}, nil
	})})
	req, err := http.NewRequest(http.MethodGet, "https://source.example/data", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Read(client, req, 64)
	var status *StatusError
	if !errors.As(err, &status) || status.Code != 302 || calls != 1 || strings.Contains(err.Error(), "secret") {
		t.Fatalf("got %v after %d requests", err, calls)
	}
}

func TestBoundsSuccessfulResponses(t *testing.T) {
	client := Client(&http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("12345"))}, nil
	})})
	req, err := http.NewRequest(http.MethodGet, "https://source.example/data", nil)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := Read(client, req, 4); err == nil {
		t.Fatalf("expected a limit error, got %s", data)
	}
}
