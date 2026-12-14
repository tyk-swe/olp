package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	ConnectPath = "/code-runners/v1/connect"
	Managed     = "managed"
	Paired      = "paired"
	MaxState    = 1 << 20
	MaxResponse = 3 << 20
)

type Manifest struct {
	Name          string      `json:"name"`
	Version       string      `json:"version"`
	Source        string      `json:"source"`
	PackageDigest string      `json:"package_digest"`
	RuntimeDigest string      `json:"runtime_digest"`
	Pi            bool        `json:"pi"`
	Providers     []string    `json:"providers"`
	Permissions   Permissions `json:"permissions"`
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m Manifest) Digest() string {
	data, _ := json.Marshal(m)
	return Digest(data)
}

func (m Manifest) Family(providerID string) string {
	return Digest([]byte(m.Name + "\x00" + providerID))[:32]
}

func (m Manifest) Validate() error {
	if err := problem.ValidateText("name", m.Name, 214); err != nil {
		return err
	}
	if err := problem.ValidateText("source", m.Source, 500); err != nil {
		return err
	}
	if !ids.ValidSHA256(m.PackageDigest) || !ids.ValidSHA256(m.RuntimeDigest) || len(m.Version) > 120 {
		return problem.Invalid("manifest", "Use an immutable package and runtime snapshot.")
	}
	if len(m.Providers) < 1 || len(m.Providers) > 128 {
		return problem.Invalid("providers", "Select a package that supplies providers.")
	}
	for _, id := range m.Providers {
		if err := problem.ValidateText("providers", id, 128); err != nil {
			return err
		}
	}
	grants := m.Permissions
	if grants.Origins == nil || grants.Files == nil || grants.Executables == nil {
		return problem.Invalid("permissions", "List origins, files and executables. Use empty arrays for unused permissions.")
	}
	if err := m.Permissions.Validate(); err != nil {
		return problem.Invalid("permissions", err.Error())
	}
	return nil
}

type Pairing struct {
	BuildDigest    string `json:"build_digest"`
	Provider       string `json:"provider"`
	Placement      string `json:"placement"`
	Fingerprint    string `json:"fingerprint"`
	SettingsDigest string `json:"settings_digest"`
}

func (p Pairing) Matches(m Manifest) bool {
	return p.BuildDigest == m.Digest() && slices.Contains(m.Providers, p.Provider) && (p.Placement == Managed || p.Placement == Paired) && ids.ValidSHA256(p.Fingerprint) && ids.ValidSHA256(p.SettingsDigest)
}

type Initialize struct {
	Pairing  Pairing `json:"pairing"`
	Identity string  `json:"identity,omitempty"`
	State    []byte  `json:"state,omitempty"`
}

type CommandKind string

const (
	KindInspect CommandKind = "inspect"
	KindStart   CommandKind = "start"
	KindAnswer  CommandKind = "answer"
	KindCancel  CommandKind = "cancel"
	KindRefresh CommandKind = "refresh"
	KindUsage   CommandKind = "usage"
	KindCheckin CommandKind = "checkin"
	KindAction  CommandKind = "action"
	KindRenew   CommandKind = "renew"
)

type Command struct {
	Kind     CommandKind `json:"kind"`
	Method   int         `json:"method,omitempty"`
	Step     string      `json:"step,omitempty"`
	Answer   string      `json:"answer,omitempty"`
	ActionID string      `json:"action_id,omitempty"`
}

type Model struct {
	ID       string        `json:"id"`
	Protocol code.Protocol `json:"protocol"`
	Context  int           `json:"context,omitempty"`
	Output   int           `json:"output,omitempty"`
}

type Status struct {
	SignedIn bool         `json:"signed_in"`
	Methods  []Method     `json:"methods"`
	Models   []Model      `json:"models"`
	Options  []Option     `json:"options,omitempty"`
	Fallback bool         `json:"fallback"`
	Usage    bool         `json:"usage"`
	Checkin  bool         `json:"checkin"`
	Actions  bool         `json:"actions"`
	Renews   bool         `json:"renews"`
	Quota    *UsageResult `json:"quota,omitempty"`
}

type Result struct {
	Status  Status  `json:"status"`
	Step    string  `json:"step,omitempty"`
	Prompt  *Prompt `json:"prompt,omitempty"`
	Message string  `json:"message,omitempty"`
	URL     string  `json:"url,omitempty"`
}

type Snapshot struct {
	Result   Result `json:"result"`
	Identity string `json:"identity,omitempty"`
	State    []byte `json:"state,omitempty"`
}

type Inference struct {
	Attempt  string        `json:"attempt"`
	Identity string        `json:"identity"`
	Protocol code.Protocol `json:"protocol"`
	Model    string        `json:"model"`
	Session  string        `json:"session"`
	Body     []byte        `json:"body"`
}

type Method struct {
	Type        string `json:"type"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Keyless     bool   `json:"keyless,omitempty"`
	KeyAsked    bool   `json:"keyAsked,omitempty"`
}

type Option struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	Description   string `json:"description,omitempty"`
	Default       bool   `json:"default"`
	Confirm       string `json:"confirm,omitempty"`
	FiltersModels bool   `json:"filtersModels,omitempty"`
	Placement     string `json:"placement,omitempty"`
}

type UsageResult struct {
	Plan    string        `json:"plan"`
	Until   string        `json:"until"`
	Renew   string        `json:"renew"`
	Balance string        `json:"balance"`
	SignIn  string        `json:"signIn"`
	Windows []UsageWindow `json:"windows"`
	Actions []UsageAction `json:"actions,omitempty"`
	NotRead bool          `json:"notRead,omitempty"`
}

type UsageWindow struct {
	Name      string   `json:"name"`
	Used      *float64 `json:"used"`
	ResetsAt  string   `json:"resetsAt"`
	ResetSecs int64    `json:"resetSecs"`
	Display   string   `json:"display"`
	Amount    float64  `json:"amount"`
	Limit     float64  `json:"limit"`
	Unit      string   `json:"unit"`
	Span      float64  `json:"span"`
	Model     string   `json:"model,omitempty"`
	Models    []string `json:"models,omitempty"`
	NotModels []string `json:"notModels,omitempty"`
	Balance   *float64 `json:"balance,omitempty"`
}

type UsageAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Confirm string `json:"confirm,omitempty"`
}

type Prompt struct {
	Type        string   `json:"type"`
	Key         string   `json:"key"`
	Message     string   `json:"message"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []Choice `json:"options,omitempty"`
}

type Choice struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Hint  string `json:"hint,omitempty"`
}

var ForwardHeaders = []string{"Accept", "Anthropic-Version", "Anthropic-Beta", "OpenAI-Beta"}

func MediaType(h http.Header) string {
	media, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return ""
	}
	if media == "text/event-stream" || media == "application/json" || strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json") {
		return media
	}
	return ""
}

func DigestReader(r io.Reader) (string, error) {
	sum := sha256.New()
	if _, err := io.Copy(sum, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
