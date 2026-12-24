package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	DatabaseURL   string
	MaxConns      int32
	PingOnAcquire bool
}

func NewPool(ctx context.Context, config Config) (*pgxpool.Pool, error) {
	poolConfig, err := pgxpool.ParseConfig(config.DatabaseURL)
	if err != nil {
		return nil, errors.New("postgres: invalid DATABASE_URL")
	}
	if config.MaxConns <= 0 {
		return nil, errors.New("postgres: max connections must be positive")
	}
	poolConfig.MaxConns = config.MaxConns
	if config.PingOnAcquire {
		poolConfig.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("postgres: create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, startupPingError(ctx, err)
	}
	return pool, nil
}

func startupPingError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("postgres: startup ping: %w", ctx.Err())
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("postgres: startup ping failed (SQLSTATE %s)", pgErr.Code)
	}
	return errors.New("postgres: startup ping failed (database connection unavailable)")
}
