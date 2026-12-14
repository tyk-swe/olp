package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

type call struct{ method, contains, reply string }
type script struct {
	done     chan struct{}
	expired  bool
	expireOn string
	stopped  bool
	state    string
	t        *testing.T
	calls    []call
	fetch    func(context.Context, FetchRequest) (*http.Response, error)
}

func (s *script) Done() <-chan struct{} { return s.done }
func (s *script) TakeExpiry() bool {
	expired := s.expired
	s.expired = false
	return expired
}

func (s *script) Call(_ context.Context, method string, params, result any) error {
	s.t.Helper()
	data, err := json.Marshal(params)
	if err != nil || len(s.calls) == 0 || s.calls[0].method != method {
		s.t.Fatalf("unexpected provider call %s", method)
	}
	next := s.calls[0]
	s.calls = s.calls[1:]
	if strings.HasPrefix(next.contains, "{") {
		var got, want any
		if json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(next.contains), &want) != nil || !reflect.DeepEqual(got, want) {
			s.t.Fatalf("%s got %s, want %s", method, data, next.contains)
		}
	} else if !bytes.Contains(data, []byte(next.contains)) {
		s.t.Fatalf("unexpected params for %s", method)
	}
	if s.expireOn == method {
		s.expired = true
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal([]byte(next.reply), result)
}

func (s *script) Fetch(ctx context.Context, in FetchRequest) (*http.Response, error) {
	if s.expired {
		return nil, errRequest
	}
	if s.fetch == nil {
		return nil, errors.New("unexpected fetch")
	}
	return s.fetch(ctx, in)
}

const signed = `[{"id":"p","signedIn":true,"usage":true,"actions":true,"checkin":true,"renews":true,"npm":"@ai-sdk/openai","api":"https://private.invalid","models":[{"id":"m"}]}]`
const saved = `{"ok":true,"provider":"p","account":"p"}`

func setup(t *testing.T, placement, listing string, calls ...call) (*Agent, *script) {
	t.Helper()
	cfg := Config{Spec: "demo", Pairing: protocol.Pairing{Provider: "p", Placement: placement, SettingsDigest: protocol.Digest([]byte("{}"))}, AccountDir: t.TempDir()}
	a, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	mock := &script{t: t, done: make(chan struct{}), calls: append([]call{
		{"init", "demo", `{"plugins":[{"spec":"demo","provides":["other","p"]}]}`},
		{"providers", "", listing},
	}, calls...)}
	a.start = func(c sandbox.Config) (rpc, func() error, error) {
		if placement == protocol.Managed && filepath.Dir(c.State) != "/dev/shm" {
			t.Fatal("unexpected state placement")
		}
		if placement == protocol.Paired && c.State != filepath.Join(a.cfg.AccountDir, "state") {
			t.Fatal("unexpected account mount")
		}
		mock.state = c.State
		return mock, func() error { mock.stopped = true; return nil }, nil
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
		if len(mock.calls) > 0 {
			t.Errorf("missing %s", mock.calls[0].method)
		}
	})
	return a, mock
}

func post(t *testing.T, a *Agent, path string, in any, want int) protocol.Snapshot {
	t.Helper()
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "POST", path, &body))
	if w.Code != want || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("unexpected %s response %d %s", path, w.Code, w.Body.String())
	}
	var out protocol.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestManagedCheckpoint(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, protocol.Managed, `[{"id":"other"},{"id":"p"}]`)
	in := protocol.Initialize{Pairing: a.cfg.Pairing, State: []byte("seed")}
	wrong := in
	wrong.Pairing.SettingsDigest = protocol.Digest(nil)
	post(t, a, "/initialize", wrong, 400)
	post(t, a, "/command", protocol.Command{Kind: protocol.KindInspect}, 400)
	out := post(t, a, "/initialize", in, 200)
	if string(out.State) != "seed" || out.Result.Status.Models == nil || out.Result.Status.Methods == nil {
		t.Fatal("missing seed or public arrays")
	}
	post(t, a, "/initialize", in, 400)
	file := filepath.Join(a.state, "auth.json")
	if err := os.WriteFile(file, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	if string(post(t, a, "/snapshot", nil, 200).State) != "updated" {
		t.Fatal("stale checkpoint")
	}
	if err := os.Truncate(file, protocol.MaxState+1); err != nil {
		t.Fatal(err)
	}
	post(t, a, "/snapshot", nil, 502)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(file, 0600); err != nil {
		t.Fatal(err)
	}
	post(t, a, "/snapshot", nil, 502)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	post(t, a, "/snapshot", nil, 502)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("state retained")
	}
}

