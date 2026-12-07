package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

func TestReadinessHysteresisAndExpiry(t *testing.T) {
	var probeErr error
	m := &monitor{
		probe:  func(context.Context) error { return probeErr },
		logger: testLogger(), timeout: time.Second, ttl: 3 * time.Second, threshold: 2,
	}
	checkReady(t, m, false)
	m.sample(t.Context())
	checkReady(t, m, false)
	m.sample(t.Context())
	checkReady(t, m, true)

	expires := m.last.Load().at.Add(m.ttl)
	if err := m.ready(expires); !errors.Is(err, domainerrors.ErrNotReady) {
		t.Fatalf("expired snapshot = %v", err)
	}
	probeErr = errors.New("db down")
	m.sample(t.Context())
	checkReady(t, m, false)
	probeErr = nil
	m.sample(t.Context())
	checkReady(t, m, false)
	m.sample(t.Context())
	checkReady(t, m, true)
}

func checkReady(t *testing.T, m *monitor, want bool) {
	t.Helper()
	if got := m.ready(time.Now()) == nil; got != want {
		t.Fatalf("ready = %t, want %t", got, want)
	}
}

func TestPartialStartupKeepsCauseAndCleanupErrors(t *testing.T) {
	cause := errors.New("listen failed")
	closeErr := errors.New("ranking close failed")
	order := []string{}
	r := resources{logger: testLogger()}
	r.add("postgres", func() error { order = append(order, "postgres"); return nil })
	r.add("ranking", func() error { order = append(order, "ranking"); return closeErr })
	err := r.close(cause)
	if !errors.Is(err, cause) || !errors.Is(err, closeErr) {
		t.Fatalf("cause or cleanup error was lost: %v", err)
	}
	if !slices.Equal(order, []string{"ranking", "postgres"}) {
		t.Fatalf("close order = %v", order)
	}
}
