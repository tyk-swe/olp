package cloak

import (
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/code"
)

const (
	kimiClientVersion = "2.10.1"
	kimiUserAgent     = "kimi-code-cli/" + kimiClientVersion
)

const openCodeBase62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var openCodeSessionRe = regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)

func (e *Engine) newOpenCodeSessionID(now time.Time) string {
	ms := now.UnixMilli()
	e.openCodeID.mu.Lock()
	if ms != e.openCodeID.lastMS {
		e.openCodeID.lastMS = ms
		e.openCodeID.counter = 0
	}
	e.openCodeID.counter++
	current := ^(uint64(ms)*0x1000 + uint64(e.openCodeID.counter))
	e.openCodeID.mu.Unlock()

	var raw [14]byte
	_, _ = rand.Read(raw[:])
	buf := []byte(fmt.Sprintf("ses_%012x", current&0xffffffffffff))
	for _, b := range raw {
		buf = append(buf, openCodeBase62[int(b)%len(openCodeBase62)])
	}
	return string(buf)
}

func isValidOpenCodeSessionID(id string) bool {
	if !openCodeSessionRe.MatchString(id) {
		return false
	}
	low, err := strconv.ParseUint(id[13:16], 16, 16)
	return err == nil && 0xfff-low < 16
}

func openCodeProjectHash(dir string) string {
	key := strings.TrimSpace(dir)
	if key == "" {
		key = "/workspace"
	}
	sum := sha1.Sum([]byte("directory:" + key))
	return hex.EncodeToString(sum[:])
}

func isValidOpenCodeProject(project string) bool {
	if project == "" {
		return false
	}
	for i := 0; i < len(project); i++ {
		if project[i] <= 0x20 || project[i] >= 0x7f {
			return false
		}
	}
	return true
}

func resolveOpenCodeProject(input RequestInput, sessionID string) string {
	if project := strings.TrimSpace(getHeaderCI(input.Headers, "x-opencode-project")); isValidOpenCodeProject(project) {
		return project
	}
	if dir := strings.TrimSpace(input.WorkingDir); dir != "" {
		return openCodeProjectHash(dir)
	}
	for _, candidate := range []string{input.AccountID, input.AccountUUID, sessionID} {
		if seed := strings.TrimSpace(candidate); seed != "" {
			sum := sha1.Sum([]byte("account:" + seed))
			return hex.EncodeToString(sum[:])
		}
	}
	return openCodeProjectHash("/workspace")
}

func (e *Engine) cloakOpenCode(input RequestInput) (CloakedRequest, error) {
	h := sanitizeCrossClientHeaders(input.Headers, ProfileOpenCodeCLI)
	delHeaderCI(h, "User-Agent")
	delHeaderCI(h, "x-opencode-request")
	delHeaderCI(h, "x-opencode-project")

	sessionID := e.resolveOpenCodeSession(input, e.now(input.Now))
	b3, traceparent := buildOpenCodeTrace(sessionID)

	h.Set("User-Agent", code.OpenCodeUserAgent)
	h.Set("X-Opencode-Client", "cli")
	h.Set("X-Opencode-Project", resolveOpenCodeProject(input, sessionID))
	for _, name := range []string{"X-Opencode-Session", "X-Opencode-Session-Id", "X-Session-Affinity", "X-Session-Id"} {
		h.Set(name, sessionID)
	}
	h.Set("B3", b3)
	h.Set("Traceparent", traceparent)
	h.Set("Accept", "*/*")

	e.filterHeaderBetas(h, input.UpstreamKey)
	body := stripBillingHeader(input.Body)
	return CloakedRequest{
		Headers: h,
		Query:   input.Query,
		Body:    body,
	}, nil
}

func (e *Engine) cloakKimi(input RequestInput) (CloakedRequest, error) {
	h := sanitizeCrossClientHeaders(input.Headers, ProfileKimiCode)
	isMessages := strings.Contains(strings.ToLower(input.Path), "messages")

	if !isMessages {
		device := deriveKimiDeviceProfile(input)
		delHeaderCI(h, "User-Agent")
		delHeaderCI(h, "X-Msh-Device-Name")
		delHeaderCI(h, "X-Msh-Device-Model")
		delHeaderCI(h, "X-Msh-Device-Id")
		delHeaderCI(h, "X-Msh-Os-Version")
		h.Set("User-Agent", kimiUserAgent)
		h.Set("X-Msh-Platform", "kimi_code_cli")
		h.Set("X-Msh-Version", kimiClientVersion)
		h.Set("X-Msh-Device-Name", device.name)
		h.Set("X-Msh-Device-Model", device.model)
		h.Set("X-Msh-Device-Id", device.id)
		h.Set("X-Msh-Os-Version", device.osVersion)
	} else {
		suppressGoDefaultUserAgent(h)
		e.filterHeaderBetas(h, input.UpstreamKey)
	}

	body := stripBillingHeader(input.Body)
	return CloakedRequest{
		Headers: h,
		Query:   input.Query,
		Body:    body,
	}, nil
}