func TestOAuthSteps(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"code", "auto"} {
		t.Run(method, func(t *testing.T) {
			codeValue := "answer"
			if method == "auto" {
				codeValue = ""
			}
			a, _ := setup(t, protocol.Paired, `[{"id":"other"},{"id":"p","methods":[{"type":"oauth"}]}]`,
				call{"prompt", "", `{"prompt":{"type":"select","key":"region","options":[{"value":"us"}]}}`},
				call{"validate", "us", `{"error":"private"}`}, call{"validate", "us", "{}"},
				call{"prompt", `"region":"us"`, "{}"},
				call{"authorize", `"region":"us"`, `{"ok":true,"session":"private","method":"` + method + `","url":"https://login.invalid","instructions":"Open"}`},
				call{"callback", `"code":"` + codeValue + `","session":"private"`, saved}, call{"providers", "refresh", signed})
			in := protocol.Initialize{Pairing: a.cfg.Pairing}
			post(t, a, "/initialize", protocol.Initialize{Pairing: in.Pairing, State: []byte("remote")}, 400)
			post(t, a, "/initialize", in, 200)
			if err := os.WriteFile(filepath.Join(a.cfg.AccountDir, "state", "auth.json"), []byte("private"), 0600); err != nil {
				t.Fatal(err)
			}
			if len(post(t, a, "/snapshot", nil, 200).State) != 0 {
				t.Fatal("paired state exported")
			}
			start := protocol.Command{Kind: protocol.KindStart}
			post(t, a, "/command", start, http.StatusBadRequest)
			localStep := func(in protocol.Command) protocol.Snapshot {
				t.Helper()
				out, err := a.Command(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			first := localStep(start).Result
			answer := protocol.Command{Kind: protocol.KindAnswer, Step: first.Step, Answer: "us"}
			retry := localStep(answer).Result
			if retry.Message == "" || retry.Step == first.Step {
				t.Fatal("invalid answer did not rotate step")
			}
			if _, err := a.Command(t.Context(), answer); err == nil {
				t.Fatal("reused a stale approval step")
			}
			auth := localStep(protocol.Command{Kind: protocol.KindAnswer, Step: retry.Step, Answer: "us"}).Result
			if auth.URL == "" || auth.Message != "Open" || auth.Prompt == nil || (auth.Prompt.Type == "confirm") != (method == "auto") {
				t.Fatal("missing authorization instructions")
			}
			finish := protocol.Command{Kind: protocol.KindAnswer, Step: auth.Step, Answer: "answer"}
			out := localStep(finish)
			if !ids.Valid(out.Identity) || !out.Result.Status.SignedIn || len(out.State) > 0 {
				t.Fatal("invalid sign-in result")
			}
			if _, err := a.Command(t.Context(), finish); err == nil {
				t.Fatal("reused a completed callback")
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			next, _ := setup(t, protocol.Paired, `[{"id":"p","methods":[{"type":"api","keyless":true}]}]`,
				call{"prompt", "", "{}"}, call{"apiKey", `"key":""`, saved}, call{"providers", "refresh", signed})
			next.cfg.AccountDir = a.cfg.AccountDir
			if got := post(t, next, "/initialize", in, 200); got.Identity != out.Identity {
				t.Fatal("lost paired identity")
			}
			post(t, next, "/command", start, 400)
			local, err := next.Command(t.Context(), start)
			if err != nil || !ids.Valid(local.Identity) || local.Identity == out.Identity {
				t.Fatal("local login did not rotate identity")
			}
		})
	}
}

func TestAccountCommands(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, protocol.Managed, `[{"id":"p","methods":[{"type":"api"}]}]`,
		call{"prompt", "", "{}"}, call{"prompt", "", "{}"}, call{"apiKey", "", `{"ok":true,"provider":"p","account":"p#2"}`},
		call{"prompt", "", "{}"}, call{"apiKey", `"key":"private"`, saved}, call{"providers", "refresh", signed},
		call{"usage", "", `{"actions":[{"id":"go"}]}`}, call{"action", `"id":"go"`, `{"message":"done"}`},
		call{"checkin", "", `{"message":"ok"}`}, call{"providers", "refresh", signed},
		call{"keepSignedIn", accountParams, `{"error":"private"}`}, call{"keepSignedIn", accountParams, `{"gone":true,"error":"private"}`})
	if _, err := a.Initialize(t.Context(), protocol.Initialize{Pairing: a.cfg.Pairing}); err != nil {
		t.Fatal(err)
	}
	start := protocol.Command{Kind: protocol.KindStart}
	first := post(t, a, "/command", start, 200).Result
	post(t, a, "/command", protocol.Command{Kind: protocol.KindCancel}, 200)
	second := post(t, a, "/command", start, 200).Result
	post(t, a, "/command", protocol.Command{Kind: protocol.KindAnswer, Step: first.Step, Answer: "private"}, 400)
	post(t, a, "/command", protocol.Command{Kind: protocol.KindAnswer, Step: second.Step, Answer: "private"}, 502)
	third := post(t, a, "/command", start, 200).Result
	post(t, a, "/command", protocol.Command{Kind: protocol.KindAnswer, Step: third.Step, Answer: "private"}, 200)
	post(t, a, "/command", protocol.Command{Kind: protocol.KindInspect}, 200)
	post(t, a, "/command", protocol.Command{Kind: "load"}, 400)
	action := protocol.Command{Kind: protocol.KindAction, ActionID: "go"}
	post(t, a, "/command", action, 400)
	quota := post(t, a, "/command", protocol.Command{Kind: protocol.KindUsage}, 200).Result.Status.Quota
	if quota == nil || quota.Windows == nil {
		t.Fatal("missing usage")
	}
	post(t, a, "/command", protocol.Command{Kind: protocol.KindAction, ActionID: "unknown"}, 400)
	if post(t, a, "/command", action, 200).Result.Message != "done" {
		t.Fatal("missing action result")
	}
	post(t, a, "/command", action, 400)
	post(t, a, "/command", protocol.Command{Kind: protocol.KindCheckin}, 200)
	post(t, a, "/command", protocol.Command{Kind: protocol.KindRefresh}, 200)
	post(t, a, "/command", protocol.Command{Kind: protocol.KindRenew}, 502)
	if post(t, a, "/command", protocol.Command{Kind: protocol.KindRenew}, 200).Result.Status.SignedIn {
		t.Fatal("expired account still signed in")
	}
}

func TestFetch(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stream", "truncate", "error", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testFetch(t, mode) })
		})
	}
}

