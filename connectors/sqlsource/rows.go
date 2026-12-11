package sqlsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/SSTalha/dataleaf"
	mssql "github.com/microsoft/go-mssqldb"
)

// scanBatches streams rows as pages of req.BatchSize and a final complete page.
func scanBatches(ctx context.Context, rows *sql.Rows, req dataleaf.Request, emit func(dataleaf.Page) error) error {
	types, err := rows.ColumnTypes()
	if err != nil || len(types) != len(req.Fields) {
		return errors.New("database response does not match the selected fields")
	}
	databaseTypes := make([]string, len(types))
	for i, kind := range types {
		databaseTypes[i] = strings.ToUpper(kind.DatabaseTypeName())
	}
	values := make([]any, len(req.Fields))
	targets := make([]any, len(req.Fields))
	for i := range targets {
		targets[i] = &values[i]
	}
	batch := make([]map[string]any, 0, req.BatchSize)
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return safeError(ctx, "could not decode a database row")
		}
		row, err := buildRow(req.Fields, values, databaseTypes)
		if err != nil {
			return err
		}
		batch = append(batch, row)
		if len(batch) == req.BatchSize {
			if err := emit(dataleaf.Page{Rows: batch, ProjectionAtSource: true}); err != nil {
				return err
			}
			batch = make([]map[string]any, 0, req.BatchSize)
		}
	}
	if rows.Err() != nil {
		return safeError(ctx, "database read ended before completion")
	}
	return emit(dataleaf.Page{Rows: batch, Complete: true, ProjectionAtSource: true})
}

func buildRow(fields []string, values []any, databaseTypes []string) (map[string]any, error) {
	row := make(map[string]any, len(fields))
	for i, field := range fields {
		value, err := normalize(values[i], databaseTypes[i])
		if err != nil {
			return nil, err
		}
		row[field] = value
	}
	return row, nil
}

func normalize(value any, databaseType string) (any, error) {
	switch value := value.(type) {
	case []byte:
		switch databaseType {
		case "DECIMAL", "NUMERIC", "MONEY", "SMALLMONEY":
			return string(value), nil
		case "UNIQUEIDENTIFIER":
			var id mssql.UniqueIdentifier
			if err := id.Scan(value); err != nil {
				return nil, errors.New("could not decode a database identifier")
			}
			return strings.ToLower(id.String()), nil
		case "JSON", "JSONB":
			if !json.Valid(value) {
				return nil, errors.New("could not decode a database JSON value")
			}
			return json.RawMessage(value), nil
		}
	case string:
		if databaseType == "JSON" || databaseType == "JSONB" {
			if !json.Valid([]byte(value)) {
				return nil, errors.New("could not decode a database JSON value")
			}
			return json.RawMessage(value), nil
		}
	case time.Time:
		switch databaseType {
		case "DATE":
			return value.Format(time.DateOnly), nil
		case "TIME":
			return value.Format("15:04:05.999999999"), nil
		}
	}
	return value, nil
}
