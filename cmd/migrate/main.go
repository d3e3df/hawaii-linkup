package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"hawaii-linkup/fixtures"
	"hawaii-linkup/internal/config"
	"hawaii-linkup/internal/repository/postgres"
	"hawaii-linkup/migrations"
)

func main() {
	withFixtures := flag.Bool("fixtures", true, "apply idempotent demo fixtures")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *withFixtures); err != nil {
		log.Printf("migrate: %v", err)
		os.Exit(1)
	}
	log.Printf("migrations applied; fixtures=%t", *withFixtures)
}

func run(ctx context.Context, withFixtures bool) error {
	settings, err := config.Load()
	if err != nil {
		return err
	}
	connectCtx, cancelConnect := context.WithTimeout(ctx, settings.DatabaseConnectTimeout)
	pool, err := postgres.NewPool(connectCtx, postgres.Config{
		DatabaseURL: settings.DatabaseURL,
		MaxConns:    settings.DatabaseMaxConns,
	})
	cancelConnect()
	if err != nil {
		return err
	}
	defer pool.Close()
	migrationCtx, cancelMigration := context.WithTimeout(ctx, settings.MigrationTimeout)
	defer cancelMigration()
	return postgres.Migrate(migrationCtx, pool, migrations.FS, fixtures.FS, withFixtures)
}
