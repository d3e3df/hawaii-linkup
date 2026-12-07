package app

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

type observation struct {
	at      time.Time
	success int
}

type monitor struct {
	last      atomic.Pointer[observation]
	probe     func(context.Context) error
	logger    *slog.Logger
	interval  time.Duration
	timeout   time.Duration
	ttl       time.Duration
	threshold int
}

func (m *monitor) ready(now time.Time) error {
	snapshot := m.last.Load()
	if snapshot == nil || snapshot.success < m.threshold || now.Sub(snapshot.at) >= m.ttl {
		return domainerrors.ErrNotReady
	}
	return nil
}

func (m *monitor) run(ctx context.Context) {
	defer m.logger.Info("database monitor stopped")
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		m.sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *monitor) sample(ctx context.Context) {
	probeCtx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	err := m.probe(probeCtx)
	if ctx.Err() != nil {
		return
	}
	previous := m.last.Load()
	now := time.Now()
	snapshot := &observation{at: now}
	if err == nil {
		snapshot.success = 1
		if previous != nil && now.Sub(previous.at) < m.ttl {
			snapshot.success = min(m.threshold, previous.success+1)
		}
	} else {
		m.logger.Warn("database probe failed", "error", err)
	}
	m.last.Store(snapshot)
	if snapshot.success == m.threshold && (previous == nil || previous.success < m.threshold || now.Sub(previous.at) >= m.ttl) {
		m.logger.Info("database ready", "successful_probes", snapshot.success)
	}
}