func (e *Engine) cloakZhipuGLM(input RequestInput) (CloakedRequest, error) {
	input.Profile = ProfileZhipuGLM
	out, err := e.cloakGenericPlan(input)
	if err != nil {
		return CloakedRequest{}, err
	}
	out.Uncloaker = zhipuEnvelopeUncloaker{}
	return out, nil
}

func (e *Engine) cloakGenericPlan(input RequestInput) (CloakedRequest, error) {
	h := sanitizeCrossClientHeaders(input.Headers, input.Profile)
	suppressGoDefaultUserAgent(h)
	e.filterHeaderBetas(h, input.UpstreamKey)
	body := stripBillingHeader(input.Body)
	return CloakedRequest{
		Headers: h,
		Query:   input.Query,
		Body:    body,
	}, nil
}

func suppressGoDefaultUserAgent(h http.Header) {
	ua := strings.TrimSpace(getHeaderCI(h, "User-Agent"))
	if ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client/") {
		delHeaderCI(h, "User-Agent")
		h["User-Agent"] = []string{""}
	}
}

func (e *Engine) FilterHeaderBetas(h http.Header, upstreamKey string) {
	e.filterHeaderBetas(h, upstreamKey)
}

func (e *Engine) filterHeaderBetas(h http.Header, upstreamKey string) {
	if e == nil || e.betaGuard == nil || upstreamKey == "" {
		return
	}
	values := getHeaderValuesCI(h, "Anthropic-Beta")
	if len(values) == 0 {
		return
	}
	var tokens []string
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			if tok := strings.TrimSpace(part); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	filtered := e.betaGuard.Filter(upstreamKey, tokens)
	delHeaderCI(h, "Anthropic-Beta")
	if len(filtered) > 0 {
		h.Set("Anthropic-Beta", strings.Join(filtered, ","))
	}
}

func (e *Engine) resolveOpenCodeSession(input RequestInput, now time.Time) string {
	for _, candidate := range []string{
		strings.TrimSpace(getHeaderCI(input.Headers, "x-opencode-session")),
		strings.TrimSpace(getHeaderCI(input.Headers, "x-opencode-session-id")),
		strings.TrimSpace(input.SessionID),
	} {
		if isValidOpenCodeSessionID(candidate) {
			return candidate
		}
	}
	return e.newOpenCodeSessionID(now)
}

func buildOpenCodeTrace(sessionID string) (b3, traceparent string) {
	sum := sha256.Sum256([]byte("olp-opencode-trace\x00" + sessionID))
	traceID := hex.EncodeToString(sum[:16])
	var spanBuf [8]byte
	var parentBuf [8]byte
	_, _ = rand.Read(spanBuf[:])
	_, _ = rand.Read(parentBuf[:])
	spanID := hex.EncodeToString(spanBuf[:])
	parentID := hex.EncodeToString(parentBuf[:])
	return traceID + "-" + spanID + "-1-" + parentID, "00-" + traceID + "-" + spanID + "-01"
}

type kimiDeviceProfile struct {
	name      string
	model     string
	osVersion string
	id        string
}

type kimiPlatformTemplate struct {
	hostPrefix string
	model      string
	osVersion  string
}

var kimiPlatformTemplates = []kimiPlatformTemplate{
	{hostPrefix: "macbook", model: "macOS arm64", osVersion: "15.3.1"},
	{hostPrefix: "macbook", model: "macOS arm64", osVersion: "15.2.0"},
	{hostPrefix: "macbook", model: "macOS arm64", osVersion: "14.7.2"},
	{hostPrefix: "imac", model: "macOS amd64", osVersion: "14.6.1"},
	{hostPrefix: "workstation", model: "Linux amd64", osVersion: "6.8.0"},
	{hostPrefix: "workstation", model: "Linux amd64", osVersion: "6.12.0"},
	{hostPrefix: "devbox", model: "Linux arm64", osVersion: "6.6.0"},
	{hostPrefix: "desktop", model: "Windows amd64", osVersion: "10.0.26100"},
	{hostPrefix: "desktop", model: "Windows amd64", osVersion: "10.0.22631"},
}

func kimiIdentitySeed(input RequestInput) string {
	for _, candidate := range []string{input.AccountID, input.AccountUUID, input.SessionID} {
		if s := strings.TrimSpace(candidate); s != "" {
			return s
		}
	}
	return "kimi-default"
}

func deriveKimiDeviceProfile(input RequestInput) kimiDeviceProfile {
	seed := kimiIdentitySeed(input)
	sum := sha256.Sum256([]byte("olp-kimi-profile-v1\x00" + seed))
	tpl := kimiPlatformTemplates[int(sum[0])%len(kimiPlatformTemplates)]
	return kimiDeviceProfile{
		name:      tpl.hostPrefix + "-" + hex.EncodeToString(sum[1:5]),
		model:     tpl.model,
		osVersion: tpl.osVersion,
		id:        uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-kimi-device\x00"+seed)).String(),
	}
}
