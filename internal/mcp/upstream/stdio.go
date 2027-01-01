package upstream

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type streamTransport struct {
	listChanged atomic.Bool
	process     io.Closer
	connection  mcpsdk.Connection
	gate        chan struct{}
}

func dialStdio(ctx context.Context, executables ExecutableStarter, opts TransportOptions) (*transport, error) {
	if executables == nil {
		return nil, ErrTransport
	}
	process, err := executables.Start(ctx, opts.Stdio, opts.Timeout)
	if err != nil {
		return nil, ErrTransport
	}
	connection, err := (&mcpsdk.IOTransport{Reader: process.Stdout, Writer: process.Stdin, MaxLineLength: 1 << 20}).Connect(ctx)
	if err != nil {
		_ = process.Close()
		return nil, ErrTransport
	}
	return finishTransport(ctx, &transport{wire: &streamTransport{connection: connection, gate: make(chan struct{}, 1), process: process}}, opts)
}

func (c *streamTransport) exchange(ctx context.Context, _ string, id int, method string, params json.RawMessage) (json.RawMessage, error) {
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		return nil, ErrTransport
	}
	requestID, err := streamRequestID(id)
	if err != nil {
		return nil, ErrTransport
	}
	if err := c.connection.Write(ctx, &jsonrpc.Request{ID: requestID, Method: method, Params: params}); err != nil {
		return nil, ErrTransport
	}
	if id == 0 {
		return nil, nil
	}
	serverRequests := 0
	for {
		message, readErr := c.connection.Read(ctx)
		if readErr != nil {
			return nil, ErrTransport
		}
		switch reply := message.(type) {
		case *jsonrpc.Request:
			if reply.ID.IsValid() {
				serverRequests++
				if serverRequests > maxServerRequestsPerExchange {
					return nil, ErrTransport
				}
				if err := c.connection.Write(ctx, serverRequestResponse(reply.ID, reply.Method)); err != nil {
					return nil, ErrTransport
				}
				continue
			}
			if reply.Method == "notifications/tools/list_changed" {
				c.listChanged.Store(true)
			}
		case *jsonrpc.Response:
			if reply.ID != requestID {
				return nil, ErrTransport
			}
			raw, encodeErr := jsonrpc.EncodeMessage(reply)
			if encodeErr != nil {
				return nil, ErrTransport
			}
			return json.RawMessage(raw), nil
		default:
			return nil, ErrTransport
		}
	}
}

func streamRequestID(id int) (jsonrpc.ID, error) {
	if id == 0 {
		return jsonrpc.ID{}, nil
	}
	return jsonrpc.MakeID(float64(id))
}

func (c *streamTransport) changed() bool { return c.listChanged.Load() }

func (c *streamTransport) close(context.Context, string) {
	_ = c.connection.Close()
	if c.process != nil {
		_ = c.process.Close()
	}
}
