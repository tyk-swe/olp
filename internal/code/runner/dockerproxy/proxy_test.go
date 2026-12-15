package dockerproxy_test

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tyk-swe/olp/internal/code/runner/dockerproxy"
)

const (
	id    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	image = "runner@sha256:" + id
	token = "test-token"
	path  = "/containers/" + id
	owned = `{"olp.managed":"true","olp.installation":"local"}`
)

func setup(t *testing.T, engine http.HandlerFunc) (*dockerproxy.Client, string) {
	t.Helper()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	server, err := dockerproxy.NewServer(dockerproxy.Config{EngineURL: docker.URL, Token: token, InstallationID: "local", RunnerImage: image, NetworkName: "private"})
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(server.Handler())
	t.Cleanup(proxy.Close)
	client, err := dockerproxy.NewClient(proxy.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return client, proxy.URL
}

func TestCreate(t *testing.T) {
	t.Parallel()
	for role, command := range map[string]string{"runner": "container-serve", "stage": "container-stage"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			stage := role == "stage"
			var steps atomic.Int32
			client, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("forwarded proxy credentials")
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /networks/private":
					if steps.Add(1) != 1 {
						t.Error("unexpected network check")
					}
					_, _ = fmt.Fprint(w, `{"Name":"private","Internal":true}`)
				case "POST /containers/create":
					if steps.Add(1) != 2 {
						t.Error("created before network check")
					}
					var in struct {
						Image, User string
						Cmd, Env    []string
						Labels      map[string]string
						HostConfig  struct {
							Privileged                          *bool
							ReadonlyRootfs, AutoRemove          bool
							Binds, CapDrop, CapAdd, SecurityOpt []string
							Mounts                              []json.RawMessage
							NetworkMode                         string
							Memory, NanoCpus, PidsLimit         int64
							Tmpfs                               map[string]string
						}
						NetworkingConfig json.RawMessage
					}
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						t.Error(err)
						return
					}
					if in.Image != image || in.User != "65532:65532" || !slices.Equal(in.Cmd, []string{command}) ||
						in.Labels["olp.managed"] != "true" || in.Labels["olp.installation"] != "local" {
						t.Errorf("bad config %+v", in)
					}
					if !slices.Equal(in.Env, []string{"HTTPS_PROXY=https://proxy", "HTTP_PROXY=http://proxy", "NO_PROXY=localhost", "OLP_JOB=a=b"}) {
						t.Errorf("env %v", in.Env)
					}
					h := in.HostConfig
					if h.Privileged == nil || *h.Privileged || !h.ReadonlyRootfs || h.AutoRemove ||
						h.Binds != nil || len(h.Mounts)+len(h.CapAdd) != 0 ||
						!slices.Equal(h.CapDrop, []string{"ALL"}) ||
						!slices.Equal(h.SecurityOpt, []string{"no-new-privileges:true"}) ||
						h.NetworkMode != "private" || in.NetworkingConfig != nil {
						t.Errorf("unsafe config %+v", in)
					}
					multiplier := int64(1)
					if stage {
						multiplier = 2
					}
					if h.Memory != multiplier*(512<<20) || h.NanoCpus != multiplier*1e9 || h.PidsLimit != multiplier*128 || len(h.Tmpfs) != 3 {
						t.Errorf("bad limits %+v", h)
					}
					for mount, mib := range map[string]int64{"/work": 256, "/state": 64, "/tmp": 64} {
						options := strings.Split(h.Tmpfs[mount], ",")
						for _, option := range []string{"noexec", "nosuid", "nodev", fmt.Sprintf("size=%dm", mib*multiplier)} {
							if !slices.Contains(options, option) {
								t.Errorf("%s lacks %s", mount, option)
							}
						}
					}
					w.WriteHeader(201)
					_, _ = fmt.Fprintf(w, `{"Id":%q}`, id)
				case "POST " + path + "/start":
					if steps.Add(1) != 3 {
						t.Error("unexpected start")
					}
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(500)
				}
			})
			create := client.Runner
			if stage {
				create = client.Stage
			}
			result, err := create(t.Context(), dockerproxy.CreateRequest{Env: map[string]string{
				"OLP_JOB": "a=b", "HTTP_PROXY": "http://proxy", "HTTPS_PROXY": "https://proxy", "NO_PROXY": "localhost",
			}})
			if err != nil || result.ID != id || steps.Load() != 3 {
				t.Fatalf("create %+v, %v", result, err)
			}
		})
	}
}

