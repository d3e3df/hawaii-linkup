package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

type commitTxStub struct {
	pgx.Tx
	err error
}

func (tx commitTxStub) Commit(context.Context) error {
	return tx.err
}

type commitBeforeSendError struct{ error }

func (err commitBeforeSendError) SafeToRetry() bool { return true }
func (err commitBeforeSendError) Unwrap() error     { return err.error }

func TestCommitClassifiesOutcome(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want error
	}{
		{"success", nil, nil},
		{"unique violation", &pgconn.PgError{Code: "23505"}, domainerrors.ErrCommitRejected},
		{"server cancellation", &pgconn.PgError{Code: "57014"}, domainerrors.ErrCommitRejected},
		{"schema rejected commit", &pgconn.PgError{Code: "42P01"}, domainerrors.ErrCommitRejected},
		{"rollback tag", fmt.Errorf("wrapped: %w", pgx.ErrTxCommitRollback), domainerrors.ErrCommitRejected},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, domainerrors.ErrTransactionRetryable},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, domainerrors.ErrTransactionRetryable},
		{"transaction resolution unknown", &pgconn.PgError{Code: "08007"}, domainerrors.ErrCommitUnconfirmed},
		{"statement completion unknown", &pgconn.PgError{Code: "40003"}, domainerrors.ErrCommitUnconfirmed},
		{"server connection failure", &pgconn.PgError{Code: "08006"}, domainerrors.ErrCommitUnconfirmed},
		{"server shutdown", &pgconn.PgError{Code: "57P01", Severity: "FATAL"}, domainerrors.ErrCommitUnconfirmed},
		{"fatal server error", &pgconn.PgError{Code: "XX000", SeverityUnlocalized: "FATAL"}, domainerrors.ErrCommitUnconfirmed},
		{"lost response", io.EOF, domainerrors.ErrCommitUnconfirmed},
		{"timeout without response", context.DeadlineExceeded, domainerrors.ErrCommitUnconfirmed},
		{"cancellation without response", context.Canceled, domainerrors.ErrCommitUnconfirmed},
		{"timeout before sending", commitBeforeSendError{context.DeadlineExceeded}, domainerrors.ErrDatabaseTimeout},
		{"connection closed before sending", commitBeforeSendError{net.ErrClosed}, domainerrors.ErrDatabaseUnavailable},
		{"transaction already closed", pgx.ErrTxClosed, pgx.ErrTxClosed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := commit(t.Context(), commitTxStub{err: test.err})
			if !errors.Is(got, test.want) || !errors.Is(got, test.err) {
				t.Fatalf("commit error = %v, want %v and cause %v", got, test.want, test.err)
			}
			if !errors.Is(test.want, domainerrors.ErrCommitUnconfirmed) && errors.Is(got, domainerrors.ErrCommitUnconfirmed) {
				t.Fatalf("commit marked unconfirmed: %v", got)
			}
		})
	}
}
