package api

import (
	"context"
	"sync"
)

// keyedLock is a set of mutexes addressed by key (a project id). Entries are
// reference counted and removed when the last holder or waiter leaves, so the
// map does not grow with the number of projects. Waiting honors the context.
type keyedLock struct {
	mu      sync.Mutex
	entries map[string]*lockEntry
}

type lockEntry struct {
	ch   chan struct{} // capacity 1; holding the token means holding the lock
	refs int
}

// Lock blocks until key is free or ctx is done. The returned function releases
// the lock; call it exactly once.
func (k *keyedLock) Lock(ctx context.Context, key string) (unlock func(), err error) {
	k.mu.Lock()
	if k.entries == nil {
		k.entries = map[string]*lockEntry{}
	}
	e := k.entries[key]
	if e == nil {
		e = &lockEntry{ch: make(chan struct{}, 1)}
		k.entries[key] = e
	}
	e.refs++
	k.mu.Unlock()

	release := func() {
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.entries, key)
		}
		k.mu.Unlock()
	}
	select {
	case e.ch <- struct{}{}:
		return func() {
			<-e.ch
			release()
		}, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// treeTx runs a tree change (create item, reparent, obsolete, restore) for
// project projectID.
//
// Concurrency design (spec 4.1 "concurrency", plan P2). Every tree change runs
// in a MongoDB transaction that also writes the project document (it bumps
// treeVersion), so two concurrent tree changes of one project always conflict
// on that document; the loser is re-run by Store.RunTx, which re-reads
// everything, and after three attempts the request fails with 412
// version_conflict. MongoDB fails write conflicts immediately instead of
// queueing them, so three attempts cannot absorb dozens of simultaneous
// writers (spec section 8 wants 50 concurrent creates to all succeed). Within
// one process the changes are therefore queued behind a per-project mutex held
// around the whole RunTx call; contention then only happens between replicas,
// where the treeVersion bump and the bounded retry remain the safety net.
func (a *App) treeTx(ctx context.Context, projectID string, fn func(ctx context.Context) error) error {
	unlock, err := a.treeLocks.Lock(ctx, projectID)
	if err != nil {
		return err
	}
	defer unlock()
	return a.Store.RunTx(ctx, fn)
}
