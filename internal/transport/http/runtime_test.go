package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	domainerrors "hawaii-linkup/internal/domain/errors"
	"hawaii-linkup/internal/repository/postgres"
)

func TestWithdrawUsesRuntimeGate(t *testing.T) {
	handler := NewHandler(nil, nil, nil, nil, nil, time.Second, nil, WithRuntime(Runtime{
		Ready: func() error { return nil },
		Acquire: func(context.Context) (func(), error) {
			return nil, domainerrors.ErrOverloaded
		},
		Budget: time.Second,
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/v1/me/likes/u17", nil)
	req.Header.Set("X-Demo-User", "u16")
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, req)
	if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), "overloaded") ||
		reply.Header().Get("Retry-After") != "1" {
		t.Fatalf("withdraw admission: status=%d headers=%v body=%s", reply.Code, reply.Header(), reply.Body.String())
	}
}

func TestUnavailableDatabaseBeforeReadinessSnapshotUpdates(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://linkup:linkup@127.0.0.1:1/linkup?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	handler := NewHandler(nil, nil, nil, nil, postgres.NewStore(pool), time.Second, nil, WithRuntime(Runtime{
		Ready:   func() error { return nil },
		Acquire: func(context.Context) (func(), error) { return func() {}, nil },
		Budget:  2 * time.Second,
	}))
	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("snapshot unexpectedly unready: %d", ready.Code)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/me/pairs/u13", nil)
	req.Header.Set("X-Demo-User", "u10")
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, req)
	if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), "database_unavailable") || reply.Header().Get("X-Request-ID") == "" {
		t.Fatalf("HTTP %d [%s]: %s", reply.Code, reply.Header().Get("X-Request-ID"), reply.Body.String())
	}
}
