package fieldglass

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/SSTalha/dataleaf/internal/upstream"
)

var (
	errTooLarge = errors.New("source response exceeds the read limit")
	errInvalid  = errors.New("Fieldglass returned an invalid worker download")
)

// capped fails once more than its budget has been read.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errTooLarge
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)
	return n, err
}

// open starts the download, retrying transient statuses before any row is read.
func (r *reader) open(ctx context.Context, apiKey string) (*http.Response, error) {
	var response *http.Response
	err := upstream.Retry(ctx, maxAttempts, maxRetryWait, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, sandboxEndpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("apikey", apiKey)
		req.Header.Set("Accept", "application/json")
		resp, err := r.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return upstream.ErrReachSource
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			defer resp.Body.Close()
			return &upstream.StatusError{Code: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
		}
		response = resp
		return nil
	})
	return response, err
}

// download streams the "data" array of the response, calling row for each worker.
func (r *reader) download(ctx context.Context, apiKey string, row func(map[string]any) error) error {
	response, err := r.open(ctx, apiKey)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	dec := json.NewDecoder(&capped{response.Body, maxDownloadSize + 1})
	dec.UseNumber()
	err = walk(dec, func(raw map[string]any) error {
		if err := row(raw); err != nil {
			return &sinkError{err}
		}
		return nil
	})
	return classify(ctx, err)
}

// sinkError marks an error returned by the caller's row handler.
type sinkError struct{ error }

func classify(ctx context.Context, err error) error {
	var sink *sinkError
	var syntax *json.SyntaxError
	var shape *json.UnmarshalTypeError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &sink):
		return sink.error
	case errors.Is(err, errTooLarge), errors.Is(err, errInvalid), errors.Is(err, errRow):
		return err
	case errors.As(err, &syntax), errors.As(err, &shape), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("source returned invalid JSON")
	}
	return errors.New("could not read the source response")
}

var errRow = errors.New("Fieldglass returned an invalid worker record")

func walk(dec *json.Decoder, row func(map[string]any) error) error {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return orInvalid(err)
	}
	found := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		if key != "data" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
			continue
		}
		if err := rows(dec, row); err != nil {
			return err
		}
		found = true
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return orInvalid(err)
	}
	if !found {
		return errInvalid
	}
	return nil
}

func rows(dec *json.Decoder, row func(map[string]any) error) error {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return orInvalid(err) // includes data:null
	}
	for dec.More() {
		var raw map[string]any
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		if raw == nil {
			return errRow
		}
		if err := row(raw); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

func orInvalid(err error) error {
	if err != nil {
		return err
	}
	return errInvalid
}
