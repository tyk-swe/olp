package delivery

import (
	"context"
	"log/slog"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
)

const (
	// streamWriteTimeout bounds one XADD. A Valkey that has stopped answering
	// must not hold the buffer hostage: the write is retried instead.
	streamWriteTimeout = time.Second
	writerRetryFloor   = 25 * time.Millisecond
	writerRetryCeiling = 5 * time.Second
	writerBatchLimit   = 64
)

// StreamWriter is the command surface needed to append metadata.
type StreamWriter interface {
	Do(context.Context, ...string) (any, error)
}

type pipelineStreamWriter interface {
	Pipeline(context.Context, ...[]string) ([]any, error)
}

// runWriter drains until Close has stopped intake and the buffer is empty.
// Cancelling ctx aborts the drain and records everything left as loss.
// Exactly one goroutine per emitter runs it.
func (d *Delivery) runWriter(ctx context.Context, client StreamWriter, stream string, log *slog.Logger) {
	pipeliner, canPipeline := client.(pipelineStreamWriter)
	for {
		batch, closed, cancelled := d.nextBatch(ctx, canPipeline, log)
		if cancelled {
			d.abandonAndDrain(0)
			return
		}
		if len(batch) == 1 {
			if !d.write(ctx, client, stream, batch[0], log) {
				d.abandonAndDrain(1)
				return
			}
			d.persisted.Add(1)
		} else if len(batch) > 1 {
			if unwritten := d.writeBatch(ctx, pipeliner, stream, batch, log); unwritten > 0 {
				d.abandonAndDrain(int64(unwritten))
				return
			}
		}
		if closed {
			return
		}
	}
}

func (d *Delivery) nextBatch(ctx context.Context, canPipeline bool, log *slog.Logger) ([][]byte, bool, bool) {
	for {
		if ctx.Err() != nil {
			return nil, false, true
		}
		select {
		case <-ctx.Done():
			return nil, false, true
		case event, ok := <-d.events:
			if !ok {
				return nil, true, false
			}
			payload, err := usage.Encode(&event)
			if err != nil {
				log.Error("request metadata event could not be encoded", "error", err)
				d.countLoss(&d.abandoned, 1)
				continue
			}
			batch := [][]byte{payload}
			if !canPipeline {
				return batch, false, false
			}
			return d.drainReady(batch, log)
		}
	}
}

func (d *Delivery) drainReady(batch [][]byte, log *slog.Logger) ([][]byte, bool, bool) {
	for len(batch) < writerBatchLimit {
		select {
		case event, ok := <-d.events:
			if !ok {
				return batch, true, false
			}
			payload, err := usage.Encode(&event)
			if err != nil {
				log.Error("request metadata event could not be encoded", "error", err)
				d.countLoss(&d.abandoned, 1)
				continue
			}
			batch = append(batch, payload)
		default:
			return batch, false, false
		}
	}
	return batch, false, false
}

// write retries one event until Valkey accepts it or the process is shutting
// down. It reports whether the event reached the stream.
func (d *Delivery) write(ctx context.Context, client StreamWriter, stream string, payload []byte, log *slog.Logger) bool {
	backoff := writerRetryFloor
	for {
		// The write deliberately outlives a cancelled ctx: an XADD abandoned in
		// flight has an unknown outcome, and a duplicate delivery costs one
		// idempotent receipt while a lost one costs an unexplained gap.
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamWriteTimeout)
		_, err := client.Do(write, "XADD", stream, "*", "event", string(payload))
		cancel()
		if err == nil {
			d.retrying.Store(false)
			return true
		}
		if !d.retrying.Swap(true) {
			d.invalidateHealth()
		}
		log.Warn("request metadata stream write failed; retrying", "error", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, writerRetryCeiling)
	}
}

func (d *Delivery) writeBatch(ctx context.Context, client pipelineStreamWriter, stream string, batch [][]byte, log *slog.Logger) int {
	remaining := batch
	backoff := writerRetryFloor
	for len(remaining) > 0 {
		commands := make([][]string, len(remaining))
		for index, payload := range remaining {
			commands[index] = []string{"XADD", stream, "*", "event", string(payload)}
		}
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamWriteTimeout)
		replies, err := client.Pipeline(write, commands...)
		cancel()
		if err == nil && len(replies) == len(remaining) {
			var failed [][]byte
			var firstErr error
			for index, reply := range replies {
				if replyErr, isErr := reply.(error); isErr {
					failed = append(failed, remaining[index])
					if firstErr == nil {
						firstErr = replyErr
					}
					continue
				}
				d.persisted.Add(1)
			}
			if len(failed) == 0 {
				d.retrying.Store(false)
				return 0
			}
			remaining = failed
			err = firstErr
		}
		if !d.retrying.Swap(true) {
			d.invalidateHealth()
		}
		log.Warn("request metadata stream write failed; retrying", "error", err)
		select {
		case <-ctx.Done():
			return len(remaining)
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, writerRetryCeiling)
	}
	return 0
}
