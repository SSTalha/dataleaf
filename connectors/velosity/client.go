package velosity

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"strings"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

const (
	origin       = "https://api.velosity.one"
	maxBodyBytes = 50_000_000
	maxAttempts  = 3
	maxWaitSecs  = 5
)

// session is one read's HTTP client; its cookie jar belongs to this read's key.
type session struct {
	client *http.Client
	key    string
}

func newSession(base *http.Client, key string) *session {
	client := *base
	client.Jar, _ = cookiejar.New(nil)
	return &session{client: &client, key: key}
}

// get fetches one operation path. 429/5xx are retried by upstream.Retry; a
// single 401 clears the cookie session and re-authenticates with the API key.
func (s *session) get(ctx context.Context, op operation, path string) ([]byte, error) {
	reauthed := false
	var data []byte
	err := upstream.Retry(ctx, maxAttempts, maxWaitSecs, func() error {
		var err error
		data, err = s.request(ctx, op.method, path)
		var status *upstream.StatusError
		if !reauthed && errors.As(err, &status) && status.Code == http.StatusUnauthorized {
			reauthed = true
			s.client.Jar, _ = cookiejar.New(nil)
			data, err = s.request(ctx, op.method, path)
		}
		return err
	})
	return data, err
}

func (s *session) request(ctx context.Context, method, path string) ([]byte, error) {
	var body *strings.Reader
	if method == http.MethodPost {
		body = strings.NewReader("{}") // vendor's search endpoint uses POST for read-only listing
	} else {
		body = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, origin+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if !s.hasSessionCookies(req) {
		req.Header.Set("X-APIKEY", s.key)
	}
	return upstream.Read(s.client, req, maxBodyBytes)
}

func (s *session) hasSessionCookies(req *http.Request) bool {
	var first, second bool
	for _, cookie := range s.client.Jar.Cookies(req.URL) {
		first = first || cookie.Name == "Token1"
		second = second || cookie.Name == "Token2"
	}
	return first && second
}
