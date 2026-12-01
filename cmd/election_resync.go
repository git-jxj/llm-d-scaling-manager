package main

import (
	"context"
	"fmt"
)

// electionResync reads the ConfigMaps again once this replica holds the
// leader lease, before the engines run their first cycle and before the
// external scaler answers decisions.
//
// The startup bootstrap reads them when the process starts, but a standby
// replica can wait minutes or hours for the lease, and the ConfigMap
// controller only starts watching once it is won. Without this read the
// first cycles of a new leader run on the policy as it was at process start:
// a model made passive in between is woken from zero, and a limiter
// declared in between is not yet bounding the allocation.
type electionResync struct {
	resync func(context.Context) error
	done   chan struct{}
}

// newElectionResync returns the runnable that calls resync once it is
// elected.
func newElectionResync(resync func(context.Context) error) *electionResync {
	return &electionResync{resync: resync, done: make(chan struct{})}
}

// Start implements manager.Runnable. It runs only on the leader. A failed
// read stops the manager, as a failed bootstrap stops startup: running on a
// policy this replica could not read is what the read exists to prevent.
func (e *electionResync) Start(ctx context.Context) error {
	if err := e.resync(ctx); err != nil {
		return fmt.Errorf("reading the ConfigMaps again on election: %w", err)
	}
	close(e.done)
	return nil
}

// Done is closed once the ConfigMaps have been read on election.
func (e *electionResync) Done() <-chan struct{} { return e.done }

// before returns setup, run only once the ConfigMaps have been read on
// election. If ctx ends first, the engine is never built: an idle looper
// returns, and the manager is already stopping.
func (e *electionResync) before(setup func(context.Context) (optimizeLooper, error)) func(context.Context) (optimizeLooper, error) {
	return func(ctx context.Context) (optimizeLooper, error) {
		select {
		case <-e.done:
			return setup(ctx)
		case <-ctx.Done():
			return idleLooper{}, nil
		}
	}
}

// idleLooper is the engine of a runnable stopped before it was built.
type idleLooper struct{}

// StartOptimizeLoop implements optimizeLooper.
func (idleLooper) StartOptimizeLoop(context.Context) {}
