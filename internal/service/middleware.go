package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"time"
)

type logInfo struct{ connector string }

type logKey struct{}

// statusWriter records the status; Unwrap keeps http.ResponseController working.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// logRequests assigns a request id and logs method, path, connector, status and
// duration. It never logs bodies, headers or credentials.
func logRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := make([]byte, 8)
		_, _ = rand.Read(id)
		requestID := hex.EncodeToString(id)
		w.Header().Set("X-Request-Id", requestID)
		info := &logInfo{}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), logKey{}, info)))
		logger.Info("request", "request_id", requestID, "method", r.Method, "path", r.URL.Path,
			"connector", info.connector, "status", sw.status, "duration", time.Since(start))
	})
}

func setConnector(r *http.Request, connector string) {
	if info, ok := r.Context().Value(logKey{}).(*logInfo); ok {
		info.connector = connector
	}
}
