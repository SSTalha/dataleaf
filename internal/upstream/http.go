// Package upstream provides bounded HTTP reads shared by source adapters.
package upstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// StatusError exposes only the upstream HTTP status, without URL or body.
type StatusError struct {
	Code       int
	RetryAfter string
	Body       []byte
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("source returned HTTP %d", e.Code)
}

// Client preserves the supplied transport but prevents requests from following
// redirects. Adapters explicitly validate any continuation before using it.
func Client(base *http.Client) *http.Client {
	client := &http.Client{Timeout: 30 * time.Second}
	if base != nil {
		*client = *base
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client
}

// Read performs a request and reads at most maxBytes from a successful response.
func Read(client *http.Client, request *http.Request, maxBytes int64) ([]byte, error) {
	response, err := client.Do(request)
	if err != nil {
		if request.Context().Err() != nil {
			return nil, request.Context().Err()
		}
		return nil, ErrReachSource
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 16<<10))
		return nil, &StatusError{Code: response.StatusCode, RetryAfter: response.Header.Get("Retry-After"), Body: body}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		if request.Context().Err() != nil {
			return nil, request.Context().Err()
		}
		return nil, errors.New("could not read the source response")
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("source response exceeds the read limit")
	}
	return data, nil
}

// Decode preserves large integers and decimal text from JSON responses.
func Decode(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(destination); err != nil {
		return errors.New("source returned invalid JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("source returned invalid JSON")
	}
	return nil
}
