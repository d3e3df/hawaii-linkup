package postgres

import (
	"context"
	"errors"
	"fmt"

	"hawaii-linkup/migrations"
)

var ErrSchemaNotReady = errors.New("required PostgreSQL migrations are not applied")

func (s *Store) ProbeSchema(ctx context.Context) error {
	var ready bool
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) = cardinality($1::text[])
		    AND to_regclass('users') IS NOT NULL AND to_regclass('pairs') IS NOT NULL
		    AND to_regclass('reactions') IS NOT NULL AND to_regclass('matches') IS NOT NULL
		    AND to_regclass('blocks') IS NOT NULL AND to_regclass('ranking_city_activity') IS NOT NULL
		FROM schema_migrations WHERE name = ANY($1::text[])
	`, migrations.Required()).Scan(&ready)
	if err != nil {
		return fmt.Errorf("probe PostgreSQL schema: %w", databaseError(err))
	}
	if !ready {
		return ErrSchemaNotReady
	}
	return nil
}
