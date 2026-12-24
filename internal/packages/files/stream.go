package files

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// DefaultMaxStreamSize is the largest file read or written in parts, unless
// FILES_MAX_STREAM_SIZE_MB sets another limit.
const DefaultMaxStreamSize int64 = 10 << 30

// maxReopens is how many times in a row a read that gets no data is tried again.
const maxReopens = 5

// ErrNoStreams is returned when the object store cannot read and write in parts
var ErrNoStreams = errors.New("the object store cannot read and write files in parts")

// WithMaxStreamSize returns a copy of the store that streams files up to n bytes.
func (s *Store) WithMaxStreamSize(n int64) *Store {
	c := *s
	c.maxStreamSize = n
	return &c
}

// MaxStreamSize returns the largest file read or written in parts, in bytes.
func (s *Store) MaxStreamSize() int64 {
	if s == nil || s.maxStreamSize <= 0 {
		return DefaultMaxStreamSize
	}
	return s.maxStreamSize
}

func (s *Store) streamer() (objectstore.Streamer, error) {
	if s == nil || s.objects == nil {
		return nil, ErrNoStore
	}
	streamer, ok := s.objects.(objectstore.Streamer)
	if !ok {
		return nil, ErrNoStreams
	}
	return streamer, nil
}

// Open reads the file under the user key in parts. A slow reader outlives the connection to the
// store, so the file is opened again where it stopped when the connection drops.
func (s *Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	cleaned, err := CleanKey(key)
	if err != nil {
		return nil, err
	}
	streamer, err := s.streamer()
	if err != nil {
		return nil, err
	}
	if sizer, ok := s.objects.(objectstore.Sizer); ok {
		if size, sizeErr := sizer.Size(ctx, Namespace+cleaned); sizeErr == nil && size > s.MaxStreamSize() {
			return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, size, s.MaxStreamSize())
		}
	}
	open := func(offset int64) (io.ReadCloser, error) {
		return streamer.Open(ctx, Namespace+cleaned, offset)
	}
	body, err := open(0)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, cleaned)
	}
	if err != nil {
		return nil, err
	}
	return &resumingReader{ctx: ctx, open: open, body: body}, nil
}

// PutStream stores what r returns under the user key and returns the canonical key. When r fails or
// returns more than the limit, no file is stored.
func (s *Store) PutStream(ctx context.Context, key string, r io.Reader) (string, error) {
	cleaned, err := CleanKey(key)
	if err != nil {
		return "", err
	}
	streamer, err := s.streamer()
	if err != nil {
		return "", err
	}
	limited := &limitedReader{r: r, left: s.MaxStreamSize(), limit: s.MaxStreamSize()}
	return cleaned, streamer.PutStream(ctx, Namespace+cleaned, limited)
}

// limitedReader fails past the limit, where io.LimitReader would cut the file without an error.
type limitedReader struct {
	r           io.Reader
	left, limit int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.left -= int64(n)
	if l.left < 0 {
		return 0, fmt.Errorf("%w: over %d bytes", ErrTooLarge, l.limit)
	}
	return n, err
}

type resumingReader struct {
	ctx    context.Context
	open   func(offset int64) (io.ReadCloser, error)
	body   io.ReadCloser
	offset int64
	failed int
}

func (r *resumingReader) Read(p []byte) (int, error) {
	for {
		n, err := r.body.Read(p)
		r.offset += int64(n)
		if n > 0 {
			r.failed = 0
			if errors.Is(err, io.EOF) {
				return n, io.EOF
			}
			// Any other error comes back on the next read, which opens the file again.
			return n, nil
		}
		if err == nil || errors.Is(err, io.EOF) {
			return 0, err
		}
		if r.failed++; r.failed > maxReopens || r.ctx.Err() != nil {
			return 0, err
		}
		body, openErr := r.open(r.offset)
		if openErr != nil {
			return 0, errors.Join(err, openErr)
		}
		_ = r.body.Close()
		r.body = body
	}
}

func (r *resumingReader) Close() error {
	return r.body.Close()
}
