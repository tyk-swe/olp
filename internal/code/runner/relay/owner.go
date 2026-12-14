package relay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
)

func (r *Relay) serve(parent context.Context, reply string, deadline time.Time, handle func(context.Context, []byte) (*http.Response, error)) {
	limit, cancelLimit := context.WithTimeout(parent, lifetime)
	defer cancelLimit()
	ctx, cancel := context.WithDeadline(limit, deadline)
	defer cancel()
	nonce := uuid.NewString()
	control := reply + ":" + nonce
	requests := make(chan []byte, 1)
	credits := make(chan string, 1)
	stop, err := r.subscribe(ctx, cancel, control, func(msg string) {
		id, data, err := r.open(control, msg)
		if err != nil {
			cancel()
			return
		}
		switch id {
		case "request":
			select {
			case requests <- data:
			default:
				cancel()
			}
		case "ack":
			select {
			case credits <- string(data):
			default:
				cancel()
			}
		default:
			cancel()
		}
	})
	if err != nil {
		return
	}
	defer stop()
	if r.send(ctx, reply, frame{Kind: "ready", Data: []byte(nonce)}) != nil {
		return
	}
	go r.keepAlive(ctx, cancel, reply)
	select {
	case <-ctx.Done():
		return
	case data := <-requests:
		if len(data) > maxRequest || ctx.Err() != nil {
			return
		}
		resp, err := handle(ctx, data)
		if err != nil || resp == nil || resp.Body == nil {
			_ = r.send(ctx, reply, frame{Kind: "error"})
			return
		}
		closeBody := sync.OnceFunc(func() { _ = resp.Body.Close() })
		defer closeBody()
		defer context.AfterFunc(ctx, closeBody)()
		r.stream(ctx, reply, resp, credits)
	}
}

func (r *Relay) keepAlive(ctx context.Context, cancel context.CancelFunc, reply string) {
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if r.send(ctx, reply, frame{Kind: "ping"}) != nil {
				cancel()
				return
			}
		}
	}
}

func (r *Relay) stream(ctx context.Context, reply string, resp *http.Response, credits <-chan string) {
	if r.send(ctx, reply, frame{Kind: "status", Status: resp.StatusCode, Media: mediaType(resp.Header)}) != nil {
		return
	}
	buf := make([]byte, chunkSize)
	seq := 1
	for ctx.Err() == nil {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if r.send(ctx, reply, frame{Kind: "chunk", Seq: seq, Data: buf[:n]}) != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case ack := <-credits:
				if ack != strconv.Itoa(seq) {
					return
				}
			}
			seq++
		}
		if errors.Is(err, io.EOF) {
			_ = r.send(ctx, reply, frame{Kind: "end", Seq: seq})
			return
		}
		if err != nil {
			_ = r.send(ctx, reply, frame{Kind: "error"})
			return
		}
	}
}
