package objectstore

import (
	"context"
	"io"
)

// Streamer is implemented by stores that read and write an object in parts, so its size is not
// bounded by memory.
type Streamer interface {
	// Open reads the object from the byte at offset on. The caller closes the reader.
	// Returns ErrObjectNotFound if the key does not exist.
	Open(ctx context.Context, key string, offset int64) (io.ReadCloser, error)

	// PutStream stores what r returns until io.EOF, overwriting any existing value. On any other
	// error of r nothing is stored and an existing value stays.
	PutStream(ctx context.Context, key string, r io.Reader) error
}
