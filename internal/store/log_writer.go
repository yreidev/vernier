package store

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	DefaultLogBufferSize    = 2048
	DefaultLogBatchSize     = 64
	DefaultLogFlushInterval = 250 * time.Millisecond
	DefaultPruneInterval    = 10 * time.Minute
)

// LogWriterOptions configures the buffered async request log writer and ring-buffer pruner.
type LogWriterOptions struct {
	BufferSize       int
	BatchSize        int
	FlushInterval    time.Duration
	PruneInterval    time.Duration
	LogRetentionDays int
	LogMaxRows       int
}

type flushRequest struct {
	done chan error
}

// LogWriter asynchronously batches RequestLog inserts, synchronously accumulates client_keys
// usage counters per batch, and periodically enforces INV-STORE-02 log retention & max-row bounds.
type LogWriter struct {
	store         *Store
	batchSize     int
	flushInterval time.Duration
	pruneInterval time.Duration
	retentionDays int
	maxRows       int

	ch         chan domain.RequestLog
	flushCh    chan flushRequest
	stopCh     chan struct{}
	writerDone chan struct{}
	closed     atomic.Bool
	dropped    atomic.Int64
	enqMu      sync.RWMutex
	wg         sync.WaitGroup
	stopOnce   sync.Once
}

// NewLogWriter constructs and starts the background batch writer and ring-buffer prune goroutines.
func NewLogWriter(store *Store, opts LogWriterOptions) *LogWriter {
	bufSize := opts.BufferSize
	if bufSize <= 0 {
		bufSize = DefaultLogBufferSize
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultLogBatchSize
	}
	flushInterval := opts.FlushInterval
	if flushInterval <= 0 {
		flushInterval = DefaultLogFlushInterval
	}
	pruneInterval := opts.PruneInterval
	if pruneInterval <= 0 {
		pruneInterval = DefaultPruneInterval
	}
	retentionDays := opts.LogRetentionDays
	if retentionDays <= 0 {
		retentionDays = 7
	}
	maxRows := opts.LogMaxRows
	if maxRows <= 0 {
		maxRows = 100000
	}

	w := &LogWriter{
		store:         store,
		batchSize:     batchSize,
		flushInterval: flushInterval,
		pruneInterval: pruneInterval,
		retentionDays: retentionDays,
		maxRows:       maxRows,
		ch:            make(chan domain.RequestLog, bufSize),
		flushCh:       make(chan flushRequest),
		stopCh:        make(chan struct{}),
		writerDone:    make(chan struct{}),
	}

	w.wg.Add(2)
	go w.writeLoop()
	go w.pruneLoop()
	return w
}

// Enqueue submits a RequestLog without blocking the data-plane hot path.
// Returns false if the buffer is full or the writer has been closed.
func (w *LogWriter) Enqueue(entry domain.RequestLog) bool {
	if entry.ID == "" {
		entry.ID = domain.NewID("req")
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	} else {
		entry.CreatedAt = entry.CreatedAt.UTC()
	}

	w.enqMu.RLock()
	defer w.enqMu.RUnlock()
	if w.closed.Load() {
		w.dropped.Add(1)
		return false
	}
	select {
	case w.ch <- entry:
		return true
	default:
		w.dropped.Add(1)
		return false
	}
}

// Write submits a RequestLog asynchronously (alias for Enqueue).
func (w *LogWriter) Write(entry domain.RequestLog) {
	w.Enqueue(entry)
}

// Flush blocks until all logs queued prior to this call have been persisted to the store.
func (w *LogWriter) Flush(ctx context.Context) error {
	if w.closed.Load() {
		return nil
	}
	req := flushRequest{done: make(chan error, 1)}
	select {
	case w.flushCh <- req:
	case <-w.stopCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case err := <-req.done:
		return err
	case <-w.writerDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PruneNow runs INV-STORE-02 retention and max-row pruning immediately.
func (w *LogWriter) PruneNow(ctx context.Context) (int64, error) {
	return w.store.PruneRequestLogs(ctx, w.retentionDays, w.maxRows)
}

// DroppedCount returns the number of logs dropped due to channel saturation or post-close writes.
func (w *LogWriter) DroppedCount() int64 {
	return w.dropped.Load()
}

// Close stops accepting new logs, drains and flushes all buffered entries, and shuts down background loops.
func (w *LogWriter) Close(ctx context.Context) error {
	w.stopOnce.Do(func() {
		w.enqMu.Lock()
		w.closed.Store(true)
		close(w.ch)
		w.enqMu.Unlock()
		close(w.stopCh)
	})

	done := make(chan struct{})
	go func() {
		w.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *LogWriter) writeLoop() {
	defer w.wg.Done()
	defer close(w.writerDone)

	ticker := time.NewTicker(w.flushInterval)
	defer ticker.Stop()

	batch := make([]domain.RequestLog, 0, w.batchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := w.store.InsertRequestLogsWithUsage(ctx, batch)
		cancel()
		if err != nil {
			slog.Error("store: failed to flush request logs batch", "count", len(batch), "err", err)
		}
		batch = batch[:0]
		return err
	}

	drainAvailable := func() {
		for {
			select {
			case item, ok := <-w.ch:
				if !ok {
					return
				}
				batch = append(batch, item)
				if len(batch) >= w.batchSize {
					_ = flush()
				}
			default:
				return
			}
		}
	}

	for {
		select {
		case item, ok := <-w.ch:
			if !ok {
				_ = flush()
				return
			}
			batch = append(batch, item)
			if len(batch) >= w.batchSize {
				_ = flush()
			}
		case <-ticker.C:
			_ = flush()
		case req := <-w.flushCh:
			drainAvailable()
			req.done <- flush()
		}
	}
}

func (w *LogWriter) pruneLoop() {
	defer w.wg.Done()

	ticker := time.NewTicker(w.pruneInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopCh:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			deleted, err := w.store.PruneRequestLogs(ctx, w.retentionDays, w.maxRows)
			cancel()
			if err != nil {
				slog.Error("store: request_logs ring prune failed", "err", err)
			} else if deleted > 0 {
				slog.Info("store: pruned expired/overflow request logs", "deleted", deleted)
			}
		}
	}
}
