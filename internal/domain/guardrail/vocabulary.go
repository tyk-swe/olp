package guardrail

import "slices"

type Phase string

const (
	Input         Phase = "input"
	InputParallel Phase = "input_parallel"
	Output        Phase = "output"
	OutputStream  Phase = "output_stream"
	OutputAsync   Phase = "output_async"
)

var phases = [...]Phase{Input, InputParallel, Output, OutputStream, OutputAsync}

func (p Phase) Valid() bool { return slices.Contains(phases[:], p) }

func OutputPhase(p Phase) bool { return p == Output || p == OutputStream || p == OutputAsync }

type Action string

const (
	Block    Action = "block"
	Redact   Action = "redact"
	Mask     Action = "mask"
	Annotate Action = "annotate"
)

var actions = [...]Action{Block, Redact, Mask, Annotate}

func (a Action) Valid() bool { return slices.Contains(actions[:], a) }

type OnError string

const (
	FailClosed OnError = "fail_closed"
	FailOpen   OnError = "fail_open"
)

var failurePolicies = [...]OnError{FailClosed, FailOpen}

func (o OnError) Valid() bool { return slices.Contains(failurePolicies[:], o) }

type Outcome string

const (
	Passed       Outcome = "passed"
	Blocked      Outcome = "blocked"
	Redacted     Outcome = "redacted"
	Masked       Outcome = "masked"
	Annotated    Outcome = "annotated"
	Monitored    Outcome = "monitored"
	FailedOpen   Outcome = "failed_open"
	FailedClosed Outcome = "failed_closed"
	Skipped      Outcome = "skipped"
)

var outcomes = [...]Outcome{Passed, Blocked, Redacted, Masked, Annotated, Monitored, FailedOpen, FailedClosed, Skipped}

func (o Outcome) Valid() bool { return slices.Contains(outcomes[:], o) }

type Scope string

const (
	InstallationScope Scope = "installation"
	OrganizationScope Scope = "organization"
	ProjectScope      Scope = "project"
	RouteScope        Scope = "route"
	ToolsetScope      Scope = "toolset"
	KeyScope          Scope = "api-key"
)

var scopes = [...]Scope{InstallationScope, OrganizationScope, ProjectScope, RouteScope, ToolsetScope, KeyScope}

func (s Scope) Valid() bool { return slices.Contains(scopes[:], s) }

const (
	MaxEntries       = 128
	maxEvidenceBytes = 256 << 10
	maxCategories    = 32
)

var (
	identifierTail = func() [256]bool {
		var t [256]bool
		for c := byte('A'); c <= 'Z'; c++ {
			t[c] = true
		}
		for c := byte('a'); c <= 'z'; c++ {
			t[c] = true
		}
		for c := byte('0'); c <= '9'; c++ {
			t[c] = true
		}
		for _, c := range []byte{'_', '.', ':', '/', '-'} {
			t[c] = true
		}
		return t
	}()
	categoryTail = func() [256]bool {
		t := identifierTail
		t[':'] = false
		return t
	}()
)

func isASCIIAlnum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func ValidIdentifier(value string) bool {
	if len(value) == 0 || len(value) > 128 || !isASCIIAlnum(value[0]) {
		return false
	}
	for i := 1; i < len(value); i++ {
		if !identifierTail[value[i]] {
			return false
		}
	}
	return true
}

func ValidCategory(value string) bool {
	if len(value) == 0 || len(value) > 128 || !isASCIIAlnum(value[0]) {
		return false
	}
	for i := 1; i < len(value); i++ {
		if !categoryTail[value[i]] {
			return false
		}
	}
	return true
}
