package app

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

type admission struct {
	mu          sync.Mutex
	waiting     []*waiter
	pending     sync.WaitGroup
	active      int
	activeLimit int
	queueLimit  int
	drain       chan struct{}
	draining    bool
	logger      *slog.Logger
}

type waiter struct {
	ready   chan struct{}
	granted bool
}

func newAdmission(active, queued int, logger *slog.Logger) *admission {
	return &admission{activeLimit: active, queueLimit: queued, drain: make(chan struct{}), logger: logger}
}

func (g *admission) acquire(ctx context.Context) (func(), error) {
	g.mu.Lock()
	if g.draining {
		g.mu.Unlock()
		return nil, domainerrors.ErrDraining
	}
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return nil, err
	}
	if g.active < g.activeLimit {
		g.active++
		g.pending.Add(1)
		g.mu.Unlock()
		if err := ctx.Err(); err != nil {
			g.release()
			return nil, err
		}
		return g.release, nil
	}
	if len(g.waiting) >= g.queueLimit {
		g.mu.Unlock()
		return nil, domainerrors.ErrOverloaded
	}
	wait := &waiter{ready: make(chan struct{})}
	g.waiting = append(g.waiting, wait)
	g.pending.Add(1)
	active, queued := g.active, len(g.waiting)
	g.mu.Unlock()
	g.logger.Debug("request queued", "active", active, "queued", queued)
	return g.await(ctx, wait)
}

func (g *admission) await(ctx context.Context, wait *waiter) (func(), error) {
	select {
	case <-wait.ready:
	case <-ctx.Done():
	case <-g.drain:
	}
	g.mu.Lock()
	granted, draining := wait.granted, g.draining
	if !granted {
		index := slices.Index(g.waiting, wait)
		g.waiting = slices.Delete(g.waiting, index, index+1)
	}
	g.mu.Unlock()

	if err := ctx.Err(); err != nil {
		g.discard(granted)
		return nil, err
	}
	if draining || !granted {
		g.discard(granted)
		return nil, domainerrors.ErrDraining
	}
	return g.release, nil
}

func (g *admission) discard(granted bool) {
	if granted {
		g.release()
		return
	}
	g.pending.Done()
}

func (g *admission) release() {
	g.mu.Lock()
	g.releaseLocked()
	g.mu.Unlock()
	g.pending.Done()
}

func (g *admission) releaseLocked() {
	g.active--
	if !g.draining && len(g.waiting) > 0 {
		wait := g.waiting[0]
		g.waiting = slices.Delete(g.waiting, 0, 1)
		g.active++
		wait.granted = true
		close(wait.ready)
	}
}

func (g *admission) beginDrain() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.draining {
		g.draining = true
		close(g.drain)
	}
}

func (g *admission) isDraining() bool {
	select {
	case <-g.drain:
		return true
	default:
		return false
	}
}
