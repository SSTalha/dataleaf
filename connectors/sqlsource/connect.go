package sqlsource

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/SSTalha/dataleaf/core"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	mssql "github.com/microsoft/go-mssqldb"
)

const (
	connectWindow      = 75 * time.Second
	firstAttemptLimit  = 25 * time.Second
	retryAttemptLimit  = 10 * time.Second
	azureResumingRetry = 10 * time.Second
	azureResumingError = 40613
	dialKeepAlive      = 30 * time.Second
)

// Session settings applied with SET LOCAL inside the read-only transaction.
var postgresTimeouts = []string{
	"SET LOCAL statement_timeout = '10min'",
	"SET LOCAL idle_in_transaction_session_timeout = '5min'",
}

var (
	errBlockedAddress     = errors.New("database host resolves to a blocked address")
	errUnsupportedVersion = errors.New("SQL Server must be version 2022 or later, Azure SQL Database, or Azure SQL Managed Instance")
)

// dialer applies the address policy to the resolved IP of every connection
// attempt, so DNS rebinding cannot bypass it.
func (r reader) dialer() *net.Dialer {
	d := &net.Dialer{KeepAlive: dialKeepAlive}
	if !r.allowPrivate {
		d.Control = denyPrivateAddress
	}
	return d
}

func denyPrivateAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errBlockedAddress
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return errBlockedAddress
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return errBlockedAddress
	}
	return nil
}

func (r reader) openPostgres(credentials map[string]string) (*sql.DB, error) {
	_, dsn, err := r.connectionURL(credentials)
	if err != nil {
		return nil, err
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("could not configure the source database connection")
	}
	config.DialFunc = r.dialer().DialContext
	return stdlib.OpenDB(*config), nil
}

func (r reader) openSQLServer(credentials map[string]string) (*sql.DB, error) {
	_, dsn, err := r.connectionURL(credentials)
	if err != nil {
		return nil, err
	}
	connector, err := mssql.NewConnector(dsn)
	if err != nil {
		return nil, errors.New("could not configure the source database connection")
	}
	connector.Dialer = r.dialer()
	return sql.OpenDB(driver.Connector(connector)), nil
}

func (r reader) connect(ctx context.Context, db *sql.DB) (*sql.Conn, error) {
	window, stop := context.WithTimeout(ctx, connectWindow)
	defer stop()
	attemptLimit := firstAttemptLimit
	for {
		connection, err := r.attempt(window, db, attemptLimit)
		if err == nil {
			return connection, nil
		}
		var sourceError mssql.Error
		switch {
		case errors.Is(err, errUnsupportedVersion):
			return nil, errUnsupportedVersion
		case errors.Is(err, errBlockedAddress):
			return nil, fmt.Errorf("%w: %w", core.ErrInvalidRequest, errBlockedAddress)
		case r.postgres || !errors.As(err, &sourceError) || sourceError.Number != azureResumingError:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// %v, not %w: the cause is for the operator's debug log only, and must not change how the error is classified.
			return nil, fmt.Errorf("could not connect to the source database: %v", err)
		}
		timer := time.NewTimer(azureResumingRetry)
		select {
		case <-window.Done():
			timer.Stop()
			return nil, safeError(ctx, "Azure SQL did not become available within the connection window")
		case <-timer.C:
			attemptLimit = retryAttemptLimit
		}
	}
}

func (r reader) attempt(window context.Context, db *sql.DB, limit time.Duration) (*sql.Conn, error) {
	ctx, cancel := context.WithTimeout(window, limit)
	defer cancel()
	connection, err := db.Conn(ctx)
	if err == nil && !r.postgres {
		err = requireSQLServerVersion(ctx, connection)
	}
	if err != nil {
		if connection != nil {
			_ = connection.Close()
		}
		return nil, err
	}
	return connection, nil
}

func requireSQLServerVersion(ctx context.Context, connection *sql.Conn) error {
	var edition, major sql.NullInt64
	err := connection.QueryRowContext(ctx, "SELECT CAST(SERVERPROPERTY('EngineEdition') AS int), CAST(SERVERPROPERTY('ProductMajorVersion') AS int)").Scan(&edition, &major)
	if err != nil {
		return err
	}
	return checkVersion(edition.Int64, major.Int64)
}

// checkVersion allows Azure SQL Database (5), Managed Instance (8) or 2022+ (16).
func checkVersion(edition, major int64) error {
	if edition == 5 || edition == 8 || major >= 16 {
		return nil
	}
	return errUnsupportedVersion
}
