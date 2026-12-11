package fieldglass

import (
	"context"
	"fmt"
	"strings"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/core"
)

// Test proves the API key is accepted by opening the download; nothing is read from it.
func (r *reader) Test(ctx context.Context, credentials map[string]string) error {
	apiKey := strings.TrimSpace(credentials["api_key"])
	if !enterprise.VisibleASCII(apiKey) {
		return fmt.Errorf("%w: invalid Fieldglass API key", core.ErrInvalidRequest)
	}
	response, err := r.open(ctx, apiKey)
	if err != nil {
		return err
	}
	return response.Body.Close()
}
