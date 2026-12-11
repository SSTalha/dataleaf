package service

import (
	"encoding/json"
	"net/http"
)

// ndjson writes newline-delimited JSON frames, deferring the 200 response and its
// content type until the first frame so a failure before it can still set a status.
type ndjson struct {
	w       http.ResponseWriter
	enc     *json.Encoder
	ctl     *http.ResponseController
	started bool
}

func newNDJSON(w http.ResponseWriter) *ndjson {
	return &ndjson{w: w, enc: json.NewEncoder(w), ctl: http.NewResponseController(w)}
}

func (s *ndjson) send(f frame) error {
	if !s.started {
		s.w.Header().Set("Content-Type", "application/x-ndjson")
		s.started = true
	}
	if err := s.enc.Encode(f); err != nil {
		return err
	}
	return s.ctl.Flush()
}
