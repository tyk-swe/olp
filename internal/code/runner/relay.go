package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	maxRequest = 24 << 20
	chunkSize  = 32 << 10
	lifetime   = 10 * time.Minute
	heartbeat  = 5 * time.Second
)

var errUnavailable = errors.New("runner relay unavailable")

type Relay struct {
	client *coordination.Client
	vault  secrets.SecretStore
}

func NewRelay(client *coordination.Client, vault secrets.SecretStore) *Relay {
	if client == nil || vault.Keys == nil {
		return nil
	}
	return &Relay{client, vault}
}

type frameKind string

const (
	frameReady  frameKind = "ready"
	frameStatus frameKind = "status"
	frameChunk  frameKind = "chunk"
	frameEnd    frameKind = "end"
	framePing   frameKind = "ping"
	frameError  frameKind = "error"
)

type frame struct {
	Kind    frameKind
	Problem *problem.Problem `json:",omitempty"`
	Seq     int
	Status  int
	Media   string
	Data    []byte
}

func (r *Relay) channel(session string) string {
	return coordination.Namespace(r.vault.Installation) + "runner-relay:" + session
}

func (r *Relay) publish(ctx context.Context, channel, id string, data []byte) error {
	keys := r.vault.Keys
	sealed, err := keys.Seal(r.vault.Installation, secrets.ProviderContinuation, "runner-relay:"+channel+":"+id, data)
	if err != nil {
		return errUnavailable
	}
	msg := id + ":" + strconv.Itoa(keys.Active) + ":" + string(sealed)
	n, err := r.client.Do(ctx, "PUBLISH", channel, msg)
	if err != nil || n != int64(1) {
		return errUnavailable
	}
	return nil
}

func (r *Relay) send(ctx context.Context, channel string, f frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return errUnavailable
	}
	return r.publish(ctx, channel, "", data)
}

func (r *Relay) open(channel, msg string) (string, []byte, error) {
	id, rest, _ := strings.Cut(msg, ":")
	version, sealed, _ := strings.Cut(rest, ":")
	v, err := strconv.Atoi(version)
	if err != nil {
		return "", nil, errUnavailable
	}
	data, err := r.vault.Keys.Open(r.vault.Installation, secrets.ProviderContinuation, "runner-relay:"+channel+":"+id, v, []byte(sealed))
	return id, data, err
}

func (r *Relay) subscribe(ctx context.Context, cancel context.CancelFunc, channel string, receive func(string)) (func(), error) {
	lost, release, err := r.client.Subscribe(ctx, channel, receive)
	if err != nil {
		cancel()
		return nil, errUnavailable
	}
	stop := sync.OnceFunc(func() { cancel(); release() })
	go func() {
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case err, open := <-lost:
				if !open || err != nil {
					return
				}
			}
		}
	}()
	return stop, nil
}

func (r *Relay) Listen(parent context.Context, session string, handle func(context.Context, []byte) (*http.Response, error)) (<-chan struct{}, func(), error) {
	if !ids.Valid(session) {
		return nil, nil, errUnavailable
	}
	ctx, cancel := context.WithCancel(parent)
	channel := r.channel(session)
	var mu sync.Mutex
	var active sync.WaitGroup
	slots := make(chan struct{}, 16)
	stop, err := r.subscribe(ctx, cancel, channel, func(msg string) {
		id, data, err := r.open(channel, msg)
		if err != nil || !ids.Valid(id) {
			return
		}
		deadline, err := time.Parse(time.RFC3339Nano, string(data))
		if err != nil || !deadline.After(time.Now()) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			active.Go(func() {
				defer func() { <-slots }()
				r.serve(ctx, channel+":"+id, deadline, handle)
			})
		default:
		}
	})
	if err != nil {
		return nil, nil, err
	}
	return ctx.Done(), func() {
		stop()
		mu.Lock()
		defer mu.Unlock()
		active.Wait()
	}, nil
}

