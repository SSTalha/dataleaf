package saps4hana

import (
	"fmt"
	"slices"
	"strings"

	"github.com/SSTalha/dataleaf/core"
)

type target struct {
	host, origin, user, password string
	services                     []string // the OData services the user listed; empty means read SAP's service catalog
}

func parseCredentials(values map[string]string) (target, error) {
	host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(values["host"]), "https://"), "/")
	host = strings.ToLower(host)
	user, password := strings.TrimSpace(values["username"]), values["password"]
	if len(host) > maxHostLength || !hostPattern.MatchString(host) || user == "" || len(user) > maxUserLength || password == "" {
		return target{}, fmt.Errorf("%w: enter an SAP S/4HANA Cloud host and communication user credentials", core.ErrInvalidRequest)
	}
	first, rest, _ := strings.Cut(host, ".")
	if !strings.HasSuffix(first, "-api") {
		host = first + "-api." + rest
	}
	services, err := parseServices(values["services"])
	if err != nil {
		return target{}, err
	}
	return target{host, "https://" + host, user, password, services}, nil
}

// parseServices reads the comma-separated service paths the user listed.
func parseServices(text string) ([]string, error) {
	var services []string
	for _, path := range strings.Split(text, ",") {
		path = strings.TrimSpace(path)
		switch {
		case path == "" || slices.Contains(services, path):
		case !servicePattern.MatchString(path):
			return nil, fmt.Errorf("%w: enter SAP OData V2 service paths", core.ErrInvalidRequest)
		default:
			services = append(services, path)
		}
	}
	return services, nil
}
