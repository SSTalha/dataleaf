package sqlsource

import (
	"context"
	"database/sql"
)

// session opens the source database and one connection, applying the address policy
// and the SQL Server version rule. The returned func releases both.
func (r reader) session(ctx context.Context, credentials map[string]string) (*sql.Conn, func(), error) {
	db, err := r.open(credentials)
	if err != nil {
		return nil, nil, err
	}
	connection, err := r.connect(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return connection, func() { _ = connection.Close(); _ = db.Close() }, nil
}

// Test checks that the database can be reached and a trivial query runs.
func (r reader) Test(ctx context.Context, credentials map[string]string) error {
	connection, closeAll, err := r.session(ctx, credentials)
	if err != nil {
		return err
	}
	defer closeAll()
	var one int
	if err := connection.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return safeError(ctx, "could not query the source database")
	}
	return nil
}
