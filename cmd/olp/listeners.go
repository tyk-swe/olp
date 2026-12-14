package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tyk-swe/olp/internal/usage/delivery"
)

type listenerConfig struct {
	name, address string
	handler       http.Handler
}

type boundListener struct {
	name   string
	socket net.Listener
	server *listenerServer
	served <-chan struct{}
}

// bindListeners opens every socket before serving traffic and closes earlier
// sockets if a later bind fails. Request lifetimes are independent of startup.
func bindListeners(startup context.Context, configs []listenerConfig, c HTTPConfig, requests context.Context, log *slog.Logger) ([]boundListener, error) {
	errorLog := slog.NewLogLogger(log.Handler(), slog.LevelError)
	listeners := make([]boundListener, 0, len(configs))
	for _, config := range configs {
		socket, err := (&net.ListenConfig{}).Listen(startup, "tcp", config.address)
		if err != nil {
			for _, listener := range listeners {
				_ = listener.socket.Close()
			}
			return nil, fmt.Errorf("bind %s listener: %w", config.name, err)
		}
		listeners = append(listeners, boundListener{
			name:   config.name,
			socket: socket,
			server: &listenerServer{
				handler:  config.handler,
				errorLog: errorLog,
				limit:    c.MaxConnections,
				age:      time.Duration(c.ConnectionMaxAgeSeconds) * time.Second,
				drain:    time.Duration(c.ConnectionDrainTimeoutSeconds) * time.Second,
				requests: requests,
			},
		})
	}
	return listeners, nil
}

func serveListeners(ctx context.Context, listeners []boundListener, mode Mode, log *slog.Logger) error {
	errorsCh := make(chan error, len(listeners))
	for i := range listeners {
		listener := &listeners[i]
		done := make(chan struct{})
		listener.served = done
		go func() {
			defer close(done)
			errorsCh <- listener.server.Serve(listener.socket)
		}()
		log.Info("listener started", "mode", mode, "listener", listener.name, "address", listener.socket.Addr().String())
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-errorsCh:
		return err
	}
}

// Both listeners drain against the same deadline. Forced connection closure
// does not prove that every handler has finished producing metadata.
func drainListeners(ctx context.Context, listeners []boundListener, accounting *delivery.Delivery) {
	var wg sync.WaitGroup
	for _, listener := range listeners {
		wg.Go(func() {
			if err := listener.server.Shutdown(ctx); err != nil {
				if accounting != nil && listener.name == "public" {
					accounting.MarkUnclean()
				}
			}
			// A bound socket also belongs to this cleanup if serving never
			// started. Once serving did start, join its accept loop explicitly.
			_ = listener.socket.Close()
			if listener.served != nil {
				select {
				case <-listener.served:
				case <-ctx.Done():
				}
			}
		})
	}
	wg.Wait()
}

// listenerServer gives each accepted connection its own HTTP server. This lets
// the standard library send HTTP/2 GOAWAY at the connection's maximum age while
// already admitted streams drain; closing a raw socket would truncate them.
// The admission cap bounds both connections and their serving goroutines.
// A hijacked connection (a WebSocket upgrade) belongs to its handler: it stays
// admitted until the handler closes it, and Shutdown closes it at its deadline.
type listenerServer struct {
	handler     http.Handler
	errorLog    *log.Logger
	limit       int
	age, drain  time.Duration
	mu          sync.Mutex
	socket      net.Listener
	closed      bool
	connections map[*connection]struct{}
	requests    context.Context
}

type connection struct {
	server   *http.Server
	conn     *trackedConn
	hijacked atomic.Bool
	// finished closes once the connection's goroutine has released its
	// admission, whether the connection was served, drained or hijacked.
	finished chan struct{}
}

// await waits for the connection's goroutine to finish. http.Server does not
// track hijacked connections, and a hijack untracks the connection before its
// ConnState hook runs, so Shutdown cannot rely on the hijacked flag. If ctx
// ends first, closing the socket also ends a hijacked handler's hold on it.
func (c *connection) await(ctx context.Context) error {
	select {
	case <-c.finished:
		return nil
	case <-ctx.Done():
		_ = c.conn.Close()
		return ctx.Err()
	}
}

