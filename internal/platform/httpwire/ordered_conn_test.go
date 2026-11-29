package httpwire

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestOrderedRequestConnRewritesOrderAndCasing(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() {
		_ = clientSide.Close()
		_ = serverSide.Close()
	})

	order := func(_, target string) []string {
		if strings.HasPrefix(target, "/v1/messages/count_tokens") {
			return []string{"Accept", "Authorization", "anthropic-beta", "x-app", "Host", "Content-Length"}
		}
		return []string{
			"Accept",
			"Authorization",
			"Content-Type",
			"User-Agent",
			"X-Stainless-OS",
			"anthropic-beta",
			"anthropic-version",
			"x-app",
			"x-client-request-id",
			"Host",
			"Content-Length",
		}
	}

	wrapped := NewOrderedRequestConn(clientSide, order)
	rawReq := strings.Join([]string{
		"POST /v1/messages HTTP/1.1",
		"Host: api.anthropic.com",
		"Content-Length: 13",
		"X-Unlisted: keep-me",
		"X-Client-Request-Id: req-123",
		"X-App: cli",
		"Anthropic-Version: 2023-06-01",
		"Anthropic-Beta: claude-code-20250219",
		"X-Stainless-Os: MacOS",
		"User-Agent: claude-cli/2.1.321 (external, cli)",
		"Content-Type: application/json",
		"Authorization: Bearer tok",
		"Accept: application/json",
		"",
		`{"hello":123}`,
	}, "\r\n")

	received := make(chan string, 1)
	go func() {
		buf, _ := io.ReadAll(serverSide)
		received <- string(buf)
	}()

	// Write in fragmented chunks to verify incremental header buffering and body passthrough.
	for _, chunk := range []string{rawReq[:25], rawReq[25:140], rawReq[140:]} {
		n, err := wrapped.Write([]byte(chunk))
		if err != nil || n != len(chunk) {
			t.Fatalf("Write(%d) = (%d, %v)", len(chunk), n, err)
		}
	}
	_ = wrapped.Close()

	wire := <-received
	want := strings.Join([]string{
		"POST /v1/messages HTTP/1.1",
		"Accept: application/json",
		"Authorization: Bearer tok",
		"Content-Type: application/json",
		"User-Agent: claude-cli/2.1.321 (external, cli)",
		"X-Stainless-OS: MacOS",
		"anthropic-beta: claude-code-20250219",
		"anthropic-version: 2023-06-01",
		"x-app: cli",
		"x-client-request-id: req-123",
		"Host: api.anthropic.com",
		"Content-Length: 13",
		"X-Unlisted: keep-me",
		"",
		`{"hello":123}`,
	}, "\r\n")
	if wire != want {
		t.Fatalf("wire mismatch:\ngot:\n%s\nwant:\n%s", wire, want)
	}
}

func TestOrderedRequestConnHandlesChunkedAndSequentialRequests(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() {
		_ = clientSide.Close()
		_ = serverSide.Close()
	})

	wrapped := NewOrderedRequestConn(clientSide, func(_, _ string) []string {
		return []string{"x-app", "anthropic-beta", "Transfer-Encoding", "Host"}
	})

	req1 := strings.Join([]string{
		"POST /v1/messages HTTP/1.1",
		"Host: api.anthropic.com",
		"Transfer-Encoding: chunked",
		"Anthropic-Beta: beta-1",
		"X-App: cli",
		"",
		"5\r\nhello\r\n6;ext=1\r\n world\r\n0\r\nX-Trailer: ok\r\n\r\n",
	}, "\r\n")
	req2 := strings.Join([]string{
		"POST /v1/messages HTTP/1.1",
		"Host: api.anthropic.com",
		"Content-Length: 2",
		"Anthropic-Beta: beta-2",
		"X-App: cli",
		"",
		"{}",
	}, "\r\n")

	type parsedReq struct {
		wireHeader string
		body       string
	}
	results := make(chan []parsedReq, 1)
	go func() {
		reader := bufio.NewReader(serverSide)
		var out []parsedReq
		for range 2 {
			var headerBuf bytes.Buffer
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					results <- out
					return
				}
				headerBuf.WriteString(line)
				if line == "\r\n" {
					break
				}
			}
			parsed, err := http.ReadRequest(bufio.NewReader(io.MultiReader(bytes.NewReader(headerBuf.Bytes()), reader)))
			if err != nil {
				results <- out
				return
			}
			body, _ := io.ReadAll(parsed.Body)
			_ = parsed.Body.Close()
			out = append(out, parsedReq{wireHeader: headerBuf.String(), body: string(body)})
		}
		results <- out
	}()

	payload := req1 + req2
	if _, err := wrapped.Write([]byte(payload)); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	_ = wrapped.Close()

	got := <-results
	if len(got) != 2 {
		t.Fatalf("expected 2 requests parsed, got %d", len(got))
	}
	if got[0].body != "hello world" {
		t.Fatalf("chunked body mismatch: got %q", got[0].body)
	}
	if !strings.Contains(got[0].wireHeader, "x-app: cli\r\nanthropic-beta: beta-1\r\nTransfer-Encoding: chunked\r\nHost: api.anthropic.com\r\n") {
		t.Fatalf("req1 header order mismatch:\n%s", got[0].wireHeader)
	}
	if got[1].body != "{}" {
		t.Fatalf("second request body mismatch: got %q", got[1].body)
	}
	if !strings.Contains(got[1].wireHeader, "x-app: cli\r\nanthropic-beta: beta-2\r\nHost: api.anthropic.com\r\n") {
		t.Fatalf("req2 header order mismatch:\n%s", got[1].wireHeader)
	}
}
