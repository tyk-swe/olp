//go:build qualification

package qualification_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/tests/harness"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/plugin/abi"
)

type runRecord struct {
	Client         string `json:"client"`
	ClientVersion  string `json:"client_version"`
	ClientExecuted bool   `json:"client_executed"`
	Platform       string `json:"platform"`
	Adapter        string `json:"adapter"`
	Profile        string `json:"profile"`
	Model          string `json:"model"`
	Protocol       string `json:"protocol"`
	Transport      string `json:"transport"`
	Result         string `json:"result"`
	Evidence       string `json:"evidence"`
	Driver         string `json:"driver"`
	Detail         string `json:"detail,omitempty"`
}

type reportWriter struct {
	out io.Writer
}

func (w *reportWriter) emit(t *testing.T, record runRecord) {
	t.Helper()
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.out.Write(append(encoded, '\n')); err != nil {
		t.Fatal(err)
	}
}

type laneReport struct {
	writer  *reportWriter
	order   []string
	pending map[string]runRecord
}

func newLaneReport(writer *reportWriter, lanes []lane) *laneReport {
	report := &laneReport{writer: writer, pending: map[string]runRecord{}}
	for _, l := range lanes {
		report.order = append(report.order, l.name())
		report.pending[l.name()] = l.record("no_signal", "lane did not complete", "", false)
	}
	return report
}

func (r *laneReport) complete(t *testing.T, record runRecord) {
	t.Helper()
	delete(r.pending, laneName(record.Client, record.Adapter, record.Profile, record.Transport))
	r.writer.emit(t, record)
}

func (r *laneReport) flush(t *testing.T) {
	t.Helper()
	for _, name := range r.order {
		if record, ok := r.pending[name]; ok {
			r.writer.emit(t, record)
		}
	}
}

type laneClient struct {
	name, binary string
}

type laneSeed struct {
	adapter       string
	profile       string
	manifest      func() abi.Manifest
	token         string
	principal     string
	facts         map[string]string
	pluginOptions map[string]string
	expiresAt     *time.Time
}

type lane struct {
	client      laneClient
	seed        laneSeed
	protocol    string
	transport   string
	model       string
	translation bool
	toolLoop    bool
}

func (l lane) transportName() string {
	if l.transport != "" {
		return l.transport
	}
	return "http"
}

func (l lane) modelName() string {
	if l.model != "" {
		return l.model
	}
	return vendorModel
}

func (l lane) name() string {
	return laneName(l.client.name, l.seed.adapter, l.seed.profile, l.transportName())
}

func adapterHasMultipleProfiles(adapterName string) bool {
	vendor, ok := adapter.Lookup(code.Adapter(adapterName))
	return ok && len(vendor.Manifest().Profiles) > 1
}

func laneName(client, adapterName, profile, transport string) string {
	name := client + "-" + adapterName
	if profile != "" && adapterHasMultipleProfiles(adapterName) {
		name += "-" + profile
	}
	if transport != "" && transport != "http" {
		name += "-" + transport
	}
	return name
}

func (l lane) record(result, detail, version string, executed bool) runRecord {
	return runRecord{
		Client: l.client.name, ClientVersion: version, ClientExecuted: executed,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Adapter:  l.seed.adapter, Profile: l.seed.profile, Model: l.modelName(), Protocol: l.protocol, Transport: l.transportName(),
		Result: result, Evidence: "fixture", Driver: "client-fixture", Detail: detail,
	}
}

func runLane(t *testing.T, l lane, bridge string, journey func(string) (string, bool, error)) runRecord {
	t.Helper()
	binaryPath, err := exec.LookPath(l.client.binary)
	if err != nil {
		return l.record("no_signal", "client binary "+l.client.binary+" unavailable", "", false)
	}
	binary, err := filepath.EvalSymlinks(binaryPath)
	if err != nil {
		return l.record("no_signal", "client binary unavailable", "", false)
	}
	versionOutput, _, err := sandboxClient(t, binary, bridge, nil, "--version")
	if err != nil {
		return l.record("no_signal", "client version unavailable: "+err.Error()+"\n"+versionOutput, "", false)
	}
	if strings.TrimSpace(versionOutput) == "" {
		return l.record("no_signal", "client version unavailable: "+versionOutput, "", false)
	}
	version := strings.TrimSpace(strings.SplitN(versionOutput, "\n", 2)[0])
	output, executed, err := journey(binary)
	if err != nil {
		return l.record("no_signal", err.Error()+"\n"+output, version, executed)
	}
	if !executed {
		return l.record("no_signal", "client did not start\n"+output, version, false)
	}
	return l.record("pass", output, version, true)
}

