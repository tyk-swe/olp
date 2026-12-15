package protocol

import (
	"io/fs"
	"regexp"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type EgressMode string
type ExecutionMode string
type DesiredState string
type RuntimeState string
type StageStatus string

const (
	EgressAllowlist   EgressMode = "allowlist"
	EgressPublicHTTPS EgressMode = "public_https"

	ExecutionExternal  ExecutionMode = "external"
	ExecutionContainer ExecutionMode = "container"

	DesiredRunning  DesiredState = "running"
	DesiredSleeping DesiredState = "sleeping"
	DesiredStopped  DesiredState = "stopped"

	RuntimeOffline  RuntimeState = "offline"
	RuntimeStarting RuntimeState = "starting"
	RuntimeRunning  RuntimeState = "running"
	RuntimeSleeping RuntimeState = "sleeping"
	RuntimeStopped  RuntimeState = "stopped"
	RuntimeError    RuntimeState = "error"

	StageQueued   StageStatus = "queued"
	StageStaging  StageStatus = "staging"
	StageReady    StageStatus = "ready"
	StageApproved StageStatus = "approved"
	StageFailed   StageStatus = "failed"
	StageExpired  StageStatus = "expired"
)

type SuggestedOrigin struct {
	Origin     string `json:"origin"`
	Reason     string `json:"reason"`
	Confidence string `json:"confidence"`
}

type BlockedOriginEvent struct {
	Origin     string    `json:"origin"`
	OccurredAt time.Time `json:"occurred_at"`
	Method     string    `json:"method"`
}

func (m EgressMode) Validate() error {
	if m != EgressAllowlist && m != EgressPublicHTTPS {
		return problem.Invalid("egress_mode", "Choose allowlist or public_https.")
	}
	return nil
}

func ValidateOrigins(origins []string) error {
	if origins == nil {
		return problem.Invalid("allowed_origins", "Use an empty array for no origins.")
	}
	seen := make(map[string]bool, len(origins))
	for _, raw := range origins {
		origin, err := ParseOrigin(raw)
		if err != nil {
			return problem.Invalid("allowed_origins", err.Error())
		}
		key := origin.Scheme + "://" + origin.Address
		if seen[key] {
			return problem.Invalid("allowed_origins", "List each origin once.")
		}
		seen[key] = true
	}
	return nil
}

type StageInput struct {
	Source    string `json:"source"`
	IncludePi bool   `json:"include_pi"`
}

const stagePackage = `(?:@[a-zA-Z0-9][a-zA-Z0-9._-]*/)?[a-zA-Z0-9][a-zA-Z0-9._-]*`

var (
	communitySource  = regexp.MustCompile(`^community:` + stagePackage + `$`)
	npmSource        = regexp.MustCompile(`^npm:` + stagePackage + `(?:@([a-zA-Z0-9~^*][a-zA-Z0-9._+*~^-]*))?$`)
	repositorySource = regexp.MustCompile(`^(?:git\+)?(https://[a-zA-Z0-9.-]+(?::[0-9]+)?)/([a-zA-Z0-9_./-]+)#([a-zA-Z0-9_][a-zA-Z0-9_./+-]*)(?::([a-zA-Z0-9_./-]+))?$`)
)

func (s StageInput) Validate() error {
	if err := problem.ValidateText("source", s.Source, 500); err != nil {
		return err
	}
	if communitySource.MatchString(s.Source) {
		return nil
	}
	if parts := npmSource.FindStringSubmatch(s.Source); parts != nil {
		version := strings.ToLower(parts[1])
		if !strings.HasSuffix(version, ".tgz") && !strings.HasSuffix(version, ".tar.gz") {
			return nil
		}
	}
	if parts := repositorySource.FindStringSubmatch(s.Source); parts != nil {
		u, err := (egress.Policy{Strict: true}).ValidateEndpoint(parts[1])
		repo, ref, sub := parts[2], parts[3], parts[4]
		if err == nil && u.Hostname() != "localhost" && !strings.HasSuffix(u.Host, ":") &&
			fs.ValidPath(repo) && repo != "." && fs.ValidPath(ref) && !strings.Contains(ref, "..") &&
			(sub == "" || fs.ValidPath(sub) && sub != ".") {
			return nil
		}
	}
	return problem.Invalid("source", "Use a community or npm package, or an HTTPS repository with a commit, branch or tag.")
}
