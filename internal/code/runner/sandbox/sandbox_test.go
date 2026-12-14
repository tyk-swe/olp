package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func TestPermissions(t *testing.T) {
	t.Parallel()
	valid := protocol.Permissions{Origins: []string{"https://example.org", "https://example.org:8443", "http://127.0.0.1:80", "http://[::1]:8000", "http://localhost:9000"}, Files: []string{"/home/test/data"}, Executables: []string{"/usr/bin/echo"}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"https://*.example.org", "https://example.org/", "https://example.org:", "https://example.org:0", "https://example.org:65536", "https://example.org#", "https://example.org?x", "https://user@example.org", "http://example.org:80", "http://localhost", "http://[::1]", "https://10.0.0.1", "https://169.254.169.254", "https://[fc00::1]"} {
		if (protocol.Permissions{Origins: []string{raw}}).Validate() == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, file := range []string{"relative", "/", "/home", "/home/test", "/home/test/.ssh/id_rsa", "/tmp", "/usr/bin", "/etc/passwd", "/root", "/dev/null", "/proc/self/environ", "/var/run/docker.sock", "/tmp/x/../y", "/tmp/path:/bin", "/tmp/x\nLD_PRELOAD=bad"} {
		if (protocol.Permissions{Files: []string{file}}).Validate() == nil || (protocol.Permissions{Executables: []string{file}}).Validate() == nil {
			t.Errorf("accepted %q", file)
		}
	}
}

func TestApplicationGrants(t *testing.T) {
	t.Parallel()
	const home = "/home/test"
	const config = home + "/.config"
	for _, file := range []string{config + "/App", config + "/App/settings.json", home + "/.demo/data"} {
		if err := (protocol.Permissions{Files: []string{file}}).Validate(); err != nil {
			t.Error(err)
		}
	}
	for _, file := range []string{
		home, config, config + "/App/credentials", config + "/App/auth.json",
		config + "/App/.ssh/key", config + "/gh/hosts.yml", config + "/gcloud/data",
		config + "/App/socket.sock", config + "/App/.config/Other", home + "/.aws/credentials",
		"/state/auth.json", "/sandbox-home/data", "/dev/shm/olp-state-123",
	} {
		if (protocol.Permissions{Files: []string{file}}).Validate() == nil {
			t.Errorf("accepted file %q", file)
		}
	}
	for _, exe := range []string{config + "/App/tool", "/usr/bin/sh", "/bin/bash"} {
		if (protocol.Permissions{Executables: []string{exe}}).Validate() == nil {
			t.Errorf("accepted executable %q", exe)
		}
	}
}

func TestLocalApplicationTree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	app := home + "/.config/App"
	if err := os.MkdirAll(app, 0700); err != nil {
		t.Fatal(err)
	}
	settings := app + "/settings.json"
	for _, file := range []string{settings, home + "/.config/global"} {
		if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{settings, app} {
		if err := checkTree(path, grantTree); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{home, home + "/.config", home + "/.config/global"} {
		if checkTree(path, grantTree) == nil {
			t.Errorf("exposed %q", path)
		}
	}
	if err := os.Link(settings, home+"/linked"); err != nil {
		t.Fatal(err)
	}
	if checkTree(app, grantTree) == nil {
		t.Fatal("exposed hard link")
	}
	t.Setenv("HOME", t.TempDir())
	if checkTree(home+"/.config/global", grantTree) == nil {
		t.Fatal("exposed another user's configuration")
	}
}

func TestManagedStateIsPrivate(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/dev/shm", "olp-state-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := checkTree(dir, stateTree); err != nil {
		t.Fatal(err)
	}
	if checkTree(dir, codeTree) == nil || checkTree(dir, grantTree) == nil {
		t.Fatal("accepted managed state as code or data")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if checkTree(dir, stateTree) == nil {
		t.Fatal("accepted public managed state")
	}
}

func TestGrantRejectsSocketAndSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := checkTree(root, grantTree); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", root+"/sock")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if checkTree(root, grantTree) == nil {
		t.Fatal("directory exposed socket")
	}
	if err := os.Symlink("/", root+"-link"); err != nil {
		t.Fatal(err)
	}
	if checkTree(root+"-link", grantTree) == nil {
		t.Fatal("followed link to root")
	}
}

func exchange(t *testing.T, dir, request string) *http.Response {
	t.Helper()
	return send(t, dir, request, false)
}

func send(t *testing.T, dir, request string, halfClose bool) *http.Response {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: dir + "/http.sock", Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	if halfClose {
		if err := conn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}

	return response
}

func TestHTTPProxy(t *testing.T) {
	t.Parallel()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		_, _ = io.Copy(w, r.Body)
	}))
	defer service.Close()
	dir, cleanup, err := startProxy(t.Context(), []string{service.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	host := service.Listener.Addr().String()
	body := strings.Repeat("sample", 15000)
	response := exchange(t, dir, fmt.Sprintf("POST %s/ HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\n%s", service.URL, host, len(body), body))
	defer func() { _ = response.Body.Close() }()
	got, err := io.ReadAll(response.Body)
	if err != nil || string(got) != body {
		t.Fatalf("echo returned %d bytes, %v", len(got), err)
	}
	redirect := exchange(t, dir, fmt.Sprintf("GET %s/redirect HTTP/1.1\r\nHost: %s\r\n\r\n", service.URL, host))
	defer func() { _ = redirect.Body.Close() }()
	if redirect.StatusCode != http.StatusFound {
		t.Fatal(redirect.Status)
	}
	for _, line := range []string{"CONNECT " + host + " HTTP/1.1\r\nHost: " + host, "GET " + service.URL + "/ HTTP/1.1\r\nHost: other", "GET http://localhost:1/ HTTP/1.1\r\nHost: localhost:1"} {
		resp := exchange(t, dir, line+"\r\n\r\n")
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 4 {
			t.Fatal(resp.Status)
		}
	}
}

func TestCONNECTProxy(t *testing.T) {
	t.Parallel()
	server, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	go serve(server, func(conn net.Conn) { _, _ = io.Copy(conn, conn) })
	host := server.Addr().String()
	dir, cleanup, err := startProxy(t.Context(), []string{"https://" + host, "https://example.org:8443"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, pair := range [][2]string{{host, "other:443"}, {"example.org:443", "example.org:443"}, {"example.org", "example.org"}, {"other:8443", "other:8443"}} {
		resp := exchange(t, dir, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", pair[0], pair[1]))
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 4 {
			t.Fatal(resp.Status)
		}
	}
	resp := exchange(t, dir, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nping", host, host))
	defer func() { _ = resp.Body.Close() }()
	data := make([]byte, 4)
	if _, err := io.ReadFull(resp.Body, data); err != nil || string(data) != "ping" {
		t.Fatalf("tunnel %q %v", data, err)
	}
	cleanup()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("proxy directory remains")
	}
	if _, err := resp.Body.Read(data); !errors.Is(err, io.EOF) {
		t.Fatalf("tunnel still open: %v", err)
	}
}

func TestCONNECTHalfClose(t *testing.T) {
	t.Parallel()
	server, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	go serve(server, func(conn net.Conn) {
		data, err := io.ReadAll(conn)
		if err == nil {
			_, _ = conn.Write(data)
		}
	})
	host := server.Addr().String()
	dir, cleanup, err := startProxy(t.Context(), []string{"https://" + host})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	resp := send(t, dir, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nping", host, host), true)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "ping" {
		t.Fatalf("response after write EOF = %q, %v", data, err)
	}
}
