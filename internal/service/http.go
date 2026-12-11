package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf"
)

const (
	maxBodyBytes         = 256 << 10
	readTimeout          = 15 * time.Minute
	writeDeadlineSlack   = time.Minute
	DefaultMaxConcurrent = 16
)

type request struct {
	Connector string `json:"connector"`
	dataleaf.Request
}

type frame struct {
	Type   string         `json:"type"`
	Page   *dataleaf.Page `json:"page,omitempty"`
	Error  string         `json:"error,omitempty"`
	Status int            `json:"status,omitempty"`
}

// Config configures the handler. Tokens are all accepted, which allows rotation.
type Config struct {
	Tokens        []string
	MaxConcurrent int // 0 means DefaultMaxConcurrent
	Logger        *slog.Logger
}

type server struct {
	tokens  [][sha256.Size]byte
	readers map[string]dataleaf.Reader
	slots   chan struct{}
}

// Handler exposes a credential-bearing read API for trusted callers.
func Handler(cfg Config, readers map[string]dataleaf.Reader) http.Handler {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultMaxConcurrent
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	s := &server{readers: readers, slots: make(chan struct{}, cfg.MaxConcurrent)}
	for _, token := range cfg.Tokens {
		if token != "" {
			s.tokens = append(s.tokens, sha256.Sum256([]byte(token)))
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/read", s.read)
	return logRequests(cfg.Logger, mux)
}

// ParseTokens splits a comma-separated token list.
func ParseTokens(value string) []string {
	var tokens []string
	for _, token := range strings.Split(value, ",") {
		if token = strings.TrimSpace(token); token != "" {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

func (s *server) authorized(r *http.Request) bool {
	bearer, present := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	provided := sha256.Sum256([]byte(bearer))
	match := 0
	for _, token := range s.tokens { // compare against every token: no early exit
		match |= subtle.ConstantTimeCompare(token[:], provided[:])
	}
	return present && match == 1
}

func (s *server) read(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, http.StatusUnauthorized, "valid service token required")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusServiceUnavailable, "too many concurrent reads: retry later")
		return
	}
	body, ok := decodeRequest(w, r)
	if !ok {
		return
	}
	setConnector(r, body.Connector)
	reader, ok := s.readers[body.Connector]
	if !ok {
		fail(w, http.StatusNotFound, "connector unavailable")
		return
	}
	if err := body.Validate(); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), readTimeout)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(readTimeout + writeDeadlineSlack))
	stream(ctx, w, reader, body)
}

func decodeRequest(w http.ResponseWriter, r *http.Request) (request, bool) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	var body request
	var extra any
	if err := decoder.Decode(&body); err != nil || decoder.Decode(&extra) != io.EOF {
		fail(w, http.StatusBadRequest, "invalid fetch request JSON")
		return body, false
	}
	return body, true
}

func stream(ctx context.Context, w http.ResponseWriter, reader dataleaf.Reader, body request) {
	out := newNDJSON(w)
	var terminal *dataleaf.Page
	err := reader.Read(ctx, body.Request, func(page dataleaf.Page) error {
		if terminal != nil || (page.Checkpoint != nil && !page.Complete) {
			return errors.New("invalid source completion boundary")
		}
		if body.StrictProjection && !page.ProjectionAtSource {
			return dataleaf.ErrProjection
		}
		if page.Rows == nil {
			page.Rows = []map[string]any{}
		}
		if page.Complete {
			terminal = &page
			return nil
		}
		return out.send(frame{Type: "page", Page: &page})
	})
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil && terminal != nil {
		_ = out.send(frame{Type: "page", Page: terminal})
		return
	}
	status, message := readError(err)
	if out.started {
		_ = out.send(frame{Type: "error", Error: message, Status: status})
		return
	}
	fail(w, status, message)
}
