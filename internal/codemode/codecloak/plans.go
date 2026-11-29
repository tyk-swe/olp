package codecloak

import (
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	OpenCodeVersion   = "2.2.5"
	OpenCodeUserAgent = "opencode/latest/" + OpenCodeVersion + "/cli"
	KimiClientVersion = "1.14.0"
	KimiUserAgent     = "KimiCLI/" + KimiClientVersion
)

const openCodeBase62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var openCodeSessionRe = regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)

var openCodeIDState = struct {
	mu      sync.Mutex
	lastMS  int64
	counter int64
}{}

func NewOpenCodeSessionID(now time.Time) string {
	ms := now.UnixMilli()
	openCodeIDState.mu.Lock()
	if ms != openCodeIDState.lastMS {
		openCodeIDState.lastMS = ms
		openCodeIDState.counter = 0
	}
	openCodeIDState.counter++
	current := ^(uint64(ms)*0x1000 + uint64(openCodeIDState.counter))
	openCodeIDState.mu.Unlock()

	var raw [14]byte
	_, _ = rand.Read(raw[:])
	buf := []byte(fmt.Sprintf("ses_%012x", current&0xffffffffffff))
	for _, b := range raw {
		buf = append(buf, openCodeBase62[int(b)%len(openCodeBase62)])
	}
	return string(buf)
}

func IsValidOpenCodeSessionID(id string) bool {
	if !openCodeSessionRe.MatchString(id) {
		return false
	}
	low, err := strconv.ParseUint(id[13:16], 16, 16)
	return err == nil && 0xfff-low < 16
}

func OpenCodeProjectHash(dir string) string {
	key := strings.TrimSpace(dir)
	if key == "" {
		key = "/workspace"
	}
	sum := sha1.Sum([]byte("directory:" + key))
	return hex.EncodeToString(sum[:])
}

func (e *Engine) cloakOpenCode(input RequestInput) (CloakedRequest, error) {
	h := SanitizeCrossClientHeaders(input.Headers, ProfileOpenCodeCLI)
	delHeaderCI(h, "User-Agent")
	delHeaderCI(h, "x-opencode-request")

	sessionID := resolveOpenCodeSession(input, e.now(input.Now))
	b3, traceparent := buildOpenCodeTrace(sessionID)

	h.Set("User-Agent", OpenCodeUserAgent)
	h.Set("X-Opencode-Client", "cli")
	h.Set("X-Opencode-Project", OpenCodeProjectHash(input.WorkingDir))
	for _, name := range []string{"X-Opencode-Session", "X-Opencode-Session-Id", "X-Session-Affinity", "X-Session-Id"} {
		h.Set(name, sessionID)
	}
	h.Set("B3", b3)
	h.Set("Traceparent", traceparent)
	h.Set("Accept", "*/*")

	e.filterHeaderBetas(h, input.UpstreamKey)
	body := StripBillingHeader(input.Body)
	return CloakedRequest{
		Headers: h,
		Query:   input.Query,
		Body:    body,
	}, nil
}

func (e *Engine) cloakKimi(input RequestInput) (CloakedRequest, error) {
	h := SanitizeCrossClientHeaders(input.Headers, ProfileKimiCode)
	isMessages := strings.Contains(strings.ToLower(input.Path), "messages")

	if !isMessages {
		delHeaderCI(h, "User-Agent")
		h.Set("User-Agent", KimiUserAgent)
		h.Set("X-Msh-Platform", "kimi_cli")
		h.Set("X-Msh-Version", KimiClientVersion)
		h.Set("X-Msh-Device-Name", kimiDeviceName())
		h.Set("X-Msh-Device-Model", runtime.GOOS+"-"+runtime.GOARCH)
		h.Set("X-Msh-Device-Id", kimiDeviceID(input.AccountID))
		h.Set("X-Msh-Os-Version", runtime.GOOS)
	} else {
		suppressGoDefaultUserAgent(h)
		e.filterHeaderBetas(h, input.UpstreamKey)
	}

	body := StripBillingHeader(input.Body)
	return CloakedRequest{
		Headers: h,
		Query:   input.Query,
		Body:    body,
	}, nil
}

func (e *Engine) cloakZhipuGLM(input RequestInput) (CloakedRequest, error) {
	h := SanitizeCrossClientHeaders(input.Headers, ProfileZhipuGLM)
	suppressGoDefaultUserAgent(h)
	e.filterHeaderBetas(h, input.UpstreamKey)
	body := StripBillingHeader(input.Body)
	return CloakedRequest{
		Headers:   h,
		Query:     input.Query,
		Body:      body,
		Uncloaker: zhipuEnvelopeUncloaker{},
	}, nil
}

func (e *Engine) cloakGenericPlan(input RequestInput) (CloakedRequest, error) {
	h := SanitizeCrossClientHeaders(input.Headers, input.Profile)
	suppressGoDefaultUserAgent(h)
	e.filterHeaderBetas(h, input.UpstreamKey)
	body := StripBillingHeader(input.Body)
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

func (e *Engine) filterHeaderBetas(h http.Header, upstreamKey string) {
	if e == nil || e.BetaGuard == nil || upstreamKey == "" {
		return
	}
	values := getHeaderValuesCI(h, "Anthropic-Beta")
	if len(values) == 0 {
		return
	}
	var tokens []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if tok := strings.TrimSpace(part); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	filtered := e.BetaGuard.Filter(upstreamKey, tokens)
	delHeaderCI(h, "Anthropic-Beta")
	if len(filtered) > 0 {
		h.Set("Anthropic-Beta", strings.Join(filtered, ","))
	}
}

func resolveOpenCodeSession(input RequestInput, now time.Time) string {
	for _, candidate := range []string{
		strings.TrimSpace(getHeaderCI(input.Headers, "x-opencode-session")),
		strings.TrimSpace(getHeaderCI(input.Headers, "x-opencode-session-id")),
		strings.TrimSpace(input.SessionID),
	} {
		if IsValidOpenCodeSessionID(candidate) {
			return candidate
		}
	}
	return NewOpenCodeSessionID(now)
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

func kimiDeviceName() string {
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return "workstation"
}

func kimiDeviceID(accountID string) string {
	seed := strings.TrimSpace(accountID)
	if seed == "" {
		seed = kimiDeviceName()
	}
	sum := sha256.Sum256([]byte("olp-kimi-device\x00" + seed))
	return hex.EncodeToString(sum[:16])
}
