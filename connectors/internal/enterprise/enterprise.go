// Package enterprise contains shared transport and record helpers for the enterprise readers.
package enterprise

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/SSTalha/dataleaf"
	"github.com/SSTalha/dataleaf/internal/upstream"
)

func VisibleASCII(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '!' || char > '~' {
			return false
		}
	}
	return true
}

func Project(raw map[string]any, fields []string, options map[string]string) map[string]any {
	row := make(map[string]any, len(fields))
	for _, field := range fields {
		head, part, nested := strings.Cut(field, ".")
		value := raw[head]
		if nested {
			parent, _ := value.(map[string]any)
			value = parent[part]
		}
		if options["type."+field] == "json" {
			if nested && value == "" {
				value = nil
			}
			row[field] = value
			continue
		}
		switch v := value.(type) {
		case map[string]any:
			if !nested {
				row[field] = v["id"]
				continue
			}
		case []any:
		case string:
			if v != "" {
				row[field] = v
				continue
			}
		default:
			row[field] = value
			continue
		}
		row[field] = nil
	}
	return row
}

func JSON(client *http.Client, request *http.Request, destination any, maxBytes int64) error {
	if request.Header.Get("Accept") == "" {
		request.Header.Set("Accept", "application/json")
	}
	body, err := upstream.Read(client, request, maxBytes)
	if err != nil {
		return err
	}
	return upstream.Decode(body, destination)
}

// RequireFull rejects checkpoints and incremental modes for full-refresh readers.
func RequireFull(r dataleaf.Request) error {
	if mode := r.Options["mode"]; len(r.Checkpoint) != 0 || (mode != "" && mode != "full") {
		return fmt.Errorf("%w: this source supports full reads only", dataleaf.ErrInvalidRequest)
	}
	return nil
}
