package agents

import "context"

type storeKey struct{}

// WithStore makes the agents that run with ctx keep their run in store. A test set uses it: its
// workflows have no execution in the database that a run could belong to, and must leave no trace.
func WithStore(ctx context.Context, store Store) context.Context {
	return context.WithValue(ctx, storeKey{}, store)
}

// StoreFrom returns the store of ctx, or fallback when it has none.
func StoreFrom(ctx context.Context, fallback Store) Store {
	if store, ok := ctx.Value(storeKey{}).(Store); ok {
		return store
	}
	return fallback
}
