# Lens: concurrency and state (id: `concurrency`)

Problems with concurrency, asynchrony and state in the changed code: data races and unsynchronised shared state, missing or wrong locking, deadlocks, goroutine/promise leaks, un-awaited promises or async calls whose result or error is dropped, context cancellation not propagated, ordering assumptions between async operations, stale caches or state not invalidated/updated after a change, React/UI state and effect dependency bugs, transactions that do not cover all the writes that must be atomic, check-then-act races.
