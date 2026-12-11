package velosity

import (
	"context"
	"fmt"
	"strings"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/core"
)

// apiKey is the printable API key from the credentials.
func apiKey(credentials map[string]string) (string, error) {
	key := strings.TrimSpace(credentials["api_key"])
	if !enterprise.VisibleASCII(key) {
		return "", fmt.Errorf("%w: enter a printable Velosity API key", core.ErrInvalidRequest)
	}
	return key, nil
}

// Test lists products, which proves the key is accepted and may read.
func (r reader) Test(ctx context.Context, credentials map[string]string) error {
	key, err := apiKey(credentials)
	if err != nil {
		return err
	}
	_, err = newSession(r.client, key).get(ctx, operations["list_products"], operations["list_products"].path)
	return err
}
