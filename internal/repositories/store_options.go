package repositories

// StoreOptions are how the repositories of a database write.
type StoreOptions struct {
	// RowPayloadLimit is the size in bytes up to which a payload is kept in the database row and not
	// in the object store (ADR-0102). 0 keeps none.
	RowPayloadLimit int
	// Writer joins the writes of the runs of this node (ADR-0103). Without it each one is a commit.
	Writer *BatchWriter
}

// StoreOption changes StoreOptions.
type StoreOption func(*StoreOptions)

// WithRowPayloads keeps payloads up to limit bytes in the database row.
func WithRowPayloads(limit int) StoreOption {
	return func(o *StoreOptions) { o.RowPayloadLimit = limit }
}

// WithBatchWriter writes through writer, which all repositories of the database share.
func WithBatchWriter(writer *BatchWriter) StoreOption {
	return func(o *StoreOptions) { o.Writer = writer }
}

// NewStoreOptions applies opts to the defaults.
func NewStoreOptions(opts []StoreOption) StoreOptions {
	var o StoreOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}