func codexFixtureToken() (string, time.Time) {
	expires := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	payload, _ := json.Marshal(map[string]any{
		"exp": expires.Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": codexAccountID,
			"chatgpt_user_id":    codexUserID,
		},
	})
	encode := func(part []byte) string { return base64.RawURLEncoding.EncodeToString(part) }
	return encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(payload) + ".fixture", expires
}

func lanes(t *testing.T) []lane {
	t.Helper()
	token, expires := codexFixtureToken()
	identity, err := codex.TokenIdentity(token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	claudeFacts := map[string]string{"account_uuid": uuid.NewString(), "organization_uuid": uuid.NewString()}
	antigravityFacts := map[string]string{"subject": antigravitySubject, "project_id": antigravityProjectID}
	return []lane{
		{
			client:   laneClient{name: "codex", binary: "codex"},
			seed:     laneSeed{adapter: "codex", profile: codex.ProfileID, manifest: codex.Manifest, token: token, principal: identity.Principal(), facts: identity.Facts(), expiresAt: &expires},
			protocol: "responses",
		},
		{
			client:    laneClient{name: "codex", binary: "codex"},
			seed:      laneSeed{adapter: "codex", profile: codex.ProfileID, manifest: codex.Manifest, token: token, principal: identity.Principal(), facts: identity.Facts(), expiresAt: &expires},
			protocol:  "responses",
			transport: "websocket",
			toolLoop:  true,
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "claude", profile: claude.ProfileID, manifest: claude.Manifest, token: claudeToken, principal: claude.Principal(claudeFacts), facts: claudeFacts, expiresAt: &expires},
			protocol: "messages",
		},
		{
			client:      laneClient{name: "opencode", binary: "opencode"},
			seed:        laneSeed{adapter: "antigravity", profile: antigravity.ProfileID, manifest: antigravity.Manifest, token: antigravityToken, principal: antigravity.Principal(antigravitySubject, antigravityProjectID), facts: antigravityFacts, pluginOptions: map[string]string{"client_id": "qualify-antigravity.apps.googleusercontent.com"}, expiresAt: &expires},
			protocol:    "chat",
			model:       antigravityModel,
			translation: true,
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "zai_coding", profile: plans.ZAIProfile, manifest: plans.ZAIManifest, token: zaiKey, principal: plans.Principal(plans.ZAIProfile, zaiKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "zai_coding", profile: plans.BigModelProfile, manifest: plans.ZAIManifest, token: zaiKey, principal: plans.Principal(plans.BigModelProfile, zaiKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "opencode", binary: "opencode"},
			seed:     laneSeed{adapter: "opencode_go", profile: plans.OpenCodeGoProfile, manifest: plans.OpenCodeGoManifest, token: openCodeGoKey, principal: plans.Principal(plans.OpenCodeGoProfile, openCodeGoKey), facts: map[string]string{}},
			protocol: "chat",
		},
		{
			client:   laneClient{name: "opencode", binary: "opencode"},
			seed:     laneSeed{adapter: "opendesign_go", profile: plans.OpenDesignGoProfile, manifest: plans.OpenDesignGoManifest, token: openDesignGoKey, principal: plans.Principal(plans.OpenDesignGoProfile, openDesignGoKey), facts: map[string]string{}},
			protocol: "chat",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "kimi_code", profile: plans.KimiProfile, manifest: plans.KimiManifest, token: kimiKey, principal: plans.Principal(plans.KimiProfile, kimiKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "kimi_code", profile: plans.KimiCNProfile, manifest: plans.KimiManifest, token: kimiKey, principal: plans.Principal(plans.KimiCNProfile, kimiKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "opencode", binary: "opencode"},
			seed:     laneSeed{adapter: "kimi_code", profile: plans.KimiProfile, manifest: plans.KimiManifest, token: kimiKey, principal: plans.Principal(plans.KimiProfile, kimiKey), facts: map[string]string{}},
			protocol: "chat",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "minimax_plan", profile: plans.MiniMaxProfile, manifest: plans.MiniMaxManifest, token: miniMaxKey, principal: plans.Principal(plans.MiniMaxProfile, miniMaxKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "minimax_plan", profile: plans.MiniMaxCNProfile, manifest: plans.MiniMaxManifest, token: miniMaxKey, principal: plans.Principal(plans.MiniMaxCNProfile, miniMaxKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "qwen_token_plan", profile: plans.QwenTokenPlanProfile, manifest: plans.QwenTokenPlanManifest, token: qwenKey, principal: plans.Principal(plans.QwenTokenPlanProfile, qwenKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "claude-code", binary: "claude"},
			seed:     laneSeed{adapter: "qwen_token_plan", profile: plans.QwenTokenPlanCNProfile, manifest: plans.QwenTokenPlanManifest, token: qwenKey, principal: plans.Principal(plans.QwenTokenPlanCNProfile, qwenKey), facts: map[string]string{}},
			protocol: "messages",
		},
		{
			client:   laneClient{name: "codex", binary: "codex"},
			seed:     laneSeed{adapter: "zai_coding", profile: plans.ZAIProfile, manifest: plans.ZAIManifest, token: zaiKey, principal: plans.Principal(plans.ZAIProfile, zaiKey), facts: map[string]string{}},
			protocol: "responses",
		},
		{
			client:      laneClient{name: "codex", binary: "codex"},
			seed:        laneSeed{adapter: "claude", profile: claude.ProfileID, manifest: claude.Manifest, token: claudeToken, principal: claude.Principal(claudeFacts), facts: claudeFacts, expiresAt: &expires},
			protocol:    "responses",
			translation: true,
			toolLoop:    true,
		},
		{
			client:      laneClient{name: "claude-code", binary: "claude"},
			seed:        laneSeed{adapter: "codex", profile: codex.ProfileID, manifest: codex.Manifest, token: token, principal: identity.Principal(), facts: identity.Facts(), expiresAt: &expires},
			protocol:    "messages",
			translation: true,
			toolLoop:    true,
		},
		{
			client:      laneClient{name: "opencode", binary: "opencode"},
			seed:        laneSeed{adapter: "codex", profile: codex.ProfileID, manifest: codex.Manifest, token: token, principal: identity.Principal(), facts: identity.Facts(), expiresAt: &expires},
			protocol:    "chat",
			translation: true,
		},
	}
}

func (s *service) seedSubscription(project, ownerID string, spec laneSeed, proxy vendorProxy) (providerID, credentialID string) {
	s.T.Helper()
	vendor, ok := adapter.ForConnection("plugin", "grant", spec.profile)
	if !ok {
		s.T.Fatalf("no adapter for profile %s", spec.profile)
	}
	if string(vendor.Adapter) != spec.adapter {
		s.T.Fatalf("profile %s serves adapter %s, lane expects %s", spec.profile, vendor.Adapter, spec.adapter)
	}
	address, ok := vendor.Address(spec.profile)
	if !ok {
		s.T.Fatalf("adapter %s has no address for profile %s", spec.adapter, spec.profile)
	}
	digestSum := sha256.Sum256([]byte("olp-qualification-plugin\x00" + spec.profile))
	digest := hex.EncodeToString(digestSum[:])
	manifest, err := json.Marshal(spec.manifest())
	if err != nil {
		s.T.Fatal(err)
	}
	configuration, err := json.Marshal(connection.Configuration{
		Options: connection.Options{
			Options: config.Options[*string]{
				Network:           &egress.ConnectionOptions{ProxyURL: proxy.url, TrustRootsPEM: proxy.roots},
				CredentialHeaders: []string{},
				Models:            map[string]json.RawMessage{},
				PluginOptions:     spec.pluginOptions,
			},
		},
		Identity: config.Identity[*string]{Kind: "plugin", AuthMode: "grant", ProfileID: spec.profile, ProfileRevision: digest, Endpoint: &address},
	})
	if err != nil {
		s.T.Fatal(err)
	}
	facts, err := json.Marshal(spec.facts)
	if err != nil {
		s.T.Fatal(err)
	}
	served, err := json.Marshal(connectors.GrantCredential{PluginDigest: digest, ProfileID: spec.profile, AccessToken: spec.token, Facts: spec.facts})
	if err != nil {
		s.T.Fatal(err)
	}
	ring, err := secrets.ParseRingWithUnwrapper(s.T.Context(), []byte(s.Env.Master), nil)
	if err != nil {
		s.T.Fatal(err)
	}
	providerID, credentialID = uuid.NewString(), uuid.NewString()
	tx, err := s.Pool.Begin(s.T.Context())
	if err != nil {
		s.T.Fatal(err)
	}
	defer func() { _ = tx.Rollback(s.T.Context()) }()
	var installation string
	if err := tx.QueryRow(s.T.Context(), `SELECT id::text FROM olp.installation WHERE singleton`).Scan(&installation); err != nil {
		s.T.Fatal(err)
	}
	steps := []func() error{
		func() error {
			_, err := tx.Exec(s.T.Context(), `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at) VALUES($1,2,$2,'\x00',1,$3,$4,$4,now()) ON CONFLICT(digest) DO NOTHING`, digest, manifest, uuid.NewString(), ownerID)
			return err
		},
		func() error {
			_, err := tx.Exec(s.T.Context(), `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by,project_id) VALUES($1,$2,'plugin','active',$3,$4,$5,$6,$7)`, providerID, uniqueName("qualify-"+spec.adapter), configuration, uuid.NewString(), uuid.NewString(), ownerID, project)
			return err
		},
		func() error {
			_, err := tx.Exec(s.T.Context(), `INSERT INTO olp.provider_credentials(id,provider_id,version,plugin_digest,principal,grant_facts,profile_id) VALUES($1,$2,(SELECT coalesce(max(version),0)+1 FROM olp.provider_credentials WHERE provider_id=$2),$3,$4,$5,$6)`, credentialID, providerID, digest, spec.principal, facts, spec.profile)
			return err
		},
		func() error {
			return ring.Store(s.T.Context(), tx, installation, credentialID, secrets.ProviderCredential, served, nil)
		},
		func() error {
			_, err := tx.Exec(s.T.Context(), `INSERT INTO olp.provider_grants(credential_id,refresh_token_id,expires_at,refresh_at) VALUES($1,NULL,$2,NULL)`, credentialID, spec.expiresAt)
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			s.T.Fatal(err)
		}
	}
	if err := tx.Commit(s.T.Context()); err != nil {
		s.T.Fatal(err)
	}
	return providerID, credentialID
}

const sandboxBridge = `
import select, socket, socketserver, subprocess, sys, threading

class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        with socket.socket(socket.AF_UNIX) as peer:
            peer.connect('/bridge.sock')
            while True:
                ready, _, _ = select.select([self.request, peer], [], [])
                for source in ready:
                    data = source.recv(65536)
                    if not data:
                        return
                    (peer if source is self.request else self.request).sendall(data)

server = socketserver.ThreadingTCPServer(('127.0.0.1', 18765), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
process = subprocess.Popen(sys.argv[1:])
sys.stderr.write('\x00client-started\x00')
sys.stderr.flush()
sys.exit(process.wait())
`

func sandboxClient(t *testing.T, binary, bridge string, env []string, args ...string) (string, bool, error) {
	t.Helper()
	text, err := sandbox(t, binary, slices.Concat([]string{"--ro-bind", bridge, "/bridge.sock", "/usr/bin/env"}, env, []string{"/usr/bin/python3", "-c", sandboxBridge, "/client"}, args)...)
	started := strings.Contains(text, "\x00client-started\x00")
	return strings.Replace(text, "\x00client-started\x00", "", 1), started, err
}

func sandbox(t *testing.T, binary string, argv ...string) (string, error) {
	t.Helper()
	passwd := filepath.Join(t.TempDir(), "passwd")
	entry := fmt.Sprintf("fixture:x:%d:%d::/work:/bin/sh\n", os.Getuid(), os.Getgid())
	if err := os.WriteFile(passwd, []byte(entry), 0o600); err != nil {
		return "", err
	}
	options := slices.Concat([]string{
		"--unshare-net", "--unshare-pid", "--die-with-parent", "--new-session", "--clearenv",
		"--ro-bind", "/usr", "/usr", "--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--symlink", "usr/bin", "/bin",
		"--tmpfs", "/tmp", "--dir", "/work", "--dir", "/etc", "--ro-bind", passwd, "/etc/passwd", "--proc", "/proc", "--dev", "/dev",
		"--ro-bind", binary, "/client", "--chdir", "/work", "--setenv", "PATH", "/usr/bin:/bin",
	}, argv)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "bwrap", options...)
	command.Env = []string{}
	output, err := command.CombinedOutput()
	if err != nil && ctx.Err() != nil {
		return string(output), ctx.Err()
	}
	return string(output), err
}

func fixtureBridge(t *testing.T, origin string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "olp.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = client.Close() }()
				server, err := net.Dial("tcp", strings.TrimPrefix(origin, "http://"))
				if err != nil {
					return
				}
				defer func() { _ = server.Close() }()
				go func() { _, _ = io.Copy(server, client) }()
				_, _ = io.Copy(client, server)
			}()
		}
	}()
	return path
}

