package workday

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/SSTalha/dataleaf/connectors/internal/enterprise"
	"github.com/SSTalha/dataleaf/core"
)

const maxHostLength = 255

var (
	hostName   = regexp.MustCompile(`^[a-z0-9-]+(?:\.[a-z0-9-]+)+$`)
	tenantName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	clientName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)
)

type credentials struct {
	host, tenant, clientID, secret, refresh string
}

func parseCredentials(values map[string]string) (credentials, error) {
	host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(values["host"]), "https://"), "/")
	host = strings.ToLower(host)
	target := credentials{host,
		values["tenant"], values["client_id"],
		strings.TrimSpace(values["client_secret"]), strings.TrimSpace(values["refresh_token"]),
	}
	if !hostName.MatchString(host) || len(host) > maxHostLength ||
		!(strings.HasSuffix(host, ".workday.com") || strings.HasSuffix(host, ".myworkday.com")) ||
		!tenantName.MatchString(target.tenant) || !clientName.MatchString(target.clientID) ||
		!enterprise.VisibleASCII(target.secret) || !enterprise.VisibleASCII(target.refresh) {
		return credentials{}, fmt.Errorf("%w: invalid Workday host or API client credentials", core.ErrInvalidRequest)
	}
	return target, nil
}
