# Lens: resources and performance (id: `resources`)

Resource and performance defects introduced by the change that would matter in practice: resource leaks (files, connections, timers, subscriptions, listeners not closed/removed), unbounded growth (caches, slices, maps, queues), N+1 queries or a query/network call inside a loop over unbounded data, accidental quadratic work on a hot path, repeated expensive work that should be done once, loading whole datasets into memory, mutation of a shared or caller-owned input, missing pagination or limits on queries that previously had them.

Do not report micro-optimisations or speculative performance concerns without a realistic scale that triggers them.
