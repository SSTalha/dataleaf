package dataverse

import (
	"context"
	"net/url"
)

// Test signs in and asks Dataverse who the application user is.
func (r *reader) Test(ctx context.Context, values map[string]string) error {
	t, err := credentials(values)
	if err != nil {
		return err
	}
	_, err = r.get(ctx, t, t.origin()+apiPath+"WhoAmI?"+url.Values{}.Encode(), "")
	return err
}
