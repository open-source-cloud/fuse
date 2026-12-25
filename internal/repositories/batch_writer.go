package repositories

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// ErrUnavailable means that the database did not answer a write, which may have been stored or not. The
// journal, the trace and the state of a workflow can be written again after it.
var ErrUnavailable = errors.New("the database did not answer")

// Insert is a statement that adds rows to one table: Head, then Row for each row, then Tail. A value of
// a row is a "?" in Row.
type Insert struct {
	Head, Row, Tail string
}

// Columns returns how many values a row takes.
func (i *Insert) Columns() int {
	return strings.Count(i.Row, "?")
}

// Rows are the values of one or more rows, one after another, and the statement that adds them.
type Rows struct {
	Into   *Insert
	Values []any
}

// Write is what one caller stores: all of it or nothing.
type Write []Rows

func (w Write) bytes() int {
	size := 0
	for _, rows := range w {
		for _, value := range rows.Values {
			if payload, ok := value.([]byte); ok {
				size += len(payload)
			}
		}
	}
	return size
}

// JoinRows gathers the rows of writes by statement, in the given order, at most maxRows in each.
func JoinRows(writes []Write, order []*Insert, maxRows int) []Rows {
	values := make(map[*Insert][]any, len(order))
	for _, write := range writes {
		for _, rows := range write {
			values[rows.Into] = append(values[rows.Into], rows.Values...)
		}
	}
	var joined []Rows
	for _, into := range order {
		size := maxRows * into.Columns()
		for left := values[into]; len(left) > 0; left = left[min(size, len(left)):] {
			joined = append(joined, Rows{Into: into, Values: left[:min(size, len(left))]})
		}
	}
	return joined
}

const (
	// maxBatchWrites and maxBatchBytes bound one commit, so it stays short and fits in a packet.
	maxBatchWrites = 100
	maxBatchBytes  = 1 << 20
)

// BatchWriter stores the writes of many callers with few commits (ADR-0103). Each caller waits until its
// write is committed, as it would alone. A write that comes while all lanes are busy waits and is
// committed together with the others that wait, so the slower the database, the larger the batches.
type BatchWriter struct {
	lanes      laneLimit
	commit     func([]Write) error
	rolledBack func(error) bool

	mu      sync.Mutex
	waiting []*waitingWrite
	running int
}

type waitingWrite struct {
	write Write
	done  chan error
}

// NewBatchWriter creates a BatchWriter that makes at most lanes commits at once. rolledBack reports
// whether an error of commit means, without doubt, that nothing was stored.
func NewBatchWriter(lanes int, commit func([]Write) error, rolledBack func(error) bool) *BatchWriter {
	return &BatchWriter{lanes: newLaneLimit(lanes), commit: commit, rolledBack: rolledBack}
}

// Write stores w and returns when it is committed.
func (b *BatchWriter) Write(w Write) error {
	own := &waitingWrite{write: w, done: make(chan error, 1)}
	b.mu.Lock()
	b.waiting = append(b.waiting, own)
	if b.running < b.lanes.now {
		b.running++
		go b.run()
	}
	b.mu.Unlock()
	return <-own.done
}

// run is a lane: it commits what waits until nothing does.
func (b *BatchWriter) run() {
	var took time.Duration
	for {
		batch := b.next(took)
		if len(batch) == 0 {
			return
		}
		writes := make([]Write, len(batch))
		for i, waiting := range batch {
			writes[i] = waiting.write
		}
		start := time.Now()
		err := b.commit(writes)
		took = time.Since(start)
		// One bad write fails the whole commit. The others must not pay for it, so each goes alone. After
		// a lost connection nobody knows what was stored, and then every caller gets the error.
		alone := err != nil && len(batch) > 1 && b.rolledBack(err)
		for i, waiting := range batch {
			if alone {
				err = b.commit(writes[i : i+1])
			}
			waiting.done <- err
		}
	}
}

// next takes the writes of the next commit, after one that took some time. With none left, or with more
// lanes than the limit, it ends the lane.
func (b *BatchWriter) next(took time.Duration) []*waitingWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	if took > 0 {
		b.lanes.committed(took, len(b.waiting) > 0)
	}
	if b.running > b.lanes.now {
		b.running--
		return nil
	}
	n, size := 0, 0
	for n < len(b.waiting) && n < maxBatchWrites {
		if size += b.waiting[n].write.bytes(); n > 0 && size > maxBatchBytes {
			break
		}
		n++
	}
	batch := b.waiting[:n:n]
	b.waiting = b.waiting[n:]
	if n == 0 {
		b.running--
	}
	return batch
}

// laneLimit is how many commits may run at once. A database that is full takes longer for each commit,
// and then fewer lanes with more writes in each store more than many small ones. So the limit goes down
// when commits take much longer than the fastest ones of late, and up again when they do not.
type laneLimit struct {
	now, most int
	fastest   [2]time.Duration // of this window and the one before
	window    time.Time        // when this window began
	changed   time.Time
}

const (
	fewestLanes = 2
	laneWindow  = 30 * time.Second
	laneStep    = 100 * time.Millisecond // between two changes, so that each one shows its effect
	slowCommit  = 3                      // times the fastest
)

func newLaneLimit(most int) laneLimit {
	return laneLimit{now: most, most: most, window: time.Now()}
}

// committed learns from a commit. waiting tells whether writes wait for a lane.
func (l *laneLimit) committed(took time.Duration, waiting bool) {
	now := time.Now()
	if now.Sub(l.window) > laneWindow {
		l.window, l.fastest = now, [2]time.Duration{0, l.fastest[0]}
	}
	if l.fastest[0] == 0 || took < l.fastest[0] {
		l.fastest[0] = took
	}
	fastest := l.fastest[0]
	if l.fastest[1] > 0 {
		fastest = min(fastest, l.fastest[1])
	}
	if now.Sub(l.changed) < laneStep {
		return
	}
	switch slow := took > slowCommit*fastest; {
	case slow && l.now > fewestLanes:
		l.now--
		l.changed = now
	case !slow && waiting && l.now < l.most:
		l.now++
		l.changed = now
	}
}
