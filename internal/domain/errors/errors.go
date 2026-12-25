package errors

import "errors"

var (
	ErrNotFound             = errors.New("not found")
	ErrTargetNotFound       = errors.New("target not found")
	ErrInvalidPairKey       = errors.New("invalid pair key")
	ErrOverloaded           = errors.New("request capacity exhausted")
	ErrDraining             = errors.New("backend draining")
	ErrNotReady             = errors.New("database not ready")
	ErrDatabaseUnavailable  = errors.New("database unavailable")
	ErrDatabaseTimeout      = errors.New("database timeout")
	ErrTransactionRetryable = errors.New("transaction retryable")
	ErrCommitRejected       = errors.New("commit rejected")
	ErrCommitUnconfirmed    = errors.New("commit unconfirmed")
	ErrVersionConflict      = errors.New("version conflict")
)
