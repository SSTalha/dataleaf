package saps4hana

import (
	"fmt"
	"strings"

	"github.com/SSTalha/dataleaf"
)

type target struct{ host, origin, user, password string }

func parseCredentials(values map[string]string) (target, error) {
	host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(values["host"]), "https://"), "/")
	host = strings.ToLower(host)
	user, password := strings.TrimSpace(values["username"]), values["password"]
	if len(host) > maxHostLength || !hostPattern.MatchString(host) || user == "" || len(user) > maxUserLength || password == "" {
		return target{}, fmt.Errorf("%w: enter an SAP S/4HANA Cloud host and communication user credentials", dataleaf.ErrInvalidRequest)
	}
	first, rest, _ := strings.Cut(host, ".")
	if !strings.HasSuffix(first, "-api") {
		host = first + "-api." + rest
	}
	return target{host, "https://" + host, user, password}, nil
}