func (r *Relay) Call(parent context.Context, session string, data []byte) (*http.Response, error) {
	if len(data) > maxRequest || !ids.Valid(session) {
		return nil, errUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, lifetime)
	channel, id := r.channel(session), ids.New()
	reply := channel + ":" + id
	frames, finish, err := r.replies(ctx, cancel, reply)
	if err != nil {
		return nil, err
	}
	exchange := func(channel, tag string, payload []byte) frame {
		if r.publish(ctx, channel, tag, payload) != nil {
			return frame{}
		}
		return next(ctx, frames)
	}
	deadline, _ := ctx.Deadline()
	ready := exchange(channel, id, []byte(deadline.UTC().Format(time.RFC3339Nano)))
	if ready.Kind != frameReady || !ids.Valid(string(ready.Data)) {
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
	status := exchange(control, "request", data)
	if status.Kind != frameStatus || status.Status < 200 || status.Status > 599 {
		done()
		if status.Kind == frameError && status.Problem != nil {
			return nil, status.Problem
		}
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

func next[T any](ctx context.Context, ch <-chan T) T {
	select {
	case <-ctx.Done():
		var zero T
		return zero
	case value := <-ch:
		return value
	}
}

func enqueue[T any](ch chan<- T, value T, cancel context.CancelFunc) {
	select {
	case ch <- value:
	default:
		cancel()
	}
}

func (r *Relay) copyBody(ctx context.Context, control string, frames <-chan frame, w io.Writer) error {
	for seq := 1; ; seq++ {
		f := next(ctx, frames)
		if f.Seq != seq {
			return errUnavailable
		}
		if f.Kind == frameEnd && len(f.Data) == 0 {
			return nil
		}
		if f.Kind != frameChunk || len(f.Data) == 0 || len(f.Data) > chunkSize {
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
		if f.Kind != framePing {
			enqueue(frames, f, cancel)
		}
	})
	if err != nil {
		timer.Stop()
		return nil, nil, err
	}
	return frames, func() { stop(); timer.Stop() }, nil
}

func (r *Relay) serve(parent context.Context, reply string, deadline time.Time, handle func(context.Context, []byte) (*http.Response, error)) {
	limit, cancelLimit := context.WithTimeout(parent, lifetime)
	defer cancelLimit()
	ctx, cancel := context.WithDeadline(limit, deadline)
	defer cancel()
	nonce := ids.New()
	control := reply + ":" + nonce
	requests := make(chan []byte, 1)
	credits := make(chan string, 1)
	stop, err := r.subscribe(ctx, cancel, control, func(msg string) {
		id, data, err := r.open(control, msg)
		switch {
		case err != nil:
			cancel()
		case id == "request":
			enqueue(requests, data, cancel)
		case id == "ack":
			enqueue(credits, string(data), cancel)
		default:
			cancel()
		}
	})
	if err != nil {
		return
	}
	defer stop()
	if r.send(ctx, reply, frame{Kind: frameReady, Data: []byte(nonce)}) != nil {
		return
	}
	go r.keepAlive(ctx, cancel, reply)
	data := next(ctx, requests)
	if len(data) > maxRequest || ctx.Err() != nil {
		return
	}
	resp, err := handle(ctx, data)
	if err != nil || resp == nil || resp.Body == nil {
		refusal, _ := errors.AsType[*problem.Problem](err)
		_ = r.send(ctx, reply, frame{Kind: frameError, Problem: refusal})
		return
	}
	closeBody := sync.OnceFunc(func() { _ = resp.Body.Close() })
	defer closeBody()
	defer context.AfterFunc(ctx, closeBody)()
	r.stream(ctx, reply, resp, credits)
}

func (r *Relay) keepAlive(ctx context.Context, cancel context.CancelFunc, reply string) {
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if r.send(ctx, reply, frame{Kind: framePing}) != nil {
				cancel()
				return
			}
		}
	}
}

func (r *Relay) stream(ctx context.Context, reply string, resp *http.Response, credits <-chan string) {
	if r.send(ctx, reply, frame{Kind: frameStatus, Status: resp.StatusCode, Media: protocol.MediaType(resp.Header)}) != nil {
		return
	}
	buf := make([]byte, chunkSize)
	seq := 1
	for ctx.Err() == nil {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if r.send(ctx, reply, frame{Kind: frameChunk, Seq: seq, Data: buf[:n]}) != nil {
				return
			}
			if next(ctx, credits) != strconv.Itoa(seq) {
				return
			}
			seq++
		}
		if errors.Is(err, io.EOF) {
			_ = r.send(ctx, reply, frame{Kind: frameEnd, Seq: seq})
			return
		}
		if err != nil {
			_ = r.send(ctx, reply, frame{Kind: frameError})
			return
		}
	}
}
