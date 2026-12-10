package pricing

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// failureTTL is how long a failed lookup answers before it is tried
	// again, so a cluster's nodes and the dashboard's refreshes don't each
	// repeat a request that just failed.
	failureTTL = time.Minute
	// lookupTimeout bounds one lookup, which runs detached from the request
	// that started it so a canceled request doesn't fail it for the others.
	lookupTimeout = 2 * time.Minute
)

// rateCache keeps each key's rate for a TTL, and its failure for failureTTL.
// Callers asking for a key whose lookup is running share it.
type rateCache[K comparable, T any] struct {
	mu      sync.Mutex
	entries map[K]*rateEntry[T]
}

// rateEntry is one lookup; its result is set before done closes.
type rateEntry[T any] struct {
	done    chan struct{}
	value   T
	err     error
	expires time.Time
}

// expired reports whether a finished lookup's result is too old to answer.
// A lookup still running is never expired.
func (entry *rateEntry[T]) expired(now time.Time) bool {
	select {
	case <-entry.done:
		return !now.Before(entry.expires)
	default:
		return false
	}
}

// get returns the key's rate, starting a lookup when there is none or it has
// expired. A caller whose ctx ends first gets ErrPricesLoading; the lookup
// runs on and a later call gets its result.
func (cache *rateCache[K, T]) get(ctx context.Context, key K, now func() time.Time, ttl time.Duration, fetch func(context.Context) (T, error)) (T, error) {
	cache.mu.Lock()
	if cache.entries == nil {
		cache.entries = make(map[K]*rateEntry[T])
	}
	entry := cache.entries[key]
	if entry == nil || entry.expired(now()) {
		entry = &rateEntry[T]{done: make(chan struct{})}
		cache.entries[key] = entry
		go entry.fill(now, ttl, fetch)
	}
	cache.mu.Unlock()
	select {
	case <-entry.done:
		return entry.value, entry.err
	case <-ctx.Done():
		var zero T
		return zero, fmt.Errorf("%w: %w", ErrPricesLoading, ctx.Err())
	}
}

func (entry *rateEntry[T]) fill(now func() time.Time, ttl time.Duration, fetch func(context.Context) (T, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	value, err := fetch(ctx)
	expires := now()
	switch {
	case err == nil:
		expires = expires.Add(ttl)
	case errors.Is(err, ErrPricesLoading):
		// A price list still loading is asked again on the next call.
	default:
		expires = expires.Add(failureTTL)
	}
	entry.value, entry.err, entry.expires = value, err, expires
	close(entry.done)
}

// clear drops every saved rate; lookups still running finish into entries
// no caller can reach.
func (cache *rateCache[K, T]) clear() {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.entries = nil
}
