// Package sqlsource reads a projected set of columns from PostgreSQL and SQL Server.
package sqlsource

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/SSTalha/dataleaf/core"
)

// allowPrivateEnv controls whether database hosts may resolve to loopback,
// link-local (including cloud metadata) or private addresses. Default: allowed.
const allowPrivateEnv = "DATALEAF_ALLOW_PRIVATE"

type reader struct {
	postgres     bool
	allowPrivate bool
}

// Postgres returns a PostgreSQL source reader.
func Postgres() core.Reader {
	return reader{postgres: true, allowPrivate: allowPrivateFromEnv()}
}

// SQLServer returns an Azure SQL and SQL Server source reader.
func SQLServer() core.Reader {
	return reader{allowPrivate: allowPrivateFromEnv()}
}

// allowPrivateFromEnv defaults to true because private databases are a supported
// use case. Set DATALEAF_ALLOW_PRIVATE=false to block them.
func allowPrivateFromEnv() bool {
	return os.Getenv(allowPrivateEnv) != "false"
}

func (r reader) Read(ctx context.Context, req core.Request, emit func(core.Page) error) error {
	if err := req.Validate(); err != nil {
		return err
	}
	if len(req.Checkpoint) != 0 || (req.Options["mode"] != "" && req.Options["mode"] != "full") {
		return fmt.Errorf("%w: this database reader runs a full read", core.ErrInvalidRequest)
	}
	statement, err := r.selectStatement(req.Resource, req.Fields)
	if err != nil {
		return err
	}
	db, err := r.open(req.Credentials)
	if err != nil {
		return err
	}
	defer db.Close()
	connection, err := r.connect(ctx, db)
	if err != nil {
		return err
	}
	defer connection.Close()
	rows, done, err := r.query(ctx, connection, statement)
	if err != nil {
		return err
	}
	defer done()
	defer rows.Close()
	return scanBatches(ctx, rows, req, emit)
}

// open configures a single-connection pool whose dialer enforces the address policy.
func (r reader) open(credentials map[string]string) (*sql.DB, error) {
	var db *sql.DB
	var err error
	if r.postgres {
		db, err = r.openPostgres(credentials)
	} else {
		db, err = r.openSQLServer(credentials)
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

// query runs the statement; for PostgreSQL inside a read-only transaction with
// server-side timeouts. done releases the transaction.
func (r reader) query(ctx context.Context, connection *sql.Conn, statement string, args ...any) (*sql.Rows, func(), error) {
	if !r.postgres {
		rows, err := connection.QueryContext(ctx, statement, args...)
		if err != nil {
			return nil, nil, safeError(ctx, "could not read the selected database fields")
		}
		return rows, func() {}, nil
	}
	transaction, err := connection.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, safeError(ctx, "could not open a read-only PostgreSQL transaction")
	}
	for _, setting := range postgresTimeouts {
		if _, err := transaction.ExecContext(ctx, setting); err != nil {
			_ = transaction.Rollback()
			return nil, nil, safeError(ctx, "could not configure PostgreSQL session timeouts")
		}
	}
	rows, err := transaction.QueryContext(ctx, statement, args...)
	if err != nil {
		_ = transaction.Rollback()
		return nil, nil, safeError(ctx, "could not read the selected database fields")
	}
	return rows, func() { _ = transaction.Rollback() }, nil
}

func safeError(ctx context.Context, message string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New(message)
}
