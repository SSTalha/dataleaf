package saps4hana

import (
	"context"
	"fmt"

	"github.com/SSTalha/dataleaf/core"
)

// Test proves the address and the user work: at least one service must describe itself. Services the user listed
// must each answer, so the one that failed is named.
func (r *reader) Test(ctx context.Context, credentials map[string]string) error {
	t, err := parseCredentials(credentials)
	if err != nil {
		return err
	}
	listed, err := r.services(ctx, t)
	if err != nil {
		return err
	}
	if len(listed) == 0 {
		return fmt.Errorf("%w: SAP lists no services for this user; enter the services to read", core.ErrInvalidRequest)
	}
	if len(t.services) == 0 {
		return nil
	}
	for _, info := range listed {
		if _, err := r.sets(ctx, t, info.path); err != nil {
			return fmt.Errorf("%s: %w", info.name, err)
		}
	}
	return nil
}