func runFixtureClient(t *testing.T, l lane, binary, bridge, slug, key string) (string, bool, error) {
	base := "http://127.0.0.1:18765/code/" + slug
	model := l.modelName()
	prompt := map[bool]string{false: "Say hello.", true: toolLoopPrompt}[l.toolLoop]
	tools := map[bool]string{false: "", true: "Read"}[l.toolLoop]
	switch l.client.name {
	case "codex":
		wsFlag := "false"
		if l.transportName() == "websocket" {
			wsFlag = "true"
		}
		return sandboxClient(t, binary, bridge, []string{"OLP_API_KEY=" + key}, "exec", "--skip-git-repo-check", "--ephemeral", "-m", model,
			"-c", `model_provider="olp"`, "-c", `model_providers.olp.name="OLP"`, "-c", `model_providers.olp.base_url="`+base+`"`,
			"-c", `model_providers.olp.env_key="OLP_API_KEY"`, "-c", `model_providers.olp.wire_api="responses"`,
			"-c", `model_providers.olp.supports_websockets=`+wsFlag, "-c", `check_for_update_on_startup=false`, prompt)
	case "claude-code":
		return sandboxClient(t, binary, bridge, []string{"ANTHROPIC_BASE_URL=" + base, "ANTHROPIC_AUTH_TOKEN=" + key, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"},
			"--print", "--bare", "--no-session-persistence", "--tools", tools, "--model", model, prompt)
	case "opencode":
		config, err := json.Marshal(map[string]any{
			"model": "olp/" + model, "small_model": "olp/" + model, "enabled_providers": []string{"olp"},
			"provider": map[string]any{"olp": map[string]any{"npm": "@ai-sdk/openai-compatible", "name": "OLP",
				"options": map[string]string{"baseURL": base + "/v1", "apiKey": "{env:OLP_API_KEY}"},
				"models":  map[string]any{model: map[string]string{"name": "Fixture"}}}},
		})
		if err != nil {
			return "", false, err
		}
		return sandboxClient(t, binary, bridge, []string{"OLP_API_KEY=" + key, "OPENCODE_CONFIG_CONTENT=" + string(config), "OPENCODE_DISABLE_MODELS_FETCH=true", "OPENCODE_DISABLE_AUTOUPDATE=true"},
			"run", "--pure", "--model", "olp/"+model, prompt)
	default:
		return "", false, fmt.Errorf("unknown client %s", l.client.name)
	}
}

func waitForFixtureRoute(s *service, consumer *harness.Caller, slug, protocol, model string) error {
	path, body, err := fixtureRouteRequest(protocol, model)
	if err != nil {
		return err
	}
	var lastStatus int
	var lastBody string
	if pollUntil(20*time.Second, 250*time.Millisecond, func() bool {
		status, raw := s.Do(consumer, "POST", "/code/"+slug+"/"+path, body, nil)
		lastStatus, lastBody = status, string(raw)
		return status == http.StatusOK && strings.Contains(lastBody, vendorAnswer)
	}) {
		return nil
	}
	return fmt.Errorf("published route did not become ready (last status=%d body=%s)", lastStatus, lastBody)
}

func fixtureRouteRequest(protocol, model string) (string, map[string]any, error) {
	switch protocol {
	case "responses":
		return "responses", map[string]any{"model": model, "input": "Say hello."}, nil
	case "messages":
		return "v1/messages", map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "Say hello."}}, "max_tokens": 64}, nil
	case "chat":
		return "v1/chat/completions", map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "Say hello."}}}, nil
	default:
		return "", nil, fmt.Errorf("unknown protocol %s", protocol)
	}
}