func testFetch(t *testing.T, mode string) {
	a, rpc := setup(t, protocol.Managed, signed, call{"load", "", `{"apiKey":"private"}`})
	id := ids.New()
	post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: id, State: []byte("auth")}, 200)
	in := protocol.Inference{Model: "m", Protocol: code.ProtocolResponses, Session: "session", Body: []byte(`{"model":"m"}`)}
	post(t, a, "/fetch", in, 400)
	in.Identity = ids.New()
	post(t, a, "/fetch", in, 400)
	in.Identity = id
	in.Protocol = code.ProtocolChat
	post(t, a, "/fetch", in, 400)
	in.Protocol = code.ProtocolResponses
	reader, writer := io.Pipe()
	defer func() {
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rpc.fetch = func(c context.Context, req FetchRequest) (*http.Response, error) {
		if req.Session != in.Session || req.Headers["authorization"] != "" || req.Headers["accept"] != "text/event-stream" {
			return nil, errFailed
		}
		headers := http.Header{"Content-Type": {"text/event-stream"}, "Retry-After": {"1"}}
		if mode == "error" {
			return &http.Response{StatusCode: 429, Header: headers, Body: io.NopCloser(strings.NewReader("private"))}, nil
		}
		context.AfterFunc(c, func() { _ = writer.CloseWithError(c.Err()) })
		return &http.Response{StatusCode: 200, Header: headers, Body: reader}, nil
	}
	data, _ := json.Marshal(in)
	req := httptest.NewRequestWithContext(ctx, "POST", "/fetch", bytes.NewReader(data))
	req.Header.Set("Authorization", "private")
	req.Header.Set("Accept", "text/event-stream")
	if mode == "error" {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, req)
		if w.Code != 429 || strings.Contains(w.Body.String(), "private") {
			t.Fatal("provider error exposed")
		}
		return
	}
	w := &streamRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{}, 2)}
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		a.ServeHTTP(w, req)
	}()
	select {
	case <-w.flushed:
	case <-done:
		t.Fatal("missing initial flush")
	}
	if _, err := io.WriteString(writer, "data: hello\n\n"); err != nil {
		t.Fatal(err)
	}
	<-w.flushed
	if w.Body.String() != "data: hello\n\n" || len(w.Header()) != 1 || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatal("unexpected stream")
	}
	queued, stop := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() {
		_, err := a.Command(queued, protocol.Command{Kind: protocol.KindInspect})
		result <- err
	}()
	synctest.Wait()
	stop()
	if <-result == nil {
		t.Fatal("command interrupted a live stream")
	}
	switch mode {
	case "truncate":
		_ = writer.CloseWithError(io.ErrUnexpectedEOF)
	case "cancel":
		cancel()
	default:
		_ = writer.Close()
	}
	aborted := <-done
	if mode == "stream" && aborted != nil || mode != "stream" && aborted != http.ErrAbortHandler {
		t.Fatal("incorrect stream termination")
	}
	post(t, a, "/snapshot", nil, 200)
}

