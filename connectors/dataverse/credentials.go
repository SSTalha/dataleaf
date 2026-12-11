package dataverse

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

const maxHostLen = 255

var (
	tenantName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9.-]{0,254}$")
	// The client secret's token is sent to this host, so only Dataverse domains
	// (org.crm.dynamics.com, org.crm4.dynamics.com, org.api.crm.dynamics.com, ...) are accepted.
	hostName = regexp.MustCompile(`^(?:[a-z0-9-]+\.)+crm[0-9]*\.dynamics\.com$`)
	uuid     = regexp.MustCompile("(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")
)

type target struct{ host, tenant, clientID, secret string }

func credentials(values map[string]string) (target, error) {
	host := strings.ToLower(strings.SplitN(strings.TrimPrefix(strings.TrimSpace(values["environment_url"]), "https://"), "/", 2)[0])
	t := target{host, values["tenant_id"], values["client_id"], values["client_secret"]}
	if !hostName.MatchString(t.host) || len(t.host) > maxHostLen || !tenantName.MatchString(t.tenant) || !uuid.MatchString(t.clientID) || t.secret == "" {
		return target{}, fmt.Errorf("%w: enter a Dataverse environment, tenant, app ID and secret", core.ErrInvalidRequest)
	}
	t.clientID = strings.ToLower(t.clientID)
	return t, nil
}

func (t target) origin() string { return "https://" + t.host }
