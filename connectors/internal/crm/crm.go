// Package crm contains shared request and streaming logic for CRM source readers.
package crm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

const Overlap = 5 * time.Minute

func Validate(r *dataleaf.Request, resource, field *regexp.Regexp) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if !resource.MatchString(r.Resource) {
		return fmt.Errorf("%w: invalid source object", dataleaf.ErrInvalidRequest)
	}
	for _, name := range r.Fields {
		if !field.MatchString(name) {
			return fmt.Errorf("%w: invalid source field", dataleaf.ErrInvalidRequest)
		}
	}
	return nil
}

// Mode returns the read mode: "" and "incremental" resume from a checkpoint,
// "full" always reads everything and refuses a checkpoint.
func Mode(r dataleaf.Request) (string, error) {
	switch mode := r.Options["mode"]; {
	case mode == "" || mode == "incremental":
		return mode, nil
	case mode == "full" && len(r.Checkpoint) == 0:
		return mode, nil
	case mode == "full":
		return "", fmt.Errorf("%w: a full read cannot resume from a checkpoint", dataleaf.ErrInvalidRequest)
	default:
		return "", fmt.Errorf("%w: unknown read mode", dataleaf.ErrInvalidRequest)
	}
}

// RequireKey makes change tracking possible: rows must carry the source id,
// otherwise deleted keys cannot be matched to them.
func RequireKey(r dataleaf.Request, id string) error {
	if r.Key != id || !slices.Contains(r.Fields, id) {
		return fmt.Errorf("%w: incremental reads need key %q and that field selected", dataleaf.ErrInvalidRequest, id)
	}
	return nil
}

func ValidToken(token string) bool {
	if token == "" {
		return false
	}
	for _, c := range token {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func Bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

// JSON sends one request, retrying transport failures and transient statuses.
// Upstream HTTP failures are returned as *upstream.StatusError.
func JSON(ctx context.Context, client *http.Client, method, target string, header http.Header, body []byte, maxBytes int64, destination any) error {
	return upstream.Retry(ctx, 4, 10, func() error {
		request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("%w: invalid source request", dataleaf.ErrInvalidRequest)
		}
		request.Header = header.Clone()
		request.Header.Set("Accept", "application/json")
		data, err := upstream.Read(client, request, maxBytes)
		if err != nil {
			return err
		}
		return upstream.Decode(data, destination)
	})
}

func Sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func Seen(seen map[string]struct{}, cursor string) bool {
	_, exists := seen[cursor]
	seen[cursor] = struct{}{}
	return exists
}

func Stamp(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func SourceTime(value any) (time.Time, error) {
	raw, _ := value.(string)
	if len(raw) >= 5 && (raw[len(raw)-5] == '+' || raw[len(raw)-5] == '-') && raw[len(raw)-3] != ':' {
		raw = raw[:len(raw)-2] + ":" + raw[len(raw)-2:]
	}
	return time.Parse(time.RFC3339Nano, raw)
}

func Watermark(checkpoint map[string]any, format string, fields []string, started time.Time, retention time.Duration) (time.Time, string, error) {
	sorted := slices.Clone(fields)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, ",")))
	hash := hex.EncodeToString(sum[:])
	if len(checkpoint) == 0 {
		return time.Time{}, hash, nil
	}
	if checkpoint["format"] != format {
		return time.Time{}, "", fmt.Errorf("%w: unsupported source checkpoint format", dataleaf.ErrInvalidRequest)
	}
	if saved, ok := checkpoint["fields"]; ok && saved != hash {
		return time.Time{}, "", dataleaf.ErrCheckpointExpired
	}
	raw, _ := checkpoint["since"].(string)
	since, err := time.Parse("2006-01-02T15:04:05.999999999Z", raw)
	if err != nil || !strings.Contains(raw, ".") {
		return time.Time{}, "", fmt.Errorf("%w: invalid source checkpoint timestamp", dataleaf.ErrInvalidRequest)
	}
	if retention > 0 && started.Sub(since) > retention {
		return time.Time{}, "", dataleaf.ErrCheckpointExpired
	}
	return since, hash, nil
}

// Checkpoint never lags behind started-Overlap: everything modified earlier was
// returned by this read, so an idle object must not age out of retention.
func Checkpoint(format, hash string, last, started time.Time) map[string]any {
	if floor := started.Add(-Overlap); last.Before(floor) {
		last = floor
	}
	return map[string]any{"format": format, "since": Stamp(last), "fields": hash}
}

func Project(row map[string]any, fields []string) map[string]any {
	selected := make(map[string]any, len(fields))
	for _, field := range fields {
		selected[field] = row[field]
	}
	return selected
}

type Batch struct {
	size    int
	emit    func(dataleaf.Page) error
	rows    []map[string]any
	deleted []any
}

func NewBatch(size int, emit func(dataleaf.Page) error) *Batch {
	return &Batch{size: size, emit: emit, rows: make([]map[string]any, 0, size)}
}

func (b *Batch) Add(row map[string]any) error {
	b.rows = append(b.rows, row)
	return b.flushIfFull()
}

func (b *Batch) Delete(key any) error {
	b.deleted = append(b.deleted, key)
	return b.flushIfFull()
}

func (b *Batch) flushIfFull() error {
	if len(b.rows)+len(b.deleted) < b.size {
		return nil
	}
	if err := b.emit(dataleaf.Page{Rows: b.rows, DeletedKeys: b.deleted, ProjectionAtSource: true}); err != nil {
		return err
	}
	b.rows = make([]map[string]any, 0, b.size)
	b.deleted = nil
	return nil
}

func (b *Batch) Complete(checkpoint map[string]any) error {
	return b.emit(dataleaf.Page{
		Rows: b.rows, DeletedKeys: b.deleted, Checkpoint: checkpoint, Complete: true, ProjectionAtSource: true,
	})
}
