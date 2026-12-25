//go:build integration

package postgres

import (
	"errors"
	"testing"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

func TestCommitRejectedByDeferredUniqueConstraint(t *testing.T) {
	pool := newIntegrationPool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `CREATE TABLE commit_test (id integer UNIQUE DEFERRABLE INITIALLY DEFERRED)`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollback(ctx, tx)
	if _, err := tx.Exec(ctx, `INSERT INTO commit_test VALUES (1), (1)`); err != nil {
		t.Fatalf("insert before commit: %v", err)
	}
	err = commit(ctx, tx)
	if !errors.Is(err, domainerrors.ErrCommitRejected) {
		t.Fatalf("commit error = %v, want %v", err, domainerrors.ErrCommitRejected)
	}
	assertPostgresError(t, err, "23505", "commit_test_id_key")

	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM commit_test`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("persisted rows = %d, want 0", rows)
	}
}