func TestMissingClientReportsNoSignal(t *testing.T) {
	called := false
	record := runLane(t, lane{
		client:   laneClient{name: "codex", binary: "olp-qualification-missing-client"},
		seed:     laneSeed{adapter: "codex"},
		protocol: "responses",
	}, "", func(string) (string, bool, error) {
		called = true
		return "", true, nil
	})
	if called {
		t.Fatal("journey ran without a client binary")
	}
	if record.Result != "no_signal" || record.Evidence != "fixture" || record.ClientVersion != "" || record.ClientExecuted {
		t.Fatalf("missing client must report no_signal, got %+v", record)
	}
}

func TestCodeModeQualificationLanes(t *testing.T) {
	specs := lanes(t)
	report := newLaneReport(newReportWriter(t), specs)
	defer report.flush(t)

	s := startService(t)
	owner := s.Owner()
	var ownerID string
	if err := s.Pool.QueryRow(t.Context(), `SELECT id::text FROM olp.users LIMIT 1`).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	project := s.Want(owner, "POST", "/api/v1/projects", map[string]any{"name": "qualification"}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	vendor := newVendorMux(specs[0].seed.token)
	proxy := newVendorProxy(t, vendor)
	key := s.Want(owner, "POST", "/api/v1/api-keys", map[string]any{"allow_all_routes": true, "name": "qualification", "scopes": []string{"inference"}, "project_id": project}, harness.Idempotent(), http.StatusCreated)
	consumer := &harness.Caller{Name: "qualification key", Token: key["secret"].(string)}
	bridge := fixtureBridge(t, s.Origin)

	for _, spec := range specs {
		model := spec.modelName()
		providerID, credentialID := s.seedSubscription(project, ownerID, spec.seed, proxy)
		account := s.Want(owner, "POST", "/api/v1/code/accounts", map[string]any{
			"project_id": project, "provider_id": providerID, "credential_id": credentialID,
			"name": "qualify-" + spec.name(), "enabled": true, "models": []string{model},
		}, harness.Idempotent(), http.StatusCreated)
		if account["adapter"] != spec.seed.adapter {
			t.Errorf("lane %s: account adapter %v, want %s", spec.name(), account["adapter"], spec.seed.adapter)
		}
		pool := s.Want(owner, "POST", "/api/v1/code/pools", map[string]any{
			"project_id": project, "name": "qualify-" + spec.name(), "kind": "shared", "owner_user_id": nil,
			"account_ids": []any{account["id"]}, "account_weights": map[string]any{}, "api_key_ids": []any{key["id"]},
		}, harness.Idempotent(), http.StatusCreated)
		slug := uniqueName("qualify-" + spec.name())
		route := s.Want(owner, "POST", "/api/v1/code/routes", map[string]any{
			"project_id": project, "slug": slug, "pool_id": pool["id"], "models": []string{model}, "enabled": true, "translation": spec.translation,
		}, harness.Idempotent(), http.StatusCreated)
		s.Want(owner, "POST", "/api/v1/code/routes/"+route["id"].(string)+"/publish", nil, harness.Idempotent(harness.ETag(route)), http.StatusOK)

		wsBefore := vendor.wsTurns.Load()
		record := runLane(t, spec, bridge, func(binary string) (string, bool, error) {
			if err := waitForFixtureRoute(s, consumer, slug, spec.protocol, model); err != nil {
				return "", false, err
			}
			rawOutput, executed, err := runFixtureClient(t, spec, binary, bridge, slug, key["secret"].(string))
			output := strings.ReplaceAll(rawOutput, key["secret"].(string), "[redacted]")
			if err != nil {
				return output, executed, err
			}
			if !strings.Contains(output, map[bool]string{false: vendorAnswer, true: toolLoopAnswer}[spec.toolLoop]) {
				return output, executed, fmt.Errorf("journey did not return the fixture answer")
			}
			if spec.transportName() == "websocket" {
				if turns := vendor.wsTurns.Load() - wsBefore; turns < 2 {
					return output, executed, fmt.Errorf("websocket tool-loop lane completed %d turn(s), want at least 2", turns)
				}
				wsSession := vendor.lastWSSession()
				if wsSession == "" {
					return output, executed, fmt.Errorf("websocket lane did not record a Codex session ID")
				}
				status, raw := s.Do(consumer, "POST", "/code/"+slug+"/responses", map[string]any{"model": model, "input": "Say hello."}, map[string]string{
					"Session-Id": wsSession,
					"Thread-Id":  wsSession,
				})
				if status != http.StatusOK {
					return output, executed, fmt.Errorf("websocket turn-state follow-up request failed: status=%d body=%s", status, string(raw))
				}
				if got := vendor.turnStateForSession(wsSession); got != codexWSTurnState {
					return output, executed, fmt.Errorf("X-Codex-Turn-State not propagated after WebSocket upgrade: got %q, want %q", got, codexWSTurnState)
				}
			}
			return output, executed, nil
		})
		report.complete(t, record)
		if record.Result != "pass" {
			t.Errorf("lane %s: result %s (%s)", spec.name(), record.Result, record.Detail)
		}
		if record.Result == "pass" && !record.ClientExecuted {
			t.Errorf("lane %s: passing fixture must execute the client", spec.name())
		}
	}
}
