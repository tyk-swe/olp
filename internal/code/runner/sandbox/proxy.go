package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

const socket = "/proxy/http.sock"

type allowlist map[string]protocol.Origin

func startProxy(ctx context.Context, origins []string) (string, func(), error) {
	allowed := make(allowlist, len(origins))
	for _, raw := range origins {
		target, err := protocol.ParseOrigin(raw)
		if err != nil {
			return "", nil, err
		}
		allowed[target.Scheme+"://"+target.Address] = target
	}
	dir, err := os.MkdirTemp("/tmp", "olp-proxy-")
	if err != nil {
		return "", nil, err
	}
	listener, err := net.Listen("unix", dir+"/http.sock")
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	go serve(listener, func(conn net.Conn) { allowed.handle(lifetime, conn) })
	return dir, func() {
		cancel()
		_ = listener.Close()
		_ = os.RemoveAll(dir)
	}, nil
}

func serve(listener net.Listener, handle func(net.Conn)) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			handle(conn)
		}()
	}
}

func readRequest(conn net.Conn) (*http.Request, *bufio.Reader, error) {
	var head bytes.Buffer
	limited := &io.LimitedReader{R: conn, N: 64 << 10}
	reader := bufio.NewReader(io.TeeReader(limited, &head))
	req, err := http.ReadRequest(reader)
	if err != nil {
		return nil, nil, err
	}
	reader.Reset(io.MultiReader(bytes.NewReader(head.Bytes()[head.Len()-reader.Buffered():]), conn))
	header := bufio.NewReader(bytes.NewReader(head.Bytes()))
	if _, err := header.ReadString('\n'); err != nil {
		return nil, nil, err
	}
	fields, err := textproto.NewReader(header).ReadMIMEHeader()
	if err != nil || len(fields.Values("Host")) != 1 || !strings.EqualFold(fields.Get("Host"), req.Host) {
		return nil, nil, errors.New("proxy authority mismatch")
	}
	return req, reader, nil
}

func (a allowlist) handle(ctx context.Context, conn net.Conn) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	req, reader, err := readRequest(conn)
	if err != nil {
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\n\r\n")
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	target, ok := a.destination(req)
	if !ok {
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\n\r\n")
		return
	}
	if req.Method == http.MethodConnect {
		upstream, err := target.Policy.DialContext(ctx, "tcp", target.Address)
		if err != nil {
			badGateway(conn)
			return
		}
		defer func() { _ = upstream.Close() }()
		defer context.AfterFunc(ctx, func() { _ = upstream.Close() })()
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		bridge(conn, reader, upstream)
		return
	}
	transport := target.Policy.Transport(30 * time.Second)
	defer transport.CloseIdleConnections()
	out := req.Clone(ctx)
	out.RequestURI = ""
	out.Close = true
	out.Header.Del("Proxy-Authorization")
	out.Header.Del("Proxy-Connection")
	resp, err := transport.RoundTrip(out)
	if err != nil {
		badGateway(conn)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	resp.Close = true
	_ = resp.Write(conn)
}

func (a allowlist) destination(req *http.Request) (protocol.Origin, bool) {
	if req.Method == http.MethodConnect {
		if req.RequestURI != req.Host {
			return protocol.Origin{}, false
		}
		dst, ok := a["https://"+strings.ToLower(req.Host)]
		return dst, ok
	}
	if req.URL.Scheme != "http" || req.URL.User != nil || req.URL.Host != req.Host {
		return protocol.Origin{}, false
	}
	dst, ok := a["http://"+strings.ToLower(req.Host)]
	return dst, ok
}

func badGateway(conn net.Conn) { _, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n") }

func bridge(client net.Conn, reader io.Reader, upstream net.Conn) {
	done := make(chan struct{})
	pump := func(dst net.Conn, src io.Reader) {
		_, err := io.Copy(dst, src)
		if w, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
			_ = w.CloseWrite()
			return
		}
		_ = dst.Close()
	}
	go func() { defer close(done); pump(upstream, reader) }()
	pump(client, upstream)
	<-done
}
