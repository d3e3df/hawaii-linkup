package app

import (
	"context"
	"errors"
	"testing"
	"time"

	domainerrors "hawaii-linkup/internal/domain/errors"
)

type admissionResult struct {
	release func()
	err     error
}

func asyncAcquire(gate *admission, ctx context.Context) <-chan admissionResult {
	result := make(chan admissionResult, 1)
	go func() {
		release, err := gate.acquire(ctx)
		result <- admissionResult{release: release, err: err}
	}()
	return result
}

func awaitAcquire(t *testing.T, result <-chan admissionResult) admissionResult {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("admission did not finish")
		return admissionResult{}
	}
}

func expectSlots(t *testing.T, gate *admission, active, queued int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		gate.mu.Lock()
		gotActive, gotQueued := gate.active, len(gate.waiting)
		gate.mu.Unlock()
		if gotActive == active && gotQueued == queued {
			t.Logf("active=%d queued=%d", active, queued)
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("admission did not reach active=%d queued=%d", active, queued)
}

func TestAdmissionRejectsThirdThenReusesCapacity(t *testing.T) {
	gate := newAdmission(1, 1, testLogger())
	release, err := gate.acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiting := asyncAcquire(gate, waitCtx)
	expectSlots(t, gate, 1, 1)

	third := awaitAcquire(t, asyncAcquire(gate, t.Context()))
	if !errors.Is(third.err, domainerrors.ErrOverloaded) {
		t.Fatalf("third returned %v", third.err)
	}
	cancel()
	if err := awaitAcquire(t, waiting).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting returned %v", err)
	}
	expectSlots(t, gate, 1, 0)
	release()

	next := awaitAcquire(t, asyncAcquire(gate, t.Context()))
	if next.err != nil {
		t.Fatal(next.err)
	}
	expectSlots(t, gate, 1, 0)
	next.release()
	expectSlots(t, gate, 0, 0)
}

func TestAdmissionRechecksContextAfterGrant(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	gate := newAdmission(1, 1, testLogger())
	if _, err := gate.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	waiting := asyncAcquire(gate, ctx)
	expectSlots(t, gate, 1, 1)
	// Publish both signals while holding the mutex so the waiter observes both.
	gate.mu.Lock()
	gate.releaseLocked()
	cancel()
	gate.mu.Unlock()
	gate.pending.Done()
	if err := awaitAcquire(t, waiting).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("granted but canceled request returned %v", err)
	}
	expectSlots(t, gate, 0, 0)
}

func TestAdmissionDrainCancelsQueueAndRejectsNewOperation(t *testing.T) {
	gate := newAdmission(1, 1, testLogger())
	release, err := gate.acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	waiting := asyncAcquire(gate, t.Context())
	expectSlots(t, gate, 1, 1)

	gate.beginDrain()
	if err := awaitAcquire(t, waiting).err; !errors.Is(err, domainerrors.ErrDraining) {
		t.Fatalf("queued request returned %v", err)
	}
	if err := awaitAcquire(t, asyncAcquire(gate, t.Context())).err; !errors.Is(err, domainerrors.ErrDraining) {
		t.Fatalf("new request returned %v", err)
	}
	expectSlots(t, gate, 1, 0)
	release()
	gate.pending.Wait()
	expectSlots(t, gate, 0, 0)
}

func TestAdmissionZeroQueue(t *testing.T) {
	gate := newAdmission(1, 0, testLogger())
	first, err := gate.acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	second := awaitAcquire(t, asyncAcquire(gate, t.Context()))
	if !errors.Is(second.err, domainerrors.ErrOverloaded) {
		t.Fatalf("second returned %v", second.err)
	}
}
