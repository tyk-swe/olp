package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
)

func (r *Relay) Call(parent context.Context, session string, data []byte) (*http.Response, error) {
	if len(data) > maxRequest || uuid.Validate(session) != nil {
		return nil, errUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, lifetime)
	channel, id := r.channel(session), uuid.NewString()
	reply := channel + ":" + id
	frames, finish, err := r.replies(ctx, cancel, reply)
	if err != nil {
		cancel()
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if r.publish(ctx, channel, id, []byte(deadline.UTC().Format(time.RFC3339Nano))) != nil {
		finish()
		return nil, errUnavailable
	}
	ready := next(ctx, frames)
	if ready.Kind != "ready" || uuid.Validate(string(ready.Data)) != nil {
		finish()
		return nil, errUnavailable
	}
	control := reply + ":" + string(ready.Data)
	done := func() {
		finish()
		cleanup, release := context.WithTimeout(context.WithoutCancel(parent), time.Second)
		defer release()
		_ = r.publish(cleanup, control, "cancel", nil)
	}
	if r.publish(ctx, control, "request", data) != nil {
		done()
		return nil, errUnavailable
	}
	status := next(ctx, frames)
	if status.Kind != "status" || status.Status < 200 || status.Status > 599 {
		done()
		return nil, errUnavailable
	}
	header := make(http.Header)
	if status.Media != "" {
		header.Set("Content-Type", status.Media)
	}
	reader, writer := io.Pipe()
	go func() {
		defer done()
		interrupt := context.AfterFunc(ctx, func() { _ = writer.CloseWithError(errUnavailable) })
		err := r.copyBody(ctx, control, frames, writer)
		interrupt()
		_ = writer.CloseWithError(err)
	}()
	return &http.Response{StatusCode: status.Status, Header: header, Body: &body{reader, cancel}, ContentLength: -1}, nil
}

type body struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (b *body) Close() error {
	b.cancel()
	return b.PipeReader.Close()
}

func next(ctx context.Context, frames <-chan frame) frame {
	select {
	case <-ctx.Done():
		return frame{}
	case f := <-frames:
		return f
	}
}

func (r *Relay) copyBody(ctx context.Context, control string, frames <-chan frame, w io.Writer) error {
	for seq := 1; ; seq++ {
		f := next(ctx, frames)
		if f.Seq != seq {
			return errUnavailable
		}
		if f.Kind == "end" && len(f.Data) == 0 {
			return nil
		}
		if f.Kind != "chunk" || len(f.Data) == 0 || len(f.Data) > chunkSize {
			return errUnavailable
		}
		if _, err := w.Write(f.Data); err != nil {
			return err
		}
		if r.publish(ctx, control, "ack", []byte(strconv.Itoa(seq))) != nil {
			return errUnavailable
		}
	}
}

func (r *Relay) replies(ctx context.Context, cancel context.CancelFunc, reply string) (<-chan frame, func(), error) {
	frames := make(chan frame, 2)
	timer := time.AfterFunc(4*heartbeat, cancel)
	stop, err := r.subscribe(ctx, cancel, reply, func(msg string) {
		tag, payload, err := r.open(reply, msg)
		var f frame
		if err != nil || tag != "" || json.Unmarshal(payload, &f) != nil {
			cancel()
			return
		}
		timer.Reset(4 * heartbeat)
		if f.Kind == "ping" {
			return
		}
		select {
		case frames <- f:
		default:
			cancel()
		}
	})
	if err != nil {
		timer.Stop()
		return nil, nil, err
	}
	return frames, func() { stop(); timer.Stop() }, nil
}
