package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// ErrBackpressure means a Writer's queue is full; retry later or drop.
var ErrBackpressure = errors.New("dubi: log writer queue is full")

// ErrWriterClosed means the Writer no longer accepts records.
var ErrWriterClosed = errors.New("dubi: log writer is closed")

// WriterOptions bound a Writer. Zero values use the defaults.
type WriterOptions struct {
	BatchRecords   int           // records per append; default 128, at most 1024
	BatchBytes     int           // bytes per append; default 256 KiB, at most 1 MiB
	FlushInterval  time.Duration // wait for more records; default 5ms, at most 1s
	PendingRecords int           // queued and in-flight records; default 4096
	PendingBytes   int           // queued and in-flight bytes; default 8 MiB
	BatchTimeout   time.Duration // per append, retries included; default 45s
	Gzip           bool          // compress appends when smaller
}

// Writer batches records into appends in the background. Submit queues a
// record and returns at once; its Receipt reports when the record is durable.
// A Writer is safe for concurrent use. Close it to flush.
type Writer struct {
	base    *Logbase
	o       WriterOptions
	mu      sync.Mutex
	queue   []*Receipt
	closed  bool
	pending int
	bytes   int
	wake    chan struct{}
	closing chan struct{}
	done    chan struct{}
}

// Receipt is the acknowledgement handle of one submitted record.
type Receipt struct {
	done chan struct{}
	item AppendItem
	err  error
	raw  []byte
}

// Wait returns the record's durable state: a committed AppendItem, or the
// error of its append. Cancelling ctx stops waiting, not the write; Wait can
// be called again.
func (r *Receipt) Wait(ctx context.Context) (AppendItem, error) {
	select {
	case <-r.done:
		return r.item, r.err
	default:
	}
	select {
	case <-r.done:
		return r.item, r.err
	case <-ctx.Done():
		return AppendItem{}, ctx.Err()
	}
}

// WriterStatistics are a Writer's current queue figures.
type WriterStatistics struct {
	PendingRecords int
	PendingBytes   int
	Closed         bool
}

// NewWriter starts a batching Writer for the Logbase.
func (l *Logbase) NewWriter(o WriterOptions) (*Writer, error) {
	if o.BatchRecords == 0 {
		o.BatchRecords = 128
	}
	if o.BatchBytes == 0 {
		o.BatchBytes = 256 << 10
	}
	if o.FlushInterval == 0 {
		o.FlushInterval = 5 * time.Millisecond
	}
	if o.PendingRecords == 0 {
		o.PendingRecords = 4096
	}
	if o.PendingBytes == 0 {
		o.PendingBytes = 8 << 20
	}
	if o.BatchTimeout == 0 {
		o.BatchTimeout = 45 * time.Second
	}
	if o.BatchRecords < 1 || o.BatchRecords > MaxLogRecords || o.BatchBytes < 2 || o.BatchBytes > MaxLogBytes ||
		o.FlushInterval < 0 || o.FlushInterval > time.Second ||
		o.PendingRecords < o.BatchRecords || o.PendingRecords > 65536 ||
		o.PendingBytes < o.BatchBytes || o.PendingBytes > 64<<20 ||
		o.BatchTimeout < time.Millisecond || o.BatchTimeout > 5*time.Minute {
		return nil, invalid("writer options out of range")
	}
	w := &Writer{base: l, o: o, wake: make(chan struct{}, 1), closing: make(chan struct{}), done: make(chan struct{})}
	go w.run()
	return w, nil
}

// Submit encodes one record (a JSON object: map, struct or json.RawMessage)
// into the queue. It fails with ErrBackpressure when the queue is full and
// ErrWriterClosed after Close. Returning nil does not mean the record is
// stored: wait on the Receipt for that.
func (w *Writer) Submit(ctx context.Context, record any) (*Receipt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, ok := record.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(record); err != nil {
			return nil, invalid("record cannot be encoded")
		}
	}
	var compact bytes.Buffer
	if json.Compact(&compact, bytes.TrimSpace(raw)) != nil || compact.Len() == 0 || compact.Bytes()[0] != '{' {
		return nil, invalid("record is not a JSON object")
	}
	charge := compact.Len() + 1
	if charge > w.o.BatchBytes {
		return nil, invalid("record exceeds the batch size")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, ErrWriterClosed
	}
	if w.pending >= w.o.PendingRecords || w.bytes+charge > w.o.PendingBytes {
		return nil, ErrBackpressure
	}
	r := &Receipt{done: make(chan struct{}), raw: compact.Bytes()}
	w.queue = append(w.queue, r)
	w.pending++
	w.bytes += charge
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return r, nil
}

// Statistics returns the current queue figures.
func (w *Writer) Statistics() WriterStatistics {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WriterStatistics{w.pending, w.bytes, w.closed}
}

// Close stops accepting records and waits for the queued ones to be sent.
// If ctx ends first, sending continues and a later Close can wait again.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.closing)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// take removes the next batch from the queue.
func (w *Writer) take() []*Receipt {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, size := 0, 0
	for n < len(w.queue) && n < w.o.BatchRecords {
		next := len(w.queue[n].raw) + 1
		if size+next > w.o.BatchBytes {
			break
		}
		size += next
		n++
	}
	batch := append([]*Receipt(nil), w.queue[:n]...)
	copy(w.queue, w.queue[n:])
	clear(w.queue[len(w.queue)-n:])
	w.queue = w.queue[:len(w.queue)-n]
	return batch
}

func (w *Writer) run() {
	defer close(w.done)
	for {
		w.mu.Lock()
		empty, closed := len(w.queue) == 0, w.closed
		w.mu.Unlock()
		if empty {
			if closed {
				return
			}
			select {
			case <-w.wake:
			case <-w.closing:
			}
			continue
		}
		// Wait briefly for a fuller batch, unless closing or already full.
		deadline := time.NewTimer(w.o.FlushInterval)
	collect:
		for {
			w.mu.Lock()
			full, closed := len(w.queue) >= w.o.BatchRecords, w.closed
			w.mu.Unlock()
			if full || closed {
				break
			}
			select {
			case <-deadline.C:
				break collect
			case <-w.closing:
				break collect
			case <-w.wake:
			}
		}
		deadline.Stop()
		if rows := w.take(); len(rows) > 0 {
			w.send(rows)
		}
	}
}

// send appends one batch and settles its receipts. The SDK's retries reuse
// the batch's request ID, so a record is never stored twice.
func (w *Writer) send(rows []*Receipt) {
	records := make([]any, len(rows))
	for i, r := range rows {
		records[i] = json.RawMessage(r.raw)
	}
	opts := []Option{WithRequestID(w.base.c.requestID())}
	if w.o.Gzip {
		opts = append(opts, Gzip())
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.o.BatchTimeout)
	result, err := w.base.Append(ctx, records, opts...)
	cancel()
	items := make(map[int]AppendItem, len(result.Items))
	for _, item := range result.Items {
		items[item.Index] = item
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, r := range rows {
		item := items[i]
		item.Index = i
		r.item, r.err = item, err
		if item.Status == "committed" && item.ID != "" {
			r.err = nil // committed even if a later record of the batch failed
		}
		w.pending--
		w.bytes -= len(r.raw) + 1
		r.raw = nil
		close(r.done)
	}
}