type streamRecorder struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
}

func (w *streamRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.flushed <- struct{}{}
}

func TestFetchAliasedRejection(t *testing.T) {
	t.Parallel()
	const aliased = `[{"id":"p","signedIn":true,"npm":"@ai-sdk/openai-compatible","api":"https://provider.invalid/v1","models":[{"id":"chat","apiId":"real"}]}]`
	a, rpc := setup(t, protocol.Managed, aliased, call{"load", "", `{"fetch":true}`})
	id := ids.New()
	post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: id}, 200)
	rpc.fetch = func(context.Context, FetchRequest) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody}, nil
	}
	post(t, a, "/fetch", protocol.Inference{Identity: id, Model: "chat", Protocol: code.ProtocolChat, Body: []byte(`{"model":"chat"}`)}, 429)
}

func TestFetchPreservesPlainTextRejectionStatus(t *testing.T) {
	t.Parallel()
	a, rpc := setup(t, protocol.Managed, signed, call{"load", "", `{"fetch":true}`})
	id := ids.New()
	post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: id}, 200)
	rpc.fetch = func(context.Context, FetchRequest) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"text/plain"}}, Body: io.NopCloser(strings.NewReader("private"))}, nil
	}
	post(t, a, "/fetch", protocol.Inference{Identity: id, Model: "m", Protocol: code.ProtocolResponses, Body: []byte(`{"model":"m"}`)}, 429)
}

func TestFetchSignIn(t *testing.T) {
	t.Parallel()
	for _, signIn := range []string{"", "kept", "renewed", "expired"} {
		t.Run(signIn, func(t *testing.T) {
			t.Parallel()
			a, rpc := setup(t, protocol.Managed, signed, call{"load", "", `{"fetch":true}`})
			id := ids.New()
			post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: id}, 200)
			rpc.fetch = func(context.Context, FetchRequest) (*http.Response, error) {
				headers := http.Header{"Content-Type": {"application/json"}}
				if signIn != "" {
					headers.Set("X-Magpie-Sign-In", signIn)
				}
				return &http.Response{StatusCode: 401, Header: headers, Body: io.NopCloser(strings.NewReader("private"))}, nil
			}
			in := protocol.Inference{Identity: id, Model: "m", Protocol: code.ProtocolResponses, Body: []byte(`{"model":"m"}`)}
			post(t, a, "/fetch", in, 401)
			out := post(t, a, "/snapshot", nil, 200)
			if out.Identity != id || out.Result.Status.SignedIn != (signIn != "expired") {
				t.Fatal("unexpected sign-in status after fetch")
			}
			if signIn == "expired" {
				post(t, a, "/fetch", in, 400)
			}
		})
	}
}

