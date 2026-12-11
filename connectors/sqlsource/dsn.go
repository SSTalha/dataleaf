package sqlsource

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/SSTalha/dataleaf"
)

// postgresSSLModes are the standard libpq values. The default is verify-full;
// the optional `sslmode` credential may relax it deliberately.
var postgresSSLModes = map[string]bool{
	"disable": true, "allow": true, "prefer": true, "require": true, "verify-ca": true, "verify-full": true,
}

const defaultSSLMode = "verify-full"

func (r reader) selectStatement(resource string, fields []string) (string, error) {
	index := strings.LastIndexByte(resource, '.')
	if index <= 0 || index == len(resource)-1 || strings.ContainsRune(resource, 0) {
		return "", fmt.Errorf("%w: database resource must be schema.table", dataleaf.ErrInvalidRequest)
	}
	columns := make([]string, len(fields))
	for i, field := range fields {
		columns[i] = r.quote(field)
	}
	return "SELECT " + strings.Join(columns, ", ") + " FROM " + r.quote(resource[:index]) + "." + r.quote(resource[index+1:]), nil
}

func (r reader) quote(name string) string {
	if r.postgres {
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	}
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}

func (r reader) connectionURL(credentials map[string]string) (driver, uri string, err error) {
	host, port := credentials["server"], credentials["port"]
	database, username, password := credentials["database"], credentials["username"], credentials["password"]
	if host == "" || database == "" || username == "" || (!r.postgres && password == "") {
		return "", "", fmt.Errorf("%w: enter the database connection settings", dataleaf.ErrInvalidRequest)
	}
	var instance string
	if r.postgres {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	} else if host, port, instance, err = parseSQLServerHost(host, port); err != nil {
		return "", "", err
	}
	if err := validateHostPort(host, port); err != nil {
		return "", "", err
	}
	if r.postgres {
		return postgresURL(host, port, database, username, password, credentials["sslmode"])
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	// ApplicationIntent=ReadOnly routes to a readable secondary where available. It
	// does not make the session read-only: use read-only credentials.
	params := url.Values{"database": {database}, "encrypt": {"true"}, "TrustServerCertificate": {"false"}, "ApplicationIntent": {"ReadOnly"}}
	endpoint := url.URL{Scheme: "sqlserver", User: url.UserPassword(username, password), Host: host, RawQuery: params.Encode()}
	if instance != "" {
		endpoint.Path = "/" + instance
	}
	return "sqlserver", endpoint.String(), nil
}

// parseSQLServerHost accepts `tcp:host,port`, `host\instance` and bracketed IPv6.
func parseSQLServerHost(server, port string) (host, outPort, instance string, err error) {
	host = strings.TrimPrefix(server, "tcp:")
	var hasPort bool
	if port == "" {
		host, port, hasPort = strings.Cut(host, ",")
	}
	host, instance, _ = strings.Cut(host, "\\")
	if hasPort && port == "" {
		return "", "", "", fmt.Errorf("%w: invalid database port", dataleaf.ErrInvalidRequest)
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return host, port, instance, nil
}

func validateHostPort(host, port string) error {
	if host == "" || (net.ParseIP(host) == nil && strings.ContainsAny(host, "/\\,:%?#@[] \t\r\n")) {
		return fmt.Errorf("%w: invalid database server", dataleaf.ErrInvalidRequest)
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%w: invalid database port", dataleaf.ErrInvalidRequest)
		}
	}
	return nil
}

func postgresURL(host, port, database, username, password, sslmode string) (string, string, error) {
	if sslmode == "" {
		sslmode = defaultSSLMode
	}
	if !postgresSSLModes[sslmode] {
		return "", "", fmt.Errorf("%w: invalid sslmode", dataleaf.ErrInvalidRequest)
	}
	if port == "" {
		port = "5432"
	}
	endpoint := url.URL{
		Scheme: "postgres", User: url.UserPassword(username, password),
		Host: net.JoinHostPort(host, port), Path: "/" + database, RawPath: "/" + url.PathEscape(database),
		RawQuery: "timezone=UTC&connect_timeout=25&sslmode=" + sslmode,
	}
	return "pgx", endpoint.String(), nil
}