func (s *listenerServer) Serve(socket net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = socket.Close()
		return http.ErrServerClosed
	}
	s.socket = socket
	s.connections = make(map[*connection]struct{})
	s.mu.Unlock()
	var delay time.Duration
	for {
		raw, err := socket.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return http.ErrServerClosed
			}
			// Running out of descriptors pauses admission, as in net/http,
			// rather than stopping the listener and the process with it.
			if temporaryAccept(err) {
				delay = min(max(2*delay, 5*time.Millisecond), time.Second)
				time.Sleep(delay)
				continue
			}
			return err
		}
		delay = 0
		s.mu.Lock()
		if s.closed || len(s.connections) >= s.limit {
			s.mu.Unlock()
			_ = raw.Close()
			continue
		}
		conn := &trackedConn{Conn: raw, done: make(chan struct{})}
		entry := &connection{conn: conn, finished: make(chan struct{})}
		one := &singleConnection{conn: conn, done: make(chan struct{})}
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetUnencryptedHTTP2(true)
		server := &http.Server{
			Handler: s.handler, Protocols: protocols, ErrorLog: s.errorLog,
			ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 * 1024,
			BaseContext: func(net.Listener) context.Context { return s.requests },
			ConnState: func(_ net.Conn, state http.ConnState) {
				if state == http.StateHijacked {
					entry.hijacked.Store(true)
				}
				if state == http.StateClosed || state == http.StateHijacked {
					_ = one.Close()
				}
			},
		}
		entry.server = server
		s.connections[entry] = struct{}{}
		s.mu.Unlock()
		go func() {
			defer close(entry.finished)
			if s.age > 0 {
				timer := time.AfterFunc(s.age, func() {
					ctx, cancel := context.WithTimeout(context.Background(), s.drain)
					defer cancel()
					if server.Shutdown(ctx) != nil {
						_ = server.Close()
					}
				})
				defer timer.Stop()
			}
			_ = server.Serve(one)
			// Serve returns when the connection closes or Shutdown closes its
			// listener. Keep admission charged until all streams have drained.
			ctx, cancel := context.WithTimeout(context.Background(), s.drain)
			defer cancel()
			if server.Shutdown(ctx) != nil {
				_ = server.Close()
			}
			if entry.hijacked.Load() {
				// The handler owns the socket now; it stays admitted until
				// the handler or Shutdown closes it.
				<-conn.done
			} else {
				_ = conn.Close()
			}
			s.mu.Lock()
			delete(s.connections, entry)
			s.mu.Unlock()
		}()
	}
}

func (s *listenerServer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	if s.socket != nil {
		_ = s.socket.Close()
	}
	connections := make([]*connection, 0, len(s.connections))
	for entry := range s.connections {
		connections = append(connections, entry)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var result error
	for _, entry := range connections {
		wg.Go(func() {
			err := entry.server.Shutdown(ctx)
			if err != nil {
				// Close also drops a socket the handler hijacked.
				_ = entry.server.Close()
				_ = entry.conn.Close()
			} else {
				err = entry.await(ctx)
			}
			if err != nil {
				mu.Lock()
				result = errors.Join(result, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return result
}

// temporaryAccept reports Accept errors that pass once resources free up.
func temporaryAccept(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM) ||
		errors.Is(err, syscall.ECONNABORTED)
}

// trackedConn reports when the connection is closed, so a hijacked connection
// stays admitted for as long as its handler holds it.
type trackedConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// ReadFrom and CloseWrite keep the TCP fast paths net/http looks for.
func (c *trackedConn) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := c.Conn.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{c.Conn}, r)
}

func (c *trackedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

type singleConnection struct {
	conn     net.Conn
	done     chan struct{}
	once     sync.Once
	accepted bool
}

func (l *singleConnection) Accept() (net.Conn, error) {
	if !l.accepted {
		l.accepted = true
		return l.conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *singleConnection) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *singleConnection) Addr() net.Addr { return l.conn.LocalAddr() }
