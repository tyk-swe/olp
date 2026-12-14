package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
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
	Name          string              `json:"name"`
	Version       string              `json:"version"`
	Source        string              `json:"source"`
	PackageDigest string              `json:"package_digest"`
	RuntimeDigest string              `json:"runtime_digest"`
	Pi            bool                `json:"pi"`
	Providers     []string            `json:"providers"`
	Permissions   sandbox.Permissions `json:"permissions"`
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

type Command struct {
	Kind     string `json:"kind"`
	Method   int    `json:"method,omitempty"`
	Step     string `json:"step,omitempty"`
	Answer   string `json:"answer,omitempty"`
	ActionID string `json:"action_id,omitempty"`
}

type Model struct {
	ID       string        `json:"id"`
	Protocol code.Protocol `json:"protocol"`
	Context  int           `json:"context,omitempty"`
	Output   int           `json:"output,omitempty"`
}

type Status struct {
	SignedIn bool                  `json:"signed_in"`
	Methods  []provider.Method     `json:"methods"`
	Models   []Model               `json:"models"`
	Options  []provider.Option     `json:"options,omitempty"`
	Fallback bool                  `json:"fallback"`
	Usage    bool                  `json:"usage"`
	Checkin  bool                  `json:"checkin"`
	Actions  bool                  `json:"actions"`
	Renews   bool                  `json:"renews"`
	Quota    *provider.UsageResult `json:"quota,omitempty"`
}

type Result struct {
	Status  Status           `json:"status"`
	Step    string           `json:"step,omitempty"`
	Prompt  *provider.Prompt `json:"prompt,omitempty"`
	Message string           `json:"message,omitempty"`
	URL     string           `json:"url,omitempty"`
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