func TestUsageExpiry(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, protocol.Managed, `[{"id":"p","signedIn":true,"usage":true,"methods":[{"type":"api"}]}]`,
		call{"usage", "", `{"error":"private expired","signIn":"kept"}`},
		call{"usage", "", `{"error":"private","signIn":"expired"}`})
	id := ids.New()
	post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: id}, 200)
	usage := protocol.Command{Kind: protocol.KindUsage}
	post(t, a, "/command", usage, 502)
	if !post(t, a, "/snapshot", nil, 200).Result.Status.SignedIn {
		t.Fatal("transient error signed out account")
	}
	out := post(t, a, "/command", usage, 200)
	if out.Result.Status.SignedIn || out.Identity != id || out.Result.Status.Quota != nil {
		t.Fatal("usage did not report expiry")
	}
	for _, kind := range []protocol.CommandKind{protocol.KindUsage, protocol.KindRefresh, protocol.KindStart, protocol.KindCancel} {
		post(t, a, "/command", protocol.Command{Kind: kind}, 400)
	}
}

func TestExpiryDuringFetch(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"load", "fetch"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			a, mock := setup(t, protocol.Managed, signed, call{"load", "", `{"fetch":true}`})
			id := ids.New()
			post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: id}, 200)
			mock.expireOn = mode
			mock.fetch = func(context.Context, FetchRequest) (*http.Response, error) {
				if mode == "load" {
					t.Fatal("fetch after expiry")
				}
				mock.expired = true
				return nil, errRequest
			}
			in := protocol.Inference{Identity: id, Model: "m", Protocol: code.ProtocolResponses, Body: []byte(`{"model":"m"}`)}
			post(t, a, "/fetch", in, 502)
			if post(t, a, "/snapshot", nil, 200).Result.Status.SignedIn {
				t.Fatal("lost sign-in event on failed fetch")
			}
			post(t, a, "/fetch", in, 400)
		})
	}
}

func TestHostExpiryAndExit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a, mock := setup(t, protocol.Managed, signed, call{"providers", "refresh", signed})
	post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: ids.New()}, 200)
	mock.expireOn = "providers"
	if post(t, a, "/command", protocol.Command{Kind: protocol.KindRefresh}, 200).Result.Status.SignedIn {
		t.Fatal("listing overrode expiry")
	}
	close(mock.done)
	select {
	case <-a.Context().Done():
	case <-ctx.Done():
		t.Fatal("host exit did not disconnect agent")
	}
	post(t, a, "/snapshot", nil, 503)
}

func TestDiscoveryFailureKeepsLastKnownAccess(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, protocol.Managed, signed,
		call{"providers", "refresh", `[{"id":"p","signedIn":true,"fellBack":true,"models":[]}]`},
		call{"providers", "refresh", `[{"id":"p","signedIn":true,"models":[]}]`})
	first := post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing, Identity: ids.New()}, 200).Result.Status
	refresh := func() protocol.Status {
		return post(t, a, "/command", protocol.Command{Kind: protocol.KindRefresh}, 200).Result.Status
	}
	if current := refresh(); !current.Fallback || len(current.Models) != 1 || current.Models[0] != first.Models[0] {
		t.Fatal("a fallback listing displaced a previously discovered model")
	}
	if current := refresh(); current.Fallback || len(current.Models) != 0 {
		t.Fatal("kept a model after the provider withdrew it")
	}
}

