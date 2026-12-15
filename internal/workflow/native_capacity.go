package workflow

import (
	"context"
	"errors"
	"sync"
)

func nativeCapacityOwner(worker *SDKWorker) *SDKWorker {
	for worker.capacity != nil {
		worker = worker.capacity
	}
	return worker
}

type nativeCapacityKey struct{}
type nativeReuseOnlyKey struct{}

// A reservation belongs to one live SDK invocation. Semantic cache misses may
// retain one exact deferred investigation; they cannot recursively reserve the
// capacity held by their own provider session or replay the editing invocation.
type nativeReservation struct {
	owner    *SDKWorker
	mu       sync.Mutex
	key      string
	closed   bool
	deferred func(context.Context) error
}

func activeNativeReservation(ctx context.Context, owner *SDKWorker) *nativeReservation {
	reservation, _ := ctx.Value(nativeCapacityKey{}).(*nativeReservation)
	if reservation != nil && reservation.owner == owner {
		return reservation
	}
	return nil
}
func (r *nativeReservation) deferInvestigation(key string, investigate func(context.Context) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("native invocation ended; explicit semantic refresh required")
	}
	if r.deferred != nil && r.key != key {
		return errors.New("another semantic investigation is pending; explicit editor refresh required")
	}
	r.key, r.deferred = key, investigate
	return nil
}
func (r *nativeReservation) drain(ctx context.Context) error {
	r.mu.Lock()
	deferred := r.deferred
	r.deferred = nil
	r.closed = true
	r.mu.Unlock()
	if deferred == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(errors.New("deferred semantic work requires explicit editor refresh/recovery"), deferred(ctx))
}