func TestRejectBeforeDocker(t *testing.T) {
	t.Parallel()
	_, base := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected Docker call %s", r.URL) })
	check := func(method, suffix, auth, body string, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+"/v1/containers"+suffix, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", auth)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("%s %s got %d, want %d", method, suffix, resp.StatusCode, status)
		}
	}
	for _, route := range []struct{ method, suffix string }{
		{"GET", ""}, {"GET", "/" + id}, {"GET", "/" + id + "/logs"},
		{"DELETE", "/" + id}, {"POST", "/runner"}, {"POST", "/stage"},
	} {
		for _, auth := range []string{"", "Bearer wrong", token} {
			check(route.method, route.suffix, auth, "{}", 401)
		}
	}
	for _, body := range []string{
		`{"image":"other"}`, `{"HostConfig":{"Privileged":true}}`,
		`{"env":{"PATH":"x"}}`,
		`{"env":{"OLP_X=BAD":"x"}}`,
		`{"env":{"OLP_X":"x\u0000"}}`, "{}{}", "null", `{"env":{"OLP_X":"` + strings.Repeat("x", 33000) + `"}}`,
	} {
		check("POST", "/runner", "Bearer "+token, body, 400)
	}
	check("DELETE", "/name", "Bearer "+token, "", 400)
}

func TestOwnership(t *testing.T) {
	t.Parallel()
	for _, labels := range []string{`{"olp.managed":"true","olp.installation":"other"}`, `{"olp.managed":"false","olp.installation":"local"}`, `{}`} {
		client, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != path+"/json" {
				t.Errorf("unowned action %s", r.URL)
			}
			_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":%s}}`, id, labels)
		})
		_, inspect := client.Inspect(t.Context(), id)
		_, logs := client.Logs(t.Context(), id, 10)
		for _, err := range []error{inspect, logs, client.Delete(t.Context(), id)} {
			if !errors.Is(err, dockerproxy.HTTPError(404)) {
				t.Errorf("labels %s returned %v", labels, err)
			}
		}
	}
}

func frame(stream byte, data string) string {
	return string(binary.BigEndian.AppendUint32([]byte{stream, 0, 0, 0}, uint32(len(data)))) + data
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	var deleted atomic.Bool
	client, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.Method + " " + r.URL.Path {
		case "GET /_ping":
			_, _ = fmt.Fprint(w, "OK")
		case "GET /containers/json":
			var filters map[string][]string
			if json.Unmarshal([]byte(q.Get("filters")), &filters) != nil ||
				!slices.Equal(filters["label"], []string{"olp.managed=true", "olp.installation=local"}) || q.Get("all") != "1" {
				t.Errorf("filters %v", q)
			}
			_, _ = fmt.Fprintf(w, `[{"Id":%q,"Labels":%s,"State":"running"},{"Id":%q,"Labels":{"olp.managed":"true","olp.installation":"other"}}]`, id, owned, strings.Repeat("b", 64))
		case "GET " + path + "/json":
			_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":%s},"State":{"Status":"exited","ExitCode":7}}`, id, owned)
		case "GET " + path + "/logs":
			if q.Get("stdout") != "true" || q.Get("stderr") != "true" {
				t.Error("missing streams")
			}
			switch q.Get("tail") {
			case "5":
				_, _ = io.WriteString(w, frame(1, "one")+frame(2, "err")+frame(1, "two"))
			case "6":
				_, _ = io.WriteString(w, frame(2, strings.Repeat("a", 300000)))
			case "7":
				_, _ = io.WriteString(w, "broken")
			default:
				t.Errorf("tail %s", q.Get("tail"))
			}
		case "DELETE " + path:
			deleted.Store(q.Get("force") == "true")
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(500)
		}
	})
	ctx := t.Context()
	if err := client.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := client.List(ctx); err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].State != "running" {
		t.Fatalf("list %+v %v", rows, err)
	}
	if info, err := client.Inspect(ctx, id); err != nil || info.ID != id || info.State != "exited" || info.ExitCode != 7 {
		t.Fatalf("inspect %+v %v", info, err)
	}
	if logs, err := client.Logs(ctx, id, 5); err != nil || logs.Stdout != "onetwo" || logs.Stderr != "err" || logs.Truncated {
		t.Fatalf("logs %+v %v", logs, err)
	}
	if logs, err := client.Logs(ctx, id, 6); err != nil || len(logs.Stderr) != 256<<10 || !logs.Truncated {
		t.Errorf("oversized logs %d %v", len(logs.Stderr), err)
	}
	for tail, status := range map[int]int{7: 502, -1: 400, 1001: 400} {
		if _, err := client.Logs(ctx, id, tail); !errors.Is(err, dockerproxy.HTTPError(status)) {
			t.Errorf("tail %d got %v", tail, err)
		}
	}
	if err := client.Delete(ctx, id); err != nil || !deleted.Load() {
		t.Errorf("delete %v", err)
	}
}

func TestCreateFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		internal bool
		labels   string
		cleanup  bool
	}{
		{"external network", false, owned, false},
		{"start failed", true, owned, true},
		{"unowned cleanup", true, "{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var removed atomic.Bool
			client, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if !tc.internal && r.URL.Path != "/networks/private" {
					t.Errorf("unexpected request %s", r.URL)
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /networks/private":
					_, _ = fmt.Fprintf(w, `{"Name":"private","Internal":%t}`, tc.internal)
				case "POST /containers/create":
					_, _ = fmt.Fprintf(w, `{"Id":%q}`, id)
				case "POST " + path + "/start":
					w.WriteHeader(500)
				case "GET " + path + "/json":
					_, _ = fmt.Fprintf(w, `{"Id":%q,"Config":{"Labels":%s}}`, id, tc.labels)
				case "DELETE " + path:
					removed.Store(true)
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			})
			_, err := client.Stage(t.Context(), dockerproxy.CreateRequest{})
			if !errors.Is(err, dockerproxy.HTTPError(502)) || removed.Load() != tc.cleanup {
				t.Fatalf("create error %v, removed %t", err, removed.Load())
			}
		})
	}
}

func TestUnixHealth(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var pinged atomic.Bool
	docker := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_ping" {
			t.Errorf("ping %s", r.URL)
		}
		pinged.Store(true)
		w.WriteHeader(500)
	}))
	_ = docker.Listener.Close()
	docker.Listener = listener
	docker.Start()
	t.Cleanup(docker.Close)
	server, err := dockerproxy.NewServer(dockerproxy.Config{EngineURL: "unix://" + socket, Token: token, InstallationID: "local", RunnerImage: image, NetworkName: "private"})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("GET", "/healthz", nil))
	if response.Code != 503 || !pinged.Load() {
		t.Fatalf("health %d", response.Code)
	}
}

func TestInvalidPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ token, image, network, installation string }{
		{"", image, "private", "local"},
		{token, "runner", "private", "local"},
		{token, image, "host", "local"},
		{token, image, "private", ""},
	} {
		_, err := dockerproxy.NewServer(dockerproxy.Config{
			Token: tc.token, RunnerImage: tc.image, NetworkName: tc.network, InstallationID: tc.installation,
		})
		if err == nil {
			t.Errorf("accepted invalid configuration %+v", tc)
		}
	}
}

func TestRunnerImage(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"runner:latest", "ghcr.io/tyk-swe/olp-runner:0.2.0", "localhost:5000/team/runner:v2", image, "runner:v1@sha256:" + id} {
		if _, err := dockerproxy.NewServer(dockerproxy.Config{Token: token, RunnerImage: ref, InstallationID: "local", NetworkName: "private"}); err != nil {
			t.Errorf("rejected %q: %v", ref, err)
		}
	}
	for _, ref := range []string{"", " ", " runner:v1", "runner:v1 ", "runner", "localhost:5000/runner", "runner:", "runner::a", "runner:-a", "bad//path:v1", "bad@sha256:abc", "@sha256:" + id, "a:b:c", "https://runner:v1"} {
		if dockerproxy.ValidImage(ref) {
			t.Errorf("accepted %q", ref)
		}
	}
}
