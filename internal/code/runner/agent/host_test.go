package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const secret = "sensitive-child-output"

type command struct {
	ID     int
	Method string
	Params struct {
		ID, N, Window                         int
		Method, Body, Token, Account, Session string
		Headers                               map[string]string
	}
}

func TestProviderChild(t *testing.T) {
	if os.Getenv("OLP_FAKE_PROVIDER") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, secret)
	lines := bufio.NewScanner(os.Stdin)
	var token string
	var stream, paid, aborted int
	for lines.Scan() {
		var c command
		if json.Unmarshal(lines.Bytes(), &c) != nil {
			os.Exit(1)
		}
		fmt.Println(secret)
		fmt.Printf(`{"event":"log","message":"%s"}`+"\n", secret)
		switch c.Method {
		case "login":
			token = c.Params.Token
			fmt.Printf("{\"id\":%d,\"result\":null}\n", c.ID)
		case "check":
			fmt.Printf(`{"id":%d,"result":{"token":%q,"aborted":%d}}`+"\n", c.ID, token, aborted)
		case "fail":
			fmt.Printf(`{"id":%d,"error":{"message":"%s"}}`+"\n", c.ID, secret)
		case "die":
			os.Exit(1)
		case "fetch":
			if c.Params.Method != "POST" || c.Params.Body != "/wA=" || c.Params.Window != 512<<10 || c.Params.Account != "account" || c.Params.Session != "session" || c.Params.Headers["X-Test"] != "test" {
				os.Exit(2)
			}
			stream, paid = c.ID, 0
			fmt.Printf(`{"id":%d,"event":"head","status":201,"headers":{"x-stream":"ok","content-encoding":"gzip","content-length":"1"}}`+"\n", stream)
			fmt.Printf(`{"id":%d,"event":"chunk","data":"YWI="}`+"\n", stream)
			if token == "overflow" {
				for range 255 {
					fmt.Printf(`{"id":%d,"event":"chunk","data":"YQ=="}`+"\n", stream)
				}
			}
		case "credit":
			if c.Params.ID != stream || c.Params.N <= 0 {
				os.Exit(3)
			}
			paid += c.Params.N
			switch paid {
			case 2:
				fmt.Printf(`{"id":%d,"event":"chunk","data":"Yw=="}`+"\n", stream)
			case 1, 2050:
			case 2051:
				fmt.Printf(`{"id":%d,"event":"chunk","data":"/w=="}`+"\n", stream)
				if token == "fail" {
					fmt.Printf(`{"id":%d,"error":{"message":"%s"}}`+"\n", stream, secret)
				} else {
					fmt.Printf(`{"id":%d,"result":null}`+"\n", stream)
				}
			case 4099, 4100:
			default:
				os.Exit(4)
			}
		case "abort":
			if c.Params.ID != stream {
				os.Exit(5)
			}
			aborted++
			fmt.Printf(`{"id":%d,"result":null}`+"\n", stream)
		}
	}
	os.Exit(0)
}

func start(t *testing.T) (*childHost, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProviderChild$")
	cmd.Env = append(os.Environ(), "OLP_FAKE_PROVIDER=1", "GORACE=atexit_sleep_ms=0")
	var output bytes.Buffer
	cmd.Stderr = &output
	h, err := startHost(cmd, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
		if output.Len() != 0 {
			t.Error("forwarded child stderr")
		}
	})
	return h, ctx
}

func fetch(t *testing.T, h *childHost, ctx context.Context) io.ReadCloser {
	t.Helper()
	res, err := h.Fetch(ctx, FetchRequest{Account: "account", Session: "session", Body: []byte{255, 0}, Headers: map[string]string{"X-Test": "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := res.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	if res.StatusCode != 201 || res.Header.Get("X-Stream") != "ok" || res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Length") != "" {
		t.Fatal("unexpected response metadata")
	}
	return res.Body
}

func TestFetchReaderCredit(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "fail"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			h, ctx := start(t)
			if err := h.Call(ctx, "login", map[string]string{"token": mode}, nil); err != nil {
				t.Fatal(err)
			}
			body := fetch(t, h, ctx)
			for _, want := range []byte{'a', 'b', 'c', 255} {
				var p [1]byte
				if n, err := body.Read(p[:]); n != 1 || err != nil || p[0] != want {
					t.Fatalf("read %d bytes, got %x want %x, error %v", n, p, want, err)
				}
			}
			_, err := body.Read(make([]byte, 1))
			if mode == "success" && err != io.EOF {
				t.Fatalf("want EOF, got %v", err)
			}
			if mode == "fail" && (err == nil || err == io.EOF || strings.Contains(err.Error(), secret)) {
				t.Fatal("expected sanitized stream failure")
			}
		})
	}
}

func TestFetchAbortAndReuse(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"close", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			h, ctx := start(t)
			if err := h.Call(ctx, "login", map[string]string{"token": "saved"}, nil); err != nil {
				t.Fatal(err)
			}
			stream, cancel := context.WithCancel(ctx)
			defer cancel()
			body := fetch(t, h, stream)
			if mode == "cancel" {
				cancel()
				if _, err := body.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else if err := body.Close(); err != nil {
				t.Fatal(err)
			}
			var state struct {
				Token   string
				Aborted int
			}
			if err := h.Call(ctx, "check", nil, &state); err != nil || state.Token != "saved" || state.Aborted != 1 {
				t.Fatalf("unexpected state %+v, error %v", state, err)
			}
		})
	}
}

func TestCallFailureAndExit(t *testing.T) {
	t.Parallel()
	h, ctx := start(t)
	for _, method := range []string{"fail", "die"} {
		err := h.Call(ctx, method, nil, nil)
		if err == nil || strings.Contains(err.Error(), secret) || ctx.Err() != nil {
			t.Fatalf("expected sanitized failure for %s", method)
		}
	}
	select {
	case <-h.Done():
	case <-ctx.Done():
		t.Fatal("child not reaped")
	}
	if err := h.Call(ctx, "check", nil, nil); err == nil || ctx.Err() != nil {
		t.Fatal("dead child accepted request")
	}
}

func TestUnreadStreamExceedingWindowStopsChild(t *testing.T) {
	t.Parallel()
	h, ctx := start(t)
	if err := h.Call(ctx, "login", map[string]string{"token": "overflow"}, nil); err != nil {
		t.Fatal(err)
	}
	body := fetch(t, h, ctx)
	select {
	case <-h.Done():
	case <-ctx.Done():
		t.Fatal("child exceeded its window without being stopped")
	}
	if _, err := io.ReadAll(body); err == nil || ctx.Err() != nil {
		t.Fatal("lost stream failure after child stopped")
	}
}

func TestSignInEvents(t *testing.T) {
	t.Parallel()
	h := &childHost{account: "p"}
	h.scan(strings.NewReader(`{"event":"signIn","provider":"p","account":"p#2","said":"expired"}
{"event":"signIn","provider":"other","account":"p","said":"expired"}
{"event":"signIn","provider":"p","account":"p","said":"kept"}`))
	if h.TakeExpiry() {
		t.Fatal("unrelated event signed out account")
	}
	h.scan(strings.NewReader(`{"event":"signIn","provider":"p","account":"p","said":"expired"}`))
	if !h.TakeExpiry() || h.TakeExpiry() {
		t.Fatal("expected one expiry")
	}
}