func TestPairedAccountBinding(t *testing.T) {
	t.Parallel()
	const login = `[{"id":"p","methods":[{"type":"api","keyless":true}]}]`
	const first = `[{"id":"p","signedIn":true,"accountId":"private-one","npm":"@ai-sdk/openai","models":[{"id":"m"}]}]`
	const same = `[{"id":"p","signedIn":true,"accounts":[{"key":"p","accountId":"private-one"}],"npm":"@ai-sdk/openai","models":[{"id":"m"}]}]`
	const changed = `[{"id":"p","signedIn":true,"accountId":"private-two","fellBack":true,"npm":"@ai-sdk/openai","models":[{"id":"other"}]}]`
	a, _ := setup(t, protocol.Paired, login,
		call{"prompt", "", "{}"}, call{"apiKey", "", saved}, call{"providers", "refresh", first},
		call{"providers", "refresh", "invalid"}, call{"providers", "refresh", same}, call{"providers", "refresh", changed})
	in := protocol.Initialize{Pairing: a.cfg.Pairing}
	post(t, a, "/initialize", in, 200)
	out, err := a.Command(t.Context(), protocol.Command{Kind: protocol.KindStart})
	if err != nil || !out.Result.Status.SignedIn || !ids.Valid(out.Identity) {
		t.Fatal("failed to sign in", err)
	}
	refresh := protocol.Command{Kind: protocol.KindRefresh}
	post(t, a, "/command", refresh, 502)
	if got := post(t, a, "/command", refresh, 200); !got.Result.Status.SignedIn || got.Identity != out.Identity {
		t.Fatal("lost the same account after a transient failure")
	}
	checkSignedOut := func(agent *Agent, got protocol.Snapshot) {
		t.Helper()
		if got.Result.Status.SignedIn || got.Identity != out.Identity || len(got.Result.Status.Models) != 0 {
			t.Fatal("account change retained access or replaced the paired identity")
		}
		post(t, agent, "/fetch", protocol.Inference{Identity: out.Identity, Model: "m", Protocol: code.ProtocolResponses}, 400)
		post(t, agent, "/command", refresh, 400)
	}
	checkSignedOut(a, post(t, a, "/command", refresh, 200))
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	for name, listing := range map[string]string{"same": same, "changed": changed, "missing": signed} {
		t.Run(name, func(t *testing.T) {
			next, _ := setup(t, protocol.Paired, listing)
			next.cfg.AccountDir = a.cfg.AccountDir
			got := post(t, next, "/initialize", in, 200)
			if name != "same" {
				checkSignedOut(next, got)
			} else if !got.Result.Status.SignedIn || got.Identity != out.Identity {
				t.Fatal("same account did not reconnect")
			}
		})
	}
}

func TestManagedAccountReferenceAppears(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, protocol.Managed, signed, call{"providers", "refresh", `[{"id":"p","signedIn":true,"accountId":"private"}]`})
	in := protocol.Initialize{Pairing: a.cfg.Pairing, Identity: ids.New(), State: []byte("seed")}
	post(t, a, "/initialize", in, 200)
	if err := os.WriteFile(filepath.Join(a.state, "auth.json"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	out := post(t, a, "/command", protocol.Command{Kind: protocol.KindRefresh}, 200)
	if out.Result.Status.SignedIn || out.Identity != in.Identity || len(out.State) != 0 || len(post(t, a, "/snapshot", nil, 200).State) != 0 {
		t.Fatal("exported a different account under the original identity")
	}
}

func TestLoginBeforeFailedDiscoveryNeverReusesPairedIdentity(t *testing.T) {
	t.Parallel()
	for _, prior := range []string{"", ids.New()} {
		a, _ := setup(t, protocol.Paired, `[{"id":"p","methods":[{"type":"api","keyless":true}]}]`,
			call{"prompt", "", "{}"}, call{"apiKey", "", saved}, call{"providers", "refresh", "invalid"})
		dir := a.cfg.AccountDir
		if prior != "" {
			if err := saveIdentity(dir, prior); err != nil {
				t.Fatal(err)
			}
		}
		in := protocol.Initialize{Pairing: a.cfg.Pairing}
		post(t, a, "/initialize", in, 200)
		if _, err := a.Command(t.Context(), protocol.Command{Kind: protocol.KindStart}); err == nil {
			t.Fatal("accepted a login without discovery")
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		last := ""
		for range 2 {
			next, _ := setup(t, protocol.Paired, signed)
			next.cfg.AccountDir = dir
			got := post(t, next, "/initialize", in, 200)
			if !got.Result.Status.SignedIn || !ids.Valid(got.Identity) || got.Identity == prior || last != "" && last != got.Identity {
				t.Fatal("restarting after failed discovery did not bind a fresh stable identity")
			}
			if prior != "" {
				post(t, next, "/fetch", protocol.Inference{Identity: prior, Model: "m", Protocol: code.ProtocolResponses}, 400)
			}
			last = got.Identity
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestFailedInitializeStopsHost(t *testing.T) {
	t.Parallel()
	a, mock := setup(t, protocol.Managed, `[{"id":"other"}]`)
	post(t, a, "/initialize", protocol.Initialize{Pairing: a.cfg.Pairing}, 502)
	if !mock.stopped || a.Context().Err() == nil {
		t.Fatal("host still running after failed initialization")
	}
	if _, err := os.Stat(mock.state); mock.state == "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("managed state retained")
	}
}
