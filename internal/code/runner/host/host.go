package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
)

const lineLimit = 32 << 20

var (
	errStopped = errors.New("provider host stopped")
	errReply   = errors.New("invalid provider reply")
	errFailed  = errors.New("provider request failed")
)

type Host struct {
	account   string
	expired   atomic.Bool
	process   *os.Process
	done      chan struct{}
	linesDone chan struct{}
	nextID    atomic.Uint64
	active    atomic.Pointer[request]
	lines     chan []byte
	credit    chan struct{}
}

type request struct {
	host        *Host
	id          uint64
	ctx         context.Context
	replies     chan reply
	finished    chan struct{}
	once        sync.Once
	pending     atomic.Int64
	outstanding atomic.Int64
	stream      bool
	headed      bool
}

type reply struct {
	ID       uint64
	Event    string
	Provider string
	Account  string
	Said     string
	Status   int
	Headers  map[string]string
	Data     []byte
	Result   json.RawMessage
	Error    json.RawMessage
}

func Start(cmd *exec.Cmd) (*Host, error) {
	return StartForAccount(cmd, "")
}

func StartForAccount(cmd *exec.Cmd, account string) (*Host, error) {
	if cmd.Stdout != nil || cmd.Stdin != nil {
		return nil, errStopped
	}
	cmd.Stderr = nil
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errStopped
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, errStopped
	}
	if err := cmd.Start(); err != nil {
		return nil, errStopped
	}
	h := &Host{
		account:   account,
		process:   cmd.Process,
		linesDone: make(chan struct{}),
		done:      make(chan struct{}),
		lines:     make(chan []byte, 2),
		credit:    make(chan struct{}, 1),
	}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		h.write(in)
	}()
	go func() {
		h.scan(out)
		_ = h.process.Kill()
		_ = cmd.Wait()
		close(h.linesDone)
		<-writerDone
		close(h.done)
	}()
	return h, nil
}

func (h *Host) TakeExpiry() bool { return h.expired.Swap(false) }

func (h *Host) Done() <-chan struct{} { return h.done }

func (h *Host) Close() error {
	if err := h.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errStopped
	}
	<-h.done
	return nil
}

type message[T any] struct {
	ID     uint64 `json:"id,omitempty"`
	Method string `json:"method"`
	Params T      `json:"params"`
}

type commandParams struct {
	ID uint64 `json:"id"`
	N  int64  `json:"n,omitempty"`
}

func control(method string, id uint64, n int64) []byte {
	data, _ := json.Marshal(message[commandParams]{Method: method, Params: commandParams{id, n}})
	return append(data, '\n')
}

func (h *Host) write(in io.Writer) {
	for {
		select {
		case <-h.linesDone:
			return
		case line := <-h.lines:
			if _, err := in.Write(line); err != nil {
				_ = h.process.Kill()
				return
			}
		case <-h.credit:
			r := h.active.Load()
			if r == nil {
				continue
			}
			n := r.pending.Swap(0)
			if n == 0 {
				continue
			}
			r.outstanding.Add(-n)
			if _, err := in.Write(control("credit", r.id, n)); err != nil {
				_ = h.process.Kill()
				return
			}
		}
	}
}

func (h *Host) scan(out io.Reader) {
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 64<<10), lineLimit+1)
	for scanner.Scan() {
		var m reply
		err := json.Unmarshal(scanner.Bytes(), &m)
		if m.ID == 0 {
			if err == nil && m.Event == "signIn" && m.Said == "expired" && h.account != "" && m.Provider == h.account && m.Account == h.account {
				h.expired.Store(true)
			}
			continue
		}
		r := h.active.Load()
		if r == nil || m.ID != r.id {
			continue
		}
		if err != nil || !r.accept(m) {
			return
		}
	}
}

func (r *request) accept(m reply) bool {
	if m.Event != "" && (m.Error != nil || m.Result != nil) {
		return false
	}
	switch m.Event {
	case "":
		r.finish(false)
	case "head":
		if !r.stream || r.headed || m.Status < 100 || m.Status > 599 {
			return false
		}
		r.headed = true
	case "chunk":
		if m.Headers != nil || !r.headed || len(m.Data) == 0 || len(m.Data) > maxFrame {
			return false
		}
		if r.outstanding.Add(int64(len(m.Data)+overhead)) > window {
			return false
		}
	default:
		return false
	}
	select {
	case r.replies <- m:
		return true
	default:
		return false
	}
}

func (r *request) finish(abort bool) {
	r.once.Do(func() {
		if abort {
			select {
			case r.host.lines <- control("abort", r.id, 0):
			default:
				_ = r.host.process.Kill()
			}
		}
		r.host.active.Store(nil)
		close(r.finished)
	})
}

func (r *request) watch() {
	select {
	case <-r.finished:
	case <-r.host.done:
		r.finish(false)
	case <-r.ctx.Done():
		r.finish(true)
	}
}

func begin[T any](h *Host, ctx context.Context, method string, params T, stream bool) (*request, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-h.done:
		return nil, errStopped
	default:
	}
	id := h.nextID.Add(1)
	data, err := json.Marshal(message[T]{id, method, params})
	if err != nil || len(data) > lineLimit {
		return nil, errors.New("invalid provider request")
	}
	r := &request{
		host: h, id: id, ctx: ctx, stream: stream,
		replies:  make(chan reply, window/overhead+2),
		finished: make(chan struct{}),
	}
	if prev := h.active.Load(); prev != nil {
		prev.finish(true)
	}
	h.active.Store(r)
	select {
	case h.lines <- append(data, '\n'):
		go r.watch()
		return r, nil
	case <-ctx.Done():
		r.finish(false)
		return nil, ctx.Err()
	case <-h.done:
		r.finish(false)
		return nil, errStopped
	}
}

func (r *request) next(closed <-chan struct{}) (reply, error) {
	select {
	case <-closed:
		return reply{}, io.ErrClosedPipe
	case <-r.ctx.Done():
		return reply{}, r.ctx.Err()
	case m := <-r.replies:
		return m, m.failure()
	case <-r.host.done:
		select {
		case m := <-r.replies:
			return m, m.failure()
		default:
			return reply{}, errStopped
		}
	}
}

func (m reply) failure() error {
	if m.Error != nil {
		return errFailed
	}
	if m.Event == "" && m.Result == nil {
		return errReply
	}
	return nil
}

func (h *Host) Call(ctx context.Context, method string, params any, result any) error {
	r, err := begin(h, ctx, method, params, false)
	if err != nil {
		return err
	}
	defer r.finish(true)
	m, err := r.next(nil)
	if err != nil {
		return err
	}
	if result != nil && json.Unmarshal(m.Result, result) != nil {
		return errReply
	}
	return nil
}
